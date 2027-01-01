package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type MergeBotRecords interface {
	MergeBotShadowReads
	MergeBotStagingReads
	MergeBotJournalReads
	MergeBotFirstReadinessReads
	TargetReportBatches(context.Context, string, string) ([]mergebot.BuildTargetReportBatch, error)
}

// MergeBotStops is the store of the operators' stops of the merge bot's landings
// (mergebot.OperatorStop): PATCH /api/v2/settings and its member merge_bot sets them, GET
// /api/v2/settings?include=merge_bot reads them as they stand, and GET /api/internal/merge-bot/stops
// lists their record. DeliveryDeps.MergeBotStops is nil without a Store, and these routes then
// answer 404 FEATURE_OFF.
type MergeBotStops interface {
	OperatorStops(context.Context, []string) ([]mergebot.OperatorStop, error)
	SetOperatorStops(context.Context, model.Actor, []mergebotstore.OperatorStopChange) ([]mergebot.OperatorStop, []bool, error)
	OperatorStopRecords(context.Context, string, *mergebotstore.OperatorStopPlace, int) ([]mergebotstore.OperatorStopRecord, int, error)
}
