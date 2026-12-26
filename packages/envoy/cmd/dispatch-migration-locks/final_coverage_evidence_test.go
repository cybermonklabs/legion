package main

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func finalCoverageRead(t *testing.T, identity backendIdentity) qualifiedRead {
	t.Helper()
	file, reader := evidenceLedger(t)
	collector := newOwnershipCollector(reader, "run", "child")
	calls := 0
	collector.censusForTest = func(context.Context, *pgx.Conn) (identityCensus, error) {
		calls++
		census := evidenceCensus(identity)
		if calls == 1 {
			census.Start, census.End = at(8), at(9)
		} else {
			census.Start, census.End = at(13), at(14)
		}
		census.Issued, census.Client = census.Start, census.End
		return census, nil
	}
	read, err := collector.read(context.Background(), nil, observerScope{}, nil, 0,
		func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error) {
			appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
			return evidenceObservation(10, identity.PID, "3/19", open(identity.PID, "3/19")), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func TestFinalCoverageRequiresTheSuccessfulChildsTargetVersionAudit(t *testing.T) {
	identity := evidenceIdentity(7, 2000000)
	read := finalCoverageRead(t, identity)
	candidates := finalIdentityCandidates([]qualifiedRead{read}, "run", "child")
	if len(candidates) != 1 {
		t.Fatalf("the independent S1-only read produced %d candidates, want one", len(candidates))
	}
	audit := auditRow{At: at(30), PID: identity.PID, ServerStartMicros: identity.ServerStartMicros, DatabaseOID: identity.DatabaseOID,
		BackendStartMicros: identity.BackendStartMicros, Transaction: "3/20", Version: 23, LockType: "relation"}
	for _, tc := range []struct {
		name   string
		change func(*auditRow)
	}{
		{"missing", nil},
		{"wrong_version", func(row *auditRow) { row.Version++ }},
		{"index_event", func(row *auditRow) { row.LockType = "index target" }},
		{"pool_neighbor", func(row *auditRow) { row.PID++ }},
		{"reused_pid", func(row *auditRow) { row.BackendStartMicros++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := runResult{Options: runOptions{Kind: "proof"}, Reads: []qualifiedRead{read}, Children: []childRun{{Label: "run", Application: "child"}}}
			var rows []auditRow
			if tc.change != nil {
				row := audit
				tc.change(&row)
				rows = []auditRow{row}
			}
			run.completeCoverage(23, rows, candidates, true)
			if len(run.Failures) == 0 || run.Retried || len(run.Children[0].Backends) != 0 {
				t.Fatalf("a candidate without the exact target-version audit supplied completion credit: %+v", run)
			}
		})
	}
	t.Run("exact_commit", func(t *testing.T) {
		run := runResult{Reads: []qualifiedRead{read}, Children: []childRun{{Label: "run", Application: "child"}}}
		if len(run.Children[0].Backends) != 0 || run.Retried {
			t.Fatal("provisional candidate supplied completion credit before the audit join")
		}
		run.completeCoverage(23, []auditRow{audit}, candidates, true)
		if len(run.Failures) != 0 || !run.Retried || !slices.Equal(run.Children[0].Backends, []int32{identity.PID}) {
			t.Fatalf("the exact independent target-version audit did not discharge final identity: %+v", run)
		}
		if len(read.applyingRows()) != 0 || len(sampledApplyingBackends([]qualifiedRead{read})) != 0 || len(sampledApplyingIncarnations([]qualifiedRead{read})) != 0 {
			t.Fatal("the final join promoted the original read into ordinary applying evidence")
		}
	})
}

func TestFinalCoverageKeepsFaultsAndUnusedPoolCandidatesSeparate(t *testing.T) {
	identity := evidenceIdentity(7, 2000000)
	read := finalCoverageRead(t, identity)
	candidates := finalIdentityCandidates([]qualifiedRead{read}, "run", "child")
	audit := []auditRow{{At: at(30), PID: identity.PID, ServerStartMicros: identity.ServerStartMicros, DatabaseOID: identity.DatabaseOID,
		BackendStartMicros: identity.BackendStartMicros, Transaction: "3/20", Version: 23, LockType: "relation"}}
	for _, tc := range []struct {
		name  string
		edit  func(*childRun)
		audit []auditRow
	}{
		{"failed", func(child *childRun) { child.Exit = 1 }, nil},
		{"interrupted", func(child *childRun) { child.Interrupted = "cancelled" }, audit},
		{"observation_fault", func(child *childRun) { child.ObservationError = "publication failed" }, audit},
		{"completion_fault", func(child *childRun) { child.CompletionError = "completion EOF" }, audit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := runResult{Reads: []qualifiedRead{read}, Children: []childRun{{Label: "run", Application: "child"}}}
			tc.edit(&run.Children[0])
			run.completeCoverage(23, tc.audit, candidates, true)
			if run.Retried || len(run.Children[0].Backends) != 0 {
				t.Fatalf("a failed child gained candidate completion credit: %+v", run)
			}
			if tc.name == "failed" {
				if len(run.Failures) != 0 {
					t.Fatalf("an exhausted child gained a version-commit obligation: %+v", run)
				}
			} else if len(run.Failures) == 0 {
				t.Fatalf("a %s child completed without a coverage failure: %+v", tc.name, run)
			}
		})
	}
	t.Run("material_fault_survives", func(t *testing.T) {
		run := runResult{Reads: []qualifiedRead{read}, Children: []childRun{{Label: "run", Application: "child"}}, Failures: []string{"unresolved strong-lock action"}}
		run.completeCoverage(23, audit, candidates, true)
		if !reflect.DeepEqual(run.Failures, []string{"unresolved strong-lock action"}) || run.Retried {
			t.Fatalf("a final identity join erased a material observation fault: %+v", run)
		}
	})
	t.Run("ordinary_neighbor_does_not_bypass_candidate_commit", func(t *testing.T) {
		other := evidenceIdentity(8, 3000000)
		file, reader := evidenceLedger(t)
		appendEvidenceRecord(t, file, evidenceRecord(1, 1, other))
		ordinary := evidenceRead(t, newOwnershipCollector(reader, "run", "child"), evidenceCensus(other), evidenceCensus(other), evidenceObservation(20, other.PID, "4/1", open(other.PID, "4/1")))
		run := runResult{Reads: []qualifiedRead{read, ordinary}, Children: []childRun{{Label: "run", Application: "child", Backends: []int32{other.PID}}}}
		run.completeCoverage(23, audit, candidates, false)
		if len(run.Failures) != 0 || !slices.Contains(run.Children[0].Backends, identity.PID) {
			t.Fatalf("ordinary pool coverage bypassed the actual committing candidate: %+v", run)
		}
	})
	t.Run("unused_candidate_lapses", func(t *testing.T) {
		file, reader := evidenceLedger(t)
		appendEvidenceRecord(t, file, evidenceRecord(1, 1, identity))
		ordinary := evidenceRead(t, newOwnershipCollector(reader, "run", "child"), evidenceCensus(identity), evidenceCensus(identity), evidenceObservation(20, identity.PID, "3/20", open(identity.PID, "3/20")))
		unused := finalCoverageRead(t, evidenceIdentity(8, 3000000))
		run := runResult{Reads: []qualifiedRead{ordinary, unused}, Children: []childRun{{Label: "run", Application: "child", Backends: []int32{identity.PID}}}}
		run.completeCoverage(23, audit, finalIdentityCandidates([]qualifiedRead{unused}, "run", "child"), false)
		if len(run.Failures) != 0 || !slices.Equal(run.Children[0].Backends, []int32{identity.PID}) {
			t.Fatalf("an unused pool candidate became a new completion obligation: %+v", run)
		}
	})
}
