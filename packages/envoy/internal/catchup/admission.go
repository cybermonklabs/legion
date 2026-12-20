package catchup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Every write of envoy_context_records whose key the bucket's source copies, a head key or h.sync,
// also writes ENVOY_NOTIFICATIONS, a reserved stream, so it takes part in that stream's soft-limit
// admission (softlimit), charged at the stored size the source's record takes there.

// contextRecords is what a replica keeps for its writes of envoy_context_records: its admission as
// one declared writer of ENVOY_NOTIFICATIONS, its ordinary writes whose records the source has not
// been shown to store yet, and the series of its landing waits.
type contextRecords struct {
	admission *softlimit.Writer
	// awaiting holds the ordinary writes that stay unreflected until the source stores their
	// records, guarded by awaitingMu. resolveMu lets one resolveWrites at a time read and change
	// them, so only appends and removals take awaitingMu.
	awaitingMu             sync.Mutex
	awaiting               []*awaitingWrite
	resolveMu              sync.Mutex
	landingWaits           *metrics.Counter
	landingSeconds         *metrics.Histogram
	undecodableRetirements *metrics.Counter
}

// unansweredWriteGrace is how long after its attempt ended an ordinary write whose answer never came,
// and that no read-back finds, may still be stored. A bus client keeps no reconnect buffer
// (ReconnectBufSize in bus/connect.go), so a publish whose attempt ended was written to its
// connection before then or never; nats-server v2.15.1 stores a publish it received or drops it
// with its leader's uncommitted proposal within its lost-quorum interval of 10 seconds (raft.go,
// lostQuorumIntervalDefault). A write stored after the grace counts nowhere until the next reading
// reflects its bytes.
const unansweredWriteGrace = 30 * time.Second

// ordinaryWrite is what a read-back needs to find an ordinary write of the bucket: its key, its
// body, and after: the key's revision a conditional write was conditional on, or the bucket stream's
// last sequence before an unconditional one, so the write, once stored, is at a later sequence.
type ordinaryWrite struct {
	key         string
	after       uint64
	conditional bool
	body        []byte
}

// awaitingWrite is an ordinary write the bucket stored at revision, or, at revision 0, one whose
// answer never came, which a read-back decides (readBack). The source stores its record in
// ENVOY_NOTIFICATIONS after the bucket's acknowledgement, so the write counts as unreflected until a
// reading that started after the source stored that revision (resolveWrites).
type awaitingWrite struct {
	write    *softlimit.Write
	revision uint64
	ordinaryWrite
	// ended is when the attempt of a write with no answer ended.
	ended time.Time
}

// contextRecordsOf holds each replica's contextRecords, made at its first use, since Service holds
// no field for them.
var contextRecordsOf sync.Map

// records is the replica's contextRecords.
func (s *Service) records() (*contextRecords, error) {
	if r, ok := contextRecordsOf.Load(s); ok {
		return r.(*contextRecords), nil
	}
	contextRecordsMu.Lock()
	defer contextRecordsMu.Unlock()
	if r, ok := contextRecordsOf.Load(s); ok {
		return r.(*contextRecords), nil
	}
	r, err := newContextRecords(s)
	if err != nil {
		return nil, err
	}
	contextRecordsOf.Store(s, r)
	return r, nil
}

// contextRecordsMu makes records make one contextRecords for a replica, so its series register once.
var contextRecordsMu sync.Mutex

// newContextRecords is a replica's admission of ENVOY_NOTIFICATIONS under its settings, reading the
// stream's stored bytes at its leader through the storage client, and its landing series.
func newContextRecords(s *Service) (*contextRecords, error) {
	admission, err := softlimit.New(bus.Stream, softlimit.Settings{
		SoftLimit:   s.settings.NotificationsSoftLimit,
		ReadingAge:  s.settings.NotificationsReadingAge,
		WriterBytes: s.settings.NotificationsWriterBytes,
	}, func(ctx context.Context) (uint64, error) {
		s.hooks.admissionReads(ctx)
		ctx, cancel := context.WithTimeout(ctx, requestWait)
		defer cancel()
		status, err := s.store.StreamStatus(ctx, bus.Stream, "")
		return status.Bytes, err
	})
	if err != nil {
		return nil, err
	}
	return &contextRecords{
		admission:              admission,
		landingWaits:           s.registry.NewCounter(LandingWaitsSeries, "Waits of catch-up for the record of a context's head value to land in ENVOY_NOTIFICATIONS."),
		landingSeconds:         s.registry.NewHistogram(LandingSecondsSeries, "Seconds each wait of catch-up for a head value's record to land lasted.", []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}),
		undecodableRetirements: s.registry.NewCounter(UndecodableRetirementsSeries, "Owner retirement requests catch-up terminated because their body did not decode."),
	}, nil
}

// The series of the landing waits.
const (
	LandingWaitsSeries           = "envoy_context_landing_waits"
	LandingSecondsSeries         = "envoy_context_landing_seconds"
	UndecodableRetirementsSeries = "envoy_catchup_retirement_requests_undecodable_total"
)

// admit admits a write of class charged size bytes, and answers the write its caller reports the
// stream's answer through. An ordinary write the soft limit refuses is refused unavailable with the
// one-second retry, and stores nothing. A reading that is missing or older than its age is read
// again once before the write is refused for it, so a replica that runs no reading loop still admits.
func (s *Service) admit(ctx context.Context, class softlimit.Class, size uint64) (*softlimit.Write, error) {
	records, err := s.records()
	if err != nil {
		return nil, err
	}
	write, err := records.admission.Admit(class, "", size)
	if errors.Is(err, softlimit.ErrNoReading) || errors.Is(err, softlimit.ErrStaleReading) {
		if err := s.readAdmission(ctx, records); err != nil {
			return nil, fmt.Errorf("read %s's stored bytes: %w", bus.Stream, err)
		}
		write, err = records.admission.Admit(class, "", size)
	}
	if errors.Is(err, softlimit.ErrRefused) {
		s.logger.Info("catch-up refuses a write of envoy_context_records at the soft limit of ENVOY_NOTIFICATIONS", "bytes", size, "error", err)
		return nil, refusedWith(listenerwire.CatchupRefusalUnavailable)
	}
	return write, err
}

// settleOrdinary reports the bucket's answer to the ordinary write w: a refusal stored nothing; a
// write stored at revision, or one whose answer never came, stays counted until the source stores
// its record (resolveWrites).
func (s *Service) settleOrdinary(write *softlimit.Write, err error, w ordinaryWrite, revision uint64) {
	if errors.Is(err, bus.ErrWrongLastSequence) || errors.Is(err, bus.ErrStreamRefused) {
		write.NotStored()
		return
	}
	records, rerr := s.records()
	if rerr != nil {
		return
	}
	a := &awaitingWrite{write: write, revision: revision}
	if err != nil {
		a.revision, a.ordinaryWrite, a.ended = 0, w, time.Now()
	}
	records.awaitingMu.Lock()
	defer records.awaitingMu.Unlock()
	records.awaiting = append(records.awaiting, a)
}

// readAdmission takes one reading of ENVOY_NOTIFICATIONS's stored bytes through records' admission,
// after resolveWrites has marked stored each awaiting write whose record the source has stored, so
// the reading, whose instant comes after, releases it: a write leaves the count by the first reading
// that starts after the source stored it, whether or not its caller still waits. A resolution that
// fails keeps the writes it did not decide counted, and the reading goes on.
func (s *Service) readAdmission(ctx context.Context, records *contextRecords) error {
	if err := s.resolveWrites(ctx, records); err != nil {
		s.logger.Warn("catch-up could not tell which of its writes of envoy_context_records the source stored, and keeps them counted", "error", err)
	}
	return records.admission.Read(ctx)
}

// resolveWrites decides records' awaiting writes against what the stores show now, at their
// leaders. A write whose answer never came is decided by its read-back (readBack): found, it waits
// for the source at its revision; refused by another write, or found by no read-back within the
// grace after its attempt ended, it was not stored. Each write at or below the newest revision the
// source stored in ENVOY_NOTIFICATIONS in the current epoch (sourcedThrough) is then marked stored.
func (s *Service) resolveWrites(ctx context.Context, records *contextRecords) error {
	records.resolveMu.Lock()
	defer records.resolveMu.Unlock()
	records.awaitingMu.Lock()
	awaiting := slices.Clone(records.awaiting)
	records.awaitingMu.Unlock()
	if len(awaiting) == 0 {
		return nil
	}
	settled := map[*awaitingWrite]bool{}
	defer func() {
		records.awaitingMu.Lock()
		defer records.awaitingMu.Unlock()
		records.awaiting = slices.DeleteFunc(records.awaiting, func(a *awaitingWrite) bool { return settled[a] })
	}()
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	known := false
	for _, a := range awaiting {
		if a.revision == 0 {
			refused, err := s.readBack(ctx, a)
			if err != nil {
				return err
			}
			if a.revision == 0 && (refused || time.Since(a.ended) >= s.unansweredGrace) {
				a.write.NotStored()
				settled[a] = true
				continue
			}
		}
		known = known || a.revision != 0
	}
	if !known {
		return nil
	}
	through, held, err := s.sourcedThrough(ctx, s.store)
	if err != nil || !held {
		return err
	}
	for _, a := range awaiting {
		if a.revision != 0 && a.revision <= through {
			a.write.Stored()
			settled[a] = true
		}
	}
	return nil
}

// readBack looks for a, an ordinary write whose answer never came, among its key's records in the
// bucket's stream, read at its leader, and sets its revision where it finds it. The key's first
// record after a conditional write's revision is the one write the bucket took on that condition: a
// record with a's body is a's, at that sequence, and any other refused a, which readBack answers
// true. An unconditional write is the first record after its sequence that holds its body, and a
// later read goes on from the last record this one read.
func (s *Service) readBack(ctx context.Context, a *awaitingWrite) (bool, error) {
	subject := "$KV." + native.ContextRecordsBucket + "." + a.key
	for {
		msg, err := s.store.NextBySubject(ctx, contextRecordsStream, subject, a.after+1)
		if errors.Is(err, bus.ErrNoMessage) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read back the write of %s after %d: %w", a.key, a.after, err)
		}
		if headerValue(msg.Header, kvOperationHeader) == "" && bytes.Equal(msg.Data, a.body) {
			a.revision, a.body = msg.Sequence, nil
			return false, nil
		}
		if a.conditional {
			return true, nil
		}
		a.after = msg.Sequence
	}
}

// sourcedThrough is the newest revision of the bucket the source stored in ENVOY_NOTIFICATIONS, read
// at the stream's leader as the newest message of the head and sync subjects, and false where that
// message is none the current epoch's source stored. The source stores the bucket's head and sync
// records in the bucket's order, so every one at or below that revision is stored.
func (s *Service) sourcedThrough(ctx context.Context, conn *bus.Client) (uint64, bool, error) {
	epoch, err := s.currentHeadEpoch(ctx, conn)
	if err != nil {
		return 0, false, err
	}
	newest, err := conn.LastBySubject(ctx, bus.Stream, native.ContextPrefix+">")
	if errors.Is(err, bus.ErrNoMessage) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read the newest record of %s>: %w", native.ContextPrefix, err)
	}
	revision, hash, ok := sourceOrigin(newest.Header)
	if !ok || !epoch.current(headRecord{epoch: hash}) {
		return 0, false, nil
	}
	return revision, true, nil
}

// recordCharge is the stored size in ENVOY_NOTIFICATIONS of the record the bucket's source stores on
// subject for a write of body to the key whose subject is keySubject at revision: the body, the
// source's one header, the subject and the record's overhead (softlimit.StoredSize). The header is
// the one the source writes (nats-server v2.15.1 stream.go, genSourceHeader), with its two hashes
// at their fixed length, since only their length counts.
func recordCharge(subject, keySubject string, revision uint64, body []byte) uint64 {
	hash := strings.Repeat("0", sourceHashBytes)
	header := contextRecordsStream + ":C=" + hash + " " + strconv.FormatUint(revision, 10) + " " +
		headSourceFilters + " " + headSourceDestinations + " " + keySubject + " " + hash
	return softlimit.StoredSize(subject, map[string][]string{streamSourceHeader: {header}}, body)
}

// headCharge is recordCharge of a write of body to context cid of session sid's head key.
func headCharge(sid, cid string, revision uint64, body []byte) (uint64, error) {
	key, subject, err := headSubjects(sid, cid)
	if err != nil {
		return 0, err
	}
	return recordCharge(subject, key, revision, body), nil
}

// syncCharge is recordCharge of a write of body to h.sync.
func syncCharge(revision uint64, body []byte) uint64 {
	return recordCharge(native.ContextSyncSubject, native.ContextSyncKeySubject, revision, body)
}
