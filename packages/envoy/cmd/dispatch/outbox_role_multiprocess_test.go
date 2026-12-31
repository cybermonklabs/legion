//go:build multiprocess

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A process whose roles leave the outbox out does not depend on it. The server's grant lacks the
// inbox that ENVOY_MACHINE_ID names, so the worker process, which runs the outbox, is refused it and
// answers 503 on both probes. The api process beside it answers 200 on both, with each field of the
// reply path null, and only the worker ever connects as dispatch-outbox.
func TestAnAPIProcessIsReadyUnderAGrantWithoutTheOutboxsInbox(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const machine = "outbox-api-role"
	server, seed, _ := outboxInboxServer(t, machine, false)
	_, js := streamCheckBus(t, server.AdminURL)
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	start := func(role string) *dispatchProcess {
		return startTaggedRole(t, database, "outbox-inbox-"+role, role, dispatchOptions{
			NATSURL: server.URL(), SkipProvision: true, SigningKey: multiprocessSigningKey,
			Env: map[string]string{machineIDSetting: machine, bus.NkeySeedEnvVar: seed},
		})
	}
	health := func(process *dispatchProcess, status int) map[string]any {
		t.Helper()
		answer := process.send(t, http.MethodGet, "/healthz", "", nil)
		if answer.status != status {
			t.Fatalf("/healthz = %d %s, want %d", answer.status, answer.body, status)
		}
		var body map[string]any
		if err := json.Unmarshal(answer.body, &body); err != nil {
			t.Fatalf("decode /healthz %s: %v", answer.body, err)
		}
		return body
	}
	outboxConnections := func() int {
		count := 0
		for _, connection := range server.Connections(t) {
			if connection.Name == "dispatch-outbox" {
				count++
			}
		}
		return count
	}
	requireAPIReady := func(process *dispatchProcess) {
		t.Helper()
		waitReadyz(t, process)
		body := health(process, http.StatusOK)
		if body["nats"] != true {
			t.Fatalf("the api process's /healthz reads %v, want nats true", body)
		}
		for _, field := range []string{"outbox_nats", "outbox_inbox", "outbox_inbox_refused", "outbox_one_at_a_time"} {
			if value, held := body[field]; !held || value != nil {
				t.Fatalf("the api process's /healthz holds %s = %v (present %t), want null", field, value, held)
			}
		}
	}

	api := start("api")
	requireAPIReady(api)
	if count := outboxConnections(); count != 0 {
		t.Fatalf("the api process connected %d times as dispatch-outbox, want never", count)
	}
	worker := start("worker")
	waitReadyz(t, worker, "outbox_inbox")
	if body := health(worker, http.StatusServiceUnavailable); body["outbox_inbox"] != "refused" {
		t.Fatalf("control: the worker process's /healthz reads %v, want outbox_inbox refused", body)
	}
	if outboxConnections() == 0 {
		t.Fatal("control: the worker process never connected as dispatch-outbox")
	}
	requireAPIReady(api)
}
