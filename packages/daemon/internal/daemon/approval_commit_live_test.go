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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnApprovalFollowsOnlyItsReviewedCommitLive(t *testing.T) {
	// Not parallel: the eight daemon runs share one notification stream.
	natsURL := workflowNATS(t)
	for _, name := range []string{"implementer-push", "same-tree-force-push", "rebase-on-main", "base-change", "dismissal", "another-reviewer-requests-changes", "approver-push", "conflicting-forward-merge"} {
		t.Run(name, func(t *testing.T) {
			// Not parallel: this daemon consumes the enclosing test's notification stream.
			proof := newLiveProofWith(t, natsURL, false, true)
			issue := liveIssueProof{liveProof: proof, rt: fake.NewRuntime(), built: &built{}, key: proof.cfg.Project + "-1",
				number: 42, base: conflictBase, title: "approval follows its reviewed commit"}
			r := &carryLive{conflictMergerLive: conflictMergerLive{conflictLive: conflictLive{liveIssueProof: issue}}, labelledSteps: labelledSteps{test: t}}
			f := newApprovalCommitGit(t, claim.IssueBranch(r.key))
			if name == "conflicting-forward-merge" {
				f.main = f.heads["main-with-conflict"]
			}
			f.git.Run(f.root, "git", "--git-dir", f.origin, "update-ref", "refs/heads/"+conflictBase, f.main)
			f.git.Run(f.root, "git", "--git-dir", f.origin, "update-ref", "refs/heads/"+claim.IssueBranch(r.key), f.head)
			worker := conflictFilesWorker(t, "file://"+f.root)
			release := make(chan struct{})
			var once sync.Once
			unhold := func() { once.Do(func() { close(release) }) }
			t.Cleanup(unhold)
			bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if repo, ok := forwardMergeRepo(req); ok {
					if name == "conflicting-forward-merge" {
						select {
						case <-release:
						case <-req.Context().Done():
							return
						}
					}
					conflictFilesForward(t, worker, repo, f.main, w, req)
					return
				}
				r.board.ServeHTTP(w, req)
			}))
			t.Cleanup(bridge.Close)
			r.cfg.DispatchURL = bridge.URL
			rules := conflictRulesFor(conflictBase, false)
			rules["/rules/branches/"+conflictBase].([]map[string]any)[0]["parameters"] = map[string]any{"required_approving_review_count": 1}
			rules["/collaborators/another-reviewer/permission"] = map[string]any{"permission": "write", "user": map[string]string{"login": "another-reviewer"}}
			r.serveGitHub(&liveGitHub{sha: f.head, also: rules})
			gate := &conflictFilesMergeGate{t: t, github: r.github, worker: worker, base: f.main}
			github := httptest.NewServer(gate)
			t.Cleanup(github.Close)
			r.github.url = github.URL
			r.seedImplementing(f.head)
			r.board.trackStatusWrites(r.key, 1)
			r.write("the task's three steps", func(tx pgx.Tx) error {
				version := record.PlanVersion{Issue: r.key, Generation: 1, Version: 1, ArtifactID: "plan-" + r.key,
					Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now()}
				task := record.PlanTask{Issue: r.key, Generation: 1, Task: "default", PlanVersion: 1, BlockText: "Build the change.",
					State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
				steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
					{Issue: r.key, Generation: 1, Task: "default", Position: 1, Role: "implementer", Type: "implementation"},
					{Issue: r.key, Generation: 1, Task: "default", Position: 2, Role: "tester", Type: "testing"},
					{Issue: r.key, Generation: 1, Task: "default", Position: 3, Role: "reviewer", Type: "review"},
				})
				return seedRunningPlan(context.Background(), tx, r.records, version, []record.PlanTask{task}, steps,
					map[string]record.RunEntry{"default": {Entry: 1}}, map[string]claim.Token{"default": r.token(claim.RoleImplementer)})
			})
			if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{Token: r.token(claim.RoleArchitect), Project: r.project,
				Tree: r.key, Issue: r.key, Role: claim.RoleArchitect, Generation: 1, State: supervise.StateLaunching,
				BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1}); err != nil {
				t.Fatal(err)
			}
			writePrompt(t, r.cfg, r.token(claim.RoleArchitect))
			r.bootLogged()
			r.arch = r.claimant(claim.RoleArchitect, "ses_architect")
			r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
			implementerAgent := conflictFilesServe(r.imp)
			implementerAgent.takeTask("Phase: implementing")
			conflictFilesComplete(t, r.imp, f.head, "", "implement")
			r.waitFor("testing H", func(got api.Issue) bool { return got.Phase == phase.Testing })
			tester := r.claimant(claim.RoleTester, "ses_tester")
			testerAgent := conflictFilesServe(tester)
			testerAgent.takeTask("Phase: testing")
			conflictFilesComplete(t, tester, f.head, "pass", "test")
			r.waitFor("reviewing H", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
			r.reviewer = r.claimant(claim.RoleReviewer, "ses_reviewer")
			reviewerAgent := conflictFilesServe(r.reviewer)
			reviewerAgent.takeTask("Phase: reviewing")
			r.github.answers("clean", false)
			r.publishSettlementOf(r.number, f.head, 1, []string{conflictRequiredCheck}, nil)
			gate.settle(f.head)
			gate.attempt(f.head, http.StatusMethodNotAllowed)
			conflictFilesComplete(t, r.reviewer, f.head, "", "review")
			r.publishReviewAs(r.number, "approved", f.head, legionFooter(r.reviewer.session, f.head), 1, 1)
			gate.approve(f.head)
			approvalCommitFinishRetro(t, r, implementerAgent, f.head)
			r.merger = r.claimant(claim.RoleMerger, "ses_merger")
			mergerAgent := conflictFilesServe(r.merger)
			task := mergerAgent.takeTask("Phase: merging")
			if want := fmt.Sprintf("Approval of %s stands at head %s.", f.head, f.head); !strings.Contains(task.Message, want) {
				t.Fatalf("merger's initial task = %q, want %q", task.Message, want)
			}
			r.merger.endTurn()
			approved := approvalOf(r)
			if approved == nil || approved.Head != f.head || approved.State != "approved" || approved.Base != conflictBase || approved.ReviewID != 1001 {
				t.Fatalf("approval record = %+v, want review 1001 of H %s on main", approved, f.head)
			}
			before := conflictFilesRuns(r)
			heard := len(r.notices.acceptedOn(r.roleTopic(r.key, claim.RoleMerger)))
			current := f.head
			if name == "base-change" || name == "dismissal" || name == "another-reviewer-requests-changes" {
				gate.approve("")
			}
			switch name {
			case "implementer-push", "same-tree-force-push", "rebase-on-main", "approver-push", "conflicting-forward-merge":
				current = f.heads[name]
				sender := implementerLogin
				if name == "approver-push" {
					sender = reviewAppLogin
				}
				f.git.Run(f.root, "git", "--git-dir", f.origin, "update-ref", "refs/heads/"+claim.IssueBranch(r.key), current)
				r.github.head(current)
				approvalCommitPublish(t, r, "push", map[string]string{"kind": "push", "repo": liveRepo,
					"ref": "refs/heads/" + claim.IssueBranch(r.key), "before": f.head, "after": current, "pusher": sender, "sender": sender,
					"forced": strconv.FormatBool(name == "same-tree-force-push"), "changed_paths": "a.go", "changed_paths_truncated": "false", "commit_count": "1"})
				r.publishSynchronize(f.head, current, sender)
			case "base-change":
				r.github.mu.Lock()
				r.github.base = "release"
				r.github.mu.Unlock()
				approvalCommitPublish(t, r, "retarget", map[string]string{"kind": "pr", "action": "edited", "repo": liveRepo,
					"number": strconv.Itoa(r.number), "head_ref": claim.IssueBranch(r.key), "head_repo": liveRepo,
					"head_sha": current, "base_ref": "release", "updated_at": time.Now().UTC().Format(time.RFC3339)})
			case "dismissal", "another-reviewer-requests-changes":
				action, state, author, id := "dismissed", "DISMISSED", reviewAppLogin, "1001"
				if name != "dismissal" {
					action, state, author, id = "submitted", "CHANGES_REQUESTED", "another-reviewer", "1002"
				}
				approvalCommitPublish(t, r, "review", map[string]string{"kind": "review", "action": action, "repo": liveRepo,
					"number": strconv.Itoa(r.number), "state": state, "commit_id": current, "head_sha": current, "author": author,
					"review_id": id, "submitted_at": time.Now().UTC().Format(time.RFC3339), "body": "review no longer approves"})
			}
			if current != f.head {
				testwait.Eventually(t, "the store's forward-merge read", func() bool {
					read := r.pullRequestOf(r.key).ForwardRead
					return read != nil && read.Head == current && (name == "conflicting-forward-merge" || read.Answer != nil)
				})
			}
			base := conflictBase
			if name == "base-change" {
				base = "release"
			}
			gate.settle(current)
			pr := r.pullRequestOf(r.key)
			if pr.State != record.PullRequestOpen {
				t.Fatalf("merger merged %s before its approval stood: %+v", current, pr)
			}
			if name == "conflicting-forward-merge" {
				if read, decision := pr.ForwardRead, approvalOf(r); read == nil || read.Answer != nil || decision == nil || decision.Head != f.head || decision.EndedReason != "" {
					t.Fatalf("approval during comparison = %+v, decision %+v, want pending, neither approved nor ended", read, decision)
				}
				conflictFilesApprovalMessage(r, heard, current, "Do not merge")
				unhold()
				testwait.Eventually(t, "approval carried after the real comparison", func() bool {
					pr = r.pullRequestOf(r.key)
					return pr.ForwardRead != nil && pr.ForwardRead.Answer != nil
				})
				conflictFilesApprovalMessage(r, heard, current, "stands at head "+current+" after the forward-merge comparison passed")
				if !pr.ForwardRead.Answer.Carries() || len(pr.ForwardRead.Answer.ConflictMerges) != 1 {
					t.Fatalf("conflict comparison = %+v, want only the conflict resolution carried to %s", pr.ForwardRead.Answer, current)
				}
				if decision := approvalOf(r); decision == nil || decision.Head != f.head || decision.State != "approved" || decision.EndedReason != "" || decision.MergeHold != "" {
					t.Fatalf("carried approval = %+v, want original head %s approved with no merge hold", decision, f.head)
				}
				for role, run := range before {
					if after := conflictFilesRuns(r)[role]; after.Ref != run.Ref {
						t.Fatalf("%s ran again for a pure forward merge: before %+v, after %+v", role, run, after)
					}
				}
			} else {
				wantReason := map[string]string{
					"implementer-push":                  "the commits since it do more than merge " + conflictBase,
					"same-tree-force-push":              "the commits since it do more than merge " + conflictBase,
					"rebase-on-main":                    "the commits since it do more than merge " + conflictBase,
					"approver-push":                     "the approver pushed a commit since its approval",
					"base-change":                       "the pull request's base changed",
					"dismissal":                         "the approving review was dismissed",
					"another-reviewer-requests-changes": "a reviewer requested changes",
				}[name]
				conflictFilesApprovalMessage(r, heard, current, "ended: "+wantReason+". No approval stands")
				if decision := approvalOf(r); decision == nil || decision.Head != f.head || decision.EndedReason != wantReason {
					t.Fatalf("approval ended after %s = %+v, want head %s, reason %q", name, decision, f.head, wantReason)
				}
				// The repository's rule carries an approval across a merge of the base whoever pushed
				// it, so it would merge the approving App's own merge of main: there the merger's
				// message alone holds the merge. Every other ended approval the rule refuses too.
				if name == "approver-push" {
					gate.attempt(current, http.StatusOK)
					gate.approve("")
				} else {
					gate.attempt(current, http.StatusMethodNotAllowed)
				}
				if name == "base-change" || name == "dismissal" {
					// The work did not change, so nothing moves back: the ended approval holds the
					// merge, and the owner is told the round is stuck, once. A review at the merge
					// outside a review run revives nothing.
					testwait.Eventually(t, "the owner told the round is stuck, or the task moved", func() bool {
						ended, _ := endedAtMergeNotices(r)
						return len(ended) > 0 || r.issue(r.key).Phase != phase.Merging
					})
					if got := r.issue(r.key).Phase; got != phase.Merging {
						t.Fatalf("after %s the task stands in %s, want merging: the work did not change", name, got)
					}
					// A second notice the outbox still holds would be on its way: count once it is out.
					r.published(r.key)
					ended, other := endedAtMergeNotices(r)
					if len(ended) != 1 || !strings.Contains(ended[0], wantReason) {
						t.Fatalf("the owner was told the approval ended %q, want once, naming %q", ended, wantReason)
					}
					t.Logf("the approval's end told the owner once; other review-stuck notices: %q", other)
					if pr := r.pullRequestOf(r.key); pr.State != record.PullRequestOpen {
						t.Fatalf("the pull request is %s after its approval ended, want it open: the merge is held", pr.State)
					}
					return
				}
				// The work changed: the tester's and the reviewer's passes are stale, so the task
				// returns to the step of the type that judges it, both run again at the new head, and
				// the merge waits for the reviewer's approval there.
				want := phase.Testing
				if name == "another-reviewer-requests-changes" {
					want = phase.Implementing
				}
				r.waitFor("the ended approval returning its task", func(got api.Issue) bool { return got.Phase == want })
				if want == phase.Implementing {
					implementerAgent.takeTask("Phase: implementing")
					conflictFilesComplete(t, r.imp, current, "", "implement")
					r.waitFor("testing again", func(got api.Issue) bool { return got.Phase == phase.Testing })
				}
				testerAgent.takeTask("Phase: testing")
				conflictFilesComplete(t, tester, current, "pass", "test")
				r.waitFor("reviewing the unapproved head", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
				if current != f.head {
					generation := r.reviewer.generation
					testwait.Eventually(t, "the reviewer relaunched at its new head", func() bool {
						return lastLaunch(t, r.rt, r.token(claim.RoleReviewer)).Generation > generation
					})
					_ = r.reviewer.sh.conn.Close()
					testwait.Eventually(t, "the reviewer's old shim to disconnect", func() bool { return !r.built.connected(r.reviewer.token) })
					r.reviewer = r.claimant(claim.RoleReviewer, "ses_reviewer")
					reviewerAgent = conflictFilesServe(r.reviewer)
				}
				reviewerAgent.takeTask("Phase: reviewing")
				conflictFilesComplete(t, r.reviewer, current, "", "review")
				conflictFilesApprovalMessage(r, heard, current, "No approval stands")
				r.publishReviewAs(r.number, "approved", current, legionFooter(r.reviewer.session, current), 3, 3)
				gate.approve(current)
				approvalCommitFinishRetro(t, r, implementerAgent, current)
				if decision := approvalOf(r); decision == nil || decision.Head != current || decision.State != "approved" || decision.EndedReason != "" {
					t.Fatalf("fresh approval = %+v, want current head %s approved", decision, current)
				}
				task := mergerAgent.takeTask("Phase: merging")
				if want := fmt.Sprintf("Approval of %s stands at head %s.", current, current); !strings.Contains(task.Message, want) {
					t.Fatalf("merger's new task = %q, want %q", task.Message, want)
				}
				r.merger.endTurn()
			}
			if got := r.issue(r.key).Phase; got != phase.Merging {
				t.Fatalf("approved task stands in %s, want merging", got)
			}
			gate.attempt(current, http.StatusOK)
			approvalCommitMerge(t, r, f, current, base)
			// The carried approval of case 8 names the head it approved; every other merge needs an
			// approval of the merged head itself.
			wantApproved := current
			if name == "conflicting-forward-merge" {
				wantApproved = f.head
			}
			pr = r.pullRequestOf(r.key)
			if decision := approvalOf(r); pr.State != record.PullRequestMerged || pr.HeadSHA != current || decision == nil || decision.Head != wantApproved {
				t.Fatalf("merged record = %+v, approval %+v, want head %s merged under the approval of %s", pr, decision, current, wantApproved)
			}
			t.Logf("merger merged %s; approval record names %s", current, wantApproved)
		})
	}
}

// endedAtMergeNotices is the reason of each review-stuck notice the daemon published to the issue's
// architect that says an approval ended at the merge (workflow's tellApprovalEnded), and the reason
// of each other review-stuck notice, which a round in reviewing may send and which is counted apart.
// The live daemon's outbox drops a row once it is published, so the published notices are read. The
// architect's topic also takes the plain sentence a CI settlement sends it (workflow's tellChecks),
// a payload that is a JSON string rather than a notice object; such a payload is passed over.
func endedAtMergeNotices(r *carryLive) (ended, other []string) {
	r.t.Helper()
	for _, published := range r.notices.acceptedOn(r.roleTopic(r.key, claim.RoleArchitect)) {
		if strings.HasPrefix(published.Payload, `"`) {
			continue
		}
		var notice record.Notice
		if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
			r.t.Fatalf("decode the architect's notice %q: %v", published.Payload, err)
		}
		switch {
		case notice.Kind != "review-stuck":
		case strings.Contains(notice.Reason, "the work did not change, so nothing moves back"):
			ended = append(ended, notice.Reason)
		default:
			other = append(other, notice.Reason)
		}
	}
	return ended, other
}

// approvalOf is the one live record of the approval of the task's own pull request: the reviewer
// row's decision (workflow's liveApproval), which an entry into reviewing clears.
func approvalOf(r *carryLive) *record.ReviewDecision {
	r.t.Helper()
	return rolePhaseRow(r.t, r.st.Pool(), r.key, claim.RoleReviewer).Decision
}

func approvalCommitFinishRetro(t *testing.T, r *carryLive, implementer *conflictFilesAgent, head string) {
	t.Helper()
	r.waitFor("retro after approval", func(got api.Issue) bool { return got.Phase == phase.Retro })
	implementer.takeTask("Phase: retro")
	rating, reason := 4, "The plan fit the work."
	if status, failure := r.imp.completeWith(api.HandoffCompleteRequest{Summary: "retro complete", Commit: head, PlanRating: &rating, PlanReason: &reason}); status != http.StatusOK {
		t.Fatalf("retro completion = %d %+v", status, failure)
	}
	r.imp.endTurn()
	r.waitFor("merging after approval", func(got api.Issue) bool { return got.Phase == phase.Merging })
}

func approvalCommitPublish(t *testing.T, r *carryLive, event string, fields map[string]string) {
	t.Helper()
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), r.number)
	if fields["kind"] == "push" {
		subject = r.githubSubjectPrefix() + ".push.branch." + claim.IssueBranch(r.key)
	} else if fields["kind"] == "review" {
		subject += ".review"
	}
	r.waitProcessed(r.publish(subject, "github", "approval-"+event+"-"+randomSuffix(t), string(payload)))
}

func approvalCommitMerge(t *testing.T, r *carryLive, f approvalCommitGit, head, base string) {
	t.Helper()
	land := filepath.Join(f.root, "land")
	f.git.Run(f.root, "git", "clone", "--quiet", "--branch", base, f.origin, land)
	f.git.Run(land, "git", "merge", "--quiet", "--no-ff", "-m", "Merge the requested head", "origin/"+claim.IssueBranch(r.key))
	f.git.Run(land, "git", "push", "--quiet", "origin", base)
	landed := strings.TrimSpace(f.git.Out(land, "git", "rev-parse", "HEAD"))
	if _, err := f.git.Try(f.root, "git", "--git-dir", f.origin, "merge-base", "--is-ancestor", head, base); err != nil {
		t.Fatalf("merger did not merge requested commit %s: %v", head, err)
	}
	approvalCommitPublish(t, r, "merged", map[string]string{"kind": "pr", "action": "closed", "repo": liveRepo,
		"number": strconv.Itoa(r.number), "head_ref": claim.IssueBranch(r.key), "head_repo": liveRepo, "head_sha": head,
		"base_ref": base, "merged": "true", "merge_commit_sha": landed})
}

type approvalCommitGit struct {
	git                      fixturegit.Runner
	root, origin, head, main string
	heads                    map[string]string
}

func newApprovalCommitGit(t *testing.T, branch string) approvalCommitGit {
	t.Helper()
	root := t.TempDir()
	git := fixturegit.Isolated(t, root).With("GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion@example.invalid", "GIT_ALLOW_PROTOCOL=file")
	work, origin := filepath.Join(root, "work"), filepath.Join(root, "acme", "widgets.git")
	git.Run(root, fixturegit.InitWorkTree(work, conflictBase)...)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		t.Helper()
		git.Run(work, "git", "add", ".")
		git.Run(work, "git", "commit", "--quiet", "-m", message)
		return strings.TrimSpace(git.Out(work, "git", "rev-parse", "HEAD"))
	}
	write("a.go", "base\n")
	start := commit("base")
	git.Run(work, "git", "switch", "--quiet", "-c", branch)
	write("a.go", "task\n")
	head := commit("reviewed task")
	tree := strings.TrimSpace(git.Out(work, "git", "rev-parse", "HEAD^{tree}"))
	same := strings.TrimSpace(git.Out(work, "git", "commit-tree", tree, "-p", start, "-m", "same tree, different commit"))
	write("a.go", "changed again\n")
	pushed := commit("new task work")
	git.Run(work, "git", "switch", "--quiet", conflictBase)
	write("b.go", "main's independent change\n")
	main := commit("main moves")
	rebasedTree := strings.TrimSpace(git.Out(work, "git", "merge-tree", "--write-tree", main, head))
	rebased := strings.TrimSpace(git.Out(work, "git", "commit-tree", rebasedTree, "-p", main, "-m", "rebased task"))
	// The approving review App's merge of main: a clean merge of the base, which would carry any
	// other pusher's approval, so only who pushed it ends the approval.
	approverMerge := strings.TrimSpace(git.Out(work, "git", "commit-tree", rebasedTree, "-p", head, "-p", main, "-m", "Merge main"))
	write("a.go", "main\n")
	conflicting := commit("main changes the same line")
	git.Run(work, "git", "switch", "--quiet", "--detach", head)
	if out, err := git.Try(work, "git", "merge", "--no-ff", "--no-commit", conflicting); err == nil || !strings.Contains(out, "CONFLICT") {
		t.Fatalf("forward merge did not conflict: %v\n%s", err, out)
	}
	write("a.go", "resolved\n")
	merged := commit("Merge main and resolve the conflict")
	if err := os.MkdirAll(filepath.Dir(origin), 0o700); err != nil {
		t.Fatal(err)
	}
	git.Run(root, "git", "clone", "--quiet", "--bare", work, origin)
	git.Run(root, "git", "--git-dir", origin, "update-ref", "refs/heads/"+conflictBase, conflicting)
	git.Run(root, "git", "--git-dir", origin, "update-ref", "refs/heads/release", start)
	for name, sha := range map[string]string{"pushed": pushed, "same": same, "rebased": rebased, "merged": merged, "approver-merge": approverMerge, "reviewed": head} {
		git.Run(root, "git", "--git-dir", origin, "update-ref", "refs/heads/fixture-"+name, sha)
	}
	if got := strings.TrimSpace(git.Out(work, "git", "rev-parse", same+"^{tree}")); got != tree || same == head {
		t.Fatalf("force push fixture is not a different commit with the same tree: H %s, H2 %s, trees %s / %s", head, same, tree, got)
	}
	return approvalCommitGit{git: git, root: root, origin: origin, head: head, main: main, heads: map[string]string{
		"implementer-push": pushed, "same-tree-force-push": same, "rebase-on-main": rebased, "approver-push": approverMerge, "conflicting-forward-merge": merged,
		"main-with-conflict": conflicting,
	}}
}
