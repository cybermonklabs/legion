package collect

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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
	// line is the move's own line where it carries no physical phase (an exit or a tombstone),
	// kept under a native-evidence migration alone, whose report names the line that fenced or
	// invalidated each phase it drops; digest is then the sha256 of the line's source.
	line json.RawMessage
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
	held.order, held.tree, held.source, held.digest, held.line = c.phaseOrder, tree, nil, nil, nil
	switch {
	case physical:
		held.source = &raw.SourcedLine{Line: bytes.Clone(line)}
		held.digest = digest
	case c.cfg.NativeEvidenceManifest != "":
		held.line, held.digest = bytes.Clone(line), digest
	}
	moves[issue] = held
	return nil
}

// writeCarriedPhases recomputes from gathered files, never from a previous carry that may lack
// an exit. Dispatch's retained generation boundaries fence both an issue and its owning tree;
// an in-workflow retry contributes no such boundary (issueFacts.todos). Under a native-evidence
// migration it tells what changed of the file the directory held (nativeMigration.tellPhases).
func (c *collection) writeCarriedPhases() error {
	var lines []json.RawMessage
	var carried map[string]json.RawMessage
	var dropped map[string]CarriedPhaseRejection
	if c.native != nil {
		carried, dropped = map[string]json.RawMessage{}, map[string]CarriedPhaseRejection{}
	}
	for _, issue := range sortedKeys(c.phases) {
		held := c.phases[issue]
		var line json.RawMessage
		if held.source != nil && c.native != nil {
			held.source.SourceSHA256 = *held.digest
			line = held.source.Encode()
		}
		if held.source == nil || c.issues[issue] == nil {
			if dropped != nil {
				dropped[issue] = CarriedPhaseRejection{Issue: issue, Candidate: line, Why: uncarriedPhase(held)}
			}
			continue
		}
		if fence, fenced := c.carryFence(issue, held); fenced {
			if dropped != nil {
				dropped[issue] = CarriedPhaseRejection{Issue: issue, Candidate: line, Why: fence.String()}
			}
			continue
		}
		if line == nil {
			held.source.SourceSHA256 = *held.digest
			line = held.source.Encode()
		}
		lines = append(lines, line)
		if carried != nil {
			carried[issue] = line
		}
	}
	if c.native != nil {
		c.native.tellPhases(c.stderr(), carried, dropped)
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

// phaseFence is what fences a physical phase carried to the reach: a later exit of its issue
// or of the issue's tree, or a todo of Dispatch at or before the reach that started a later
// generation of either (todo).
type phaseFence struct {
	key          string
	exit         carriedPhaseMove
	todo         time.Time
	event        json.RawMessage
	sourceSHA256 string
}

// carryFence is the first fence of the issue's carried phase held, and whether one fences it.
func (c *collection) carryFence(issue string, held carriedPhaseMove) (phaseFence, bool) {
	for index, key := range [2]string{issue, held.tree} {
		if index == 1 && key == issue {
			continue
		}
		exit := c.phaseExits[key]
		if exit.at.After(held.at) || exit.at.Equal(held.at) && exit.order > held.order {
			return phaseFence{key: key, exit: exit}, true
		}
		if facts := c.issues[key]; facts != nil {
			for index, todo := range facts.todos {
				if !todo.After(c.reach) && todo.After(held.at) {
					fence := phaseFence{key: key, todo: todo}
					if c.native != nil {
						fence.event = facts.todoEvents[index]
						fence.sourceSHA256 = c.finished.Files[rawPath(raw.RawEventsDir, key+".jsonl")]
					}
					return fence, true
				}
			}
		}
	}
	return phaseFence{}, false
}

// String names the fence as a migration's report does: the exit's own line with its source's
// sha256, or the Dispatch event of the todo.
func (f phaseFence) String() string {
	if !f.todo.IsZero() {
		return fmt.Sprintf("fenced by the Dispatch event of %s at %s, %s of the saved events source of sha256 %s, "+
			"a todo from no status or from one out of the workflow, which starts a later generation",
			f.key, f.todo.UTC().Format(time.RFC3339Nano), f.event, f.sourceSHA256)
	}
	return "fenced by the later exit " + movedBy(f.exit)
}

// uncarriedPhase is why the carry holds no phase of an issue whose latest move before the reach
// carries none, or whose events no read of the collection holds.
func uncarriedPhase(held carriedPhaseMove) string {
	if held.source == nil {
		return "invalidated by its latest move before the reach, " + movedBy(held)
	}
	return "its issue's events are no input of the window"
}

// movedBy is a move's own line with the sha256 of its source, as a migration keeps it.
func movedBy(move carriedPhaseMove) string {
	if move.line == nil || move.digest == nil {
		return "of no kept line"
	}
	return fmt.Sprintf("%s of the source of sha256 %s", move.line, *move.digest)
}
