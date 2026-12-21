package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tests of this file give plans through register_plan to the daemon's own workflow
// (newWorkflowHarness), and read what the store holds after each give. The tree root LEGION-208
// stands at admitted; LEGION-209, the issue whose plan is given, and LEGION-211 and LEGION-212,
// whose architects are sub-architects of the tree while their issues stand in it, are members of
// it at generation 1 where a case records them. Dispatch holds childDoc, LEGION-209's document, at
// versions 1 to 3, each the one task a with the steps implementer, reviewer and acceptance:owner.

// planWorld is the harness of these tests: the server, the engine it applies facts with, and the
// architects of LEGION-208 (root), LEGION-211 (sub) and LEGION-212 (third).
type planWorld struct {
	h                *harness
	engine           *workflow.Engine
	root, sub, third liveClaim
}

// newPlanWorld is the world of these tests, with LEGION-211 and LEGION-212 members of the tree
// LEGION-208 at generation 1, and LEGION-209 too where recorded, before the architects' claims are
// made (seedMember); LEGION-209 not recorded is a backlog child of LEGION-208 in Dispatch. Each
// adjust changes the server's options (newWorkflowHarness).
func newPlanWorld(t *testing.T, recorded bool, adjust ...func(*Options)) planWorld {
	t.Helper()
	h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, adjust...)
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	h.handoffs.documents = map[string]string{childDoc: "LEGION-209"}
	h.handoffs.approvals = map[string]dispatch.Approval{childDoc: {State: "none", LatestVersion: 3}}
	h.handoffs.plans = map[string]dispatch.DocumentVersion{}
	parent := "LEGION-208"
	h.handoffs.issues = map[string]dispatch.Issue{
		"LEGION-208": {Key: "LEGION-208", Status: "todo", LastSeq: 7},
		"LEGION-209": {Key: "LEGION-209", Status: "backlog", Parent: &parent},
	}
	for version := 1; version <= 3; version++ {
		h.handoffs.givePlan(childDoc, version, taskBlock("a", "implementer reviewer acceptance:owner"))
	}
	members := []string{"LEGION-211", "LEGION-212"}
	if recorded {
		members = append(members, "LEGION-209")
	}
	for _, key := range members {
		seedMember(t, h, key, "LEGION-208")
	}
	return planWorld{h: h, engine: engine, root: newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect),
		sub: newLiveClaimIn(t, h, "LEGION-208", "LEGION-211", claim.RoleArchitect), third: newLiveClaimIn(t, h, "LEGION-208", "LEGION-212", claim.RoleArchitect)}
}

// planAnswer is register_plan's answer to version of childDoc, as the route answers a give it took
// or answers as taken: the plan given, the tasks the version added (`added`, the contract entry
// 20261204223640 several-tasks), added the list's members as JSON ("" for none), its task a, which
// needs none, and the act task a stands at where it runs (`running`, the contract entry
// 20261125174555 running-step), running "" for a task a that does not run.
func planAnswer(version int, added, running string) string {
	task := `{"id":"a","steps":["implementer","reviewer","acceptance:owner"],"needs":[]`
	if running != "" {
		task += `,"running":[` + running + `]`
	}
	return `{"plan":{"version":` + strconv.Itoa(version) + `,"added":[` + added + `],"tasks":[` + task + `}]}}`
}

// atImplementer is the act task a stands at once its issue's first step ran: step 1, the
// implementer.
const atImplementer = `{"kind":"step","place":1,"role":"implementer"}`

// addsA is the `added` of a version of childDoc that holds task a over a plan that does not: each
// version of childDoc holds task a alone, so its first take at a generation adds a, and a give of
// it again as the version in force is answered what that first take recorded.
const addsA = `"a"`

// taken fails unless giver's give of version of childDoc for LEGION-209 is answered 200 with the
// plan, its task a not running, and a among the tasks it added (addsA).
func (w planWorld) taken(t *testing.T, giver liveClaim, version int, why string) {
	t.Helper()
	w.takenAnswer(t, giver, version, planAnswer(version, addsA, ""), why)
}

// takenRunning is taken for a give once the issue's first step ran, so the answer names task a
// running at step 1 (atImplementer).
func (w planWorld) takenRunning(t *testing.T, giver liveClaim, version int, why string) {
	t.Helper()
	w.takenAnswer(t, giver, version, planAnswer(version, addsA, atImplementer), why)
}

// takenAnswer fails unless giver's give of version of childDoc for LEGION-209 is answered 200 with
// want.
func (w planWorld) takenAnswer(t *testing.T, giver liveClaim, version int, want, why string) {
	t.Helper()
	answer := registerPlan(w.h, giver.grant(t), "LEGION-209", childDoc, version)
	if body := strings.TrimSpace(answer.Body.String()); answer.Code != http.StatusOK || body != want {
		t.Fatalf("version %d given by %s = %d %s, want 200 with %s: %s", version, giver.token, answer.Code, body, want, why)
	}
}

// leaves makes key a root of its own, so its architect owns no issue of the tree LEGION-208 any
// more (record.ArchitectOfTree).
func (w planWorld) leaves(t *testing.T, key string) {
	t.Helper()
	seedIssueAt(t, w.h, key, phase.Admitted)
}

// firstStep starts the first step of LEGION-209 as admission's line does (workflow's
// StartFirstPhase), under the fact lock, in a transaction of its own with the commit scope a fact's
// application gives the engine (Engine.OpenFact, Engine.SettleFact).
func (w planWorld) firstStep(t *testing.T) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		issue, err := record.NewStore().Issue(ctx, tx, "LEGION-209")
		if err != nil || issue == nil {
			return errors.Join(err, errors.New("LEGION-209 is not recorded"))
		}
		ctx = w.engine.OpenFact(ctx)
		if err := w.engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
			return err
		}
		return w.engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start the first step of LEGION-209: %v", err)
	}
}

// versionRow is one version of a plan as issue_plans holds it: its number, its document, the giver
// it names last and the givers before it.
type versionRow struct {
	Version  int
	Document string
	Giver    string
	Earlier  []string
}

// versionsOf is every version of the plan of LEGION-209 at generation, in version order.
func (w planWorld) versionsOf(t *testing.T, generation uint64) []versionRow {
	t.Helper()
	rows, err := w.h.store.Pool().Query(context.Background(), `select version, artifact_id, given_by, earlier_givers
		from issue_plans where issue = 'LEGION-209' and generation = $1 order by version`, int64(generation))
	if err != nil {
		t.Fatalf("read the versions of LEGION-209: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[versionRow])
	if err != nil {
		t.Fatalf("read the versions of LEGION-209: %v", err)
	}
	for i := range versions {
		if len(versions[i].Earlier) == 0 {
			versions[i].Earlier = nil
		}
	}
	return versions
}

// tasksOf is the task of each row of plan_tasks of LEGION-209 at generation, in task order.
func (w planWorld) tasksOf(t *testing.T, generation uint64) []string {
	t.Helper()
	rows, err := w.h.store.Pool().Query(context.Background(), `select task from plan_tasks
		where issue = 'LEGION-209' and generation = $1 order by task`, int64(generation))
	if err != nil {
		t.Fatalf("read the tasks of LEGION-209: %v", err)
	}
	tasks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tasks of LEGION-209: %v", err)
	}
	return tasks
}

// defaultVersion is the version the first step writes for the project's default steps: version
// 0, of no document and no giver.
var defaultVersion = versionRow{}

// ownersVersion is version of childDoc as the store holds it: giver the giver it added last
// (given_by), and earlier the givers it added before, in the order it added them.
func ownersVersion(version int, giver liveClaim, earlier ...liveClaim) versionRow {
	row := versionRow{Version: version, Document: childDoc, Giver: string(giver.token)}
	for _, before := range earlier {
		row.Earlier = append(row.Earlier, string(before.token))
	}
	return row
}

// phaseOf is the phase LEGION-209 stands in.
func (w planWorld) phaseOf(t *testing.T) phase.Phase {
	t.Helper()
	got := recordedChild(t, w.h, "LEGION-209")
	if got == nil {
		t.Fatal("LEGION-209 is not recorded")
	}
	return got.Phase
}

// notTaken is the reason of each plan-not-taken notice the outbox holds for LEGION-209.
func (w planWorld) notTaken(t *testing.T) []string {
	t.Helper()
	rows, err := w.h.store.Pool().Query(context.Background(), `select payload->>'reason' from outbox
		where issue = 'LEGION-209' and kind = 'notice' and payload->>'kind' = 'plan-not-taken' order by id`)
	if err != nil {
		t.Fatalf("read the plan-not-taken notices: %v", err)
	}
	reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the plan-not-taken notices: %v", err)
	}
	return reasons
}

// A version that a first step passed over is no duplicate of the give that was passed over, though
// a give of it again has that give's id: the store no longer holds the version, so the give is
// judged as any version is and stored, with its task a in place of the default steps' task. Here
// the sub-architect gives version 1 for LEGION-209, its own issue then stands in a tree of its own,
// so LEGION-209's first step passes the version over and runs the default steps, and the default
// task is stopped; then version 1 is given again at the same generation by the root's architect, or
// by the sub-architect once its issue is in the tree again.
//
// The fault it catches is a give answered as taken for its id alone, which stores nothing (its
// control: intake.ApplyFact answering a PlanGiven whose id is marked as a duplicate, under which the
// default steps stay). The second row's fault is an id that names the giver (its control: the
// route's id naming the giver's claim, with intake.ApplyFact answering a marked id as a duplicate,
// under which the first row passes and the second stores nothing).
func TestAPlanVersionPassedOverIsStoredWhenGivenAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		giver func(w planWorld) liveClaim
		back  bool
	}{
		{"by a new owner", func(w planWorld) liveClaim { return w.root }, false},
		{"by its owner again", func(w planWorld) liveClaim { return w.sub }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.taken(t, w.sub, 1, "premise: the sub-architect's version 1")
			w.leaves(t, "LEGION-211")
			w.firstStep(t)
			if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, []versionRow{defaultVersion}) {
				t.Fatalf("premise: after its first step LEGION-209 holds %+v, want the default steps alone", got)
			}
			if tc.back {
				seedMember(t, w.h, "LEGION-211", "LEGION-208")
			}
			giver := tc.giver(w)
			if stopped := stopTask(w.h, giver.grant(t), "LEGION-209", plan.DefaultTask); stopped.Code != http.StatusOK {
				t.Fatalf("stop the default steps = %d %s, want 200", stopped.Code, stopped.Body)
			}

			w.takenRunning(t, giver, 1, "the version passed over is judged again and stored")
			if got, want := w.versionsOf(t, 1), []versionRow{defaultVersion, ownersVersion(1, giver)}; !reflect.DeepEqual(got, want) {
				t.Errorf("LEGION-209 holds %+v at generation 1, want %+v", got, want)
			}
			if got := w.tasksOf(t, 1); !slices.Equal(got, []string{"a"}) {
				t.Errorf("LEGION-209 holds the tasks %q at generation 1, want [a]: the version's task, and the default steps' task gone", got)
			}
		})
	}
}

// A give of the version in force is answered as taken, 200 with the plan, and stores no plan row,
// whoever gives it and whatever id it has: the sub-architect's version 1 given again by itself,
// which changes no row, and by the root's architect, which the version then names as its last
// giver, the one change; and version 1 given for LEGION-209 before the daemon recorded it, which
// LEGION-209's first step carried to generation 1, given again there under an id never marked,
// whose mark is the one change. Each table's rows are read whole before and after
// (testdb.TableRows), so a row changed in place counts.
//
// The faults it catches: a give of the version in force judged as a later version (its control:
// versionRefusal taking no give as the version in force, sameVersion false, under which each give
// is refused 409 PLAN_VERSION_OLD), and a give of it that writes its row again (its control:
// record.Store.AddPlanGiver without its guard, under which a giver's give again rewrites the
// version's givers and the time it was given, in place, which a count of rows does not see).
func TestAGiveOfTheVersionInForceStoresNothing(t *testing.T) {
	t.Run("taken at the issue's generation, given again by its giver and by another owner", func(t *testing.T) {
		w := newPlanWorld(t, true)
		w.taken(t, w.sub, 1, "premise: the sub-architect's version 1")
		before := testdb.TableRows(t, w.h.store.Pool())
		w.taken(t, w.sub, 1, "the sub-architect gives the version it gave")
		again := testdb.TableRows(t, w.h.store.Pool())
		if changed := testdb.ChangedTables(before, again); len(changed) != 0 {
			t.Errorf("the sub-architect's give again changed the rows of %q, want no table changed", changed)
		}
		w.taken(t, w.root, 1, "the root's architect gives the version the sub-architect gave")
		if changed := testdb.ChangedTables(again, testdb.TableRows(t, w.h.store.Pool())); !slices.Equal(changed, []string{"issue_plans"}) {
			t.Errorf("the root's architect's give changed the rows of %q, want issue_plans alone: the giver it adds", changed)
		}
		if got, want := w.versionsOf(t, 1), []versionRow{ownersVersion(1, w.root, w.sub)}; !reflect.DeepEqual(got, want) {
			t.Errorf("LEGION-209 holds %+v, want %+v: version 1 given by both owners", got, want)
		}
	})

	t.Run("given at generation 0 and carried to the issue's generation by its first step", func(t *testing.T) {
		w := newPlanWorld(t, false)
		w.taken(t, w.root, 1, "premise: version 1 given before the daemon recorded LEGION-209")
		seedMember(t, w.h, "LEGION-209", "LEGION-208")
		w.firstStep(t)
		if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, []versionRow{ownersVersion(1, w.root)}) {
			t.Fatalf("premise: after its first step LEGION-209 holds %+v at generation 1, want version 1 carried from generation 0", got)
		}
		before := testdb.TableRows(t, w.h.store.Pool())
		w.takenRunning(t, w.root, 1, "the first step carried version 1 to generation 1, where the give names it")
		// The give's id, which names generation 1, was never marked: the give marks it, and
		// writes nothing else.
		if changed := testdb.ChangedTables(before, testdb.TableRows(t, w.h.store.Pool())); !slices.Equal(changed, []string{"processed_events"}) {
			t.Errorf("the give again changed the rows of %q, want processed_events alone: its mark", changed)
		}
	})
}

// A give of a version below the version in force is refused 409 PLAN_VERSION_OLD, whatever its
// id, and stores nothing: version 1, which LEGION-209's first step carried to generation 1 with
// version 2 from generation 0, given there under an id never marked; and version 1 taken at
// generation 1 and given again, under the id of its own take, once version 2 is in force there.
//
// The fault it catches is a version the store holds answered as taken though a later version is in
// force (its control: versionRefusal taking a held version at or below the one in force as taken,
// under which both gives answer 200 with version 1's plan while version 2 runs).
func TestAGiveOfAVersionBelowThePlanInForceIsRefusedWhateverItsID(t *testing.T) {
	for _, tc := range []struct {
		name  string
		given func(t *testing.T, w planWorld)
	}{
		{"carried from generation 0, under an id never marked", func(t *testing.T, w planWorld) {
			w.taken(t, w.root, 1, "premise: version 1 at generation 0")
			w.takenAnswer(t, w.root, 2, planAnswer(2, "", ""), "premise: version 2 at generation 0, which adds no task over version 1")
			seedMember(t, w.h, "LEGION-209", "LEGION-208")
			w.firstStep(t)
		}},
		{"taken at the issue's generation, under the id of its own take", func(t *testing.T, w planWorld) {
			seedMember(t, w.h, "LEGION-209", "LEGION-208")
			w.taken(t, w.root, 1, "premise: version 1 at generation 1")
			w.takenAnswer(t, w.root, 2, planAnswer(2, "", ""), "premise: version 2 at generation 1, which adds no task over version 1")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, false)
			tc.given(t, w)
			before := testdb.TableRows(t, w.h.store.Pool())
			refusedSaying(t, registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1), http.StatusConflict, "PLAN_VERSION_OLD",
				"the plan in force of LEGION-209 is version 2, and Legion takes only a later version: version 1 changed nothing.")
			if changed := testdb.ChangedTables(before, testdb.TableRows(t, w.h.store.Pool())); len(changed) != 0 {
				t.Errorf("the refused give changed the rows of %q, want no table changed", changed)
			}
		})
	}
}

// Before LEGION-209's first step, a version in force that only an earlier owner gave is passed over
// at the give, by the rule its first step reads (record.GivenByEarlierOwners): the owner's give is
// judged as the generation's first plan, stored as the owner's, and run by the first step, which
// tells nobody that a plan was not taken. Here the sub-architect gives a version, its issue then
// stands in a tree of its own, and the root's architect gives the same version, or a lower one.
//
// The faults it catches: the same version answered as taken while it stays the earlier owner's, so
// the first step passes it over and runs the default steps, and the lower version refused
// PLAN_VERSION_OLD against the earlier owner's version (one control for both: versionRefusal
// reading no earlier owner's plan at the give, under which the same version keeps the departed
// sub-architect as a giver and the lower version is refused).
func TestAnOwnersGiveOverAnEarlierOwnersVersionIsStoredAndRuns(t *testing.T) {
	for _, tc := range []struct {
		name           string
		earlier, given int
	}{
		{"the same version", 1, 1},
		{"a lower version", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.taken(t, w.sub, tc.earlier, "premise: the sub-architect's version")
			w.leaves(t, "LEGION-211")

			w.taken(t, w.root, tc.given, "the root's architect's version")
			if got, want := w.versionsOf(t, 1), []versionRow{ownersVersion(tc.given, w.root)}; !reflect.DeepEqual(got, want) {
				t.Fatalf("LEGION-209 holds %+v at generation 1, want %+v: the root's architect's version alone", got, want)
			}
			w.firstStep(t)
			if got := w.phaseOf(t); got != phase.Implementing {
				t.Errorf("LEGION-209 after its first step stands in %s, want implementing, the first step of the root's architect's version", got)
			}
			if got := w.notTaken(t); len(got) != 0 {
				t.Errorf("the plan-not-taken notices of LEGION-209 = %q, want none", got)
			}
		})
	}
}

// A version that one of its givers gave while it owned the issue is that giver's while it owns the
// issue, whoever else gave it (record.GivenByOwner): the root's architect gives version 1, the
// sub-architect gives it again, which the version then names as its last giver, and the
// sub-architect's issue stands in a tree of its own before LEGION-209's first step. The first step
// runs version 1 and tells nobody that a plan was not taken: the root's architect still owns the
// issue, and was told version 1 was taken.
//
// The fault it catches is a version judged by its last giver alone (its control: record.GivenByOwner
// reading given_by alone, as a release before this one does, under which the first step passes the
// version over and runs the default steps).
func TestAVersionRunsWhileOneOfItsGiversOwnsTheIssue(t *testing.T) {
	w := newPlanWorld(t, true)
	w.taken(t, w.root, 1, "the root's architect's version 1")
	w.taken(t, w.sub, 1, "the sub-architect's give of the same version")
	if got, want := w.versionsOf(t, 1), []versionRow{ownersVersion(1, w.sub, w.root)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("LEGION-209 holds %+v, want %+v", got, want)
	}
	w.leaves(t, "LEGION-211")

	w.firstStep(t)
	if got := w.phaseOf(t); got != phase.Implementing {
		t.Errorf("LEGION-209 after its first step stands in %s, want implementing, the first step of version 1", got)
	}
	if got := w.notTaken(t); len(got) != 0 {
		t.Errorf("the plan-not-taken notices of LEGION-209 = %q, want none", got)
	}
}

// A version every giver of which owns the issue no more is passed over: at LEGION-209's first
// step, which runs the default steps and tells the root's architect in one notice that names the
// version and every one of its givers; or at the root's architect's give of that version before the
// first step, which stores it as the root's architect's alone. The sub-architects of LEGION-211 and
// LEGION-212 each give version 1, and both issues then stand in trees of their own.
//
// The faults it catches: a notice that names one giver of the version (its control: giversOf
// naming the last giver alone), and a version passed over at the give that keeps the givers who left
// (its control: versionRefusal reading no earlier owner's plan at the give, under which addGiver
// adds the root's architect to the two who left).
func TestAVersionEveryGiverOfWhichLeftIsPassedOver(t *testing.T) {
	given := func(t *testing.T) planWorld {
		t.Helper()
		w := newPlanWorld(t, true)
		w.taken(t, w.sub, 1, "premise: the sub-architect of LEGION-211's version 1")
		w.taken(t, w.third, 1, "premise: the sub-architect of LEGION-212's give of the same version")
		w.leaves(t, "LEGION-211")
		w.leaves(t, "LEGION-212")
		return w
	}

	t.Run("at the first step", func(t *testing.T) {
		w := given(t)
		w.firstStep(t)
		if got := w.phaseOf(t); got != phase.Planning {
			t.Errorf("LEGION-209 after its first step stands in %s, want planning, the first of the default steps", got)
		}
		want := []string{"The first step of LEGION-209 took no plan of an earlier owner: version 1 of document " + childDoc + ", given by " +
			string(w.third.token) + " and " + string(w.sub.token) + ". It runs the default steps. To run a plan it did not take, give it again with register_plan as your own."}
		if got := w.notTaken(t); !slices.Equal(got, want) {
			t.Errorf("the plan-not-taken notices of LEGION-209 = %q, want %q", got, want)
		}
	})

	t.Run("at the owner's give", func(t *testing.T) {
		w := given(t)
		w.taken(t, w.root, 1, "the root's architect's give of the version passed over")
		if got, want := w.versionsOf(t, 1), []versionRow{ownersVersion(1, w.root)}; !reflect.DeepEqual(got, want) {
			t.Errorf("LEGION-209 holds %+v, want %+v: the root's architect's version alone", got, want)
		}
	})
}

// The givers of a version of a plan given for LEGION-209 before the daemon recorded it, at
// generation 0, are the owners the route judged by Dispatch's chain (planOwner): a give by another
// owner adds that owner, and a give by a giver writes nothing. Here the sub-architect gives version
// 1, the root's architect gives it, and the sub-architect's give is delivered again: it is a
// giver, so nothing is written and the version names the root's architect as its last giver still.
//
// The fault it catches is a give that writes its giver again on a second delivery (its control:
// record.Store.AddPlanGiver without its guard, adding a giver the version names already, under
// which the second delivery makes the sub-architect the last giver again).
func TestAGiversGiveAgainAtGenerationZeroWritesNothing(t *testing.T) {
	w := newPlanWorld(t, false)
	w.taken(t, w.sub, 1, "the sub-architect's version 1")
	w.taken(t, w.root, 1, "the root's architect's give of the same version")
	want := []versionRow{ownersVersion(1, w.root, w.sub)}
	if got := w.versionsOf(t, 0); !reflect.DeepEqual(got, want) {
		t.Fatalf("LEGION-209 holds %+v at generation 0, want %+v", got, want)
	}
	before := testdb.TableRows(t, w.h.store.Pool())

	w.taken(t, w.sub, 1, "the sub-architect's give delivered again")
	if got := w.versionsOf(t, 0); !reflect.DeepEqual(got, want) {
		t.Errorf("after the second delivery LEGION-209 holds %+v at generation 0, want %+v unchanged", got, want)
	}
	if changed := testdb.ChangedTables(before, testdb.TableRows(t, w.h.store.Pool())); len(changed) != 0 {
		t.Errorf("the second delivery changed the rows of %q, want no table changed", changed)
	}
}

// handedOver writes LEGION-209 as a hand-over writes it (admit's readmit): a root of its own, at
// generation 2, recorded as having left its old tree. With its run, its plan of generation 1
// is carried to generation 2 with each task where it stood (record.Store.CarryPlan, carried), and
// it stands over those rows in the phase it ran in; without, it stands at admitted and nothing is
// carried (recordtest.SeedAt).
func (w planWorld) handedOver(t *testing.T, run bool) {
	t.Helper()
	at := phase.Admitted
	if run {
		at = phase.Implementing
	}
	if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if run {
			if err := record.NewStore().CarryPlan(ctx, tx, "LEGION-209", 1, 2, true); err != nil {
				return err
			}
		}
		_, err := recordtest.SeedAt(ctx, tx, record.NewStore(), record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: "LEGION-209", Project: testProject, Title: "LEGION-209", Generation: 2,
			Status: "in_progress", HandedOver: true, HandedOverFrom: "LEGION-208"}, at)
		return err
	}); err != nil {
		t.Fatalf("hand LEGION-209 over: %v", err)
	}
}

// The plan of a hand-over that carries its run is the plan that run walks (admit's readmit carries
// it with each task where it stood), so the new owner's give of its version in force is answered
// as taken, stores no plan row, and adds the new owner to the version's givers, the one change of
// the store beside the mark of its id (testdb.TableRows). A hand-over that
// carries no run carries no plan, so the new owner's give of the same version is the new
// generation's first plan, and is stored. The root's architect gives version 1 for LEGION-209 at
// generation 1, the run starts there or does not, and LEGION-209 is then handed over as a root of
// its own at generation 2, whose owner is its own architect.
//
// The fault it catches is the carried version refused PLAN_VERSION_OLD to the owner of the run
// that walks it (its control: versionRefusal taking no give as the version in force, sameVersion
// false).
func TestTheNewOwnersGiveOfAHandedOverVersion(t *testing.T) {
	t.Run("a hand-over that carries its run", func(t *testing.T) {
		w := newPlanWorld(t, true)
		w.taken(t, w.root, 1, "premise: the root's architect's version 1")
		w.firstStep(t)
		w.handedOver(t, true)
		owner := newLiveClaim(t, w.h, "LEGION-209", claim.RoleArchitect)
		before := testdb.TableRows(t, w.h.store.Pool())

		w.takenRunning(t, owner, 1, "the version the carried run walks")
		// The give's id, which names generation 2, was never marked: the give marks it, adds the
		// new owner to the version's givers, and writes nothing else.
		if changed := testdb.ChangedTables(before, testdb.TableRows(t, w.h.store.Pool())); !slices.Equal(changed, []string{"issue_plans", "processed_events"}) {
			t.Errorf("the give changed the rows of %q, want issue_plans and processed_events alone: the giver and the mark", changed)
		}
		if got, want := w.versionsOf(t, 2), []versionRow{ownersVersion(1, owner, w.root)}; !reflect.DeepEqual(got, want) {
			t.Errorf("LEGION-209 holds %+v at generation 2, want %+v", got, want)
		}
	})

	t.Run("a hand-over that carries no run", func(t *testing.T) {
		w := newPlanWorld(t, true)
		w.taken(t, w.root, 1, "premise: the root's architect's version 1")
		w.handedOver(t, false)
		owner := newLiveClaim(t, w.h, "LEGION-209", claim.RoleArchitect)

		w.taken(t, owner, 1, "the new generation's first plan")
		if got, want := w.versionsOf(t, 2), []versionRow{ownersVersion(1, owner)}; !reflect.DeepEqual(got, want) {
			t.Errorf("LEGION-209 holds %+v at generation 2, want %+v", got, want)
		}
	})
}

// daemonHandlers is the chain the daemon applies a fact with (internal/daemon's workflow
// handlers): Dispatch's blocker mirror (blockers.Mirror, which no PlanGiven moves), the workflow
// (workflow.Engine, which judges and stores a plan and tells its workers), and admission
// (admit.Admission, which promotes its waiting line on every fact).
func daemonHandlers(engine *workflow.Engine) []intake.Handler {
	records, log := record.NewStore(), slog.New(slog.NewTextHandler(io.Discard, nil))
	return []intake.Handler{blockers.NewMirror(records, testProject), engine, admit.New(records, engine, 8, testProject, log)}
}

// A second delivery of a give that was stored and is in force writes nothing, through every handler
// the daemon applies a fact with (daemonHandlers): no plan row, no notice to a worker that a version
// reached it, no outbox row, no message on the issue and no row changed in place, which every
// table's rows, read whole before and after (testdb.TableRows), hold. Its id stays marked, so a
// daemon of the release before, after a way back, reads it as a give already applied. The give is
// the root's architect's version 1, after LEGION-209's first step ran the default steps and the
// default task was stopped, so its first delivery stores the version and starts its task again,
// which writes rows and tells its worker.
//
// The faults it catches: a second delivery applied as a first one (its control: planGiven writing
// a give of the version in force as a later version, under which the second delivery's write is
// refused as a version stored already, and the delivery fails), and a second delivery that writes
// its row again (its control: record.Store.AddPlanGiver without its guard, under which the second
// delivery rewrites the version's givers and the time it was given, in place, which a count of rows
// does not see).
func TestASecondDeliveryOfAStoredGiveWritesNothing(t *testing.T) {
	w := newPlanWorld(t, true)
	w.firstStep(t)
	if stopped := stopTask(w.h, w.root.grant(t), "LEGION-209", plan.DefaultTask); stopped.Code != http.StatusOK {
		t.Fatalf("stop the default steps = %d %s, want 200", stopped.Code, stopped.Body)
	}
	const id = "plan:LEGION-209:1:" + childDoc + ":1"
	fact := intake.PlanGiven{Issue: "LEGION-209", Generation: 1, GivenBy: w.root.token, Plan: plan.Plan{ArtifactID: childDoc, Version: 1,
		Tasks: []plan.Task{{ID: "a", Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}, Text: "Do the change."}}}}
	deliver := func(what string) map[string]string {
		t.Helper()
		result, err := intake.ApplyFact(context.Background(), w.h.store.Pool(), "api", id, fact, daemonHandlers(w.engine)...)
		if err != nil || result.Refusal != nil || result.Duplicate {
			t.Fatalf("%s = %+v, %v, want it applied with no refusal", what, result, err)
		}
		return testdb.TableRows(t, w.h.store.Pool())
	}
	before := testdb.TableRows(t, w.h.store.Pool())
	first := deliver("the first delivery")
	if changed := testdb.ChangedTables(before, first); len(changed) == 0 {
		t.Fatal("premise: the first delivery changed no table, want the version stored and its task started")
	}
	if changed := testdb.ChangedTables(first, deliver("the second delivery")); len(changed) != 0 {
		t.Errorf("the second delivery changed the rows of %q, want no table changed", changed)
	}
	assertProcessedEvent(t, w.h, id)
}

func (w planWorld) seedMergeWithoutAcceptance(t *testing.T, state record.TaskState) {
	t.Helper()
	if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 1, ArtifactID: childDoc,
			Source: record.PlanSourceOwner, GivenBy: w.root.token, GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: "LEGION-209", Generation: 1, Task: "a", PlanVersion: 1,
			BlockText: "Do the change.", State: state}
		if state == record.TaskRunning {
			task.Place = record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		}
		steps := []record.PlanStep{
			{Issue: "LEGION-209", Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: "LEGION-209", Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview},
		}
		return record.NewStore().PutPlan(ctx, tx, version, []record.PlanTask{task}, steps)
	}); err != nil {
		t.Fatalf("store the previously registered plan: %v", err)
	}
}

func TestAWaitingMergeTaskInAStoredPlanStartsWithoutFinalAcceptance(t *testing.T) {
	w := newPlanWorld(t, true)
	w.seedMergeWithoutAcceptance(t, record.TaskWaiting)
	w.firstStep(t)
	if got := w.phaseOf(t); got != phase.Implementing {
		t.Fatalf("LEGION-209 started in %s, want implementing from its stored plan", got)
	}
	if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, []versionRow{ownersVersion(1, w.root)}) {
		t.Fatalf("start changed the plan in force: %+v", got)
	}
	if got := w.notTaken(t); len(got) != 0 {
		t.Fatalf("the already registered plan raised a plan-not-taken notice: %v", got)
	}
}

func TestRegisterPlanChecksFinalAcceptanceWhenTheTaskCanChange(t *testing.T) {
	const legacy = "implementer reviewer"
	const compliant = "implementer reviewer acceptance:owner"
	acceptance := PlanReason{Task: "a", Reason: "task a merges, so its last step must be acceptance:owner."}
	// taken is a role block whose name Legion defines, a second refusal that changes no task.
	taken := dispatch.DocumentBlock{ID: "reviewer", Type: plan.RoleBlockType, Attributes: map[string]string{"type": "testing"}, Text: "Check."}
	for _, tc := range []struct {
		name      string
		state     record.TaskState
		version   int
		steps     string
		roleTaken bool
		wantCode  int
	}{
		{name: "first give", version: 1, steps: legacy, wantCode: http.StatusConflict},
		{name: "same version in force", state: record.TaskWaiting, version: 1, steps: legacy, wantCode: http.StatusOK},
		{name: "waiting task still lacks acceptance", state: record.TaskWaiting, version: 2, steps: legacy, wantCode: http.StatusConflict},
		{name: "waiting task gains acceptance", state: record.TaskWaiting, version: 2, steps: compliant, wantCode: http.StatusOK},
		{name: "carry the running task", state: record.TaskRunning, version: 2, steps: legacy, wantCode: http.StatusOK},
		{name: "carry the done task", state: record.TaskDone, version: 2, steps: legacy, wantCode: http.StatusOK},
		{name: "waiting task beside another refusal", state: record.TaskWaiting, version: 2, steps: legacy, roleTaken: true, wantCode: http.StatusConflict},
		{name: "carried running task beside another refusal", state: record.TaskRunning, version: 2, steps: legacy, roleTaken: true, wantCode: http.StatusConflict},
		{name: "carried done task beside another refusal", state: record.TaskDone, version: 2, steps: legacy, roleTaken: true, wantCode: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			if tc.state != "" {
				w.seedMergeWithoutAcceptance(t, tc.state)
			}
			w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", legacy))
			if tc.roleTaken {
				w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", tc.steps), taken)
			} else {
				w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", tc.steps))
			}
			before := testdb.TableRows(t, w.h.store.Pool())
			answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, tc.version)
			if answer.Code != tc.wantCode {
				t.Fatalf("register_plan version %d = %d %s, want %d", tc.version, answer.Code, answer.Body, tc.wantCode)
			}
			changed := testdb.ChangedTables(before, testdb.TableRows(t, w.h.store.Pool()))
			if tc.wantCode == http.StatusConflict {
				if tc.roleTaken {
					var refusal PlanRefusal
					decodeInto(t, answer, &refusal)
					named := slices.Contains(refusal.Reasons, acceptance)
					other := slices.ContainsFunc(refusal.Reasons, func(r PlanReason) bool { return r.Task == "" })
					if refusal.Code != "PLAN_REFUSED" || !other || named != (tc.state == record.TaskWaiting) {
						t.Fatalf("register_plan version 2 of a %s task = %+v, want the role's refusal and the acceptance reason only where the version can change a", tc.state, refusal)
					}
				} else {
					assertPlanRefused(t, answer, acceptance)
				}
				if len(changed) != 0 {
					t.Fatalf("refused give changed the rows of %q", changed)
				}
				return
			}
			if tc.version == 1 {
				if !slices.Equal(changed, []string{"processed_events"}) {
					t.Fatalf("give again changed the rows of %q, want the delivery record only", changed)
				}
			} else if got := w.versionsOf(t, 1); len(got) != 2 || got[1].Version != 2 {
				t.Fatalf("the version in force was not advanced to 2: %+v", got)
			}
			var accepted PlanRegisterResponse
			decodeInto(t, answer, &accepted)
			if len(accepted.Plan.Tasks) != 1 || !slices.Equal(accepted.Plan.Tasks[0].Steps, strings.Fields(tc.steps)) {
				t.Fatalf("register_plan returned %+v, want task a with %q", accepted.Plan.Tasks, tc.steps)
			}
			if tc.version == 2 && tc.steps == legacy {
				stored, err := store.ReadOnly(t.Context(), w.h.store.Pool(), "read the carried task", func(ctx context.Context, tx pgx.Tx) (*record.StoredPlan, error) {
					return record.NewStore().Plan(ctx, tx, "LEGION-209", 1)
				})
				if err != nil || stored == nil {
					t.Fatalf("read the carried plan: %v, %v", stored, err)
				}
				task, _ := stored.TaskOf("a")
				steps := []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}
				if task.State != tc.state || !slices.Equal(record.NamedSteps(stored.Steps["a"]), steps) {
					t.Fatalf("carried task = %s, steps %+v, want %s and %+v", task.State, stored.Steps["a"], tc.state, steps)
				}
			}
		})
	}
}

// countedPlans is the record store with each read of a plan in force (Plan) counted.
type countedPlans struct {
	record.Store
	reads int
}

func (c *countedPlans) Plan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*record.StoredPlan, error) {
	c.reads++
	return c.Store.Plan(ctx, tx, issue, generation)
}

// A refused plan can hold many merging tasks without the acceptance, and the check asks carried of
// each. Version 2 gives four tasks no task needs, so each merges and the plan is refused for its
// sinks and merges; register_plan reads the plan in force once for the four, leaves out the
// acceptance reason of a, which that plan carries running, and names it for b, c and d.
func TestARefusedPlanOfManyMergingTasksReadsThePlanInForceOnce(t *testing.T) {
	counted := &countedPlans{}
	w := newPlanWorld(t, true, func(o *Options) { counted.Store, o.Record = o.Record, counted })
	w.seedMergeWithoutAcceptance(t, record.TaskRunning)
	const legacy = "implementer reviewer"
	w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", legacy), taskBlock("b", legacy), taskBlock("c", legacy), taskBlock("d", legacy))
	answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2)
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	var named []string
	for _, reason := range refusal.Reasons {
		if strings.HasSuffix(reason.Reason, "merges, so its last step must be acceptance:owner.") {
			named = append(named, reason.Task)
		}
	}
	if answer.Code != http.StatusConflict || !slices.Equal(named, []string{"b", "c", "d"}) || counted.reads != 1 {
		t.Fatalf("register_plan = %d %s after %d reads of the plan in force, want 409 naming the acceptance of b, c and d after one",
			answer.Code, answer.Body, counted.reads)
	}
}

// The plan in force of LEGION-209 is version 1 of childDoc. Task a ends in owner acceptance but
// has no attester: a release before the attestation check took it from the root's architect.
// The workflow compares later versions with it (compareVersion, plan.UnattestedSince). Version 2
// is taken if a is unchanged or gains an attester. If it changes a and leaves it unattested,
// register_plan refuses it naming a, and the workflow stores nothing. The workflow's own tests
// read the line each give logs.
func TestTheWorkflowTakesAVersionThatLeavesATaskNoStepAttestsAsItWas(t *testing.T) {
	reason := PlanReason{Task: "a", Reason: "task a has no step that attests its work: add a tester or reviewer step after its last step of the type implementation, " +
		"implementer at step 1, or a task that needs a with a tester or reviewer step and no step of the type implementation."}
	for _, tc := range []struct {
		name    string
		steps   string // the steps of task a in version 2
		refused bool
	}{
		{name: "a version that leaves a as it was", steps: "implementer acceptance:owner"},
		{name: "a version that changes a's steps and leaves it unattested", steps: "implementer planner acceptance:owner", refused: true},
		{name: "a version that attests a", steps: "implementer reviewer acceptance:owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				v := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 1, ArtifactID: childDoc, Source: record.PlanSourceOwner,
					GivenBy: w.root.token, GivenAt: time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)}
				task := record.PlanTask{Issue: "LEGION-209", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do the change.", State: record.TaskWaiting}
				steps := []record.PlanStep{
					{Issue: "LEGION-209", Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
					{Issue: "LEGION-209", Generation: 1, Task: "a", Position: 2, Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
				}
				return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
			}); err != nil {
				t.Fatalf("record version 1 of the plan of LEGION-209: %v", err)
			}
			w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", "implementer acceptance:owner"))
			w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", tc.steps))

			answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2)
			want := []versionRow{ownersVersion(1, w.root), ownersVersion(2, w.root)}
			if tc.refused {
				assertPlanRefused(t, answer, reason)
				want = want[:1]
			} else if answer.Code != http.StatusOK {
				t.Fatalf("register version 2 = %d %s, want 200", answer.Code, answer.Body)
			}
			if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, want) {
				t.Fatalf("the versions of LEGION-209 = %+v, want %+v", got, want)
			}
		})
	}
}

// A later version taken on a closed child starts the task it adds, and the end of the child's
// retro stops nothing of the issue, since the version takes it back into its work.
func TestAPlanVersionThatMovesTheMergeOfAClosedChildStartsItsWorkAndStopsNothing(t *testing.T) {
	const key, tree = "LEGION-209", "LEGION-208"
	for _, tc := range []struct {
		name     string
		hasRetro bool
	}{
		{"no open retro", false},
		{"an open retro", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.taken(t, w.root, 1, "the first plan")
			ctx := context.Background()
			if err := store.Transact(ctx, w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				issue.Status = "done"
				_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Done)
				return err
			}); err != nil {
				t.Fatalf("close the child on its first plan: %v", err)
			}
			if tc.hasRetro {
				worker := newLiveClaimIn(t, w.h, tree, key, claim.RoleImplementer)
				at := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
				if err := store.Transact(ctx, w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					records := record.NewStore()
					if err := records.MarkRunStarted(ctx, tx, key, 1, tree, at.Add(-time.Hour), true); err != nil {
						return err
					}
					if err := records.MarkRetroStarted(ctx, tx, key, 1, at); err != nil {
						return err
					}
					if err := records.OpenRetroAfterClose(ctx, tx, key, 1, tree, at, at.Add(24*time.Hour), worker.token, 0); err != nil {
						return err
					}
					_, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceRetro},
						record.RunStart{Claim: worker.token, StartedAt: at, Record: func(ref record.StepRef) record.StepRecord {
							return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()), Task: "a", Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(worker.token), Generation: ref.Generation(), StartedAt: &at}
						}})
					return err
				}); err != nil {
					t.Fatalf("open the closed child's retro: %v", err)
				}
			}
			if issue := recordedChild(t, w.h, key); issue == nil || issue.Phase != phase.Done {
				t.Fatalf("the child before its new plan = %+v, want it closed", issue)
			}
			w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", "implementer reviewer acceptance:owner"),
				needing(taskBlock("b", "implementer reviewer acceptance:owner"), "a"))
			answer := registerPlan(w.h, w.root.grant(t), key, childDoc, 2)
			if answer.Code != http.StatusOK {
				t.Fatalf("the closed child's plan version = %d %s, want 200:\n%s", answer.Code, answer.Body, w.h.serverLog.String())
			}
			var state string
			if err := w.h.store.Pool().QueryRow(ctx, `select state from plan_tasks where issue = $1 and generation = 1 and task = 'b'`, key).Scan(&state); err != nil {
				t.Fatalf("read the new task after the plan: %v", err)
			}
			if state != string(record.TaskRunning) {
				t.Fatalf("task b = %s, want running", state)
			}
			issue := recordedChild(t, w.h, key)
			if issue.Phase != phase.Implementing {
				t.Fatalf("issue phase = %s, want implementing", issue.Phase)
			}
			var stops int
			if err := w.h.store.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1 and
				(kind = 'issue_suspend' or kind = 'supervise' and payload->>'op' = 'issue_close')`, key).Scan(&stops); err != nil {
				t.Fatalf("read the child's queued stops: %v", err)
			}
			if stops != 0 {
				t.Fatalf("queued stops = %d, want 0", stops)
			}
			if err := store.Transact(ctx, w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				retro, err := record.NewStore().RunRetro(ctx, tx, key, 1)
				if err != nil {
					return err
				}
				if tc.hasRetro {
					if retro == nil {
						t.Fatal("the retro row is missing")
					} else {
						if retro.Open() {
							t.Fatal("the retro is still open, want ended")
						}
						if retro.EndedBy != record.RetroEndMergeMoved {
							t.Fatalf("the retro ended by %s, want merge_moved", retro.EndedBy)
						}
					}
				} else {
					if retro != nil && retro.EndedBy != "" {
						t.Fatalf("no retro was open, but a retro end was written: ended by %s", retro.EndedBy)
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("read the retro: %v", err)
			}
		})
	}
}
