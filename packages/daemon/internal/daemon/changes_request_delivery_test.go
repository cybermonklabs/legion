package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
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
		name     string
		approved bool
		clear    func(context.Context, pgx.Tx, *workflow.Engine, time.Time) error
	}{
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		{name: "approved, then the tree's clear", approved: true, clear: clearTree},
		{name: "approved, then the issue's clear", approved: true, clear: clearIssue},
		{name: "not approved, then the tree's clear", clear: clearTree},
=======
		{name: "for the architect, approved, then the tree's clear", approved: true, clear: clearTree},
		{name: "for the architect, approved, then the issue's clear", approved: true, clear: clearIssue},
		{name: "for the architect, not approved, then the tree's clear", clear: clearTree},
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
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
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
=======
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool,
				dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool),
				project: "legion", gatedSteps: steps, now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			for run := range 2 {
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run %d before the clear: %v", run, err)
				}
			}
			request := soleNoticeRow(t, pool, "design-changes-requested")
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			if told := len(architectNotices(t, publisher)) + controllerPublished(publisher); told != 0 {
				t.Fatalf("told %d notices before the clear, want the request's row %d waiting",
					told, request.id)
=======
			if told := architectNotices(t, publisher); len(told) != 0 {
				t.Fatalf("told %v before the clear, want the request's row %d waiting", told, request.id)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
			}

			clock = clock.Add(time.Minute)
			if tc.approved {
				applyFacts(t, pool, engine, []intake.Fact{approved})
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return tc.clear(ctx, tx, engine, clock)
			}); err != nil {
				t.Fatalf("clear the generation: %v", err)
			}

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			publisher.holds(legionController, "ses_controller")
			publisher.setAbsent()
			left := func() int {
				return outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindNotice) +
					outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindControllerNotice)
			}
=======
			publisher.setAbsent()
			left := func() int { return outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindNotice) }
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
			for run := 0; run < 5 && left() > 0; run++ {
				clock = clock.Add(time.Hour)
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run %d after the clear: %v", run, err)
				}
			}
			if rows := left(); rows != 0 {
				t.Fatalf("%d notice rows of LEGION-1 left, want every row finished; log %s", rows, logged.String())
			}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			want := []record.NoticeKind{"design-changes-requested"}
			if tc.approved {
				want = []record.NoticeKind{"design-approved"}
			}
			if told := architectNotices(t, publisher); !reflect.DeepEqual(told, want) {
				t.Fatalf("told %v, want %v; runner's log %s", told, want, logged.String())
=======
			want := record.NoticeKind("design-changes-requested")
			if tc.approved {
				want = "design-approved"
			}
			if told := architectNotices(t, publisher); !slices.Equal(told, []record.NoticeKind{want}) {
				t.Fatalf("told %v, want %s; runner's log %s", told, want, logged.String())
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
			}
			finished := textLines(cleared.String(), `msg="workflow: a queued changes request `+
				`finished unpublished at its generation's clear: the person's approval followed it"`)
			if !tc.approved {
				if len(finished) != 0 {
					t.Fatalf("the clear logged %q, want no changes request finished", finished)
				}
				return
			}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			kind := record.OutboxKindNotice
=======
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
			line := fmt.Sprintf("row=%d kind=%s issue=LEGION-1 root=LEGION-1 "+
				"ref=dispatch://LEGION-1/spec version=3 approved=3", request.id, record.OutboxKindNotice)
			if len(finished) != 1 || !strings.Contains(finished[0], line) ||
				!strings.Contains(finished[0], "level=INFO") {
				t.Fatalf("the clear logged %q, want one Info line naming %s", finished, line)
			}
		})
	}
}

func TestAKeptChangesRequestStandsOnceTheGateLeavesItsDocument(t *testing.T) {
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
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool,
				dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool),
				project: "legion", gatedSteps: steps, now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			for run := range 2 {
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run %d before the clear: %v", run, err)
				}
			}
			kept := keptDecisions(t, pool, records, "LEGION-1")
			if len(kept) != 1 || kept[0].Decision != record.DecisionDesignChangesRequested || kept[0].Artifact != "artifact-1" {
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
				t.Fatalf("before the clear the tree keeps %#v; want the request kept, with the document reviewed", kept)
=======
				t.Fatalf("before the clear the tree keeps %#v, want the request including the document reviewed", kept)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
			}

			clock = clock.Add(time.Minute)
			applyFacts(t, pool, engine, []intake.Fact{movedGate(reviewed.Add(5 * time.Minute))})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return tc.clear(ctx, tx, engine, clock)
			}); err != nil {
				t.Fatalf("clear the generation: %v", err)
			}
			kept = keptDecisions(t, pool, records, "LEGION-1")
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			if len(kept) != 1 || kept[0].Decision != record.DecisionDesignChangesRequested {
				t.Fatalf("after %s the tree keeps %#v; want the request to stand: the approval "+
					"of artifact-2 answers no review of artifact-1", tc.name, kept)
			}

			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			publisher.holds(legionController, "ses_controller")
			left := func() int {
				return outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindNotice) +
					outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindControllerNotice)
			}
			for run := 0; run < 5 && left() > 0; run++ {
				clock = clock.Add(time.Hour)
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("run %d after the clear: %v", run, err)
				}
			}
			if rows := left(); rows != 0 {
				t.Fatalf("%d notice and controller rows of LEGION-1 left, want every row finished; log %s",
					rows, logged.String())
			}
			if told := controllerPublished(publisher); told != 0 {
				t.Fatalf("told the controller %d notices, want none; log %s", told, logged.String())
=======
			if len(kept) != 1 || kept[0].Decision != record.DecisionDesignChangesRequested || kept[0].Artifact != "artifact-1" {
				t.Fatalf("after %s the tree keeps %#v, want the request to stand after approval of a different document", tc.name, kept)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
			}
		})
	}
}

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
// controllerPublished counts the notices published on the controller's role topic.
func controllerPublished(publisher *holderPublisher) int {
	_, delivered := publisher.snapshot()
	told := 0
	for _, published := range delivered {
		if published.topic == controllerRoleTopic {
			told++
		}
	}
	return told
}

=======
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
func textLines(logged, text string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, text) {
			lines = append(lines, line)
		}
	}
	return lines
}
