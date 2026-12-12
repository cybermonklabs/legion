//go:build unix

package catchuptest

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// CopyProject is the origin project of every copy a Writer writes.
const CopyProject = "INFRA"

// Writer writes the stored state the catch-up service reads in the formats of the services that
// write it in production, as the cluster's test writer (testnats.CatchupCluster.Writer): fan-out's
// session copies and markers and the role service's role copies in ENVOY_MAILBOXES, the stream's
// identity, a library's position keys in envoy_session_positions, and queued requests in the form
// the catch-up endpoint stores them. Each method fails the test on an error.
type Writer struct {
	t  testing.TB
	js jetstream.JetStream
	// contextCap is the context cap the session copies' Envoy-Session-Contexts is held to: the
	// ENVOY_CATCHUP_CONTEXT_CAP of the program's environment Environ writes, ContextCap, which the
	// service of each test runs under.
	contextCap int
}

// NewWriter is a Writer on its own connection to member 0 of cluster.
func NewWriter(t testing.TB, cluster *testnats.CatchupCluster) *Writer {
	t.Helper()
	js, err := jetstream.New(cluster.Connect(t, 0, cluster.Writer), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the writer's JetStream: %v", err)
	}
	return &Writer{t: t, js: js, contextCap: ContextCap}
}

// SessionCopy is a session copy a Writer stores: a direct message of the copy's session, from its
// sender, as fan-out copies it into one context's mailbox.
type SessionCopy struct {
	SessionID, ContextID string
	// MailboxStreamID is the identity the copy's Envoy-Mailbox-Stream-Id names; empty for the
	// stream's identity at the write, as fan-out reads it.
	MailboxStreamID string
	// SessionContexts are the contexts of the session that fan-out copied the source to, which the
	// copy's Envoy-Session-Contexts names; empty for the copy's own context alone.
	SessionContexts []string
	// TTL is the copy's Nats-TTL; empty for fan-out's native.FanoutCopyTTL.
	TTL string
	// Data is the copy's body.
	Data []byte
}

// SessionCopy stores c in ENVOY_MAILBOXES with the header fan-out writes
// (native.BuildFanoutCopyHeader) less its mailbox fence: a fresh publication of its own, so its
// digest and duplicate id are its own. It returns the sequence the stream stored it at.
func (w *Writer) SessionCopy(c SessionCopy) uint64 {
	w.t.Helper()
	mailbox, err := native.SessionMailboxSubject(c.SessionID, c.ContextID)
	if err != nil {
		w.t.Fatalf("the mailbox of a session copy: %v", err)
	}
	identity := c.MailboxStreamID
	if identity == "" {
		identity = w.MailboxIdentity()
	}
	contexts := c.SessionContexts
	if len(contexts) == 0 {
		contexts = []string{c.ContextID}
	}
	headers, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject:   contracts.AgentSubject(CopyProject, c.SessionID),
		SourceStreamID:  "source-" + id.New(),
		SourceSeq:       1,
		Sender:          "ses_catchup_sender",
		PublicationID:   native.MsgIDPublicationID(id.New()),
		OriginProject:   CopyProject,
		MailboxSubject:  mailbox,
		MailboxStreamID: identity,
		SessionContexts: contexts,
		ContextCap:      w.contextCap,
	})
	if err != nil {
		w.t.Fatalf("the header of a session copy: %v", err)
	}
	header := natsgo.Header(headers.Map())
	// The mailbox fence orders fan-out's writers against each other; no fan-out runs here, and
	// a replicated stream refuses a fenced write while another write is still being replicated,
	// which writes of tests running beside each other would meet.
	header.Del(native.HeaderNatsExpectedLastSubjectSequence)
	header.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	if c.TTL != "" {
		header.Set(native.HeaderNatsTTL, c.TTL)
	}
	return w.store(&natsgo.Msg{Subject: mailbox, Header: header, Data: c.Data})
}

// Marker stores one of fan-out's markers in the context's mailbox: a registration marker, which
// names the position of the registration record it stands for (here sequence 1 of a source stream
// of its own), a rebuild marker, or, with gapKind, a session gap marker of that kind. ttl is its
// Nats-TTL, empty for native.FanoutCopyTTL.
func (w *Writer) Marker(sid, ctx, marker, gapKind, ttl string) uint64 {
	w.t.Helper()
	mailbox, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		w.t.Fatalf("the mailbox of a marker: %v", err)
	}
	if ttl == "" {
		ttl = native.FanoutCopyTTL
	}
	header := natsgo.Header{}
	header.Set(native.HeaderNatsTTL, ttl)
	header.Set(native.HeaderNatsMsgID, native.FanoutMsgIDPrefix+"marker-"+id.New())
	header.Set(native.HeaderMailboxStreamID, w.MailboxIdentity())
	header.Set(native.HeaderMarker, marker)
	if marker == native.MarkerRegistration {
		header.Set(native.HeaderSourceStreamID, "registrations-"+id.New())
		header.Set(native.HeaderSourceSeq, native.FormatSequence(1))
	}
	if gapKind != "" {
		header.Set(native.HeaderGapKind, gapKind)
	}
	return w.store(&natsgo.Msg{Subject: mailbox, Header: header})
}

// RoleCopy stores a role copy of the role service's format (native.BuildRoleCopyHeader) on the
// role's mailbox, after predecessor, the role mailbox's last sequence: its Nats-TTL is never, so it
// stays below every session copy stored after it while those expire.
func (w *Writer) RoleCopy(project, role string, predecessor uint64) uint64 {
	w.t.Helper()
	mailbox, err := native.RoleMailboxSubject(project, role)
	if err != nil {
		w.t.Fatalf("the role mailbox: %v", err)
	}
	headers, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   contracts.AgentSubject(project, "ses_catchup_role_holder"),
		Sender:          "ses_catchup_sender",
		PublicationID:   native.MsgIDPublicationID(id.New()),
		OriginProject:   project,
		MailboxSubject:  mailbox,
		MailboxStreamID: w.MailboxIdentity(),
		Predecessor:     predecessor,
	})
	if err != nil {
		w.t.Fatalf("the header of a role copy: %v", err)
	}
	return w.store(&natsgo.Msg{Subject: mailbox, Header: natsgo.Header(headers.Map()), Data: []byte(`{"role":"copy"}`)})
}

func (w *Writer) store(msg *natsgo.Msg) uint64 {
	w.t.Helper()
	ack, err := w.js.PublishMsg(testnats.Context(w.t), msg)
	if err != nil {
		w.t.Fatalf("store on %s: %v", msg.Subject, err)
	}
	if ack.Duplicate {
		w.t.Fatalf("the store on %s was answered as a duplicate of %d", msg.Subject, ack.Sequence)
	}
	return ack.Sequence
}

// MailboxIdentity is ENVOY_MAILBOXES' identity now, from its stream metadata.
func (w *Writer) MailboxIdentity() string {
	w.t.Helper()
	info := w.mailboxes()
	identity := info.Config.Metadata[consumernames.StreamIdentityMetadataKey]
	if identity == "" {
		w.t.Fatalf("%s names no identity", native.MailboxStream)
	}
	return identity
}

// MailboxTail is ENVOY_MAILBOXES' last sequence now.
func (w *Writer) MailboxTail() uint64 {
	w.t.Helper()
	return w.mailboxes().State.LastSeq
}

func (w *Writer) mailboxes() *jetstream.StreamInfo {
	w.t.Helper()
	stream, err := w.js.Stream(testnats.Context(w.t), native.MailboxStream)
	if err != nil {
		w.t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	info, err := stream.Info(testnats.Context(w.t))
	if err != nil {
		w.t.Fatalf("read %s's information: %v", native.MailboxStream, err)
	}
	return info
}

// SetMailboxIdentity gives ENVOY_MAILBOXES the identity identity in its stream metadata, as the
// restore of the stream does, and keeps every message it holds: what the catch-up service reads of a
// restore.
func (w *Writer) SetMailboxIdentity(identity string) {
	w.t.Helper()
	config := w.mailboxes().Config
	metadata := map[string]string{}
	for key, value := range config.Metadata {
		metadata[key] = value
	}
	metadata[consumernames.StreamIdentityMetadataKey] = identity
	config.Metadata = metadata
	if _, err := w.js.UpdateStream(testnats.Context(w.t), config); err != nil {
		w.t.Fatalf("give %s the identity %s: %v", native.MailboxStream, identity, err)
	}
}

// Position puts the context's native position p in envoy_session_positions, as the library's
// position write does, and returns the key's revision.
func (w *Writer) Position(sid, ctx string, p native.NativePosition) uint64 {
	w.t.Helper()
	key, err := native.NativePositionKey(sid, ctx)
	if err != nil {
		w.t.Fatalf("the position key: %v", err)
	}
	if p.MailboxSubject == "" {
		if p.MailboxSubject, err = native.SessionMailboxSubject(sid, ctx); err != nil {
			w.t.Fatalf("the position's mailbox: %v", err)
		}
	}
	if p.SourceStreamID == "" {
		p.SourceStreamID = "source-stream"
	}
	if p.Outcome == "" {
		p.Outcome = native.OutcomeHandled
	}
	raw, err := native.EncodeNativePosition(p)
	if err != nil {
		w.t.Fatalf("encode the position of %s: %v", key, err)
	}
	positions, err := w.js.KeyValue(testnats.Context(w.t), native.PositionsBucket)
	if err != nil {
		w.t.Fatalf("open %s: %v", native.PositionsBucket, err)
	}
	revision, err := positions.Put(testnats.Context(w.t), key, raw)
	if err != nil {
		w.t.Fatalf("put the position %s: %v", key, err)
	}
	return revision
}

// QueuedRequest stores q on its context's queue subject of ENVOY_CATCHUP_REQUESTS under the
// Nats-Msg-Id the endpoint gives it, as the endpoint stores a request it took, and returns the
// sequence the stream stored it at.
func (w *Writer) QueuedRequest(q listenerwire.CatchupQueuedRequest) uint64 {
	w.t.Helper()
	data, err := listenerwire.EncodeCatchup(q)
	if err != nil {
		w.t.Fatalf("encode a queued request: %v", err)
	}
	msg := &natsgo.Msg{
		Subject: topology.CatchupRequestsSubjectPrefix + q.SessionID + "." + q.ContextID,
		Header:  natsgo.Header{jetstream.MsgIDHeader: []string{q.SessionID + "." + q.ContextID + "." + q.Request.RequestID}},
		Data:    data,
	}
	return w.store(msg)
}
