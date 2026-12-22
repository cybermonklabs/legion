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
)

func TestAttestingJoinUsesThePassedCommitNotAMovingBranch(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}, stepType: stepplan.TypeReview})
	r.run(t, "a")
	old := r.github.Commit(t, r.branch(t, "a"), map[string]string{"a.txt": "passed\n"}, "A's passed implementation")
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, taskBranchIssue.Key, 1, taskBranchIssue.Key, time.Now(), true); err != nil {
			return err
		}
		key, place := taskBranchIssue.Key, record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		// An opened fact settles the issue before C's join ends. A's pass needs its
		// implementation run so that settle does not return an unreadable task to work.
		run, found, err := r.records.LatestRun(ctx, tx, key, place.StepPlace("a"))
		if err != nil {
			return err
		}
		if !found {
			return errors.New("A's implementation start left no run")
		}
		if _, ended, err := r.records.EndRun(ctx, tx, run.Ref, old); err != nil {
			return err
		} else if !ended {
			return errors.New("A's implementation run did not end")
		}
		if err := r.records.MoveTask(ctx, tx, run.Ref.Task(), place, record.TaskPassed); err != nil {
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
		plannedTask{id: "c", needs: []string{"b"}})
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
	git.Run(r.github.Dir(), "git", "branch", r.branch(t, "d"), a)
	d := r.github.Commit(t, r.branch(t, "d"), map[string]string{"d.txt": "the dependent's own work\n"}, "D started early")
	// D's join starts its real implementation run, whose nonzero entry fences the ancestry read.
	r.run(t, "d")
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
	passed := roleEntryRun(t, r.pool, taskBranchIssue.Key, claim.RoleImplementer)
	row, err := record.NewOutboxRow(taskBranchIssue.Key, record.TaskBranch{Generation: 1, Task: "d", Attempt: r.task(t, "d").JoinAttempt,
		ReadAttestations: true, AttestationPosition: 1, AttestationEntry: passed.Entry.Entry}, time.Now())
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
			// A's pass is recorded before C's join, so the join reads A's passed head as it does
			// in a run with task attestations.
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
			r.run(t, "c")
			branch := r.branch(t, "c")
			joined := r.task(t, "c")
			if joined.JoinedHead != r.github.Head(t, branch) || joined.JoinedInputs["a"] != a || joined.StepWait != record.StepWaitNone {
				t.Fatalf("C's join did not record A's passed head and start its step: %+v", joined)
			}
			git := fixturegit.Isolated(t, t.TempDir())
			if tc.lacksInput {
				git.Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+branch, r.github.Head(t, "main"))
			}
			head := r.github.Commit(t, branch, map[string]string{"c.txt": "own work\n"}, "C's passed work")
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
				// C's pass carries its join's inputs to its new head, as the engine's pass does.
				// Only the read's compare can say that this head still contains A.
				if err := r.records.SetJoinedHeads(ctx, tx, taskBranchIssue.Key, 1, "c", head, joined.JoinedInputs); err != nil {
					return err
				}
				return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: taskBranchIssue.Key, Repo: taskBranchIssue.Repo,
					Number: 42, Branch: branch, Base: aBranch, HeadSHA: prHead, State: tc.state})
			}); err != nil {
				t.Fatal(err)
			}
			before := r.task(t, "c")
			// The row names the run at C's own place, as the engine's queued read does.
			var run record.Run
			var found bool
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
				run, found, err = r.records.LatestRun(ctx, tx, taskBranchIssue.Key, before.Place.StepPlace(before.Task))
				return err
			}); err != nil || !found || run.Ref.Task() != before.ID {
				t.Fatalf("task C's latest run at its place = %+v (found %t), %v; want the run its join started", run, found, err)
			}
			row, err := record.NewOutboxRow(taskBranchIssue.Key, record.TaskBranch{Generation: 1, Task: "c", Attempt: before.JoinAttempt,
				ReadAttestations: true, AttestationPosition: before.Place.Position, AttestationEntry: run.Entry.Entry}, time.Now())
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
			r.run(t, "a")
			head := r.github.Head(t, r.branch(t, "a"))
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
			run := roleEntryRun(t, r.pool, taskBranchIssue.Key, claim.RoleImplementer)
			before := r.task(t, "a")
			payload := record.TaskBranch{Generation: 1, Task: "a", Attempt: before.JoinAttempt, ReadAttestations: true,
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
			r.run(t, "a")
			branch := r.branch(t, "a")
			head := r.github.Head(t, branch)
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
			run := roleEntryRun(t, r.pool, taskBranchIssue.Key, claim.RoleImplementer)
			before := r.task(t, "a")
			row, err := record.NewOutboxRow(taskBranchIssue.Key, record.TaskBranch{Generation: 1, Task: "a", Attempt: before.JoinAttempt,
				ReadAttestations: true, AttestationPosition: before.Place.Position, AttestationEntry: run.Entry.Entry}, time.Now())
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
