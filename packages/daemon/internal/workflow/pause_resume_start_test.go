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

func TestTheResumeStartsEachQueuedPhaseOwnerOnItsPhasesWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		status       string
		given        int64
		want         string
		starts       int
		stopRecorded bool
	}{
		{name: "behind the entry its run names", status: "in_progress", given: seededEntry - 1, want: seededEntryTask, starts: 1, stopRecorded: true},
		{name: "level with the entry its run names", status: "in_progress", given: seededEntry, starts: 1, stopRecorded: true},
		{name: "with no stop of this pause recorded", status: "in_progress", given: seededEntry, starts: 1},
		{name: "of an issue in backlog", status: "backlog", given: seededEntry - 1, stopRecorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := t.Context()
			project, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			issue := record.Issue{Key: entryIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: entryIssue,
				Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: tc.status, Rank: "U", HandedOver: true}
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
				t.Fatalf("seed the implementer whose session the pause ended: %v", err)
			}
			var pauseID int64
			if err := pool.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
				values ('LEGION', now() - interval '1 minute', 'operator', 'test pause', now(), 'operator', '') returning id`).Scan(&pauseID); err != nil {
				t.Fatal(err)
			}
			if tc.stopRecorded {
				if _, err := pool.Exec(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as)
					values ($1, 'LEGION', $2, $3, 'implementer', now(), now(), 'stopped')`, pauseID, string(token), entryIssue); err != nil {
					t.Fatal(err)
				}
			}
			seedGivenEntry(t, pool, token, tc.given)

			engine := testEngine(config.DesignGateRootIssues, nil)
			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "pause", "project-resumed:LEGION:1", intake.ProjectResumed{Pause: pauseID}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the resume: %v", err)
			}

			starts := superviseRowsOf(t, pool, entryIssue, "start")
			if len(starts) != tc.starts {
				t.Fatalf("the resume queued %+v, want %d starts", starts, tc.starts)
			}
			if tc.starts == 0 {
				return
			}
			want := tc.want
			if want == "" {
				want = phaseResumeTask(t, pool, engine, entryIssue)
			}
			if starts[0].Task != want || starts[0].Entry != seededEntry {
				t.Fatalf("the resume's start of a claim given entry %d sent %q at entry %d; want %q at entry %d",
					tc.given, starts[0].Task, starts[0].Entry, want, seededEntry)
			}
		})
	}
}
