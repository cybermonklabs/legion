package catchup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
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
	// them, so only appends, removals and a later write's revision (awaitingWrite.later) take
	// awaitingMu.
	awaitingMu             sync.Mutex
	awaiting               []*awaitingWrite
	resolveMu              sync.Mutex
	landingWaits           *metrics.Counter
	landingSeconds         *metrics.Histogram
	undecodableRetirements *metrics.Counter
}

// ordinaryWrite is what a read-back needs to find an ordinary write of the bucket: its key, its
// body, and after: the key's revision a conditional write was conditional on, or the bucket stream's
// last sequence before an unconditional one, so the write, once stored, is at a later sequence.
// conn is the client an unconditional write was sent on.
type ordinaryWrite struct {
	key         string
	after       uint64
	conditional bool
	body        []byte
	conn        *bus.Client
}

// awaitingWrite is an ordinary write the bucket stored at revision, or whose record, if the bucket
// stored one, lies at or below revision. At revision 0 its answer never came or a condition refused
// it, and a later write of its key (later) or a read-back (readBack) bounds it. The source stores
// its record in ENVOY_NOTIFICATIONS after the bucket's acknowledgement, so the write counts as
// unreflected until a reading that started after the source stored that revision (resolveWrites).
type awaitingWrite struct {
	write    *softlimit.Write
	revision uint64
	ordinaryWrite
	// later is the revision of a later unconditional write of the same key acknowledged on the
	// same client, one whose connection never reconnects, guarded by contextRecords.awaitingMu. A
	// client keeps no reconnect buffer (ReconnectBufSize in bus/connect.go), so a write whose
	// attempt ended reached its server before the later one was sent, or never did, and its
	// record, if any, lies below later.
	later uint64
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
// stream's stored bytes at its leader through the storage client, and its landing series, the waits
// declared under each landing path, so each path's series reads 0 before its first wait.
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
	waits := s.registry.NewCounter(LandingWaitsSeries, "Waits of catch-up for the record of a context's head value to land in ENVOY_NOTIFICATIONS, by the path that waits.")
	for _, path := range landingPaths {
		waits.Declare([2]string{"path", string(path)})
	}
	return &contextRecords{
		admission:              admission,
		landingWaits:           waits,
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

// settleOrdinary reports the bucket's answer to the ordinary write w. A write whose connection had
// ended sent nothing (bus.ErrConnectionEnded), and an unconditional write the stream refused stored
// nothing: each leaves the count at once. Every other write stays counted until the source stores
// its record (resolveWrites): one stored at revision, and one whose revision is unknown, since its
// answer never came or a condition refused it, an answer that a server that lost its leadership
// gives while another stores the write. An unconditional write acknowledged on a client whose
// connection never reconnects, any but the storage client, bounds each earlier write of its key on
// that client whose revision is unknown (awaitingWrite.later).
func (s *Service) settleOrdinary(write *softlimit.Write, err error, w ordinaryWrite, revision uint64) {
	if errors.Is(err, bus.ErrConnectionEnded) || !w.conditional && errors.Is(err, bus.ErrStreamRefused) {
		write.NotStored()
		return
	}
	records, rerr := s.records()
	if rerr != nil {
		return
	}
	a := &awaitingWrite{write: write, revision: revision}
	if err != nil {
		a.revision, a.ordinaryWrite = 0, w
	}
	records.awaitingMu.Lock()
	defer records.awaitingMu.Unlock()
	if err == nil && !w.conditional && w.conn != nil && w.conn != s.store {
		for _, earlier := range records.awaiting {
			if earlier.conn == w.conn && earlier.key == w.key && earlier.later == 0 {
				earlier.later = revision
			}
		}
	}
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
// leaders. A write whose revision is unknown takes the revision of a later write of its key that
// bounds it (awaitingWrite.later), else its read-back's (readBack). A read-back that finds nothing
// decides nothing: nats-server v2.15.4 answers "no message" for a load error and from a leader that
// lost its quorum too, so the write stays counted. Each write at or below the last sourced revision
// (lastSourcedRevision) is then marked stored: the source has stored its record or passed where it
// would lie, so the next reading covers it.
func (s *Service) resolveWrites(ctx context.Context, records *contextRecords) error {
	records.resolveMu.Lock()
	defer records.resolveMu.Unlock()
	records.awaitingMu.Lock()
	awaiting := slices.Clone(records.awaiting)
	for _, a := range awaiting {
		if a.revision == 0 {
			a.revision = a.later
		}
	}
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
			if err := s.readBack(ctx, a); err != nil {
				return err
			}
		}
		known = known || a.revision != 0
	}
	if !known {
		return nil
	}
	through, held, err := s.lastSourcedRevision(ctx, s.store)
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

// readBack bounds a, an ordinary write whose revision is unknown, by its key's records in the
// bucket's stream, read at its leader, and sets its revision where it finds one. The key's first
// record after a conditional write's revision is the one write the bucket took on that condition, or
// a later write of the key that replaced it, since the bucket keeps one version of each key: a's
// record, if the bucket stored one, lies at or below it, whatever it holds. An unconditional write
// is the first record after its sequence that holds its body, and a later read goes on from the
// last record this one read. A read that finds nothing sets nothing.
func (s *Service) readBack(ctx context.Context, a *awaitingWrite) error {
	subject := "$KV." + native.ContextRecordsBucket + "." + a.key
	for {
		msg, err := s.store.NextBySubject(ctx, contextRecordsStream, subject, a.after+1)
		if errors.Is(err, bus.ErrNoMessage) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read back the write of %s after %d: %w", a.key, a.after, err)
		}
		if a.conditional || headerValue(msg.Header, kvOperationHeader) == "" && bytes.Equal(msg.Data, a.body) {
			a.revision, a.body = msg.Sequence, nil
			return nil
		}
		a.after = msg.Sequence
	}
}

// lastSourcedRevision is the newest revision of the bucket the source stored in ENVOY_NOTIFICATIONS
// through an epoch's consumer that a landing counts now (headEpoch.lastSourced), and held false where
// the newest record of the head and sync subjects is none such.
func (s *Service) lastSourcedRevision(ctx context.Context, conn *bus.Client) (revision uint64, held bool, err error) {
	epoch, err := s.currentHeadEpoch(ctx, conn)
	if err != nil {
		return 0, false, err
	}
	revision, anchor, err := epoch.lastSourced(ctx, conn)
	if err != nil || anchor.seq == 0 {
		return 0, false, err
	}
	if _, err := s.unchangedEpoch(ctx, ctx, conn, epoch, landing{}); err != nil {
		return 0, false, err
	}
	return revision, true, nil
}

// recordCharge is the stored size in ENVOY_NOTIFICATIONS of the record the bucket's source stores on
// subject for a write of body to the key whose subject is keySubject at revision: the body, the
// source's one header, the subject and the record's overhead (softlimit.StoredSize). The header is
// the source's in its cross-account form (contextstate.ChargedSourceHeader), the longer one, since
// the bucket can move into another account between the charge and the store.
func recordCharge(subject, keySubject string, revision uint64, body []byte) uint64 {
	return softlimit.StoredSize(subject, map[string][]string{streamSourceHeader: {contextstate.ChargedSourceHeader(keySubject, revision)}}, body)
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
