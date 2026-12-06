package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// issueAcceptedReasons is the reason of each issue-accepted controller notice of key, oldest
// first.
func issueAcceptedReasons(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	return outboxStrings(t, pool, "select payload->>'reason' from outbox where kind = 'controller_notice' and payload->>'kind' = '"+
		string(record.IssueAcceptedNotice)+"' and issue = $1 order by id", key)
}

// An architect's sign_off that moves an issue into its retro or its merge wakes a rebuilt
// project's controller with one issue-accepted notice (record.IssueAcceptedNotice, a wake), so it
// can put the top P0's approved pull request at the front of the merge queue (c-p0-front). The
// notice names the issue, the phase the sign_off moved it into and its pull request. A sign_off its
// plan moves to a later step moves into neither and wakes nobody, and a legacy project's controller,
// or one of a project with no setting, is told nothing, as on main.
func TestASignOffIntoRetroOrMergingWakesARebuiltController(t *testing.T) {
	t.Parallel()
	const (
		toMerging = "LEGION-208's architect signed it off, which moved it to merging. Its pull request is sjawhar/legion#42."
		toRetro   = "LEGION-208's architect signed it off, which moved it to retro. Its pull request is sjawhar/legion#42."
	)
	last := []string{"implementer", "reviewer", "acceptance:owner"}
	for _, tc := range []struct {
		name    string
		profile config.RoleProfile
		steps   []string
		// todaysLine marks the run as one of today's line, whose sign_off moves into the retro, where
		// a run of the retro beside the merge moves into merging.
		todaysLine bool
		into       phase.Phase
		place      record.TaskPlace
		want       []string
	}{
		{name: "rebuilt, into merging", profile: config.RoleProfileRebuilt, steps: last,
			into: phase.Merging, place: record.TaskPlace{Kind: record.PlaceMerge}, want: []string{"task a: " + toMerging}},
		{name: "rebuilt, into its retro", profile: config.RoleProfileRebuilt, steps: last, todaysLine: true,
			into: phase.Retro, place: record.TaskPlace{Kind: record.PlaceRetro}, want: []string{"task a: " + toRetro}},
		{name: "rebuilt, to a later step", profile: config.RoleProfileRebuilt, steps: []string{"implementer", "acceptance:owner", "reviewer"},
			into: phase.Reviewing, place: record.TaskPlace{Kind: record.PlaceStep, Position: 3}},
		{name: "legacy, into merging", profile: config.RoleProfileLegacy, steps: last,
			into: phase.Merging, place: record.TaskPlace{Kind: record.PlaceMerge}},
		{name: "no setting, into its retro", steps: last, todaysLine: true,
			into: phase.Retro, place: record.TaskPlace{Kind: record.PlaceRetro}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepEngine(nil)
			engine.cfg.RoleProfile = tc.profile
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, tc.steps...)
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			if tc.todaysLine {
				walksTodaysLine(t, pool, root.Key, root.Generation)
			}
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			if tc.steps[1] == "reviewer" {
				approveReview(t, pool, engine)
			}
			accepting := slices.Index(tc.steps, "acceptance:owner") + 1
			assertWalksAt(t, pool, engine, root.Key, phase.Accepting, record.TaskPlace{Kind: record.PlaceStep, Position: accepting})
			if got := issueAcceptedReasons(t, pool, root.Key); len(got) != 0 {
				t.Fatalf("the controller was woken %q before the sign_off, want nothing", got)
			}

			if result := signsOff(t, pool, engine, root.Key); result.Refusal != nil {
				t.Fatalf("the sign-off was refused: %+v", result.Refusal)
			}

			assertWalksAt(t, pool, engine, root.Key, tc.into, tc.place)
			if got := issueAcceptedReasons(t, pool, root.Key); !slices.Equal(got, tc.want) {
				t.Fatalf("the issue-accepted notices of the sign_off into %s read %q, want %q", tc.into, got, tc.want)
			}
		})
	}
}
