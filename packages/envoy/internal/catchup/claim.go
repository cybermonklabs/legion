package catchup

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A chain record, a term marker or a validation record at X that names Q claims that its subject
// holds no message between Q and X. Where the record names a Q other than 0 on ENVOY_MAILBOXES,
// or on a stream that denies deletes and message TTLs, the leader checked that claim when the
// record landed: a write that expects Q lands only where the leader reads Q as the subject's last
// sequence, and only a last message that leaves while older ones stay makes nats-server recompute
// that sequence from an offset it does not check. Every other record is checked here, since a
// write that expects 0, or a recomputed last sequence, can pass over a message the leader cannot
// read (nats-io/nats-server#9072).

// claimResult is what a record's claim settles: Holds where its subject holds no message between
// the sequence Q it names and its own sequence X; otherwise the record is a race write, which
// proves nothing, and a walk goes on from RaceFrom, the subject's last message before X in the
// complete scan.
type claimResult struct {
	Holds    bool
	RaceFrom uint64
}

// errClaimUnavailable is wrapped by the error of a claim whose scan claimShortfalls readings in a
// row left short of complete: the reader answers unavailable.
var errClaimUnavailable = errors.New("catch-up could not settle a record's claim")

// claimShortfalls is how many readings in a row may leave a claim's scan short before the claim
// answers unavailable, whatever the stream's last sequence does: a message stored between a
// reading's two samples falls short once, and a fault that persists would hold the reader for ever.
const claimShortfalls = 3

// claimsKept bounds the settled claims a replica keeps. Past it the replica forgets them all,
// which costs only a scan again of a claim read later.
const claimsKept = 4096

// claimKey names one settled claim: the stream, its identity and the record's sequence.
type claimKey struct {
	stream, identity string
	x                uint64
}

// settledClaims are the claims a replica has settled, each kept for the stream's identity and the
// record, so a second read of one makes no second scan.
type settledClaims struct {
	mu   sync.Mutex
	kept map[claimKey]claimResult
}

func (c *settledClaims) get(key claimKey) (claimResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	result, ok := c.kept[key]
	return result, ok
}

func (c *settledClaims) keep(key claimKey, result claimResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.kept == nil || len(c.kept) >= claimsKept {
		c.kept = map[claimKey]claimResult{}
	}
	c.kept[key] = result
}

// settleClaim settles the claim of the record at x on subject of stream that names q, read at the
// stream's leader on conn. A caller passes every record it meets, since the claim decides itself
// which it scans. A record that names a q other than 0 on ENVOY_MAILBOXES, or on a stream whose
// STREAM.INFO reading denies deletes and message TTLs, holds with no scan. Any other is checked by a
// complete scan of its subject (claimScan), kept for the stream's identity and x. Three readings in
// a row that leave the scan short count the subject on envoy_unreadable_subject_total and answer an
// error wrapping errClaimUnavailable, which is not kept, so the next read scans again.
func (s *Service) settleClaim(ctx context.Context, conn *bus.Client, stream, subject string, x, q uint64) (claimResult, error) {
	if q != 0 && stream == native.MailboxStream {
		return claimResult{Holds: true}, nil
	}
	info, err := conn.StreamStatus(ctx, stream, "")
	if err != nil {
		return claimResult{}, fmt.Errorf("read %s to settle the claim of %d on %s: %w", stream, x, subject, err)
	}
	if q != 0 && info.DeniesDeletes && !info.AllowsMessageTTL {
		return claimResult{Holds: true}, nil
	}
	key := claimKey{stream: stream, identity: info.ID, x: x}
	if result, ok := s.claims.get(key); ok {
		return result, nil
	}
	for range claimShortfalls {
		stored, complete, err := s.claimScan(ctx, conn, stream, subject, info.ID, x)
		if err != nil {
			return claimResult{}, err
		}
		if !complete {
			continue
		}
		result := claimOf(stored, x, q)
		if info.ID != "" {
			s.claims.keep(key, result)
		}
		return result, nil
	}
	s.countUnreadable(stream)
	return claimResult{}, fmt.Errorf("%w: the scan of %s in %s fell short of the subject's count at %d readings in a row", errClaimUnavailable, subject, stream, claimShortfalls)
}

// claimScan scans subject of stream at its leader on conn from its first message to the last it
// holds, takes a reading of the subject's count and the stream's last sequence L (claimReading),
// and scans on through L. The scan is complete where the reading is of the stream's identity, L is
// at or above both x and the last message scanned, so that a server holding only an older part of
// the stream cannot match a scan it does not cover, and the count equals the scanned messages at or
// below L that a second read by sequence still finds, so that a message the scan passed over stays
// in the count alone. A "no message" at that second read counts the message as gone. It answers
// those messages still found, in order, and whether the scan is complete.
func (s *Service) claimScan(ctx context.Context, conn *bus.Client, stream, subject, identity string, x uint64) ([]uint64, bool, error) {
	var scanned []uint64
	from := uint64(1)
	scan := func(through uint64) error {
		for from <= through {
			msg, err := conn.NextBySubject(ctx, stream, subject, from)
			if errors.Is(err, bus.ErrNoMessage) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("scan %s of %s from %d to settle the claim of %d: %w", subject, stream, from, x, err)
			}
			if msg.Sequence > through {
				return nil
			}
			scanned = append(scanned, msg.Sequence)
			from = msg.Sequence + 1
		}
		return nil
	}
	if err := scan(^uint64(0)); err != nil {
		return nil, false, err
	}
	reading, err := s.claimReading(ctx, conn, stream, subject)
	if err != nil {
		return nil, false, fmt.Errorf("read %s's count of %s to settle the claim of %d: %w", stream, subject, x, err)
	}
	last := reading.LastSequence
	if reading.ID != identity || last < x || (len(scanned) > 0 && last < scanned[len(scanned)-1]) {
		return nil, false, nil
	}
	if err := scan(last); err != nil {
		return nil, false, err
	}
	var stored []uint64
	for _, seq := range scanned {
		if seq > last {
			break
		}
		_, err := conn.MessageAt(ctx, stream, seq)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
		case err != nil:
			return nil, false, fmt.Errorf("read the message at %d of %s again to settle the claim of %d: %w", seq, stream, x, err)
		default:
			stored = append(stored, seq)
		}
	}
	return stored, reading.Subjects[subject] == uint64(len(stored)), nil
}

// claimReading is the reading a claim's scan takes: the leader's STREAM.INFO of stream filtered on
// subject, read on conn, or a test's answer in its place (hooks.claimReading).
func (s *Service) claimReading(ctx context.Context, conn *bus.Client, stream, subject string) (bus.StreamStatus, error) {
	read := func() (bus.StreamStatus, error) { return conn.StreamStatus(ctx, stream, subject) }
	if answer := s.hooks.claimReading; answer != nil {
		return answer(ctx, stream, subject, read)
	}
	return read()
}

// claimOf is the claim of the record at x that names q, on a complete scan that found the messages
// stored, in order: a race write from the last of them before x where that lies above q, and a
// claim that holds otherwise.
func claimOf(stored []uint64, x, q uint64) claimResult {
	var before uint64
	for _, seq := range stored {
		if seq >= x {
			break
		}
		before = seq
	}
	if before > q {
		return claimResult{RaceFrom: before}
	}
	return claimResult{Holds: true}
}
