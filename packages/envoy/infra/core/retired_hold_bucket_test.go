package core

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestNoGrantNamesTheRetiredHoldBucket(t *testing.T) {
	t.Parallel()
	static := map[string]Permissions{
		"SessionPermissions()": SessionPermissions(),
		"DaemonPermissions()":  DaemonPermissions(),
	}
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		static["ListenerPermissions("+id+")"] = ListenerPermissions(id)
		static["ListenerHostPermissions("+id+")"] = ListenerHostPermissions(id)
		static["DispatchPermissions("+id+")"] = DispatchPermissions(id)
		static["HostPermissions("+id+")"] = HostPermissions(id)
	}
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld} {
		static["natsgrant.Operator("+string(phase)+")"] = rules(natsgrant.Operator(phase))
	}
	static["natsgrant.HoldProbe()"] = rules(natsgrant.HoldProbe())
	for name, set := range static {
		entries := slices.Concat(set.Publish.Allow, set.Publish.Deny, set.Subscribe.Allow, set.Subscribe.Deny)
		if len(entries) == 0 {
			t.Fatalf("%s holds no entry: the walk read nothing", name)
		}
		for _, entry := range entries {
			if strings.Contains(entry, "KV_envoy_maintenance") || strings.Contains(entry, "$KV.envoy_maintenance.") {
				t.Errorf("%s names the retired hold bucket in %q", name, entry)
			}
		}
	}
}
