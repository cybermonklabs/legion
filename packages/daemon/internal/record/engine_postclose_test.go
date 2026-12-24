package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestA1CloseLeasesOnlyEffectsForRetainedClaims(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, writer string
		checked      bool
	}{
		{name: "checked close", writer: "daemon", checked: true},
		{name: "person close", writer: "person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, records := migratedStore(t), NewStore()
			now := time.Now().UTC().Truncate(time.Microsecond)
			const key = "LEGION-208"
			const generation = 1
			const architect claim.Token = "legion-legion-legion-208-architect"
			const retro claim.Token = "legion-legion-legion-208-implementer-2"
			const worker claim.Token = "legion-legion-legion-208-implementer"
			const writeID = "00000000-0000-4000-8000-000000000201"
			issue := issueFixture(key)
			issue.Parent, issue.Generation, issue.LastDispatchSeq, issue.Phase = nil, generation, 3, phase.Verifying
			issue.Status = "testing"

			inTx(t, st, func(tx pgx.Tx) {
				projected := EngineIssue{IssueKey: key, Project: issue.Project, Status: issue.Status, RunEpoch: 1,
					Revision: 3, Mode: "a1", ModeEpoch: 1, Legion: true, AppliedEventSeq: 3}
				_, err := PutEngineIssue(ctx, tx, projected)
				must(t, err)
				must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: phase.Verifying}))
				for _, c := range []supervise.Claim{
					{Token: architect, Role: claim.RoleArchitect, Session: "architect-session"},
					{Token: retro, Role: claim.RoleImplementer, Session: "retro-session"},
					{Token: worker, Role: claim.RoleImplementer, Session: "worker-session"},
				} {
					c.Project, c.Tree, c.Issue = "legion", key, key
					c.Generation, c.ServingGeneration, c.State = generation, generation, supervise.StateWorking
					must(t, st.PutClaimTx(ctx, tx, c))
				}
				must(t, records.MarkRunStarted(ctx, tx, key, generation, key, now.Add(-time.Hour), true))
				must(t, records.MarkRetroStarted(ctx, tx, key, generation, now.Add(-time.Minute)))
				runTask(t, tx, key, generation, "default")
				_, err = tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key)
					values ($1, $2, 'default', 2, 'implementer', 'implementation', '')`, key, generation)
				must(t, err)

				var effects []postCloseEffect
				enqueue := func(payload OutboxPayload) int64 {
					t.Helper()
					row, err := NewOutboxRow(key, payload, now)
					must(t, err)
					id, err := records.EnqueueID(ctx, tx, row)
					must(t, err)
					return id
				}
				owe := func(target string, payload OutboxPayload, keep bool) {
					effects = append(effects, postCloseEffect{id: enqueue(payload), kind: payload.OutboxKind(), target: target, keep: keep})
				}
				for _, target := range []struct {
					name            string
					token           claim.Token
					role            claim.Role
					session, waitID string
					place           StepPlace
					keep            bool
				}{
					{name: "open retro", token: retro, role: claim.RoleImplementer, session: "retro-session",
						waitID: "00000000-0000-4000-8000-000000000202", place: StepPlace{Task: "default", Kind: "retro"}, keep: tc.checked},
					{name: "stopped worker", token: worker, role: claim.RoleImplementer, session: "worker-session",
						waitID: "00000000-0000-4000-8000-000000000203", place: StepPlace{Task: "default", Kind: "step", Place: 2}},
					{name: "lingering architect", token: architect, role: claim.RoleArchitect, session: "architect-session", keep: tc.checked},
				} {
					owe(target.name, RoleMessage{Role: string(target.token), Body: "The next finding is ready."}, target.keep)
					owe(target.name, AgentMessage{Role: target.role, Claim: target.token, Session: target.session, Text: "The next finding is ready."}, target.keep)
					owe(target.name, UpdateAsk{Role: target.role, Claim: target.token, Round: "update-1", Text: "The project requested an update."}, target.keep)
					owe(target.name, Notice{Kind: CoreObligationOwnerNotice, Claim: target.token, Reason: "An obligation is still open.",
						Obligation: &ObligationRef{Kind: "step", Subject: key + "/default/1/implementer/1", Episode: 1}}, target.keep)
					if target.role == claim.RoleArchitect {
						continue
					}
					run := start(t, tx, key, target.place, target.token, now.Add(-time.Minute))
					if run.Role != target.role {
						t.Fatalf("the wait's run for %s has role %q, want %q", target.name, run.Role, target.role)
					}
					must(t, records.PutRunWait(ctx, tx, run.Ref, target.token, RunWait{ID: target.waitID, WaitingOn: "the next finding",
						WakeAt: now, DeclaredAt: now.Add(-time.Minute), Session: target.session}))
					owe(target.name, WaitDue{ID: target.waitID, Claim: target.token}, target.keep)
					owe(target.name, HookPrompt{Hook: "another-return", Role: target.role, Claim: target.token,
						From: phase.Reviewing, To: phase.Implementing, Count: 1, Prompt: "Read the finding."}, target.keep)
					owe(target.name, CapPrompt{Role: target.role, Claim: target.token, Body: "Send the finding."}, target.keep)
					owe(target.name, PhaseEnded{Role: target.role, Claim: target.token, From: phase.Retro,
						To: phase.AwaitingChildren, Reason: "A child is open."}, target.keep)
				}
				owe("architect notified about the stopped worker", Notice{Kind: "worker-stalled", Role: claim.RoleImplementer,
					Reason: "The implementer stalled."}, tc.checked)
				owe("root architect notified of its base merge", Notice{Kind: PRMergedIntoBaseNotice, Role: claim.RoleArchitect,
					Reason: "A pull request merged into the root branch."}, tc.checked)
				owe("controller alert", ControllerNotice{Kind: CoreObligationAlertNotice, Reason: "An obligation is still open.",
					Obligation: &ObligationRef{Kind: "step", Subject: key + "/default/1/implementer/1", Episode: 1}}, true)
				probePostCloseEffects(t, tx, records, key, issue.Project, now, effects, "before close", false)

				if tc.checked {
					closeWrite := CloseStatusWrite("done", issue.Status, "", generation)
					closeWrite.ClosedOnChecks = true
					id := enqueue(closeWrite)
					row, leased, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
					must(t, err)
					if !leased {
						t.Fatal("the checked close did not lease its status write")
					}
					kept, err := records.PutStatusWriteAttempt(ctx, tx, StatusWriteID{WriteID: writeID,
						Issue: key, OutboxRow: id, ReadSeq: issue.LastDispatchSeq}, row.LeaseToken)
					must(t, err)
					if !kept {
						t.Fatal("the checked close did not record its status write")
					}
					must(t, records.FinishOutbox(ctx, tx, id, row.LeaseToken))
				}
				lingerUntil := now.Add(time.Hour)
				if tc.checked {
					issue.ClosedOnChecksAt = &now
				}
				issue.Status, issue.Phase, issue.LingerUntil = "done", phase.Done, &lingerUntil
				must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: phase.Done}))
				must(t, records.OpenRetroAfterClose(ctx, tx, key, generation, key, now, lingerUntil, retro, 1))
				projected.Status, projected.RunEpoch, projected.Revision, projected.AppliedEventSeq = "done", 2, 4, 4
				_, err = PutEngineIssue(ctx, tx, projected)
				must(t, err)
				fact := &engineevent.IssueStatusChangedEngine{IssueKey: key, Project: issue.Project, Mode: "a1",
					RunEpoch: 2, Revision: 4, EventSeq: 4}
				fact.Payload.OldStatus, fact.Payload.NewStatus = "testing", "done"
				fact.Payload.WriterKind, fact.Payload.Reason, fact.Payload.PreviousRunEpoch = tc.writer, "close", 1
				if tc.checked {
					fact.Payload.RequestID = new(writeID)
				}
				must(t, ObserveA1Close(ctx, tx, fact))
				var marked bool
				must(t, tx.QueryRow(ctx, `select coalesce(a1_close_epoch = run_epoch, false) from engine_issues where issue_key = $1`,
					key).Scan(&marked))
				if marked != tc.checked {
					t.Fatalf("epoch 2 is marked as a checked close = %t, want %t", marked, tc.checked)
				}

				probePostCloseEffects(t, tx, records, key, issue.Project, now, effects, "after close", true)
				must(t, RetireEngineRuns(ctx, tx, records, issue.Project, key, now))
				for _, effect := range effects {
					var exists bool
					must(t, tx.QueryRow(ctx, `select exists (select 1 from outbox where id = $1)`, effect.id).Scan(&exists))
					if exists != effect.keep {
						t.Errorf("after retiring the run, %s to %s remains queued = %t, want %t", effect.kind, effect.target, exists, effect.keep)
					}
				}
				probePostCloseEffects(t, tx, records, key, issue.Project, now, effects, "after retirement", true)
			})
		})
	}
}

type postCloseEffect struct {
	id     int64
	kind   OutboxKind
	target string
	keep   bool
}

func probePostCloseEffects(t *testing.T, tx pgx.Tx, records *Postgres, issue, project string, at time.Time, effects []postCloseEffect, when string, closed bool) {
	t.Helper()
	ctx := t.Context()
	due, err := records.DueRows(ctx, tx, project, issue, nil, at)
	must(t, err)
	listed := make(map[int64]bool, len(due))
	for _, row := range due {
		listed[row.ID] = true
	}
	for _, effect := range effects {
		want := !closed || effect.keep
		if got := listed[effect.id]; got != want {
			t.Errorf("%s: %s to %s listed = %t, want %t", when, effect.kind, effect.target, got, want)
		}
		probe, err := tx.Begin(ctx)
		must(t, err)
		row, leased, err := records.ClaimRow(ctx, probe, effect.id, at, time.Minute)
		must(t, probe.Rollback(ctx))
		must(t, err)
		if leased != want || leased && (row.ID != effect.id || row.LeaseToken == "") {
			t.Errorf("%s: %s to %s leased = %t (row %d), want leased=%t for row %d", when, effect.kind, effect.target, leased, row.ID, want, effect.id)
		}
	}
}
