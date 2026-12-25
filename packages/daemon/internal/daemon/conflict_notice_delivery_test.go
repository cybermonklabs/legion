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
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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
	runner, _, _, id, _ := queueConflictNoticeOn(t, publisher)
	leased := claimedRow(t, runner, id)
	if leased.LeaseUntil == nil {
		t.Fatal("the prior daemon's send must leave a leased row to retry")
	}

	token := mustClaimToken(t, leased.Issue, claim.RoleTester)
	topic := notify.RoleTopicPrefix + string(token)
	launch := runner.supervisedClaim(token)
	session := launch.Session
	if _, err := runner.pool.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)`,
		terminalSource, terminalEventID(launch.Claim, supervise.StateReady), leased.CreatedAt.Add(-time.Second)); err != nil {
		t.Fatalf("record launch %d ready before the prior daemon's publish: %v", launch.Generation, err)
	}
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
	if _, queued := outboxRowOf(t, runner.pool, id); !queued {
		t.Fatal("the retry ended the row before the tester took the stored copy")
	}
	credited := func(want uint64) {
		t.Helper()
		if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			pr, err := runner.records.PullRequestRowOnBranch(ctx, tx, leased.Issue, claim.IssueBranch(leased.Issue))
			if err != nil {
				return err
			}
			if pr == nil || pr.ConflictNotice == nil || pr.ConflictNotice.Delivered != (want != 0) || pr.ConflictNotice.SentLaunch != want {
				return fmt.Errorf("the conflict notice did not record launch %d of %s (zero means no credit)", want, token)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	credited(0)
	take := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: string(token), Session: session, Key: legacyKey, At: runner.now()}
	if _, err := intake.ApplyFact(ctx, runner.pool, "envoy", "tester-took-legacy-conflict", take, noticeReports{r: runner}); err != nil {
		t.Fatalf("apply the tester's take of the original forward: %v", err)
	}
	if err := runner.runRow(ctx, leased); err != nil {
		t.Fatalf("settle the conflict notice after its take: %v", err)
	}
	if _, queued := outboxRowOf(t, runner.pool, id); queued || len(retries) != 1 {
		t.Fatalf("after the take: row queued = %t, publish requests = %+v; want a finished row and no further publish", queued, retries)
	}
	credited(launch.Generation)
}

func TestConflictNoticeWaitsForThePhaseOwner(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	outputs := captureNoticeOutputs(t, runner)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: mustClaimToken(t, key, claim.RoleTester)})
	}); err != nil {
		t.Fatalf("record the tester's phase: %v", err)
	}
	seedEntryRun(t, pool, key, claim.RoleTester, record.RunEntry{Entry: 1}, time.Time{})
	openTree(t, pool, "legion", key)
	runner.coreNow = runner.now
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	token := mustClaimToken(t, key, claim.RoleTester)
	topic := notify.RoleTopicPrefix + string(token)
	publisher.setAbsent(topic)
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	conflictRow := func() record.OutboxRow {
		t.Helper()
		rows := roleMessageRows(t, pool, key)
		if len(rows) != 1 {
			t.Fatalf("conflict rows = %+v, want one", rows)
		}
		return rows[0]
	}
	first := conflictRow()
	firstKey := rowKey(t, pool, first.ID)
	want := record.ConflictNotice(&record.PullRequest{Repo: read.Repo, Number: read.Number, HeadSHA: read.HeadSHA, Base: read.Base})
	machine, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
		Token: token, Project: "legion", Tree: key, Issue: key, Role: claim.RoleTester, State: supervise.StateQueued,
	}, "")
	if err != nil {
		t.Fatalf("create the tester's claim: %v", err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(t.Context(), supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("launch the tester: %v", err)
	}
	machine.Wait()
	drainAt(t, runner, 0, "the tester's launch has not registered")
	if attempts, stored := publisher.snapshot(); attempts != 0 || len(stored) != 0 || conflictRow().ID != first.ID {
		t.Fatalf("before registration: %d attempts, stored %+v; want no publish and the original row %d still owed", attempts, stored, first.ID)
	}
	readyClaimAs(t, sup, token, claim.RoleTester, "ses-tester")
	machine.Wait()
	credited := func(wantLaunch uint64) {
		t.Helper()
		var pr *record.PullRequest
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			pr, err = runner.records.PullRequestRowByNumber(ctx, tx, read.Repo, read.Number)
			return err
		}); err != nil || pr == nil {
			t.Fatalf("read the conflicting pull request: %+v, %v", pr, err)
		}
		state := pr.ConflictNotice
		if state == nil || state.Owner != token || state.Head != read.HeadSHA ||
			state.Delivered != (wantLaunch != 0) || state.SentLaunch != wantLaunch {
			t.Fatalf("conflict notice state = %+v, want only launch %d credited for %s at %s (0 means not taken)", state, wantLaunch, token, read.HeadSHA)
		}
	}
	publisher.setAbsent()
	publisher.holdBy(func() string { return machine.Claim().Session })
	drainAt(t, runner, 4*time.Minute, "the tester's launch holds the role")
	live := machine.Claim()
	attempts, stored := publisher.snapshot()
	if live.Generation != 1 || live.Session == "" || conflictRow().ID != first.ID ||
		attempts != 1 || len(stored) != 1 || stored[0].topic != topic || stored[0].message != want ||
		stored[0].holder != live.Session || stored[0].key != firstKey {
		t.Fatalf("launch %d/%q: %d attempts, stored %+v; want one stored copy of original row %d for the registered tester", live.Generation, live.Session, attempts, stored, first.ID)
	}
	credited(0)
	sessionsTakeDelivered(t, runner, stored, runner.now())
	credited(1)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-repeat", read, engine)
	drainAt(t, runner, 8*time.Minute, "another read of the same conflict")
	if attempts, stored := publisher.snapshot(); attempts != 1 || len(stored) != 1 || len(roleMessageRows(t, pool, key)) != 0 {
		t.Fatalf("after the first take and a repeat read: %d attempts, stored %+v; want only the original copy and no notice row", attempts, stored)
	}

	relaunchConflictRecipient(t, machine)
	second := conflictRow()
	secondKey := rowKey(t, pool, second.ID)
	live = machine.Claim()
	if second.ID == first.ID || live.Generation != 2 || live.Session == "" {
		t.Fatalf("after relaunch: row %d and launch %d/%q; want a new row and registered launch 2", second.ID, live.Generation, live.Session)
	}
	drainAt(t, runner, 12*time.Minute, "a later tester launch holds the role")
	attempts, stored = publisher.snapshot()
	if attempts != 2 || len(stored) != 2 || stored[1].topic != topic || stored[1].message != want ||
		stored[1].holder != live.Session || stored[1].key != secondKey || !stored[1].keep {
		t.Fatalf("stored %+v, want the original copy and one copy under new row %d's key for launch 2", stored, second.ID)
	}
	credited(1)
	if conflictRow().ID != second.ID {
		t.Fatalf("launch 2's row %d did not wait for its take", second.ID)
	}
	sessionsTakeDelivered(t, runner, stored[1:], runner.now())
	credited(2)
	drainAt(t, runner, 16*time.Minute, "the later launch has already been told")
	if attempts, _ = publisher.snapshot(); attempts != 2 || len(roleMessageRows(t, pool, key)) != 0 {
		t.Fatalf("after launch 2's take: %d attempts or a row still owed, want one notice per launch and no row", attempts)
	}

	relaunchConflictRecipient(t, machine)
	stale := conflictRow()
	applyFact(t, pool, "github", "head-replaced", intake.PullRequestSynchronized{
		Repo: read.Repo, Number: read.Number, Branch: "legion/" + key, Base: read.Base, HeadSHA: "sha-2", Before: read.HeadSHA,
	}, engine)
	drainAt(t, runner, 20*time.Minute, "the queued conflict no longer applies")
	if attempts, _ = publisher.snapshot(); attempts != 2 || len(roleMessageRows(t, pool, key)) != 0 {
		t.Fatalf("after the head moved: %d publish attempts or row %d still owed, want the two earlier copies and no stale notice", attempts, stale.ID)
	}
	outputs.requireCount(t, key, 0)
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
	var conflict []outboxPublish
	for _, message := range delivered {
		if message.message == want {
			conflict = append(conflict, message)
		}
	}
	if len(conflict) != 1 || conflict[0].topic != notify.RoleTopicPrefix+string(token) {
		t.Fatalf("conflict notices = %v, want one to the new phase owner", conflict)
	}
	sessionsTakeDelivered(t, runner, conflict, runner.now())
	if rows := roleMessageRows(t, pool, key); len(rows) != 0 {
		t.Fatalf("after the reviewer took the notice, %d role messages remain; want none", len(rows))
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
	queuedKey := func() string {
		t.Helper()
		rows := roleMessageRows(t, pool, key)
		if len(rows) != 1 {
			t.Fatalf("conflict rows = %+v, want one queued row", rows)
		}
		return rowKey(t, pool, rows[0].ID)
	}
	firstKey := queuedKey()
	drainAt(t, runner, 4*time.Minute, "the first publish named no holder")
	drainAt(t, runner, 8*time.Minute, "storage alone has not ended the notice or queued another")
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].key != firstKey || delivered[0].holder != "" || outboxRowsOfKind(t, pool, key, record.OutboxKindRoleMessage) != 1 {
		t.Fatalf("storage without a named holder: publishes %+v; want one and one original row still owed", delivered)
	}
	takePublishedNotice(t, runner, delivered[0], runner.now())
	drainAt(t, runner, 12*time.Minute, "the uncredited take leaves the ask owed to the current launch")
	drainAt(t, runner, 16*time.Minute, "the current launch received the new row")
	_, delivered = publisher.snapshot()
	if len(delivered) != 2 || delivered[0].holder != "" || delivered[1].holder != machine.Claim().Session ||
		delivered[0].topic != notify.RoleTopicPrefix+string(token) || delivered[1].topic != delivered[0].topic {
		t.Fatalf("publishes = %+v, want an unnamed holder followed by one delivery to the current tester", delivered)
	}
	if secondKey := queuedKey(); delivered[1].key != secondKey {
		t.Fatalf("second publish key = %q, want %q for the queued row", delivered[1].key, secondKey)
	}
	if delivered[0].key == delivered[1].key {
		t.Fatal("both sends use the same outbox key; want the new row owed after an uncredited take")
	}
	sessionsTakeDelivered(t, runner, delivered[1:], runner.now())
	if rows := outboxRowsOfKind(t, pool, key, record.OutboxKindRoleMessage); rows != 0 {
		t.Fatalf("after the named launch took the notice, %d rows remain, want none", rows)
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
