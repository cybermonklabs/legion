package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const claimPromptCountsRemovedVersion = 20261224093705

func TestTheClaimPromptCountsMigrationDropsBothColumnsAndKeepsEveryClaim(t *testing.T) {
	t.Parallel()
	const token = "legion-legion-legion-208-implementer"
	const counters = `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'claims' and column_name in ('prompt_failures', 'prompt_retires')
		order by column_name`
	seed := func(t *testing.T, st *Store, failures, retires int) {
		t.Helper()
		if _, err := st.Pool().Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, failure, failure_cause, launch_failures, deaths, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 3, 'ses_implementer', '/sessions/ses_implementer.jsonl',
			'failed', 'prompt retirements ran out', 'prompt_retires_exhausted', 1, 2, $2, $3, 0)`, token, failures, retires); err != nil {
			t.Fatalf("write the claim as the release before does, with %d prompt failures and %d prompt retires: %v", failures, retires, err)
		}
	}
	t.Run("a claim the release before wrote", func(t *testing.T) {
		t.Parallel()
		st := emptyStore(t)
		migrateThrough(t, st, claimPromptCountsRemovedVersion-1)
		seed(t, st, 3, 2)
		if got := rowsAsText(t, st, counters); !slices.Equal(got, []string{"prompt_failures", "prompt_retires"}) {
			t.Fatalf("claims holds the counters %v before the migration, want both: it is the table the migration exists for", got)
		}

		migrateThrough(t, st, claimPromptCountsRemovedVersion)
		if got := rowsAsText(t, st, counters); len(got) != 0 {
			t.Fatalf("claims holds the counters %v after the migration, want neither", got)
		}
		read := onlyClaim(t, st)
		if read.Token != token || read.Generation != 3 || read.Session != "ses_implementer" || read.State != supervise.StateFailed ||
			read.Failure != "prompt retirements ran out" || read.FailureCause != supervise.CausePromptRetiresExhausted ||
			read.Budgets != (supervise.Budgets{LaunchFailures: 1, Deaths: 2}) {
			t.Fatalf("this release reads the claim after the migration as %+v, want %s failed with prompt_retires_exhausted, 1 launch failure and 2 deaths, as written",
				read, token)
		}
	})
	t.Run("up, back and up again", func(t *testing.T) {
		t.Parallel()
		block := wayBackOf(t, claimPromptCountsRemovedVersion, "the release that keeps a claim's prompt counters")
		st := emptyStore(t)
		migrateThrough(t, st, claimPromptCountsRemovedVersion-1)
		seed(t, st, 0, 0)
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, claimPromptCountsRemovedVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				claimPromptCountsRemovedVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				claimPromptCountsRemovedVersion, againExtra, againMissing)
		}
	})
}
