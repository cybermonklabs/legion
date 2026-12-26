package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDatabaseScopedCapturesKeepTransactionSemantics(t *testing.T) {
	t.Parallel()
	var identities struct {
		RunnerPID        int32  `json:"runner_pid"`
		CapturedOID      uint32 `json:"captured_oid"`
		CapturedOtherOID uint32 `json:"captured_other_oid"`
	}
	root := filepath.Join("testdata", "observations", "database-scope")
	data, err := os.ReadFile(filepath.Join(root, "capture.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &identities); err != nil {
		t.Fatal(err)
	}
	read := func(name string) observation {
		t.Helper()
		return readCaptured(t, filepath.Join("database-scope", name))
	}
	backend := func(sample observation) backendState {
		t.Helper()
		var matches []backendState
		for _, row := range sample.Backends {
			if row.PID == identities.RunnerPID {
				matches = append(matches, row)
			}
		}
		if len(matches) != 1 {
			t.Fatalf("captured backend %d occurs %d times: %+v", identities.RunnerPID, len(matches), sample.Backends)
		}
		return matches[0]
	}
	transaction := func(samples ...observation) ([]reducedTransaction, reducedTransaction) {
		t.Helper()
		reduced := reduceTimeline(fixtureObservations(samples), nil, "")
		var matches []reducedTransaction
		for _, row := range reduced {
			if row.PID == identities.RunnerPID {
				matches = append(matches, row)
			}
		}
		if len(matches) != 1 {
			t.Fatalf("captured backend %d has %d transactions: %+v", identities.RunnerPID, len(matches), reduced)
		}
		return matches, matches[0]
	}

	t.Run("waiting_granted_released", func(t *testing.T) {
		waiting, granted, released := read("waiting.txt"), read("granted.txt"), read("released.txt")
		reduced, tx := transaction(released, granted, waiting)
		lock := lockOf(t, reduced, tx.Transaction, identities.CapturedOID, "AccessExclusiveLock")
		var waitStart *time.Time
		for _, row := range waiting.Locks {
			if row.PID == identities.RunnerPID && row.Transaction == tx.Transaction && row.Relation == identities.CapturedOID && row.Mode == "AccessExclusiveLock" && !row.Granted {
				waitStart = row.WaitStart
			}
		}
		if !lock.Granted || lock.WaitStart == nil || waitStart == nil || !lock.WaitStart.Equal(*waitStart) {
			t.Errorf("captured waiting request was not preserved: %+v", lock)
		}
		if !lock.GrantAfter.Equal(waiting.Start) || !lock.GrantBy.Equal(granted.End) || !tx.End.Equal(released.End) || lock.Hold != released.End.Sub(waiting.Start) {
			t.Errorf("captured grant bracket or end changed: transaction %+v, lock %+v", tx, lock)
		}
		if row := backend(released); row.XactStart != nil {
			t.Errorf("released backend is still in a transaction: %+v", row)
		}
		for _, row := range released.Locks {
			if row.PID == identities.RunnerPID {
				t.Errorf("released backend still has lock %+v", row)
			}
		}
	})

	t.Run("aborting_aborted", func(t *testing.T) {
		aborting, aborted := read("aborting.txt"), read("aborted.txt")
		reduced, tx := transaction(aborting, aborted)
		held := lockOf(t, reduced, tx.Transaction, identities.CapturedOtherOID, "ShareLock")
		waited := lockOf(t, reduced, tx.Transaction, identities.CapturedOID, "AccessExclusiveLock")
		if tx.Committed || !tx.End.Equal(aborted.End) || !held.Granted || waited.Granted || waited.WaitStart == nil {
			t.Errorf("aborted transaction did not release its SHARE and cancel its ACCESS EXCLUSIVE wait: %+v %+v %+v", tx, held, waited)
		}
		if row := backend(aborted); row.State != "idle in transaction (aborted)" {
			t.Errorf("aborted backend state: %+v", row)
		}
		for _, row := range aborted.Locks {
			if row.PID == identities.RunnerPID {
				t.Errorf("aborted backend retained lock %+v", row)
			}
		}
		if row := backend(aborting); row.XactStart == nil || !held.GrantAfter.Equal(*row.XactStart) {
			t.Errorf("held lock did not start at the captured transaction: %+v, backend %+v", held, row)
		}
	})

	t.Run("concurrent_index", func(t *testing.T) {
		observed := read("concurrent_index.txt")
		reduced, _ := transaction(observed)
		cat := catalog{byOID: map[uint32]relationInfo{identities.CapturedOID: {OID: identities.CapturedOID, Name: "captured", Kind: "r"}}, byName: map[string]relationInfo{}}
		named := nameTransactions("holder captured", reduced, cat, nil, nil, 0)
		var build, wait bool
		for _, tx := range named {
			for _, lock := range tx.Locks {
				build = build || lock.Relation == "captured" && lock.Mode == "ShareUpdateExclusiveLock" && lock.Granted
				wait = wait || lock.Relation == "" && lock.Object == "virtualxid wait" && !lock.Granted && lock.WaitStart != nil
			}
		}
		if !build || !wait {
			t.Errorf("concurrent build lost its table lock or virtualxid wait: %+v", named)
		}
	})
}
