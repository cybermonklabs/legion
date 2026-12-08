package raw

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// RawCarriedGatesFile holds pre-reach gate facts apart from the log of work in the reach.
const RawCarriedGatesFile = "carried/gates.jsonl"

// CarriedGateLine retains one gate line verbatim and the sha256 of its gathered source file.
// The raw manifest also checks the digest of the carried file itself.
type CarriedGateLine struct {
	SourceSHA256 string          `json:"sourceSha256"`
	Line         json.RawMessage `json:"line"`
}

// ParseCarriedGateLine refuses anything other than a sourced registration, opening or closing.
func ParseCarriedGateLine(content []byte) (CarriedGateLine, LogLine, error) {
	var held CarriedGateLine
	if err := decodeStrict(content, &held); err != nil {
		return held, nil, err
	}
	if sum, err := hex.DecodeString(held.SourceSHA256); err != nil || len(sum) != 32 {
		return held, nil, fmt.Errorf("carried gate has invalid source sha256 %q", held.SourceSHA256)
	}
	line, err := ParseLogLine(held.Line)
	if err != nil {
		return held, nil, err
	}
	if _, _, ok := GateFact(line); !ok {
		return held, nil, fmt.Errorf("carried input is no gate registration, opening or closing")
	}
	return held, line, nil
}

// GateFact is the issue and gate event of a gate line; no verdict is a registration.
func GateFact(line LogLine) (string, window.GateEvent, bool) {
	if line == nil {
		return "", window.GateEvent{}, false
	}
	at := line.Head().Time
	switch l := line.(type) {
	case GateRegistered:
		return l.Issue, window.GateEvent{At: at, Kind: "registered", Artifact: l.Artifact, Step: l.Step, Version: l.Version, Open: l.Open, ChangesRequested: l.ChangesRequested}, true
	case GateOpened:
		return l.Issue, window.GateEvent{At: at, Kind: "opened", Artifact: l.Artifact, Version: l.Version, Open: true, Event: l.Event}, true
	case GateClosed:
		return l.Issue, window.GateEvent{At: at, Kind: "closed", Artifact: l.Artifact, Version: l.Version, Event: l.Event}, true
	}
	return "", window.GateEvent{}, false
}

// gateLine deliberately bypasses onLine: pre-reach facts change no boot, last line or down span.
func (b *traceBuilder) gateLine(line LogLine) {
	if key, event, ok := GateFact(line); ok {
		iss := b.issue(key)
		iss.gates = append(iss.gates, event)
	}
}

// requiredGateSteps is the design steps the deployment gates, the spec step where it names none.
func (t *traceResult) requiredGateSteps() []string {
	if len(t.gateSteps) == 0 {
		return []string{DesignStepSpec}
	}
	return t.gateSteps
}

// registeredStep is the design step a registration registers, the spec step where it names none.
func registeredStep(g window.GateEvent) string {
	if g.Step == "" {
		return DesignStepSpec
	}
	return g.Step
}

func (b *traceBuilder) unreadGateHistory() {
	steps := b.t.requiredGateSteps()
	for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
		root := b.t.issues[key]
		entry := root.entryAt(b.t.start)
		standing := root.visitAt(b.t.start)
		if entry == nil || entry.TreeAt(b.t.start) != key || standing == nil ||
			!entry.At.Before(b.t.start) && !standing.before {
			continue
		}
		for _, step := range steps {
			if slices.ContainsFunc(root.gates, func(g window.GateEvent) bool {
				return g.Kind == "registered" && registeredStep(g) == step && !g.At.Before(entry.At) && !g.At.After(b.t.start)
			}) {
				continue
			}
			b.t.unplaced = append(b.t.unplaced, window.UnreadableInput{Kind: "gate-history", Subject: key, Reason: "missing-registration", Detail: fmt.Sprintf("no registration for design step %s of generation %d before log reach %s; generation entered %s", step, entry.Generation, b.t.start.Format(time.RFC3339Nano), entry.At.Format(time.RFC3339Nano))})
		}
	}
}
