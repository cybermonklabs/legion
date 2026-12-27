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
	Setting  RankSetting `json:"setting,omitempty"`
	Order    []string    `json:"order"`
	Revision int64       `json:"revision,omitempty"`
}

func (r AdmissionRank) MarshalJSON() ([]byte, error) {
	type wire AdmissionRank
	if r.Order == nil {
		r.Order = []string{}
	}
	return json.Marshal(wire(r))
}
