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
	if !ilmPolicyMatches(desiredILMPolicy(spec), current) {
		t.Error("unwrapped spec should match the policy returned by Elasticsearch")
	}

	changed := decode(t, `{"phases":{"delete":{"min_age":"7d","actions":{"delete":{"delete_searchable_snapshot":true}}},"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d"}}}}}`)
	if ilmPolicyMatches(desiredILMPolicy(spec), changed) {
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

func TestILMPolicyMatchesDetectsRemovals(t *testing.T) {
	current := decode(t, `{"phases":{"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d","max_primary_shard_size":"50gb"},"set_priority":{"priority":100}}},"delete":{"min_age":"30d","actions":{"delete":{}}}}}`)
	cases := map[string]string{
		"phase removed":   `{"phases":{"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d","max_primary_shard_size":"50gb"},"set_priority":{"priority":100}}}}}`,
		"action removed":  `{"phases":{"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d","max_primary_shard_size":"50gb"}}},"delete":{"min_age":"30d","actions":{"delete":{}}}}}`,
		"setting removed": `{"phases":{"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d"},"set_priority":{"priority":100}}},"delete":{"min_age":"30d","actions":{"delete":{}}}}}`,
	}
	for name, desired := range cases {
		if ilmPolicyMatches(decode(t, desired), current) {
			t.Errorf("%s: must be reported as drift", name)
		}
	}
	same := `{"phases":{"delete":{"actions":{"delete":{}},"min_age":"30d"},"hot":{"actions":{"set_priority":{"priority":"100"},"rollover":{"max_primary_shard_size":"50gb","max_age":"1d"}},"min_age":"0ms"}}}`
	if !ilmPolicyMatches(decode(t, same), current) {
		t.Error("the same policy in another key order or with a number as string must match")
	}
}

func TestILMPolicyMatchesCanonicalQuantities(t *testing.T) {
	current := decode(t, `{"phases":{"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d","max_primary_shard_size":"50gb","max_size":"1610612736b"}}}}}`)
	same := decode(t, `{"phases":{"hot":{"min_age":"0MS","actions":{"rollover":{"max_age":"1D","max_primary_shard_size":"50GB","max_size":"1.5gb"}}}}}`)
	if !ilmPolicyMatches(same, current) {
		t.Error("sizes and times in another case or unit must match their canonical form")
	}
	for name, desired := range map[string]string{
		"other size":       `{"phases":{"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d","max_primary_shard_size":"40gb","max_size":"1610612736b"}}}}}`,
		"other time":       `{"phases":{"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"2d","max_primary_shard_size":"50gb","max_size":"1610612736b"}}}}}`,
		"time is not size": `{"phases":{"hot":{"min_age":"0b","actions":{"rollover":{"max_age":"1d","max_primary_shard_size":"50gb","max_size":"1610612736b"}}}}}`,
	} {
		if ilmPolicyMatches(decode(t, desired), current) {
			t.Errorf("%s: must be reported as drift", name)
		}
	}
	repo := decode(t, `{"phases":{"cold":{"actions":{"searchable_snapshot":{"snapshot_repository":"Backups"}}}}}`)
	repoCur := decode(t, `{"phases":{"cold":{"actions":{"searchable_snapshot":{"snapshot_repository":"backups"}}}}}`)
	if ilmPolicyMatches(repo, repoCur) {
		t.Error("other strings must still be compared exactly")
	}
}

func TestILMPolicyMatchesServerDefaults(t *testing.T) {
	current := decode(t, `{"phases":{"warm":{"min_age":"0ms","actions":{"shrink":{"number_of_shards":1,"allow_write_after_shrink":false}}},"delete":{"min_age":"30d","actions":{"delete":{"delete_searchable_snapshot":true}}}}}`)
	omitted := decode(t, `{"phases":{"warm":{"actions":{"shrink":{"number_of_shards":1}}},"delete":{"min_age":"30d","actions":{"delete":{}}}}}`)
	if !ilmPolicyMatches(omitted, current) {
		t.Error("fields Elasticsearch fills with their default value must not be reported as drift")
	}
	notDefault := decode(t, `{"phases":{"warm":{"min_age":"0ms","actions":{"shrink":{"number_of_shards":1,"allow_write_after_shrink":false}}},"delete":{"min_age":"30d","actions":{"delete":{"delete_searchable_snapshot":false}}}}}`)
	if ilmPolicyMatches(omitted, notDefault) {
		t.Error("a field with a value other than its default must be reported as drift")
	}
	unknown := decode(t, `{"phases":{"warm":{"min_age":"0ms","actions":{"shrink":{"number_of_shards":1,"allow_write_after_shrink":false}}},"delete":{"min_age":"30d","actions":{"delete":{"delete_searchable_snapshot":true},"wait_for_snapshot":{"policy":"daily"}}}}}`)
	if ilmPolicyMatches(omitted, unknown) {
		t.Error("an action only in Elasticsearch must be reported as drift")
	}
}

func TestILMPolicyMatchesUnitlessZero(t *testing.T) {
	current := decode(t, `{"phases":{"hot":{"min_age":"0ms","actions":{"rollover":{"max_age":"1d"}}}}}`)
	for _, desired := range []string{
		`{"phases":{"hot":{"min_age":"0","actions":{"rollover":{"max_age":"1d"}}}}}`,
		`{"phases":{"hot":{"min_age":0,"actions":{"rollover":{"max_age":"1d"}}}}}`,
	} {
		if !ilmPolicyMatches(decode(t, desired), current) {
			t.Errorf("a unitless zero must match 0ms: %s", desired)
		}
	}
	nonZero := decode(t, `{"phases":{"hot":{"min_age":"1d","actions":{"rollover":{"max_age":"1d"}}}}}`)
	if ilmPolicyMatches(decode(t, `{"phases":{"hot":{"min_age":"0","actions":{"rollover":{"max_age":"1d"}}}}}`), nonZero) {
		t.Error("a unitless zero must not match a non-zero value")
	}
}

func TestILMPolicyMatchesFractionalQuantities(t *testing.T) {
	// 1.1gb is 1181116006.4 bytes; Elasticsearch stores 1181116006b.
	current := decode(t, `{"phases":{"hot":{"min_age":"90m","actions":{"rollover":{"max_size":"1181116006b"}}}}}`)
	if !ilmPolicyMatches(decode(t, `{"phases":{"hot":{"min_age":"90m","actions":{"rollover":{"max_size":"1.1gb"}}}}}`), current) {
		t.Error("a fractional size must match the truncated bytes Elasticsearch stores")
	}
	oneByteMore := decode(t, `{"phases":{"hot":{"min_age":"90m","actions":{"rollover":{"max_size":"1181116007b"}}}}}`)
	if ilmPolicyMatches(decode(t, `{"phases":{"hot":{"min_age":"90m","actions":{"rollover":{"max_size":"1.1gb"}}}}}`), oneByteMore) {
		t.Error("a size one byte away from the stored one must be reported as drift")
	}
}
