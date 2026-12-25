package catchup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// clockStepBack is the most a hub node's wall clock may step back (R9). The server whose
// STREAM.INFO answers the session rule's read of the time may be one whose clock stepped back, so
// the rule's margin covers it.
const clockStepBack = 60 * time.Second

// errMalformedPredecessor is a mailbox record's predecessor in no form its declaration writes,
// which a read answers unavailable.
var errMalformedPredecessor = errors.New("the record names its predecessor in no form its declaration writes")

// mailboxChain is one read's check of the predecessor that each record of ENVOY_MAILBOXES it returns
// names on its subject (chainStep), under the identity the read captured, within which alone
// predecessors compare. A subject's last delivered sequence is the last record the read delivered
// on it, and the read's start cursor before its first there: 0 after stream_replaced, which
// discards the earlier identity's cursor, so the first record the read returns is checked like
// every later one.
type mailboxChain struct {
	identity string
	start    uint64
	// replaced says the read follows stream_replaced, whose gap covers an explained missing
	// predecessor before first, the first record the read returned, 0 before it returns one.
	replaced bool
	first    uint64
	last     map[string]uint64
	// tellsLater says the read counts mailbox told itself, for each gap it tells the successor, as
	// the inherited read does, which tells only the gaps that are the successor's (successorsGap):
	// settleLink counts none of its gaps.
	tellsLater bool
}

func newMailboxChain(identity string, start uint64, replaced bool) *mailboxChain {
	return &mailboxChain{identity: identity, start: start, replaced: replaced, last: map[string]uint64{}}
}

// lastOn is the last sequence c delivered on subject.
func (c *mailboxChain) lastOn(subject string) uint64 {
	if last, delivered := c.last[subject]; delivered {
		return last
	}
	return c.start
}

// chainRecord is a record a read delivers: whether a retention gap comes before it, the missing
// predecessor that gap is told for, and whether it gives a frame, which a term marker does not.
type chainRecord struct {
	msg     bus.SubjectMessage
	gap     bool
	missing mailboxLink
	frame   bool
}

// chainOutcome is what the check of one record the read returned gives the read: the records a
// re-read found that the read passed over, which it delivers first, in sequence order; whether a
// retention gap comes before the record itself, and the missing predecessor it is told for; and
// whether the record gives a frame.
type chainOutcome struct {
	healed    []chainRecord
	retention bool
	missing   mailboxLink
	frame     bool
}

// deliveries is each record o delivers, in sequence order: the healed ones, then msg, the record
// whose check gave o.
func (o chainOutcome) deliveries(msg bus.SubjectMessage) []chainRecord {
	return append(o.healed, chainRecord{msg: msg, gap: o.retention, missing: o.missing, frame: o.frame})
}

// mailboxLink is a predecessor a mailbox record names: its sequence, 0 for a record that starts
// its chain, and on a session mailbox the time it names, in unix milliseconds.
type mailboxLink struct {
	seq    uint64
	unixMs int64
}

// chainStep checks the predecessor that msg, a record of ENVOY_MAILBOXES the read returned, names on
// its subject (chainPredecessor). A predecessor at or below the subject's last delivered sequence
// needs nothing. A later one may be a record the read passed over, as a server whose cached lookup
// of it fails passes it over, so the read reads the subject again once at the leader, on conn, from
// that sequence up to msg (reread), and delivers each record the re-read returns before msg first,
// in sequence order, each once its own predecessor is checked (settleLink). The predecessor among
// them heals the skip, counted mailbox healed. One the re-read lacks is gone only where a rule
// explains it (explainMissing). A malformed predecessor answers errMalformedPredecessor.
func (s *Service) chainStep(ctx context.Context, conn *bus.Client, c *mailboxChain, msg bus.SubjectMessage) (chainOutcome, error) {
	if c.first == 0 {
		c.first = msg.Sequence
	}
	predecessor, err := chainPredecessor(msg)
	if err != nil {
		return chainOutcome{}, err
	}
	out := chainOutcome{frame: givesFrame(msg)}
	if predecessor.seq <= c.lastOn(msg.Subject) {
		c.last[msg.Subject] = msg.Sequence
		return out, nil
	}
	found, err := s.reread(ctx, conn, msg.Subject, c.lastOn(msg.Subject), msg.Sequence)
	if err != nil {
		return chainOutcome{}, err
	}
	healed := false
	for _, record := range found {
		link, err := chainPredecessor(record)
		if err != nil {
			return chainOutcome{}, err
		}
		gap, err := s.settleLink(ctx, conn, c, record, link)
		if err != nil {
			return chainOutcome{}, err
		}
		out.healed = append(out.healed, chainRecord{msg: record, gap: gap, missing: link, frame: givesFrame(record)})
		healed = healed || record.Sequence == predecessor.seq
	}
	if out.retention, err = s.settleLink(ctx, conn, c, msg, predecessor); err != nil {
		return chainOutcome{}, err
	}
	out.missing = predecessor
	if healed {
		s.countReadMiss(ReadMissMailbox, ReadMissHealed)
	}
	return out, nil
}

// settleLink delivers record, which names link, once a re-read at the leader that reached the
// record has returned every record of its subject after the last delivered one: a predecessor
// above that one is missing at the leader, and record is delivered only where a rule explains it
// (explainMissing). It reports whether a retention gap comes before record, counted mailbox told
// unless c.tellsLater: none for a missing predecessor before the first record a read after
// stream_replaced returned, which that gap covers.
func (s *Service) settleLink(ctx context.Context, conn *bus.Client, c *mailboxChain, record bus.SubjectMessage, link mailboxLink) (bool, error) {
	gap := false
	if link.seq > c.lastOn(record.Subject) {
		expired, err := s.explainMissing(ctx, conn, c, record, link)
		if err != nil {
			return false, err
		}
		gap = expired && !(c.replaced && link.seq < c.first)
	}
	if gap && !c.tellsLater {
		s.countReadMiss(ReadMissMailbox, ReadMissTold)
	}
	c.last[record.Subject] = record.Sequence
	return gap, nil
}

// chainPredecessor is the predecessor msg names on its mailbox subject. A role record names it in
// Envoy-Role-Predecessor, one sequence, where 0 says the subject retains none, so the record starts
// its chain. A session record names it in Envoy-Mailbox-Predecessor, its sequence and time as the
// declaration writes them (native.ParseMailboxPredecessor), and one with no such header starts its
// chain. Any other value, and a predecessor at or after msg, is errMalformedPredecessor.
func chainPredecessor(msg bus.SubjectMessage) (mailboxLink, error) {
	malformed := func(name string) error {
		return fmt.Errorf("%s at %d of %s, %s %q: %w", msg.Subject, msg.Sequence, native.MailboxStream, name, msg.Header[name], errMalformedPredecessor)
	}
	if strings.HasPrefix(msg.Subject, native.RoleMailboxPrefix) {
		values := msg.Header[native.HeaderRolePredecessor]
		if len(values) != 1 {
			return mailboxLink{}, malformed(native.HeaderRolePredecessor)
		}
		seq, ok := native.ParseSequence(values[0])
		if !ok || seq >= msg.Sequence {
			return mailboxLink{}, malformed(native.HeaderRolePredecessor)
		}
		return mailboxLink{seq: seq}, nil
	}
	values, named := msg.Header[native.HeaderMailboxPredecessor]
	if !named {
		return mailboxLink{}, nil
	}
	if len(values) != 1 {
		return mailboxLink{}, malformed(native.HeaderMailboxPredecessor)
	}
	predecessor, ok := native.ParseMailboxPredecessor(values[0])
	if !ok || predecessor.Seq >= msg.Sequence {
		return mailboxLink{}, malformed(native.HeaderMailboxPredecessor)
	}
	return mailboxLink{seq: predecessor.Seq, unixMs: predecessor.UnixMs}, nil
}

// givesFrame reports whether msg gives a frame: every record but fan-out's term marker, which
// carries no content.
func givesFrame(msg bus.SubjectMessage) bool {
	return headerValue(msg.Header, native.HeaderMarker) != native.MarkerTerm
}

// reread reads subject of ENVOY_MAILBOXES again at the stream's leader on conn, after the sequence
// after up to through, one leader read for each record (bus.Client.NextBySubject), and answers the
// records before through, in sequence order. A re-read counts only when it returns through itself,
// which shows that the answering server has applied that record and so every one before it; one
// that does not reach it is made once more, and a second that falls short too counts mailbox
// persisting and answers errReadMissPersisting.
func (s *Service) reread(ctx context.Context, conn *bus.Client, subject string, after, through uint64) ([]bus.SubjectMessage, error) {
	for range 2 {
		found, reached, err := rereadOnce(ctx, conn, subject, after, through)
		if err != nil {
			return nil, err
		}
		if reached {
			return found, nil
		}
	}
	s.countReadMiss(ReadMissMailbox, ReadMissPersisting)
	return nil, fmt.Errorf("the two re-reads of %s in %s after %d each fell short of %d: %w", subject, native.MailboxStream, after, through, errReadMissPersisting)
}

// rereadOnce is one re-read of subject after after up to through (reread), and whether it reached
// through.
func rereadOnce(ctx context.Context, conn *bus.Client, subject string, after, through uint64) ([]bus.SubjectMessage, bool, error) {
	var found []bus.SubjectMessage
	for next := after + 1; next <= through; {
		msg, err := conn.NextBySubject(ctx, native.MailboxStream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("read %s again from %d: %w", subject, next, err)
		}
		if msg.Sequence >= through {
			return found, msg.Sequence == through, nil
		}
		found = append(found, msg)
		next = msg.Sequence + 1
	}
	return nil, false, nil
}

// explainMissing reports whether link, the predecessor record names, which a re-read at the leader
// that reached record lacks, is gone by a rule that tells a retention gap at record, or answers why
// no rule explains it, counted mailbox persisting and wrapping errReadMissPersisting.
//
// On a role mailbox, link is gone when it is at or below the subject's sweep watermark
// (sweepWatermark), which the role service commits before it deletes anything at or below it, read
// after the re-read; that tells no gap. A lower or failed answer, or no reader bound, leaves it
// unexplained.
//
// On a session mailbox, the time 0 names a predecessor fan-out found removed at the leader, which
// is gone at once. Any other time bounds the predecessor's stored time from above within S, the
// skew of fan-out's clock, so it has expired, or may soon, once the ts of a STREAM.INFO reply read
// after the re-read (bus.StreamStatus.ServerTime) is past that time, rounded up to the next second,
// plus the copy's TTL less 3S and clockStepBack: S of fan-out's skew against the server that
// stored it, 2S of that server's skew against the one that answers, since each server expires on
// its own clock, and the step back of the answering server's clock. Before then it may be live.
func (s *Service) explainMissing(ctx context.Context, conn *bus.Client, c *mailboxChain, record bus.SubjectMessage, link mailboxLink) (bool, error) {
	if strings.HasPrefix(record.Subject, native.RoleMailboxPrefix) {
		watermark, err := s.sweepWatermark(ctx, record.Subject)
		if err == nil && link.seq <= watermark {
			return false, nil
		}
		s.countReadMiss(ReadMissMailbox, ReadMissPersisting)
		if err != nil {
			return false, fmt.Errorf("%s at %d names %d, which a re-read reaching it lacks, and no sweep watermark explains: %w: %w", record.Subject, record.Sequence, link.seq, err, errReadMissPersisting)
		}
		return false, fmt.Errorf("%s at %d names %d, which a re-read reaching it lacks, above the subject's sweep watermark %d: %w", record.Subject, record.Sequence, link.seq, watermark, errReadMissPersisting)
	}
	if link.unixMs == 0 {
		return true, nil
	}
	status, err := conn.StreamStatus(ctx, native.MailboxStream, "")
	if answer := s.hooks.evidenceStatus; err == nil && answer != nil {
		status, err = answer(ctx, record.Subject, status)
	}
	if err != nil {
		return false, fmt.Errorf("read the server's time after the re-read of %s: %w", record.Subject, err)
	}
	if status.ID != c.identity {
		return false, fmt.Errorf("%s names the identity %q after the re-read of %s, not %q, which the read captured", native.MailboxStream, status.ID, record.Subject, c.identity)
	}
	named := time.UnixMilli(link.unixMs)
	expires := named.Truncate(time.Second)
	if expires.Before(named) {
		expires = expires.Add(time.Second)
	}
	expires = expires.Add(s.retentionTTL - 3*s.retentionSkew - s.retentionStepBack)
	if status.ServerTime.After(expires) {
		return true, nil
	}
	s.countReadMiss(ReadMissMailbox, ReadMissPersisting)
	return false, fmt.Errorf("%s at %d names %d at %s, which a re-read reaching it lacks, and the server's time %s is not past %s: %w",
		record.Subject, record.Sequence, link.seq, named.UTC().Format(time.RFC3339Nano), status.ServerTime.UTC().Format(time.RFC3339Nano), expires.UTC().Format(time.RFC3339Nano), errReadMissPersisting)
}
