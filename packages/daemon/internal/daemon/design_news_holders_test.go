package daemon

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// noPhaseRows is a record.Store of an issue that has no phases rows and no plan rows, whose every
// role's worker is that role's own claim (record.StepWorkerAt). It answers those two reads alone.
type noPhaseRows struct{ record.Store }

func (noPhaseRows) Phases(context.Context, pgx.Tx, string) ([]record.PhaseRow, error) {
	return nil, nil
}

func (noPhaseRows) Plan(context.Context, pgx.Tx, string, uint64) (*record.StoredPlan, error) {
	return nil, nil
}

// A phase worker holds a member's phase, and only a phase worker does (record.PhaseHolder):
// admitted, which phase.RoleFor answers the tree's architect for since #3711, has no phase holder,
// since a member there has not started its work and its first phase's start carries its news;
// accepting, which the owning architect holds, is named through record.NewsClaims.HolderOf and not
// here; a phase no role works names none. A member in reviewing names its reviewer's claim, the
// worker of its role where the issue's phases rows name no step's agent. Each member is read as the
// store reads an issue whose run has no plan rows, with the one running step of the task default at
// its phase (record.IssueStanding), which is how every member reaches record.PhaseHolder
// (record.NewsClaims.Member).
func TestOnlyAPhaseWorkerHoldsAMembersPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		phase phase.Phase
		role  claim.Role
	}{
		{phase.Admitted, ""},
		{phase.Accepting, ""},
		{phase.AwaitingPerson, ""},
		{phase.Reviewing, claim.RoleReviewer},
		{phase.Merging, claim.RoleMerger},
	} {
		member := record.IssueStanding("LEGION-801", pods.StepStanding{Phase: tc.phase})
		member.Project = "LEGION"
		claims := record.NewNewsClaims(member, nil)
		holder, held, err := record.PhaseHolder(t.Context(), nil, claims, noPhaseRows{}, member, claim.Agent(phase.RoleFor(tc.phase)))
		if err != nil {
			t.Fatalf("the holder of a member in %s: %v", tc.phase, err)
		}
		if held != (tc.role != "") || held && holder.Role != tc.role {
			t.Fatalf("the holder of a member in %s = %+v (held %t), want role %q", tc.phase, holder, held, tc.role)
		}
		if held {
			if want, _ := claim.NewToken("legion", "LEGION-801", tc.role); holder.Token != want {
				t.Fatalf("the holder of a member in %s is %s, want %s", tc.phase, holder.Token, want)
			}
		}
	}
}

func TestPhaseHoldersOfTwoAgentsReadTheirMembersPhasesRowsOnce(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-801"
	implementer := mustClaimToken(t, issue, claim.RoleImplementer)
	reviewer := mustClaimToken(t, issue, claim.RoleReviewer)
	member := record.Issue{Key: issue, Project: "LEGION", Running: []record.RunningStep{
		{RunsAsAgent: "first", Role: claim.RoleTester},
		{RunsAsAgent: "second", Role: claim.RoleReviewer},
	}}
	// A member with no plan rows: each role's holder is read off its row now (record.PhaseHolder).
	phases := &phaseReadsByIssue{Store: phaseRowsRecords{Store: noPhaseRows{}, rows: []record.PhaseRow{
		{Issue: issue, Role: claim.RoleTester, Claim: implementer, StepTask: "a", Entry: 2},
		{Issue: issue, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "b", Entry: 3},
	}}, reads: map[string]int{}}
	claims := record.NewNewsClaims(member, nil)
	for _, want := range []struct {
		agent claim.Agent
		token claim.Token
	}{{"first", implementer}, {"second", reviewer}} {
		holder, held, err := record.PhaseHolder(t.Context(), nil, claims, phases, member, want.agent)
		if err != nil {
			t.Fatal(err)
		}
		if !held || holder.Token != want.token {
			t.Fatalf("holder of %s = %+v (held %t), want claim %s", want.agent, holder, held, want.token)
		}
	}
	if want := map[string]int{issue: 1}; !reflect.DeepEqual(phases.reads, want) {
		t.Fatalf("the reads of each issue's phases rows = %v, want %v: once for both agents", phases.reads, want)
	}
}

// The holder of a member's phase is named from the member's record (record.NewsClaims.Member). A caller
// that read none of the tree's issues hands none over (record.NewNewsClaims), and a member is then read
// from the record with the rest of the tree, so the tester's claim is named for a member in
// testing, and that claim is told by a task now. Without that read the member would be the zero
// issue, in no phase, which names no holder and reads as told at its next start. A key the record
// holds no issue of in the tree is an error, never a member told at its next start.
func TestAMemberIsNamedByItsRealPhaseWhenItsCallerHandedNoIssueOver(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Testing)
	tester := r.holder(reconcileChild, claim.RoleTester, supervise.StateIdle, "", 1)
	child := record.ToldKey{Issue: reconcileChild, Audience: record.AudienceHolder, Agent: claim.Agent(claim.RoleTester)}

	var holders map[record.ToldKey]record.OwedHolder
	r.inTx(func(tx pgx.Tx) error {
		var err error
		holders, err = record.ReadOwedHolders(r.ctx, tx, r.records, record.NewNewsClaims(root, nil), []record.ToldKey{child})
		return err
	})
	holder, held := holders[child]
	if !held || holder.Token != tester || holder.Issue.Phase != phase.Testing || holder.Entry != 1 {
		t.Fatalf("the holder of %s, which no caller handed over = %+v (held %t), want its tester's claim %s at entry 1",
			reconcileChild, holder, held, tester)
	}
	if told := holderTold(holder.Run, holder.Entry); told != workflow.NewsSentNow {
		t.Fatalf("the tester of %s is told %q, want %q: its claim runs at its phase's entry and holds no task", reconcileChild, told, workflow.NewsSentNow)
	}

	const unknown = "LEGION-699"
	err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.ReadOwedHolders(ctx, tx, r.records, record.NewNewsClaims(root, nil),
			[]record.ToldKey{{Issue: unknown, Audience: record.AudienceHolder, Agent: claim.Agent(claim.RoleTester)}})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "the record holds no issue "+unknown) {
		t.Fatalf("the holder of %s, which the record does not hold = %v, want an error naming it", unknown, err)
	}
}

// phaseReadsByIssue is a record.Store that counts its reads of each issue's phases rows
// (record.Store.Phases), by issue.
type phaseReadsByIssue struct {
	record.Store
	reads map[string]int
}

func (s *phaseReadsByIssue) Phases(ctx context.Context, tx pgx.Tx, issue string) ([]record.PhaseRow, error) {
	s.reads[issue]++
	return s.Store.Phases(ctx, tx, issue)
}

// A phase worker that holds a told row owed news is named, with its entry, by one read of its
// member's phases rows (record.PhaseHolder), in the read of who is told each such row
// (record.ReadOwedHolders), which a settlement runs under the fact lock (settleNews). The root's
// architect is named from no rows (record.NewsClaims.RootArchitect), so the root's rows are read
// for its entry. Here the member's tester stands at entry 1 and the root's architect, which holds
// one told row, at entry 2, and the two issues' rows are read once each. The two are each other's
// control: a read that took each holder's entry from a second read of its rows reads the member's
// twice, and one that read no rows for the entry names the architect at entry 0.
func TestAPhaseWorkerHoldingOwedNewsIsNamedWithItsEntryByOneReadOfItsPhasesRows(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Testing)
	tester := r.holder(reconcileChild, claim.RoleTester, supervise.StateIdle, "", 1)
	architect := r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, "", 2)
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: reconcileRoot, Role: claim.RoleArchitect, Claim: architect, Entry: 2,
			EntryTask: "Coordinate the tree.", EntryRaisedAt: time.Now().UTC()})
	})
	member, architectRow := record.ToldKey{Issue: reconcileChild, Audience: record.AudienceHolder, Agent: claim.Agent(claim.RoleTester)}, record.ToldKey{Issue: reconcileRoot, Audience: record.AudienceArchitect}

	counted := &phaseReadsByIssue{Store: r.records, reads: map[string]int{}}
	var holders map[record.ToldKey]record.OwedHolder
	r.inTx(func(tx pgx.Tx) error {
		var err error
		holders, err = record.ReadOwedHolders(r.ctx, tx, counted, record.NewNewsClaims(root, nil), []record.ToldKey{member, architectRow})
		return err
	})
	if holder, held := holders[member]; !held || holder.Token != tester || holder.Entry != 1 {
		t.Fatalf("the holder of %s in testing = %+v (held %t), want its tester's claim %s at entry 1", reconcileChild, holder, held, tester)
	}
	if holder, held := holders[architectRow]; !held || holder.Token != architect || holder.Entry != 2 {
		t.Fatalf("the holder of %s's architect row = %+v (held %t), want its architect's claim %s at entry 2", reconcileRoot, holder, held, architect)
	}
	if want := map[string]int{reconcileChild: 1, reconcileRoot: 1}; !reflect.DeepEqual(counted.reads, want) {
		t.Fatalf("the reads of each issue's phases rows = %v, want %v: each holder's rows are read once", counted.reads, want)
	}
}

// The owner walk of a member in accepting reads every issue of the tree (record.NewsClaims' owner walk),
// since a caller hands over the facts it read of the tree, whole, or nothing (record.NewNewsClaims). So a
// member in accepting whose parent's own architect holds its role is held by that architect, never
// by the root's, whether the walk reads the tree itself, asked first with nothing handed over, or
// reads the facts its caller handed over.
func TestAMemberInAcceptingIsHeldByItsParentsArchitectWhateverItsCallerHandedOver(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	accepting := r.member(reconcileGrandchild, reconcileChild, phase.Accepting)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)
	own := r.holder(reconcileChild, claim.RoleArchitect, supervise.StateWorking, "", 0)

	for _, handed := range []bool{false, true} {
		var holder record.NewsHolder
		var held bool
		r.inTx(func(tx pgx.Tx) error {
			var facts *record.NewsFacts
			if handed {
				read, err := record.TreeNewsFacts(r.ctx, r.records, tx, config.DesignGateRootIssues.Steps(), reconcileRoot)
				if err != nil {
					return err
				}
				facts = &read
			}
			var err error
			holder, held, err = record.NewNewsClaims(root, facts).HolderOf(r.ctx, tx, r.records, accepting, claim.Agent(claim.RoleArchitect))
			return err
		})
		if !held || holder.Token != own || holder.Issue.Key != reconcileChild || holder.Role != claim.RoleArchitect {
			t.Fatalf("the holder of %s in accepting, the facts handed over %t = %+v (held %t), want its parent's architect %s",
				reconcileGrandchild, handed, holder, held, own)
		}
	}
}

// The claim that holds a member's phase is the claim of the agent that works the step of the
// phase's role (record.WorkerClaim), not that role's own claim. Here the agent of a key, started
// as the implementer, works the tester's step in its own claim, and the tester's own claim of an
// earlier version of the plan stands beside it, given the same entry. The member is owed the
// spec's news: the keyed agent's claim is named its holder, the reconcile queues the member's
// news-only start naming that claim, since a start naming none reads back as the tester's own
// token (record.SuperviseRequest.ClaimOf), and that start hands the news to the keyed agent's
// claim. The tester's own claim is told nothing.
func TestADesignNewsOfAStepAKeyedAgentWorksReachesThatAgentsClaim(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Testing)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	own := r.holder(reconcileRoot, claim.RoleTester, supervise.StateIdle, "", 1)
	keyed := mustClaimToken(t, reconcileRoot, claim.RoleImplementer)
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: reconcileRoot, Role: claim.RoleTester, Claim: keyed, StepTask: "t",
			StepPlace: 2, Entry: 1, EntryTask: "Work the phase.", EntryRaisedAt: time.Now().UTC()}); err != nil {
			return err
		}
		_, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, suspended_by)
			values ($1, 'legion', $2, $3, $4, 1, 'ses-keyed', '/sessions/keyed.jsonl', $5, 1, 0, 0, 0, 0, 1, '')`,
			string(keyed), reconcileRoot, reconcileRoot, string(claim.RoleTester), string(supervise.StateIdle))
		return err
	})

	member := record.ToldKey{Issue: reconcileRoot, Audience: record.AudienceHolder, Agent: claim.Agent(claim.RoleTester)}
	var holders map[record.ToldKey]record.OwedHolder
	r.inTx(func(tx pgx.Tx) error {
		var err error
		holders, err = record.ReadOwedHolders(r.ctx, tx, r.records, record.NewNewsClaims(root, nil), []record.ToldKey{member})
		return err
	})
	holder, held := holders[member]
	if !held || holder.Token != keyed || holder.Role != claim.RoleTester || holder.Entry != 1 {
		t.Fatalf("the holder of %s in testing = %+v (held %t), want the keyed agent's claim %s on the tester's step at entry 1, not the tester's own claim %s",
			reconcileRoot, holder, held, keyed, own)
	}
	if told := holderTold(holder.Run, holder.Entry); told != workflow.NewsSentNow {
		t.Fatalf("the keyed agent's claim is told %q, want %q: it runs at its step's entry and holds no task", told, workflow.NewsSentNow)
	}

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	want := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleTester, Claim: keyed, Generation: 1, Phase: phase.Testing, News: true,
		PlanTask: "t"}
	if len(starts) != 1 || starts[0].row.Issue != reconcileRoot || !reflect.DeepEqual(starts[0].request, want) {
		t.Fatalf("the news-only starts = %+v, want one %+v on %s", starts, want, reconcileRoot)
	}

	ownMachine := r.machine(reconcileRoot, claim.RoleTester, supervise.StateIdle, "", 1)
	keyedMachine, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
		Role: claim.RoleTester, State: supervise.StateIdle, Generation: 1, Session: "ses-keyed", SessionFile: "/tmp/keyed.jsonl",
		GivenEntry: 1}, "")
	if err != nil {
		t.Fatalf("create the keyed agent's claim: %v", err)
	}
	if err := r.runner.execute(r.ctx, starts[0].row); err != nil {
		t.Fatalf("run the news-only start: %v", err)
	}
	if _, news := pendingNews(t, keyedMachine); !keyedMachine.Claim().Pending.NewsOnly ||
		!reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{heldItem(reconcileRoot, 4)}) {
		t.Fatalf("the keyed agent's task carries %+v, want the news-only item of the spec from 4 to 5", news)
	}
	ownMachine.Wait()
	if pending := ownMachine.Claim().Pending; pending != nil {
		t.Fatalf("the tester's own claim holds %+v, want nothing: the keyed agent works the tester's step", pending)
	}
}

func TestANewsStartForTheRolesOwnClaimDoesNotCountForAKeyedHolder(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Testing)
	keyed := mustClaimToken(t, root.Key, claim.RoleImplementer)
	start := record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleTester, Generation: root.Generation, Phase: phase.Testing, News: true}
	queue := func(tx pgx.Tx, request record.SuperviseRequest) error {
		row, err := record.NewOutboxRow(root.Key, request, time.Now().UTC())
		if err != nil {
			return err
		}
		return r.records.Enqueue(r.ctx, tx, row)
	}
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "t", Entry: 1}); err != nil {
			return err
		}
		return queue(tx, start)
	})

	member := record.ToldKey{Issue: root.Key, Audience: record.AudienceHolder, Agent: claim.Agent(claim.RoleTester)}
	read := func() record.OwedHolder {
		var holder record.OwedHolder
		r.inTx(func(tx pgx.Tx) error {
			holders, err := record.ReadOwedHolders(r.ctx, tx, r.records, record.NewNewsClaims(root, nil), []record.ToldKey{member})
			holder = holders[member]
			return err
		})
		if holder.Token != keyed {
			t.Fatalf("the tester's step is held by %q, want the keyed claim %s", holder.Token, keyed)
		}
		return holder
	}
	if run := read().Run; record.NewsStartQueued(run) {
		t.Fatalf("the keyed holder %s counts the role's own news start as its own: %+v", keyed, run.Queued)
	}

	named := start
	named.Claim = keyed
	r.inTx(func(tx pgx.Tx) error { return queue(tx, named) })
	if run := read().Run; !record.NewsStartQueued(run) || len(run.Queued) != 1 || run.Queued[0].Request != named {
		t.Fatalf("the keyed holder %s sees queued rows %+v, want only its named news start", keyed, run.Queued)
	}
}

// A member in accepting that no sub-architect owns is held by the tree's root architect, which
// answers its news itself: the root architect's summary says so (workflow.NewsYouAnswer), and never
// that a task tells it or that its next start carries it.
func TestTheRootArchitectsSummarySaysItAnswersAMemberInAcceptingItOwns(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Accepting)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)

	var drafts []memberDraft
	r.inTx(func(tx pgx.Tx) error {
		root, err := r.records.Issue(r.ctx, tx, reconcileRoot)
		if err != nil {
			return err
		}
		drafts, err = readTreeMembers(r.ctx, tx, r.records, config.DesignGateRootIssues.Steps(), record.NewNewsClaims(*root, nil))
		return err
	})
	for _, draft := range drafts {
		if draft.issue.Key == reconcileChild {
			if draft.state != workflow.NewsYouAnswer {
				t.Fatalf("the summary tells %s %q, want %q: the root architect holds it in accepting", reconcileChild, draft.state, workflow.NewsYouAnswer)
			}
			return
		}
	}
	t.Fatalf("the summary's members = %+v, want a line for %s", drafts, reconcileChild)
}

// runningTask is one task of a plan runningPlan writes: its id, its steps as a plan writes them
// (`tester+reviewer` joins two), and the step place it runs at.
type runningTask struct {
	id    string
	steps string
	at    int
}

// runningPlan writes the plan the owner gave the rig's root for generation 1: each of tasks, in
// order, running at its place. Each step has the type plan.BuiltinRoles gives its role and keeps its
// join (record.PlanStep.Together). record.NameAgents names the agents as it names a given plan's.
// It answers the named steps of each task, by task id, in place order.
func (r *newsReconcileRig) runningPlan(tasks ...runningTask) map[string][]record.PlanStep {
	r.t.Helper()
	version := record.PlanVersion{Issue: reconcileRoot, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(r.t, reconcileRoot, claim.RoleArchitect), GivenAt: time.Now().UTC().Add(-time.Hour)}
	roles := planwords.BuiltinRoles()
	var planned []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		planned = append(planned, record.PlanTask{Issue: reconcileRoot, Generation: 1, Task: task.id, PlanVersion: 2,
			BlockText: "Build " + task.id + ".", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: task.at}})
		parsed, err := planwords.ParseSteps(task.steps)
		if err != nil {
			r.t.Fatalf("parse the steps %q: %v", task.steps, err)
		}
		for i, step := range parsed {
			steps = append(steps, record.PlanStep{Issue: reconcileRoot, Generation: 1, Task: task.id, Position: i + 1, Role: step.Role,
				Type: roles[step.Role].Type, AgentKey: step.Key, Together: step.Together})
		}
	}
	steps = record.NameAgents(nil, nil, nil, steps)
	r.inTx(func(tx pgx.Tx) error { return r.records.PutPlan(r.ctx, tx, version, planned, steps) })
	named := map[string][]record.PlanStep{}
	for _, step := range steps {
		named[step.Task] = append(named[step.Task], step)
	}
	return named
}

// stepRow writes role's phases row of the rig's root for the step at place of task, naming token at
// entry. A task of "" and a place of 0 write the role's row of no step, as a new generation leaves it.
func (r *newsReconcileRig) stepRow(role claim.Role, token claim.Token, task string, place int, entry int64) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: reconcileRoot, Role: role, Claim: token, StepTask: task,
			StepPlace: place, Entry: entry, EntryTask: "Work the step.", EntryRaisedAt: time.Now().UTC()})
	})
}

// owedHoldersOf is the holder of each told row of agents on the rig's root (record.ReadOwedHolders),
// by agent, read in one transaction. An agent whose holder cannot be named is absent.
func (r *newsReconcileRig) owedHoldersOf(root record.Issue, agents ...claim.Agent) map[claim.Agent]record.OwedHolder {
	r.t.Helper()
	keys := make([]record.ToldKey, 0, len(agents))
	for _, agent := range agents {
		keys = append(keys, record.ToldKey{Issue: reconcileRoot, Audience: record.AudienceHolder, Agent: agent})
	}
	var holders map[record.ToldKey]record.OwedHolder
	r.inTx(func(tx pgx.Tx) error {
		var err error
		holders, err = record.ReadOwedHolders(r.ctx, tx, r.records, record.NewNewsClaims(root, nil), keys)
		return err
	})
	byAgent := map[claim.Agent]record.OwedHolder{}
	for _, key := range keys {
		if holder, held := holders[key]; held {
			byAgent[key.Agent] = holder
		}
	}
	return byAgent
}

// agentToken is the claim token of agent on the rig's root, as record.PlaceClaim builds it.
func agentToken(t *testing.T, agent claim.Agent) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", reconcileRoot, agent)
	if err != nil {
		t.Fatalf("the claim token of %s: %v", agent, err)
	}
	return token
}

// A step that the plan joins to the step before it runs at the place of the join's first step
// (record.RunningOf). Its phases row and its plan step stand at its own place. So the holder of the
// join's later step is the worker of that place (record.PhaseHolder), in either order of the join:
// the claim its own row names where that row stands, and the claim of its plan step
// (record.PlaceClaim) where its row is missing or a new generation cleared it. A cleared row's own
// claim does not hold it. Its entry and plan task come from that same row (record.ReadOwedHolders),
// and its phase is the join's. Each plan has a step of the later step's role before the join, and
// that step's row names the role's own claim: it is outside the join and holds nothing of it. The
// send tells the later step's record only to the later step's holder (record.NewsClaims.HoldsRecord).
// A start reads its claim's entry from that row again (record.StepRowOfClaim), including a
// news-only start of a cleared row, whose task is empty. A start whose step has reported reads
// its role's row now.
// After the join takes the report of one step, that step holds no news, and the other step still
// holds its own.
//
// The fault: the later step read the first step's place, missed its own row and took the claim of
// the first step's plan step. So the first step's claim received the later step's news.
func TestAJoinedStepIsHeldByTheWorkerOfItsOwnPlace(t *testing.T) {
	t.Parallel()
	for _, join := range []struct {
		steps       string
		at          phase.Phase
		lead, later claim.Role
	}{
		{steps: "implementer reviewer tester+reviewer", at: phase.Testing, lead: claim.RoleTester, later: claim.RoleReviewer},
		{steps: "implementer tester reviewer+tester", at: phase.Reviewing, lead: claim.RoleReviewer, later: claim.RoleTester},
	} {
		for _, row := range []string{"own row", "no row", "cleared row"} {
			t.Run(join.steps+"/"+row, func(t *testing.T) {
				t.Parallel()
				r := newNewsReconcileRig(t)
				root := r.member(reconcileRoot, "", join.at)
				steps := r.runningPlan(runningTask{id: "a", steps: join.steps, at: 3})["a"]
				if len(steps) != 4 || claim.Role(steps[1].Role) != join.later || claim.Role(steps[2].Role) != join.lead ||
					claim.Role(steps[3].Role) != join.later || !steps[3].Together {
					t.Fatalf("the plan's steps = %+v, want %s at 2, %s at 3 and %s joined to it at 4: the case's premise",
						steps, join.later, join.lead, join.later)
				}
				earlierAgent, leadAgent, laterAgent := steps[1].RunsAsAgent(), steps[2].RunsAsAgent(), steps[3].RunsAsAgent()
				earlier, lead, planned := agentToken(t, earlierAgent), agentToken(t, leadAgent), agentToken(t, laterAgent)
				override := agentToken(t, claim.Agent(string(join.later)+"-7"))
				if planned == earlier || planned == lead {
					t.Fatalf("the later step's agent %s runs on %s, the claim of an earlier step or of the join's first: the case's premise",
						laterAgent, planned)
				}
				r.stepRow(join.later, earlier, "a", 2, 1)
				r.stepRow(join.lead, lead, "a", 3, 2)
				wantToken, wantEntry, wantTask := planned, int64(0), "a"
				switch row {
				case "own row":
					r.stepRow(join.later, override, "a", 4, 3)
					wantToken, wantEntry = override, 3
				case "cleared row":
					r.stepRow(join.later, override, "", 0, 3)
					wantEntry, wantTask = 3, ""
				}
				holdsAt := func(when string, holder record.OwedHolder, held bool, role claim.Role, token claim.Token, entry int64, task string) {
					t.Helper()
					if !held || holder.Role != role || holder.Token != token || holder.Entry != entry || holder.PlanTask != task || holder.Phase != join.at {
						t.Fatalf("%s, the %s's holder = %+v (held %t), want claim %s at entry %d of task %q in %s",
							when, role, holder, held, token, entry, task, join.at)
					}
				}
				holders := r.owedHoldersOf(root, leadAgent, laterAgent)
				leadHolder, leadHeld := holders[leadAgent]
				holdsAt("at the join", leadHolder, leadHeld, join.lead, lead, 2, "a")
				laterHolder, laterHeld := holders[laterAgent]
				holdsAt("at the join", laterHolder, laterHeld, join.later, wantToken, wantEntry, wantTask)

				member := readIssue(t, r.pool, reconcileRoot)
				told := []record.DesignTold{{Issue: reconcileRoot, Audience: record.AudienceHolder, Agent: leadAgent},
					{Issue: reconcileRoot, Audience: record.AudienceHolder, Agent: laterAgent}}
				var leadHolds, laterHolds bool
				var leadRow, laterRow record.PhaseRow
				r.inTx(func(tx pgx.Tx) error {
					claims := record.NewNewsClaims(root, nil)
					var err error
					if leadHolds, err = claims.HoldsRecord(r.ctx, tx, r.records, *member, told, laterAgent, lead); err != nil {
						return err
					}
					if laterHolds, err = claims.HoldsRecord(r.ctx, tx, r.records, *member, told, laterAgent, wantToken); err != nil {
						return err
					}
					if laterRow, err = record.StepRowOfClaim(r.ctx, tx, r.records, "legion", *member, join.later, wantTask, wantToken); err != nil {
						return err
					}
					leadRow, err = record.StepRowOfClaim(r.ctx, tx, r.records, "legion", *member, join.lead, "a", lead)
					return err
				})
				if laterRow.Entry != wantEntry {
					t.Fatalf("at the join, the later step's start reads entry %d of task %q, want %d", laterRow.Entry, wantTask, wantEntry)
				}
				if leadRow.Entry != 2 {
					t.Fatalf("at the join, the first step's start reads entry %d, want 2", leadRow.Entry)
				}
				if leadHolds || !laterHolds {
					t.Fatalf("the record of %s is held by the first step's claim %s %t and by %s %t, want by %s alone",
						laterAgent, lead, leadHolds, wantToken, laterHolds, wantToken)
				}
				if row != "own row" {
					return
				}

				r.inTx(func(tx pgx.Tx) error { return r.records.ReportJoinedStep(r.ctx, tx, reconcileRoot, 1, "a", 3, 0) })
				holders = r.owedHoldersOf(root, leadAgent, laterAgent)
				if holder, held := holders[leadAgent]; held {
					t.Fatalf("after the first step's report, its agent %s is held by %+v, want no holder", leadAgent, holder)
				}
				laterHolder, laterHeld = holders[laterAgent]
				holdsAt("after the first step's report", laterHolder, laterHeld, join.later, override, 3, "a")
				member = readIssue(t, r.pool, reconcileRoot)
				r.inTx(func(tx pgx.Tx) error {
					var err error
					leadRow, err = record.StepRowOfClaim(r.ctx, tx, r.records, "legion", *member, join.lead, "a", lead)
					return err
				})
				if leadRow.Entry != 2 {
					t.Fatalf("after the first step's report, its start reads entry %d, want the role's row now at entry 2", leadRow.Entry)
				}

				r.inTx(func(tx pgx.Tx) error {
					if err := r.records.RetractJoinedReport(r.ctx, tx, reconcileRoot, 1, "a", 3, 0); err != nil {
						return err
					}
					return r.records.ReportJoinedStep(r.ctx, tx, reconcileRoot, 1, "a", 4, 0)
				})
				holders = r.owedHoldersOf(root, leadAgent, laterAgent)
				if holder, held := holders[laterAgent]; held {
					t.Fatalf("after the later step's report, its agent %s is held by %+v, want no holder", laterAgent, holder)
				}
				leadHolder, leadHeld = holders[leadAgent]
				holdsAt("after the later step's report", leadHolder, leadHeld, join.lead, lead, 2, "a")
			})
		}
	}
}

// Two tasks of one plan each run a step of one role on a claim of its own. Task a's tester runs on
// the tester's own claim at entry 1, and task b's runs on tester-2's claim at entry 2. Each holder
// takes the entry and the plan task of its own step's row (record.ReadOwedHolders). The reconcile
// then queues each claim's news-only start for its own task. Each start runs through the outbox's
// executor on idle claims that were each given their own step's entry. Each start reads that
// claim's entry from its own step's row again (record.StepRowOfClaim), so each claim is handed the
// spec from 4 to 5 on its own agent's record, by its own start, on its own task. Task a's start
// tells task b's claim nothing, and the credit of task a's turn raises task a's record alone, so
// task b's start still tells task b.
//
// The fault, at the queue: each holder read its role's row now, the row with the highest entry. So
// the claim of task a was weighed at task b's entry and named task b, and it received no news-only
// start. The fault, at the start: the executor read its role's row now too. So task a's start
// weighed task a's claim at task b's entry and finished without telling it.
func TestTwoClaimsOfOneRoleAreEachToldAtTheirOwnStepsEntryAndTask(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Testing)
	steps := r.runningPlan(runningTask{id: "a", steps: "implementer tester", at: 2}, runningTask{id: "b", steps: "implementer tester", at: 2})
	type stepClaim struct {
		agent claim.Agent
		token claim.Token
		entry int64
	}
	held := map[string]stepClaim{}
	for task, entry := range map[string]int64{"a": 1, "b": 2} {
		agent := steps[task][1].RunsAsAgent()
		token := agentToken(t, agent)
		r.stepRow(claim.RoleTester, token, task, 2, entry)
		r.inTx(func(tx pgx.Tx) error {
			_, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
				serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, suspended_by)
				values ($1, 'legion', $2, $2, $3, 1, $4, '/sessions/tester.jsonl', $5, 1, 0, 0, 0, 0, $6, '')`,
				string(token), reconcileRoot, string(claim.RoleTester), "ses-"+string(agent), string(supervise.StateIdle), entry)
			return err
		})
		held[task] = stepClaim{agent: agent, token: token, entry: entry}
	}
	if own := mustClaimToken(t, reconcileRoot, claim.RoleTester); held["a"].token != own || held["b"].token == own {
		t.Fatalf("the testers run on %s and %s, want task a's on the tester's own claim %s and task b's on another: the case's premise",
			held["a"].token, held["b"].token, own)
	}
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.toldAgent(reconcileRoot, record.AudienceHolder, held["a"].agent, 4)
	r.toldAgent(reconcileRoot, record.AudienceHolder, held["b"].agent, 4)
	r.record(reconcilePair, "")

	holders := r.owedHoldersOf(root, held["a"].agent, held["b"].agent)
	for task, want := range held {
		holder, found := holders[want.agent]
		if !found || holder.Role != claim.RoleTester || holder.Token != want.token || holder.Entry != want.entry || holder.PlanTask != task {
			t.Fatalf("the holder of %s = %+v (held %t), want claim %s at entry %d of task %s", want.agent, holder, found, want.token, want.entry, task)
		}
	}

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := map[string]record.SuperviseRequest{}
	rows := map[string]record.OutboxRow{}
	for _, start := range r.newsStarts() {
		starts[start.request.PlanTask], rows[start.request.PlanTask] = start.request, start.row
	}
	want := map[string]record.SuperviseRequest{
		"a": {Op: "start", Tree: reconcileRoot, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, News: true, PlanTask: "a"},
		"b": {Op: "start", Tree: reconcileRoot, Role: claim.RoleTester, Claim: held["b"].token, Generation: 1, Phase: phase.Testing, News: true,
			PlanTask: "b"},
	}
	if !reflect.DeepEqual(starts, want) {
		t.Fatalf("the news-only starts by task = %+v, want %+v: one for each claim, on its own task", starts, want)
	}

	machines := map[string]*supervise.Machine{}
	for task, claimed := range held {
		machine, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: claimed.token, Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
			Role: claim.RoleTester, State: supervise.StateIdle, Generation: 1, Session: "ses-" + string(claimed.agent),
			SessionFile: "/tmp/" + string(claimed.agent) + ".jsonl", GivenEntry: claimed.entry}, "")
		if err != nil {
			t.Fatalf("create the claim of task %s's tester: %v", task, err)
		}
		machines[task] = machine
	}
	tells := func(task string) {
		t.Helper()
		claimed := held[task]
		if err := r.runner.execute(r.ctx, rows[task]); err != nil {
			t.Fatalf("run task %s's news-only start: %v", task, err)
		}
		_, news := pendingNews(t, machines[task])
		got := machines[task].Claim()
		id := fmt.Sprintf("%s%d", outboxDeliveryPrefix, rows[task].ID)
		if !got.Pending.NewsOnly || got.Pending.ID != id || got.Pending.PlanTask != task || got.GivenEntry != claimed.entry ||
			!reflect.DeepEqual(news.Items, []record.DeliveryNewsItem{agentItem(claimed.agent)}) {
			t.Fatalf("after task %s's news-only start, its claim %s holds %+v carrying %+v and was given entry %d; want the news-only "+
				"task %s of task %s, the spec from 4 to 5 on the record of %s alone, and given entry %d still",
				task, claimed.token, *got.Pending, news.Items, got.GivenEntry, id, task, claimed.agent, claimed.entry)
		}
	}
	tells("a")
	machines["b"].Wait()
	if pending := machines["b"].Claim().Pending; pending != nil {
		t.Fatalf("task a's news-only start left task b's claim %s holding %+v, want nothing: it tells its own claim alone", held["b"].token, pending)
	}
	ran := *machines["a"].Claim().Pending
	ran.Carried, ran.ConfirmedAt, ran.Ran = ran.News, time.Now().UTC(), true
	if err := outboxTreeStore(t, r.pool).PutDelivery(r.ctx, held["a"].token, ran); err != nil {
		t.Fatalf("confirm task a's news-only task and record that its turn ran: %v", err)
	}
	r.wantRecord("after the turn of task a's claim", reconcileRoot, held["a"].agent, 5)
	r.wantRecord("after the turn of task a's claim", reconcileRoot, held["b"].agent, 4)
	tells("b")
}
