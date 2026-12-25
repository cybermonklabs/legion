package workflow

import (
	"bytes"
	"log/slog"
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func retroAtTheMerge(t *testing.T) (*retroRig, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	pr := recordedPR(t, pool, root.Key)
	pr.HeadSHA = headOne
	seedPR(t, pool, pr)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	r := &retroRig{pool: pool, engine: engine, apply: apply}
	r.walkTo(t, key, phase.Merging)
	issueStandsIn(t, pool, key, phase.Merging)
	if row, found := runRetroOf(t, pool, key, gen); !found || !row.open() {
		t.Fatalf("the run_retros row of %s in merging = %+v (found %t), want the retro beside the merge open", key, row, found)
	}
	return r, root
}

func stopAtTheMerge(t *testing.T) (*retroRig, record.Issue) {
	t.Helper()
	r, root := retroAtTheMerge(t)
	key := root.Key
	if result := r.apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop of task a at its merge was refused: %+v", result.Refusal)
	}
	if stopped := issueRecord(t, r.pool, key); stopped.Phase != phase.Held || stopped.Hold == nil || stopped.Hold.From != phase.Merging {
		t.Fatalf("%s after the stop stands in %s with hold %+v, want held from merging", key, stopped.Phase, stopped.Hold)
	}
	if row, _ := runRetroOf(t, r.pool, key, root.Generation); !row.open() {
		t.Fatalf("the run_retros row after the stop = %+v, want the retro still open: a stop at the merge moves no work back", row)
	}
	return r, root
}

func runsOfEachPlace(t *testing.T, r *retroRig, key string) map[string]int64 {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select task || '/' || kind, count(*) from step_starts where issue = $1 group by 1`, key)
	if err != nil {
		t.Fatalf("count the runs of %s: %v", key, err)
	}
	defer rows.Close()
	runs := map[string]int64{}
	for rows.Next() {
		var place string
		var n int64
		if err := rows.Scan(&place, &n); err != nil {
			t.Fatalf("count the runs of %s: %v", key, err)
		}
		runs[place] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the runs of %s: %v", key, err)
	}
	return runs
}

func leftItsMerge(t *testing.T, r *retroRig, key string, gen uint64, cause record.RetroEndCause, what string) map[string]int64 {
	t.Helper()
	ended, found := runRetroOf(t, r.pool, key, gen)
	if !found || ended.open() || ended.outcome != record.RetroOutcomeStopped || ended.endedBy != cause {
		t.Errorf("the run_retros row after %s = %+v (found %t), want the retro beside the merge ended stopped by %q",
			what, ended, found, cause)
	}
	var open int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and kind = $2 and run = 'open'`,
		key, record.PlaceRetro).Scan(&open); err != nil {
		t.Fatalf("count the open retro runs of %s: %v", key, err)
	}
	if open != 0 {
		t.Errorf("open retro runs of %s after %s = %d, want none", key, what, open)
	}

	agent := treeRoleToken(t, key, claim.RoleImplementer)
	if ended.agent != agent {
		t.Fatalf("the agent of %s's retro of run %d is %q, want %q, whose launch and report these are: another agent's would be passed over or refused for that alone",
			key, gen, ended.agent, agent)
	}
	seedRunClaim(t, r.pool, key, claim.RoleImplementer, gen, "working", "", "ses-implementer-"+key)
	const launch = 2
	if _, err := r.pool.Exec(t.Context(), `update claims set generation = $2 where token = $1`, agent, launch); err != nil {
		t.Fatalf("raise the generation of %s's claim to the launch's: %v", agent, err)
	}
	before := runsOfEachPlace(t, r, key)
	mustTake(t, "the relaunch on another role profile", r.apply("relaunch", intake.ClaimLaunched{Issue: key, Claim: claim.Token(agent),
		Generation: launch, Profile: "relaunched"}))
	relaunched := map[string]int64{}
	for place, n := range runsOfEachPlace(t, r, key) {
		if n > before[place] {
			relaunched[place] = n - before[place]
		}
	}
	for place := range relaunched {
		if strings.HasSuffix(place, "/"+record.PlaceRetro) {
			t.Errorf("the relaunch of %s's retro agent after %s started the runs %v, want no run of a retro: it started %s again", key, what, relaunched, place)
		}
	}

	reported, _ := runRetroOf(t, r.pool, key, gen)
	runs := runsOfEachPlace(t, r, key)
	mark := lastOutboxID(t, r.pool)
	var logged bytes.Buffer
	r.engine.log = slog.New(slog.NewJSONHandler(&logged, nil))
	result := r.report(t, key, gen)
	words := record.RunRetro{EndedBy: cause}.EndedHow()
	if refusalCode(result) != "RETRO_NOT_OPEN" || !result.Unspent || !strings.Contains(result.Refusal.Message, words) ||
		cause != record.RetroEndReturn && strings.Contains(result.Refusal.Message, "merger") {
		t.Errorf("the late report of %s's retro of run %d after %s = %+v (refusal %+v), want RETRO_NOT_OPEN naming its end %q and no merger, its key unspent",
			key, gen, what, result, result.Refusal, words)
	}
	if lines := logLines(t, &logged, slog.LevelInfo, "a report of a retro that is not open is refused"); len(lines) != 1 ||
		lines[0]["issue"] != key || lines[0]["task"] != "a" || lines[0]["run"] != float64(gen) || lines[0]["ended_by"] != string(cause) {
		t.Errorf("the log lines of the refused late report after %s = %+v, want one naming %s, task a, run %d and its end %s:\n%s",
			what, lines, key, gen, cause, logged.String())
	}
	if written := rowsSince(t, r.pool, key, string(record.OutboxKindStepRecord), mark); len(written) != 0 {
		_, ends, rated := retroStepsSince(t, r.pool, key, mark)
		t.Errorf("the late report of %s's retro of run %d after %s wrote %d step records, among them the retro ends %+v and the plan ratings %+v; want none",
			key, gen, what, len(written), ends, rated)
	}
	after, _ := runRetroOf(t, r.pool, key, gen)
	if after.open() != reported.open() || after.outcome != reported.outcome || after.endedBy != reported.endedBy ||
		(after.ended == nil) != (reported.ended == nil) || after.ended != nil && !after.ended.Equal(*reported.ended) {
		t.Errorf("the run_retros row after the late report = %+v, want it as it was, %+v", after, reported)
	}
	if now := runsOfEachPlace(t, r, key); !maps.Equal(now, runs) {
		t.Errorf("the runs of %s after the late report = %v, want them as they were, %v", key, now, runs)
	}
	return relaunched
}

func TestARestartOfATaskStoppedInMergingThatWaitsForANeedEndsItsRetro(t *testing.T) {
	t.Parallel()
	r, root := stopAtTheMerge(t)
	key, gen := root.Key, root.Generation

	needing := givenTask(t, "Build the widget.", "implementer", "reviewer")
	needing.Needs = []string{"c"}
	needed := plan.Task{ID: "c", Text: "Build the base.", Steps: []plan.Step{{Role: "implementer", Key: "c"}, {Role: "tester", Key: "c"}}}
	mustTake(t, "version 2", r.apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, needed, needing)))
	if a := tasksOf(t, r.pool, r.engine, key)["a"]; a.State != record.TaskWaiting || a.Place != (record.TaskPlace{}) {
		t.Fatalf("task a after version 2 = %+v, want it waiting at no act for c", a)
	}
	leftItsMerge(t, r, key, gen, record.RetroEndRestart, "the restart that waits for c")
}

func mergeMoved(t *testing.T, key string, gen uint64) intake.PlanGiven {
	t.Helper()
	kept := givenTask(t, "Build the widget.", "implementer", "reviewer")
	needing := plan.Task{ID: "d", Text: "Document the widget.", Needs: []string{"a"}, Steps: []plan.Step{{Role: "implementer", Key: "d"}, {Role: "tester", Key: "d"}}}
	return ownersPlan(t, key, gen, 2, kept, needing)
}

func TestALaterVersionMovingTheMergeFromATaskStoppedInMergingEndsItsRetro(t *testing.T) {
	t.Parallel()
	r, root := stopAtTheMerge(t)
	key, gen := root.Key, root.Generation

	mustTake(t, "version 2", r.apply(planID(key, gen, 2), mergeMoved(t, key, gen)))
	if tasks := tasksOf(t, r.pool, r.engine, key); tasks["a"].State != record.TaskStopped || tasks["d"].State != record.TaskWaiting {
		t.Fatalf("the tasks after version 2 = %+v, want a still stopped and d waiting for it", tasks)
	}
	leftItsMerge(t, r, key, gen, record.RetroEndMergeMoved, "the move of the merge from a to d")
}
