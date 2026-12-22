package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// S5 (INFRA-3570): the workflow core alone chooses a take's outcome, and the engine writes it by
// that choice (takeCarried). An early take ends its task; the issue goes on where its other tasks
// put it and its close is not read. The issue-final take stands the issue in verifying, and only
// then is its close read: the judge (judgeClose) is the one exit from verifying, and it closes the
// issue at once where the close waits for nothing. No take moves an issue to done directly.

// The issue-final take of a merge whose close waits for nothing at that merge (a read of the checks
// that began after the merge, every check passing at it, and nothing else the close waits for)
// first stands the issue in verifying, with the status testing, the stored wait entered at the
// merge and the close-waits notice, and then the judge closes it on its checks, in the same fact.
// The tree that runs and the lingering tree each write the take on their own path. The fault this
// catches is a take that writes done itself (the table's merge row into done, or a lingering
// tree's move into done), which writes no entry into verifying, no close-waits notice and no mark
// of a close on the checks.
func TestALastTakeWhoseCloseWaitsForNothingEntersVerifyingAndClosesThroughTheJudge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		linger bool
	}{{name: "a tree that runs"}, {name: "a lingering tree", linger: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			if tc.linger {
				until := rig.now.Add(time.Hour)
				issue := rig.issue(waitRoot)
				issue.LingerUntil = &until
				seedRecord(t, rig.pool, func(tx pgx.Tx) error { return recordtest.WriteIssue(t.Context(), tx, record.NewStore(), issue) })
			}
			answer, err := json.Marshal(answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			if err != nil {
				t.Fatal(err)
			}
			// The read began after the moment the merge enters verifying, so it counts at that entry.
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				_, err := record.NewStore().PutCheckRead(t.Context(), tx, record.CheckRead{Issue: waitRoot, Generation: waitGeneration,
					ReadAt: rig.now.Add(time.Hour), RecordedAt: rig.now, Answer: answer})
				return err
			})
			rig.mergeRoot()
			merged := rig.now
			if got := noticesOfKind(t, rig.pool, waitRoot, "close-waits"); len(got) != 1 {
				t.Fatalf("%s's close-waits notices after its last take = %+v, want one: the take enters verifying before its close", waitRoot, got)
			}
			if got := rig.statusWrites(waitRoot, "testing"); got != 1 {
				t.Fatalf("%s's testing status writes after its last take = %d, want one: the take enters verifying before its close", waitRoot, got)
			}
			if stored := rig.stored(waitRoot); !stored.Entered.Equal(merged) {
				t.Fatalf("%s's stored wait after its last take = %+v, want it entered at the merge, %s", waitRoot, stored, merged)
			}
			closedOnChecks(t, rig, waitRoot)
		})
	}
}

// closeReadProbe is a store that notes, at each read of issue's close (record.Store.NewestCheckRead,
// which closeWaitFrom makes and no other reader on a merge's path does), the phase the record holds
// issue in at that moment of the fact.
type closeReadProbe struct {
	record.Store
	issue  string
	phases []phase.Phase
}

func (p *closeReadProbe) NewestCheckRead(ctx context.Context, tx pgx.Tx, issue string) (*record.CheckRead, error) {
	if issue == p.issue {
		stood, err := p.Store.Issue(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		at := phase.Phase("")
		if stood != nil {
			at = stood.Phase
		}
		p.phases = append(p.phases, at)
	}
	return p.Store.NewestCheckRead(ctx, tx, issue)
}

// The close of an issue is read only once the issue stands in verifying: an early take (task a's
// merge while b still works) reads no close at all, and the issue-final take (b done at its merge,
// or a the plan's one task) reads it only after its move into verifying is written. GitHub's merge
// of a's own pull request at its merge makes the take, in a tree that runs and in a lingering
// tree. The final take's reads are the probe's control: the probe sees the reads a take makes.
// The fault this catches is a take that reads the close to choose its move before the core's
// outcome is written: the table's transition on the merge, or a lingering tree's take that reads
// the close before it applies the core's choice, even for an early take.
func TestTheCloseIsReadOnlyOnceTheLastTakeStandsInVerifying(t *testing.T) {
	t.Parallel()
	for _, tree := range []struct {
		name  string
		build func(t *testing.T, pool *pgxpool.Pool, sibling s5Sibling) (record.Issue, *Engine)
	}{
		{"running", func(t *testing.T, pool *pgxpool.Pool, sibling s5Sibling) (record.Issue, *Engine) {
			engine := noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), sibling)
			return root, engine
		}},
		{"lingering", func(t *testing.T, pool *pgxpool.Pool, sibling s5Sibling) (record.Issue, *Engine) {
			until := mergeCloseNow.Add(time.Hour)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 7, Status: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
			child := stepChildOn(t, pool, "LEGION-209", phase.Merging, func() {})
			s5Merges(t, pool, child, s5TaskA(record.TaskRunning, s5AtMergePlace), sibling)
			return child, New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
				Clock: func() time.Time { return mergeCloseNow }}, nil, testCore)
		}},
	} {
		for _, sibling := range s5Siblings() {
			t.Run(tree.name+"/"+sibling.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				issue, engine := tree.build(t, pool, sibling)
				probe := &closeReadProbe{Store: engine.store, issue: issue.Key}
				engine.store = probe
				if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", "s5-route-merged-a",
					intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 44, MergeSHA: "merge-a", HeadSHA: "head-a"}, engine, admissionStub{}); err != nil {
					t.Fatalf("apply a's merge: %v", err)
				}
				if a := mergeTaskState(t, pool, issue, "a"); a != record.TaskDone {
					t.Fatalf("after a's merge task a stands %q, want done: the core took its merge", a)
				}
				if sibling.early {
					if len(probe.phases) != 0 {
						t.Fatalf("a's early take read %s's close %d times, with the issue at %v; want no read: an early take reads no close",
							issue.Key, len(probe.phases), probe.phases)
					}
					return
				}
				if got := storedIssue(t, pool, issue.Key); got.Phase != phase.Verifying {
					t.Fatalf("after a's last take %s stands %s, want verifying", issue.Key, got.Phase)
				}
				if len(probe.phases) == 0 || slices.ContainsFunc(probe.phases, func(at phase.Phase) bool { return at != phase.Verifying }) {
					t.Fatalf("a's last take read %s's close with the issue at %v; want at least one read, each with the issue in verifying",
						issue.Key, probe.phases)
				}
			})
		}
	}
}

// The retro beside a merge the workflow core takes at the move into merging (retroMergedTask) is
// given before the take, and the take is the issue's last or an early one, which leaves the issue
// with its other tasks, so its words are true of both: the task's pull request merged before its
// merge started, no merger runs, and the retro neither moves the issue nor holds its close. The
// fault this catches is words that tell the agent the issue waits in verifying, which an early
// take never makes true.
func TestTheRetroBesideATakenMergeSaysNothingOfVerifying(t *testing.T) {
	t.Parallel()
	text := retroMergedTask(record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION"}, Standing{})
	const merged = "The pull request of this retro's task merged before its merge started, so no merger runs. The retro moves the issue nowhere and holds no close."
	if !strings.Contains(text, merged) {
		t.Fatalf("the retro beside a taken merge = %q, want it to say %q", text, merged)
	}
	for _, wrong := range []string{"verifying", "This issue is closed", "This issue is not closed", "the merger merges"} {
		if strings.Contains(text, wrong) {
			t.Fatalf("the retro beside a taken merge = %q, want it not to say %q: an early take leaves the issue with its other tasks", text, wrong)
		}
	}
}

// A take writes the outcome the workflow core chose, and a record that says otherwise fails the
// fact (tookAsChosen): a take before the issue's last never ends the issue, so an early take whose
// written issue stands done fails, as one whose issue stands in verifying does. The record here is
// a plan of a and b, both done at their merges, the issue done. The fault this catches is a check
// that reads verifying alone for an early take, under which an early take that ended the issue
// passes. Its control: the issue-final take on the same record fails too, since it is not in
// verifying.
func TestAnEarlyTakeWhoseRecordEndsTheIssueFailsTheFact(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), noCheckEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation, s5TaskA(record.TaskDone, s5AtMergePlace), *s5BesideA(record.TaskDone, s5AtMergePlace))
	if got := storedIssue(t, pool, root.Key); got.Phase != phase.Done {
		t.Fatalf("premise: %s stands %s with a and b done at their merges, want done", root.Key, got.Phase)
	}
	pr := &record.PullRequest{Repo: "sjawhar/legion", Number: 44}
	for _, tc := range []struct {
		final bool
		want  string
	}{{final: false, want: "before its last"}, {final: true, want: "the issue's last"}} {
		var took error
		onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
			_, took = engine.tookAsChosen(ctx, tx, s, pr, tc.final)
			return nil
		})
		if took == nil || !strings.Contains(took.Error(), tc.want) {
			t.Fatalf("a take (final %t) whose record stands %s done = %v, want it refused (%q)", tc.final, root.Key, took, tc.want)
		}
	}
}

// The engine's own move into merging hands the workflow core an own pull request already merged to
// main (handMergeEntry). Where the core holds the issue for its plan's unrecorded needs
// (corerun.ErrSubjectHeld), the core takes nothing, as it answers every other merge cause
// (pastTheSinksHold), and the move goes on as one the core took nothing at: the hand-over fails no
// fact. The record is the sinks hold's plan: a done, b running, every needs array empty. The fault
// this catches is the hold's refusal returned as the move's error, which fails the whole fact.
func TestAnEntryHandedToACoreThatHoldsThePlanTakesNothingAndFailsNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _, root, _ := seedSinks(t, pool, sinksCase{pool: migratedPool, passed: record.TaskDone})
	var (
		took   bool
		handed error
	)
	onTask(t, pool, engine, root.Key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.scopePullRequest(ctx, tx, s)
		if err != nil {
			return err
		}
		if pr == nil {
			return fmt.Errorf("premise: task b of %s holds no pull request", root.Key)
		}
		merged := *pr
		merged.State, merged.MergeSHA, merged.MergedAt = record.PullRequestMerged, "merge-b", stepClock
		took, handed = engine.handMergeEntry(ctx, tx, s, &merged)
		return nil
	})
	if handed != nil || took {
		t.Fatalf("the hand-over of b's merged pull request to a core that holds %s = taken %t, %v; want nothing taken and no error", root.Key, took, handed)
	}
}

// The owning architect's done on a held child whose task stood stopped at its merge takes that merge
// explicitly (takeMerge, through stoppedMergeVerifies), and keeps, as every take of the workflow
// core does (record.KeepTakenMerge), the mark of the merge the task took on the generation
// (record.TakenMergeSource, <issue>:<generation>:<task>:<repository>#<number>), in the same fact, so
// the core reads the task's work as on main (Task.TakenMerge). The merge of #43 can keep #43 as a's
// witness already (the core's keepWitness), so the case takes the child's marks away before the
// done, as a record kept before the daemon kept witnesses holds none: the take's own mark is then
// the one the record holds. The fault this catches is an explicit take that keeps no mark.
func TestTheArchitectsExplicitTakeKeepsTheTakenMergeMark(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `delete from processed_events where source = $1 and starts_with(event_id, $2)`,
			record.TakenMergeSource, waitChild+":")
		return err
	})
	architectsDone(rig)
	rig.stands(waitChild, phase.Verifying, "testing")
	if marks, want := childTakenMergeMarks(t, rig), []string{fmt.Sprintf("%s:%d:a:%s#%d", waitChild, waitGeneration, waitRepo, waitChildNumber)}; !slices.Equal(marks, want) {
		t.Fatalf("the taken merge marks of %s after its architect's done = %v, want %v", waitChild, marks, want)
	}
}

// A task that keeps a witness that its work is on main before its architect's explicit take (an
// earlier merge of its own pull request to main, which the workflow core keeps as its TakenMerge,
// keepWitness) keeps that one witness through the take: the record keeps one mark per task and
// generation, the first (record.KeepTakenMerge), and the take writes no second. The witness #42 is
// kept before GitHub's merge of #43, which then keeps no witness of its own. The fault this catches
// is an explicit take that marks its merge beside the witness, which the record refuses
// (record.KeepTakenMerge), failing the take.
func TestTheArchitectsExplicitTakeKeepsTheWitnessItsTaskHolds(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	witness := fmt.Sprintf("%s:%d:a:%s#%d", waitChild, waitGeneration, waitRepo, waitChildNumber-1)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := rig.engine.store.MarkProcessed(t.Context(), tx, record.TakenMergeSource, witness)
		return err
	})
	rig.mergeChild()
	architectsDone(rig)
	rig.stands(waitChild, phase.Verifying, "testing")
	if marks, want := childTakenMergeMarks(t, rig), []string{witness}; !slices.Equal(marks, want) {
		t.Fatalf("the taken merge marks of %s after its architect's done = %v, want the witness alone %v", waitChild, marks, want)
	}
}

// childTakenMergeMarks is each taken-merge mark the record holds for the wait rig's child, in id
// order.
func childTakenMergeMarks(t *testing.T, rig *waitRig) []string {
	t.Helper()
	var marks []string
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		marks, err = record.ProcessedUnder(t.Context(), tx, record.TakenMergeSource, waitChild+":")
		return err
	})
	return marks
}
