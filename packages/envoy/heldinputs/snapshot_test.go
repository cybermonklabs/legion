package heldinputs

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func snapshotSpec() SnapshotSpec {
	data := reportData()
	return SnapshotSpec{
		Operation: StreamsUpdate, Args: []string{"streams", "update"},
		Source:    ObjectVersion{Namespace: "hub", Name: "envoy-deploy-report", UID: "report-uid", ResourceVersion: "21", Digest: DataDigest(data)},
		Claim:     ObjectVersion{Namespace: "hub", Name: "envoy-topology-report", UID: "claim-uid", ResourceVersion: "20", Digest: DataDigest(map[string]string{})},
		Report:    data,
		ClaimData: map[string]string{},
		Template: map[string]string{
			"ENVOY_MAINTENANCE_RELEASE": "59.4.0", "ENVOY_BROKER_URL": "https://broker.example",
			"ENVOY_HOLD_VERIFY_KEYS": "public-trust-anchor", "ENVOY_HOLD_SIGNING_KEY_SECRET": "projects/example/secrets/hold",
			"ENVOY_HUB_NATS_URLS": `["nats://hub:4222"]`, "ENVOY_HUB_NAMESPACE": "hub", "ENVOY_CENSUS_NAMESPACE": "envoy-census",
			"ENVOY_HUB_STATEFULSET": "nats", "ENVOY_HUB_CONFIGMAP": "nats-config", "ENVOY_TOPOLOGY_REPORT": "hub/envoy-topology-report",
		},
		Job:   JobIdentity{Namespace: "envoy-operator", Name: "envoy-maintenance-test", UID: "job-uid", PodUID: "pod-uid", Image: "registry.example/maintenance@sha256:" + strings.Repeat("a", 64)},
		Build: BuildIdentity{Release: "59.4.0", Commit: strings.Repeat("c", 40)},
		Hold:  "hold-id", PrepareGeneration: 4,
	}
}

func TestSnapshotRetainsOriginalInputsAndRejectsChangedRetry(t *testing.T) {
	spec := snapshotSpec()
	snapshot, err := NewSnapshot(spec)
	if err != nil {
		t.Fatal(err)
	}
	spec.Report["session-max-age"] = "6h"
	if value, present := snapshot.ReportValue("session-max-age"); !present || value != "3h" {
		t.Fatal(value, present)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseSnapshot(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if value, present := parsed.ReportValue("session-max-age"); !present || value != "3h" {
		t.Fatal(value, present)
	}
	if err := snapshot.SameOriginal(parsed); err != nil {
		t.Fatal(err)
	}
	other := snapshotSpec()
	other.Report["session-max-age"] = "6h"
	other.Source.Digest = DataDigest(other.Report)
	changed, err := NewSnapshot(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := snapshot.SameOriginal(changed); err == nil {
		t.Fatal("changed original input accepted")
	}
	bad := bytes.Replace(encoded, []byte(`"session-max-age":"3h"`), []byte(`"session-max-age":"6h"`), 1)
	if _, err := ParseSnapshot(bad); err == nil {
		t.Fatal("changed journal payload accepted")
	}
	if err := snapshot.CheckFence("hold-id", 5); err == nil {
		t.Fatal("stale generation accepted")
	}
	if err := snapshot.CheckFence("another-hold", 4); err == nil {
		t.Fatal("wrong hold accepted")
	}
	if err := snapshot.CheckOperation(StreamsLower, []string{"streams", "lower"}); err == nil {
		t.Fatal("different operation accepted")
	}
}

func TestOriginalInputsAreValidatedBeforeClaim(t *testing.T) {
	for _, kind := range []string{"build", "image", "source", "template"} {
		t.Run(kind, func(t *testing.T) {
			spec := snapshotSpec()
			switch kind {
			case "build":
				spec.Build.Commit = ""
			case "image":
				spec.Job.Image = "registry.example/maintenance:mutable"
			case "source":
				spec.Source.UID = ""
			case "template":
				delete(spec.Template, "ENVOY_HUB_NATS_URLS")
			}
			if err := spec.ValidateOriginal(); err == nil {
				t.Fatal("invalid original input accepted", kind)
			}
		})
	}
}

func TestSnapshotLanesOperationRequiresNativeSendsAndExactArgs(t *testing.T) {
	spec := snapshotSpec()
	spec.Args = []string{"streams", "update", "--lanes", "notice"}
	if err := spec.ValidateOriginal(); err == nil {
		t.Fatal("plain StreamsUpdate accepted --lanes arguments")
	}
	spec.Operation = StreamsUpdateLanes
	spec.Report["lanes"] = "notice"
	spec.Source.Digest = DataDigest(spec.Report)
	if err := spec.ValidateOriginal(); err == nil {
		t.Fatal("StreamsUpdateLanes accepted missing ENVOY_NATIVE_SENDS")
	}
	spec.Report["ENVOY_NATIVE_SENDS"] = "dispatch/envoy-native-sends"
	spec.Source.Digest = DataDigest(spec.Report)
	if err := spec.ValidateOriginal(); err != nil {
		t.Fatal(err)
	}
}

func TestResumeKeepsOriginalConnectionsButCurrentTrustedVerificationKeys(t *testing.T) {
	snapshot, err := NewSnapshot(snapshotSpec())
	if err != nil {
		t.Fatal(err)
	}
	current := snapshotSpec().Template
	current["ENVOY_BROKER_URL"] = "https://new.example"
	current["ENVOY_HOLD_SIGNING_KEY_SECRET"] = "projects/new/secrets/hold"
	current["ENVOY_HOLD_VERIFY_KEYS"] = "rotated-trusted-template-keys"
	inputs, err := snapshot.Resume(current, ResumeIdentity{Operation: StreamsUpdate, Args: []string{"streams", "update"}, Job: snapshotSpec().Job, Build: snapshotSpec().Build})
	if err != nil {
		t.Fatal(err)
	}
	if inputs.Template["ENVOY_BROKER_URL"] != "https://broker.example" || inputs.Template["ENVOY_HOLD_SIGNING_KEY_SECRET"] != "projects/example/secrets/hold" || inputs.Template["ENVOY_HOLD_VERIFY_KEYS"] != "rotated-trusted-template-keys" {
		t.Fatal(inputs.Template)
	}
	identity := ResumeIdentity{Operation: StreamsUpdate, Args: []string{"streams", "update"}, Job: snapshotSpec().Job, Build: snapshotSpec().Build}
	identity.Job.UID = "different-job"
	if _, err := snapshot.Resume(current, identity); err == nil {
		t.Fatal("different Job accepted as replacement")
	}
	identity = ResumeIdentity{Operation: HoldRecover, ExplicitRecovery: true, Build: BuildIdentity{Release: "60.0.0", Commit: strings.Repeat("d", 40)}}
	if _, err := snapshot.Resume(current, identity); err != nil {
		t.Fatal(err)
	}
	identity.Build.Release = "58.0.0"
	if _, err := snapshot.Resume(current, identity); err == nil {
		t.Fatal("older recovery binary accepted")
	}
	identity.Build.Release = "60.0.0"
	delete(current, "ENVOY_HOLD_VERIFY_KEYS")
	if _, err := snapshot.Resume(current, identity); err == nil {
		t.Fatal("journal supplied its own trust anchor")
	}
}
