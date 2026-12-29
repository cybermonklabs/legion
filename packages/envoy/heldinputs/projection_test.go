package heldinputs

import "testing"

func TestProjectionKeepsWireNameAndMapsExplicitTopologyAddresses(t *testing.T) {
	data := reportData()
	data["lanes"] = "notice,brokerwake,notice"
	data["lanes-applied"] = "brokerwake"
	data["ENVOY_NATIVE_SENDS"] = "dispatch/envoy-native-sends"
	report, err := ParseReport(data)
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := report.Project(StreamsUpdate)
	if err != nil {
		t.Fatal(err)
	}
	typed := inputs.Typed()
	if !typed.SessionMaxAge.Present || typed.SessionMaxAge.Value != "3h" || len(typed.Lanes) != 2 || typed.Lanes[0] != "notice" {
		t.Fatal(typed)
	}
	env, unavailable := inputs.TopologyEnvironment(snapshotSpec().Source)
	if len(unavailable) != 0 {
		t.Fatal(unavailable)
	}
	if env["ENVOY_TOPOLOGY_NATIVE_SENDS"] != "dispatch/envoy-native-sends" || env["ENVOY_TOPOLOGY_DEPLOY_REPORT"] != "hub/envoy-deploy-report" {
		t.Fatal(env)
	}
	if _, ok := env["ENVOY_NATIVE_SENDS"]; ok {
		t.Fatal("wire name leaked as topology env")
	}
	if inputs.Values["ENVOY_NATIVE_SENDS"] != "dispatch/envoy-native-sends" {
		t.Fatal("wire key renamed")
	}
	delete(inputs.Values, "ENVOY_NATIVE_SENDS")
	env, unavailable = inputs.TopologyEnvironment(snapshotSpec().Source)
	if len(unavailable) != 1 || unavailable[0] != "dispatch" || env["ENVOY_TOPOLOGY_NATIVE_SENDS"] != "" {
		t.Fatal(env, unavailable)
	}
	if env["ENVOY_TOPOLOGY_DEPLOY_REPORT"] != "hub/envoy-deploy-report" {
		t.Fatal("available deploy address lost", env)
	}
	data["lanes"] = "on"
	if _, err := ParseReport(data); err == nil {
		t.Fatal("obsolete boolean lane key accepted")
	}
	if err := CheckAppliedLanes("notice,brokerwake", OptionalString{Value: "brokerwake,notice", Present: true}, OptionalString{Value: "notice,brokerwake,list", Present: true}); err != nil {
		t.Fatal(err)
	}
	if err := CheckAppliedLanes("notice,brokerwake", OptionalString{Value: "notice", Present: true}, OptionalString{Value: "notice,brokerwake", Present: true}); err == nil {
		t.Fatal("missing envoy-cluster lane accepted")
	}
	if err := CheckAppliedLanes("notice,brokerwake", OptionalString{Value: "notice,brokerwake", Present: true}, OptionalString{}); err == nil {
		t.Fatal("missing dispatch lanes-applied accepted")
	}
	if err := CheckAppliedLanes("notice", OptionalString{Value: "notice", Present: true}, OptionalString{Value: "on", Present: true}); err == nil {
		t.Fatal("obsolete boolean dispatch lanes-applied accepted")
	}
}
