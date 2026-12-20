package main

// The stream census's judgment of what it reads: the eligible recipients of each stored message by
// kind, its family and its stored size (docs/architecture.md, "Recipients of a stored message"), the
// series it observes them on, and the PinnedTTL of its durable. It only measures: nothing here
// delivers, sweeps, relays or acknowledges anything.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
)

// censusPinnedTTL is the census durable's PinnedTTL in a deployed build: how long the server keeps
// its pin on a listener that sends no pull, and the durable's AckWait beside it.
const censusPinnedTTL = 30 * time.Second

// censusPinnedTTLBuild is a test build's shorter PinnedTTL of the census durable, as
// time.ParseDuration reads it, which a test that runs the listener's binary sets with
// -ldflags "-X main.censusPinnedTTLBuild=<d>", so a pin that lapses moves within seconds rather
// than half a minute. It is empty in every other build, which keeps censusPinnedTTL.
var censusPinnedTTLBuild string

// listenerCensusPinnedTTL is the PinnedTTL this binary's census runs with (censusPinnedTTLOf).
var listenerCensusPinnedTTL = censusPinnedTTLOf(censusPinnedTTLBuild)

// censusPinnedTTLOf is value, the build's censusPinnedTTLBuild, as the census's PinnedTTL:
// censusPinnedTTL when value is empty. A value that is no positive duration, or one under the
// shortest PinnedTTL the census durable takes (bus.CensusMinPinnedTTL), is a broken build, and
// stops it at package init naming the variable: a fetch waits a third of the PinnedTTL, and under
// that floor a holder could lose its pin between two of its own pulls.
func censusPinnedTTLOf(value string) time.Duration {
	ttl := listenerBuildDuration("censusPinnedTTLBuild", value, censusPinnedTTL)
	if ttl < bus.CensusMinPinnedTTL {
		panic("main.censusPinnedTTLBuild is " + strconv.Quote(value) + ", under the census durable's shortest PinnedTTL " + bus.CensusMinPinnedTTL.String())
	}
	return ttl
}

// The kinds of recipient the census counts (docs/architecture.md, "Recipients of a stored
// message"), the values of envoy_stream_message_recipients' kind label beside metrics.Other, which
// no recipient the census counts is.
const (
	censusKindSession        = "session"
	censusKindRole           = "role"
	censusKindServiceDurable = "service_durable"
)

// Every series the stream census writes beside the three of its committed record
// (censusstate.Store.RegisterCensusSeries).
const (
	streamMessagesStoredMetric        = "envoy_stream_messages_stored_total"
	streamMessageRecipientsMetric     = "envoy_stream_message_recipients"
	streamMessageSizeMetric           = "envoy_stream_message_size_bytes"
	streamMessageRecipientBytesMetric = "envoy_stream_message_recipient_bytes_total"
	streamCensusResetsMetric          = "envoy_stream_census_resets_total"
	streamCensusPendingMetric         = "envoy_stream_census_pending"
	streamCensusListReadsMetric       = "envoy_stream_census_list_reads_total"
)

// censusRecipientBuckets are the bounds of envoy_stream_message_recipients: 0 alone, since a stored
// message with no recipient of a kind is the case a reading looks for, then each step up to a
// team topic's thousand sessions.
var censusRecipientBuckets = []float64{0, 1, 2, 3, 5, 10, 20, 50, 100, 200, 500, 1000}

// censusSizeBuckets are the bounds of envoy_stream_message_size_bytes, by fours from a short
// envelope's 256 bytes up to past the server's default 1 MiB maximum payload.
var censusSizeBuckets = []float64{256, 1024, 4096, 16384, 65536, 262144, 1048576, 4194304}

// streamCensusSeries is the census's own series on the listener's registry, which
// registerStreamCensusSeries registers only once the listener's NATS user is known to hold the
// session consumers' calls (censusStore.openOnceGranted). A nil streamCensusSeries records
// nothing.
type streamCensusSeries struct {
	stored         *metrics.FixedCounter
	recipients     *metrics.FixedHistogram
	size           *metrics.FixedHistogram
	recipientBytes *metrics.FixedCounter
	resets         *metrics.FixedCounter
	pending        *metrics.FixedGauge
	listReads      *metrics.FixedCounter
}

// registerStreamCensusSeries registers on met every census series of docs/architecture.md's
// "Delivery and traffic series": the three of store's committed record, from one snapshot each
// scrape (censusstate.Store.RegisterCensusSeries), and the census's own, each by family from
// bus.SubjectFamilies and the recipients by kind too, every series written from here on. The two
// histograms carry their maximum gauges (metrics.Registry.NewFixedHistogramWithMax) on the real
// clock.
func registerStreamCensusSeries(met *metrics.Registry, store *censusstate.Store) *streamCensusSeries {
	store.RegisterCensusSeries(met)
	family := metrics.Label{Name: "family", Values: bus.SubjectFamilies()}
	kind := metrics.Label{Name: "kind", Values: []string{censusKindSession, censusKindRole, censusKindServiceDurable}}
	return &streamCensusSeries{
		stored: met.NewFixedCounter(streamMessagesStoredMetric,
			"Stored messages of the notification stream the census counted, once each, by the family of their subject", family),
		recipients: met.NewFixedHistogramWithMax(streamMessageRecipientsMetric,
			"The distinct eligible recipients of each stored message the census counted, observed once for each kind, 0 included", censusRecipientBuckets, nil, family, kind),
		size: met.NewFixedHistogramWithMax(streamMessageSizeMetric,
			"The stored size of each stored message the census counted, its subject, headers and data, in bytes; the count is the stored messages counted", censusSizeBuckets, nil, family),
		recipientBytes: met.NewFixedCounter(streamMessageRecipientBytesMetric,
			"The stored size of each stored message the census counted times its distinct eligible recipients of the kind, summed, in bytes", family, kind),
		resets: met.NewFixedCounter(streamCensusResetsMetric,
			"New counts the census started after it lost its record, counted by the one listener whose new record won"),
		pending: met.NewFixedGauge(streamCensusPendingMetric,
			"The census's own backlog on its durable envoy-stream-census"),
		listReads: met.NewFixedCounter(streamCensusListReadsMetric,
			"Reads of the notification stream's consumer list the census made"),
	}
}

// observe records every count of a judged batch (judgeCensusBatch), in its order: the stored
// message once in its family, its recipients once for each kind, 0 included, its stored size, and
// its stored size times its recipients of each kind. It reads nothing and cannot fail, so a batch
// is observed whole or not at all: every result was prepared before it, and a batch judged not
// ready has none.
func (s *streamCensusSeries) observe(counts []censusCount) {
	if s == nil {
		return
	}
	for _, count := range counts {
		s.stored.Inc(count.family)
		s.recipients.Observe(float64(count.sessions), count.family, censusKindSession)
		s.recipients.Observe(float64(count.roles), count.family, censusKindRole)
		s.recipients.Observe(float64(count.serviceDurables), count.family, censusKindServiceDurable)
		s.size.Observe(float64(count.size), count.family)
		s.recipientBytes.Add(int64(count.size*count.sessions), count.family, censusKindSession)
		s.recipientBytes.Add(int64(count.size*count.roles), count.family, censusKindRole)
		s.recipientBytes.Add(int64(count.size*count.serviceDurables), count.family, censusKindServiceDurable)
	}
}

// setPending sets envoy_stream_census_pending to the census durable's backlog: the messages it has
// not delivered and those it delivered and holds unacknowledged, a batch the census holds not
// ready (errCensusNotReady) among them.
func (s *streamCensusSeries) setPending(pending uint64) {
	if s == nil {
		return
	}
	s.pending.Set(float64(pending))
}

// listRead counts one read of the stream's consumer list (envoy_stream_census_list_reads_total).
func (s *streamCensusSeries) listRead() {
	if s == nil {
		return
	}
	s.listReads.Inc()
}

// reset counts one new count the census started after it lost its record
// (envoy_stream_census_resets_total).
func (s *streamCensusSeries) reset() {
	if s == nil {
		return
	}
	s.resets.Inc()
}

// censusCount is one stored message as the census counts it: its family (bus.SubjectFamily), its
// stored size (bus.CensusMessage.StoredSize), and its distinct eligible recipients of each kind.
type censusCount struct {
	family          string
	size            int
	sessions        int
	roles           int
	serviceDurables int
}

// errCensusNotReady is wrapped by judgeCensusBatch's answer for a batch whose eligibility it
// cannot judge whole: unknown eligibility is no count of zero recipients.
var errCensusNotReady = errors.New("the census's eligibility evidence is incomplete")

// judgeCensusBatch prepares the count of every message of batch (censusCount), in its order, or
// answers errCensusNotReady with no count at all. Every input is there first: a read of the
// consumer list (durables) that judged every service durable it holds, the known-session copy
// opened and the interest copy servable, as the publish route's count requires of them
// (recipientCounts), and the holders of each controller notice lane a message of the batch is
// stored on. Each distinct lane is read once (store.Registry.ReadLaneHolders), all under one
// budget for the whole batch, recipientLaneReadTimeout on d's clock, and a read that did not
// answer is no empty set of holders. The copies are checked again once every message is judged,
// since a copy that stopped answering while the batch was judged answered its matches with none.
// So a batch is judged whole or not at all, and its caller observes and commits nothing of one
// judged not ready.
func judgeCensusBatch(ctx context.Context, d *listenerDeps, durables *censusDurables, batch []bus.CensusMessage) ([]censusCount, error) {
	listed := durables.listed.Load()
	if listed == nil {
		return nil, fmt.Errorf("%w: the census has read no consumer list yet", errCensusNotReady)
	}
	if len(listed.unknown) > 0 {
		return nil, fmt.Errorf("%w: the selection record of the service durable %s proves nothing, and no read confirmed its filters", errCensusNotReady, strings.Join(listed.unknown, ", "))
	}
	if err := censusCopiesReady(d); err != nil {
		return nil, err
	}
	holders, err := readCensusLaneHolders(ctx, d, batch)
	if err != nil {
		return nil, err
	}
	counts := make([]censusCount, len(batch))
	for i, message := range batch {
		counts[i] = censusCountOf(d, holders, listed.filters, message)
	}
	if err := censusCopiesReady(d); err != nil {
		return nil, err
	}
	return counts, nil
}

// censusCopiesReady is nil while both copies a session count reads can be served: the
// known-session store opened (session.KnownSessions.Opened) and the interest copy servable
// (store.Registry.Servable), the two halves of the candidates.
func censusCopiesReady(d *listenerDeps) error {
	if !d.known.Opened() {
		return fmt.Errorf("%w: the known-session store is not open", errCensusNotReady)
	}
	if err := d.registry.Servable(); err != nil {
		return fmt.Errorf("%w: the interest copy cannot be served: %w", errCensusNotReady, err)
	}
	return nil
}

// readCensusLaneHolders reads the holders of each controller notice lane batch stores a message on,
// keyed by the lane's controller role (bus.ControllerNoticeRole), with one ReadLaneHolders of the
// lane each, in the batch's order, all within one budget: recipientLaneReadTimeout on d's clock,
// scaled as the publish route's lane read is (sendRequestBound). A read that failed or did not
// answer within what is left of the budget makes the whole batch not ready.
func readCensusLaneHolders(ctx context.Context, d *listenerDeps, batch []bus.CensusMessage) (map[string]store.LaneHolders, error) {
	var lanes []string
	seen := map[string]bool{}
	for _, message := range batch {
		if role, lane := bus.ControllerNoticeRole(message.Subject); lane && !seen[role] {
			seen[role] = true
			lanes = append(lanes, message.Subject)
		}
	}
	if len(lanes) == 0 {
		return nil, nil
	}
	budget, cancel := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(recipientLaneReadTimeout))
	defer cancel()
	holders := make(map[string]store.LaneHolders, len(lanes))
	for _, lane := range lanes {
		read, err := d.registry.ReadLaneHolders(budget, []string{lane})
		if err != nil {
			return nil, fmt.Errorf("%w: read the holders of the controller notice lane %s: %w", errCensusNotReady, lane, err)
		}
		role, _ := bus.ControllerNoticeRole(lane)
		holders[role] = read
	}
	return holders, nil
}

// censusCountOf is message's count, judged on holders, the batch's lane holders by role, and
// listed, the census's last read of the service durables:
//
//   - service_durable: each service durable whose filter takes the subject, or that has none
//     (serviceDurableFilters.recipientsOf), for every subject, the listener's own lanes included.
//   - On a lane of the listener's own (bus.ListenerOwnLaneOf) no session and no role reads the
//     message, the listener reads it itself, but for a kept copy of a role
//     (bus.ParseKeptRoleSubject), which counts that role.
//   - role: a role forward, a message on an agent subject that the relay's one rule tells a role
//     message (readRoleFrame), counts its role, and not the session the subject names.
//   - session: each candidate the publish route's count walks (recipientJudgment.eachRecipient),
//     the known-session records and the interest rows of every machine, that delivery's own
//     judgment of its stored topics keeps for the subject, built as the publish route's count
//     builds it (judgmentOf). The envelope's source session is never one. A message on
//     a session's own agent subject, in either form, counts that session though its topics leave
//     its inbox out, as its own consumer filters on that subject (sessionFilter), but only where
//     it has a known-session record or an interest row: an unknown subject id makes no session.
func censusCountOf(d *listenerDeps, holders map[string]store.LaneHolders, listed serviceDurableFilters, message bus.CensusMessage) censusCount {
	subject := message.Subject
	count := censusCount{family: bus.SubjectFamily(subject), size: message.StoredSize, serviceDurables: listed.recipientsOf(subject)}
	if bus.ListenerOwnLaneOf(subject) != "" {
		if _, _, kept := bus.ParseKeptRoleSubject(subject); kept {
			count.roles = 1
		}
		return count
	}
	source, roleMessage := censusEnvelopeMarks(message.Data)
	addressed := ""
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		addressed = agentSubjectSession(subject)
	}
	forward := addressed != "" && roleMessage
	if forward {
		count.roles = 1
	}
	var laneHolders store.LaneHolders
	if role, lane := bus.ControllerNoticeRole(subject); lane {
		laneHolders = holders[role]
	}
	// A session the subject addresses is counted on its own, once, where its own consumer takes the
	// message, and is never counted as a role forward's holder: the walk leaves it out either way.
	ownInbox := addressed != "" && !forward && addressed != source && censusCandidateKnown(d, addressed)
	count.sessions = judgmentOf(subject, laneHolders).eachRecipient(d, func(sessionID string) bool {
		return sessionID == source || ((forward || ownInbox) && sessionID == addressed)
	}, nil)
	if ownInbox {
		count.sessions++
	}
	return count
}

// censusCandidateKnown reports whether sessionID is a candidate of the session count: the
// known-session store holds its record within the retention (session.KnownSessions.Get), or the
// interest copy holds its row (store.Registry.Cached), each from memory.
func censusCandidateKnown(d *listenerDeps, sessionID string) bool {
	if _, known := d.known.Get(sessionID); known {
		return true
	}
	_, row := d.registry.Cached(sessionID)
	return row
}

// censusEnvelopeMarks reads the two marks of a stored message's envelope the census turns on, each
// by its exact key as the relay reads a frame (readRoleFrame, eachTopLevelField): its source
// session (source_session), which is never a recipient, and whether it is a role message at all.
// A message no read can tell names no source and is no role message.
func censusEnvelopeMarks(data []byte) (source string, roleMessage bool) {
	frame, err := readRoleFrame(data)
	if err != nil {
		return "", false
	}
	var raw json.RawMessage
	// readRoleFrame read these bytes by the same walk with no error, so this walk ends the same way.
	_ = eachTopLevelField(frame.data, func(key, value []byte) {
		if keyNames(key, "source_session") {
			raw = value
		}
	})
	source, _ = fieldText("source_session", raw)
	return source, frame.role != ""
}

// serviceDurableFilters is the census's service durables' filter subjects, each durable's by its
// logical name (bus.ServiceDurableOf), none for a durable that takes the whole stream.
type serviceDurableFilters map[string][]string

// serviceDurablesRead is one state of the census's service durables, as a read of the consumer
// list leaves it (censusDurables.read). A state is never changed once censusDurables publishes it.
type serviceDurablesRead struct {
	filters serviceDurableFilters
	// unknown is the logical name of each fresh-named durable the read lists a consumer of, whose
	// selection record proved nothing and whose filters no read confirmed, in order: its
	// eligibility is unknown, never no recipient, so no batch is judged on this state
	// (judgeCensusBatch) until a read of its record answers.
	unknown []string
}

// recipientsOf is how many of the service durables take a message on subject: each whose filters
// hold one that matches it (bus.SubjectContains), and each with no filter.
func (f serviceDurableFilters) recipientsOf(subject string) int {
	n := 0
	for _, filters := range f {
		if len(filters) == 0 || slices.ContainsFunc(filters, func(filter string) bool { return bus.SubjectContains(filter, subject) }) {
			n++
		}
	}
	return n
}

// censusDurables is the census's service durables as its reads of the consumer list leave them
// (read), which every batch judges its service_durable recipients by (judgeCensusBatch). Before
// its first read it holds none, and no batch is ready.
type censusDurables struct {
	listed atomic.Pointer[serviceDurablesRead]
	// incarnations is the consumer each durable of listed took its filters from, by the durable's
	// logical name: its own name, or for a fresh-named durable the incarnation its selection record
	// selected. Only the goroutine that reads the list (read, tracked) touches it.
	incarnations map[string]string
	// logger is where read logs, once for each durable (unknownLogged), that a durable's first
	// selection record cannot be read, so the batches it holds are not held in silence; nil logs
	// nothing.
	logger        *logging.Logger
	unknownLogged map[string]bool
}

// read takes list, one whole read of the stream's consumer list (bus.SessionConsumers.ListConsumers)
// with the selection records read beside it (bus.ConsumerList.Selections), as the service
// durables from here on, one each by its logical name (listedDurablesOf), with its incarnation's
// filters. A durable the read gives no incarnation keeps the entry the last read gave it while
// listedDurables.stands says so: one the list names missing or offline, since the server could not
// read it; one whose selection record proves nothing at this read, which switches nothing; and one
// the last read held and this one leaves out with neither mark, until gone, asked of the
// incarnation, answers that the server holds no such consumer (bus.SessionConsumers.ConsumerGone):
// a paged list read while a consumer is made or deleted can leave a live name out, and only the
// consumer's own info proves it gone. A fresh-named durable the read lists whose record proves
// nothing and which keeps no entry is unknown, and the state it publishes judges no batch.
func (d *censusDurables) read(list bus.ConsumerList, gone func(name string) bool) {
	listed := listedDurablesOf(list)
	next := serviceDurablesRead{filters: serviceDurableFilters{}}
	incarnations := map[string]string{}
	for logical, info := range listed.incarnations {
		next.filters[logical], incarnations[logical] = floorFilters(info.Config), info.Name
	}
	if last := d.listed.Load(); last != nil {
		for logical, filters := range last.filters {
			if _, read := next.filters[logical]; read {
				continue
			}
			if incarnation := d.incarnation(logical); listed.stands(logical, incarnation, gone) {
				next.filters[logical], incarnations[logical] = filters, incarnation
			}
		}
	}
	for logical := range listed.unknown {
		if _, kept := next.filters[logical]; !kept {
			next.unknown = append(next.unknown, logical)
		}
	}
	slices.Sort(next.unknown)
	for _, logical := range next.unknown {
		if d.unknownLogged[logical] {
			continue
		}
		if d.unknownLogged == nil {
			d.unknownLogged = map[string]bool{}
		}
		d.unknownLogged[logical] = true
		if d.logger != nil {
			d.logger.Warn("the census holds its batches: the first selection record of a service durable cannot be read, so its eligibility is unknown",
				slog.String("durable", logical))
		}
	}
	d.incarnations = incarnations
	d.listed.Store(&next)
}

// incarnation is the consumer the census took logical's state from: logical itself for a state no
// read recorded one of.
func (d *censusDurables) incarnation(logical string) string {
	if name, ok := d.incarnations[logical]; ok {
		return name
	}
	return logical
}

// tracked is the logical name of each fresh-named durable the census holds a state of, whose
// selection record the next read of the list reads too (bus.SessionConsumers.ReadSelections),
// though that read lists no consumer of it.
func (d *censusDurables) tracked() []string {
	var fresh []string
	for logical, name := range d.incarnations {
		if name != logical {
			fresh = append(fresh, logical)
		}
	}
	return fresh
}

// listedDurables is one read of the consumer list as the census's service durables take it
// (listedDurablesOf).
type listedDurables struct {
	// incarnations is the consumer the read gives each service durable, by the durable's logical
	// name (bus.ServiceDurableOf): a durable of a fixed name its own consumer, and a fresh-named
	// one the consumer its selection record selects, where the record answered at this read and
	// the list read that consumer. No other consumer of a fresh-named durable is one: neither a
	// candidate made before the record publishes it, nor a predecessor still held after the record
	// moved on.
	incarnations map[string]*jetstream.ConsumerInfo
	// unknown is each fresh-named durable the read lists a consumer of whose selection record
	// proved nothing at this read, or was not read, by its logical name. A record that answered
	// selects its consumer or proves it selects none.
	unknown map[string]bool
	// selections is what each fresh-named durable's record answered (bus.ConsumerList.Selections).
	selections map[string]bus.DurableSelection
	// held is every consumer name the read holds, and unread every name it names missing or
	// offline.
	held, unread map[string]bool
}

// listedDurablesOf is list as the census's service durables take it.
func listedDurablesOf(list bus.ConsumerList) listedDurables {
	l := listedDurables{incarnations: map[string]*jetstream.ConsumerInfo{}, unknown: map[string]bool{}, selections: list.Selections, held: map[string]bool{}, unread: map[string]bool{}}
	for _, name := range list.Missing {
		l.unread[name] = true
	}
	for name := range list.Offline {
		l.unread[name] = true
	}
	for _, info := range list.Consumers {
		l.held[info.Name] = true
		durable, ok := bus.ServiceDurableOf(info)
		if !ok {
			continue
		}
		if durable.SelectionKey != "" {
			selection := list.Selections[durable.Logical]
			if !selection.Read {
				l.unknown[durable.Logical] = true
				continue
			}
			if selection.Current != info.Name {
				continue
			}
		}
		l.incarnations[durable.Logical] = info
	}
	return l
}

// stands reports whether a state the census holds of the service durable logical, taken from its
// consumer incarnation, stands at this read, which gives logical no incarnation. Where logical's
// selection record answered beside the read: one that proves nothing switches nothing, and the
// state stands; one that selects another consumer, or none, retires the state. Otherwise the state
// stands while the read does not hold incarnation, and names it missing or offline, or gone, asked
// then, does not prove it deleted.
func (l listedDurables) stands(logical, incarnation string, gone func(name string) bool) bool {
	if selection, answered := l.selections[logical]; answered {
		if !selection.Read {
			return true
		}
		if selection.Current != incarnation {
			return false
		}
	}
	return !l.held[incarnation] && (l.unread[incarnation] || !gone(incarnation))
}
