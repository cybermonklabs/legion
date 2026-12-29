//go:build e2e

package daemon

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestNativeJoinedDeliveryUsesTheReportedHeadAfterBranchDeletion(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	for _, tc := range []struct {
		name                string
		merged, lacks, moved bool
	}{
		{name: "merged-exact-head", merged: true},
		{name: "merged-head-without-input", merged: true, lacks: true},
		{name: "open-exact-head"},
		{name: "merge-at-other-head", merged: true, moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) { nativeJoinedAfterRefDeletion(t, tc.name, tc.merged, tc.lacks, tc.moved) })
	}
}

func nativeJoinedAfterRefDeletion(t *testing.T, name string, merged, lacks, moved bool) {
	t.Helper()
	var deleted atomic.Bool
	var origin atomic.Pointer[githubtest.GitRepo]
	var lock sync.Mutex
	var reads []string
	const repoPath = "/repos/" + composedSourceRepo
	f := newComposedOutsideWithGitHub(t, name, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodGet {
			return false
		}
		if deleted.Load() && strings.HasPrefix(req.URL.Path, repoPath+"/") {
			lock.Lock()
			reads = append(reads, req.URL.Path)
			lock.Unlock()
		}
		if sha, ok := strings.CutPrefix(req.URL.Path, repoPath+"/git/commits/"); ok && len(sha) == 40 {
			if repo := origin.Load(); repo != nil {
				out, err := exec.CommandContext(req.Context(), "git", "-C", repo.Dir(), "rev-parse", "--verify", "--end-of-options", sha+"^{tree}").Output()
				if err != nil {
					http.Error(w, "missing Git commit", http.StatusNotFound)
					return true
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha, "tree": map[string]string{"sha": strings.TrimSpace(string(out))}})
				return true
			}
		}
		return false
	})
	origin.Store(f.gitHome)
	f.sourceApp(f.home)
	issue := f.issue(f.home, "Settle an exact joined report after its source branch disappears", "backlog", "")
	listener := f.deliveryListener()
	const branch = "joined-source"
	base := f.gitHome.Head(t, "main")
	input := f.openDeliveryPull(listener, issue.Key, "original-input", "main")
	repository := f.gitHome.Dir()
	git := fixturegit.Isolated(t, t.TempDir())
	parent := input.head
	if lacks {
		parent = base
	}
	git.Run(repository, "git", "branch", branch, parent)
	pull := f.openDeliveryPull(listener, issue.Key, branch, "main")
	if included := git.Run(repository, "git", "merge-base", pull.head, input.head) == input.head; included == lacks {
		t.Fatalf("fixture head %s contains %s = %t in %s", pull.head, input.head, included, name)
	}
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	team := f.planTeam(f.home, issue.Key)
	component := composedOutsideTask("input")
	component["repository"], component["pull_request"] = composedSourceRepo, input.number
	join := composedTaskAs("joined", "joiner", "input")
	join["repository"], join["pull_request"], join["merges"] = composedSourceRepo, pull.number, true
	plan := f.publishPlan("branch-deletion-plan", team, issue.Key, composedPlanMarkdown("input", "joined"))
	f.selectAs("choose-joined-plan", team, issue.Key, uuid.NewString(), composedPlanBody("owner", plan, 1, component, join), http.StatusOK)
	first := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(first, issue.Key, f.workflow("input-launch", issue.Key).slot(t, "input"))
	firstReport := f.report(first, report.Facts{Summary: "Record the joined input", Commit: input.head, Body: `{}`, PullRequest: input.result()})
	joined := f.worker(f.home, issue.Key, claim.RoleImplementer, first.start.Claim)
	f.assertStart(joined, issue.Key, f.workflow("joined-launch", issue.Key).slot(t, "joined"))
	receipt := f.report(joined, report.Facts{Summary: "Record the exact joined source head", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	f.completed("before-branch-deletion", issue.Key, joined, receipt)

	observed := pull
	object := maps.Clone(pull.object)
	if moved {
		observed.head = f.gitHome.Commit(t, "replacement-source", map[string]string{"other.txt": "different head\n"}, "Merge a different revision")
		head := maps.Clone(object["head"].(map[string]any))
		head["sha"] = observed.head
		object["head"] = head
	}
	var landed string
	if merged {
		tree := git.Run(repository, "git", "rev-parse", observed.head+"^{tree}")
		landed = git.Run(repository, "git", "commit-tree", tree, "-p", base, "-p", observed.head, "-m", "Publish the protected merge")
		git.Run(repository, "git", "update-ref", "refs/heads/main", landed, base)
		now := time.Now().UTC().Format(time.RFC3339Nano)
		object["state"], object["merged"], object["merge_commit_sha"] = "closed", true, landed
		object["merged_at"], object["closed_at"], object["updated_at"] = now, now, now
	} else {
		object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	}
	git.Run(repository, "git", "update-ref", "-d", "refs/heads/"+branch, pull.head)
	if head := f.gitHome.Head(t, branch); head != "" {
		t.Fatalf("the source branch is still present at %s", head)
	}
	deleted.Store(true)
	action, state := "synchronize", "open"
	if merged {
		action, state = "closed", "merged"
	}
	f.deliveryObservation(listener, action, observed, object)
	if merged {
		closed := maps.Clone(input.object)
		now := time.Now().UTC().Format(time.RFC3339Nano)
		closed["state"], closed["merged"], closed["closed_at"], closed["updated_at"] = "closed", false, now, now
		f.deliveryObservation(listener, "closed", input, closed)
	}

	readAttempt := func() dispatch.WorkflowAttempt {
		t.Helper()
		body := f.call("joined-after-deletion", http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, http.StatusOK)
		var view dispatch.WorkflowSnapshot
		if err := json.Unmarshal(body, &view); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Repository == composedSourceRepo && p.Number == pull.number && p.Head == observed.head &&
				p.State == state && p.Merge == landed && p.Protected == merged
		}) {
			return dispatch.WorkflowAttempt{}
		}
		for _, a := range view.Attempts {
			if a.ID == joined.start.Attempt {
				if a.Report == nil || a.Report.ID != receipt.ID || a.Report.Commit != pull.head {
					t.Fatalf("after the source branch disappeared, the current pull replaced the original report: %+v", a)
				}
				return a
			}
		}
		t.Fatalf("workflow did not preserve original joined attempt %s", joined.start.Attempt)
		return dispatch.WorkflowAttempt{}
	}
	compared := func() bool {
		lock.Lock()
		defer lock.Unlock()
		return slices.Contains(reads, repoPath+"/compare/"+landed+"..."+input.head)
	}
	wantDelivery := merged && !lacks && !moved
	testwait.Eventually(t, "observe the exact pull and settle its input by commit", func() bool {
		a := readAttempt()
		if a.ID != "" && a.Delivered && !wantDelivery {
			t.Fatalf("a pull that is open, at another head, or missing its input credited delivery: %+v", a)
		}
		if merged && !moved && !compared() {
			return false
		}
		return a.ID != "" && a.Delivered == wantDelivery
	})
	database, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close(t.Context())
	var carries int
	if err := database.QueryRow(t.Context(), `select count(*) from workflow_task_carried_heads
		where issue_key = $1 and receipt_id = $2::uuid and repository = lower($3) and pull_request = $4
		  and base_ref = 'main' and head_sha = $5 and base_sha = $6 and joined_scopes is null and not joined_withdrawn`,
		issue.Key, firstReport.ID, composedSourceRepo, pull.number, pull.head, landed).Scan(&carries); err != nil {
		t.Fatal(err)
	}
	if wantDelivery && carries != 1 || !wantDelivery && carries != 0 {
		t.Fatalf("current protected merge %s carried the exact input report %s %d times, want delivery=%t", landed, firstReport.ID, carries, wantDelivery)
	}
	if wantDelivery {
		testwait.Eventually(t, "verified close after the protected merge of the reported revision", func() bool {
			close := f.readClose("verified-delivery-after-deletion", issue.Key)
			return close.State == "closed" && close.Disposition != nil && *close.Disposition == "verified"
		})
		event := f.verifyClose(team)
		if event == "" {
			t.Fatal("verified close did not retain its original event across replay")
		}
	} else if f.readClose("delivery-still-required", issue.Key).State != "open" {
		t.Fatal("the issue closed without exact protected delivery of its joined result")
	}
	lock.Lock()
	snapshot := slices.Clone(reads)
	lock.Unlock()
	for _, path := range snapshot {
		if path == repoPath+"/branches/"+branch || path == repoPath+"/git/ref/heads/"+branch ||
			strings.Contains(path, "/compare/"+branch+"...") || strings.HasSuffix(path, "..."+branch) {
			t.Fatalf("joined settlement looked up the deleted source branch: %s", path)
		}
	}
	composedCapture(t, name+"-git-reads-after-deletion.json", snapshot)
	f.completed("old-receipt-after-branch-deletion", issue.Key, joined, receipt)
	f.finish([]composedWorkerStart{first.start, joined.start}, []report.Receipt{firstReport, receipt})
}
