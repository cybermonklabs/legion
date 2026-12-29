package daemon

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	doorRoot       = "LEGION-1"
	doorChild      = "LEGION-2"
	doorGrandchild = "LEGION-3"
	doorBlocker    = "LEGION-9"
)

// doorRootArchitect is the actor Dispatch names on a status move the root's architect makes on a
// child it manages: the architect's own session ("ses-root-architect", the claim the rig seeds),
// proven by its broker token once the daemon's status-write routes are retired, where those
// routes made the move a daemon write. The daemon's decode carries no proof of its own: it reads
// the session's ID as the event's ActorSession.
var doorRootArchitect = dispatch.Actor{Kind: "session", ID: "ses-root-architect"}

type childArchitectRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	handlers  []intake.Handler
	admission *admit.Admission
	// views holds the Dispatch workflow of each issue the rig records, taken by admissionCtx just
	// before the read it gives the pass, and served from there by workflowSnapshot.
	views     map[string]dispatch.WorkflowSnapshot
	sup       *supervisor
	rt        *fake.Runtime
	runner    *outbox
	published *outboxPublisher
	dispatch  *outboxDispatch
}

func newChildArchitectRig(t *testing.T) *childArchitectRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	root := record.Issue{Key: doorRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: doorRoot,
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 1}
	putOutboxIssue(t, pool, records, root)
	approved := 1
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(ctx, tx, record.DesignGate{Issue: doorRoot, ArtifactID: "artifact-1", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("open the root's design gate: %v", err)
	}
	holdSlot(t, pool, doorRoot)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", doorRoot, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("admit the tree of %s: %v", doorRoot, err)
	}
	for _, c := range []supervise.Claim{
		{Token: mustClaimToken(t, doorRoot, claim.RoleArchitect), Project: "legion", Tree: doorRoot, TreeEpoch: 1, Issue: doorRoot, Role: claim.RoleArchitect,
			State: supervise.StateWorking, Generation: 1, Session: "ses-root-architect", SessionFile: "/sessions/root-architect.jsonl"},
		{Token: mustClaimToken(t, doorRoot, claim.RoleImplementer), Project: "legion", Tree: doorRoot, TreeEpoch: 1, Issue: doorRoot, Role: claim.RoleImplementer,
			State: supervise.StateWorking, Generation: 1, Session: "ses-root-implementer", SessionFile: "/sessions/root-implementer.jsonl",
			Pending: &supervise.Delivery{ID: "outbox:1", Task: "Continue root. Issue: LEGION-1. Phase: implementing.", Generation: 1,
				Phase: phase.Implementing, QueuedAt: time.Now(), DeliveredAt: time.Now(), ConfirmedAt: time.Now()}},
	} {
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("seed the claim %s: %v", c.Token, err)
		}
	}
	answers := &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION", log: quietLogger()}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), answers.workflowCore)
	admission := admit.New(records, engine, 3, "LEGION", quietLogger())
	handlers := []intake.Handler{blockers.NewMirror(records, "LEGION"), engine, admission}
	answers.engine, answers.handlers = engine, handlers
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.deps.StepStands = answers.stepStands
	sup.deps.RootHears = answers.rootHears
	sup.deps.RootTask = answers.rootTask
	sup.OnDurableState(answers.claimDurableState)
	published := &outboxPublisher{}
	client := &outboxDispatch{issue: dispatch.Issue{Key: doorChild, Status: "todo"}, statusApplied: true}
	rig := &childArchitectRig{
		t: t, ctx: ctx, pool: pool, records: records, handlers: handlers, admission: admission,
		sup: sup, rt: rt, published: published, dispatch: client,
		runner: &outbox{
			log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: st, tokens: outboxTokens{},
			project: "legion", stateDir: t.TempDir(), githubAPI: newBranchGitHub(t, nil, branchExists).url,
			dispatch: client, notices: published, handlers: handlers, now: time.Now, owedDelivered: answers.owedTaskDelivered,
			acts: outboxActs{
				provision: func(_ context.Context, req workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + req.Issue}, nil
				},
			},
			corePoint: refuseCorePoint, coreNow: time.Now,
		},
	}
	admission.UseTaskAdmission(rig.workflowSnapshot, func(string) {})
	return rig
}

// workflowSnapshot answers the Dispatch workflow read of one issue from the views admissionCtx took.
func (r *childArchitectRig) workflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	view, recorded := r.views[key]
	if !recorded {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("the rig records no issue %s", key)
	}
	return view, nil
}

// admissionCtx carries into ctx the Dispatch workflow read that the daemon makes before every
// admission pass: workflow.go calls configureTaskWorkflow for every daemon, which gives admission
// client.WorkflowSnapshot, and task_admission.go and owed_pass.go read it into the pass's context.
// Without the read, admission holds a todo child that is not handed over at its first phase until a
// read names its parent (promoteHolds in internal/admit), so the child takes no admission slot and
// its architect is never started.
//
// The answers come from the rig's own issue records and its blocker mirror, so the fixture's issues
// stay the one source of truth, and each carries the default plan of the earlier wire, which keeps
// the mirror deciding what an issue waits on, as it did before the rig read anything.
func (r *childArchitectRig) admissionCtx(ctx context.Context) context.Context {
	r.t.Helper()
	mirror := map[string]blockers.Row{}
	mirrored, err := r.pool.Query(ctx, `select key, status, blockers, cancelled_close_seq from dispatch_issues where project = $1`, "LEGION")
	if err != nil {
		r.t.Fatalf("read the Dispatch mirror of the rig's issues: %v", err)
	}
	for mirrored.Next() {
		var key string
		var row blockers.Row
		if err := mirrored.Scan(&key, &row.Status, &row.Blockers, &row.CancelledCloseSeq); err != nil {
			mirrored.Close()
			r.t.Fatalf("read the Dispatch mirror of the rig's issues: %v", err)
		}
		mirror[key] = row
	}
	mirrored.Close()
	if err := mirrored.Err(); err != nil {
		r.t.Fatalf("read the Dispatch mirror of the rig's issues: %v", err)
	}
	recorded, err := r.pool.Query(ctx, `select key, coalesce(parent, ''), status, generation, last_dispatch_seq
		from issues where project = $1 order by key`, "LEGION")
	if err != nil {
		r.t.Fatalf("read the rig's issues: %v", err)
	}
	views, keys := map[string]dispatch.WorkflowSnapshot{}, []string{}
	for recorded.Next() {
		var key, parent, status string
		var generation uint64
		var seq int64
		if err := recorded.Scan(&key, &parent, &status, &generation, &seq); err != nil {
			recorded.Close()
			r.t.Fatalf("read the rig's issues: %v", err)
		}
		waits := blockers.Unfinished(mirror, key)
		view := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Revision: seq, Open: status != record.DoneStatus,
			Status: status, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: len(waits) == 0, BlockedBy: waits},
			Plan: &dispatch.WorkflowPlan{ID: workflow.PlanID(key, generation), Generation: int64(generation),
				Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{{ID: "default"}}}}
		if parent != "" {
			view.Parent = &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/" + key}
		}
		views[key], keys = view, append(keys, key)
	}
	recorded.Close()
	if err := recorded.Err(); err != nil {
		r.t.Fatalf("read the rig's issues: %v", err)
	}
	r.views = views
	return r.admission.ReadTaskAdmission(ctx, keys)
}

// settle pays the admission's owed passes and answers its rank asks, each under the Dispatch
// workflow read of its own moment, as the daemon's owed-pass and rank loops do.
func (r *childArchitectRig) settle() {
	r.t.Helper()
	ctx := pg.Worker(r.ctx, pg.ClassSupervise)
	if err := payOwedPasses(r.admissionCtx(ctx), r.pool, r.handlers...); err != nil {
		r.t.Fatal(err)
	}
	if err := testrank.DrainAdmission(r.admissionCtx(ctx), r.pool, r.admission, r.handlers...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *childArchitectRig) put(issues ...record.Issue) {
	r.t.Helper()
	for _, issue := range issues {
		putOutboxIssue(r.t, r.pool, r.records, issue)
	}
}

func (r *childArchitectRig) member(key, parent string, at phase.Phase, status, rank string) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: doorRoot,
		Parent: &parent, Title: key, Phase: at, Generation: 1, Status: status, Rank: rank, LastDispatchSeq: 1}
}

func (r *childArchitectRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(r.admissionCtx(r.ctx), r.pool, "test", id, fact, r.handlers...)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply %s = %+v, %v; want it accepted", id, result.Refusal, err)
	}
	r.settle()
}

func (r *childArchitectRig) complete(id string, fact intake.HandoffComplete) {
	r.t.Helper()
	result, err := complete(r.t, r.admissionCtx(r.ctx), r.pool, id, fact, r.handlers...)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("complete %s = %+v, %v; want it accepted", id, result.Refusal, err)
	}
	r.settle()
}

// personMoves applies the event Dispatch sends when by moves issue to issue.Status: an
// issue.updated whose payload names the status as changed, with by as its actor, read as the
// daemon's decode reads an event's actor (a session's ID as ActorSession, a user's as PersonActor).
func (r *childArchitectRig) personMoves(id string, issue dispatch.Issue, by dispatch.Actor) {
	r.t.Helper()
	r.dispatch.issue = issue
	fact := intake.DispatchIssue{
		Key: issue.Key, Status: issue.Status, Title: issue.Title, Parent: intake.ParentKey(issue.Parent),
		Seq: issue.LastSeq, ResolvedRepo: issue.ResolvedRepo, Rank: issue.Rank,
		Type: "issue.updated", StatusChanged: true,
	}
	switch by.Kind {
	case "session":
		fact.ActorSession = by.ID
	case "user":
		fact.PersonActor = by.ID
	default:
		r.t.Fatalf("a status move of %s by %+v, want a session or a user as its actor", issue.Key, by)
	}
	r.apply(id, fact)
}

func (r *childArchitectRig) drain() {
	r.t.Helper()
	began := time.Now().UTC()
	for range 8 {
		r.settle()
		due, err := r.runner.listDue(r.ctx, "", nil, time.Now().UTC())
		if err != nil {
			r.t.Fatalf("list the due outbox rows: %v", err)
		}
		due = slices.DeleteFunc(due, func(row record.OutboxRow) bool {
			if row.Attempts > 0 && row.NextAt.After(began) {
				return true
			}
			return (row.Kind == record.OutboxKindProjectControllerPublish && r.runner.putProjectController == nil) ||
				!r.runner.runsLane(record.LaneOf(row.Kind))
		})
		if len(due) == 0 {
			break
		}
		for _, row := range due {
			_ = r.runner.runRow(r.ctx, row)
		}
		for _, m := range r.sup.supervised() {
			testwait.Returns(r.t, "the decisions in flight of "+string(m.Published().Token)+"'s machine to end", m.Wait)
		}
	}
}

func (r *childArchitectRig) machine(issue string, role claim.Role) *supervise.Machine {
	r.t.Helper()
	machine, found := r.sup.Machine(mustClaimToken(r.t, issue, role))
	if !found {
		r.t.Fatalf("the supervisor holds no %s claim of %s", role, issue)
	}
	return machine
}

func (r *childArchitectRig) architectStarts(issue string) int {
	r.t.Helper()
	var starts int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, issue).Scan(&starts); err != nil {
		r.t.Fatalf("count the architect starts of %s: %v", issue, err)
	}
	return starts
}

func (r *childArchitectRig) boot(issue string, role claim.Role, session string) *supervise.Machine {
	r.t.Helper()
	machine := r.machine(issue, role)
	token, launch := machine.Claim().Token, machine.Claim().Generation
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	handleAll(r.t, machine,
		supervise.StreamHello{Claim: token, Generation: launch},
		supervise.RequestRegister{Claim: token, Generation: launch, Session: session, SessionFile: doorSessionFile(session)},
		supervise.RequestReady{Claim: token, Generation: launch, Session: session})
	return machine
}

func (r *childArchitectRig) noticesTo(issue string) []record.Notice {
	r.t.Helper()
	topic := architectTopic(r.t, issue)
	var notices []record.Notice
	for _, published := range r.published.publishes() {
		if published.topic != topic {
			continue
		}
		notice, ok := published.payload.(record.Notice)
		if !ok {
			r.t.Fatalf("published to %s a %T, want a notice", topic, published.payload)
		}
		notices = append(notices, notice)
	}
	return notices
}

func catchUpKeys(notice record.Notice) []string {
	if notice.CatchUp == nil {
		return nil
	}
	keys := make([]string, 0, len(notice.CatchUp.Issues))
	for _, listed := range notice.CatchUp.Issues {
		keys = append(keys, listed.Key)
	}
	return keys
}

func (r *childArchitectRig) wantChildsArchitectToldItsIssues(want []string) {
	r.t.Helper()
	r.drain()
	if got := r.machine(doorChild, claim.RoleArchitect).Claim(); got.Issue != doorChild || got.Tree != doorRoot || got.Role != claim.RoleArchitect {
		r.t.Fatalf("the child's architect claim = %+v, want the architect of %s in the tree of %s", got, doorChild, doorRoot)
	}
	if told := r.noticesTo(doorChild); len(told) != 0 {
		r.t.Fatalf("before its ready the child's architect was published %+v, want nothing", told)
	}
	r.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	r.drain()
	told := r.noticesTo(doorChild)
	if len(told) == 0 || told[0].Kind != "catch-up" {
		r.t.Fatalf("the child's architect was published %+v, want its catch-up first", told)
	}
	child := readIssue(r.t, r.pool, doorChild)
	if got := catchUpKeys(told[0]); !slices.Equal(got, want) || told[0].CatchUp.Generation != child.Generation {
		r.t.Fatalf("the child's catch-up lists %v at generation %d, want %v at the child's generation %d", got, told[0].CatchUp.Generation, want, child.Generation)
	}
}

func TestEveryDoorStartsTheChildsArchitect(t *testing.T) {
	t.Parallel()
	t.Run("release_children", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
		rig.wantChildsArchitectToldItsIssues([]string{doorChild})
	})

	t.Run("rerun_child", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		rig.put(rig.member(doorChild, doorRoot, phase.Done, "done", "V"), rig.member(doorGrandchild, doorChild, phase.Done, "done", "W"))
		confirmOutboxNeverMerged(t, rig.pool, doorChild)
		rig.personMoves("rerun", childAt("todo", 2), doorRootArchitect)
		rig.wantChildsArchitectToldItsIssues([]string{doorChild, doorGrandchild})
	})

	t.Run("a person's todo under a live tree", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
			Title: doorChild, Parent: doorRoot, Rank: "V"})
		rig.wantChildsArchitectToldItsIssues([]string{doorChild})
	})

	t.Run("a blocker's close", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		rig.apply("blocker-works", intake.DispatchIssue{Key: doorBlocker, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "in_progress",
			Title: doorBlocker, Rank: "Z"})
		rig.apply("held-child-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
			Title: doorChild, Parent: doorRoot, Rank: "V", Blockers: []string{doorBlocker}})
		if starts := rig.architectStarts(doorChild); starts != 0 {
			t.Fatalf("the held child's entry queued %d architect starts, want none until its first phase starts", starts)
		}
		rig.drain()
		if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Admitted {
			t.Fatalf("the held child stands at %s while %s works, want admitted", got.Phase, doorBlocker)
		}
		if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
			t.Fatal("the held child has an architect claim while it waits, want none until its first phase starts")
		}
		rig.apply("blocker-done", intake.DispatchIssue{Key: doorBlocker, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: "done",
			Title: doorBlocker, Rank: "Z"})
		if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Planning {
			t.Fatalf("the child stands at %s once %s is done, want planning", got.Phase, doorBlocker)
		}
		rig.wantChildsArchitectToldItsIssues([]string{doorChild})
	})
}

func TestAChildsStartTellsTheArchitectAboveItOnce(t *testing.T) {
	t.Parallel()
	const parent = "LEGION-5"
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
		above string
	}{
		{name: "the parent's architect works", state: supervise.StateWorking, above: parent},
		{name: "the parent's architect failed", state: supervise.StateFailed, above: doorRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			rig.put(rig.member(parent, doorRoot, phase.Implementing, "in_progress", "T"))
			holdSlot(t, rig.pool, parent)
			held, _, err := createPinnedForTest(t, rig.sup, rig.ctx, supervise.Claim{Token: mustClaimToken(t, parent, claim.RoleArchitect), Project: "legion",
				Tree: doorRoot, Issue: parent, Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1,
				State: tc.state, Session: "ses-parent-architect", SessionFile: doorSessionFile("ses-parent-architect")})
			if err != nil {
				t.Fatalf("create the architect of %s: %v", parent, err)
			}
			if got := held.Claim(); got.State != tc.state {
				t.Fatalf("the architect of %s is %s, want %s", parent, got.State, tc.state)
			}

			rig.personMoves("release", dispatch.Issue{Key: doorChild, Status: "todo", Title: doorChild, Parent: new(parent), Rank: "V",
				ResolvedRepo: "acme/widgets", LastSeq: 2}, dispatch.Actor{Kind: "session", ID: "ses-parent-architect"})
			rig.drain()
			if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where kind = 'notice' and issue in ($1, $2)`, doorChild, parent); err != nil {
				t.Fatalf("bring the notices of %s and %s due: %v", doorChild, parent, err)
			}
			rig.wantChildsArchitectToldItsIssues([]string{doorChild})

			want := workflow.ChildStartedNotice(doorChild, doorRoot, phase.Planning, nil)
			var started, waiting []record.Notice
			for _, notice := range rig.noticesTo(tc.above) {
				if notice.Kind == want.Kind {
					started = append(started, notice)
				} else {
					waiting = append(waiting, notice)
				}
			}
			if len(started) != 1 || !reflect.DeepEqual(started[0], want) {
				t.Fatalf("the architect of %s was published %+v of the child-status kind, want the one notice %+v of %s's start", tc.above, started, want, doorChild)
			}
			if len(waiting) != 1 || waiting[0].Kind != workflow.AwaitingChildrenNoticeKind {
				t.Fatalf("the architect of %s was published %+v beside the child's start, want the one awaiting-children notice of %s", tc.above, waiting, parent)
			}
			for _, notice := range rig.noticesTo(doorChild)[1:] {
				if notice.Kind == "child-status" || notice.Phase == phase.Admitted {
					t.Fatalf("the child's own architect was published %+v after its catch-up, want no notice of its own start", notice)
				}
			}
		})
	}
}

func childAt(status string, seq int64) dispatch.Issue {
	return dispatch.Issue{Key: doorChild, Status: status, Title: doorChild, Parent: new(doorRoot), Rank: "V", ResolvedRepo: "acme/widgets", LastSeq: seq}
}

func doorSessionFile(session string) string { return fmt.Sprintf("/sessions/%s.jsonl", session) }
