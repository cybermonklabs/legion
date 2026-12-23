package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	ownerRoot       = "LEGION-1"
	ownerChild      = "LEGION-2"
	ownerGrandchild = "LEGION-3" // under ownerChild
	ownerSibling    = "LEGION-4"
	ownerNephew     = "LEGION-5" // under ownerSibling
)

const (
	rootArchitect      = "ses-root-architect"
	childArchitect     = "ses-child-architect"
	siblingArchitect   = "ses-sibling-architect"
	rootImplementer    = "ses-root-implementer"
	childImplementer   = "ses-child-implementer"
	siblingImplementer = "ses-sibling-implementer"
)

type ownerClaim struct {
	tree, issue string
	role        claim.Role
	session     string
	state       supervise.ClaimState
	turn        bool
}

// Live turns let the tests distinguish closing a running claim from closing an idle one.
func treeClaims() []ownerClaim {
	return []ownerClaim{
		{tree: ownerRoot, issue: ownerRoot, role: claim.RoleArchitect, session: rootArchitect, state: supervise.StateWorking, turn: true},
		{tree: ownerRoot, issue: ownerChild, role: claim.RoleArchitect, session: childArchitect, state: supervise.StateWorking},
		{tree: ownerRoot, issue: ownerSibling, role: claim.RoleArchitect, session: siblingArchitect, state: supervise.StateWorking},
		{tree: ownerRoot, issue: ownerRoot, role: claim.RoleImplementer, session: rootImplementer, state: supervise.StateWorking},
		{tree: ownerRoot, issue: ownerChild, role: claim.RoleImplementer, session: childImplementer, state: supervise.StateWorking, turn: true},
		{tree: ownerRoot, issue: ownerSibling, role: claim.RoleImplementer, session: siblingImplementer, state: supervise.StateWorking},
	}
}

func seedSessionClaims(t *testing.T, pool *pgxpool.Pool, claims ...ownerClaim) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		for _, c := range claims {
			token, err := claim.NewToken(project, c.issue, c.role)
			if err != nil {
				t.Fatalf("the %s claim token of %s: %v", c.role, c.issue, err)
			}
			var turn *time.Time
			if c.turn {
				turn = &fixedNow
			}
			if _, err := tx.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session,
				session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, turn_started_at)
				values ($1, $2, $3, $4, $5, 1, $6, $7, $8, 0, 0, 0, 0, $9)`,
				string(token), project, c.tree, c.issue, string(c.role), c.session, "/tmp/"+c.session+".jsonl", string(c.state), turn); err != nil {
				t.Fatalf("put the %s claim of %s: %v", c.role, c.issue, err)
			}
		}
	})
}

func ownedMember(key, parent, rank string, at phase.Phase, status string) *record.Issue {
	member := &record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: key, Tree: ownerRoot, Phase: at, Generation: 1, Status: status,
		DispatchStatus: status, Rank: rank, LastDispatchSeq: 1}
	if parent == "" {
		member.HandedOver = true
	} else {
		member.Parent = new(parent)
	}
	return member
}

type ownerRig struct {
	t         *testing.T
	pool      *pgxpool.Pool
	admission *Admission
	engine    *workflow.Engine
	// mirrored applies each event through the blockers mirror first, as the daemon does, for a
	// test whose outcome reads what Dispatch shows of a blocker.
	mirrored bool
}

func seedOwnerTree(t *testing.T, shape func(map[string]*record.Issue)) *ownerRig {
	t.Helper()
	pool := migratedPool(t)
	rig := &ownerRig{t: t, pool: pool, admission: newAdmission(t, 10, slog.New(slog.NewTextHandler(io.Discard, nil))),
		engine: workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester,
			ProductionCheckBound: 48 * time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)}
	issues := map[string]*record.Issue{
		ownerRoot:       ownedMember(ownerRoot, "", "A", phase.Implementing, "in_progress"),
		ownerChild:      ownedMember(ownerChild, ownerRoot, "B", phase.Implementing, "in_progress"),
		ownerGrandchild: ownedMember(ownerGrandchild, ownerChild, "C", phase.Implementing, "in_progress"),
		ownerSibling:    ownedMember(ownerSibling, ownerRoot, "D", phase.Implementing, "in_progress"),
		ownerNephew:     ownedMember(ownerNephew, ownerSibling, "E", phase.Implementing, "in_progress"),
	}
	if shape != nil {
		shape(issues)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		keys := slices.Sorted(maps.Keys(issues))
		for _, key := range keys {
			if err := seedPut(ctx, tx, records, *issues[key]); err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
		}
		if issues[ownerRoot].Lingers() {
			return
		}
		slot := 0
		for _, key := range keys {
			if record.KeepsSlot(*issues[key]) {
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: slot, AdmittedAt: fixedNow}); err != nil {
					t.Fatalf("put the slot of %s: %v", key, err)
				}
				slot++
			}
		}
		seedLifecycleTx(t, tx, ownerRoot)
	})
	seedSessionClaims(t, pool, treeClaims()...)
	return rig
}

func (r *ownerRig) dispatchStatus(key, status, session string) intake.DispatchIssue {
	r.t.Helper()
	return r.dispatchStatusAt(key, status, session, issue(r.t, r.pool, key).LastDispatchSeq+1)
}

func (r *ownerRig) dispatchStatusAt(key, status, session string, seq int64) intake.DispatchIssue {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo, Seq: seq, Type: kind, Status: status,
		Title: recorded.Title, Rank: recorded.Rank, Parent: deref(recorded.Parent), HandedOver: recorded.HandedOver,
		ActorSession: session, StatusChanged: true}
	r.applyEvent(fmt.Sprintf("%s-%d-%s-by-%q", key, seq, status, session), fact)
	return fact
}

func (r *ownerRig) applyEvent(eventID string, fact intake.DispatchIssue) {
	r.t.Helper()
	if r.mirrored {
		applyMirrored(r.t, r.pool, r.admission, eventID, fact, r.engine)
		return
	}
	apply(r.t, r.pool, r.admission, eventID, fact, r.engine)
}

func (r *ownerRig) pullRequest(key string, number int, state record.PullRequestState) {
	r.t.Helper()
	pr := record.PullRequest{State: state, Issue: key, Repo: "acme/widgets", Number: number, Branch: "legion/" + key,
		HeadSHA: "head-" + key, Failing: []string{}}
	if state == record.PullRequestMerged {
		pr.MergeSHA = "merge-" + key
	}
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPullRequest(context.Background(), tx, pr); err != nil {
			r.t.Fatalf("put the pull request of %s: %v", key, err)
		}
	})
}

func (r *ownerRig) merge(key string, number int) {
	r.t.Helper()
	if result, err := applyRankedFact(r.t, context.Background(), r.pool, "github", fmt.Sprintf("merged-%d", number),
		intake.PullRequestMerged{Repo: "acme/widgets", Number: number, MergeSHA: "merge-" + key}, r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("merge #%d: %+v, %v", number, result.Refusal, err)
	}
}

func (r *ownerRig) check(key string) *record.ProductionCheck {
	r.t.Helper()
	var check *record.ProductionCheck
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		ctx, records := r.t.Context(), record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			r.t.Fatalf("read %s: %v", key, err)
		}
		if issue == nil {
			return
		}
		checks, err := records.ProductionChecksOf(ctx, tx, key, issue.Generation)
		if err != nil {
			r.t.Fatalf("read the production checks of %s: %v", key, err)
		}
		if len(checks) > 0 {
			check = &checks[len(checks)-1]
		}
	})
	return check
}

// noticeOwner is the issue whose architect hears a notice of kind about key: the owner walk the
// outbox runs when it sends the notice (record.OwningIssue), over the claims as the store holds them.
func (r *ownerRig) noticeOwner(key string, kind record.NoticeKind) string {
	r.t.Helper()
	about := issue(r.t, r.pool, key)
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		r.t.Fatalf("project token: %v", err)
	}
	var owner string
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		walk, err := record.ReadOwnerWalk(context.Background(), record.NewStore(), tx, project, about.Tree)
		if err != nil {
			r.t.Fatalf("read the owner walk of %s: %v", about.Tree, err)
		}
		owner = walk.Owner(about, record.NoticeStartsAtParent(kind, claim.RoleArchitect))
	})
	return owner
}

func rowsFor(rows []effect, key string) []effect {
	var of []effect
	for _, row := range rows {
		if row.issue == key {
			of = append(of, row)
		}
	}
	return of
}

func payloadsOf[T record.OutboxPayload](rows []effect) []T {
	var of []T
	for _, row := range rows {
		if payload, ok := row.payload.(T); ok {
			of = append(of, payload)
		}
	}
	return of
}

func rolesOf(rows []effect, op record.SuperviseOp) []claim.Role {
	var roles []claim.Role
	for _, request := range payloadsOf[record.SuperviseRequest](rows) {
		if request.Op == op {
			roles = append(roles, request.Role)
		}
	}
	return roles
}

// sameRoles reports whether got and want hold the same roles, each as often, in any order. A walk
// over every claim of an issue writes a row naming each stored claim, in token order, and then a
// row by the role alone for each other role (workflow's claimTargets). So the order of its rows
// follows which claims the record stores, and nothing depends on it: each row is a request of its
// own, which the outbox runs on its own.
func sameRoles(got, want []claim.Role) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

// supervisedByRole is rows, each a supervise row, sorted by the role it names, for a comparison of
// the rows of a walk over every claim in any order (sameRoles).
func supervisedByRole(rows []effect) []effect {
	return slices.SortedFunc(slices.Values(rows), func(a, b effect) int {
		left, _ := a.payload.(record.SuperviseRequest)
		right, _ := b.payload.(record.SuperviseRequest)
		return strings.Compare(string(left.Role), string(right.Role))
	})
}

func childNotices(rows []effect) []record.Notice {
	var notices []record.Notice
	for _, notice := range payloadsOf[record.Notice](rows) {
		switch notice.Kind {
		case "child-closed", "child-status", "status-reasserted":
			notices = append(notices, notice)
		}
	}
	return notices
}

// A close retires claims; other departures suspend them so a later todo can resume them.
func (r *ownerRig) assertLeft(key, status string) {
	r.t.Helper()
	got, root := issue(r.t, r.pool, key), issue(r.t, r.pool, ownerRoot)
	if got.Phase != phase.Done || got.Status != status || got.LingerUntil != nil {
		r.t.Fatalf("%s after the move to %s = phase %s, status %s, linger %v: want it out of the workflow at phase done with status %s",
			key, status, got.Phase, got.Status, got.LingerUntil, status)
	}
	rows := rowsFor(effects(r.t, r.pool), key)
	if writes := payloadsOf[record.StatusWrite](rows); len(writes) != 0 {
		r.t.Fatalf("status writes queued for %s after the move to %s = %+v, want none: the daemon sets nothing back over the move", key, status, writes)
	}
	op, other, kind, releases := record.SuperviseOp("suspend"), record.SuperviseOp("issue_close"), record.NoticeKind("child-status"), 1
	if status == record.DoneStatus {
		op, other, kind, releases = "issue_close", "suspend", "child-closed", 0
	}
	if got := rolesOf(rows, op); !sameRoles(got, claim.Roles) {
		r.t.Fatalf("%s requests for %s after the move to %s = %v, want one for each role %v", op, key, status, got, claim.Roles)
	}
	if got := rolesOf(rows, other); len(got) != 0 {
		r.t.Fatalf("%s requests for %s after the move to %s = %v, want none", other, key, status, got)
	}
	want := []record.IssueSuspend{{Tree: ownerRoot, Generation: got.Generation, TreeGeneration: root.Generation}}
	if suspends := payloadsOf[record.IssueSuspend](rows); !reflect.DeepEqual(suspends, want) {
		r.t.Fatalf("pod suspensions of %s after the move to %s = %+v, want %+v", key, status, suspends, want)
	}
	if got := len(payloadsOf[record.ClaimRelease](rows)); got != releases {
		r.t.Fatalf("Dispatch claim releases of %s after the move to %s = %d, want %d", key, status, got, releases)
	}
	notices := childNotices(rows)
	if len(notices) != 1 || notices[0].Kind != kind || notices[0].Role != claim.RoleArchitect || !strings.HasPrefix(notices[0].Reason, fmt.Sprintf("%s is %s", key, status)) {
		r.t.Fatalf("notices of %s after the move to %s = %+v, want one %s to the architect whose reason starts with %q", key, status, notices, kind, fmt.Sprintf("%s is %s", key, status))
	}
}

func TestADispatchCloseOfAChildClosesItsClaimsAndNotifiesItsParent(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	rig.dispatchStatus(ownerChild, record.DoneStatus, childImplementer)
	rig.assertLeft(ownerChild, record.DoneStatus)
	if owner := rig.noticeOwner(ownerChild, "child-closed"); owner != ownerRoot {
		t.Fatalf("the child-closed of %s goes to the architect of %s, want the architect above it, of %s", ownerChild, owner, ownerRoot)
	}
}

func TestADispatchBacklogIceboxOrTriageSuspendsAChildsClaims(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox", "triage"} {
		t.Run(status, func(t *testing.T) {
			rig := seedOwnerTree(t, nil)
			rig.dispatchStatus(ownerChild, status, childArchitect)
			rig.assertLeft(ownerChild, status)
		})
	}
}

func TestADispatchCloseOfAGrandchildNotifiesItsNearestArchitect(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	rig.dispatchStatus(ownerGrandchild, record.DoneStatus, rootArchitect)
	rig.assertLeft(ownerGrandchild, record.DoneStatus)
	if owner := rig.noticeOwner(ownerGrandchild, "child-closed"); owner != ownerChild {
		t.Fatalf("the child-closed of %s goes to the architect of %s, want %s", ownerGrandchild, owner, ownerChild)
	}
}

func TestAnOlderDispatchTodoAfterAChildParksChangesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		behind int64
	}{
		{name: "at the move's sequence", behind: 0},
		{name: "below the move's sequence", behind: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := seedOwnerTree(t, nil)
			move := rig.dispatchStatus(ownerChild, "backlog", rootArchitect)
			rig.assertLeft(ownerChild, "backlog")
			before, rows := withoutMovement(issue(t, rig.pool, ownerChild)), effects(t, rig.pool)
			rig.dispatchStatusAt(ownerChild, "todo", "", move.Seq-tc.behind)
			if got := withoutMovement(issue(t, rig.pool, ownerChild)); !reflect.DeepEqual(got, before) {
				t.Fatalf("%s after the late todo = %#v, want the record the move left, %#v", ownerChild, got, before)
			}
			if got := effects(t, rig.pool); !reflect.DeepEqual(got, rows) {
				t.Fatalf("the outbox after the late todo = %#v, want the rows the move left, %#v", got, rows)
			}
		})
	}
}

func TestADispatchCloseAfterABacklogRetiresSuspendedClaims(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, func(issues map[string]*record.Issue) { delete(issues, ownerGrandchild) })
	rig.dispatchStatus(ownerChild, "backlog", rootArchitect)
	rig.assertLeft(ownerChild, "backlog")
	first := effects(t, rig.pool)
	rig.dispatchStatus(ownerChild, record.DoneStatus, rootArchitect)
	if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.Status != record.DoneStatus {
		t.Fatalf("%s after the backlog and the done = phase %s, status %s, want phase done at done", ownerChild, got.Phase, got.Status)
	}
	rows := effects(t, rig.pool)
	if len(rows) < len(first) || !reflect.DeepEqual(rows[:len(first)], first) {
		t.Fatalf("the outbox after the done = %#v, want the backlog's rows %#v first", rows, first)
	}
	reason := ownerChild + " is done"
	var closes []effect
	for _, role := range claim.Roles {
		closes = append(closes, effect{kind: record.OutboxKindSupervise, issue: ownerChild,
			payload: record.SuperviseRequest{Op: "issue_close", Tree: ownerRoot, Role: role, Generation: 1, Reason: reason}})
	}
	after := []effect{
		{kind: record.OutboxKindIssueSuspend, issue: ownerChild, payload: record.IssueSuspend{Tree: ownerRoot, Generation: 1, TreeGeneration: 1}},
		{kind: record.OutboxKindNotice, issue: ownerChild, payload: record.Notice{Kind: "child-closed", Role: claim.RoleArchitect, Reason: reason}}}
	added := rows[len(first):]
	if len(added) != len(closes)+len(after) || !reflect.DeepEqual(supervisedByRole(added[:len(closes)]), supervisedByRole(closes)) ||
		!reflect.DeepEqual(added[len(closes):], after) {
		t.Fatalf("the rows the done added = %#v, want the closes %#v in any order, then %#v", added, closes, after)
	}
	if check := rig.check(ownerChild); check != nil {
		t.Fatalf("the production check of %s = %+v, want none: it has no merged pull request", ownerChild, check)
	}
}

func TestADispatchDepartureEndsTheWaitOfAMergedAncestor(t *testing.T) {
	t.Parallel()
	for _, status := range []string{record.DoneStatus, "backlog"} {
		t.Run(status, func(t *testing.T) {
			rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
				child := issues[ownerChild]
				child.Phase, child.Status, child.DispatchStatus = phase.Merging, "retro", "retro"
			})
			rig.pullRequest(ownerChild, 42, record.PullRequestOpen)
			rig.merge(ownerChild, 42)
			if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Verifying {
				t.Fatalf("%s after its merge = phase %s, want verifying while %s runs under it", ownerChild, got.Phase, ownerGrandchild)
			}
			rig.dispatchStatus(ownerGrandchild, status, rootArchitect)
			rig.assertLeft(ownerGrandchild, status)
			if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Verifying {
				t.Fatalf("%s after the last issue under it left = phase %s, want verifying until the read after the leave", ownerChild, got.Phase)
			}
			rig.readPasses(ownerChild, 42)
			if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.Status != record.DoneStatus {
				t.Fatalf("%s at the read after the last issue under it left = phase %s, status %s, want it closed at done", ownerChild, got.Phase, got.Status)
			}
		})
	}
}

// readPasses records key's production check of its generation as recorded on its merged pull
// request number, as Legion's check in verifying would, and applies the read of key's checks,
// whose Verification document holds none: the close then waits for nothing the read decides.
func (r *ownerRig) readPasses(key string, number int) {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		opened := fixedNow.Truncate(time.Microsecond)
		if err := record.NewStore().PutProductionCheck(context.Background(), tx, record.ProductionCheck{Issue: key, Project: "LEGION", Tree: recorded.Tree,
			Repo: "acme/widgets", Number: number, MergeSHA: "merge-" + key, OpenedAt: opened, BoundAt: opened.Add(time.Hour), Role: claim.RoleTester, Looks: 1,
			ClosedAt: &opened, Outcome: record.CheckRecorded, Generation: recorded.Generation}); err != nil {
			r.t.Fatalf("seed the recorded production check of %s: %v", key, err)
		}
	})
	if result, err := intake.ApplyFact(context.Background(), testpg.ForProject(r.pool), "outbox", "read-"+key, intake.CloseChecksRead{Issue: key, Generation: recorded.Generation,
		ReadAt: fixedNow.Add(time.Second), Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: key}}}, r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("read the checks of %s: %+v, %v", key, result.Refusal, err)
	}
	settleOwedPasses(r.t, r.pool, r.admission)
}

func TestADispatchCloseOfAVerifyingChildDoesNotRecordACheckPass(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
		child := issues[ownerChild]
		child.Phase, child.Status, child.DispatchStatus = phase.Merging, "retro", "retro"
		delete(issues, ownerGrandchild)
	})
	rig.pullRequest(ownerChild, 42, record.PullRequestOpen)
	rig.merge(ownerChild, 42)
	if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Verifying {
		t.Fatalf("%s after its merge = phase %s; want verifying", ownerChild, got.Phase)
	}

	rig.dispatchStatus(ownerChild, record.DoneStatus, childArchitect)

	if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.Status != record.DoneStatus {
		t.Fatalf("%s after Dispatch closed it = phase %s, status %s; want done", ownerChild, got.Phase, got.Status)
	}
	if check := rig.check(ownerChild); check == nil || !check.Open() || check.Number != 42 || check.MergeSHA != "merge-"+ownerChild {
		t.Fatalf("%s after Dispatch closed it has check %+v; want the check for merge-%s of pull request 42 still open", ownerChild, check, ownerChild)
	}
	if got := payloadsOf[record.StatusWrite](rowsFor(effects(t, rig.pool), ownerChild)); len(got) != 0 {
		t.Fatalf("%s after Dispatch closed it has queued status writes %+v; want none", ownerChild, got)
	}
}

func TestAnIssueUnderAChildRunsOnAfterDispatchClosesTheChild(t *testing.T) {
	t.Parallel()
	const atBacklog, done = "LEGION-6", "LEGION-7"
	rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
		issues[atBacklog] = ownedMember(atBacklog, ownerChild, "F", phase.Done, "backlog")
		issues[done] = ownedMember(done, ownerChild, "G", phase.Done, record.DoneStatus)
	})
	under := []string{ownerGrandchild, atBacklog, done}
	before := map[string]record.Issue{}
	for _, key := range under {
		before[key] = withoutMovement(issue(t, rig.pool, key))
	}
	rig.dispatchStatus(ownerChild, record.DoneStatus, rootArchitect)
	rig.assertLeft(ownerChild, record.DoneStatus)
	rows := effects(t, rig.pool)
	want := ownerChild + " is done. Under it, not done: " + ownerGrandchild + " (in_progress), " + atBacklog + " (backlog)"
	if notices := childNotices(rowsFor(rows, ownerChild)); len(notices) != 1 || notices[0].Reason != want {
		t.Fatalf("the notices of the done of %s = %+v, want one reading %q", ownerChild, notices, want)
	}
	for _, key := range under {
		if got := withoutMovement(issue(t, rig.pool, key)); !reflect.DeepEqual(got, before[key]) {
			t.Fatalf("%s under %s after its done = %#v, want it as it was, %#v", key, ownerChild, got, before[key])
		}
		of := rowsFor(rows, key)
		for _, op := range []record.SuperviseOp{"suspend", "issue_close", "tree_close"} {
			if roles := rolesOf(of, op); len(roles) != 0 {
				t.Fatalf("%s requests for %s under %s after its done = %v, want none", op, key, ownerChild, roles)
			}
		}
		if suspends := payloadsOf[record.IssueSuspend](of); len(suspends) != 0 {
			t.Fatalf("pod suspensions of %s under %s after its done = %+v, want none", key, ownerChild, suspends)
		}
	}
	if !slices.ContainsFunc(slots(t, rig.pool), func(slot record.Slot) bool { return slot.Issue == ownerGrandchild }) {
		t.Fatalf("slots after the done of %s = %+v, want %s still holding its own", ownerChild, slots(t, rig.pool), ownerGrandchild)
	}
}

func TestADoneChildStartsItsDependentsAndABacklogChildKeepsThemWaiting(t *testing.T) {
	t.Parallel()
	const dependent = "LEGION-9"
	for _, tc := range []struct {
		status string
		starts bool
	}{
		{status: record.DoneStatus, starts: true},
		{status: "backlog", starts: false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			rig := seedOwnerTree(t, nil)
			rig.mirrored = true
			seedWaiting(t, rig.pool, dependent, "Z")
			seedMirror(t, rig.pool, dependent, "todo", ownerChild)
			seedMirror(t, rig.pool, ownerChild, "in_progress")
			rig.dispatchStatus(ownerChild, tc.status, rootArchitect)
			rig.assertLeft(ownerChild, tc.status)
			slotted := slices.ContainsFunc(slots(t, rig.pool), func(slot record.Slot) bool { return slot.Issue == dependent })
			waiting := slices.Contains(waitingLine(t, rig.pool, testProject, nil), dependent)
			if slotted != tc.starts || waiting == tc.starts {
				t.Fatalf("%s, blocked by %s, after its %s: slotted %t, waiting %t, want slotted %t", dependent, ownerChild, tc.status, slotted, waiting, tc.starts)
			}
		})
	}
}

type moveOutcome struct {
	issues  map[string]record.Issue
	slots   []record.Slot
	effects []effect
}

func (r *ownerRig) outcome() moveOutcome {
	r.t.Helper()
	got := moveOutcome{issues: map[string]record.Issue{}, slots: slots(r.t, r.pool), effects: effects(r.t, r.pool)}
	rows, err := r.pool.Query(context.Background(), `select key from issues`)
	if err != nil {
		r.t.Fatalf("list the issues: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("list the issues: %v", err)
	}
	for _, key := range keys {
		got.issues[key] = withoutMovement(issue(r.t, r.pool, key))
	}
	return got
}

func TestADispatchMoveOfAChildInALingeringTree(t *testing.T) {
	t.Parallel()
	until := fixedNow.Add(time.Hour)
	for _, status := range []string{record.DoneStatus, "backlog"} {
		t.Run(status, func(t *testing.T) {
			move := func(session string) moveOutcome {
				rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
					root := issues[ownerRoot]
					root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, record.DoneStatus, record.DoneStatus, &until
				})
				rig.dispatchStatus(ownerChild, status, session)
				return rig.outcome()
			}
			person := move("")
			if got := person.issues[ownerChild]; got.Phase != phase.Done || got.Status != status {
				t.Fatalf("%s after a person's %s = phase %s, status %s, want it out of the workflow: the comparison would be of two writes that did nothing", ownerChild, status, got.Phase, got.Status)
			}
			if session := move(childImplementer); !reflect.DeepEqual(session, person) {
				t.Fatalf("the Dispatch %s on %s in a lingering tree left %+v for a session author; want %+v", status, ownerChild, session, person)
			}
		})
	}
}

func TestADispatchBacklogOfAMergedClosedChildKeepsItsCheckRunning(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
		delete(issues, ownerGrandchild)
		child := issues[ownerChild]
		child.Phase, child.Status, child.DispatchStatus = phase.Merging, "retro", "retro"
	})
	rig.pullRequest(ownerChild, 42, record.PullRequestOpen)
	rig.merge(ownerChild, 42)
	rig.dispatchStatus(ownerChild, record.DoneStatus, "")
	before := rig.check(ownerChild)
	if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.Status != record.DoneStatus || before == nil || !before.Open() {
		t.Fatalf("%s after Dispatch closed it = phase %s, status %s, check %+v; want done with its check open", ownerChild, got.Phase, got.Status, before)
	}
	count := len(effects(t, rig.pool))

	rig.dispatchStatus(ownerChild, "backlog", childArchitect)

	if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.Status != "backlog" {
		t.Fatalf("%s after the Dispatch backlog = phase %s, status %s; want phase done at backlog", ownerChild, got.Phase, got.Status)
	}
	if got := rig.check(ownerChild); !reflect.DeepEqual(got, before) {
		t.Fatalf("%s after the Dispatch backlog has check %+v; want unchanged check %+v", ownerChild, got, before)
	}
	rows := effects(t, rig.pool)
	if len(rows) < count {
		t.Fatalf("outbox shrank from %d to %d rows after Dispatch moved %s to backlog", count, len(rows), ownerChild)
	}
	added := rowsFor(rows[count:], ownerChild)
	want := slices.DeleteFunc(slices.Clone(claim.Roles), func(role claim.Role) bool { return role == claim.RoleTester })
	if got := rolesOf(added, "suspend"); !sameRoles(got, want) {
		t.Fatalf("suspended roles = %v; want %v, keeping the tester", got, want)
	}
	if got := payloadsOf[record.IssueSuspend](added); len(got) != 0 {
		t.Fatalf("pod suspensions = %+v; want none while the tester's check is open", got)
	}
}
