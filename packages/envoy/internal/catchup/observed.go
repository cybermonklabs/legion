package catchup

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The series of observed delivery the service emits (the parent design's "Observed delivery on the
// native path"), named in the family of the listener's envoy_messages_delivered_total. The service
// registers each on its metrics registry, which its health port serves on /metrics.
const (
	// RefusedSeries counts each permanent refusal a library reports for a message: each dead-letter
	// request the service answers with its record, a refusal sent again among them
	// (serveDeadLetter).
	RefusedSeries = "envoy_messages_refused_total"
	// DeadLetteredSeries counts each dead-letter record the service stored durably, once for each
	// record however many requests find it stored (storeDeadLetter).
	DeadLetteredSeries = "envoy_messages_dead_lettered_total"
	// OldestOwedSeries is the age in seconds of the oldest data item a live context still owes: the
	// largest age over the contexts the replica's tail checks read in the last heartbeat period
	// (observeOwed, owedAges). The query takes the largest of this gauge and of fan-out's
	// native.FanoutHoldOldestAgeSeries over replicas.
	OldestOwedSeries = "envoy_messages_oldest_owed_age_seconds"
)

// ObservedSeries is every series of observed delivery the service emits: the one list a reader of
// production's series takes their names from.
var ObservedSeries = []string{RefusedSeries, DeadLetteredSeries, OldestOwedSeries}

// ReadMissesSeries counts each read made again after the stream's leader answered "no message",
// by the reader that made it and its outcome (countReadMiss), so an alert on the first persisting
// miss pages.
const ReadMissesSeries = "envoy_catchup_read_misses_total"

// ReadMissReader is the reader label of ReadMissesSeries: the kind of read that missed.
type ReadMissReader string

const (
	ReadMissMailbox     ReadMissReader = "mailbox"
	ReadMissHead        ReadMissReader = "head"
	ReadMissPage        ReadMissReader = "page"
	ReadMissEnumeration ReadMissReader = "enumeration"
	ReadMissKey         ReadMissReader = "key"
	ReadMissQueue       ReadMissReader = "queue"
)

// ReadMissOutcome is the outcome label of ReadMissesSeries: a miss the second read healed, a
// predecessor near its expiry that the mailbox read tells as a retention gap, or a miss that
// remained after the second read.
type ReadMissOutcome string

const (
	ReadMissHealed     ReadMissOutcome = "healed"
	ReadMissTold       ReadMissOutcome = "told"
	ReadMissPersisting ReadMissOutcome = "persisting"
)

// errReadMissPersisting is a miss that remained after a reader's second read, which the reader
// wraps with its subject, and which every endpoint answers unavailable with its retry interval.
var errReadMissPersisting = errors.New("the stream's leader answered no message twice")

// countReadMiss counts one read of reader made again after a "no message", with its outcome.
func (s *Service) countReadMiss(reader ReadMissReader, outcome ReadMissOutcome) {
	s.readMisses.Inc(readMissLabels(reader, outcome)...)
}

// persistingMiss is err, which ended a read of reader's: a message that the stream's leader holds
// and twice answers as none (bus.ErrUnreadableSubject) counts as a miss of reader's that persisted,
// and is errReadMissPersisting too.
func (s *Service) persistingMiss(reader ReadMissReader, err error) error {
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		return err
	}
	s.countReadMiss(reader, ReadMissPersisting)
	return fmt.Errorf("%w: %w", err, errReadMissPersisting)
}

// nextStored is the first message at or after sequence from on a subject of stream that filter
// matches, read at the stream's leader on conn for a scan of reader's (bus.Client.NextBySubject),
// whose bus.ErrNoMessage is the scan's end and whose other errors are persistingMiss's.
func (s *Service) nextStored(ctx context.Context, conn *bus.Client, stream, filter string, from uint64, reader ReadMissReader) (bus.SubjectMessage, error) {
	msg, err := conn.NextBySubject(ctx, stream, filter, from)
	return msg, s.persistingMiss(reader, err)
}

// readMissLabels are the labels of ReadMissesSeries for reader and outcome.
func readMissLabels(reader ReadMissReader, outcome ReadMissOutcome) [][2]string {
	return [][2]string{{"reader", string(reader)}, {"outcome", string(outcome)}}
}

// owedAges is the age each live context owed at its last tail check, and when that check ran, by
// context, which the oldest-owed gauge reads.
type owedAges struct {
	mu     sync.Mutex
	checks map[string]owedCheck
}

// owedCheck is what one tail check found a context owes: the age of its oldest outstanding data
// item, 0 for none, at the check's time.
type owedCheck struct {
	age     time.Duration
	checked time.Time
}

// record keeps check as what the context key owes, in place of its earlier check.
func (o *owedAges) record(key string, check owedCheck) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.checks == nil {
		o.checks = map[string]owedCheck{}
	}
	o.checks[key] = check
}

// oldest is the largest age, in whole seconds, over the contexts checked in the heartbeat period
// before now (contracts.SessionHeartbeat, the period each library's tail check comes at), and 0
// when none of them owes anything or none was checked. A check older than the period is dropped,
// since its context has not been checked since: retired, gone, or checked by another replica.
func (o *owedAges) oldest(now time.Time) int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	var oldest time.Duration
	for key, check := range o.checks {
		if now.Sub(check.checked) > contracts.SessionHeartbeat {
			delete(o.checks, key)
			continue
		}
		oldest = max(oldest, check.age)
	}
	return int64(oldest / time.Second)
}

// observeOwedAfter records, for the oldest-owed gauge, what the context of c owes at the tail check
// request requestID made (observeOwed), on a goroutine of its own (goTracked), so the check's
// answer, which does not depend on the gauge, does not wait for its reads either. The observation
// runs under requestWait of its own and ends as Stop begins, and Stop waits for it; it is no
// request, so the in-flight gauge does not count it. A check answered once Stop has begun observes
// nothing.
func (s *Service) observeOwedAfter(conn *bus.Client, requestID string, c classification, taken capture) {
	ended := s.hooks.owedObservation()
	if !s.goTracked(func() {
		defer ended()
		ctx, stop := serviceboot.FromStop(context.Background(), s.stop)
		defer stop()
		ctx, cancel := context.WithTimeout(ctx, requestWait)
		defer cancel()
		s.observeOwed(ctx, conn, requestID, c, taken)
	}) {
		ended()
	}
}

// observeOwed records, for the oldest-owed gauge, what the context of c, a registered class of its
// tail check, owes at the check request requestID made, whose capture is taken (oldestOwed), read
// on conn. A read that fails records nothing and is logged.
func (s *Service) observeOwed(ctx context.Context, conn *bus.Client, requestID string, c classification, taken capture) {
	age, err := s.oldestOwed(ctx, conn, requestID, c.head, c.class.Pair, taken)
	if err != nil {
		s.logger.Warn("catch-up could not read the oldest item a context owes at its tail check", "session", c.head.sid, "context", c.head.cid, "request_id", requestID, "error", err)
		return
	}
	s.owed.record(c.head.sid+"."+c.head.cid, owedCheck{age: age, checked: taken.at})
}

// owedReading is what one tail check reads the stream under: the identity and the tail it
// captured, and its request id, which the frames it reads items back as name.
type owedReading struct {
	identity, requestID string
	mailbox             string
	scope               contextScope
	tail                uint64
}

// oldestOwed is the age of the oldest data item the context of h, whose registration in force
// resolved to pair, owes at a tail check: the check's time, taken.at, less the stored time of the
// first outstanding data item, and 0 when there is none. Before the context's activation point
// (activated) that item is the first data item of its merged view after read_seq, by the view's own
// rule (viewOf, admits: each other mailbox's floor under the captured identity, the context's scope
// with each origin project's visibility read once for the check, and direct mail, a topic of the
// registration in force before its cut, or the stamp); after it, the first data copy of the
// context's own mailbox after mailbox_seq. A registration, rebuild or gap marker, of the context's
// own mailbox or another's, is never that item. A position under another identity than the captured
// one names no cursor of this stream, so the stream counts from its first item; a position under
// another pair than the resolved one names no cursor of this registration, so its read_seq counts as
// 0 and it has not passed the activation point. Each item is found by leader-routed reads of
// ENVOY_MAILBOXES on conn (firstOwed), one for each item passed over and each a predecessor's
// re-read makes (chainStep), never by a reader, so a tail check still makes none.
func (s *Service) oldestOwed(ctx context.Context, conn *bus.Client, requestID string, h head, pair native.ContextRetirementPair, taken capture) (time.Duration, error) {
	position, held, err := s.position(ctx, conn, h.sid, h.cid)
	if err != nil {
		return 0, fmt.Errorf("read the context's position: %w", err)
	}
	if held && position.MailboxStreamID != taken.identity {
		position = native.NativePosition{}
	}
	if position.RegistrationSeq != pair.Seq || position.RegistrationStream != pair.Stream {
		position.ReadSeq = 0
	}
	reg, err := s.registrationOf(ctx, conn, h, pair)
	if err != nil {
		return 0, err
	}
	mailbox, err := native.SessionMailboxSubject(h.sid, h.cid)
	if err != nil {
		return 0, err
	}
	r := owedReading{identity: taken.identity, requestID: requestID, tail: taken.tail, mailbox: mailbox, scope: reg.scope}
	activated, err := s.activated(ctx, conn, r, mailbox, pair, position)
	if err != nil {
		return 0, err
	}
	var first *bus.SubjectMessage
	if activated {
		first, err = s.firstOwed(ctx, conn, r, mailbox, position.MailboxSeq, nil)
	} else {
		var view *mergedView
		if view, err = viewOf(h.sid, h.cid, taken.identity, reg, conn); err != nil {
			return 0, err
		}
		first, err = s.firstOwed(ctx, conn, r, native.SessionMailboxPrefix+h.sid+".*", position.ReadSeq, view)
	}
	if err != nil || first == nil {
		return 0, err
	}
	return max(taken.at.Sub(first.Time), 0), nil
}

// activated reports whether a context at position has passed its activation point: the
// registration marker fan-out stores in the context's own mailbox for its registration in force,
// whose resolved pair is pair, whose Envoy-Source-Seq is the pair's sequence and whose
// Envoy-Source-Stream-Id is an identity whose native.RegistrationStream digest is the pair's
// stream, so a sequence of another stream history does not match. It has once the position's
// read_seq, valid for that registration (its registration_seq and registration_stream are the
// pair), is at or above the marker. The own mailbox is read forward on conn at the stream's leader
// from its first item until the marker or past read_seq, each item's predecessor checked
// (chainStep): the head keeps no mailbox identity beside its pair, so its tail is no place to start
// from.
func (s *Service) activated(ctx context.Context, conn *bus.Client, r owedReading, mailbox string, pair native.ContextRetirementPair, position native.NativePosition) (bool, error) {
	if position.RegistrationSeq != pair.Seq || position.RegistrationStream != pair.Stream {
		return false, nil
	}
	links := newMailboxChain(r.identity, 0, false)
	for next := uint64(1); next <= position.ReadSeq; {
		msg, err := s.nextStored(ctx, conn, native.MailboxStream, mailbox, next, ReadMissMailbox)
		if errors.Is(err, bus.ErrNoMessage) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read %s from %d: %w", mailbox, next, err)
		}
		next = msg.Sequence + 1
		step, err := s.chainStep(ctx, conn, links, msg)
		if err != nil {
			return false, err
		}
		for _, record := range step.deliveries(msg) {
			if record.msg.Sequence > position.ReadSeq {
				return false, nil
			}
			frame, err := storedFrame(record.msg, r.identity, r.requestID)
			if err != nil || frame.Item.Type != native.ItemTypeMarker || frame.Item.Marker != native.MarkerRegistration ||
				frame.Item.MarkerSource == nil || frame.Item.MarkerSource.Seq != pair.Seq {
				continue
			}
			if stream, err := native.RegistrationStream(frame.Item.MarkerSource.StreamID); err == nil && stream == pair.Stream {
				return true, nil
			}
		}
	}
	return false, nil
}

// firstOwed is the first data copy on filter after sequence after and at or below the reading's
// tail that view admits (admits), every data copy where view is nil, read forward on conn at the
// leader of ENVOY_MAILBOXES one item at a time through the newest (mailboxEnd), each item's
// predecessor checked (chainStep), and nil when there is none. An item the frame builder refuses is
// no data copy any frame carries, and is passed over with every marker and gap.
func (s *Service) firstOwed(ctx context.Context, conn *bus.Client, r owedReading, filter string, after uint64, view *mergedView) (*bus.SubjectMessage, error) {
	if after >= r.tail {
		return nil, nil
	}
	end, err := s.mailboxEnd(ctx, conn, r.identity, filter, r.tail)
	if err != nil {
		return nil, err
	}
	links := newMailboxChain(r.identity, after, false)
	for next := after + 1; next <= end; {
		msg, err := s.nextStored(ctx, conn, native.MailboxStream, filter, next, ReadMissMailbox)
		if errors.Is(err, bus.ErrNoMessage) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read %s from %d: %w", filter, next, err)
		}
		next = msg.Sequence + 1
		step, err := s.chainStep(ctx, conn, links, msg)
		if err != nil {
			return nil, err
		}
		for _, record := range step.deliveries(msg) {
			if record.msg.Sequence > r.tail {
				return nil, nil
			}
			frame, err := storedFrame(record.msg, r.identity, r.requestID)
			if err != nil || frame.Item.Type != native.ItemTypeCopy {
				continue
			}
			if frame.Subject == r.mailbox {
				verdict, err := s.ownCopyVerdict(ctx, conn, s.applied(), r.scope, frame, record.msg.Data)
				if err != nil && !errors.Is(err, errVisibilityWait) {
					return nil, err
				}
				if verdict == copyWithhold {
					continue
				}
			} else if view != nil {
				in, err := s.admits(ctx, view, frame, record.msg.Data)
				if err != nil {
					return nil, err
				}
				if !in {
					continue
				}
			}
			return &record.msg, nil
		}
	}
	return nil, nil
}
