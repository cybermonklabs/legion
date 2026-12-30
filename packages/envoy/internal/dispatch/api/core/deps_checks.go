package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

type ChecksDeps struct {
	CIStamps CIStamps
	// CIEvidence reads Dispatch's CI record, which only the CI-lane intake writes, for the check
	// states settler (checkStatesCIAt), the results routes and the merge bot gate (readCIRecordAt).
	// It writes nothing. Nil reads the record in Store (ciEvidence), as every deployment does; a test
	// sets it to see or fail the reads.
	CIEvidence cievents.HeadsReader
	StagedCI   bool
	// CIRecords reads the listener's CI bucket for verified absence decisions, the check states
	// settler, the results routes and the merge bot gate before cutover or after rollback.
	// It is nil where the process has no NATS, and none of these readers writes it.
	CIRecords                    delivery.CIRecords
	CheckStatesCurrentHeadExpiry bool
	// DispatchChecks is the check runs Dispatch writes itself (cievents.DispatchChecks, which the
	// server builds from the merge window's approval check), which the selection the results routes,
	// the settler and the merge bot gate share in event serving never counts as CI evidence
	// (CiSelectionInput). The zero value still lists a run of each of the six names Dispatch's or
	// Legion's own processes post (checknames.DispatchWritten), from any App, and no approval run.
	// Legacy serving's selection from the listener's record (CiRecordedSelectionInput) reads none of it.
	DispatchChecks cievents.DispatchChecks
}

// ciEvidence is the reader of Dispatch's CI record (Deps.CIEvidence): the one deps holds, else the
// record in deps' database.
func (d Deps) CiEvidence() cievents.HeadsReader {
	if d.CIEvidence != nil || d.Store == nil {
		return d.CIEvidence
	}
	return cievents.StoreReader{Queryer: d.Store.Pool}
}
