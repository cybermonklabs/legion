package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that a walk this package owns over
// an issue's claims reaches a second claim of one role, not the role's own token alone: two claims
// of one issue can hold one role, a numbered agent `…-implementer-2` beside the
// role's own claim. Each row stores an issue's role's own claim and a second agent's and asserts the
// walk acts on the second claim.
//
// This package's rows are the cancel of a release that did not finish (CancelIssueRelease resumes
// every claim it suspended that is still released, stillReleasedClaims, and tells again the start
// of each wake taken under the release's mark of a claim it keeps released while the project is
// paused or of one another path took over, retellWakesOf), the wake that brings one claim back
// (TakePodWake records a resume naming the claim), the cancel's read of a release row that names
// no claim (unrecordedStops reads it as the role's own token, not every claim of the role), the
// slot holders' read (HolderClaims keys a start and a wake by claim), the finish of a replacement
// that took a pod a pause held (endTakenPodHold retells the start of each wake still coming back,
// read by the start's own claim, startNamesClaim), and a project's pause's stops of its live
// claims (the pause's transaction and the boot's pass read them, liveClaimsOf; the daemon's
// catch-up and the boot's pass ask each stop the pause has not asked, askPauseStopsTx). They are
// also the release's record and the give-up's settle of a release whose record failed, which each
// tell again the start of each wake taken under the release's mark (RecordPodRelease and
// SettleUnrecordedRelease, through retellWakesUnderRelease, which reads each start by the claim it
// names, startNamesClaimIn), and two guards that wait for every claim before the issue's disk or
// the tree goes: a close's wait for each stored claim of its issue that may still run
// (IssueSuspension, through issueStopFences) and the reserved cleanup's wait for each claim of the
// tree that has not retired (CleanupReservedTree, through pendingTreeClaims). A row's control reads
// the claim by role — the role's own token alone where the walk must reach a second claim, or every
// claim of the role where it must leave one alone — under which the walk acts on the wrong set of
// claims. The two guards' reads and the retell's read of the starts are SQL over the claims or the
// starts and resolve no role to a claim, so their control keeps only the role's own token at that
// read (ownTokenSQL, startOwnTokenSQL), under which the read sees no second claim.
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
		{"the pause's stops ask the stop of the second claim of a role", pauseStopsReachSecondClaim},
		{"the cancel retells the start of the second claim's wake", cancelRetellsSecondClaimsWake},
		{"the release's record and the give-up's settle retell the start of the second claim's wake", releaseRecordRetellsSecondClaimsWake},
		{"the close's suspension waits for the second claim of a role that may still run", issueStopFencesWaitsForSecondClaim},
		{"the tree's cleanup waits for the second claim of a role that has not retired", pendingTreeClaimsWaitsForSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

func secondAgentClaimToken(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", rootIssue, claim.NumberedAgentName(role, claim.FirstAgentNumber))
	if err != nil {
		t.Fatalf("second-agent token of %s %s: %v", rootIssue, role, err)
	}
	return token
}

func releasedClaimOf(t *testing.T, st *Store, token claim.Token, role claim.Role) {
	t.Helper()
	if err := st.PutClaim(context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: role, TreeEpoch: 1, Generation: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased}); err != nil {
		t.Fatalf("seed the released claim %s: %v", token, err)
	}
}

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

func queueNoClaimReleaseRow(t *testing.T, st *Store, id int64) {
	t.Helper()
	if _, err := st.Pool().Exec(context.Background(), `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
		values ($1, 'supervise', $2, '{"op":"release","tree":"LEGION-208","role":"implementer","generation":1}', 0, now(), '')`,
		id, rootIssue); err != nil {
		t.Fatalf("queue the release row of %s: %v", rootIssue, err)
	}
}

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

func claimNamingPauseStopRow(pause Pause, stop PauseStopClaim) (PauseRow, error) {
	project, err := claim.ProjectToken(pause.Project)
	if err != nil {
		return PauseRow{}, err
	}
	named, err := record.SuperviseClaimNamed(project, stop.Issue, stop.Role, stop.Claim)
	if err != nil {
		return PauseRow{}, err
	}
	row, err := record.NewOutboxRow(stop.Issue, record.SuperviseRequest{Op: "pause_stop", Tree: stop.Tree, Role: stop.Role, Claim: named,
		Generation: stop.Generation, Pause: pause.ID}, pause.Since)
	if err != nil {
		return PauseRow{}, err
	}
	return PauseRow{Issue: row.Issue, Kind: string(row.Kind), Payload: row.Payload}, nil
}

func pauseStopNamesClaim(t *testing.T, st *Store, pause int64, want claim.Token) bool {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), `select issue, payload from outbox
		where kind = 'supervise' and payload->>'op' = 'pause_stop' and (payload->>'pause')::bigint = $1`, pause)
	if err != nil {
		t.Fatalf("read the pause_stop rows of pause %d: %v", pause, err)
	}
	defer rows.Close()
	var found bool
	for rows.Next() {
		var issue string
		var payload []byte
		if err := rows.Scan(&issue, &payload); err != nil {
			t.Fatalf("scan a pause_stop row of pause %d: %v", pause, err)
		}
		var req record.SuperviseRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			t.Fatalf("decode a pause_stop row of pause %d: %v", pause, err)
		}
		if token, err := req.ClaimOf("legion", req.ClaimIssue(issue)); err == nil && token == want {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the pause_stop rows of pause %d: %v", pause, err)
	}
	return found
}

func pauseStopsReachSecondClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ask  func(ctx context.Context, st *Store, pause Pause, stops []PauseStopClaim) ([]PauseStopClaim, error)
	}{
		{name: "the pause's transaction"},
		{name: "the catch-up", ask: func(ctx context.Context, st *Store, pause Pause, stops []PauseStopClaim) ([]PauseStopClaim, error) {
			return st.AskPauseStops(ctx, pause.ID, stops, pausedAt.Add(time.Second), claimNamingPauseStopRow)
		}},
		{name: "the boot's pass", ask: func(ctx context.Context, st *Store, pause Pause, _ []PauseStopClaim) ([]PauseStopClaim, error) {
			return st.AskLivePauseStops(ctx, pause.ID, pausedAt.Add(time.Second), claimNamingPauseStopRow)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			own, second := rootToken(claim.RoleImplementer), secondAgentClaimToken(t, claim.RoleImplementer)
			put := func(token claim.Token, state supervise.ClaimState, by supervise.SuspendSource) {
				t.Helper()
				if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
					Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: state, SuspendedBy: by}); err != nil {
					t.Fatalf("seed the %s claim %s: %v", state, token, err)
				}
			}
			put(own, supervise.StateIdle, "")
			if tc.ask == nil {
				put(second, supervise.StateIdle, "")
			} else {
				put(second, supervise.StateSuspended, supervise.SuspendedByDaemon)
			}
			pause, asked, err := st.Pause(ctx, PauseRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator},
				Reason: "the model provider is down", At: pausedAt, StopRow: claimNamingPauseStopRow})
			if err != nil {
				t.Fatalf("pause LEGION: %v", err)
			}
			if tc.ask != nil {
				if got := stopsAsked(asked); !slices.Equal(got, []claim.Token{own}) {
					t.Fatalf("the pause's transaction asked %v, want the role's own claim %s alone: the second claim stood suspended when it read the claims", got, own)
				}
				put(second, supervise.StateLaunching, "")
				stops := []PauseStopClaim{
					{Claim: own, Tree: rootIssue, Issue: rootIssue, Role: claim.RoleImplementer, Generation: 1},
					{Claim: second, Tree: rootIssue, Issue: rootIssue, Role: claim.RoleImplementer, Generation: 1},
				}
				if asked, err = tc.ask(ctx, st, pause, stops); err != nil {
					t.Fatalf("%s: %v", tc.name, err)
				}
			}
			if !slices.Contains(stopsAsked(asked), second) {
				t.Fatalf("%s asked the stops %v, want the second claim %s's among them: the pause must ask the stop of every live claim of the role",
					tc.name, stopsAsked(asked), second)
			}
			if !pauseStopNamesClaim(t, st, pause.ID, second) {
				t.Fatalf("no pause_stop row of pause %d names the second claim %s: the stop %s asked must name the claim it stops", pause.ID, second, tc.name)
			}
			if tc.ask != nil && slices.Contains(stopsAsked(asked), own) {
				t.Fatalf("%s asked the stops %v, the role's own claim %s's again: the pause's transaction asked it already", tc.name, stopsAsked(asked), own)
			}
			if n := pauseCount(t, st, `select count(*) from project_pause_stops where pause_id = $1 and claim = $2`, pause.ID, string(own)); n != 1 {
				t.Fatalf("pause %d holds %d stops of the role's own claim %s, want the one its transaction asked", pause.ID, n, own)
			}
		})
	}
}

func releaseTwoClaimsOfTheImplementer(t *testing.T, st *Store, second claim.Token) {
	t.Helper()
	ctx := context.Background()
	own := rootToken(claim.RoleImplementer)
	for _, token := range []claim.Token{own, second} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}); err != nil {
			t.Fatalf("seed the idle claim %s: %v", token, err)
		}
	}
	marked, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(pods.IdleView) (IdleReleaseMark, error) {
		return IdleReleaseMark{Generation: 1, Role: claim.RoleImplementer, Rows: []IdleReleaseRow{
			{Kind: "issue_bundle", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"implementer"}`)},
			{Kind: "supervise", Payload: []byte(`{"op":"release","tree":"LEGION-208","role":"implementer","generation":1}`), Boundary: true},
			{Kind: "supervise", Payload: []byte(fmt.Sprintf(`{"op":"release","tree":"LEGION-208","role":"implementer","generation":1,"claim":%q}`, second))},
			{Kind: "issue_release", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`)},
		}}, nil
	}, nil)
	if err != nil || !marked {
		t.Fatalf("ReleaseIdleIssue = %t, %v; want the release marked", marked, err)
	}
	for _, token := range []claim.Token{own, second} {
		named := string(token)
		if token == own {
			named = ""
		}
		var row int64
		if err := st.Pool().QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'release' and coalesce(payload->>'claim', '') = $2`, rootIssue, named).Scan(&row); err != nil {
			t.Fatalf("read the stop of %s: %v", token, err)
		}
		releasedClaimOf(t, st, token, claim.RoleImplementer)
		if err := st.ReleaseSuspendedClaim(ctx, "legion", rootIssue, token, row); err != nil {
			t.Fatalf("record the suspension of %s: %v", token, err)
		}
		if _, err := st.Pool().Exec(ctx, `delete from outbox where id = $1`, row); err != nil {
			t.Fatalf("finish the stop of %s: %v", token, err)
		}
	}
	if _, err := st.Pool().Exec(ctx, `delete from outbox where issue = $1 and kind = 'issue_bundle'`, rootIssue); err != nil {
		t.Fatalf("finish the release's workspace check: %v", err)
	}
}

func cancelRetellsSecondClaimsWake(t *testing.T) {
	t.Parallel()
	retold := func(kind, detail, task string) string {
		return "the cancelled release's " + kind + " wake of " + detail + ": " + task
	}
	for _, tc := range []struct {
		name   string
		paused bool
	}{
		{name: "a paused cancel retells the wake it keeps", paused: true},
		{name: "a cancel retells the wake of a claim another path took over"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			own := rootToken(claim.RoleImplementer)
			second := secondAgentClaimToken(t, claim.RoleImplementer)
			releaseTwoClaimsOfTheImplementer(t, st, second)
			const ownTask, secondTask = "the own claim's wake task", "the second claim's wake task"
			queueClaimWakeStart(t, st, "", ownTask)
			queueClaimWakeStart(t, st, second, secondTask)
			if _, err := st.Pool().Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at)
				values (0, 'legion', $1, 'implementer', $2, 'checks', now())`, rootIssue, string(second)); err != nil {
				t.Fatalf("open the resume of the second claim: %v", err)
			}
			var rules ReleaseCancelPause
			var pause Pause
			if tc.paused {
				pause, _ = pauseLegion(t, st, time.Now().UTC())
				rules.WakeTask = retold
			} else {
				for _, token := range []claim.Token{own, second} {
					if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
						Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended,
						SuspendedBy: supervise.SuspendedByOperator}); err != nil {
						t.Fatalf("take the claim %s over as the operator: %v", token, err)
					}
				}
				rules.TakenOverWakeTask = retold
			}
			rules.At = time.Now().UTC()
			cancelled, err := st.CancelIssueRelease(ctx, "legion", rootIssue, keyedResumeRow, record.OutOfWorkflow, rules)
			if err != nil || cancelled.Pause != pause.ID || len(cancelled.Resumed) != 0 {
				t.Fatalf("cancel the release = %+v, %v; want pause %d and no claim resumed", cancelled, err, pause.ID)
			}
			if task, want := wakeStartTaskOf(t, st, second), retold(pods.WakeChecks, "the wake's detail", secondTask); task != want {
				t.Fatalf("the second claim's wake start task = %q, want %q retold: the cancel's retell reaches the second claim, whose wake was taken under the mark", task, want)
			}
			if task := wakeStartTaskOf(t, st, ""); task != ownTask {
				t.Fatalf("the own claim's wake start task = %q, want %q unchanged: no wake of it was taken under the mark, so the retell leaves it; the role join would retell it", task, ownTask)
			}
		})
	}
}

func releaseRecordRetellsSecondClaimsWake(t *testing.T) {
	t.Parallel()
	retold := func(kind, detail, task string) string {
		return "the release's " + kind + " wake of " + detail + ": " + task
	}
	for _, tc := range []struct {
		name string
		end  func(ctx context.Context, st *Store) error
	}{
		{name: "the release's record", end: func(ctx context.Context, st *Store) error {
			_, wrote, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue, Generation: 1,
				Roles: []string{string(claim.RoleImplementer)}, At: time.Now().UTC(), WakeTask: retold})
			if err == nil && !wrote {
				return errors.New("the record wrote no row of the release")
			}
			return err
		}},
		{name: "the give-up's settle of a release whose record failed", end: func(ctx context.Context, st *Store) error {
			recorded, err := st.SettleUnrecordedRelease(ctx, "legion", rootIssue, 0, time.Now().UTC(), retold)
			if err == nil && recorded {
				return errors.New("the settle read a record of the release, so it settled nothing")
			}
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			second := secondAgentClaimToken(t, claim.RoleImplementer)
			releaseTwoClaimsOfTheImplementer(t, st, second)
			const ownTask, secondTask = "the own claim's wake task", "the second claim's wake task"
			queueClaimWakeStart(t, st, "", ownTask)
			queueClaimWakeStart(t, st, second, secondTask)
			if _, err := st.Pool().Exec(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at)
				values (0, 'legion', $1, 'implementer', $2, 'checks', now())`, rootIssue, string(second)); err != nil {
				t.Fatalf("open the resume of the second claim: %v", err)
			}
			if err := tc.end(ctx, st); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if task, want := wakeStartTaskOf(t, st, second), retold(pods.WakeChecks, "the wake's detail", secondTask); task != want {
				t.Fatalf("the second claim's wake start task after %s = %q, want %q retold: the retell reaches the second claim, whose wake was taken under the mark",
					tc.name, task, want)
			}
			if task := wakeStartTaskOf(t, st, ""); task != ownTask {
				t.Fatalf("the own claim's wake start task after %s = %q, want %q unchanged: no wake of it was taken under the mark, so the retell leaves it",
					tc.name, task, ownTask)
			}
		})
	}
}

func issueStopFencesWaitsForSecondClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, st)
	own, second := rootToken(claim.RoleImplementer), secondAgentClaimToken(t, claim.RoleImplementer)
	for _, c := range []struct {
		token claim.Token
		state supervise.ClaimState
	}{{own, supervise.StateSuspended}, {second, supervise.StateWorking}} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: c.token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: c.state}); err != nil {
			t.Fatalf("seed the %s claim %s: %v", c.state, c.token, err)
		}
	}
	act, err := st.IssueSuspension(ctx, "legion", IssueClose{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: 10},
		record.OutOfWorkflow)
	if !errors.Is(err, wait.ErrWaiting) || act || !strings.Contains(err.Error(), string(second)+":") {
		t.Fatalf("the suspension of %s = %t, %v; want a wait naming the second claim %s, which may still run: the close waits for every stored claim of the issue",
			rootIssue, act, err, second)
	}
}

func pendingTreeClaimsWaitsForSecondClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, st)
	own := supervise.Claim{Token: rootToken(claim.RoleImplementer), Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, State: supervise.StateQueued}
	second := own
	second.Token = secondAgentClaimToken(t, claim.RoleImplementer)
	bound, err := st.AdmitClaim(ctx, own)
	if err != nil {
		t.Fatalf("admit the own claim %s: %v", own.Token, err)
	}
	if _, err := st.AdmitClaim(ctx, second); err != nil {
		t.Fatalf("admit the second claim %s: %v", second.Token, err)
	}
	bound.State = supervise.StateRetired
	if err := st.PutClaim(ctx, bound); err != nil {
		t.Fatalf("retire the own claim %s: %v", own.Token, err)
	}
	lifecycle, reserved, err := st.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || !reserved {
		t.Fatalf("reserve the cleanup of %s = reserved %t, %v", rootIssue, reserved, err)
	}
	releaser := &countingReleaser{}
	err = st.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, releaser)
	if !errors.Is(err, wait.ErrWaiting) || releaser.calls != 0 || !strings.Contains(err.Error(), string(second.Token)+":"+string(supervise.StateQueued)) {
		t.Fatalf("the cleanup of %s = %v after %d releases; want a wait naming the second claim %s and no release: the cleanup waits for every claim of the tree",
			rootIssue, err, releaser.calls, second.Token)
	}
}
