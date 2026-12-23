package record

import (
	"bufio"
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// recordSeed is the rows the record's plan rows read beside pgplan.ClaimsFixture: the slot of
// the first planned issue and a queued start of its merger, which no claim holds (the slot holders); a name
// that issue's architect left behind, which claim_sessions holds (the left arm of SessionOfTree);
// and the plans of three issues at their generation 1, the first an admission mints, whose steps
// name agents of the fixture's claims, the claims each read of plan steps probes by token
// (pods.AgentRoleSQL). The first, filled with its repository and its GitHub spelling, runs task a at
// its tester's step and task b at its implementer's, whose handoff no pull request holds. The second,
// filled with its repository but not its GitHub spelling, runs task b at its implementer's step,
// and its task a stopped at its reviewer's. In both plans the implementer, the tester and the
// reviewer are keyed agents, each one agent across both tasks, and the acceptance is the key
// owner's. The third, a queued root under another issue and with no repository, runs task a at its
// keyed implementer's step, task b's step waits for that implementer, and task c runs at the step of
// an implementer of its own, implementer-2, the name NameAgents gives a second agent of the role.
// Each step whose start was delivered has its open run, a stop ended its run, and each key holds
// its name, as PutPlan, StartRun and StopTask write them. The workflow core's obligation table of
// the first issue's project is the lock a start failure's fence takes before it reads the claim
// (RecordLiveStartFailure).
// recordSeed adds slot and session fixtures and kept rows held by a claim of another tree. The
// kept rows make both ClaimKeptDecisions plans execute their claims lookup.
const recordSeed = `insert into slots (issue, index, admitted_at) values ('LEGION-7', 0, now());
insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
	('supervise', 'LEGION-7', '{"op": "start", "role": "merger"}', 0, now(), '');
insert into claim_sessions (project, kind, name, claim) values
	('legion', 'session', 'left-30', 'legion-legion-legion-7-architect');
update issues set repo = 'sjawhar/legion', default_branch = 'main', github_repo = 'sjawhar/legion' where key = 'LEGION-7';
update issues set repo = 'sjawhar/legion', default_branch = 'main' where key = 'LEGION-8';
update issues set status = 'todo', handed_over = true, ancestry = '{LEGION-5}' where key = 'LEGION-41';
update issues set generation = 1 where key in ('LEGION-7', 'LEGION-8', 'LEGION-41');
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
	select key, generation, 1, 'owner', 'doc-' || lower(key), 'legion-legion-' || lower(key) || '-architect', now()
	from issues where key in ('LEGION-7', 'LEGION-8', 'LEGION-41');
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position,
	step_wait, step_wait_since) values
	('LEGION-7', 1, 'a', 1, 'Build the widget.', 'running', '', 'step', 2, '', null),
	('LEGION-7', 1, 'b', 1, 'Document the widget.', 'running', '', 'step', 1, '', null),
	('LEGION-8', 1, 'a', 1, 'Build the gadget.', 'stopped', 'the operator stopped it', 'step', 3, '', null),
	('LEGION-8', 1, 'b', 1, 'Document the gadget.', 'running', '', 'step', 1, '', null),
	('LEGION-41', 1, 'a', 1, 'Build the part.', 'running', '', 'step', 1, '', null),
	('LEGION-41', 1, 'b', 1, 'Test the part.', 'running', '', 'step', 1, 'agent', now()),
	('LEGION-41', 1, 'c', 1, 'Ship the part.', 'running', '', 'step', 1, '', null);
insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
	select t.issue, t.generation, t.task, s.position, s.role, s.type, s.agent_key, s.agent from plan_tasks t
	cross join (values (1, 'implementer', 'implementation', 'impl', 'implementer'), (2, 'tester', 'testing', 'test', 'tester'),
		(3, 'reviewer', 'review', 'rev', 'reviewer'), (4, 'acceptance', 'review', 'owner', '')) s (position, role, type, agent_key, agent)
	where t.issue in ('LEGION-7', 'LEGION-8');
insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values
	('LEGION-41', 1, 'a', 1, 'implementer', 'implementation', 'impl', 'implementer'),
	('LEGION-41', 1, 'a', 2, 'acceptance', 'review', 'owner', ''),
	('LEGION-41', 1, 'b', 1, 'implementer', 'implementation', 'impl', 'implementer'),
	('LEGION-41', 1, 'b', 2, 'acceptance', 'review', 'owner', ''),
	('LEGION-41', 1, 'c', 1, 'implementer', 'implementation', '', 'implementer-2'),
	('LEGION-41', 1, 'c', 2, 'acceptance', 'review', 'owner', '');
insert into plan_key_names (issue, name, agent_key, generation)
	select distinct issue, agent, agent_key, generation from plan_steps where agent_key not in ('', 'owner');
insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, branch, role)
	select r.issue, 1, r.task, 'step', r.place, 1, 'legion-legion-' || lower(r.issue) || '-' || r.agent,
		timestamptz '2026-12-09T10:00:00Z', r.run, jsonb_build_object('task', r.task, 'kind', 'step', 'step', r.place, 'generation', 1),
		0, 'legion/' || r.issue, step_run_role(r.issue, 1, r.task, 'step', r.place)
	from (values ('LEGION-7', 'a', 2, 'tester', 'open'), ('LEGION-7', 'b', 1, 'implementer', 'open'),
		('LEGION-8', 'a', 3, 'reviewer', 'ended'), ('LEGION-8', 'b', 1, 'implementer', 'open'),
		('LEGION-41', 'a', 1, 'implementer', 'open'), ('LEGION-41', 'c', 1, 'implementer-2', 'open')) r (issue, task, place, agent, run);
insert into phases (issue, role, claim, handoff_commit, verdict, completed_at, step_task, step_place) values
	('LEGION-7', 'implementer', 'legion-legion-legion-7-implementer', 'c0ffee1', '', timestamptz '2026-12-09T11:00:00Z', 'b', 1);
insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase)
	values ('legion-legion-legion-1-architect', 'plan-delivery', 'Continue.', now(), 0, '');
insert into parked_decisions (issue, ref, decision, actor, at, held_by_claim, held_by_delivery)
	values ('LEGION-5', 'r-1', 'ask-answered', 'user:operator', '2026-01-02 03:04:05+00',
		'legion-legion-legion-1-architect', 'plan-delivery');
insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version, held_by_claim, held_by_delivery)
	values ('LEGION-5', 'spec', '', 1, 2, 'legion-legion-legion-1-architect', 'plan-delivery');
insert into core_obligation_tables (core, project, state) values ('workflow', 'LEGION', '{}');
analyze`

// recordFixture is a store over a sealed database of pgplan.ClaimsFixture and recordSeed.
func recordFixture(t *testing.T) *store.Store {
	t.Helper()
	st := migratedStore(t)
	for _, seed := range []string{pgplan.ClaimsFixture, recordSeed} {
		if _, err := st.Pool().Exec(context.Background(), seed); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	pgplan.Seal(t, st.Pool(), "claims")
	return st
}

// recordRow is one row of the record's plan rows: the inventory lines its call holds, in the order
// it sends their statements, and the bound of each.
type recordRow struct {
	keys   []string
	call   func(ctx context.Context, tx pgx.Tx) error
	bounds []pgplan.Bound
}

func recordOne(key string, bound pgplan.Bound, call func(ctx context.Context, tx pgx.Tx) error) recordRow {
	return recordRow{keys: []string{key}, call: call, bounds: []pgplan.Bound{bound}}
}

func scansOf(s ...pgplan.Scan) pgplan.Bound { return pgplan.Bound{Scans: s} }

var (
	tokenScan   = pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: 1}
	sessionScan = func(rows int64) pgplan.Scan {
		return pgplan.Scan{Index: "claims_session", Key: []string{"md5(session)"}, Rows: rows}
	}
	issueScan = func(rows int64) pgplan.Scan {
		return pgplan.Scan{Index: "claims_issue", Key: []string{"issue", "project"}, Rows: rows}
	}
	issueAloneScan = func(rows int64) pgplan.Scan {
		return pgplan.Scan{Index: "claims_issue", Key: []string{"issue"}, Rows: rows}
	}
	treeScan = func(rows int64) pgplan.Scan {
		return pgplan.Scan{Index: "claims_tree", Key: []string{"tree"}, Rows: rows}
	}
	releaseStoppedScan = func(rows int64) pgplan.Scan {
		return pgplan.Scan{Index: "claims_release_stopped", Key: []string{"project"}, Rows: rows}
	}
	architectScan = func(rows int64) pgplan.Scan {
		return pgplan.Scan{Index: "claims_architect", Key: []string{"tree"}, Rows: rows}
	}
)

// agentTokens is the token kind's bound of a read of plan steps that resolves the own role of each
// distinct named agent those steps name (pods.AgentRolesSQL, pods.AgentRoleSQL): claims_pkey, one
// probe for each of the n distinct agent tokens, its loops summed, and one row for each. Every
// agent token the fixture's plans name has its claim, so a read that probes a token again, for
// another step that names it, reads that claim twice and exceeds the bound.
func agentTokens(n int64) pgplan.Bound {
	scan := tokenScan
	scan.Rows = n
	return scansOf(scan)
}

// recordInventory is the internal/record lines of claims-statements.txt.
func recordInventory(t *testing.T) []string {
	t.Helper()
	file, err := os.Open("../store/testdata/claims-statements.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var keys []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 4 {
			t.Fatalf("invalid claims plan row %q", scanner.Text())
		}
		if fields[0] == "internal/record" {
			keys = append(keys, strings.Join(fields[:3], " "))
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}

const (
	recordToken = claim.Token("legion-legion-legion-7-implementer")
	// recordTreeClaims is the claims of the tree LEGION-5: its four issues' twenty live ones.
	recordTreeClaims = 20
	// recordTreeArchitects is the live architects of that tree, one of each of its issues.
	recordTreeArchitects = 4
)

// Each named record statement reads claims through its kind's index, with an equality on the
// index key and bounded rows in both generic and custom plans, on a fixture with 10,000 retired
// claims. RecentClaimIssues reads the shown claims through claims_issue_lifecycle and claims_tree.
func TestEveryRecordStatementThatReadsClaimsUsesItsIndex(t *testing.T) {
	t.Parallel()
	st := recordFixture(t)
	s := NewStore()
	since := time.Now().Add(-time.Hour)
	keptAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var outboxID int64
	if err := st.Pool().QueryRow(context.Background(), `select id from outbox where issue = 'LEGION-7'`).Scan(&outboxID); err != nil {
		t.Fatalf("read seeded outbox row: %v", err)
	}
	rows := []recordRow{
		// A read that names the tree beside the session may read through claims_tree, which holds
		// the tree's claims and no more, where PostgreSQL finds it as cheap as claims_session.
		recordOne("internal/record Postgres.SessionClaimsTree 1", scansOf(sessionScan(1), treeScan(recordTreeClaims)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.SessionClaimsTree(ctx, tx, "LEGION-5", "ses-30")
			return err
		}),
		recordOne("internal/record Postgres.ArchitectIssueOfSession 1", scansOf(sessionScan(2), treeScan(1)), func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := s.ArchitectIssueOfSession(ctx, tx, "LEGION-42", "ses-shared")
			return err
		}),
		recordOne("internal/record Postgres.SessionOfTree 1",
			scansOf(sessionScan(0), treeScan(recordTreeClaims), tokenScan,
				pgplan.Scan{Index: "claim_sessions_pkey", Key: []string{"project"}, Rows: 1}),
			func(ctx context.Context, tx pgx.Tx) error {
				_, err := s.SessionOfTree(ctx, tx, "LEGION-5", "left-30")
				return err
			}),
		recordOne("internal/record Postgres.SessionClaim 1", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := s.SessionClaim(ctx, tx, "legion", "left-30")
			return err
		}),
		recordOne("internal/record Postgres.ClaimSession 1", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := s.ClaimSession(ctx, tx, recordToken)
			return err
		}),
		recordOne("internal/record Postgres.StepAgentClaims 1", scansOf(issueAloneScan(5), architectScan(recordTreeArchitects)),
			func(ctx context.Context, tx pgx.Tx) error {
				_, err := s.StepAgentClaims(ctx, tx, "LEGION-7")
				return err
			}),
		recordOne("internal/record Postgres.ArchitectLaunches 1", scansOf(issueAloneScan(10)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.ArchitectLaunches(ctx, tx, "legion", []string{"LEGION-1", "LEGION-5"})
			return err
		}),
		recordOne("internal/record Postgres.ArchitectServed 1", scansOf(issueAloneScan(5), treeScan(recordTreeClaims)), func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := s.ArchitectServed(ctx, tx, "legion", "LEGION-5")
			return err
		}),
		// Separate calls exercise each update against the same seeded, nameable held row.
		recordOne("internal/record Postgres.ClaimKeptDecisions 1", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			return s.ClaimKeptDecisions(ctx, tx, "LEGION-5", KeptDecisions{Decisions: []DecisionMark{{Ref: "r-1", At: keptAt}}}, outboxID)
		}),
		recordOne("internal/record Postgres.ClaimKeptDecisions 2", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			return s.ClaimKeptDecisions(ctx, tx, "LEGION-5", KeptDecisions{KeptApproval: KeptApproval{Approved: 1, Latest: 2}}, outboxID)
		}),
		{
			keys:   []string{"internal/record parkedDecisions 1", "internal/record Postgres.UnclaimedKept 1"},
			bounds: []pgplan.Bound{scansOf(tokenScan), scansOf(tokenScan)},
			call: func(ctx context.Context, tx pgx.Tx) error {
				_, _, err := s.UnclaimedKept(ctx, tx, "LEGION-5")
				return err
			},
		},
		recordOne("internal/record Postgres.HolderClaims 1", scansOf(issueScan(5)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.HolderClaims(ctx, tx, "legion", "LEGION")
			return err
		}),
		recordOne("internal/record Postgres.HolderClaimsOfIssue 1", scansOf(issueScan(5)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.HolderClaimsOfIssue(ctx, tx, "legion", "LEGION", "LEGION-7")
			return err
		}),
		recordOne("internal/record Postgres.IssueClaims 1", scansOf(issueScan(5)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.IssueClaims(ctx, tx, "legion", "LEGION-7")
			return err
		}),
		recordOne("internal/record Postgres.ProjectClaims 1", scansOf(issueScan(10)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.ProjectClaims(ctx, tx, "legion", []string{"LEGION-7", "LEGION-8"})
			return err
		}),
		recordOne("internal/record Postgres.RecentClaimIssues 1",
			scansOf(pgplan.Scan{Index: "claims_issue_lifecycle", Rows: pgplan.FixtureLegion},
				pgplan.Scan{Index: "claims_tree", Key: []string{"tree"}, Rows: pgplan.FixtureLegion}), func(ctx context.Context, tx pgx.Tx) error {
				_, err := s.RecentClaimIssues(ctx, tx, "LEGION", since, time.Now().UTC())
				return err
			}),
		recordOne("internal/record Postgres.RoleHolders 1", scansOf(issueAloneScan(5)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.RoleHolders(ctx, tx, "LEGION-7")
			return err
		}),
		recordOne("internal/record agentNow 1", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			_, err := agentNow(ctx, tx, recordToken)
			return err
		}),
		recordOne("internal/record readRoleClaims 1",
			scansOf(pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: 2}), func(ctx context.Context, tx pgx.Tx) error {
				return readRoleClaims(ctx, tx, []string{string(recordToken), "legion-legion-legion-8-implementer"},
					func(claim.Token, *RoleClaim) {})
			}),
		// The reads of plan steps resolve the own role of each distinct named agent of the steps
		// they reach (pods.AgentRolesSQL), one probe of claims_pkey for each, on the plans of
		// recordSeed among the fixture's 10,000 retired claims of other issues, each bounded by the
		// distinct agent tokens those steps name (agentTokens). The running steps of an issue
		// (pods.RunningColumn) are the first issue's tester and implementer, the second's implementer, and
		// the third's implementer and implementer-2: its task b waits for its implementer, and so is
		// no running step.
		recordOne("internal/record Postgres.Issue 1", agentTokens(2), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.Issue(ctx, tx, "LEGION-7")
			return err
		}),
		recordOne("internal/record Postgres.Issues 1", agentTokens(5), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.Issues(ctx, tx)
			return err
		}),
		recordOne("internal/record Postgres.IssuesByKey 1", agentTokens(3), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.IssuesByKey(ctx, tx, []string{"LEGION-7", "LEGION-8"})
			return err
		}),
		recordOne("internal/record Postgres.IssuesOf 1", agentTokens(4), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.IssuesOf(ctx, tx, "legion", []string{"LEGION-7", "LEGION-41"})
			return err
		}),
		// Each arm of the union reads the running steps in a scan of its own: the first those of the
		// three planned issues, the second those of a done issue that holds a slot, of which there is
		// none.
		recordOne("internal/record Postgres.LiveIssues 1", agentTokens(5), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.LiveIssues(ctx, tx, "legion")
			return err
		}),
		recordOne("internal/record Postgres.PublicationIssues 1", agentTokens(5), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.PublicationIssues(ctx, tx, "legion")
			return err
		}),
		recordOne("internal/record Postgres.AncestorsOf 1", agentTokens(3), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.AncestorsOf(ctx, tx, "legion", []string{"LEGION-8", "LEGION-41"})
			return err
		}),
		recordOne("internal/record Postgres.QueuedRootsUnder 1", agentTokens(2), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.QueuedRootsUnder(ctx, tx, "LEGION-5")
			return err
		}),
		recordOne("internal/record Postgres.SlottedIssues 1", agentTokens(2), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.SlottedIssues(ctx, tx, "legion")
			return err
		}),
		recordOne("internal/record Postgres.TreeIssues 1", agentTokens(3), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.TreeIssues(ctx, tx, "LEGION-5")
			return err
		}),
		recordOne("internal/record Postgres.UnfilledIssues 1", agentTokens(2), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.UnfilledIssues(ctx, tx, "legion")
			return err
		}),
		recordOne("internal/record Postgres.UnnamedIssues 1", agentTokens(1), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.UnnamedIssues(ctx, tx, "legion")
			return err
		}),
		recordOne("internal/record Postgres.RunningSteps 1", agentTokens(2), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.RunningSteps(ctx, tx, Issue{Key: "LEGION-7"}, PhaseCopy{Phase: phase.Implementing})
			return err
		}),
		// The step the second issue's stopped task a stands at is its reviewer's.
		recordOne("internal/record Postgres.StoppedStep 1", agentTokens(1), func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := s.StoppedStep(ctx, tx, Issue{Key: "LEGION-8"}, "a")
			return err
		}),
		// The one step that waits for its agent is the third issue's task b's, its implementer's.
		recordOne("internal/record Postgres.AgentWaiters 1", agentTokens(1), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.AgentWaiters(ctx, tx, "LEGION-41", 1)
			return err
		}),
		recordOne("internal/record Postgres.IssuesWithAgentWaiters 1", agentTokens(1), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.IssuesWithAgentWaiters(ctx, tx, []string{"LEGION-7", "LEGION-41"})
			return err
		}),
		// Each task at an act: the first issue's tester and implementer, the second's reviewer and implementer,
		// and the third's implementer, the agent of tasks a and b, and implementer-2.
		recordOne("internal/record Postgres.TaskActsOf 1", agentTokens(6), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.TaskActsOf(ctx, tx, "legion")
			return err
		}),
		// Each distinct agent of a plan's steps but the owner's: the first issue's implementer, tester and
		// reviewer, each the agent of a step of both its tasks, and the third's implementer, of
		// tasks a and b, and implementer-2.
		recordOne("internal/record Postgres.Plan 1", agentTokens(3), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.Plan(ctx, tx, "LEGION-7", 1)
			return err
		}),
		recordOne("internal/record Postgres.PlansOf 1", agentTokens(5), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.PlansOf(ctx, tx, []string{"LEGION-7", "LEGION-41"})
			return err
		}),
		// The record's running steps are the first issue's tester and implementer. Its handed-off task
		// needs only its ordered roles and keys, so it reads no agent claim of its own.
		recordOne("internal/record Postgres.HandedOffWithoutOpenOrMergedPullRequest 1", agentTokens(2),
			func(ctx context.Context, tx pgx.Tx) error {
				_, err := s.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, "legion")
				return err
			}),
		// The boot's read of the claims the project release stopped takes over ones too, so it reads
		// through claims_release_stopped, which holds the marked claims alone, and not by the project,
		// whose claims of legion are most of the fixture. The fixture marks none, so it reads none.
		recordOne("internal/record Postgres.ProjectReleasedClaims 1", scansOf(releaseStoppedScan(0)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.ProjectReleasedClaims(ctx, tx, "legion")
			return err
		}),
		// The fence locks LEGION's obligation table, then reads the claim by its token; the
		// fixture's claim names no start obligation, so the call records no failure.
		recordOne("internal/record Postgres.RecordLiveStartFailure 1", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.RecordLiveStartFailure(ctx, tx, recordToken, supervise.StartObligation{Project: "LEGION", Issue: "LEGION-7",
				Generation: 1, Kind: "step", Subject: "LEGION-7/b/1/implementer/1", Episode: 1}, 1, "the launch failed")
			return err
		}),
		// The start of LEGION-7's implementer takes over the queued start of its reviewer, whose claim
		// the statement reads by the issue alone, since the claim's token is the queued row's claim or
		// one spelled from the claim's own project and issue. It writes the outbox, so it comes last.
		recordOne("internal/record Postgres.EnqueueStart 1", scansOf(issueAloneScan(5)), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
				('supervise', 'LEGION-7', '{"op": "start", "role": "reviewer", "task": "the task", "phase": "reviewing", "generation": 1}', 0, now(), '')`); err != nil {
				return err
			}
			return s.EnqueueStart(ctx, tx, OutboxRow{Issue: "LEGION-7", NextAt: since,
				Payload: []byte(`{"op": "start", "role": "implementer", "task": "the task", "phase": "implementing", "generation": 1}`)})
		}),
	}
	var keys []string
	for _, row := range rows {
		keys = append(keys, row.keys...)
		t.Run(strings.Join(row.keys, ", "), func(t *testing.T) {
			ctx := context.Background()
			meter := pgplan.New(t, "claims")
			tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatalf("begin transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := row.call(ctx, meter.Tx(tx)); err != nil {
				t.Fatalf("the record call: %v", err)
			}
			statements := meter.Statements()
			if len(statements) != len(row.bounds) {
				var sent []string
				for _, statement := range statements {
					sent = append(sent, statement.SQL)
				}
				t.Fatalf("the call sent %d statements that read claims, want %d:\n%s", len(statements), len(row.bounds), strings.Join(sent, "\n---\n"))
			}
			for i, statement := range statements {
				pgplan.Require(t, row.keys[min(i, len(row.keys)-1)], statement, "claims", row.bounds[i])
				if row.bounds[i].SeqRows == 0 {
					for _, measured := range statement.Measured {
						scans := pgplan.IndexScans(t, measured.Plan, "claims")
						if len(scans) == 0 {
							t.Errorf("%s: %s plan has no claims index scan", row.keys[i], measured.Form)
						}
						if strings.HasPrefix(row.keys[i], "internal/record Postgres.ClaimKeptDecisions ") {
							executed := false
							for _, scan := range scans {
								executed = executed || scan.Loops > 0
							}
							if !executed {
								t.Errorf("%s: %s plan did not execute a claims index scan", row.keys[i], measured.Form)
							}
						}
					}
				}
			}
		})
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if want := recordInventory(t); !slices.Equal(keys, want) {
		t.Errorf("the plan rows hold the lines\n%v\nwant the inventory's internal/record lines\n%v", keys, want)
	}
}

// ProjectClaims reads all and only the requested project's claims of the requested issues.
func TestProjectClaimsSelectsRequestedIssuesAndProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	if _, err := st.Pool().Exec(ctx, pgplan.ClaimsFixture); err != nil {
		t.Fatalf("seed claims: %v", err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('other-41', 'other', 'LEGION-41', 'LEGION-41', 'tester', 0, '', '', 'idle', 0, 0, 0, 0);
			update claims set step_at = '2026-01-02 03:04:05+00', turn_started_at = '2026-01-02 03:00:00+00'
			where token = 'legion-legion-legion-41-implementer'`)
		must(t, err)
		got, err := NewStore().ProjectClaims(ctx, tx, "legion", []string{"LEGION-41", "LEGION-42"})
		must(t, err)
		slices.SortFunc(got, func(a, b TreeClaim) int { return strings.Compare(string(a.Token), string(b.Token)) })
		want := []TreeClaim{
			{Token: "legion-legion-legion-41-implementer", Issue: "LEGION-41", State: supervise.StateWorking},
			{Token: "legion-legion-legion-41-implementer-2", Issue: "LEGION-41", State: supervise.StateIdle},
			{Token: "legion-legion-legion-42-architect", Issue: "LEGION-42", State: supervise.StateIdle},
		}
		step := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		turn := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
		if len(got) != len(want) {
			t.Fatalf("ProjectClaims = %+v, want three claims %+v", got, want)
		}
		if !got[0].StepAt.Equal(step) || !got[0].TurnStartedAt.Equal(turn) {
			t.Fatalf("ProjectClaims step times = %s, %s; want %s, %s", got[0].StepAt, got[0].TurnStartedAt, step, turn)
		}
		got[0].StepAt, got[0].TurnStartedAt = time.Time{}, time.Time{}
		if !slices.Equal(got, want) {
			t.Fatalf("ProjectClaims = %+v, want %+v", got, want)
		}
		empty, err := NewStore().ProjectClaims(ctx, tx, "legion", nil)
		must(t, err)
		if len(empty) != 0 {
			t.Fatalf("ProjectClaims with no issues = %+v, want none", empty)
		}
	})
}

// A pending delivery holds a decision and approval only while its claim serves their tree.
func TestKeptReadsAndClaimsRespectTheHoldingClaimsTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	if _, err := st.Pool().Exec(ctx, pgplan.ClaimsFixture); err != nil {
		t.Fatalf("seed claims: %v", err)
	}
	s := NewStore()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		for _, ref := range []string{"held", "moved", "free"} {
			must(t, s.AddParkedDecision(ctx, tx, ParkedDecision{
				Issue: "LEGION-5", Ref: ref, Decision: DecisionAskAnswered, Actor: "user:operator", At: at,
			}))
		}
		approval := KeptApproval{Step: DesignStepSpec, Approved: 1, Latest: 2}
		must(t, s.KeepReadmittedApproval(ctx, tx, "LEGION-5", approval))
		_, err := tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase)
			values ('legion-legion-legion-7-architect', 'delivery-here', 'Continue.', now(), 0, ''),
			       ('legion-legion-legion-1-architect', 'delivery-away', 'Continue.', now(), 0, '');
			update parked_decisions set held_by_claim = 'legion-legion-legion-7-architect', held_by_delivery = 'delivery-here'
			where issue = 'LEGION-5' and ref = 'held';
			update parked_decisions set held_by_claim = 'legion-legion-legion-1-architect', held_by_delivery = 'delivery-away'
			where issue = 'LEGION-5' and ref = 'moved';
			update readmitted_approvals set held_by_claim = 'legion-legion-legion-7-architect', held_by_delivery = 'delivery-here'
			where issue = 'LEGION-5'`)
		must(t, err)
		var row int64
		must(t, tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', 'LEGION-5', '{"op":"start","role":"architect"}', 0, now(), '') returning id`).Scan(&row))

		decisions, gotApproval, err := s.UnclaimedKept(ctx, tx, "LEGION-5")
		must(t, err)
		if len(decisions) != 2 || decisions[0].Ref != "free" || decisions[1].Ref != "moved" || gotApproval != (KeptApproval{}) {
			t.Fatalf("UnclaimedKept = %+v, %+v; want free and moved decisions, no held approval", decisions, gotApproval)
		}
		held := KeptDecisions{Decisions: []DecisionMark{{Ref: "held", At: at}}}
		if err := s.ClaimKeptDecisions(ctx, tx, "LEGION-5", held, row); err == nil {
			t.Fatal("ClaimKeptDecisions claimed a decision held by a pending delivery of the same tree")
		}
		if err := s.ClaimKeptDecisions(ctx, tx, "LEGION-5", KeptDecisions{KeptApproval: approval}, row); err == nil {
			t.Fatal("ClaimKeptDecisions claimed an approval held by a pending delivery of the same tree")
		}
		moved := KeptDecisions{Decisions: []DecisionMark{{Ref: "moved", At: at}}}
		must(t, s.ClaimKeptDecisions(ctx, tx, "LEGION-5", moved, row))
		_, err = tx.Exec(ctx, `update readmitted_approvals
			set held_by_claim = 'legion-legion-legion-1-architect', held_by_delivery = 'delivery-away'
			where issue = 'LEGION-5'`)
		must(t, err)
		decisions, gotApproval, err = s.UnclaimedKept(ctx, tx, "LEGION-5")
		must(t, err)
		if len(decisions) != 1 || decisions[0].Ref != "free" || gotApproval != approval {
			t.Fatalf("UnclaimedKept after claim = %+v, %+v; want free decision and moved approval %+v", decisions, gotApproval, approval)
		}
		must(t, s.ClaimKeptDecisions(ctx, tx, "LEGION-5", KeptDecisions{KeptApproval: approval}, row))
		decisions, gotApproval, err = s.UnclaimedKept(ctx, tx, "LEGION-5")
		must(t, err)
		if len(decisions) != 1 || decisions[0].Ref != "free" || gotApproval != (KeptApproval{}) {
			t.Fatalf("UnclaimedKept after approval claim = %+v, %+v; want free decision and no approval", decisions, gotApproval)
		}
	})
}

// RecentClaimIssues sends one statement over the table, once a boot, and answers main's issues
// across two claim projects: an issue of this project whose only qualifying claim was made under
// another project's token (an operator's spawn) is among them.
func TestRecentClaimIssuesKeepsMainsAnswerInOneStatement(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		select 'LEGION-' || n, 'LEGION-' || n, 'LEGION', 'a finished issue', 'done', 1, 'done', lpad(n::text, 6, '0'), 0
		from generate_series(1, 2500) as n;
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at)
		select format('legion-legion-legion-%s-implementer', n), 'legion', 'LEGION-' || n, 'LEGION-' || n, 'implementer', 0, '', '',
			'queued', 0, 0, 0, 0, now() - interval '2 days' from generate_series(1, 2500) as n;
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at)
		select format('legion-other-other-%s-implementer', n), 'other', 'OTHER-' || n, 'OTHER-' || n, 'implementer', 0, '', '',
			'idle', 0, 0, 0, 0, now() from generate_series(1, 3000) as n;
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at) values
		('legion-other-legion-9000-implementer', 'other', 'LEGION-9000', 'LEGION-9000', 'implementer', 0, '', '', 'idle', 0, 0, 0, 0, now());
		analyze claims`); err != nil {
		t.Fatal(err)
	}
	meter := pgplan.New(t, "claims")
	var issues []string
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		issues, err = NewStore().RecentClaimIssues(ctx, meter.Tx(tx), "LEGION", time.Now().Add(-time.Hour), time.Now().UTC())
		must(t, err)
	})
	if statements := meter.Statements(); len(statements) != 1 {
		t.Fatalf("RecentClaimIssues sent %d statements that read claims, want one", len(statements))
	}
	if !slices.Contains(issues, "LEGION-9000") || slices.Contains(issues, "LEGION-1") {
		t.Errorf("RecentClaimIssues answered %v, want LEGION-9000, whose one recent claim is under the other token, and no issue whose claims are old and over", issues)
	}
}

// The recent-issue read keeps foreign-token live claims and lingering over claims, but not over
// claims whose tree has ended. A claim is over once it is queued and its issue is done, so the
// issues are written before their claims (claims.over).
func TestRecentClaimIssuesRetainsShownClaims(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		select 'LEGION-' || n, 'LEGION-' || n, 'LEGION', 'a finished issue', 'done', 0, 'done', lpad(n::text, 6, '0'), 0
		from generate_series(1, 2500) as n;
		insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until) values
		('LEGION-9001', 'LEGION-9001', 'LEGION', 'ended', 'done', 0, 'done', '1', 0, now() - interval '1 hour'),
		('LEGION-9002', 'LEGION-9002', 'LEGION', 'lingering', 'done', 0, 'done', '2', 0, now() + interval '1 hour'),
		('LEGION-9004', 'LEGION-9004', 'LEGION', 'lingering', 'done', 0, 'done', '4', 0, now() + interval '1 hour'),
		('LEGION-9005', 'LEGION-9005', 'LEGION', 'open', 'implementing', 0, 'in_progress', '5', 0, null),
		('LEGION-9006', 'LEGION-9006', 'LEGION', 'slotted', 'done', 0, 'done', '6', 0, null),
		('LEGION-9007', 'LEGION-9005', 'LEGION', 'carried', 'done', 0, 'done', '7', 0, null);
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at)
		select format('legion-legion-legion-%s-implementer', n), 'legion', 'LEGION-' || n, 'LEGION-' || n, 'implementer', 0, '', '',
			'queued', 0, 0, 0, 0, now() - interval '2 days' from generate_series(1, 2500) as n;
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at)
		select format('legion-other-other-%s-implementer', n), 'other', 'OTHER-' || n, 'OTHER-' || n, 'implementer', 0, '', '',
			'idle', 0, 0, 0, 0, now() from generate_series(1, 3000) as n;
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at) values
		('legion-other-legion-9000-implementer', 'other', 'LEGION-9000', 'LEGION-9000', 'implementer', 0, '', '', 'idle', 0, 0, 0, 0, now()),
		('legion-legion-legion-9001-implementer', 'legion', 'LEGION-9001', 'LEGION-9001', 'implementer', 0, '', '', 'queued', 0, 0, 0, 0, now()),
		('legion-legion-legion-9002-implementer', 'legion', 'LEGION-9002', 'LEGION-9002', 'implementer', 0, '', '', 'queued', 0, 0, 0, 0, now()),
		('legion-legion-legion-9003-implementer', 'legion', 'LEGION-9003', 'LEGION-9003', 'implementer', 0, '', '', 'idle', 0, 0, 0, 0, now()),
		('legion-other-legion-9004-implementer', 'other', 'LEGION-9004', 'LEGION-9004', 'implementer', 0, '', '', 'queued', 0, 0, 0, 0, now()),
		('open-queued', 'legion', 'LEGION-9005', 'LEGION-9005', 'tester', 0, '', '', 'queued', 0, 0, 0, 0, now()),
		('slotted-over', 'legion', 'LEGION-9006', 'LEGION-9006', 'tester', 0, '', '', 'queued', 0, 0, 0, 0, now()),
		('carried-over', 'legion', 'LEGION-9001', 'LEGION-9007', 'tester', 0, '', '', 'queued', 0, 0, 0, 0, now()),
		('operator-queued', 'legion', 'LEGION-9008', 'LEGION-9008', 'tester', 0, '', '', 'queued', 0, 0, 0, 0, now());
		insert into slots (issue, index, admitted_at) values ('LEGION-9006', 0, now());
		insert into tree_lifecycles (project, tree, epoch, authority) values ('legion', 'LEGION-9008', 1, 'operator');
		insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		select 'LEGION-'||n, 'LEGION-'||n, 'LEGION', 'closed', 'done', 0, 'done', n::text, 0
		from generate_series(20000,24999) n;
		analyze claims; analyze issues`); err != nil {
		t.Fatal(err)
	}
	meter := pgplan.New(t, "claims")
	var issues []string
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		issues, err = NewStore().RecentClaimIssues(ctx, meter.Tx(tx), "LEGION", time.Now().Add(-time.Hour), time.Now().UTC())
		must(t, err)
	})
	statements := meter.Statements()
	if len(statements) != 1 || len(statements[0].Measured) != 2 {
		t.Fatalf("RecentClaimIssues sent %d claims statements, want one with two plans", len(statements))
	}
	for _, measured := range statements[0].Measured {
		for _, relation := range []string{"claims", "issues"} {
			if scans := pgplan.SeqScans(t, measured.Plan, relation); len(scans) != 0 {
				t.Errorf("%s plan scans %s sequentially: %v\n%s", measured.Form, relation, scans, pgplan.Outline(t, measured.Plan))
			}
		}
		claimScans := pgplan.IndexScans(t, measured.Plan, "claims")
		if len(claimScans) == 0 {
			t.Errorf("%s plan has no claims index scan", measured.Form)
		}
		for _, scan := range claimScans {
			if scan.Index != "claims_issue_lifecycle" && scan.Index != "claims_issue" && scan.Index != "claims_tree" {
				t.Errorf("%s plan reads claims through %s", measured.Form, scan.Index)
			}
		}
		if measured.RowsRead > 10 || measured.HeapRowsFetched > 10 {
			t.Errorf("%s plan read %d claims and fetched %d heap rows, want at most 10 for the eight matching claims",
				measured.Form, measured.RowsRead, measured.HeapRowsFetched)
		}
	}
	for _, key := range []string{"LEGION-9000", "LEGION-9002", "LEGION-9004", "LEGION-9005", "LEGION-9006", "LEGION-9007", "LEGION-9008"} {
		if !slices.Contains(issues, key) {
			t.Errorf("RecentClaimIssues omitted %s: %v", key, issues)
		}
	}
	if slices.Contains(issues, "LEGION-9001") {
		t.Errorf("RecentClaimIssues included the ended tree: %v", issues)
	}
}

// The record's reads of claims keep main's answers where a read names a rule of its own: the
// root's architect answers for a session two architects of one tree record, the reading daemon's
// own claim project's root architect answers ArchitectLaunches and ArchitectServed, and the lowest
// token in "C" order where no claim is of its own project; StepAgentClaims answers the live
// architect alone, and an architect an operator spawned under another claim project.
func TestTheRecordsClaimReadsKeepTheirAnswers(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	insert := func(tx pgx.Tx, token, project, tree, issue, session, state string, generation int64, served int64) {
		t.Helper()
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry)
			values ($1, $2, $3, $4, 'architect', $5, $6, '', $7, 0, 0, 0, 0, $5, $8)`,
			token, project, tree, issue, generation, session, state, served)
		must(t, err)
	}
	s := NewStore()
	t.Run("the root's architect answers for a session two architects of its tree record", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			insert(tx, "legion-legion-legion-501-architect", "legion", "LEGION-500", "LEGION-501", "ses-a", "idle", 1, 0)
			insert(tx, "legion-legion-legion-500-zarchitect", "legion", "LEGION-500", "LEGION-500", "ses-a", "idle", 1, 0)
			got, found, err := s.ArchitectIssueOfSession(ctx, tx, "LEGION-500", "ses-a")
			must(t, err)
			if !found || got != "LEGION-500" {
				t.Errorf("ArchitectIssueOfSession = %q, %t; want the root LEGION-500, whose claim was written second and whose token sorts last", got, found)
			}
			insert(tx, "legion-legion-legion-513-architect", "legion", "LEGION-510", "LEGION-513", "ses-b", "idle", 1, 0)
			insert(tx, "legion-legion-legion-512-architect", "legion", "LEGION-510", "LEGION-512", "ses-b", "idle", 1, 0)
			got, found, err = s.ArchitectIssueOfSession(ctx, tx, "LEGION-510", "ses-b")
			must(t, err)
			if !found || got != "LEGION-512" {
				t.Errorf("ArchitectIssueOfSession = %q, %t; want LEGION-512, the lower token's, of two child architects", got, found)
			}
		})
	})
	t.Run("the reading daemon's own claim project's root architect answers", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			insert(tx, "legion-acme-legion-600-architect", "acme", "LEGION-600", "LEGION-600", "", "idle", 7, 70)
			insert(tx, "legion-legion-legion-600-architect", "legion", "LEGION-600", "LEGION-600", "", "idle", 3, 30)
			launches, err := s.ArchitectLaunches(ctx, tx, "legion", []string{"LEGION-600"})
			must(t, err)
			generation, served, err := s.ArchitectServed(ctx, tx, "legion", "LEGION-600")
			must(t, err)
			if launches["LEGION-600"] != 3 || generation != 3 || served != 30 {
				t.Errorf("ArchitectLaunches = %d and ArchitectServed = %d, %d; want the legion claim's 3, 3, 30", launches["LEGION-600"], generation, served)
			}
			insert(tx, "legion-zeta-legion-610-architect", "zeta", "LEGION-610", "LEGION-610", "", "idle", 9, 90)
			insert(tx, "legion-beta-legion-610-architect", "beta", "LEGION-610", "LEGION-610", "", "idle", 4, 40)
			launches, err = s.ArchitectLaunches(ctx, tx, "legion", []string{"LEGION-610"})
			must(t, err)
			generation, served, err = s.ArchitectServed(ctx, tx, "legion", "LEGION-610")
			must(t, err)
			if launches["LEGION-610"] != 4 || generation != 4 || served != 40 {
				t.Errorf("ArchitectLaunches = %d and ArchitectServed = %d, %d; want the lower token's (beta) 4, 4, 40", launches["LEGION-610"], generation, served)
			}
		})
	})
	t.Run("StepAgentClaims answers the live architect and a spawned one of another claim project", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			_, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
				('LEGION-700', 'LEGION-700', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'a', 0),
				('LEGION-701', 'LEGION-700', 'LEGION', 'child', 'implementing', 1, 'in_progress', 'b', 0)`)
			must(t, err)
			// The legion architect of LEGION-700 is queued, its session ended: it still holds its
			// role, so it is one of the step agents beside the one the operator spawned under acme.
			insert(tx, "legion-legion-legion-700-architect", "legion", "LEGION-700", "LEGION-700", "", "queued", 1, 0)
			insert(tx, "legion-acme-legion-700-architect", "acme", "LEGION-700", "LEGION-700", "", "idle", 2, 0)
			tokens, err := s.StepAgentClaims(ctx, tx, "LEGION-701")
			must(t, err)
			if want := []claim.Token{"legion-acme-legion-700-architect", "legion-legion-legion-700-architect"}; !slices.Equal(tokens, want) {
				t.Errorf("StepAgentClaims(LEGION-701) = %v, want the queued architect and the one the operator spawned under acme, %v", tokens, want)
			}
			_, err = tx.Exec(ctx, `update issues set status = 'done' where key = 'LEGION-700'`)
			must(t, err)
			tokens, err = s.StepAgentClaims(ctx, tx, "LEGION-701")
			must(t, err)
			if want := []claim.Token{"legion-acme-legion-700-architect"}; !slices.Equal(tokens, want) {
				t.Errorf("StepAgentClaims(LEGION-701) with the root done = %v, want the live architect alone, %v: the queued one is over", tokens, want)
			}
		})
	})
}

// The record's reads of claims keep the answers TestTheRecordsClaimReadsKeepTheirAnswers holds,
// each answer whole, on the fixture (pgplan.ClaimsFixture): 10,000 retired claims of other issues
// and trees, 204 live claims of LEGION-1 to LEGION-43 and 1,000 live claims of project other. The
// test's architects record sessions that retired architects of the fixture's tree LEGION-1000
// record too, under tokens that sort first; ArchitectLaunches answers the named root alone, and
// none of the fixture's roots; neither it nor ArchitectServed takes a retired architect of another
// issue of the tree, or one of the root's own issue under another tree; and StepAgentClaims takes
// no retired architect of its tree, the root's or a child's, no live claim of another issue and no
// live architect of another tree. RoleHolders, IssueClaims,
// HolderClaims and HolderClaimsOfIssue answer both live implementers of LEGION-41, and
// HolderClaimsOfIssue answers HolderClaims' claims of that issue alone; SessionClaimsTree and
// SessionOfTree answer as TestSessionClaimsSeparateTheAskedTreeFromAnotherAndFromNoClaimAtAll
// expects. So the test fails a read that drops one of its conditions on tree or issue:
// ArchitectIssueOfSession's tree, ArchitectLaunches' issue or its tree = issue, ArchitectServed's
// issue or its tree, the issue of StepAgentClaims' first arm or the tree of its second, the issue
// of RoleHolders, of IssueClaims and of HolderClaimsOfIssue, HolderClaims' slot holders, the tree
// of SessionClaimsTree, and the tree of either half of SessionOfTree.
func TestTheRecordsClaimReadsKeepTheirAnswersAmongTenThousandRetiredClaims(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	if _, err := st.Pool().Exec(ctx, pgplan.ClaimsFixture); err != nil {
		t.Fatalf("seed the fixture: %v", err)
	}
	insert := func(tx pgx.Tx, token, project, tree, issue, session, state string, generation int64, served int64) {
		t.Helper()
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry)
			values ($1, $2, $3, $4, 'architect', $5, $6, '', $7, 0, 0, 0, 0, $5, $8)`,
			token, project, tree, issue, generation, session, state, served)
		must(t, err)
	}
	s := NewStore()
	t.Run("the root's architect answers for a session two architects of its tree and a retired one of another tree record", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			// ses-r0 is the session of the fixture's retired root architect of LEGION-1000, whose token
			// sorts before both of these.
			insert(tx, "legion-legion-legion-501-architect", "legion", "LEGION-500", "LEGION-501", "ses-r0", "idle", 1, 0)
			insert(tx, "legion-legion-legion-500-zarchitect", "legion", "LEGION-500", "LEGION-500", "ses-r0", "idle", 1, 0)
			got, found, err := s.ArchitectIssueOfSession(ctx, tx, "LEGION-500", "ses-r0")
			must(t, err)
			if !found || got != "LEGION-500" {
				t.Errorf("ArchitectIssueOfSession = %q, %t; want the root LEGION-500, not the root of another tree that records the session", got, found)
			}
			// ses-r5 is the session of the fixture's retired architect of LEGION-1001, a child in the
			// tree LEGION-1000, whose token sorts before both of these.
			insert(tx, "legion-legion-legion-513-architect", "legion", "LEGION-510", "LEGION-513", "ses-r5", "idle", 1, 0)
			insert(tx, "legion-legion-legion-512-architect", "legion", "LEGION-510", "LEGION-512", "ses-r5", "idle", 1, 0)
			got, found, err = s.ArchitectIssueOfSession(ctx, tx, "LEGION-510", "ses-r5")
			must(t, err)
			if !found || got != "LEGION-512" {
				t.Errorf("ArchitectIssueOfSession = %q, %t; want LEGION-512, the lower token's, of two child architects, not a child of another tree that records the session", got, found)
			}
		})
	})
	t.Run("the reading daemon's own claim project's root architect answers, and no architect of another issue or tree", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			insert(tx, "legion-acme-legion-600-architect", "acme", "LEGION-600", "LEGION-600", "", "idle", 7, 70)
			insert(tx, "legion-legion-legion-600-architect", "legion", "LEGION-600", "LEGION-600", "", "idle", 3, 30)
			launches, err := s.ArchitectLaunches(ctx, tx, "legion", []string{"LEGION-600"})
			must(t, err)
			generation, served, err := s.ArchitectServed(ctx, tx, "legion", "LEGION-600")
			must(t, err)
			if want := map[string]uint64{"LEGION-600": 3}; !maps.Equal(launches, want) || generation != 3 || served != 30 {
				t.Errorf("ArchitectLaunches = %v and ArchitectServed = %d, %d; want the legion claim's %v, 3, 30", launches, generation, served, want)
			}
			insert(tx, "legion-zeta-legion-610-architect", "zeta", "LEGION-610", "LEGION-610", "", "idle", 9, 90)
			insert(tx, "legion-beta-legion-610-architect", "beta", "LEGION-610", "LEGION-610", "", "idle", 4, 40)
			// Two over architect claims of the reading daemon's own claim project, which a read that
			// took them would answer before beta's: one of LEGION-611, another issue of the tree
			// LEGION-610, and one of LEGION-610 made while it stood in the tree LEGION-608. The fixture
			// holds no claim of either shape: its keys are LEGION-1 to LEGION-43 and LEGION-1000 up, and
			// each of its claims stands at generation 0 and entry 0, the answer of a read that finds no
			// claim.
			insert(tx, "legion-legion-legion-611-architect", "legion", "LEGION-610", "LEGION-611", "", "queued", 5, 50)
			insert(tx, "legion-legion-legion-610-architect", "legion", "LEGION-608", "LEGION-610", "", "queued", 6, 60)
			launches, err = s.ArchitectLaunches(ctx, tx, "legion", []string{"LEGION-610"})
			must(t, err)
			generation, served, err = s.ArchitectServed(ctx, tx, "legion", "LEGION-610")
			must(t, err)
			if want := map[string]uint64{"LEGION-610": 4}; !maps.Equal(launches, want) || generation != 4 || served != 40 {
				t.Errorf("ArchitectLaunches = %v and ArchitectServed = %d, %d; want the lower token's (beta) %v, 4, 40", launches, generation, served, want)
			}
		})
	})
	t.Run("StepAgentClaims answers the live architect and a spawned one of another claim project, and no over architect of the tree or live claim of another issue or tree", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			_, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
				('LEGION-700', 'LEGION-700', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'a', 0),
				('LEGION-701', 'LEGION-700', 'LEGION', 'child', 'implementing', 1, 'in_progress', 'b', 0),
				('LEGION-702', 'LEGION-700', 'LEGION', 'child', 'done', 1, 'done', 'c', 0)`)
			must(t, err)
			insert(tx, "legion-legion-legion-700-architect", "legion", "LEGION-700", "LEGION-700", "", "queued", 1, 0)
			// LEGION-702 left the workflow done, so its queued architect is over.
			insert(tx, "legion-legion-legion-702-architect", "legion", "LEGION-700", "LEGION-702", "", "queued", 1, 0)
			insert(tx, "legion-acme-legion-700-architect", "acme", "LEGION-700", "LEGION-700", "", "idle", 2, 0)
			tokens, err := s.StepAgentClaims(ctx, tx, "LEGION-701")
			must(t, err)
			if want := []claim.Token{"legion-acme-legion-700-architect", "legion-legion-legion-700-architect"}; !slices.Equal(tokens, want) {
				t.Errorf("StepAgentClaims(LEGION-701) = %v, want the queued architect and the one the operator spawned under acme, %v", tokens, want)
			}
		})
	})
	t.Run("the reads of LEGION-41's claims answer both of its implementers and no claim of another issue", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			// LEGION-41's two implementers hold their sessions, as a registration holds each, and so
			// does LEGION-7's live architect: the fixture writes no claim_sessions row, and RoleHolders
			// leaves out a claim that holds none, so without that hold no claim of another issue holds
			// its role for a read that names no issue. LEGION-7 holds a slot beside LEGION-41, so
			// HolderClaims answers the claims of a second issue, which HolderClaimsOfIssue leaves out.
			_, err := tx.Exec(ctx, `insert into claim_sessions (project, kind, name, claim) values
				('legion', 'session', 'ses-41a', 'legion-legion-legion-41-implementer'),
				('legion', 'session', 'ses-41b', 'legion-legion-legion-41-implementer-2'),
				('legion', 'session', 'ses-30', 'legion-legion-legion-7-architect');
				insert into slots (issue, index, admitted_at) values ('LEGION-41', 0, now()), ('LEGION-7', 1, now())`)
			must(t, err)
			const (
				implementer  = claim.Token("legion-legion-legion-41-implementer")
				implementer2 = claim.Token("legion-legion-legion-41-implementer-2")
			)
			holders, err := s.RoleHolders(ctx, tx, "LEGION-41")
			must(t, err)
			slices.SortFunc(holders, func(a, b RoleHolder) int { return strings.Compare(string(a.Claim), string(b.Claim)) })
			if want := []RoleHolder{
				{Role: claim.RoleImplementer, Session: "ses-41a", Claim: implementer, WorksStep: true},
				{Role: claim.RoleImplementer, Session: "ses-41b", Claim: implementer2},
			}; !slices.Equal(holders, want) {
				t.Errorf("RoleHolders(LEGION-41) = %+v, want both implementers, the role's own token working its step, %+v", holders, want)
			}
			claims, err := s.IssueClaims(ctx, tx, "legion", "LEGION-41")
			must(t, err)
			if want := []IssueClaim{{Token: implementer, Role: claim.RoleImplementer}, {Token: implementer2, Role: claim.RoleImplementer}}; !slices.Equal(claims, want) {
				t.Errorf("IssueClaims(legion, LEGION-41) = %+v, want both implementers, %+v", claims, want)
			}
			byToken := func(a, b HolderClaim) int { return strings.Compare(string(a.Token), string(b.Token)) }
			slotted, err := s.HolderClaims(ctx, tx, "legion", "LEGION")
			must(t, err)
			slices.SortFunc(slotted, byToken)
			var tokens []claim.Token
			var of41 []HolderClaim
			for _, held := range slotted {
				tokens = append(tokens, held.Token)
				if held.Issue == "LEGION-41" {
					of41 = append(of41, held)
				}
			}
			if want := []claim.Token{implementer, implementer2, "legion-legion-legion-7-architect", "legion-legion-legion-7-implementer",
				"legion-legion-legion-7-planner", "legion-legion-legion-7-reviewer", "legion-legion-legion-7-tester"}; !slices.Equal(tokens, want) {
				t.Errorf("HolderClaims(legion) holds %v, want the claims of the slot holders LEGION-41 and LEGION-7 alone, %v", tokens, want)
			}
			ofIssue, err := s.HolderClaimsOfIssue(ctx, tx, "legion", "LEGION", "LEGION-41")
			must(t, err)
			slices.SortFunc(ofIssue, byToken)
			if want := []HolderClaim{
				{Token: implementer, Issue: "LEGION-41", Role: claim.RoleImplementer, Tree: "LEGION-41", State: supervise.StateWorking},
				{Token: implementer2, Issue: "LEGION-41", Role: claim.RoleImplementer, Tree: "LEGION-41", State: supervise.StateIdle},
			}; !slices.Equal(ofIssue, want) || !slices.Equal(ofIssue, of41) {
				t.Errorf("HolderClaimsOfIssue(legion, LEGION-41) = %+v, want both implementers %+v, HolderClaims' claims of LEGION-41 (%+v)", ofIssue, want, of41)
			}
		})
	})
	t.Run("a session is of the tree whose claim records it or left it behind, and of no other tree", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			// left-30 is a name LEGION-7's live architect, of the tree LEGION-5, left behind; its
			// current session is ses-30.
			_, err := tx.Exec(ctx, `insert into claim_sessions (project, kind, name, claim) values
				('legion', 'session', 'left-30', 'legion-legion-legion-7-architect')`)
			must(t, err)
			for _, tc := range []struct {
				name, tree, session string
				// inTree is SessionClaimsTree's answer, ofTree SessionOfTree's.
				inTree, ofTree bool
			}{
				{name: "the current session of a claim of the tree", tree: "LEGION-5", session: "ses-30", inTree: true, ofTree: true},
				{name: "a session a claim of the tree left behind", tree: "LEGION-5", session: "left-30", ofTree: true},
				{name: "the current session of a retired claim of another tree", tree: "LEGION-5", session: "ses-r0"},
				{name: "a session a claim of another tree left behind", tree: "LEGION-1", session: "left-30"},
			} {
				inTree, err := s.SessionClaimsTree(ctx, tx, tc.tree, tc.session)
				must(t, err)
				ofTree, err := s.SessionOfTree(ctx, tx, tc.tree, tc.session)
				must(t, err)
				if inTree != tc.inTree || ofTree != tc.ofTree {
					t.Errorf("%s: %s claims %s = %t and is one of its sessions = %t, want %t and %t", tc.name, tc.session, tc.tree, inTree, ofTree, tc.inTree, tc.ofTree)
				}
			}
		})
	})
}
