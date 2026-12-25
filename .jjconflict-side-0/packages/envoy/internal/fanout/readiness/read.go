// Package fanoutready reads fan-out's readiness entry, the key readiness of the bucket envoy_fanout,
// which fan-out's owner of partition 0 puts every five minutes while every partition has an owner,
// and answers whether fan-out owns its partitions.
package fanoutready

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// Bucket is fan-out's bucket, whose stream is KV_<Bucket>.
	Bucket = "envoy_fanout"
	// Key is the readiness entry's key in Bucket.
	Key = "readiness"
	// Freshness is how long before a read an entry may have been stored and still count: two of
	// partition 0's five-minute puts, so one missed put does not read as not owned, plus the bound on
	// the skew between the reader's clock and the server's that stored it.
	Freshness = 10*time.Minute + contracts.ClockSkewBound
)

// Ownership is a read's answer: whether fan-out owns its partitions, and where it does not, why.
type Ownership struct {
	Owned  bool
	Reason string
}

// Read reads only Key through its subject-form direct get (bus.Client.DirectLastBySubject). Any
// replica may answer, so an older answer must meet the same freshness and ownership checks as every
// other entry. An entry is owned only while its stored time is within Freshness and its health body
// names fan-out and lists each partition once, with every listed owner, the router included,
// active. Missing, refused or malformed answers are not owned with a reason. A connection failure
// is returned as an error. Read keeps nothing from one call to the next; a caller that reads again
// until the entry is owned reads through one Reader.
func Read(ctx context.Context, conn *bus.Client, now time.Time) (Ownership, error) {
	return new(Reader).Read(ctx, conn, now)
}

// Reader is Read across a caller's retries: it keeps the highest sequence of an entry any of its
// reads answered, and answers an entry stored below it as an older entry, not owned, since only a
// copy of the bucket's stream that is behind answers one. So a retry that such a copy answers never
// passes on an entry older than one an earlier read refused. The zero Reader has seen no entry. A
// Reader serves one caller's reads in turn, not reads at once.
type Reader struct {
	seen uint64
}

// Read is the package's Read, judging the entry also against the highest sequence the reader has
// seen, which an entry above it raises before any other check.
func (r *Reader) Read(ctx context.Context, conn *bus.Client, now time.Time) (Ownership, error) {
	subject := "$KV." + Bucket + "." + Key
	entry, err := conn.DirectLastBySubject(ctx, "KV_"+Bucket, subject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return notOwned("fan-out's readiness entry %s answered no entry: %v", subject, err)
	case errors.Is(err, bus.ErrDirectGetRefused):
		return notOwned("the read of fan-out's readiness entry %s was refused: %v", subject, err)
	case errors.Is(err, bus.ErrBadDirectGet):
		return notOwned("fan-out's readiness entry %s answered no stored entry: %v", subject, err)
	case err != nil:
		return Ownership{}, err
	}
	if entry.Sequence < r.seen {
		return notOwned("fan-out's readiness entry answered at %d is older than the entry at %d an earlier read answered", entry.Sequence, r.seen)
	}
	r.seen = entry.Sequence
	if age := now.Sub(entry.Time); age > Freshness {
		return notOwned("fan-out's readiness entry was stored at %s, %s before %s, older than %s", entry.Time.UTC().Format(time.RFC3339), age, now.UTC().Format(time.RFC3339), Freshness)
	}
	var body listenerwire.Health
	if err := json.Unmarshal(entry.Data, &body); err != nil {
		return notOwned("fan-out's readiness entry at %d does not decode as a health body: %v", entry.Sequence, err)
	}
	if body.Service != listenerwire.FanoutReadinessService {
		return notOwned("fan-out's readiness entry at %d names the service %q, not %s", entry.Sequence, body.Service, listenerwire.FanoutReadinessService)
	}
	if body.Partitions < 1 {
		return notOwned("fan-out's readiness entry at %d carries no partition count", entry.Sequence)
	}
	if body.Partitions > native.FanoutMaxPartitions {
		return notOwned("fan-out's readiness entry at %d carries %d partitions, above the %d of native.FanoutMaxPartitions", entry.Sequence, body.Partitions, native.FanoutMaxPartitions)
	}
	if len(body.OwnerPhases) == 0 {
		return notOwned("fan-out's readiness entry at %d lists no slot's owner phase", entry.Sequence)
	}
	if len(body.OwnerPhases) > native.FanoutMaxPartitions+1 {
		return notOwned("fan-out's readiness entry at %d lists %d owner phases, above the %d of native.FanoutMaxPartitions partitions and %s", entry.Sequence, len(body.OwnerPhases), native.FanoutMaxPartitions+1, listenerwire.FanoutRouterSlot)
	}
	listed := make(map[string]bool, len(body.OwnerPhases))
	partitions := 0
	for _, slot := range body.OwnerPhases {
		isPartition := partitionSlot(slot.Slot, body.Partitions)
		if !isPartition && slot.Slot != listenerwire.FanoutRouterSlot {
			return notOwned("fan-out's readiness entry at %d lists the slot %q, neither a partition of 0 to %d nor %s", entry.Sequence, slot.Slot, body.Partitions-1, listenerwire.FanoutRouterSlot)
		}
		if listed[slot.Slot] {
			return notOwned("fan-out's readiness entry at %d lists the slot %s twice", entry.Sequence, slot.Slot)
		}
		listed[slot.Slot] = true
		if isPartition {
			partitions++
		}
		if slot.Phase != listenerwire.FanoutReadinessActive {
			return notOwned("fan-out's readiness entry at %d lists the slot %s's owner in phase %q, not %s", entry.Sequence, slot.Slot, slot.Phase, listenerwire.FanoutReadinessActive)
		}
	}
	if partitions < body.Partitions {
		for p := 0; ; p++ {
			if !listed[strconv.Itoa(p)] {
				return notOwned("fan-out's readiness entry at %d lists no owner phase of partition %d of %d", entry.Sequence, p, body.Partitions)
			}
		}
	}
	return Ownership{Owned: true}, nil
}

// partitionSlot reports whether token is the decimal form of a partition of 0 to partitions-1,
// written with no sign and no leading zero.
func partitionSlot(token string, partitions int) bool {
	partition, err := strconv.Atoi(token)
	return err == nil && partition >= 0 && partition < partitions && strconv.Itoa(partition) == token
}

func notOwned(format string, args ...any) (Ownership, error) {
	return Ownership{Reason: fmt.Sprintf(format, args...)}, nil
}
