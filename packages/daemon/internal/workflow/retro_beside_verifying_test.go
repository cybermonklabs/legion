package workflow

import (
	"bytes"
	"log/slog"
	"maps"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
	seedRunClaim(t, r.pool, key, claim.RoleImplementer, gen, "working", "ses-implementer-"+key)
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

func mergeMoved(t *testing.T, key string, gen uint64) intake.PlanGiven {
	t.Helper()
	kept := givenTask(t, "Build the widget.", "implementer", "reviewer")
	needing := plan.Task{ID: "d", Text: "Document the widget.", Needs: []string{"a"}, Steps: []plan.Step{{Role: "implementer", Key: "d"}, {Role: "tester", Key: "d"}}}
	return ownersPlan(t, key, gen, 2, kept, needing)
}
