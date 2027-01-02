package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	passedOverHead   = "3f9a0c4e1b7d52a8c6e0f1d2b3a4c5d6e7f80912"
	passedOverCommit = "8c2e4a6b0d1f3e5a7c9b1d3f5a7c9e1b3d5f7a9c"
)

func TestProjectReleaseRefusesARuntimeThatRunsNoPod(t *testing.T) {
	t.Parallel()
	mark := &projectRelease{}
	r := &projectReleaser{ctx: context.Background(), project: "legion", mark: mark, defaultBound: time.Minute, now: time.Now, log: quietLogger()}
	for _, dryRun := range []bool{false, true} {
		if _, started, err := r.Start(context.Background(), 0, dryRun); !errors.Is(err, api.ErrProjectReleaseRunsNoPod) || started {
			t.Fatalf("Start(dryRun %v) on a runtime with no pods = started %v, %v; want the tmux refusal", dryRun, started, err)
		}
	}
	if mark.held() {
		t.Fatal("the refused release set the mark")
	}
}

type pausePreCheckSkipped struct{ releasingStore }

func (pausePreCheckSkipped) PauseRefusesProjectRelease(context.Context, string) error {
	return nil
}

func TestAProjectReleaseIsRefusedWhileAPauseHoldsTheProject(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st := outboxTreeStore(t, isolatedOutboxPool(t))
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	running := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
		Generation: 1, Session: "ses_implementer", State: supervise.StateIdle}
	if _, err := st.PutClaim(ctx, running); err != nil {
		t.Fatal(err)
	}
	paused, asked, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "a provider outage", At: time.Now(), StopRow: pause.StopRow})
	if err != nil || len(asked) != 1 {
		t.Fatalf("pause = %d stops asked, %v; want the implementer's", len(asked), err)
	}
	stopped := running
	stopped.State = supervise.StateQueued
	if _, err := st.PutClaim(ctx, stopped); err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
		Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}}
	mark := &projectRelease{}
	r := testReleaser(ctx, mark, releasingStore{st}, sup, pods)

	refused := func(when string, dryRuns ...bool) {
		t.Helper()
		for _, dryRun := range dryRuns {
			_, started, err := r.Start(ctx, time.Second, dryRun)
			var held *store.ProjectPausedError
			if !errors.As(err, &held) || started || held.Pause.ID != paused.ID {
				t.Fatalf("%s, Start(dryRun %v) = started %v, %v (%+v); want the pause's refusal naming pause %d",
					when, dryRun, started, err, held, paused.ID)
			}
		}
		if mark.held() {
			t.Fatalf("%s, the refused release set the mark", when)
		}
		pods.mu.Lock()
		touched := pods.storeLists + pods.lists + len(pods.deleted) + len(pods.removed) + len(pods.released)
		pods.mu.Unlock()
		if touched != 0 {
			t.Fatalf("%s, the refused release listed, stopped or deleted Sandboxes: %d acts of the runtime's pods, want none", when, touched)
		}
		if release, found, err := st.ReadProjectRelease(ctx, "legion"); err != nil || found {
			t.Fatalf("%s, the refused release left the record %+v (%v), want none", when, release, err)
		}
		if c, ok, err := st.ReadClaim(ctx, token); err != nil || !ok || c.State != supervise.StateQueued || c.ProjectReleaseStopped {
			t.Fatalf("%s, the claim the pause stopped is stored %s with the release mark %t (%t, %v), want it as the pause left it", when, c.State, c.ProjectReleaseStopped, ok, err)
		}
	}
	refused("while the project is paused", true, false)

	r.store = pausePreCheckSkipped{releasingStore{st}}
	refused("with a pause committed after the release's first read", false)
	r.store = releasingStore{st}

	if _, err := st.Resume(ctx, store.ResumeRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator}, At: time.Now()}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if view, started, err := r.Start(ctx, time.Second, false); err != nil || !started || view.ID == 0 {
		t.Fatalf("Start once the project resumed = %+v, started %v, %v; want the release recorded", view, started, err)
	}
	testwait.Eventually(t, "the release taken once the project resumed finished", func() bool {
		release, found, err := st.ReadProjectRelease(ctx, "legion")
		return err == nil && found && !release.FinishedAt.IsZero()
	})
	pods.mu.Lock()
	defer pods.mu.Unlock()
	if !slices.Equal(pods.deleted, []string{"LEGION-208"}) {
		t.Fatalf("the release taken once the project resumed deleted the pods of %v, want LEGION-208's", pods.deleted)
	}
}

func TestProjectReleaseDeletesThePodOfAnIdleReviewerAndOfAReviewerInATurnAtTheBound(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	const pod = "legion-legion-legion-209"
	for _, state := range []supervise.ClaimState{supervise.StateReady, supervise.StateWorking} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, issue, claim.RoleReviewer)
			if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{Token: token, Project: "legion",
				Tree: issue, Issue: issue, Role: claim.RoleReviewer, Generation: 1, Session: "ses_reviewer",
				State: state, Locator: workingPane(token), ActivityAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: pod, Kind: runtime.ProjectSandboxIssue,
				Issue: issue, Tree: issue, PodUID: "uid-209", ConfiguredImage: true}}}
			st := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
			preview, started, err := testReleaser(t.Context(), &projectRelease{}, st, sup, pods).Start(t.Context(), time.Second, true)
			if err != nil || started || !preview.DryRun {
				t.Fatalf("dry run = %+v, started %v, error %v", preview, started, err)
			}
			if line := releaseLine(t, preview, pod); !line.Deleted() {
				t.Errorf("preview reported %+v, want deletion", line)
			}
			began := time.Now()
			result := runRelease(t, st, sup, pods)
			took := time.Since(began)
			if line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, pod); !line.Deleted() {
				t.Errorf("release reported %+v, want deletion", line)
			}
			if state == supervise.StateWorking && took < time.Second {
				t.Errorf("the release finished %s after its start while the reviewer was in a turn, want it to wait for the bound of 1s", took)
			}
		})
	}
}

func TestProjectReleaseWaitsForATurnThatStartsDuringItsActivityReadUntilTheRoleIsQuiet(t *testing.T) {
	t.Parallel()
	const issue, pod = "LEGION-209", "legion-legion-legion-209"
	ctx := t.Context()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	implementer := mustClaimToken(t, issue, claim.RoleImplementer)
	reviewer := mustClaimToken(t, issue, claim.RoleReviewer)
	reported := time.Now()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		token := mustClaimToken(t, issue, role)
		if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion",
			Tree: issue, Issue: issue, Role: role, Generation: 1, Session: "ses_" + string(role),
			State: supervise.StateReady, Locator: workingPane(token), ActivityAt: reported}); err != nil {
			t.Fatal(err)
		}
	}
	st := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		stop: []store.ProjectReleaseClaim{{Token: reviewer, Tree: issue, Issue: issue, Role: claim.RoleReviewer,
			Session: "ses_" + string(claim.RoleReviewer), State: supervise.StateReady}}}
	var reviewerReads atomic.Int32
	turned := make(chan struct{})
	st.activityRead = func(token claim.Token) {
		if token != reviewer || reviewerReads.Add(1) != 1 {
			return
		}
		defer close(turned)
		ended, _ := sup.Machine(implementer)
		if err := ended.Handle(ctx, supervise.RequestExit{Claim: implementer, Generation: 1, Session: "ses_implementer",
			Reason: "its work is done"}); err != nil || supervise.SaidReady(ended.View().State) {
			t.Errorf("the implementer's exit answered %v and left it %s, want its process gone", err, ended.View().State)
		}
		turn, _ := sup.Machine(reviewer)
		if err := turn.Handle(ctx, supervise.StreamTurnStart{Claim: reviewer}); err != nil || turn.View().State != supervise.StateWorking {
			t.Errorf("the reviewer's turn start answered %v and left it %s, want it in a turn", err, turn.View().State)
		}
	}
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: pod, Kind: runtime.ProjectSandboxIssue,
		Issue: issue, Tree: issue, PodUID: "uid-209", ConfiguredImage: true}}}
	logs := &syncBuffer{}
	r := testReleaser(ctx, &projectRelease{}, st, sup, pods)
	r.reread, r.log = 10*time.Millisecond, jsonLogger(logs)
	view, started, err := r.Start(ctx, time.Minute, false)
	if err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release started", started, err)
	}
	testwait.Receive(t, "the reviewer's turn started during the release's read of its activity", turned)
	turn, _ := sup.Machine(reviewer)
	heldInTurn := func() bool {
		for _, line := range loggedMessages(t, logs.String(), releaseHoldLine) {
			if line["sandbox"] == pod && line["inTurn"] == true {
				return true
			}
		}
		return false
	}
	testwait.Eventually(t, "the release's hold of the pod over the reviewer's turn, its stop of the reviewer or its finish", func() bool {
		return heldInTurn() || turn.Claim().ProjectReleased() || st.finishWrites() > 0
	})
	pods.mu.Lock()
	deleted := slices.Clone(pods.deleted)
	pods.mu.Unlock()
	if finishes, state := st.finishWrites(), turn.View().State; len(deleted) != 0 || finishes != 0 || turn.Claim().ProjectReleased() || state != supervise.StateWorking {
		t.Fatalf("the release deleted the pods of %v, wrote its finish %d times, stopped the reviewer: %t and left it %s, over a turn that started during its read of the reviewer's activity; want the pod held while that turn goes on",
			deleted, finishes, turn.Claim().ProjectReleased(), state)
	}

	// The turn's end leaves the reviewer quiet: its last report names no background work, and a report
	// that has not come since the turn holds nothing.
	if err := turn.Handle(ctx, supervise.StreamTurnEnd{Claim: reviewer}); err != nil {
		t.Fatalf("end the reviewer's turn: %v", err)
	}
	turn.Wait()
	raw := testwait.Receive(t, "the release's finish", st.finished)
	if !time.Now().Before(view.BoundAt) {
		t.Errorf("the release finished at or after its bound %s, want it finished once the reviewer's turn ended", view.BoundAt.Format(time.RFC3339Nano))
	}
	var result api.ProjectReleaseResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode the finished result: %v", err)
	}
	if line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, pod); !line.Deleted() {
		t.Errorf("release reported %+v, want deletion", line)
	}
	if len(result.Claims) != 1 || result.Claims[0].Token != reviewer || result.Claims[0].Ended != api.ReleasedClaimStopped {
		t.Errorf("the claim lines are %+v, want the reviewer's ended project_release", result.Claims)
	}
}

func TestProjectReleaseDeletesThePodOfAStoppedClaimThatFailedOrRetired(t *testing.T) {
	t.Parallel()
	for _, ended := range []supervise.ClaimState{supervise.StateFailed} {
		t.Run(string(ended), func(t *testing.T) {
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
				Issue: "LEGION-208", Role: claim.RoleImplementer, Session: "ses_implementer", State: ended}); err != nil {
				t.Fatal(err)
			}
			records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
				stop: []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
					Session: "ses_implementer", State: supervise.StateWorking}}}
			pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
				Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}}
			result := runRelease(t, records, sup, pods)
			if len(result.Sandboxes) != 1 || result.Sandboxes[0].Outcome != api.ReleaseDeleted {
				t.Fatalf("the pod's line is %+v, want it deleted", result.Sandboxes)
			}
			pods.mu.Lock()
			deleted := slices.Clone(pods.deleted)
			pods.mu.Unlock()
			if !slices.Equal(deleted, []string{"LEGION-208"}) {
				t.Fatalf("the release deleted the pods of %v, want LEGION-208's", deleted)
			}
			if len(result.Claims) != 1 || result.Claims[0].Ended != api.ReleasedClaimEnd(ended) || result.Claims[0].BootStarts || result.Claims[0].Detail != "" {
				t.Fatalf("the claim's line is %+v, want it ended %s, which the next boot does not start", result.Claims, ended)
			}
		})
	}
}

// TestProjectReleaseDeletesEligiblePodsWithoutWorkspaceInspection runs the release over the three pods an earlier
// release read: LEGION-208, whose implementer it read through its shim; LEGION-209, where only a reviewer runs, and
// LEGION-210, where no role runs, both of which it read through the pod's launcher. The daemon holds no workspace
// reader now, and in the dry run and in the authorized release each pod is deleted with no reason. A fourth
// pod, LEGION-211, is in use: its implementer reports a running subagent, so the release keeps it while it deletes
// the eligible three, and takes it once that work ends. Each claim the release stops keeps its recorded session for
// the next boot.
func TestProjectReleaseDeletesEligiblePodsWithoutWorkspaceInspection(t *testing.T) {
	t.Parallel()
	issues := []string{"LEGION-208", "LEGION-209", "LEGION-210"}
	const busy = "LEGION-211"
	all := append(slices.Clone(issues), busy)
	claimOf := func(issue string, role claim.Role, state supervise.ClaimState) supervise.Claim {
		token := mustClaimToken(t, issue, role)
		c := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: role, Generation: 1,
			Session: "ses_" + strings.ToLower(issue) + "_" + string(role), State: state}
		if state != supervise.StateQueued {
			c.Locator, c.ActivityAt = workingPane(token), time.Now()
		}
		return c
	}
	working := claimOf(busy, claim.RoleImplementer, supervise.StateIdle)
	working.ActivityBackground, working.ActivityKinds = true, []string{"subagent"}
	claims := []supervise.Claim{
		claimOf("LEGION-208", claim.RoleImplementer, supervise.StateReady),
		claimOf("LEGION-208", claim.RoleReviewer, supervise.StateReady),
		claimOf("LEGION-209", claim.RoleReviewer, supervise.StateReady),
		claimOf("LEGION-210", claim.RoleImplementer, supervise.StateQueued),
		working,
	}
	setup := func(t *testing.T) (*supervisor, *releaseRecord, *releasePods) {
		t.Helper()
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		var stop []store.ProjectReleaseClaim
		for _, c := range claims {
			if _, _, err := createPinnedForTest(t, sup, context.Background(), c); err != nil {
				t.Fatal(err)
			}
			if c.State != supervise.StateQueued {
				stop = append(stop, store.ProjectReleaseClaim{Token: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Session: c.Session, State: c.State})
			}
		}
		pods := &releasePods{}
		for _, issue := range all {
			pods.sandboxes = append(pods.sandboxes, runtime.ProjectSandbox{Name: "legion-legion-" + strings.ToLower(issue),
				Kind: runtime.ProjectSandboxIssue, Issue: issue, Tree: issue, PodUID: "uid-" + issue, ConfiguredImage: true})
		}
		records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
		return sup, records, pods
	}
	inspectedNothing := func(t *testing.T, result api.ProjectReleaseResult) {
		t.Helper()
		for _, issue := range all {
			line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, "legion-legion-"+strings.ToLower(issue))
			if line.Outcome != api.ReleaseDeleted || line.Reason != "" {
				t.Errorf("the line of %s's pod is %s, want it deleted with no reason: the release reads no workspace", issue, lineJSON(line))
			}
		}
	}
	deletedPods := func(pods *releasePods) []string {
		pods.mu.Lock()
		defer pods.mu.Unlock()
		deleted := slices.Clone(pods.deleted)
		slices.Sort(deleted)
		return deleted
	}

	t.Run("the dry run", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		sup, records, pods := setup(t)
		view, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, true)
		if err != nil || started || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, started, err)
		}
		inspectedNothing(t, view.Result)
		pods.mu.Lock()
		defer pods.mu.Unlock()
		if len(pods.deleted) != 0 || len(pods.removed) != 0 {
			t.Errorf("the dry run deleted the pods of %v and the Sandboxes %v, want nothing deleted", pods.deleted, pods.removed)
		}
	})

	t.Run("the authorized release", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		sup, records, pods := setup(t)
		var busyReads atomic.Int64
		records.activityRead = func(token claim.Token) {
			if token == working.Token {
				busyReads.Add(1)
			}
		}
		r := testReleaser(ctx, &projectRelease{}, records, sup, pods)
		r.reread = reportReleaseReread
		view, started, err := r.Start(ctx, time.Minute, false)
		if err != nil || !started {
			t.Fatalf("Start = started %v, %v; want the release started", started, err)
		}

		testwait.Eventually(t, "the eligible pods deleted, or the release's finish", func() bool {
			return slices.Equal(deletedPods(pods), issues) || records.finishWrites() != 0
		})
		from := busyReads.Load()
		testwait.Eventually(t, "three more reads of "+busy+"'s activity report, or the release's finish", func() bool {
			return busyReads.Load() >= from+3 || records.finishWrites() != 0
		})
		if deleted, finishes := deletedPods(pods), records.finishWrites(); !slices.Equal(deleted, issues) || finishes != 0 {
			t.Fatalf("while %s's implementer reports a running subagent the release deleted the pods of %v and wrote its finish %d times, want those of %v deleted and %s kept",
				busy, deleted, finishes, issues, busy)
		}

		reportOf(t, sup, working.Token, time.Now())
		var result api.ProjectReleaseResult
		if err := json.Unmarshal(testwait.Receive(t, "the release's finish", records.finished), &result); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(view.BoundAt) {
			t.Errorf("the release finished after its bound %s, want it finished once %s's background work ended", view.BoundAt.Format(time.RFC3339Nano), busy)
		}
		inspectedNothing(t, result)
		if deleted := deletedPods(pods); !slices.Equal(deleted, all) {
			t.Errorf("the release deleted the pods of %v, want those of %v", deleted, all)
		}
		for _, c := range claims {
			if c.State == supervise.StateQueued {
				continue
			}
			line := releaseClaimLine(t, api.ProjectReleaseResponse{Result: result}, c.Token)
			if line.Session != c.Session || line.Ended != api.ReleasedClaimStopped || !line.BootStarts {
				t.Errorf("the release's line of %s is %+v, want its recorded session %q, ended project_release, which the next boot starts", c.Token, line, c.Session)
			}
			stored, ok, err := records.ReadClaim(ctx, c.Token)
			if err != nil || !ok || stored.Session != c.Session || stored.Generation != c.Generation || !stored.ProjectReleased() {
				t.Errorf("%s is stored %s on session %q generation %d with the release mark %t (%t, %v), want queued with the release mark and its recorded session %q generation %d",
					c.Token, stored.State, stored.Session, stored.Generation, stored.ProjectReleaseStopped, ok, err, c.Session, c.Generation)
			}
		}
	})
}

func TestAStoredProjectReleaseAskDoesNotPublishAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleImplementer), Project: "legion",
		Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	mark := &projectRelease{}
	release := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
	r := testReleaser(ctx, mark, release, sup, &releasePods{})
	if _, started, err := r.Start(ctx, time.Minute, false); err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release started", started, err)
	}
	select {
	case <-release.finished:
	case <-time.After(30 * time.Second):
		t.Fatal("the release did not finish")
	}
	testwait.Eventually(t, "the release's finish to end its pause without a boot", func() bool { return !mark.held() })
	publisher := &outboxPublisher{}
	logs := &syncBuffer{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		log: jsonLogger(logs), now: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.UpdateAsk{Role: claim.RoleImplementer, Round: "release:1",
		Pod: "uid-208", Text: "Push your work and answer the release."}, time.Now()))
	if ran := runDue(t, runner, time.Now().UTC()); ran != 1 {
		t.Fatalf("rows run after the release finished = %d, want the ask", ran)
	}
	if published := publisher.publishes(); len(published) != 0 {
		t.Fatalf("the ask of the finished release was published as %#v, want no publish", published)
	}
	if _, lastError, present := outboxRowState(t, pool, "LEGION-208"); present {
		t.Fatalf("the ask of the finished release still waits in the outbox (%q), want it finished", lastError)
	}
	if lines := loggedLines(t, logs.String(), `"msg":"`+askLeftLine+`"`); len(lines) != 1 || lines[0]["round"] != "release:1" {
		t.Fatalf("lines %q = %v in\n%s\nwant one naming the release's round", askLeftLine, lines, logs.String())
	}
}

const (
	releaseCache      = "legion-legion-cache-widgets"
	releaseController = "legion-legion-controller"
)

func controllerPods() *releasePods {
	return &releasePods{sandboxes: []runtime.ProjectSandbox{
		{Name: releaseCache, Kind: runtime.ProjectSandboxCache},
		{Name: releaseController, Kind: runtime.ProjectSandboxController},
	}}
}

func releaseTheController(t *testing.T, records *releaseRecord, pods *releasePods, configure ...func(*projectReleaser)) api.ProjectReleaseResponse {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	controller := claim.ControllerToken("legion")
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: controller, Project: "legion", Role: claim.RoleController,
		Session: "ses_controller", State: supervise.StateQueued, ProjectReleaseStopped: true}); err != nil {
		t.Fatal(err)
	}
	records.claims = sup.deps.Store.(*outboxClaimStore)
	records.finished = make(chan json.RawMessage, 1)
	records.stop = []store.ProjectReleaseClaim{{Token: controller, Role: claim.RoleController, Session: "ses_controller",
		State: supervise.StateQueued}}
	return api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods, configure...)}
}

func TestProjectReleaseListsTheProjectAgainAfterAListThatFailed(t *testing.T) {
	t.Parallel()
	pods := controllerPods()
	pods.listFails = 1
	release := releaseTheController(t, &releaseRecord{}, pods)
	if release.Result.Failure != "" {
		t.Fatalf("the release stopped short: %s", release.Result.Failure)
	}
	for _, name := range []string{releaseCache, releaseController} {
		if line := releaseLine(t, release, name); line.Outcome != api.ReleaseDeleted {
			t.Errorf("the line of %s is %+v, want it deleted", name, line)
		}
	}
	pods.mu.Lock()
	defer pods.mu.Unlock()
	if pods.lists != 2 || !slices.Equal(pods.removed, []string{releaseCache}) ||
		!slices.Equal(pods.released, []claim.Token{claim.ControllerToken("legion")}) {
		t.Fatalf("the release listed the API server %d times, deleted %v and released the controllers %v; want two lists, the cache deleted and the controller released",
			pods.lists, pods.removed, pods.released)
	}
}

func TestProjectReleaseListsTheProjectAgainAfterAFirstListThatFailed(t *testing.T) {
	t.Parallel()
	pods := controllerPods()
	pods.storeListFails = 1
	release := releaseTheController(t, &releaseRecord{}, pods)
	if release.Result.Failure != "" {
		t.Fatalf("the release stopped short: %s", release.Result.Failure)
	}
	for _, name := range []string{releaseCache, releaseController} {
		if line := releaseLine(t, release, name); line.Outcome != api.ReleaseDeleted {
			t.Errorf("the line of %s is %+v, want it deleted", name, line)
		}
	}
	pods.mu.Lock()
	defer pods.mu.Unlock()
	if pods.storeLists != 2 || !slices.Equal(pods.removed, []string{releaseCache}) ||
		!slices.Equal(pods.released, []claim.Token{claim.ControllerToken("legion")}) {
		t.Fatalf("the release listed the runtime's store %d times, deleted %v and released the controllers %v; want two lists, the cache deleted and the controller released",
			pods.storeLists, pods.removed, pods.released)
	}
}

func TestProjectReleaseReadsTheClaimsAgainAfterAReadThatFailed(t *testing.T) {
	t.Parallel()
	records := &releaseRecord{claimsFails: 1}
	release := releaseTheController(t, records, controllerPods())
	if line := releaseClaimLine(t, release, claim.ControllerToken("legion")); len(release.Result.Claims) != 1 ||
		line.Ended != api.ReleasedClaimStopped || !line.BootStarts || line.Detail != "" {
		t.Fatalf("the claim lines are %+v, want the controller's ended project_release, which the next boot starts, with no detail", release.Result.Claims)
	}
	if reads := records.claimReads(); reads != 2 {
		t.Fatalf("the claims were read %d times, want twice: the refused read and the one that answered", reads)
	}
}

func TestProjectReleaseHoldsTheClaimOfAControllerWhosePodItLeaves(t *testing.T) {
	t.Parallel()
	pods := controllerPods()
	pods.releaseErr = errors.New("the volume guard refused the delete")
	records := &releaseRecord{}
	release := releaseTheController(t, records, pods)
	if line := releaseLine(t, release, releaseController); line.Outcome != api.ReleaseLeft || !strings.Contains(line.Reason, "the volume guard refused the delete") {
		t.Fatalf("the controller's line is %+v, want it left for the refused delete", line)
	}
	controller := claim.ControllerToken("legion")
	if line := releaseClaimLine(t, release, controller); len(release.Result.Claims) != 1 ||
		line.Ended != api.ReleasedClaimEnd(supervise.StateQueued) || line.BootStarts {
		t.Fatalf("the claim lines are %+v, want the controller's ended queued by the daemon's stop, which the next boot does not start", release.Result.Claims)
	}
	stored, ok, err := records.ReadClaim(context.Background(), controller)
	if err != nil || !ok || stored.State != supervise.StateQueued || stored.ProjectReleaseStopped {
		t.Fatalf("the controller's claim is stored %s with the release mark %t (%t, %v), want queued with no mark", stored.State, stored.ProjectReleaseStopped, ok, err)
	}
}

func TestProjectReleaseWritesItsFinishAgainAfterAWriteThatFailed(t *testing.T) {
	t.Parallel()
	t.Run("a write the store refused", func(t *testing.T) {
		records := &releaseRecord{finishFails: 1}
		release := releaseTheController(t, records, controllerPods())
		if writes := records.finishWrites(); writes != 2 {
			t.Fatalf("the finish was written %d times, want twice: the refused write and the one that landed", writes)
		}
		if line := releaseClaimLine(t, release, claim.ControllerToken("legion")); len(release.Result.Claims) != 1 ||
			line.Ended != api.ReleasedClaimStopped || !line.BootStarts {
			t.Fatalf("the finished record's claim lines are %+v, want the controller's ended project_release, which the next boot starts", release.Result.Claims)
		}
		if line := releaseLine(t, release, releaseController); line.Outcome != api.ReleaseDeleted {
			t.Fatalf("the finished record's controller line is %+v, want it deleted", line)
		}
	})
	t.Run("a write whose answer was lost", func(t *testing.T) {
		records := &releaseRecord{loseFinishAnswer: true}
		releaseTheController(t, records, controllerPods())
		testwait.Eventually(t, "the finish written again after the write whose answer was lost", func() bool {
			return records.finishWrites() >= 2
		})
		if testwait.Holds(10*releaseRetry, testwait.Poll, func() bool { return records.finishWrites() != 2 }) {
			t.Fatalf("the finish was written %d times, want twice: the one whose answer was lost and the one refused as finished", records.finishWrites())
		}
	})
}

const releaseFarSideError = `Delete "https://user:secret@api.example/apis?labelSelector=x&token=y": the server refused` +
	"\x00" + ` the request`

const releaseFarSideKept = `Delete "https://` + redact.URLWithCredentials + `/apis": the server refused` + "\uFFFD" + ` the request`

const releaseFarSideLastWords = `the last request went to "https://` + redact.URLWithCredentials + `/apis" and these are the last words`

var releaseFarSideLong = releaseFarSideError + "\n" +
	strings.Repeat("the relayed command's stderr goes on, line after line.\n", 2*storetext.FarSideErrorRunes) +
	`the last request went to "https://user:secret@api.example/apis?token=y" and these are the last words`

func TestProjectReleaseKeepsAFarSidesErrorTextAsTheStoreKeepsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		text   func(t *testing.T, refused error, configure func(*projectReleaser)) string
		inFull int
		names  map[string]any
	}{
		{name: "the reason of an issue pod whose delete the runtime refused", inFull: 1,
			names: map[string]any{"release": float64(1), "sandbox": "legion-legion-legion-208"},
			text: func(t *testing.T, refused error, configure func(*projectReleaser)) string {
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
				if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
					Issue: "LEGION-208", Role: claim.RoleImplementer, Session: "ses_implementer", State: supervise.StateQueued}); err != nil {
					t.Fatal(err)
				}
				records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
					stop: []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
						Session: "ses_implementer", State: supervise.StateWorking}}}
				pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
					Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}, deleteErr: refused}
				line := releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods, configure)}, "legion-legion-legion-208")
				if line.Outcome != api.ReleaseLeft {
					t.Errorf("the pod's line is %+v, want it left for its refused delete", line)
				}
				return line.Reason
			}},
		{name: "the reason of a repository cache whose delete the runtime refused", inFull: 1,
			names: map[string]any{"release": float64(1), "sandbox": releaseCache},
			text: func(t *testing.T, refused error, configure func(*projectReleaser)) string {
				pods := controllerPods()
				pods.deleteErr = refused
				line := releaseLine(t, releaseTheController(t, &releaseRecord{}, pods, configure), releaseCache)
				if line.Outcome != api.ReleaseLeft {
					t.Errorf("the cache's line is %+v, want it left for its refused delete", line)
				}
				return line.Reason
			}},
		{name: "the detail of a claim's line when the claims could not be read at the end",
			text: func(t *testing.T, refused error, configure func(*projectReleaser)) string {
				release := releaseTheController(t, &releaseRecord{claimsFails: projectReleaseTries, claimsErr: refused}, controllerPods(), configure)
				return releaseClaimLine(t, release, claim.ControllerToken("legion")).Detail
			}},
		{name: "the release's failure when the project's Sandboxes could not be listed", inFull: 1,
			names: map[string]any{"release": float64(1)},
			text: func(t *testing.T, refused error, configure func(*projectReleaser)) string {
				pods := controllerPods()
				pods.storeListFails, pods.storeListErr = projectReleaseTries, refused
				return releaseTheController(t, &releaseRecord{}, pods, configure).Result.Failure
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kept := func(t *testing.T, text string) {
				t.Helper()
				for _, leaked := range []string{"secret", "token=y", "\x00"} {
					if strings.Contains(text, leaked) {
						t.Errorf("the text %q holds %q, which no far side's error text the store keeps holds", text, leaked)
					}
				}
				if !strings.Contains(text, releaseFarSideKept) {
					t.Errorf("the text %q lacks the rest of the far side's error, %q", text, releaseFarSideKept)
				}
			}
			t.Run("a text the store keeps whole", func(t *testing.T) {
				kept(t, tc.text(t, errors.New(releaseFarSideError), func(*projectReleaser) {}))
			})
			t.Run("a text longer than the store keeps", func(t *testing.T) {
				logs := &syncBuffer{}
				text := tc.text(t, errors.New(releaseFarSideLong), func(r *projectReleaser) { r.log = jsonLogger(logs) })
				kept(t, text)
				if runes := utf8.RuneCountInString(text); runes != storetext.FarSideErrorRunes || !strings.HasSuffix(text, "…") {
					t.Errorf("the text is %d runes ending %q, want its start, %d runes ending with …", runes, text[max(0, len(text)-16):], storetext.FarSideErrorRunes)
				}
				if tc.inFull == 0 {
					return
				}
				parts := loggedMessages(t, logs.String(), projectReleaseErrorInFull)
				if len(parts) == 0 || len(parts)%tc.inFull != 0 {
					t.Fatalf("%d parts logged under %q, want the whole text logged %d times, in as many parts each time",
						len(parts), projectReleaseErrorInFull, tc.inFull)
				}
				each := len(parts) / tc.inFull
				for logged := range tc.inFull {
					var whole strings.Builder
					for i, part := range parts[logged*each : (logged+1)*each] {
						named := true
						for _, name := range []string{"release", "sandbox", "issue", "role"} {
							named = named && part[name] == tc.names[name]
						}
						if part["level"] != "INFO" || !named || part["part"] != float64(i+1) || part["parts"] != float64(each) {
							t.Fatalf("logged part %v, want part %d of %d at INFO naming %v", part, i+1, each, tc.names)
						}
						text, _ := part["error"].(string)
						whole.WriteString(text)
					}
					if !strings.HasSuffix(whole.String(), releaseFarSideLastWords) {
						t.Fatalf("the %d parts logged under %q join to %d bytes ending %q, want the far side's whole text, ending %q",
							each, projectReleaseErrorInFull, whole.Len(), whole.String()[max(0, whole.Len()-96):], releaseFarSideLastWords)
					}
					for _, leaked := range []string{"secret", "token=y", "\x00"} {
						if strings.Contains(whole.String(), leaked) {
							t.Errorf("the parts logged under %q hold %q", projectReleaseErrorInFull, leaked)
						}
					}
					if storetext.FarSideError(whole.String()) != text {
						t.Errorf("the result's text is not the start of the text the log holds whole")
					}
				}
			})
		})
	}
}
