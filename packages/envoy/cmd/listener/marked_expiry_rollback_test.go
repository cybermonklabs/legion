//go:build testhooks && dispatch_pre_marker

package main

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const preMarkerDispatchRevision = "ae28e8c508a43e6d688dfbfbcb36b464e404d574"

func preMarkerDispatchBinary(t *testing.T) string {
	t.Helper()
	path := os.Getenv("DISPATCH_PRE_MARKER_BINARY")
	if !filepath.IsAbs(path) {
		t.Fatal("DISPATCH_PRE_MARKER_BINARY must name the exact pre-marker Dispatch executable by absolute path")
	}
	build, err := buildinfo.ReadFile(path)
	if err != nil {
		t.Fatalf("read the pre-marker executable's build info: %v", err)
	}
	var revision, modified string
	for _, setting := range build.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value
		}
	}
	if revision != preMarkerDispatchRevision || modified != "false" {
		t.Fatalf("Dispatch executable revision %q (modified=%q), want clean %s", revision, modified, preMarkerDispatchRevision)
	}
	return path
}

func (r *markedExpiryTestRig) startPreMarkerDispatch(path string) *cmdtest.Process {
	r.t.Helper()
	home := r.t.TempDir()
	port := cmdtest.HoldPort(r.t)
	cmd := exec.Command(path)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + r.database.Pool.Config().ConnString(), "NATS_URLS=" + r.uri,
		"DISPATCH_WEB_DIST=" + home, "DISPATCH_AGENT_TOKEN=expiry-test-token",
		"DISPATCH_IDENTITY=header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_ROLES=worker", "GOMAXPROCS=2",
	}
	port.Pass(cmd, "DISPATCH_LISTEN_FD")
	process := cmdtest.Start(r.t, "pre-marker Dispatch", cmd)
	process.WaitForOutput(r.t, `msg="dispatch outbox: took the publisher hold"`)
	r.requirePreMarkerLease(process)
	return process
}

func (r *markedExpiryTestRig) requirePreMarkerLease(process *cmdtest.Process) {
	r.t.Helper()
	var token string
	if err := r.database.Pool.QueryRow(r.ctx, `select token from duty_holds
		where name = 'dispatch-outbox' and expires_at > now()`).Scan(&token); err != nil {
		r.t.Fatalf("read the running publisher lease: %v\n%s", err, process.Output.String())
	}
	if suffix := fmt.Sprintf("/%d", process.Cmd.Process.Pid); !strings.HasSuffix(token, suffix) {
		r.t.Fatalf("live publisher lease token %q does not name the pre-marker worker process %d", token, process.Cmd.Process.Pid)
	}
	r.t.Logf("pre-marker Dispatch process %d holds dispatch-outbox", process.Cmd.Process.Pid)
}

func (r *markedExpiryTestRig) ordinaryRows(event int64) int {
	r.t.Helper()
	var count int
	if err := r.database.Pool.QueryRow(r.ctx, `select count(*) from outbox_role_copy_expiries where event_id = $1`, event).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

func TestPreMarkerWorkerHoldingTheLeaseCannotConsumeAMarkedExpiry(t *testing.T) {
	path := preMarkerDispatchBinary(t)
	rig := newMarkedExpiryTestRig(t)
	old := rig.startPreMarkerDispatch(path)
	marked, original := rig.park("marked-expiry-during-rollout")
	plain, sequence := rig.ordinaryExpiry("control-during-rollout")
	rig.waitOrdinary(plain, sequence)
	rig.requirePreMarkerLease(old)
	if count := rig.ordinaryRows(marked); count != 0 {
		t.Errorf("the pre-marker worker recorded %d ordinary expiry rows for marked event %d, want zero", count, marked)
	}
	if delivered := rig.requireQueuedMarked(original); delivered != 0 {
		t.Fatalf("the marked durable delivered %d notices while the pre-marker worker held the lease, want zero", delivered)
	}
}

func TestPreMarkerWorkerRollbackCannotSettleMarkedDebt(t *testing.T) {
	path := preMarkerDispatchBinary(t)
	rig := newMarkedExpiryTestRig(t)
	const role, successor = "marked-expiry-during-rollback", "ses_marked_expiry_successor"
	event, original := rig.park(role)
	stop := rig.startMarkedOutbox()
	table := rig.recordedMarkedDebtTable()
	testwait.Eventually(t, "the compatible worker to commit one marked expiry still owed to an ordinary holder", func() bool {
		count, outcome, _ := rig.debt(table, event, original.sequence)
		return count == 1 && outcome == ""
	})
	if table == "outbox_marked_role_copy_expiries" {
		rig.waitMarkedAcks(1)
	}
	stop()
	rig.exec(`update `+table+` set next_attempt_at = to_timestamp(1) where event_id = $1 and copy_sequence = $2`, event, original.sequence)
	rig.claim(rig.listeners[0], successor, role, liveRoleActEntry)
	rig.settle(role)
	old := rig.startPreMarkerDispatch(path)
	queued, waiting := rig.park("marked-expiry-queued-during-rollback")
	plain, sequence := rig.ordinaryExpiry("control-during-rollback")
	rig.waitOrdinary(plain, sequence)
	rig.requirePreMarkerLease(old)
	count, outcome, untouched := rig.debt(table, event, original.sequence)
	if count != 1 || outcome != "" || !untouched {
		t.Errorf("rollback worker touched marked event %d's original copy %d: rows=%d outcome=%q due time unchanged=%t",
			event, original.sequence, count, outcome, untouched)
	}
	if got := rig.receivedEvent(successor, original.item.EventID); got != 0 {
		t.Errorf("rollback worker delivered %d copies of marked event %d, want zero", got, event)
	}
	if count := rig.ordinaryRows(queued); count != 0 {
		t.Errorf("rollback worker recorded %d ordinary expiry rows for queued marked event %d, want zero", count, queued)
	}
	if delivered := rig.requireQueuedMarked(waiting); delivered != 1 {
		t.Fatalf("the marked durable delivered %d notices, want only the one the compatible worker committed before rollback", delivered)
	}
	old.Terminate(t)
	old.WaitExit(t, "the rollback worker was stopped")
	if !old.Cmd.ProcessState.Success() {
		t.Fatalf("the rollback worker did not exit cleanly:\n%s", old.Output.String())
	}

	const next = "ses_marked_expiry_queued_successor"
	rig.claim(rig.listeners[0], next, "marked-expiry-queued-during-rollback", liveRoleActEntry)
	rig.settle("marked-expiry-queued-during-rollback")
	rig.startMarkedOutbox()
	for _, copy := range []struct {
		event    int64
		kept     laneCopy
		receiver string
	}{{event, original, successor}, {queued, waiting, next}} {
		testwait.Eventually(t, "the compatible worker to forward the marked copy after rollback", func() bool {
			rows, outcome, _ := rig.debt(table, copy.event, copy.kept.sequence)
			return rows == 1 && outcome == "forwarded"
		})
		if got := rig.receivedEvent(copy.receiver, copy.kept.item.EventID); got != 1 {
			t.Fatalf("the compatible worker delivered %d copies of event %d, want one to %s", got, copy.event, copy.receiver)
		}
		t.Logf("compatible worker forwarded original copy %d once to %s", copy.kept.sequence, copy.receiver)
	}
	rig.waitMarkedAcks(2)
}

func (r *markedExpiryTestRig) waitMarkedAcks(want uint64) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the broker to acknowledge %d committed marked notices", want), func() bool {
		info, err := r.client().JS().ConsumerInfo(markedExpiryTestStream, markedExpiryTestConsumer)
		return err == nil && info.AckFloor.Stream == want && info.NumPending == 0 && info.NumAckPending == 0
	})
}

func (r *markedExpiryTestRig) recordedMarkedDebtTable() string {
	r.t.Helper()
	var isolated bool
	if err := r.database.Pool.QueryRow(r.ctx, `select to_regclass('outbox_marked_role_copy_expiries') is not null`).Scan(&isolated); err != nil {
		r.t.Fatal(err)
	}
	if isolated {
		return "outbox_marked_role_copy_expiries"
	}
	return "outbox_role_copy_expiries"
}

func (r *markedExpiryTestRig) debt(table string, event int64, sequence uint64) (int, string, bool) {
	r.t.Helper()
	var count int
	var outcome string
	var untouched bool
	if err := r.database.Pool.QueryRow(r.ctx, `select count(*), coalesce(max(outcome), ''),
		coalesce(bool_and(next_attempt_at = to_timestamp(1)), false)
		from `+table+` where event_id = $1 and copy_sequence = $2`, event, sequence).
		Scan(&count, &outcome, &untouched); err != nil {
		r.t.Fatal(err)
	}
	return count, outcome, untouched
}

func (r *markedExpiryTestRig) receivedEvent(holder, event string) int {
	r.t.Helper()
	count := 0
	for _, copy := range r.envelopesOn(contracts.LegacyAgentSubject(holder)) {
		if copy.EventID == event {
			count++
		}
	}
	return count
}
