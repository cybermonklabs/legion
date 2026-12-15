package cistore

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/topology"
)

// The CI evidence bucket's settings have one source, the bucket's row in topology.Declared(), from
// which the topology service makes the bucket. EvidenceBucketConfig answers that row in every
// setting either configuration type carries, the copies and the byte limit among them, and sets
// none the row leaves unset: the two are compared as the JSON a server is sent, where both types
// share each setting's name. The store refuses a write above maxEvidenceValueBytes before the
// server would, so that bound is the row's stored-value bound.
func TestEvidenceBucketConfigIsTheDeclaredRow(t *testing.T) {
	var row *natsgo.KeyValueConfig
	for _, store := range topology.Declared() {
		if store.Bucket != nil && store.Bucket.Bucket == cievidence.EvidenceBucketName {
			row = store.Bucket
		}
	}
	if row == nil {
		t.Fatalf("topology.Declared() holds no row of the bucket %s", cievidence.EvidenceBucketName)
	}
	settings := func(config any) map[string]any {
		t.Helper()
		encoded, err := json.Marshal(config)
		if err != nil {
			t.Fatalf("encode %T: %v", config, err)
		}
		decoder := json.NewDecoder(bytes.NewReader(encoded))
		decoder.UseNumber()
		var decoded map[string]any
		if err := decoder.Decode(&decoded); err != nil {
			t.Fatalf("decode %s: %v", encoded, err)
		}
		return decoded
	}
	declared, answered := settings(row), settings(EvidenceBucketConfig())
	if !reflect.DeepEqual(answered, declared) {
		t.Fatalf("EvidenceBucketConfig answers %v, want the declared row %v", answered, declared)
	}
	if row.MaxValueSize != maxEvidenceValueBytes {
		t.Fatalf("the store bounds a write at %d bytes, want the declared row's stored-value bound %d", maxEvidenceValueBytes, row.MaxValueSize)
	}
}
