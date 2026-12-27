//go:build unix

package catchuptest

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// CopyProject is the origin project of every copy a Writer writes.
const CopyProject = "INFRA"

// Writer writes the stored state the catch-up service reads in the formats of the services that
// write it in production, as the cluster's test writer (testnats.CatchupCluster.Writer): fan-out's
// session copies and markers and the role service's role copies in ENVOY_MAILBOXES, the stream's
// identity, a library's position keys in envoy_session_positions, the context records, fan-out's
// repository authority and pass records and producers' sources in ENVOY_NOTIFICATIONS, the pass
// records' leading copies in ENVOY_CONTROL, and queued requests in the form the catch-up endpoint
// stores them. Each method fails the test on an error.
type Writer struct {
	t  testing.TB
	js jetstream.JetStream
	// contextCap is the context cap the session copies' Envoy-Session-Contexts is held to: the
	// ENVOY_CATCHUP_CONTEXT_CAP of the program's environment Environ writes, ContextCap, which the
	// service of each test runs under.
	contextCap int
	// mu guards keys and index, the authority index PassRecord stores: keys is the sequence of the
	// newest authority record AuthorityRecord stored of each key whose set it lists a repository,
	// by the key, <owner>.<repo>, and index the sequence of the index stored since, 0 for none.
	mu    sync.Mutex
	keys  map[string]uint64
	index uint64
	// level is the newest revision of envoy_context_records whose landing AwaitLevel saw.
	level uint64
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

// SessionCopy is a session copy a Writer stores: a copy of a source, a direct message of the copy's
// session from its sender unless OriginSubject names another, as fan-out copies it into one
// context's mailbox.
type SessionCopy struct {
	SessionID, ContextID string
	// MailboxStreamID is the identity the copy's Envoy-Mailbox-Stream-Id names; empty for the
	// stream's identity at the write, as fan-out reads it.
	MailboxStreamID string
	// OriginSubject is the source's subject, Envoy-Origin-Subject; empty for the copy's session's
	// direct subject under CopyProject. Envoy-Origin-Project is the project fan-out resolves for
	// it (contracts.SubjectProject), none for a subject of no project.
	OriginSubject string
	// SecondOriginSubject is a second Envoy-Origin-Subject value, after OriginSubject's, which
	// fan-out never writes and the frame builder refuses; empty for none.
	SecondOriginSubject string
	// SourceStreamID is the ENVOY_NOTIFICATIONS identity fan-out read the source under,
	// Envoy-Source-Stream-Id; empty for NotificationsIdentity at the write.
	SourceStreamID string
	// SourceSeq is the source's sequence in ENVOY_NOTIFICATIONS, Envoy-Source-Seq; 0 for 1.
	SourceSeq uint64
	// Sender is the source's stated sender, which its publication digest takes; empty for
	// "ses_catchup_sender". A copy whose body is an envelope names it as sender.session_id.
	Sender string
	// SessionContexts are the contexts of the session that fan-out copied the source to, which the
	// copy's Envoy-Session-Contexts names; empty for the copy's own context alone.
	SessionContexts []string
	// TTL is the copy's Nats-TTL; empty for fan-out's native.FanoutCopyTTL.
	TTL string
	// Predecessor is the copy's Envoy-Mailbox-Predecessor, fan-out's name for the record stored
	// before it on its mailbox subject; nil writes none, as on the first record of a chain.
	Predecessor *native.MailboxPredecessor
	// PredecessorValue is the copy's Envoy-Mailbox-Predecessor as written, for a value fan-out
	// never writes; empty writes Predecessor's.
	PredecessorValue string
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
	sourceIdentity := c.SourceStreamID
	if sourceIdentity == "" {
		sourceIdentity = w.NotificationsIdentity()
	}
	contexts := c.SessionContexts
	if len(contexts) == 0 {
		contexts = []string{c.ContextID}
	}
	origin := c.OriginSubject
	if origin == "" {
		origin = contracts.AgentSubject(CopyProject, c.SessionID)
	}
	project, _, ok := contracts.SubjectProject(origin)
	if !ok {
		w.t.Fatalf("the origin subject %q of a session copy is no notification topic", origin)
	}
	if project == contracts.NoProject {
		project = ""
	}
	headers, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject:   origin,
		SourceStreamID:  sourceIdentity,
		SourceSeq:       max(c.SourceSeq, 1),
		Sender:          cmp.Or(c.Sender, "ses_catchup_sender"),
		PublicationID:   native.MsgIDPublicationID(id.New()),
		OriginProject:   project,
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
	if value := w.predecessorValue(c.Predecessor, c.PredecessorValue); value != "" {
		header.Set(native.HeaderMailboxPredecessor, value)
	}
	if c.SecondOriginSubject != "" {
		header.Add(native.HeaderOriginSubject, c.SecondOriginSubject)
	}
	return w.store(&natsgo.Msg{Subject: mailbox, Header: header, Data: c.Data})
}

// predecessorValue is the Envoy-Mailbox-Predecessor value a record names: value where it is not
// empty, else predecessor's as fan-out formats it (native.FormatMailboxPredecessor), and "" for
// none.
func (w *Writer) predecessorValue(predecessor *native.MailboxPredecessor, value string) string {
	w.t.Helper()
	if value != "" || predecessor == nil {
		return value
	}
	formatted, err := native.FormatMailboxPredecessor(*predecessor)
	if err != nil {
		w.t.Fatalf("the predecessor %+v of a session record: %v", *predecessor, err)
	}
	return formatted
}

// TermMarker stores in context ctx's mailbox of session sid fan-out's term marker, the content-free
// marker of an owner term's first write to the mailbox, with the header fan-out writes
// (native.BuildFanoutMarkerHeader): a nonce of its own, its one condition, that predecessor is the
// mailbox subject's last sequence, and Envoy-Mailbox-Predecessor naming predecessor. It returns the
// sequence the stream stored it at.
func (w *Writer) TermMarker(sid, ctx string, predecessor native.MailboxPredecessor) uint64 {
	w.t.Helper()
	mailbox, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		w.t.Fatalf("the mailbox of a term marker: %v", err)
	}
	headers, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{
		Kind:            native.MarkerTerm,
		MailboxSubject:  mailbox,
		MailboxStreamID: w.MailboxIdentity(),
		ExpectedSeq:     predecessor.Seq,
		Nonce:           id.New(),
	})
	if err != nil {
		w.t.Fatalf("the header of a term marker: %v", err)
	}
	header := natsgo.Header(headers.Map())
	header.Set(native.HeaderMailboxPredecessor, w.predecessorValue(&predecessor, ""))
	msg := &natsgo.Msg{Subject: mailbox, Header: header}
	for {
		ack, err := w.js.PublishMsg(testnats.Context(w.t), msg)
		if err == nil {
			return ack.Sequence
		}
		// A replicated stream answers 10164 to a write conditional on a subject that a write
		// acknowledged just before is still being applied on, while the subject's last sequence
		// is the one named.
		var refused *jetstream.APIError
		if !errors.As(err, &refused) || refused.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant || w.lastOnMailbox(mailbox) != predecessor.Seq {
			w.t.Fatalf("store a term marker on %s naming %d: %v", mailbox, predecessor.Seq, err)
		}
	}
}

// lastOnMailbox is the last sequence of subject in ENVOY_MAILBOXES, read at its leader, 0 where the
// subject holds no message.
func (w *Writer) lastOnMailbox(subject string) uint64 {
	w.t.Helper()
	msg, err := w.client().LastBySubject(testnats.Context(w.t), native.MailboxStream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		w.t.Fatalf("read the last sequence of %s: %v", subject, err)
	}
	return msg.Sequence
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

// RegistrationMarker stores in the context's mailbox fan-out's registration marker of the context's
// registration record at registrationSeq of ENVOY_NOTIFICATIONS, with the header fan-out writes
// (native.BuildFanoutMarkerHeader) less its mailbox fence: its Envoy-Source-Stream-Id is
// ENVOY_NOTIFICATIONS' identity now and its Envoy-Source-Seq the record's sequence, so it is the
// context's activation point while that record is its registration in force. It names the
// registration identity that the context's head holds, a null revision read as the head key's
// revision, as fan-out names the registration it resolved. It returns the sequence the stream
// stored it at.
func (w *Writer) RegistrationMarker(sid, ctx string, registrationSeq uint64) uint64 {
	w.t.Helper()
	mailbox, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		w.t.Fatalf("the mailbox of a registration marker: %v", err)
	}
	head := w.Head(sid, ctx)
	if head.Value == nil {
		w.t.Fatalf("the head of %s.%s holds no registration for its marker to name", sid, ctx)
	}
	identity := head.Value.Registration.Identity
	revision := head.Revision
	if identity.Revision != nil {
		revision = *identity.Revision
	}
	notifications := w.NotificationsIdentity()
	headers, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{
		Kind:                  native.MarkerRegistration,
		MailboxSubject:        mailbox,
		MailboxStreamID:       w.MailboxIdentity(),
		SourceStreamID:        notifications,
		SourceSeq:             registrationSeq,
		RegistrationOrigin:    identity.Origin,
		RegistrationRevision:  revision,
		NotificationsStreamID: notifications,
	})
	if err != nil {
		w.t.Fatalf("the header of a registration marker: %v", err)
	}
	header := natsgo.Header(headers.Map())
	// No fan-out runs here to fence, as SessionCopy says.
	header.Del(native.HeaderNatsExpectedLastSubjectSequence)
	header.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	return w.store(&natsgo.Msg{Subject: mailbox, Header: header})
}

// ContextUnknownMarker stores in context ctx's mailbox of session sid fan-out's context_unknown gap
// marker naming the context other and the loss identity loss, with the header fan-out writes
// (native.BuildFanoutMarkerHeader) less its mailbox fence, and returns the sequence the stream
// stored it at.
func (w *Writer) ContextUnknownMarker(sid, ctx, other, loss string) uint64 {
	w.t.Helper()
	mailbox, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		w.t.Fatalf("the mailbox of a context_unknown marker: %v", err)
	}
	headers, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{
		Kind:            native.GapKindContextUnknown,
		MailboxSubject:  mailbox,
		MailboxStreamID: w.MailboxIdentity(),
		GapContext:      other,
		GapLoss:         loss,
	})
	if err != nil {
		w.t.Fatalf("the header of a context_unknown marker: %v", err)
	}
	header := natsgo.Header(headers.Map())
	// No fan-out runs here to fence, as SessionCopy says.
	header.Del(native.HeaderNatsExpectedLastSubjectSequence)
	header.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	return w.store(&natsgo.Msg{Subject: mailbox, Header: header})
}

// RoleCopy stores a role copy of the role service's format (native.BuildRoleCopyHeader) on the
// role's mailbox, after predecessor, the role mailbox's last sequence: its Nats-TTL is never, so it
// stays below every session copy stored after it while those expire.
func (w *Writer) RoleCopy(project, role string, predecessor uint64) uint64 {
	w.t.Helper()
	return w.RoleCopyNaming(project, role, predecessor, "")
}

// RoleCopyNaming is RoleCopy whose Envoy-Role-Predecessor is value as written, for a value the
// role service never writes, while its store still expects predecessor as the subject's last
// sequence; empty keeps predecessor's.
func (w *Writer) RoleCopyNaming(project, role string, predecessor uint64, value string) uint64 {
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
	header := natsgo.Header(headers.Map())
	if value != "" {
		header.Set(native.HeaderRolePredecessor, value)
	}
	msg := &natsgo.Msg{Subject: mailbox, Header: header, Data: []byte(`{"role":"copy"}`)}
	for {
		ack, err := w.js.PublishMsg(testnats.Context(w.t), msg)
		if err == nil {
			return ack.Sequence
		}
		// The store expects predecessor as the subject's last sequence: a replicated stream
		// answers 10164 while the write acknowledged just before is still being applied there.
		var refused *jetstream.APIError
		if !errors.As(err, &refused) || refused.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant || w.lastOnMailbox(mailbox) != predecessor {
			w.t.Fatalf("store a role copy on %s after %d: %v", mailbox, predecessor, err)
		}
	}
}

func (w *Writer) store(msg *natsgo.Msg) uint64 {
	w.t.Helper()
	ack, err := w.js.PublishMsg(testnats.Context(w.t), msg)
	if err != nil {
		w.t.Fatalf("store on %s: %v", msg.Subject, err)
	}
	return w.stored(msg, ack)
}

// storeAfter stores msg, whose header names expected as its subject's last sequence. A replicated
// stream answers 10164 to such a write while the write acknowledged just before on the subject is
// still being applied, so it sends msg again while the subject's last sequence is the one named.
func (w *Writer) storeAfter(msg *natsgo.Msg, expected uint64) uint64 {
	w.t.Helper()
	for {
		ack, err := w.js.PublishMsg(testnats.Context(w.t), msg)
		if err == nil {
			return w.stored(msg, ack)
		}
		var refused *jetstream.APIError
		if !errors.As(err, &refused) || refused.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant || w.lastOn(msg.Subject) != expected {
			w.t.Fatalf("store on %s after %d: %v", msg.Subject, expected, err)
		}
	}
}

func (w *Writer) stored(msg *natsgo.Msg, ack *jetstream.PubAck) uint64 {
	w.t.Helper()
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
	w.setIdentity(w.mailboxes().Config, identity)
}

// SetNotificationsIdentity gives ENVOY_NOTIFICATIONS the identity identity in its stream metadata,
// as the restore of the stream does, and keeps every message it holds: a record stored before it
// landed under the identity before.
func (w *Writer) SetNotificationsIdentity(identity string) {
	w.t.Helper()
	w.setIdentity(w.notifications().Config, identity)
}

// SetControlIdentity is SetNotificationsIdentity for ENVOY_CONTROL.
func (w *Writer) SetControlIdentity(identity string) {
	w.t.Helper()
	w.setIdentity(w.control().Config, identity)
}

// RestoreNotifications writes a test-written recovery record of the declared form into
// ENVOY_NOTIFICATIONS' configuration metadata and gives the stream the record's new identity,
// keeping its other metadata, settings and stored messages.
func (w *Writer) RestoreNotifications(record listenerwire.CatchupRecoveryRecord) {
	w.t.Helper()
	w.restore(w.notifications().Config, record)
}

// RestoreControl is RestoreNotifications for ENVOY_CONTROL.
func (w *Writer) RestoreControl(record listenerwire.CatchupRecoveryRecord) {
	w.t.Helper()
	w.restore(w.control().Config, record)
}

// RestoreMailboxes is RestoreNotifications for ENVOY_MAILBOXES.
func (w *Writer) RestoreMailboxes(record listenerwire.CatchupRecoveryRecord) {
	w.t.Helper()
	w.restore(w.mailboxes().Config, record)
}

func (w *Writer) restore(config jetstream.StreamConfig, record listenerwire.CatchupRecoveryRecord) {
	w.t.Helper()
	raw, err := listenerwire.EncodeCatchup(record)
	if err != nil {
		w.t.Fatalf("encode a recovery record of %s: %v", config.Name, err)
	}
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+record.StreamID] = string(raw)
	w.setIdentity(config, record.StreamID)
}

// setIdentity gives the stream that config declares the identity identity under the metadata key
// consumernames.StreamIdentityMetadataKey, keeping the rest of its metadata and settings.
func (w *Writer) setIdentity(config jetstream.StreamConfig, identity string) {
	w.t.Helper()
	metadata := map[string]string{}
	for key, value := range config.Metadata {
		metadata[key] = value
	}
	metadata[consumernames.StreamIdentityMetadataKey] = identity
	config.Metadata = metadata
	if _, err := w.js.UpdateStream(testnats.Context(w.t), config); err != nil {
		w.t.Fatalf("give %s the identity %s: %v", config.Name, identity, err)
	}
}

// Position puts the context's native position p in envoy_session_positions, as the library's
// position write does, and returns the key's revision. A p that names a handled source's sequence
// and no source stream names the stream "source-stream"; one that names no sequence names no
// source, as a context that has handled no copy yet does. A p that names no registration_stream
// names RegistrationStream, the stream the rig's registration records land in.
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
	if p.SourceStreamID == "" && p.SourceSeq != 0 {
		p.SourceStreamID = "source-stream"
	}
	if p.RegistrationStream == "" {
		p.RegistrationStream = w.RegistrationStream()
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

func registrationOf(r listenerwire.CatchupContextRecord) Registration {
	return Registration{
		SessionID: r.SessionID, ContextID: r.ContextID, Authority: native.NewContextAuthority(r.Scope, r.ReadOnly, r.Projects, r.Owner, r.BindingGeneration),
		Topics: r.Topics, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: r.MailboxStreamID, ContextWatermark: native.ContextWatermark{Seq: r.TailSeq, At: r.TailAt}}, Transfer: r.Transfer,
		RegistrationStream: r.RegistrationStream,
	}
}

// ContextRecordAt is ContextRecord of r, the record of a registration that activated a transfer,
// whose head also names place, the transfer's place.
func (w *Writer) ContextRecordAt(r listenerwire.CatchupContextRecord, place uint64) uint64 {
	w.t.Helper()
	registration := registrationOf(r)
	registration.Place = &place
	return w.Register(registration)
}

// ContextRecord commits in envoy_context_records the change r describes, in the form the catch-up
// service commits it, and returns the position of its record in ENVOY_NOTIFICATIONS: a registration
// as Register commits it, with r's authority, topics, watermark triple and registration_stream, its
// authority parts stored only where r's context id is their hash; a follow, an unfollow or a
// retirement as a commit on the head in force, following r's whole topic set, its change's identity
// under the bucket's identity now with no revision; and an owner's retirement as the partition
// owner requests it of a running catch-up replica (ownerRetirement). A registration that activated
// a transfer goes through ContextRecordAt, since a record holds no place.
func (w *Writer) ContextRecord(r listenerwire.CatchupContextRecord) uint64 {
	w.t.Helper()
	if r.Kind == listenerwire.CatchupContextRegistration {
		return w.Register(registrationOf(r))
	}
	if r.Kind == listenerwire.CatchupContextOwnerRetirement {
		return w.ownerRetirement(r)
	}
	head := w.Head(r.SessionID, r.ContextID)
	if head.Value == nil {
		w.t.Fatalf("a %s of %s.%s, whose head holds no registration", r.Kind, r.SessionID, r.ContextID)
	}
	w.Landed(r.SessionID, r.ContextID, head.Revision)
	value := *head.Value
	// A change carries the registration as the service's kept value does, each null revision
	// written as the revision it names, so the resolver can read the registration's identity under
	// the later change.
	revision := head.Revision
	if value.Registration.Identity.Revision == nil {
		value.Registration.Identity.Revision = &revision
	}
	if witness := value.Registration.Witness; witness != nil && witness.Identity.Revision == nil {
		kept := *witness
		kept.Identity.Revision = &revision
		value.Registration.Witness = &kept
	}
	value.StatusBefore = value.Status
	value.Collect = nil
	change := listenerwire.CatchupHeadChange{ID: cmp.Or(r.Change, id.New()), Identity: listenerwire.CatchupHeadIdentity{Origin: w.ContextRecordsIdentity()}}
	switch r.Kind {
	case listenerwire.CatchupContextFollow, listenerwire.CatchupContextUnfollow:
		for _, topic := range r.Topics {
			digest, err := native.TopicDigest(topic)
			if err != nil {
				w.t.Fatal(err)
			}
			key, err := native.ContextTopicKey(r.SessionID, r.ContextID, digest)
			if err != nil {
				w.t.Fatal(err)
			}
			body, err := listenerwire.EncodeCatchupTopicText(topic)
			if err != nil {
				w.t.Fatal(err)
			}
			w.ensureKey(key, body)
		}
		after := w.digests(r.Topics)
		change.Kind = listenerwire.CatchupChangeFollow
		if r.Kind == listenerwire.CatchupContextUnfollow {
			change.Kind = listenerwire.CatchupChangeUnfollow
		}
		change.Topics = []listenerwire.CatchupHeadTouch{}
		for _, digest := range mergedDigests(value.Follows, after) {
			if slices.Contains(value.Follows, digest) != slices.Contains(after, digest) {
				change.Topics = append(change.Topics, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: slices.Contains(after, digest)}, B: slices.Contains(value.Follows, digest)})
			}
		}
		value.Follows = after
	case listenerwire.CatchupContextRetirement:
		value.Status = listenerwire.CatchupStatusRetired
		change.Kind, change.Topics = listenerwire.CatchupChangeRetirement, []listenerwire.CatchupHeadTouch{}
	default:
		w.t.Fatalf("a context record of kind %s", r.Kind)
	}
	value.Change = change
	return w.Landed(r.SessionID, r.ContextID, w.WriteHead(r.SessionID, r.ContextID, value, head.Revision))
}

// ownerRetirement stores r, an owner's retirement of fan-out's format, as the partition owner's
// request on catchup-retirements: on the head key's revision of the newest record of the change
// whose record r names, the revision an owner read while that change was the head's newest. It
// waits until a catch-up replica has acknowledged the request, and returns the position of the
// retirement the request committed, or 0 where the head holds none: the replica, not the writer,
// judges whether the request takes effect.
func (w *Writer) ownerRetirement(r listenerwire.CatchupContextRecord) uint64 {
	w.t.Helper()
	if r.NamedSeq == nil {
		w.t.Fatalf("an owner's retirement of %s.%s that names no record", r.SessionID, r.ContextID)
	}
	records := w.Records(r.SessionID, r.ContextID)
	change := ""
	for _, record := range records {
		if record.Seq == *r.NamedSeq && record.Value != nil {
			change = record.Value.Change.ID
		}
	}
	if change == "" {
		w.t.Fatalf("an owner's retirement of %s.%s names %d, which holds no head record of the context", r.SessionID, r.ContextID, *r.NamedSeq)
	}
	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: r.SessionID, ContextID: r.ContextID, Term: cmp.Or(*r.Term, 1)}
	for _, record := range records {
		if record.Value != nil && record.Value.Change.ID == change {
			request.Revision = record.Revision
		}
	}
	body, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		w.t.Fatalf("encode the owner's retirement request %+v: %v", request, err)
	}
	seq := w.OwnerRetirementRequest(0, body)
	consumer, err := w.js.Consumer(testnats.Context(w.t), bus.Stream, topology.CatchupRetirementsDurable)
	if err != nil {
		w.t.Fatalf("read the durable %s: %v", topology.CatchupRetirementsDurable, err)
	}
	testwait.Until(w.t, "a catch-up replica to acknowledge the owner's retirement request at "+strconv.FormatUint(seq, 10), func() (bool, bool) {
		info, err := consumer.Info(testnats.Context(w.t))
		if err != nil {
			w.t.Fatalf("read the durable %s: %v", topology.CatchupRetirementsDurable, err)
		}
		return true, info.AckFloor.Stream >= seq
	})
	head := w.Head(r.SessionID, r.ContextID)
	if v := head.Value; v == nil || v.Retirement == nil || v.Retirement.Term != request.Term || v.Retirement.Revision != request.Revision {
		return 0
	}
	return w.Landed(r.SessionID, r.ContextID, head.Revision)
}

// digests is the digest of each of topics, sorted, each once.
func (w *Writer) digests(topics []string) []string {
	w.t.Helper()
	out := make([]string, 0, len(topics))
	for _, topic := range topics {
		digest, err := native.TopicDigest(topic)
		if err != nil {
			w.t.Fatalf("the digest of %s: %v", topic, err)
		}
		out = append(out, digest)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// mergedDigests is every digest of a and b, sorted, each once.
func mergedDigests(a, b []string) []string {
	all := append(slices.Clone(a), b...)
	slices.Sort(all)
	return slices.Compact(all)
}

// DeadLetterRecord stores r on its context's dead-letter subject of ENVOY_NOTIFICATIONS
// (native.DeadLetterSubject), as the catch-up service stores a dead letter, and returns the
// sequence the stream stored it at.
func (w *Writer) DeadLetterRecord(r listenerwire.CatchupDeadLetterRecord) uint64 {
	w.t.Helper()
	subject, err := native.DeadLetterSubject(r.RecipientSessionID, r.RecipientContextID)
	if err != nil {
		w.t.Fatalf("the subject of a dead letter: %v", err)
	}
	data, err := listenerwire.EncodeCatchup(r)
	if err != nil {
		w.t.Fatalf("encode a dead letter: %v", err)
	}
	return w.store(&natsgo.Msg{Subject: subject, Data: data})
}

// Notification stores data on subject of ENVOY_NOTIFICATIONS with no header, as a producer's
// stored publish puts a source there, and returns the sequence the stream stored it at.
func (w *Writer) Notification(subject string, data []byte) uint64 {
	w.t.Helper()
	return w.store(&natsgo.Msg{Subject: subject, Data: data})
}

// OwnerRetirementRequest stores data, a retirement request of fan-out's format, on partition's
// retirement request subject of ENVOY_NOTIFICATIONS (native.RetirementRequestSubject) as the
// partition's owner stores one, under its copy fence: the store expects the last sequence of the
// partition's fence subject (native.CopyFenceSubject) that the writer read, 0 while no owner has
// claimed the partition, so the stream refuses it once another owner has moved the fence. It
// returns the sequence the stream stored it at.
func (w *Writer) OwnerRetirementRequest(partition uint64, data []byte) uint64 {
	w.t.Helper()
	fence := native.CopyFenceSubject(partition)
	var fenceSeq uint64
	switch msg, err := w.client().LastBySubject(testnats.Context(w.t), bus.Stream, fence); {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		w.t.Fatalf("read the copy fence %s: %v", fence, err)
	default:
		fenceSeq = msg.Sequence
	}
	header := natsgo.Header{}
	header.Set(native.HeaderNatsExpectedLastSubjectSequence, strconv.FormatUint(fenceSeq, 10))
	header.Set(native.HeaderNatsExpectedLastSubjectSequenceSubject, fence)
	msg := &natsgo.Msg{Subject: native.RetirementRequestSubject(partition), Header: header, Data: data}
	for {
		ack, err := w.js.PublishMsg(testnats.Context(w.t), msg)
		// A replicated stream answers 10164 to a write fenced on a subject that a write acknowledged
		// just before is still being applied on, whatever the fence holds: the fence has not moved.
		var refused *jetstream.APIError
		if errors.As(err, &refused) && refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant {
			continue
		}
		if err != nil {
			w.t.Fatalf("store on %s under the copy fence %s at %d: %v", msg.Subject, fence, fenceSeq, err)
		}
		return ack.Sequence
	}
}

// NotificationUnderID stores data on subject of ENVOY_NOTIFICATIONS under the Nats-Msg-Id msgID,
// as a session's send stores a publication under an id it chose, and returns the sequence the
// stream stored it at. A store the stream answers as a duplicate fails the test: the id was taken.
func (w *Writer) NotificationUnderID(subject, msgID string, data []byte) uint64 {
	w.t.Helper()
	return w.store(&natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{msgID}}, Data: data})
}

// NotificationsIdentity is ENVOY_NOTIFICATIONS' identity now, from its stream metadata: the
// source stream whose digest (native.TransferDigest) a transfer state's source_stream names.
func (w *Writer) NotificationsIdentity() string {
	w.t.Helper()
	identity := w.notifications().Config.Metadata[bus.StreamIDMetadataKey]
	if identity == "" {
		w.t.Fatalf("%s names no identity", bus.Stream)
	}
	return identity
}

// ControlIdentity is ENVOY_CONTROL's identity now, from its stream metadata, which each copy that
// PassRecord and PassCopy store names where its caller names none.
func (w *Writer) ControlIdentity() string {
	w.t.Helper()
	identity := w.control().Config.Metadata[bus.StreamIDMetadataKey]
	if identity == "" {
		w.t.Fatalf("%s names no identity", native.ControlStream)
	}
	return identity
}

// ContextRecordsIdentity is KV_envoy_context_records' identity now, from its stream metadata: the
// bucket's logical generation, which a commit's identity names as its origin.
func (w *Writer) ContextRecordsIdentity() string {
	w.t.Helper()
	stream, err := w.js.Stream(testnats.Context(w.t), ContextRecordsStream)
	if err != nil {
		w.t.Fatalf("read %s: %v", ContextRecordsStream, err)
	}
	info, err := stream.Info(testnats.Context(w.t))
	if err != nil {
		w.t.Fatalf("read %s's information: %v", ContextRecordsStream, err)
	}
	identity := info.Config.Metadata[bus.StreamIDMetadataKey]
	if identity == "" {
		w.t.Fatalf("%s names no identity", ContextRecordsStream)
	}
	return identity
}

func (w *Writer) notifications() *jetstream.StreamInfo {
	w.t.Helper()
	stream, err := w.js.Stream(testnats.Context(w.t), bus.Stream)
	if err != nil {
		w.t.Fatalf("read %s: %v", bus.Stream, err)
	}
	info, err := stream.Info(testnats.Context(w.t))
	if err != nil {
		w.t.Fatalf("read %s's information: %v", bus.Stream, err)
	}
	return info
}

func (w *Writer) control() *jetstream.StreamInfo {
	w.t.Helper()
	stream, err := w.js.Stream(testnats.Context(w.t), native.ControlStream)
	if err != nil {
		w.t.Fatalf("read %s: %v", native.ControlStream, err)
	}
	info, err := stream.Info(testnats.Context(w.t))
	if err != nil {
		w.t.Fatalf("read %s's information: %v", native.ControlStream, err)
	}
	return info
}

// RegistrationStream is the registration_stream of a registration whose commit record landed in
// ENVOY_NOTIFICATIONS under its identity now (NotificationsIdentity), which a native position names
// with registration_seq: native.RegistrationStream of that identity. An identity it refuses fails
// the test.
func (w *Writer) RegistrationStream() string {
	w.t.Helper()
	identity := w.NotificationsIdentity()
	stream, err := native.RegistrationStream(identity)
	if err != nil {
		w.t.Fatalf("the registration_stream of %s's identity %q: %v", bus.Stream, identity, err)
	}
	return stream
}

// Transfer puts transfer in envoy_transfers under its session's key (native.TransferKey), and a
// topic key of the transfer for each of followed (native.TransferTopicKey of the subject's
// native.TopicDigest), whose value is the subject, as the move tool writes a session's transfer
// state and its topic keys, and returns the state key's revision. The move tool writes them in one
// atomic batch; the writer puts the topic keys first, so a reader that finds the state finds them.
// The state's own topics are the caller's, which a test may set apart from followed.
func (w *Writer) Transfer(transfer native.Transfer, followed ...string) uint64 {
	w.t.Helper()
	key, err := native.TransferKey(transfer.SessionID)
	if err != nil {
		w.t.Fatalf("the transfer key: %v", err)
	}
	raw, err := native.EncodeTransfer(transfer)
	if err != nil {
		w.t.Fatalf("encode the transfer of %s: %v", key, err)
	}
	transfers, err := w.js.KeyValue(testnats.Context(w.t), native.TransfersBucket)
	if err != nil {
		w.t.Fatalf("open %s: %v", native.TransfersBucket, err)
	}
	for _, subject := range followed {
		topic, err := native.TopicDigest(subject)
		if err != nil {
			w.t.Fatalf("the topic digest of %s: %v", subject, err)
		}
		topicKey, err := native.TransferTopicKey(transfer.SessionID, transfer.TransferID, topic)
		if err != nil {
			w.t.Fatalf("the topic key of %s: %v", subject, err)
		}
		if _, err := transfers.Put(testnats.Context(w.t), topicKey, []byte(subject)); err != nil {
			w.t.Fatalf("put the topic key %s: %v", topicKey, err)
		}
	}
	revision, err := transfers.Put(testnats.Context(w.t), key, raw)
	if err != nil {
		w.t.Fatalf("put the transfer %s: %v", key, err)
	}
	return revision
}

// authorityIndexSubject is the subject fan-out's owner of partition 0 stores the authority index
// on.
const authorityIndexSubject = "notifications.envoy.authority.index"

// AuthorityRecord stores r on the authority subject of the key of owner and repo,
// native.RepositoryAuthoritySubject, as fan-out's owner of partition 0 stores a change record of a
// key's set, and returns the sequence the stream stored it at. It is a test-written record of
// fan-out's format: no fan-out writes one yet, so it carries no copy fence. A record that names no
// predecessor names the subject's last sequence. The next PassRecord stores the authority index
// again first.
func (w *Writer) AuthorityRecord(owner, repo string, r listenerwire.CatchupRepositoryAuthorityRecord) uint64 {
	w.t.Helper()
	subject, err := native.RepositoryAuthoritySubject(owner, repo)
	if err != nil {
		w.t.Fatalf("the subject of a repository authority record: %v", err)
	}
	if r.PredecessorSeq == 0 {
		r.PredecessorSeq = w.lastOn(subject)
	}
	data, err := listenerwire.EncodeCatchup(r)
	if err != nil {
		w.t.Fatalf("encode a repository authority record: %v", err)
	}
	seq := w.store(&natsgo.Msg{Subject: subject, Data: data})
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.keys == nil {
		w.keys = map[string]uint64{}
	}
	if len(r.Repositories) == 0 {
		delete(w.keys, strings.TrimPrefix(subject, native.AuthorityRecordPrefix))
	} else {
		w.keys[strings.TrimPrefix(subject, native.AuthorityRecordPrefix)] = seq
	}
	w.index = 0
	return seq
}

// AuthorityIndex stores x on the authority index's subject, as fan-out's owner of partition 0
// stores it, and returns the sequence the stream stored it at.
func (w *Writer) AuthorityIndex(x listenerwire.CatchupAuthorityIndex) uint64 {
	w.t.Helper()
	data, err := listenerwire.EncodeCatchup(x)
	if err != nil {
		w.t.Fatalf("encode an authority index: %v", err)
	}
	return w.store(&natsgo.Msg{Subject: authorityIndexSubject, Data: data})
}

// PassRecord stores r as fan-out's owner of partition 0 stores the record of one authority pass:
// first its leading copy on native.ControlPassSubject in ENVOY_CONTROL, then the pass record on
// native.AuthorityPassSubject in ENVOY_NOTIFICATIONS, the two with the same decided fields
// (passDecided). It returns the pass record's sequence, which a later pass names as a project's last
// success. It is a test-written record of fan-out's format, as AuthorityRecord's is. The copy names
// as its predecessor the last sequence of ENVOY_CONTROL's pass subject. The pass record names r's
// predecessor, or, where r names none, the last sequence of ENVOY_NOTIFICATIONS' pass subject.
func (w *Writer) PassRecord(r listenerwire.CatchupPassRecord) uint64 {
	w.t.Helper()
	r = w.passDecided(r)
	predecessor := r.PredecessorSeq
	r.PredecessorSeq = w.lastOn(native.ControlPassSubject)
	w.storePass(native.ControlPassSubject, r)
	r.PredecessorSeq = cmp.Or(predecessor, w.lastOn(native.AuthorityPassSubject))
	return w.storePass(native.AuthorityPassSubject, r)
}

// PassCopy stores r alone as a pass's leading copy on native.ControlPassSubject in ENVOY_CONTROL, as
// fan-out stores it while the pass record waits, as at a full ENVOY_NOTIFICATIONS, and returns the
// copy's sequence. A copy that names no predecessor names the last sequence of ENVOY_CONTROL's pass
// subject; the rest of r takes passDecided's defaults, so a caller names the covered pair and the
// identities it wants.
func (w *Writer) PassCopy(r listenerwire.CatchupPassRecord) uint64 {
	w.t.Helper()
	r = w.passDecided(r)
	if r.PredecessorSeq == 0 {
		r.PredecessorSeq = w.lastOn(native.ControlPassSubject)
	}
	return w.storePass(native.ControlPassSubject, r)
}

// LastCopy is the sequence of the newest message of native.ControlPassSubject in ENVOY_CONTROL,
// read at its leader, 0 where the subject holds none: after PassRecord or PassCopy, the copy it
// stored.
func (w *Writer) LastCopy() uint64 {
	w.t.Helper()
	return w.lastOn(native.ControlPassSubject)
}

// RaceCopy stores r alone as a copy on native.ControlPassSubject in ENVOY_CONTROL that names
// predecessor, 0 among them, whatever the subject holds: a copy whose write expecting predecessor
// the stream's leader let land over a message it could not read (nats-io/nats-server#9072). The
// rest of r takes passDecided's defaults. It returns the copy's sequence.
func (w *Writer) RaceCopy(r listenerwire.CatchupPassRecord, predecessor uint64) uint64 {
	w.t.Helper()
	r = w.passDecided(r)
	r.PredecessorSeq = predecessor
	return w.storePass(native.ControlPassSubject, r)
}

// passDecided is r with each decided field it names none of filled in. A record that names no
// authority index names the one the writer stored last, and fan-out's order holds: before the first
// pass, and before the first after an authority record, the writer stores the index of each key
// whose newest record it stored lists a repository. A record that names no identity of ENVOY_CONTROL
// or of ENVOY_NOTIFICATIONS names that stream's identity now (ControlIdentity,
// NotificationsIdentity), and one that names no covered sequence covers ENVOY_NOTIFICATIONS' newest
// message, with that message's stored time. A line with a visibility and no visibility revision
// names the sequence of that newest message as its revision, which rises with each record stored.
func (w *Writer) passDecided(r listenerwire.CatchupPassRecord) listenerwire.CatchupPassRecord {
	w.t.Helper()
	if r.AuthorityIndexSeq == 0 {
		w.mu.Lock()
		if w.index == 0 {
			index := listenerwire.CatchupAuthorityIndex{Keys: []listenerwire.CatchupAuthorityIndexKey{}}
			for _, key := range slices.Sorted(maps.Keys(w.keys)) {
				index.Keys = append(index.Keys, listenerwire.CatchupAuthorityIndexKey{Key: key, Seq: w.keys[key]})
			}
			w.index = w.AuthorityIndex(index)
		}
		r.AuthorityIndexSeq = w.index
		w.mu.Unlock()
	}
	r.ControlStreamID = cmp.Or(r.ControlStreamID, w.ControlIdentity())
	r.NotificationsStreamID = cmp.Or(r.NotificationsStreamID, w.NotificationsIdentity())
	state := w.notifications().State
	if r.CoveredSeq == 0 {
		r.CoveredSeq, r.CoveredAt = state.LastSeq, state.LastTime
	}
	r.Projects = slices.Clone(r.Projects)
	for i, line := range r.Projects {
		if line.Visibility != native.ProjectVisibilityUnknown && line.VisibilityRevision == nil {
			r.Projects[i].VisibilityRevision = &state.LastSeq
		}
	}
	return r
}

// storePass stores r on subject, a pass subject of either stream, and returns its sequence.
func (w *Writer) storePass(subject string, r listenerwire.CatchupPassRecord) uint64 {
	w.t.Helper()
	data, err := listenerwire.EncodeCatchup(r)
	if err != nil {
		w.t.Fatalf("encode a pass record for %s: %v", subject, err)
	}
	return w.store(&natsgo.Msg{Subject: subject, Data: data})
}

// ValidationRecord stores on subject, a repository key's authority subject or the pass subject of
// ENVOY_NOTIFICATIONS, or ENVOY_CONTROL's pass subject, a validation record that names names, as
// fan-out's owner of partition 0 stores one before its first record of an owner term there: an
// empty body with names as its one CatchupAuthorityValidationHeader value, conditional on names
// being the subject's last sequence. It returns the sequence the stream stored it at; a refusal
// fails the test.
func (w *Writer) ValidationRecord(subject string, names uint64) uint64 {
	w.t.Helper()
	header := natsgo.Header{}
	header.Set(listenerwire.CatchupAuthorityValidationHeader, native.FormatSequence(names))
	header.Set(native.HeaderNatsExpectedLastSubjectSequence, native.FormatSequence(names))
	msg := &natsgo.Msg{Subject: subject, Header: header}
	for {
		ack, err := w.js.PublishMsg(testnats.Context(w.t), msg)
		if err == nil {
			return ack.Sequence
		}
		// A replicated stream answers 10164 to a write fenced on a subject that a write acknowledged
		// just before is still being applied on, while the subject's last sequence is the one named.
		var refused *jetstream.APIError
		if !errors.As(err, &refused) || refused.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant || w.lastOn(subject) != names {
			w.t.Fatalf("store a validation record on %s naming %d: %v", subject, names, err)
		}
	}
}

// lastOn is the last sequence of subject, read at the leader of the stream that captures it,
// ENVOY_CONTROL for a subject under notifications.envoy.control., envoy_context_records' stream for a
// key of it and ENVOY_NOTIFICATIONS for any other, 0 where the subject holds no message.
func (w *Writer) lastOn(subject string) uint64 {
	w.t.Helper()
	stream := bus.Stream
	switch {
	case strings.HasPrefix(subject, topology.ControlPrefix):
		stream = native.ControlStream
	case strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+"."):
		stream = ContextRecordsStream
	}
	msg, err := w.client().LastBySubject(testnats.Context(w.t), stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		w.t.Fatalf("read the last sequence of %s in %s: %v", subject, stream, err)
	}
	return msg.Sequence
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
	requestID := ""
	if q.Request != nil {
		requestID = q.Request.RequestID
	} else if q.Inherited != nil {
		requestID = q.Inherited.Request
	}
	msg := &natsgo.Msg{
		Subject: topology.CatchupRequestsSubjectPrefix + q.SessionID + "." + q.ContextID,
		Header:  natsgo.Header{jetstream.MsgIDHeader: []string{q.SessionID + "." + q.ContextID + "." + requestID}},
		Data:    data,
	}
	return w.store(msg)
}
