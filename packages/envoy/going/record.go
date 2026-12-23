package going

// The embedded measurement records the models accepted by Dispatch at startup.

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

//go:embed decision_models.json
var decisionModelsJSON []byte

// Spread describes variation across a measured model's repeated runs.
type Spread struct {
	Mean float64 `json:"mean"`
	Min  int     `json:"min"`
	Max  int     `json:"max"`
	SD   float64 `json:"sd"`
}

// PairedTest is a comparison of two models over the same cases and repeats.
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

// Record is one measured model and its measurement. Chosen marks the model R13's rule named
// (Choose), or the one a tie-break named where it named none. A run may ask every case more than
// once (Repeats); every accuracy, latency and display rate here then pools every answer of every
// repeat. Every count and rate is of the cases R13 names, the cases R13's rule and check c14 are
// measured on; a case of the case set outside them is kept apart in OutsideCases, which the rule
// and its floors never read.
type Record struct {
	Model    string `json:"model"`
	Endpoint string `json:"endpoint"`
	// MeasuredAt is when the run measured the model, and ReleaseDate the release date the
	// endpoint gave for the model then, both RFC 3339.
	MeasuredAt  string `json:"measured_at"`
	ReleaseDate string `json:"release_date"`
	// The case counts: every case run, those whose words name their action, the rest, the
	// chart-worthy ones, each case counted once however many times it was asked; and the calls
	// that gave no answer, over every repeat.
	Cases            int `json:"cases"`
	NamedCases       int `json:"named_cases"`
	OtherCases       int `json:"other_cases"`
	ChartWorthyCases int `json:"chart_worthy_cases"`
	Unanswered       int `json:"unanswered"`
	// NamedAccuracy and OtherAccuracy are the action question's accuracy on the cases that
	// name their action and on the rest.
	NamedAccuracy float64 `json:"named_accuracy"`
	OtherAccuracy float64 `json:"other_accuracy"`
	// P50MS and P95MS are the latency of one decision call, in milliseconds.
	P50MS float64 `json:"p50_ms"`
	P95MS float64 `json:"p95_ms"`
	// DisplayRates is how the model answered the display question, for each label.
	DisplayRates []DisplayRate `json:"display_rates"`
	// Repeats is how many times the run asked the model every case, and RepeatRights the right
	// choices of each repeat, in the order the repeats ran.
	Repeats      int           `json:"repeats"`
	RepeatRights []RepeatRight `json:"repeat_rights"`
	// TotalSpread is how the total of right choices spread over the repeats.
	TotalSpread Spread `json:"total_spread"`
	// InconsistentCases is every case the model chose right in some repeats and wrong in
	// others.
	InconsistentCases []CaseConsistency `json:"inconsistent_cases"`
	// PairedTests is the paired test of the model against each other model of the run, over
	// the same cases and repeats. It is evidence of how far a lead in right choices can be
	// trusted, recorded beside the choice; it names no model.
	PairedTests []PairedTest `json:"paired_tests"`
	// OutsideCases is each case of the case set outside the cases R13 names, with what the model
	// chose for it over every repeat; none where the set holds no such case.
	OutsideCases []OutsideCase `json:"outside_cases,omitempty"`
	// Chosen marks the model selected by the measurement. ChosenBy records how.
	Chosen       bool   `json:"chosen"`
	ChosenBy     string `json:"chosen_by,omitempty"`
	Chooser      string `json:"chooser,omitempty"`
	ChosenReason string `json:"chosen_reason,omitempty"`
}

// OutsideCase is one case of the case set outside the cases R13 names (cmd/going-bakeoff's
// outside_r13), with why it is there, its label, and what one model chose for it: Right of Of
// answers chose its label, each choice made with how many answers, and the calls that gave none.
type OutsideCase struct {
	Words      string        `json:"words"`
	Note       string        `json:"note"`
	Action     string        `json:"action"`
	Right      int           `json:"right"`
	Of         int           `json:"of"`
	Chose      []ChoiceCount `json:"chose"`
	Unanswered int           `json:"unanswered"`
}

// ChoiceCount is one action a model chose and how many answers chose it.
type ChoiceCount struct {
	Action string `json:"action"`
	Count  int    `json:"count"`
}

// RepeatRight is one repeat's right choices: on the cases that name their action, on the rest,
// and in all.
type RepeatRight struct {
	Named int `json:"named"`
	Other int `json:"other"`
	Total int `json:"total"`
}

// CaseConsistency is a case's right choices over a run's repeats: Right of Of repeats.
type CaseConsistency struct {
	Words string `json:"words"`
	Right int    `json:"right"`
	Of    int    `json:"of"`
}

// DisplayRate is the share of the answers to the cases of one display label the model answered
// one way: Of answers, one for each such case in each repeat, and Count of them were answered
// Answered.
type DisplayRate struct {
	// Label is chart_worthy or not_chart_worthy.
	Label string `json:"label"`
	// Answered is chart, prose, or unanswered for a call that gave no answer.
	Answered string  `json:"answered"`
	Count    int     `json:"count"`
	Of       int     `json:"of"`
	Rate     float64 `json:"rate"`
}

// decisionRecords is the embedded record, read once.
var decisionRecords = sync.OnceValues(func() ([]Record, error) {
	var records []Record
	if err := json.Unmarshal(decisionModelsJSON, &records); err != nil {
		return nil, fmt.Errorf("going: decision_models.json: %w", err)
	}
	return records, nil
})

// DecisionRecord returns the named model's entry in the embedded measurement.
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
