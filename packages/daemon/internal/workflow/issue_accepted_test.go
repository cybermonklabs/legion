package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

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

// An architect's sign_off into retro or merging always wakes the controller with the issue,
// phase and pull request. A sign_off to a later step wakes nobody.
func TestASignOffIntoRetroOrMergingWakesARebuiltController(t *testing.T) {
	t.Parallel()
	const (
		toMerging = "LEGION-208's architect signed it off, which moved it to merging. Its pull request is sjawhar/legion#42."
		toRetro   = "LEGION-208's architect signed it off, which moved it to retro. Its pull request is sjawhar/legion#42."
	)
	last := []string{"implementer", "reviewer", "acceptance:owner"}
	for _, tc := range []struct {
		name  string
		steps []string
		// todaysLine marks the run as one of today's line, whose sign_off moves into the retro, where
		// a run of the retro beside the merge moves into merging.
		todaysLine bool
		into       phase.Phase
		place      record.TaskPlace
		want       []string
	}{
		{name: "into merging", steps: last,
			into: phase.Merging, place: record.TaskPlace{Kind: record.PlaceMerge}, want: []string{"task a: " + toMerging}},
		{name: "into its retro", steps: last, todaysLine: true,
			into: phase.Retro, place: record.TaskPlace{Kind: record.PlaceRetro}, want: []string{"task a: " + toRetro}},
		{name: "to a later step", steps: []string{"implementer", "acceptance:owner", "reviewer"},
			into: phase.Reviewing, place: record.TaskPlace{Kind: record.PlaceStep, Position: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepEngine(nil)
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
