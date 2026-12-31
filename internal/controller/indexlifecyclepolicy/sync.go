/*
Copyright 2024.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package indexlifecyclepolicy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/elastic/go-elasticsearch/v8"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/log"

	//
	"elastic-config-operator.freepik.com/elastic-config-operator/api/v1alpha1"
	"elastic-config-operator.freepik.com/elastic-config-operator/internal/controller"
	"elastic-config-operator.freepik.com/elastic-config-operator/internal/globals"
)

// Sync execute the query to the elasticsearch and evaluate the condition. Then trigger the action adding the alert to the pool
// and sending an event to the Kubernetes API
func (r *IndexLifecyclePolicyReconciler) Sync(ctx context.Context, eventType watch.EventType, resource *v1alpha1.IndexLifecyclePolicy) (err error) {

	logger := log.FromContext(ctx)

	// Get the ECK cluster associated to the resource
	if resource.Spec.ResourceSelector.Namespace == "" {
		resource.Spec.ResourceSelector.Namespace = resource.Namespace
	}

	// Build the cluster key for the pools
	clusterKey := fmt.Sprintf("%s_%s", resource.Spec.ResourceSelector.Namespace, resource.Spec.ResourceSelector.Name)

	if eventType == watch.Deleted {
		logger.Info(fmt.Sprintf("Deleting IndexLifecyclePolicy %s/%s", resource.Namespace, resource.Name))

		// Get Elasticsearch connection to delete the policies
		esConnection, err := globals.GetOrCreateElasticsearchConnection(ctx, clusterKey, &resource.Spec.ResourceSelector, resource.Namespace, r.ElasticsearchConnectionsPool)
		if err != nil {
			logger.Error(err, "Failed to get Elasticsearch connection for deletion")
			return err
		}

		// Delete each ILM policy from Elasticsearch
		for policyName := range resource.Spec.Resources {
			logger.Info(fmt.Sprintf("Deleting ILM policy %s from Elasticsearch", policyName))
			if err := r.deleteILMPolicy(ctx, esConnection.Client, policyName); err != nil {
				logger.Error(err, fmt.Sprintf("Failed to delete ILM policy %s", policyName))
				return err
			}
			logger.Info(fmt.Sprintf("ILM policy %s deleted successfully", policyName))
		}

		return nil
	}

	logger.Info(fmt.Sprintf("Syncing IndexLifecyclePolicy %s/%s", resource.Namespace, resource.Name))

	// Set status to Syncing at the beginning
	r.SetSyncing(ctx, resource)

	// Step 1: Get or create Elasticsearch connection
	esConnection, err := globals.GetOrCreateElasticsearchConnection(ctx, clusterKey, &resource.Spec.ResourceSelector, resource.Namespace, r.ElasticsearchConnectionsPool)
	if err != nil {
		logger.Error(err, "Failed to get or create Elasticsearch connection")
		r.SetError(ctx, resource, fmt.Errorf("failed to connect to Elasticsearch: %w", err))
		return err
	}

	logger.Info(fmt.Sprintf("Elasticsearch connection established for cluster %s (type: %s, version: %s)", clusterKey, esConnection.ClusterType, esConnection.Version))

	// Validate cluster type - ILM is only available in Elasticsearch
	if esConnection.ClusterType == "opensearch" {
		err := fmt.Errorf("ILM (Index Lifecycle Management) is not available in OpenSearch. OpenSearch uses ISM (Index State Management) instead. Please use the IndexStateManagement CRD for OpenSearch clusters")
		logger.Error(err, "Incompatible cluster type for IndexLifecyclePolicy")
		r.SetError(ctx, resource, err)
		return err
	}

	// Step 2: Get the list of policies currently applied (from Status)
	appliedPolicies := make(map[string]bool)
	for _, policyName := range resource.Status.AppliedResources {
		appliedPolicies[policyName] = true
	}

	// Step 3: Get the list of desired policies (from Spec)
	desiredPolicies := make(map[string]bool)
	for policyName := range resource.Spec.Resources {
		desiredPolicies[policyName] = true
	}

	// Step 4: Delete policies that are no longer desired
	for policyName := range appliedPolicies {
		if !desiredPolicies[policyName] {
			logger.Info(fmt.Sprintf("Policy %s is no longer desired, deleting from Elasticsearch", policyName))
			if err := r.deleteILMPolicy(ctx, esConnection.Client, policyName); err != nil {
				logger.Error(err, fmt.Sprintf("Failed to delete ILM policy %s", policyName))
				r.SetError(ctx, resource, fmt.Errorf("failed to delete ILM policy %s: %w", policyName, err))
				return err
			}
			logger.Info(fmt.Sprintf("ILM policy %s deleted successfully", policyName))
		}
	}

	// Step 5: Apply all desired policies (idempotent)
	newAppliedPolicies := make([]string, 0, len(resource.Spec.Resources))
	for policyName, policyResource := range resource.Spec.Resources {
		logger.Info(fmt.Sprintf("Processing ILM policy: %s", policyName))

		// Parse the desired policy from the resource
		var desiredPolicy map[string]interface{}
		policyJSON, err := policyResource.MarshalJSON()
		if err != nil {
			logger.Error(err, fmt.Sprintf("Failed to marshal policy %s", policyName))
			r.SetError(ctx, resource, fmt.Errorf("failed to marshal policy %s: %w", policyName, err))
			return err
		}
		if err := json.Unmarshal(policyJSON, &desiredPolicy); err != nil {
			logger.Error(err, fmt.Sprintf("Failed to unmarshal policy %s", policyName))
			r.SetError(ctx, resource, fmt.Errorf("failed to unmarshal policy %s: %w", policyName, err))
			return err
		}

		// Apply the policy (PutLifecycle is idempotent - creates or updates)
		if err := r.applyILMPolicy(ctx, esConnection.Client, policyName, desiredPolicy); err != nil {
			logger.Error(err, fmt.Sprintf("Failed to apply ILM policy %s", policyName))
			r.SetError(ctx, resource, fmt.Errorf("failed to apply ILM policy %s: %w", policyName, err))
			return err
		}
		logger.Info(fmt.Sprintf("ILM policy %s applied successfully", policyName))
		newAppliedPolicies = append(newAppliedPolicies, policyName)
	}

	// Step 6: Update the Status with the new list of applied policies
	targetCluster := fmt.Sprintf("%s/%s", resource.Spec.ResourceSelector.Namespace, resource.Spec.ResourceSelector.Name)
	if err := r.SetReady(ctx, resource, targetCluster, newAppliedPolicies); err != nil {
		logger.Error(err, "Failed to update IndexLifecyclePolicy status")
		r.SetError(ctx, resource, fmt.Errorf("failed to update IndexLifecyclePolicy status: %w", err))
		return err
	}

	logger.Info(fmt.Sprintf("IndexLifecyclePolicy %s/%s synced successfully", resource.Namespace, resource.Name))

	return nil
}

// applyILMPolicy creates or updates an ILM policy in Elasticsearch
func (r *IndexLifecyclePolicyReconciler) applyILMPolicy(ctx context.Context, esClient *elasticsearch.Client, policyName string, policy map[string]interface{}) error {
	logger := log.FromContext(ctx)

	// GET current state and compare to detect drift
	getRes, getErr := esClient.ILM.GetLifecycle(esClient.ILM.GetLifecycle.WithPolicy(policyName), esClient.ILM.GetLifecycle.WithContext(ctx))
	if getErr == nil && !getRes.IsError() {
		defer getRes.Body.Close()
		bodyBytes, readErr := io.ReadAll(getRes.Body)
		if readErr == nil {
			var getBody map[string]interface{}
			if json.Unmarshal(bodyBytes, &getBody) == nil {
				if policyEntry, ok := getBody[policyName].(map[string]interface{}); ok {
					if currentPolicy, ok := policyEntry["policy"].(map[string]interface{}); ok {
						if ilmPolicyMatches(desiredILMPolicy(policy), currentPolicy) {
							logger.Info(fmt.Sprintf("No drift detected for ILM policy %s, skipping apply", policyName))
							return nil
						}
					}
				}
			}
		}
	} else if getErr == nil {
		getRes.Body.Close()
	}

	// Marshal the policy to JSON
	policyJSON, err := json.Marshal(policy)
	if err != nil {
		return fmt.Errorf("failed to marshal policy: %w", err)
	}

	logger.Info(fmt.Sprintf("Applying ILM policy %s", policyName))

	// Apply the ILM policy (PutLifecycle is idempotent - creates or updates)
	res, err := esClient.ILM.PutLifecycle(
		policyName,
		esClient.ILM.PutLifecycle.WithBody(bytes.NewReader(policyJSON)),
		esClient.ILM.PutLifecycle.WithContext(ctx),
	)
	if err != nil {
		return fmt.Errorf("failed to apply ILM policy: %w", err)
	}
	defer res.Body.Close()

	if res.IsError() {
		bodyBytes, _ := io.ReadAll(res.Body)
		return fmt.Errorf("elasticsearch API error: %s - %s", res.Status(), string(bodyBytes))
	}

	return nil
}

// deleteILMPolicy deletes an ILM policy from Elasticsearch
func (r *IndexLifecyclePolicyReconciler) deleteILMPolicy(ctx context.Context, esClient *elasticsearch.Client, policyName string) error {
	logger := log.FromContext(ctx)

	logger.Info(fmt.Sprintf("Deleting ILM policy %s from Elasticsearch", policyName))

	// Delete the ILM policy
	res, err := esClient.ILM.DeleteLifecycle(
		policyName,
		esClient.ILM.DeleteLifecycle.WithContext(ctx),
	)
	if err != nil {
		return fmt.Errorf("failed to delete ILM policy: %w", err)
	}
	defer res.Body.Close()

	if res.IsError() {
		// If the policy doesn't exist (404), consider it already deleted
		if res.StatusCode == http.StatusNotFound {
			logger.Info(fmt.Sprintf("ILM policy %s not found in Elasticsearch (already deleted)", policyName))
			return nil
		}
		bodyBytes, _ := io.ReadAll(res.Body)
		return fmt.Errorf("elasticsearch API error: %s - %s", res.Status(), string(bodyBytes))
	}

	return nil
}

// desiredILMPolicy returns the policy body to compare with the one Elasticsearch returns.
// The spec holds the PUT request body, {"policy": {...}}, while GET _ilm/policy/<name>
// returns that body under <name>.policy, so the wrapper is removed before comparing.
func desiredILMPolicy(policy map[string]interface{}) map[string]interface{} {
	if inner, ok := policy["policy"].(map[string]interface{}); ok && len(policy) == 1 {
		return inner
	}
	return policy
}

// ilmPolicyMatches reports whether the desired and current policies are equal.
// A subset match is not enough here: a phase, action or setting removed from the spec
// is still present in Elasticsearch, so it would never be re-applied. Elasticsearch
// returns the policy as it was put, with two exceptions that are not reported as drift:
//   - byte sizes and time values come back in canonical form ("50GB" as "50gb"), so
//     they are compared by value;
//   - some fields left out of the spec come back with their default value (see
//     ilmDefault), so they are accepted when only Elasticsearch has them.
func ilmPolicyMatches(desired, current map[string]interface{}) bool {
	return ilmValuesEqual(desired, current, nil)
}

func ilmValuesEqual(desired, current interface{}, path []string) bool {
	switch d := desired.(type) {
	case map[string]interface{}:
		c, ok := current.(map[string]interface{})
		if !ok {
			return false
		}
		for key, dVal := range d {
			cVal, exists := c[key]
			if !exists || !ilmValuesEqual(dVal, cVal, append(path[:len(path):len(path)], key)) {
				return false
			}
		}
		for key, cVal := range c {
			if _, exists := d[key]; !exists && !isILMDefault(path, key, cVal) {
				return false
			}
		}
		return true
	case []interface{}:
		c, ok := current.([]interface{})
		if !ok || len(d) != len(c) {
			return false
		}
		for i := range d {
			if !ilmValuesEqual(d[i], c[i], path) {
				return false
			}
		}
		return true
	case nil:
		return current == nil
	}
	if controller.IsSubsetMatch(desired, current) {
		return true
	}
	if isUnitlessZero(desired) || isUnitlessZero(current) {
		return isZeroQuantity(desired) && isZeroQuantity(current)
	}
	ds, ok1 := desired.(string)
	cs, ok2 := current.(string)
	if !ok1 || !ok2 {
		return false
	}
	dv, dKind, ok1 := parseILMQuantity(ds)
	cv, cKind, ok2 := parseILMQuantity(cs)
	if !ok1 || !ok2 || dKind != cKind {
		return false
	}
	if dKind == "bytes" {
		// Elasticsearch stores a fractional size ("1.1gb") as its whole number of
		// bytes, truncated, so compare the sizes as it stores them.
		return math.Trunc(dv) == math.Trunc(cv)
	}
	// Elasticsearch rejects fractional time values, so times are compared exactly.
	return dv == cv
}

// ilmActionDefaults holds the fields Elasticsearch returns for an action even when the
// spec leaves them out, with their default value.
var ilmActionDefaults = map[string]map[string]interface{}{
	"delete":              {"delete_searchable_snapshot": true},
	"shrink":              {"allow_write_after_shrink": false},
	"searchable_snapshot": {"force_merge_index": true},
	"migrate":             {"enabled": true},
	"allocate":            {"include": map[string]interface{}{}, "exclude": map[string]interface{}{}, "require": map[string]interface{}{}},
	"downsample":          {"wait_timeout": "1d"},
}

// isILMDefault reports whether key, found only in the current policy at path, is a
// field Elasticsearch fills in with its default value.
func isILMDefault(path []string, key string, value interface{}) bool {
	var def interface{}
	switch {
	case len(path) == 2 && path[0] == "phases" && key == "min_age":
		def = "0ms"
	case len(path) == 4 && path[0] == "phases" && path[2] == "actions":
		v, ok := ilmActionDefaults[path[3]][key]
		if !ok {
			return false
		}
		def = v
	default:
		return false
	}
	return ilmValuesEqual(def, value, nil)
}

var ilmQuantity = regexp.MustCompile(`^(\d+(?:\.\d+)?)\s*(nanos|micros|ms|s|m|h|d|b|kb|mb|gb|tb|pb)$`)

var ilmUnits = map[string]struct {
	kind   string
	factor float64
}{
	"nanos": {"time", 1}, "micros": {"time", 1e3}, "ms": {"time", 1e6}, "s": {"time", 1e9},
	"m": {"time", 60e9}, "h": {"time", 3600e9}, "d": {"time", 86400e9},
	"b": {"bytes", 1}, "kb": {"bytes", 1 << 10}, "mb": {"bytes", 1 << 20}, "gb": {"bytes", 1 << 30},
	"tb": {"bytes", 1 << 40}, "pb": {"bytes", 1 << 50},
}

// parseILMQuantity parses an Elasticsearch byte size or time value, ignoring case,
// into its amount in bytes or nanoseconds. Any other string is not a quantity.
func parseILMQuantity(s string) (float64, string, bool) {
	m := ilmQuantity.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return 0, "", false
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, "", false
	}
	u := ilmUnits[m[2]]
	return n * u.factor, u.kind, true
}

// isUnitlessZero reports whether v is 0 without a unit, which Elasticsearch accepts for
// any byte size or time value and returns in canonical form ("0ms", "0b").
func isUnitlessZero(v interface{}) bool {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == "0"
	case float64:
		return x == 0
	case int:
		return x == 0
	case int64:
		return x == 0
	}
	return false
}

func isZeroQuantity(v interface{}) bool {
	if isUnitlessZero(v) {
		return true
	}
	s, ok := v.(string)
	if !ok {
		return false
	}
	n, _, ok := parseILMQuantity(s)
	return ok && n == 0
}
