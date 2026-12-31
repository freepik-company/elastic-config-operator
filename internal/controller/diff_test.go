package controller

import (
	"encoding/json"
	"testing"
)

func TestIsSubsetMatch(t *testing.T) {
	cases := []struct {
		name             string
		desired, current string
		want             bool
	}{
		{"bool vs string true", `{"compress":true}`, `{"compress":"true"}`, true},
		{"bool vs string false", `{"readonly":false}`, `{"readonly":"false"}`, true},
		{"string vs bool", `{"compress":"true"}`, `{"compress":true}`, true},
		{"bool differs", `{"compress":true}`, `{"compress":"false"}`, false},
		{"number vs string", `{"replicas":1}`, `{"replicas":"1"}`, true},
		{"float vs string", `{"ratio":0.5}`, `{"ratio":"0.5"}`, true},
		{"number differs", `{"replicas":1}`, `{"replicas":"2"}`, false},
		{"string vs other string", `{"bucket":"a"}`, `{"bucket":"b"}`, false},
		{"bool vs non-bool string", `{"compress":true}`, `{"compress":"yes"}`, false},
		{"missing key", `{"compress":true}`, `{}`, false},
		{"extra key in current ignored", `{"type":"gcs"}`, `{"type":"gcs","uuid":"x"}`, true},
		{
			"snapshot repository as returned by Elasticsearch",
			`{"type":"gcs","settings":{"bucket":"b","base_path":"p","readonly":true,"compress":true}}`,
			`{"type":"gcs","uuid":"u","settings":{"bucket":"b","base_path":"p","readonly":"true","compress":"true"}}`,
			true,
		},
		{"array element bool vs string", `{"a":[true,1]}`, `{"a":["true","1"]}`, true},
		{"map vs string", `{"a":{"b":1}}`, `{"a":"x"}`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var d, cur interface{}
			if err := json.Unmarshal([]byte(c.desired), &d); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(c.current), &cur); err != nil {
				t.Fatal(err)
			}
			if got := IsSubsetMatch(d, cur); got != c.want {
				t.Errorf("IsSubsetMatch(%s, %s) = %v, want %v", c.desired, c.current, got, c.want)
			}
		})
	}
}
