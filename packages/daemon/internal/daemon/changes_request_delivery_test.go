package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A person's changes request whose notice waits in the outbox is published only while it is
// still the person's word (dispatch://INFRA-3136/spec R2). The workflow asks when it queues the
// notice (workflow's tellChanges), and the delivery asks again of the gates as they stand when it
// runs (readNoticeTree's stillOwed): the row's first attempt finds no session holding the
// architect's role, as while its pod is released or relaunching, and waits; the person's approval
// lands; the next attempt runs. The review and the approval reach the engine as Dispatch's
// artifact events do, and a gate's move to another document as register_gate's registration does,
// so the rows are the ones the workflow writes.
//
// Where the person approved the reviewed version after the request, the request's row finishes
// with nothing published and one line naming the row, the issue and both versions, and the
// approval's own notice behind it still goes. The controls are a request no approval followed,
// one that came after the person's approval, and one on a document the step's gate has since left
// for another, which the person approved at the version reviewed: each is published, since only
// an approval of the document reviewed can answer the review.
func TestAQueuedChangesNoticeAnApprovalFollowedIsNotPublished(t *testing.T) {
	t.Parallel()
	reviewed := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	changes := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1", Kind: intake.DispatchArtifactChangesRequested, Version: 3,
		Reason: "name the rollback path", Actor: alice, Mark: record.EventMark{Seq: 8, At: reviewed}}
	approval := func(seq int64, at time.Time) intake.DispatchArtifact {
		return intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1", Kind: intake.DispatchArtifactApproved, Version: 3, Actor: alice,
			Mark: record.EventMark{Seq: seq, At: at}}
	}
	approved := approval(9, reviewed.Add(5*time.Minute))
	earlier := approval(7, reviewed.Add(-5*time.Minute))
	moved := movedGate(reviewed.Add(5 * time.Minute))
	for _, tc := range []struct {
		name string
		// queued are the facts applied before the first attempt, and waited those applied while
		// the row waits for the architect. published is every notice the architect is then sent.
		queued, waited []intake.Fact
		published      []record.NoticeKind
		superseded     bool
	}{
		{name: "the person approved the reviewed version after the request",
			queued: []intake.Fact{changes}, waited: []intake.Fact{approved},
			published: []record.NoticeKind{"design-approved"}, superseded: true},
		{name: "no approval followed the request",
			queued:    []intake.Fact{changes},
			published: []record.NoticeKind{"design-changes-requested"}},
		{name: "the request came after the person's approval",
			queued:    []intake.Fact{earlier, changes},
			published: []record.NoticeKind{"design-approved", "design-changes-requested"}},
		{name: "the gate moved to another document the person approved at the version reviewed",
			queued: []intake.Fact{changes}, waited: []intake.Fact{moved},
			published: []record.NoticeKind{"design-changes-requested", "design-approved"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1", LatestVersion: 3})
			}); err != nil {
				t.Fatalf("register the spec gate at version 3: %v", err)
			}
			steps := config.DesignGateRootIssues.Steps()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps}, quietLogger(), workflowtest.Core)
			applyFacts(t, pool, engine, tc.queued)
			request := soleNoticeRow(t, pool, "design-changes-requested")
			wantQueued := record.Notice{Kind: "design-changes-requested", Version: 3,
				Reason: changes.Reason, Actor: "user:alice", Ref: "dispatch://LEGION-1/spec",
				Review: changes.Mark, Artifact: "artifact-1"}
			if !reflect.DeepEqual(request.notice, wantQueued) {
				t.Fatalf("the workflow queued %#v, want the changes request %#v",
					request.notice, wantQueued)
			}

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			var logged bytes.Buffer
			clock := time.Now()
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
				notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool), project: "legion", gatedSteps: steps, now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("first attempt: %v", err)
			}
			if published := architectNotices(t, publisher); len(published) != 0 || soleNoticeRow(t, pool, "design-changes-requested").id != request.id {
				t.Fatalf("published %v to the architect on the attempt no session holds its role; want the request's row %d waiting", published, request.id)
			}

			applyFacts(t, pool, engine, tc.waited)
			publisher.setAbsent()
			for run := 0; run < 5 && outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindNotice) > 0; run++ {
				clock = clock.Add(time.Hour)
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("attempt after the wait %d: %v", run, err)
				}
			}
			if left := outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindNotice); left != 0 {
				t.Fatalf("%d notice rows of LEGION-1 left, want every row finished; log %s", left, logged.String())
			}
			if published := architectNotices(t, publisher); !reflect.DeepEqual(published, tc.published) {
				t.Fatalf("published %v to the architect, want %v", published, tc.published)
			}
			dropped := textLines(logged.String(), `msg="outbox changes request finished without publishing: the person's approval followed it"`)
			if !tc.superseded {
				if len(dropped) != 0 {
					t.Fatalf("logged %q, want no changes request finished without publishing", dropped)
				}
				return
			}
			want := fmt.Sprintf("row=%d issue=LEGION-1 version=3 approved=3", request.id)
			if len(dropped) != 1 || !strings.Contains(dropped[0], want) || !strings.Contains(dropped[0], "level=INFO") {
				t.Fatalf("logged %q, want one Info line naming %s", dropped, want)
			}
		})
	}
}

// movedGate is the registration that moves LEGION-1's spec step from the document the tests'
// changes request is of (artifact-1) to another (artifact-2), whose version 3 register_gate's
// read found the person approved at approved: the version the request reviewed, on a document it
// did not review. The step's reference stays dispatch://LEGION-1/spec through the move.
func movedGate(approved time.Time) intake.GateRegistered {
	return intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "artifact-2", Version: 3,
		DispatchVersion: 3, ApprovedVersion: 3,
		ApprovedMark: record.EventMark{Seq: 9, At: approved}, ReviewedBy: alice}
}

// applyFacts applies each fact to engine as its source does: a registration as register_gate's
// call, every other fact as Dispatch's event, each under an id of its own.
func applyFacts(t *testing.T, pool *store.Pool, engine *workflow.Engine, facts []intake.Fact) {
	t.Helper()
	for _, fact := range facts {
		var source, id string
		switch fact := fact.(type) {
		case intake.DispatchArtifact:
			source, id = "dispatch", fmt.Sprintf("artifact-%s-%d", fact.Kind, fact.Mark.Seq)
		case intake.GateRegistered:
			source, id = "api", "register-"+fact.ArtifactID
		default:
			t.Fatalf("no source of the tests applies a %T", fact)
		}
		result, err := intake.ApplyFact(context.Background(), pool, source, id, fact, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply %s = %#v, %v", id, result, err)
		}
	}
}

// architectNotices is the kind of every notice published to LEGION-1's architect, in order. The
// gate's opening also sends the tree's roles, the architect among them, a role message of its own
// (whose payload is its text), which is no notice and not this test's.
func architectNotices(t *testing.T, publisher *holderPublisher) []record.NoticeKind {
	t.Helper()
	_, delivered := publisher.snapshot()
	var kinds []record.NoticeKind
	for _, published := range delivered {
		if notice, ok := published.payload.(record.Notice); ok && published.topic == architectTopic(t, "LEGION-1") {
			kinds = append(kinds, notice.Kind)
		}
	}
	return kinds
}

// queuedRow is a notice row the outbox holds: its id and the notice it carries.
type queuedRow struct {
	id     int64
	notice record.Notice
}

// soleNoticeRow is the one notice row of kind the outbox holds.
func soleNoticeRow(t *testing.T, pool *store.Pool, kind record.NoticeKind) queuedRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox
		where kind = $1 and payload->>'kind' = $2 order by id`, string(record.OutboxKindNotice), string(kind))
	if err != nil {
		t.Fatalf("read the %s notice rows: %v", kind, err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
	})
	if err != nil {
		t.Fatalf("scan the %s notice rows: %v", kind, err)
	}
	if len(queued) != 1 {
		t.Fatalf("%d %s notice rows queued, want one", len(queued), kind)
	}
	payload, err := record.DecodeOutboxPayload(queued[0])
	if err != nil {
		t.Fatalf("decode notice row %d: %v", queued[0].ID, err)
	}
	notice, ok := payload.(record.Notice)
	if !ok {
		t.Fatalf("notice row %d carries %T, want a record.Notice", queued[0].ID, payload)
	}
	return queuedRow{id: queued[0].ID, notice: notice}
}

// A queued approval can be cleared before anyone hears it, and an approval that still stands
// can replace a changes request already kept under the same document reference.
func TestUndeliveredSpecDecisionsKeepOnlyTheCurrentDecision(t *testing.T) {
	t.Parallel()
	reviewed := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	changes := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactChangesRequested, Version: 3, Reason: "name the rollback path",
		Actor: alice, Mark: record.EventMark{Seq: 8, At: reviewed}}
	approved := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactApproved, Version: 3,
		Actor: alice, Mark: record.EventMark{Seq: 9, At: reviewed.Add(5 * time.Minute)}}
	earlier := approved
	earlier.Mark = record.EventMark{Seq: 7, At: reviewed.Add(-5 * time.Minute)}
	moved := movedGate(approved.Mark.At)
	for _, tc := range []struct {
		name          string
		queued, later []intake.Fact
		kind          record.DecisionKind
		artifact      string
		mark          record.EventMark
		cleared       bool
		superseded    bool
	}{
		{name: "the person approved before the request's notice ran",
			queued: []intake.Fact{changes, approved}, kind: record.DecisionDesignApproved, artifact: "artifact-1", mark: approved.Mark, superseded: true},
		{name: "the person approved after the request was kept",
			queued: []intake.Fact{changes}, later: []intake.Fact{approved},
			kind: record.DecisionDesignApproved, artifact: "artifact-1", mark: approved.Mark},
		{name: "no approval followed the request",
			queued: []intake.Fact{changes}, kind: record.DecisionDesignChangesRequested, artifact: "artifact-1", mark: changes.Mark},
		{name: "the request came after the person's approval",
			queued: []intake.Fact{earlier, changes}, kind: record.DecisionDesignChangesRequested, artifact: "artifact-1", mark: changes.Mark, cleared: true},
		{name: "the gate moved to another document the person approved at the version reviewed",
			queued: []intake.Fact{changes}, later: []intake.Fact{moved},
			kind: record.DecisionDesignApproved, artifact: "artifact-2", mark: moved.ApprovedMark},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1", LatestVersion: 3})
			}); err != nil {
				t.Fatalf("register the spec gate at version 3: %v", err)
			}
			clock := reviewed.Add(time.Hour)
			now := func() time.Time { return clock }
			steps := config.DesignGateRootIssues.Steps()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps, Clock: now}, quietLogger(), workflowtest.Core)
			applyFacts(t, pool, engine, tc.queued)

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateFailed)
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			publisher.holds(legionController, "ses_controller")
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
				notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool), project: "legion", gatedSteps: steps, now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			run := func(kind record.DecisionKind, artifact string, mark record.EventMark) {
				t.Helper()
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run the undelivered notices: %v", err)
				}
				assertNoControllerDecisionCopies(t, pool)
				if left := outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindNotice); left != 0 {
					t.Fatalf("%d architect notices left, want all finished; log %s", left, logged.String())
				}
				kept := keptDecisions(t, pool, records, "LEGION-1")
				if len(kept) != 1 || kept[0].Decision != kind || kept[0].Artifact != artifact || kept[0].Version != 3 ||
					kept[0].Ref != "dispatch://LEGION-1/spec" || kept[0].Seq != mark.Seq || !kept[0].At.Equal(mark.At) {
					t.Fatalf("kept %+v, want one %s for %s version 3 at %+v; log %s", kept, kind, artifact, mark, logged.String())
				}
				if told := architectNotices(t, publisher); len(told) != 0 {
					t.Fatalf("told the architect %v, want no notice", told)
				}
				assertNoControllerDelivery(t, publisher)
			}
			if len(tc.later) > 0 {
				run(record.DecisionDesignChangesRequested, "artifact-1", changes.Mark)
				clock = clock.Add(time.Minute)
				applyFacts(t, pool, engine, tc.later)
			}
			run(tc.kind, tc.artifact, tc.mark)

			unheld := textLines(logged.String(), `msg="outbox decision not kept: the gate no longer holds the approval it reports"`)
			if !tc.cleared && len(unheld) != 0 ||
				tc.cleared && (len(unheld) != 1 || !strings.Contains(unheld[0], "version=3") || strings.Contains(unheld[0], "approved=")) {
				t.Fatalf("logged %q, want one unheld-approval line (%t) naming version 3 and no approved version", unheld, tc.cleared)
			}
			dropped := textLines(logged.String(), `msg="outbox changes request finished without publishing: the person's approval followed it"`)
			wantDrops := 0
			if tc.superseded {
				wantDrops = 1
			}
			if len(dropped) != wantDrops {
				t.Fatalf("logged %q, want %d changes requests finished because approval followed", dropped, wantDrops)
			}
		})
	}
}

// The clear deletes the gates that record which approval superseded a request. Its own decision
// must be observable before the outbox drains, since a historical controller row never publishes,
// even if the clear missed it.
func TestAQueuedChangesRequestAClearFindsApprovedIsToldToNobody(t *testing.T) {
	t.Parallel()
	reviewed := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	changes := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactChangesRequested, Version: 3, Reason: "name the rollback path",
		Actor: alice, Mark: record.EventMark{Seq: 8, At: reviewed}}
	approved := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactApproved, Version: 3, Actor: alice,
		Mark: record.EventMark{Seq: 9, At: reviewed.Add(5 * time.Minute)}}
	clearTree := func(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, at time.Time) error {
		return engine.ClearTreeGeneration(ctx, tx, "LEGION-1", 1, at)
	}
	clearIssue := func(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, at time.Time) error {
		issue, err := record.NewStore().Issue(ctx, tx, "LEGION-1")
		if err != nil {
			return err
		}
		return engine.ClearGeneration(ctx, tx, *issue, at)
	}
	for _, tc := range []struct {
		name                         string
		historical, approved, leased bool
		clear                        func(context.Context, pgx.Tx, *workflow.Engine, time.Time) error
	}{
		{name: "for the architect, approved, then the tree's clear", approved: true, clear: clearTree},
		{name: "for the architect, approved, then the issue's clear", approved: true, clear: clearIssue},
		{name: "for the architect, not approved, then the tree's clear", clear: clearTree},
		{name: "historical controller row, approved, then the tree's clear", historical: true, approved: true, clear: clearTree},
		{name: "historical controller row, approved, then the issue's clear", historical: true, approved: true, clear: clearIssue},
		{name: "historical controller row, approved, then the tree's clear under a runner's lease", historical: true,
			approved: true, leased: true, clear: clearTree},
		{name: "historical controller row, not approved, then the tree's clear", historical: true, clear: clearTree},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1",
					Step: record.DesignStepSpec, ArtifactID: "artifact-1", LatestVersion: 3})
			}); err != nil {
				t.Fatalf("register the spec gate at version 3: %v", err)
			}
			clock := reviewed.Add(time.Hour)
			now := func() time.Time { return clock }
			steps := config.DesignGateRootIssues.Steps()
			var cleared bytes.Buffer
			engine := workflow.New(records, workflow.Config{Project: "LEGION",
				Repositories: testRepositories, Steps: steps, Clock: now},
				slog.New(slog.NewTextHandler(&cleared, nil)), workflowtest.Core)

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			publisher.holds(legionController, "ses_controller")
			runner := &outbox{log: quietLogger(), pool: pool,
				dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool),
				project: "legion", gatedSteps: steps, now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			var request record.OutboxRow
			if tc.historical {
				request = enqueueHistoricalChangesRequest(t, pool, records, changes, clock)
			} else {
				applyFacts(t, pool, engine, []intake.Fact{changes})
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run before the clear: %v", err)
				}
				request.ID = soleNoticeRow(t, pool, "design-changes-requested").id
			}
			if _, delivered := publisher.snapshot(); len(delivered) != 0 {
				t.Fatalf("published %+v before the clear, want the request's row %d waiting", delivered, request.ID)
			}

			clock = clock.Add(time.Minute)
			if tc.approved {
				applyFacts(t, pool, engine, []intake.Fact{approved})
			}
			if tc.leased {
				request.CreatedAt = rowCreatedAt(t, pool, request.ID)
				request.LeaseToken = leaseOutboxRow(t, pool, request.ID)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return tc.clear(ctx, tx, engine, clock)
			}); err != nil {
				t.Fatalf("clear the generation: %v", err)
			}
			assertRequestRowAfterClear(t, pool, request.ID, !tc.approved)
			publisher.setAbsent()
			if tc.leased {
				if err := runner.run(ctx, request); err != nil {
					t.Fatalf("the leased run of historical row %d: %v", request.ID, err)
				}
				assertNoControllerDelivery(t, publisher)
			}
			drainDesignNotices(t, runner, &clock)
			assertNoControllerDelivery(t, publisher)
			var want []record.NoticeKind
			switch {
			case tc.approved:
				want = []record.NoticeKind{"design-approved"}
			case !tc.historical:
				want = []record.NoticeKind{"design-changes-requested"}
			}
			if got := architectNotices(t, publisher); !slices.Equal(got, want) {
				t.Fatalf("told the architect %v, want %v", got, want)
			}
			finished := textLines(cleared.String(), `msg="workflow: a queued changes request `+
				`finished unpublished at its generation's clear: the person's approval followed it"`)
			if !tc.approved {
				if len(finished) != 0 {
					t.Fatalf("the clear logged %q, want no changes request finished", finished)
				}
				return
			}
			kind := record.OutboxKindNotice
			if tc.historical {
				kind = record.OutboxKindControllerNotice
			}
			line := fmt.Sprintf("row=%d kind=%s issue=LEGION-1 root=LEGION-1 "+
				"ref=dispatch://LEGION-1/spec version=3 approved=3", request.ID, kind)
			if len(finished) != 1 || !strings.Contains(finished[0], line) ||
				!strings.Contains(finished[0], "level=INFO") {
				t.Fatalf("the clear logged %q, want one Info line naming %s", finished, line)
			}
		})
	}
}

// A gate can move to a different document without its approval answering the review of the old
// document. Checking before the drain distinguishes a preserved historical row from one the clear
// incorrectly treated as superseded.
func TestAKeptAndAHistoricalChangesRequestStandWhenTheGateMovesToAnotherDocument(t *testing.T) {
	t.Parallel()
	reviewed := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	changes := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactChangesRequested, Version: 3, Reason: "name the rollback path",
		Actor: alice, Mark: record.EventMark{Seq: 8, At: reviewed}}
	for _, tc := range []struct {
		name  string
		clear func(context.Context, pgx.Tx, *workflow.Engine, time.Time) error
	}{
		{name: "the tree's clear", clear: func(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, at time.Time) error {
			return engine.ClearTreeGeneration(ctx, tx, "LEGION-1", 1, at)
		}},
		{name: "the issue's clear", clear: func(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, at time.Time) error {
			issue, err := record.NewStore().Issue(ctx, tx, "LEGION-1")
			if err != nil {
				return err
			}
			return engine.ClearGeneration(ctx, tx, *issue, at)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1",
					Step: record.DesignStepSpec, ArtifactID: "artifact-1", LatestVersion: 3})
			}); err != nil {
				t.Fatalf("register the spec gate at version 3: %v", err)
			}
			clock := reviewed.Add(time.Hour)
			now := func() time.Time { return clock }
			steps := config.DesignGateRootIssues.Steps()
			engine := workflow.New(records, workflow.Config{Project: "LEGION",
				Repositories: testRepositories, Steps: steps, Clock: now}, quietLogger(), workflowtest.Core)
			applyFacts(t, pool, engine, []intake.Fact{changes})

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateFailed)
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			publisher.holds(legionController, "ses_controller")
			runner := &outbox{log: quietLogger(), pool: pool,
				dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool),
				project: "legion", gatedSteps: steps, now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("keep the changes request: %v", err)
			}
			assertNoControllerDecisionCopies(t, pool)
			kept := keptDecisions(t, pool, records, "LEGION-1")
			if len(kept) != 1 || kept[0].Decision != record.DecisionDesignChangesRequested ||
				kept[0].Artifact != "artifact-1" || kept[0].Version != 3 || kept[0].Seq != changes.Mark.Seq {
				t.Fatalf("kept %+v, want the changes request with the review's document, version and sequence", kept)
			}
			historical := enqueueHistoricalChangesRequest(t, pool, records, changes, clock)

			clock = clock.Add(time.Minute)
			applyFacts(t, pool, engine, []intake.Fact{movedGate(reviewed.Add(5 * time.Minute))})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return tc.clear(ctx, tx, engine, clock)
			}); err != nil {
				t.Fatalf("clear the generation: %v", err)
			}
			if got := keptDecisions(t, pool, records, "LEGION-1"); !reflect.DeepEqual(got, kept) {
				t.Fatalf("after the clear kept %+v, want the unchanged review of artifact-1: %+v", got, kept)
			}
			assertRequestRowAfterClear(t, pool, historical.ID, true)

			publisher.setAbsent()
			drainDesignNotices(t, runner, &clock)
			assertNoControllerDelivery(t, publisher)
			assertArchitectApproval(t, publisher, "artifact-2", 3)
		})
	}
}

func assertRequestRowAfterClear(t *testing.T, pool *store.Pool, id int64, want bool) {
	t.Helper()
	var remains bool
	if err := pool.QueryRow(t.Context(), "select exists (select 1 from outbox where id = $1)", id).Scan(&remains); err != nil {
		t.Fatalf("read whether request row %d survived the clear: %v", id, err)
	}
	if remains != want {
		t.Fatalf("request row %d survived the clear: %t, want %t", id, remains, want)
	}
}

func assertArchitectApproval(t *testing.T, publisher *holderPublisher, artifact string, version int) {
	t.Helper()
	_, delivered := publisher.snapshot()
	topic := architectTopic(t, "LEGION-1")
	var notices []record.Notice
	for _, published := range delivered {
		if notice, ok := published.payload.(record.Notice); ok && published.topic == topic {
			notices = append(notices, notice)
		}
	}
	if len(notices) != 1 || notices[0].Kind != "design-approved" || notices[0].Artifact != artifact ||
		notices[0].Version != version {
		t.Fatalf("told the architect %+v, want one approval of %s version %d", notices, artifact, version)
	}
}

func enqueueHistoricalChangesRequest(t *testing.T, pool *store.Pool, records record.Store, review intake.DispatchArtifact, at time.Time) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, review.Key, record.ControllerNotice{
		Kind: record.ParkedDecisionNotice, Decision: record.DecisionDesignChangesRequested, Root: review.Key,
		Ref: "dispatch://" + review.Key + "/spec", Actor: review.Actor.Name(), Version: review.Version,
		Reason: review.Reason, Review: review.Mark, Artifact: review.ArtifactID,
	}, at)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row.ID, err = records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("seed the historical changes request: %v", err)
	}
	return row
}

func drainDesignNotices(t *testing.T, runner *outbox, clock *time.Time) {
	t.Helper()
	left := func() int {
		return outboxRowsOfKind(t, runner.pool, "LEGION-1", record.OutboxKindNotice) +
			outboxRowsOfKind(t, runner.pool, "LEGION-1", record.OutboxKindControllerNotice)
	}
	for run := 0; run < 5 && left() > 0; run++ {
		*clock = clock.Add(time.Hour)
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run notice drain %d: %v", run, err)
		}
	}
	if rows := left(); rows != 0 {
		t.Fatalf("%d notice and controller rows of LEGION-1 left, want all finished", rows)
	}
}

func assertNoControllerDelivery(t *testing.T, publisher *holderPublisher) {
	t.Helper()
	_, delivered := publisher.snapshot()
	for _, published := range delivered {
		if published.topic == controllerRoleTopic {
			t.Fatalf("published %+v to the controller, want no publication", published)
		}
	}
}

// textLines is every line of logged, a text log (slog.TextHandler), that holds text.
func textLines(logged, text string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, text) {
			lines = append(lines, line)
		}
	}
	return lines
}
