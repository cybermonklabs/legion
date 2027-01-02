package policy_test

import (
	"bytes"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
)

// TestThePolicyProducerUsesRFC8785 holds the one serializer every policy producer writes with to
// the JSON Canonicalization Scheme: members sorted by UTF-16 code unit, no whitespace, and RFC
// 8785's string escapes; and the descriptor to its one representation of set-like inputs, so two
// spellings of one configuration have one digest.
func TestThePolicyProducerUsesRFC8785(t *testing.T) {
	got, err := policy.CanonicalJSON(map[string]any{"z": "<>&\u2028", "\U0001f600": 1, "\ue000": 2, "a": "\b\t\n\f\r\u000f"})
	want := []byte("{\"a\":\"\\b\\t\\n\\f\\r\\u000f\",\"z\":\"<>&\u2028\",\"\U0001f600\":1,\"\ue000\":2}")
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("JCS = %s, want %s: %v", got, want, err)
	}
	c := policy.Configuration{RegisteredServices: []string{"worker", "other", "worker"}, ServiceEnrollers: map[string]string{"launcher": "worker other worker"}}
	before, digest, err := c.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	c.RegisteredServices = []string{"other", "worker"}
	c.ServiceEnrollers["launcher"] = "other worker"
	after, otherDigest, err := c.Descriptor()
	if err != nil || !bytes.Equal(before, after) || digest != otherDigest {
		t.Fatal("set-like descriptor inputs were not normalized")
	}
}
