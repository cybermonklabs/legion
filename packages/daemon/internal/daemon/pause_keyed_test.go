package daemon

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pause"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A pause that stops a claim owing it a launch writes that launch's start naming the claim it
// stopped (record.SuperviseRequest.Claim) where that claim is not its role's own token, so the
// start brings that claim back and no other: here the agent of key a, `…-implementer`, on the
// tester's step. A start naming none reads back as the tester's own token
// (record.SuperviseRequest.ClaimOf). The tester's own claim is held to the same rule, and its
// start names no claim.
func TestAPauseOwesItsLaunchToTheClaimItStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		agent claim.Role
		want  string
	}{
		{name: "a keyed agent on the tester's step", agent: claim.RoleImplementer, want: string(mustClaimToken(t, pauseIssue, claim.RoleImplementer))},
		{name: "the tester's own claim", agent: claim.RoleTester, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPauseRig(t)
			stopped := r.claim(tc.agent, supervise.StateIdle)
			stopped.Role = claim.RoleTester
			if err := r.st.PutClaim(r.ctx, stopped); err != nil {
				t.Fatalf("seed %s on the tester's step: %v", stopped.Token, err)
			}
			held := r.pauseLegion()
			stopped.State, stopped.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
			r.mustStop(stopped, supervise.PauseStop{Pause: held.ID, LaunchOwed: true})

			rows, err := r.pool.Query(r.ctx, `select coalesce(payload->>'claim', '') from outbox
				where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = 'tester' order by id`, pauseIssue)
			if err != nil {
				t.Fatalf("read the tester's starts: %v", err)
			}
			defer rows.Close()
			var named []string
			for rows.Next() {
				var token string
				if err := rows.Scan(&token); err != nil {
					t.Fatal(err)
				}
				named = append(named, token)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if len(named) != 1 || named[0] != tc.want {
				t.Fatalf("the starts the pause owes the tester's step name %q, want one naming %q", named, tc.want)
			}
		})
	}
}

// A pause's stop row names the claim it stops where that claim is not its role's own token
// (pause.StopRow, record.SuperviseClaimNamed): the agent of key a, `…-implementer`, holding the
// tester's role, is named, and the executor stops it (record.SuperviseRequest.ClaimOf). The
// tester's own claim is not named, and its row carries no `claim` key, so with no plan that names a
// key a release before this one reads every stop row.
func TestAPauseStopRowNamesAClaimThatIsNotItsRolesOwn(t *testing.T) {
	t.Parallel()
	held := store.Pause{ID: 7, Project: "LEGION", Reason: "the model provider is down"}
	for _, tc := range []struct {
		name  string
		agent claim.Role
		named bool
	}{
		{name: "a keyed agent holding the tester's role", agent: claim.RoleImplementer, named: true},
		{name: "the tester's own claim", agent: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			token := mustClaimToken(t, pauseIssue, tc.agent)
			row, err := pause.StopRow(held, store.PauseStopClaim{Claim: token, Tree: pauseIssue, Issue: pauseIssue, Role: claim.RoleTester, Generation: 1})
			if err != nil {
				t.Fatalf("the stop row of %s: %v", token, err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(row.Payload, &keys); err != nil {
				t.Fatalf("decode the stop row of %s: %v", token, err)
			}
			if _, has := keys["claim"]; has != tc.named {
				t.Fatalf("the stop row of %s carries a claim key %t, want %t: %s", token, has, tc.named, row.Payload)
			}
			var request record.SuperviseRequest
			if err := json.Unmarshal(row.Payload, &request); err != nil {
				t.Fatalf("decode the stop row of %s: %v", token, err)
			}
			if reads, err := request.ClaimOf("legion", pauseIssue); err != nil || reads != token {
				t.Fatalf("the stop row of %s reads back as %s (%v), want the claim it stops", token, reads, err)
			}
		})
	}
}
