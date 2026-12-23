package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/daemon/daemontest"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A task that needs no task stands at the issue's default branch, and joins nothing: task b, on a
// branch of its own, waits for a join, and its row makes that branch at the default branch's head;
// task a, the first to start, works on the issue's own branch, which the issue's branch row made
// there, so its start waits for no join and its row acts on nothing, leaving the branch where that
// row made it.
func TestATaskWithNoNeedsStartsAtTheDefaultBranch(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
	main := rig.github.Head(t, "main")
	for _, id := range []string{"a", "b"} {
		rig.run(t, id)
		branch := rig.branch(t, id)
		if head := rig.github.Head(t, branch); head != main {
			t.Errorf("task %s's branch %s stands at %q, want main's head %s", id, branch, head, main)
		}
		if conflicts := rig.task(t, id).JoinConflicts; len(conflicts) != 0 {
			t.Errorf("task %s's join conflicts = %v, want none", id, conflicts)
		}
	}
	if got, want := rig.branch(t, "b"), "legion/LEGION-208.b"; got != want {
		t.Fatalf("task b's branch = %s, want %s", got, want)
	}
}

// A next change starts its tasks on the work its issue's earlier generation merged, so a task of
// the change starts at its base's head now. Generation 1 gave task b a branch, which
// GitHub keeps at b's head of then, and main moved on with the merge. At generation 2, the issue's
// next change, b's start gives it a branch GitHub does not have, and its branch row makes that
// branch at main's head, leaving generation 1's branch of b where it stood.
//
// The fault it catches is the next change's b handed generation 1's branch again, which its row finds
// on GitHub and leaves at generation 1's head (its control: TestATaskWithNoNeedsStartsAtTheDefaultBranch,
// where a generation that gave the name no task before makes the branch at main's head).
func TestANextChangesTaskStartsAtItsBasesHeadNow(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	old := rig.github.Commit(t, rig.branch(t, "b"), map[string]string{"b.txt": "b\n"}, "b at generation 1")
	main := rig.github.Commit(t, "main", map[string]string{"b.txt": "b\n"}, "the merge of generation 1")
	next := taskBranchIssue
	next.Generation, next.NextChange = 2, 2
	rows, steps := plannedRows(1, []plannedTask{{id: "a"}, {id: "b"}})
	for i := range rows {
		rows[i].Generation = next.Generation
		if len(rows[i].Needs) != 0 {
			continue
		}
		rows[i].State, rows[i].Place = record.TaskRunning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	}
	// Task a takes the issue's branch again, and b waits for its branch to be made at main.
	// The final task waits at no step until a and b finish.
	rows[1].StepWait, rows[1].WaitedStart = record.StepWaitJoin, firstStartKept
	for i := range steps {
		steps[i].Generation = next.Generation
	}
	v := record.PlanVersion{Issue: next.Key, Generation: next.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		// The record opens the next change's generation before its first step writes the plan and
		// moves its tasks, and each write of the issue puts it where its rows stand then. The
		// generation's run takes its row before its tasks start, as a run's first phase writes it,
		// with no task attestations, as generation 1's run (newTaskBranchRig).
		if err := daemontest.WriteIssue(ctx, tx, rig.records, next); err != nil {
			return err
		}
		if err := rig.records.MarkRunStarted(ctx, tx, next.Key, next.Generation, next.Tree, v.GivenAt, false); err != nil {
			return err
		}
		if err := recordtest.PutPlan(ctx, tx, rig.records, v, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return daemontest.WriteIssue(ctx, tx, rig.records, next)
	}); err != nil {
		t.Fatalf("start the next change of %s: %v", next.Key, err)
	}
	row, err := rig.rowOf(next.Generation, "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute the branch row of task b of the next change: %v", err)
	}
	branch := rig.taskAt(t, next.Generation, "b").BranchOf(next.Key)
	if head := rig.github.Head(t, branch); head != main {
		t.Fatalf("task b of the next change was given %s, which stands at %q, want main's head %s (generation 1 left b at %s)", branch, head, main, old)
	}
	if head := rig.github.Head(t, "legion/LEGION-208.b"); head != old {
		t.Fatalf("legion/LEGION-208.b stands at %q after the next change's row, want generation 1's head %s left as it stood", head, old)
	}
}

// A task that needs one task starts at the head of that task's branch.
func TestATaskWithOneNeedStartsAtItsHead(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "d", needs: []string{"a"}})
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	rig.begin(t, "d")

	rig.run(t, "d")

	if head := rig.github.Head(t, rig.branch(t, "d")); head != a {
		t.Fatalf("task d's branch stands at %q, want task a's head %s", head, a)
	}
}

// twoNeeds is a plan whose task d needs tasks a and c, in that order.
var twoNeeds = []plannedTask{{id: "a"}, {id: "c"}, {id: "d", needs: []string{"a", "c"}}}

// A task that needs two tasks starts from their join: its branch starts at the first need's head,
// in the order of its needs, and the second need is merged into it, so the branch's head is a merge
// commit whose parents are the two needs' heads, in that order.
func TestATaskWithTwoNeedsStartsAtTheirMerge(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	rig.begin(t, "d")

	rig.run(t, "d")

	head := rig.github.Head(t, rig.branch(t, "d"))
	if parents := rig.parents(t, head); !slices.Equal(parents, []string{a, c}) {
		t.Fatalf("the parents of task d's head %s = %v, want task a's head %s and task c's head %s", head, parents, a, c)
	}
	if conflicts := rig.task(t, "d").JoinConflicts; len(conflicts) != 0 {
		t.Fatalf("task d's join conflicts = %v, want none", conflicts)
	}
}

// A need whose changes conflict with the needs joined before it is no refusal: GitHub's 409 is
// recorded as a join conflict of that need, and the branch stands on the needs that joined.
func TestAJoinThatConflictsIsRecordedAndTheBranchStandsOnTheFirstNeed(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"x.txt": "from a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"x.txt": "from c\n"}, "c")
	rig.begin(t, "d")

	rig.run(t, "d")

	if head := rig.github.Head(t, rig.branch(t, "d")); head != a {
		t.Fatalf("task d's branch stands at %q, want task a's head %s", head, a)
	}
	if conflicts := rig.task(t, "d").JoinConflicts; !slices.Equal(conflicts, []string{"c"}) {
		t.Fatalf("task d's join conflicts = %v, want [c]", conflicts)
	}
}

// The end of a join is a fact: once its merges end, the row applies intake.TaskJoined through the
// runner's handlers, naming the task, the branch and the needs it joined, each need GitHub refused
// as a conflict and whether the join branch merged into the task's branch, under an id of the
// issue, the generation, the task and the row, so a row that runs again applies one fact. The
// handler's failure is the row's, which retries.
func TestTheEndOfAJoinIsAppliedAsAFact(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	handler := &outboxFactHandler{}
	rig.runner.handlers = []intake.Handler{handler}
	rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"x.txt": "from a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"x.txt": "from c\n"}, "c")
	rig.begin(t, "d")
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}

	if _, ran, err := rig.runUnsettled(row, time.Now()); err != nil || ran != nil {
		t.Fatalf("the row's first run = %v (claim: %v), want it to succeed", ran, err)
	}
	if err := rig.executeAt(row, time.Now().Add(rowLease)); err != nil {
		t.Fatalf("the row's run again, once its unsettled first run's lease lapsed: %v", err)
	}

	want := intake.TaskJoined{Issue: taskBranchIssue.Key, Generation: taskBranchIssue.Generation, Task: "d", Branch: "legion/LEGION-208.d",
		Needs: []string{"a", "c"}, Conflicts: []string{"c"}, Attempt: 1}
	got := handler.facts()
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("the facts the row applied = %#v, want the one %#v", got, want)
	}
	var ids []string
	rows, err := rig.pool.Query(context.Background(), `select event_id from processed_events where source = 'outbox' order by event_id`)
	if err == nil {
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if id := fmt.Sprintf("task-joined:LEGION-208:1:d:%d", row); err != nil || !slices.Equal(ids, []string{id}) {
		t.Fatalf("the outbox's applied facts = %v, %v; want %s alone", ids, err, id)
	}

	rig.runner.handlers = []intake.Handler{&outboxFactHandler{err: errors.New("record unavailable")}}
	another, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's second row: %v", err)
	}
	if err := rig.execute(another); err == nil || !strings.Contains(err.Error(), "record unavailable") {
		t.Fatalf("the row whose fact failed answered %v, want the handler's failure", err)
	}
}

// A row that runs again, as an outbox row does when a lane's settle of a run that succeeded never
// commits, joins the heads its first run kept and finds each need joined already: GitHub answers
// each merge with 204, and no ref of the repository moves. The handler here leaves the task's wait
// standing, as a fact that failed does, so the row acts again.
func TestARowThatRunsAgainMovesNoRef(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	rig.runner.handlers = []intake.Handler{&outboxFactHandler{}}
	rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	rig.begin(t, "d")
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}
	if _, ran, err := rig.runUnsettled(row, time.Now()); err != nil || ran != nil {
		t.Fatalf("the row's first run = %v (claim: %v), want it to succeed", ran, err)
	}
	before := rig.refs(t)

	if err := rig.executeAt(row, time.Now().Add(rowLease)); err != nil {
		t.Fatalf("the row's run again, once its unsettled first run's lease lapsed: %v", err)
	}

	if after := rig.refs(t); after != before {
		t.Fatalf("the refs after the row ran again:\n%s\nwant them as they were:\n%s", after, before)
	}
}

// GitHub's REST API takes no idempotency key, so a retry of a row whose first attempt ended at a
// write must not join work pushed to a need since: the retry joins the heads the row kept. The
// first attempt ends at one of two writes, and a commit is pushed to a need there. GitHub merges
// task c's head into d's join branch and the answer is lost, then c moves; or the create of the
// join branch fails before GitHub makes it, then a moves. The same row runs again, and d's branch
// stands at the join of a's and c's first heads: no pushed commit, and the join branch made at
// a's first head. The control: a new row, as a later start of the task queues, joins the moved
// need as it stands then.
func TestARetryJoinsTheHeadsItsRowKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// fails says whether a POST, with the string fields of its body, is the write the first
		// attempt ends at: d's join branch join, and task c's branch c and its first head cHead.
		fails func(r *http.Request, fields map[string]string, join, c, cHead string) bool
		// need is the task whose branch a commit is pushed to as the first attempt ends.
		need string
		// made says whether GitHub makes that write before its answer is lost.
		made bool
	}{
		{
			name: "the merge of c is made and its answer lost, then c moves",
			fails: func(r *http.Request, fields map[string]string, join, c, cHead string) bool {
				return r.URL.Path == "/repos/acme/widgets/merges" && fields["base"] == join && (fields["head"] == c || fields["head"] == cHead)
			},
			need: "c",
			made: true,
		},
		{
			name: "the create of the join branch fails, then a moves",
			fails: func(r *http.Request, fields map[string]string, join, c, cHead string) bool {
				return r.URL.Path == "/repos/acme/widgets/git/refs" && fields["ref"] == "refs/heads/"+join
			},
			need: "a",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, twoNeeds...)
			a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
			c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
			rig.begin(t, "d")
			join := rig.branch(t, "d") + ".join"
			cBranch, needBranch := rig.branch(t, "c"), rig.branch(t, tc.need)
			var mu sync.Mutex
			var pushed string
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				mu.Lock()
				defer mu.Unlock()
				if r.Method != http.MethodPost || pushed != "" || !tc.fails(r, requestFields(t, r), join, cBranch, c) {
					return false
				}
				if tc.made {
					// The caller's 502 leaves when this handler returns, so the need moves after
					// GitHub made the write and before the caller reads its lost answer.
					if made := githubtest.TookThenLost(w, r, rig.github.Handler); made != http.StatusCreated {
						t.Errorf("GitHub's write before the lost answer = %d, want 201", made)
					}
				} else {
					w.WriteHeader(http.StatusBadGateway)
				}
				var err error
				if pushed, err = rig.github.TryCommit(needBranch, map[string]string{tc.need + "2.txt": tc.need + "2\n"}, tc.need+"2"); err != nil {
					t.Errorf("push to %s as the first attempt ends: %v", tc.need, err)
				}
				return true
			})
			row, err := rig.queue("d")
			if err != nil {
				t.Fatalf("queue task d's row: %v", err)
			}
			if err := rig.execute(row); err == nil {
				t.Fatal("the attempt that ended at a write = nil, want its failure, retried")
			}
			mu.Lock()
			moved := pushed
			mu.Unlock()
			if moved == "" {
				t.Fatalf("the first attempt pushed nothing to %s, want it to end at the write the case names", tc.need)
			}

			if err := rig.execute(row); err != nil {
				t.Fatalf("the row's retry: %v", err)
			}

			joined := rig.github.Head(t, rig.branch(t, "d"))
			if parents := rig.parents(t, joined); !slices.Equal(parents, []string{a, c}) {
				t.Fatalf("task d's branch stands at %s with parents %v after the retry, want the join of task a's head %s and task c's head %s: the retry joined %s, pushed to %s after the first attempt",
					joined, parents, a, c, moved, tc.need)
			}

			rig.joinsAgain(t, "d")
			rig.run(t, "d")
			rejoined := rig.github.Head(t, join)
			if parents := rig.parents(t, rejoined); !slices.Equal(parents, []string{joined, moved}) {
				t.Fatalf("the join's head after a new row has parents %v, want the first join %s and %s's new head %s", parents, joined, tc.need, moved)
			}
			if head := rig.github.Head(t, rig.branch(t, "d")); !slices.Equal(rig.parents(t, head), []string{joined, rejoined}) {
				t.Fatalf("task d's branch after a new row has parents %v, want the first join %s and the new join %s", rig.parents(t, head), joined, rejoined)
			}
		})
	}
}

// A row that did not finish and runs again after a newer row of its task ran joins the needs as
// they stand, never at the heads it kept before the newer row was queued, so it writes over the
// newer row's conflicts only what a join of the needs as they stand finds. Task d needs a and c.
// Row R1 reads a's and c's heads and fails at its first merge. A commit that conflicts with a's
// work is pushed to c. R2, which a later start of d queues, records c's conflict. Then R1 runs
// again, and d still records it. R2 is queued once R1 kept its heads, or between R1's read of the
// heads and its keeping of them.
func TestAnOlderRowRunAfterANewerRowJoinsTheNeedsAsTheyStand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// inRead queues R2 while GitHub answers R1's read of c's head, before R1 keeps the heads.
		inRead bool
	}{
		{name: "R2 queued after R1 kept its heads"},
		{name: "R2 queued between R1's read of the heads and its keeping of them", inRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, twoNeeds...)
			rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"x.txt": "from a\n"}, "a")
			rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
			rig.begin(t, "d")
			readC := "/repos/acme/widgets/git/ref/heads/" + rig.branch(t, "c")
			var mu sync.Mutex
			var queuedInRead int64
			failed := false
			rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
				mu.Lock()
				defer mu.Unlock()
				if tc.inRead && queuedInRead == 0 && r.Method == http.MethodGet && r.URL.Path == readC {
					var err error
					if queuedInRead, err = rig.queue("d"); err != nil {
						t.Errorf("queue R2 during R1's read of c's head: %v", err)
					}
				}
				if !failed && r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/merges" {
					failed = true
					w.WriteHeader(http.StatusBadGateway)
					return true
				}
				return false
			})
			older, err := rig.queue("d")
			if err != nil {
				t.Fatalf("queue R1: %v", err)
			}
			if err := rig.execute(older); err == nil {
				t.Fatal("R1's first run = nil, want the failure of its first merge, retried")
			}
			rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"x.txt": "from c\n"}, "c conflicts with a")
			mu.Lock()
			newer := queuedInRead
			mu.Unlock()
			if !tc.inRead {
				if newer, err = rig.queue("d"); err != nil {
					t.Fatalf("queue R2: %v", err)
				}
			} else if newer == 0 {
				t.Fatal("R2 was not queued during R1's read of c's head")
			}
			if err := rig.execute(newer); err != nil {
				t.Fatalf("R2's run: %v", err)
			}
			if conflicts := rig.task(t, "d").JoinConflicts; !slices.Equal(conflicts, []string{"c"}) {
				t.Fatalf("task d's join conflicts after R2 = %v, want [c]", conflicts)
			}

			if err := rig.execute(older); err != nil {
				t.Fatalf("R1's run again: %v", err)
			}

			if conflicts := rig.task(t, "d").JoinConflicts; !slices.Equal(conflicts, []string{"c"}) {
				t.Fatalf("task d's join conflicts after R1 ran again = %v, want [c]: R1 joined c at the head it read before R2 was queued", conflicts)
			}
		})
	}
}

// A head GitHub answers for a need's branch that is no full commit id fails the run before the row
// keeps it and before any write to GitHub. The outbox decodes a row's payload strictly, and refuses
// a kept head that is no full commit id, so a row that kept one could never run again, and no run
// could clear it. The fake answers c's head once in upper case; the row's next run, which reads it
// as GitHub writes it, joins the needs.
func TestAHeadThatIsNoCommitIDIsNeitherKeptNorSent(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	rig.begin(t, "d")
	cBranch := rig.branch(t, "c")
	readC := "/repos/acme/widgets/git/ref/heads/" + cBranch
	var mu sync.Mutex
	upper := true
	var writes []string
	rig.serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet {
			writes = append(writes, r.Method+" "+r.URL.Path)
			return false
		}
		if !upper || r.URL.Path != readC {
			return false
		}
		upper = false
		w.Header().Set("Content-Type", "application/json")
		if _, err := fmt.Fprintf(w, `{"ref":"refs/heads/%s","object":{"type":"commit","sha":%q}}`, cBranch, strings.ToUpper(c)); err != nil {
			t.Errorf("answer c's head in upper case: %v", err)
		}
		return true
	})
	row, err := rig.queue("d")
	if err != nil {
		t.Fatalf("queue task d's row: %v", err)
	}

	err = rig.execute(row)

	if err == nil {
		t.Fatal("the run that read c's head in upper case = nil, want its failure")
	}
	mu.Lock()
	sent := slices.Clone(writes)
	mu.Unlock()
	if len(sent) != 0 {
		t.Errorf("the run that read c's head in upper case sent %v to GitHub, want nothing", sent)
	}
	var payload []byte
	if err := rig.pool.QueryRow(context.Background(), `select payload from outbox where id = $1`, row).Scan(&payload); err != nil {
		t.Fatalf("read task d's row: %v", err)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row, Kind: record.OutboxKindTaskBranch, Issue: taskBranchIssue.Key, Payload: payload})
	if err != nil || len(decoded.(record.TaskBranch).Heads) != 0 {
		t.Fatalf("task d's row after the refused head = %s (%v), want it to decode with no head kept", payload, err)
	}
	if err := rig.execute(row); err != nil {
		t.Fatalf("the row's next run: %v", err)
	}
	if head := rig.github.Head(t, rig.branch(t, "d")); !slices.Equal(rig.parents(t, head), []string{a, c}) {
		t.Fatalf("task d's branch after the row's next run has parents %v, want task a's head %s and task c's head %s", rig.parents(t, head), a, c)
	}
}

// A row of a task whose branch GitHub has, where an earlier start left it before a later version
// gave the task another need, joins both needs on the separate join branch, then merges that
// branch into the task's branch, keeping the task's earlier head as the first parent.
func TestAStartAgainJoinsANeedItLacks(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	a := rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	c := rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
	rig.begin(t, "d")
	fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+rig.branch(t, "d"), a)

	rig.run(t, "d")

	// A multi-need join now puts the needs' heads on .join, not directly on d.
	join := rig.github.Head(t, rig.branch(t, "d")+".join")
	if join == "" {
		t.Fatal("GitHub has no join branch for task d")
	}
	if parents := rig.parents(t, join); !slices.Equal(parents, []string{a, c}) {
		t.Fatalf("the parents of the join head %s = %v, want task a's head %s and task c's head %s", join, parents, a, c)
	}
	head := rig.github.Head(t, rig.branch(t, "d"))
	if parents := rig.parents(t, head); !slices.Equal(parents, []string{a, join}) {
		t.Fatalf("the parents of task d's head %s = %v, want its earlier head %s and its join branch's head %s", head, parents, a, join)
	}
	if conflicts := rig.task(t, "d").JoinConflicts; len(conflicts) != 0 {
		t.Fatalf("task d's join conflicts = %v, want none", conflicts)
	}
}

// A row of a task the plan no longer holds, of an issue of a tree that lingers, or of a generation
// the issue has left finishes without acting: it makes no branch and moves no ref. Each case has
// its own rig, and every real task's row names its current join attempt, so neither another case's
// lingering root nor an obsolete attempt can mask the fence under test. The unfenced control
// creates b's branch at main with that same current-attempt row.
func TestATaskBranchRowThatServesNoStartingTaskFinishesWithoutActing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"removed task", "lingering tree", "stale generation", "current unfenced row"} {
		t.Run(name, func(t *testing.T) {
			rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
			row, err := rig.rowOf(taskBranchIssue.Generation, "b")
			if err != nil {
				t.Fatal(err)
			}
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := payload.(record.TaskBranch).Attempt, rig.task(t, "b").JoinAttempt; got == 0 || got != want {
				t.Fatalf("b's row names attempt %d, want its current attempt %d", got, want)
			}
			switch name {
			case "removed task":
				row = mustOutboxRow(t, taskBranchIssue.Key, record.TaskBranch{Generation: taskBranchIssue.Generation, Task: "gone"}, time.Now())
			case "lingering tree":
				until := time.Now().Add(time.Hour)
				putOutboxIssue(t, rig.pool, rig.records, record.Issue{Key: "LEGION-210", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
					Tree: "LEGION-210", Title: "Closed", Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "V", LingerUntil: &until})
				child, root := taskBranchIssue, "LEGION-210"
				child.Tree, child.Parent = root, &root
				putOutboxIssue(t, rig.pool, rig.records, child)
			case "stale generation":
				left := taskBranchIssue
				left.Generation++
				putOutboxIssue(t, rig.pool, rig.records, left)
			}
			before := rig.refs(t)
			main := rig.github.Head(t, "main")
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute the %s's branch row: %v", name, err)
			}
			after := rig.refs(t)
			if name == "current unfenced row" {
				if head := rig.github.Head(t, rig.branch(t, "b")); head != main {
					t.Fatalf("b's unfenced branch stands at %s, want main's head %s", head, main)
				}
				if after == before {
					t.Fatal("the current unfenced row created no branch")
				}
			} else if after != before {
				t.Fatalf("the refs after the %s's row:\n%s\nwant them as they were:\n%s", name, after, before)
			}
		})
	}
}
