package daemon

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const laneRoot, laneStopSource = "LEGION-380", "OTHER-1"

func publicLane(kind string) string {
	return "notifications.dispatch.issue.LEGION." + laneRoot + "." + kind
}

func privateLane(kind string) string { return "private.LEGION." + publicLane(kind) }

func legacyLane(kind string) string { return "notifications.dispatch.issue." + laneRoot + "." + kind }

type handedHint struct {
	hint intake.IssueHint
	done func(error)
}

type countedStops struct{ applied atomic.Int64 }

func (c *countedStops) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, stop := fact.(intake.StopReached); stop {
		c.applied.Add(1)
	}
	return intake.Result{}, nil
}

// laneRig is a daemon's Dispatch intake and issue worker over one running issue. The issue's log
// holds an edit at 1, a stop notice at 2 and an edit at 3. The test applies each hint by itself.
type laneRig struct {
	ctx     context.Context
	scoped  bool
	pool    *store.Pool
	records *record.Postgres
	queue   *taskIssueQueue
	stops   *countedStops
	handed  chan handedHint
	js      jetstream.JetStream
	stream  jetstream.Stream
	notice  json.RawMessage
	edited  json.RawMessage
}

func newLaneRig(t *testing.T, scoped bool) *laneRig {
	t.Helper()
	ctx := testwait.Context(t)
	r := &laneRig{ctx: ctx, scoped: scoped, pool: isolatedOutboxPool(t), records: record.NewStore(), stops: &countedStops{}, handed: make(chan handedHint, 2)}
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: laneRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: laneRoot, Title: laneRoot, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
	if _, err := r.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, $3, 1, 'ses-root', '/sessions/root.jsonl', 'idle', 0, 0, 0, 0)`,
		string(mustClaimToken(t, laneRoot, claim.RoleImplementer)), laneRoot, string(claim.RoleImplementer)); err != nil {
		t.Fatalf("seed the implementer claim of %s: %v", laneRoot, err)
	}

	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	edit := func(seq int64) json.RawMessage {
		return issueEvent(laneRoot, seq, "issue.updated", person, map[string]any{"key": laneRoot, "title": laneRoot, "status": "in_progress",
			"rank": "U", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "changed": []string{"title"}})
	}
	r.notice = issueEvent(laneRoot, 2, intake.StopReachedEventType, person, map[string]any{"by": laneStopSource, "by_seq": 14, "cause": "backlog"})
	r.edited = edit(3)
	log := []json.RawMessage{edit(1), r.notice, r.edited}
	snapshot := dispatch.WorkflowSnapshot{Issue: laneRoot, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 3}
	board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1001: log[0], 1002: log[1], 1003: log[2]}},
		log: map[string][]json.RawMessage{laneRoot: log}, snapshot: &snapshot}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	r.queue = nativeStopQueue(t, r.pool, r.records, board, engine, r.stops)
	r.queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

	r.js = testnats.JetStream(t)
	r.stream = testnats.CreateStream(t, r.js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS",
		Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	consumers, err := intake.OpenConsumers(ctx, r.js, r.pool, intake.ConsumerSpec{
		Project: "LEGION", Scoped: scoped, AckWait: time.Minute, Logger: quietLogger(), ReadDispatchEvent: board.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the order of an issue's two lanes"),
		HandoffIssue: func(_ context.Context, hint intake.IssueHint, done func(error)) bool {
			r.handed <- handedHint{hint, done}
			return true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	if err := consumers.StartDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *laneRig) publish(t *testing.T, subject string, id int64, event json.RawMessage, visibility string, revision int64) {
	t.Helper()
	var frame map[string]any
	if err := json.Unmarshal(event, &frame); err != nil {
		t.Fatal(err)
	}
	frame["project"], frame["sent_visibility"], frame["sent_revision"] = "LEGION", visibility, revision
	stamped, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(dispatchEnvelope(subject, id, stamped))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.Publish(r.ctx, subject, data); err != nil {
		t.Fatalf("publish on %s: %v", subject, err)
	}
}

func (r *laneRig) apply(t *testing.T, read handedHint, revision int64) {
	t.Helper()
	if read.hint.Issue != laneRoot || read.hint.Revision != revision || read.hint.Event != 1000+revision {
		t.Fatalf("the issue worker was handed %+v, want %s at %d", read.hint, laneRoot, revision)
	}
	err := r.queue.reconcile(r.ctx, read.hint)
	read.done(err)
	if err != nil {
		t.Fatalf("the worker's read of %s at %d: %v", laneRoot, revision, err)
	}
}

func (r *laneRig) assertStoppedOnce(t *testing.T, after string) {
	t.Helper()
	seen, err := store.ReadOnly(r.ctx, r.pool, "read the receipts of "+laneRoot, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
		return r.records.StopsSeen(ctx, tx, laneRoot)
	})
	if err != nil {
		t.Fatal(err)
	}
	got, releases, applied := readIssue(t, r.pool, laneRoot), releasesOf(t, r.pool, laneRoot, claim.RoleImplementer), r.stops.applied.Load()
	if got.StoppedBy != laneStopSource || seen[laneStopSource].BySeq != 14 || len(releases) != 1 || applied != 1 {
		t.Fatalf("after %s, %s is stopped by %q with receipt %d, releases %+v and %d applied notices; want it stopped once by %s at 14",
			after, laneRoot, got.StoppedBy, seen[laneStopSource].BySeq, releases, applied, laneStopSource)
	}
}

func (r *laneRig) assertAllAcknowledged(t *testing.T) {
	t.Helper()
	names := []string{"legion-go-LEGION-dispatch"}
	if r.scoped {
		names = append(names, consumernames.DaemonConsumerName("LEGION", consumernames.DaemonPrivateDispatch))
	}
	for _, name := range names {
		testwait.Eventually(t, "every message of "+name+" to be acknowledged", func() bool {
			consumer, err := r.stream.Consumer(r.ctx, name)
			return err == nil && consumer.CachedInfo().NumPending == 0 && consumer.CachedInfo().NumAckPending == 0
		})
	}
	var open int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from intake_failures`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("the two deliveries left %d intake failures (%v), want none", open, err)
	}
}

// TestAnIssuesEventsAcrossAChangeOfVisibilityApplyOnceInOrder publishes a stop notice at 2 on one
// lane and an edit at 3 on the other. A scoped daemon reads the lanes through two durables, so the
// edit reaches the issue worker first there.
func TestAnIssuesEventsAcrossAChangeOfVisibilityApplyOnceInOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		scoped              bool
		before, after       func(string) string
		beforeAs, afterAs   string
		beforeRev, afterRev int64
	}{
		{name: "made private, the default daemon", before: publicLane, beforeAs: "public", after: privateLane, afterAs: "private", afterRev: 1},
		{name: "made private, a scoped daemon", scoped: true, before: publicLane, beforeAs: "public", after: privateLane, afterAs: "private", afterRev: 1},
		{name: "made public, the default daemon", before: privateLane, beforeAs: "private", beforeRev: 1, after: publicLane, afterAs: "public", afterRev: 2},
		{name: "made public, a scoped daemon", scoped: true, before: privateLane, beforeAs: "private", beforeRev: 1, after: publicLane, afterAs: "public", afterRev: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLaneRig(t, tc.scoped)
			r.publish(t, tc.before(intake.StopReachedEventType), 1002, r.notice, tc.beforeAs, tc.beforeRev)
			first := testwait.Receive(t, "the stop notice before the change of visibility", r.handed)
			if !tc.scoped {
				r.apply(t, first, 2)
				r.assertStoppedOnce(t, "the notice")
			}
			r.publish(t, tc.after("issue.updated"), 1003, r.edited, tc.afterAs, tc.afterRev)
			second := testwait.Receive(t, "the edit after the change of visibility", r.handed)
			r.apply(t, second, 3)
			r.assertStoppedOnce(t, "the edit")
			if tc.scoped {
				r.apply(t, first, 2)
				r.assertStoppedOnce(t, "the notice that arrived late")
			}
			r.assertAllAcknowledged(t)
		})
	}
}

// TestACopyOnTheLegacySubjectBesideAPrivateOneAppliesOnce gives the stream one stop notice twice: a
// private copy, and a copy on the legacy subject. A send whose answer was lost leaves both when the
// project's visibility changed before the retry.
func TestACopyOnTheLegacySubjectBesideAPrivateOneAppliesOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		scoped              bool
		first, second       func(string) string
		firstAs, secondAs   string
		firstRev, secondRev int64
	}{
		{name: "private first, the default daemon", first: privateLane, firstAs: "private", firstRev: 1, second: legacyLane, secondAs: "public", secondRev: 2},
		{name: "private first, a scoped daemon", scoped: true, first: privateLane, firstAs: "private", firstRev: 1, second: legacyLane, secondAs: "public", secondRev: 2},
		{name: "legacy first, the default daemon", first: legacyLane, firstAs: "public", second: privateLane, secondAs: "private", secondRev: 1},
		{name: "legacy first, a scoped daemon", scoped: true, first: legacyLane, firstAs: "public", second: privateLane, secondAs: "private", secondRev: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLaneRig(t, tc.scoped)
			r.publish(t, tc.first(intake.StopReachedEventType), 1002, r.notice, tc.firstAs, tc.firstRev)
			r.apply(t, testwait.Receive(t, "the first copy of the notice", r.handed), 2)
			r.assertStoppedOnce(t, "the first copy")
			r.publish(t, tc.second(intake.StopReachedEventType), 1002, r.notice, tc.secondAs, tc.secondRev)
			r.apply(t, testwait.Receive(t, "the second copy of the notice", r.handed), 2)
			r.assertStoppedOnce(t, "the second copy")
			r.assertAllAcknowledged(t)
		})
	}
}
