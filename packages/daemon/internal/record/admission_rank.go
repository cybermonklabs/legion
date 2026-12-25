package record

import (
	"encoding/json"
)

type RankSetting string

const (
	PriorityFirst  RankSetting = "priority_first"
	BoardRankAlone RankSetting = "board_rank_alone"
)

type AdmissionRank struct {
	Setting    RankSetting `json:"setting,omitempty"`
	Order      []string    `json:"order"`
	Revision   int64       `json:"revision,omitempty"`
	LegacyRead bool        `json:"-"`
}

func (r AdmissionRank) MarshalJSON() ([]byte, error) {
	type wire AdmissionRank
	if r.Order == nil {
		r.Order = []string{}
	}
	if !r.LegacyRead {
		return json.Marshal(wire(r))
	}
	return json.Marshal(struct {
		wire
		ReadAt *struct{} `json:"readAt"`
		Unread *struct{} `json:"unread"`
	}{wire: wire(r)})
}
