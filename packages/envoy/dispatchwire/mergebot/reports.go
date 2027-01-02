package mergebot

import "time"

type MergeBotFirstReadinessV2 struct {
	Number             int             `json:"number"`
	FirstReadyAt       *time.Time      `json:"first_ready_at"`
	FirstReadyGroup    *string         `json:"first_ready_group"`
	Rank               *MergeBotRankV2 `json:"rank"`
	FirstUnknownAt     *time.Time      `json:"first_unknown_at"`
	FirstUnknownGroup  *string         `json:"first_unknown_group"`
	FirstUnknownReason string          `json:"first_unknown_reason"`
	FirstRankAt        *time.Time      `json:"first_rank_at"`
	FirstRank          *MergeBotRankV2 `json:"first_rank"`
	HistoryIncomplete  bool            `json:"history_incomplete"`
}

// MergeBotFirstReadinessPageV2 holds one item for each requested pull request with a record, all of them in
// one page.
type MergeBotFirstReadinessPageV2 struct {
	Items []MergeBotFirstReadinessV2 `json:"items" nullable:"false"`
	Total int                        `json:"total"`
	Next  *string                    `json:"next" doc:"Always null: the caller names at most 100 pull requests and gets every one in this page."`
}

// MergeBotStateV2 is what the merge bot held at one time.
type MergeBotStateV2 struct {
	FirstGroupAt   *time.Time          `json:"first_group_at"`
	GroupAt        *MergeBotGroupV2    `json:"group_at"`
	ActiveStagings []MergeBotStagingV2 `json:"active_stagings" nullable:"false"`
}
