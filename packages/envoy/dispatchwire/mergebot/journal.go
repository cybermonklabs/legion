package mergebot

import "time"

// The kinds of a refusal that a row of the journal records.
const (
	RefusedByGitHub         = "github_refused"
	RefusedStackMergeFailed = "stack_merge_failed"
	RefusedMergedOutside    = "merged_outside_landing"
)

// Refusals is what each kind of refusal says of its row.
var Refusals = []struct{ Kind, Meaning string }{
	{RefusedByGitHub, "GitHub refused the bot's merge call"},
	{RefusedStackMergeFailed, "GitHub failed the merge of the unit's stack"},
	{RefusedMergedOutside, "every layer merged, but not as the bot's merge lands it, so the merge is none of the bot's"},
}

type MergeBotJournalEntryV2 struct {
	ID              int64                    `json:"id"`
	Staging         string                   `json:"staging"`
	Action          string                   `json:"action"`
	MainBefore      string                   `json:"main_before"`
	Layers          []MergeBotJournalLayerV2 `json:"layers" nullable:"false"`
	RefusedKind     string                   `json:"refused_kind" enum:",github_refused,stack_merge_failed,merged_outside_landing"`
	RefusedReason   string                   `json:"refused_reason"`
	IntendedAt      time.Time                `json:"intended_at"`
	PostedAt        *time.Time               `json:"posted_at"`
	ConfirmedAt     *time.Time               `json:"confirmed_at"`
	RefusedAt       *time.Time               `json:"refused_at"`
	FailurePostedAt *time.Time               `json:"failure_posted_at"`
	DrainID         string                   `json:"drain_id,omitempty"`
}

type MergeBotJournalLayerV2 struct {
	Number   int        `json:"number"`
	Head     string     `json:"head"`
	Commit   string     `json:"commit"`
	LandedAt *time.Time `json:"landed_at"`
}
