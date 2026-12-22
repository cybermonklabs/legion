package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestApprovalCommitGraphLive(t *testing.T) {
	const (
		implementer = "legion-implement[bot]"
		reviewApp   = reviewAppLogin
	)
	for _, tc := range []struct {
		name, actor string
		stale       bool
	}{
		{name: "implementer-push-with-github-approvals", actor: implementer, stale: true},
		{name: "force-push-same-tree", actor: implementer, stale: true},
		{name: "rebase-on-main", actor: implementer, stale: true},
		{name: "base-change"},
		{name: "review-dismissal"},
		{name: "another-reviewer-requests-changes"},
		{name: "reviewer-push", actor: reviewApp, stale: true},
		{name: "main-merge-resolves-conflict", actor: implementer},
		{name: "main-merge-edits-non-conflicting-file", actor: implementer},
		{name: "person-push", actor: stepRecordsPerson, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newConflictCarryGraph(t)
			r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer tester reviewer acceptance:owner"}})
			r.openGate(phase.Implementing)
			worker, a := r.takeStep("a", phase.Implementing)
			r.writeFile(r.local(r.key, a.dir), "a.go", "task A\n")
			r.implement(worker, a)
			accepted := r.lasts["a"]
			number, merger, before := r.acceptA(a.branch, accepted)
			r.requireTaskAtMerge()

			head, base := accepted, "main"
			switch tc.name {
			case "implementer-push-with-github-approvals", "reviewer-push", "person-push":
				head = r.repo.Commit(t, a.branch, map[string]string{"work.txt": tc.actor + " changed the work\n"}, "New work after acceptance")
				if parents := r.git.Run(r.repo.Dir(), "git", "show", "-s", "--format=%P", head); parents != accepted {
					t.Fatalf("ordinary head %s has parents %s, want just %s", head, parents, accepted)
				}
			case "force-push-same-tree":
				tree := r.git.Run(r.repo.Dir(), "git", "rev-parse", accepted+"^{tree}")
				parent := r.git.Run(r.repo.Dir(), "git", "rev-parse", accepted+"^")
				head = r.git.Run(r.repo.Dir(), "git", "commit-tree", tree, "-p", parent, "-m", "Replace the accepted commit without changing its tree")
				r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+a.branch, head, accepted)
				if treeAfter := r.git.Run(r.repo.Dir(), "git", "rev-parse", head+"^{tree}"); treeAfter != tree || head == accepted || r.ancestor(accepted, head) {
					t.Fatalf("force-push did not replace %s with a different commit with the same tree: %s (%s)", accepted, head, treeAfter)
				}
			case "rebase-on-main":
				main := r.repo.Commit(t, base, map[string]string{"base.txt": "new main\n"}, "Advance main before rebasing")
				root := t.TempDir()
				work := filepath.Join(root, "rebase")
				r.git.Run(root, "git", "clone", "--quiet", "--branch", a.branch, r.repo.Dir(), work)
				r.git.Run(work, "git", "rebase", "origin/main")
				r.git.Run(work, "git", "push", "--quiet", "--force-with-lease", "origin", "HEAD:refs/heads/"+a.branch)
				head = r.repo.Head(t, a.branch)
				if r.ancestor(accepted, head) || !r.ancestor(main, head) {
					t.Fatalf("rebased head %s must contain main %s, not the previously accepted commit %s", head, main, accepted)
				}
			case "base-change":
				base = "release"
				r.repo.Commit(t, base, map[string]string{"release.txt": "release branch\n"}, "Open a release branch")
				r.bases.Store(number, base)
				r.pullEvent(number, "edited", a.branch, "", head, "", stepRecordsPerson)
			case "review-dismissal":
				r.approvalCommitReview(number, accepted, reviewApp, "approved", "submitted", 1, false)
				r.approvalCommitReview(number, accepted, reviewApp, "dismissed", "dismissed", 1, true)
			case "another-reviewer-requests-changes":
				r.approvalCommitReview(number, accepted, stepRecordsPerson, "changes_requested", "submitted", 1, true)
			case "main-merge-resolves-conflict", "main-merge-edits-non-conflicting-file":
				main := r.repo.Commit(t, base, map[string]string{"a.go": "main\n", "c.go": "new main\n"}, "Main changes a.go and c.go")
				file, content := "", ""
				if tc.name == "main-merge-edits-non-conflicting-file" {
					file, content = "b.go", "extra edit in a merge of main\n"
				}
				head = r.mergeIntoA(a.branch, accepted, main, file, content)
			default:
				t.Fatalf("unhandled event %q", tc.name)
			}
			if head != accepted {
				r.approvalCommitPush(number, a.branch, accepted, head, tc.actor, tc.name == "force-push-same-tree" || tc.name == "rebase-on-main")
			}
			if tc.name == "implementer-push-with-github-approvals" {
				r.approvalCommitReview(number, head, reviewApp, "approved", "submitted", 1, true)
				r.approvalCommitReview(number, head, stepRecordsPerson, "approved", "submitted", 2, true)
				var reviews []approvalCommitReviewFact
				r.hub("merger", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/reviews", liveRepo, number), nil, http.StatusOK, &reviews)
				if len(reviews) != 2 || reviews[0].User.Login != reviewApp || reviews[1].User.Login != stepRecordsPerson ||
					reviews[0].Commit != head || reviews[1].Commit != head || reviews[0].State != "APPROVED" || reviews[1].State != "APPROVED" {
					t.Fatalf("GitHub review control did not supply two approvals of %s: %+v", head, reviews)
				}
			}

			pastEvent := r.approvalCommitPull(number)
			if pastEvent.HeadSHA != head || pastEvent.Base != base {
				t.Fatalf("daemon recorded pull request %d at %s on %s, want %s on %s", number, pastEvent.HeadSHA, pastEvent.Base, head, base)
			}
			if head != accepted {
				r.attemptMerge(number, accepted, http.StatusConflict, nil)
				r.attemptMerge(number, head, http.StatusMethodNotAllowed, nil)
				r.passRequiredCheck(number, head, 2)
			}
			baseBeforeMerge := r.repo.Head(t, base)
			if tc.stale {
				if got := r.awaitMergeDecision(number, head); got != "hold@"+head {
					t.Fatalf("stale passes let the merger proceed at %s: %q", head, got)
				}
				if pull := r.approvalCommitPull(number); pull.Approval != nil && pull.Approval.Yes {
					t.Fatalf("a GitHub event passed the review step without its reviewer: %+v", pull.Approval)
				}
				for place, run := range r.runsOfA() {
					if place.Kind == record.PlaceStep && place.Place >= 2 && run.Mark == record.RunEnded && run.EndCommit == head {
						t.Fatalf("step %d passed the new head %s before its agent ran: %+v", place.Place, head, run)
					}
				}
				r.requireTaskAtMerge(2, 3, 4)
				if tip := r.repo.Head(t, base); tip != baseBeforeMerge {
					t.Fatalf("%s moved before the stale steps passed: %s -> %s", base, baseBeforeMerge, tip)
				}
				r.renewA(number, merger, head, before)
			} else if head != accepted {
				if got := r.awaitMergeDecision(number, head); got != "merge@"+head {
					t.Fatalf("forward merge reset passes that stood at %s: %q", accepted, got)
				}
			}
			if !tc.stale {
				r.requireTaskAtMerge()
				if pull := r.approvalCommitPull(number); pull.Approval == nil || !pull.Approval.Yes || pull.Approval.Head != accepted {
					t.Fatalf("a GitHub event ended approval of %s without new work: %+v", accepted, pull.Approval)
				}
				r.awaitPasses(r.runsOfA(), accepted, 1, 2, 3, 4)
			}
			if head != accepted {
				r.awaitMergerPermit(merger.token, head)
			}
			var merged struct{ SHA string }
			r.attemptMerge(number, head, http.StatusOK, &merged)
			r.publishPull(number, "closed", a.branch, "", head, merged.SHA)
			testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon to record the pull request's merge", func() bool {
				pr := r.approvalCommitPull(number)
				return pr.State == record.PullRequestMerged && pr.HeadSHA == head && pr.MergeSHA == merged.SHA
			})
			if tip := r.repo.Head(t, base); tip == baseBeforeMerge || tip != merged.SHA || !r.ancestor(head, tip) {
				t.Fatalf("the merger took %s to %s, want a merge of exactly %s after %s", base, tip, head, baseBeforeMerge)
			}
			after := r.runsOfA()
			if base == "main" {
				r.awaitPasses(after, head, 0)
			}
			for place, run := range before {
				if tc.stale && place.Kind == record.PlaceStep && place.Place >= 2 {
					continue // renewA verified these new passes at this head.
				}
				if after[place].Ref != run.Ref {
					t.Fatalf("event restarted a step that did not go stale: %+v", place)
				}
			}
		})
	}
}

func (r *conflictCarryGraph) approvalCommitPull(number int) record.PullRequest {
	r.t.Helper()
	pr, err := store.ReadOnly(r.t.Context(), r.st.Pool(), "read approval commit pull request", func(ctx context.Context, tx pgx.Tx) (*record.PullRequest, error) {
		return r.records.PullRequestRowByNumber(ctx, tx, liveRepo, number)
	})
	if err != nil || pr == nil {
		r.t.Fatalf("read pull request %d: %v (%v)", number, pr, err)
	}
	return *pr
}

func (r *conflictCarryGraph) approvalCommitPush(number int, branch, before, head, actor string, forced bool) {
	r.t.Helper()
	payload, err := json.Marshal(map[string]string{
		"kind": "push", "repo": liveRepo, "ref": "refs/heads/" + branch, "before": before, "after": head,
		"pusher": actor, "sender": actor, "forced": strconv.FormatBool(forced), "changed_paths": "work.txt",
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := r.githubSubjectPrefix() + ".push.branch." + strings.ReplaceAll(branch, ".", "_")
	r.waitProcessed(r.publish(subject, "github", "approval-commit-push-"+head, string(payload)))
	r.pullEvent(number, "synchronize", branch, before, head, "", actor)
}

type approvalCommitReviewFact struct {
	ID          int       `json:"id"`
	State       string    `json:"state"`
	Commit      string    `json:"commit_id"`
	Body        string    `json:"body"`
	SubmittedAt time.Time `json:"submitted_at"`
	User        struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (r *conflictCarryGraph) approvalCommitReview(number int, head, author, state, action string, slot int, publish bool) {
	r.t.Helper()
	id := 10_000*number + slot
	fact := approvalCommitReviewFact{ID: id, State: strings.ToUpper(state), Commit: head, Body: "GitHub review", SubmittedAt: time.Now().UTC()}
	fact.User.Login = author
	var next []approvalCommitReviewFact
	if old, ok := r.reviews.Load(number); ok {
		for _, review := range old.([]approvalCommitReviewFact) {
			if review.ID != id {
				next = append(next, review)
			} else if action == "dismissed" {
				fact.SubmittedAt = review.SubmittedAt
			}
		}
	}
	r.reviews.Store(number, append(next, fact))
	if !publish {
		return
	}
	payload, err := json.Marshal(map[string]string{
		"kind": "review", "repo": liveRepo, "number": strconv.Itoa(number), "action": action, "state": state,
		"head_sha": head, "commit_id": head, "author": author, "body": fact.Body,
		"review_id": strconv.Itoa(id), "submitted_at": fact.SubmittedAt.Format(time.RFC3339Nano),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d.review", r.githubSubjectPrefix(), number)
	r.waitProcessed(r.publish(subject, "github", fmt.Sprintf("approval-commit-%s-%d", action, id), string(payload)))
}

func (r *conflictCarryGraph) pullBase(number int, fallback string) string {
	if base, ok := r.bases.Load(number); ok {
		return base.(string)
	}
	return fallback
}

func (r *conflictCarryGraph) serveApprovalCommitPull(w http.ResponseWriter, req *http.Request, path string) bool {
	if raw, ok := strings.CutSuffix(path, "/reviews"); ok {
		if number, err := strconv.Atoi(raw); err == nil {
			if reviews, ok := r.reviews.Load(number); ok {
				_ = json.NewEncoder(w).Encode(reviews)
				return true
			}
		}
	}
	number, err := strconv.Atoi(path)
	if err != nil {
		return false
	}
	base := r.pullBase(number, "main")
	if base == "main" {
		return false
	}
	answer := httptest.NewRecorder()
	r.serveGitHub(answer, req)
	var body map[string]any
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &body) != nil {
		http.Error(w, "cannot read original pull request", http.StatusInternalServerError)
		return true
	}
	ref, ok := body["base"].(map[string]any)
	if !ok {
		http.Error(w, "original pull request has no base", http.StatusInternalServerError)
		return true
	}
	sha, err := r.repo.TryHead(base)
	if err != nil || sha == "" {
		http.Error(w, "cannot read retargeted base", http.StatusInternalServerError)
		return true
	}
	ref["ref"], ref["sha"] = base, sha
	_ = json.NewEncoder(w).Encode(body)
	return true
}
