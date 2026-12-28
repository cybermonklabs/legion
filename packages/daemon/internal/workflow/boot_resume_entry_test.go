package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestTheBootsResumeOfAWorkerBehindItsEntrySendsThatEntrysWork(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: entryIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
	for _, tc := range []struct {
		name  string
		given int64
		want  string
		entry int64
	}{
		{name: "behind the entry its run names", given: seededEntry - 1, want: seededEntryTask, entry: seededEntry},
		{name: "level with the entry its run names", given: seededEntry, entry: seededEntry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := t.Context()
			project, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			seedAt(t, pool, issue, phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: entryIssue, Index: 0})
			token, err := claim.NewToken(project, entryIssue, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			seedEntryRow(t, pool, claim.RoleImplementer, token)
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, $2, 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses', '/sessions/ses.jsonl', 'queued', 0, 0, 0, 0)`,
				string(token), project); err != nil {
				t.Fatalf("seed the implementer whose session an end let go: %v", err)
			}
			seedGivenEntry(t, pool, token, tc.given)

			engine := testEngine(config.DesignGateRootIssues, nil)
			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}

			starts := superviseRowsOf(t, pool, entryIssue, "start")
			if len(starts) != 1 {
				t.Fatalf("the boot queued %+v, want the one start it writes for the queued claim", starts)
			}
			start, want := starts[0], tc.want
			if want == "" {
				want = phaseResumeTask(t, pool, engine, entryIssue)
			}
			if start.Task != want || start.Entry != tc.entry {
				t.Fatalf("the boot's start of a claim given entry %d under a run at entry %d sent %q at entry %d; want %q at entry %d",
					tc.given, seededEntry, start.Task, start.Entry, want, tc.entry)
			}
			assertEntryUntouched(t, pool, claim.RoleImplementer, "the boot")
		})
	}
}
