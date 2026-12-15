package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// testOwnerPullMarker derives the expected public marker independently of the executor.
func testOwnerPullMarker(join record.OwnerJoin) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", join.OwnerRunID, join.Attempt)))
	return fmt.Sprintf("<!-- legion-owner-join:%x -->", sum)
}

type ownerPullTokens struct{ roleTokens }

func (ownerPullTokens) AppLogin(context.Context, appauth.AppRole) (string, error) {
	return "implementer[bot]", nil
}

// The shared GitHub fake stores each PR's body but does not emit an author; this wrapper supplies
// the author returned by the GitHub GET whose provenance the orphan cleanup checks.
func ownerPullGitHub(t *testing.T, rig *taskBranchRig, login, userType string, before func(*http.Request)) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if before != nil {
			before(req)
		}
		answer := httptest.NewRecorder()
		if !rig.github.Handler(answer, req) {
			githubtest.Unexpected(t, w, req)
			return
		}
		for name, values := range answer.Header() {
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		if req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/pulls/") && answer.Code == http.StatusOK {
			var body map[string]any
			if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
				t.Errorf("decode fake PR: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			body["user"] = map[string]string{"login": login, "type": userType}
			w.WriteHeader(answer.Code)
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}})
}

// preparedOwnerMerge records and binds a reported join as the workflow does before it queues
// preparation. Git itself supplies the branch and the repair's two parents.
func preparedOwnerMerge(t *testing.T, kind string) (*taskBranchRig, *outboxFactHandler, record.OwnerMergePrepare, record.OutboxRow) {
	t.Helper()
	rig, id, handler, f1, f2 := ownerJoinRig(t)
	rig.runner.tokens = ownerPullTokens{}
	head := rig.github.Head(t, "main")
	git := fixturegit.Isolated(t, t.TempDir())
	if kind != "no change" {
		head = git.Run(rig.github.Dir(), "git", "commit-tree", f1+"^{tree}", "-p", f1, "-p", f2, "-m", "repair parts")
		if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set part_of = 'f', state = 'done', passed_head = $3 where issue = $1 and generation = $2 and task = 'f3'`, taskBranchIssue.Key, taskBranchIssue.Generation, head); err != nil {
			t.Fatal(err)
		}
	} else if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set passed_head = $3 where issue = $1 and generation = $2 and task in ('f1','f2')`, taskBranchIssue.Key, taskBranchIssue.Generation, head); err != nil {
		t.Fatal(err)
	}
	if kind == "explicit needed" {
		if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set merges = true where issue = $1 and generation = $2 and task = 'f'`, taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
			t.Fatal(err)
		}
	} else if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set needs = '{}' where issue = $1 and generation = $2 and task = 'h'`, taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
		t.Fatal(err)
	}
	joinRow := ownerJoinRow(t, rig, id, 1)
	decoded, err := record.DecodeOutboxPayload(joinRow)
	if err != nil {
		t.Fatal(err)
	}
	join := decoded.(record.OwnerJoin)
	join.Head = head
	payload := record.OwnerMergePrepare{Join: join, Branch: join.Branch, Base: "main"}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		applied, err := rig.records.ApplyOwnerJoin(ctx, tx, join, rig.runner.engine.OwnerJoinConfig())
		if err != nil {
			return err
		}
		if !applied {
			return fmt.Errorf("could not store the verified join")
		}
		finished, err := rig.records.FinishOwnerRun(ctx, tx, id, claim.Token("owner-f"), record.OwnerReport{
			Head: head, JoinAttempt: join.Attempt, Verdict: "pass", Summary: "The parts passed.",
		}, rig.runner.engine.OwnerJoinConfig())
		if err != nil {
			return err
		}
		if finished != record.OwnerReportApplied {
			return fmt.Errorf("owner report = %v, want applied", finished)
		}
		payload.Join.Done = true
		return nil
	}); err != nil {
		t.Fatalf("report owner: %v", err)
	}
	git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+join.Branch, head)
	row, err := record.NewOutboxRow(taskBranchIssue.Key, payload, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	row.ID = 2
	return rig, handler, payload, row
}

func boundOwnerPull(t *testing.T, kind string) (*taskBranchRig, *outboxFactHandler, record.OwnerMergePrepare, record.OutboxRow) {
	t.Helper()
	rig, _, payload, prepare := preparedOwnerMerge(t, kind)
	if err := rig.runner.execute(context.Background(), prepare); err != nil {
		t.Fatalf("verify owner merge preparation: %v", err)
	}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		bound, err := rig.records.BindOwnerMergeBranch(ctx, tx, payload, payload.Join.Head, rig.runner.engine.OwnerJoinConfig())
		if err == nil && !bound {
			return fmt.Errorf("could not bind owner join branch")
		}
		return err
	}); err != nil {
		t.Fatalf("bind owner branch: %v", err)
	}
	handler := &outboxFactHandler{}
	rig.runner.handlers = []intake.Handler{handler}
	row, err := record.NewOutboxRow(taskBranchIssue.Key, record.OwnerPullRequestOpen{Prepare: payload, Head: payload.Join.Head}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	row.ID = 3
	return rig, handler, payload, row
}

func TestOwnerMergePreparationUsesAssignedBranch(t *testing.T) {
	for _, kind := range []string{"explicit needed", "top-level sink", "no change"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig, handler, payload, row := preparedOwnerMerge(t, kind)
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("prepare owner merge: %v", err)
			}
			facts := handler.facts()
			if len(facts) != 1 {
				t.Fatalf("preparation emitted %d facts, want 1", len(facts))
			}
			result, ok := facts[0].(intake.OwnerMergePrepared)
			if !ok || result.Conflict || result.NoChange != (kind == "no change") || result.Head != payload.Join.Head {
				t.Fatalf("preparation fact = %#v", facts[0])
			}
			if len(rig.github.PullRequests()) != 0 {
				t.Fatalf("preparation opened a PR before attribution was bound: %+v", rig.github.PullRequests())
			}
		})
	}
}

// A commit pushed after verification is neither overwritten nor accepted as the verified head.
func TestOwnerMergePreparationRefusesMovedBranch(t *testing.T) {
	t.Parallel()
	rig, handler, payload, row := preparedOwnerMerge(t, "explicit needed")
	moved := rig.github.Commit(t, payload.Branch, map[string]string{"other.txt": "concurrent work\n"}, "concurrent work")
	if err := rig.runner.execute(context.Background(), row); err == nil || rig.github.Head(t, payload.Branch) != moved || len(handler.facts()) != 0 || len(rig.github.PullRequests()) != 0 {
		t.Fatalf("moved branch preparation = %v, head %s, facts %v, PRs %+v", err, rig.github.Head(t, payload.Branch), handler.facts(), rig.github.PullRequests())
	}
}

// Losing the result transaction after the PR is created must reuse that PR on retry.
func TestOwnerMergePreparationRetriesAfterPRCreation(t *testing.T) {
	t.Parallel()
	rig, handler, _, row := boundOwnerPull(t, "explicit needed")
	handler.err = fmt.Errorf("fact unavailable")
	if err := rig.runner.execute(context.Background(), row); err == nil || len(rig.github.PullRequests()) != 1 {
		t.Fatalf("first delivery = %v, PRs %+v; want failure after opening one PR", err, rig.github.PullRequests())
	}
	handler.err = nil
	if err := rig.runner.execute(context.Background(), row); err != nil || len(rig.github.PullRequests()) != 1 || rig.github.PullRequests()[0].State != "open" {
		t.Fatalf("retry = %v, PRs %+v; want the same open PR", err, rig.github.PullRequests())
	}
}

// GitHub may deliver the PR webhook before its create call returns. The task must already be
// attributable to its branch at that instant, before the preparation fact is applied.
func TestOwnerMergeAttributionBeforePRResponse(t *testing.T) {
	t.Parallel()
	rig, _, payload, row := boundOwnerPull(t, "explicit needed")
	attribution := make(chan error, 1)
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if !rig.github.Handler(w, req) {
			githubtest.Unexpected(t, w, req)
			return
		}
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/pulls") {
			err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				plan, err := rig.records.Plan(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation)
				if err != nil {
					return err
				}
				task, ok := plan.TaskOfBranch(taskBranchIssue, taskBranchIssue.Repo, payload.Branch)
				if !ok || task != "f" {
					return fmt.Errorf("branch %s attributed to %v, %t, want f", payload.Branch, task, ok)
				}
				return nil
			})
			attribution <- err
		}
	}})
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("prepare owner merge: %v", err)
	}
	select {
	case err := <-attribution:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("fake GitHub did not receive a PR creation")
	}
}

// An unrelated H-only plan edit must not strand the already issued, still-valid F PR.
func TestOwnerMergeKeepsPRWhenOnlyHChanges(t *testing.T) {
	t.Parallel()
	rig, _, payload, row := boundOwnerPull(t, "explicit needed")
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("prepare owner PR: %v", err)
	}
	if len(rig.github.PullRequests()) != 1 {
		t.Fatalf("initial PRs = %+v, want one", rig.github.PullRequests())
	}
	number := rig.github.PullRequests()[0].Number
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			select issue, generation, version + 1, source, artifact_id, given_by, given_at from issue_plans where issue = $1 and generation = $2 and version = 1`,
			taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update plan_tasks set block_text = 'Changed H only' where issue = $1 and generation = $2 and task = 'h'`, taskBranchIssue.Key, taskBranchIssue.Generation)
		return err
	}); err != nil {
		t.Fatalf("select H-only edit: %v", err)
	}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		current, err := rig.records.OwnerPullRequestCurrent(ctx, tx, record.OwnerPullRequestOpen{Prepare: payload, Head: payload.Join.Head}, rig.runner.engine.OwnerJoinConfig())
		if err == nil && !current {
			return fmt.Errorf("H-only edit invalidated the F join")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("replay owner preparation after H edit: %v", err)
	}
	pulls := rig.github.PullRequests()
	if len(pulls) != 1 || pulls[0].Number != number || pulls[0].State != "open" || pulls[0].Head != payload.Branch || rig.branch(t, "f") != payload.Branch {
		t.Fatalf("H-only edit changed F's branch or PR: branch %s PRs %+v", rig.branch(t, "f"), pulls)
	}
}

// A PR creation already in flight belongs to its isolated attempt. Replacing the owner while
// GitHub holds that request cannot write or open a PR on the replacement's branch.
func TestOwnerMergeOldInFlightPRCannotTouchReplacement(t *testing.T) {
	t.Parallel()
	rig, handler, old, row := boundOwnerPull(t, "explicit needed")
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	rig.runner.githubAPI = ownerPullGitHub(t, rig, "implementer[bot]", "Bot", func(req *http.Request) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/pulls") {
			close(entered)
			<-release
		}
	})
	done := make(chan error, 1)
	go func() { done <- rig.runner.execute(context.Background(), row) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("old PR creation did not reach GitHub")
	}

	var replacement record.OwnerJoin
	err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		task := storedTaskID(t, tx, rig.records, taskBranchIssue.Key, taskBranchIssue.Generation, "f")
		run, err := rig.records.StartOwnerRun(ctx, tx, task, claim.Token("owner-f"), claim.RoleArchitect, time.Now())
		if err != nil {
			return err
		}
		var created bool
		replacement, created, err = rig.records.BeginOwnerJoin(ctx, tx, run.ID, claim.Token("owner-f"), "owner-join", rig.runner.engine.OwnerJoinConfig())
		if err != nil {
			return err
		}
		if !created {
			return fmt.Errorf("replacement created no join")
		}
		replacement.Head = old.Join.Head
		applied, err := rig.records.ApplyOwnerJoin(ctx, tx, replacement, rig.runner.engine.OwnerJoinConfig())
		if err != nil {
			return err
		}
		if !applied {
			return fmt.Errorf("replacement join was not applied")
		}
		report, err := rig.records.FinishOwnerRun(ctx, tx, run.ID, claim.Token("owner-f"), record.OwnerReport{
			Head: replacement.Head, JoinAttempt: replacement.Attempt, Verdict: "pass", Summary: "The parts passed.",
		}, rig.runner.engine.OwnerJoinConfig())
		if err != nil || report != record.OwnerReportApplied {
			return fmt.Errorf("replacement report = %v: %w", report, err)
		}
		replacement.Done = true
		bound, err := rig.records.BindOwnerMergeBranch(ctx, tx, record.OwnerMergePrepare{Join: replacement, Branch: replacement.Branch, Base: old.Base}, replacement.Head, rig.runner.engine.OwnerJoinConfig())
		if err == nil && !bound {
			return fmt.Errorf("replacement branch was not bound")
		}
		return err
	})
	if err != nil {
		t.Fatalf("replace owner: %v", err)
	}
	if replacement.Branch == old.Branch || rig.branch(t, "f") != replacement.Branch {
		t.Fatalf("replacement branch %q, old branch %q, assigned %q", replacement.Branch, old.Branch, rig.branch(t, "f"))
	}
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+replacement.Branch, replacement.Head)
	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("finish old PR creation: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("old PR creation did not finish")
	}
	if head := rig.github.Head(t, replacement.Branch); head != replacement.Head || rig.branch(t, "f") != replacement.Branch || len(handler.facts()) != 0 {
		t.Fatalf("old attempt changed replacement: head %s assigned %s facts %v", head, rig.branch(t, "f"), handler.facts())
	}
	for _, pull := range rig.github.PullRequests() {
		if pull.Head == replacement.Branch {
			t.Fatalf("old attempt opened the replacement's PR: %+v", pull)
		}
	}
	pulls := rig.github.PullRequests()
	if len(pulls) != 1 || pulls[0].Head != old.Branch || pulls[0].State != "closed" {
		t.Fatalf("stale daemon PRs = %+v, want its one marked orphan closed", pulls)
	}
}

func TestOwnerPullOpensTheBoundBranch(t *testing.T) {
	for _, kind := range []string{"explicit needed", "top-level sink"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig, handler, payload, row := boundOwnerPull(t, kind)
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("open owner PR: %v", err)
			}
			pulls := rig.github.PullRequests()
			if len(pulls) != 1 || pulls[0].Head != payload.Branch || pulls[0].Base != payload.Base || rig.branch(t, "f") != payload.Branch {
				t.Fatalf("owner branch %s, PRs %+v; want one PR for %s onto %s", rig.branch(t, "f"), pulls, payload.Branch, payload.Base)
			}
			facts := handler.facts()
			if len(facts) != 2 {
				t.Fatalf("open facts = %v, want PullRequestOpened and OwnerPullRequestReady", facts)
			}
			opened, ok := facts[0].(intake.PullRequestOpened)
			ready, readyOK := facts[1].(intake.OwnerPullRequestReady)
			if !ok || !readyOK || opened.Number != pulls[0].Number || ready.Number != pulls[0].Number || opened.HeadSHA != payload.Join.Head || ready.Head != payload.Join.Head {
				t.Fatalf("open facts = %#v, want the verified head and PR %d", facts, pulls[0].Number)
			}
		})
	}
}

// Reused human PRs and other attempts' PRs must never be closed by stale-attempt cleanup.
func TestOwnerPullCleanupRequiresAppAuthorAndAttemptMarker(t *testing.T) {
	for _, tc := range []struct {
		name, login, userType string
		sameMarker           bool
		wantState            string
	}{
		{"human with copied marker", "person", "User", true, "open"},
		{"bot with another marker", "implementer[bot]", "Bot", false, "open"},
		{"same daemon attempt", "implementer[bot]", "Bot", true, "closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, _, payload, row := boundOwnerPull(t, "explicit needed")
			rig.runner.githubAPI = ownerPullGitHub(t, rig, tc.login, tc.userType, nil)
			marker := "<!-- legion-owner-join:another-attempt -->"
			if tc.sameMarker {
				marker = testOwnerPullMarker(payload.Join)
			}
			body, err := json.Marshal(map[string]string{"title": "Existing PR", "head": payload.Branch, "base": payload.Base, "body": marker})
			if err != nil {
				t.Fatal(err)
			}
			response, err := http.Post(rig.runner.githubAPI+"/repos/acme/widgets/pulls", "application/json", strings.NewReader(string(body)))
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusCreated {
				t.Fatalf("open existing PR = %d, want 201", response.StatusCode)
			}
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("reuse existing PR: %v", err)
			}
			head := rig.github.Commit(t, "part-f1", map[string]string{"x.txt": "changed\n"}, "changed")
			if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set passed_head = $3 where issue = $1 and generation = $2 and task = 'f1'`, taskBranchIssue.Key, taskBranchIssue.Generation, head); err != nil {
				t.Fatal(err)
			}
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("reconcile stale PR: %v", err)
			}
			pulls := rig.github.PullRequests()
			if len(pulls) != 1 || pulls[0].State != tc.wantState {
				t.Fatalf("stale PRs = %+v, want %s", pulls, tc.wantState)
			}
		})
	}
}

// If the daemon dies after POST but before its fact commits, the same row reconciles the marked
// orphan when its attempt has since become stale.
func TestOwnerPullCleanupAfterCrashBeforeFact(t *testing.T) {
	t.Parallel()
	rig, handler, _, row := boundOwnerPull(t, "explicit needed")
	rig.runner.githubAPI = ownerPullGitHub(t, rig, "implementer[bot]", "Bot", nil)
	handler.err = fmt.Errorf("fact unavailable")
	if err := rig.runner.execute(context.Background(), row); err == nil || len(rig.github.PullRequests()) != 1 {
		t.Fatalf("delivery before crash = %v, PRs %+v", err, rig.github.PullRequests())
	}
	handler.err = nil
	head := rig.github.Commit(t, "part-f1", map[string]string{"x.txt": "changed\n"}, "changed")
	if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set passed_head = $3 where issue = $1 and generation = $2 and task = 'f1'`, taskBranchIssue.Key, taskBranchIssue.Generation, head); err != nil {
		t.Fatal(err)
	}
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("reconcile after crash: %v", err)
	}
	pulls := rig.github.PullRequests()
	if len(pulls) != 1 || pulls[0].State != "closed" {
		t.Fatalf("after stale retry PRs = %+v, want daemon orphan closed", pulls)
	}
}

// Main can advance after preparation, making the previously needed PR unnecessary.
func TestOwnerPullWhenBaseAdvancesToJoinedHead(t *testing.T) {
	t.Parallel()
	rig, handler, payload, row := boundOwnerPull(t, "explicit needed")
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/main", payload.Join.Head)
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("open after base advanced: %v", err)
	}
	facts := handler.facts()
	if len(facts) != 1 {
		t.Fatalf("facts = %v, want one no-change result", facts)
	}
	result, ok := facts[0].(intake.OwnerPullRequestReady)
	if !ok || !result.NoChange || result.Number != 0 || result.Head != payload.Join.Head || len(rig.github.PullRequests()) != 0 {
		t.Fatalf("result = %#v, PRs %+v; want verified no-change without a PR", facts[0], rig.github.PullRequests())
	}
}
