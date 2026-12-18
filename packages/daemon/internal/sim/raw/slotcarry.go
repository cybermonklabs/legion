package raw

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// RawCarriedSlotsFile holds outstanding pre-reach grants, grouped by their sourced line.
const RawCarriedSlotsFile = "carried/slots.jsonl"

// CarriedSlotLine selects the issues still holding grants from one sourced slot line. A pass can
// grant several issues slots; its payload is stored once, without replaying any unselected move.
type CarriedSlotLine struct {
	SourcedLine
	Issues []string `json:"issues"`
}

// Encode retains the source payload's bytes, including its spacing and escapes.
func (held CarriedSlotLine) Encode() json.RawMessage {
	issues, _ := json.Marshal(held.Issues)
	encoded := make([]byte, 0, len(issues)+len(held.SourceSHA256)+len(held.Line)+48)
	encoded = append(encoded, `{"issues":`...)
	encoded = append(encoded, issues...)
	encoded = append(encoded, ',')
	return append(appendSourcedLine(encoded, held.SourcedLine), '}')
}

// ParseCarriedSlotLine refuses an invalid source digest or any issue the line did not grant a slot.
func ParseCarriedSlotLine(content []byte) (CarriedSlotLine, LogLine, error) {
	var held CarriedSlotLine
	if err := decodeStrict(content, &held); err != nil {
		return held, nil, err
	}
	line, err := held.SourcedLine.parse()
	if err != nil {
		return held, nil, err
	}
	if len(held.Issues) == 0 {
		return held, nil, fmt.Errorf("carried input selects no slot grant")
	}
	grants := slotGrants(line)
	seen := make(map[string]bool, len(held.Issues))
	for _, issue := range held.Issues {
		if _, granted := grants[issue]; issue == "" || !granted || seen[issue] {
			return held, nil, fmt.Errorf("carried input has an invalid or repeated slot grant for %q", issue)
		}
		seen[issue] = true
	}
	return held, line, nil
}

func slotGrants(line LogLine) map[string]string {
	grants := map[string]string{}
	switch l := line.(type) {
	case SlotTaken:
		grants[l.Issue] = ""
	case PassMovedSlots:
		for _, given := range l.Given {
			grants[given.Issue] = given.Kind
		}
	}
	return grants
}

type carriedSlot struct {
	issue, kind, sourceSHA256 string
	at                        time.Time
}

// seedCarriedSlots runs after ordinary data has populated the issue map and before slot moves
// become spans. It deliberately bypasses onLine and never invents a carried-only issue.
func (b *traceBuilder) seedCarriedSlots(carried []carriedSlot) {
	var moved map[string]bool
	for _, held := range carried {
		iss := b.t.issues[held.issue]
		if iss == nil {
			// A release-only issue is not in the map until spans reads its ordinary move.
			if moved == nil {
				moved = map[string]bool{}
				for _, moves := range [][]slotMove{b.t.slots, b.buffered} {
					for _, move := range moves {
						moved[move.issue] = true
					}
				}
			}
			if moved[held.issue] {
				iss = b.issue(held.issue)
			}
		}
		if iss == nil {
			b.unplaced("slot", held.issue, "pre-reach grant at %s from source sha256 %s has no issue in the recorded window",
				held.at.Format(time.RFC3339Nano), held.sourceSHA256)
			continue
		}
		iss.slots = append(iss.slots, window.SlotSpan{Start: b.t.start, Before: true, Kind: held.kind})
	}
}
