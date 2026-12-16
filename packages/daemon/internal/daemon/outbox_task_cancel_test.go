package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// cancelWorkID is the opaque work id the tests' task_cancel rows carry: a random version 4 uuid.
const cancelWorkID = "6f1c2a4e-8b3d-4c7e-9a2f-1d5e6b7c8a90"

// cancelReason is the defect's text the core cancelled the task with.
const cancelReason = "task join of LEGION-208 failed at its head, and every task it reads is on main."

// tagFake serves the calls of GitHub's REST API that create, read and update a tag, over the real
// bare repository of a githubtest.GitRepo, as GitHub answers them: a create of refs/tags/<name> at a
// commit (POST /git/refs: 201, or 422 "Reference already exists" with the tag left where it was), a
// read of one tag (GET /git/ref/tags/<name>: the commit it names, or 404), and an update of one
// (PATCH /git/refs/tags/<name>: moved only with force, else 422). It leaves every other request,
// a create of a branch among them, to the next handler. failCreate and lieAt script a GitHub that
// fails a create, or that answers 201 to one and writes the tag at another commit.
type tagFake struct {
	t   *testing.T
	dir string
	env []string
	mu  sync.Mutex
	// failCreate, where not 0, is the status every create of a tag is answered with, nothing written.
	failCreate int
	// lieAt, where set, is the commit each create of a tag writes the tag at, answered 201 whatever
	// commit the create names.
	lieAt string
	// creates and updates are the tags each create and each update named, in order.
	creates, updates []string
}

const tagFakePrefix = "/repos/acme/widgets"

func (f *tagFake) handle(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == tagFakePrefix+"/git/refs":
		body, err := io.ReadAll(r.Body)
		if err != nil {
			f.t.Errorf("read a create of a ref: %v", err)
		}
		var create struct{ Ref, SHA string }
		if json.Unmarshal(body, &create) != nil || !strings.HasPrefix(create.Ref, "refs/tags/") {
			r.Body = io.NopCloser(bytes.NewReader(body))
			return false
		}
		f.create(w, create.Ref, create.SHA)
	case r.Method == http.MethodGet && strings.HasPrefix(path, tagFakePrefix+"/git/ref/tags/"):
		f.read(w, "refs/tags/"+strings.TrimPrefix(path, tagFakePrefix+"/git/ref/tags/"))
	case r.Method == http.MethodPatch && strings.HasPrefix(path, tagFakePrefix+"/git/refs/tags/"):
		var update struct {
			SHA   string
			Force bool
		}
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			f.t.Errorf("read an update of a tag: %v", err)
		}
		f.update(w, "refs/tags/"+strings.TrimPrefix(path, tagFakePrefix+"/git/refs/tags/"), update.SHA, update.Force)
	default:
		return false
	}
	return true
}

func (f *tagFake) create(w http.ResponseWriter, ref, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, ref)
	if f.failCreate != 0 {
		answerJSON(w, f.failCreate, map[string]string{"message": "Server Error"})
		return
	}
	if f.commitOf(ref) != "" {
		answerJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Reference already exists"})
		return
	}
	at := sha
	if f.lieAt != "" {
		at = f.lieAt
	}
	f.git("update-ref", "--end-of-options", ref, at, strings.Repeat("0", 40))
	answerJSON(w, http.StatusCreated, map[string]any{"ref": ref, "object": map[string]string{"sha": sha, "type": "commit"}})
}

func (f *tagFake) read(w http.ResponseWriter, ref string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at := f.commitOf(ref)
	if at == "" {
		answerJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	answerJSON(w, http.StatusOK, map[string]any{"ref": ref, "object": map[string]string{"sha": at, "type": "commit"}})
}

func (f *tagFake) update(w http.ResponseWriter, ref, sha string, force bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, ref)
	if f.commitOf(ref) == "" {
		answerJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Reference does not exist"})
		return
	}
	if !force {
		answerJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Update is not a fast forward"})
		return
	}
	f.git("update-ref", "--end-of-options", ref, sha)
	answerJSON(w, http.StatusOK, map[string]any{"ref": ref, "object": map[string]string{"sha": sha, "type": "commit"}})
}

// commitOf is the commit ref names in the repository, "" for none.
func (f *tagFake) commitOf(ref string) string {
	command := exec.Command("git", "rev-parse", "--verify", "--quiet", "--end-of-options", ref)
	command.Dir, command.Env = f.dir, f.env
	out, err := command.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (f *tagFake) git(args ...string) {
	command := exec.Command("git", args...)
	command.Dir, command.Env = f.dir, f.env
	if out, err := command.CombinedOutput(); err != nil {
		f.t.Errorf("git %v in the fake's repository: %v: %s", args, err, out)
	}
}

// tagged is what the fake answered so far: the tags created and the tags updated.
func (f *tagFake) tagged() (creates, updates []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.creates...), append([]string(nil), f.updates...)
}

func answerJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// archiveRig is the executor of task_cancel rows against a fake GitHub whose refs are a real bare
// repository's, with the plan of taskBranchIssue stored: one task, join, whose one step is a review,
// passed at that step with a passed head and a joined head, as the record holds an integration
// task the core cancels before the cancellation commits. head is the task's head in the
// repository, other a commit of main that is not it.
type archiveRig struct {
	pool        *store.Pool
	records     *record.Postgres
	github      *githubtest.GitRepo
	tags        *tagFake
	runner      *outbox
	head, other string
}

func newArchiveRig(t *testing.T) *archiveRig {
	t.Helper()
	ctx := context.Background()
	rig := &archiveRig{pool: isolatedOutboxPool(t), records: record.NewStore(), github: githubtest.GitRepository(t, "acme", "widgets", "main")}
	rig.head = rig.github.Commit(t, "legion/LEGION-208.join", map[string]string{"join.txt": "the joined work\n"}, "Join the work")
	rig.other = rig.github.Commit(t, "main", map[string]string{"main.txt": "later work on main\n"}, "Later work on main")
	rig.tags = &tagFake{t: t, dir: rig.github.Dir(), env: fixtureenv.Isolated(filepath.Join(t.TempDir(), "home"))}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if rig.tags.handle(w, r) || rig.github.Handler(w, r) {
			return
		}
		githubtest.Unexpected(t, w, r)
	}})
	rig.runner = &outbox{log: quietLogger(), pool: rig.pool, dispatchProject: "LEGION", records: rig.records, tokens: roleTokens{},
		project: "legion", githubAPI: api, now: time.Now}
	// The issue stands at the review its one task runs, the place the seed puts it, and then the
	// task is written passed there with its heads, as the core's head_failed finds it.
	issue := taskBranchIssue
	issue.Phase = phase.Reviewing
	v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	rows, steps := plannedRows(1, []plannedTask{{id: "join", stepType: stepplan.TypeReview}})
	steps = record.NameAgents(nil, nil, nil, steps)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.PutPlan(ctx, tx, v, rows, steps)
	}); err != nil {
		t.Fatalf("store the plan of %s: %v", issue.Key, err)
	}
	putOutboxIssue(t, rig.pool, rig.records, issue)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "join"),
			record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update plan_tasks set passed_head = $3, joined_head = $3 where issue = $1 and generation = $2 and task = 'join'`,
			issue.Key, int64(issue.Generation), rig.head)
		return err
	}); err != nil {
		t.Fatalf("stand task join of %s passed: %v", issue.Key, err)
	}
	return rig
}

// payload is the task_cancel row the core's cancel_task of task join queues, at the task's head.
func (rig *archiveRig) payload() record.TaskCancel {
	return record.TaskCancel{Generation: taskBranchIssue.Generation, Task: "join", WorkID: cancelWorkID, Repository: "acme/widgets",
		Head: rig.head, Reason: cancelReason}
}

// tag is the archival tag of the task's head.
func (rig *archiveRig) tag() string {
	return record.ArchivalTag(cancelWorkID, rig.head)
}

// queued enqueues the task_cancel row and leases it, due now, as a lane does.
func (rig *archiveRig) queued(t *testing.T) record.OutboxRow {
	t.Helper()
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, taskBranchIssue.Key, rig.payload(), time.Now().UTC()))
	return claimDueOutboxRow(t, rig.pool, rig.records, time.Now().UTC())
}

// run executes row once, as a lane does, settles it, and answers what the executor answered.
func (rig *archiveRig) run(row record.OutboxRow) error {
	err := rig.runner.execute(context.Background(), row)
	rig.runner.settle(context.Background(), row, err)
	return err
}

// tagAt is the commit the repository's tag ref names, "" for none.
func (rig *archiveRig) tagAt(ref string) string {
	rig.tags.mu.Lock()
	defer rig.tags.mu.Unlock()
	return rig.tags.commitOf(ref)
}

// tagged writes ref in the repository at commit, as a tag another pusher left.
func (rig *archiveRig) tagged(ref, commit string) {
	rig.tags.mu.Lock()
	defer rig.tags.mu.Unlock()
	rig.tags.git("update-ref", "--end-of-options", ref, commit)
}

// task is the stored row of task join, with its disposition, nil for none.
func (rig *archiveRig) task(t *testing.T) (record.PlanTask, *record.TaskDisposition) {
	t.Helper()
	var task record.PlanTask
	var disposition *record.TaskDisposition
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := rig.records.Plan(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation)
		if err != nil {
			return err
		}
		task, _ = stored.TaskOf("join")
		disposition, err = rig.records.TaskDisposition(ctx, tx, taskBranchIssue.Key, taskBranchIssue.Generation, "join")
		return err
	}); err != nil {
		t.Fatalf("read task join: %v", err)
	}
	return task, disposition
}

// requireUncancelled fails the test unless task join is still passed with its heads, and holds no
// disposition.
func (rig *archiveRig) requireUncancelled(t *testing.T, what string) {
	t.Helper()
	task, disposition := rig.task(t)
	if task.State != record.TaskPassed || task.PassedHead != rig.head || disposition != nil {
		t.Fatalf("task join after %s = %+v with the disposition %+v, want it passed at %s with none", what, task, disposition, rig.head)
	}
}

// requireRetried fails the test unless the row is still queued, its attempt counted, with an error
// that holds reason.
func (rig *archiveRig) requireRetried(t *testing.T, reason string) {
	t.Helper()
	var attempts int
	var lastError string
	if err := rig.pool.QueryRow(context.Background(), `select attempts, last_error from outbox where kind = $1`,
		string(record.OutboxKindTaskCancel)).Scan(&attempts, &lastError); err != nil {
		t.Fatalf("read the task_cancel row after its failed run: %v; want it still queued", err)
	}
	if attempts != 1 || !strings.Contains(lastError, reason) {
		t.Fatalf("the task_cancel row after its failed run holds attempts %d and the error %q, want 1 and an error naming %q", attempts, lastError, reason)
	}
}

// (a) A task_cancel row pushes the archival tag refs/tags/legion-cancelled/<work id>/<head> at the
// task's head with the implement App's credential, reads the tag back from the repository, and only
// then commits the cancellation: the disposition holds the repository, the head, the tag and the
// defect's text, and the task reads cancelled (R16, INFRA-3570). A tag already at that head is
// reused. The control is a GitHub that answers the create and leaves the tag at another commit: the
// read back finds that the tag does not reach the head, and the task stays uncancelled.
func TestATaskCancelRowKeepsTheHeadUnderItsArchivalTagThenCancelsTheTask(t *testing.T) {
	t.Parallel()
	requireCancelled := func(t *testing.T, rig *archiveRig) {
		t.Helper()
		if at := rig.tagAt(rig.tag()); at != rig.head {
			t.Fatalf("the repository's %s names %q, want the head %s", rig.tag(), at, rig.head)
		}
		task, disposition := rig.task(t)
		if task.State != record.TaskCancelled || task.PassedHead != "" || task.JoinedHead != "" {
			t.Fatalf("task join after the row = %+v, want it cancelled with its heads cleared", task)
		}
		if disposition == nil || disposition.Repository != "acme/widgets" || disposition.Head != rig.head || disposition.Tag != rig.tag() ||
			disposition.Reason != cancelReason || disposition.WorkID != cancelWorkID {
			t.Fatalf("the disposition of task join = %+v, want acme/widgets, the head %s, the tag %s and the defect's text", disposition, rig.head, rig.tag())
		}
	}
	t.Run("the tag is pushed at the head, read back, and the task cancelled", func(t *testing.T) {
		t.Parallel()
		rig := newArchiveRig(t)
		if err := rig.run(rig.queued(t)); err != nil {
			t.Fatalf("run the task_cancel row: %v", err)
		}
		requireCancelled(t, rig)
		if creates, updates := rig.tags.tagged(); len(creates) != 1 || creates[0] != rig.tag() || len(updates) != 0 {
			t.Fatalf("the row created %v and updated %v, want the one create of %s and no update", creates, updates, rig.tag())
		}
		if n := outboxRowsOfKindAnywhere(t, rig.pool, record.OutboxKindTaskCancel); n != 0 {
			t.Fatalf("task_cancel rows after the row's run = %d, want it finished", n)
		}
	})
	t.Run("a tag already at the head is reused", func(t *testing.T) {
		t.Parallel()
		rig := newArchiveRig(t)
		rig.tagged(rig.tag(), rig.head)
		if err := rig.run(rig.queued(t)); err != nil {
			t.Fatalf("run the task_cancel row over a tag at the head: %v", err)
		}
		requireCancelled(t, rig)
	})
	t.Run("a remote tag that does not reach the head cancels nothing", func(t *testing.T) {
		t.Parallel()
		rig := newArchiveRig(t)
		rig.tags.lieAt = rig.other
		err := rig.run(rig.queued(t))
		if err == nil || !strings.Contains(err.Error(), "does not reach") {
			t.Fatalf("run the task_cancel row against a tag left at another commit = %v, want a refusal that the tag does not reach the head", err)
		}
		rig.requireUncancelled(t, "a tag that does not reach its head")
		rig.requireRetried(t, "does not reach")
	})
	t.Run("a task that moved on is left as it stands and gets no tag", func(t *testing.T) {
		t.Parallel()
		rig := newArchiveRig(t)
		if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update plan_tasks set state = 'done' where issue = $1 and task = 'join'`, taskBranchIssue.Key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := rig.run(rig.queued(t)); err != nil {
			t.Fatalf("run the task_cancel row of a done task: %v", err)
		}
		if creates, _ := rig.tags.tagged(); len(creates) != 0 || rig.tagAt(rig.tag()) != "" {
			t.Fatalf("the row of a done task created %v, want no tag", creates)
		}
		if task, disposition := rig.task(t); task.State != record.TaskDone || disposition != nil {
			t.Fatalf("the done task after the row = %+v with %+v, want it done with no disposition", task, disposition)
		}
	})
}

// (b) A tag of the archival tag's name at another commit is refused, never overwritten (R16): the
// tag stays where it was, no update is sent, the task stays uncancelled, and the row records why
// and runs again on its backoff. The control is the same row over no tag, which cancels the task
// (TestATaskCancelRowKeepsTheHeadUnderItsArchivalTagThenCancelsTheTask).
func TestATaskCancelRowRefusesAConflictingTag(t *testing.T) {
	t.Parallel()
	rig := newArchiveRig(t)
	rig.tagged(rig.tag(), rig.other)
	err := rig.run(rig.queued(t))
	if err == nil || !strings.Contains(err.Error(), "never overwritten") {
		t.Fatalf("run the task_cancel row over a tag at another commit = %v, want the conflict refused", err)
	}
	if at := rig.tagAt(rig.tag()); at != rig.other {
		t.Fatalf("the repository's %s after the refusal names %q, want the other commit %s it held", rig.tag(), at, rig.other)
	}
	if _, updates := rig.tags.tagged(); len(updates) != 0 {
		t.Fatalf("the row updated %v, want no update of a tag", updates)
	}
	rig.requireUncancelled(t, "a conflicting tag")
	rig.requireRetried(t, "never overwritten")
}

// (c) A push GitHub fails leaves the task uncancelled with no disposition, and the row records why
// and runs again on its backoff: no cancellation commits before the push's result. The control is
// the same row against a GitHub that takes the push
// (TestATaskCancelRowKeepsTheHeadUnderItsArchivalTagThenCancelsTheTask).
func TestATaskCancelRowWhosePushFailsLeavesTheTaskUncancelled(t *testing.T) {
	t.Parallel()
	rig := newArchiveRig(t)
	rig.tags.failCreate = http.StatusInternalServerError
	err := rig.run(rig.queued(t))
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("run the task_cancel row against a GitHub that fails the push = %v, want the failure", err)
	}
	if at := rig.tagAt(rig.tag()); at != "" {
		t.Fatalf("the repository's %s after the failed push names %q, want none", rig.tag(), at)
	}
	rig.requireUncancelled(t, "a failed push")
	rig.requireRetried(t, "500")
}
