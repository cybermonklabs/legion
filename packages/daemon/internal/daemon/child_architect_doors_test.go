package daemon

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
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

type childArchitectRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	handlers  []intake.Handler
	sup       *supervisor
	rt        *fake.Runtime
	runner    *outbox
	published *holderPublisher

	dispatch *outboxDispatch
}

type childArchitectPost struct{ issue, body, key string }

type childArchitectDispatch struct {
	*outboxDispatch
	posts []childArchitectPost
}

func (d *childArchitectDispatch) PostMessage(_ context.Context, issue, body, key string) error {
	d.posts = append(d.posts, childArchitectPost{issue: issue, body: body, key: key})
	return nil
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
		if err := st.PutClaim(ctx, c); err != nil {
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
	sup.OnDurableState(answers.terminal)
	published := &holderPublisher{}
	client := &outboxDispatch{issue: dispatch.Issue{Key: doorChild, Status: "todo"}, statusApplied: true}
	return &childArchitectRig{
		t: t, ctx: ctx, pool: pool, records: records, handlers: handlers, sup: sup, rt: rt, published: published, dispatch: client,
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
	applyFact(r.t, r.pool, "test", id, fact, r.handlers...)
}

func (r *childArchitectRig) complete(id string, fact intake.HandoffComplete) {
	r.t.Helper()
	applyCompletion(r.t, r.pool, id, fact, r.handlers...)
}

func (r *childArchitectRig) written(id string, issue dispatch.Issue) {
	r.t.Helper()
	r.dispatch.issue = issue
	event := intake.OwnStatusWrite(issue, "", "")
	fact := intake.ObservedIssue(issue)
	fact.Delivered = &event
	r.apply(id, fact)
}

func (r *childArchitectRig) drain() {
	r.t.Helper()
	began := time.Now().UTC()
	for range 8 {
		settleOwedPasses(r.t, r.pool, r.handlers...)
		testrank.Drain(r.t, r.pool, r.handlers...)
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
	_, delivered := r.published.snapshot()
	for _, published := range delivered {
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
		rig.written("release", childAt("todo", 2))
		rig.wantChildsArchitectToldItsIssues([]string{doorChild})
	})

	t.Run("rerun_child", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		rig.put(rig.member(doorChild, doorRoot, phase.Done, "done", "V"), rig.member(doorGrandchild, doorChild, phase.Done, "done", "W"))

		confirmOutboxNeverMerged(t, rig.pool, doorChild)
		rig.written("rerun", childAt("todo", 2))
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
	const (
		parent        = "LEGION-5"
		parentSession = "ses-parent-architect"
	)
	for _, tc := range []struct {
		name     string
		state    supervise.ClaimState
		by       supervise.SuspendSource
		released bool
		above    string
	}{
		{name: "the parent's architect works", state: supervise.StateWorking, above: parent},
		{name: "the parent's architect is released", state: supervise.StateSuspended, by: supervise.SuspendedByReleased, released: true, above: parent},
		{name: "the parent's architect failed", state: supervise.StateFailed, above: doorRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			rig.put(rig.member(parent, doorRoot, phase.Implementing, "in_progress", "T"))
			holdSlot(t, rig.pool, parent)
			held, _, err := createPinnedForTest(t, rig.sup, rig.ctx, supervise.Claim{Token: mustClaimToken(t, parent, claim.RoleArchitect), Project: "legion",
				Tree: doorRoot, Issue: parent, Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1,
				State: tc.state, SuspendedBy: tc.by, Session: parentSession, SessionFile: doorSessionFile(parentSession)}, "")
			if err != nil {
				t.Fatalf("create the architect of %s: %v", parent, err)
			}
			if got := held.Claim(); got.State != tc.state || got.Released() != tc.released {
				t.Fatalf("the architect of %s is %s by %s, want %s (released %t)", parent, got.State, got.SuspendedBy, tc.state, tc.released)
			}
			topic := architectTopic(t, tc.above)
			if tc.released {
				rig.published.setAbsent(topic)
			}
			board := &childArchitectDispatch{outboxDispatch: rig.dispatch}
			rig.runner.dispatch = board
			alerts := &pubsubStandin{}
			rig.runner.alerts = alertRouteTo(t, &syncBuffer{}, alerts)

			rig.written("release", dispatch.Issue{Key: doorChild, Status: "todo", Title: doorChild, Parent: new(parent), Rank: "V",
				ResolvedRepo: "acme/widgets", LastSeq: 2})
			want := workflow.ChildStartedNotice(doorChild, doorRoot, phase.Planning, nil)
			var waitingID, startedID, endedID int64
			if err := rig.pool.QueryRow(rig.ctx, `select
				(select id from outbox where kind = 'notice' and issue = $1 and payload->>'kind' = $2),
				(select id from outbox where kind = 'notice' and issue = $3 and payload->>'kind' = $4),
				(select id from outbox where kind = 'phase_ended' and issue = $1 and payload->>'role' = 'implementer'
					and payload->>'from' = 'implementing' and payload->>'to' = 'awaiting_children')`,
				parent, string(workflow.AwaitingChildrenNoticeKind), doorChild, string(want.Kind)).Scan(&waitingID, &startedID, &endedID); err != nil {
				t.Fatalf("read the original rows for %s's wait, %s's start and the implementer's ended phase: %v", parent, doorChild, err)
			}
			waitingKey, startedKey := rowKey(t, rig.pool, waitingID), rowKey(t, rig.pool, startedID)
			rig.wantChildsArchitectToldItsIssues([]string{doorChild})

			kept := rig.published.keptCopies()
			attempts, delivered := rig.published.snapshot()
			if tc.released {
				if len(kept) != 2 || len(rig.noticesTo(parent)) != 0 {
					t.Fatalf("before registration the listener kept %+v and stored %+v for %s's architect, want only two kept copies",
						kept, rig.noticesTo(parent), parent)
				}
			} else if len(kept) != 0 {
				t.Fatalf("the listener kept %+v, want both notices stored for the live architect of %s", kept, tc.above)
			}
			var started, waiting []record.Notice
			for _, published := range append(kept, delivered...) {
				notice, ok := published.payload.(record.Notice)
				if published.topic == controllerRoleTopic {
					t.Fatalf("the controller was published %+v, want no relay", published)
				}
				if published.topic != topic {
					id, _ := record.NoticeRowOfKey(published.key)
					if id == waitingID || id == startedID ||
						ok && (notice.Kind == want.Kind || notice.Kind == workflow.AwaitingChildrenNoticeKind) {
						t.Fatalf("published %+v, want both notices sent only to %s", published, topic)
					}
					continue
				}
				if !ok || !published.keep {
					t.Fatalf("published %+v to %s, want a notice with a keep window", published, topic)
				}
				if tc.released && published.holder != "" {
					t.Fatalf("published %+v to %s, want no holder before registration", published, topic)
				}
				if notice.Kind == want.Kind {
					if published.key != startedKey {
						t.Fatalf("the child's start used key %s, want its original key %s", published.key, startedKey)
					}
					started = append(started, notice)
				} else {
					if published.key != waitingKey {
						t.Fatalf("the parent's wait used key %s, want its original key %s", published.key, waitingKey)
					}
					waiting = append(waiting, notice)
				}
			}
			if len(started) != 1 || !reflect.DeepEqual(started[0], want) {
				t.Fatalf("the architect of %s was published %+v of the child-status kind, want the one notice %+v of %s's start", tc.above, started, want, doorChild)
			}
			if len(waiting) != 1 || waiting[0].Kind != workflow.AwaitingChildrenNoticeKind {
				t.Fatalf("the architect of %s was published %+v beside the child's start, want the one awaiting-children notice of %s", tc.above, waiting, parent)
			}

			var taking supervise.Claim
			if tc.released {
				launch := held.Claim()
				if !supervise.Unregistered(launch.State) || launch.Generation != 2 || launch.Released() {
					t.Fatalf("after the wake, %s's architect is %s at launch %d, want unregistered launch 2", parent, launch.State, launch.Generation)
				}
				rig.sup.deps.Conns.(*fake.Conns).Register(launch.Token, fake.NewConn())
				comesUp(t, held, false)
				taking = held.Claim()
				if taking.State != supervise.StateRegistered || taking.Generation != launch.Generation || taking.Session != parentSession {
					t.Fatalf("%s's architect registered as %+v, want launch %d on %s", parent, taking, launch.Generation, parentSession)
				}
				rig.published.holds(string(taking.Token), taking.Session)
				rig.published.setAbsent()
			}

			due, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where id in ($1, $2)`, waitingID, startedID)
			if err != nil || due.RowsAffected() != 2 {
				t.Fatalf("make both original notice rows due before their takes: %d rows, %v", due.RowsAffected(), err)
			}
			rig.drain()
			for _, id := range []int64{waitingID, startedID} {
				if _, queued := outboxRowOf(t, rig.pool, id); !queued {
					t.Fatalf("notice row %d ended before a take", id)
				}
			}
			if tc.released {
				for _, published := range kept {
					reportNoticeTakenBy(t, rig.runner, published, taking, rig.runner.now())
				}
				rig.drain()
				for _, id := range []int64{waitingID, startedID} {
					if _, queued := outboxRowOf(t, rig.pool, id); queued {
						t.Fatalf("original notice row %d is still queued after its take", id)
					}
				}
			}
			if got, _ := rig.published.snapshot(); got != attempts {
				t.Fatalf("retry and take changed publish attempts from %d to %d, want no duplicate notices", attempts, got)
			}
			for _, post := range board.posts {
				for _, id := range []int64{waitingID, startedID} {
					if post.key == messageKey(rig.runner.dispatchProject, id) || strings.Contains(post.body, record.MessageMarker(id)) {
						t.Fatalf("architect notice row %d was posted on %s under %s, want no issue fallback", id, post.issue, post.key)
					}
				}
			}
			if len(board.posts) != 1 {
				t.Fatalf("Dispatch posts = %+v, want only the parent implementer's phase-ended fallback", board.posts)
			}
			if post := board.posts[0]; post.issue != parent || post.key != messageKey(rig.runner.dispatchProject, endedID) ||
				!strings.HasSuffix(post.body, record.MessageMarker(endedID)) ||
				!strings.Contains(post.body, "\n\n"+string(record.RoleMessageUndeliveredNotice)+": ") {
				t.Fatalf("Dispatch post = %+v, want the role-message fallback for row %d on %s", post, endedID, parent)
			}
			requireNoFallbackAlerts(t, alerts)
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
