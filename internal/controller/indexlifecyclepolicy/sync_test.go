package indexlifecyclepolicy

import (
	"encoding/json"
	"testing"

	"elastic-config-operator.freepik.com/elastic-config-operator/internal/controller"
)

func decode(t *testing.T, s string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDesiredILMPolicyMatchesGetResponse(t *testing.T) {
	// Spec as written in the CR: the PUT _ilm/policy/<name> request body.
	spec := decode(t, `{"policy":{"phases":{"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d"}}},"delete":{"min_age":"30d","actions":{"delete":{"delete_searchable_snapshot":true}}}}}}`)
	// GET _ilm/policy/<name> -> <name>.policy
	current := decode(t, `{"phases":{"delete":{"min_age":"30d","actions":{"delete":{"delete_searchable_snapshot":true}}},"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d"}}}}}`)

	if controller.IsSubsetMatch(spec, current) {
		t.Fatal("precondition: the wrapped spec should not match the unwrapped policy")
	}
	if !controller.IsSubsetMatch(desiredILMPolicy(spec), current) {
		t.Error("unwrapped spec should match the policy returned by Elasticsearch")
	}

	changed := decode(t, `{"phases":{"delete":{"min_age":"7d","actions":{"delete":{"delete_searchable_snapshot":true}}},"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d"}}}}}`)
	if controller.IsSubsetMatch(desiredILMPolicy(spec), changed) {
		t.Error("a different min_age must still be reported as drift")
	}
}

func TestDesiredILMPolicyWithoutWrapper(t *testing.T) {
	spec := decode(t, `{"phases":{"hot":{"actions":{}}}}`)
	if got := desiredILMPolicy(spec); len(got) != 1 || got["phases"] == nil {
		t.Errorf("a spec without the policy wrapper should be used as is, got %v", got)
	}
	extra := decode(t, `{"policy":{"phases":{}},"other":1}`)
	if got := desiredILMPolicy(extra); got["other"] == nil {
		t.Errorf("a spec with keys besides policy should be used as is, got %v", got)
	}
}
