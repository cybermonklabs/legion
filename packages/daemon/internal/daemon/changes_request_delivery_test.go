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
		name           string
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

func movedGate(approved time.Time) intake.GateRegistered {
	return intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "artifact-2", Version: 3,
		DispatchVersion: 3, ApprovedVersion: 3,
		ApprovedMark: record.EventMark{Seq: 9, At: approved}, ReviewedBy: alice}
}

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

type queuedRow struct {
	id     int64
	notice record.Notice
}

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
		name            string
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
			var told []queuedRow
			for _, kind := range tc.told {
				told = append(told, soleNoticeRow(t, pool, kind))
			}
			if tc.keptFirst {
				runNoticeRuntime(t, runner)
				kept := keptDecisions(t, pool, records, "LEGION-1")
				if len(kept) != 1 || kept[0].Decision != record.DecisionDesignApproved ||
					soleNoticeRow(t, pool, changesKind).id != request.id {
					t.Fatalf("before the request runs: kept %+v, want the newer approval and the original still-queued request", kept)
				}
			}
			drainDesignNotices(t, runner, publisher, &clock)
			requireDesignFallbacks(t, outputs, told)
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
			told := request
			if tc.approved {
				applyFacts(t, pool, engine, []intake.Fact{approved})
				told = soleNoticeRow(t, pool, "design-approved")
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
				requireDesignFallbacks(t, outputs, []queuedRow{told})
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
			request := soleNoticeRow(t, pool, "design-changes-requested")
			drainDesignNotices(t, runner, publisher, &clock)
			requireDesignFallbacks(t, outputs, []queuedRow{request})
			kept := keptDecisions(t, pool, records, "LEGION-1")
			if len(kept) != 1 || kept[0].Decision != record.DecisionDesignChangesRequested || kept[0].Artifact != "artifact-1" {
				t.Fatalf("before the clear the tree keeps %+v; want the request under the reviewed document", kept)
			}

			clock = clock.Add(time.Minute)
			applyFacts(t, pool, engine, []intake.Fact{movedGate(reviewed.Add(5 * time.Minute))})
			approval := soleNoticeRow(t, pool, "design-approved")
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
			requireDesignFallbacks(t, outputs, []queuedRow{request, approval})
		})
	}
}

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
	t.Fatal("design notices still held after their recipients took them or Dispatch accepted their issue posts")
}

func requireDesignFallbacks(t *testing.T, outputs noticeTestOutputs, want []queuedRow) {
	t.Helper()
	const issue = "LEGION-1"
	var posts []string
	var got, wantKinds []record.NoticeKind
	kinds := []record.NoticeKind{"design-approved", "design-changes-requested"}
	for _, post := range outputs.board.postsOn(issue) {
		for _, kind := range kinds {
			if strings.Contains(post, "\n\n"+string(kind)+": ") {
				posts, got = append(posts, post), append(got, kind)
			}
		}
	}
	for _, row := range want {
		wantKinds = append(wantKinds, row.notice.Kind)
	}
	if !slices.Equal(got, wantKinds) {
		t.Fatalf("issue posts %v, want %v", got, wantKinds)
	}
	for i, row := range want {
		carried := "\n\n" + string(row.notice.Kind) + ": " + row.notice.Reason
		if !strings.Contains(posts[i], carried) || !strings.Contains(posts[i], record.MessageMarker(row.id)) {
			t.Fatalf("the %s post on %s is %q; want outbox row %d's marker and its words %q", row.notice.Kind, issue, posts[i], row.id, carried)
		}
	}
	requireNoFallbackAlerts(t, outputs.alerts)
}

func textLines(logged, text string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, text) {
			lines = append(lines, line)
		}
	}
	return lines
}
