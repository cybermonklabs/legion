package heldinputs

import (
	"context"
	"net/http"
	"strings"
	"testing"

	contract "github.com/sjawhar/envoy/heldinputs"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func laneFixture(t *testing.T) (*apiFixture, Loader) {
	t.Helper()
	fixture, loader := loaderFixture(t)
	fixture.report.Data["lanes"] = "notice,brokerwake"
	fixture.report.Data["lanes-applied"] = "brokerwake,notice"
	fixture.report.Data["ENVOY_NATIVE_SENDS"] = "dispatch/envoy-native-sends"
	fixture.native = &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "envoy-native-sends", Namespace: "dispatch", UID: "native-uid", ResourceVersion: "5"},
		Data:       map[string]string{"lanes-applied": "notice,brokerwake", "state": "ignored"},
	}
	return fixture, loader
}

func TestLoaderMatchesCommittedWholeLaneOperandAndProvesAppliedLanesPreClaim(t *testing.T) {
	for _, operand := range []string{"notice,brokerwake", "brokerwake,notice", "notice"} {
		t.Run(operand, func(t *testing.T) {
			fixture, loader := laneFixture(t)
			args := []string{"streams", "update", "--lanes", operand}
			fixture.job.Spec.Template.Spec.Containers[0].Args = args
			prepared, err := loader.LoadNew(context.Background(), contract.StreamsUpdateLanes, args)
			if operand != "notice,brokerwake" {
				if err == nil {
					t.Fatal("noncommitted lane operand accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if prepared.Inputs().Values["lanes"] != "notice,brokerwake" || prepared.Inputs().Values["ENVOY_NATIVE_SENDS"] != "dispatch/envoy-native-sends" {
				t.Fatal(prepared.Inputs())
			}
			for _, call := range fixture.reads {
				if !strings.HasPrefix(call, "GET ") {
					t.Fatal("preclaim loading changed a resource", fixture.reads)
				}
			}
			claimed, err := prepared.Claim(context.Background(), "lane-hold", testClaim(loader.Client))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := claimed.Snapshot("lane-hold", 9); err != nil {
				t.Fatal(err)
			}
		})
	}
	fixture, loader := loaderFixture(t)
	fixture.job.Spec.Template.Spec.Containers[0].Args = []string{"streams", "update"}
	if _, err := loader.LoadNew(context.Background(), contract.StreamsUpdate, []string{"streams", "update"}); err != nil {
		t.Fatal("plain update needs no lane key or native-sends address", err)
	}
	for _, call := range fixture.reads {
		if strings.Contains(call, "envoy-native-sends") {
			t.Fatal("plain streams update read envoy-native-sends", fixture.reads)
		}
	}
}

func TestLoaderRefusesMissingAppliedLanesPreClaimNamingProgramAndLane(t *testing.T) {
	args := []string{"streams", "update", "--lanes", "notice,brokerwake"}
	for _, tc := range []struct {
		name        string
		wantProgram string
		wantLane    string
		mutate      func(*apiFixture)
	}{
		{name: "missing-native-sends-address", wantProgram: "dispatch", wantLane: "notice", mutate: func(f *apiFixture) { delete(f.report.Data, "ENVOY_NATIVE_SENDS") }},
		{name: "malformed-native-sends-address", wantProgram: "envoy-cluster", wantLane: "notice", mutate: func(f *apiFixture) { f.report.Data["ENVOY_NATIVE_SENDS"] = "invalid" }},
		{name: "missing-native-sends-object", wantProgram: "dispatch", wantLane: "notice", mutate: func(f *apiFixture) { f.native = nil }},
		{name: "refused-native-sends-read", wantProgram: "dispatch", wantLane: "notice", mutate: func(f *apiFixture) { f.nativeStatus = http.StatusForbidden }},
		{name: "missing-dispatch-lanes-applied-even-with-state", wantProgram: "dispatch", wantLane: "notice", mutate: func(f *apiFixture) {
			delete(f.native.Data, "lanes-applied")
			f.native.Data["state"] = "on"
		}},
		{name: "malformed-dispatch-lanes-applied", wantProgram: "dispatch", wantLane: "notice", mutate: func(f *apiFixture) { f.native.Data["lanes-applied"] = "on" }},
		{name: "empty-dispatch-lanes-applied", wantProgram: "dispatch", wantLane: "notice", mutate: func(f *apiFixture) { f.native.Data["lanes-applied"] = "" }},
		{name: "dispatch-missing-one-lane", wantProgram: "dispatch", wantLane: "brokerwake", mutate: func(f *apiFixture) { f.native.Data["lanes-applied"] = "notice" }},
		{name: "missing-deploy-object", wantProgram: "envoy-cluster", wantLane: "notice", mutate: func(f *apiFixture) { f.report = nil }},
		{name: "refused-deploy-read", wantProgram: "envoy-cluster", wantLane: "notice", mutate: func(f *apiFixture) { f.deployStatus = http.StatusForbidden }},
		{name: "missing-deploy-uid", wantProgram: "envoy-cluster", wantLane: "notice", mutate: func(f *apiFixture) { f.report.UID = "" }},
		{name: "missing-deploy-resource-version", wantProgram: "envoy-cluster", wantLane: "notice", mutate: func(f *apiFixture) { f.report.ResourceVersion = "" }},
		{name: "missing-deploy-lanes-applied", wantProgram: "envoy-cluster", wantLane: "notice", mutate: func(f *apiFixture) { delete(f.report.Data, "lanes-applied") }},
		{name: "malformed-deploy-lanes-applied", wantProgram: "envoy-cluster", wantLane: "notice", mutate: func(f *apiFixture) { f.report.Data["lanes-applied"] = "on" }},
		{name: "empty-deploy-lanes-applied", wantProgram: "envoy-cluster", wantLane: "notice", mutate: func(f *apiFixture) { f.report.Data["lanes-applied"] = "" }},
		{name: "deploy-missing-one-lane", wantProgram: "envoy-cluster", wantLane: "brokerwake", mutate: func(f *apiFixture) { f.report.Data["lanes-applied"] = "notice" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, loader := laneFixture(t)
			fixture.job.Spec.Template.Spec.Containers[0].Args = args
			tc.mutate(fixture)
			prepared, err := loader.LoadNew(context.Background(), contract.StreamsUpdateLanes, args)
			if err == nil || prepared != nil {
				t.Fatal("streams update --lanes proceeded without complete applied-lane proof")
			}
			if !strings.Contains(err.Error(), tc.wantProgram) || !strings.Contains(err.Error(), tc.wantLane) {
				t.Fatalf("refusal %q must name program %q and lane %q", err.Error(), tc.wantProgram, tc.wantLane)
			}
			wantFirst := "GET /api/v1/namespaces/hub/configmaps/envoy-topology-report"
			if len(fixture.reads) < 3 || fixture.reads[0] != wantFirst ||
				fixture.reads[1] != "GET /api/v1/namespaces/hub/configmaps/envoy-administrator-run" ||
				fixture.reads[2] != "GET /api/v1/namespaces/hub/configmaps/envoy-deploy-report" {
				t.Fatal("lane refusal changed the preclaim read order", fixture.reads)
			}
			for _, call := range fixture.reads {
				if !strings.HasPrefix(call, "GET ") {
					t.Fatal("refused run changed a resource", fixture.reads)
				}
			}
			if fixture.claim.Data["hold"] != "" || fixture.claim.Data["runner"] != "" {
				t.Fatal("refused run claimed a hold", fixture.claim.Data)
			}
		})
	}
}
