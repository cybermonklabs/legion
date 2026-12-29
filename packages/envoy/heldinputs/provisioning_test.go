package heldinputs

import (
	"encoding/json"
	"testing"
)

func TestProvisioningSnapshotPreservesEffectiveAgePresenceAndProvenance(t *testing.T) {
	for _, raw := range []string{"3h", "", "  "} {
		t.Run(raw, func(t *testing.T) {
			data := map[string]string{"session-max-age": raw, "lanes": "notice"}
			source := ObjectVersion{Namespace: "hub", Name: "envoy-topology-report", UID: "effective-uid", ResourceVersion: "9", Digest: DataDigest(data)}
			snapshot, err := NewProvisioningSnapshot(source, data, OptionalString{Value: "9h", Present: true})
			if err != nil {
				t.Fatal(err)
			}
			data["session-max-age"] = "6h"
			if value, present := snapshot.Value("session-max-age"); !present || value != raw {
				t.Fatal(value, present)
			}
			encoded, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			var restored ProvisioningSnapshot
			if err := json.Unmarshal(encoded, &restored); err != nil {
				t.Fatal(err)
			}
			if value, present := restored.Value("session-max-age"); !present || value != raw {
				t.Fatal(value, present)
			}
			if err := snapshot.SameOriginal(&restored); err != nil {
				t.Fatal(err)
			}
			if err := snapshot.CheckSource(ObjectVersion{Namespace: "hub", Name: source.Name, UID: "new-uid", ResourceVersion: "9", Digest: source.Digest}); err == nil {
				t.Fatal("recreated source accepted")
			}
		})
	}
	data := map[string]string{}
	if _, err := NewProvisioningSnapshot(ObjectVersion{Namespace: "hub", Name: "envoy-topology-report", UID: "uid", ResourceVersion: "9", Digest: DataDigest(data)}, data, OptionalString{}); err == nil {
		t.Fatal("absent effective age became a default")
	}
	source := ObjectVersion{Namespace: "hub", Name: "custom-report", UID: "uid", ResourceVersion: "9", Digest: DataDigest(data)}
	fallback, err := NewProvisioningSnapshot(source, data, OptionalString{Value: "4h", Present: true})
	if err != nil {
		t.Fatal(err)
	}
	if raw, present := fallback.Value("session-max-age"); !present || raw != "4h" {
		t.Fatal(raw, present)
	}
	if _, present := fallback.RecordedValue("session-max-age"); present {
		t.Fatal("fallback overwrote recorded absence")
	}
	data = map[string]string{"session-max-age": "3h"}
	source.Digest = DataDigest(data)
	selected, err := NewProvisioningSnapshot(source, data, OptionalString{Value: "malformed-unused", Present: true})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := selected.Value("session-max-age"); raw != "3h" {
		t.Fatal(raw)
	}
	delete(data, "session-max-age")
	source.Digest = DataDigest(data)
	if _, err := NewProvisioningSnapshot(source, data, OptionalString{Value: "malformed-unused", Present: true}); err == nil {
		t.Fatal("malformed selected fallback accepted")
	}
}
