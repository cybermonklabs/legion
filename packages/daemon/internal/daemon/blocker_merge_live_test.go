//go:build e2e

// The live proof that a blocked_by wait ends at the blocker's merge (INFRA-6366 R14, INFRA-3570
// L23). Two roots of the project are handed to Legion, each blocked by an issue the daemon runs and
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
package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
	// A merge that ends a wait releases its dependent on the next controller turn, so the read
	// waits past one (ControllerWakeInterval) before it reads the dependent still held. A shorter
	// wait would pass whatever the daemon decided, and the blocker-any-branch control, which
	// releases on that turn, would prove nothing.
	time.Sleep(r.cfg.ControllerWakeInterval + liveSettle)
	state := r.d.state()
	if got := blockedBy(state, r.held); !slices.Equal(got, []string{r.stacked}) || holdsSlot(state, r.held) {
		r.fail("held-by-a-merge-into-another-branch", "%s is blocked by %v with slot %t, want blocked by %s with no slot",
			r.held, got, holdsSlot(state, r.held), r.stacked)
	}
	r.note("read back over %s: %s's pull request is recorded merged into %s, and %s is still blocked by it with no slot",
		r.cfg.ControllerWakeInterval+liveSettle, r.stacked, claim.IssueBranch(r.merged), r.held)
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
	proof := newLiveProof(t, "scripts/e2e/blocker-merge.sh")
	proof.cfg.AdmissionCap = 4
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
			time.Sleep(2*r.cfg.ControllerWakeInterval + liveSettle)
			state := r.d.state()
			if got := blockedBy(state, r.waiting); !slices.Equal(got, []string{r.merged}) || holdsSlot(state, r.waiting) {
				r.fail("root-held", "%s is blocked by %v with slot %t while #%d is open, want blocked by %s with no slot",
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
