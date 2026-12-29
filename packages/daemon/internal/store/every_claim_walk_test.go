package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

func TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(t *testing.T)
	}{
		{"the slot holders' read gives each claim its own start", holderClaimsReadEachClaimsOwnStart},
		{"the pause's stops ask the stop of the second claim of a role", pauseStopsReachSecondClaim},
		{"the close's suspension waits for the second claim of a role that may still run", issueStopFencesWaitsForSecondClaim},
		{"the tree's cleanup waits for the second claim of a role that may still run", pendingTreeClaimsWaitsForSecondClaim},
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

func holderClaimsReadEachClaimsOwnStart(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	own := rootToken(claim.RoleImplementer)
	second := secondAgentClaimToken(t, claim.RoleImplementer)
	for _, token := range []claim.Token{own, second} {
		if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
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
	if a, ok := by[own]; !ok || a.StartQueuedAt.IsZero() {
		t.Fatalf("the role's own claim read %+v (found %t), want its own start queued: HolderClaims keys a start by claim, not role", a, ok)
	}
	if b, ok := by[second]; !ok || !b.StartQueuedAt.IsZero() {
		t.Fatalf("the second claim read %+v (found %t), want no start: HolderClaims keys a start by claim, not role", b, ok)
	}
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
			put := func(token claim.Token, state supervise.ClaimState) {
				t.Helper()
				if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
					Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: state}); err != nil {
					t.Fatalf("seed the %s claim %s: %v", state, token, err)
				}
			}
			put(own, supervise.StateIdle)
			if tc.ask == nil {
				put(second, supervise.StateIdle)
			} else {
				put(second, supervise.StateQueued)
			}
			pause, asked, err := st.Pause(ctx, PauseRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator},
				Reason: "the model provider is down", At: pausedAt, StopRow: claimNamingPauseStopRow})
			if err != nil {
				t.Fatalf("pause LEGION: %v", err)
			}
			if tc.ask != nil {
				if got := stopsAsked(asked); !slices.Equal(got, []claim.Token{own}) {
					t.Fatalf("the pause's transaction asked %v, want the role's own claim %s alone: the second claim stood queued when it read the claims", got, own)
				}
				put(second, supervise.StateLaunching)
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

func issueStopFencesWaitsForSecondClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, st)
	own, second := rootToken(claim.RoleImplementer), secondAgentClaimToken(t, claim.RoleImplementer)
	for _, c := range []struct {
		token claim.Token
		state supervise.ClaimState
	}{{own, supervise.StateQueued}, {second, supervise.StateWorking}} {
		if _, err := st.PutClaim(ctx, supervise.Claim{Token: c.token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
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
	second.Token, second.State = secondAgentClaimToken(t, claim.RoleImplementer), supervise.StateLaunching
	bound, err := st.AdmitClaim(ctx, own)
	if err != nil {
		t.Fatalf("admit the own claim %s: %v", own.Token, err)
	}
	if _, err := st.AdmitClaim(ctx, second); err != nil {
		t.Fatalf("admit the second claim %s: %v", second.Token, err)
	}
	bound.State = supervise.StateQueued
	if _, err := st.PutClaim(ctx, bound); err != nil {
		t.Fatalf("end the own claim's session %s: %v", own.Token, err)
	}
	lifecycle, reserved, err := st.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || !reserved {
		t.Fatalf("reserve the cleanup of %s = reserved %t, %v", rootIssue, reserved, err)
	}
	releaser := &countingReleaser{}
	err = st.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, releaser)
	if !errors.Is(err, wait.ErrWaiting) || releaser.calls != 0 || !strings.Contains(err.Error(), string(second.Token)+":"+string(supervise.StateLaunching)) {
		t.Fatalf("the cleanup of %s = %v after %d releases; want a wait naming the second claim %s and no release: the cleanup waits for every claim of the tree",
			rootIssue, err, releaser.calls, second.Token)
	}
}
