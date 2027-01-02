package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestASpecDecisionNobodyInItsTreeHearsIsKeptForItsTreesNextArchitect(t *testing.T) {
	t.Parallel()
	carried := "a human approved LEGION-9's spec document at version 3, which opens the gate LEGION-1 carried; any READY it refused is released and any child waiting on it starts"
	for _, tc := range []struct {
		name    string
		state   supervise.ClaimState
		lingers bool
		absent  bool
	}{
		{"the close suspended the architect", supervise.StateQueued, true, false},
		{"the tree lingers before its architect's suspend ran", supervise.StateWorking, true, true},
		{"the architect's claim failed on a running tree", supervise.StateFailed, false, true},
	} {
		review := record.EventMark{Seq: 7, At: time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)}
		for _, decision := range []record.Notice{
			{Kind: "design-approved", Version: 3, Actor: "user:alice",
				Ref: "dispatch://LEGION-1/spec", Review: review, Artifact: "artifact-1"},
			{Kind: "design-changes-requested", Version: 3, Reason: "name the rollback path",
				Actor: "user:alice", Ref: "dispatch://LEGION-1/spec", Review: review,
				Artifact: "artifact-1"},
			{Kind: "carried-gate-opened", Version: 3, Reason: carried, Actor: "user:alice", Ref: "dispatch://LEGION-9/spec"},
		} {
			t.Run(tc.name+"/"+string(decision.Kind), func(t *testing.T) {
				ctx := context.Background()
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				noticeTree(t, pool, records, tc.lingers)
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				architectClaim(t, sup, "LEGION-1", tc.state)
				publisher := &holderPublisher{}
				if tc.absent {
					publisher.setAbsent(architectTopic(t, "LEGION-1"))
				}
				runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
				row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", decision, time.Now()))
				for attempt := range 2 {
					if err := runner.notice(ctx, row, decision); err != nil {
						t.Fatalf("attempt %d: %v", attempt, err)
					}
				}
				if _, delivered := publisher.snapshot(); len(delivered) != 0 {
					t.Fatalf("delivered %+v, want nothing to the architect", delivered)
				}
				kind, _ := record.SpecDecision(decision.Kind)
				if queued := controllerNoticeRows(t, pool); queued != 0 {
					t.Fatalf("%d controller notices queued, want none: the tree's next architect is told", queued)
				}
				kept := keptDecisions(t, pool, records, "LEGION-1")
				if len(kept) != 1 || kept[0].Ref != decision.Ref || kept[0].Decision != kind || kept[0].Actor != "user:alice" {
					t.Fatalf("kept %#v, want the decision kept for LEGION-1's next admission", kept)
				}
				if decision.Review.Seq != 0 && (kept[0].Seq != review.Seq || !kept[0].At.Equal(review.At)) {
					t.Fatalf("kept at %s, sequence %d; want Dispatch's mark of the review %#v, not the daemon's clock", kept[0].At, kept[0].Seq, review)
				}
			})
		}
	}

	t.Run("withdrawing an answer forgets a parked approval carried from it", func(t *testing.T) {
		const doc, ref = carriedApprovalDocument, "dispatch://LEGION-1/spec"
		ctx := t.Context()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		root := noticeTree(t, pool, records, true)
		steps := config.DesignGateRootIssues.Steps()
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps},
			quietLogger(), workflowtest.Core)
		given, restored := carryApprovalToRestoredVersion(t, pool, records, root.Key, engine)

		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, root.Key, supervise.StateQueued)
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: &holderPublisher{},
			supervisor: sup, project: "legion", gatedSteps: steps, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
		row := record.OutboxRow{Issue: root.Key, Kind: record.OutboxKindNotice}
		if err := pool.QueryRow(ctx, `select id, payload, created_at from outbox
			where issue = $1 and kind = $2 and payload->>'kind' = 'design-approved' and payload->>'version' = '3'`,
			root.Key, row.Kind).Scan(&row.ID, &row.Payload, &row.CreatedAt); err != nil {
			t.Fatalf("read the notice queued by the carried approval: %v", err)
		}
		row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatal(err)
		}
		notice := payload.(record.Notice)
		if notice.Ref != ref || notice.Review != restored {
			t.Fatalf("the approval notice = %+v, want the restored review %v on %s", notice, restored, ref)
		}
		if err := runner.notice(ctx, row, notice); err != nil {
			t.Fatal(err)
		}
		kept := keptDecisions(t, pool, records, root.Key)
		if len(kept) != 1 || kept[0].Decision != record.DecisionDesignApproved || kept[0].Version != 3 || !kept[0].At.Equal(restored.At) {
			t.Fatalf("before take-back the tree keeps %+v, want the carried approval of version 3", kept)
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			task, named, err := engine.ParkedDecisionTask(ctx, tx, root)
			if err != nil {
				return err
			}
			if named == nil || !strings.Contains(task, "design-approved") {
				t.Fatalf("the next start says %q with %+v, want the parked approval", task, named)
			}
			_, err = record.TellTakenBackOfCatchUp(ctx, tx, records, root.Key, "catch-up-of-carried-approval",
				"legion-legion-1-architect", "earlier-architect", *named, time.Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}

		root.Phase = phase.Admitted
		checkGateReport := func(wantApproval bool) {
			t.Helper()
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				start, err := workflow.ArchitectStartOf(ctx, tx, records, ghrepo.Renames{}, steps, root)
				if err != nil {
					return err
				}
				task := workflow.ArchitectStartTask(start)
				if !start.Gate.ToldOpen() || strings.Contains(task, "a person has approved") != wantApproval {
					t.Errorf("the architect's start says %q, want the gate open with standing approval %t", task, wantApproval)
				}
				catchUp, _, err := workflow.TreeCatchUp(ctx, tx, records, steps, root)
				if err != nil {
					return err
				}
				wantVersion := 0
				if wantApproval {
					wantVersion = 3
				}
				if len(catchUp.Gates) != 1 || !catchUp.Gates[0].Open || catchUp.Gates[0].Approved != wantVersion {
					t.Errorf("catch-up gates = %+v, want the open spec gate and approved version %d", catchUp.Gates, wantVersion)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		checkGateReport(true)
		takeBackCarriedApproval(t, pool, records, root.Key, engine, given, restored)
		checkGateReport(false)
		if after := keptDecisions(t, pool, records, root.Key); len(after) != 0 {
			t.Errorf("after take-back the tree keeps %+v, want the carried approval forgotten", after)
		}
		var corrected string
		if err := pool.QueryRow(ctx, `select payload->>'session' from outbox where issue = $1 and kind = $2`,
			root.Key, record.OutboxKindRoleMessage).Scan(&corrected); err != nil || corrected != "earlier-architect" {
			t.Errorf("correction to %q (read: %v), want it sent to the architect who read the carried approval", corrected, err)
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			for _, unrelated := range []record.ParkedDecision{
				{Issue: root.Key, Ref: ref, Decision: record.DecisionDesignApproved, Actor: "user:bob", Artifact: doc, Version: 3, At: restored.At},
				{Issue: root.Key, Ref: ref, Decision: record.DecisionDesignApproved, Actor: "user:alice", Artifact: doc, Version: 4, At: restored.At},
				{Issue: root.Key, Ref: ref, Decision: record.DecisionDesignApproved, Actor: "user:alice", Artifact: doc, Version: 3, At: restored.At.Add(time.Microsecond)},
			} {
				taken, err := record.KeptDecisionTakenBack(ctx, tx, records, unrelated.Mark())
				if err != nil {
					return err
				}
				if taken {
					t.Errorf("a different review also appears withdrawn: %+v", unrelated)
				}
			}
			if err := records.OweDecisionAgain(ctx, tx, kept[0]); err != nil {
				return err
			}
			task, named, err := engine.ParkedDecisionTask(ctx, tx, root)
			if named != nil || strings.Contains(task, "design-approved") {
				t.Errorf("after an unread delivery returned the withdrawn carry, the next start says %q with %+v", task, named)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if rows := keptDecisions(t, pool, records, root.Key); len(rows) != 0 {
			t.Errorf("an unread delivery re-owed the withdrawn review: %+v", rows)
		}
		if _, err := pool.Exec(ctx, `insert into parked_decisions (issue, ref, decision, actor, at, seq, artifact, version)
			values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict do nothing`,
			root.Key, ref, record.DecisionDesignApproved, "user:alice", restored.At, restored.Seq, doc, 3); err != nil {
			t.Fatalf("insert the row of a notice that passed its withdrawal check just before the take-back: %v", err)
		}
		if rows := keptDecisions(t, pool, records, root.Key); len(rows) != 1 {
			t.Fatalf("the late insert kept %+v, want the parked row in storage", rows)
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			task, named, err := engine.ParkedDecisionTask(ctx, tx, root)
			if named != nil || strings.Contains(task, "design-approved") {
				t.Errorf("after a late notice parked the withdrawn carry, the next start says %q with %+v", task, named)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if rows := keptDecisions(t, pool, records, root.Key); len(rows) != 0 {
			t.Errorf("the next start left the late withdrawn review in storage: %+v", rows)
		}
	})

	for _, tc := range []struct {
		name   string
		legacy bool
	}{
		{name: "a readmission after a later edit forgets the carried approval"},
		{name: "an older readmission with no reviewer stays owed and warns", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := noticeTree(t, pool, records, true)
			steps := config.DesignGateRootIssues.Steps()
			var logged bytes.Buffer
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps},
				slog.New(slog.NewJSONHandler(&logged, nil)), workflowtest.Core)
			given, restored := carryApprovalToRestoredVersion(t, pool, records, root.Key, engine)
			applyFact(t, pool, "dispatch", "change-version-4", intake.DispatchArtifact{Key: root.Key, ArtifactID: carriedApprovalDocument,
				Kind: intake.DispatchArtifactVersion, Version: 4, Mark: record.EventMark{Seq: 11, At: restored.At.Add(time.Hour)}}, engine)
			readmit := func(ctx context.Context, tx pgx.Tx) error {
				return admit.KeepStaleApproval(ctx, tx, records, steps, root)
			}
			if err := store.Transact(ctx, pool, readmit); err != nil {
				t.Fatal(err)
			}
			if tc.legacy {
				if _, err := pool.Exec(ctx, `update processed_events set event_id = (event_id::jsonb - 'reviewer')::text
					where source = 'kept-approval-given' and event_id::jsonb->>'issue' = $1`, root.Key); err != nil {
					t.Fatal(err)
				}
			}
			var pair record.KeptApproval
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				task, kept, err := engine.ParkedDecisionTask(ctx, tx, root)
				if err != nil {
					return err
				}
				if kept == nil || kept.Approved != 3 || kept.Latest != 4 || !strings.Contains(task, "approved version 3") {
					t.Fatalf("before take-back the readmission says %q with %+v, want the approval of v3 below v4", task, kept)
				}
				pair = kept.KeptApproval
				_, err = record.TellTakenBackOfCatchUp(ctx, tx, records, root.Key, "catch-up-with-carried-readmission-approval",
					"legion-legion-1-architect", "earlier-architect", *kept, time.Now())
				return err
			}); err != nil {
				t.Fatal(err)
			}

			takeBackCarriedApproval(t, pool, records, root.Key, engine, given, restored)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				approved, latest, err := records.ReadmittedApproval(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				if tc.legacy {
					if approved != 3 || latest != 4 || !strings.Contains(logged.String(), "a take-back could not be matched to an approval") {
						t.Errorf("legacy approval = %d/%d and take-back log %s, want v3/v4 and an unmatched warning", approved, latest, logged.String())
					}
					return nil
				}
				if approved != 0 || latest != 0 {
					t.Errorf("after take-back the readmission pair is %d/%d, want it removed", approved, latest)
				}
				if err := records.OweApprovalAgain(ctx, tx, root.Key, pair); err != nil {
					return err
				}
				task, kept, err := engine.ParkedDecisionTask(ctx, tx, root)
				if kept != nil || strings.Contains(task, "approved version 3") {
					t.Errorf("after retrying an unread catch-up the next start says %q with %+v", task, kept)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if tc.legacy {
				return
			}
			var corrected string
			if err := pool.QueryRow(ctx, `select payload->>'session' from outbox where issue = $1 and kind = $2`,
				root.Key, record.OutboxKindRoleMessage).Scan(&corrected); err != nil || corrected != "earlier-architect" {
				t.Errorf("readmission correction to %q (read: %v), want it sent to the earlier architect", corrected, err)
			}
			if err := store.Transact(ctx, pool, readmit); err != nil {
				t.Fatal(err)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				approved, latest, err := records.ReadmittedApproval(ctx, tx, root.Key)
				if err == nil && (approved != 0 || latest != 0) {
					t.Errorf("a new readmission owes the withdrawn approval as %d/%d", approved, latest)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("an older parked review still identifies the withdrawn approval in the gate report", func(t *testing.T) {
		rig := newHeldTaskRig(t)
		ctx, root := rig.ctx, rig.root
		given, restored := carryApprovalToRestoredVersion(t, rig.pool, rig.records, root.Key, rig.engine)
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			legacy, err := tx.Exec(ctx, `update processed_events set event_id = (event_id::jsonb - 'reviewer')::text
				where source = 'approval-answer' and event_id::jsonb->>'issue' = $1 and event_id::jsonb->>'version' = '3'`, root.Key)
			if err != nil {
				return err
			}
			if legacy.RowsAffected() != 1 {
				t.Fatalf("the legacy fixture rewrote %d review rows, want one", legacy.RowsAffected())
			}
			return rig.records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: root.Key, Ref: "dispatch://" + root.Key + "/spec",
				Decision: record.DecisionDesignApproved, Actor: "user:alice", Artifact: carriedApprovalDocument,
				Version: 3, At: restored.At, Seq: restored.Seq})
		}); err != nil {
			t.Fatal(err)
		}
		takeBackCarriedApproval(t, rig.pool, rig.records, root.Key, rig.engine, given, restored)
		if kept := keptDecisions(t, rig.pool, rig.records, root.Key); len(kept) != 0 {
			t.Errorf("the exact legacy review remains owed: %+v", kept)
		}
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			report, _, err := workflow.TreeCatchUp(ctx, tx, rig.records, rig.engine.GatedSteps(), root)
			if err == nil && (len(report.Gates) != 1 || !report.Gates[0].Open || report.Gates[0].Approved != 0) {
				t.Errorf("legacy gate report = %+v, want the open gate without its withdrawn approval", report.Gates)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a provisional start's refusal restores an ambiguous approval and the take-back warned", func(t *testing.T) {
		rig := newHeldTaskRig(t)
		ctx, root := rig.ctx, rig.root
		steps := rig.engine.GatedSteps()
		var logged bytes.Buffer
		engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps},
			slog.New(slog.NewJSONHandler(&logged, nil)), workflowtest.Core)
		given, restored := carryApprovalToRestoredVersion(t, rig.pool, rig.records, root.Key, engine)
		applyFact(t, rig.pool, "dispatch", "change-version-4", intake.DispatchArtifact{Key: root.Key, ArtifactID: carriedApprovalDocument,
			Kind: intake.DispatchArtifactVersion, Version: 4, Mark: record.EventMark{Seq: 11, At: restored.At.Add(time.Hour)}}, engine)
		var task string
		var named []byte
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := admit.KeepStaleApproval(ctx, tx, rig.records, steps, root); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update processed_events set event_id = (event_id::jsonb - 'reviewer')::text
				where source = 'kept-approval-given' and event_id::jsonb->>'issue' = $1`, root.Key); err != nil {
				return err
			}
			words, kept, err := engine.ParkedDecisionTask(ctx, tx, root)
			if err != nil {
				return err
			}
			if kept == nil || kept.Approved != 3 || kept.Latest != 4 || kept.Reviewer != "" {
				t.Fatalf("the start names %q with %+v, want the ambiguous v3/v4 pair", words, kept)
			}
			task = words
			named, err = keptJSON(kept)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		holder, found, err := rig.trees.ReadClaim(ctx, rig.token)
		if err != nil || !found {
			t.Fatalf("load the architect's claim: found %t, error %v", found, err)
		}
		pending := supervise.Delivery{ID: "outbox:17", Generation: holder.Generation, Task: task, Kept: named, QueuedAt: time.Now()}
		for _, at := range []time.Time{{}, time.Now()} {
			pending.ConfirmedAt = at
			if _, err := rig.trees.PutClaimAndDelivery(ctx, supervise.StoredClaim(holder), pending); err != nil {
				t.Fatalf("store the start under a provisional confirmation: %v", err)
			}
		}
		takeBackCarriedApproval(t, rig.pool, rig.records, root.Key, engine, given, restored)
		if !strings.Contains(logged.String(), "a take-back could not be matched to an approval") {
			t.Errorf("while the ambiguous approval was provisionally confirmed, the take-back logged %s without an unmatched warning", logged.String())
		}
		pending.ConfirmedAt = time.Time{}
		if err := rig.trees.PutDelivery(ctx, holder.Token, pending); err != nil {
			t.Fatalf("the prompt refusal takes back its provisional confirmation: %v", err)
		}
		var approved, latest int
		if err := rig.pool.QueryRow(ctx, `select approved_version, latest_version from readmitted_approvals
			where issue = $1 and held_by_claim = $2 and held_by_delivery = $3`, root.Key, holder.Token, pending.ID).Scan(&approved, &latest); err != nil || approved != 3 || latest != 4 {
			t.Errorf("the unread start holds %d/%d (read: %v), want the ambiguous v3/v4 approval owed again", approved, latest, err)
		}
	})

	t.Run("a held start refreshes its gate summary even when it carried no parked decision", func(t *testing.T) {
		rig := newHeldTaskRig(t)
		ctx, root := rig.ctx, rig.root
		given, restored := carryApprovalToRestoredVersion(t, rig.pool, rig.records, root.Key, rig.engine)
		steps := rig.engine.GatedSteps()
		var task string
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			start, err := workflow.ArchitectStartOf(ctx, tx, rig.records, ghrepo.Renames{}, steps, root)
			if err == nil {
				task = workflow.ArchitectStartTask(start)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(task, "a person has approved") {
			t.Fatalf("the original task says %q, want it to name the still-standing approval", task)
		}
		takeBackCarriedApproval(t, rig.pool, rig.records, root.Key, rig.engine, given, restored)
		work := &workflowRuntime{pool: rig.pool, records: rig.records, gatedSteps: steps}
		delivery := supervise.Delivery{ID: "outbox:17", Entry: 1, Generation: root.Generation, Task: task}
		holder := supervise.Claim{Token: rig.token, Tree: root.Tree, Issue: root.Key, Role: claim.RoleArchitect}
		refreshed, kept, _, err := work.rootTask(ctx, holder, delivery)
		if err != nil || len(kept) != 0 || strings.Contains(refreshed, "a person has approved") ||
			!strings.Contains(refreshed, workflow.ArchitectGateOpenLabel) {
			t.Errorf("the held task says %q with kept %q, error %v, want the gate still open and the withdrawn approval omitted", refreshed, kept, err)
		}
	})

	t.Run("the recipient of an architect start that reported only the gate receives the take-back", func(t *testing.T) {
		rig := newHeldTaskRig(t, func(r *heldTaskRig) {
			r.sup.deps.Store = recordingOwnerTold(r.trees, r.records)
		})
		ctx, root := rig.ctx, rig.root
		given, restored := carryApprovalToRestoredVersion(t, rig.pool, rig.records, root.Key, rig.engine)
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			return rig.engine.StartArchitect(ctx, tx, root)
		}); err != nil {
			t.Fatal(err)
		}
		var startRow int64
		if err := rig.pool.QueryRow(ctx, `select max(id) from outbox where issue = $1 and payload->>'op' = 'start'
			and payload->>'role' = 'architect'`, root.Key).Scan(&startRow); err != nil {
			t.Fatalf("read the architect start queued by the workflow: %v", err)
		}
		rig.runRow(startRow)
		prompts := rig.conn.Prompts()
		if len(prompts) != 1 || !strings.Contains(prompts[0].Message, "registered at version 3 and a person has approved that version") {
			t.Fatalf("the architect's prompts = %+v, want it to receive the gate's approval of v3", prompts)
		}
		machine, found := rig.sup.Machine(rig.token)
		if !found {
			t.Fatal("the architect is missing")
		}
		holder := machine.Claim()
		if err := machine.Handle(ctx, supervise.StreamPromptResult{Claim: rig.token, DeliveryID: prompts[0].DeliveryID,
			SendID: prompts[0].SendID, Generation: holder.Generation, AgentInvoked: true, Status: "completed"}); err != nil {
			t.Fatalf("record the start reaching the agent: %v", err)
		}
		testwait.Returns(t, "the architect's prompt result is written", machine.Wait)
		takeBackCarriedApproval(t, rig.pool, rig.records, root.Key, rig.engine, given, restored)
		var corrected []string
		if err := rig.pool.QueryRow(ctx, `select coalesce(array_agg(payload->>'session'), '{}'::text[]) from outbox
			where issue = $1 and kind = $2 and payload->>'body' like '%no longer stands%'`,
			root.Key, record.OutboxKindRoleMessage).Scan(&corrected); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(corrected, []string{holder.Session}) {
			t.Errorf("the gate-only start was corrected to %v, want the session %q that received it", corrected, holder.Session)
		}
	})

	t.Run("boot replay retries a withdrawal whose carried review could not be read", func(t *testing.T) {
		ctx := t.Context()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		root := noticeTree(t, pool, records, true)
		steps := config.DesignGateRootIssues.Steps()
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps},
			quietLogger(), workflowtest.Core)
		given, restored := carryApprovalToRestoredVersion(t, pool, records, root.Key, engine)
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: root.Key, Ref: "dispatch://LEGION-1/spec",
				Decision: record.DecisionDesignApproved, Actor: "user:alice", Artifact: carriedApprovalDocument,
				Version: 3, At: restored.At, Seq: restored.Seq})
		}); err != nil {
			t.Fatal(err)
		}
		event, page := carriedApprovalWithdrawal(root.Key, given, restored)
		client := &carriedApprovalBootDispatch{seedDispatch: newSeedDispatch(t), event: event}
		client.answerWith(carriedApprovalDocument+"/reviews", seedAnswer{status: 503, body: []byte(`{"error":"try later"}`)})
		admission := admit.New(records, engine, 1, "LEGION", quietLogger())
		admission.HoldForCatchUp(root.Key)
		work := &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION", dispatch: client,
			admission: admission, handlers: []intake.Handler{engine}, log: quietLogger()}
		boot := catchUpRoot{issue: root, hasCursor: true}
		if err := work.catchUpWithRetries(ctx, boot); err == nil || !slices.Equal(admission.CatchUpHeld(), []string{root.Key}) {
			t.Errorf("first boot returned %v and holds %v, want the withdrawal and its tree held for retry", err, admission.CatchUpHeld())
		}
		if applied, err := intake.Applied(ctx, pool, "dispatch", []string{intake.DispatchEventID(201)}); err != nil || applied[intake.DispatchEventID(201)] {
			t.Errorf("the unsuccessful review read marked the withdrawal applied: %+v, error %v", applied, err)
		}
		client.answer(carriedApprovalDocument+"/reviews", page)
		if err := work.catchUpWithRetries(ctx, boot); err != nil || len(admission.CatchUpHeld()) != 0 {
			t.Errorf("retrying boot returned %v and holds %v, want the withdrawal applied and the tree released", err, admission.CatchUpHeld())
		}
		if kept := keptDecisions(t, pool, records, root.Key); len(kept) != 0 {
			t.Errorf("boot replay still owes %+v after the source answer was taken back", kept)
		}
	})

	for _, invoked := range []bool{true, false} {
		name := "an unrelated turn followed by refusal never receives the approval"
		if invoked {
			name = "a start that ran before a provider error still receives the correction"
		}
		t.Run(name, func(t *testing.T) {
			rig := newHeldTaskRig(t, func(r *heldTaskRig) {
				r.sup.deps.Store = recordingOwnerTold(r.trees, r.records)
			})
			ctx, root := rig.ctx, rig.root
			given, restored := carryApprovalToRestoredVersion(t, rig.pool, rig.records, root.Key, rig.engine)
			ref := "dispatch://" + root.Key + "/spec"
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return rig.records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: root.Key, Ref: ref, Decision: record.DecisionDesignApproved,
					Actor: "user:alice", Artifact: carriedApprovalDocument, Version: 3, At: restored.At, Seq: restored.Seq})
			}); err != nil {
				t.Fatal(err)
			}
			rig.runRow(rig.enqueueStart())
			prompts := rig.conn.Prompts()
			if len(prompts) != 1 || !strings.Contains(prompts[0].Message, ref) {
				t.Fatalf("prompts = %+v, want one start naming the carried approval", prompts)
			}
			machine, found := rig.sup.Machine(rig.token)
			if !found {
				t.Fatal("the architect is missing")
			}
			holder := machine.Claim()
			delivery := holder.Pending
			if delivery == nil || holder.Session == "" {
				t.Fatalf("the architect holds no pending delivery or no session: %+v", holder)
			}
			handle := func(ev supervise.Event) {
				t.Helper()
				if err := machine.Handle(ctx, ev); err != nil {
					t.Fatalf("handle %T for the architect: %v", ev, err)
				}
				testwait.Returns(t, "the architect finishes persisting the task event", machine.Wait)
			}
			start := supervise.StreamTurnStart{Claim: rig.token, Generation: holder.Generation}
			if invoked {
				start.DeliveryID, start.SendID = delivery.ID, prompts[0].SendID
			}
			handle(start)
			if taken := rig.pending(); taken == nil || taken.ConfirmedAt.IsZero() {
				t.Fatalf("the reported turn left the task unconfirmed: %+v", taken)
			}
			if invoked {
				handle(supervise.StreamPromptResult{Claim: rig.token, DeliveryID: delivery.ID, Generation: holder.Generation,
					SendID:       prompts[0].SendID,
					AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})
				if owed := rig.pending(); owed == nil || !owed.ConfirmedAt.IsZero() || owed.ProviderErrorRetries != 1 {
					t.Fatalf("the provider error did not leave the start owed for retry: %+v", owed)
				}
			}
			takeBackCarriedApproval(t, rig.pool, rig.records, root.Key, rig.engine, given, restored)
			var corrected []string
			if err := rig.pool.QueryRow(ctx, `select coalesce(array_agg(payload->>'session'), '{}'::text[]) from outbox where issue = $1 and kind = $2
				and payload->>'body' like '%no longer stands%'`,
				root.Key, record.OutboxKindRoleMessage).Scan(&corrected); err != nil {
				t.Fatal(err)
			}
			var want []string
			if invoked {
				want = []string{holder.Session}
			}
			if !slices.Equal(corrected, want) {
				t.Errorf("corrections went to %v, want %v", corrected, want)
			}
			if !invoked {
				handle(supervise.StreamPromptResult{Claim: rig.token, DeliveryID: delivery.ID, Generation: holder.Generation,
					SendID: prompts[0].SendID, Status: "aborted"})
			}
			work := &workflowRuntime{pool: rig.pool, records: rig.records, gatedSteps: rig.engine.GatedSteps()}
			task, rewritten, _, err := work.rootTask(ctx, machine.Claim(), *delivery)
			if err != nil || len(rewritten) != 0 || strings.Contains(task, ref) {
				t.Errorf("the retried start says %q with kept %q, error %v; want the withdrawn carry left out", task, rewritten, err)
			}
		})
	}
}

const (
	carriedApprovalDocument = "artifact-1"
	carriedApprovalAsk      = "ask-spec"
)

func carryApprovalToRestoredVersion(t *testing.T, pool *store.Pool, records record.Store, key string, engine *workflow.Engine) (record.EventMark, record.EventMark) {
	t.Helper()
	putOutboxGate(t, pool, records, record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: carriedApprovalDocument, LatestVersion: 1})
	given := record.EventMark{Seq: 7, At: approvalGivenAt}
	restored := record.EventMark{Seq: 10, At: given.At.Add(2 * time.Hour)}
	original := intake.DispatchArtifact{Key: key, ArtifactID: carriedApprovalDocument, Kind: intake.DispatchArtifactApproved,
		Version: 1, Ask: carriedApprovalAsk, Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: given, CarryKnown: true}
	applyFact(t, pool, "dispatch", "approve-version-1", original, engine)
	applyFact(t, pool, "dispatch", "change-version-2", intake.DispatchArtifact{Key: key, ArtifactID: carriedApprovalDocument,
		Kind: intake.DispatchArtifactVersion, Version: 2, Mark: record.EventMark{Seq: 8, At: given.At.Add(time.Hour)}}, engine)
	carry := original
	carry.Version, carry.Ask, carry.Mark, carry.CarriesVersion = 3, "", restored, new(1)
	applyFact(t, pool, "dispatch", "carry-approval-to-restored-version-3", carry, engine)
	return given, restored
}

func takeBackCarriedApproval(t *testing.T, pool *store.Pool, records record.Store, key string, engine *workflow.Engine, given, restored record.EventMark) {
	t.Helper()
	event, page := carriedApprovalWithdrawal(key, given, restored)
	client := newSeedDispatch(t)
	client.answer(carriedApprovalDocument+"/reviews", page)
	queue := &taskIssueQueue{work: &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION", dispatch: client, handlers: []intake.Handler{engine}}}
	if err := queue.applyReviewFact(t.Context(), intake.IssueHint{Issue: key, Revision: 12, Event: 201, Kind: "ask.opened"},
		func(context.Context, string, int64) (json.RawMessage, bool, error) { return event, true, nil }); err != nil {
		t.Fatalf("apply the take-back of the original approval: %v", err)
	}
}

type carriedApprovalBootDispatch struct {
	*seedDispatch
	event json.RawMessage
}

func (d *carriedApprovalBootDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	return dispatch.Issue{Key: key, LastSeq: 12}, nil
}

func (d *carriedApprovalBootDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return []json.RawMessage{d.event}, nil
}

func carriedApprovalWithdrawal(key string, given, restored record.EventMark) (json.RawMessage, []byte) {
	opened := restored.At.Add(2 * time.Hour)
	capture := json.RawMessage(fmt.Sprintf(`[
		{"id":"review-3","version":3,"state":"approved","kind":"person","carries_version":1,"actor":{"kind":"user","id":"alice"},"created_at":%q,"withdrawn_at":%q},
		{"id":"review-1","version":1,"state":"approved","kind":"person","carries_version":null,"actor":{"kind":"user","id":"alice"},"created_at":%q,"withdrawn_at":%q}
	]`, restored.At.Format(time.RFC3339Nano), opened.Format(time.RFC3339Nano), given.At.Format(time.RFC3339Nano), opened.Format(time.RFC3339Nano)))
	event := json.RawMessage(fmt.Sprintf(`{"id":201,"issue_key":%q,"seq":12,"type":"ask.opened","notify":true,"created_at":%q,
		"actor":{"kind":"user","id":"alice"},"payload":{"id":%q,"kind":"approval","approval":{"artifact_id":%q,"version":1,"requested_version":1},
		"withdrawn_answer":{"user":"alice","at":%q,"selected":["Approve"]}}}`,
		key, opened.Format(time.RFC3339Nano), carriedApprovalAsk, carriedApprovalDocument, given.At.Format(time.RFC3339Nano)))
	return event, dispatchtest.RawPage(capture)
}

func TestTheOpeningOfACarriedGateTellsNoArchitectOfARunningTree(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateWorking, supervise.StateIdle, supervise.StateQueued} {
		t.Run(string(state), func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", state)
			var logged bytes.Buffer
			publisher := &holderPublisher{}
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			opened := record.Notice{Kind: "carried-gate-opened", Version: 3, Reason: "a human approved LEGION-9's spec", Actor: "user:alice", Ref: "dispatch://LEGION-9/spec"}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", opened, time.Now()))
			if err := runner.notice(ctx, row, opened); err != nil {
				t.Fatalf("notice: %v", err)
			}
			if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
				t.Fatalf("%d publishes, delivered %+v; want none: the opening asks nothing of the architect", attempts, delivered)
			}
			if kept := keptDecisions(t, pool, records, "LEGION-1"); len(kept) != 0 {
				t.Fatalf("kept %#v, want nothing kept for an architect that runs or comes back", kept)
			}
			if strings.Count(logged.String(), "the opening of a carried gate asks nothing of its architect") != 1 {
				t.Fatalf("log %q; want one line of the notice that was not published", logged.String())
			}
		})
	}
}

func TestTheMachinerysNoticeToAStoppedTreeWritesNoParkedDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
	var logged bytes.Buffer
	publisher := &holderPublisher{}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	notice := record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: "LEGION-2 is backlog"}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, time.Now()))
	if err := runner.notice(ctx, row, notice); err != nil {
		t.Fatalf("notice: %v", err)
	}
	if queued := controllerNoticeRows(t, pool); queued != 0 {
		t.Fatalf("%d controller notices queued, want none for the machinery's notice", queued)
	}
	if kept := keptDecisions(t, pool, records, "LEGION-1"); len(kept) != 0 {
		t.Fatalf("kept %#v, want nothing kept for the machinery's notice", kept)
	}
	if strings.Count(logged.String(), `msg="outbox notice finished undelivered: its architect stopped with its finished tree"`) != 1 ||
		strings.Contains(logged.String(), "parked decision") {
		t.Fatalf("log %q; want one finished-undelivered line and no parked decision line", logged.String())
	}
}

func TestASpecDecisionThatNamesNoPersonIsNotKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		notice record.Notice
		ref    string
	}{
		{"gates.design off opened the gate", record.Notice{Kind: "design-approved", Version: 3, Ref: "dispatch://LEGION-1/spec"}, "ref=dispatch://LEGION-1/spec"},
		{"the release before this one queued it", record.Notice{Kind: "design-approved", Version: 3}, `ref=""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, true)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
			var logged bytes.Buffer
			publisher := &holderPublisher{}
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", tc.notice, time.Now()))
			if err := runner.notice(ctx, row, tc.notice); err != nil {
				t.Fatalf("notice: %v", err)
			}
			if queued := controllerNoticeRows(t, pool); queued != 0 {
				t.Fatalf("%d controller notices queued, want none: no person made the decision", queued)
			}
			if kept := keptDecisions(t, pool, records, "LEGION-1"); len(kept) != 0 {
				t.Fatalf("kept %#v, want nothing kept", kept)
			}
			var line string
			for candidate := range strings.SplitSeq(logged.String(), "\n") {
				if strings.Contains(candidate, `msg="outbox parked decision not relayed: it names no person"`) {
					line = candidate
				}
			}
			if line == "" || !strings.Contains(line, tc.ref) || !strings.Contains(line, "root=LEGION-1") || !strings.Contains(line, "key=legion-outbox:") {
				t.Fatalf("log %q; want the not-relayed line naming %s, the root and the key", logged.String(), tc.ref)
			}
		})
	}
}

func TestAChangesRequestAnApprovalWithNoSequenceFollowedIsNotKept(t *testing.T) {
	t.Parallel()
	approvedAt := time.Date(2026, 11, 13, 9, 5, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		review record.EventMark
		kept   bool
	}{
		{"the approval followed the review", record.EventMark{Seq: 7, At: approvedAt.Add(-5 * time.Minute)}, false},
		{"the review followed the approval", record.EventMark{Seq: 9, At: approvedAt.Add(5 * time.Minute)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, true)
			version := 3
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1",
					LatestVersion: 3, ApprovedVersion: &version, ApprovedMark: record.EventMark{At: approvedAt}})
			}); err != nil {
				t.Fatalf("approve version 3: %v", err)
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: &holderPublisher{},
				supervisor: sup, project: "legion", gatedSteps: config.DesignGateRootIssues.Steps(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			notice := record.Notice{Kind: "design-changes-requested", Version: 3, Reason: "name the rollback path", Actor: "user:alice",
				Ref: "dispatch://LEGION-1/spec", Review: tc.review}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", notice, time.Now()))
			if err := runner.notice(ctx, row, notice); err != nil {
				t.Fatalf("notice: %v", err)
			}
			kept := keptDecisions(t, pool, records, "LEGION-1")
			if (len(kept) == 1) != tc.kept || !tc.kept && len(kept) != 0 || controllerNoticeRows(t, pool) != 0 {
				t.Fatalf("kept %#v, want kept %v and no controller notice", kept, tc.kept)
			}
		})
	}
}

func TestGatedStepsKeepADecisionForEachDocumentAPersonReviewed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: &holderPublisher{},
		supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	criteria := record.Notice{Kind: "design-approved", Version: 2, Actor: "user:alice", Ref: "dispatch://LEGION-1/artifact/verification-md"}
	spec := record.Notice{Kind: "design-approved", Version: 4, Actor: "user:alice", Ref: "dispatch://LEGION-1/spec"}
	for _, decision := range []record.Notice{criteria, spec} {
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", decision, time.Now()))
		if err := runner.notice(ctx, row, decision); err != nil {
			t.Fatalf("relay the approval of %s: %v", decision.Ref, err)
		}
	}
	kept := keptDecisions(t, pool, records, "LEGION-1")
	refs := make([]string, 0, len(kept))
	for _, decision := range kept {
		refs = append(refs, decision.Ref)
	}
	slices.Sort(refs)
	want := []string{"dispatch://LEGION-1/artifact/verification-md", "dispatch://LEGION-1/spec"}
	if !reflect.DeepEqual(refs, want) {
		t.Fatalf("kept decisions %v, want one of each document: %v", refs, want)
	}
	if queued := controllerNoticeRows(t, pool); queued != 0 {
		t.Fatalf("%d controller notices queued, want none: the tree's next architect is told", queued)
	}
}

func TestALateChangesRequestLeavesTheNewerParkedDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	told := 3
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1",
			LatestVersion: 3, ToldChangesVersion: &told, ToldChangesReason: "cut the migration", ToldChangesMark: record.EventMark{Seq: 12}})
	}); err != nil {
		t.Fatalf("seed the gate the newer request was told on: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: &holderPublisher{},
		supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	relay := func(notice record.Notice) {
		t.Helper()
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", notice, time.Now()))
		if err := runner.notice(ctx, row, notice); err != nil {
			t.Fatalf("relay the changes request at version %d: %v", notice.Version, err)
		}
	}
	const ref = "dispatch://LEGION-1/spec"
	relay(record.Notice{Kind: "design-changes-requested", Version: 3, Reason: "cut the migration", Actor: "user:alice", Ref: ref})
	if _, err := pool.Exec(ctx, `update parked_decisions set claimed_by = (select max(id) from outbox) where issue = 'LEGION-1'`); err != nil {
		t.Fatalf("claim the kept decision: %v", err)
	}
	newer := keptDecisions(t, pool, records, "LEGION-1")
	if len(newer) != 1 || newer[0].ClaimedBy == 0 {
		t.Fatalf("kept before the late request = %+v, want the newer request kept and claimed", newer)
	}

	relay(record.Notice{Kind: "design-changes-requested", Version: 2, Reason: "name the rollback path", Actor: "user:alice", Ref: ref})

	if kept := keptDecisions(t, pool, records, "LEGION-1"); len(kept) != 1 || !kept[0].At.Equal(newer[0].At) || kept[0].ClaimedBy != newer[0].ClaimedBy {
		t.Fatalf("kept after the late request = %+v, want the newer %+v as it stood, claimed", kept, newer[0])
	}
	if queued := controllerNoticeRows(t, pool); queued != 0 {
		t.Fatalf("%d controller notices queued, want none", queued)
	}
}

func TestOnlyADeliveredStartHoldsTheDecisionsItNamed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-1", Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	spec, ask, at := "dispatch://LEGION-1/spec", "dispatch://LEGION-1/ask/ask-1", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	for _, kept := range []record.ParkedDecision{
		{Issue: "LEGION-1", Ref: spec, Decision: record.DecisionDesignApproved, Actor: "user:alice", At: at},
		{Issue: "LEGION-1", Ref: ask, Decision: record.DecisionAskAnswered, Actor: "user:alice", At: at},
	} {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error { return records.AddParkedDecision(ctx, tx, kept) }); err != nil {
			t.Fatalf("keep the decision: %v", err)
		}
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = keptClaimStore{Store: outboxTreeStore(t, pool, issue.Key)}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now, engine: wakeEngine(records, nil, time.Now),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-1"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	start := func(generation uint64, id int64) record.OutboxRow {
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: generation,
			Task: "a person decided on the tree", Kept: &record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: spec, At: at}, {Ref: ask, At: at}}}}, time.Now())
		row.ID = id
		return row
	}
	if err := runner.execute(ctx, start(1, 57)); err != nil {
		t.Fatalf("the start of an earlier generation: %v", err)
	}
	if left := keptDecisions(t, pool, records, "LEGION-1"); len(left) != 2 {
		t.Fatalf("kept after a start that finished without acting = %#v, want both decisions left for the next start", left)
	}
	newer := record.ParkedDecision{Issue: "LEGION-1", Ref: spec, Decision: record.DecisionDesignChangesRequested, Actor: "user:bob", At: at.Add(time.Hour)}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error { return records.AddParkedDecision(ctx, tx, newer) }); err != nil {
		t.Fatalf("keep the newer decision: %v", err)
	}
	if err := runner.execute(ctx, start(2, 58)); err != nil {
		t.Fatalf("the start of this generation: %v", err)
	}
	token, err := claim.NewToken("legion", issue.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("the start created no architect claim")
	}
	if pending := machine.Claim().Pending; pending == nil || pending.ID != "outbox:58" {
		t.Fatalf("the architect's pending task = %#v, want the start's delivery", pending)
	}
	left := keptDecisions(t, pool, records, "LEGION-1")
	if len(left) != 2 {
		t.Fatalf("kept after the delivered start = %#v, want both rows standing: the delivery holds what it names", left)
	}
	if left[0].Ref != spec || left[0].Actor != "user:bob" || !left[0].At.Equal(newer.At) || left[0].HeldBy.Claim != "" {
		t.Fatalf("the newest row = %#v, want the decision kept since the start named the older one, held by nothing", left[0])
	}
	if left[1].Ref != ask || left[1].HeldBy.Claim != string(token) || left[1].HeldBy.Delivery != "outbox:58" {
		t.Fatalf("the row the start named = %#v, want it held by the delivery the claim took", left[1])
	}
}

func TestACatchUpLeavesOutWhatAQueuedStartClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-1", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, root)
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	answer := record.ParkedDecision{Issue: root.Key, Ref: "dispatch://LEGION-1/ask/ask-1", Decision: record.DecisionAskAnswered, Actor: "user:alice",
		At: time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.AddParkedDecision(ctx, tx, answer); err != nil {
			return err
		}
		task, kept, err := engine.ParkedDecisionTask(ctx, tx, root)
		if err != nil {
			return err
		}
		return engine.EnqueueNaming(ctx, tx, root.Key, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
			Generation: 1, Task: task, Kept: kept}, kept, time.Now())
	}); err != nil {
		t.Fatalf("queue the start naming the answer: %v", err)
	}
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "ready-before-the-start", intake.ClaimReady{Issue: root.Key, Role: claim.RoleArchitect, Launch: 1}, engine); err != nil {
		t.Fatalf("apply the architect's ready: %v", err)
	}
	var decided string
	if err := pool.QueryRow(ctx, "select coalesce(payload->'catch_up'->>'decided', '') from outbox where kind = 'notice' and payload->>'kind' = 'catch-up'").Scan(&decided); err != nil {
		t.Fatalf("read the catch-up: %v", err)
	}
	if strings.Contains(decided, answer.Ref) {
		t.Fatalf("the catch-up names %s, which the queued start claims: %q", answer.Ref, decided)
	}
	var start record.OutboxRow
	if err := pool.QueryRow(ctx, "select id, kind, issue, payload from outbox where kind = 'supervise'").Scan(&start.ID, &start.Kind, &start.Issue, &start.Payload); err != nil {
		t.Fatalf("read the queued start: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = keptClaimStore{Store: outboxTreeStore(t, pool, root.Key)}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-1"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("deliver the start: %v", err)
	}
	left := keptDecisions(t, pool, records, root.Key)
	if len(left) != 1 || left[0].HeldBy.Delivery != fmt.Sprintf("%s%d", outboxDeliveryPrefix, start.ID) {
		t.Fatalf("kept after the start's delivery = %#v, want the one row held by that delivery", left)
	}
}

func TestADecisionAStaleStartReleasesReachesTheRunningArchitect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-1", Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress"}
	putOutboxIssue(t, pool, records, root)
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	answer := record.ParkedDecision{Issue: root.Key, Ref: "dispatch://LEGION-1/ask/ask-1", Decision: record.DecisionAskAnswered, Actor: "user:alice",
		At: time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.AddParkedDecision(ctx, tx, answer); err != nil {
			return err
		}
		task, kept, err := engine.ParkedDecisionTask(ctx, tx, root)
		if err != nil {
			return err
		}
		return engine.EnqueueNaming(ctx, tx, root.Key, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
			Generation: 2, Task: task, Kept: kept}, kept, time.Now())
	}); err != nil {
		t.Fatalf("queue generation 2's start naming the answer: %v", err)
	}
	var stale record.OutboxRow
	if err := pool.QueryRow(ctx, "select id, kind, issue, payload from outbox where kind = 'supervise'").Scan(&stale.ID, &stale.Kind, &stale.Issue, &stale.Payload); err != nil {
		t.Fatalf("read the queued start: %v", err)
	}
	root.Generation = 3
	readmitOutboxRoot(t, pool, records, root)
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "generation-3-ready", intake.ClaimReady{Issue: root.Key, Role: claim.RoleArchitect, Launch: 1}, engine); err != nil {
		t.Fatalf("apply generation 3's architect ready: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now, engine: wakeEngine(records, nil, time.Now),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-1"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	if err := runner.execute(ctx, stale); err != nil {
		t.Fatalf("run generation 2's start: %v", err)
	}
	if _, err := pool.Exec(ctx, "delete from outbox where id = $1", stale.ID); err != nil {
		t.Fatalf("finish generation 2's start: %v", err)
	}
	if left := keptDecisions(t, pool, records, root.Key); len(left) != 1 {
		t.Fatalf("kept after the stale start finished = %#v, want the answer still kept", left)
	}
	var naming int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where strpos(payload::text, $1) > 0", answer.Ref).Scan(&naming); err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	if naming == 0 {
		t.Fatalf("after the stale start released %s, no start or catch-up of %s names it: generation 3's running architect is never told the person's decision", answer.Ref, root.Key)
	}
}

func TestAStartWhoseForgetFailedIsNotDeliveredAgainAfterItsTurn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-1", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	ref, at := "dispatch://LEGION-1/ask/ask-1", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: issue.Key, Ref: ref, Decision: record.DecisionAskAnswered, Actor: "user:alice", At: at})
	}); err != nil {
		t.Fatalf("keep the decision: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = keptClaimStore{Store: outboxTreeStore(t, pool, issue.Key)}
	token, err := claim.NewToken("legion", issue.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleArchitect,
		State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create the architect claim: %v", err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-1"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: 1,
		Task: "a person decided on the tree: " + ref, Kept: &record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: ref, At: at}}}}, time.Now())
	start.ID = 72
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("the start's first run: %v", err)
	}
	launch := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: launch},
		supervise.RequestRegister{Claim: token, Generation: launch, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"},
		supervise.RequestReady{Claim: token, Generation: launch, Session: "ses-architect"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Eventually(t, "the start's task to be acknowledged", func() bool {
		p := machine.Claim().Pending
		return p != nil && !p.DeliveredAt.IsZero()
	})
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the task's turn: %v", err)
	}
	endTurn(ctx, t, machine, token)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if pending := machine.Claim().Pending; pending != nil {
		t.Fatalf("the delivery after its turn ended = %#v, want it retired", pending)
	}
	prompts := len(conn.Prompts())
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("retry the start row: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if pending := machine.Claim().Pending; pending != nil {
		t.Fatalf("the retried start queued %#v again after the architect's turn on it ended; want each decision told once", pending)
	}
	if got := len(conn.Prompts()) - prompts; got != 0 {
		t.Fatalf("the retried start prompted the architect %d more times, want none", got)
	}
	if left := keptDecisions(t, pool, records, issue.Key); len(left) != 0 {
		t.Fatalf("kept after the retried start = %#v, want the told decision forgotten", left)
	}
}

func TestOnlyADeliveredCatchUpForgetsTheDecisionsItNamed(t *testing.T) {
	t.Parallel()
	spec, at := "dispatch://LEGION-1/spec", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		state     supervise.ClaimState
		absent    bool
		stillKept int
	}{
		{"published to its architect", supervise.StateWorking, false, 0},
		{"finished undelivered: its architect will not hold its role again", supervise.StateFailed, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-1", Ref: spec,
					Decision: record.DecisionDesignApproved, Actor: "user:alice", At: at})
			}); err != nil {
				t.Fatalf("keep the decision: %v", err)
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", tc.state)
			publisher := &holderPublisher{}
			if tc.absent {
				publisher.setAbsent(architectTopic(t, "LEGION-1"))
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			catchUp := record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree of LEGION-1", CatchUp: &record.CatchUp{
				Generation: 1, Launch: 1, Decided: "a person decided on the tree",
				Kept: &record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: spec, At: at}}}}}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", catchUp, time.Now()))
			if err := runner.notice(ctx, row, catchUp); err != nil {
				t.Fatalf("run the catch-up: %v", err)
			}
			if left := keptDecisions(t, pool, records, "LEGION-1"); len(left) != tc.stillKept {
				t.Fatalf("kept after the catch-up %s = %#v, want %d", tc.name, left, tc.stillKept)
			}
		})
	}
}

func TestAStartThatFindsTheRootArchitectRunningNamesEachKeptDecisionOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208",
		Title: "Workflow", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = keptClaimStore{Store: outboxTreeStore(t, pool, root.Key)}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		handlers: []intake.Handler{engine, admission}, engine: engine, now: time.Now, log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	if err := runner.execute(ctx, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: 1}, time.Now())); err != nil {
		t.Fatalf("start the architect: %v", err)
	}
	token, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _ := sup.Machine(token)
	launch := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: launch},
		supervise.RequestRegister{Claim: token, Generation: launch, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"},
		supervise.RequestReady{Claim: token, Generation: launch, Session: "ses-architect"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	if _, err := pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("deliver the generation 1 notices: %v", err)
	}

	answer := record.ParkedDecision{Issue: root.Key, Ref: "dispatch://LEGION-208/ask/ask-1", Decision: record.DecisionAskAnswered, Actor: "user:alice",
		At: time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)}
	root.Generation = 2
	readmitOutboxRoot(t, pool, records, root)
	var task string
	var kept *record.KeptDecisions
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.AddParkedDecision(ctx, tx, answer); err != nil {
			return err
		}
		var err error
		task, kept, err = engine.ParkedDecisionTask(ctx, tx, root)
		return err
	}); err != nil {
		t.Fatalf("keep the answer and name it: %v", err)
	}
	if kept == nil || !strings.Contains(task, answer.Ref) {
		t.Fatalf("the start task = %q naming %#v, want it to name %s", task, kept, answer.Ref)
	}
	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: 2, Task: task, Kept: kept}, time.Now())
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start the running architect for generation 2: %v", err)
	}
	if pending := machine.Claim().Pending; pending == nil || !strings.Contains(pending.Task, answer.Ref) {
		t.Fatalf("the architect's pending task = %#v, want the start's task naming %s", pending, answer.Ref)
	}
	rows, err := pool.Query(ctx, "select coalesce(payload->'catch_up'->>'decided', '') from outbox where kind = 'notice' and payload->>'kind' = 'catch-up' order by id")
	if err != nil {
		t.Fatalf("read the catch-ups: %v", err)
	}
	decided, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the catch-ups: %v", err)
	}
	if len(decided) != 1 {
		t.Fatalf("catch-ups after the generation 2 start = %q, want the one the running architect is told its tree by", decided)
	}
	if strings.Contains(decided[0], answer.Ref) {
		t.Fatalf("the catch-up names %s again beside the start task that names it: %q; want each kept decision told once", answer.Ref, decided[0])
	}
}

// controllerNoticeRows counts the controller notices queued in the outbox.
func controllerNoticeRows(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var queued int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = $1`,
		string(record.OutboxKindControllerNotice)).Scan(&queued); err != nil {
		t.Fatalf("count the controller notices: %v", err)
	}
	return queued
}

func keptDecisions(t *testing.T, pool *store.Pool, records record.Store, root string) []record.ParkedDecision {
	t.Helper()
	ctx := context.Background()
	var kept []record.ParkedDecision
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		kept, err = records.ParkedDecisions(ctx, tx, root)
		return err
	}); err != nil {
		t.Fatalf("read the kept decisions of %s: %v", root, err)
	}
	return kept
}

func TestAClosingTreeNamesEveryDecisionStillOwedToItsArchitect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Minute)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Root", Phase: phase.Done, Generation: 3, Status: "done",
		Rank: "U", LastDispatchSeq: 5, LingerUntil: &until}
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root.Tree, Parent: &parent, Title: "Child", Phase: phase.Done, Generation: 1,
		Status: "done", Rank: "B", LastDispatchSeq: 2}
	putOutboxIssue(t, pool, records, root)
	putOutboxIssue(t, pool, records, child)

	at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	unclaimed, claimed, held := "dispatch://LEGION-208/ask/ask-1", "dispatch://LEGION-209/ask/ask-2", "dispatch://LEGION-208/ask/ask-3"
	for _, kept := range []record.ParkedDecision{
		{Ref: unclaimed, Issue: root.Key, Decision: record.DecisionAskAnswered, Actor: "user:alice", At: at},
		{Ref: claimed, Issue: child.Key, Decision: record.DecisionAskResolved, Actor: "user:bob", At: at},
	} {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error { return records.AddParkedDecision(ctx, tx, kept) }); err != nil {
			t.Fatalf("keep the decision %s: %v", kept.Ref, err)
		}
	}
	naming := record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: claimed, At: at, Issue: child.Key,
		Decision: record.DecisionAskResolved, Actor: "user:bob"}}}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		row := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
			Generation: root.Generation, Phase: phase.Admitted, Task: "a person decided on the tree", Kept: &naming}, time.Now())
		id, err := records.EnqueueID(ctx, tx, row)
		if err != nil {
			return err
		}
		return records.ClaimKeptDecisions(ctx, tx, root.Key, naming, id)
	}); err != nil {
		t.Fatalf("claim the decision on the child for a queued start: %v", err)
	}
	seedHeldArchitectTask(t, pool, root.Key, record.KeptDecisions{Decisions: []record.DecisionMark{
		{Ref: held, At: at, Issue: root.Key, Decision: record.DecisionAskAnswered, Actor: "user:alice"}}})

	var logged bytes.Buffer
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		slog.New(slog.NewJSONHandler(&logged, nil)), workflowtest.Core)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
		handlers: []intake.Handler{engine}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	row := mustOutboxRow(t, root.Key, record.LingerClose{Generation: root.Generation}, time.Now())
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("close the tree at its linger's end: %v", err)
	}

	want := []string{
		"WARN " + unclaimed + " root=LEGION-208 issue=LEGION-208 where=kept for its issue's tree",
		"WARN " + held + " root=LEGION-208 issue=LEGION-208 where=held by its architect's unconfirmed task",
		"WARN " + claimed + " root=LEGION-208 issue=LEGION-209 where=claimed by a start or a catch-up",
	}
	if got := owedDecisionsLogged(t, logged.Bytes()); !reflect.DeepEqual(got, want) {
		t.Fatalf("the close logged %q, want one line per decision the tree still owes: %q", got, want)
	}
	logged.Reset()
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("run the linger close again: %v", err)
	}
	if got := owedDecisionsLogged(t, logged.Bytes()); len(got) != 0 {
		t.Fatalf("the linger row run again logged %q, want nothing: the close committed once", got)
	}
}

func TestAClosingTreeDoesNotWarnAboutTheDecisionsItHandsToAChild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Minute)
	root := record.Issue{Key: "LEGION-218", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-218", Title: "Root", Phase: phase.Done, Generation: 3, Status: "done",
		Rank: "U", LastDispatchSeq: 5, LingerUntil: &until}
	rootKey, childKey := root.Key, "LEGION-219"
	child := record.Issue{Key: childKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root.Tree, Parent: &rootKey, Title: "Child", Phase: phase.Planning, Generation: 1,
		Status: "in_progress", Rank: "B", LastDispatchSeq: 2}
	grandchild := record.Issue{Key: "LEGION-220", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root.Tree, Parent: &childKey, Title: "Grandchild", Phase: phase.Done,
		Generation: 1, Status: "done", Rank: "C", LastDispatchSeq: 2}
	parked := record.Issue{Key: "LEGION-221", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root.Tree, Parent: &rootKey, Title: "Parked", Phase: phase.Done, Generation: 1,
		Status: "backlog", Rank: "D", LastDispatchSeq: 2}
	for _, issue := range []record.Issue{root, child, grandchild, parked} {
		putOutboxIssue(t, pool, records, issue)
	}

	at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	onTheRoot, onTheChild := "dispatch://LEGION-218/ask/ask-1", "dispatch://LEGION-219/ask/ask-2"
	onTheGrandchild, onTheParked := "dispatch://LEGION-220/ask/ask-3", "dispatch://LEGION-221/ask/ask-4"
	for _, kept := range []record.ParkedDecision{
		{Ref: onTheRoot, Issue: rootKey, Decision: record.DecisionAskAnswered, Actor: "user:alice", At: at},
		{Ref: onTheChild, Issue: childKey, Decision: record.DecisionAskResolved, Actor: "user:bob", At: at},
		{Ref: onTheGrandchild, Issue: grandchild.Key, Decision: record.DecisionAskAnswered, Actor: "user:bob", At: at},
		{Ref: onTheParked, Issue: parked.Key, Decision: record.DecisionAskResolved, Actor: "user:alice", At: at},
	} {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error { return records.AddParkedDecision(ctx, tx, kept) }); err != nil {
			t.Fatalf("keep the decision %s: %v", kept.Ref, err)
		}
	}
	heldOnTheRoot, heldOnTheChild := "dispatch://LEGION-218/ask/ask-5", "dispatch://LEGION-219/ask/ask-6"
	seedHeldArchitectTask(t, pool, rootKey, record.KeptDecisions{Decisions: []record.DecisionMark{
		{Ref: heldOnTheRoot, At: at, Issue: rootKey, Decision: record.DecisionAskAnswered, Actor: "user:alice"},
		{Ref: heldOnTheChild, At: at, Issue: childKey, Decision: record.DecisionAskResolved, Actor: "user:bob"}}})

	var logged bytes.Buffer
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		slog.New(slog.NewJSONHandler(&logged, nil)), workflowtest.Core)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
		handlers: []intake.Handler{engine}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	row := mustOutboxRow(t, rootKey, record.LingerClose{Generation: root.Generation}, time.Now())
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("close the tree at its linger's end: %v", err)
	}

	want := []string{
		"WARN " + onTheRoot + " root=LEGION-218 issue=LEGION-218 where=kept for its issue's tree",
		"WARN " + heldOnTheRoot + " root=LEGION-218 issue=LEGION-218 where=held by its architect's unconfirmed task",
		"WARN " + onTheGrandchild + " root=LEGION-218 issue=LEGION-220 where=kept for its issue's tree",
		"WARN " + onTheParked + " root=LEGION-218 issue=LEGION-221 where=kept for its issue's tree",
	}
	if got := owedDecisionsLogged(t, logged.Bytes()); !reflect.DeepEqual(got, want) {
		t.Fatalf("the close warned about %q, want only what it leaves standing: %q", got, want)
	}
	wantHanded := []string{
		"INFO " + onTheChild + " root=LEGION-218 issue=LEGION-219 where=kept for its issue's tree",
		"INFO " + heldOnTheChild + " root=LEGION-218 issue=LEGION-219 where=held by its architect's unconfirmed task",
	}
	if got := handedDecisionsLogged(t, logged.Bytes()); !reflect.DeepEqual(got, wantHanded) {
		t.Fatalf("the close logged %q as handed over, want %q", got, wantHanded)
	}
	if handed := handOverRows(t, pool); !reflect.DeepEqual(handed, []string{childKey}) {
		t.Fatalf("the close queued hand-overs for %q, want the one child still in the workflow", handed)
	}
}

func handedDecisionsLogged(t *testing.T, logged []byte) []string {
	t.Helper()
	var lines []string
	for _, line := range bytes.Split(bytes.TrimSpace(logged), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var entry struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
			Ref   string `json:"ref"`
			Root  string `json:"root"`
			Issue string `json:"issue"`
			Where string `json:"where"`
		}
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		if !strings.Contains(entry.Msg, "goes to the architect of the child this close handed to Legion") {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s %s root=%s issue=%s where=%s", entry.Level, entry.Ref, entry.Root, entry.Issue, entry.Where))
	}
	return lines
}

func handOverRows(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select issue from outbox
		where kind = 'dispatch_status' and payload->>'kind' = 'hand-over' order by id`)
	if err != nil {
		t.Fatalf("read the hand-over rows: %v", err)
	}
	defer rows.Close()
	var handed []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			t.Fatalf("scan a hand-over row: %v", err)
		}
		handed = append(handed, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the hand-over rows: %v", err)
	}
	return handed
}

func seedHeldArchitectTask(t *testing.T, pool *store.Pool, root string, kept record.KeptDecisions) {
	t.Helper()
	ctx := context.Background()
	token, err := claim.NewToken("legion", root, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect token of %s: %v", root, err)
	}
	if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, delivered_rows)
		values ($1, 'legion', $2, $2, 'architect', 1, 'ses-architect', '', 'ready', 0, 0, 0, 0, '{}')`,
		string(token), root); err != nil {
		t.Fatalf("record the architect claim of %s: %v", root, err)
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		t.Fatalf("encode the decisions the held task names: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task,
		queued_at, generation, phase, kept_decisions)
		values ($1, 'outbox:7', 'While nobody in the tree could hear it, a person decided on the tree.', now(), 1, '', $2::jsonb)`,
		string(token), encoded); err != nil {
		t.Fatalf("record the architect's held task of %s: %v", root, err)
	}
	for _, named := range kept.Decisions {
		if _, err := pool.Exec(ctx, `insert into parked_decisions (issue, ref, decision, actor, at, held_by_claim, held_by_delivery)
			values ($1, $2, $3, $4, $5, $6, 'outbox:7')`,
			named.Issue, named.Ref, string(named.Decision), named.Actor, named.At, string(token)); err != nil {
			t.Fatalf("hold the decision %s on the architect's task of %s: %v", named.Ref, root, err)
		}
	}
}

func owedDecisionsLogged(t *testing.T, logged []byte) []string {
	t.Helper()
	var lines []string
	for _, line := range bytes.Split(bytes.TrimSpace(logged), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var entry struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
			Ref   string `json:"ref"`
			Root  string `json:"root"`
			Issue string `json:"issue"`
			Where string `json:"where"`
		}
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		if !strings.Contains(entry.Msg, "still owed a person's decision to an architect") {
			continue
		}
		if !strings.Contains(entry.Msg, "no architect will be told of it") {
			t.Fatalf("the line %q does not say that no architect will be told of the decision", line)
		}
		lines = append(lines, fmt.Sprintf("%s %s root=%s issue=%s where=%s", entry.Level, entry.Ref, entry.Root, entry.Issue, entry.Where))
	}
	return lines
}
