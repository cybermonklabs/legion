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
	t.Run("the way back restores the release before", func(t *testing.T) {
		t.Parallel()
		before := emptyStore(t)
		migrateThrough(t, before, claimPromptCountsRemovedVersion-1)
		shapeBefore := schemaShape(t, before)

		st := emptyStore(t)
		migrateThrough(t, st, claimPromptCountsRemovedVersion)
		shapeAfter := schemaShape(t, st)
		if _, err := st.Pool().Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, uncertain_streak)
			values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 3, 'ses_implementer', '/sessions/ses_implementer.jsonl', 'idle', 0, 0)`,
			token); err != nil {
			t.Fatalf("write the claim as this release does: %v", err)
		}
		for pass := 1; pass <= 2; pass++ {
			execAll(t, st, wayBackOf(t, claimPromptCountsRemovedVersion, "the release that keeps a claim's prompt counters"))
			if got := timesRecorded(t, st, claimPromptCountsRemovedVersion); got != 0 {
				t.Fatalf("the version rows of the migration after way back run %d = %d, want none", pass, got)
			}
		}
		if got := schemaShape(t, st); !slices.Equal(got, shapeBefore) {
			extra, missing := shapeDiff(got, shapeBefore)
			t.Fatalf("the schema after the way back differs from the release before's: extra %q; missing %q", extra, missing)
		}
		if got := rowsAsText(t, st, `select prompt_failures::text || ' ' || prompt_retires::text from claims`); !slices.Equal(got, []string{"0 0"}) {
			t.Fatalf("the counters of %s after the way back = %v, want 0 and 0", token, got)
		}
		if applied := migrateThrough(t, st, claimPromptCountsRemovedVersion); applied != 1 {
			t.Fatalf("the roll forward applied %d migrations; want this one", applied)
		}
		if got := schemaShape(t, st); !slices.Equal(got, shapeAfter) {
			extra, missing := shapeDiff(got, shapeAfter)
			t.Fatalf("the schema after the roll forward differs: extra %q; missing %q", extra, missing)
		}
	})
}
