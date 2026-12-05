package api

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func neverReconnectedCauses(t *testing.T, body []byte) (string, string) {
	t.Helper()
	var got struct {
		Issues map[string]struct {
			Architect struct {
				Failure struct {
					Cause string `json:"cause"`
				} `json:"failure"`
			} `json:"architect"`
			Workers map[claim.Role]struct {
				Claim struct {
					PendingCause string `json:"pendingCause"`
				} `json:"claim"`
			} `json:"workers"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	i := got.Issues["TAKE-1"]
	return i.Architect.Failure.Cause, i.Workers[claim.RoleImplementer].Claim.PendingCause
}

func TestNeverReconnectedIsServedAsNeverRegisteredBelowItsContract(t *testing.T) {
	state := taskTakeStates(t)[0]
	const podBelow = shapedAnswersContract - 1
	at := entryNumber(taskTakeContract)
	below, lines := stateNarrowed(t, state, statePodAddr+":41000", podClaims(podBelow))
	srv := shapedServer(t, state, podClaims(podBelow), &bytes.Buffer{}, true)
	for _, body := range [][]byte{below, stateStating(t, srv, "192.0.2.1:41000", at-1)} {
		failure, pending := neverReconnectedCauses(t, body)
		if failure != string(supervise.CauseNeverRegistered) || pending != failure || bytes.Contains(body, []byte(supervise.CauseNeverReconnected)) {
			t.Errorf("caller below task-take sees %q and %q, want only never_registered", failure, pending)
		}
	}
	if !slices.ContainsFunc(lines, func(l narrowingLine) bool { return l.Dropped == droppedFailureCause && l.Follows == followsRestore }) {
		t.Errorf("narrowing logs = %+v, want failure cause strip", lines)
	}
	if failure, pending := neverReconnectedCauses(t, stateStating(t, srv, "192.0.2.1:41000", at)); failure != string(supervise.CauseNeverReconnected) || pending != failure {
		t.Errorf("caller at task-take sees %q and %q, want never_reconnected in both", failure, pending)
	}
	i := state.Issues["TAKE-1"]
	if i.Architect.Failure.Cause != supervise.CauseNeverReconnected || i.Workers[claim.RoleImplementer].Claim.PendingCause != supervise.CauseNeverReconnected {
		t.Fatal("shaping mutated the source state")
	}
}
