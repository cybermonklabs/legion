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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The tree the tests of this file run (dispatch://INFRA-3178): a root with two children, each child
// with an architect of its own and one issue under it.
const (
	ownerRoot       = "LEGION-1"
	ownerChild      = "LEGION-2"
	ownerGrandchild = "LEGION-3" // under ownerChild
	ownerSibling    = "LEGION-4"
	ownerNephew     = "LEGION-5" // under ownerSibling
)

// The session of each claims row of that tree. A write in Dispatch names its session, and the
// daemon finds the writer's claim by that session alone.
const (
	rootArchitect      = "ses-root-architect"
	childArchitect     = "ses-child-architect"
	siblingArchitect   = "ses-sibling-architect"
	rootImplementer    = "ses-root-implementer"
	childImplementer   = "ses-child-implementer"
	siblingImplementer = "ses-sibling-implementer"
)

// ownerClaim is one claims row: the claim of role on issue in tree, which session holds in state.
// turn says that the claim's agent is in a turn now.
type ownerClaim struct {
	tree, issue string
	role        claim.Role
	session     string
	state       supervise.ClaimState
	turn        bool
}

// treeClaims is every claim of the tree: the architect of the root, of the child and of the
// sibling, and an implementer on each of those three issues. The root's architect writes a status
// in a turn of its own, and the child's implementer is in a turn too, so a move that ends the
// child ends a turn in progress.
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

// seedSessionClaims inserts each claim as the daemon records it, with the session that the store
// finds a writer by (record.Store.SessionClaimsTree).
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

// ownedMember is a record of the tree: key under parent ("" for the root), in phase at, with
// status, which Dispatch shows too.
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

// ownerRig is the tree these tests run, with the handlers that a Dispatch event goes through.
type ownerRig struct {
	t         *testing.T
	pool      *pgxpool.Pool
	admission *Admission
	engine    *workflow.Engine
	// mirrored applies each event through the blockers mirror first, as the daemon does, for a
	// test whose outcome reads what Dispatch shows of a blocker.
	mirrored bool
}

// seedOwnerTree records the tree with every issue in implementing at in_progress, and the claims of
// treeClaims. Each issue that keeps a slot holds one, under a cap above all of them, so a slot that
// a move gives back starts nothing the test did not seed. The project checks in production with
// the tester. shape changes the records before they are written: it can add a record, or delete
// one.
func seedOwnerTree(t *testing.T, shape func(map[string]*record.Issue)) *ownerRig {
	t.Helper()
	pool := migratedPool(t)
	rig := &ownerRig{t: t, pool: pool, admission: newAdmission(t, 10, slog.New(slog.NewTextHandler(io.Discard, nil))),
		engine: workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester,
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
		if issues[ownerRoot].Left() {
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

// write applies session's write of status on key ("" for a person's write) as the next Dispatch
// event of key, and returns it.
func (r *ownerRig) write(key, status, session string) intake.DispatchIssue {
	r.t.Helper()
	return r.writeAt(key, status, session, issue(r.t, r.pool, key).LastDispatchSeq+1)
}

// writeAt applies session's write of status on key as the Dispatch event at seq. The event carries
// the whole issue, as Dispatch sends one: the record's title, rank and parent, with status.
func (r *ownerRig) writeAt(key, status, session string, seq int64) intake.DispatchIssue {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo, Seq: seq, Type: kind, Status: status,
		Title: recorded.Title, Rank: recorded.Rank, Parent: deref(recorded.Parent), HandedOver: recorded.HandedOver,
		ActorSession: session}
	r.applyEvent(fmt.Sprintf("%s-%d-%s-by-%q", key, seq, status, session), fact)
	return fact
}

// writeJudged is write for an event that says Dispatch judged its writer by its rights on a
// child's status (intake.DispatchIssue.StatusRights).
func (r *ownerRig) writeJudged(key, status, session string) intake.DispatchIssue {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	seq := recorded.LastDispatchSeq + 1
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo, Seq: seq, Type: kind, Status: status,
		Title: recorded.Title, Rank: recorded.Rank, Parent: deref(recorded.Parent), HandedOver: recorded.HandedOver,
		ActorSession: session, StatusRights: true}
	r.applyEvent(fmt.Sprintf("%s-%d-%s-by-%q-judged", key, seq, status, session), fact)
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

// pullRequest records key's pull request number in state.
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

// merge applies GitHub's merge of pull request number at the merge commit "merge-<key>".
func (r *ownerRig) merge(key string, number int) {
	r.t.Helper()
	if result, err := applyRankedFact(r.t, context.Background(), r.pool, "github", fmt.Sprintf("merged-%d", number),
		intake.PullRequestMerged{Repo: "acme/widgets", Number: number, MergeSHA: "merge-" + key}, r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("merge #%d: %+v, %v", number, result.Refusal, err)
	}
}

// check is key's production check, nil for none.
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

// rowsFor is every row of rows that is of key.
func rowsFor(rows []effect, key string) []effect {
	var of []effect
	for _, row := range rows {
		if row.issue == key {
			of = append(of, row)
		}
	}
	return of
}

// payloadsOf is the payload of every row of rows that is a T.
func payloadsOf[T record.OutboxPayload](rows []effect) []T {
	var of []T
	for _, row := range rows {
		if payload, ok := row.payload.(T); ok {
			of = append(of, payload)
		}
	}
	return of
}

// rolesOf is the role of every supervise request of rows whose op is op, in order.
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

// childNotices is every child-closed, child-status and status-reasserted notice of rows: what the
// architects hear of a move of an issue, or of its set-back.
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

// assertLeft holds that key left the workflow at status as a person's move takes it out (the
// workflow's leave): its phase is done and its record holds status, and no status write of the
// daemon's is queued for it. A done closes each of its claims, and any other status suspends each
// of them and releases its Dispatch claim. Either way its pod goes (record.IssueSuspend), and the
// architect above it hears child-closed for a done and child-status for the other three. The
// notice's reason starts with "<key> is <status>". This holds only that first sentence, because
// the notice can name more after it, such as an issue under key that is still in the workflow.
// key is a child, so its leave queues no tree close.
func (r *ownerRig) assertLeft(key, status string) {
	r.t.Helper()
	got, root := issue(r.t, r.pool, key), issue(r.t, r.pool, ownerRoot)
	if got.Phase != phase.Done || got.Status != status {
		r.t.Fatalf("%s after the move to %s = phase %s, status %s: want it out of the workflow at phase done with status %s",
			key, status, got.Phase, got.Status, status)
	}
	rows := rowsFor(effects(r.t, r.pool), key)
	if closes := payloadsOf[record.CloseTree](rows); len(closes) != 0 {
		r.t.Fatalf("tree closes queued for %s after the move to %s = %+v, want none: a child's leave closes no tree", key, status, closes)
	}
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

// assertSetBack holds that the write fact, of status on the root whose record was before, is set
// back: the record keeps its phase, its status and its run, it records the event's sequence, and
// one status write of the daemon's own status over status is queued for it, at the sequence of the
// write it undoes. Nothing ends: no claim of the tree is stopped, no pod goes, and no architect is
// told, since the writer holds a claim in the tree.
func (r *ownerRig) assertSetBack(before record.Issue, status string, fact intake.DispatchIssue) {
	r.t.Helper()
	key := before.Key
	got := issue(r.t, r.pool, key)
	if got.Phase != before.Phase || got.Status != before.Status || got.Generation != before.Generation || got.LastDispatchSeq != fact.Seq {
		r.t.Fatalf("%s after the write of %s = phase %s, status %s, generation %d, seq %d: want phase %s, status %s and generation %d kept, seq %d",
			key, status, got.Phase, got.Status, got.Generation, got.LastDispatchSeq, before.Phase, before.Status, before.Generation, fact.Seq)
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
	if closes := payloadsOf[record.CloseTree](rows); len(closes) != 0 {
		r.t.Fatalf("tree closes after the write of %s on %s = %+v, want none", status, key, closes)
	}
	if releases := payloadsOf[record.ClaimRelease](rows); len(releases) != 0 {
		r.t.Fatalf("Dispatch claim releases after the write of %s on %s = %d, want none", status, key, len(releases))
	}
	if notices := childNotices(rows); len(notices) != 0 {
		r.t.Fatalf("notices after the write of %s on %s = %+v, want none", status, key, notices)
	}
}

// A session's status write on a child whose event says Dispatch judged its writer (status_rights)
// is a person's move, whoever wrote it: Dispatch refuses every write on a child its writer has no
// right to (R35, design row 14), so the daemon reads no claim of the writer, and the child leaves
// the workflow at the status as a person's move takes it out. So does the project controller's
// write, which Dispatch takes where it judges. Any other session's write whose event carries no
// such word, from a Dispatch that does not judge the project's child writes, is set back as on a
// root (workflow's childWriteTaken): the record keeps its phase and status, and the daemon queues
// its own status over the write.
func TestASessionsStatusWriteOnAChildIsSetBackUnlessDispatchOrTheControllerTakesIt(t *testing.T) {
	t.Parallel()
	const controller = "ses-controller"
	for _, tc := range []struct {
		name, key, status, session string
	}{
		{"the root's architect writes done", ownerChild, record.DoneStatus, rootArchitect},
		{"the root's architect writes backlog", ownerChild, "backlog", rootArchitect},
		{"the root's architect writes icebox", ownerChild, "icebox", rootArchitect},
		{"the root's architect writes triage", ownerChild, "triage", rootArchitect},
		{"the child's own architect writes done", ownerChild, record.DoneStatus, childArchitect},
		{"the child's implementer writes backlog", ownerChild, "backlog", childImplementer},
		{"a sibling's implementer writes done", ownerChild, record.DoneStatus, siblingImplementer},
		{"a sub-architect writes done on an issue under its own", ownerGrandchild, record.DoneStatus, childArchitect},
		{"the root's architect writes done on a grandchild", ownerGrandchild, record.DoneStatus, rootArchitect},
	} {
		t.Run(tc.name+", Dispatch not judging it", func(t *testing.T) {
			rig := seedOwnerTree(t, nil)
			before := issue(t, rig.pool, tc.key)
			fact := rig.write(tc.key, tc.status, tc.session)
			rig.assertSetBack(before, tc.status, fact)
		})
		t.Run(tc.name+", which Dispatch judged", func(t *testing.T) {
			rig := seedOwnerTree(t, nil)
			rig.writeJudged(tc.key, tc.status, tc.session)
			rig.assertLeft(tc.key, tc.status)
		})
	}
	for _, status := range []string{record.DoneStatus, "backlog"} {
		t.Run("the controller writes "+status, func(t *testing.T) {
			rig := seedOwnerTree(t, nil)
			if _, err := rig.pool.Exec(context.Background(), `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at)
				values ('legion', 'x', 1, $1, 'x', now())`, controller); err != nil {
				t.Fatal(err)
			}
			rig.write(ownerChild, status, controller)
			rig.assertLeft(ownerChild, status)
		})
	}
}

// A session's write on a root is still set back (workflow's sessionStatusWrite): Dispatch judges no
// root, and a root leaves the workflow only by its own architect's sign-off or close_root. So a
// sub-architect's done on the root of its tree changes nothing.
func TestASubArchitectsDoneOnTheRootIsSetBack(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	before := issue(t, rig.pool, ownerRoot)
	fact := rig.write(ownerRoot, record.DoneStatus, childArchitect)
	rig.assertSetBack(before, record.DoneStatus, fact)
}

// A person's move of a child ends the child alone. Each recorded issue under it stays as it is:
// the one still in the workflow runs on, with its claims, its pod and its slot, and the ones
// already out of the workflow stay out. The notice to the architect above names each one that is
// not done, with its status.
func TestAnIssueUnderTheChildRunsOnAfterAPersonsDone(t *testing.T) {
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
	rig.write(ownerChild, record.DoneStatus, "")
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

// An issue blocked_by the child waits on it as Dispatch shows it. A person's done finishes the
// child, so a root that waits on nothing else is admitted on that event. A backlog does not finish
// it, so that root waits on.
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
			rig.write(ownerChild, tc.status, "")
			rig.assertLeft(ownerChild, tc.status)
			slotted := slices.ContainsFunc(slots(t, rig.pool), func(slot record.Slot) bool { return slot.Issue == dependent })
			waiting := slices.Contains(waitingLine(t, rig.pool, testProject, nil), dependent)
			if slotted != tc.starts || waiting == tc.starts {
				t.Fatalf("%s, blocked by %s, after its %s: slotted %t, waiting %t, want slotted %t", dependent, ownerChild, tc.status, slotted, waiting, tc.starts)
			}
		})
	}
}

// A tree's root left the workflow at done while its architect's turn still runs. A person's done or
// backlog on a child there stands: it takes the child out of the workflow, and the daemon writes
// nothing back over it.
func TestAPersonsMoveOfAChildInAClosedTreeStands(t *testing.T) {
	t.Parallel()
	closed := func(issues map[string]*record.Issue) {
		root := issues[ownerRoot]
		root.Phase, root.Status, root.DispatchStatus = phase.Done, record.DoneStatus, record.DoneStatus
	}
	for _, status := range []string{record.DoneStatus, "backlog"} {
		t.Run(status, func(t *testing.T) {
			rig := seedOwnerTree(t, closed)
			rig.write(ownerChild, status, "")
			if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.Status != status {
				t.Fatalf("%s after a person's %s in a closed tree = phase %s, status %s, want it out of the workflow at %s", ownerChild, status, got.Phase, got.Status, status)
			}
			if writes := payloadsOf[record.StatusWrite](rowsFor(effects(t, rig.pool), ownerChild)); len(writes) != 0 {
				t.Fatalf("status writes queued for %s after a person's %s in a closed tree = %+v, want none: the move stands", ownerChild, status, writes)
			}
		})
	}
}

// A person's done on a merged child that waits in verifying closes it before its checks close it,
// with its production check open (workflow's personClosedPast, then its leave). A person's backlog
// on it afterwards stands: the other claims of the child are suspended, while the checking role's
// claim and the pod stay and the check runs on, since a park of a merged closed child keeps a
// running check (workflow's leave).
func TestAPersonsBacklogOfAChildAPersonClosedAfterItsMergeKeepsItsCheck(t *testing.T) {
	t.Parallel()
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

	before := len(effects(t, rig.pool))
	rig.write(ownerChild, "backlog", "")
	added := rowsFor(effects(t, rig.pool)[before:], ownerChild)
	if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Done || got.Status != "backlog" {
		t.Fatalf("%s after a person's backlog = phase %s, status %s, want done at backlog", ownerChild, got.Phase, got.Status)
	}
	suspended := rolesOf(added, "suspend")
	if check := rig.check(ownerChild); len(suspended) == 0 || slices.Contains(suspended, claim.RoleTester) ||
		len(payloadsOf[record.IssueSuspend](added)) != 0 || check == nil || !check.Open() {
		t.Fatalf("the rows a person's backlog on %s added = %#v, with its check %+v, want the other claims suspended, the tester's claim and the pod kept and the check open",
			ownerChild, added, check)
	}
}

// The managing architect sets its own child todo in Dispatch, which takes it only from triage,
// before the child starts and while no person or controller parked it (R35, design row 14). On a
// child a person took back to triage, the daemon takes that todo as it takes a person's: the child
// enters the tree again, and nothing is set back.
func TestTheManagingArchitectsTodoOnAChildAPersonTookBackToTriageEntersTheTree(t *testing.T) {
	t.Parallel()
	entered := func(session string) record.Issue {
		t.Helper()
		rig := seedOwnerTree(t, func(issues map[string]*record.Issue) { delete(issues, ownerGrandchild) })
		rig.write(ownerChild, "triage", "")
		rig.assertLeft(ownerChild, "triage")
		before := len(effects(t, rig.pool))
		rig.write(ownerChild, "todo", session)
		for _, write := range payloadsOf[record.StatusWrite](rowsFor(effects(t, rig.pool)[before:], ownerChild)) {
			if write.Kind == record.ReassertStatusRow {
				t.Errorf("the todo of session %q on %s queued the set-back %+v, want none", session, ownerChild, write)
			}
		}
		return issue(t, rig.pool, ownerChild)
	}
	person := entered("")
	if person.Left() || person.Generation != 2 {
		t.Fatalf("%s after a person's todo = phase %s, status %s, generation %d, want it in the tree again at generation 2",
			ownerChild, person.Phase, person.Status, person.Generation)
	}
	if architect := entered(rootArchitect); architect.Phase != person.Phase || architect.Status != person.Status ||
		architect.Generation != person.Generation {
		t.Fatalf("%s after its architect's todo = phase %s, status %s, generation %d; want it where a person's todo puts it: phase %s, status %s, generation %d",
			ownerChild, architect.Phase, architect.Status, architect.Generation, person.Phase, person.Status, person.Generation)
	}
}
