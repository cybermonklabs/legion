package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that a walk this package owns over
// an issue's claims reaches a second claim of one role, not the role's own token alone: two claims
// of one issue can hold one role (record.WorkerClaim), a numbered agent `…-implementer-2` beside the
// role's own claim. Each row stores an issue's role's own claim and a second agent's and asserts the
// walk acts on the second claim.
//
// This package's rows are the cancel of a release that did not finish (CancelIssueRelease resumes
// every claim it suspended that is still released, stillReleasedClaims), the wake that brings one
// claim back (TakePodWake records a resume naming the claim), the cancel's read of a release row
// that names no claim (unrecordedStops reads it as the role's own token, not every claim of the
// role), the slot holders' read (HolderClaims keys a start and a wake by claim), and the finish of
// a replacement that took a pod a pause held (endTakenPodHold retells the start of each wake still
// coming back, read by the start's own claim, startNamesClaim). A row's
// control reads the claim by role — the role's own token alone where the walk must reach a second
// claim, or every claim of the role where it must leave one alone — under which the walk acts on
// the wrong set of claims.
func TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(t *testing.T)
	}{
		{"the cancel resumes the second claim of a role it suspended", cancelResumesSecondClaim},
		{"the wake names the second claim of a role it brings back", wakeNamesSecondClaim},
		{"the cancel leaves a second claim an earlier release left released", cancelLeavesASecondClaimAnEarlierReleaseLeft},
		{"the slot holders' read gives each claim its own start and wake", holderClaimsReadEachClaimsOwnStartAndWake},
		{"the finish of a replacement reaches the second claim's held wake", endTakenPodHoldReachesSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

// secondAgentClaimToken is the token of a numbered agent of role on the root issue, the role's
// numbered name `<role>-<n>` (claim.NumberedAgentName): a second claim of the role beside its own
// token (record.WorkerClaim).
func secondAgentClaimToken(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", rootIssue, claim.NumberedAgentName(role, claim.FirstAgentNumber))
	if err != nil {
		t.Fatalf("second-agent token of %s %s: %v", rootIssue, role, err)
	}
	return token
}

// releasedClaimOf is one claim of the root issue the daemon's release left suspended as `released`,
// by its token, with its role, the state a cancel and a wake act on.
func releasedClaimOf(t *testing.T, st *Store, token claim.Token, role claim.Role) {
	t.Helper()
	if err := st.PutClaim(context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: role, TreeEpoch: 1, Generation: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased}); err != nil {
		t.Fatalf("seed the released claim %s: %v", token, err)
	}
}

// markReleaseTokens is the mark ReleaseIdleIssue leaves for a release whose stops suspended the
// claims tokens, written by hand so the cancel can be driven on its own: the ids of the release's
// first row, its boundary and its last, and the tokens in its suspended set.
func markReleaseTokens(t *testing.T, st *Store, first, boundary, last int64, tokens ...claim.Token) {
	t.Helper()
	strs := make([]string, 0, len(tokens))
	for _, token := range tokens {
		strs = append(strs, string(token))
	}
	if _, err := st.Pool().Exec(context.Background(), `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ('legion', $1, 1, $2, $3, $4, 0, 'implementer', $5, now())`, rootIssue, first, boundary, last, strs); err != nil {
		t.Fatalf("mark the release of %s: %v", rootIssue, err)
	}
}

// keyedResumeRow builds the resume row a cancel queues for one claim, as the daemon's own builder
// does: a `start` of the claim's role at the generation a start of it serves on the issue as the
// cancel read it (IssueRun.StartOf), naming the claim where it is not its role's own token
// (record.SuperviseClaimNamed), which the executor reads back (record.SuperviseRequest.ClaimOf).
func keyedResumeRow(token claim.Token, role claim.Role, run IssueRun, _ DroppedWake) (IdleReleaseRow, error) {
	named, err := record.SuperviseClaimNamed("legion", rootIssue, role, token)
	if err != nil {
		return IdleReleaseRow{}, err
	}
	payload, err := json.Marshal(record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: role, Claim: named, Generation: run.StartOf(rootIssue, role)})
	if err != nil {
		return IdleReleaseRow{}, err
	}
	return IdleReleaseRow{Kind: "supervise", Payload: payload}, nil
}

// resumeNamesClaim is whether a `start` row queued for the root issue names want, the claim it
// resumes, as the executor reads it (record.SuperviseRequest.ClaimOf).
func resumeNamesClaim(t *testing.T, st *Store, want claim.Token) bool {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), `select payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, rootIssue)
	if err != nil {
		t.Fatalf("read the queued starts of %s: %v", rootIssue, err)
	}
	defer rows.Close()
	var found bool
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a start row of %s: %v", rootIssue, err)
		}
		var req record.SuperviseRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			t.Fatalf("decode a start row of %s: %v", rootIssue, err)
		}
		token, err := req.ClaimOf("legion", rootIssue)
		if err == nil && token == want {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the queued starts of %s: %v", rootIssue, err)
	}
	return found
}

// cancelResumesSecondClaim seeds a release that suspended two claims of the implementer role — the
// role's own and a numbered agent's — both still `released`, and checks that the cancel queues a resume
// naming the second claim (stillReleasedClaims reaches every such claim). A read narrowed to the
// role's own token would name it in no resume, and the second claim would stay released for ever.
func cancelResumesSecondClaim(t *testing.T) {
	t.Parallel()
	const first, boundary, last = 18, 20, 22
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	own := rootToken(claim.RoleImplementer)
	second := secondAgentClaimToken(t, claim.RoleImplementer)
	releasedClaimOf(t, st, own, claim.RoleImplementer)
	releasedClaimOf(t, st, second, claim.RoleImplementer)
	markReleaseTokens(t, st, first, boundary, last, own, second)

	if _, err := st.CancelIssueRelease(ctx, "legion", rootIssue, keyedResumeRow, record.OutOfWorkflow,
		ReleaseCancelPause{At: time.Now()}); err != nil {
		t.Fatalf("cancel the release: %v", err)
	}
	if !resumeNamesClaim(t, st, second) {
		t.Fatalf("no resume of %s names the second claim %s: the cancel must resume every claim its release suspended", rootIssue, second)
	}
}

// wakeNamesSecondClaim seeds two claims of the implementer role left `released` and a recorded
// release, takes a wake of the second claim, and checks that the wake records a resume naming it
// (TakePodWake records the resume for the claim the wake brings back). A take narrowed to the role's
// own token would record the resume under the own claim, and leave the second claim with no resume.
func wakeNamesSecondClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	own := rootToken(claim.RoleImplementer)
	second := secondAgentClaimToken(t, claim.RoleImplementer)
	releasedClaimOf(t, st, own, claim.RoleImplementer)
	releasedClaimOf(t, st, second, claim.RoleImplementer)
	recordRelease(t, st, time.Now().UTC().Add(-time.Hour))

	taken, err := st.TakePodWake(ctx, "legion", rootIssue, second, claim.RoleImplementer, pods.WakeChecks, time.Now().UTC(), 0)
	if err != nil || !taken {
		t.Fatalf("the wake of the second claim = %t, %v; want it taken", taken, err)
	}
	var resumes int
	if err := st.Pool().QueryRow(ctx, `select count(*) from pod_resumes where issue = $1 and claim = $2`,
		rootIssue, string(second)).Scan(&resumes); err != nil {
		t.Fatalf("count the resumes of the second claim: %v", err)
	}
	if resumes != 1 {
		t.Fatalf("resumes naming the second claim %s = %d, want 1: the wake must name the claim it brings back", second, resumes)
	}
}

// queueNoClaimReleaseRow queues the outbox `release` row of a role that names no claim, one stop of
// the role's own claim (record.SuperviseRequest.ClaimOf), with id in the release mark's range so
// unrecordedStops reads it.
func queueNoClaimReleaseRow(t *testing.T, st *Store, id int64) {
	t.Helper()
	if _, err := st.Pool().Exec(context.Background(), `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
		values ($1, 'supervise', $2, '{"op":"release","tree":"LEGION-208","role":"implementer","generation":1}', 0, now(), '')`,
		id, rootIssue); err != nil {
		t.Fatalf("queue the release row of %s: %v", rootIssue, err)
	}
}

// cancelLeavesASecondClaimAnEarlierReleaseLeft seeds a second claim of the implementer role that an
// earlier release left `released`, and a later release whose mark records the role's own claim and
// whose stop row — one stop of the role naming no claim — is still in the outbox. The cancel of the
// later release must queue no resume for the second claim: unrecordedStops reads a release row that
// names no claim as the role's own token, not every claim of the role. The claims join reads the
// second claim too, and the cancel resumes a claim nobody asked for.
func cancelLeavesASecondClaimAnEarlierReleaseLeft(t *testing.T) {
	t.Parallel()
	const first, boundary, last = 18, 20, 22
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	own := rootToken(claim.RoleImplementer)
	second := secondAgentClaimToken(t, claim.RoleImplementer)
	releasedClaimOf(t, st, second, claim.RoleImplementer)
	markReleaseTokens(t, st, first, boundary, last, own)
	queueNoClaimReleaseRow(t, st, boundary)

	if _, err := st.CancelIssueRelease(ctx, "legion", rootIssue, keyedResumeRow, record.OutOfWorkflow,
		ReleaseCancelPause{At: time.Now()}); err != nil {
		t.Fatalf("cancel the release: %v", err)
	}
	if resumeNamesClaim(t, st, second) {
		t.Fatalf("a resume names the second claim %s: the cancel must not resume a claim an earlier release left released; a release row that names no claim is one stop of the role's own claim", second)
	}
}

// holderClaimsReadEachClaimsOwnStartAndWake seeds two claims of the implementer role — the role's
// own and a numbered agent's — on a slot-holding issue, with a start queued for the role's own
// claim (named by no claim, read as the own token) and an open resume of the second claim.
// HolderClaims keys a start and a wake by claim, so the own claim reads its start and no wake and
// the second reads its wake and no start. The role join puts the start and the wake on both, so a
// start queued for one claim is read on the other and a stranded issue could keep its slot.
func holderClaimsReadEachClaimsOwnStartAndWake(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	own := rootToken(claim.RoleImplementer)
	second := secondAgentClaimToken(t, claim.RoleImplementer)
	for _, token := range []claim.Token{own, second} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}); err != nil {
			t.Fatalf("seed claim %s: %v", token, err)
		}
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: rootIssue, AdmittedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("record %s holding a slot: %v", rootIssue, err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, '{"op":"start","tree":"LEGION-208","role":"implementer","generation":1}', 0, now(), '')`, rootIssue); err != nil {
		t.Fatalf("queue the start of %s's own implementer: %v", rootIssue, err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at)
		values (0, 'legion', $1, 'implementer', $2, 'checks', now())`, rootIssue, string(second)); err != nil {
		t.Fatalf("open the resume of the second claim: %v", err)
	}

	var claims []record.HolderClaim
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		claims, err = record.NewStore().HolderClaims(ctx, tx, "legion", "LEGION")
		return err
	}); err != nil {
		t.Fatalf("read the slot holders of %s: %v", rootIssue, err)
	}
	by := map[claim.Token]record.HolderClaim{}
	for _, c := range claims {
		by[c.Token] = c
	}
	if a, ok := by[own]; !ok || a.StartQueuedAt.IsZero() || !a.WakeAt.IsZero() {
		t.Fatalf("the role's own claim read %+v (found %t), want its own start queued and no wake: HolderClaims keys a start and a wake by claim, not role", a, ok)
	}
	if b, ok := by[second]; !ok || b.WakeAt.IsZero() || !b.StartQueuedAt.IsZero() {
		t.Fatalf("the second claim read %+v (found %t), want its own wake and no start: HolderClaims keys a start and a wake by claim, not role", b, ok)
	}
}

// endTakenPodHoldReachesSecondClaim seeds the implementer role's own claim (servingReleasedClaim)
// and, for a numbered agent of the role, a token alone — no claims row, only a queued start of a
// wake (wakeStartRow) and an open pod_resume. The own claim gets a queued start and no open resume.
// The finish of an act that took the issue's held pod (FinishPodReplacement through endTakenPodHold)
// retells the start of each wake still coming back, read by the start's own claim (startNamesClaim
// over the resume's claim): so it retells the second claim's start, whose resume is open, and leaves
// the own claim's, whose is not. The role join — a resume read by the start's role, every claim of
// the role — would retell the own start too, on the second claim's resume.
func endTakenPodHoldReachesSecondClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	servingReleasedClaim(t, st, claim.RoleImplementer)
	second := secondAgentClaimToken(t, claim.RoleImplementer)
	pause, _ := pauseLegion(t, st, pausedAt)
	stopAndHold(t, st, pause, pausedAt.Add(time.Minute))
	endPause(t, st, pause.ID, pausedAt.Add(2*time.Minute))
	// The pause's stop covers pod-a (stopAndHold names no pod), so the record is written over the
	// clean read of every head of its disk, which no stop refuses (RecordPodReplacement's
	// allHeadsClean).
	r := PodReplacement{Operation: "round", Issue: rootIssue, PodUID: "pod-a", Act: runtime.PodAct("pod-a"), Record: []byte(`{}`)}
	if err := st.RecordPodReplacement(ctx, "legion", r, true); err != nil {
		t.Fatalf("record the replacement: %v", err)
	}
	const ownTask, secondTask = "the own claim's wake task", "the second claim's wake task"
	queueClaimWakeStart(t, st, "", ownTask)
	queueClaimWakeStart(t, st, second, secondTask)
	if _, err := st.Pool().Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at)
		values (0, 'legion', $1, 'implementer', $2, 'checks', now())`, rootIssue, string(second)); err != nil {
		t.Fatalf("open the resume of the second claim: %v", err)
	}
	if _, err := st.FinishPodReplacement(ctx, "legion", rootIssue, r.Operation, nil, nil, retellHeldWake); err != nil {
		t.Fatalf("finish the replacement: %v", err)
	}
	if task, want := wakeStartTaskOf(t, st, second), retellHeldWake(pods.WakeChecks, "the wake's detail", secondTask); task != want {
		t.Fatalf("the second claim's wake start task = %q, want %q retold: the finish reaches the second claim, whose resume is open", task, want)
	}
	if task := wakeStartTaskOf(t, st, ""); task != ownTask {
		t.Fatalf("the own claim's wake start task = %q, want %q unchanged: its resume is not open, so the finish leaves it; the role join would retell it", task, ownTask)
	}
}

// queueClaimWakeStart queues the outbox start of a wake of the implementer (wakeStartRow) for the
// root issue, carrying task, and naming token where it is not empty (record.SuperviseRequest.Claim);
// an empty token queues a start that names no claim, the role's own.
func queueClaimWakeStart(t *testing.T, st *Store, token claim.Token, task string) {
	t.Helper()
	if _, err := st.Pool().Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('supervise', $1, jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', $1::text, 'role', 'implementer',
			'generation', 1, 'task', $2::text, 'wakeKind', $3::text, 'wakeDetail', 'the wake''s detail',
			'claim', nullif($4::text, ''))), 0, now(), '', '')`,
		rootIssue, task, pods.WakeChecks, string(token)); err != nil {
		t.Fatalf("queue the wake start of %s naming %q: %v", rootIssue, token, err)
	}
}

// wakeStartTaskOf is the task the queued start of the implementer's wake that names token carries;
// an empty token reads the start that names no claim.
func wakeStartTaskOf(t *testing.T, st *Store, token claim.Token) string {
	t.Helper()
	var task string
	if err := st.Pool().QueryRow(context.Background(), `select payload->>'task' from outbox where issue = $1
		and kind = 'supervise' and payload->>'op' = 'start' and coalesce(payload->>'claim', '') = $2`,
		rootIssue, string(token)).Scan(&task); err != nil {
		t.Fatalf("read the wake start of %s naming %q: %v", rootIssue, token, err)
	}
	return task
}
