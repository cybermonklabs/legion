package main

import (
	"encoding/json"
	"errors"
	"time"
)

// Failure is one failing rule of a verdict and what failed it.
type Failure struct {
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
}

// Verdict is the evaluation of one record.
type Verdict struct {
	Check    string    `json:"check"`
	Pass     bool      `json:"pass"`
	Rule     string    `json:"rule,omitempty"`
	Failures []Failure `json:"failures"`
	Reported Reported  `json:"reported"`
}

// Reported is what the evaluation reports and does not judge.
type Reported struct {
	Cycle                  ReportedCycle  `json:"cycle"`
	Rebuilds               []ServerLine   `json:"rebuilds"`
	SharedCatalogs         ReportedShared `json:"shared_catalogs"`
	StatementsInsideWindow int            `json:"statements_inside_window"`
}

// ReportedCycle is the cycle as the server's lines give it.
type ReportedCycle struct {
	DueAt time.Time  `json:"due_at"`
	Start time.Time  `json:"start"`
	End   *time.Time `json:"end"`
}

// ReportedShared is the condition of the catalogs shared by every database, reported, not judged.
type ReportedShared struct {
	Wraparounds []Wraparound `json:"wraparound_vacuums"`
}

// rules is every rule a verdict can name.
var rules = []string{"not-built"}

// cycle is a cycle as the server's lines give it.
type cycle struct {
	Start time.Time
	End   *time.Time
}

func evaluate(record *Record, deadline time.Duration) Verdict {
	return Verdict{Check: "cf-production", Rule: "not built"}
}

func deriveCycle(record *Record) (cycle, bool) { return cycle{}, false }

func countOf(hours []ClassHour, class string, hour time.Time) int64 { return 0 }

func canScanMeasuredIndex(sql string) bool { return false }

func planScans(plan json.RawMessage) ([]string, error) { return nil, errors.New("not built") }

// clearMember sets the record member that value points at to nil, as if its file were absent.
func clearMember(value any) {}
