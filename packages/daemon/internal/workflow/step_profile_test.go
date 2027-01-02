package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestTheProfileOfARunIsThatOfItsFirstLaunch(t *testing.T) {
	t.Parallel()
	launches := func(generation uint64, rows ...record.Launch) record.AgentLaunches {
		return record.AgentLaunches{Generation: generation, Launches: rows}
	}
	for _, tc := range []struct {
		name     string
		began    record.StartLaunch
		now      record.AgentLaunches
		profile  string
		switched uint64
	}{
		{"a run that began in a live launch", record.StartLaunch{Generation: 2, Live: true, FromZero: 3},
			launches(2, record.Launch{Generation: 2, Profile: "rebuilt"}), "rebuilt", 0},
		{"a run that outlived the launch it began in", record.StartLaunch{Generation: 2, Live: true, FromZero: 3},
			launches(3, record.Launch{Generation: 2, Profile: "rebuilt"}, record.Launch{Generation: 3, Profile: "rebuilt"}), "rebuilt", 0},
		{"a run whose relaunch has another profile", record.StartLaunch{Generation: 2, Live: true, FromZero: 3},
			launches(4, record.Launch{Generation: 2, Profile: "rebuilt"}, record.Launch{Generation: 3, Profile: "rebuilt"}, record.Launch{Generation: 4, Profile: "other"}),
			"rebuilt", 4},
		{"a run that began after its agent's launch had ended", record.StartLaunch{Generation: 2, FromZero: 3},
			launches(3, record.Launch{Generation: 2, Profile: "other"}, record.Launch{Generation: 3, Profile: "rebuilt"}), "rebuilt", 0},
		{"a launch later than the agent's last one", record.StartLaunch{Generation: 2, FromZero: 3},
			launches(2, record.Launch{Generation: 2, Profile: "other"}, record.Launch{Generation: 3, Profile: "rebuilt"}), "", 0},
		{"no profile on the first launch and the unnamed one's word on the next", record.StartLaunch{Generation: 2, Live: true, FromZero: 3},
			launches(3, record.Launch{Generation: 2}, record.Launch{Generation: 3, Profile: runtime.LegacyRoleProfile}), "", 0},
		{"no launch", record.StartLaunch{}, launches(0), "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := runProfile(tc.began, tc.now); got != tc.profile {
				t.Errorf("runProfile = %q, want %q", got, tc.profile)
			}
			if got := switchedAt(tc.began, tc.now); got != tc.switched {
				t.Errorf("switchedAt = %d, want %d", got, tc.switched)
			}
		})
	}
}

func TestTheEndOfARunThatOutlivedItsLaunchNamesTheProfileOfItsFirst(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const issue = "LEGION-208"
	seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer)
	run := claimRunOf(t, pool, issue, 1, agent)
	seedPR(t, pool, record.PullRequest{Issue: issue, Repo: "acme/widgets", Number: 42, Branch: run.Branch,
		State: record.PullRequestOpen, HeadSHA: headOne, CheckedHead: headOne})
	seedLaunch(t, pool, string(agent), 2, "rebuilt")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update claims set locator = '{}'::jsonb where token = $1`, string(agent)); err != nil {
			return err
		}
		return record.NewStore().KeepStartLaunch(t.Context(), tx, run.Ref, record.StartLaunch{Generation: 2, Live: true, FromZero: 3})
	})
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	if _, err := pool.Exec(t.Context(), `update claims set generation = 3 where token = $1`, string(agent)); err != nil {
		t.Fatal(err)
	}
	apply("relaunch", intake.ClaimLaunched{Issue: issue, Claim: agent, Generation: 3, Profile: "rebuilt"})
	if open := claimRunOf(t, pool, issue, 1, agent); open.Mark != record.RunOpen || open.Ref != run.Ref || *open.StartLaunch != (record.StartLaunch{Generation: 2, Live: true, FromZero: 3}) {
		t.Fatalf("after a relaunch on the same profile the agent's run = %+v, want the run it began, open", open)
	}

	mustTake(t, "settle the implementation handoff", apply("handoff", intake.HandoffComplete{
		Issue: issue, Generation: run.Ref.Generation(), Task: run.Ref.Task().String(), Role: run.Role, Claim: agent,
		Entry: run.Entry.Entry, Commit: headOne, HandoffRecord: "implementation", HandoffVersion: 1,
	}))
	writes := slices.DeleteFunc(stepWrites(t, pool, issue), func(write record.StepRecord) bool { return write.ID != run.Kept.ID })
	if len(writes) != 1 || !isEnd(writes[0]) || writes[0].Agent != string(agent) || writes[0].Profile == nil || *writes[0].Profile != "rebuilt" {
		t.Fatalf("the handoff wrote %+v, want one end of step %s by %s on the profile rebuilt", writes, run.Kept.ID, agent)
	}
}

func TestALaunchOnAnotherProfileEndsTheRunOfItsAgentAndStartsTheStepAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const issue = "LEGION-208"
	seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer)
	run := claimRunOf(t, pool, issue, 1, agent)
	seedLaunch(t, pool, string(agent), 2, "rebuilt")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update claims set generation = 3 where token = $1`, string(agent)); err != nil {
			return err
		}
		return record.NewStore().KeepStartLaunch(t.Context(), tx, run.Ref, record.StartLaunch{Generation: 2, Live: true, FromZero: 3})
	})
	applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("relaunch",
		intake.ClaimLaunched{Issue: issue, Claim: agent, Generation: 3, Profile: "other"})

	next := claimRunOf(t, pool, issue, 1, agent)
	if next.Ref == run.Ref || next.Mark != record.RunOpen || next.StartLaunch == nil || *next.StartLaunch != (record.StartLaunch{Generation: 3, FromZero: 3}) {
		t.Fatalf("after a relaunch on another profile the agent's run = %+v, want a new open run from launch 3", next)
	}
	writes := stepWrites(t, pool, issue)
	if len(writes) != 2 || !isEnd(writes[0]) || writes[0].ID != run.Kept.ID || *writes[0].Result != string(ResultStopped) ||
		writes[0].Profile == nil || *writes[0].Profile != "rebuilt" || !isStart(writes[1]) || writes[1].ID != next.Kept.ID {
		t.Fatalf("the relaunch wrote %+v, want the end of step %s as stopped on the profile rebuilt, then the start of step %s", writes, run.Kept.ID, next.Kept.ID)
	}
}
