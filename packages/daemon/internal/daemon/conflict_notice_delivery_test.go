package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestConflictNoticeWaitsForThePhaseOwner(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, key, claim.RoleTester))
	publisher.setAbsent(topic)
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Rules: &record.BaseRules{Required: []string{"ci"}}, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	drainAt(t, runner, 0, "the conflict was confirmed before the tester started")
	if _, delivered := publisher.snapshot(); len(delivered) != 0 {
		t.Fatalf("published %+v before a session held the tester role", delivered)
	}

	token := launchedClaim(t, sup, key, key, claim.RoleTester)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the tester has no claim")
	}
	publisher.setAbsent()
	publisher.holdBy(func() string { return machine.Claim().Session })
	drainAt(t, runner, 4*time.Minute, "the tester's launch holds the role")
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-repeat", read, engine)
	drainAt(t, runner, 8*time.Minute, "another read of the same conflict")
	_, delivered := publisher.snapshot()
	want := record.ConflictNotice(key, &record.PullRequest{Repo: "acme/widgets", Number: 86, HeadSHA: "sha-1", Base: "main"})
	told := func(sent outboxPublish) bool {
		return sent.message == noticeSummary(texts.ConflictNotice, key) && reflect.DeepEqual(sent.payload, &want)
	}
	if len(delivered) != 1 || delivered[0].topic != topic || !told(delivered[0]) {
		t.Fatalf("delivered %+v, want one conflict notice to the tester once its session holds the role", delivered)
	}

	if err := endedAndRetried(machine, true); err != nil {
		t.Fatal(err)
	}
	drainAt(t, runner, 12*time.Minute, "a later tester launch holds the role")
	drainAt(t, runner, 16*time.Minute, "the later launch has already been told")
	if _, delivered := publisher.snapshot(); len(delivered) != 2 || delivered[1].topic != topic || !told(delivered[1]) {
		t.Fatalf("delivered %+v, want one notice at each of the two launches", delivered)
	}

	if err := endedAndRetried(machine, true); err != nil {
		t.Fatal(err)
	}
	applyFact(t, pool, "github", "head-replaced", intake.PullRequestSynchronized{
		Repo: read.Repo, Number: read.Number, Branch: "legion/" + key, Base: read.Base, HeadSHA: "sha-2", Before: read.HeadSHA,
	}, engine)
	drainAt(t, runner, 20*time.Minute, "the queued conflict no longer applies")
	if _, delivered := publisher.snapshot(); len(delivered) != 2 {
		t.Fatalf("delivered %+v after the head moved, want no stale notice", delivered)
	}
}

func TestUndeliveredConflictNoticeFollowsThePhase(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: "tester-claim", Entry: 1})
	}); err != nil {
		t.Fatalf("record the tester's phase: %v", err)
	}
	publisher.setAbsent(notify.RoleTopicPrefix + string(mustClaimToken(t, key, claim.RoleTester)))
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Rules: &record.BaseRules{Required: []string{"ci"}}, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	applyFact(t, pool, "api", "tester-passed", intake.HandoffComplete{Issue: key, Generation: 1, Role: claim.RoleTester,
		Claim: "tester-claim", Commit: read.HeadSHA, Verdict: "pass", Summary: "tested", HandoffRecord: "test-1", HandoffVersion: 1}, engine)
	if issue, _, err := issueRecord(ctx, pool, runner.records, key); err != nil || issue == nil || issue.Phase != phase.Reviewing {
		t.Fatalf("issue after the tester's pass: %+v, %v; want reviewing", issue, err)
	}

	// The reviewer now owns the phase, but the old notice has never had a delivery attempt.
	token := launchedClaim(t, sup, key, key, claim.RoleReviewer)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the reviewer has no claim")
	}
	publisher.holdBy(func() string { return machine.Claim().Session })
	drainAt(t, runner, 4*time.Minute, "the reviewer owns the conflicting head")
	_, delivered := publisher.snapshot()
	want := record.ConflictNotice(key, &record.PullRequest{Repo: read.Repo, Number: read.Number, HeadSHA: read.HeadSHA, Base: read.Base})
	var topics []string
	for _, message := range delivered {
		if message.message == noticeSummary(texts.ConflictNotice, key) && reflect.DeepEqual(message.payload, &want) {
			topics = append(topics, message.topic)
		}
	}
	if len(topics) != 1 || topics[0] != notify.RoleTopicPrefix+string(token) {
		t.Fatalf("conflict notice topics = %v, want one to the new phase owner", topics)
	}
}

func TestConflictNoticeReplaysWhenTheFirstDeliveryNamesNoHolder(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
	token := launchedClaim(t, sup, key, key, claim.RoleTester)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the tester has no claim")
	}
	calls := 0
	publisher.holdBy(func() string {
		calls++
		if calls == 1 {
			return ""
		}
		return machine.Claim().Session
	})
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Rules: &record.BaseRules{}, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	drainAt(t, runner, 4*time.Minute, "the first publish named no holder")
	drainAt(t, runner, 8*time.Minute, "the current launch received the replay")
	_, delivered := publisher.snapshot()
	if len(delivered) != 2 || delivered[0].holder != "" || delivered[1].holder != machine.Claim().Session ||
		delivered[0].topic != notify.RoleTopicPrefix+string(token) || delivered[1].topic != delivered[0].topic {
		t.Fatalf("publishes = %+v, want an unnamed holder followed by one delivery to the current tester", delivered)
	}
}

func TestConflictNoticeRequeuesAfterTheSameHeadConflictsAgain(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, _, pool, _ := mergeForwardRunner(t, publisher, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
	first := time.Now().Add(-5 * time.Minute)
	for i, step := range []struct {
		id        string
		mergeable record.Mergeability
		state     record.MergeState
	}{
		{"first-read", record.MergeabilityConflicting, record.MergeStateDirty},
		{"confirmed", record.MergeabilityConflicting, record.MergeStateDirty},
		{"cleared", record.MergeabilityMergeable, record.MergeStateClean},
		{"conflicting-again", record.MergeabilityConflicting, record.MergeStateDirty},
		{"confirmed-again", record.MergeabilityConflicting, record.MergeStateDirty},
	} {
		applyFact(t, pool, "github", step.id, intake.PullRequestMergeability{
			Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1", ReadAt: first.Add(time.Duration(i) * time.Minute),
			Mergeable: step.mergeable, MergeState: step.state, Rules: &record.BaseRules{},
		}, engine)
		if step.id == "cleared" {
			drainAt(t, runner, 4*time.Minute, "the head no longer conflicts")
			if rows := roleMessageRows(t, pool, key); len(rows) != 0 {
				t.Fatalf("messages after conflict cleared = %+v, want none", rows)
			}
		}
	}
	if rows := roleMessageRows(t, pool, key); len(rows) != 1 {
		t.Fatalf("messages after conflict returned = %+v, want one", rows)
	}
}

// A conflict notice main's release queued is a role message with its body and its conflict
// delivery and no kind. The runner publishes it once as its body, at the urgency the list gives the
// conflict notice for the tester, under the kind's summary, and the workflow tells the conflict
// once: the queued row stands for the notice until it is delivered, and a later read of the same
// conflict queues no other.
func TestAConflictNoticeAnEarlierReleaseQueuedIsPublishedOnceAsItsBody(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const body = "Pull request https://github.com/acme/widgets/pull/86 at sha-1 conflicts with main. No merge forward request is open."
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, key, claim.RoleTester))
	publisher.setAbsent(topic)
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Rules: &record.BaseRules{Required: []string{"ci"}}, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	rows := roleMessageRows(t, pool, key)
	if len(rows) != 1 {
		t.Fatalf("role messages after the confirmed conflict = %+v, want the one conflict notice", rows)
	}
	if _, err := pool.Exec(context.Background(), `update outbox
		set payload = jsonb_build_object('role', payload->'role', 'body', $2::text, 'conflict', payload->'conflict')
		where id = $1`, rows[0].ID, body); err != nil {
		t.Fatalf("write the row as main's release queued it: %v", err)
	}

	token := launchedClaim(t, sup, key, key, claim.RoleTester)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the tester has no claim")
	}
	publisher.setAbsent()
	publisher.holdBy(func() string { return machine.Claim().Session })
	drainAt(t, runner, 4*time.Minute, "the tester's launch holds the role")
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-repeat", read, engine)
	drainAt(t, runner, 8*time.Minute, "another read of the same conflict")
	_, delivered := publisher.snapshot()
	want := outboxPublish{topic: topic, message: noticeSummary(texts.ConflictNotice, key), key: record.OutboxKey(rows[0].ID), payload: body,
		urgency: texts.UrgencyOf(texts.ConflictNotice, claim.RoleTester, texts.Variant{}), holder: machine.Claim().Session}
	if len(delivered) != 1 || !reflect.DeepEqual(delivered[0], want) {
		t.Fatalf("delivered %+v, want one publish %+v of the row's body", delivered, want)
	}
	if rows := roleMessageRows(t, pool, key); len(rows) != 0 {
		t.Fatalf("role messages after the delivery and a later read of the conflict = %+v, want none", rows)
	}
}
