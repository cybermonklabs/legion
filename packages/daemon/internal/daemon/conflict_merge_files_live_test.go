//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

func TestConflictMergesCarryOnlyTheirConflictResolutionLive(t *testing.T) {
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
	git.Run(seed, "git", "switch", "--quiet", "-c", "task")
	write(seed, "a.go", "task\n")
	head := commit(seed, "task changes a")
	git.Run(seed, "git", "switch", "--quiet", conflictBase)
	write(seed, "a.go", "main\n")
	write(seed, "c.go", "new main\n")
	base := commit(seed, "main changes a and c")
	for _, tc := range []struct {
		name, changedFile, content string
		carries                    bool
	}{
		{name: "only-a.go", carries: true},
		{name: "extra-b.go", changedFile: "b.go", content: "extra edit\n"},
		{name: "dropped-c.go", changedFile: "c.go", content: "old main\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not parallel: each daemon consumes this test's shared broker stream.
			proof := newLiveProofWith(t, natsURL, false, true)
			number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
			if err != nil {
				t.Fatal(err)
			}
			issue := liveIssueProof{liveProof: proof, rt: fake.NewRuntime(), built: &built{}, key: proof.cfg.Project + "-1",
				number: int(number) + 1, base: conflictBase, title: "conflict resolution carries no unrelated edits"}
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
			worker := conflictFilesWorker(t, "file://"+root)
			bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if repo, ok := forwardMergeRepo(req); ok {
					conflictFilesForward(t, worker, repo, base, w, req)
					return
				}
				r.board.ServeHTTP(w, req)
			}))
			t.Cleanup(bridge.Close)
			r.cfg.DispatchURL = bridge.URL
			rules := conflictRulesFor(conflictBase, false)
			rules["/rules/branches/"+conflictBase].([]map[string]any)[0]["parameters"] = map[string]any{"required_approving_review_count": 1}
			rules["/pulls"] = []any{map[string]any{
				"number": r.number, "state": "open",
				"base": map[string]any{"ref": conflictBase, "repo": map[string]string{"full_name": liveRepo}},
				"head": map[string]any{"ref": branch, "sha": head, "repo": map[string]string{"full_name": liveRepo}},
			}}
			r.serveGitHub(&liveGitHub{sha: head, also: rules, origin: origin, git: git})
			gate := &conflictFilesMergeGate{t: t, github: r.github, worker: worker, base: base}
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
			conflictFilesServe(r.merger).takeTask("Phase: merging")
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
			if out, err := git.Try(merger, "git", "merge", "--no-ff", "--no-commit", "origin/"+conflictBase); err == nil || !strings.Contains(out, "CONFLICT") {
				t.Fatalf("main into H did not conflict: %v\n%s", err, out)
			}
			if unmerged := strings.TrimSpace(git.Out(merger, "git", "diff", "--name-only", "--diff-filter=U")); unmerged != "a.go" {
				t.Fatalf("conflicted files = %q, want a.go", unmerged)
			}
			write(merger, "a.go", "resolved\n")
			if tc.changedFile != "" {
				write(merger, tc.changedFile, tc.content)
			}
			merged := commit(merger, "Merge main and resolve a")
			git.Run(merger, "git", "push", "--quiet", "origin", branch)
			r.github.answers("blocked", true)
			r.github.mu.Lock()
			r.github.also["/pulls"].([]any)[0].(map[string]any)["head"].(map[string]any)["sha"] = merged
			r.github.mu.Unlock()
			r.pushAs(head, merged, "Merge main and resolve a", implementerLogin)
			gate.attempt(merged, http.StatusMethodNotAllowed)
			r.holds("real-worker-answer", "the worker's answer for H..M", func() bool {
				read := classify.ForwardReadOf(r.pullRequestOf(r.key), head)
				return read != nil && read.Answer != nil
			})
			pr := r.pullRequestOf(r.key)
			read := classify.ForwardReadOf(pr, head)
			if read.Answer.Carries() != tc.carries {
				t.Fatalf("real worker carry = %+v, want %t", read.Answer, tc.carries)
			}
			if classify.ApprovalStands(pr, head) != tc.carries {
				t.Fatalf("approval of H stands at M = %t, want %t", classify.ApprovalStands(pr, head), tc.carries)
			}
			if decision := approvalOf(r); tc.carries && (decision == nil || decision.State != "approved" || decision.Head != head) {
				t.Fatalf("the carried approval no longer names H: %+v", decision)
			}
			if !tc.carries {
				// The merge that changed another file is changed work: the merger is told no approval
				// stands and the gate refuses the head, the tester's and the reviewer's passes are
				// stale, so both run again at M, and the merge waits for the reviewer's approval of M.
				gate.settle(merged)
				gate.attempt(merged, http.StatusMethodNotAllowed)
				conflictFilesApprovalMessage(r, 0, merged, "ended: the commits since it do more than merge "+conflictBase+". No approval stands")
				r.waitFor("stale passes restart testing at M", func(got api.Issue) bool { return got.Phase == phase.Testing })
				tester.takeTask("Phase: testing")
				if run := conflictFilesRuns(r)[claim.RoleTester]; run.Ref.Starts() <= before[claim.RoleTester].Ref.Starts() || run.StartCommit != merged {
					t.Fatalf("tester's stale pass did not restart at M: %+v", run)
				}
				conflictFilesComplete(t, tester.liveClaimant, merged, "pass", "test")
				r.waitFor("stale review restarts at M", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
				previous := r.reviewer
				r.holds("reviewer-relaunched", "the reviewer launched at M", func() bool {
					return lastLaunch(t, r.rt, previous.token).Generation > previous.generation
				})
				_ = previous.sh.conn.Close()
				r.holds("old-reviewer-disconnected", "the old reviewer's shim disconnected", func() bool {
					return !r.built.connected(previous.token)
				})
				r.reviewer = r.claimant(claim.RoleReviewer, previous.session)
				reviewer = conflictFilesServe(r.reviewer)
				reviewer.takeTask("Phase: reviewing")
				if run := conflictFilesRuns(r)[claim.RoleReviewer]; run.Ref.Starts() <= before[claim.RoleReviewer].Ref.Starts() || run.StartCommit != merged {
					t.Fatalf("reviewer's stale pass did not restart at M: %+v", run)
				}
				conflictFilesComplete(t, r.reviewer, merged, "", "review")
				r.publishReviewAs(r.number, "approved", merged, legionFooter(r.reviewer.session, merged), 2, 2)
				gate.approve(merged)
			} else {
				conflictFilesApprovalMessage(r, 0, merged, "stands at head "+merged+" after the forward-merge comparison passed")
				for role, previous := range before {
					if now := conflictFilesRuns(r)[role]; now.Ref != previous.Ref {
						t.Fatalf("%s ran again after a conflict-only resolution: before %+v, after %+v", role, previous, now)
					}
				}
				if got := r.issue(r.key).Phase; got != phase.Merging {
					t.Fatalf("pure resolution moved task to %s, want merging", got)
				}
			}
			r.github.answers("clean", false)
			r.publishSettlementOf(r.number, merged, 2, []string{conflictRequiredCheck}, nil)
			gate.settle(merged)
			if !tc.carries {
				r.waitFor("retro after approval of M", func(got api.Issue) bool { return got.Phase == phase.Retro })
				for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
					if run := conflictFilesRuns(r)[role]; run.EndCommit != merged || run.Mark != record.RunEnded {
						t.Fatalf("%s's new pass = %+v, want ended at M %s", role, run, merged)
					}
				}
				implementer.takeTask("Phase: retro")
				if status, failure := r.imp.completeWith(api.HandoffCompleteRequest{Summary: "retro complete", Commit: merged,
					PlanRating: &rating, PlanReason: &reason}); status != http.StatusOK {
					t.Fatalf("retro after rereview = %d %+v", status, failure)
				}
				r.imp.endTurn()
				r.waitFor("merging after the new passes", func(got api.Issue) bool { return got.Phase == phase.Merging })
			}
			pr = r.pullRequestOf(r.key)
			approved := head
			if !tc.carries {
				approved = merged
			}
			decision := approvalOf(r)
			judged := pr
			judged.ReviewDecision = decision
			if decision == nil || decision.State != "approved" || decision.Head != approved || !classify.ApprovalStands(judged, approved) {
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

func conflictFilesWorker(t *testing.T, origin string) string {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/merge-window")
	command := exec.Command(binary)
	command.Dir = t.TempDir()
	command.Env = fixturegit.Isolated(t, command.Dir).With("MERGE_WINDOW_LISTEN=127.0.0.1:0", "MERGE_WINDOW_ORIGIN="+origin,
		"MERGE_WINDOW_GIT_DIR="+filepath.Join(command.Dir, "clones"), "MERGE_WINDOW_PARALLEL=2").Env
	logs := &syncBuffer{}
	command.Stdout, command.Stderr = logs, logs
	startSessionsProcess(t, "the real conflict worker", command)
	address := regexp.MustCompile(`"address":"(127\.0\.0\.1:[0-9]+)"`)
	var url string
	sessionsAwait(t, "the real worker's address", time.Minute, func() bool {
		found := address.FindStringSubmatch(logs.String())
		if len(found) != 2 {
			return false
		}
		url = "http://" + found[1]
		return true
	})
	return url
}

func conflictFilesForward(t *testing.T, worker, repo, base string, w http.ResponseWriter, req *http.Request) {
	t.Helper()
	query := req.URL.Query()
	from, to := query.Get("from"), query.Get("to")
	body, err := json.Marshal(map[string]any{"repo": repo, "base": base, "pairs": []map[string]string{{"from": from, "to": to}}})
	if err != nil {
		t.Error(err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	request, err := http.NewRequestWithContext(req.Context(), http.MethodPost, worker+"/v1/forward-merges", bytes.NewReader(body))
	if err != nil {
		t.Error(err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Error(err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	var got struct {
		Answers []struct {
			dispatch.ForwardMergeAnswer
			Pair  struct{ From, To string } `json:"pair"`
			Error string                    `json:"error"`
		} `json:"answers"`
	}
	if err := json.NewDecoder(response.Body).Decode(&got); err != nil || response.StatusCode != http.StatusOK || len(got.Answers) != 1 {
		t.Errorf("real worker failed: HTTP %d, decode %v, answers %+v", response.StatusCode, err, got)
		http.Error(w, "real worker did not answer", http.StatusBadGateway)
		return
	}
	answer := got.Answers[0]
	if answer.Error != "" || answer.Pair.From != from || answer.Pair.To != to || answer.ConflictMerges == nil || query.Get("base") != conflictBase {
		t.Errorf("real worker returned an invalid answer: %+v for %s", answer, req.URL)
		http.Error(w, "real worker answer invalid", http.StatusBadGateway)
		return
	}
	answer.Read, answer.Base, answer.From, answer.To = true, base, from, to
	if err := json.NewEncoder(w).Encode(answer.ForwardMergeAnswer); err != nil {
		t.Errorf("write real worker answer: %v", err)
	}
}
