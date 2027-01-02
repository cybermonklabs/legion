//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type checksTestOptions struct {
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
		CIEvidence:                   options.CiEvidence,
		StagedCI:                     options.StagedCI,
		CIRecords:                    options.CiRecords,
		CheckStatesCurrentHeadExpiry: options.checkStatesCurrentHeadExpiry,
		DispatchChecks:               options.DispatchChecks,
	}
}
