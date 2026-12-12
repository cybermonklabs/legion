package collect

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

type carriedGate struct {
	source               raw.SourcedLine
	issue                string
	eventTime            time.Time
	step, artifact, kind string
}

// carryGate keeps the gate fact the line reads as, where it reads as one: source is the line as
// the carried file holds it, whose bytes it copies, since the pass over the gathered log hands it
// the line in the buffer it reads the next line into. That pass fills SourceSHA256 after the file
// has been read and checked whole.
func (c *collection) carryGate(source raw.SourcedLine, parsed raw.LogLine) {
	key, event, ok := raw.GateFact(parsed)
	if !ok {
		return
	}
	source.Line = bytes.Clone(source.Line)
	c.gates = append(c.gates, carriedGate{source: source, issue: key, eventTime: event.At, step: event.Step, artifact: event.Artifact, kind: event.Kind})
}

// writeCarriedGates keeps the current generation's latest registration of each step and every
// subsequent gate change of that document. Each todo that starts a root's generation fences the
// generations before it (issueFacts.todos). No carried fact names a head or adds work to the git
// phase's ReadWork reading.
func (c *collection) writeCarriedGates() error {
	if !c.gatheredGates {
		return nil
	}
	// A refresh writes the held file again under this collector's rule, from the facts it holds
	// and those the files given now hold: a held line the rule keeps keeps its bytes and its source
	// digest, and a fact the rule of an earlier collector left out comes back where a file given
	// holds it.
	if content, held, err := c.held(raw.RawCarriedGatesFile); err != nil {
		return err
	} else if held {
		added := c.gates
		c.gates = nil
		for _, line := range linesOf(content) {
			source, parsed, err := raw.ParseCarriedGateLine(line)
			if err != nil {
				return fmt.Errorf("collect: %s: %w", raw.RawCarriedGatesFile, err)
			}
			c.carryGate(source, parsed)
		}
		c.gates = append(c.gates, added...)
	}
	slices.SortStableFunc(c.gates, func(a, b carriedGate) int { return a.eventTime.Compare(b.eventTime) })
	type stepKey struct{ issue, step string }
	latest := map[stepKey]int{}
	for i, g := range c.gates {
		facts := c.issues[g.issue]
		if facts == nil {
			continue
		}
		var generation time.Time
		for _, todo := range facts.todos {
			if !todo.at.After(c.reach) {
				generation = todo.at
			}
		}
		if g.eventTime.Before(generation) {
			continue
		}
		if g.kind == "registered" {
			latest[stepKey{g.issue, g.step}] = i
		}
	}
	starts := map[string]map[string]time.Time{}
	for key, i := range latest {
		g := c.gates[i]
		if starts[key.issue] == nil {
			starts[key.issue] = map[string]time.Time{}
		}
		starts[key.issue][g.artifact] = g.eventTime
	}
	var lines []json.RawMessage
	seen := map[[sha256.Size]byte]bool{}
	for _, g := range c.gates {
		since, registered := starts[g.issue][g.artifact]
		if !registered || g.eventTime.Before(since) {
			continue
		}
		identity, err := lineIdentity(g.source.Line)
		if err != nil {
			return err
		}
		if seen[identity] {
			continue
		}
		seen[identity] = true
		lines = append(lines, g.source.Encode())
	}
	return c.putCarried(raw.RawCarriedGatesFile, lines)
}

// putCarried writes the carried file name of the raw directory, one line a fact, and the marker
// beside it. A carry with no lines writes no file, except where the directory holds the file: it
// still belongs to the directory, even where a later generation or release cleared it.
func (c *collection) putCarried(name string, lines []json.RawMessage) error {
	if len(lines) == 0 && !c.takes(name) {
		return nil
	}
	if err := c.putLines(name, lines, true); err != nil {
		return err
	}
	if c.out != "" {
		return c.writeMarker()
	}
	return nil
}
