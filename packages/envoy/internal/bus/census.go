package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/consumernames"
)

// The stream census reads every message the notification stream stores, once, through one durable
// pull consumer of its own, to count its recipients and its stored size (docs/architecture.md,
// "Recipients of a stored message"). Its calls are the session consumers' calls on the stream
// (CONSUMER.CREATE, INFO, LIST, MSG.NEXT and the acknowledgements), which the listener's grant
// already holds, so they go out on the SessionConsumers connection: the create and the reads
// through its requests (consumerRequest), where a refusal under the grant is
// ErrConsumerNotGranted, and the pull through nats.go's jetstream package (OpenCensus,
// CensusPull), whose Fetch is the one pinned pull nats.go gives.

// CensusDurable is the census's durable pull consumer on the stream. It has no filter subject, so it
// is handed every message the stream stores: a subject the deployed stream carries beyond this
// build's list, and the listener's own lanes (listenerOwnStreamLanes), of which it is the one
// consumer. It delivers to no session, and the listener only reads, counts and acknowledges what it
// is handed.
const CensusDurable = "envoy-stream-census"

// CensusPriorityGroup is the census durable's one priority group. Under the pinned-client policy the
// server gives every message to one pinned client of the group and puts that client's id on each
// message it delivers (Nats-Pin-Id); it unpins the client once it has sent no pull for the
// durable's PinnedTTL, or when the durable's leader moves, and pins the next client it delivers
// to. So the one listener that holds the pin is the one that counts, with no lease of its own.
const CensusPriorityGroup = "census"

// CensusMaxAckPending is how many of the census's messages the server holds delivered and
// unacknowledged at once, and the most one fetch takes (CensusPull.Fetch). It bounds what a change
// of holder counts twice: a holder that ends with a batch it counted and did not commit leaves at
// most these to the next.
const CensusMaxAckPending = 256

// CensusMinPinnedTTL is the shortest PinnedTTL MakeCensusConsumer takes: the floor of a test
// build's shorter one, where a deployment's listener gives 30 s. A third of it is each fetch's
// maximum wait (CensusPull.Fetch), and nats.go ends a fetch at most a second past its wait, so a
// holder that fetches again as soon as a fetch returns sends its next pull, which keeps its pin,
// within a third of the PinnedTTL and a second: at this floor, within two of its three seconds.
const CensusMinPinnedTTL = 3 * time.Second

// ErrCensusConsumerNotFound is returned by a census call on a stream that holds no census durable:
// never made, or deleted. Only MakeCensusConsumer makes one.
var ErrCensusConsumerNotFound = errors.New("bus: no census consumer")

// ErrCensusHoldLost wraps jetstream.ErrPinIDMismatch, the server's 423 answer to a census fetch whose
// pin id is no longer the pinned client's: the holder paused past the PinnedTTL, or the durable's
// leader moved, and another listener holds the census now or none does. The fetch is handed
// nothing, and its caller counts nothing more and is no longer the holder; nats.go forgets the pin
// id, so the next fetch asks with none and the server may pin it anew, under a new id.
var ErrCensusHoldLost = errors.New("bus: the census's pin id is no longer the pinned client's")

// censusConsumerConfig is the census durable's configuration: no filter subject, the pinned-client
// policy with its one priority group and pinnedTTL, an AckWait equal to pinnedTTL, since a change
// of pin delivers nothing again and a batch its holder did not acknowledge must come back to the
// next holder at about the time the pin moves, at most CensusMaxAckPending unacknowledged, and the
// whole stream from its first message, named rather than left to the zero value.
func censusConsumerConfig(pinnedTTL time.Duration) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:        CensusDurable,
		DeliverPolicy:  jetstream.DeliverAllPolicy,
		AckPolicy:      jetstream.AckExplicitPolicy,
		AckWait:        pinnedTTL,
		MaxAckPending:  CensusMaxAckPending,
		PriorityPolicy: jetstream.PriorityPolicyPinned,
		PinnedTTL:      pinnedTTL,
		PriorityGroups: []string{CensusPriorityGroup},
	}
}

// MakeCensusConsumer makes the census durable (CensusDurable) on the stream, with pinnedTTL its
// PinnedTTL and its AckWait (censusConsumerConfig). It is the one call that makes it, and it makes
// it only when its caller calls it: no read, open or fetch of the census does, since the census
// decides that its record exists before the durable may (docs/architecture.md, "A new baseline and
// a lost record"). It is made here, outside consumerFilterSubjects, which takes the listener's own
// lanes out of every other consumer's filter, so it carries them. The request is a create, never
// an update: the server answers a durable that is already there with these settings as made, and
// refuses one with others, which it leaves as it was. A pinnedTTL under CensusMinPinnedTTL is
// refused with no request. The create is a raw request of the caller census, and what it returns
// one operation of that caller.
func (s *SessionConsumers) MakeCensusConsumer(ctx context.Context, pinnedTTL time.Duration) (err error) {
	defer func() { s.client.apiBank().operationReturned(CallerCensus, OperationAPI, err) }()
	if pinnedTTL < CensusMinPinnedTTL {
		return fmt.Errorf("bus: a census PinnedTTL of %s, under %s", pinnedTTL, CensusMinPinnedTTL)
	}
	config := censusConsumerConfig(pinnedTTL)
	request := struct {
		Stream string                    `json:"stream_name"`
		Config *jetstream.ConsumerConfig `json:"config"`
		Action string                    `json:"action"`
	}{Stream: Stream, Config: &config, Action: "create"}
	var response consumerResponse
	if err := s.client.consumerRequest(ctx, CallerCensus, false, consumerAPI("CREATE", CensusDurable), request, &response); err != nil {
		return err
	}
	if response.Error != nil {
		return fmt.Errorf("bus: make the census consumer %s: %w", CensusDurable, response.Error)
	}
	return nil
}

// CensusInfo is the census durable as one read of its info gives it (SessionConsumers.CensusInfo).
type CensusInfo struct {
	// PinnedClientID is the id of the client the server pins in CensusPriorityGroup, the
	// Nats-Pin-Id it puts on each message it delivers to that client, and empty while it pins
	// none.
	PinnedClientID string
	// Delivered is the stream sequence of the last message the durable delivered
	// (Delivered.Stream), and AckFloor the stream sequence at and below which every message it
	// delivered is acknowledged (AckFloor.Stream).
	Delivered, AckFloor uint64
	// NumPending is how many of the stream's messages the durable has not delivered yet, and
	// NumAckPending how many it delivered that await an acknowledgement.
	NumPending    uint64
	NumAckPending int
}

// CensusInfo reads the census durable's info: the pinned client of its group, the stream sequences
// it delivered and acknowledged to, and its pending counts, or ErrCensusConsumerNotFound. The
// durable's leader answers it, as a consumer's info is answered. The read is a raw request of the
// caller census, and what it returns one operation of that caller.
func (s *SessionConsumers) CensusInfo(ctx context.Context) (info CensusInfo, err error) {
	defer func() { s.client.apiBank().operationReturned(CallerCensus, OperationAPI, err) }()
	var response consumerResponse
	if err := s.client.consumerRequest(ctx, CallerCensus, false, consumerAPI("INFO", CensusDurable), nil, &response); err != nil {
		return CensusInfo{}, err
	}
	if response.Error != nil {
		if response.Error.ErrorCode == jetstream.JSErrCodeConsumerNotFound {
			return CensusInfo{}, ErrCensusConsumerNotFound
		}
		return CensusInfo{}, fmt.Errorf("bus: read the census consumer %s: %w", CensusDurable, response.Error)
	}
	info = CensusInfo{
		Delivered:     response.Delivered.Stream,
		AckFloor:      response.AckFloor.Stream,
		NumPending:    response.NumPending,
		NumAckPending: response.NumAckPending,
	}
	for _, group := range response.PriorityGroups {
		if group.Group == CensusPriorityGroup {
			info.PinnedClientID = group.PinnedClientID
		}
	}
	return info, nil
}

// CensusPull is one listener's pull of the census durable (OpenCensus). It keeps the nats.go handle
// of the durable, which keeps the pin id the server last gave this listener and sends it with each
// fetch, so one listener holds one CensusPull for as long as it pulls: a pull opened again asks
// with no pin id, as a new client. It is bound to the connection it was opened on, and a fetch on a
// connection the client has since replaced fails (nats.ErrConnectionClosed); its caller then opens
// the census again.
type CensusPull struct {
	consumer jetstream.Consumer
	// maxWait is each fetch's maximum wait: a third of the durable's own PinnedTTL, so a holder
	// with nothing to read pulls again before its pin can lapse.
	maxWait time.Duration
}

// OpenCensus opens the census durable's pull, or returns ErrCensusConsumerNotFound: it makes
// nothing. It reads the durable through nats.go's jetstream package (its own CONSUMER.INFO), the
// one census request that does not go through consumerRequest, since that read is the only way
// nats.go gives a pull handle. A durable of that name that is not the census's, with no
// pinned-client policy, no CensusPriorityGroup or a PinnedTTL under CensusMinPinnedTTL, is
// refused, naming what it carries. Its read is an SDK request of the typed context's trace
// (NewJetStreamOn).
func (s *SessionConsumers) OpenCensus(ctx context.Context) (*CensusPull, error) {
	if err := s.client.ensureConnWithContext(ctx); err != nil {
		return nil, err
	}
	streams, err := NewJetStreamOn(s.client.Connection())
	if err != nil {
		return nil, fmt.Errorf("bus: open the census consumer %s: %w", CensusDurable, err)
	}
	consumer, err := streams.Consumer(ctx, Stream, CensusDurable)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return nil, ErrCensusConsumerNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("bus: open the census consumer %s: %w", CensusDurable, Reconnecting(err))
	}
	config := consumer.CachedInfo().Config
	if config.PriorityPolicy != jetstream.PriorityPolicyPinned || !slices.Contains(config.PriorityGroups, CensusPriorityGroup) || config.PinnedTTL < CensusMinPinnedTTL {
		// The policy is named as the server's API names it (pinned_client).
		policy, _ := json.Marshal(config.PriorityPolicy)
		return nil, fmt.Errorf("bus: the consumer %s carries priority policy %s, groups %q and PinnedTTL %s, not the census's pinned_client group %s with a PinnedTTL of %s or more",
			CensusDurable, policy, config.PriorityGroups, config.PinnedTTL, CensusPriorityGroup, CensusMinPinnedTTL)
	}
	return &CensusPull{consumer: consumer, maxWait: config.PinnedTTL / 3}, nil
}

// CensusMessage is one message a census fetch was handed.
type CensusMessage struct {
	// Sequence is the message's stream sequence, and Subject the subject the stream stored it on.
	Sequence uint64
	Subject  string
	// PinID is the Nats-Pin-Id the server put on this delivery: the pinned client's id, which a
	// holder compares with the durable's (CensusInfo.PinnedClientID) to know it still holds the
	// census.
	PinID string
	// StoredSize is the message's size as the stream stores it: its subject, its headers and its
	// data, without the Nats-Pin-Id header the server adds at delivery (storedHeaders).
	StoredSize int
	// Data is the message's body.
	Data []byte
	msg  jetstream.Msg
}

// Ack acknowledges the message on its own reply subject (jetstream.Msg.Ack), which the holder does
// once the batch it came in is committed. A refusal while nats.go reconnects the connection is
// ErrReconnecting (Reconnecting).
func (m CensusMessage) Ack() error {
	return Reconnecting(m.msg.Ack())
}

// Fetch takes the census's next messages, at most CensusMaxAckPending, with one pull request
// through CensusPriorityGroup under the pin id nats.go holds for this pull, waiting at most a
// third of the durable's PinnedTTL (nats.go's Fetch with FetchMaxWait). It uses no Consume and
// asks for nothing ahead, so no message waits in a client buffer past this batch. It returns once
// the batch is full or its wait has passed, which nats.go bounds by the wait and one second more,
// with the messages in the order the server delivered them, which is stream order.
//
// The server's 423 answer to a pin id it no longer pins is returned as ErrCensusHoldLost. Any
// other error the batch ended with, such as a move of the durable's leader, is returned as it is,
// named ErrReconnecting where nats.go refused the pull while it reconnects the connection
// (Reconnecting). An error returns no message: one the server delivered to a batch that failed
// stays unacknowledged and is delivered again once the durable's AckWait has passed.
func (p *CensusPull) Fetch() ([]CensusMessage, error) {
	batch, err := p.consumer.Fetch(CensusMaxAckPending, jetstream.FetchMaxWait(p.maxWait), jetstream.FetchPriorityGroup(CensusPriorityGroup))
	if err != nil {
		return nil, fmt.Errorf("bus: fetch the census: %w", Reconnecting(err))
	}
	var messages []CensusMessage
	var unread error
	for msg := range batch.Messages() {
		metadata, err := msg.Metadata()
		if err != nil {
			unread = err
			continue
		}
		pin, headers := storedHeaders(msg.Headers())
		messages = append(messages, CensusMessage{
			Sequence:   metadata.Sequence.Stream,
			Subject:    msg.Subject(),
			PinID:      pin,
			StoredSize: len(msg.Subject()) + headers + len(msg.Data()),
			Data:       msg.Data(),
			msg:        msg,
		})
	}
	switch err := batch.Error(); {
	case errors.Is(err, jetstream.ErrPinIDMismatch):
		return nil, fmt.Errorf("%w: %w", ErrCensusHoldLost, err)
	case err != nil:
		return nil, fmt.Errorf("bus: fetch the census: %w", Reconnecting(err))
	case unread != nil:
		return nil, fmt.Errorf("bus: read a census message's metadata: %w", unread)
	}
	return messages, nil
}

// pinIDHeader is the header nats-server puts on each message a consumer under the pinned-client
// policy delivers, holding the pinned client's id (v2.15.1 server/consumer.go,
// JSPullRequestNatsPinId). The stream never stores it: the server writes it onto the stored
// headers at delivery, after them (genHeader).
const pinIDHeader = "Nats-Pin-Id"

// storedHeaders reads a delivered census message's headers: the pin id the server put on the
// delivery, the last value of pinIDHeader, since the server adds its line after the stored
// headers, and the size of the headers as the stream stores them, without that line. A header
// block is its NATS/1.0 line, a "key: value" line for each value and an empty line, and a message
// stored with no header has none, though its delivery carries a block the server made for its pin
// id alone. nats.go hands the headers over decoded rather than as their bytes
// (jetstream.Msg.Headers), so each line is counted as nats.go writes a published message's, with
// one space after the colon: that is the stored bytes of every message a nats.go publisher stored,
// and a line another writer spaced otherwise, or an empty block, counts as nats.go would write it.
func storedHeaders(header nats.Header) (pin string, size int) {
	for key, values := range header {
		if key == pinIDHeader && len(values) > 0 {
			pin, values = values[len(values)-1], values[:len(values)-1]
		}
		for _, value := range values {
			size += len(key) + len(": ") + len(value) + len("\r\n")
		}
	}
	if size > 0 {
		size += len("NATS/1.0\r\n") + len("\r\n")
	}
	return pin, size
}

// storedSubjectsPrefix begins the name of each consumer StoredSubjects makes, and storedSubjectsIdle
// is how long the server keeps one that nothing pulls: a read that could not delete its consumer
// leaves it to the server for that long.
const (
	storedSubjectsPrefix = "envoy-stored-subjects-"
	storedSubjectsIdle   = 30 * time.Second
)

// storedSubjectsBatch is the most messages one pull of StoredSubjects asks for.
const storedSubjectsBatch = 1024

// StoredSubjects hands each the stream sequence and subject of every message the stream stores at a
// sequence from from through through, in stream order: the floor counting's reader of the stream
// (docs/architecture.md, "Service durables"). It reads headers only, through a consumer of its own
// with a name and no durable name, so no service durable (IsServiceDurable), no acknowledgement and
// one copy in memory, which it makes to start at from and deletes once the read is done; the
// server removes one it could not delete once nothing has pulled it for storedSubjectsIdle. A
// sequence the stream does not hold is handed nothing, so a caller tells a removed message by its
// absence. Each pull asks for what the server holds now and waits for nothing (FetchNoWait), so
// the read ends at the first pull handed no message, at a message past through, or at the stream's
// last message. Its calls are the session consumers' create, pull and delete, which the listener's
// grant holds on any consumer of the stream: the create and the delete are SDK requests of the
// typed context's trace (NewJetStreamOn), and its pulls are no API requests.
func (s *SessionConsumers) StoredSubjects(ctx context.Context, from, through uint64, each func(sequence uint64, subject string)) error {
	from = max(from, 1)
	if from > through {
		return nil
	}
	if err := s.client.ensureConnWithContext(ctx); err != nil {
		return err
	}
	streams, err := NewJetStreamOn(s.client.Connection())
	if err != nil {
		return fmt.Errorf("bus: read the stored subjects from %d: %w", from, err)
	}
	consumer, err := streams.CreateConsumer(ctx, Stream, jetstream.ConsumerConfig{
		Name:              storedSubjectsPrefix + nuid.Next(),
		DeliverPolicy:     jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:       from,
		AckPolicy:         jetstream.AckNonePolicy,
		HeadersOnly:       true,
		MemoryStorage:     true,
		Replicas:          1,
		InactiveThreshold: storedSubjectsIdle,
	})
	if err != nil {
		return fmt.Errorf("bus: read the stored subjects from %d: %w", from, Reconnecting(err))
	}
	name := consumer.CachedInfo().Name
	defer func() {
		deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RequestTimeout)
		defer cancel()
		_ = streams.DeleteConsumer(deleteCtx, Stream, name)
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch, err := consumer.FetchNoWait(storedSubjectsBatch)
		if err != nil {
			return fmt.Errorf("bus: read the stored subjects from %d: %w", from, Reconnecting(err))
		}
		handed, done := 0, false
		var unread error
		for msg := range batch.Messages() {
			handed++
			metadata, err := msg.Metadata()
			if err != nil {
				unread = err
				continue
			}
			sequence := metadata.Sequence.Stream
			if sequence > through {
				done = true
				continue
			}
			each(sequence, msg.Subject())
			if sequence == through || metadata.NumPending == 0 {
				done = true
			}
		}
		switch err := batch.Error(); {
		case err != nil:
			return fmt.Errorf("bus: read the stored subjects from %d: %w", from, Reconnecting(err))
		case unread != nil:
			return fmt.Errorf("bus: read a stored message's metadata: %w", unread)
		case handed == 0 || done:
			return nil
		}
	}
}

// ConsumerList is the stream's consumers as one paged read of the consumer list gave them
// (SessionConsumers.ListConsumers).
type ConsumerList struct {
	// Consumers holds the info of each consumer the server read, each once: its name, its durable
	// name (Config.Durable, empty for one made with Name alone), Created, its filters
	// (Config.FilterSubject and Config.FilterSubjects, both empty for none) and its
	// acknowledgement floor (AckFloor.Stream) among it.
	Consumers []*jetstream.ConsumerInfo
	// Missing names each consumer the stream holds that the server could not read: one none of
	// whose servers is up, or whose leader did not answer in time, and each one Offline names. None
	// of them is in Consumers, although the server's answer can place an entry for one there, with
	// its configuration and none of its position: a caller keeps what it last read of it.
	Missing []string
	// Offline maps each consumer the server holds and does not run to the reason it gives, such as
	// a configuration only a newer server can run; nil when there is none.
	Offline map[string]string
	// Selections is what the selection record of each fresh-named service durable answered beside
	// this read (ReadSelections), by the durable's logical name (ServiceDurableOf): which of its
	// physical consumers is the durable. Nil for a read no record was read beside, which gives no
	// fresh-named durable an incarnation.
	Selections map[string]DurableSelection
}

// DurableSelection is what one plain read of a fresh-named service durable's selection record
// answered (ReadSelections).
type DurableSelection struct {
	// Read says the record answered: a record of the durable's own key whose names its family's
	// fence passes (consumernames.CheckFamily). A read that failed or did not answer in time, a key
	// that holds no record or a delete marker, and a record that names consumers of another
	// family's, prove nothing.
	Read bool
	// Current is the physical consumer the record selects, the durable's one incarnation, and ""
	// where it selects none.
	Current string
}

// ReadSelections reads, beside list, the selection record of each fresh-named service durable
// list holds a consumer of (ServiceDurableOf's SelectionKey), and of each logical name of tracked,
// a listener's durable whose state its caller holds from an earlier read, once each, and answers
// what each record answered, by the durable's logical name. Each read is one plain read of the
// durable's key in the session consumers' selection bucket (consumernames.KVStore.Read, a stream
// message get from the bucket's leader, which the listener's grant holds as KVRecordStore): it
// never settles, adopts, ensures or writes a record or a consumer, so the census, which only
// measures, changes nothing of the naming. Every read goes out within ctx, one budget for all of
// them, and a read that does not answer within it proves nothing (DurableSelection.Read).
func (s *SessionConsumers) ReadSelections(ctx context.Context, list ConsumerList, tracked []string) map[string]DurableSelection {
	keys := map[string]string{}
	for _, info := range list.Consumers {
		if durable, ok := ServiceDurableOf(info); ok && durable.SelectionKey != "" {
			keys[durable.Logical] = durable.SelectionKey
		}
	}
	for _, logical := range tracked {
		keys[logical] = consumernames.DurableKey(logical)
	}
	if len(keys) == 0 {
		return nil
	}
	store := s.client.SelectionStore()
	selections := make(map[string]DurableSelection, len(keys))
	for logical, key := range keys {
		record, _, err := store.Read(ctx, key)
		if err == nil {
			err = consumernames.CheckFamily(consumernames.SessionFamily, key, record)
		}
		if err != nil {
			selections[logical] = DurableSelection{}
			continue
		}
		selections[logical] = DurableSelection{Read: true, Current: record.Current}
	}
	return selections
}

// ListConsumers reads every consumer of the stream with the paged consumer list (listConsumers,
// 256 consumers a page), keeping the names the server reports missing or offline. A page the
// server refuses, or that does not come, fails the whole read: no list is returned that a page
// left out of.
//
// A consumer's absence from the list is no proof that it was deleted, and only ConsumerGone is.
// The server counts each page's consumers from the read's offset in name order, so a consumer made
// or deleted during the read, whose name sorts before a page's offset, moves the names after it by
// one: the read then holds one of them twice, which it keeps once, or leaves one out.
func (s *SessionConsumers) ListConsumers(ctx context.Context) (ConsumerList, error) {
	var list ConsumerList
	missing, offline, err := s.listConsumers(ctx, func(info *jetstream.ConsumerInfo) {
		list.Consumers = append(list.Consumers, info)
	})
	if err != nil {
		return ConsumerList{}, err
	}
	list.Missing, list.Offline = missing, offline
	return list, nil
}

// The JetStream error codes of a consumer the server holds and does not run (nats-server v2.15.1
// server/jetstream_errors_generated.go), which nats.go names no constant for: JSConsumerOfflineErr,
// a consumer none of whose servers is up, and JSConsumerOfflineReasonErrF, one whose configuration
// the server cannot run.
const (
	jsErrCodeConsumerOffline       jetstream.ErrorCode = 10119
	jsErrCodeConsumerOfflineReason jetstream.ErrorCode = 10195
)

// ConsumerGone reports whether the stream holds no consumer named name, with one read of its info
// (CONSUMER.INFO): true only where the server answers that it holds no such consumer
// (jetstream.JSErrCodeConsumerNotFound, 10014), and false where it holds it, one it does not run
// included, whose servers are all down or whose configuration it cannot run. Any other outcome is
// an error: an info read no server answered, as for a consumer whose servers are down where no
// meta leader answers for it, a refusal under the grant (ErrConsumerNotGranted), a read made while
// NATS reconnects (ErrReconnecting), and every other answer of the server's. It is the one proof
// that a durable was deleted: a consumer list that leaves its name out proves nothing
// (ListConsumers). A name that is empty or holds a `.`, `*`, `>` or white space names no consumer
// and would make another API subject, so it is refused with no request. The read is a raw request
// of the caller census, and what it returns one operation of that caller.
func (s *SessionConsumers) ConsumerGone(ctx context.Context, name string) (gone bool, err error) {
	defer func() { s.client.apiBank().operationReturned(CallerCensus, OperationAPI, err) }()
	if name == "" || strings.ContainsAny(name, ".*>") || strings.ContainsFunc(name, unicode.IsSpace) {
		return false, fmt.Errorf("bus: %q names no consumer", name)
	}
	var response consumerResponse
	if err := s.client.consumerRequest(ctx, CallerCensus, false, consumerAPI("INFO", name), nil, &response); err != nil {
		return false, err
	}
	if response.Error == nil {
		return false, nil
	}
	switch response.Error.ErrorCode {
	case jetstream.JSErrCodeConsumerNotFound:
		return true, nil
	case jsErrCodeConsumerOffline, jsErrCodeConsumerOfflineReason:
		return false, nil
	}
	return false, fmt.Errorf("bus: read consumer %s: %w", name, response.Error)
}
