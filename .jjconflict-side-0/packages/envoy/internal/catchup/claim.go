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

// errClaimUnavailable is wrapped by the error of a claim that cannot be settled now: its scan fell
// short claimShortfalls readings in a row, its stream took another identity after the record was
// read, or the read ended while another read's scan of it ran. The reader answers unavailable, and
// nothing is kept, so the next read settles it again.
var errClaimUnavailable = errors.New("catch-up could not settle a record's claim")

// claimShortfalls is how many readings in a row may leave a claim's scan short before the claim
// answers unavailable, whatever the stream's last sequence does: a message stored between a
// reading's two samples falls short once, and a fault that persists would hold the reader for ever.
const claimShortfalls = 3

// claimKey names one settled claim: the stream, its identity and the record's sequence.
type claimKey struct {
	stream, identity string
	x                uint64
}

// settledClaims are the claims a replica settles, each by the stream's identity and the record, so
// a second read of one makes no second scan: the first answer that settled each, kept while the
// record can still be read, and each scan that runs, which a read of the same claim waits for.
// Each scan takes a number as it begins, after the reading of its stream's identity that it was
// begun under and before its own readings that check that identity, so a scan of an identity a
// restore ended numbers below every scan of the identity that restore gave. generations holds, for
// each stream, the identity whose answers are kept and the number of the scan that first kept one:
// a scan of another identity that ends with a higher number retires the stream's kept answers, and
// one that ends with a lower number keeps nothing and retires nothing.
type settledClaims struct {
	mu          sync.Mutex
	kept        map[claimKey]claimResult
	scanning    map[claimKey]*claimScanning
	scans       uint64
	generations map[string]claimGeneration
}

type claimGeneration struct {
	identity string
	scan     uint64
}

type claimScanning struct {
	done    chan struct{}
	result  claimResult
	err     error
	waiters int
	number  uint64
}

func (c *settledClaims) begin(key claimKey) (result claimResult, ok bool, scan *claimScanning, mine bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if kept, found := c.kept[key]; found {
		return kept, true, nil, false
	}
	if running := c.scanning[key]; running != nil {
		running.waiters++
		return claimResult{}, false, running, false
	}
	if c.scanning == nil {
		c.scanning = map[claimKey]*claimScanning{}
	}
	c.scans++
	scan = &claimScanning{done: make(chan struct{}), number: c.scans}
	c.scanning[key] = scan
	return claimResult{}, false, scan, true
}

func (c *settledClaims) end(key claimKey, scan *claimScanning, result claimResult, err error, first uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.scanning, key)
	scan.result, scan.err = result, err
	close(scan.done)
	if err != nil || key.identity == "" {
		return
	}
	switch generation := c.generations[key.stream]; {
	case generation.identity == key.identity:
	case scan.number > generation.scan:
		for kept := range c.kept {
			if kept.stream == key.stream {
				delete(c.kept, kept)
			}
		}
		if c.generations == nil {
			c.generations = map[string]claimGeneration{}
		}
		c.generations[key.stream] = claimGeneration{identity: key.identity, scan: scan.number}
	default:
		return
	}
	if _, ok := c.kept[key]; ok {
		return
	}
	for kept := range c.kept {
		if kept.stream == key.stream && kept.x < first {
			delete(c.kept, kept)
		}
	}
	if c.kept == nil {
		c.kept = map[claimKey]claimResult{}
	}
	c.kept[key] = result
}

func (scan *claimScanning) wait(ctx context.Context) (claimResult, error) {
	select {
	case <-scan.done:
		if scan.err != nil {
			return claimResult{}, fmt.Errorf("the scan of the claim that the read waited for: %w", scan.err)
		}
		return scan.result, nil
	case <-ctx.Done():
		return claimResult{}, fmt.Errorf("%w: the read ended while another read scanned the claim: %w", errClaimUnavailable, ctx.Err())
	}
}

// settleClaim settles the claim of the record at x on subject of stream that names q, which the
// caller read at the stream's leader on conn under the stream's identity identity, read before the
// record. A caller passes every record it meets, since the claim decides itself which it scans. A
// stream whose STREAM.INFO reading names another identity has been restored since, so the claim
// answers unavailable and keeps nothing: a record of one identity never settles a claim under
// another. A record that names a q other than 0 on ENVOY_MAILBOXES, or on a stream whose reading
// denies deletes and message TTLs, holds with no scan. Any other is checked by a complete scan of
// its subject (claimScan), which one read of a claim on the replica runs while each other read of
// it waits for that scan's answer, and whose answer is kept for the identity and x. Three readings
// in a row that leave the scan short count the subject on envoy_unreadable_subject_total and answer
// an error wrapping errClaimUnavailable, which is not kept, so the next read scans again.
func (s *Service) settleClaim(ctx context.Context, conn *bus.Client, stream, identity, subject string, x, q uint64) (claimResult, error) {
	if q != 0 && stream == native.MailboxStream {
		return claimResult{Holds: true}, nil
	}
	info, err := conn.StreamStatus(ctx, stream, "")
	if err != nil {
		return claimResult{}, fmt.Errorf("read %s to settle the claim of %d on %s: %w", stream, x, subject, err)
	}
	if info.ID != identity {
		return claimResult{}, fmt.Errorf("%w: %s holds the identity %q, not %q, under which the record %d on %s was read", errClaimUnavailable, stream, info.ID, identity, x, subject)
	}
	if q != 0 && info.DeniesDeletes && !info.AllowsMessageTTL {
		return claimResult{Holds: true}, nil
	}
	key := claimKey{stream: stream, identity: identity, x: x}
	kept, ok, scan, mine := s.claims.begin(key)
	switch {
	case ok:
		return kept, nil
	case !mine:
		return scan.wait(ctx)
	}
	result, err := s.scanClaim(ctx, conn, stream, identity, subject, x, q)
	s.claims.end(key, scan, result, err, info.FirstSequence)
	return result, err
}

func (s *Service) scanClaim(ctx context.Context, conn *bus.Client, stream, identity, subject string, x, q uint64) (claimResult, error) {
	for range claimShortfalls {
		stored, complete, err := s.claimScan(ctx, conn, stream, subject, identity, x)
		if err != nil {
			return claimResult{}, err
		}
		if complete {
			return claimOf(stored, x, q), nil
		}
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
// those messages still found, in order, and whether the scan is complete. A message that the leader
// holds and cannot read (bus.ErrUnreadableSubject) ends the scan, which the count then finds short.
func (s *Service) claimScan(ctx context.Context, conn *bus.Client, stream, subject, identity string, x uint64) ([]uint64, bool, error) {
	var scanned []uint64
	from := uint64(1)
	scan := func(through uint64) error {
		for from <= through {
			msg, err := conn.NextBySubject(ctx, stream, subject, from)
			if errors.Is(err, bus.ErrNoMessage) || errors.Is(err, bus.ErrUnreadableSubject) {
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
