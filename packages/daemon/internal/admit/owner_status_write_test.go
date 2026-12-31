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

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	// stopLog is what this rig knows of each issue's own Dispatch event log beyond its record: the
	// issue.stopped notices Dispatch writes there (writeNotice).
	stopLog map[string]*issueLog
	// todoMoves is each issue's newest move back to todo in its own Dispatch event log, from the
	// events this rig delivered: what the issue reconcile's read of that log proves.
	todoMoves map[string]int64
}

// issueLog is the part of one issue's own Dispatch event log that its record does not show: the
// issue.stopped notices Dispatch wrote there, and the newest sequence they took.
type issueLog struct {
	notices []intake.StopReached
	head    int64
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
	return r.writeAt(key, status, session, r.nextSeq(key))
}

// nextSeq is the sequence of key's next event in its own Dispatch event log: after the record's
// cursor, and after each notice Dispatch wrote there.
func (r *ownerRig) nextSeq(key string) int64 {
	r.t.Helper()
	seq := issue(r.t, r.pool, key).LastDispatchSeq
	if log := r.stopLog[key]; log != nil {
		seq = max(seq, log.head)
	}
	return seq + 1
}

// writeNotice is Dispatch's issue.stopped notice of by's stop (by's own event at bySeq) in key's own
// log. Dispatch writes one such event for each stop and open descendant, at that descendant's next
// sequence, in the commit of the stop (dispatch core queueDescendantStops). It answers the notice.
func (r *ownerRig) writeNotice(key, by string, bySeq int64) intake.StopReached {
	r.t.Helper()
	if log := r.stopLog[key]; log != nil {
		for _, notice := range log.notices {
			if notice.By == by && notice.BySeq == bySeq {
				return notice
			}
		}
	}
	notice := intake.StopReached{Issue: key, By: by, Cause: record.StopBacklog, BySeq: bySeq, Seq: r.nextSeq(key)}
	r.logged(notice)
	return notice
}

func (r *ownerRig) logged(notice intake.StopReached) {
	if r.stopLog == nil {
		r.stopLog = map[string]*issueLog{}
	}
	log := r.stopLog[notice.Issue]
	if log == nil {
		log = &issueLog{}
		r.stopLog[notice.Issue] = log
	}
	if !slices.Contains(log.notices, notice) {
		log.notices = append(log.notices, notice)
	}
	log.head = max(log.head, notice.Seq)
}

// deliverNotice applies Dispatch's notice of by's stop in key's own log (writeNotice), as the issue
// worker applies it (noticeAsTheIssueWorker). It answers the notice.
func (r *ownerRig) deliverNotice(key, by string, bySeq int64) intake.StopReached {
	r.t.Helper()
	notice := r.writeNotice(key, by, bySeq)
	r.noticeAsTheIssueWorker(key, by, bySeq, notice.Seq)
	return notice
}

// noticeAsTheIssueWorker applies Dispatch's issue.stopped notice of by's stop on key, carrying
// by's own event sequence bySeq and the notice's own sequence seq in key's log, as the issue
// worker applies it (daemon applyStopNotice): the workflow takes the stop, and the notice's
// sequence then orders the hold against key's todos (issueWorkerHold).
func (r *ownerRig) noticeAsTheIssueWorker(key, by string, bySeq, seq int64) {
	r.t.Helper()
	notice := intake.StopReached{Issue: key, By: by, Cause: record.StopBacklog, BySeq: bySeq, Seq: seq}
	r.logged(notice)
	if result, err := applyRankedFact(r.t, r.t.Context(), r.pool, "dispatch", fmt.Sprintf("notice-%s-%s-%d-%d", key, by, bySeq, seq),
		notice, r.engine, r.admission, issueWorkerHold{}); err != nil || result.Refusal != nil {
		r.t.Fatalf("deliver Dispatch's notice of the stop of %s on %s: refusal %+v, error %v", by, key, result.Refusal, err)
	}
}

// issueWorkerHold is the issue worker's write after the workflow takes a stop notice (daemon
// applyStopNotice): the notice's own sequence becomes the event that holds the issue
// (record HoldStopSeq), so a todo older than the notice leaves the hold.
type issueWorkerHold struct{}

func (issueWorkerHold) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	stop, ok := fact.(intake.StopReached)
	if !ok || stop.Seq <= 0 {
		return intake.Result{}, nil
	}
	records := record.NewStore()
	held, err := records.Issue(ctx, tx, stop.Issue)
	if err != nil || held == nil {
		return intake.Result{}, err
	}
	by := stop.By
	if held.StoppedBy != stop.By {
		if held.StoppedBy == "" || held.StopSeq == 0 {
			return intake.Result{}, nil
		}
		by = held.StoppedBy
	}
	_, err = records.HoldStopSeq(ctx, tx, stop.Issue, by, stop.Seq)
	return intake.Result{}, err
}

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

// applyEvent delivers fact as the daemon's issue worker hands a Dispatch event to the workflow
// (daemon applyLifecycleEventShown). A status of a root that began work carries the read of its
// event log since its record, which found no close (recoverVerifiedCloseBeforeTaskStop,
// recoverTaskRootReopen); the workflow waits for that read otherwise
// (workflow.TaskRootStatusWaitsForHistory). The worker's custody write goes first in the same
// transaction (daemon applyTaskLifecycle, issueWorkerCustody). What the worker and Dispatch write
// with a stop follows (afterStop).
func (r *ownerRig) applyEvent(eventID string, fact intake.DispatchIssue) {
	r.t.Helper()
	if recorded := maybeIssue(r.t, r.pool, fact.Key); recorded != nil && fact.TaskRootHistory == nil && recorded.TaskRootNeedsHistory(fact.Seq) {
		fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: recorded.LastDispatchSeq, Through: fact.Seq}
	}
	before := r.stopSources()
	if move := fact.TodoMove(); fact.Status == "todo" && move > 0 {
		if r.todoMoves == nil {
			r.todoMoves = map[string]int64{}
		}
		r.todoMoves[fact.Key] = max(r.todoMoves[fact.Key], move)
	} else if fact.Status != "todo" && (fact.StatusChanged || fact.StatusMoveSeq > 0) {
		delete(r.todoMoves, fact.Key)
	}
	handlers := []intake.Handler{issueWorkerCustody{log: r.stopLog}}
	if r.mirrored {
		handlers = append(handlers, blockers.NewMirror(record.NewStore(), testProject))
	}
	if _, err := applyRankedFact(r.t, context.Background(), r.pool, "dispatch", eventID, fact, append(handlers, r.engine, r.admission)...); err != nil {
		r.t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
	r.afterStop(fact, before)
}

// stopSource is an issue's stop source and the sequence in its own log of the event that holds it.
type stopSource struct {
	by  string
	seq int64
}

func (r *ownerRig) stopSources() map[string]stopSource {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select key, stopped_by, stop_seq from issues where project = $1`, testProject)
	if err != nil {
		r.t.Fatalf("read the stop sources: %v", err)
	}
	defer rows.Close()
	sources := map[string]stopSource{}
	for rows.Next() {
		var key string
		var source stopSource
		if err := rows.Scan(&key, &source.by, &source.seq); err != nil {
			r.t.Fatalf("read a stop source: %v", err)
		}
		sources[key] = source
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the stop sources: %v", err)
	}
	return sources
}

// afterStop writes what goes with a stop that fact's apply made. The issue worker records the
// sequence of the issue's own stop event as the event that holds it (daemon applyTaskLifecycle,
// HoldStopSeq in the stop's own transaction; this rig writes it right after the apply). Dispatch
// writes its issue.stopped notice of the stop into the own log of each descendant the walk marked
// (writeNotice); the issue worker applies it later, or reads it from that log first (existingHold).
func (r *ownerRig) afterStop(fact intake.DispatchIssue, before map[string]stopSource) {
	r.t.Helper()
	after := r.stopSources()
	own := after[fact.Key]
	if fact.Seq > 0 && own.by == fact.Key && own.seq < fact.Seq &&
		(before[fact.Key].by != fact.Key || fact.StatusChanged && dispatch.Parked(fact.Status)) {
		inTx(r.t, r.pool, func(tx pgx.Tx) {
			if _, err := record.NewStore().HoldStopSeq(r.t.Context(), tx, fact.Key, fact.Key, fact.Seq); err != nil {
				r.t.Fatalf("record the own stop of %s at %d: %v", fact.Key, fact.Seq, err)
			}
		})
	}
	for _, key := range slices.Sorted(maps.Keys(after)) {
		if key != fact.Key && after[key].by == fact.Key && after[key].seq == 0 && before[key].by != fact.Key {
			r.writeNotice(key, fact.Key, fact.Seq)
		}
	}
}

// rereadAsTheIssueReconcile delivers the listing of key that the issue reconcile builds when the
// workflow leaves key to it (admit rereadStrandedChildren, workflow RereadOnCommit): the issue as
// recorded, with the move back to todo its Dispatch event log proves (daemon listingProof).
func (r *ownerRig) rereadAsTheIssueReconcile(key string) {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	reconcileListed(r.t, r.pool, r.admission, []intake.DispatchIssue{provenListing(dispatch.IssueSummary{Key: key, ResolvedRepo: recorded.Repo,
		Title: recorded.Title, Status: recorded.DispatchStatus, Parent: recorded.Parent, Rank: recorded.Rank, HandedOver: recorded.HandedOver,
		LastSeq: recorded.LastDispatchSeq}, r.todoMoves[key])}, 1, 1, true)
}

// issueWorkerCustody is the issue worker's custody write ahead of the workflow (daemon
// applyTaskLifecycle): an authorized move of a stopped issue back to todo clears the stop
// (workflow.TodoMoveClearsStop, record ResumeStopped) when the todo is later than the event that
// holds the issue (record.Issue.TodoClearsHold). Where the record names no such event (StopSeq 0),
// the worker first proves it from the issue's own log and records it (existingHold); a hold it
// cannot prove stays.
type issueWorkerCustody struct{ log map[string]*issueLog }

func (c issueWorkerCustody) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	move, ok := fact.(intake.DispatchIssue)
	if !ok || move.Status != "todo" {
		return intake.Result{}, nil
	}
	records := record.NewStore()
	stored, err := records.Issue(ctx, tx, move.Key)
	if err != nil || stored == nil || stored.StoppedBy == "" || !workflow.TodoMoveClearsStop(*stored, move) {
		return intake.Result{}, err
	}
	if hold := c.existingHold(*stored); stored.StopSeq == 0 && hold > 0 && hold < move.Seq {
		if _, err := records.HoldStopSeq(ctx, tx, move.Key, stored.StoppedBy, hold); err != nil {
			return intake.Result{}, err
		}
		stored.StopSeq = hold
	}
	if !stored.TodoClearsHold(move.Seq) {
		return intake.Result{}, nil
	}
	_, err = records.ResumeStopped(ctx, tx, move.Key)
	return intake.Result{}, err
}

// existingHold is the sequence in held's own log of the event that holds it, as the issue worker
// reads it where the record names none (daemon existingHoldOf, holdingStopNotice): the newest
// issue.stopped notice there of the stop that holds it, or of a hidden ancestor where that stop is
// another project's. For the issue's own stop, which afterStop records, the worker falls back to
// the record's cursor; zero proves nothing.
func (c issueWorkerCustody) existingHold(held record.Issue) int64 {
	if held.StoppedBy == held.Key {
		return held.LastDispatchSeq
	}
	var seq int64
	if log := c.log[held.Key]; log != nil {
		for _, notice := range log.notices {
			hidden := notice.By == record.HiddenAncestor && !claim.KeyOfProject(testProject, held.StoppedBy)
			if notice.By == held.StoppedBy || hidden {
				seq = max(seq, notice.Seq)
			}
		}
	}
	return seq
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

func (r *ownerRig) takeMerge(key string, number int) {
	r.t.Helper()
	takeMergeOf(r.t, r.pool, r.engine, key, number, "merge-"+key)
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
		case "child-closed", "child-status":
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
	op, other, kind, releases := record.SuperviseOp("end_session"), record.SuperviseOp("issue_close"), record.NoticeKind("child-status"), 1
	if status == record.DoneStatus {
		op, other, kind, releases = "issue_close", "end_session", "child-closed", 0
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

func (r *ownerRig) assertKept(before record.Issue, status string, fact intake.DispatchIssue) {
	r.t.Helper()
	key := before.Key
	got := issue(r.t, r.pool, key)
	if got.Phase != before.Phase || got.Status != before.Status || got.Generation != before.Generation || got.LingerUntil != nil || got.LastDispatchSeq != fact.Seq {
		r.t.Fatalf("%s after the write of %s = phase %s, status %s, generation %d, linger %v, seq %d: want phase %s, status %s and generation %d kept, no linger, seq %d",
			key, status, got.Phase, got.Status, got.Generation, got.LingerUntil, got.LastDispatchSeq, before.Phase, before.Status, before.Generation, fact.Seq)
	}
	rows := effects(r.t, r.pool)
	if writes := payloadsOf[record.StatusWrite](rowsFor(rows, key)); len(writes) != 0 {
		r.t.Fatalf("status writes queued for %s after the write of %s = %+v, want none: Dispatch's status stands", key, status, writes)
	}
	for _, op := range []record.SuperviseOp{"end_session", "issue_close", "tree_close"} {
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
		{name: "its own claim suspended", state: supervise.StateQueued},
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

func TestAStatusThatMovesTheWorkflowOrTodoFromTheOwningArchitectKeepsTheRun(t *testing.T) {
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
			rig.assertKept(before, status, fact)
		})
	}
}

func assertAPersonsMove(t *testing.T, key, status, session string) {
	t.Helper()
	move := func(by string) moveOutcome {
		rig := seedOwnerTree(t, nil)
		rig.write(key, status, by)
		return rig.outcome()
	}
	person := move("")
	if got := person.issues[key]; got.Phase != phase.Done || got.Status != status {
		t.Fatalf("%s after a person's %s = phase %s, status %s, want it out of the workflow: the comparison would be of two writes that did nothing", key, status, got.Phase, got.Status)
	}
	if written := move(session); !reflect.DeepEqual(written, person) {
		t.Fatalf("session %s's %s on %s left %+v, want what a person's left, %+v", session, status, key, written, person)
	}
}

func TestAWorkersDoneOrBacklogOnAChildIsAPersonsMove(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct{ name, session string }{
		{"the child's own implementer", childImplementer},
		{"a sibling's implementer", siblingImplementer},
		{"the root's implementer", rootImplementer},
	} {
		for _, status := range []string{record.DoneStatus, "backlog"} {
			t.Run(writer.name+" writes "+status, func(t *testing.T) {
				assertAPersonsMove(t, ownerChild, status, writer.session)
			})
		}
	}
}

func TestAChildsOwnArchitectsDoneOrBacklogOnItsOwnIssueIsAPersonsMove(t *testing.T) {
	t.Parallel()
	for _, status := range []string{record.DoneStatus, "backlog"} {
		t.Run(status, func(t *testing.T) {
			assertAPersonsMove(t, ownerChild, status, childArchitect)
		})
	}
}

func TestAnArchitectsDoneOnAnIssueItDoesNotOwnIsAPersonsMove(t *testing.T) {
	t.Parallel()
	for _, target := range []struct{ name, key string }{
		{"its sibling", ownerSibling},
		{"the root", ownerRoot},
		{"an issue under its sibling", ownerNephew},
	} {
		t.Run(target.name, func(t *testing.T) {
			assertAPersonsMove(t, target.key, record.DoneStatus, childArchitect)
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
		for _, op := range []record.SuperviseOp{"end_session", "issue_close", "tree_close"} {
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
		rig.takeMerge(ownerChild, 42)
		rig.moveBy(ownerChild, record.DoneStatus, false, "person")
		if got, check := issue(t, rig.pool, ownerChild), rig.check(ownerChild); got.Phase != phase.Done || got.Status != record.DoneStatus || check == nil || !check.Open() {
			t.Fatalf("%s after a person's done on it after its merge = phase %s, status %s, check %+v, want it closed at done with its check open: this test proves nothing", ownerChild, got.Phase, got.Status, check)
		}
		closedRows := effects(t, rig.pool)
		t.Logf("DIAG session %q: rows after the done: %#v", session, closedRows)
		before := effects(t, rig.pool)
		recorded := issue(t, rig.pool, ownerChild)
		park := intake.DispatchIssue{Key: ownerChild, ResolvedRepo: recorded.Repo, Seq: rig.nextSeq(ownerChild), Type: "issue.updated", Status: "backlog",
			Title: recorded.Title, Rank: recorded.Rank, Parent: deref(recorded.Parent), HandedOver: recorded.HandedOver, StatusChanged: true}
		if session == "" {
			park.PersonActor = "smoke"
		} else {
			park.ActorSession = session
		}
		rig.applyEvent(fmt.Sprintf("%s-%d-backlog-by-%q", ownerChild, park.Seq, session), park)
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
		got := issue(t, rig.pool, ownerChild)
		t.Logf("DIAG session %q: child after park: phase %s status %s dispatch %s seq %d stoppedBy %q; check %+v", session, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, got.StoppedBy, check)
		t.Logf("DIAG session %q: rows the park added: %#v", session, rows[len(before):])
		return outcome{child: withoutMovement(got), check: check, rows: rows}, rows[len(before):]
	}
	person, added := move("")
	if ended := rolesOf(rowsFor(added, ownerChild), "end_session"); !slices.Contains(ended, claim.RoleImplementer) || slices.Contains(ended, claim.RoleTester) ||
		len(payloadsOf[record.IssueSuspend](rowsFor(added, ownerChild))) != 0 {
		t.Errorf("the rows a person's backlog on %s added = %#v, want the implementer's session ended, the tester's claim kept for its running check and no "+
			"release of the pod: the comparison would be of two writes that did nothing", ownerChild, added)
	}
	if owner, _ := move(rootArchitect); !reflect.DeepEqual(owner, person) {
		t.Errorf("the owning architect's backlog on %s, which a person closed after its merge before its checks closed it, left %+v, want what a person's left, %+v", ownerChild, owner, person)
	}
}
