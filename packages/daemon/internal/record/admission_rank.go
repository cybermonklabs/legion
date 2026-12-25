package record

import (
	"encoding/json"
	"time"
)

type RankSetting string

const (
	PriorityFirst  RankSetting = "priority_first"
	BoardRankAlone RankSetting = "board_rank_alone"
)

type RankUnread struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

type AdmissionRank struct {
	Setting RankSetting `json:"setting,omitempty"`
	Order   []string    `json:"order"`
	ReadAt  *time.Time  `json:"readAt"`
	Unread  *RankUnread `json:"unread"`
}

func (r AdmissionRank) MarshalJSON() ([]byte, error) {
	type wire AdmissionRank
	if r.Order == nil {
		r.Order = []string{}
	}
	if r.ReadAt != nil && r.ReadAt.IsZero() {
		r.ReadAt = nil
	}
	return json.Marshal(wire(r))
}
