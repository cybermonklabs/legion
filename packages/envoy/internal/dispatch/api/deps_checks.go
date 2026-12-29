package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

type checksDeps struct {
	CIStamps CIStamps
	// CIEvidence reads Dispatch's CI record, which only the CI-lane intake writes, for the check
	// states settler (checkStatesCIAt), the results routes and the merge bot gate (readCIRecordAt).
	// It writes nothing. Nil reads the record in Store (ciEvidence), as every deployment does; a test
	// sets it to see or fail the reads.
	CIEvidence cievents.Reader
	StagedCI   bool
	// CIRecords reads the listener's CI bucket for verified absence decisions, the check states
	// settler, the results routes and the merge bot gate before cutover or after rollback.
	// It is nil where the process has no NATS, and none of these readers writes it.
	CIRecords                    delivery.CIRecords
	CheckStatesCurrentHeadExpiry bool
	// DispatchChecks is the check runs Dispatch writes itself (cievents.DispatchChecks, which the
	// server builds from DISPATCH_VERDICT_APP_ID and the merge window's approval check), which the
	// results routes, the settler and the merge bot gate never count as CI evidence (ciSelect). The
	// zero value still lists the merge window's own runs by name, and no verdict or approval run.
	DispatchChecks cievents.DispatchChecks
}

type ChecksDepsInput struct {
	CIStamps CIStamps
	// CIEvidence is the reader of Dispatch's CI record; see Deps.CIEvidence.
	CIEvidence cievents.Reader
	StagedCI   bool
	// CIRecords is the reader of the listener's CI record; see Deps.CIRecords.
	CIRecords                    delivery.CIRecords
	CheckStatesCurrentHeadExpiry bool
	// DispatchChecks is the check runs Dispatch writes itself; see Deps.DispatchChecks.
	DispatchChecks cievents.DispatchChecks
}

// ciEvidence is the reader of Dispatch's CI record (Deps.CIEvidence): the one deps holds, else the
// record in deps' database.
func (d Deps) ciEvidence() cievents.Reader {
	if d.CIEvidence != nil || d.Store == nil {
		return d.CIEvidence
	}
	return cievents.StoreReader{Queryer: d.Store.Pool}
}
