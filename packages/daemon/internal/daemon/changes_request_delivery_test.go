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

// A person's queued changes request goes to its architect only if the latest gate read still
// holds it. Apply the competing review or gate move before the first publish: once Envoy keeps a
// notice the daemon must honor its take or expiry, not withdraw it by changing the gate.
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
		// queued and waited are successive Dispatch inputs before the outbox first runs.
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
			publisher.holds(legionController, "ses_controller")
			var logged bytes.Buffer
			clock := time.Now()
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
				notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool), project: "legion", gatedSteps: steps, now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			outputs := captureNoticeOutputs(t, runner)
			applyFacts(t, pool, engine, tc.waited)
			drainDesignNotices(t, runner, publisher, &clock)
			requireDesignFallbacks(t, outputs, nil)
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

// A decision its architect cannot take belongs on its own issue. A later approval of the same
// document can supersede a still-queued request, while an earlier approval or an approval of a
// different document cannot. A controller that can take direct reports still receives no relay.
func TestAChangesRequestSupersededBeforeItsFallbackIsNotWrittenOnItsIssue(t *testing.T) {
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
	const changesKind record.NoticeKind = "design-changes-requested"
	const approvalKind record.NoticeKind = "design-approved"
	for _, tc := range []struct {
		name string
		// keptFirst lets the newer approval run before the older request's first read.
		queued, waited  []intake.Fact
		told            []record.NoticeKind
		superseded      bool
		keptFirst       bool
		approvalCleared bool
	}{
		{name: "the person approved the reviewed version after the request",
			queued: []intake.Fact{changes}, waited: []intake.Fact{approved},
			told: []record.NoticeKind{approvalKind}, superseded: true},
		{name: "the approval is kept before the request's first attempt",
			queued: []intake.Fact{changes}, waited: []intake.Fact{approved},
			told: []record.NoticeKind{approvalKind}, superseded: true, keptFirst: true},
		{name: "no approval followed the request",
			queued: []intake.Fact{changes},
			told:   []record.NoticeKind{changesKind}},
		{name: "the request came after the person's approval",
			queued: []intake.Fact{earlier, changes},
			told:   []record.NoticeKind{approvalKind, changesKind}, approvalCleared: true},
		{name: "the gate moved to another document the person approved at the version reviewed",
			queued: []intake.Fact{changes}, waited: []intake.Fact{moved},
			told: []record.NoticeKind{changesKind, approvalKind}},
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
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			publisher.holds(legionController, "ses_controller")
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
				notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool), project: "legion", gatedSteps: steps, now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			outputs := captureNoticeOutputs(t, runner)
			request := soleNoticeRow(t, pool, changesKind)
			if tc.keptFirst {
				if _, err := pool.Exec(ctx, `update outbox set next_at = $2 where id = $1`, request.id, clock.Add(time.Minute)); err != nil {
					t.Fatalf("defer the queued request's first attempt: %v", err)
				}
			}
			applyFacts(t, pool, engine, tc.waited)
			if tc.keptFirst {
				runNoticeRuntime(t, runner)
				kept := keptDecisions(t, pool, records, "LEGION-1")
				if len(kept) != 1 || kept[0].Decision != record.DecisionDesignApproved ||
					soleNoticeRow(t, pool, changesKind).id != request.id {
					t.Fatalf("before the request runs: kept %+v, want the newer approval and the original still-queued request", kept)
				}
			}
			drainDesignNotices(t, runner, publisher, &clock)
			requireDesignFallbacks(t, outputs, tc.told)
			if tc.approvalCleared {
				kept := keptDecisions(t, pool, records, "LEGION-1")
				if len(kept) != 1 || kept[0].Decision != record.DecisionDesignChangesRequested {
					t.Fatalf("kept %+v; want the current request alone, not the earlier approval", kept)
				}
			}
			dropped := textLines(logged.String(), `msg="outbox changes request finished without publishing: the person's approval followed it"`)
			if !tc.superseded {
				if len(dropped) != 0 {
					t.Fatalf("logged %q; want no superseded request", dropped)
				}
				return
			}
			want := fmt.Sprintf("row=%d issue=LEGION-1 version=3 approved=3", request.id)
			if len(dropped) != 1 || !containsAll(dropped[0], []string{"level=INFO", want}) {
				t.Fatalf("logged %q; want one Info line naming %s", dropped, want)
			}
		})
	}
}

// Clear Generation checks the gate before deleting it. A queued request the person has approved
// is dropped, including under a previously acquired lease. A still-current request survives:
// a live architect can take it, and an unavailable architect's issue gets one post and alert.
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
		name                          string
		unavailable, approved, leased bool
		clear                         func(context.Context, pgx.Tx, *workflow.Engine, time.Time) error
	}{
		{name: "for the architect, approved, then the tree's clear", approved: true, clear: clearTree},
		{name: "for the architect, approved, then the issue's clear", approved: true, clear: clearIssue},
		{name: "for the architect, not approved, then the tree's clear", clear: clearTree},
		{name: "unavailable architect, approved, then the tree's clear", unavailable: true, approved: true, clear: clearTree},
		{name: "unavailable architect, approved, then the issue's clear", unavailable: true, approved: true, clear: clearIssue},
		{name: "unavailable architect, approved, then the tree's clear under a runner's lease", unavailable: true,
			approved: true, leased: true, clear: clearTree},
		{name: "unavailable architect, not approved, then the tree's clear", unavailable: true, clear: clearTree},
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
			applyFacts(t, pool, engine, []intake.Fact{changes})

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architect := supervise.StateWorking
			if tc.unavailable {
				architect = supervise.StateFailed
			}
			architectClaim(t, sup, "LEGION-1", architect)
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			if tc.unavailable {
				publisher.setAbsent(architectTopic(t, "LEGION-1"))
			}
			publisher.holds(legionController, "ses_controller")
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool,
				dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool),
				project: "legion", gatedSteps: steps, now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			outputs := captureNoticeOutputs(t, runner)
			request := soleNoticeRow(t, pool, "design-changes-requested")

			clock = clock.Add(time.Minute)
			if tc.approved {
				applyFacts(t, pool, engine, []intake.Fact{approved})
			}
			var held record.OutboxRow
			if tc.leased {
				if err := pool.QueryRow(ctx, "select id, kind, issue, payload from outbox where id = $1",
					request.id).Scan(&held.ID, &held.Kind, &held.Issue, &held.Payload); err != nil {
					t.Fatalf("read the original request row %d: %v", request.id, err)
				}
				held.LeaseToken = leaseOutboxRow(t, pool, request.id)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return tc.clear(ctx, tx, engine, clock)
			}); err != nil {
				t.Fatalf("clear the generation: %v", err)
			}
			if tc.leased {
				if err := runner.run(ctx, held); err != nil {
					t.Fatalf("run the original leased request after the clear: %v", err)
				}
				if _, delivered := publisher.snapshot(); len(delivered) != 0 {
					t.Fatalf("the cleared row published %+v, want nothing", delivered)
				}
				requireDesignFallbacks(t, outputs, nil)
			}
			var want record.NoticeKind = "design-changes-requested"
			if tc.approved {
				want = "design-approved"
				if _, exists := outboxRowOf(t, pool, request.id); exists {
					t.Fatalf("the clear left approved changes request %d queued after removing its gate", request.id)
				}
			}
			drainDesignNotices(t, runner, publisher, &clock)
			if tc.unavailable {
				requireDesignFallbacks(t, outputs, []record.NoticeKind{want})
				if got := architectNotices(t, publisher); len(got) != 0 {
					t.Fatalf("unavailable architect got %v, want none", got)
				}
			} else {
				if got := architectNotices(t, publisher); !slices.Equal(got, []record.NoticeKind{want}) {
					t.Fatalf("architect got %v, want %s alone", got, want)
				}
				requireDesignFallbacks(t, outputs, nil)
			}
			finished := textLines(cleared.String(), `msg="workflow: a queued changes request `+
				`finished unpublished at its generation's clear: the person's approval followed it"`)
			if !tc.approved {
				if len(finished) != 0 {
					t.Fatalf("the clear logged %q, want no changes request finished", finished)
				}
				return
			}
			line := fmt.Sprintf("row=%d kind=%s issue=LEGION-1 root=LEGION-1 "+
				"ref=dispatch://LEGION-1/spec version=3 approved=3", request.id, record.OutboxKindNotice)
			if len(finished) != 1 || !strings.Contains(finished[0], line) ||
				!strings.Contains(finished[0], "level=INFO") {
				t.Fatalf("the clear logged %q, want one Info line naming %s", finished, line)
			}
		})
	}
}

// The issue receives the changes request that its architect could not take. The retained
// decision names the reviewed document. An approval of a different document at the same version
// does not displace that decision when either generation clear removes the gate.
func TestAKeptChangesRequestSurvivesAClearAfterTheGateChangesDocuments(t *testing.T) {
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
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool,
				dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool),
				project: "legion", gatedSteps: steps, now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			outputs := captureNoticeOutputs(t, runner)
			drainDesignNotices(t, runner, publisher, &clock)
			requireDesignFallbacks(t, outputs, []record.NoticeKind{"design-changes-requested"})
			kept := keptDecisions(t, pool, records, "LEGION-1")
			if len(kept) != 1 || kept[0].Decision != record.DecisionDesignChangesRequested || kept[0].Artifact != "artifact-1" {
				t.Fatalf("before the clear the tree keeps %+v; want the request under the reviewed document", kept)
			}

			clock = clock.Add(time.Minute)
			applyFacts(t, pool, engine, []intake.Fact{movedGate(reviewed.Add(5 * time.Minute))})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return tc.clear(ctx, tx, engine, clock)
			}); err != nil {
				t.Fatalf("clear the generation: %v", err)
			}
			kept = keptDecisions(t, pool, records, "LEGION-1")
			if len(kept) != 1 || kept[0].Decision != record.DecisionDesignChangesRequested || kept[0].Artifact != "artifact-1" {
				t.Fatalf("after %s the tree keeps %+v; approval of artifact-2 must not answer the review of artifact-1", tc.name, kept)
			}
			drainDesignNotices(t, runner, publisher, &clock)
			requireDesignFallbacks(t, outputs, []record.NoticeKind{"design-changes-requested", "design-approved"})
		})
	}
}

// drainDesignNotices runs due rows and gives the core the actual publications' take reports.
// A live controller is a control: none of these decisions may be published to it.
func drainDesignNotices(t *testing.T, runner *outbox, publisher *holderPublisher, clock *time.Time) {
	t.Helper()
	const issue = "LEGION-1"
	for range 4 {
		*clock = clock.Add(time.Minute)
		runNoticeRuntime(t, runner)
		_, delivered := publisher.snapshot()
		for _, published := range delivered {
			if published.topic == controllerRoleTopic {
				t.Fatalf("the controller got the notice %+v, want no relay of the issue's decision", published)
			}
		}
		sessionsTakeDelivered(t, runner, delivered, *clock)
		if outboxRowsOfKind(t, runner.pool, issue, record.OutboxKindNotice) == 0 &&
			outboxRowsOfKind(t, runner.pool, issue, record.OutboxKindControllerNotice) == 0 {
			return
		}
	}
	t.Fatal("design notices still held after their recipients took them or their issue and alert accepted them")
}

// Other messages the gate queues are outside these tests. Compare only the actual design
// decisions written on the issue and the alerts that identify those decisions.
func requireDesignFallbacks(t *testing.T, outputs noticeTestOutputs, want []record.NoticeKind) {
	t.Helper()
	var posts, alerts []record.NoticeKind
	kinds := []record.NoticeKind{"design-approved", "design-changes-requested"}
	for _, post := range outputs.board.postsOn("LEGION-1") {
		for _, kind := range kinds {
			if strings.Contains(post, "\n\n"+string(kind)+": ") {
				posts = append(posts, kind)
			}
		}
	}
	_, accepted := outputs.alerts.state()
	for _, alert := range accepted {
		for _, kind := range kinds {
			if strings.HasPrefix(alert["summary"], string(kind)+" on LEGION-1") {
				alerts = append(alerts, kind)
			}
		}
	}
	if !slices.Equal(posts, want) || !slices.Equal(alerts, want) {
		t.Fatalf("issue posts %v, alerts %v; want %v of each", posts, alerts, want)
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
