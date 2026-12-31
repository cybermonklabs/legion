//go:build multiprocess

package main

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAProcessOfEachRoleRegistersThatItChecksTheFence: a process of api alone, of rooms alone and
// of worker alone each registers the fence protocol with its row of server_processes, so FENCEA's
// daemon raises its fence to 1 beside the three. The control: with the worker's fence row deleted,
// the raise to 2 answers 503 FENCE_NOT_CHECKED naming that process, and the fence stays at 1.
//
//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestAProcessOfEachRoleRegistersThatItChecksTheFence(t *testing.T) {
	served := newServedFence(t, storetest.Open(t))
	roles := []string{"api", "rooms", "worker"}
	dispatchSlots.reserve(t, len(roles))
	started := map[string]*dispatchProcess{}
	for _, role := range roles {
		options := dispatchOptions{SigningKey: multiprocessSigningKey}
		if role == "api" {
			options.Env = served.settings(t)
		}
		started[role] = startTaggedRole(t, served.database, "fence-"+role, role, options)
	}
	instances := map[string]string{}
	for role, process := range started {
		process.waitHealthy(t)
		instances[role] = roleRegistryInstance(t, served.database, process)
	}
	served.process = started["api"]
	served.process.createProject(t, servedFenceA, "Fence across the roles")

	ctx := testwait.Context(t)
	rows, err := served.database.Pool.Query(ctx, `select instance::text, fence_protocol from server_process_fence_protocols`)
	if err != nil {
		t.Fatalf("read the registered fence protocols: %v", err)
	}
	protocols := map[string]int{}
	for rows.Next() {
		var instance string
		var protocol int
		if err := rows.Scan(&instance, &protocol); err != nil {
			t.Fatalf("read a registered fence protocol: %v", err)
		}
		protocols[instance] = protocol
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the registered fence protocols: %v", err)
	}
	want := map[string]int{}
	for _, instance := range instances {
		want[instance] = processes.FenceProtocol
	}
	if !maps.Equal(protocols, want) {
		t.Fatalf("the processes %v registered the fence protocols %v, want %v", instances, protocols, want)
	}
	served.raise(t, servedFenceA, 1)

	if _, err := served.database.Pool.Exec(ctx, `delete from server_process_fence_protocols where instance = $1`, instances["worker"]); err != nil {
		t.Fatalf("delete the worker's fence protocol: %v", err)
	}
	answer := served.daemonWrite(t, servedFenceA, http.MethodPut, "/api/v2/projects/"+servedFenceA+"/legion/fence", "", nil, encodedBody(t, map[string]any{"epoch": 2}))
	if answer.status != http.StatusServiceUnavailable || answer.code() != contracts.FenceNotCheckedCode || !strings.Contains(string(answer.body), instances["worker"]) {
		t.Errorf("the raise to 2 beside a worker with no fence protocol answered %s, want 503 %s naming %s", answer, contracts.FenceNotCheckedCode, instances["worker"])
	}
	for _, role := range slices.DeleteFunc(slices.Clone(roles), func(role string) bool { return role == "worker" }) {
		if strings.Contains(string(answer.body), instances[role]) {
			t.Errorf("the refusal names the %s process, which registered the fence protocol: %s", role, answer)
		}
	}
	var epoch int64
	if err := served.database.Pool.QueryRow(ctx, `select epoch from legion_fences where project_key = $1`, servedFenceA).Scan(&epoch); err != nil || epoch != 1 {
		t.Errorf("after the refused raise the fence of %s stands at %d (%v), want 1", servedFenceA, epoch, err)
	}
}
