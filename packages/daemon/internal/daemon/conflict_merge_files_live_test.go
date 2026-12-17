//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A merge of main into the approved head H keeps the approval and every pass, whatever else the
// merge changes, and a merge of anything else into H is a change of the task's work (spec v129
// R13, R24; Verification v-conflict-merge). The daemon judges the move from H to the merge M by
// M's parents, which GitHub's stand-in reads from the proof's repository (liveGitHub's
// answerCommit and answerCompare, against the repository's default branch). In three cases M
// merges main's head into H: resolving the conflict alone, with an extra edit of another file, or
// with a file put back to an older content. Nothing runs again, the merger is told its approval
// stands at M, and the repository's rule (conflictFilesMergeGate) merges M under the approval of H
// once M's required check passes. In the fourth, task-b-head, M merges the head of task B, which
// A's work builds on, in place of main's; B's head holds main's head, but it is no commit of main.
// The approval reads no, the tester and the reviewer run again at M, and M merges once the
// reviewer approves it there.
//
// The check's second negative control is the mutation two-parents-forward of
// scripts/e2e/scratch-world/mutate.mjs, which takes every merge of two parents as a forward merge
// of main: a driver built from a copy of the checkout with it fails at task-b-head, where the
// approval and the passes then carry to M.
func TestAMergeOfTheBaseKeepsTheApprovalWhateverElseItChangesLive(t *testing.T) {
	// Not parallel: its sequential daemon runs share one notification stream.
	natsURL := workflowNATS(t)
	dir := t.TempDir()
	git := fixturegit.Isolated(t, dir).With("GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion@example.invalid", "GIT_ALLOW_PROTOCOL=file")
	seed := filepath.Join(dir, "seed")
	git.Run(dir, fixturegit.InitWorkTree(seed, conflictBase)...)
	write := func(work, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(work, message string) string {
		t.Helper()
		git.Run(work, "git", "add", "-A")
		git.Run(work, "git", "commit", "--quiet", "-m", message)
		return strings.TrimSpace(git.Out(work, "git", "rev-parse", "HEAD"))
	}
	write(seed, "a.go", "base\n")
	write(seed, "b.go", "unchanged\n")
	write(seed, "c.go", "old main\n")
	start := commit(seed, "base")
	// Task A needs task B, so A's work builds on B's.
	git.Run(seed, "git", "switch", "--quiet", "-c", "task-b")
	write(seed, "d.go", "task b\n")
	commit(seed, "task b adds d")
	git.Run(seed, "git", "switch", "--quiet", "-c", "task")
	write(seed, "a.go", "task\n")
	head := commit(seed, "task changes a")
	git.Run(seed, "git", "switch", "--quiet", conflictBase)
	write(seed, "a.go", "main\n")
	write(seed, "c.go", "new main\n")
	base := commit(seed, "main changes a and c")
	// B's head then moves on: it merges main and changes d.go again, so it holds main's head and
	// work that H lacks.
	git.Run(seed, "git", "switch", "--quiet", "task-b")
	git.Run(seed, "git", "merge", "--quiet", "--no-edit", conflictBase)
	write(seed, "d.go", "task b, again\n")
	bHead := commit(seed, "task b changes d again")
	for _, tc := range []struct {
		name, changedFile, content string
		// taskB makes the merger merge the head of task B into H in place of main's.
		taskB bool
	}{
		{name: "only-a.go"},
		{name: "extra-b.go", changedFile: "b.go", content: "extra edit\n"},
		{name: "dropped-c.go", changedFile: "c.go", content: "old main\n"},
		{name: "task-b-head", taskB: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not parallel: each daemon consumes this test's shared broker stream.
			proof := newLiveProofWith(t, natsURL, false, true)
			number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
			if err != nil {
				t.Fatal(err)
			}
			issue := liveIssueProof{liveProof: proof, rt: fake.NewRuntime(), built: &built{}, key: proof.cfg.Project + "-1",
				number: int(number) + 1, base: conflictBase, title: "a merge of the base keeps the approval"}
			r := &carryLive{conflictMergerLive: conflictMergerLive{conflictLive: conflictLive{liveIssueProof: issue}}, labelledSteps: labelledSteps{test: t}}
			root := t.TempDir()
			origin := filepath.Join(root, "acme", "widgets.git")
			if err := os.MkdirAll(filepath.Dir(origin), 0o700); err != nil {
				t.Fatal(err)
			}
			git.Run(root, "git", "clone", "--quiet", "--bare", seed, origin)
			git.Run(root, "git", "--git-dir", origin, "update-ref", "refs/heads/"+conflictBase, start)
			branch := claim.IssueBranch(r.key)
			git.Run(root, "git", "--git-dir", origin, "update-ref", "refs/heads/"+branch, head)
			bBranch := claim.TaskBranch(r.key, "b")
			git.Run(root, "git", "--git-dir", origin, "update-ref", "refs/heads/"+bBranch, bHead)
			merges, other := conflictBase, base
			if tc.taskB {
				merges, other = bBranch, bHead
			}
			rules := conflictRulesFor(conflictBase, false)
			rules["/rules/branches/"+conflictBase].([]map[string]any)[0]["parameters"] = map[string]any{"required_approving_review_count": 1}
			rules["/pulls"] = []any{map[string]any{
				"number": r.number, "state": "open",
				"base": map[string]any{"ref": conflictBase, "repo": map[string]string{"full_name": liveRepo}},
				"head": map[string]any{"ref": branch, "sha": head, "repo": map[string]string{"full_name": liveRepo}},
			}}
			r.serveGitHub(&liveGitHub{sha: head, also: rules, origin: origin, git: git})
			gate := &conflictFilesMergeGate{t: t, github: r.github}
			github := httptest.NewServer(gate)
			t.Cleanup(github.Close)
			r.github.url = github.URL
			r.seedImplementing(head)
			r.board.trackStatusWrites(r.key, 1)
			r.write("the implementer, tester and reviewer plan", func(tx pgx.Tx) error {
				v := record.PlanVersion{Issue: r.key, Generation: 1, Version: 1, ArtifactID: "plan-" + r.key,
					Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now()}
				task := record.PlanTask{Issue: r.key, Generation: 1, Task: "default", PlanVersion: 1, BlockText: "Build the change.",
					State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
				steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
					{Issue: r.key, Generation: 1, Task: "default", Position: 1, Role: "implementer", Type: "implementation"},
					{Issue: r.key, Generation: 1, Task: "default", Position: 2, Role: "tester", Type: "testing"},
					{Issue: r.key, Generation: 1, Task: "default", Position: 3, Role: "reviewer", Type: "review"},
				})
				return seedRunningPlan(context.Background(), tx, r.records, v, []record.PlanTask{task}, steps,
					map[string]record.RunEntry{"default": {Entry: 1}}, map[string]claim.Token{"default": r.token(claim.RoleImplementer)})
			})
			if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{Token: r.token(claim.RoleArchitect), Project: r.project,
				Tree: r.key, Issue: r.key, Role: claim.RoleArchitect, Generation: 1, State: supervise.StateLaunching,
				BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1}); err != nil {
				t.Fatal(err)
			}
			writePrompt(t, r.cfg, r.token(claim.RoleArchitect))
			r.bootLogged()
			t.Cleanup(func() {
				if t.Failed() {
					for _, line := range r.logged.matching(func(line loggedRecord) bool {
						return line.Attrs["error"] != nil || line.Message == "workflow: phase changed" || line.Attrs["claim"] == string(r.token(claim.RoleReviewer))
					}) {
						t.Logf("%s %+v", line.Message, line.Attrs)
					}
					held := r.d.claim(r.token(claim.RoleReviewer))
					t.Logf("reviewer state=%s generation=%d session=%s", held.State, held.Generation, held.Session)
					for role, run := range conflictFilesRuns(r) {
						t.Logf("%s: run=%v state=%s start=%s end=%s", role, run.Ref, run.Mark, run.StartCommit, run.EndCommit)
					}
				}
			})
			r.arch = r.claimant(claim.RoleArchitect, "ses_architect")
			conflictFilesServe(r.arch)
			r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
			implementer := conflictFilesServe(r.imp)
			implementer.takeTask("Phase: implementing")
			conflictFilesComplete(t, r.imp, head, "", "implement")
			r.waitFor("testing H", func(got api.Issue) bool { return got.Phase == phase.Testing })
			tester := conflictFilesServe(r.claimant(claim.RoleTester, "ses_tester"))
			tester.takeTask("Phase: testing")
			conflictFilesComplete(t, tester.liveClaimant, head, "pass", "test")
			r.waitFor("reviewing H", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
			r.reviewer = r.claimant(claim.RoleReviewer, "ses_reviewer")
			reviewer := conflictFilesServe(r.reviewer)
			reviewer.takeTask("Phase: reviewing")
			r.github.answers("clean", false)
			r.publishSettlementOf(r.number, head, 1, []string{conflictRequiredCheck}, nil)
			gate.settle(head)
			gate.attempt(head, http.StatusMethodNotAllowed)
			conflictFilesComplete(t, r.reviewer, head, "", "review")
			r.publishReviewAs(r.number, "approved", head, legionFooter(r.reviewer.session, head), 1, 1)
			gate.approve(head)
			r.waitFor("retro after approval of H", func(got api.Issue) bool { return got.Phase == phase.Retro })
			implementer.takeTask("Phase: retro")
			rating, reason := 4, "The plan fit the work."
			if status, failure := r.imp.completeWith(api.HandoffCompleteRequest{Summary: "retro complete", Commit: head,
				PlanRating: &rating, PlanReason: &reason}); status != http.StatusOK {
				t.Fatalf("retro completion = %d %+v", status, failure)
			}
			r.imp.endTurn()
			r.waitFor("merging H", func(got api.Issue) bool { return got.Phase == phase.Merging })
			r.merger = r.claimant(claim.RoleMerger, "ses_merger")
			mergerAgent := conflictFilesServe(r.merger)
			mergerAgent.takeTask("Phase: merging")
			r.merger.endTurn()
			if decision := approvalOf(r); decision == nil || decision.State != "approved" || decision.Head != head {
				t.Fatalf("the approval at H was not recorded on the reviewer row: %+v", decision)
			}
			before := conflictFilesRuns(r)
			for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
				if run := before[role]; run.EndCommit != head || run.Mark != record.RunEnded {
					t.Fatalf("%s's pass = %+v, want ended at H %s", role, run, head)
				}
			}
			git.Run(root, "git", "--git-dir", origin, "update-ref", "refs/heads/"+conflictBase, base)
			merger := filepath.Join(root, "merger")
			git.Run(root, "git", "clone", "--quiet", "--branch", branch, origin, merger)
			if out, err := git.Try(merger, "git", "merge", "--no-ff", "--no-commit", "origin/"+merges); err == nil || !strings.Contains(out, "CONFLICT") {
				t.Fatalf("%s into H did not conflict: %v\n%s", merges, err, out)
			}
			if unmerged := strings.TrimSpace(git.Out(merger, "git", "diff", "--name-only", "--diff-filter=U")); unmerged != "a.go" {
				t.Fatalf("conflicted files = %q, want a.go", unmerged)
			}
			write(merger, "a.go", "resolved\n")
			if tc.changedFile != "" {
				write(merger, tc.changedFile, tc.content)
			}
			subject := "Merge " + merges + " and resolve a"
			merged := commit(merger, subject)
			git.Run(merger, "git", "push", "--quiet", "origin", branch)
			r.github.answers("blocked", true)
			r.github.mu.Lock()
			r.github.also["/pulls"].([]any)[0].(map[string]any)["head"].(map[string]any)["sha"] = merged
			r.github.mu.Unlock()
			r.pushAs(head, merged, subject, implementerLogin)
			gate.attempt(merged, http.StatusMethodNotAllowed)
			r.holds("move-judged", "the judgement of the move from H to M", func() bool {
				read := moveReadOf(r.pullRequestOf(r.key), head, merged)
				return read != nil && read.Forward != nil
			})
			pr := r.pullRequestOf(r.key)
			read := moveReadOf(pr, head, merged)
			commitRead, compareRead := "/commits/"+merged, "/compare/"+conflictBase+"..."+other
			if asked := r.github.movesRead(); !slices.Contains(asked, commitRead) || !slices.Contains(asked, compareRead) {
				t.Fatalf("GitHub was asked %v for the move, want %s and %s", asked, commitRead, compareRead)
			}
			approved := head
			if tc.taskB {
				if *read.Forward {
					t.Fatalf("the move from H %s to M %s is judged a forward merge of main; want none: M's other parent %s is task B's head, no commit of main",
						read.Before, read.SHA, bHead)
				}
				conflictFilesApprovalMessage(r, 0, merged)
				if decision := approvalOf(r); decision == nil || decision.Head != head || classify.Approved(decision) || decision.EndedReason == "" {
					t.Fatalf("the approval after a merge of task B's head is %+v, want the review of H set to no", decision)
				}
			} else {
				if !*read.Forward {
					t.Fatalf("the move from H to M is judged %+v, want a forward merge: M merges main's head %s into H", *read, base)
				}
				judged := pr
				judged.ReviewDecision = approvalOf(r)
				if decision := judged.ReviewDecision; !classify.Approved(decision) || decision.Head != head || !classify.ApprovalStands(judged) {
					t.Fatalf("the approval after a merge of the base is %+v (stands %t), want the review of H, yes, standing at M",
						decision, classify.ApprovalStands(judged))
				}
				conflictFilesApprovalMessage(r, 0, merged)
				for role, previous := range before {
					if now := conflictFilesRuns(r)[role]; now.Ref != previous.Ref {
						t.Fatalf("%s ran again after a merge of the base: before %+v, after %+v", role, previous, now)
					}
				}
				if got := r.issue(r.key).Phase; got != phase.Merging {
					t.Fatalf("a merge of the base moved the task to %s, want merging", got)
				}
			}
			r.github.answers("clean", false)
			r.publishSettlementOf(r.number, merged, 2, []string{conflictRequiredCheck}, nil)
			gate.settle(merged)
			if tc.taskB {
				// M merges no commit of main into H, so the repository's rule refuses it under the
				// approval of H too. The work changed: the passes of the tester and the reviewer are
				// stale, the task returns to its testing step, and both run again at M.
				gate.attempt(merged, http.StatusMethodNotAllowed)
				r.waitFor("testing M", func(got api.Issue) bool { return got.Phase == phase.Testing })
				tester.takeTask("Phase: testing")
				conflictFilesComplete(t, tester.liveClaimant, merged, "pass", "test")
				r.waitFor("reviewing M", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
				generation := r.reviewer.generation
				testwait.Eventually(t, "the reviewer relaunched at M", func() bool {
					return lastLaunch(t, r.rt, r.token(claim.RoleReviewer)).Generation > generation
				})
				_ = r.reviewer.sh.conn.Close()
				testwait.Eventually(t, "the reviewer's old shim to disconnect", func() bool { return !r.built.connected(r.reviewer.token) })
				r.reviewer = r.claimant(claim.RoleReviewer, "ses_reviewer")
				reviewer = conflictFilesServe(r.reviewer)
				reviewer.takeTask("Phase: reviewing")
				conflictFilesComplete(t, r.reviewer, merged, "", "review")
				r.publishReviewAs(r.number, "approved", merged, legionFooter(r.reviewer.session, merged), 3, 3)
				gate.approve(merged)
				approvalCommitFinishRetro(t, r, implementer, merged)
				// The reviewer's run ends at its approval, so both new passes are read once the retro
				// that follows it has started.
				after := conflictFilesRuns(r)
				for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
					if run := after[role]; run.Ref == before[role].Ref || run.StartCommit != merged || run.EndCommit != merged || run.Mark != record.RunEnded {
						t.Fatalf("%s's pass after the merge of task B's head = %+v (before %+v), want a new pass at M %s", role, run, before[role], merged)
					}
				}
				mergerAgent.takeTask("Phase: merging")
				r.merger.endTurn()
				approved = merged
			}
			pr = r.pullRequestOf(r.key)
			decision := approvalOf(r)
			judged := pr
			judged.ReviewDecision = decision
			if decision == nil || decision.State != "approved" || decision.Head != approved || !classify.ApprovalStands(judged) {
				t.Fatalf("merger has no approval at %s: %+v", merged, decision)
			}
			gate.attempt(merged, http.StatusOK)
			land := filepath.Join(root, "land")
			git.Run(root, "git", "clone", "--quiet", "--branch", conflictBase, origin, land)
			git.Run(land, "git", "merge", "--quiet", "--no-ff", "-m", "Merge approved task", "origin/"+branch)
			git.Run(land, "git", "push", "--quiet", "origin", conflictBase)
			if _, err := git.Try(origin, "git", "--git-dir", origin, "merge-base", "--is-ancestor", merged, conflictBase); err != nil {
				t.Fatalf("main does not contain the merged head %s: %v", merged, err)
			}
			landed := strings.TrimSpace(git.Out(land, "git", "rev-parse", "HEAD"))
			payload, err := json.Marshal(map[string]string{
				"kind": "pr", "action": "closed", "repo": liveRepo, "number": strconv.Itoa(r.number), "merged": "true",
				"head_sha": merged, "merge_commit_sha": landed, "base_ref": conflictBase, "head_ref": branch, "head_repo": liveRepo,
				"updated_at": time.Now().UTC().Format(time.RFC3339),
			})
			if err != nil {
				t.Fatal(err)
			}
			r.waitProcessed(r.publish(fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), r.number), "github", "merged-"+landed, string(payload)))
			r.holds("merged-after-passes", "the task done after merging M", func() bool { return r.issue(r.key).Phase == phase.Done })
		})
	}
}

func conflictFilesComplete(t *testing.T, worker *liveClaimant, head, verdict, word string) {
	t.Helper()
	if status, failure := worker.complete("completed "+word, head, verdict, worker.handoff(word)); status != http.StatusOK {
		t.Fatalf("%s completion = %d %+v", word, status, failure)
	}
	worker.endTurn()
}

func conflictFilesRuns(r *carryLive) map[claim.Role]record.Run {
	r.t.Helper()
	result := map[claim.Role]record.Run{}
	r.write("read the task's step passes", func(tx pgx.Tx) error {
		runs, err := r.records.Runs(context.Background(), tx, []string{r.key})
		for _, run := range runs {
			if run.Ref.Place().Kind == record.PlaceStep {
				result[run.Role] = run
			}
		}
		return err
	})
	if len(result) != 3 {
		r.t.Fatalf("read %d own-step runs, want implementer, tester and reviewer", len(result))
	}
	return result
}
