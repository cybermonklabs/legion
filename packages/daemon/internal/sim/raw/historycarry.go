package raw

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// RawCarriedHistoryFile holds bounded pre-reach observations, not work to replay into the trace.
const RawCarriedHistoryFile = "carried/history.jsonl"

// RawHistoryScopeFile records the scope and retained coverage of RawCarriedHistoryFile.
const RawHistoryScopeFile = "carried/history-scope.json"

// HistoryCoverageLimit distinguishes retained evidence from complete historical coverage.
const HistoryCoverageLimit = "Each kind's coverage starts where the retained files start; a first kept line is not the first historical occurrence."

// HistoryKinds are the kinds HistoryFact selects. A scope record covers each of them for each issue.
var HistoryKinds = [...]string{"admission", "adoption", "phase", "gate", "leave"}

// historyLine is one line of the history carry as the loader holds it until the scope record binds
// it (finishHistory): the line read as the trace reads a log line (parseTraceLogLine), so a
// run-number line the collector's reading keeps no struct for keeps its number; its subjects
// (HistoryFact); and its identity, its source digest and exact payload, the one native line
// however many carried files hold it.
type historyLine struct {
	line     LogLine
	issues   []string
	identity string
	lineNo   int
}

// historyCarry is the history carry's lines with the issues its scope record names. A line is
// evidence of those issues only, and only of what it shows: the scope counts retained lines and
// marks no boundary of complete coverage (HistoryCoverageLimit), so no line's absence proves
// anything.
type historyCarry struct {
	lines  []LogLine
	scoped map[string]bool
}

// sourcedIdentity names one native line by its source digest and exact payload bytes.
func sourcedIdentity(held SourcedLine) string {
	return held.SourceSHA256 + "\x00" + string(held.Line)
}

// readHistoryLine reads one line of the history carry before the reach, for its scoped subjects
// only, in time order among the saved Dispatch events (buildTrace). It deliberately bypasses
// onLine: a pre-reach line moves no boot, last line or down span, and nothing it shows is replayed
// as work (no visit, segment, slot, turn or wait). Each kind supplies only what its native writer
// defines:
//   - a leave is the native leave of the run it ends, at its own time (leave's logOnCommit, v20.42.5
//     workflow/linger.go:66, v22.14.1 :71), with the tree it names kept apart (leftTrees), as a leave
//     line inside the reach is read (onLine, LeftWorkflow);
//   - a gate line is a gate event, as the gate carry's (gateLine): a registration is `ran` only;
//   - a phase move is native membership and promotion proof (observePhase), and it shows the run
//     started by its instant (carriedWork) only where the build in force at it says so
//     (startRule.provesStart); it is never a visit or an anchor;
//   - a pass's first-phase grant is physical work at its instant (StartFirstPhase from the line's
//     LineFirstPhase, v20.42.5 workflow/engine.go:1761-1801, admit/admit.go:2021); any other grant
//     is no worker-start observation;
//   - a run-number line (runGenerationAttrs) and a children wait number the issue's own run, as
//     inside the reach; an adoption numbers the issue's run from its move (Adopt and AdoptMember,
//     v20.42.5 workflow/adopt.go:231, :341), and moves only the scoped members of its tree;
//   - an accepted hand-over (admit/admit.go:1163-1164, :1205-1207) or orphan (:1179-1180) shows a
//     readmission and no run number: `linger` is the lingering tree's generation it was fenced on,
//     and the orphan line carries none. Where the run open at the line is not the one its
//     handing-over observation opened, the saved events miss that readmission, which stays
//     undecided; readmit itself writes no line.
func (b *traceBuilder) readHistoryLine(line LogLine) {
	at := line.Head().Time
	scoped := func(key string) (*issueTrace, bool) {
		if !b.history.scoped[key] {
			return nil, false
		}
		iss := b.t.issues[key]
		return iss, iss != nil
	}
	switch l := line.(type) {
	case LeftWorkflow:
		iss, ok := scoped(l.Issue)
		if !ok {
			return
		}
		iss.noteTree(l.Tree, at)
		if b.history.unappliedLeave[leaveRef{l.Issue, at.UnixNano()}] {
			// A later exit's re-leave of an issue already out, or a leave of a run whose end stays
			// incomplete (pairCarriedLeaves): the tree is still the record's at the line, but no
			// settled leave fences it.
			return
		}
		if l.Tree != "" {
			iss.leftTrees = append(iss.leftTrees, window.TreeAt{At: at, Tree: l.Tree})
		}
		b.exitRun(iss, at, l.Status).Source = "carried"
	case GateRegistered, GateOpened, GateClosed:
		key, event, _ := GateFact(line)
		if iss, ok := scoped(key); ok {
			iss.gates = append(iss.gates, event)
		}
	case PhaseChanged:
		iss, ok := scoped(l.Issue)
		if !ok {
			return
		}
		if l.Task != "" {
			// The carry keeps the task's own transition and the issue's aggregate phase
			// apart, as the reach does (traceBuilder.aggregateMove). A carried line's own
			// from/to still answer whether the task's move proves the run had started.
			if reason := b.taskEmitterUnread(l); reason != "" {
				b.unreadReentry(iss, at, reason)
				return
			}
			iss.taskMoves = append(iss.taskMoves, taskMoveOf(l))
			aggregate := l
			aggregate.To = l.IssuePhase
			iss.observePhase(aggregate)
		} else {
			iss.observePhase(l)
		}
		if proves, _ := b.history.provesStartAt(at, l.From, l.To); proves {
			iss.carriedWork = append(iss.carriedWork, at)
		}
	case PassMovedSlots:
		for _, given := range l.Given {
			if iss, ok := scoped(given.Issue); ok && given.Kind == "first_phase" {
				iss.carriedWork = append(iss.carriedWork, at)
			}
		}
	case NativeRunObservation:
		if iss, ok := scoped(l.Issue); ok {
			b.candidateObservation(iss, l)
		}
	case WaitsForChildren:
		iss, ok := scoped(l.Issue)
		if !ok {
			return
		}
		if e := iss.entryAt(at); e == nil || l.Generation > 0 && l.Generation < e.Generation && l.Tree != e.TreeAt(at) {
			return
		}
		b.numberRun(iss, l.Generation, at)
		iss.movedInto(l.Tree, at)
	case RootJoined:
		if _, ok := scoped(l.Issue); ok {
			b.adopted(l, at, true)
		}
	case RootHandedOver:
		iss, ok := scoped(l.Issue)
		if !ok {
			return
		}
		entry, back := iss.entryAt(at), handedAt(iss, at)
		if entry != nil && !back.IsZero() && entry.At.Equal(back) ||
			slices.ContainsFunc(b.history.uncertain[iss.key], func(t time.Time) bool { return !t.After(at) && !t.Before(back) }) {
			return
		}
		b.unreadReentry(iss, at, "native "+l.Msg+" shows a readmission no saved Dispatch observation opens")
	}
}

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
// with no subject. An admission or adoption line ParseLogLine does not read keeps its head.
func ParseCarriedHistoryLine(content []byte) (SourcedLine, LogLine, error) {
	held, parsed, _, err := parseCarriedHistory(content)
	return held, parsed, err
}

// parseCarriedHistory is ParseCarriedHistoryLine with the line's subjects (HistoryFact).
func parseCarriedHistory(content []byte) (SourcedLine, LogLine, []string, error) {
	var held SourcedLine
	if err := decodeStrict(content, &held); err != nil {
		return held, nil, nil, err
	}
	parsed, err := held.parse()
	if err != nil {
		return held, nil, nil, err
	}
	kind, head, issues, err := HistoryFact(held.Line, parsed)
	if err != nil {
		return held, nil, nil, err
	}
	if kind == "" || len(issues) == 0 {
		return held, nil, nil, fmt.Errorf("carried input is no admission, adoption, phase, gate or leave observation with a subject")
	}
	if parsed == nil {
		parsed = head
	}
	return held, parsed, issues, nil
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
