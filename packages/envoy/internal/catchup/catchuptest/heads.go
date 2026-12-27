//go:build unix

package catchuptest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ContextRecordsStream is the stream of envoy_context_records.
const ContextRecordsStream = "KV_" + native.ContextRecordsBucket

func ContextID(t testing.TB, sid string, projects ...string) string {
	t.Helper()
	cid, err := native.ContextID(sid, native.ProjectScopePerson, false, projects)
	if err != nil {
		t.Fatal(err)
	}
	return cid
}

// HeadSourceConsumer is the name of epoch's durable consumer of the bucket's stream, through which
// ENVOY_NOTIFICATIONS sources the head keys, and HeadSourceDeliver its deliver subject, which
// names the epoch so no other epoch's source takes its deliveries.
func HeadSourceConsumer(epoch uint64) string {
	return "envoy_context_heads_" + strconv.FormatUint(epoch, 10)
}

func HeadSourceDeliver(epoch uint64) string {
	return "envoy.context.heads." + strconv.FormatUint(epoch, 10)
}

// HeadSourceTransforms are the source's two subject transforms, the parent design's: each head key
// to its head subject, and h.sync to the sync subject.
func HeadSourceTransforms() []jetstream.SubjectTransformConfig {
	return []jetstream.SubjectTransformConfig{
		{Source: "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".*.*", Destination: native.ContextPrefix + "{{wildcard(1)}}.{{wildcard(2)}}"},
		{Source: native.ContextSyncKeySubject, Destination: native.ContextSyncSubject},
	}
}

// AttachHeadSource makes epoch's durable consumer of the bucket's stream from start, with the
// settings a durable source's consumer must have (push to its epoch's deliver subject,
// acknowledgement by flow control, a heartbeat of 1 second, a positive MaxAckPending, no AckWait and
// no MaxDeliver), and gives ENVOY_NOTIFICATIONS the source through it, in place of any it had: as
// storage provisions the source for its first epoch, and as a restore attaches the next one's.
func AttachHeadSource(t testing.TB, cluster *testnats.CatchupCluster, epoch, start uint64) {
	t.Helper()
	ctx := testnats.Context(t)
	js, err := jetstream.New(cluster.Connect(t, 0, cluster.Operator), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	filters := []string{}
	for _, transform := range HeadSourceTransforms() {
		filters = append(filters, transform.Source)
	}
	if _, err := js.CreatePushConsumer(ctx, ContextRecordsStream, jetstream.ConsumerConfig{
		Durable:        HeadSourceConsumer(epoch),
		DeliverSubject: HeadSourceDeliver(epoch),
		FilterSubjects: filters,
		DeliverPolicy:  jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:    start,
		AckPolicy:      jetstream.AckFlowControlPolicy,
		FlowControl:    true,
		IdleHeartbeat:  time.Second,
		MaxAckPending:  1024,
		MaxDeliver:     -1,
		Replicas:       3,
	}); err != nil {
		t.Fatalf("make the source consumer %s of %s: %v", HeadSourceConsumer(epoch), ContextRecordsStream, err)
	}
	stream, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	config := stream.CachedInfo().Config
	config.Sources = []*jetstream.StreamSource{{
		Name:              ContextRecordsStream,
		SubjectTransforms: HeadSourceTransforms(),
		Consumer:          &jetstream.StreamConsumerSource{Name: HeadSourceConsumer(epoch), DeliverSubject: HeadSourceDeliver(epoch)},
	}}
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("give %s the source of epoch %d: %v", bus.Stream, epoch, err)
	}
}

// StoredHead is what a head key holds, read at the leader of the bucket's stream: its revision (0
// for no message), and a head, a creation record, a delete or purge marker, or nothing.
type StoredHead struct {
	Revision uint64
	Marker   bool
	Creation *listenerwire.CatchupContextCreation
	Value    *listenerwire.CatchupContextHead
}

// HeadRecord is one message of a head subject of ENVOY_NOTIFICATIONS that the bucket's source
// stored: its sequence, the revision its Nats-Stream-Source names, and what the key held.
type HeadRecord struct {
	Seq      uint64
	Revision uint64
	Header   map[string][]string
	Marker   bool
	Creation *listenerwire.CatchupContextCreation
	Value    *listenerwire.CatchupContextHead
}

// client is a bus client of the writer's connection, whose reads go to each stream's leader.
func (w *Writer) client() *bus.Client {
	return &bus.Client{Conn: w.js.Conn()}
}

// HeadKey is session sid's context ctx's head key subject.
func HeadKey(t testing.TB, sid, ctx string) string {
	t.Helper()
	key, err := native.ContextHeadKeySubject(sid, ctx)
	if err != nil {
		t.Fatalf("the head key of %s.%s: %v", sid, ctx, err)
	}
	return key
}

// Head is what the head key of session sid's context ctx holds now.
func (w *Writer) Head(sid, ctx string) StoredHead {
	w.t.Helper()
	msg, err := w.client().LastBySubject(testnats.Context(w.t), ContextRecordsStream, HeadKey(w.t, sid, ctx))
	if errors.Is(err, bus.ErrNoMessage) {
		return StoredHead{}
	}
	if err != nil {
		w.t.Fatalf("read the head key of %s.%s: %v", sid, ctx, err)
	}
	stored := StoredHead{Revision: msg.Sequence}
	if op := msg.Header["KV-Operation"]; len(op) > 0 {
		stored.Marker = true
		return stored
	}
	stored.Value, stored.Creation = decodeHead(w.t, msg.Data)
	return stored
}

// decodeHead decodes a head key's value, a head or a creation record.
func decodeHead(t testing.TB, data []byte) (*listenerwire.CatchupContextHead, *listenerwire.CatchupContextCreation) {
	t.Helper()
	if value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](data); err == nil {
		return &value, nil
	}
	creation, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextCreation](data)
	if err != nil {
		t.Fatalf("the head value %q is neither a head nor a creation record: %v", data, err)
	}
	return nil, &creation
}

// Records is every message of session sid's context ctx's head subject that the bucket's source
// stored, in order, read at the leader of ENVOY_NOTIFICATIONS; a message without that source's
// header is no record and is left out.
func (w *Writer) Records(sid, ctx string) []HeadRecord {
	w.t.Helper()
	subject, err := native.ContextSubject(sid, ctx)
	if err != nil {
		w.t.Fatalf("the head subject of %s.%s: %v", sid, ctx, err)
	}
	var records []HeadRecord
	for from := uint64(1); ; {
		msg, err := w.client().NextBySubject(testnats.Context(w.t), bus.Stream, subject, from)
		if errors.Is(err, bus.ErrNoMessage) {
			return records
		}
		if err != nil {
			w.t.Fatalf("read %s from %d: %v", subject, from, err)
		}
		from = msg.Sequence + 1
		revision, ok := sourcedRevision(msg.Header)
		if !ok {
			continue
		}
		record := HeadRecord{Seq: msg.Sequence, Revision: revision, Header: msg.Header}
		if op := msg.Header["KV-Operation"]; len(op) > 0 {
			record.Marker = true
		} else {
			record.Value, record.Creation = decodeHead(w.t, msg.Data)
		}
		records = append(records, record)
	}
}

// sourcedRevision is the revision of the bucket's stream a Nats-Stream-Source header names
// (contextstate.ReadSourceOrigin), and false for a message no source of the bucket stored. The
// rig's source reads the bucket in its own account, under no external API prefix.
func sourcedRevision(header map[string][]string) (uint64, bool) {
	values := header["Nats-Stream-Source"]
	if len(values) == 0 {
		return 0, false
	}
	origin, ok := contextstate.ReadSourceOrigin(values[0], ContextRecordsStream, "")
	return origin.Revision, ok
}

// AwaitLevel waits until every message that a head key or h.sync of envoy_context_records holds has
// landed in ENVOY_NOTIFICATIONS, a delete marker's among them, so a caller that then deletes records
// there deletes the last of them. The source copies in order, so the newest landed revision shows
// it. A revision AwaitLevel saw land stays landed for it once its record is deleted.
func (w *Writer) AwaitLevel() {
	w.t.Helper()
	newest, err := w.client().LastBySubject(testnats.Context(w.t), ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+native.ContextHeadKeyToken+".>")
	if errors.Is(err, bus.ErrNoMessage) {
		return
	}
	if err != nil {
		w.t.Fatalf("read the newest head key of %s: %v", ContextRecordsStream, err)
	}
	if newest.Sequence <= w.level {
		return
	}
	testwait.Until(w.t, "the head source to land revision "+strconv.FormatUint(newest.Sequence, 10), func() (uint64, bool) {
		record, err := w.client().LastBySubject(testnats.Context(w.t), bus.Stream, native.ContextPrefix+">")
		if errors.Is(err, bus.ErrNoMessage) {
			return 0, false
		}
		if err != nil {
			w.t.Fatalf("read the newest head record: %v", err)
		}
		revision, ok := sourcedRevision(record.Header)
		return revision, ok && revision >= newest.Sequence
	})
	w.level = newest.Sequence
}

// LandedThrough waits until the head subject of session sid's context ctx holds the record of the
// value its head key holds now or of a later one: the bucket keeps one version of each key, so a
// value that another write replaces before the source copies it never lands.
func (w *Writer) LandedThrough(sid, ctx string) {
	w.t.Helper()
	revision := w.Head(sid, ctx).Revision
	testwait.Until(w.t, "the head record of revision "+strconv.FormatUint(revision, 10)+" or a later one to land", func() (uint64, bool) {
		var newest uint64
		for _, record := range w.Records(sid, ctx) {
			newest = max(newest, record.Revision)
		}
		return newest, newest >= revision
	})
}

// AwaitLanded waits under ctx until the record of revision of session sid's context cid's head key
// has landed on its head subject, as Landed does, and answers why it has not where ctx ends or a read
// fails, rather than failing the test: a hook of the service, which runs on the service's goroutine
// and must not fail the test there, reads through it.
func (w *Writer) AwaitLanded(ctx context.Context, sid, cid string, revision uint64) error {
	subject, err := native.ContextSubject(sid, cid)
	if err != nil {
		return err
	}
	client := w.client()
	for from := uint64(1); ; {
		msg, err := client.NextBySubject(ctx, bus.Stream, subject, from)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			select {
			case <-ctx.Done():
				return fmt.Errorf("the head record of revision %d of %s did not land: %w", revision, subject, ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		case err != nil:
			return fmt.Errorf("read %s from %d: %w", subject, from, err)
		default:
			from = msg.Sequence + 1
			if landed, ok := sourcedRevision(msg.Header); ok && landed == revision {
				return nil
			}
		}
	}
}

// Landed waits until the record of revision of session sid's context ctx's head key has landed on
// its head subject, and returns its sequence there.
func (w *Writer) Landed(sid, ctx string, revision uint64) uint64 {
	w.t.Helper()
	return testwait.Until(w.t, "the head record of revision "+strconv.FormatUint(revision, 10)+" to land", func() (uint64, bool) {
		for _, record := range w.Records(sid, ctx) {
			if record.Revision == revision {
				return record.Seq, true
			}
		}
		return 0, false
	})
}

// WriteKey stores value under key of envoy_context_records conditional on the key's revision, as
// the catch-up service or a partition owner writes a key, and returns the revision it stored.
func (w *Writer) WriteKey(key string, value []byte, revision uint64) uint64 {
	w.t.Helper()
	header := natsgo.Header{}
	header.Set(jetstream.ExpectedStreamHeader, ContextRecordsStream)
	header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(revision, 10))
	return w.storeAfter(&natsgo.Msg{Subject: "$KV." + native.ContextRecordsBucket + "." + key, Header: header, Data: value}, revision)
}

// WriteHead stores value, a head or a creation record, in session sid's context ctx's head key
// conditional on revision, and returns the revision it stored. A head names revision as its
// expected_revision, as every head writer names the revision its write expects.
func (w *Writer) WriteHead(sid, ctx string, value any, revision uint64) uint64 {
	w.t.Helper()
	if head, ok := value.(listenerwire.CatchupContextHead); ok {
		head.ExpectedRevision = revision
		value = head
	}
	return w.writeHead(sid, ctx, value, revision)
}

// writeHead stores value as WriteHead does, as it stands.
func (w *Writer) writeHead(sid, ctx string, value any, revision uint64) uint64 {
	w.t.Helper()
	var data []byte
	var err error
	switch v := value.(type) {
	case listenerwire.CatchupContextHead:
		data, err = listenerwire.EncodeCatchup(v)
	case listenerwire.CatchupContextCreation:
		data, err = listenerwire.EncodeCatchup(v)
	default:
		w.t.Fatalf("a head value of %T", value)
	}
	if err != nil {
		w.t.Fatalf("encode a head value: %v", err)
	}
	key, err := native.ContextHeadKey(sid, ctx)
	if err != nil {
		w.t.Fatalf("the head key of %s.%s: %v", sid, ctx, err)
	}
	return w.WriteKey(key, data, revision)
}

// Registration is a registration a Writer commits as the catch-up service does: of a context of
// scope, read-only and projects, accepting topics, with the watermark triple it keeps.
type Registration struct {
	SessionID, ContextID string
	Scope                string
	ReadOnly             bool
	Projects             []string
	Topics               []string
	Watermark            listenerwire.CatchupHeadWatermark
	// Transfer is the transfer the registration activated, and Place that transfer's place: both or
	// neither.
	Transfer *listenerwire.CatchupHeadTransfer
	Place    *uint64
	// RegistrationStream is the registration_stream its confirmation names, or, empty, that of
	// ENVOY_NOTIFICATIONS' identity now.
	RegistrationStream string
	// OmitBackPointer writes the registration's commit with no expected_revision, as a writer that
	// does not know the field writes a head.
	OmitBackPointer bool
}

// Register commits r in envoy_context_records as the catch-up service commits a first registration
// or one again: each topic text and authority part whose key holds none, a creation record where the
// head key holds nothing, the registration's commit on the head's revision, both its identities
// under the bucket's identity now with no revision and no witness, and once its record has landed
// its confirmation with that position and r's registration_stream. It returns the registration's
// position, its cut, once the confirmation has landed too.
func (w *Writer) Register(r Registration) uint64 {
	w.t.Helper()
	digests := make([]string, 0, len(r.Topics))
	for _, topic := range r.Topics {
		digest, err := native.TopicDigest(topic)
		if err != nil {
			w.t.Fatalf("the digest of %s: %v", topic, err)
		}
		key, err := native.ContextTopicKey(r.SessionID, r.ContextID, digest)
		if err != nil {
			w.t.Fatalf("the text key of %s: %v", topic, err)
		}
		w.ensureKey(key, []byte(topic))
		digests = append(digests, digest)
	}
	slices.Sort(digests)
	digests = slices.Compact(digests)
	parts, err := listenerwire.EncodeCatchupAuthorityParts(r.SessionID, r.Scope, r.ReadOnly, r.Projects)
	if err != nil {
		w.t.Fatalf("the authority parts of %s.%s: %v", r.SessionID, r.ContextID, err)
	}
	for n, part := range parts {
		key, err := native.ContextAuthorityKey(r.SessionID, r.ContextID, uint64(n))
		if err != nil {
			w.t.Fatalf("the authority key %d: %v", n, err)
		}
		w.ensureKey(key, part)
	}
	head := w.Head(r.SessionID, r.ContextID)
	if head.Value == nil && head.Creation == nil {
		w.WriteHead(r.SessionID, r.ContextID, listenerwire.CatchupContextCreation{Create: true}, head.Revision)
		head = w.Head(r.SessionID, r.ContextID)
	}
	w.Landed(r.SessionID, r.ContextID, head.Revision)
	before, statusBefore := []string{}, listenerwire.CatchupStatusUnknown
	if head.Value != nil {
		before, statusBefore = head.Value.Follows, head.Value.Status
	}
	change := id.New()
	touched := slices.Clone(digests)
	for _, digest := range before {
		if !slices.Contains(digests, digest) {
			touched = append(touched, digest)
		}
	}
	slices.Sort(touched)
	touches := make([]listenerwire.CatchupHeadTouch, 0, len(touched))
	for _, digest := range touched {
		touches = append(touches, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: slices.Contains(digests, digest)}, B: slices.Contains(before, digest)})
	}
	identity := listenerwire.CatchupHeadIdentity{Origin: w.ContextRecordsIdentity()}
	value := listenerwire.CatchupContextHead{
		Status:       listenerwire.CatchupStatusRegistered,
		StatusBefore: statusBefore,
		Registration: listenerwire.CatchupHeadRegistration{ID: change, Identity: identity, Accepted: digests, Watermark: r.Watermark, Transfer: r.Transfer, Place: r.Place},
		Follows:      digests,
		Change:       listenerwire.CatchupHeadChange{ID: change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: touches},
		Parts:        uint64(len(parts)),
	}
	var committed uint64
	if r.OmitBackPointer {
		committed = w.writeHead(r.SessionID, r.ContextID, value, head.Revision)
	} else {
		committed = w.WriteHead(r.SessionID, r.ContextID, value, head.Revision)
	}
	cut := w.Landed(r.SessionID, r.ContextID, committed)
	return w.confirm(r.SessionID, r.ContextID, value, committed, cut, cmp.Or(r.RegistrationStream, w.RegistrationStream()))
}

// Confirm writes the confirmation of value, the registration commit of session sid's context ctx at
// revision, whose record landed at cut, as the partition owner confirms one: the same head with cut
// and the digest of ENVOY_NOTIFICATIONS' identity now, conditional on revision. It returns cut once
// the confirmation has landed.
func (w *Writer) Confirm(sid, ctx string, value listenerwire.CatchupContextHead, revision, cut uint64) uint64 {
	w.t.Helper()
	return w.confirm(sid, ctx, value, revision, cut, w.RegistrationStream())
}

func (w *Writer) confirm(sid, ctx string, value listenerwire.CatchupContextHead, revision, cut uint64, stream string) uint64 {
	w.t.Helper()
	value.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: cut, Stream: stream}
	w.Landed(sid, ctx, w.WriteHead(sid, ctx, value, revision))
	return cut
}

// ensureKey stores value under key of envoy_context_records while the key holds none.
func (w *Writer) ensureKey(key string, value []byte) {
	w.t.Helper()
	msg, err := w.client().LastBySubject(testnats.Context(w.t), ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		w.WriteKey(key, value, 0)
	case err != nil:
		w.t.Fatalf("read the key %s: %v", key, err)
	case len(msg.Header["KV-Operation"]) > 0:
		w.WriteKey(key, value, msg.Sequence)
	}
}
