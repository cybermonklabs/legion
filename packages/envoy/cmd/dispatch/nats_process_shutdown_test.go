//go:build linux

package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

//nolint:paralleltest // real-process SIGTERM timing must fit under stopGrace without CPU contention.
func TestSIGTERMWithStalledPublisherSocketExitsCleanlyWithinStopGrace(t *testing.T) {
	testnats.RequireSocketQueues(t)
	for _, row := range []struct {
		name    string
		env     map[string]string
		stalled string
		batched bool
	}{
		{name: "one publish at a time", stalled: `insert into issues (key, project_key, number, title, created_by, rank, last_seq)
			select 'STOP-' || n, 'STOP', n, 'Stall ' || n, '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 4, '0'), 1
			from generate_series(2, 65) n;
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'STOP-' || n, 1, 'message.created', '{"kind":"user","id":"alice"}',
			       jsonb_build_object('id', gen_random_uuid()::text, 'issue_key', 'STOP-' || n, 'body', repeat('x', 204800)),
			       true
			from generate_series(2, 65) n`},
		{name: "one lane's fast batch", env: map[string]string{"ENVOY_MACHINE_ID": "stalled-exit"}, batched: true, stalled: `insert into issues (key, project_key, number, title, created_by, rank, last_seq)
			values ('STOP-2', 'STOP', 2, 'Stall', '{"kind":"user","id":"alice"}', 'U0002', 64);
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'STOP-2', n, 'message.created', '{"kind":"user","id":"alice"}',
			       jsonb_build_object('id', gen_random_uuid()::text, 'issue_key', 'STOP-2', 'body', repeat('x', 204800)),
			       true
			from generate_series(1, 64) n`},
	} {
		t.Run(row.name, func(t *testing.T) { //nolint:paralleltest // the timing above
			sigtermWithStalledPublisherSocket(t, row.env, row.stalled, row.batched)
		})
	}
}

func sigtermWithStalledPublisherSocket(t *testing.T, env map[string]string, stalled string, batched bool) {
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	conn, js := streamCheckBus(t, natsURL)
	envoybustest.SetStreamAllowsBatches(t, conn, batched)
	if err := envoybustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision private-projects bucket: %v", err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatalf("provision CI evidence streams: %v", err)
	}
	relay := testnats.StartBulkStallRelay(t, natsURL)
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
		Env:           env,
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

	admin := testnats.Connect(t, natsURL)
	t.Cleanup(admin.Close)
	sends, err := admin.SubscribeSync("notifications.dispatch.>")
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	frozen := relay.FreezeOnceRead(512 << 10)
	if _, err := database.Pool.Exec(ctx, stalled); err != nil {
		t.Fatalf("seed stalled outbox batch: %v", err)
	}
	testwait.Receive(t, "the relay to freeze inside the outbox's sends", frozen)
	accepted := relay.Accepted()

	remoteSuffix := fmt.Sprintf(":%04X", relayPort)
	const steadyReads = 25
	last, steady := int64(0), 0
	queued := testwait.Until(t, "Dispatch's publisher socket to be full toward the frozen relay, with a send queue that no longer grows, so that its next write blocks", func() (int64, bool) {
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
		if maxPending < 4096 || maxPending != last {
			last, steady = maxPending, 0
		}
		steady++
		return maxPending, maxPending >= 4096 && steady >= steadyReads
	})

	if now := relay.Accepted(); now != accepted {
		t.Fatalf("control: the relay accepted %d connections since it froze, want the outbox still on its frozen one", now-accepted)
	}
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
	outboxTimeouts := process.linesMatching(logLine("dispatch: NATS close timed out at exit", "client", "outbox", "bound", natsExitCloseBound.String()))
	if len(outboxTimeouts) != 1 {
		t.Errorf("outbox close timeout lines = %d, want 1:\n%s", len(outboxTimeouts), process.Output.String())
	}
	if process.loggedLine(logLine("dispatch: close the pool with the events outbox still stopping")) {
		t.Errorf("outbox did not return before exitDeadline:\n%s", process.Output.String())
	}
	if process.loggedLine(logLine(exitUnfinishedWarning)) {
		t.Errorf("the stop gave up on the work of the NATS connections, want the release of the stalled socket to end it:\n%s", process.Output.String())
	}
	released := process.logIndex(logLine("dispatch outbox: released the publisher hold", "reason", "stopping"))
	clients := []string{"publisher", "private-projects", "outbox"}
	captured := map[string][]int{}
	for i, line := range process.serverLines() {
		for _, client := range clients {
			if logLine("dispatch: capturing the NATS connection at exit", "client", client).holds(line) {
				captured[client] = append(captured[client], i)
			}
		}
	}
	for _, client := range clients {
		if len(captured[client]) != 1 {
			t.Errorf("%s capture lines = %d, want 1:\n%s", client, len(captured[client]), process.Output.String())
		}
	}
	if released < 0 {
		t.Errorf("the outbox logged no release of its publisher hold for stopping:\n%s", process.Output.String())
	}
	for _, client := range []string{"publisher", "outbox"} {
		if at := captured[client]; released >= 0 && len(at) == 1 && at[0] < released {
			t.Errorf("the %s connection was captured at log line %d, before the outbox released its publisher hold for stopping at line %d: the outbox's producing body must return before the captured Close\n%s",
				client, at[0]+1, released+1, process.Output.String())
		}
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
	if err := admin.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	heard, _, err := sends.Pending()
	if err != nil {
		t.Fatal(err)
	}
	inBatch := 0
	for range heard {
		msg, err := sends.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(msg.Reply, fastBatchReplySuffix) {
			inBatch++
		}
	}
	if (inBatch > 0) != batched {
		t.Errorf("control: %d of the %d sends that passed the relay were a fast batch's, want some %t", inBatch, heard, batched)
	}
	t.Logf("stalled publisher process shutdown: unsent_tx_queue=%d bytes, SIGTERM-to-exit=%s, exit=%d, owed_events=%d, outbox_timeout_logs=%d",
		queued, elapsed, exitCode, owed, len(outboxTimeouts))
}
