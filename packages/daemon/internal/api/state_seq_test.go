package api

import (
	"encoding/json"
	"testing"
)

// The state the fixture builds (populatedState) is the body of a daemon whose snapshot holds the
// project's state events up to 43 (DaemonInfo.StateSeq), counted in the store whose id it names
// (DaemonInfo.StateID), served by the daemon run it names (DaemonInfo.StateRun), so one state
// proves the three keys come off the wire below their contract and stay on it at that contract.

// stateSeqServed is the `daemon.stateSeq` of a state body, and whether the key is on the wire at
// all. The two are read apart because 0 is a sequence the route serves, a project with no state
// event yet, and an absent key is the body served to a caller below the contract: the one must
// never read as the other.
func stateSeqServed(t *testing.T, body []byte) (seq int64, carried bool) {
	t.Helper()
	raw, carried := daemonKeyServed(t, body, "stateSeq")
	if !carried {
		return 0, false
	}
	if err := json.Unmarshal(raw, &seq); err != nil {
		t.Fatalf("decode daemon.stateSeq %s: %v", raw, err)
	}
	return seq, true
}

// daemonKeyServed is the key of a state body's daemon block as it is on the wire, and whether it
// is there at all.
func daemonKeyServed(t *testing.T, body []byte, key string) (json.RawMessage, bool) {
	t.Helper()
	var state struct {
		Daemon map[string]json.RawMessage `json:"daemon"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	raw, carried := state.Daemon[key]
	return raw, carried
}

// A project whose daemon has committed no state event yet is served `stateSeq: 0`, never an
// absent key: the pointer keeps the sequence 0 apart from the body served down, which a reader at
// this contract takes as a daemon that serves no sequence at all.
func TestAStateSeqOfZeroIsServedAtItsContract(t *testing.T) {
	t.Parallel()
	state := populatedState(t)
	state.Daemon.StateSeq = new(int64(0))
	body := stateFrom(t, state, statePodAddr+":41000", podClaims(entryNumber(stateSeqContract)))
	if seq, carried := stateSeqServed(t, body); !carried || seq != 0 {
		t.Fatalf("the state %s carries daemon.stateSeq %d (the key is on the wire = %v), want 0 on the wire", body, seq, carried)
	}
}
