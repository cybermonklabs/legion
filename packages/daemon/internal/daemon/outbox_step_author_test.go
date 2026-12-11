package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// authorPlan is a plan whose task c needs task a, which implements, and whose one step reviews a:
// the step that attests a, whose start waits for the authorship read each test here drives.
var authorPlan = []plannedTask{{id: "a"}, {id: "c", needs: []string{"a"}, stepType: stepplan.TypeReview}}

// authorRig is a taskBranchRig (newTaskBranchRig) on a run that selects task attestation, with the
// claim c's review step starts as, the candidate the authorship read judges, and what the fake
// GitHub is sent once a test watches it (watch): each request, and the path of each commit list it
// is asked for (commitListRead).
type authorRig struct {
	*taskBranchRig
	candidate claim.Token
	mu        sync.Mutex
	requests  []string
	reads     []string
}

// newAuthorRig is newTaskBranchRig's store and fake GitHub with the plan of tasks, whose run selects
// task attestation (record.Store.MarkRunStarted), as the run's first phase start writes it.
func newAuthorRig(t *testing.T, tasks ...plannedTask) *authorRig {
	t.Helper()
	rig := &authorRig{taskBranchRig: newTaskBranchRig(t, tasks...)}
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now(), true)
	}); err != nil {
		t.Fatalf("mark the run of %s started: %v", taskBranchIssue.Key, err)
	}
	rig.candidate = rig.stepClaim(t, "c", claim.RoleReviewer)
	return rig
}

// stepClaim is the claim the first step of task id starts as, of role, as the workflow names it
// before the step's run starts (record.StepRunClaim).
func (rig *authorRig) stepClaim(t *testing.T, id string, role claim.Role) claim.Token {
	t.Helper()
	var token claim.Token
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := rig.records.Plan(ctx, tx, taskBranchIssue.Key, 1)
		if err != nil {
			return err
		}
		step, ok := record.StepAt(stored.Steps[id], record.TaskPlace{Kind: record.PlaceStep, Position: 1})
		if !ok {
			return fmt.Errorf("the plan holds no first step of task %s", id)
		}
		token, err = record.StepRunClaim(taskBranchIssue.Project, taskBranchIssue.Key, role, step, true)
		return err
	}); err != nil {
		t.Fatalf("name the claim of task %s's step: %v", id, err)
	}
	return token
}

// passed records task id's own steps passed at head, the head a task that needs it joins.
func (rig *authorRig) passed(t *testing.T, id, head string) {
	t.Helper()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, 1, id),
			record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
			return err
		}
		if err := rig.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, id, head); err != nil {
			return err
		}
		return rig.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, id, head, nil)
	}); err != nil {
		t.Fatalf("pass task %s at %s: %v", id, head, err)
	}
}

// ran records a run of task id's first step by claim by, of typ, that started at start ("" names
// none, as a task's first implementation run names none) and ended at end ("" for no commit).
func (rig *authorRig) ran(t *testing.T, id string, by claim.Token, typ stepplan.Type, role, start, end string) {
	t.Helper()
	at := time.Now().UTC()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := rig.records.StartRun(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, 1, id),
			record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{Claim: by, StartedAt: at,
				Record: func(ref record.StepRef) record.StepRecord {
					write := record.StepRecord{ID: workflow.StepID(taskBranchIssue.Key, 1, ref.Place(), ref.Starts()), Task: id,
						Kind: record.PlaceStep, Step: 1, Role: role, Type: string(typ), Agent: string(by), Generation: 1, StartedAt: &at}
					if start != "" {
						write.StartCommit = &start
					}
					return write
				}})
		if err != nil {
			return err
		}
		_, _, err = rig.records.EndRun(ctx, tx, run.Ref, end)
		return err
	}); err != nil {
		t.Fatalf("record a run of task %s by %s: %v", id, by, err)
	}
}

// implemented records an implementation run of task id by claim by, from start to end (ran).
func (rig *authorRig) implemented(t *testing.T, id string, by claim.Token, start, end string) {
	t.Helper()
	rig.ran(t, id, by, stepplan.TypeImplementation, "implementer", start, end)
}

// branchAt makes branch on the fake at commit.
func (rig *authorRig) branchAt(t *testing.T, branch, commit string) {
	t.Helper()
	fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "branch", branch, commit)
}

// commitListRead says whether r asks GitHub for a comparison's list of commits
// (githubrest.Client.CompareCommits asks for its pages a hundred at a time), the read an
// authorship read makes and a join's comparison of counts does not.
func commitListRead(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/compare/") && r.URL.Query().Get("per_page") == "100"
}

// compareOf is the path of the comparison of head with base on the fake's repository.
func compareOf(base, head string) string {
	return "/repos/acme/widgets/compare/" + base + "..." + head
}

// watch stands a fake GitHub before the rig's runner that keeps what it is sent from now on and
// answers as rig.github does, unless answer takes the request first.
func (rig *authorRig) watch(t *testing.T, answer func(http.ResponseWriter, *http.Request) bool) {
	t.Helper()
	rig.mu.Lock()
	rig.requests, rig.reads = nil, nil
	rig.mu.Unlock()
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.requests = append(rig.requests, r.Method+" "+r.URL.RequestURI())
			if commitListRead(r) {
				rig.reads = append(rig.reads, r.URL.Path)
			}
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			if answer != nil && answer(w, r) {
				return
			}
			if !rig.github.Handler(w, r) {
				githubtest.Unexpected(t, w, r)
			}
		},
	})
}

// seen is each request the fake was sent since the rig's last watch, and the commit lists among
// them.
func (rig *authorRig) seen() (requests, reads []string) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.requests), slices.Clone(rig.reads)
}

// authorRows is each step_author row the outbox holds for the rig's issue, oldest first, with its
// id, payload and attempts, as a lane lists it.
func (rig *authorRig) authorRows(t *testing.T) []record.OutboxRow {
	t.Helper()
	rows, err := rig.pool.Query(t.Context(), `select id, kind, issue, payload, attempts from outbox
		where issue = $1 and kind = $2 order by id`, taskBranchIssue.Key, string(record.OutboxKindStepAuthor))
	if err != nil {
		t.Fatalf("read the authorship reads of %s: %v", taskBranchIssue.Key, err)
	}
	defer rows.Close()
	var held []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.Attempts); err != nil {
			t.Fatalf("scan an authorship read of %s: %v", taskBranchIssue.Key, err)
		}
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the authorship reads of %s: %v", taskBranchIssue.Key, err)
	}
	return held
}

// payloadOf is row's authorship read.
func payloadOf(t *testing.T, row record.OutboxRow) record.StepAuthor {
	t.Helper()
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode the authorship read %d: %v", row.ID, err)
	}
	return payload.(record.StepAuthor)
}

// authorRead is the one step_author row c's start queued, and its read.
func (rig *authorRig) authorRead(t *testing.T) (record.OutboxRow, record.StepAuthor) {
	t.Helper()
	rows := rig.authorRows(t)
	if len(rows) != 1 {
		t.Fatalf("c's start queued %d authorship reads, want one", len(rows))
	}
	return rows[0], payloadOf(t, rows[0])
}

// execute runs row through the outbox's executor, as a lane does, and fails the test where it
// answers an error.
func (rig *authorRig) execute(t *testing.T, row record.OutboxRow) {
	t.Helper()
	if err := rig.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("execute the authorship read row %d: %v", row.ID, err)
	}
}

// reviewRuns is every run of c's review step, oldest first.
func (rig *authorRig) reviewRuns(t *testing.T) []record.Run {
	t.Helper()
	var runs []record.Run
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		all, err := rig.records.AllRuns(ctx, tx, taskBranchIssue.Key)
		for _, run := range all {
			if run.Ref.Place() == (record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 1}) {
				runs = append(runs, run)
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read the runs of %s: %v", taskBranchIssue.Key, err)
	}
	return runs
}

// started is the one run of c's review step, which the test fails without.
func (rig *authorRig) started(t *testing.T) record.Run {
	t.Helper()
	runs := rig.reviewRuns(t)
	if len(runs) != 1 {
		t.Fatalf("c's review step started %d runs, want one: %+v", len(runs), runs)
	}
	if task := rig.task(t, "c"); task.StepWait != record.StepWaitNone || task.AuthorDecision != nil {
		t.Fatalf("c's started review left its wait or its authorship hand-off: %+v", task)
	}
	return runs[0]
}

// mergedEarlier is the fixture whose read decides not_author: main holds the commit the candidate's
// first implementation run of a ended at, which it started with no commit, and another claim's run
// of a made a's commits on top of that main, the last of which a passed at. It answers main's head.
func (rig *authorRig) mergedEarlier(t *testing.T, commits int) string {
	t.Helper()
	main := rig.github.Commit(t, "main", map[string]string{"earlier.txt": "the candidate's earlier work\n"}, "the candidate's earlier work, merged")
	var head string
	for i := range commits {
		head = rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": fmt.Sprintf("A's work %d\n", i)}, fmt.Sprintf("A's work %d", i))
	}
	rig.passed(t, "a", head)
	rig.implemented(t, "a", rig.candidate, "", main)
	rig.implemented(t, "a", rig.stepClaim(t, "a", claim.RoleImplementer), main, head)
	return main
}

// A candidate that ran no implementation of the attested work starts at once: c's join, the
// task_branch row run through the executor, applies its end, and the workflow's gate starts c's
// review with its own candidate, queues no authorship read and reads no commit list, and the run
// keeps the not_author decision. (The gate's own evidence for this decision is workflow's
// TestAnAttesterWithNoImplementationRunKeepsItsCandidateAndDecision.)
// One-site control in record/authorship.go (ScreenAuthorship):
// old: 	if !ranImplementation {
// new: 	if false {
// The start assertion fails with "a candidate with no implementation run waited for an authorship read".
func TestAnAttesterWithNoImplementationRunStartsWithoutAnAuthorshipRead(t *testing.T) {
	t.Parallel()
	rig := newAuthorRig(t, authorPlan...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "A's work\n"}, "A's work")
	rig.passed(t, "a", a)
	rig.implemented(t, "a", rig.stepClaim(t, "a", claim.RoleImplementer), "", a)
	rig.watch(t, nil)

	rig.run(t, "c")
	runs := rig.reviewRuns(t)
	if rows := rig.authorRows(t); len(rows) != 0 || len(runs) != 1 || runs[0].Claim != rig.candidate {
		t.Fatalf("a candidate with no implementation run waited for an authorship read: rows %+v, runs %+v", rows, runs)
	}
	if _, reads := rig.seen(); len(reads) != 0 {
		t.Fatalf("a candidate with no implementation run read the commit lists %v", reads)
	}
	if author := runs[0].Author; author == nil || author.Verdict != record.AuthorshipNotAuthor || author.Candidate != rig.candidate || author.DefaultCommit != "" {
		t.Fatalf("the candidate's run did not keep its not_author decision: %+v", author)
	}
}

// A candidate whose implementation range holds a judged commit authored the work: executing the
// row reads the judged head and every recorded implementation range from main's commit, and the
// workflow starts c's review on a fresh agent whose run keeps the author verdict about the
// candidate, with the default commit and the reason. The judged change holds the work of an input
// the judged task incorporated too, an implementing task it builds on, whose range is read beside
// its own.
// One-site control in outbox_step_author.go (compareAuthorship):
// old: 		answers[i] = record.AuthorshipAnswer{Commits: commits, AheadBy: comparison.AheadBy}
// new: 		answers[i] = record.AuthorshipAnswer{AheadBy: comparison.AheadBy}
// Each subtest fails with "the fresh run did not keep the author verdict about its candidate".
// One-site control in record/authorship.go (authorshipTasks), for "the work of an input a incorporated":
// old: 			tasks[needed] = true
// new: 			tasks[needed] = false
// The subtest fails with "c's start queued 0 authorship reads, want one".
func TestAnAuthorOfTheJudgedWorkIsReplacedByAFreshAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		plan []plannedTask
		// work makes the judged work and its runs, and answers the comparisons the read makes.
		work func(t *testing.T, rig *authorRig, main string) []string
	}{
		{name: "a's own work", plan: authorPlan, work: func(t *testing.T, rig *authorRig, main string) []string {
			a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "A's work\n"}, "A's work")
			rig.passed(t, "a", a)
			rig.implemented(t, "a", rig.candidate, main, a)
			return []string{compareOf(main, a), compareOf(main, a)}
		}},
		{name: "the work of an input a incorporated", plan: []plannedTask{{id: "a", needs: []string{"b"}}, {id: "b"},
			{id: "c", needs: []string{"a"}, stepType: stepplan.TypeReview}}, work: func(t *testing.T, rig *authorRig, main string) []string {
			b := rig.github.Commit(t, rig.branch(t, "b"), map[string]string{"b.txt": "B's work\n"}, "B's work")
			rig.branchAt(t, rig.branch(t, "a"), b)
			a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "A's work on B\n"}, "A's work on B")
			rig.passed(t, "b", b)
			rig.passed(t, "a", a)
			rig.implemented(t, "b", rig.candidate, main, b)
			rig.implemented(t, "a", rig.stepClaim(t, "a", claim.RoleImplementer), b, a)
			return []string{compareOf(b, a), compareOf(main, a), compareOf(main, b)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newAuthorRig(t, tc.plan...)
			main := rig.github.Head(t, "main")
			want := tc.work(t, rig, main)
			rig.run(t, "c")
			row, read := rig.authorRead(t)
			rig.watch(t, nil)

			rig.execute(t, row)
			run := rig.started(t)
			if author := run.Author; run.Claim == rig.candidate || author == nil || author.Verdict != record.AuthorshipAuthor ||
				author.Candidate != rig.candidate || author.Fence != read.Fence || author.DefaultCommit != main || author.Reason == "" {
				t.Fatalf("the fresh run did not keep the author verdict about its candidate %s: claim %s, decision %+v", rig.candidate, run.Claim, author)
			}
			_, reads := rig.seen()
			slices.Sort(reads)
			slices.Sort(want)
			if !slices.Equal(reads, want) {
				t.Fatalf("the authorship read compared %v, want the judged head and every implementation range %v", reads, want)
			}
		})
	}
}

// A step that runs again beside its task's merge judges the head the task's work stands at there
// (record.PlanTask.JoinedHead), beside the head its earlier pass proved: c, which stands at its
// merge, joined a at a's head, and a commit of the candidate's implementation run of a then moved
// c's own pull request's head. Executing the row the workflow's gate queues for c's step, under the
// fence the gate takes of the same snapshot (record.AuthorshipSnapshot, as workflow's
// readAuthorship takes it), compares that head with main's commit too, finds the candidate's commit
// in it, and applies the author verdict.
// One-site control in record/authorship.go (AuthorshipSnapshot):
// old: 	if row, ok := p.TaskOf(task); ok && row.State == TaskRunning && row.Place.Kind == PlaceMerge {
// new: 	if row, ok := p.TaskOf(task); ok && false {
// The check fails with "the read beside c's merge applied [...]: want one author verdict ...".
func TestAReadBesideTheMergeJudgesTheHeadTheTasksWorkStandsAt(t *testing.T) {
	t.Parallel()
	rig := newAuthorRig(t, authorPlan...)
	main := rig.github.Head(t, "main")
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "A's work\n"}, "A's work")
	rig.passed(t, "a", a)
	rig.implemented(t, "a", rig.stepClaim(t, "a", claim.RoleImplementer), "", a)
	rig.branchAt(t, rig.branch(t, "c"), a)
	fixed := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"fix.txt": "the candidate's fix\n"}, "the candidate's fix")
	rig.implemented(t, "a", rig.candidate, a, fixed)
	var read record.StepAuthor
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, 1, "c"),
			record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
			return err
		}
		if err := rig.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "c", fixed, map[string]string{"a": a}); err != nil {
			return err
		}
		stored, err := rig.records.Plan(ctx, tx, taskBranchIssue.Key, 1)
		if err != nil {
			return err
		}
		task, ok := stored.TaskOf("c")
		if !ok {
			return fmt.Errorf("the plan holds no task c")
		}
		starts, err := rig.records.RunStarts(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
		if err != nil {
			return err
		}
		runs, err := rig.records.AllRuns(ctx, tx, taskBranchIssue.Key)
		if err != nil {
			return err
		}
		rows, err := rig.records.Phases(ctx, tx, taskBranchIssue.Key)
		if err != nil {
			return err
		}
		_, ready, fence := record.AuthorshipSnapshot(stored, rows, runs, starts, "c", 1, task.JoinAttempt, rig.candidate)
		if !ready {
			return fmt.Errorf("the heads c's step judges at its merge are not ready")
		}
		read = record.StepAuthor{Generation: 1, Task: "c", Position: 1, Attempt: task.JoinAttempt, Candidate: rig.candidate, Fence: fence}
		return nil
	}); err != nil {
		t.Fatalf("stand c at its merge at %s and take its gate's snapshot: %v", fixed, err)
	}
	facts := &outboxFactHandler{}
	rig.runner.handlers = []intake.Handler{facts}
	rig.watch(t, nil)
	row := mustOutboxRow(t, taskBranchIssue.Key, read, time.Now())
	row.ID = 1

	rig.execute(t, row)
	applied := facts.facts()
	var fact intake.StepAuthorRead
	if len(applied) == 1 {
		fact, _ = applied[0].(intake.StepAuthorRead)
	}
	if fact.Verdict != record.AuthorshipAuthor || fact.Candidate != rig.candidate || fact.Fence != read.Fence || fact.DefaultCommit != main {
		t.Fatalf("the read beside c's merge applied %+v: want one author verdict about %s, read from main's commit %s under the gate's fence", applied, rig.candidate, main)
	}
	_, reads := rig.seen()
	want := []string{compareOf(main, a), compareOf(main, fixed), compareOf(main, a), compareOf(a, fixed)}
	slices.Sort(reads)
	slices.Sort(want)
	if !slices.Equal(reads, want) {
		t.Fatalf("the read beside c's merge compared %v, want the head c's work stands at, the head its pass proved and every implementation range %v", reads, want)
	}
}

// A task's first implementation run names no start commit, and its range is read from the same
// default-branch commit the judged change is: a range from it that holds a judged commit is the
// candidate's authorship, and a fresh agent starts; one whose commits main holds already holds none
// of the judged change, and the candidate starts. A run with no end commit decides nothing: the
// gate starts a fresh agent with no read queued and no commit list read.
// One-site control in outbox_step_author.go (compareAuthorship), for the first two subtests:
// old: 		if base == record.AuthorshipDefaultBase {
// new: 		if base == record.AuthorshipDefaultBase && !read.Own {
// Each fails with "execute the authorship read row ...: ... 404 ...", the comparison of an empty base.
// One-site control in record/authorship.go (ScreenAuthorship), for "it has no end commit":
// old: 		if run.EndCommit == "" {
// new: 		if false {
// The subtest fails with "a candidate run with no end commit waited for an authorship read".
func TestAFirstImplementationRunIsReadFromTheDefaultBranchsCommit(t *testing.T) {
	t.Parallel()
	t.Run("its range holds a judged commit", func(t *testing.T) {
		t.Parallel()
		rig := newAuthorRig(t, authorPlan...)
		main := rig.github.Head(t, "main")
		a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "A's work\n"}, "A's work")
		rig.passed(t, "a", a)
		rig.implemented(t, "a", rig.candidate, "", a)
		rig.run(t, "c")
		row, _ := rig.authorRead(t)
		rig.watch(t, nil)

		rig.execute(t, row)
		run := rig.started(t)
		if author := run.Author; run.Claim == rig.candidate || author == nil || author.Verdict != record.AuthorshipAuthor || author.DefaultCommit != main {
			t.Fatalf("a first implementation run whose range from main holds the judged commit kept its candidate: claim %s, decision %+v", run.Claim, author)
		}
		if _, reads := rig.seen(); !slices.Equal(reads, []string{compareOf(main, a), compareOf(main, a)}) {
			t.Fatalf("the authorship read compared %v, want the judged head and the run's range, each from main's commit %s", reads, main)
		}
	})
	t.Run("its commits are on the default branch already", func(t *testing.T) {
		t.Parallel()
		rig := newAuthorRig(t, authorPlan...)
		main := rig.mergedEarlier(t, 1)
		rig.run(t, "c")
		row, _ := rig.authorRead(t)
		rig.watch(t, nil)

		rig.execute(t, row)
		run := rig.started(t)
		if author := run.Author; run.Claim != rig.candidate || author == nil || author.Verdict != record.AuthorshipNotAuthor || author.DefaultCommit != main {
			t.Fatalf("a candidate whose first implementation run's commits main holds was replaced: claim %s, decision %+v", run.Claim, author)
		}
	})
	t.Run("it has no end commit", func(t *testing.T) {
		t.Parallel()
		rig := newAuthorRig(t, authorPlan...)
		a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "A's work\n"}, "A's work")
		rig.passed(t, "a", a)
		rig.implemented(t, "a", rig.candidate, "", "")
		rig.watch(t, nil)

		rig.run(t, "c")
		if rows := rig.authorRows(t); len(rows) != 0 {
			t.Fatalf("a candidate run with no end commit waited for an authorship read: %+v", rows)
		}
		if _, reads := rig.seen(); len(reads) != 0 {
			t.Fatalf("a candidate run with no end commit read the commit lists %v", reads)
		}
		run := rig.started(t)
		if author := run.Author; run.Claim == rig.candidate || author == nil || author.Verdict != record.AuthorshipUndecidable ||
			author.Candidate != rig.candidate || author.Reason == "" || author.DefaultCommit != "" {
			t.Fatalf("a candidate run with no end commit did not start a fresh agent with an undecidable decision: claim %s, decision %+v", run.Claim, author)
		}
	})
}

// A commit list shorter than GitHub's ahead_by is no whole answer: the read is undecidable at its
// first attempt, and a fresh agent starts, where the whole lists would have kept the candidate
// (mergedEarlier).
// One-site control in outbox_step_author.go (compareAuthorship):
// old: 		answers[i] = record.AuthorshipAnswer{Commits: commits, AheadBy: comparison.AheadBy}
// new: 		answers[i] = record.AuthorshipAnswer{Commits: commits, AheadBy: len(commits)}
// The run assertion fails with "a commit list shorter than ahead_by kept the candidate".
func TestATruncatedCommitListStartsAFreshAgent(t *testing.T) {
	t.Parallel()
	rig := newAuthorRig(t, authorPlan...)
	main := rig.mergedEarlier(t, 2)
	head := rig.task(t, "a").PassedHead
	rig.run(t, "c")
	row, _ := rig.authorRead(t)
	rig.watch(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !commitListRead(r) || r.URL.Path != compareOf(main, head) {
			return false
		}
		// GitHub's list stops short of its own count: a's earlier commit is left out.
		fmt.Fprintf(w, `{"ahead_by":2,"commits":[{"sha":%q}]}`, head)
		return true
	})

	rig.execute(t, row)
	run := rig.started(t)
	if author := run.Author; run.Claim == rig.candidate || author == nil || author.Verdict != record.AuthorshipUndecidable ||
		author.Candidate != rig.candidate || author.Reason == "" || author.DefaultCommit != main {
		t.Fatalf("a commit list shorter than ahead_by kept the candidate: claim %s, decision %+v", run.Claim, author)
	}
}

// failCommitLists answers each request for a comparison's commit list 500, as GitHub answers one it
// fails, and leaves every other request to the rig's fake.
func failCommitLists(w http.ResponseWriter, r *http.Request) bool {
	if !commitListRead(r) {
		return false
	}
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprint(w, `{"message":"Server Error"}`)
	return true
}

// A failed read of GitHub decides nothing below the bound: the row, run as a lane runs it (claim,
// execute, settle), fails, the outbox retries it on its backoff, and c waits with no run, each
// attempt making its one read again. The last attempt's failed read is the answer, undecidable, and
// a fresh agent starts where whole lists would have kept the candidate (mergedEarlier); no empty
// list stands in for the failed one at any attempt.
// One-site control in outbox_step_author.go (stepAuthor):
// old: 			if failed != nil && attempt < authorshipReadAttempts {
// new: 			if failed != nil {
// The end assertion fails with "the last attempt's failed read left c waiting rather than starting a fresh agent".
// One-site control in outbox_step_author.go (compareAuthorship):
// old: 			return defaultCommit, answers, failed(i, fmt.Errorf("compare %s with %s on %s: %w", read.Head, base, repo, err))
// new: 			continue
// The attempt assertion fails with "attempt 1 of 7 decided c's start rather than reading GitHub again".
func TestAFailedAuthorshipReadRetriesUpToItsBoundThenStartsAFreshAgent(t *testing.T) {
	t.Parallel()
	rig := newAuthorRig(t, authorPlan...)
	main := rig.mergedEarlier(t, 1)
	rig.run(t, "c")
	rig.authorRead(t)
	rig.watch(t, failCommitLists)
	clock := time.Now()
	rig.runner.now = func() time.Time { return clock }

	for attempt := 1; attempt <= authorshipReadAttempts; attempt++ {
		clock = clock.Add(record.RetryBackoffMost + time.Second)
		due, err := rig.runner.listDue(t.Context(), taskBranchIssue.Key, []record.OutboxKind{record.OutboxKindStepAuthor}, clock)
		if err != nil || len(due) != 1 {
			t.Fatalf("attempt %d found the due authorship reads %+v, %v; want the one row", attempt, due, err)
		}
		if err := rig.runner.runRow(t.Context(), due[0]); err != nil {
			t.Fatalf("run attempt %d of the authorship read: %v", attempt, err)
		}
		if attempt < authorshipReadAttempts {
			rows := rig.authorRows(t)
			if task := rig.task(t, "c"); len(rows) != 1 || rows[0].Attempts != attempt || task.StepWait != record.StepWaitAuthor || len(rig.reviewRuns(t)) != 0 {
				t.Fatalf("attempt %d of %d decided c's start rather than reading GitHub again: rows %+v, task %+v, runs %+v",
					attempt, authorshipReadAttempts, rows, task, rig.reviewRuns(t))
			}
		}
		if _, reads := rig.seen(); len(reads) != attempt {
			t.Fatalf("after attempt %d GitHub was asked for %d commit lists, want one an attempt: %v", attempt, len(reads), reads)
		}
	}
	if rows, runs := rig.authorRows(t), rig.reviewRuns(t); len(rows) != 0 || len(runs) != 1 {
		t.Fatalf("the last attempt's failed read left c waiting rather than starting a fresh agent: rows %+v, runs %+v", rows, runs)
	}
	run := rig.started(t)
	if author := run.Author; run.Claim == rig.candidate || author == nil || author.Verdict != record.AuthorshipUndecidable ||
		author.Candidate != rig.candidate || author.Reason == "" || author.DefaultCommit != main {
		t.Fatalf("the last attempt's failed read did not start a fresh agent with an undecidable decision: claim %s, decision %+v", run.Claim, author)
	}
}

// A daemon's stop that cuts the last attempt's read short applies no decision: the stop cancels
// the row's context, the read fails, and the apply fails with it, so c still waits with no run and
// the row is left to read again.
// One-site control in outbox_step_author.go (stepAuthor):
// old: 	applied, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("step-author:%s:%d", row.Issue, row.ID), fact, r.handlers...)
// new: 	applied, err := intake.ApplyFact(context.WithoutCancel(ctx), r.pool, "outbox", fmt.Sprintf("step-author:%s:%d", row.Issue, row.ID), fact, r.handlers...)
// The assertion fails with "a stopped daemon applied an authorship decision".
func TestAStoppedDaemonAppliesNoAuthorshipDecision(t *testing.T) {
	t.Parallel()
	rig := newAuthorRig(t, authorPlan...)
	rig.mergedEarlier(t, 1)
	rig.run(t, "c")
	row, _ := rig.authorRead(t)
	row.Attempts = authorshipReadAttempts - 1
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	rig.watch(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !commitListRead(r) {
			return false
		}
		stop()
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	})

	err := rig.runner.execute(ctx, row)
	if task, runs := rig.task(t, "c"), rig.reviewRuns(t); err == nil || task.StepWait != record.StepWaitAuthor || task.AuthorDecision != nil || len(runs) != 0 {
		t.Fatalf("a stopped daemon applied an authorship decision: error %v, task %+v, runs %+v", err, task, runs)
	}
}

// Every comparison from the default branch compares from the one commit its first read gave, though
// main moves on right after that read, and the run records that commit.
// One-site control in outbox_step_author.go (compareAuthorship):
// old: 			base = defaultCommit
// new: 			base = issue.DefaultBranch
// The comparison assertion fails with "the comparisons ... did not all compare from main's first commit".
func TestEveryComparisonFromTheDefaultBranchUsesItsFirstCommit(t *testing.T) {
	t.Parallel()
	rig := newAuthorRig(t, authorPlan...)
	main := rig.github.Head(t, "main")
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "A's work\n"}, "A's work")
	rig.passed(t, "a", a)
	rig.implemented(t, "a", rig.candidate, "", a)
	rig.run(t, "c")
	row, _ := rig.authorRead(t)
	var moved atomic.Bool
	rig.watch(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/git/ref/heads/main" || !moved.CompareAndSwap(false, true) {
			return false
		}
		rig.github.Handler(w, r)
		rig.github.Commit(t, "main", map[string]string{"later.txt": "a later merge\n"}, "a later merge to main")
		return true
	})

	rig.execute(t, row)
	if now := rig.github.Head(t, "main"); !moved.Load() || now == main {
		t.Fatalf("main did not move after its first read: read %t, head %s", moved.Load(), now)
	}
	if _, reads := rig.seen(); !slices.Equal(reads, []string{compareOf(main, a), compareOf(main, a)}) {
		t.Fatalf("the comparisons %v did not all compare from main's first commit %s", reads, main)
	}
	if author := rig.started(t).Author; author == nil || author.Verdict != record.AuthorshipAuthor || author.DefaultCommit != main {
		t.Fatalf("the run did not record main's first commit %s as the commit its reads compared from: %+v", main, author)
	}
}

// A read the store moved past starts nobody: where c's judged heads, the runs of the work it judges
// or its place's count of starts changed after the row was queued, the row reads nothing of GitHub
// and applies its read for the workflow, which leaves c waiting with no new run and queues the read
// of the current fence for the same candidate.
// One-site control in outbox_step_author.go (stepAuthor):
// old: 	current := ready && fence == payload.Fence
// new: 	current := ready
// Each subtest fails with "the stale authorship read made GitHub requests".
func TestAStaleAuthorshipReadStartsNobodyAndTheCurrentReadIsQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, rig *authorRig, a string)
	}{
		{name: "changed heads", change: func(t *testing.T, rig *authorRig, a string) {
			later := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"later.txt": "A's later work\n"}, "A's later work")
			joined := rig.task(t, "c").JoinedHead
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return rig.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "c", joined, map[string]string{"a": a, "work:a": later})
			}); err != nil {
				t.Fatalf("change c's judged heads: %v", err)
			}
		}},
		{name: "run history", change: func(t *testing.T, rig *authorRig, a string) {
			rig.implemented(t, "a", rig.stepClaim(t, "a", claim.RoleImplementer), a, a)
		}},
		{name: "start count", change: func(t *testing.T, rig *authorRig, _ string) {
			rig.ran(t, "c", rig.candidate, stepplan.TypeReview, "reviewer", "", "")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newAuthorRig(t, authorPlan...)
			main := rig.github.Head(t, "main")
			a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "A's work\n"}, "A's work")
			rig.passed(t, "a", a)
			rig.implemented(t, "a", rig.candidate, main, a)
			rig.run(t, "c")
			row, read := rig.authorRead(t)
			tc.change(t, rig, a)
			before := rig.reviewRuns(t)
			rig.watch(t, nil)

			rig.execute(t, row)
			if requests, _ := rig.seen(); len(requests) != 0 {
				t.Fatalf("the stale authorship read made GitHub requests %v", requests)
			}
			if task, runs := rig.task(t, "c"), rig.reviewRuns(t); task.StepWait != record.StepWaitAuthor || len(runs) != len(before) {
				t.Fatalf("the stale authorship read started c's review: task %+v, runs %+v", task, runs)
			}
			var queued []record.StepAuthor
			for _, held := range rig.authorRows(t) {
				if payload := payloadOf(t, held); held.ID != row.ID && payload.Fence != read.Fence && payload.Candidate == read.Candidate {
					queued = append(queued, payload)
				}
			}
			if len(queued) != 1 {
				t.Fatalf("the workflow queued %+v after the stale read, want the one read of the current fence", queued)
			}
		})
	}
}

// A completed read delivered again starts c's review once: the same row run again after its finish
// was lost, and a second row of the same read, each read nothing of GitHub and leave the one run,
// its decision and c's wait as the first delivery left them.
// One-site control in authorship.go of internal/workflow (stepAuthorRead):
// old: 	if !ok || task.State != record.TaskRunning || task.StepWait != record.StepWaitAuthor || task.JoinAttempt != fact.Attempt ||
// new: 	if !ok || task.State != record.TaskRunning || false || task.JoinAttempt != fact.Attempt ||
// The second row's assertion fails with "a second delivery of the completed authorship read started or held c's review again".
func TestADuplicateDeliveryOfACompletedAuthorshipReadStartsOnce(t *testing.T) {
	t.Parallel()
	rig := newAuthorRig(t, authorPlan...)
	main := rig.github.Head(t, "main")
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "A's work\n"}, "A's work")
	rig.passed(t, "a", a)
	rig.implemented(t, "a", rig.candidate, main, a)
	rig.run(t, "c")
	row, read := rig.authorRead(t)
	rig.watch(t, nil)
	rig.execute(t, row)
	first := rig.started(t)
	if first.Author == nil || first.Author.Verdict != record.AuthorshipAuthor || first.Claim == rig.candidate {
		t.Fatalf("the first delivery did not start a fresh agent on the author verdict: claim %s, decision %+v", first.Claim, first.Author)
	}
	asked, _ := rig.seen()

	copied, err := record.NewOutboxRow(taskBranchIssue.Key, read, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	enqueueOutbox(t, rig.pool, rig.records, copied)
	rows := rig.authorRows(t)
	if len(rows) != 2 || rows[0].ID != row.ID {
		t.Fatalf("the outbox holds the authorship reads %+v, want the first and its copy", rows)
	}
	for _, again := range []struct {
		name string
		row  record.OutboxRow
	}{{"the same row run again", row}, {"a second row of the same read", rows[1]}} {
		rig.execute(t, again.row)
		runs := rig.reviewRuns(t)
		task := rig.task(t, "c")
		requests, _ := rig.seen()
		if len(runs) != 1 || runs[0].Ref != first.Ref || runs[0].Author == nil || *runs[0].Author != *first.Author || task.StepWait != record.StepWaitNone ||
			task.AuthorDecision != nil || len(rig.authorRows(t)) != 2 || len(requests) != len(asked) {
			t.Fatalf("%s: a second delivery of the completed authorship read started or held c's review again: runs %+v, task %+v, requests %v",
				again.name, runs, task, requests)
		}
	}
}
