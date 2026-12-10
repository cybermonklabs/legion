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

// noOpenRuns is a record.Store of an issue with no open runs, so each step's holder is the claim
// its start will run it on (record.PlaceAgents), the role's own for an issue with no plan rows. It
// answers that one read alone.
type noOpenRuns struct{ record.Store }

func (noOpenRuns) OpenRuns(context.Context, pgx.Tx, []string) ([]record.Run, error) {
	return nil, nil
}

// A phase worker holds a member's phase, and only a phase worker does (record.PhaseHolder):
// admitted, which the tree's architect works since #3711, has no phase holder, since a member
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
		holder, held, err := record.PhaseHolder(t.Context(), nil, claims, noOpenRuns{}, member, claim.Agent(record.TodaysRole(tc.phase)))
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

// A key's claim holds the role of the step its agent was last started for, and the entries it was
// handed are that role's alone (supervise.EntriesCount). Here key a's agent, `…-implementer`, was
// given the implementer's entry 1, its step ended and the daemon suspended its claim, and the issue
// moved to the tester's step, which the same agent works, at the tester's entry 1. The spec's news
// comes before the tester's start gives the claim the tester's role. The claim is named the step's
// holder and read as given none of the tester's entries: it is told at its next start, and the
// reconcile queues no news-only start for it; a news-only start that reaches it all the same is
// refused, and gives it nothing, nor launches it; and the tester's phase start gives the claim the
// tester's role and carries the news. Read by its token alone, the claim would be level with the
// tester's entry 1, and a news-only start, which gives no claim a role, would hand it the tester's
// news as the implementer and launch it as the implementer.
func TestTheNewsOfAStepReachesAKeysClaimOnlyWithTheStartThatGivesItTheStepsRole(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Testing)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	keyed := mustClaimToken(t, reconcileRoot, claim.RoleImplementer)
	// The run of the tester's step is on the key's claim (runOn), and the tester's entry 1 is
	// raised on it (seedEntryRun): a phase worker's worker and entry are its run's.
	r.runOn(reconcileRoot, claim.RoleTester, keyed)
	seedEntryRun(t, r.pool, reconcileRoot, claim.RoleTester, record.RunEntry{Entry: 1, Task: "Test it."}, time.Time{})
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, suspended_by)
			values ($1, 'legion', $2, $2, $3, 1, 'ses-keyed', '/sessions/keyed.jsonl', $4, 1, 0, 0, 0, 0, 1, $5)`,
			string(keyed), reconcileRoot, string(claim.RoleImplementer), string(supervise.StateSuspended), string(supervise.SuspendedByDaemon))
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
	if !held || holder.Token != keyed || holder.Role != claim.RoleTester || holder.Entry != 1 ||
		holder.Run.Claim == nil || holder.Run.Claim.Role != claim.RoleImplementer || holder.Run.Claim.GivenEntry != 1 {
		t.Fatalf("the holder of %s in testing = %+v (held %t), want the key's claim %s on the tester's step at entry 1, holding the implementer's role and its entry 1: the case's premise",
			reconcileRoot, holder, held, keyed)
	}
	if told := holderTold(holder.Run, holder.Role, holder.Entry); told != workflow.NewsAtNextStart {
		t.Fatalf("the key's claim is told %q, want %q: it holds the implementer's role and was given none of the tester's entries, so the tester's start carries the news",
			told, workflow.NewsAtNextStart)
	}
	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	if starts := r.newsStarts(); len(starts) != 0 {
		t.Fatalf("the reconcile queued the news-only starts %v, want none: the key's claim holds the implementer's role", startsTo(starts))
	}

	machine, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: keyed, Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot,
		Role: claim.RoleImplementer, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon, Generation: 1,
		Session: "ses-keyed", SessionFile: "/tmp/keyed.jsonl", GivenEntry: 1, ServedEntry: 1}, "")
	if err != nil {
		t.Fatalf("create the key's claim: %v", err)
	}
	named, err := record.SuperviseClaimNamed("legion", reconcileRoot, claim.RoleTester, keyed)
	if err != nil {
		t.Fatal(err)
	}
	launches := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn"))
	news := mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleTester, Claim: named,
		Generation: 1, Phase: phase.Testing, News: true}, time.Now())
	if err := r.runner.execute(r.ctx, news); err != nil {
		t.Fatalf("run the news-only start: %v", err)
	}
	machine.Wait()
	if c := machine.Claim(); c.Pending != nil || c.Role != claim.RoleImplementer || c.State != supervise.StateSuspended {
		t.Fatalf("after the news-only start the key's claim is %s as the %s holding %+v, want it suspended as the implementer with no task", c.State, c.Role, c.Pending)
	}
	if asked := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn")) - launches; asked != 0 {
		t.Fatalf("the news-only start asked the runtime %d launches, want none", asked)
	}
	if why := newsOnlyRefusal(machine, true, claim.RoleTester, 1); why == "" {
		t.Fatal("newsOnlyRefusal refuses nothing of the news-only start to the key's claim, which holds the implementer's role; want a refusal")
	}

	start := mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleTester, Claim: named,
		Generation: 1, Phase: phase.Testing, Entry: 1, Task: "Test it."}, time.Now())
	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Fatalf("run the tester's start: %v", err)
	}
	task, carried := pendingNews(t, machine)
	if c := machine.Claim(); c.Role != claim.RoleTester || c.Pending.NewsOnly || c.Pending.Entry != 1 || c.GivenEntry != 1 {
		t.Fatalf("after the tester's start the claim holds the role %s, given entry %d, with the task %+v; want the tester's role and its entry 1's task", c.Role, c.GivenEntry, c.Pending)
	}
	if !strings.HasPrefix(task, "Test it.") || !reflect.DeepEqual(carried.Items, []record.DeliveryNewsItem{heldItem(reconcileRoot, 4)}) {
		t.Fatalf("the tester's task = %q carrying %+v, want its own text and the spec from 4 to 5", task, carried.Items)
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
