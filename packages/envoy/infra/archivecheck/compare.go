// Package archivecheck compares S2-compressed NATS V2 snapshot DATA streams.
// It checks physical message records, not snapshot-start message counts, and
// neither connects to a server nor chooses the caller's expiry clock bounds.
package archivecheck

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"time"
)

// Policy supplies server-time bounds chosen by the caller. A finite deadline at
// or before MustBeAbsentThrough requires absence. A deadline after
// MustBePresentAfter requires presence. Between those bounds, either is allowed,
// but a present record must still match exactly. Equal bounds select one instant.
// Both bounds must be explicit, nonzero instants, in ascending order.
// MaxAge is the stream's configured maximum age; zero disables it. Nats-TTL:
// never disables both per-message expiry and MaxAge for that record.
// No additional automatic deletion markers are permitted.
type Policy struct {
	MustBeAbsentThrough time.Time
	MustBePresentAfter  time.Time
	MaxAge              time.Duration
}

// Snapshot describes one fully read snapshot. DeclaredMessages is the count at
// snapshot start and can exceed Records during concurrent history replacement.
// LastSeq is the exact state upper bound, not the last physical message sequence.
// Consumer entries are framed and skipped; their contents are not compared.
type Snapshot struct {
	LastSeq          uint64
	DeclaredMessages uint64
	Records          uint64
	Consumers        uint64
	ServerTime       time.Time
}

// Observations is returned only after both streams and every record pass.
// Present counts byte-identical corresponding records. Expired counts original
// records due by MustBeAbsentThrough, all absent. InWindow counts originals due
// after that bound and at or before MustBePresentAfter, whether present or absent.
type Observations struct {
	Original Snapshot
	Restored Snapshot
	Present  uint64
	Expired  uint64
	InWindow uint64
}

// ErrExpiredStillPresent means all other checks passed, but at least one record
// due by MustBeAbsentThrough remains. Only this error represents a possible need
// for the caller's approved settle/retry procedure. A loss, mismatch, extra
// record, or invalid archive takes precedence over this error.
var ErrExpiredStillPresent = errors.New("expired record still present")

// Compare merge-joins two compressed DATA streams by sequence, with reusable
// bounded header and payload buffers. It does not close either reader. There is
// no legacy-format fallback and no tolerance for an unexplained last-sequence
// increment, including an increment whose automatic marker already disappeared.
// On any error it returns zero observations, never partial verification results.
func Compare(original, restored io.Reader, policy Policy) (Observations, error) {
	if policy.MustBeAbsentThrough.IsZero() || policy.MustBePresentAfter.IsZero() {
		return Observations{}, errors.New("expiry comparison requires both server-time bounds")
	}
	if policy.MustBeAbsentThrough.After(policy.MustBePresentAfter) {
		return Observations{}, errors.New("expiry comparison server-time bounds are reversed")
	}
	if policy.MaxAge < 0 {
		return Observations{}, errors.New("expiry comparison MaxAge must not be negative")
	}
	if original == nil || restored == nil {
		return Observations{}, errors.New("expiry comparison requires both compressed DATA readers")
	}
	o, err := openSnapshot(original, "original")
	if err != nil {
		return Observations{}, err
	}
	r, err := openSnapshot(restored, "restored")
	if err != nil {
		return Observations{}, err
	}
	if o.observed.LastSeq != r.observed.LastSeq {
		return Observations{}, fmt.Errorf("restored last sequence %d differs from original %d", r.observed.LastSeq, o.observed.LastSeq)
	}
	var result Observations
	var originalBuf, restoredBuf [32 * 1024]byte
	var expiredPresent uint64
	actual, err := r.next()
	if err != nil {
		return Observations{}, err
	}
	for {
		expected, err := o.next()
		if err != nil {
			return Observations{}, err
		}
		if expected == nil {
			break
		}
		ttl, err := messageTTL(o.headers)
		if err != nil {
			return Observations{}, fmt.Errorf("original record sequence %d has invalid Nats-TTL", expected.Sequence)
		}
		absent := expiresBy(expected.Timestamp, ttl, policy.MaxAge, policy.MustBeAbsentThrough)
		optional := !absent && expiresBy(expected.Timestamp, ttl, policy.MaxAge, policy.MustBePresentAfter)
		if absent {
			result.Expired++
		} else if optional {
			result.InWindow++
		}
		if actual != nil && actual.Sequence < expected.Sequence {
			return Observations{}, fmt.Errorf("extra restored record at sequence %d", actual.Sequence)
		}
		if actual == nil || actual.Sequence > expected.Sequence {
			if !absent && !optional {
				return Observations{}, fmt.Errorf("missing unexpired original record at sequence %d", expected.Sequence)
			}
			if err := o.discardPayload(originalBuf[:]); err != nil {
				return Observations{}, err
			}
			continue
		}
		if expected.Name != actual.Name {
			return Observations{}, fmt.Errorf("record sequence %d subject differs", expected.Sequence)
		}
		if expected.Timestamp != actual.Timestamp {
			return Observations{}, fmt.Errorf("record sequence %d timestamp differs", expected.Sequence)
		}
		if expected.HeaderSize != actual.HeaderSize || !bytes.Equal(o.headers, r.headers) {
			return Observations{}, fmt.Errorf("record sequence %d raw headers differ", expected.Sequence)
		}
		if expected.PayloadSize != actual.PayloadSize {
			return Observations{}, fmt.Errorf("record sequence %d body size differs", expected.Sequence)
		}
		for remaining := expected.PayloadSize; remaining > 0; {
			n := int(min(remaining, int64(len(originalBuf))))
			if err := o.readFull(originalBuf[:n]); err != nil {
				return Observations{}, err
			}
			if err := r.readFull(restoredBuf[:n]); err != nil {
				return Observations{}, err
			}
			if !bytes.Equal(originalBuf[:n], restoredBuf[:n]) {
				return Observations{}, fmt.Errorf("record sequence %d body differs", expected.Sequence)
			}
			remaining -= int64(n)
		}
		result.Present++
		if absent && expiredPresent == 0 {
			expiredPresent = expected.Sequence
		}
		actual, err = r.next()
		if err != nil {
			return Observations{}, err
		}
	}
	if actual != nil {
		return Observations{}, fmt.Errorf("extra restored record at sequence %d", actual.Sequence)
	}
	if expiredPresent != 0 {
		return Observations{}, fmt.Errorf("record sequence %d: %w", expiredPresent, ErrExpiredStillPresent)
	}
	result.Original, result.Restored = o.observed, r.observed
	return result, nil
}

// expiresBy compares deadlines without overflowing time.Duration for integer TTLs
// larger than its nanosecond range. Since bound is not before created, unsigned
// subtraction also handles an elapsed interval crossing the Unix epoch.
func expiresBy(timestamp, ttl int64, maxAge time.Duration, bound time.Time) bool {
	if ttl < 0 {
		return false
	}
	created := time.Unix(0, timestamp)
	if maxAge > 0 && !created.Add(maxAge).After(bound) {
		return true
	}
	if ttl == 0 || bound.Before(created) {
		return false
	}
	seconds := uint64(bound.Unix()) - uint64(created.Unix())
	if bound.Nanosecond() < created.Nanosecond() {
		seconds--
	}
	return uint64(ttl) <= seconds
}
