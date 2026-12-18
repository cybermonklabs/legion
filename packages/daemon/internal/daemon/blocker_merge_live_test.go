//go:build e2e

// The live proof that a blocked_by wait ends at the blocker's merge.
// Two roots of the project are handed to Legion, each blocked by an issue the daemon runs and
// records with its open pull request, in merging. GitHub's pull-request event says the first
// blocker's pull request merged into the other blocker's branch, another issue's branch: its
// dependent stays held. GitHub's event then says the other blocker's pull request merged into the
// default branch: its dependent leaves the blocked list and takes an admission slot while that
// blocker stands in verifying, its close waiting on a check, and Dispatch shows it not done. The
// stacked blocker's dependent stays held after that merge too.
//
// The whole daemon runs as `legion start` runs it (startDaemonLogging) over the script's broker,
// liveProof's Dispatch board and GitHub's stand-in for the two pull requests (liveGitHub). The
// roots reach it as Dispatch's events of a person handing them to Legion, and the merges as
// GitHub's events. Every step is judged by GET /legion/v1/state and the board's record of what the
// daemon wrote. The blockers, their pull requests and Dispatch's copy of their rows are seeded
// through the store, as every daemon test seeds its fixture. scripts/e2e/blocker-merge.sh runs it.
// Its controls (scripts/e2e/scratch-world/mutate.mjs) build the driver with a blocker finished at
// done alone (blocker-done-only), which fails at starts-at-the-merge, and with a merge into any
// branch ending the wait (blocker-any-branch), which fails at held-by-a-merge-into-another-branch.
// A third scenario starts one root past a done blocker that had merged and another past a done
// blocker that had not, and reopens each: the first root keeps its slot, the second gives it back.
// Its controls make blockers.MergedWhileStood answer not merged (blocker-reopen-takes-slot), which
// fails at keeps-its-slot, or merged (blocker-reopen-keeps-slot), which fails at gives-its-slot-back.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The heads of the two blockers' pull requests, which their merges merge.
const (
	blockerMergedHead  = "3333333333333333333333333333333333333333"
	blockerStackedHead = "4444444444444444444444444444444444444444"
)

// blockerMergeLive is one run of the proof: the booted daemon, the steps it runs (labelledSteps),
// the two blockers and the pull request each runs on, and the root that waits on each.
type blockerMergeLive struct {
	liveProof
	labelledSteps
	// merged is the blocker whose pull request merges into the default branch, and waiting the root
	// it holds; stacked is the blocker whose pull request merges into merged's branch, and held
	// the root it holds.
	merged, stacked, waiting, held string
	mergedPR, stackedPR            int
}

func TestARootStartsWhenItsBlockersPullRequestMergesLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	proof := newLiveProof(t, "scripts/e2e/blocker-merge.sh")
	proof.cfg.AdmissionCap = 4
	proof.cfg.BlockerMergeEndsWait = true
	// The turn's read of each blocker's track is what makes its merge judgeable (readTrack), so
	// the proof waits one turn rather than the default first wake of a minute.
	proof.cfg.ControllerWakeInterval = 5 * time.Second
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &blockerMergeLive{liveProof: proof, labelledSteps: labelledSteps{test: t},
		merged: proof.cfg.Project + "-1", stacked: proof.cfg.Project + "-2", waiting: proof.cfg.Project + "-3", held: proof.cfg.Project + "-4",
		mergedPR: int(number) + 1, stackedPR: int(number) + 2}
	r.seedBlockers()
	r.bootDaemon()
	steps := []string{
		"step1-two-roots-wait-on-their-blockers",
		"step2-a-merge-into-another-issues-branch-ends-no-wait",
		"step3-a-merge-into-the-default-branch-starts-the-root-it-held",
	}
	runs := []func(){r.rootsWait, r.stackedMergeHolds, r.mergeStartsTheRoot}
	for i, name := range steps {
		if !r.run(name, runs[i]) {
			return
		}
	}
}

// seedBlockers records the two blockers as the daemon holds them once their retro passed: roots
// handed to Legion, in merging, each holding its tree's slot and its lifecycle open under the
// workflow, each on an open pull request the record holds, the merged blocker's onto main and the
// stacked blocker's onto the merged blocker's branch; Dispatch's copy of each row at retro, the
// status the daemon writes for merging; and on the board, each the root it is, with a check of its
// goal whose pass after the merge does not stand yet, so a merge leaves it in verifying, the pull
// request Dispatch attributes to it and its event log at its last_seq, which the turn's read of
// its track takes its history and its attributed pull requests from (readTrack).
func (r *blockerMergeLive) seedBlockers() {
	t := r.t
	ctx := context.Background()
	for _, blocker := range []struct {
		key    string
		number int
	}{{r.merged, r.mergedPR}, {r.stacked, r.stackedPR}} {
		key := blocker.key
		r.board.show(key, "retro")
		r.board.attributePullRequest(key, liveRepo, blocker.number, "open")
		r.board.retainIssueUpdate(key, 1, "retro", "", false)
		// The daemon writes the blocker's own status as its merge lands (merging to verifying), and
		// R14 reads the event log of a blocker it records to time its last reopen from done. Dispatch
		// records each such write as an event, so the board retains them too; without that the log
		// would stay behind the issue the daemon reads and every wait would hold.
		r.board.trackStatusWrites(key, 1)
		verification := "verification-" + key
		r.board.verify(key, verification, dispatch.CheckBlock{BlockID: "check-" + key, ArtifactID: verification, When: dispatch.CheckAfterMerge,
			ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main"}},
			PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}})
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, blocker := range []struct {
			key, head, base string
			number          int
		}{
			{r.merged, blockerMergedHead, "main", r.mergedPR},
			{r.stacked, blockerStackedHead, claim.IssueBranch(r.merged), r.stackedPR},
		} {
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: blocker.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: blocker.key, Project: r.cfg.Project,
				Title: "the blocker " + blocker.key, Phase: phase.Merging, Generation: 1, Status: "retro", DispatchStatus: "retro",
				Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			}, phase.Merging); err != nil {
				return err
			}
			if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: blocker.key, Repo: liveRepo, Number: blocker.number, Branch: claim.IssueBranch(blocker.key),
				HeadSHA: blocker.head, Base: blocker.base, Failing: []string{},
			}); err != nil {
				return err
			}
			if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker.key, Project: r.cfg.Project, Seq: 1,
				Status: record.Carry("retro"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)}); err != nil {
				return err
			}
			if err := r.admit(ctx, tx, blocker.key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the blockers: %v", err)
	}
	for _, key := range []string{r.merged, r.stacked} {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", key, err)
		}
	}
	r.note("seeded: %s in merging on pull request #%d at %s onto main; %s in merging on pull request #%d at %s onto %s; Dispatch shows both at retro",
		r.merged, r.mergedPR, blockerMergedHead, r.stacked, r.stackedPR, blockerStackedHead, claim.IssueBranch(r.merged))
}

// bootDaemon boots the whole daemon over the fake runtime, which provisions each claim's workspace
// itself, with GitHub the stand-in for the merged blocker's pull request and, beside it, the
// stacked blocker's.
func (r *blockerMergeLive) bootDaemon() {
	github := &liveGitHub{t: r.t, key: r.merged, number: r.mergedPR, base: "main", sha: blockerMergedHead, also: map[string]any{
		fmt.Sprintf("/pulls/%d", r.stackedPR): map[string]any{
			"number": r.stackedPR, "state": "open", "mergeable": true,
			"base": map[string]string{"ref": claim.IssueBranch(r.merged), "sha": blockerMergedHead},
			"head": map[string]string{"ref": claim.IssueBranch(r.stacked), "sha": blockerStackedHead},
		},
	}}
	github.url = githubtest.Server(r.t, githubtest.Spec{Handle: github.ServeHTTP})
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = github.url
	r.d = startDaemonLogging(r.t, r.cfg, o, r.log())
}

// handOver is a person handing root key to Legion in Dispatch, blocked by blocker: the board shows
// it todo with Legion's label and the link, and Dispatch's issue.updated event of that move is
// published for the daemon's consumer, as p0_start_live_test.go's handOver publishes it.
func (r *blockerMergeLive) handOver(key, blocker string) {
	r.board.place(key, "todo", "", true)
	r.board.block(key, []string{blocker})
	at := time.Now().UTC().Format(time.RFC3339Nano)
	r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "artifact_id": nil, "project": r.cfg.Project, "seq": 2, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "human"}, "notify": true, "created_at": at,
		"payload": map[string]any{
			"key": key, "title": key, "project": r.cfg.Project, "parent": nil, "ancestors": []string{},
			"status": "todo", "changed": []string{"status", "labels"}, "rank": "U", "labels": liveDispatchLabels(true),
			"claim": nil, "blocked_by": []string{blocker}, "last_seq": 2, "resolved_repo": liveRepo, "closed_at": nil,
			"created_at": at, "updated_at": at,
		},
	})
}

// rootsWait hands the two roots to Legion, each blocked by its blocker, and reads both held: listed
// blocked by their blocker and holding no slot.
func (r *blockerMergeLive) rootsWait() {
	r.handOver(r.waiting, r.merged)
	r.handOver(r.held, r.stacked)
	r.note("drove Dispatch's issue.updated of a person handing %s to Legion blocked by %s, and %s blocked by %s", r.waiting, r.merged, r.held, r.stacked)
	r.holds("roots-held", "both roots listed blocked by their blockers", func() bool {
		state := r.d.state()
		return slices.Equal(blockedBy(state, r.waiting), []string{r.merged}) && slices.Equal(blockedBy(state, r.held), []string{r.stacked})
	})
	state := r.d.state()
	for _, key := range []string{r.waiting, r.held} {
		if holdsSlot(state, key) {
			r.fail("roots-held", "%s holds a slot while its blocker has not merged", key)
		}
	}
	r.note("read back: admission.blocked lists %s on %s and %s on %s, and neither holds a slot", r.waiting, r.merged, r.held, r.stacked)
}

// mergeOf publishes GitHub's merge of key's pull request numbered number at head into base, as
// Envoy relays the closed event of a merged pull request with GitHub's merged_at, which a blocker's
// merge is judged by, and waits for the daemon to apply it.
func (r *blockerMergeLive) mergeOf(number int, key, head, base string) {
	at := time.Now().UTC()
	r.waitProcessed(r.publishPullRequest(livePullRequestEvent{action: "closed", number: number, issue: key, head: head, base: base,
		title: "the blocker " + key, updated: at, merge: "merge-" + head, mergedAt: at}, fmt.Sprintf("pr-%d-merged", number)))
	r.note("drove GitHub's merge of #%d at %s into %s, merged_at %s", number, head, base, at.Format(time.RFC3339))
}

// stackedMergeHolds publishes GitHub's merge of the stacked blocker's pull request into the merged
// blocker's branch, and reads its dependent still held once the record holds that merge, its base
// and its time.
func (r *blockerMergeLive) stackedMergeHolds() {
	r.mergeOf(r.stackedPR, r.stacked, blockerStackedHead, claim.IssueBranch(r.merged))
	r.holds("merge-recorded", "the record of #"+strconv.Itoa(r.stackedPR)+" merged into "+claim.IssueBranch(r.merged), func() bool {
		pr := r.pullRequestOf(r.stacked)
		return pr.State == record.PullRequestMerged && pr.Base == claim.IssueBranch(r.merged) && !pr.MergedAt.IsZero()
	})
	// Two processed ticks include a full turn after this read, even if the first was already running.
	ticks := controllerTicks(r.t, r.st.Pool())
	r.holds("held-by-a-merge-into-another-branch", "two more processed controller ticks", func() bool {
		return controllerTicks(r.t, r.st.Pool()) >= ticks+2
	})
	state := r.d.state()
	if got := blockedBy(state, r.held); !slices.Equal(got, []string{r.stacked}) || holdsSlot(state, r.held) {
		r.fail("held-by-a-merge-into-another-branch", "%s is blocked by %v with slot %t, want blocked by %s with no slot",
			r.held, got, holdsSlot(state, r.held), r.stacked)
	}
	r.note("read back after two controller ticks: %s's pull request is recorded merged into %s, and %s is still blocked by it with no slot",
		r.stacked, claim.IssueBranch(r.merged), r.held)
}

// mergeStartsTheRoot publishes GitHub's merge of the merged blocker's pull request into main, and
// reads its dependent leave the blocked list and take a slot while the blocker stands in verifying
// and Dispatch shows it not done, and the stacked blocker's dependent still held.
func (r *blockerMergeLive) mergeStartsTheRoot() {
	r.mergeOf(r.mergedPR, r.merged, blockerMergedHead, "main")
	var state api.State
	r.holds("starts-at-the-merge", r.waiting+" taking a slot", func() bool {
		state = r.d.state()
		return len(blockedBy(state, r.waiting)) == 0 && holdsSlot(state, r.waiting)
	})
	if got := state.Issues[r.merged].Phase; got != phase.Verifying {
		r.fail("blocker-not-done", "%s stands in %s once %s started, want verifying", r.merged, got, r.waiting)
	}
	if status := r.board.statusOf(r.merged); status == "done" {
		r.fail("blocker-not-done", "Dispatch shows %s done once %s started, want it not done", r.merged, r.waiting)
	}
	if got := blockedBy(state, r.held); !slices.Equal(got, []string{r.stacked}) || holdsSlot(state, r.held) {
		r.fail("held-by-a-merge-into-another-branch", "%s is blocked by %v with slot %t, want blocked by %s with no slot",
			r.held, got, holdsSlot(state, r.held), r.stacked)
	}
	r.note("read back: %s left admission.blocked and holds a slot while %s stands in %s and Dispatch shows it %s; %s is still blocked by %s",
		r.waiting, r.merged, state.Issues[r.merged].Phase, r.board.statusOf(r.merged), r.held, r.stacked)
}

// pullRequestOf is the record of key's pull request on its own branch, which no route shows whole.
func (r *blockerMergeLive) pullRequestOf(key string) record.PullRequest {
	r.t.Helper()
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequestOnBranch(ctx, tx, key, claim.IssueBranch(key))
		return err
	}); err != nil {
		r.t.Fatalf("read the pull request of %s: %v", key, err)
	}
	if pr == nil {
		r.t.Fatalf("the store records no pull request for %s", key)
	}
	return *pr
}

// This exercises the tick's GitHub read rather than a recorded blocker's webhook path.
func TestAnUnrecordedBlockersMergeStartsItsRootLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	proof := newLiveProof(t, "scripts/e2e/blocker-merge.sh")
	proof.cfg.AdmissionCap = 4
	proof.cfg.BlockerMergeEndsWait = true
	proof.cfg.ControllerWakeInterval = 5 * time.Second
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &blockerMergeLive{liveProof: proof, labelledSteps: labelledSteps{test: t},
		merged: proof.cfg.Project + "-1", waiting: proof.cfg.Project + "-3", mergedPR: int(number) + 1}
	path := fmt.Sprintf("/pulls/%d", r.mergedPR)
	pull := func(merged bool) map[string]any {
		answer := map[string]any{"number": r.mergedPR, "state": "open", "merged": false,
			"base": map[string]any{"ref": "main", "sha": liveBaseSHA, "repo": map[string]any{"full_name": liveRepo}},
			"head": map[string]any{"ref": "outside-work", "sha": blockerMergedHead, "repo": map[string]any{"full_name": liveRepo}}}
		if merged {
			answer["state"], answer["merged"], answer["merged_at"] = "closed", true, time.Now().UTC().Format(time.RFC3339)
		}
		return answer
	}
	r.board.place(r.merged, "in_review", "", false)
	r.board.attributePullRequest(r.merged, liveRepo, r.mergedPR, "open")
	r.board.retainIssueUpdate(r.merged, 1, "in_review", "", false)
	r.board.trackStatusWrites(r.merged, 1)
	r.board.listing()
	github := &liveGitHub{t: t, key: proof.cfg.Project + "-9", number: int(number) + 9, base: "main", sha: blockerStackedHead,
		also: map[string]any{path: pull(false)}}
	github.url = githubtest.Server(t, githubtest.Spec{Handle: github.ServeHTTP})
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = github.url
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	steps := []string{
		"step1-a-root-waits-on-an-issue-legion-does-not-run",
		"step2-that-issues-merge-into-main-starts-the-root",
	}
	runs := []func(){
		func() {
			r.handOver(r.waiting, r.merged)
			r.note("handed %s to Legion blocked by %s, an issue Legion does not run", r.waiting, r.merged)
			r.holds("root-held", "the root listed blocked by "+r.merged, func() bool {
				return slices.Equal(blockedBy(r.d.state(), r.waiting), []string{r.merged})
			})
			// The merge is read on a controller turn, so the root's wait is read back after two of
			// them: a turn that read the open pull request as merged would have started it.
			ticks := controllerTicks(r.t, r.st.Pool())
			r.holds("root-held-after-ticks", "two more processed controller ticks", func() bool {
				return controllerTicks(r.t, r.st.Pool()) >= ticks+2
			})
			state := r.d.state()
			if got := blockedBy(state, r.waiting); !slices.Equal(got, []string{r.merged}) || holdsSlot(state, r.waiting) {
				r.fail("root-held-after-ticks", "%s is blocked by %v with slot %t while #%d is open, want blocked by %s with no slot",
					r.waiting, got, holdsSlot(state, r.waiting), r.mergedPR, r.merged)
			}
		},
		func() {
			github.mu.Lock()
			github.also[path] = pull(true)
			github.mu.Unlock()
			r.board.mu.Lock()
			r.board.pullRequests[r.merged][0]["state"] = "merged"
			r.board.mu.Unlock()
			r.holds("starts-at-the-merge", r.waiting+" taking a slot", func() bool {
				state := r.d.state()
				return len(blockedBy(state, r.waiting)) == 0 && holdsSlot(state, r.waiting)
			})
			if status := r.board.statusOf(r.merged); status == "done" {
				r.fail("blocker-not-done", "Dispatch shows %s done, want in_review", r.merged)
			}
			r.note("%s left admission.blocked and holds a slot while Dispatch shows %s %s", r.waiting, r.merged, r.board.statusOf(r.merged))
		},
	}
	for i, name := range steps {
		if !r.run(name, runs[i]) {
			return
		}
	}
}

// blockerReopenLive is blockerMergeLive with a blocker done unmerged, its pull request, the root
// given, and the daemon's owed-pass timer, whose counts say when every pass a fact owed has run.
type blockerReopenLive struct {
	blockerMergeLive
	unmerged, given string
	unmergedPR      int
	passes          *owedPassTimer
}

func TestABlockersReopenTakesTheStartedSlotOnlyWhereItHadNotMergedLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	proof := newLiveProof(t, "scripts/e2e/blocker-merge.sh")
	proof.cfg.AdmissionCap = 4
	proof.cfg.BlockerMergeEndsWait = true
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	r := &blockerReopenLive{blockerMergeLive: blockerMergeLive{liveProof: proof, labelledSteps: labelledSteps{test: t},
		merged: proof.cfg.Project + "-1", waiting: proof.cfg.Project + "-3", mergedPR: int(number) + 1},
		unmerged: proof.cfg.Project + "-2", given: proof.cfg.Project + "-4", unmergedPR: int(number) + 2}
	github := &liveGitHub{t: t, key: proof.cfg.Project + "-9", number: int(number) + 9, base: "main", sha: blockerStackedHead,
		also: map[string]any{}}
	closed := time.Now().UTC().Add(-time.Hour)
	r.doneBlocker(github, r.merged, r.mergedPR, closed, true)
	r.doneBlocker(github, r.unmerged, r.unmergedPR, closed, false)
	r.board.listing()
	github.url = githubtest.Server(t, githubtest.Spec{Handle: github.ServeHTTP})
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = github.url
	// No controller turn runs, so no turn's read accepts a merge: the read each reopen makes decides it.
	o.controllerTicks = make(chan time.Time)
	o.owedPasses = func(timer *owedPassTimer) { r.passes = timer }
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	steps := []string{
		"step1-a-dependent-starts-past-a-done-merged-blocker",
		"step2-its-reopen-keeps-the-started-slot",
		"step3-a-reopen-of-a-done-unmerged-blocker-takes-the-slot",
	}
	runs := []func(){func() { r.startsPast(r.waiting, r.merged) }, r.mergedReopenKeepsTheSlot, r.unmergedReopenTakesTheSlot}
	for i, name := range steps {
		if !r.run(name, runs[i]) {
			return
		}
	}
}

// doneBlocker shows key unlabelled and done at sequence 3, its pull request closed at closed, into main where merged.
func (r *blockerReopenLive) doneBlocker(github *liveGitHub, key string, number int, closed time.Time, merged bool) {
	r.board.place(key, "todo", "", false)
	r.board.retainIssueCreated(key, "todo")
	r.board.retainStatusChange(key, 2, "in_review", "", false)
	r.board.retainStatusChange(key, 3, "done", "", false)
	r.board.trackStatusWrites(key, 3)
	pull := githubrest.PullRequest{Number: number, State: "closed", CreatedAt: closed.Add(-time.Hour), ClosedAt: &closed}
	pull.Base.Ref, pull.Base.Repo = "main", &githubrest.Repo{FullName: liveRepo}
	pull.Head.Ref, pull.Head.SHA, pull.Head.Repo = "outside-work-"+key, blockerMergedHead, &githubrest.Repo{FullName: liveRepo}
	events, state := []record.BlockerPREvent{{Type: "closed", At: closed}}, "closed"
	if merged {
		pull.Merged, pull.MergedAt, pull.MergeCommitSHA = true, &closed, "merge-"+key
		events, state = append([]record.BlockerPREvent{{Type: "merged", At: closed}}, events...), "merged"
	}
	r.board.attributePullRequest(key, liveRepo, number, state)
	github.also[fmt.Sprintf("/pulls/%d", number)] = pull
	github.also[fmt.Sprintf("/issues/%d/events", number)] = events
}

// startsPast hands root to Legion blocked by blocker, reads it take a slot past blocker by one cut at 3, and opens its gate.
func (r *blockerReopenLive) startsPast(root, blocker string) {
	r.handOver(root, blocker)
	r.note("drove Dispatch's issue.updated of a person handing %s to Legion blocked by %s, which Dispatch shows done at sequence 3", root, blocker)
	r.holds("starts-past-the-done-blocker", root+" taking a slot", func() bool {
		state := r.d.state()
		return len(blockedBy(state, root)) == 0 && holdsSlot(state, root)
	})
	if cuts := r.cutsOn(blocker); len(cuts) != 1 || cuts[0].Dependent != root || cuts[0].Seq != 3 {
		r.fail("stands-past-it-by-a-cut", "the cuts on %s are %+v, want one of %s at sequence 3, where Dispatch showed it done", blocker, cuts, root)
	}
	r.note("read back: %s holds a slot, and its one cut on %s stands at sequence 3", root, blocker)
	r.opensTheGate(root)
}

// opensTheGate applies root's register_gate of its spec, which a person approved, as the route applies it (TestR14Cases' settle).
func (r *blockerReopenLive) opensTheGate(root string) {
	r.t.Helper()
	spec := "spec-" + root
	r.board.approve(spec, 1, 1)
	mark := record.EventMark{Seq: 2, At: time.Now().UTC()}
	engine := workflow.New(r.records, engineConfig(r.cfg, "", nil), quietLogger())
	result, err := intake.ApplyFact(context.Background(), r.st.Pool(), "api", "gate:"+root+":"+spec+":1", intake.GateRegistered{Issue: root,
		ArtifactID: spec, Version: 1, DispatchVersion: 1, ApprovedVersion: 1, ApprovedMark: mark, Since: mark,
		ReviewedBy: dispatch.Actor{Kind: "user", ID: liveApprover}}, engine)
	if err != nil || result.Refusal != nil {
		r.fail("past-its-design-gate", "the registration of %s's approved spec = %+v, %v", root, result.Refusal, err)
	}
	r.holds("past-its-design-gate", root+" in planning", func() bool {
		state := r.d.state()
		return state.Issues[root].Phase == phase.Planning && holdsSlot(state, root)
	})
	r.note("drove the registration of %s's spec, approved by %s, and read %s leave admitted for planning, holding its slot", root, liveApprover, root)
}

// mergedReopenKeepsTheSlot reopens merged and reads waiting keep its slot, the cut decided.
func (r *blockerReopenLive) mergedReopenKeepsTheSlot() {
	r.reopen(r.merged)
	// The reopen's own pass, in its transaction, or a pass it owes would give the slot back, so the
	// step reads the slot once every admission pass owed has run, on two reads in a row: the owe of
	// the reopen's pass is told from its commit hook, just after the reopen reads as applied.
	paid := 0
	r.holds("keeps-its-slot", "every admission pass owed after the reopen paid", func() bool {
		if r.paid() >= r.owed() {
			paid++
		} else {
			paid = 0
		}
		return paid >= 2
	})
	if !holdsSlot(r.d.state(), r.waiting) {
		r.fail("keeps-its-slot", "%s gave its slot back at the reopen of %s, whose pull request merged into main before %s stood past its done",
			r.waiting, r.merged, r.waiting)
	}
	if cuts := r.cutsOn(r.merged); len(cuts) != 0 {
		r.fail("the-reopen-decides-the-cut", "the cuts on %s are %+v once its reopen applied, want none", r.merged, cuts)
	}
	r.note("read back once the passes owed at the reopen ran: %s still holds its slot, and no cut on %s is left", r.waiting, r.merged)
}

// owed and paid are the daemon's counts of the admission passes facts owed and passes paid.
func (r *blockerReopenLive) owed() uint64 {
	r.passes.mu.Lock()
	defer r.passes.mu.Unlock()
	return r.passes.owed
}

func (r *blockerReopenLive) paid() uint64 {
	r.passes.mu.Lock()
	defer r.passes.mu.Unlock()
	return r.passes.paid
}

// unmergedReopenTakesTheSlot starts given past unmerged, reopens unmerged and reads given give its slot back, the cut decided.
func (r *blockerReopenLive) unmergedReopenTakesTheSlot() {
	r.startsPast(r.given, r.unmerged)
	r.reopen(r.unmerged)
	r.holds("gives-its-slot-back", r.given+" giving its slot back", func() bool { return !holdsSlot(r.d.state(), r.given) })
	if cuts := r.cutsOn(r.unmerged); len(cuts) != 0 {
		r.fail("the-reopen-decides-the-cut", "the cuts on %s are %+v once its reopen applied, want none", r.unmerged, cuts)
	}
	r.note("read back: %s gave its slot back, and no cut on %s is left", r.given, r.unmerged)
}

// reopen moves key from done at sequence 3 to in_progress at 4, as a person does, and waits for the daemon to apply it.
func (r *blockerReopenLive) reopen(key string) {
	r.t.Helper()
	var event map[string]any
	if err := json.Unmarshal(r.board.retainStatusChange(key, 4, "in_progress", "", false).raw, &event); err != nil {
		r.t.Fatal(err)
	}
	id := r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", event)
	testwait.Eventually(r.t, "the daemon to apply the reopen of "+key, func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = 'dispatch' and event_id = $1)", id).Scan(&applied); err != nil {
			r.t.Fatal(err)
		}
		return applied
	})
	r.note("drove a person's move of %s from done at sequence 3 to in_progress at 4, and the daemon applied it", key)
}

// cutsOn is every cut the store holds on blocker.
func (r *blockerReopenLive) cutsOn(blocker string) []record.BlockerCut {
	r.t.Helper()
	var cuts []record.BlockerCut
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		cuts, err = r.records.BlockerCutsOn(ctx, tx, []string{blocker})
		return err
	}); err != nil {
		r.t.Fatalf("read the cuts on %s: %v", blocker, err)
	}
	return cuts
}

func TestRecordedAndUnrecordedBlockerMergeLive(t *testing.T) {
	// Not parallel: it runs the live blocker-merge proofs, which share the one live environment.
	t.Run("recorded", TestARootStartsWhenItsBlockersPullRequestMergesLive)
	emptyLiveNotificationStream(t)
	t.Run("unrecorded", TestAnUnrecordedBlockersMergeStartsItsRootLive)
	emptyLiveNotificationStream(t)
	t.Run("reopen", TestABlockersReopenTakesTheStartedSlotOnlyWhereItHadNotMergedLive)
}
