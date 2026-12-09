package raw

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// RawCarriedHistoryFile holds bounded pre-reach observations, not work to replay into the trace.
const RawCarriedHistoryFile = "carried/history.jsonl"

// RawHistoryScopeFile records the scope and retained coverage of RawCarriedHistoryFile.
const RawHistoryScopeFile = "carried/history-scope.json"

// HistoryCoverageLimit distinguishes retained evidence from complete historical coverage.
const HistoryCoverageLimit = "Each kind's coverage starts where the retained files start; a first kept line is not the first historical occurrence."

// HistoryKinds are the kinds HistoryFact selects. A scope record covers each of them for each issue.
var HistoryKinds = [...]string{"admission", "adoption", "phase", "gate", "leave"}

// HistoryCoverage is the count and extent of retained lines of one kind naming one issue.
// Zero lines have zero First and Last instants. A shared pass counts once for each subject.
type HistoryCoverage struct {
	Lines int       `json:"lines"`
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

// HistoryScopeRecord is the scope digest, issues, source availability and per-kind, per-issue
// coverage of the history carry. MissingFiles are scope-relative paths not read by the collector,
// including listed files absent from the gathered inputs. No request is made to recover them.
type HistoryScopeRecord struct {
	ScopeSHA256   string                                `json:"scopeSha256"`
	Issues        []string                              `json:"issues"`
	FilesRead     int                                   `json:"filesRead"`
	MissingFiles  []string                              `json:"missingFiles"`
	Coverage      map[string]map[string]HistoryCoverage `json:"coverage"`
	CoverageLimit string                                `json:"coverageLimit"`
}

// HistoryFact selects only admission messages, the two adoption messages, the literal
// phase-change and leave messages, and GateFact's registrations, openings and closings. Subjects
// are the issue field and, for a slot-moving pass, its given, taken and passed issues: trees, an
// adoption's former tree and blockers are not subjects. parsed is ParseLogLine's reading, nil for
// a line ParseLogLine does not read; such an admission or adoption line is still evidence,
// selected by its msg, and its payload and generation fields must not be lost.
func HistoryFact(content []byte, parsed LogLine) (kind string, head LineHead, issues []string, err error) {
	if parsed != nil {
		head = parsed.Head()
	} else {
		var fields struct {
			Time time.Time `json:"time"`
			Msg  string    `json:"msg"`
		}
		if err := json.Unmarshal(content, &fields); err != nil {
			return "", head, nil, err
		}
		head = LineHead{Time: fields.Time, Msg: fields.Msg}
	}
	switch {
	case strings.HasPrefix(head.Msg, "admission"):
		kind = "admission"
	// Adopt and AdoptMember write these at packages/daemon/internal/workflow/adopt.go:231 and :341
	// of 958173da, bafd3618 and 2d3d7333. generation is the issue's new generation in the tree it
	// joined. It records a generation change only: no first workflow-run start, no continuity
	// across missing history, and not the generations of a queued root's members, which it omits.
	case head.Msg == "workflow: a queued root joined a live tree" ||
		head.Msg == "workflow: a closed tree's member joined a live tree":
		kind = "adoption"
	case head.Msg == "workflow: phase changed":
		kind = "phase"
	case head.Msg == "workflow: issue left the workflow":
		kind = "leave"
	default:
		if _, _, ok := GateFact(parsed); !ok {
			return "", head, nil, nil
		}
		kind = "gate"
	}
	var subject struct {
		Issue string `json:"issue"`
	}
	if err := json.Unmarshal(content, &subject); err != nil {
		return "", head, nil, err
	}
	add := func(issue string) {
		if issue != "" && !slices.Contains(issues, issue) {
			issues = append(issues, issue)
		}
	}
	add(subject.Issue)
	if pass, ok := parsed.(PassMovedSlots); ok {
		for _, given := range pass.Given {
			add(given.Issue)
		}
		for _, taken := range pass.Taken {
			add(taken.Issue)
		}
		for _, passed := range pass.Passed {
			add(passed.Issue)
		}
	}
	return kind, head, issues, nil
}

// ParseCarriedHistoryLine validates the source digest and refuses any other line kind or a line
// with no subject. Admission and adoption lines ParseLogLine does not read retain their head
// without joining the trace.
func ParseCarriedHistoryLine(content []byte) (SourcedLine, LogLine, error) {
	var held SourcedLine
	if err := decodeStrict(content, &held); err != nil {
		return held, nil, err
	}
	parsed, err := held.parse()
	if err != nil {
		return held, nil, err
	}
	kind, head, issues, err := HistoryFact(held.Line, parsed)
	if err != nil {
		return held, nil, err
	}
	if kind == "" || len(issues) == 0 {
		return held, nil, fmt.Errorf("carried input is no admission, adoption, phase, gate or leave observation with a subject")
	}
	if parsed == nil {
		parsed = head
	}
	return held, parsed, nil
}

// ParseHistoryScopeRecord refuses a malformed scope record beside a history carry.
func ParseHistoryScopeRecord(content []byte) (HistoryScopeRecord, error) {
	var record HistoryScopeRecord
	if err := decodeStrict(content, &record); err != nil {
		return record, err
	}
	if sum, err := hex.DecodeString(record.ScopeSHA256); err != nil || len(sum) != 32 {
		return record, fmt.Errorf("history scope has invalid sha256 %q", record.ScopeSHA256)
	}
	if len(record.Issues) == 0 || record.FilesRead < 0 || record.MissingFiles == nil || record.CoverageLimit == "" {
		return record, fmt.Errorf("history scope lacks issues, source availability or coverage limits")
	}
	seen := map[string]bool{}
	for _, issue := range record.Issues {
		if issue == "" || seen[issue] {
			return record, fmt.Errorf("history scope has empty or repeated issue %q", issue)
		}
		seen[issue] = true
	}
	if len(record.Coverage) != len(HistoryKinds) {
		return record, fmt.Errorf("history scope must cover admission, adoption, phase, gate and leave observations")
	}
	for _, kind := range HistoryKinds {
		coverage := record.Coverage[kind]
		if len(coverage) != len(seen) {
			return record, fmt.Errorf("history scope lacks %s coverage for each issue", kind)
		}
		for _, issue := range record.Issues {
			kept, ok := coverage[issue]
			if !ok || kept.Lines < 0 || kept.Lines == 0 && (!kept.First.IsZero() || !kept.Last.IsZero()) ||
				kept.Lines > 0 && (kept.First.IsZero() || kept.Last.Before(kept.First)) {
				return record, fmt.Errorf("history scope has invalid %s coverage for %s", kind, issue)
			}
		}
	}
	return record, nil
}
