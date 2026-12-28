//go:build linux

package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

//nolint:paralleltest // real-process SIGTERM timing must fit under stopGrace without CPU contention.
func TestSIGTERMWithStalledPublisherSocketExitsCleanlyWithinStopGrace(t *testing.T) {
	testnats.RequireSocketQueues(t)
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	_, js := streamCheckBus(t, natsURL)
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision private-projects bucket: %v", err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatalf("provision CI evidence streams: %v", err)
	}
	relay := testnats.StartStallRelay(t, natsURL)
	parsed, err := url.Parse(relay.URL())
	if err != nil {
		t.Fatal(err)
	}
	relayPort, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatal(err)
	}

	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL:       relay.URL(),
		SkipProvision: true,
	})
	process.waitHealthy(t)
	process.waitForHealth(t, 10*time.Second, "NATS publisher healthy", func(h healthBody) bool {
		return h.NATS != nil && *h.NATS
	})
	ctx := context.Background()
	testwait.Eventually(t, "the running process's outbox to acquire the publisher hold", func() bool {
		var count int
		return database.Pool.QueryRow(ctx, `select count(*) from duty_holds where name = 'dispatch-outbox'`).Scan(&count) == nil && count == 1
	})

	process.createIssue(t)
	testwait.Eventually(t, "the warm-up events to publish through NATS before freezing the relay", func() bool {
		var pending int
		return database.Pool.QueryRow(ctx, `select count(*) from events where published_at is null`).Scan(&pending) == nil && pending == 0
	})

	relay.Freeze()
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, last_seq)
		select 'STOP-' || n, 'STOP', n, 'Stall ' || n, '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 4, '0'), 1
		from generate_series(2, 65) n;
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'STOP-' || n, 1, 'message.created', '{"kind":"user","id":"alice"}',
		       jsonb_build_object('id', gen_random_uuid()::text, 'issue_key', 'STOP-' || n, 'body', repeat('x', 204800)),
		       true
		from generate_series(2, 65) n;
	`); err != nil {
		t.Fatalf("seed stalled outbox batch: %v", err)
	}

	remoteSuffix := fmt.Sprintf(":%04X", relayPort)
	queued := testwait.Until(t, "Dispatch's publisher socket to hold a stalled TCP send queue toward the frozen relay", func() (int64, bool) {
		body, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/tcp", process.Cmd.Process.Pid))
		if err != nil {
			t.Fatalf("read Dispatch's TCP send queue: %v", err)
		}
		var maxPending int64
		for _, line := range strings.Split(string(body), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 5 || !strings.HasSuffix(fields[2], remoteSuffix) {
				continue
			}
			tx, _, _ := strings.Cut(fields[4], ":")
			pending, err := strconv.ParseInt(tx, 16, 64)
			if err != nil {
				t.Fatal(err)
			}
			if pending > maxPending {
				maxPending = pending
			}
		}
		return maxPending, maxPending >= 4096
	})

	signalled := process.Terminate(t)
	kill := time.NewTimer(stopGrace)
	defer kill.Stop()
	select {
	case <-process.Exited:
	case <-kill.C:
		_ = process.Cmd.Process.Kill()
		process.WaitExit(t, "the stop-grace kill of a stalled publisher")
		t.Fatalf("stalled publisher required a kill at stopGrace=%s; unsent socket queue=%d, SIGTERM-to-exit=%s\n%s",
			stopGrace, queued, time.Since(signalled), process.Output.String())
	}

	elapsed := time.Since(signalled)
	exitCode := process.Cmd.ProcessState.ExitCode()
	if exitCode != 0 {
		t.Errorf("process exit code = %d, want 0\n%s", exitCode, process.Output.String())
	}
	if elapsed >= stopGrace {
		t.Errorf("process exit after SIGTERM = %s, want less than %s", elapsed, stopGrace)
	}
	publisherTimeouts := process.logLines(`msg="dispatch: NATS close timed out at exit"`, `client=publisher`, `bound=2s`)
	if len(publisherTimeouts) != 1 {
		t.Errorf("publisher close timeout lines = %d, want 1:\n%s", len(publisherTimeouts), process.Output.String())
	}
	if process.logged(`msg="dispatch: close the pool with the events outbox still stopping"`) {
		t.Errorf("outbox did not return before exitDeadline:\n%s", process.Output.String())
	}
	lines := slices.Collect(strings.Lines(process.Output.String()))
	released := slices.IndexFunc(lines, func(line string) bool {
		return holdsAll(line, `msg="dispatch outbox: released the publisher hold"`, `reason=stopping`)
	})
	captured := map[string][]int{}
	for i, line := range lines {
		for _, client := range []string{"publisher", "private-projects"} {
			if holdsAll(line, `msg="dispatch: capturing the NATS connection at exit"`, "client="+client) {
				captured[client] = append(captured[client], i)
			}
		}
	}
	for _, client := range []string{"publisher", "private-projects"} {
		if len(captured[client]) != 1 {
			t.Errorf("%s capture lines = %d, want 1:\n%s", client, len(captured[client]), process.Output.String())
		}
	}
	if released < 0 {
		t.Errorf("the outbox logged no release of its publisher hold for stopping:\n%s", process.Output.String())
	} else if publisher := captured["publisher"]; len(publisher) == 1 && publisher[0] < released {
		t.Errorf("the publisher's connection was captured at output line %d, before the outbox released its publisher hold for stopping at line %d: the outbox's producing body must return before the captured Close\n%s",
			publisher[0]+1, released+1, process.Output.String())
	}
	var liveProcesses, holds, owed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from server_processes`).Scan(&liveProcesses); err != nil {
		t.Fatalf("read server_processes: %v", err)
	}
	if liveProcesses != 0 {
		t.Errorf("server_processes rows after exit = %d, want 0 (deregistered before pool close)", liveProcesses)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from duty_holds where name = 'dispatch-outbox'`).Scan(&holds); err != nil {
		t.Fatalf("read duty_holds: %v", err)
	}
	if holds != 0 {
		t.Errorf("dispatch-outbox duty_holds rows after exit = %d, want 0", holds)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where published_at is null`).Scan(&owed); err != nil {
		t.Fatalf("read owed events: %v", err)
	}
	if owed == 0 {
		t.Error("owed events after stalled-publisher shutdown = 0, want unpublished events retained")
	}
	t.Logf("stalled publisher process shutdown: unsent_tx_queue=%d bytes, SIGTERM-to-exit=%s, exit=%d, owed_events=%d, publisher_timeout_logs=%d",
		queued, elapsed, exitCode, owed, len(publisherTimeouts))
}
