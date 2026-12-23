package going

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

//go:embed decision_models.json
var decisionModelsJSON []byte

type Spread struct {
	Mean float64 `json:"mean"`
	Min  int     `json:"min"`
	Max  int     `json:"max"`
	SD   float64 `json:"sd"`
}

type PairedTest struct {
	Against        string      `json:"against"`
	Pairs          int         `json:"pairs"`
	Better         int         `json:"better"`
	Worse          int         `json:"worse"`
	PValue         float64     `json:"p_value"`
	Real           bool        `json:"real"`
	MeanDifference float64     `json:"mean_difference"`
	Interval       *[2]float64 `json:"interval"`
}

type Record struct {
	Model             string            `json:"model"`
	Endpoint          string            `json:"endpoint"`
	MeasuredAt        string            `json:"measured_at"`
	ReleaseDate       string            `json:"release_date"`
	Cases             int               `json:"cases"`
	NamedCases        int               `json:"named_cases"`
	OtherCases        int               `json:"other_cases"`
	ChartWorthyCases  int               `json:"chart_worthy_cases"`
	Unanswered        int               `json:"unanswered"`
	NamedAccuracy     float64           `json:"named_accuracy"`
	OtherAccuracy     float64           `json:"other_accuracy"`
	P50MS             float64           `json:"p50_ms"`
	P95MS             float64           `json:"p95_ms"`
	DisplayRates      []DisplayRate     `json:"display_rates"`
	Repeats           int               `json:"repeats"`
	RepeatRights      []RepeatRight     `json:"repeat_rights"`
	TotalSpread       Spread            `json:"total_spread"`
	InconsistentCases []CaseConsistency `json:"inconsistent_cases"`
	PairedTests       []PairedTest      `json:"paired_tests"`
	OutsideCases      []OutsideCase     `json:"outside_cases,omitempty"`
	Chosen            bool              `json:"chosen"`
	ChosenBy          string            `json:"chosen_by,omitempty"`
	Chooser           string            `json:"chooser,omitempty"`
	ChosenReason      string            `json:"chosen_reason,omitempty"`
}

type OutsideCase struct {
	Words      string        `json:"words"`
	Note       string        `json:"note"`
	Action     string        `json:"action"`
	Right      int           `json:"right"`
	Of         int           `json:"of"`
	Chose      []ChoiceCount `json:"chose"`
	Unanswered int           `json:"unanswered"`
}

type ChoiceCount struct {
	Action string `json:"action"`
	Count  int    `json:"count"`
}

type RepeatRight struct {
	Named int `json:"named"`
	Other int `json:"other"`
	Total int `json:"total"`
}

type CaseConsistency struct {
	Words string `json:"words"`
	Right int    `json:"right"`
	Of    int    `json:"of"`
}

type DisplayRate struct {
	Label    string  `json:"label"`
	Answered string  `json:"answered"`
	Count    int     `json:"count"`
	Of       int     `json:"of"`
	Rate     float64 `json:"rate"`
}

var decisionRecords = sync.OnceValues(func() ([]Record, error) {
	var records []Record
	if err := json.Unmarshal(decisionModelsJSON, &records); err != nil {
		return nil, fmt.Errorf("going: decision_models.json: %w", err)
	}
	return records, nil
})

func DecisionRecord(model string) (Record, bool) {
	records, err := decisionRecords()
	if err != nil {
		return Record{}, false
	}
	for _, record := range records {
		if record.Model == model {
			return record, true
		}
	}
	return Record{}, false
}
