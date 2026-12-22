package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An unreadable event whose identity reads holds only serial 3, so the test record decides
// whether it names 3 or a later serial. If the report is already waiting for 3, the unreadable
// event decides it as soon as it is applied. An otherwise readable event with an unknown state word
// leaves the gap, so the same passing states do not move the issue.
func TestAnUnreadableStateEventStrandsNoTestingMove(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for _, tc := range []struct {
		name    string
		head    string
		state   string
		through int64
		want    phase.Phase
	}{
		{"a later record", "not-a-commit", "no", 4, phase.Reviewing},
		{"a record already waiting for the unreadable serial", "not-a-commit", "no", 3, phase.Reviewing},
		{"a new state word", headOne, "pending", 4, phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))
			before := r.held(headOne)
			if tc.through == 3 {
				r.complete(headOne, tc.through)
				assertPhase(t, r.pool, phase.Testing)
			}

			seq := checkstatetest.Seq(3)
			state := ofSet(stateOf("k2", tc.state, "fail"), "k1", "k2")
			state.Serial = 3
			event := checkstatetest.Event(t, issue, statesRepo, tc.head, seq, state)
			fact, _, decodeErr := intake.DecodeDispatchEvent("LEGION", issue, event)
			laterWord := tc.state == "pending"
			if decodeErr != nil && !(laterWord && errors.Is(decodeErr, intake.ErrUnknownCheckStateWord)) {
				t.Fatalf("decode the event at serial 3: %v", decodeErr)
			}
			if decodeErr == nil {
				r.apply("dispatch", checkstatetest.EventID(issue, seq), fact)
			}
			if after := r.held(headOne); !reflect.DeepEqual(after, before) {
				t.Fatalf("the event at serial 3 changed the held set or states from %+v to %+v", before, after)
			}

			if tc.through == 4 {
				r.states(headOne, 4, ofSet(passOf("k1", "tester"), "k1", "k2"))
				r.complete(headOne, tc.through)
			}
			assertPhase(t, r.pool, tc.want)

			const warn = "workflow: only the serial of an unreadable check state event is held"
			lines := r.lines(warn)
			if laterWord {
				if !errors.Is(decodeErr, intake.ErrUnknownCheckStateWord) || len(lines) != 0 {
					t.Fatalf("the new state word decoded with %v and logged %v; want ErrUnknownCheckStateWord and no workflow warning", decodeErr, lines)
				}
			} else if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["issue"] != issue ||
				lines[0]["serial"] != float64(3) || !strings.Contains(fmt.Sprint(lines[0]["reason"]), tc.head) {
				t.Fatalf("the unreadable event logged %v; want one warning naming %s, serial 3 and the invalid head %q", lines, issue, tc.head)
			}
		})
	}
}

// A tester's report naming a serial and no head, where the task's own pull request names no head
// either, or naming neither a serial nor a verdict, both of which the route refuses, moves nothing
// and starts nothing. The first holds the task in testing and tells the owner that no head holds
// the states that would decide it; the second tells nothing. A later state event does not change
// that; a corrected report naming a head and a serial does move it.
func TestATesterRowMissingItsHeadOrSerialMovesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, head string
		serial     *int64
		// told is what the owner's one notice of the report waits for, "" for no notice.
		told string
	}{
		{"no head", "", new(int64(2)), coreworkflow.WaitsForTestedHead},
		{"no serial and no verdict", headOne, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			if tc.head == "" {
				seedRecord(t, r.pool, func(tx pgx.Tx) error {
					return record.NewStore().DeletePullRequest(t.Context(), tx, statesRepo, 42)
				})
			}
			r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))
			stays := func(after string) {
				t.Helper()
				assertPhase(t, r.pool, phase.Testing)
				notices := noticesOf(t, r.pool, "LEGION-208", "phase-finished")
				if tc.told == "" && len(notices) != 0 || tc.told != "" && (len(notices) != 1 || notices[0].WaitsFor != tc.told) {
					t.Fatalf("after %s, phase-finished notices = %+v, want %s", after, notices, map[bool]string{true: "none", false: "one waiting for " + tc.told}[tc.told == ""])
				}
				if starts := len(superviseRowsOf(t, r.pool, "LEGION-208", "start")); starts != 0 {
					t.Fatalf("after %s, %d workers started, want none", after, starts)
				}
			}
			completion := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester,
				Claim: r.tester, Summary: "Every check passes.", Commit: tc.head, HandoffRecord: "test-1",
				HandoffVersion: 1, StatesSerial: tc.serial}
			r.apply("api", completion.HandoffRecord, completion)
			stays("the incomplete report")
			r.states(headOne, 3, ofSet(passOf("k1", "tester"), "k1", "k2"))
			stays("the later state event")
			if tc.head == "" {
				r.seedHeadAt(headOne, time.Time{})
			}
			completion.Commit, completion.HandoffRecord, completion.HandoffVersion, completion.StatesSerial, completion.Verdict = headOne, "test-2", 2, new(int64(3)), "pass"
			r.apply("api", completion.HandoffRecord, completion)
			assertPhase(t, r.pool, phase.Reviewing)
		})
	}
}

// With only old-name states held, the reported tester waits for the canonical set even though its
// serial fence is reached. The canonical event then decides the move, not the conflicting old-name
// state that is still held.
func TestTheTestingMoveWaitsForCanonicalRepositoryStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		stale, canonical intake.DispatchCheckState
		want             phase.Phase
	}{
		{"an old pass cannot replace a canonical fail", passOf("k1", "tester"), stateOf("k1", "no", "fail"), phase.Implementing},
		{"an old fail cannot replace a canonical pass", stateOf("k1", "no", "fail"), passOf("k1", "tester"), phase.Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			r.engine.cfg.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename("SjAwHaR/LeGiOn", "CyBeRmOnKlAbS/LeGiOn"))
			r.states(headOne, 1, ofSet(tc.stale, "k1"))
			r.complete(headOne, 1)
			r.waitsFor(headOne, coreworkflow.WaitsForSet)

			applyStates(t, r.pool, r.engine, "LEGION-208", "cybermonklabs/legion", headOne, 2, ofSet(tc.canonical, "k1"))
			assertPhase(t, r.pool, tc.want)
			if tc.want == phase.Implementing {
				r.movedBackFailing(headOne, failingOf("k1", "no", "fail"))
			} else if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleReviewer)); starts != 1 {
				t.Fatalf("the canonical pass started the reviewer %d times, want once", starts)
			}
			if held := r.held(headOne).States["k1"]; held.State != tc.stale.State {
				t.Fatalf("the old-name state changed: got %+v, want %q", held, tc.stale.State)
			}
		})
	}
}

// The move reads the key Dispatch publishes for the pull request's recorded repository: a
// configured rename's new name where the record names the old one, lower-cased. Conflicting
// states under the record's spelling, the rename's old name or an unrelated repository decide
// nothing, either way round. The issue and pull request keep their recorded repository names.
func TestTheTestingMoveReadsTheCanonicalRepositoryKey(t *testing.T) {
	t.Parallel()
	renamed := ghrepo.MustRenames(ghrepo.MustRename("SjAwHaR/LeGiOn", "CyBeRmOnKlAbS/LeGiOn"))
	for _, spelling := range []struct {
		name, recorded, canonical string
		// issue is the name the issue's record keeps its repository under, as Repo and GitHubRepo.
		// A pull request of the issue's own repository is kept under the name GitHubRepo keeps
		// (issueNameOf), so a pull request recorded under a rename's new name has its issue there.
		issue string
		// staleUnder is each key a conflicting state is held under before the canonical one, in order.
		staleUnder []string
		renames    ghrepo.Renames
	}{
		{"the record's casing", "SjAwHaR/LeGiOn", statesRepo, statesRepo, []string{"SjAwHaR/LeGiOn"}, ghrepo.Renames{}},
		{"a rename's old name", statesRepo, "cybermonklabs/legion", statesRepo, []string{statesRepo}, renamed},
		{"a rename's old name in another casing", "SjAwHaR/LeGiOn", "cybermonklabs/legion", statesRepo, []string{statesRepo, "SjAwHaR/LeGiOn"}, renamed},
		{"a rename's new name", "cybermonklabs/legion", "cybermonklabs/legion", "cybermonklabs/legion", []string{statesRepo}, renamed},
		{"a rename's new name in another casing", "CyBeRmOnKlAbS/LeGiOn", "cybermonklabs/legion", "CyBeRmOnKlAbS/LeGiOn", []string{statesRepo, "CyBeRmOnKlAbS/LeGiOn"}, renamed},
		{"an unrelated repository", statesRepo, statesRepo, statesRepo, []string{"acme/unrelated"}, ghrepo.Renames{}},
	} {
		for _, tc := range []struct {
			name             string
			stale, canonical intake.DispatchCheckState
			want             phase.Phase
		}{
			{"a stale pass beside a canonical fail", passOf("k1", "tester"), stateOf("k1", "no", "fail"), phase.Implementing},
			{"a stale fail beside a canonical pass", stateOf("k1", "no", "fail"), passOf("k1", "tester"), phase.Reviewing},
		} {
			t.Run(spelling.name+": "+tc.name, func(t *testing.T) {
				r := newStatesRig(t, phase.Testing)
				r.engine.cfg.RepositoryRenames = spelling.renames
				recorded := recordedPR(t, r.pool, "LEGION-208")
				recorded.Repo = spelling.recorded
				if spelling.issue == statesRepo {
					seedPR(t, r.pool, recorded)
				} else {
					// A pull request is the row of its repository and number (record.Store.PutPullRequest),
					// so seedPR under the new name would add a second row beside the rig's. The rig's row
					// is moved instead, as putPullRequest moves it (record.Store.MovePullRequest), and
					// stays the issue's one row. The record's Repo and GitHubRepo then take the new name
					// together, as the rename pass writes it (record.RenameIssueRepository): GitHubRepo is
					// GitHub's spelling of Repo, and the record never holds the two on two names of a pair.
					seedRecord(t, r.pool, func(tx pgx.Tx) error {
						if err := record.NewStore().MovePullRequest(t.Context(), tx, statesRepo, recorded.Number, recorded.Repo); err != nil {
							return err
						}
						_, err := record.RenameIssueRepository(t.Context(), tx, "LEGION-208", statesRepo, spelling.issue)
						return err
					})
				}
				serial := int64(1)
				for _, stale := range spelling.staleUnder {
					applyStates(t, r.pool, r.engine, "LEGION-208", stale, headOne, serial, ofSet(tc.stale, "k1"))
					serial++
				}
				applyStates(t, r.pool, r.engine, "LEGION-208", spelling.canonical, headOne, serial, ofSet(tc.canonical, "k1"))
				r.complete(headOne, serial)
				if tc.want == phase.Implementing {
					r.movedBackFailing(headOne, failingOf("k1", "no", "fail"))
				} else {
					assertPhase(t, r.pool, phase.Reviewing)
					if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleReviewer)); starts != 1 {
						t.Fatalf("the canonical pass started the reviewer %d times, want once", starts)
					}
				}
				if pr := recordedPR(t, r.pool, "LEGION-208"); pr.Repo != recorded.Repo || pr.Number != recorded.Number || pr.Branch != recorded.Branch || pr.HeadSHA != recorded.HeadSHA {
					t.Fatalf("the testing move changed the recorded pull request: got %+v, want %s#%d on %s at %s", pr, recorded.Repo, recorded.Number, recorded.Branch, recorded.HeadSHA)
				}
				if issue := issueOf(t, r.pool, r.engine, "LEGION-208"); issue.Repo != spelling.issue || issue.GitHubRepo != spelling.issue {
					t.Fatalf("the testing move changed the recorded issue repositories: got %q and %q, want %q", issue.Repo, issue.GitHubRepo, spelling.issue)
				}
			})
		}
	}
}

// An issue with no before_merge check goes to reviewing when its tester reports: the first event
// of its head is the set form, with no check.
func TestAnIssueWithNoCheckGoesToReview(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.states(headOne, 1)
	if held := r.held(headOne); held.Checks == nil || len(held.Checks) != 0 {
		t.Fatalf("the daemon holds the set %v at %s, want the empty set", held.Checks, headOne)
	}
	r.complete(headOne, 1)
	assertPhase(t, r.pool, phase.Reviewing)
}

// The first events at a new head can be check events alone, with no set form: each carries the
// head's whole set, so the daemon holds the set from them, and the tester's report moves on them.
func TestTheFirstEventsOfAHeadGiveItsSet(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))
	if held := r.held(headOne); !reflect.DeepEqual(held.Checks, []string{"k1", "k2"}) {
		t.Fatalf("the daemon holds the set %v at %s, want [k1 k2] from the check events", held.Checks, headOne)
	}
	r.complete(headOne, 2)
	assertPhase(t, r.pool, phase.Reviewing)
}

// An event whose `checks` is absent or null tells no set of its head: k1 yes from the tester in
// such an event is held, but the head holds no set, so the tester's report waits for the set
// rather than going to reviewing as for a head with no check. The set-form event that names k1
// then moves the issue on k1's held state.
func TestAStateEventWithNoSetLeavesTheMoveWaitingForTheSet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		checks json.RawMessage // nil: the payload has no checks
	}{
		{"no checks", nil},
		{"checks null", json.RawMessage("null")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			state := passOf("k1", "tester")
			state.Serial = 1
			seq := checkstatetest.Seq(1)
			event := eventWithSet(t, checkstatetest.Event(t, "LEGION-208", statesRepo, headOne, seq, state), tc.checks)
			fact, _, err := intake.DecodeDispatchEvent("LEGION", "LEGION-208", event)
			if err != nil {
				t.Fatalf("decode the event with %s: %v", tc.name, err)
			}
			r.apply("dispatch", checkstatetest.EventID("LEGION-208", seq), fact)

			r.complete(headOne, 1)
			r.waitsFor(headOne, coreworkflow.WaitsForSet)
			if held := r.held(headOne); held.Checks != nil || held.States["k1"].State != "yes" {
				t.Fatalf("the daemon holds %+v at %s, want no set and k1 yes", held, headOne)
			}

			r.states(headOne, 2, intake.DispatchCheckState{Checks: []string{"k1"}})
			assertPhase(t, r.pool, phase.Reviewing)
		})
	}
}

// eventWithSet is event with its payload's checks set to checks, or taken out where checks is nil.
func eventWithSet(t *testing.T, event []byte, checks json.RawMessage) []byte {
	t.Helper()
	var fields, payload map[string]json.RawMessage
	if err := json.Unmarshal(event, &fields); err != nil {
		t.Fatalf("decode the event: %v", err)
	}
	if err := json.Unmarshal(fields["payload"], &payload); err != nil {
		t.Fatalf("decode the event's payload: %v", err)
	}
	if checks == nil {
		delete(payload, "checks")
	} else {
		payload["checks"] = checks
	}
	var err error
	if fields["payload"], err = json.Marshal(payload); err != nil {
		t.Fatalf("encode the event's payload: %v", err)
	}
	changed, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the event: %v", err)
	}
	return changed
}

// The testing move runs for each task of a plan on the head that task's tester tested, under the
// plan's per-task design.
// Tasks a and b each stand at their tester's step, `implementer tester reviewer` of agents of
// their own, and each has its own pull request on its own branch: a's #44 on the issue's branch .a
// at headOne, b's #45 on its branch .b at headTwo; z needs both and waits. Each tester reports at
// its own task's head, and each move waits at its report.
//   - One check.state_changed event decides each task by the states at its own head, in task id
//     order: k1 passes at a's head and fails at b's, and each tester's record names serial 3, which
//     the daemon does not hold yet. The event of serial 3, of a head neither task tested, reaches
//     that fence: a moves on to its reviewer's step and b goes back to its implementer's step, whose
//     task names k1 and b's head and not a's. a's start and its notice come before b's.
//   - A head move of one pull request decides again only for the task whose branch it is on: reading
//     every check, each move waits for k3 at its own head, a check a CI job runs whose job has not
//     ended there. b's pull request is closed at another head first, a fact that records that head
//     and decides no move. The synchronize of a's pull request to a new head leaves both tasks at
//     their testers' steps with no start, and owes one read of a's pull request; that read,
//     answered after a's report at the new head, sends a back to its implementer's step naming
//     k3, a's tested head and its new head, and leaves b at its tester's step with its one wait.
//   - A state at one task's head never counts for the other: each move waits for k1, held in each
//     head's set with no state. k1 passing at a's head moves a on and leaves b waiting, with no start.
func TestTheTestingMoveDecidesEachTaskOnItsOwnHead(t *testing.T) {
	t.Parallel()
	const (
		key              = "LEGION-208"
		headA, headB     = headOne, headTwo
		branchA, branchB = "legion/LEGION-208.a", "legion/LEGION-208.b"
		// untested is the head of the first part's one state event, which neither task tested;
		// movedA is the head a's pull request moves to in the second part, and closedB the head b's
		// is closed at there.
		untested = headThree
		movedA   = "4444444444444444444444444444444444444444"
		closedB  = "5555555555555555555555555555555555555555"
	)
	tested := func(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Testing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"implementer", "tester", "reviewer"},
				state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"implementer-2", "tester-2", "reviewer-2"},
				state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		for _, task := range []struct {
			id, branch, head string
			number           int
		}{{"a", branchA, headA, 44}, {"b", branchB, headB, 45}} {
			seedTaskBranch(t, pool, root.Key, task.id, task.branch)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: statesRepo, Number: task.number,
				Branch: task.branch, HeadSHA: task.head, Failing: []string{}})
		}
		return pool, engine, applyFacts(t, pool, engine)
	}
	// complete is the report of task's tester's step at head, its test record naming serial and
	// the verdict pass the route requires, and its summary naming the task, so each notice of its
	// move reads whose it is.
	complete := func(t *testing.T, apply func(string, intake.Fact) intake.Result, task, head string, serial int64) {
		t.Helper()
		agent := claim.Agent("tester")
		if task == "b" {
			agent = "tester-2"
		}
		fact := completedBy(t, key, claim.RoleTester, agent, task, "pass")
		fact.Commit, fact.StatesSerial, fact.Summary = head, new(serial), "Tested "+task+"."
		mustTake(t, "the report of task "+task+"'s tester", apply(task+"-tested", fact))
	}
	// standAt fails unless a and b stand running at the steps aAt and bAt.
	standAt := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, aAt, bAt int) {
		t.Helper()
		tasks := tasksOf(t, pool, engine, key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(aAt))
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(bAt))
	}
	// started fails unless the starts of the outbox are want, oldest first, each read as its role
	// and the plan task it starts, and answers them.
	started := func(t *testing.T, pool *pgxpool.Pool, want ...string) []record.SuperviseRequest {
		t.Helper()
		starts := superviseRowsOf(t, pool, key, "start")
		var got []string
		for _, start := range starts {
			got = append(got, string(start.Role)+" of "+start.PlanTask)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("the starts are %q, want %q", got, want)
		}
		return starts
	}
	// finished fails unless the phase-finished notices are want, oldest first, each read for its
	// role, phase, summary, head, wait and failing checks, so the order of the moves is read too.
	finished := func(t *testing.T, pool *pgxpool.Pool, want ...record.Notice) {
		t.Helper()
		var got []record.Notice
		for _, notice := range noticesOf(t, pool, key, "phase-finished") {
			got = append(got, record.Notice{Kind: notice.Kind, Role: notice.Role, Phase: notice.Phase, Summary: notice.Summary,
				Head: notice.Head, WaitsFor: notice.WaitsFor, Waiting: notice.Waiting, Failing: notice.Failing})
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the phase-finished notices are %+v, want %+v", got, want)
		}
	}
	// waits, passed and back are the tester's notice of task's move: a wait at head for waitsFor
	// and checks, a pass, and a move back from head naming failing.
	waits := func(task, head, waitsFor string, checks ...string) record.Notice {
		return record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Tested " + task + ".",
			Head: head, WaitsFor: waitsFor, Waiting: checks}
	}
	passed := func(task string) record.Notice {
		return record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Tested " + task + "."}
	}
	back := func(task, head string, failing ...record.FailingCheck) record.Notice {
		return record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Tested " + task + ".",
			Head: head, Failing: failing}
	}

	t.Run("one state event decides each task at its own head, in task order", func(t *testing.T) {
		pool, engine, apply := tested(t)
		applyStates(t, pool, engine, key, statesRepo, headA, 1, ofSet(passOf("k1", "tester"), "k1"))
		applyStates(t, pool, engine, key, statesRepo, headB, 2, ofSet(stateOf("k1", "no", "fail"), "k1"))
		complete(t, apply, "a", headA, 3)
		complete(t, apply, "b", headB, 3)
		standAt(t, pool, engine, 2, 2)
		started(t, pool)

		applyStates(t, pool, engine, key, statesRepo, untested, 3)
		standAt(t, pool, engine, 3, 1)
		starts := started(t, pool, "reviewer of a", "implementer of b")
		if task := starts[1].Task; !carriesWord(task, "k1") || !strings.Contains(task, headB) || strings.Contains(task, headA) {
			t.Fatalf("b's implementer's task %q does not name k1 at b's tested head %s alone", task, headB)
		}
		finished(t, pool, waits("a", headA, coreworkflow.WaitsForFence), waits("b", headB, coreworkflow.WaitsForFence),
			passed("a"), back("b", headB, failingOf("k1", "no", "fail")))
	})

	t.Run("a head move decides again only the task whose branch it is on", func(t *testing.T) {
		pool, engine, apply := tested(t)
		engine.cfg.TestingLeavesCI = false
		k3Waiting := ofSet(inCI(stateOf("k3", "no", "no_result"), "not_completed"), "k3")
		applyStates(t, pool, engine, key, statesRepo, headA, 1, k3Waiting)
		applyStates(t, pool, engine, key, statesRepo, headB, 2, k3Waiting)
		complete(t, apply, "a", headA, 2)
		complete(t, apply, "b", headB, 2)
		mustTake(t, "the close of b's pull request", apply("b-closed", intake.PullRequestClosed{Repo: statesRepo, Number: 45, HeadSHA: closedB}))
		standAt(t, pool, engine, 2, 2)
		started(t, pool)

		mustTake(t, "the synchronize of a's pull request", apply("a-synchronized", intake.PullRequestSynchronized{
			Repo: statesRepo, Number: 44, Branch: branchA, Before: headA, HeadSHA: movedA}))
		standAt(t, pool, engine, 2, 2)
		started(t, pool)
		if reads := len(issueOutboxOf(t, pool, key, string(record.OutboxKindTestingHeadRead))); reads != 1 {
			t.Fatalf("after the synchronize of a's pull request the outbox holds %d reads of a pull request, want one", reads)
		}
		mustTake(t, "the read of a's pull request", apply("a-read", intake.PullRequestMergeability{Repo: statesRepo, Number: 44, HeadSHA: movedA,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: engine.now().Add(time.Second)}))
		standAt(t, pool, engine, 1, 2)
		starts := started(t, pool, "implementer of a")
		if task := starts[0].Task; !carriesWord(task, "k3") || !strings.Contains(task, headA) || !strings.Contains(task, movedA) {
			t.Fatalf("a's implementer's task %q does not name k3, a's tested head %s and its new head %s", task, headA, movedA)
		}
		k3 := failingOf("k3", "no", "no_result")
		k3.MovedTo = movedA
		finished(t, pool, waits("a", headA, coreworkflow.WaitsForChecks, "k3"), waits("b", headB, coreworkflow.WaitsForChecks, "k3"), back("a", headA, k3))
	})

	t.Run("a state at one task's head does not count for the other", func(t *testing.T) {
		pool, engine, apply := tested(t)
		k1Unread := ofSet(intake.DispatchCheckState{}, "k1")
		applyStates(t, pool, engine, key, statesRepo, headA, 1, k1Unread)
		applyStates(t, pool, engine, key, statesRepo, headB, 2, k1Unread)
		complete(t, apply, "a", headA, 2)
		complete(t, apply, "b", headB, 2)
		standAt(t, pool, engine, 2, 2)
		started(t, pool)

		applyStates(t, pool, engine, key, statesRepo, headA, 3, ofSet(passOf("k1", "tester"), "k1"))
		standAt(t, pool, engine, 3, 2)
		started(t, pool, "reviewer of a")
		finished(t, pool, waits("a", headA, coreworkflow.WaitsForChecks, "k1"), waits("b", headB, coreworkflow.WaitsForChecks, "k1"), passed("a"))
	})
}
