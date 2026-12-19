package api

import "github.com/sjawhar/envoy/internal/dispatch/delivery"

// checksDeps holds the checks module's part of Deps.
type checksDeps struct {
	CIStamps CIStamps
	// CIRecords is the read interface of the listener's CI record bucket the check states settler
	// reads each head's CI from (checkStatesCIAt): a cistore.Reader opened WithSettlerLookup, and
	// nil where the process runs with no NATS, where each check CI proves reads unknown for
	// read_failed. It writes nothing, and no other route reads it.
	CIRecords delivery.CIRecords
	// CheckStatesCurrentHeadExpiry is on in a process that runs no CI reconcile pass (NATS on and
	// no GitHub App key), so no pass reads a current head again once its record expires: the
	// settler then wakes itself when the record of a current head leaves the bucket, as it does for
	// a former head (recordCIExpiry).
	CheckStatesCurrentHeadExpiry bool
}

// ChecksDepsInput holds the checks module's part of DepsInput.
type ChecksDepsInput struct {
	CIStamps CIStamps
	// CIRecords is the settler's reader of the listener's CI record; see Deps.CIRecords.
	CIRecords delivery.CIRecords
	// CheckStatesCurrentHeadExpiry; see Deps.CheckStatesCurrentHeadExpiry.
	CheckStatesCurrentHeadExpiry bool
}

func newChecksDeps(input ChecksDepsInput) checksDeps {
	return checksDeps{
		CIStamps:                     input.CIStamps,
		CIRecords:                    input.CIRecords,
		CheckStatesCurrentHeadExpiry: input.CheckStatesCurrentHeadExpiry,
	}
}
