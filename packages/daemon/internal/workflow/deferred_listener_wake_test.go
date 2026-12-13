package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// deferredWakeRows is every listener_wake_apply row of the outbox, oldest first.
func deferredWakeRows(t *testing.T, pool *pgxpool.Pool) []record.OutboxRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox
		where kind = 'listener_wake_apply' order by id`)
	if err != nil {
		t.Fatalf("read the deferred listener wakes: %v", err)
	}
	defer rows.Close()
	var deferred []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("read a deferred listener wake: %v", err)
		}
		deferred = append(deferred, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the deferred listener wakes: %v", err)
	}
	return deferred
}

// acceptedDuringRelease applies the listener's report while its claim is in a release and
// answers the one deferred row the acceptance committed beside the report's processed mark.
func acceptedDuringRelease(t *testing.T, rig wakeRig, id string, fact intake.ListenerWake) record.OutboxRow {
	t.Helper()
	if err := applyWake(rig, id, fact); err != nil {
		t.Fatalf("applying the wake during the release = %v, want it accepted", err)
	}
	if !processedEvent(t, rig.pool, id) {
		t.Fatalf("the accepted report %s is not recorded as applied", id)
	}
	rows := deferredWakeRows(t, rig.pool)
	if len(rows) == 0 {
		t.Fatal("the accepted report left no deferred listener wake")
	}
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none while the release stands", starts)
	}
	if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
		t.Fatalf("pod resumes = %v, want none while the release stands", resumes)
	}
	return rows[len(rows)-1]
}

// deferredWakeFact is the fact the outbox's executor applies for row, under its stable id.
func deferredWakeFact(t *testing.T, row record.OutboxRow) (string, intake.DeferredListenerWake) {
	t.Helper()
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode deferred listener wake %d: %v", row.ID, err)
	}
	wake, ok := payload.(record.ListenerWakeApply)
	if !ok {
		t.Fatalf("row %d decodes to %T, want a deferred listener wake", row.ID, payload)
	}
	return fmt.Sprintf("listener-wake:%s:%d", row.Issue, row.ID), intake.DeferredListenerWake{Issue: row.Issue, Wake: wake}
}

// applyDeferredWake applies row's fact as the outbox's executor does and finishes the row once its
// fact commits. A wait leaves the row queued.
func applyDeferredWake(t *testing.T, rig wakeRig, row record.OutboxRow) error {
	t.Helper()
	id, fact := deferredWakeFact(t, row)
	if _, err := intake.ApplyFact(context.Background(), rig.pool, "outbox", id, fact, rig.engine, admissionStub{}); err != nil {
		return err
	}
	if _, err := rig.pool.Exec(context.Background(), `delete from outbox where id = $1`, row.ID); err != nil {
		t.Fatalf("finish deferred listener wake %d: %v", row.ID, err)
	}
	return nil
}

// messageMarked is whether the claim of role holds a message mark.
func messageMarked(t *testing.T, pool *pgxpool.Pool, role claim.Role) bool {
	t.Helper()
	var marked bool
	if err := pool.QueryRow(context.Background(), `select message_mark_at is not null from claims where token = $1`,
		string(wakeToken(t, role))).Scan(&marked); err != nil {
		t.Fatalf("read the %s claim's message mark: %v", role, err)
	}
	return marked
}

func TestAListenerWakeInAReleaseCommitsItsAcceptanceAndDefersItsMessageMark(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	st := releaseStore(t, rig.pool)
	setClaimState(t, rig.pool, claim.RoleImplementer, "idle", "")
	markRelease(t, st)
	fact := intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer", At: wakeAt, Report: "durable-report"}
	row := acceptedDuringRelease(t, rig, "durable-report", fact)
	if err := applyWake(rig, "durable-report", fact); err != nil {
		t.Fatalf("the duplicate delivery = %v, want it acknowledged", err)
	}
	if rows := deferredWakeRows(t, rig.pool); len(rows) != 1 || rows[0].ID != row.ID {
		t.Fatalf("deferred rows after a duplicate = %+v, want the first acceptance alone", rows)
	}
	if messageMarked(t, rig.pool, claim.RoleImplementer) {
		t.Fatal("the acceptance marked the claim's message, want the mark deferred with the wake")
	}
	_, deferred := deferredWakeFact(t, row)
	if deferred.Wake.Claim != wakeToken(t, claim.RoleImplementer) || deferred.Wake.Role != claim.RoleImplementer ||
		deferred.Wake.Tree != "LEGION-208" || deferred.Wake.Generation != wakeIssueGeneration || deferred.Wake.Session != "session-implementer" ||
		deferred.Wake.Release == 0 || deferred.Wake.MarkedAt.IsZero() || deferred.Wake.Report != "durable-report" ||
		deferred.Wake.Kind != pods.WakeAgentMessage || deferred.Wake.Detail != "session-implementer" || !deferred.Wake.At.Equal(wakeAt) {
		t.Fatalf("deferred wake = %+v, want the resolved target, its run and release, and the original report", deferred.Wake)
	}
}

// Each deferred wake reads its target again inside its own fact and acts only where the run, the
// recipient and the release still allow it.
func TestADeferredListenerWakeTakesEffectOnceWithinItsFences(t *testing.T) {
	t.Parallel()
	agent := intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer", At: wakeAt, Report: "report-agent"}
	for _, tc := range []struct {
		name string
		// between runs after the acceptance, with the release ended as the claim's record says.
		between func(t *testing.T, rig wakeRig, st *store.Store, boundary int64)
		starts  int
		resumes int
		marked  bool
		line    string
	}{
		{name: "the release completes", between: recordedReleased, starts: 1, resumes: 1, marked: true},
		{name: "a newer run", starts: 0, line: "wake: a deferred listener wake is stale and finishes with no effect",
			between: func(t *testing.T, rig wakeRig, st *store.Store, boundary int64) {
				recordedReleased(t, rig, st, boundary)
				if _, err := rig.pool.Exec(context.Background(), `update issues set generation = generation + 1 where key = 'LEGION-208'`); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a replaced session", starts: 0, line: "wake: a deferred listener wake is stale and finishes with no effect",
			between: func(t *testing.T, rig wakeRig, st *store.Store, boundary int64) {
				recordedReleased(t, rig, st, boundary)
				if _, err := rig.pool.Exec(context.Background(), `update claims set session = 'session-implementer-2' where token = $1`,
					string(wakeToken(t, claim.RoleImplementer))); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a newer stop", starts: 0, marked: true,
			between: func(t *testing.T, rig wakeRig, st *store.Store, boundary int64) {
				recordedReleased(t, rig, st, boundary)
				claimSuspendedBy(t, rig.pool, claim.RoleImplementer, "daemon")
			}},
		{name: "a cancel that queued the role's resume", starts: 1, marked: true,
			line: "wake: the role is coming back on a start already queued; this wake takes nothing",
			between: func(t *testing.T, rig wakeRig, st *store.Store, boundary int64) {
				recordedReleased(t, rig, st, boundary)
				cancelRelease(t, st)
			}},
		{name: "a cancel that left the claim live", starts: 0, marked: true,
			between: func(t *testing.T, rig wakeRig, st *store.Store, boundary int64) {
				cancelRelease(t, st)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			st := releaseStore(t, rig.pool)
			setClaimState(t, rig.pool, claim.RoleImplementer, "idle", "")
			boundary := markRelease(t, st)
			row := acceptedDuringRelease(t, rig, "wake", agent)
			tc.between(t, rig, st, boundary)
			for range 2 {
				id, fact := deferredWakeFact(t, row)
				if _, err := intake.ApplyFact(context.Background(), rig.pool, "outbox", id, fact, rig.engine, admissionStub{}); err != nil {
					t.Fatalf("apply the deferred wake: %v", err)
				}
			}
			if starts, resumes := wakeStarts(t, rig.pool), wakeResumes(t, rig.pool); len(starts) != tc.starts || len(resumes) != tc.resumes {
				t.Fatalf("starts %+v and resumes %v, want %d and %d", starts, resumes, tc.starts, tc.resumes)
			}
			if got := messageMarked(t, rig.pool, claim.RoleImplementer); got != tc.marked {
				t.Fatalf("message marked = %t, want %t", got, tc.marked)
			}
			if tc.line != "" && len(loggedLines(rig, "INFO", tc.line)) != 1 {
				t.Fatalf("INFO lines %q = %q, want one; log:\n%s", tc.line, loggedLines(rig, "INFO", tc.line), rig.logged.String())
			}
		})
	}

	t.Run("the release outlasts the report's bound", func(t *testing.T) {
		rig := newWakeRig(t)
		st := releaseStore(t, rig.pool)
		setClaimState(t, rig.pool, claim.RoleImplementer, "idle", "")
		markRelease(t, st)
		row := acceptedDuringRelease(t, rig, "wake", agent)
		var later *intake.RetryLater
		if err := applyDeferredWake(t, rig, row); !errors.As(err, &later) || later.After != 30*time.Second ||
			!strings.Contains(later.Error(), "the agent_message wake for session-implementer finds") {
			t.Fatalf("the deferred wake inside the bound = %v, want a 30s wait that names the wake", err)
		}
		rig.clock.now = wakeAt.Add(WakeHeldForRelease)
		if err := applyDeferredWake(t, rig, row); err != nil {
			t.Fatalf("the deferred wake at the bound = %v, want it dropped", err)
		}
		const dropped = "wake: a wake that came during a release was dropped: the release did not end within 15 minutes of the report"
		if lines := loggedLines(rig, "WARN", dropped); len(lines) != 1 || !strings.Contains(lines[0], "issue=LEGION-208") {
			t.Fatalf("WARN lines %q = %q, want one naming LEGION-208", dropped, lines)
		}
		if starts := wakeStarts(t, rig.pool); len(starts) != 0 || !messageMarked(t, rig.pool, claim.RoleImplementer) {
			t.Fatalf("starts = %+v and message marked = %t, want no start and the message marked", starts, messageMarked(t, rig.pool, claim.RoleImplementer))
		}
	})

	t.Run("a later report joins the claim's backlog", func(t *testing.T) {
		rig := newWakeRig(t)
		st := releaseStore(t, rig.pool)
		setClaimState(t, rig.pool, claim.RoleImplementer, "idle", "")
		boundary := markRelease(t, st)
		first := acceptedDuringRelease(t, rig, "wake-1", agent)
		recordedReleased(t, rig, st, boundary)
		second := agent
		second.Report = "wake-2"
		joined := acceptedDuringRelease(t, rig, "wake-2", second)
		if joined.ID <= first.ID {
			t.Fatalf("the later report's row %d, want it after the backlog's %d", joined.ID, first.ID)
		}
		_, fact := deferredWakeFact(t, joined)
		if fact.Wake.Release != 0 || !fact.Wake.MarkedAt.IsZero() {
			t.Fatalf("the joined wake names release %d at %s, want none: no release stood", fact.Wake.Release, fact.Wake.MarkedAt)
		}
		for _, row := range []record.OutboxRow{first, joined} {
			if err := applyDeferredWake(t, rig, row); err != nil {
				t.Fatalf("apply deferred wake %d: %v", row.ID, err)
			}
		}
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeAgentMessage, "session-implementer")
	})

	t.Run("a newer release of the same claim", func(t *testing.T) {
		rig := newWakeRig(t)
		st := releaseStore(t, rig.pool)
		setClaimState(t, rig.pool, claim.RoleImplementer, "idle", "")
		markRelease(t, st)
		row := acceptedDuringRelease(t, rig, "wake", agent)
		_, fact := deferredWakeFact(t, row)
		cancelRelease(t, st)
		boundary := markRelease(t, st)
		var newer int64
		if err := rig.pool.QueryRow(context.Background(), `select id from issue_releases where issue = 'LEGION-208'`).Scan(&newer); err != nil {
			t.Fatalf("read the newer release: %v", err)
		}
		if newer == fact.Wake.Release {
			t.Fatalf("the newer release reuses the accepted release id %d", newer)
		}
		var later *intake.RetryLater
		if err := applyDeferredWake(t, rig, row); !errors.As(err, &later) {
			t.Fatalf("the deferred wake under a newer release = %v, want a wait", err)
		}
		var standing int64
		if err := rig.pool.QueryRow(context.Background(), `select id from issue_releases where issue = 'LEGION-208'`).Scan(&standing); err != nil || standing != newer {
			t.Fatalf("the release mark after the wait = %d, %v; want the newer release %d left standing", standing, err, newer)
		}
		recordedReleased(t, rig, st, boundary)
		if err := applyDeferredWake(t, rig, row); err != nil {
			t.Fatalf("apply the deferred wake after the newer release recorded the claim: %v", err)
		}
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeAgentMessage, "session-implementer")
	})
}

// recordedReleased finishes the implementer's stop of the rig's release: the claim suspended as
// released and recorded on the mark, which still stands for the teardown.
func recordedReleased(t *testing.T, rig wakeRig, st *store.Store, boundary int64) {
	t.Helper()
	setClaimState(t, rig.pool, claim.RoleImplementer, "suspended", "released")
	if err := st.ReleaseSuspendedClaim(context.Background(), wakeProjectToken(t), "LEGION-208", wakeToken(t, claim.RoleImplementer), boundary); err != nil {
		t.Fatalf("record the claim the release suspended: %v", err)
	}
}

// cancelRelease cancels the rig's release, queueing a resume of each claim it suspended.
func cancelRelease(t *testing.T, st *store.Store) {
	t.Helper()
	resume := func(_ claim.Token, role claim.Role, run store.IssueRun, _ store.DroppedWake) (store.IdleReleaseRow, error) {
		row, err := record.NewOutboxRow("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208",
			Role: role, Generation: run.StartOf("LEGION-208", role)}, time.Now())
		if err != nil {
			return store.IdleReleaseRow{}, err
		}
		return store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload}, nil
	}
	if _, err := st.CancelIssueRelease(context.Background(), wakeProjectToken(t), "LEGION-208", resume, record.OutOfWorkflow,
		store.ReleaseCancelPause{At: time.Now()}); err != nil {
		t.Fatalf("cancel the release: %v", err)
	}
}

func TestAnExpiredListenerReportJoinsAnEarlierAcceptedReportBeforeMarking(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	st := releaseStore(t, rig.pool)
	setClaimState(t, rig.pool, claim.RoleImplementer, "idle", "")
	markRelease(t, st)
	first := intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer", At: wakeAt, Report: "first"}
	acceptedDuringRelease(t, rig, "first", first)
	later := first
	later.Report, later.At = "later", wakeAt.Add(-WakeHeldForRelease)
	acceptedDuringRelease(t, rig, "later", later)
	if rows := deferredWakeRows(t, rig.pool); len(rows) != 2 {
		t.Fatalf("deferred rows = %+v, want both reports in accepted order", rows)
	}
	if messageMarked(t, rig.pool, claim.RoleImplementer) {
		t.Fatal("the later expired report marked the message before the earlier accepted report")
	}
}
