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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// noOpenRuns is a record.Store of an issue with no open runs, so each step's holder is the claim
// its start will run it on (record.PlaceAgents), the role's own for an issue with no plan rows. It
// answers that one read alone.
type noOpenRuns struct{ record.Store }

func (noOpenRuns) OpenRuns(context.Context, pgx.Tx, []string) ([]record.Run, error) {
	return nil, nil
}

// A phase worker holds a member's phase, and only a phase worker does (record.PhaseHolder):
// admitted, which the tree's architect works, has no phase holder, since a member
// there has not started its work and its first phase's start carries its news; accepting, which
// the owning architect holds, is named through record.NewsClaims.HolderOf and not here; a phase no
// role works names none. A member in reviewing names its reviewer's claim, the claim its step's
// start runs on where no run of the step is open. Each member is read as the store reads an issue
// whose run has no plan rows, with the one running step of the task default at its phase
// (record.IssueStanding), which is how every member reaches record.PhaseHolder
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
		holder, held, err := record.PhaseHolder(t.Context(), nil, claims, noOpenRuns{}, member, claim.Agent(recordtest.LineRole(tc.phase)))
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

// Two agents of one member read its open runs once, and each holder is the actual claim of its
// own step, including a claim whose name belongs to another role.
func TestPhaseHoldersOfTwoAgentsReadTheirMembersOpenRunsOnce(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	tokens := r.agentPlan(map[string][]agentStep{"a": {{"checker", "p"}}, "b": {{"critic", "q"}}})
	implementer := mustClaimToken(t, reconcileRoot, claim.RoleImplementer)
	r.runStep("a", 1, "checker", implementer, 2)
	r.runStep("b", 1, "critic", tokens["q"], 3)
	counted := newReadsByIssue(r.records)
	r.inTx(func(tx pgx.Tx) error {
		member, err := r.records.Issue(r.ctx, tx, reconcileRoot)
		if err != nil {
			return err
		}
		claims := record.NewNewsClaims(*member, nil)
		for _, want := range []struct {
			agent claim.Agent
			token claim.Token
		}{{"implementer", implementer}, {"q", tokens["q"]}} {
			holder, held, err := record.PhaseHolder(r.ctx, tx, claims, counted, *member, want.agent)
			if err != nil {
				return err
			}
			if !held || holder.Token != want.token {
				t.Errorf("holder of %s = %+v (held %t), want claim %s", want.agent, holder, held, want.token)
			}
		}
		return nil
	})
	if want := map[string]int{reconcileRoot: 1}; !reflect.DeepEqual(counted.openRuns, want) {
		t.Fatalf("the reads of each issue's open runs = %v, want %v: once for both agents", counted.openRuns, want)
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
	if told := holderTold(holder.Run, holder.Role, holder.Entry); told != workflow.NewsSentNow {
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

// readsByIssue is a record.Store that counts its reads of each issue's open runs
// (record.Store.OpenRuns) and phases rows (record.Store.Phases), by issue, and its reads of entry
// runs (record.Store.EntryRuns), by read.
type readsByIssue struct {
	record.Store
	openRuns, phases map[string]int
	entryRuns        int
}

func newReadsByIssue(records record.Store) *readsByIssue {
	return &readsByIssue{Store: records, openRuns: map[string]int{}, phases: map[string]int{}}
}

func (s *readsByIssue) OpenRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]record.Run, error) {
	for _, issue := range issues {
		s.openRuns[issue]++
	}
	return s.Store.OpenRuns(ctx, tx, issues)
}

func (s *readsByIssue) Phases(ctx context.Context, tx pgx.Tx, issue string) ([]record.PhaseRow, error) {
	s.phases[issue]++
	return s.Store.Phases(ctx, tx, issue)
}

func (s *readsByIssue) EntryRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]record.Run, error) {
	s.entryRuns++
	return s.Store.EntryRuns(ctx, tx, issues)
}

// A phase worker that holds a told row owed news is named, with its entry, in the read of who is
// told each such row (record.ReadOwedHolders), which a settlement runs under the fact lock
// (settleNews): its claim by one read of its member's open runs (record.PhaseHolder), and its
// entry by the one read of the entry runs of every holder's issue (record.Store.EntryRuns,
// record.RoleEntryRun). The root's architect is named from no rows
// (record.NewsClaims.RootArchitect), so the root's phases rows are read for its entry
// (record.ArchitectRow). Here the member's tester stands at entry 1 and the root's architect,
// which holds one told row, at entry 2; the member's open runs, the entry runs and the root's
// phases rows are each read once. The two are each other's control: a read that took each
// holder's entry from a second read reads twice, and one that read no rows for the architect's
// entry names it at entry 0.
func TestAPhaseWorkerHoldingOwedNewsIsNamedWithItsEntryByOneReadOfItsRuns(t *testing.T) {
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

	counted := newReadsByIssue(r.records)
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
	if want := map[string]int{reconcileChild: 1}; !reflect.DeepEqual(counted.openRuns, want) {
		t.Fatalf("the reads of each issue's open runs = %v, want %v: the member's, once, for its holder's claim", counted.openRuns, want)
	}
	if counted.entryRuns != 1 {
		t.Fatalf("the reads of the entry runs = %d, want 1: every phase worker's entry in one", counted.entryRuns)
	}
	if want := map[string]int{reconcileRoot: 1}; !reflect.DeepEqual(counted.phases, want) {
		t.Fatalf("the reads of each issue's phases rows = %v, want %v: the root's, once, for its architect's entry", counted.phases, want)
	}
}

// The owner walk of a member in accepting reads every issue of the tree (record.NewsClaims' owner walk),
// since a caller hands over the facts it read of the tree, whole, or nothing (record.NewNewsClaims). So a
// member in accepting whose parent's own architect holds its role is held by that architect, never
// by the root's, whether the walk reads the tree itself, asked first with nothing handed over, or
// reads the facts its caller handed over. The member is read from the store, which gives its running
// steps, and the agent asked is the agent of its acceptance step, as OwedNews names the agent of
// each step's news.
func TestAMemberInAcceptingIsHeldByItsParentsArchitectWhateverItsCallerHandedOver(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.member(reconcileGrandchild, reconcileChild, phase.Accepting)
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
			accepting, err := r.records.Issue(r.ctx, tx, reconcileGrandchild)
			if err != nil {
				return err
			}
			steps := accepting.RunningAt(phase.Accepting)
			if len(steps) != 1 {
				return fmt.Errorf("%s in accepting runs the steps %+v there, want its one acceptance", reconcileGrandchild, steps)
			}
			holder, held, err = record.NewNewsClaims(root, facts).HolderOf(r.ctx, tx, r.records, *accepting, steps[0].RunsAsAgent)
			return err
		})
		if !held || holder.Token != own || holder.Issue.Key != reconcileChild || holder.Role != claim.RoleArchitect {
			t.Fatalf("the holder of %s in accepting, the facts handed over %t = %+v (held %t), want its parent's architect %s",
				reconcileGrandchild, handed, holder, held, own)
		}
	}
}

// runOn starts the open run of role's step of issue again under token, as a start of that step on
// another claim does: the run ends and its place starts at the next count under token, keeping the
// record the run kept, renamed for the new run, and raising no entry.
func (r *newsReconcileRig) runOn(issue string, role claim.Role, token claim.Token) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		open, err := r.records.OpenRuns(r.ctx, tx, []string{issue})
		if err != nil {
			return err
		}
		for _, run := range open {
			if run.Role != role {
				continue
			}
			_, err := restartRun(r.ctx, tx, r.records, run, token, record.RunEntry{}, time.Time{})
			return err
		}
		return fmt.Errorf("the %s of %s works no open run", role, issue)
	})
}

// The claim that holds a member's phase is the claim of the open run of the step of the phase's
// role (record.PhaseHolder, record.Run.ClaimOf), not that role's own claim. Here the run of the
// tester's step is on the claim of the agent of a key, started as the implementer (runOn), and
// the tester's own claim of an earlier version of the plan stands beside it, given the same entry.
// The member is owed the spec's news on the record of the agent that claim names: the keyed
// agent's claim is named its holder, the reconcile queues the member's news-only start naming
// that claim and the run's task, since a start naming none reads back as the tester's own token
// (record.SuperviseRequest.ClaimOf), and that start hands the news to the keyed agent's claim. The
// tester's own claim is told nothing.
func TestADesignNewsOfAStepAKeyedAgentWorksReachesThatAgentsClaim(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Testing)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	keyed := mustClaimToken(t, reconcileRoot, claim.RoleImplementer)
	r.runOn(reconcileRoot, claim.RoleTester, keyed)
	// The tester's entry 1 is raised on the run of its step, under that run's claim, the keyed
	// agent's (seedEntryRun); the tester's own claim is given that entry too.
	own := r.holder(reconcileRoot, claim.RoleTester, supervise.StateIdle, "", 1)
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, suspended_by)
			values ($1, 'legion', $2, $3, $4, 1, 'ses-keyed', '/sessions/keyed.jsonl', $5, 1, 0, 0, 0, 0, 1, '')`,
			string(keyed), reconcileRoot, reconcileRoot, string(claim.RoleTester), string(supervise.StateIdle))
		return err
	})

	_, keyedAgent, _ := keyed.Cut()
	member := record.ToldKey{Issue: reconcileRoot, Audience: record.AudienceHolder, Agent: keyedAgent}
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
	if told := holderTold(holder.Run, holder.Role, holder.Entry); told != workflow.NewsSentNow {
		t.Fatalf("the keyed agent's claim is told %q, want %q: it runs at its step's entry and holds no task", told, workflow.NewsSentNow)
	}

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	starts := r.newsStarts()
	want := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleTester, Claim: keyed, Generation: 1, Phase: phase.Testing, News: true,
		PlanTask: planwords.DefaultTask}
	if len(starts) != 1 || starts[0].row.Issue != reconcileRoot || !reflect.DeepEqual(starts[0].request, want) {
		t.Fatalf("the news-only starts = %+v, want one %+v on %s", starts, want, reconcileRoot)
	}

	ownMachine := r.machine(reconcileRoot, claim.RoleTester, supervise.StateIdle, "", 1)
	keyedMachine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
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
	testwait.Returns(t, "the tester's own machine's decisions in flight to end", ownMachine.Wait)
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
	r.runOn(root.Key, claim.RoleTester, keyed)
	r.inTx(func(tx pgx.Tx) error { return queue(tx, start) })

	_, keyedAgent, _ := keyed.Cut()
	member := record.ToldKey{Issue: root.Key, Audience: record.AudienceHolder, Agent: keyedAgent}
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

// runningPlan writes the plan the owner gave the rig's root for generation 1 in place of the
// default plan the root's seed wrote: each of tasks, in order, running at its place. Each step has
// the type plan.BuiltinRoles gives its role and keeps its join (record.PlanStep.Together).
// record.NameAgents names the agents as it names a given plan's. It answers the named steps of each
// task, by task id, in place order.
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
	r.inTx(func(tx pgx.Tx) error {
		open, err := r.records.OpenRuns(r.ctx, tx, []string{reconcileRoot})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := r.records.EndRun(r.ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := r.records.DeletePlan(r.ctx, tx, reconcileRoot, 1); err != nil {
			return err
		}
		return recordtest.PutPlan(r.ctx, tx, r.records, version, planned, steps)
	})
	named := map[string][]record.PlanStep{}
	for _, step := range steps {
		named[step.Task] = append(named[step.Task], step)
	}
	return named
}

// stepRow writes a step's run and its phases row. A worker's entry belongs to its run, not the row.
// A row of no step represents an older cleared row and starts no run.
func (r *newsReconcileRig) stepRow(role claim.Role, token claim.Token, task string, place int, entry int64) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		if task != "" && place > 0 {
			at := time.Now().UTC()
			p := record.TaskPlace{Kind: record.PlaceStep, Position: place}
			if _, err := r.records.StartRun(r.ctx, tx, storedTaskID(r.t, tx, r.records, reconcileRoot, 1, task), p,
				record.RunStart{Claim: token, StartedAt: at, Entry: record.RunEntry{Entry: entry, Task: "Work the step."},
					Record: func(record.StepRef) record.StepRecord {
						return record.StepRecord{Task: task, Step: place, Kind: record.PlaceStep, Role: string(role),
							Agent: string(token), Generation: 1, StartedAt: &at}
					}}); err != nil {
				return err
			}
		}
		return r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: reconcileRoot, Role: role, Claim: token, StepTask: task, StepPlace: place})
	})
}

// planAgent is the claim agent a planned step starts with.
func planAgent(step record.PlanStep) claim.Agent {
	_, agent := record.PlaceAgents(step, true, claim.Role(step.Role))
	return agent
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

// Joined steps stand at the first place, but each has its own run at its own place. Its holder is
// the claim on that run, or its assigned claim before it starts; an old row supplies neither the
// holder nor its entry. Exercise both join orders and report each step independently.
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
				earlierAgent, leadAgent, laterAgent := planAgent(steps[1]), planAgent(steps[2]), planAgent(steps[3])
				earlier, lead, planned := agentToken(t, earlierAgent), agentToken(t, leadAgent), agentToken(t, laterAgent)
				override := agentToken(t, claim.Agent(string(join.later)+"-7"))
				if planned == earlier || planned == lead {
					t.Fatalf("the later step's agent %s runs on %s, the claim of an earlier step or of the join's first: the case's premise",
						laterAgent, planned)
				}
				r.stepRow(join.later, earlier, "a", 2, 1)
				r.inTx(func(tx pgx.Tx) error {
					run, found, err := r.records.RunOfClaim(r.ctx, tx, reconcileRoot, 1, earlier)
					if err != nil {
						return err
					}
					if !found {
						return fmt.Errorf("the earlier run is missing")
					}
					_, _, err = r.records.EndRun(r.ctx, tx, run.Ref, "")
					return err
				})
				r.stepRow(join.lead, lead, "a", 3, 2)
				wantToken, wantEntry, wantTask := planned, int64(0), ""
				switch row {
				case "own row":
					r.stepRow(join.later, override, "a", 4, 3)
					wantToken, wantEntry = override, 3
					wantTask = "a"
					_, laterAgent, _ = override.Cut()
				case "cleared row":
					r.stepRow(join.later, override, "", 0, 3)
					// The cleared row supplies no run entry.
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
				var leadEntry, laterEntry int64
				r.inTx(func(tx pgx.Tx) error {
					claims := record.NewNewsClaims(root, nil)
					var err error
					if _, leadHolds, err = claims.HoldsRecord(r.ctx, tx, r.records, *member, told, laterAgent, lead); err != nil {
						return err
					}
					if _, laterHolds, err = claims.HoldsRecord(r.ctx, tx, r.records, *member, told, laterAgent, wantToken); err != nil {
						return err
					}
					return nil
				})
				laterEntry, _, err := r.runner.startEntry(r.ctx, *member, join.later, wantToken)
				if err != nil {
					t.Fatalf("read the later step's entry: %v", err)
				}
				leadEntry, _, err = r.runner.startEntry(r.ctx, *member, join.lead, lead)
				if err != nil {
					t.Fatalf("read the first step's entry: %v", err)
				}
				if laterEntry != wantEntry {
					t.Fatalf("at the join, the later step's start reads entry %d of task %q, want %d", laterEntry, wantTask, wantEntry)
				}
				if leadEntry != 2 {
					t.Fatalf("at the join, the first step's start reads entry %d, want 2", leadEntry)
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
				leadEntry, _, err = r.runner.startEntry(r.ctx, *member, join.lead, lead)
				if err != nil || leadEntry != 2 {
					t.Fatalf("after the first step's report, its last run's entry = %d, %v; want 2", leadEntry, err)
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
// takes the entry and task of its own run (record.ReadOwedHolders). The reconcile queues each
// claim's news-only start for its task. Each start runs through the outbox on an idle claim that
// was given its own entry and reads the claim's run again (outbox.startEntry), so each is handed the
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
		agent := planAgent(steps[task][1])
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
	// The root's seed at testing started its default task on the root's own branch, so a and b
	// each started on a branch of its own, which its start names.
	want := map[string]record.SuperviseRequest{
		"a": {Op: "start", Tree: reconcileRoot, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, News: true, PlanTask: "a",
			Branch: "legion/" + reconcileRoot + ".a"},
		"b": {Op: "start", Tree: reconcileRoot, Role: claim.RoleTester, Claim: held["b"].token, Generation: 1, Phase: phase.Testing, News: true,
			PlanTask: "b", Branch: "legion/" + reconcileRoot + ".b"},
	}
	if !reflect.DeepEqual(starts, want) {
		t.Fatalf("the news-only starts by task = %+v, want %+v: one for each claim, on its own task", starts, want)
	}

	machines := map[string]*supervise.Machine{}
	for task, claimed := range held {
		machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: claimed.token, Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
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
	testwait.Returns(t, "the task b tester's machine's decisions in flight to end", machines["b"].Wait)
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
