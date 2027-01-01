package delivery

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

// MergeRecords is what GET /api/internal/merges answers for the kinds of this package. Each kind
// fills the lists that its own read names.
type MergeRecords struct {
	Groups      []mergeBotGroupV2            `json:"groups,omitempty" description:"For groups and shadow."`
	QueueReads  []mergeBotQueueReadV2        `json:"queue_reads,omitempty" description:"For shadow."`
	Outcomes    []mergeBotOutcomeV2          `json:"outcomes,omitempty" description:"For shadow."`
	Runs        []mergeBotShadowRunV2        `json:"runs,omitempty" description:"For shadow."`
	BotRuns     []mergeBotRunV2              `json:"bot_runs,omitempty" description:"For shadow."`
	Failures    []mergeBotShadowFailureV2    `json:"failures,omitempty" description:"For shadow."`
	Diagnostics []mergeBotShadowDiagnosticV2 `json:"diagnostics,omitempty" description:"For shadow."`
	Entries     []mergeBotJournalEntryV2     `json:"entries,omitempty" description:"For journal."`
	Stagings    []mergeBotStagingV2          `json:"stagings,omitempty" description:"For staging."`
	Events      []mergeWindowDecisionEventV2 `json:"events,omitempty" description:"For decisions."`
	Writes      []mergeWindowLabelWriteV2    `json:"writes,omitempty" description:"For labels."`
}

// MergeReads is the cases of GET /api/internal/merges that this package answers, by their kind.
func MergeReads(s *core.Server) core.Cases {
	return core.Cases{
		"groups":    {Entry: mergeGroupsRow(s)},
		"journal":   {Entry: mergeJournalRow(s)},
		"shadow":    {Entry: mergeShadowRow(s)},
		"staging":   {Entry: mergeStagingRow(s)},
		"decisions": {Entry: mergeDecisionsRow(s)},
		"labels":    {Entry: mergeLabelsRow(s)},
	}
}
