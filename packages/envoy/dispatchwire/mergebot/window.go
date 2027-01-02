package mergebot

import "time"

type MergeWindowDecisionsV2 struct {
	Events          []MergeWindowDecisionEventV2 `json:"events" nullable:"false"`
	RepositoryReads MergeWindowRepositoryReadsV2 `json:"repository_reads"`
}

// MergeWindowDecisionListV2 is a page of the events of MergeWindowDecisionsV2.
type MergeWindowDecisionListV2 struct {
	Items           []MergeWindowDecisionEventV2 `json:"items" nullable:"false"`
	Total           int                          `json:"total" doc:"How many events the day holds."`
	Next            *string                      `json:"next" doc:"The address of the next page, to be sent as it stands. It is null on the last page and with limit=0."`
	RepositoryReads MergeWindowRepositoryReadsV2 `json:"repository_reads"`
}

type MergeWindowRepositoryReadsV2 struct {
	ReadAt                    *time.Time `json:"read_at"`
	CompleteReadAt            *time.Time `json:"complete_read_at"`
	GitHubReadinessCompleteAt *time.Time `json:"github_readiness_complete_at"`
}

type MergeWindowDecisionEventV2 struct {
	Number        int                   `json:"number"`
	Head          string                `json:"head"`
	Kind          string                `json:"kind" enum:"push,closed,reopened,convert_to_draft,ready_for_review,approved,changes_requested,review_dismissed,added_to_merge_queue,removed_from_merge_queue,base_ref_changed,main_push,ruleset_changed,check_run,labeled,unlabeled,rank,issue_link,result,design_gate,group_started,group_ended,peer_read_decision"`
	Source        string                `json:"source" enum:"github,dispatch"`
	SourceID      string                `json:"source_id"`
	EventAt       time.Time             `json:"event_at"`
	DecidedAt     *time.Time            `json:"decided_at"`
	PeerReadUntil *time.Time            `json:"peer_read_until,omitempty"`
	Verdict       string                `json:"verdict" enum:",held,free,unread"`
	Changed       bool                  `json:"changed"`
	Mergeable     string                `json:"mergeable"`
	Holders       []MergeWindowHolderV2 `json:"holders" nullable:"false"`
}

type MergeWindowHolderV2 struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

type MergeWindowLabelWriteV2 struct {
	Number    int       `json:"number"`
	Head      string    `json:"head"`
	Action    string    `json:"action" enum:"add,remove"`
	WrittenAt time.Time `json:"written_at"`
	Outcome   string    `json:"outcome" enum:"written,absent,failed,unknown"`
}
