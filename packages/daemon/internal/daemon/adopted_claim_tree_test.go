package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The issues of adoptedClaimTreeRig: the live tree whose architect releases the member, the
// parked tree the member stood in, the member, the Dispatch issue it waits on, and a todo child a
// person put under the member in Dispatch, which no record holds yet.
const (
	adoptedLive    = "LEGION-722"
	adoptedParked  = "LEGION-725"
	adoptedMember  = "LEGION-755"
	adoptedBlocker = "LEGION-760"
	adoptedChild   = "LEGION-756"
)

// adoptedTreeDispatch is Dispatch as release_children reads and writes it here: each issue by key,
// 404 for one it does not hold, and a status write at the sequence the caller read, which moves the
// issue's sequence on by one and keeps the written issue for the next read.
type adoptedTreeDispatch struct {
	*outboxDispatch
	mu     sync.Mutex
	issues map[string]dispatch.Issue
}

func (d *adoptedTreeDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	issue, ok := d.issues[key]
	if !ok {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "issue not found"}
	}
	return issue, nil
}

func (d *adoptedTreeDispatch) SetStatusAt(_ context.Context, reading dispatch.Issue, status string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	written := d.issues[reading.Key]
	if written.LastSeq != reading.LastSeq {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "the issue changed since the sequence you read"}
	}
	written.Status, written.LastSeq = status, written.LastSeq+1
	d.issues[reading.Key] = written
	return written, nil
}

func (d *adoptedTreeDispatch) SetStatusAtKeyed(ctx context.Context, reading dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, reading, status)
}

func (d *adoptedTreeDispatch) SetStatusMarked(ctx context.Context, reading dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, reading, status)
}

// adoptedClaimTreeRig is the daemon of one project over a database of its own, as production
// wires the parts this defect crosses: the real store holding the claims and the tree lifecycles,
// the supervisor, the Dispatch mirror, the workflow engine and admission, the outbox that runs what
// they queue, and the API routes an architect calls, over a Dispatch stand-in. The live tree runs
// with its architect live; the parked tree's root is in backlog with its linger run out, and its
// member's own architect still runs in it, as INFRA-7055's did in INFRA-6725.
type adoptedClaimTreeRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records record.Store
	sup     *supervisor
	rt      *fake.Runtime
	runner  *outbox
	grants  *credential.Grants
	api     http.Handler
	board   *adoptedTreeDispatch
	clock   time.Time
}

func newAdoptedClaimTreeRig(t *testing.T) *adoptedClaimTreeRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Second)
	lingered := now.Add(-time.Hour)
	parent := func(key string) *string { return &key }
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []record.Issue{
			{Key: adoptedLive, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptedLive, Project: "LEGION",
				Title: adoptedLive, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true,
				Rank: "A", LastDispatchSeq: 1},
			{Key: adoptedParked, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptedParked, Project: "LEGION",
				Title: adoptedParked, Phase: phase.Done, Generation: 3, Status: "backlog", DispatchStatus: "backlog", HandedOver: true, Rank: "C",
				LastDispatchSeq: 1, LingerUntil: &lingered},
			{Key: adoptedMember, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptedParked, Project: "LEGION",
				Title: adoptedMember, Parent: parent(adoptedParked), Phase: phase.Implementing, Generation: 2, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1},
		} {
			if _, err := seedIssueAt(ctx, tx, records, issue, issue.Phase); err != nil {
				return err
			}
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: adoptedLive, Index: 0, AdmittedAt: now.Add(-24 * time.Hour)}); err != nil {
			return err
		}
		// The mirror knows the member's blocker unfinished, so the member the release adopts waits
		// on it, admitted: its first phase does not start, as INFRA-7055's waits on its children.
		return records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: adoptedBlocker, Project: "LEGION", Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		t.Fatalf("seed the live tree, the parked tree and its member: %v", err)
	}
	// Both trees' lifecycles stand open, as the parked tree's did when the controller brought the
	// member's architect back in it.
	trees := outboxTreeStore(t, pool, adoptedLive, adoptedParked)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = trees
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 4, "LEGION", quietLogger())
	handlers := []intake.Handler{blockers.NewMirror(records, "LEGION"), engine, admission}
	board := &adoptedTreeDispatch{outboxDispatch: &outboxDispatch{}, issues: map[string]dispatch.Issue{
		adoptedLive:    {Key: adoptedLive, Title: adoptedLive, Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/widgets"},
		adoptedMember:  {Key: adoptedMember, Title: adoptedMember, Status: "in_progress", Parent: parent(adoptedLive), Rank: "B", LastSeq: 2, ResolvedRepo: "acme/widgets", BlockedBy: []string{adoptedBlocker}},
		adoptedChild:   {Key: adoptedChild, Title: adoptedChild, Status: "todo", Parent: parent(adoptedMember), Rank: "B1", LastSeq: 1, ResolvedRepo: "acme/widgets"},
		adoptedBlocker: {Key: adoptedBlocker, Title: adoptedBlocker, Status: "in_progress", Rank: "D", LastSeq: 1, ResolvedRepo: "acme/widgets"},
	}}
	r := &adoptedClaimTreeRig{t: t, ctx: ctx, pool: pool, records: records, sup: sup, rt: rt, grants: credential.New(nil), board: board, clock: now}
	r.runner = &outbox{dispatchProject: "LEGION", project: "legion", pool: pool, records: records, supervisor: sup, trees: trees,
		tokens: outboxTokens{}, stateDir: t.TempDir(), githubAPI: newBranchGitHub(t, nil, branchExists).url, notices: &outboxPublisher{},
		dispatch: board, handlers: handlers, gatedSteps: steps, now: func() time.Time { return r.clock }, log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + adoptedMember}, nil
		}}}
	r.api = api.NewServer("127.0.0.1", 0, api.Options{
		Steps: steps, Supervisor: sup, BootTokens: api.NewBootTokens(trees), Project: "legion", DispatchProject: "LEGION",
		Controller: trees, Trees: trees, Grants: r.grants, Pool: pool, Record: records, Handlers: handlers, Dispatch: board, Log: quietLogger(),
	}).Handler
	return r
}

// bringUp creates role's claim on issue in tree, launches it and brings its agent to ready on
// session, with the capability a grant is minted from.
func (r *adoptedClaimTreeRig) bringUp(tree, issue string, role claim.Role, session string) *supervise.Machine {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, role)
	machine, _, err := r.sup.Create(r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role,
		State: supervise.StateQueued}, "")
	if err != nil {
		r.t.Fatalf("create %s: %v", token, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		r.t.Fatalf("spawn %s: %v", token, err)
	}
	readyUpAs(r.ctx, r.t, machine, token, session)
	return machine
}

// grant mints a grant of machine's claim as it stands, as the grants route mints one for its agent.
func (r *adoptedClaimTreeRig) grant(machine *supervise.Machine) credential.Grant {
	r.t.Helper()
	grant, err := r.grants.Mint(machine.Claim())
	if err != nil {
		r.t.Fatalf("mint a grant of %s: %v", machine.Claim().Token, err)
	}
	return grant
}

// release is release_children of keys under grant, through the daemon's own route.
func (r *adoptedClaimTreeRig) release(grant credential.Grant, keys ...string) *httptest.ResponseRecorder {
	r.t.Helper()
	body, err := json.Marshal(api.WaveReleaseRequest{GrantID: grant.ID, Issues: keys})
	if err != nil {
		r.t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	r.api.ServeHTTP(recorder, httptest.NewRequestWithContext(r.ctx, http.MethodPost, "/legion/v1/waves/release", bytes.NewReader(body)))
	return recorder
}

// issue is key's record as the store holds it now.
func (r *adoptedClaimTreeRig) issue(key string) record.Issue {
	r.t.Helper()
	got := readIssue(r.t, r.pool, key)
	if got == nil {
		r.t.Fatalf("%s is not recorded", key)
	}
	return *got
}

// drain runs the outbox three times, the clock five minutes on after each.
func (r *adoptedClaimTreeRig) drain(what string) {
	r.t.Helper()
	for range 3 {
		if err := r.runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("%s: %v", what, err)
		}
		r.clock = r.clock.Add(5 * time.Minute)
	}
}

// adopt has the live tree's architect release the member out of the parked tree, and checks that
// the release left it as INFRA-7055 stood: in the live tree, admitted and held on its blocker, its
// first phase not started, with the old tree's suspend of its architect queued.
func (r *adoptedClaimTreeRig) adopt(liveArchitect *supervise.Machine) {
	r.t.Helper()
	if recorder := r.release(r.grant(liveArchitect), adoptedMember); recorder.Code != http.StatusOK {
		r.t.Fatalf("the live tree's architect's release of %s = %d %s, want 200", adoptedMember, recorder.Code, recorder.Body)
	}
	if got := r.issue(adoptedMember); got.Tree != adoptedLive || got.Phase != phase.Admitted {
		r.t.Fatalf("%s after the release = %s at %s, want it admitted in the tree of %s", adoptedMember, got.Tree, got.Phase, adoptedLive)
	}
	var stops int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'suspend'
		and payload->>'tree' = $2 and payload->>'role' = 'architect'`, adoptedMember, adoptedParked).Scan(&stops); err != nil || stops != 1 {
		r.t.Fatalf("the adoption queued %d suspends of %s's architect in the old tree %s, %v; want one: this test is of that row", stops, adoptedMember, adoptedParked, err)
	}
}

// A member of a parked tree whose own architect runs in that tree is released into a live tree by
// that tree's architect, and stays admitted there, held on an unfinished blocker. The old tree's
// suspend the adoption queues (workflow.Engine.StopLeftTree) stops the architect as the daemon,
// keeping its session (stopInLeftTree), and re-points its claim to the tree that took the member:
// once resumed, a grant minted for it carries the new tree, and its release_children of a child a
// person put under the member is taken, where the old tree in the grant answered it 403
// ISSUE_OUTSIDE_TREE (INFRA-7055, INFRA-7180).
//
// The control is stopInLeftTree as it stood at legion-v30.21.1: the stop lands and the claim
// still names the parked tree, as INFRA-7055's did.
func TestAnAdoptedMembersArchitectFollowsItIntoTheTreeThatTookIt(t *testing.T) {
	t.Parallel()
	r := newAdoptedClaimTreeRig(t)
	liveArchitect := r.bringUp(adoptedLive, adoptedLive, claim.RoleArchitect, "ses-architect-722")
	member := r.bringUp(adoptedParked, adoptedMember, claim.RoleArchitect, "ses-architect-755")
	before := member.Claim()

	r.adopt(liveArchitect)
	r.drain("the adoption's rows")

	got := member.Claim()
	if got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByDaemon {
		t.Fatalf("the member's architect after the old tree's suspend = %s by %q, want suspended by the daemon", got.State, got.SuspendedBy)
	}
	if got.Tree != adoptedLive {
		t.Fatalf("the member's architect names tree %s after the old tree's suspend, want %s, the tree that took %s", got.Tree, adoptedLive, adoptedMember)
	}
	if got.Session != before.Session || got.SessionFile != before.SessionFile || got.Session == "" {
		t.Fatalf("the member's architect records session %q (%q), want the session it had, %q (%q)", got.Session, got.SessionFile, before.Session, before.SessionFile)
	}
	if got.Issue != adoptedMember {
		t.Fatalf("the member's architect is of %s, want %s: a claim's issue is fixed for its life", got.Issue, adoptedMember)
	}

	// The architect comes back as the controller's resume brings it, in its own session, and its
	// agent registers again.
	if err := member.Handle(r.ctx, supervise.RequestResume{Claim: got.Token, By: supervise.SuspendedByController}); err != nil {
		t.Fatalf("resume the member's architect: %v", err)
	}
	resumes := resumesOf(r.rt, got.Token)
	if len(resumes) != 1 || resumes[0].Spec.Tree != adoptedLive || resumes[0].Spec.ResumeSessionFile != before.SessionFile {
		t.Fatalf("the member's architect's resumes = %+v, want its session resumed once, in tree %s", resumes, adoptedLive)
	}
	readyUpAs(r.ctx, t, member, got.Token, before.Session)
	grant := r.grant(member)
	if grant.Tree != adoptedLive || grant.Issue != adoptedMember {
		t.Fatalf("a grant of the member's architect names tree %s and issue %s, want tree %s and issue %s", grant.Tree, grant.Issue, adoptedLive, adoptedMember)
	}
	recorder := r.release(grant, adoptedChild)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the member's architect's release of %s, its child in Dispatch = %d %s, want 200", adoptedChild, recorder.Code, recorder.Body)
	}
	if child := r.issue(adoptedChild); child.Tree != adoptedLive || child.Parent == nil || *child.Parent != adoptedMember {
		t.Fatalf("%s after its release = %+v, want it recorded under %s in the tree of %s", adoptedChild, child, adoptedMember, adoptedLive)
	}
}

// The re-point waits for the stop. A member's architect that is in a turn when the old tree's
// suspend runs holds that suspension for the turn, and its claim keeps naming the old tree while
// its process runs there (supervise.Machine.Retree moves only a claim that runs nothing); once the
// turn ends and the row runs again, the claim is stopped and re-pointed.
//
// The control is a re-point that does not wait on the stop: the claim would name the new tree
// while its process still ran in the old one.
func TestAnAdoptedMembersArchitectInATurnIsRePointedOnlyOnceItStops(t *testing.T) {
	t.Parallel()
	r := newAdoptedClaimTreeRig(t)
	liveArchitect := r.bringUp(adoptedLive, adoptedLive, claim.RoleArchitect, "ses-architect-722")
	member := r.bringUp(adoptedParked, adoptedMember, claim.RoleArchitect, "ses-architect-755")
	token := member.Claim().Token
	if err := member.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("the member's architect's turn: %v", err)
	}

	r.adopt(liveArchitect)
	r.drain("the adoption's rows while the member's architect is in a turn")

	if got := member.Claim(); got.State != supervise.StateWorking || !got.SuspensionHeld || got.Tree != adoptedParked {
		t.Fatalf("the member's architect while its turn runs = %s in tree %s, held %t; want working in %s with the suspension held",
			got.State, got.Tree, got.SuspensionHeld, adoptedParked)
	}
	var lastError string
	if err := r.pool.QueryRow(r.ctx, `select last_error from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'suspend'
		and payload->>'tree' = $2 and payload->>'role' = 'architect'`, adoptedMember, adoptedParked).Scan(&lastError); err != nil ||
		!strings.Contains(lastError, "waits for "+string(token)+":working in tree "+adoptedParked+" to stop") {
		t.Fatalf("the old tree's suspend of the member's architect last waited on %q, %v; want it waiting on the turn", lastError, err)
	}

	endTurn(r.ctx, t, member, token)
	r.drain("the adoption's rows once the turn ended")
	if got := member.Claim(); got.State != supervise.StateSuspended || got.Tree != adoptedLive {
		t.Fatalf("the member's architect after its turn = %s in tree %s, want suspended in %s", got.State, got.Tree, adoptedLive)
	}
}
