//go:build testhooks

package testserver

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/reposettings"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	RepositorySettings           reposettings.Settings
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
		RepositorySettings:           options.RepositorySettings,
	}
}

func checksTestServed(options checksTestOptions, served *api.ServerForTest) {
	(*api.ServerProcessLiveWindowForTest(served)) = options.ProcessLiveWindow
}
