package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestNextChangeReusesOnlyABranchWhoseHeadIsInItsStart(t *testing.T) {
	t.Parallel()
	for _, displaced := range []bool{false, true} {
		name := "old head is in main"
		if displaced {
			name = "old head would be lost"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reuseTaskRef(t, false, displaced)
		})
	}
}

func TestReaddedTaskStartsAtTheNewBaseOnItsOwnRef(t *testing.T) {
	t.Parallel()
	reuseTaskRef(t, true, false)
}

// A re-add must start after GitHub recovers even if it cannot reset the tip. A notice that names
// an earlier pull request without knowing its state must not suppress the later open notice.
// An open pull request already reported as such must not be named again at start. A second
// pull request seen only at start controls that the open notice is deduplicated by number.
// The outage and kept-tip cases check that failed reads wait and proven tips advance.
func TestRegisterPlanStartsAReaddedTaskAfterGitHubRecovers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		outage, kept       bool
		openAtRegistration bool
		openAfterRecovery  bool
		recordedPull       bool
	}{
		{name: "earlier tip is retained", outage: true, kept: true},
		{name: "earlier tip holds unkept work", outage: true},
		{name: "pull request first seen after recovery", outage: true, kept: true, openAfterRecovery: true},
		{name: "open state learned after an earlier-work notice", outage: true, openAfterRecovery: true, recordedPull: true},
		{name: "registration and start see the same pull request", openAtRegistration: true, openAfterRecovery: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newTaskBranchExecutor(t)
			engine := rig.runner.handlers[0].(*workflow.Engine)
			issue := taskBranchIssue
			issue.Phase, issue.Status = phase.Admitted, "todo"
			putOutboxIssue(t, rig.pool, rig.records, issue)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			rt.InPod = true
			rig.runner.supervisor = sup
			grants := credential.New(nil)

			branch := claim.IssueBranch(issue.Key)
			old := rig.github.Commit(t, branch, map[string]string{"old.txt": "earlier work\n"}, "earlier work")
			if tc.kept {
				git := fixturegit.Isolated(t, t.TempDir())
				git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/main", old)
			}
			start := rig.github.Commit(t, "main", map[string]string{"base.txt": "new start\n"}, "advance main")
			var unread, pullKnown, pullOpen, secondOpen atomic.Bool
			var failedReads, updates, closes atomic.Int32
			unread.Store(tc.outage)
			pullKnown.Store(tc.openAtRegistration)
			pullOpen.Store(tc.openAtRegistration)
			gitHub := taskRefReuseHandler(t, rig, false, func(before, after string) {
				updates.Add(1)
				if before != old || after != start {
					t.Errorf("reset from %s to %s, want %s to %s", before, after, old, start)
				}
			})
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.Method + " " + r.URL.Path {
				case "GET /repos/acme/widgets/git/ref/heads/" + branch:
					if unread.Load() {
						failedReads.Add(1)
						w.WriteHeader(http.StatusServiceUnavailable)
						return true
					}
				case "GET /repos/acme/widgets/pulls":
					if tc.recordedPull && unread.Load() && r.URL.Query().Get("head") == "acme:"+branch {
						failedReads.Add(1)
						w.WriteHeader(http.StatusServiceUnavailable)
						return true
					}
					if pullKnown.Load() && r.URL.Query().Get("head") == "acme:"+branch {
						state := "closed"
						if pullOpen.Load() {
							state = "open"
						}
						const pull = `{"number":%d,"state":%q,"head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}}}`
						_, _ = fmt.Fprintf(w, "["+pull, 43, state, branch, old, "main")
						if secondOpen.Load() {
							_, _ = fmt.Fprintf(w, ","+pull, 44, "open", branch, old, "release")
						}
						_, _ = io.WriteString(w, "]")
						return true
					}
				case "PATCH /repos/acme/widgets/pulls/43":
					closes.Add(1)
					pullOpen.Store(false)
					_, _ = io.WriteString(w, `{"number":43,"state":"closed"}`)
					return true
				}
				return gitHub(w, r)
			})

			const artifact = "7b2e1d4f-3c8e-4f6b-8d92-4e5f6a7b8c91"
			board := readdPlanDocuments{outboxDispatch: outboxDispatch{approval: dispatch.Approval{IssueKey: issue.Key, LatestVersion: 3}}}
			handler := api.NewServer("127.0.0.1", 0, api.Options{
				Supervisor: sup, Project: "legion", DispatchProject: "LEGION", Grants: grants,
				Pool: rig.pool, Record: rig.records, Handlers: rig.runner.handlers,
				Dispatch: &board, Tokens: bothApps("acme"), GitHubAPI: rig.runner.githubAPI, Log: quietLogger(),
			}).Handler
			grant := noticeGrant(t, ctx, sup, grants, issue, claim.RoleArchitect)
			for _, version := range []int{1, 2, 3} {
				if version == 3 && tc.recordedPull {
					if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
						return rig.records.PutPullRequest(ctx, tx, record.PullRequest{
							Issue: issue.Key, Repo: issue.Repo, Number: 43, Branch: branch, Base: "main",
							HeadSHA: old, State: record.PullRequestClosed, Failing: []string{},
						})
					}); err != nil {
						t.Fatalf("record the earlier pull request before re-add: %v", err)
					}
				}
				body, err := json.Marshal(api.PlanRegisterRequest{GrantID: grant, Issue: issue.Key, ArtifactID: artifact, Version: version})
				if err != nil {
					t.Fatal(err)
				}
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/plans/register", bytes.NewReader(body)))
				if answer.Code != http.StatusOK {
					t.Fatalf("register version %d = %d %s, want 200", version, answer.Code, answer.Body)
				}
				if version == 3 && !strings.Contains(answer.Body.String(), `"unverifiedRefs":["`+branch+`"]`) {
					t.Fatalf("register version 3 did not report %s as unverified: %s", branch, answer.Body)
				}
			}
			var wantFailedReads int32
			if tc.outage {
				wantFailedReads = 1
			}
			if got := failedReads.Load(); got != wantFailedReads {
				t.Fatalf("failed registration reads of %s = %d, want %d", branch, got, wantFailedReads)
			}
			if err := store.TransactScoped(pg.InClass(ctx, pg.ClassFacts), rig.pool, "start the first phase", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				current, err := rig.records.Issue(ctx, tx, issue.Key)
				if err != nil {
					return err
				}
				if current == nil {
					return fmt.Errorf("issue %s is not recorded", issue.Key)
				}
				ctx = engine.OpenFact(ctx)
				if err := engine.StartFirstPhase(ctx, tx, *current, nil); err != nil {
					return err
				}
				return engine.SettleFact(ctx, tx)
			}); err != nil {
				t.Fatal(err)
			}
			readdedRow := taskBranchQueuedRow(t, rig, record.OutboxKindTaskBranch, planwords.DefaultTask)
			if got := rig.task(t, planwords.DefaultTask).Branch; got != branch {
				t.Fatalf("re-added default took %q, want the bare branch %q", got, branch)
			}
			unrelatedRow := taskBranchQueuedRow(t, rig, record.OutboxKindTaskBranch, "b")
			noticesOfRef := func() []record.Notice {
				t.Helper()
				notices := queuedPayloadsOf[record.Notice](t, rig, record.OutboxKindNotice)
				return slices.DeleteFunc(notices, func(n record.Notice) bool {
					return n.Kind != record.TaskRefKeptNotice && n.Kind != record.TaskJoinFailedNotice
				})
			}
			check := func(task string, starts int, waiting bool) {
				t.Helper()
				if got := rig.task(t, task); (got.StepWait == record.StepWaitJoin) != waiting || got.State != record.TaskRunning {
					t.Fatalf("task %s = %+v, want running with join wait = %v", task, got, waiting)
				}
				var got int
				err := rig.pool.QueryRow(ctx, `select count(*) from step_starts where issue = $1 and task = $2`, issue.Key, task).Scan(&got)
				if err != nil || got != starts {
					t.Fatalf("task %s has %d starts (%v), want %d", task, got, err, starts)
				}
			}
			wantRegistrationNotices := 0
			if tc.openAtRegistration || tc.recordedPull {
				wantRegistrationNotices = 1
			}
			if notices := noticesOfRef(); len(notices) != wantRegistrationNotices {
				t.Fatalf("registration notices = %+v, want %d", notices, wantRegistrationNotices)
			} else if wantRegistrationNotices == 1 && (notices[0].Role != claim.RoleArchitect ||
				!strings.Contains(notices[0].Reason, "#43") ||
				strings.Contains(notices[0].Reason, "Have an agent close") != tc.openAtRegistration) {
				t.Fatalf("registration notice = %+v, want one for the architect naming #43 (open state known: %v)", notices[0], tc.openAtRegistration)
			}
			if tc.outage {
				if err := rig.execute(readdedRow); !githubAnswered(err, http.StatusServiceUnavailable) {
					t.Fatalf("branch preparation during the outage = %v, want GitHub's 503", err)
				}
				check(planwords.DefaultTask, 0, true)
				if notices := noticesOfRef(); len(notices) != wantRegistrationNotices {
					t.Fatalf("notices during the outage = %+v, want no new notices after registration", notices)
				}
			}
			if err := rig.execute(unrelatedRow); err != nil {
				t.Fatalf("start unrelated task b: %v", err)
			}
			check("b", 1, false)

			pullKnown.Store(true)
			pullOpen.Store(tc.openAfterRecovery)
			secondOpen.Store(tc.openAtRegistration)
			unread.Store(false)
			startErr := rig.execute(readdedRow)
			if tc.openAtRegistration {
				var named int
				for _, notice := range noticesOfRef() {
					named += strings.Count(notice.Reason, "#43")
				}
				if named != 1 {
					t.Errorf("#43 was named %d times: %+v; want once across registration and start", named, noticesOfRef())
				}
			}
			if startErr != nil {
				t.Fatalf("prepare the branch after GitHub answers: %v", startErr)
			}
			check(planwords.DefaultTask, 1, false)
			if taskBranchRowPending(t, rig, readdedRow) {
				t.Fatalf("branch row %d is still pending after the start", readdedRow)
			}
			wantHead, wantUpdates := old, int32(0)
			if tc.kept && !tc.openAfterRecovery {
				wantHead, wantUpdates = start, 1
			}
			if got := rig.github.Head(t, branch); got != wantHead || updates.Load() != wantUpdates || closes.Load() != 0 ||
				pullOpen.Load() != tc.openAfterRecovery {
				t.Fatalf("tip = %s, want %s; resets = %d, want %d; closes = %d; pull open = %v",
					got, wantHead, updates.Load(), wantUpdates, closes.Load(), pullOpen.Load())
			}
			if closes := outboxRowsOfKindAnywhere(t, rig.pool, record.OutboxKindTaskPullRequestsClose); closes != 0 {
				t.Fatalf("starting the re-added task queued %d pull request closes, want none", closes)
			}
			notices := noticesOfRef()
			switch {
			case tc.openAtRegistration:
				var first, second int
				for _, notice := range notices {
					if notice.Role != claim.RoleArchitect || !strings.Contains(notice.Reason, branch) || !strings.Contains(notice.Reason, "close") {
						t.Fatalf("notice = %+v, want an architect notice asking an agent to close earlier work on %s", notice, branch)
					}
					first += strings.Count(notice.Reason, "#43")
					second += strings.Count(notice.Reason, "#44")
				}
				if len(notices) != 2 || first != 1 || second != 1 {
					t.Fatalf("notices = %+v, want #43 named at registration and only #44 named at start", notices)
				}
			case tc.recordedPull:
				var work, open int
				for _, notice := range notices {
					if notice.Role != claim.RoleArchitect || !strings.Contains(notice.Reason, branch) || !strings.Contains(notice.Reason, "#43") {
						t.Fatalf("notice = %+v, want an architect notice naming #43 on %s", notice, branch)
					}
					if strings.Contains(notice.Reason, "Have an agent close") {
						open++
					} else {
						work++
					}
				}
				if work != 1 || open != 1 {
					t.Fatalf("notices = %+v, want one naming earlier work and one telling the architect that #43 is still open", notices)
				}
			case tc.openAfterRecovery:
				if len(notices) != 1 || notices[0].Role != claim.RoleArchitect ||
					!strings.Contains(notices[0].Reason, branch) || !strings.Contains(notices[0].Reason, "#43") ||
					!strings.Contains(notices[0].Reason, "close") {
					t.Fatalf("notices = %+v, want one for the architect naming #43 and asking an agent to close it", notices)
				}
			case tc.kept:
				if len(notices) != 0 {
					t.Fatalf("notices for the proven tip = %+v, want none", notices)
				}
			default:
				if len(notices) != 1 || notices[0].Role != claim.RoleArchitect ||
					!strings.Contains(notices[0].Reason, branch) || !strings.Contains(notices[0].Reason, "It keeps these commits: "+old) {
					t.Fatalf("notices = %+v, want one for the architect naming the unkept commit %s", notices, old)
				}
			}
			retired, err := store.ReadOnly(ctx, rig.pool, "read the status of the earlier pull request",
				func(ctx context.Context, tx pgx.Tx) (bool, error) {
					clear, preparing, err := rig.records.PullRequestOpening(ctx, tx, "acme/widgets", "", 43, issue.Key, branch)
					return clear.RetiredTask && !preparing, err
				})
			if err != nil || !retired {
				t.Fatalf("earlier pull request retired and ref ready = %v (%v), want both", retired, err)
			}
		})
	}
}

type readdPlanDocuments struct{ outboxDispatch }

func (*readdPlanDocuments) PlanDocument(_ context.Context, artifact string, version int) (dispatch.DocumentVersion, error) {
	task := func(id, needs string) dispatch.DocumentBlock {
		attributes := map[string]string{"steps": "implementer tester"}
		if needs != "" {
			attributes["needs"] = needs
		}
		return dispatch.DocumentBlock{ID: id, Type: planwords.TaskBlockType, Text: "Implement " + id, Attributes: attributes}
	}
	doc := dispatch.DocumentVersion{ArtifactID: artifact, IssueKey: taskBranchIssue.Key, Version: version}
	switch version {
	case 1:
		doc.Blocks = []dispatch.DocumentBlock{task(planwords.DefaultTask, "")}
	case 2:
		doc.Blocks = []dispatch.DocumentBlock{task("b", "")}
	case 3:
		doc.Blocks = []dispatch.DocumentBlock{task(planwords.DefaultTask, ""), task("b", ""), task("c", "default b")}
	}
	return doc, nil
}

func taskBranchQueuedRow(t *testing.T, rig *taskBranchRig, kind record.OutboxKind, task string) int64 {
	t.Helper()
	rows, err := rig.pool.Query(t.Context(), `select id from outbox where issue = $1 and kind = $2 and payload->>'task' = $3`,
		taskBranchIssue.Key, string(kind), task)
	if err == nil {
		var id int64
		id, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
		if err == nil {
			return id
		}
	}
	t.Fatalf("read the one %s row for task %s: %v", kind, task, err)
	return 0
}

func taskBranchRowPending(t *testing.T, rig *taskBranchRig, id int64) bool {
	t.Helper()
	var pending bool
	if err := rig.pool.QueryRow(t.Context(), `select exists (select from outbox where id = $1)`, id).Scan(&pending); err != nil {
		t.Fatalf("read whether branch row %d is pending: %v", id, err)
	}
	return pending
}

// A push before preparation must not be reset, even if its commits are independent
// of the proposed start. The new-base test controls that a kept, unchanged ref can still move.
func TestAReaddedTaskStartsOnCommitsPushedAfterRegistration(t *testing.T) {
	t.Parallel()
	rig, _, _ := joinedTaskForReuse(t)
	handler := &outboxFactHandler{}
	rig.runner.handlers = []intake.Handler{
		workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core),
		handler,
	}
	branch := rig.branch(t, "d")
	old := rig.github.Head(t, branch)
	base := rig.github.Head(t, "main")
	readdJoinedTask(t, rig, branch, nil)
	task := rig.task(t, "d")
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.KeepReaddedRefs(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation, task.Task,
			map[string]record.ReaddedRef{branch: {Head: old, Start: base}})
	}); err != nil {
		t.Fatal(err)
	}
	pushed := rig.github.Commit(t, branch, map[string]string{"new.txt": "belongs to the new task\n"}, "pushed after registration")
	var updates atomic.Int32
	serveTaskRefReuse(t, rig, false, func(_, _ string) { updates.Add(1) })
	var logged bytes.Buffer
	rig.runner.log = slog.New(slog.NewTextHandler(&logged, nil))

	rig.run(t, "d")
	if got := updates.Load(); got != 0 {
		t.Fatalf("conditional writes after a pre-start push = %d, want none", got)
	}
	if facts := handler.facts(); !slices.ContainsFunc(facts, func(fact intake.Fact) bool {
		joined, ok := fact.(intake.TaskJoined)
		return ok && joined.Task == "d" && joined.Branch == branch
	}) {
		t.Fatalf("the task's start did not finish the join: %v", facts)
	}
	if task := rig.task(t, "d"); task.State != record.TaskRunning || task.StepWait == record.StepWaitJoin {
		t.Fatalf("task d did not start after keeping the ref: %+v", task)
	}
	rig.run(t, "d")
	if got := rig.github.Head(t, branch); got != pushed {
		t.Fatalf("started task on %s, want the push %s", got, pushed)
	}
	rig.requireRefKeptNotice(t, branch, pushed)
	if !strings.Contains(logged.String(), "level=WARN") || !strings.Contains(logged.String(), branch) || !strings.Contains(logged.String(), pushed) {
		t.Fatalf("log = %q, want a warning naming %s and %s", logged.String(), branch, pushed)
	}
}

// A post-registration tip must not be reset, even if its commits are in the proposed
// start. When the ref already points to the start, no reset or notice is needed.
// An unchanged registration tip is the control: it still moves without a notice.
func TestAReaddedTaskMovesOnlyFromTheHeadCheckedAtRegistration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		pushBefore     bool
		pushDuring     bool
		alreadyAtStart bool
		wantUpdates    int32
	}{
		{name: "a push before preparation", pushBefore: true},
		{name: "a push during the conditional write", pushDuring: true, wantUpdates: 1},
		{name: "already at the start before preparation", pushBefore: true, alreadyAtStart: true},
		{name: "reaches the start during the conditional write", pushDuring: true, alreadyAtStart: true, wantUpdates: 1},
		{name: "unchanged registered tip", wantUpdates: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, _, _ := joinedTaskForReuse(t)
			branch := rig.branch(t, "d")
			old := rig.github.Head(t, branch)
			git := fixturegit.Isolated(t, t.TempDir())
			dir := rig.github.Dir()
			git.Run(dir, "git", "update-ref", "refs/heads/main", old)
			pushed := rig.github.Commit(t, "main", map[string]string{"shared.txt": "already on main\n"}, "also pushed to d")
			base := rig.github.Commit(t, "main", map[string]string{"base.txt": "new base\n"}, "advance main again")
			if !slices.Equal(rig.parents(t, base), []string{pushed}) {
				t.Fatal("the proposed start must already hold the pushed tip")
			}

			readdJoinedTask(t, rig, branch, nil)
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.KeepReaddedRefs(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation, "d",
					map[string]record.ReaddedRef{branch: {Head: old, Start: base}})
			}); err != nil {
				t.Fatal(err)
			}
			arrived := pushed
			if tc.alreadyAtStart {
				arrived = base
			}
			if tc.pushBefore {
				git.Run(dir, "git", "update-ref", "refs/heads/"+branch, arrived, old)
			}
			var updates atomic.Int32
			serveTaskRefReuse(t, rig, false, func(before, after string) {
				first := updates.Add(1) == 1
				if before != old || after != base {
					t.Errorf("conditional write from %s to %s, want from %s to %s", before, after, old, base)
				}
				if tc.pushDuring && first {
					if _, err := git.Try(dir, "git", "update-ref", "refs/heads/"+branch, arrived, old); err != nil {
						t.Errorf("push during the conditional write: %v", err)
					}
				}
			})
			var logged bytes.Buffer
			rig.runner.log = slog.New(slog.NewTextHandler(&logged, nil))
			rig.run(t, "d")
			rig.run(t, "d")
			if got := updates.Load(); got != tc.wantUpdates {
				t.Errorf("conditional writes = %d, want %d", got, tc.wantUpdates)
			}
			want := base
			if (tc.pushBefore || tc.pushDuring) && !tc.alreadyAtStart {
				want = pushed
				rig.requireRefKeptNotice(t, branch, pushed)
				if !strings.Contains(logged.String(), "level=WARN") || !strings.Contains(logged.String(), "tip="+pushed) {
					t.Errorf("log = %q, want a warning naming the observed tip %s", logged.String(), pushed)
				}
			} else if notices := rig.refKeptNotices(t); len(notices) != 0 {
				t.Errorf("a ref that reached the start sent notices: %q", notices)
			}
			if got := rig.github.Head(t, branch); got != want {
				t.Errorf("%s stands at %s, want %s", branch, got, want)
			}
		})
	}
}

// A ref that appears after a 404 at registration must not be reset, even if the
// proposed start contains its tip. A ref that is still absent is created without a notice.
func TestAReaddedTaskKeepsARefCreatedAfterAnAbsentRegistrationRead(t *testing.T) {
	t.Parallel()
	for _, createdAfterRead := range []bool{false, true} {
		name := "still absent"
		if createdAfterRead {
			name = "created after registration"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const branch = "legion/LEGION-208.b"
			rig := newTaskBranchRig(t, plannedTask{id: "a"})
			rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
			github, repo, err := rig.runner.branchClient(t.Context(), taskBranchIssue)
			if err != nil {
				t.Fatal(err)
			}
			tip, err := ghbranch.Head(t.Context(), github, repo, branch)
			if tip != "" || !ghbranch.NoBranch(err) {
				t.Fatalf("registration read of %s = (%q, %v), want a missing ref", branch, tip, err)
			}
			pushed := rig.github.Commit(t, "main", map[string]string{"shared.txt": "already on main\n"}, "earlier main commit")
			base := rig.github.Commit(t, "main", map[string]string{"base.txt": "new base\n"}, "advance main")
			if !slices.Equal(rig.parents(t, base), []string{pushed}) {
				t.Fatal("the proposed start must contain the tip that could appear on b")
			}

			issue := taskBranchIssue
			rows, steps := plannedRows(2, []plannedTask{{id: "a"}, {id: "b"}})
			version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 2,
				ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := rig.records.PutPlan(ctx, tx, version, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
					return err
				}
				if err := record.KeepReaddedRefs(ctx, tx, issue.Key, issue.Generation, "b", map[string]record.ReaddedRef{branch: {Head: tip}}); err != nil {
					return err
				}
				return startReusedTask(t, ctx, tx, rig, issue, "b")
			}); err != nil {
				t.Fatal(err)
			}
			if task := rig.task(t, "b"); task.Branch != branch || task.BranchAllocation == 0 {
				t.Fatalf("re-added task b = %+v, want a new allocation of %s", task, branch)
			}
			if createdAfterRead {
				git := fixturegit.Isolated(t, t.TempDir())
				git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+branch, pushed)
			}
			serveTaskRefReuse(t, rig, false, func(before, after string) {
				t.Errorf("reset of a ref registration read as absent: %s to %s", before, after)
			})
			rig.run(t, "b")
			rig.run(t, "b")
			want := base
			if createdAfterRead {
				want = pushed
				rig.requireRefKeptNotice(t, branch, pushed)
			} else if notices := rig.refKeptNotices(t); len(notices) != 0 {
				t.Errorf("creating the absent ref sent notices: %q", notices)
			}
			if got := rig.github.Head(t, branch); got != want {
				t.Errorf("%s stands at %s, want %s", branch, got, want)
			}
		})
	}
}

func TestReaddedTaskWithTwoNeedsKeepsItsJoin(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	rig.run(t, "d")
	branch := rig.branch(t, "d")
	join := branch + claim.JoinBranchSuffix
	issue := taskBranchIssue
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		task := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "d")
		if err := rig.records.StopTask(ctx, tx, task, "removed"); err != nil {
			return err
		}
		if err := rig.records.DeleteTasks(ctx, tx, issue.Key, issue.Generation, []string{"d"}); err != nil {
			return err
		}
		rows, steps := plannedRows(2, twoNeeds)
		version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
		if err := rig.records.PutPlan(ctx, tx, version, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		task = storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "d")
		if _, err := rig.records.AssignTaskBranch(ctx, tx, task); err != nil {
			return err
		}
		if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		_, err := rig.records.WaitForJoin(ctx, tx, issue.Key, issue.Generation, "d", time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if task := rig.task(t, "d"); task.Branch != branch || task.BranchAllocation == 0 {
		t.Fatalf("new task d = %+v, want a new allocation of %s", task, branch)
	}
	serveTaskRefReuse(t, rig, false)
	rig.run(t, "d")
	if got, fresh := rig.github.Head(t, branch), rig.github.Head(t, join); got != fresh {
		t.Errorf("d starts at %s, want the rebuilt join %s", got, fresh)
	}
	if got := rig.parents(t, rig.github.Head(t, branch)); !slices.Equal(got, []string{a, c}) {
		t.Errorf("d's parents = %v, want a's %s and c's %s", got, a, c)
	}
}

// The squash proof still applies if the intended start advances after registration.
func TestReusedRefMovesOnlyWithProofAndLeavesAnInterposedPullRequestForTheArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		join       bool
		mergedPull bool
		exactHead  bool
		wantMove   bool
		readded    bool
		raceOpen   bool
		retryList  bool
		replay     bool
		otherBase  bool
	}{
		{name: "squash records the exact old head", mergedPull: true, exactHead: true, wantMove: true},
		{name: "re-add keeps the squash proof after main advances", mergedPull: true, exactHead: true, readded: true, wantMove: true},
		{name: "squash records a different head", mergedPull: true},
		{name: "squash records the exact head on another base", mergedPull: true, exactHead: true, otherBase: true},
		{name: "a join ref keeps independent work", join: true},
		{name: "an open races the conditional move", raceOpen: true, wantMove: true},
		{name: "a failed post-move list resumes and asks the architect to close the pull request", raceOpen: true, retryList: true, wantMove: true},
		{name: "replaying a completed move does not repeat the architect notice", raceOpen: true, replay: true, wantMove: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, plannedTask{id: "b"})
			branch := rig.branch(t, "b")
			if tc.join {
				branch += claim.JoinBranchSuffix
			}
			git := fixturegit.Isolated(t, t.TempDir())
			base := rig.github.Head(t, "main")
			old := rig.github.Commit(t, branch, map[string]string{"work.txt": "old work\n"}, "old work")
			if tc.raceOpen {
				git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/main", old, base)
			}
			// Begin on a new need, or on the result of the squash, never on the old tip.
			source := "main"
			if tc.join {
				source = "new-need"
				git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+source, base)
			}
			refSource := taskRefSource{branch: source}
			if tc.readded {
				squash := rig.github.Commit(t, "main", map[string]string{"work.txt": "old work\n"}, "squash earlier work")
				refSource.registered = record.ReaddedRef{Head: old, Start: squash}
				refSource.readded = true
			}
			start := rig.github.Commit(t, source, map[string]string{"work.txt": "new start\n"}, "new start")
			var moved, listFailed atomic.Bool
			var closes atomic.Int32
			closing := &closingGitHub{}
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.Method + " " + r.URL.Path {
				case "GET /repos/acme/widgets/pulls":
					if tc.raceOpen && moved.Load() {
						if tc.retryList && listFailed.CompareAndSwap(false, true) {
							w.WriteHeader(http.StatusServiceUnavailable)
							return true
						}
						_, _ = fmt.Fprintf(w, `[{"number":43,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":"main","repo":{"full_name":"acme/widgets"}}}]`, branch, start)
						return true
					}
					if !tc.mergedPull {
						return false
					}
					mergedHead := base
					if tc.exactHead {
						mergedHead = old
					}
					baseRef := "main"
					if tc.otherBase {
						baseRef = "release"
					}
					_, _ = fmt.Fprintf(w, `[{"number":42,"state":"closed","merged_at":"2026-12-20T00:00:00Z","head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}}}]`, branch, mergedHead, baseRef)
				case "GET /repos/acme/widgets":
					_, _ = io.WriteString(w, `{"node_id":"test-repo","full_name":"acme/widgets","default_branch":"main"}`)
				case "POST /graphql":
					var req struct {
						Query     string         `json:"query"`
						Variables map[string]any `json:"variables"`
					}
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !strings.Contains(req.Query, "updateRefs") ||
						req.Variables["beforeOid"] != old || req.Variables["afterOid"] != start || req.Variables["name"] != "refs/heads/"+branch ||
						req.Variables["repositoryId"] != "test-repo" || req.Variables["force"] != true {
						t.Errorf("unexpected conditional ref update %+v: %v", req, err)
						w.WriteHeader(http.StatusBadRequest)
						return true
					}
					git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+branch, start, old)
					moved.Store(true)
					_, _ = io.WriteString(w, `{"data":{"updateRefs":{"clientMutationId":null}}}`)
				case "GET /repos/acme/widgets/pulls/43":
					_, _ = io.WriteString(w, `{"number":43,"state":"open"}`)
				case "PATCH /repos/acme/widgets/pulls/43":
					closes.Add(1)
					_, _ = io.WriteString(w, `{"number":43,"state":"closed"}`)
				default:
					return closing.handle(w, r)
				}
				return true
			})
			issue := taskBranchIssue
			github, repo, err := rig.runner.branchClient(t.Context(), issue)
			if err != nil {
				t.Fatal(err)
			}
			err = rig.runner.startTaskRef(t.Context(), github, repo, &issue, 1, branch, refSource)
			if tc.retryList {
				if err == nil || !listFailed.Load() || !moved.Load() {
					t.Fatalf("first preparation answered %v, want the post-move list failure", err)
				}
				err = rig.runner.startTaskRef(t.Context(), github, repo, &issue, 1, branch, refSource)
			}
			if err != nil {
				t.Errorf("start of %s answered %v; want no hold", branch, err)
			}
			if tc.replay {
				if err := rig.runner.startTaskRef(t.Context(), github, repo, &issue, 1, branch, refSource); err != nil {
					t.Fatalf("replay the completed move of %s: %v", branch, err)
				}
			}
			want := old
			if tc.wantMove {
				want = start
			}
			if got := rig.github.Head(t, branch); got != want {
				t.Errorf("ref %s = %s, want %s", branch, got, want)
			}
			if tc.readded {
				if notices := rig.refKeptNotices(t); len(notices) != 0 {
					t.Errorf("the recorded squash keeps the registered tip; want no notices, got %q", notices)
				}
			}
			if tc.raceOpen {
				err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					clear, _, err := rig.records.PullRequestOpening(ctx, tx, "acme/widgets", "", 43, "", "")
					if err == nil && !clear.RetiredTask {
						t.Error("pull request #43 opened in the ref move but the allocation did not retire its number")
					}
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
				if got := closes.Load(); got != 0 {
					t.Errorf("the daemon sent %d close requests for #43, want none", got)
				}
				if bodies := closing.bodies(43); len(bodies) != 0 {
					t.Errorf("comments on the old pull request = %q, want none", bodies)
				}
				if notices := rig.refKeptNotices(t); len(notices) != 1 || !strings.HasPrefix(notices[0], "architect: ") ||
					!strings.Contains(notices[0], "#43") || !strings.Contains(notices[0], "close") {
					t.Errorf("notices = %q, want one asking the architect to close #43", notices)
				}
			}
		})
	}
}

func TestAReAdmittedDefaultContinuesItsOwnOpenPullRequest(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "default"})
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	issue := taskBranchIssue
	branch := rig.branch(t, "default")
	rig.pullRequestsOnGitHub(t, &closingGitHub{}, branch)
	old := rig.github.Head(t, branch)
	issue.Generation, issue.ReadmittedGeneration, issue.ReadmittedSeq = 2, 2, 7
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, rig.records, issue); err != nil {
			return err
		}
		if err := rig.records.CarryPlan(ctx, tx, issue.Key, 1, 2, false); err != nil {
			return err
		}
		task := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "default")
		if _, err := rig.records.AssignTaskBranch(ctx, tx, task); err != nil {
			return err
		}
		if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		if _, err := rig.records.WaitForJoin(ctx, tx, issue.Key, issue.Generation, "default", time.Now()); err != nil {
			return err
		}
		pull, err := rig.records.PullRequestOfTask(ctx, tx, task)
		if err == nil && (pull == nil || pull.Number != 1) {
			t.Errorf("the re-admitted task's pull request = %+v, want its original #1", pull)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id, err := rig.queueAt(issue.Generation, "default")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.execute(id); err != nil {
		t.Fatalf("re-admitted default did not continue its own branch and pull request: %v", err)
	}
	if notices := rig.joinFailedNotices(t); len(notices) != 0 {
		t.Errorf("notices = %v, want none", notices)
	}
	if got := rig.github.Head(t, branch); got != old || rig.pullRequestStates()[1] != "open" {
		t.Errorf("re-admission moved %s to %s or closed its old pull request; want %s and #1 open", branch, got, old)
	}
}

func reuseTaskRef(t *testing.T, removed, displaced bool) {
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	branch := rig.branch(t, "b")
	stale, err := rig.queue("b")
	if err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Isolated(t, t.TempDir())
	old := rig.github.Head(t, "main")
	if removed && !displaced {
		git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+branch, old)
	} else {
		old = rig.github.Commit(t, branch, map[string]string{"b.txt": "b\n"}, "b at generation 1")
		if !displaced {
			git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/main", old)
		}
	}
	main := rig.github.Commit(t, "main", map[string]string{"main.txt": "main\n"}, "main moved forward")
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/acme/widgets":
			_, _ = io.WriteString(w, `{"node_id":"test-repo","full_name":"acme/widgets","default_branch":"main"}`)
		case "POST /graphql":
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !strings.Contains(req.Query, "updateRefs") ||
				req.Variables["beforeOid"] != old || req.Variables["afterOid"] != main ||
				req.Variables["name"] != "refs/heads/"+branch || req.Variables["repositoryId"] != "test-repo" {
				t.Errorf("ref update = %+v, decode error %v", req, err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+branch, main, old)
			_, _ = io.WriteString(w, `{"data":{"updateRefs":{"clientMutationId":null}}}`)
		default:
			return false
		}
		return true
	})
	next := taskBranchIssue
	version := 2
	if !removed {
		next.Generation, next.NextChange = 2, 2
		version = 1
	}
	rows, steps := plannedRows(version, []plannedTask{{id: "a"}, {id: "b"}})
	for i := range rows {
		rows[i].Generation = next.Generation
	}
	for i := range steps {
		steps[i].Generation = next.Generation
	}
	v := record.PlanVersion{Issue: next.Key, Generation: next.Generation, Version: version, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, rig.records, next); err != nil {
			return err
		}
		if removed {
			task := storedTaskID(t, tx, rig.records, next.Key, next.Generation, "b")
			if err := rig.records.StopTask(ctx, tx, task, "old task stopped"); err != nil {
				return err
			}
			if err := rig.records.DeleteTasks(ctx, tx, next.Key, next.Generation, []string{"b"}); err != nil {
				return err
			}
		}
		if err := rig.records.PutPlan(ctx, tx, v, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			task := storedTaskID(t, tx, rig.records, next.Key, next.Generation, id)
			if _, err := rig.records.AssignTaskBranch(ctx, tx, task); err != nil {
				return err
			}
			if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
		}
		_, err := rig.records.WaitForJoin(ctx, tx, next.Key, next.Generation, "b", time.Now())
		return err
	}); err != nil {
		t.Fatalf("start the next change of %s: %v", next.Key, err)
	}
	id, err := rig.queueAt(next.Generation, "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.execute(stale); err != nil {
		t.Fatalf("a branch row for the earlier work did not finish: %v", err)
	}
	if got := rig.github.Head(t, branch); got != old {
		t.Errorf("the earlier work's row moved %s to %s, want it left at %s", branch, got, old)
	}
	err = rig.execute(id)
	if err != nil {
		t.Errorf("execute the branch row of task b: %v", err)
	}
	if got := rig.taskAt(t, next.Generation, "b").Branch; got != branch {
		t.Errorf("the next change assigned %q, want %q", got, branch)
	}
	want := main
	if displaced {
		want = old
	}
	if got := rig.github.Head(t, branch); got != want {
		t.Errorf("reused ref %s stands at %s, want %s", branch, got, want)
	}
	if !displaced && err == nil {
		worker := rig.github.Commit(t, branch, map[string]string{"new.txt": "new work\n"}, "work of the new task")
		retry, err := rig.queueAt(next.Generation, "b")
		if err != nil {
			t.Fatal(err)
		}
		if err := rig.execute(retry); err != nil {
			t.Errorf("retrying the join after the task added its own work: %v", err)
		}
		if head := rig.github.Head(t, branch); head != worker {
			t.Errorf("retry moved %s to %s, want the new task's head %s", branch, head, worker)
		}
	}
}
