package admit

import (
	"context"
	"encoding/json"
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
	ownerGrandchild = "LEGION-3"
	ownerSibling    = "LEGION-4"
	ownerNephew     = "LEGION-5"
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
	mirrored  bool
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

func (r *ownerRig) write(key, status, session string) intake.DispatchIssue {
	r.t.Helper()
	return r.writeAt(key, status, session, issue(r.t, r.pool, key).LastDispatchSeq+1)
}

func (r *ownerRig) writeAt(key, status, session string, seq int64) intake.DispatchIssue {
	r.t.Helper()
	fact := r.factOf(key, status, session, seq)
	r.applyEvent(fmt.Sprintf("%s-%d-%s-by-%q", key, seq, status, session), fact)
	return fact
}

func (r *ownerRig) factOf(key, status, session string, seq int64) intake.DispatchIssue {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	return intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo, Seq: seq, Type: kind, Status: status,
		Title: recorded.Title, Rank: recorded.Rank, Parent: deref(recorded.Parent), HandedOver: recorded.HandedOver,
		ActorSession: session, SessionProven: session != ""}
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

func (r *ownerRig) setClaimState(issue string, role claim.Role, state supervise.ClaimState) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), `update claims set state = $3 where issue = $1 and role = $2`, issue, string(role), string(state)); err != nil {
		r.t.Fatalf("set the %s claim of %s to %s: %v", role, issue, state, err)
	}
}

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

func sameRoles(got, want []claim.Role) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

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

func (r *ownerRig) assertSetBack(before record.Issue, status string, fact intake.DispatchIssue) {
	r.t.Helper()
	key := before.Key
	got := issue(r.t, r.pool, key)
	if got.Phase != before.Phase || got.Status != before.Status || got.Generation != before.Generation || got.LingerUntil != nil || got.LastDispatchSeq != fact.Seq {
		r.t.Fatalf("%s after the write of %s = phase %s, status %s, generation %d, linger %v, seq %d: want phase %s, status %s and generation %d kept, no linger, seq %d",
			key, status, got.Phase, got.Status, got.Generation, got.LingerUntil, got.LastDispatchSeq, before.Phase, before.Status, before.Generation, fact.Seq)
	}
	rows := effects(r.t, r.pool)
	if writes, want := payloadsOf[record.StatusWrite](rowsFor(rows, key)), []record.StatusWrite{record.ReassertStatusWrite(before.Status, status, fact.Seq)}; !reflect.DeepEqual(writes, want) {
		r.t.Fatalf("status writes queued for %s after the write of %s = %+v, want the set-back alone, %+v", key, status, writes, want)
	}
	for _, op := range []record.SuperviseOp{"suspend", "issue_close", "tree_close"} {
		if roles := rolesOf(rows, op); len(roles) != 0 {
			r.t.Fatalf("%s requests after the write of %s on %s = %v, want none", op, status, key, roles)
		}
	}
	if suspends := payloadsOf[record.IssueSuspend](rows); len(suspends) != 0 {
		r.t.Fatalf("pod suspensions after the write of %s on %s = %+v, want none", status, key, suspends)
	}
	if releases := payloadsOf[record.ClaimRelease](rows); len(releases) != 0 {
		r.t.Fatalf("Dispatch claim releases after the write of %s on %s = %d, want none", status, key, len(releases))
	}
	if notices := childNotices(rows); len(notices) != 0 {
		r.t.Fatalf("notices after the write of %s on %s = %+v, want none", status, key, notices)
	}
}

func TestTheOwningArchitectsDoneOnAChildTakesItOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	rig.write(ownerChild, record.DoneStatus, rootArchitect)
	rig.assertLeft(ownerChild, record.DoneStatus)
	if owner := rig.noticeOwner(ownerChild, "child-closed"); owner != ownerRoot {
		t.Fatalf("the child-closed of %s goes to the architect of %s, want the architect above it, of %s", ownerChild, owner, ownerRoot)
	}
}

func TestTheOwningArchitectsBacklogIceboxOrTriageOnAChildSuspendsItsClaims(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox", "triage"} {
		t.Run(status, func(t *testing.T) {
			rig := seedOwnerTree(t, nil)
			rig.write(ownerChild, status, rootArchitect)
			rig.assertLeft(ownerChild, status)
		})
	}
}

func TestASubArchitectsDoneOnAnIssueUnderItsOwnStands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
	}{
		{name: "its claim running", state: supervise.StateWorking},
		{name: "its own claim suspended", state: supervise.StateSuspended},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := seedOwnerTree(t, nil)
			rig.setClaimState(ownerChild, claim.RoleArchitect, tc.state)
			rig.write(ownerGrandchild, record.DoneStatus, childArchitect)
			rig.assertLeft(ownerGrandchild, record.DoneStatus)
		})
	}
}

func TestTheRootArchitectsDoneOnAGrandchildUnderARunningSubArchitectStands(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	if owner := rig.noticeOwner(ownerGrandchild, "phase-finished"); owner != ownerChild {
		t.Fatalf("the notices of %s go to the architect of %s, want its running sub-architect, of %s: this test proves nothing", ownerGrandchild, owner, ownerChild)
	}
	rig.write(ownerGrandchild, record.DoneStatus, rootArchitect)
	rig.assertLeft(ownerGrandchild, record.DoneStatus)
}

func TestAStatusThatMovesTheWorkflowOrTodoIsSetBackFromTheOwningArchitect(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"in_progress", "testing", "needs_review", "retro", "todo"} {
		t.Run(status, func(t *testing.T) {
			rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
				if status == "in_progress" {
					child := issues[ownerChild]
					child.Phase, child.Status, child.DispatchStatus = phase.Testing, "testing", "testing"
				}
			})
			before := issue(t, rig.pool, ownerChild)
			fact := rig.write(ownerChild, status, rootArchitect)
			rig.assertSetBack(before, status, fact)
		})
	}
}

func TestAWorkersStatusOnAChildIsSetBack(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct{ name, session string }{
		{"the child's own implementer", childImplementer},
		{"a sibling's implementer", siblingImplementer},
		{"the root's implementer", rootImplementer},
	} {
		for _, status := range []string{record.DoneStatus, "backlog"} {
			t.Run(writer.name+" writes "+status, func(t *testing.T) {
				rig := seedOwnerTree(t, nil)
				before := issue(t, rig.pool, ownerChild)
				fact := rig.write(ownerChild, status, writer.session)
				rig.assertSetBack(before, status, fact)
			})
		}
	}
}

func TestAChildsOwnArchitectsStatusOnItsOwnIssueIsSetBack(t *testing.T) {
	t.Parallel()
	for _, status := range []string{record.DoneStatus, "backlog"} {
		t.Run(status, func(t *testing.T) {
			rig := seedOwnerTree(t, nil)
			before := issue(t, rig.pool, ownerChild)
			fact := rig.write(ownerChild, status, childArchitect)
			rig.assertSetBack(before, status, fact)
		})
	}
}

func TestAnArchitectsStatusOnAnIssueItDoesNotOwnIsSetBack(t *testing.T) {
	t.Parallel()
	for _, target := range []struct{ name, key string }{
		{"its sibling", ownerSibling},
		{"the root", ownerRoot},
		{"an issue under its sibling", ownerNephew},
	} {
		t.Run(target.name, func(t *testing.T) {
			rig := seedOwnerTree(t, nil)
			before := issue(t, rig.pool, target.key)
			fact := rig.write(target.key, record.DoneStatus, childArchitect)
			rig.assertSetBack(before, record.DoneStatus, fact)
		})
	}
}

func TestAnOlderEventOfTheChildAfterTheOwningArchitectsMoveChangesNothing(t *testing.T) {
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
			move := rig.write(ownerChild, "backlog", rootArchitect)
			rig.assertLeft(ownerChild, "backlog")
			before, rows := withoutMovement(issue(t, rig.pool, ownerChild)), effects(t, rig.pool)
			rig.writeAt(ownerChild, "todo", "", move.Seq-tc.behind)
			if got := withoutMovement(issue(t, rig.pool, ownerChild)); !reflect.DeepEqual(got, before) {
				t.Fatalf("%s after the late todo = %#v, want the record the move left, %#v", ownerChild, got, before)
			}
			if got := effects(t, rig.pool); !reflect.DeepEqual(got, rows) {
				t.Fatalf("the outbox after the late todo = %#v, want the rows the move left, %#v", got, rows)
			}
		})
	}
}

func TestTheOwningArchitectsBacklogThenDoneEndsAtDone(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, func(issues map[string]*record.Issue) { delete(issues, ownerGrandchild) })
	rig.write(ownerChild, "backlog", rootArchitect)
	rig.assertLeft(ownerChild, "backlog")
	first := effects(t, rig.pool)
	rig.write(ownerChild, record.DoneStatus, rootArchitect)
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

func TestTheOwningArchitectsMoveEndsTheWaitOfAMergedAncestor(t *testing.T) {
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
			rig.write(ownerGrandchild, status, rootArchitect)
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

func (r *ownerRig) waiting(key string) record.Issue {
	r.t.Helper()
	got := issue(r.t, r.pool, key)
	if got.Phase != phase.Verifying && !record.OnNextChange(got) {
		r.t.Fatalf("%s = phase %s, change %d at generation %d; want it waiting in verifying or on its next change: this test proves nothing",
			key, got.Phase, got.NextChange, got.Generation)
	}
	return got
}

type openRecords struct{ defect, request int64 }

const openDefectHead = "d1f3c7a0b2e4d6f8a0c2e4f6a8b0c2d4e6f8a0b2"

func (r *ownerRig) openRecords(waiting record.Issue) openRecords {
	r.t.Helper()
	var open openRecords
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		var err error
		if open.defect, err = records.PutDefect(ctx, tx, record.Defect{Issue: waiting.Key, Generation: waiting.Generation, Kind: record.DefectKindDefect,
			Text: "The page is blank after a save.", Role: claim.RoleTester, Head: openDefectHead, ReportedAt: fixedNow}); err != nil {
			r.t.Fatalf("record a defect of %s: %v", waiting.Key, err)
		}
		if open.request, err = records.PutDefect(ctx, tx, record.Defect{Issue: waiting.Key, Generation: 1, Kind: record.DefectKindRequest,
			Text: "Add a dark mode.", Role: record.RequesterPerson, Person: "a-person", ReportedAt: fixedNow, CarriedBy: waiting.NextChange}); err != nil {
			r.t.Fatalf("record a-person's request of %s: %v", waiting.Key, err)
		}
	})
	return open
}

func (r *ownerRig) withdrawn(key string) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select id from defects where issue = $1 and withdrawn_at is not null order by id`, key)
	if err != nil {
		r.t.Fatalf("read the withdrawn records of %s: %v", key, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatalf("read the withdrawn records of %s: %v", key, err)
	}
	return ids
}

func closeMessages(rows []effect, key string) []string {
	var bodies []string
	for _, message := range payloadsOf[record.MessagePost](rowsFor(rows, key)) {
		if strings.Contains(message.Body, " closed "+key+" before the checks of its goal closed it.") {
			bodies = append(bodies, message.Body)
		}
	}
	return bodies
}

func (r *ownerRig) closedBy(session string, waited record.Issue, open openRecords) {
	r.t.Helper()
	key := waited.Key
	got := issue(r.t, r.pool, key)
	if got.Phase != phase.Done || got.Status != record.DoneStatus || got.NextChange != 0 || got.Generation != waited.Generation || got.ClosedOnChecksAt != nil {
		r.t.Fatalf("%s after the done of session %s = phase %s, status %s, change %d at generation %d, closed on checks %v; "+
			"want it out of the workflow at done with no change open, at generation %d, not marked closed on its checks",
			key, session, got.Phase, got.Status, got.NextChange, got.Generation, got.ClosedOnChecksAt, waited.Generation)
	}
	var stored record.StoredWait
	if err := json.Unmarshal(got.CloseWait, &stored); err != nil || stored.Closed == nil {
		r.t.Fatalf("the stored wait of %s after the done = %s (%v), want it closed", key, got.CloseWait, err)
	}
	rows := effects(r.t, r.pool)
	if writes := payloadsOf[record.StatusWrite](rowsFor(rows, key)); len(writes) != 0 {
		r.t.Fatalf("status writes queued for %s after the done = %+v, want none: the daemon sets nothing back over the done", key, writes)
	}
	for _, notice := range payloadsOf[record.Notice](rows) {
		if notice.Kind == "close-waits" {
			r.t.Fatalf("a close-waits notice after the done of %s: %+v, want none: nothing was set back", key, notice)
		}
	}
	opening := fmt.Sprintf("Session %s closed %s before the checks of its goal closed it.", session, key)
	bodies := closeMessages(rows, key)
	if len(bodies) != 1 || !strings.HasPrefix(bodies[0], opening) {
		r.t.Fatalf("the close messages of %s = %q, want one that starts %q", key, bodies, opening)
	}
	for _, line := range []string{
		fmt.Sprintf("Record %d (defect) stays open.", open.defect),
		fmt.Sprintf("Request %d stays open: only a-person, who asked for it, ends it with no pull request, by setting %s to icebox, then to done.", open.request, key),
	} {
		if !strings.Contains(bodies[0], line) {
			r.t.Fatalf("the close message of %s = %q, want the line %q", key, bodies[0], line)
		}
	}
	if ids := r.withdrawn(key); len(ids) != 0 {
		r.t.Fatalf("the withdrawn records of %s after the done of session %s = %v, want none: a session's done ends no record", key, session, ids)
	}
}

func (r *ownerRig) lateEvents(key string, done intake.DispatchIssue) {
	r.t.Helper()
	ctx, closed := context.Background(), issue(r.t, r.pool, key)
	if result, err := intake.ApplyFact(ctx, testpg.ForProject(r.pool), "outbox", "late-read-"+key, intake.CloseChecksRead{Issue: key, Generation: closed.Generation,
		ReadAt: fixedNow.Add(time.Minute), Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: key}}}, r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("the late read of the checks of %s: %+v, %v", key, result.Refusal, err)
	}
	r.writeAt(key, "testing", "", done.Seq-1)
	if result, err := applyRankedFact(r.t, ctx, r.pool, "controller", "late-tick-"+key, intake.ControllerTick{}, r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("the late controller tick: %+v, %v", result.Refusal, err)
	}
	settleOwedPasses(r.t, r.pool, r.admission)
}

func TestTheOwningArchitectsDoneOnAChildWhosePullRequestMergedStands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shape func(child *record.Issue)
		wait  func(rig *ownerRig)
	}{
		{name: "waiting in verifying", shape: func(child *record.Issue) {
			child.Phase, child.Status, child.DispatchStatus = phase.Merging, "retro", "retro"
		}, wait: func(rig *ownerRig) {
			rig.pullRequest(ownerChild, 42, record.PullRequestOpen)
			rig.merge(ownerChild, 42)
		}},
		{name: "on its next change", shape: func(child *record.Issue) {
			child.Phase, child.Status, child.DispatchStatus = phase.Testing, "testing", "testing"
			child.Generation, child.NextChange, child.NextChanges = 2, 2, 1
			child.NextChangeStart = record.Merge{Number: 42, Base: "main", Head: "head-" + ownerChild}
		}, wait: func(*ownerRig) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
				tc.shape(issues[ownerChild])
				delete(issues, ownerGrandchild)
			})
			tc.wait(rig)
			waited := rig.waiting(ownerChild)
			open := rig.openRecords(waited)
			done := rig.write(ownerChild, record.DoneStatus, rootArchitect)
			rig.closedBy(rootArchitect, waited, open)
			rig.lateEvents(ownerChild, done)
			rig.closedBy(rootArchitect, waited, open)
		})
	}
}

func TestADoneOnAWaitingIssueByAnyWriterButItsOwningArchitectIsSetBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key, session string
		number             int
	}{
		{name: "a session that holds no claim in the tree", key: ownerChild, session: "ses-elsewhere", number: 42},
		{name: "the child's own architect", key: ownerChild, session: childArchitect, number: 42},
		{name: "the child's own implementer", key: ownerChild, session: childImplementer, number: 42},
		{name: "the root's own architect on the root", key: ownerRoot, session: rootArchitect, number: 41},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
				waiting := issues[tc.key]
				waiting.Phase, waiting.Status, waiting.DispatchStatus = phase.Merging, "retro", "retro"
				delete(issues, ownerGrandchild)
			})
			rig.pullRequest(tc.key, tc.number, record.PullRequestOpen)
			rig.merge(tc.key, tc.number)
			if got := rig.waiting(tc.key); got.Phase != phase.Verifying {
				t.Fatalf("%s after its merge = phase %s, want verifying: this test proves nothing", tc.key, got.Phase)
			}
			rig.openRecords(issue(t, rig.pool, tc.key))
			done := rig.write(tc.key, record.DoneStatus, tc.session)
			if got := issue(t, rig.pool, tc.key); got.Phase != phase.Verifying || got.Status != "testing" {
				t.Fatalf("%s after the done of session %s = phase %s, status %s, want it kept in verifying at testing", tc.key, tc.session, got.Phase, got.Status)
			}
			rows := effects(t, rig.pool)
			setBack := record.ReassertStatusWrite("testing", record.DoneStatus, done.Seq)
			if writes := payloadsOf[record.StatusWrite](rowsFor(rows, tc.key)); !slices.Contains(writes, setBack) {
				t.Fatalf("status writes queued for %s after the done of session %s = %+v, want the set-back %+v among them", tc.key, tc.session, writes, setBack)
			}
			if bodies := closeMessages(rows, tc.key); len(bodies) != 0 {
				t.Fatalf("the close messages of %s after the done of session %s = %q, want none", tc.key, tc.session, bodies)
			}
			if ids := rig.withdrawn(tc.key); len(ids) != 0 {
				t.Fatalf("the withdrawn records of %s after the done of session %s = %v, want none", tc.key, tc.session, ids)
			}
		})
	}
}

func TestAnIssueUnderTheChildRunsOnAfterTheOwningArchitectsDone(t *testing.T) {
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
	rig.write(ownerChild, record.DoneStatus, rootArchitect)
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
			rig.write(ownerChild, tc.status, rootArchitect)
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

func TestTheOwningArchitectsMoveInALingeringTreeIsAPersonsMove(t *testing.T) {
	t.Parallel()
	until := fixedNow.Add(time.Hour)
	for _, status := range []string{record.DoneStatus, "backlog"} {
		t.Run(status, func(t *testing.T) {
			move := func(session string) moveOutcome {
				rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
					root := issues[ownerRoot]
					root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, record.DoneStatus, record.DoneStatus, &until
				})
				rig.write(ownerChild, status, session)
				return rig.outcome()
			}
			person := move("")
			if got := person.issues[ownerChild]; got.Phase != phase.Done || got.Status != status {
				t.Fatalf("%s after a person's %s = phase %s, status %s, want it out of the workflow: the comparison would be of two writes that did nothing", ownerChild, status, got.Phase, got.Status)
			}
			if owner := move(rootArchitect); !reflect.DeepEqual(owner, person) {
				t.Fatalf("the owning architect's %s on %s in a lingering tree left %+v, want what a person's left, %+v", status, ownerChild, owner, person)
			}
		})
	}
}

func TestTheOwningArchitectsMoveOfAChildAPersonClosedAfterItsMergeIsAPersonsMove(t *testing.T) {
	t.Parallel()
	type outcome struct {
		child record.Issue
		check *record.ProductionCheck
		rows  []effect
	}
	move := func(session string) (outcome, []effect) {
		rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
			delete(issues, ownerGrandchild)
			child := issues[ownerChild]
			child.Phase, child.Status, child.DispatchStatus = phase.Merging, "retro", "retro"
		})
		rig.pullRequest(ownerChild, 42, record.PullRequestOpen)
		rig.merge(ownerChild, 42)
		rig.write(ownerChild, record.DoneStatus, "")
		if got, check := issue(t, rig.pool, ownerChild), rig.check(ownerChild); got.Phase != phase.Done || got.Status != record.DoneStatus || check == nil || !check.Open() {
			t.Fatalf("%s after a person's done on it after its merge = phase %s, status %s, check %+v, want it closed at done with its check open: this test proves nothing", ownerChild, got.Phase, got.Status, check)
		}
		before := effects(t, rig.pool)
		rig.write(ownerChild, "backlog", session)
		rows := effects(t, rig.pool)
		check := rig.check(ownerChild)
		lookID := check.LookID
		check.LookID = "<look id>"
		for i, row := range rows {
			if start, ok := row.payload.(record.SuperviseRequest); ok && start.LookID == lookID {
				start.LookID, start.Task = "<look id>", strings.ReplaceAll(start.Task, lookID, "<look id>")
				rows[i].payload = start
			}
		}
		return outcome{child: withoutMovement(issue(t, rig.pool, ownerChild)), check: check, rows: rows}, rows[len(before):]
	}
	person, added := move("")
	suspended := rolesOf(rowsFor(added, ownerChild), "suspend")
	if len(suspended) == 0 || slices.Contains(suspended, claim.RoleTester) || len(payloadsOf[record.IssueSuspend](rowsFor(added, ownerChild))) != 0 ||
		person.check == nil || !person.check.Open() {
		t.Fatalf("the rows a person's backlog on %s added = %#v, with its check %+v, want the other claims suspended, the tester's claim and the pod kept and the check open: the comparison would be of two writes that did nothing",
			ownerChild, added, person.check)
	}
	if owner, _ := move(rootArchitect); !reflect.DeepEqual(owner, person) {
		t.Fatalf("the owning architect's backlog on %s, which a person closed after its merge before its checks closed it, left %+v, want what a person's left, %+v", ownerChild, owner, person)
	}
}
