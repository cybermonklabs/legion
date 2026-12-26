package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func retriedIntoAFreshSession(t *testing.T, runner *outbox, machine *supervise.Machine) {
	t.Helper()
	failed := machine.Claim()
	runner.supervisor.deps.Runtime.(*fake.Runtime).ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the session table holds no such session",
		failed.Token, runtime.ErrSessionFileMissing)})
	if err := machine.Handle(context.Background(), supervise.RequestAskedRetry{Claim: failed.Token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("the operator's retry of the %s: %v", failed.Role, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if launching := machine.Claim(); launching.State != supervise.StateLaunching || launching.Generation != 2 || launching.Session != "" {
		t.Fatalf("after the retry the %s is %s at launch %d recording session %q, want launch 2 launching a fresh session",
			failed.Role, launching.State, launching.Generation, launching.Session)
	}
}

func freshSessionTold(t *testing.T, runner *outbox, publisher *holderPublisher, machine *supervise.Machine, fresh, want string) int {
	t.Helper()
	token := machine.Claim().Token
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: 2},
		supervise.RequestRegister{Claim: token, Generation: 2, Session: fresh, SessionFile: t.TempDir() + "/fresh.jsonl"},
		supervise.RequestReady{Claim: token, Generation: 2, Session: fresh},
	} {
		if err := machine.Handle(context.Background(), ev); err != nil {
			t.Fatalf("bring up the %s's launch 2: handle %T: %v", machine.Claim().Role, ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	drainAt(t, runner, 10*time.Minute, "an attempt while the old session still holds the role")
	publisher.holdBy(func() string { return fresh })
	drainAt(t, runner, 20*time.Minute, "an attempt once the fresh session holds the role")
	drainAt(t, runner, 30*time.Minute, "a later attempt")
	_, delivered := publisher.snapshot()
	told := 0
	for _, published := range delivered {
		if published.message == want && published.holder == fresh {
			told++
		}
	}
	return told
}

func TestARemovalReachesTheFreshSessionOfTheMergersLaunchWhileTheOldSessionHoldsTheRole(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := pullRequestDeliveryRunnerAt(t, publisher, phase.Merging, workflow.PhaseStatus(phase.Merging))
	token := mustClaimToken(t, "LEGION-208", claim.RoleMerger)
	seedEntryRun(t, pool, "LEGION-208", claim.RoleMerger, record.RunEntry{Entry: 1}, time.Time{})
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleMerger, Generation: 1, ServingGeneration: 1, State: supervise.StateFailed,
		Failure: "deaths with work outstanding ran out", Session: "ses-merger", SessionFile: t.TempDir() + "/session.jsonl"})
	if err != nil {
		t.Fatalf("create the failed merger's claim: %v", err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	removal := record.MergeQueueRemoval{Number: 86, Head: "sha-1"}
	publisher.holdBy(func() string { return "ses-merger" })
	retriedIntoAFreshSession(t, runner, machine)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", removal, time.Now().Add(-time.Minute)))
	drainAt(t, runner, 0, "the removal's attempt while launch 2 comes up")
	if told := freshSessionTold(t, runner, publisher, machine, "ses-fresh-merger", removal.Message("LEGION-208", "acme/widgets")); told != 1 {
		_, delivered := publisher.snapshot()
		t.Errorf("the fresh session of the merger's launch 2 was told the removal %d times (every delivery: %+v), want once", told, delivered)
	}
	if rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeQueueRemoval); rows != 0 {
		t.Errorf("the outbox holds %d merge-queue removal rows of LEGION-208, want none", rows)
	}
}

const (
	mergerEnqueueRepo    = "acme/widgets"
	mergerEnqueueNumber  = 42
	mergerEnqueueHead    = "a4c81d2e51fb6e90ba47625c3184df93d7c26961"
	mergerEnqueueSession = "ses-merger-enqueue"
	mergerEnqueueWaitFor = "the required pr-template check on the pull request head"
)

func newMergeQueueMerger(t *testing.T) (*leftRig, claim.Token, string) {
	t.Helper()
	r := newLeftRigWithIdleRelease(t, 10*time.Minute)
	r.put(record.Issue{Key: leftRoot, Repo: mergerEnqueueRepo, DefaultBranch: "main", GitHubRepo: mergerEnqueueRepo, Project: "LEGION",
		Tree: leftRoot, Title: "A pull request ready for its merge queue", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U",
		HandedOver: true, LastDispatchSeq: 5})
	holdSlot(t, r.pool, leftRoot)
	recordPullRequest(t, r.pool, r.records, leftRoot, claim.IssueBranch(leftRoot), mergerEnqueueNumber, mergerEnqueueHead, record.PullRequestOpen)
	token := r.launch(leftRoot, leftRoot, claim.RoleMerger)
	secret := r.registersThroughTheAPI(token, mergerEnqueueSession)
	r.runStarts(leftRoot, claim.RoleMerger)
	r.takeTask(token)
	mergeRunOf(t, r.pool, r.records, leftRoot, token)
	if answer := mergerEnqueueOwed(t, r, token, secret); !answer.Owes {
		t.Fatalf("the merger's new assignment owes no handoff: %+v", answer)
	}
	return r, token, secret
}

func recordMergerEnqueueHandoff(t *testing.T, r *leftRig, token claim.Token, secret string) {
	t.Helper()

	grant := r.call(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
		SessionID: mergerEnqueueSession, Secret: secret, Tree: leftRoot, Issue: leftRoot,
	}, "")
	var granted api.GrantResponse
	if err := json.Unmarshal(grant.Body.Bytes(), &granted); grant.Code != http.StatusOK || err != nil || granted.GrantID == "" {
		t.Fatalf("the merger's grant = HTTP %d %s (%v), want a grant for the registered session", grant.Code, grant.Body, err)
	}
	handoff := r.call(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{
		GrantID: granted.GrantID, Commit: mergerEnqueueHead,
		Summary: fmt.Sprintf("Reviewed the merge candidate %s#%d at %s.", mergerEnqueueRepo, mergerEnqueueNumber, mergerEnqueueHead),
	}, "")
	if handoff.Code != http.StatusOK {
		t.Fatalf("the ordinary merger handoff = HTTP %d %s, want 200", handoff.Code, handoff.Body)
	}
	if row := rolePhaseRow(t, r.pool, leftRoot, claim.RoleMerger); row.Claim != token || row.HandoffCommit != mergerEnqueueHead {
		t.Fatalf("the stored merger handoff = claim %s at %q, want %s at %s", row.Claim, row.HandoffCommit, token, mergerEnqueueHead)
	}
	if issue := r.issue(leftRoot); issue.Phase != phase.Merging || issue.Merge.SHA != "" {
		t.Fatalf("the issue after the handoff = %s, merge %+v, want merging with no recorded merge", issue.Phase, issue.Merge)
	}
}

func mergerEnqueueOwed(t *testing.T, r *leftRig, token claim.Token, secret string) api.OwedResponse {
	t.Helper()
	owed := r.call(http.MethodPost, "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: token, SessionID: mergerEnqueueSession, Secret: secret}, "")
	var answer api.OwedResponse
	if err := json.Unmarshal(owed.Body.Bytes(), &answer); owed.Code != http.StatusOK || err != nil {
		t.Fatalf("the merger's owed answer = HTTP %d %s (%v), want 200", owed.Code, owed.Body, err)
	}
	return answer
}

func TestARefusedEnqueueLetsTheReleasedMergerWakeAtItsWait(t *testing.T) {
	t.Parallel()
	r, token, secret := newMergeQueueMerger(t)
	recordMergerEnqueueHandoff(t, r, token, secret)
	wakeAt := r.clock.Now().UTC().Add(time.Hour).Truncate(time.Second)
	declared := r.call(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: token, SessionID: mergerEnqueueSession,
		Secret: secret, WaitingOn: mergerEnqueueWaitFor, WakeAt: wakeAt.Format(time.RFC3339)}, "")
	var answer api.WaitResponse
	if err := json.Unmarshal(declared.Body.Bytes(), &answer); declared.Code != http.StatusOK || err != nil || answer.Wait == nil {
		t.Errorf("declare wait after GitHub refused enqueue = HTTP %d %s (%v), want 200 with a wait", declared.Code, declared.Body, err)
	}

	before := r.machine(token).Claim()
	backdateIdlePod(t, r.pool, leftRoot)
	r.work.releaseIdlePod(r.ctx, leftRoot)
	r.drain()
	if released := r.machine(token).Claim(); !released.Released() || released.Session != before.Session || released.Generation != before.Generation {
		t.Fatalf("the idle release left %s in %s by %s, session %q, launch %d, want the same merger suspended by release",
			token, released.State, released.SuspendedBy, released.Session, released.Generation)
	}
	records, err := r.st.PodReleaseRecords(r.ctx, "legion", time.Time{})
	if err != nil || len(records.Releases) != 1 || len(records.Releases[0].Claims) != 1 || records.Releases[0].Claims[0] != string(token) {
		t.Fatalf("the idle release records = %+v (%v), want one release naming %s", records.Releases, err, token)
	}
	if backstops := openBackstopTokens(t, r.pool, leftRoot); len(backstops) != 0 {
		t.Errorf("the release armed backstops for %v, want none after the recorded handoff", backstops)
	}
	run := mergeRunOf(t, r.pool, r.records, leftRoot, token)
	if answer.Wait == nil || run.Wait == nil || run.Wait.ID == "" || run.Wait.ID != answer.Wait.ID ||
		run.Wait.Session != before.Session || run.Wait.EndedAt != nil || !run.Wait.WakeAt.Equal(wakeAt) || run.Wait.WaitingOn != mergerEnqueueWaitFor {
		t.Errorf("the released merge run holds wait %+v, want the session's declared wait to stand until %s", run.Wait, wakeAt)
	}

	r.clock.advance(wakeAt.Sub(r.clock.Now()) + time.Second)
	r.drain()
	after := r.machine(token).Claim()
	resumes := resumesOf(r.rt, token)
	if after.Released() || after.Session != before.Session || after.Generation != before.Generation+1 ||
		len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != before.SessionFile {
		t.Errorf("at its wait time, %s is %s by %s in session %q at launch %d after %d runtime resumes, want the released merger to resume once in the same session",
			token, after.State, after.SuspendedBy, after.Session, after.Generation, len(resumes))
	}
	awakened, err := r.st.PodReleaseRecords(r.ctx, "legion", time.Time{})
	if err != nil || len(awakened.Resumes) != 1 || awakened.Resumes[0].Release != records.Releases[0].ID ||
		awakened.Resumes[0].Claim != string(token) || awakened.Resumes[0].Kind != pods.WakeWaitTime {
		t.Errorf("after the wait time the release has resumes %+v (%v), want one wait-time wake of %s paired with release %d",
			awakened.Resumes, err, token, records.Releases[0].ID)
	}
	if t.Failed() {
		return
	}
	if after.Pending == nil || after.Pending.WaitID != answer.Wait.ID {
		t.Fatalf("the resumed merger's pending delivery = %+v, want the task of wait %s", after.Pending, answer.Wait.ID)
	}
	sent := len(r.conns[token].Prompts())
	r.registersThroughTheAPI(token, mergerEnqueueSession)
	delivered := false
	for _, prompt := range r.conns[token].Prompts()[sent:] {
		if prompt.DeliveryID == after.Pending.ID && strings.Contains(prompt.Message, mergerEnqueueWaitFor) {
			delivered = true
		}
	}
	if !delivered {
		t.Fatalf("the resumed merger was not told to check the condition it waited on for wait %s", answer.Wait.ID)
	}
}

func TestAnAcceptedEnqueueCompletesTheRecordedMergerHandoffWhenGitHubMerges(t *testing.T) {
	t.Parallel()
	const mergeCommit = "8da5eedf915943640df8919a2415d2cdd1d8011b"
	r, token, secret := newMergeQueueMerger(t)
	recordMergerEnqueueHandoff(t, r, token, secret)

	declared := r.call(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: token, SessionID: mergerEnqueueSession, Secret: secret,
		WaitingOn: "the queued pull request", WakeAt: r.clock.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}, "")
	var wait api.WaitResponse
	if err := json.Unmarshal(declared.Body.Bytes(), &wait); declared.Code != http.StatusOK || err != nil || wait.Wait == nil || wait.Wait.ID == "" {
		t.Fatalf("declare wait on the queued head = HTTP %d %s (%v), want 200 with a wait", declared.Code, declared.Body, err)
	}
	standing := mergeRunOf(t, r.pool, r.records, leftRoot, token)
	if standing.Wait == nil || standing.Wait.ID != wait.Wait.ID || standing.Wait.EndedAt != nil {
		t.Fatalf("the merge run before the merge holds wait %+v, want wait %s to stand", standing.Wait, wait.Wait.ID)
	}

	applyFact(t, r.pool, "github", "accepted-queue-merge", intake.PullRequestMerged{Repo: mergerEnqueueRepo, Number: mergerEnqueueNumber,
		HeadSHA: mergerEnqueueHead, MergeSHA: mergeCommit, Base: "main", MergedAt: r.clock.Now().UTC()}, r.runner.handlers...)
	merged := r.issue(leftRoot)
	if merged.Phase != phase.Verifying || merged.Merge.Number != mergerEnqueueNumber ||
		merged.Merge.Head != mergerEnqueueHead || merged.Merge.SHA != mergeCommit {
		t.Fatalf("after the GitHub merge the issue = %s with merge %+v, want verifying at %s for pull request #%d at %s",
			merged.Phase, merged.Merge, mergeCommit, mergerEnqueueNumber, mergerEnqueueHead)
	}
	var ended record.Run
	var found bool
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ended, found, err = r.records.RunOfWait(ctx, tx, leftRoot, wait.Wait.ID)
		return err
	}); err != nil {
		t.Fatalf("read wait %s after the merge: %v", wait.Wait.ID, err)
	}
	if !found || ended.Ref != standing.Ref || ended.Wait == nil || ended.Wait.EndedAt == nil {
		t.Fatalf("after the merge found %t, run %v, wait %+v, want wait %s ended on run %v", found, ended.Ref, ended.Wait, wait.Wait.ID, standing.Ref)
	}
	if answer := mergerEnqueueOwed(t, r, token, secret); answer.Owes || answer.Wait != nil {
		t.Fatalf("the merger's owed answer after the merge = %+v, want no handoff or wait owed", answer)
	}
}
