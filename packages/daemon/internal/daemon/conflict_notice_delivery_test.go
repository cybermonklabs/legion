package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAHeldConflictNoticeRetriedAfterUpgradeDoesNotStoreAnotherCopy(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	natsURL := testnats.URL(t)
	listener := startIdleRigListener(t, natsURL, "held-notice-compatibility")
	publisher := notify.New(listener.url, "")
	runner, id, topic := queueConflictNoticeOn(t, publisher)
	leased := claimedRow(t, runner, id)
	if leased.LeaseUntil == nil {
		t.Fatal("the prior daemon's send must leave a leased row to retry")
	}

	token := mustClaimToken(t, leased.Issue, claim.RoleTester)
	launch := runner.supervisedClaim(token)
	session := launch.Session
	if status, body := listener.call("/v1/interests/subscribe", map[string]any{
		"session_id": session, "title": "tester", "topics": []string{}, "self_subscribed": true,
		"capabilities": []string{"prompt_async"}, "delivery": map[string]any{"consumer": true, "epoch": session + "-epoch"},
	}); status != http.StatusOK {
		t.Fatalf("register %s: %d %s", session, status, body)
	}
	if status, body := listener.call("/v1/roles/set", map[string]any{
		"role": string(token), "session_id": session,
	}); status != http.StatusOK {
		t.Fatalf("claim %s for %s: %d %s", token, session, status, body)
	}

	stream, err := workflowJetStream(t, natsURL).Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	const body = "Pull request https://github.com/acme/widgets/pull/86 at sha-1 conflicts with main. The merger handles the conflict during merging."
	latest := func() (uint64, listenerwire.Envelope) {
		t.Helper()
		stored, err := stream.GetLastMsgForSubject(ctx, idleRigAgentSubjectPrefix+session)
		if err != nil {
			t.Fatalf("read the last forward to %s: %v", session, err)
		}
		var copy listenerwire.Envelope
		if err := json.Unmarshal(stored.Data, &copy); err != nil || copy.Topic != topic || copy.PayloadSummary != body {
			t.Fatalf("last forward to %s: %+v (%v), want %q on %s", session, copy, err, body, topic)
		}
		return stored.Sequence, copy
	}
	send := func(key string) (uint64, listenerwire.Envelope) {
		t.Helper()
		if holder, err := publisher.Publish(ctx, topic, body, body, key); err != nil || holder != session {
			t.Fatalf("publish under %q reached %q (%v), want %q", key, holder, err, session)
		}
		return latest()
	}

	legacyKey := fmt.Sprintf("legion-outbox:%d:%d", id, leased.CreatedAt.UnixMicro())
	control, _ := send(legacyKey + ":different-key")
	first, prior := send(legacyKey)
	if first <= control {
		t.Fatalf("different keys stored at sequences %d and %d, want two forwards of the same text", control, first)
	}

	runner.now = func() time.Time { return leased.LeaseUntil.Add(time.Second) }
	var retries []listenerwire.PublishRequest
	runner.notices = notify.NewWithTransport(listener.url, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish" {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			defer body.Close()
			var retry listenerwire.PublishRequest
			if err := json.NewDecoder(body).Decode(&retry); err != nil {
				return nil, err
			}
			retries = append(retries, retry)
		}
		return http.DefaultTransport.RoundTrip(req)
	}))
	if err := runner.runRow(ctx, leased); err != nil {
		t.Fatalf("retry held conflict notice: %v", err)
	}
	if after, stored := latest(); after != first {
		t.Fatalf("the retry stored another forward at %d under %q; want only the prior forward at %d under %q",
			after, stored.DedupeKey, first, prior.DedupeKey)
	}
	if len(retries) != 1 || retries[0].Topic != topic || retries[0].DedupeKey != legacyKey || retries[0].Message != body {
		t.Fatalf("retry requests = %+v, want the prior publish under %q on %s with the same text", retries, legacyKey, topic)
	}
	if _, queued := outboxRowOf(t, runner.pool, id); queued {
		t.Fatal("the retry did not finish the row")
	}
	if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := runner.records.PullRequestRowOnBranch(ctx, tx, leased.Issue, claim.IssueBranch(leased.Issue))
		if err != nil {
			return err
		}
		if pr == nil || pr.ConflictNotice == nil || !pr.ConflictNotice.Delivered || pr.ConflictNotice.SentLaunch != launch.Generation {
			return fmt.Errorf("the retry did not credit delivery to launch %d of %s", launch.Generation, token)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConflictNoticeWaitsForThePhaseOwner(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, key, claim.RoleTester))
	publisher.setAbsent(topic)
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ReadAt: time.Now().Add(-2 * time.Minute)}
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
	want := record.ConflictNotice(&record.PullRequest{Repo: "acme/widgets", Number: 86, HeadSHA: "sha-1", Base: "main"})
	if len(delivered) != 1 || delivered[0].topic != topic || delivered[0].message != want {
		t.Fatalf("delivered %+v, want one conflict notice to the tester once its session holds the role", delivered)
	}

	relaunchConflictRecipient(t, machine)
	drainAt(t, runner, 12*time.Minute, "a later tester launch holds the role")
	drainAt(t, runner, 16*time.Minute, "the later launch has already been told")
	if _, delivered := publisher.snapshot(); len(delivered) != 2 || delivered[1].topic != topic || delivered[1].message != want {
		t.Fatalf("delivered %+v, want one notice at each of the two launches", delivered)
	}

	relaunchConflictRecipient(t, machine)
	applyFact(t, pool, "github", "head-replaced", intake.PullRequestSynchronized{
		Repo: read.Repo, Number: read.Number, Branch: "legion/" + key, Base: read.Base, HeadSHA: "sha-2", Before: read.HeadSHA,
	}, engine)
	drainAt(t, runner, 20*time.Minute, "the queued conflict no longer applies")
	if _, delivered := publisher.snapshot(); len(delivered) != 2 {
		t.Fatalf("delivered %+v after the head moved, want no stale notice", delivered)
	}
}

func relaunchConflictRecipient(t *testing.T, machine *supervise.Machine) {
	t.Helper()
	ctx := t.Context()
	previous := machine.Claim()
	if err := machine.Handle(ctx, supervise.RequestStop{Claim: previous.Token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("stop the previous launch: %v", err)
	}
	testwait.Returns(t, "the previous launch to stop", machine.Wait)
	if err := machine.Handle(ctx, supervise.RequestAskedRetry{Claim: previous.Token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("retry the conflict notice recipient: %v", err)
	}
	testwait.Returns(t, "the recipient to begin its new launch", machine.Wait)
	launch := machine.Claim()
	if launch.State != supervise.StateLaunching || launch.Generation <= previous.Generation {
		t.Fatalf("after the retry the recipient is %s at launch %d, want it launching past %d", launch.State, launch.Generation, previous.Generation)
	}
	for _, event := range []supervise.Event{
		supervise.StreamHello{Claim: launch.Token, Generation: launch.Generation},
		supervise.RequestRegister{Claim: launch.Token, Generation: launch.Generation, Session: launch.Session, SessionFile: launch.SessionFile},
		supervise.RequestReady{Claim: launch.Token, Generation: launch.Generation, Session: launch.Session},
	} {
		if err := machine.Handle(ctx, event); err != nil {
			t.Fatalf("bring up launch %d: handle %T: %v", launch.Generation, event, err)
		}
	}
	testwait.Returns(t, "the new launch to be ready", machine.Wait)
}

func TestUndeliveredConflictNoticeFollowsThePhase(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: mustClaimToken(t, key, claim.RoleTester)})
	}); err != nil {
		t.Fatalf("record the tester's phase: %v", err)
	}
	seedEntryRun(t, pool, key, claim.RoleTester, record.RunEntry{Entry: 1}, time.Time{})
	publisher.setAbsent(notify.RoleTopicPrefix + string(mustClaimToken(t, key, claim.RoleTester)))
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	applyCompletion(t, pool, "tester-passed", intake.HandoffComplete{Issue: key, Generation: 1, Role: claim.RoleTester,
		Claim: mustClaimToken(t, key, claim.RoleTester), Commit: read.HeadSHA, Verdict: "pass", Summary: "tested", HandoffRecord: "test-1", HandoffVersion: 1}, engine)
	if recorded, err := issueRecord(ctx, pool, runner.records, key, ""); err != nil || recorded.issue == nil || recorded.issue.Phase != phase.Reviewing {
		t.Fatalf("issue after the tester's pass: %+v, %v; want reviewing", recorded.issue, err)
	}

	token := launchedClaim(t, sup, key, key, claim.RoleReviewer)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the reviewer has no claim")
	}
	publisher.holdBy(func() string { return machine.Claim().Session })
	drainAt(t, runner, 4*time.Minute, "the reviewer owns the conflicting head")
	_, delivered := publisher.snapshot()
	want := record.ConflictNotice(&record.PullRequest{Repo: read.Repo, Number: read.Number, HeadSHA: read.HeadSHA, Base: read.Base}) +
		machine.Claim().ReviewContract(false)
	var topics []string
	for _, message := range delivered {
		if message.message == want {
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
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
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
		ReadAt: time.Now().Add(-2 * time.Minute)}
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
	runner, _, pool, _ := conflictNoticeRunner(t, publisher)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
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
			Mergeable: step.mergeable, MergeState: step.state,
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
