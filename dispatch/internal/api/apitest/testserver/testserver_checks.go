//go:build testhooks

package testserver

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/checks"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/cievents"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type checksTestOptions struct {
	CiStamps                     core.CIStamps
	ProcessLiveWindow            time.Duration
	CiRecords                    delivery.CIRecords
	checkStatesCurrentHeadExpiry bool
	CiRecord                     *apitest.CiRecordRig
	CiEvidence                   cievents.HeadsReader
	DispatchChecks               cievents.DispatchChecks
	StagedCI                     bool
}

func checksTestCIRecord(options checksTestOptions, database *store.Store) {
	if options.CiRecord != nil {
		options.CiRecord.Attach(database.Pool)
	}
}

func checksTestInput(options checksTestOptions) checks.ChecksDepsInput {
	return checks.ChecksDepsInput{
		CIStamps:                     options.CiStamps,
		CIEvidence:                   options.CiEvidence,
		StagedCI:                     options.StagedCI,
		CIRecords:                    options.CiRecords,
		CheckStatesCurrentHeadExpiry: options.checkStatesCurrentHeadExpiry,
		DispatchChecks:               options.DispatchChecks,
	}
}

func checksTestServed(options checksTestOptions, served *api.ServerForTest) {
	(*api.ServerProcessLiveWindowForTest(served)) = options.ProcessLiveWindow
}
