package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An implementation run enters on a branch prepared by its agent, not by an outbox row.
func (r *taskBranchRig) seedImplementationRun(t *testing.T, id, base string) record.Run {
	t.Helper()
	issue := taskBranchIssue
	branch := r.branch(t, id)
	fixturegit.Isolated(t, t.TempDir()).Run(r.github.Dir(), "git", "branch", branch, base)
	var run record.Run
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		task, ok := stored.TaskOf(id)
		if !ok {
			return fmt.Errorf("the plan holds no task %s", id)
		}
		step, ok := record.StepAt(stored.Steps[id], task.Place)
		if !ok || step.Type != stepplan.TypeImplementation {
			return fmt.Errorf("task %s is not at an implementation step", id)
		}
		token, err := record.StepRunClaim("legion", issue.Key, claim.RoleImplementer, step, true)
		if err != nil {
			return err
		}
		at, text := time.Now(), "Implement task "+id+"."
		run, err = r.records.StartRun(ctx, tx, task.ID, task.Place, record.RunStart{
			Claim: token, StartedAt: at, Entry: record.RunEntry{Entry: 1, Task: text, Given: text},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(issue.Key, issue.Generation, ref.Place(), ref.Starts()),
					Task: id, Step: task.Place.Position, Kind: task.Place.Kind, Role: step.Role, Type: string(step.Type),
					Agent: string(token), Generation: issue.Generation, StartedAt: &at}
			},
		})
		return err
	}); err != nil {
		t.Fatalf("seed the implementation run of task %s on %s: %v", id, branch, err)
	}
	return run
}

func TestAttestingJoinUsesThePassedCommitNotAMovingBranch(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}, stepType: stepplan.TypeReview})
	old := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "passed\n"}, "A's passed implementation")
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now(), true); err != nil {
			return err
		}
		if err := r.records.MoveTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
			return err
		}
		if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", old); err != nil {
			return err
		}
		return r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "a", old, nil)
	}); err != nil {
		t.Fatal(err)
	}
	newer := r.github.Commit(t, r.branch(t, "a"), map[string]string{"not-passed.txt": "not in the read\n"}, "an unpassed later push")
	r.run(t, "c")
	joined := r.github.Head(t, r.branch(t, "c"))
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(r.github.Dir(), "git", "merge-base", "--is-ancestor", old, joined)
	if _, err := git.Try(r.github.Dir(), "git", "merge-base", "--is-ancestor", newer, joined); err == nil {
		t.Fatal("the attester joined the moving branch rather than the recorded passed SHA")
	}
	if c := r.task(t, "c"); c.JoinedHead != joined || c.JoinedInputs["a"] != old || c.StepWait != record.StepWaitNone {
		t.Fatalf("the trusted join snapshot was not persisted: %+v", c)
	}
}

// A join whose resulting head lacks an input fails naming that input and the head it was joined
// from. C needs B, a review of A, so C's inputs are B and A at their passed heads; the join merges
// B alone, whose branch holds A's first pass and not its second.
func TestAJoinWhoseHeadLacksAnInputNamesIt(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b", needs: []string{"a"}, stepType: stepplan.TypeReview},
		plannedTask{id: "c", needs: []string{"b"}, stepType: stepplan.TypeTesting})
	first := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "first pass\n"}, "A's first pass")
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(r.github.Dir(), "git", "branch", r.branch(t, "b"), first)
	reviewed := r.github.Commit(t, r.branch(t, "b"), map[string]string{"review.txt": "B's read of A's first pass\n"}, "B")
	second := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "second pass\n"}, "A's second pass")
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now(), true); err != nil {
			return err
		}
		for _, task := range []struct {
			id, head string
			inputs   map[string]string
		}{{"a", second, nil}, {"b", reviewed, map[string]string{"a": first}}} {
			if err := r.records.MoveTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, task.id), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
				return err
			}
			if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, task.id, task.head); err != nil {
				return err
			}
			if err := r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, task.id, task.head, task.inputs); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	err := r.attempt("c")
	if want := "its resulting head does not contain every input: inputs not contained: a=" + second; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("the join of C = %v, want a refusal that ends %q", err, want)
	}
}

func TestAnEarlyDependentWhoseHeadLacksItsInputsAttestationHeadReturnsToItsImplementation(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}, stepType: stepplan.TypeReview},
		plannedTask{id: "d", needs: []string{"a"}}, plannedTask{id: "e", needs: []string{"c", "d"}, stepType: stepplan.TypeReview})
	git := fixturegit.Isolated(t, t.TempDir())
	a := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "implementation\n"}, "A")
	git.Run(r.github.Dir(), "git", "branch", r.branch(t, "c"), a)
	attested := r.github.Commit(t, r.branch(t, "c"), map[string]string{"review.txt": "the attester's commit\n"}, "A attested with C's work")
	passed := r.seedImplementationRun(t, "d", a)
	d := r.github.Commit(t, r.branch(t, "d"), map[string]string{"d.txt": "the dependent's own work\n"}, "D started early")
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now(), true); err != nil {
			return err
		}
		for _, task := range []struct {
			id, head string
			state    record.TaskState
		}{{"a", a, record.TaskDone}, {"c", attested, record.TaskDone}, {"d", d, record.TaskPassed}} {
			if err := r.records.MoveTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, task.id), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, task.state); err != nil {
				return err
			}
			if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, task.id, task.head); err != nil {
				return err
			}
			var inputs map[string]string
			if task.id != "a" {
				inputs = map[string]string{"a": a, "work:a": a}
			}
			if err := r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, task.id, task.head, inputs); err != nil {
				return err
			}
		}
		if err := r.records.HoldTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, "e"), record.HoldEscalated); err != nil {
			return err
		}
		for _, evidence := range []record.Attestation{
			{Task: "a", Attester: "c", SourceHead: a, ReadHead: attested},
			{Task: "a", Attester: "e", SourceHead: a, ReadHead: d},
			{Task: "d", Attester: "e", SourceHead: d, ReadHead: d},
		} {
			evidence.Issue, evidence.Generation, evidence.Position, evidence.Entry, evidence.Attempt, evidence.Verdict = taskBranchIssue.Key, 1, 1, 1, 1, "pass"
			if err := r.records.PutAttestation(ctx, tx, evidence); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	row, err := record.NewOutboxRow(taskBranchIssue.Key, record.TaskAttestationRead{Generation: 1, Task: "d", Attempt: r.task(t, "d").JoinAttempt,
		AttestationPosition: 1, AttestationEntry: passed.Entry.Entry}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	row.ID = 9001
	// Moving the branch is not a step pass. E's read still attests D at its old own-pass head, and the
	// ancestry read reads D's joined head, the head of its last own pass, whatever the branch holds:
	// the merge of C's branch is a join of another task's work, no merge of main, so it carries nothing.
	tree := git.Run(r.github.Dir(), "git", "merge-tree", "--write-tree", d, attested)
	merged := git.Run(r.github.Dir(), "git", "commit-tree", tree, "-p", d, "-p", attested, "-m", "include the attested input")
	git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+r.branch(t, "d"), merged, d)
	control := os.Getenv("C1_ATTESTATION_HEAD_CONTROL")
	if control != "" && control != "promote-unpassed" {
		t.Fatalf("unknown C1_ATTESTATION_HEAD_CONTROL %q", control)
	}
	if control == "promote-unpassed" {
		// The old read-only result promoted joined_head without a new own-step pass.
		// Reproduce that state change, leaving passed_head and E's old evidence untouched.
		inputs := r.task(t, "d").JoinedInputs
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "d", merged, inputs)
		}); err != nil {
			t.Fatal(err)
		}
	}
	err = r.runner.execute(ctx, row)
	task := r.task(t, "d")
	if task.State == record.TaskDone || task.JoinedHead != d || task.PassedHead != d {
		t.Fatalf("an unpassed branch head became done using old own-step or attester evidence: %+v", task)
	}
	git.Run(r.github.Dir(), "git", "merge-base", "--is-ancestor", d, merged)
	git.Run(r.github.Dir(), "git", "merge-base", "--is-ancestor", attested, merged)

	// At D's own-pass head the read finds that head lacks C's attestation of A, at the head C read.
	// The head cannot change, so D goes back to its implementation step, whose start names that head.
	if want := "inputs not contained: attestation:a:c:1=" + attested; !errors.Is(err, wait.ErrWaiting) || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("D's read with its branch at %s = %v, want a wait that ends %q", merged, err, want)
	}
	if task.State != record.TaskRunning || task.Place.Position != 1 || task.Counts.Pass != 1 {
		t.Fatalf("D, whose head lacks the head that attested A, = %+v, want it running again at its implementation step, one pass counted", task)
	}
	var starts string
	if err := r.pool.QueryRow(ctx, `select coalesce(string_agg(payload->>'task', ' '), '') from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'planTask' = 'd'`, taskBranchIssue.Key).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(starts, "attestation:a:c:1="+attested) {
		t.Fatalf("D's starts after its return = %q, want one naming the head that attested A", starts)
	}
}

// The ancestry read reads the head of the task's last pass, its joined head, a commit that does not
// change, so a deleted branch does not stop it, whatever its pull request holds.
func TestTaskAttestationReadsReadTheJoinedHeadAfterBranchDeletion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		state      record.PullRequestState
		otherHead  bool
		lacksInput bool
		readBefore bool
	}{
		{name: "merged head contains the input", state: record.PullRequestMerged},
		{name: "merged head lacks the input", state: record.PullRequestMerged, lacksInput: true},
		{name: "open at the joined head", state: record.PullRequestOpen},
		{name: "merged at another head", state: record.PullRequestMerged, otherHead: true},
		// The release before read this same head and applied the answer under its key, and the
		// upgrade dropped the head:c marker that answer wrote, as the carried inputs here hold none.
		{name: "merged head read by the release before", state: record.PullRequestMerged, readBefore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// E keeps the issue in the workflow while C's ancestry read settles.
			r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}},
				plannedTask{id: "e", needs: []string{"c"}})
			aBranch := r.branch(t, "a")
			a := r.github.Commit(t, aBranch, map[string]string{"a.txt": "input\n"}, "A's passed work")
			ctx := t.Context()
			place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			// The implementation starts from A's recorded pass, then passes at its own head.
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := r.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now(), true); err != nil {
					return err
				}
				if err := r.records.MoveTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, "a"), place, record.TaskDone); err != nil {
					return err
				}
				if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", a); err != nil {
					return err
				}
				return r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "a", a, nil)
			}); err != nil {
				t.Fatal(err)
			}
			run := r.seedImplementationRun(t, "c", a)
			branch := r.branch(t, "c")
			git := fixturegit.Isolated(t, t.TempDir())
			if tc.lacksInput {
				git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+branch, r.github.Head(t, "main"))
			}
			head := r.github.Commit(t, branch, map[string]string{"c.txt": "own work\n"}, "C's passed work")
			if tc.readBefore {
				// The previous release prepared this task through an outbox row.
				r.joinsAgain(t, "c")
			}
			prHead := head
			if tc.otherHead {
				prHead = a
			}
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := r.records.MoveTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, "c"), place, record.TaskPassed); err != nil {
					return err
				}
				if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "c", head); err != nil {
					return err
				}
				// Only the read's comparison can say that C's passed head still contains A.
				if err := r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "c", head, map[string]string{"a": a}); err != nil {
					return err
				}
				return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: taskBranchIssue.Key, Repo: taskBranchIssue.Repo,
					Number: 42, Branch: branch, Base: aBranch, HeadSHA: prHead, State: tc.state})
			}); err != nil {
				t.Fatal(err)
			}
			before := r.task(t, "c")
			row, err := record.NewOutboxRow(taskBranchIssue.Key, record.TaskAttestationRead{Generation: 1, Task: "c", Attempt: before.JoinAttempt,
				AttestationPosition: before.Place.Position, AttestationEntry: run.Entry.Entry}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			row.ID = 9003
			if tc.readBefore {
				snapshot, err := json.Marshal(map[string]string{"a": a})
				if err != nil {
					t.Fatal(err)
				}
				processed := fmt.Sprintf("task-attestations:%s:%d:%s:%d:%d:%d:%d:%s:%x", taskBranchIssue.Key, 1, "c", before.JoinAttempt,
					place.Position, run.Entry.Entry, run.Ref.Starts(), head, sha256.Sum256(snapshot))
				if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := r.records.MarkProcessed(ctx, tx, "outbox", processed)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			git.Run(r.github.Dir(), "git", "update-ref", "-d", "refs/heads/"+branch, head)
			if got := r.github.Head(t, branch); got != "" {
				t.Fatalf("the merged branch still exists at %s", got)
			}
			var mu sync.Mutex
			var requests []string
			r.runner.githubAPI = githubtest.Server(t, githubtest.Spec{
				Record: func(request *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					requests = append(requests, request.Method+" "+request.URL.Path)
				},
				Handle: func(w http.ResponseWriter, request *http.Request) {
					if !r.github.Handler(w, request) {
						githubtest.Unexpected(t, w, request)
					}
				},
			})

			err = r.runner.execute(ctx, row)
			mu.Lock()
			seen := slices.Clone(requests)
			mu.Unlock()
			if want := []string{"GET /repos/acme/widgets/compare/" + a + "..." + head}; !slices.Equal(seen, want) {
				t.Fatalf("GitHub requests = %v, want only the input comparison %v and no deleted branch read", seen, want)
			}
			wantInputs := map[string]string{"head:c": head, record.ReadInputsKey("c"): record.ReadInputsDigest(map[string]string{"a": a}),
				record.ReadComparedKey("c"): record.ReadComparedValue(map[string]string{"a": a})}
			wantState := record.TaskPassed
			if tc.lacksInput {
				if !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the merged head without its input answered %v, want an ancestry wait", err)
				}
			} else {
				if err != nil {
					t.Fatalf("read the joined head after branch deletion: %v", err)
				}
				wantInputs["a"], wantState = a, record.TaskDone
			}
			after := r.task(t, "c")
			if after.JoinedHead != head || after.PassedHead != head || !reflect.DeepEqual(after.JoinedInputs, wantInputs) {
				t.Fatalf("TaskJoined did not persist the joined head and the compared input coverage: %+v; want inputs %v",
					after, wantInputs)
			}
			if tc.state != record.PullRequestMerged || tc.otherHead {
				return
			}
			if after.State != wantState {
				t.Fatalf("task C after the read of its merged head = %+v, want state %s", after, wantState)
			}
			if !tc.lacksInput {
				return
			}
			// C stands as merged on the read that lacks A. A head is read once: the outbox's retry
			// of the same row finishes without acting and asks GitHub nothing more.
			if err := r.runner.execute(ctx, row); err != nil {
				t.Fatalf("the retried read of a head whose read stands = %v, want it finished without acting", err)
			}
			mu.Lock()
			again := slices.Clone(requests)
			mu.Unlock()
			if !slices.Equal(again, seen) {
				t.Fatalf("GitHub requests after the retried read = %v, want only the first read's %v", again, seen)
			}
		})
	}
}

func TestTaskAttestationReadsDropStaleEntriesAndPositions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		entryDelta    int64
		positionDelta int
		drop          bool
	}{
		{name: "current run"},
		{name: "stale entry", entryDelta: 1, drop: true},
		{name: "stale position", positionDelta: 1, drop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// B keeps the issue in the workflow while A waits for its ancestry read.
			r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
			head := r.github.Head(t, "main")
			run := r.seedImplementationRun(t, "a", head)
			ctx := t.Context()
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := r.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now(), true); err != nil {
					return err
				}
				if err := r.records.MoveTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, "a"),
					record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
					return err
				}
				if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", head); err != nil {
					return err
				}
				return r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "a", head, nil)
			}); err != nil {
				t.Fatal(err)
			}
			before := r.task(t, "a")
			payload := record.TaskAttestationRead{Generation: 1, Task: "a", Attempt: before.JoinAttempt,
				AttestationPosition: before.Place.Position + tc.positionDelta, AttestationEntry: run.Entry.Entry + tc.entryDelta}
			row, err := record.NewOutboxRow(taskBranchIssue.Key, payload, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			row.ID = 9002
			var logged testlog.Buffer
			r.runner.log = slog.New(slog.NewJSONHandler(&logged, nil))

			if err := r.runner.execute(ctx, row); err != nil {
				t.Fatalf("read task attestation ancestry: %v", err)
			}
			lines := loggedLines(t, logged.String(), "\"payload_entry\":")
			if tc.drop {
				if after := r.task(t, "a"); !reflect.DeepEqual(after, before) {
					t.Fatalf("the stale read changed task a from %+v to %+v", before, after)
				}
				if len(lines) != 1 {
					t.Fatalf("the stale read logged %v, want one structured drop record", lines)
				}
				for field, want := range map[string]any{
					"level": "INFO", "issue": taskBranchIssue.Key, "task": "a", "found": true,
					"run_entry": float64(run.Entry.Entry), "payload_entry": float64(payload.AttestationEntry),
					"position": float64(before.Place.Position), "payload_position": float64(payload.AttestationPosition),
				} {
					if got := lines[0][field]; got != want {
						t.Errorf("the stale read log field %s = %v, want %v", field, got, want)
					}
				}
				return
			}
			if after := r.task(t, "a"); after.State != record.TaskDone || after.PassedHead != head ||
				after.JoinedHead != head || after.JoinedInputs["head:a"] != head {
				t.Fatalf("the current read did not persist its ancestry and finalize task a: %+v", after)
			}
			if len(lines) != 0 {
				t.Fatalf("the current read logged a stale-run drop: %v", lines)
			}
		})
	}
}

// A task's pass carries across a merge of main pushed to its branch after the pass: the ancestry
// read reads the head of that pass, a commit that does not change, whatever the branch holds now,
// and the core reads Dispatch's answer of whether only merges of main lead from that head to the
// pull request's head (Task.Forward, here already answered).
//   - control: the branch and the pull request stand at the head of the pass; the task is done.
//   - a merge of main lands past the head of the pass: the answer carries it; the task is done.
//   - a commit that is no merge of main lands past it: the pass is stale, and the task returns to
//     its implementation step, one pass counted.
//
// The fault it catches: a read of the branch head that refuses a branch moved off the joined head
// ("has no last-step pass") fails at every retry, so the task waits for good.
func TestTheAncestryReadReadsTheHeadOfThePassPastAMergeOfMain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// move is what lands on the branch past the head of the pass: nothing, a merge of main, or a
		// commit that is no merge of main.
		move string
	}{
		{name: "control: the branch stands at the head of the pass"},
		{name: "a merge of main lands past the head of the pass", move: "merge"},
		{name: "a commit that is no merge of main lands past the head of the pass", move: "commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// B keeps the issue in the workflow while A waits for its ancestry read.
			r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
			head := r.github.Head(t, "main")
			run := r.seedImplementationRun(t, "a", head)
			branch := r.branch(t, "a")
			moved := head
			git := fixturegit.Isolated(t, t.TempDir())
			switch tc.move {
			case "merge":
				mainHead := r.github.Commit(t, "main", map[string]string{"main.txt": "main moved on\n"}, "main moves on")
				tree := strings.Fields(git.Run(r.github.Dir(), "git", "merge-tree", "--write-tree", head, mainHead))[0]
				moved = git.Run(r.github.Dir(), "git", "-c", "user.name=merger", "-c", "user.email=merger@example.invalid",
					"commit-tree", tree, "-p", head, "-p", mainHead, "-m", "Merge main into a")
				git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+branch, moved, head)
			case "commit":
				moved = r.github.Commit(t, branch, map[string]string{"more.txt": "not a merge of main\n"}, "a commit past the pass")
			}
			ctx := t.Context()
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := r.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now(), true); err != nil {
					return err
				}
				if err := r.records.MoveTask(ctx, tx, storedTaskID(t, tx, r.records, taskBranchIssue.Key, 1, "a"),
					record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
					return err
				}
				if err := r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "a", head); err != nil {
					return err
				}
				if err := r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "a", head, nil); err != nil {
					return err
				}
				pr := record.PullRequest{Issue: taskBranchIssue.Key, Repo: taskBranchIssue.Repo, Number: 42, Branch: branch,
					Base: "main", HeadSHA: moved, State: record.PullRequestOpen}
				if moved != head {
					pr.ForwardRead = &record.ForwardRead{
						ForwardMergeRead: record.ForwardMergeRead{ID: "forward-a", Generation: 1, Task: "a", Repo: taskBranchIssue.Repo,
							Number: 42, BaseBranch: "main", From: head, Head: moved, Carry: true},
						Answer: &dispatch.ForwardMergeAnswer{Read: true, Base: r.github.Head(t, "main"), From: head, To: moved,
							BaseMergesOnly: new(tc.move == "merge"), ConflictMerges: []string{}}}
				}
				return r.records.PutPullRequest(ctx, tx, pr)
			}); err != nil {
				t.Fatal(err)
			}
			before := r.task(t, "a")
			row, err := record.NewOutboxRow(taskBranchIssue.Key, record.TaskAttestationRead{Generation: 1, Task: "a", Attempt: before.JoinAttempt,
				AttestationPosition: before.Place.Position, AttestationEntry: run.Entry.Entry}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			row.ID = 9004

			if err := r.runner.execute(ctx, row); err != nil {
				t.Fatalf("read the ancestry of a's head with its branch at %s: %v", moved, err)
			}
			after := r.task(t, "a")
			if after.JoinedHead != head || after.JoinedInputs["head:a"] != head {
				t.Fatalf("the read did not record the head of a's pass %s: %+v", head, after)
			}
			if tc.move == "commit" {
				if after.State != record.TaskRunning || after.Place.Position != 1 || after.Counts.Pass != before.Counts.Pass+1 {
					t.Fatalf("a after a commit that is no merge of main = %+v, want it running at its implementation step, one pass counted", after)
				}
				return
			}
			if after.State != record.TaskDone {
				t.Fatalf("a with its pull request at %s = %+v, want it done", moved, after)
			}
		})
	}
}
