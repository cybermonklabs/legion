package catchup

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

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
// one declared writer of ENVOY_NOTIFICATIONS, and the series of its landing waits.
type contextRecords struct {
	admission              *softlimit.Writer
	landingWaits           *metrics.Counter
	landingSeconds         *metrics.Histogram
	undecodableRetirements *metrics.Counter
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
		if err := records.admission.Read(ctx); err != nil {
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

// settle reports the stream's answer to an admitted write: a refusal stored nothing; any other
// answer may have stored it, so its bytes stay counted until a reading reflects them.
func settle(write *softlimit.Write, err error) {
	if errors.Is(err, bus.ErrWrongLastSequence) || errors.Is(err, bus.ErrStreamRefused) {
		write.NotStored()
		return
	}
	write.Stored()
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
