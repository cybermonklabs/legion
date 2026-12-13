package collect

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A pass's surviving grants share one owned payload and the digest filled only after the
// complete gathered file has been drained and checked. Superseded grants retain no payload.
type carriedSlotSource struct {
	line   json.RawMessage
	digest *string
}

type carriedSlotMove struct {
	at time.Time
	// seq is the gathered place of the move that stands: among moves at at, the latest-gathered
	// one stands, whatever order the carry receives them in.
	seq    int
	source *carriedSlotSource // nil is a release, retained to fence older grants in later files
	// Only identities at at are needed: older copies cannot change the latest move. The two
	// bits distinguish a pass's release and grant without deduplicating its other issues.
	seen map[[sha256.Size]byte]uint8
}

// carrySlots keeps only the latest move of each issue, comparing recorded times rather than
// traversal order. Equal-time moves retain the gathered order, seq being the line's place in it,
// with releases before grants within a pass. Passed candidates move no slot. A surviving pass
// payload is copied only once.
func (c *collection) carrySlots(line []byte, parsed raw.LogLine, digest *string, seq int) error {
	var source *carriedSlotSource
	var identity [sha256.Size]byte
	identified := false
	move := func(issue string, given bool) error {
		if c.slots == nil {
			c.slots = map[string]carriedSlotMove{}
		}
		at := parsed.Head().Time
		held := c.slots[issue]
		if at.Before(held.at) {
			return nil
		}
		if !identified {
			var err error
			identity, err = lineIdentity(line)
			if err != nil {
				return err
			}
			identified = true
		}
		if at.After(held.at) {
			clear(held.seen)
			held.at, held.seq = at, seq
		}
		mask := uint8(1)
		if given {
			mask = 2
		}
		if held.seen[identity]&mask != 0 {
			return nil
		}
		if held.seen == nil {
			held.seen = map[[sha256.Size]byte]uint8{}
		}
		held.seen[identity] |= mask
		if seq < held.seq {
			c.slots[issue] = held
			return nil
		}
		held.seq = seq
		held.source = nil
		if given {
			if source == nil {
				source = &carriedSlotSource{line: bytes.Clone(line), digest: digest}
			}
			held.source = source
		}
		c.slots[issue] = held
		return nil
	}
	switch l := parsed.(type) {
	case raw.SlotTaken:
		return move(l.Issue, true)
	case raw.SlotReleased:
		return move(l.Issue, false)
	case raw.PassMovedSlots:
		for _, taken := range l.Taken {
			if err := move(taken.Issue, false); err != nil {
				return err
			}
		}
		for _, given := range l.Given {
			if err := move(given.Issue, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeCarriedSlots recomputes from the supplied gathered files alone: a held carry is no
// substitute for a later release those files now record. An existing empty file remains owned.
func (c *collection) writeCarriedSlots() error {
	if !c.gatheredSlots {
		return nil
	}
	var records []raw.CarriedSlotLine
	bySource := map[*carriedSlotSource]int{}
	for _, issue := range sortedKeys(c.slots) {
		held := c.slots[issue]
		if held.source == nil {
			continue
		}
		i, found := bySource[held.source]
		if !found {
			i = len(records)
			bySource[held.source] = i
			records = append(records, raw.CarriedSlotLine{
				SourcedLine: raw.SourcedLine{SourceSHA256: *held.source.digest, Line: held.source.line},
			})
		}
		records[i].Issues = append(records[i].Issues, issue)
	}
	lines := make([]json.RawMessage, 0, len(records))
	for _, record := range records {
		lines = append(lines, record.Encode())
	}
	return c.putCarried(raw.RawCarriedSlotsFile, lines)
}
