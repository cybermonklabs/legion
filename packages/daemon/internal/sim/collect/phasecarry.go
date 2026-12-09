package collect

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

type carriedPhaseMove struct {
	at     time.Time
	order  uint64
	tree   string
	source *raw.SourcedLine // nil is a tombstone, even when an older file is visited later
	digest *string
	seen   map[[sha256.Size]byte]bool
}

// carryPhase compares recorded times and retains stable equal-time order, including duplicate
// suppression, as carrySlots does. Tree exits fence members as well as their root. Hold releases
// invalidate an earlier physical observation: the carry must not guess the held-from phase.
func (c *collection) carryPhase(line []byte, parsed raw.LogLine, digest *string) error {
	var issue, tree string
	physical, treeExit := false, false
	switch l := parsed.(type) {
	case raw.PhaseChanged:
		issue, tree, physical = l.Issue, l.Tree, l.To != raw.PhaseDone
		treeExit = l.To == raw.PhaseDone && l.Issue == l.Tree
	case raw.LeftWorkflow:
		issue, treeExit = l.Issue, l.Issue == l.Tree
	case raw.HoldReleased:
		issue = l.Issue
	case raw.RootHandedOver:
		issue, treeExit = l.Issue, true
	case raw.RootJoined:
		issue, treeExit = l.Issue, true
	case raw.TreeLingers:
		issue, treeExit = l.Tree, true
	case raw.LingerClosed:
		issue, treeExit = l.Tree, true
	default:
		return nil
	}
	if c.phases == nil {
		c.phases = map[string]carriedPhaseMove{}
		c.phaseExits = map[string]carriedPhaseMove{}
	}
	moves := c.phases
	if treeExit {
		moves = c.phaseExits
	}
	held := moves[issue]
	at := parsed.Head().Time
	if at.Before(held.at) {
		return nil
	}
	identity, err := lineIdentity(line)
	if err != nil {
		return err
	}
	if at.After(held.at) {
		clear(held.seen)
		held.at = at
	}
	if held.seen[identity] {
		return nil
	}
	if held.seen == nil {
		held.seen = map[[sha256.Size]byte]bool{}
	}
	held.seen[identity] = true
	c.phaseOrder++
	held.order, held.tree, held.source, held.digest = c.phaseOrder, tree, nil, nil
	if physical {
		held.source = &raw.SourcedLine{Line: bytes.Clone(line)}
		held.digest = digest
	}
	moves[issue] = held
	return nil
}

// writeCarriedPhases recomputes from gathered files, never from a previous carry that may lack
// an exit. Dispatch's retained generation boundaries fence both an issue and its owning tree;
// an in-workflow retry contributes no such boundary (issueFacts.todos).
func (c *collection) writeCarriedPhases() error {
	var lines []json.RawMessage
	for _, issue := range sortedKeys(c.phases) {
		held := c.phases[issue]
		if held.source == nil || c.issues[issue] == nil {
			continue
		}
		fenced := false
		for index, key := range [2]string{issue, held.tree} {
			if index == 1 && key == issue {
				continue
			}
			exit := c.phaseExits[key]
			if exit.at.After(held.at) || exit.at.Equal(held.at) && exit.order > held.order {
				fenced = true
			}
			if facts := c.issues[key]; facts != nil {
				for _, todo := range facts.todos {
					if !todo.After(c.reach) && todo.After(held.at) {
						fenced = true
					}
				}
			}
		}
		if fenced {
			continue
		}
		held.source.SourceSHA256 = *held.digest
		lines = append(lines, held.source.Encode())
	}
	if len(lines) == 0 && !c.takes(raw.RawCarriedPhasesFile) {
		return nil
	}
	if err := c.putLines(raw.RawCarriedPhasesFile, lines, true); err != nil {
		return err
	}
	if c.out != "" {
		return c.writeMarker()
	}
	return nil
}
