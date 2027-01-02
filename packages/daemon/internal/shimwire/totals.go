package shimwire

import (
	"github.com/sjawhar/envoy/steprecord"
)

const MaxTotalsModels = 4 * steprecord.AnswersMax

type ModelCount struct {
	Model string `json:"model"`
	Calls uint64 `json:"calls"`
}

type Totals struct {
	Read        uint64       `json:"read"`
	SetModel    string       `json:"setModel,omitempty"`
	Counts      []ModelCount `json:"counts"`
	OutsideForm uint64       `json:"outsideForm"`
	Overflowed  bool         `json:"overflowed"`
	Unavailable bool         `json:"unavailable,omitempty"`
}
