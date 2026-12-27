package roles_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/roles"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

const (
	admissionProgram      = "envoy-infra roles admission show: "
	sender                = "ses_sender"
	publication           = "publication-1"
	roleClaim             = "INFRA.reviewer"
	origin                = "envoy.roles.v1.send.session.ses_sender.dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	kept                  = "notifications.envoy.kept.role.INFRA.reviewer"
	storageToken          = "STORAGETOKENCANARY"
	payload               = "PAYLOADCANARY"
	envelope              = `{"event_id":"e-1","source":"agent","source_event_id":"se-1","source_session":"ses_sender","topic":"notifications.role.INFRA.reviewer","dedupe_key":"dk-1","issued_at":1766597581000,"payload_summary":"PAYLOADCANARY summary","payload":"PAYLOADCANARY","trace_id":"t-1","sender":{"session_id":"ses_sender"}}`
	leaseStreamID         = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	mailboxStreamID       = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	notificationsStreamID = "cccccccccccccccccccccccccccccccc"
	otherDigest           = "9999999999999999999999999999999999999999999999999999999999999999"
	servingNonce          = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	storedTime            = "2006-01-02T15:04:05.000000000Z"
	leaseStream           = "KV_" + rolelease.LeaseBucket
	leaseSubjects         = "$KV." + rolelease.LeaseBucket + "."
)

var streams = rolelease.StreamIdentities{Lease: leaseStreamID, Mailbox: mailboxStreamID}

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

type admissionRig struct {
	url, tokenFile string
	created        time.Time
	digest         string
	admin          *nats.Conn
	js             jetstream.JetStream
	bucket         *jsstore.Bucket
	mailbox        *jsstore.Mailbox
	notifications  *jsstore.Mailbox
}

func newAdmissionRig(t *testing.T) *admissionRig {
	t.Helper()
	quoted := func(subjects []string) string {
		list := make([]string, len(subjects))
		for i, subject := range subjects {
			list[i] = strconv.Quote(subject)
		}
		return strings.Join(list, ", ")
	}
	grant := natsgrant.RoleStorage()
	_, address := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: "admin", password: "admin" }
    { user: %q, password: %q, permissions: { publish: { allow: [ %s ], deny: [ %s ] }, subscribe: { allow: [ %s ] } } }
  ]
}
`, natscred.RoleStorageUser, storageToken, quoted(grant.Publish), quoted(grant.PublishDeny), quoted(grant.Subscribe)), []string{"-js"}, false)
	admin, err := url.Parse(address)
	require.NoError(t, err)
	admin.User = url.UserPassword("admin", "admin")
	r := &admissionRig{url: address, tokenFile: filepath.Join(t.TempDir(), "nats"), created: time.Now().UTC()}
	require.NoError(t, os.WriteFile(r.tokenFile, []byte(storageToken+"\n"), 0o600))
	digest, err := native.ComputePublicationDigest(sender, native.MsgIDPublicationID(publication), origin)
	require.NoError(t, err)
	r.digest = digest.String()
	r.admin = testnats.Connect(t, admin.String(), nats.ReconnectBufSize(-1))
	t.Cleanup(r.admin.Close)
	r.js, err = jetstream.New(r.admin)
	require.NoError(t, err)
	ctx := testnats.Context(t)
	for _, stream := range []jetstream.StreamConfig{
		{Name: leaseStream, Subjects: []string{leaseSubjects + ">"}, MaxMsgsPerSubject: 1, AllowDirect: true, AllowAtomicPublish: true, Metadata: map[string]string{bus.StreamIDMetadataKey: leaseStreamID}},
		{Name: native.MailboxStream, Subjects: []string{native.RoleMailboxPrefix + ">"}, AllowMsgTTL: true, Metadata: map[string]string{bus.StreamIDMetadataKey: mailboxStreamID}},
		{Name: bus.Stream, Subjects: []string{bus.KeptTopicPrefix + ">"}, AllowMsgTTL: true, Metadata: map[string]string{bus.StreamIDMetadataKey: notificationsStreamID}},
	} {
		stream.Storage = jetstream.MemoryStorage
		_, err := r.js.CreateStream(ctx, stream)
		require.NoError(t, err)
	}
	r.bucket, err = jsstore.NewBucket(ctx, r.admin, rolelease.LeaseBucket)
	require.NoError(t, err)
	r.mailbox, err = jsstore.NewMailbox(ctx, r.admin, native.MailboxStream)
	require.NoError(t, err)
	r.notifications, err = jsstore.NewMailbox(ctx, r.admin, bus.Stream)
	require.NoError(t, err)
	return r
}

func (r *admissionRig) apply(t *testing.T, ops ...rolelease.KeyOp) {
	t.Helper()
	_, err := r.bucket.Apply(testnats.Context(t), rolelease.NewBatch(rolelease.LeaseBucket, nil, ops...))
	require.NoError(t, err)
}

func (r *admissionRig) read(t *testing.T, key string) rolelease.Entry {
	t.Helper()
	entry, err := r.bucket.GetFromLeader(testnats.Context(t), key)
	require.NoError(t, err)
	return entry
}

func (r *admissionRig) remove(t *testing.T, key string) {
	t.Helper()
	r.apply(t, rolelease.DeleteOp(key, r.read(t, key).Revision))
}

func (r *admissionRig) stamp(t *testing.T, stamp rolelease.Stamp) {
	t.Helper()
	value, err := rolelease.EncodeStamp(stamp)
	require.NoError(t, err)
	r.apply(t, rolelease.PutOp(rolelease.StampKey, value))
}

func (r *admissionRig) link(t *testing.T, generation, from uint64) {
	t.Helper()
	key, err := rolelease.CompleteKey(generation)
	require.NoError(t, err)
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: generation, From: from, StreamID: leaseStreamID, MailboxStreamID: mailboxStreamID})
	require.NoError(t, err)
	r.apply(t, rolelease.PutOp(key, value))
}

func admissionKey(t *testing.T, generation uint64, hash string) string {
	t.Helper()
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: generation, IDHash: hash})
	require.NoError(t, err)
	return key
}

func (r *admissionRig) send(t *testing.T, generation uint64) (string, rolelease.CanonicalSend) {
	t.Helper()
	caller := rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: sender, Session: sender}
	return admissionKey(t, generation, rolelease.SendKeyHash(caller, publication)), rolelease.CanonicalSend{
		PublicationID: publication, OriginSubject: origin, StatedSender: sender, SenderKind: rolelease.CallerSession,
		Route: rolelease.RouteDirect, Caller: &caller, Role: roleClaim, Project: "INFRA", Envelope: []byte(envelope), CreatedAt: r.created,
	}
}

func (r *admissionRig) legacyRoute(t *testing.T, generation uint64) rolelease.LegacyRoute {
	t.Helper()
	ctx := testnats.Context(t)
	leaseKey, err := rolelease.LeaseKey(generation, roleClaim)
	require.NoError(t, err)
	lease := rolelease.LeaseRead{Key: leaseKey}
	switch entry, err := r.bucket.GetFromLeader(ctx, leaseKey); {
	case err == nil:
		lease.Found, lease.Entry = true, entry
	case errors.Is(err, rolelease.ErrNotFound):
		absent, absentErr := r.bucket.Absent(ctx, leaseKey)
		require.NoError(t, absentErr)
		lease.Absent = absent
	default:
		require.NoError(t, err)
	}
	headKey, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindControlHead, Generation: generation, Role: roleClaim})
	require.NoError(t, err)
	var head rolelease.HeadRead
	switch entry, err := r.bucket.GetFromLeader(ctx, headKey); {
	case err == nil && !entry.Deleted:
		decoded, decErr := rolelease.DecodeControlHead(headKey, entry.Value)
		require.NoError(t, decErr)
		head = rolelease.HeadRead{Head: decoded, Revision: entry.Revision, Found: true}
	case err == nil || errors.Is(err, rolelease.ErrNotFound):
	default:
		require.NoError(t, err)
	}
	return rolelease.LegacyRoute{Lease: lease, Head: head}
}

func (r *admissionRig) lookUp(t *testing.T, lease rolelease.RoleRecord) rolelease.SendLookup {
	t.Helper()
	lookup, err := rolelease.LookUpSend(testnats.Context(t), r.bucket, lease, rolelease.SendIdentity{
		Sender:        rolelease.VerifiedSender{Caller: rolelease.VerifiedCaller{Kind: rolelease.CallerSession, Identity: sender, Session: sender}},
		PublicationID: publication, StatedSender: sender, At: r.created,
	})
	require.NoError(t, err)
	return lookup
}

func (r *admissionRig) admitAction(t *testing.T, generation uint64) string {
	t.Helper()
	key, send := r.send(t, generation)
	_, batch, err := rolelease.AdmitLegacyAction(key, rolelease.LegacySend{
		Send: send, Mode: rolelease.ModeOrdinary, Kind: rolelease.ActionKeep, Target: kept, MessageID: "kept-1",
		Holder: &rolelease.HolderSnapshot{Session: "ses_holder", Process: "process-1", State: rolelease.HolderGone},
	}, r.legacyRoute(t, generation), nil)
	require.NoError(t, err)
	r.apply(t, batch.Ops...)
	return key
}

func (r *admissionRig) store(t *testing.T, digest string) rolelease.StoredCopy {
	t.Helper()
	ack, err := r.js.PublishMsg(testnats.Context(t), &nats.Msg{Subject: kept, Header: nats.Header{native.HeaderPublicationDigest: {digest}}, Data: []byte(envelope)})
	require.NoError(t, err)
	stored, err := r.notifications.Get(testnats.Context(t), ack.Sequence)
	require.NoError(t, err)
	return rolelease.StoredCopy{StreamID: stored.StreamID, Sequence: stored.Sequence, StoredAt: stored.StoredAt}
}

func (r *admissionRig) chain(t *testing.T) {
	t.Helper()
	for _, name := range []string{leaseStream, native.MailboxStream, bus.Stream} {
		stream, err := r.js.Stream(testnats.Context(t), name)
		require.NoError(t, err)
		require.NoError(t, stream.Purge(testnats.Context(t)))
	}
	r.link(t, 1, 0)
	r.link(t, 3, 1)
	r.stamp(t, rolelease.ServingStamp(3, "token-3", servingNonce, streams))
}

func (r *admissionRig) settled(t *testing.T) (string, rolelease.StoredCopy) {
	t.Helper()
	r.chain(t)
	key := r.admitAction(t, 1)
	copy := r.store(t, r.digest)
	settle, err := rolelease.SettleOwnCopy(key, r.read(t, key), rolelease.EvidenceCopy{
		Copy: copy, Stamp: r.digest, SubjectOK: true, DigestOK: true, SameMessage: true,
	}, rolelease.ActionSettlement{WakeID: servingNonce})
	require.NoError(t, err)
	r.apply(t, settle.Ops...)
	read := r.read(t, key)
	lease, err := rolelease.ReadRoleRecord(testnats.Context(t), r.bucket, 1, roleClaim)
	require.NoError(t, err)
	owner, err := rolelease.ReadOwner(testnats.Context(t), r.bucket, lease, key, read)
	require.NoError(t, err)
	answer, err := rolelease.AnswerSendRetry(key, read, rolelease.SendRetry{Projects: []string{"INFRA"}, Lease: lease, Owner: owner}, r.created.Add(time.Second))
	require.NoError(t, err)
	require.Equal(t, rolelease.RetryPersistAnswer, answer.Step)
	r.apply(t, answer.Write.Ops...)
	return key, copy
}

func (r *admissionRig) rewrite(t *testing.T, key string, change func(*rolelease.SendRecord)) {
	t.Helper()
	record, err := rolelease.DecodeAdmissionRecord(key, r.read(t, key).Value)
	require.NoError(t, err)
	change(record.Send)
	value, err := rolelease.EncodeAdmissionRecord(key, record)
	require.NoError(t, err)
	r.apply(t, rolelease.PutOp(key, value))
}

func (r *admissionRig) show(t *testing.T, publicationID string) (string, string, int) {
	t.Helper()
	return run(t, "admission", "show", "--session", sender, "--publication", publicationID, "--servers", r.url, "--token-file", r.tokenFile)
}

type streamTail struct {
	messages, last uint64
	consumers      int
}

func (r *admissionRig) tails(t *testing.T) map[string]streamTail {
	t.Helper()
	tails := map[string]streamTail{}
	for _, name := range []string{leaseStream, native.MailboxStream, bus.Stream} {
		stream, err := r.js.Stream(testnats.Context(t), name)
		require.NoError(t, err)
		state := stream.CachedInfo().State
		tails[name] = streamTail{messages: state.Msgs, last: state.LastSeq, consumers: state.Consumers}
	}
	return tails
}

func TestAdmissionShowFollowsTheServingGenerationAndOnlyReads(t *testing.T) {
	r := newAdmissionRig(t)
	key, copy := r.settled(t)
	r.admitAction(t, 2)
	r.admitAction(t, 4)
	revision := r.read(t, key).Revision
	before := r.tails(t)
	traffic, err := r.admin.SubscribeSync(">")
	require.NoError(t, err)
	require.NoError(t, r.admin.FlushWithContext(testnats.Context(t)))

	stdout, stderr, code := r.show(t, publication)

	require.NoError(t, r.admin.FlushWithContext(testnats.Context(t)))
	pending, _, err := traffic.Pending()
	require.NoError(t, err)
	require.Positive(t, pending)
	for range pending {
		message, err := traffic.NextMsgWithContext(testnats.Context(t))
		require.NoError(t, err)
		if !slices.ContainsFunc([]string{"$JS.API.STREAM.INFO.", "$JS.API.STREAM.MSG.GET.", "$JS.EVENT.ADVISORY.API", natsgrant.RoleStorageInbox + "."}, func(read string) bool {
			return strings.HasPrefix(message.Subject, read)
		}) {
			t.Errorf("the command sent %s, which is no leader read", message.Subject)
		}
	}
	require.Equal(t, before, r.tails(t))
	require.Zero(t, code, stderr)
	require.Empty(t, stderr)
	require.Equal(t, 1, strings.Count(stdout, "\n"))
	require.JSONEq(t, fmt.Sprintf(`{
		"serving_generation": 3,
		"serving_stamp": "serving:3:token-3:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee:%s:%s",
		"key": %q,
		"generation": 1,
		"revision": %d,
		"publication_id": "publication-1",
		"publication_digest": %q,
		"state": "stored",
		"path": "action",
		"role": "INFRA.reviewer",
		"project": "INFRA",
		"origin_subject": %q,
		"stated_sender": "ses_sender",
		"route": "direct",
		"caller": {"kind": "session", "identity": "ses_sender", "session": "ses_sender"},
		"created_at": %q,
		"answered_at": %q,
		"answer": null,
		"action": {
			"kind": "keep",
			"target": "notifications.envoy.kept.role.INFRA.reviewer",
			"delivery_mode": "ordinary",
			"holder": {"session": "ses_holder", "process": "process-1", "state": "gone"}
		},
		"copy": {
			"stream": "ENVOY_NOTIFICATIONS",
			"stream_id": "cccccccccccccccccccccccccccccccc",
			"sequence": %d,
			"stored_at": %q,
			"keep_until": null,
			"subject": "notifications.envoy.kept.role.INFRA.reviewer",
			"present": true,
			"relation": "own"
		}
	}`, leaseStreamID, mailboxStreamID, key, revision, r.digest, origin, r.created.Format(storedTime), r.created.Add(time.Second).Format(storedTime), copy.Sequence, copy.StoredAt.UTC().Format(storedTime)), stdout)
}

func TestAdmissionShowPrintsARefusalWithItsHolderAndNoCopy(t *testing.T) {
	r := newAdmissionRig(t)
	r.chain(t)
	_, send := r.send(t, 3)
	lease, err := rolelease.ReadRoleRecord(testnats.Context(t), r.bucket, 3, roleClaim)
	require.NoError(t, err)
	route := r.legacyRoute(t, 3)
	_, batch, err := rolelease.AdmitRefusal(send, r.lookUp(t, lease), &route, rolelease.SelectedAnswer{
		Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped,
		Holder: &rolelease.HolderSnapshot{Session: "ses_holder", State: rolelease.HolderStopped},
	})
	require.NoError(t, err)
	r.apply(t, batch.Ops...)
	stdout, stderr, code := r.show(t, publication)
	require.Zero(t, code, stderr)
	var shown map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(stdout), &shown))
	require.JSONEq(t, `"refused"`, string(shown["state"]))
	require.JSONEq(t, `{"outcome": "refused", "reason": "session_stopped", "holder": {"session": "ses_holder", "process": "", "state": "stopped"}}`, string(shown["answer"]))
	for _, name := range []string{"answered_at", "action", "copy"} {
		require.JSONEq(t, `null`, string(shown[name]), name)
	}
}

func TestAdmissionShowTellsWhichStoredMessageTheRecordNames(t *testing.T) {
	r := newAdmissionRig(t)
	type shownCopy struct {
		Stream    string  `json:"stream"`
		StreamID  string  `json:"stream_id"`
		Sequence  uint64  `json:"sequence"`
		KeepUntil *string `json:"keep_until"`
		Subject   string  `json:"subject"`
		Present   bool    `json:"present"`
		Relation  *string `json:"relation"`
	}
	keepUntil := r.created.Add(time.Hour).Format(storedTime)
	for _, c := range []struct {
		name  string
		store func(t *testing.T) uint64
		want  shownCopy
	}{
		{"a canonical copy is in the mailbox stream", func(t *testing.T) uint64 {
			r.chain(t)
			leaseKey, err := rolelease.LeaseKey(3, roleClaim)
			require.NoError(t, err)
			leaseValue, err := rolelease.EncodeLease(rolelease.Lease{
				Generation: 3, Role: roleClaim,
				Active: &rolelease.Active{Pair: rolelease.Pair{Generation: 3, Count: 1}, Side: rolelease.SideRoleService},
			})
			require.NoError(t, err)
			r.apply(t, rolelease.PutOp(leaseKey, leaseValue))
			lease, err := rolelease.ReadRoleRecord(testnats.Context(t), r.bucket, 3, roleClaim)
			require.NoError(t, err)
			key, send := r.send(t, 3)
			record, admit, err := rolelease.AdmitSend(send, r.lookUp(t, lease), rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
			require.NoError(t, err)
			r.apply(t, admit.Ops...)
			publish, err := rolelease.SendCopy(record, mailboxStreamID, 0)
			require.NoError(t, err)
			published, err := r.mailbox.Publish(testnats.Context(t), publish)
			require.NoError(t, err)
			stored, err := r.mailbox.Get(testnats.Context(t), published.Sequence)
			require.NoError(t, err)
			copy, err := rolelease.VerifyRoleCopy(record, published, stored)
			require.NoError(t, err)
			index, err := rolelease.IndexWrite(key, record, copy)
			require.NoError(t, err)
			r.apply(t, index.Ops...)
			_, mark, err := rolelease.MarkStored(key, r.read(t, key), copy, r.read(t, index.Ops[0].Key), servingNonce)
			require.NoError(t, err)
			r.apply(t, mark.Ops...)
			return copy.Sequence
		}, shownCopy{Stream: "ENVOY_MAILBOXES", StreamID: mailboxStreamID, Subject: "notifications.envoy.mailbox.role.INFRA.reviewer", Present: true, Relation: new("own")}},
		{"a binding names another publication's copy", func(t *testing.T) uint64 {
			r.chain(t)
			key := r.admitAction(t, 3)
			copy := r.store(t, otherDigest)
			copy.KeepUntil = r.created.Add(time.Hour)
			binding := rolelease.FenceBinding{Digest: r.digest, Kind: rolelease.BindingRepeat, Copy: &copy}
			body, err := rolelease.EncodeFenceBinding(binding)
			require.NoError(t, err)
			_, err = r.js.Publish(testnats.Context(t), roleturn.BindingSubject(r.digest), body)
			require.NoError(t, err)
			settle, err := rolelease.SettleBinding(key, r.read(t, key), binding, rolelease.ActionSettlement{WakeID: servingNonce})
			require.NoError(t, err)
			r.apply(t, settle.Ops...)
			return copy.Sequence
		}, shownCopy{Stream: "ENVOY_NOTIFICATIONS", StreamID: notificationsStreamID, KeepUntil: &keepUntil, Subject: kept, Present: true, Relation: new("repeat")}},
		{"a deleted lease marker still resolves an existing admission", func(t *testing.T) uint64 {
			_, copy := r.settled(t)
			leaseKey, err := rolelease.LeaseKey(3, roleClaim)
			require.NoError(t, err)
			leaseValue, err := rolelease.EncodeLease(rolelease.Lease{
				Generation: 3, Role: roleClaim,
				Activating: &rolelease.Activating{
					ActivationID: servingNonce, Deadline: rolelease.RecordTime(r.created.Add(time.Minute)),
					Mover: rolelease.MoverOperator, Phase: rolelease.PhasePrepared,
				},
			})
			require.NoError(t, err)
			r.apply(t, rolelease.PutOp(leaseKey, leaseValue))
			r.remove(t, leaseKey)
			return copy.Sequence
		}, shownCopy{Stream: "ENVOY_NOTIFICATIONS", StreamID: notificationsStreamID, Subject: kept, Present: true, Relation: new("own")}},
		{"the stream no longer holds the copy", func(t *testing.T) uint64 {
			_, copy := r.settled(t)
			stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
			require.NoError(t, err)
			require.NoError(t, stream.DeleteMsg(testnats.Context(t), copy.Sequence))
			return copy.Sequence
		}, shownCopy{Stream: "ENVOY_NOTIFICATIONS", StreamID: notificationsStreamID, Subject: kept}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.want.Sequence = c.store(t)
			stdout, stderr, code := r.show(t, publication)
			require.Zero(t, code, stderr)
			var shown struct {
				Copy shownCopy `json:"copy"`
			}
			require.NoError(t, json.Unmarshal([]byte(stdout), &shown))
			require.Equal(t, c.want, shown.Copy)
		})
	}
}

func TestAdmissionShowRefusesARelationItCannotProve(t *testing.T) {
	r := newAdmissionRig(t)
	r.settled(t)
	refused := func(t *testing.T, publicationID string) string {
		t.Helper()
		stdout, stderr, code := r.show(t, publicationID)
		require.Equal(t, 1, code, stdout)
		require.Empty(t, stdout)
		require.True(t, strings.HasPrefix(stderr, admissionProgram), stderr)
		for _, hidden := range []string{payload, storageToken, "ses_holder"} {
			require.NotContains(t, stderr, hidden)
		}
		return stderr
	}
	absent := refused(t, "publication-2")
	complete, err := rolelease.CompleteKey(3)
	require.NoError(t, err)
	for _, c := range []struct {
		name   string
		change func(t *testing.T, key string)
	}{
		{"a move holds the generation", func(t *testing.T, _ string) {
			r.stamp(t, rolelease.MovingStamp(4, "token-4", streams))
		}},
		{"the stamp is gone", func(t *testing.T, _ string) {
			r.remove(t, rolelease.StampKey)
		}},
		{"the serving generation's record does not decode", func(t *testing.T, _ string) {
			key, _ := r.send(t, 3)
			r.apply(t, rolelease.PutOp(key, []byte(`{"send":{"state":"`+payload+`"}}`)))
		}},
		{"the role's lease does not decode", func(t *testing.T, _ string) {
			leaseKey, err := rolelease.LeaseKey(3, roleClaim)
			require.NoError(t, err)
			r.apply(t, rolelease.PutOp(leaseKey, []byte(`{"active":{"side":"`+payload+`"}}`)))
		}},
		{"the serving generation's record was deleted", func(t *testing.T, _ string) {
			r.remove(t, r.admitAction(t, 3))
		}},
		{"the link to the source generation was deleted", func(t *testing.T, _ string) {
			r.remove(t, complete)
		}},
		{"the link to the source generation was never written", func(t *testing.T, _ string) {
			stream, err := r.js.Stream(testnats.Context(t), leaseStream)
			require.NoError(t, err)
			require.NoError(t, stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(leaseSubjects+complete)))
		}},
		{"only an imported record holds the publication id", func(t *testing.T, _ string) {
			r.link(t, 2, 0)
			r.link(t, 3, 2)
			key := admissionKey(t, 2, rolelease.ImportedKeyHash(publication))
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &rolelease.SendRecord{
				State: rolelease.SendStored, PublicationID: publication, OriginSubject: origin, StatedSender: sender,
				SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Role: roleClaim, Project: "INFRA", Path: rolelease.PathCanonical,
				Copy: &rolelease.StoredCopy{StreamID: mailboxStreamID, Sequence: 1, StoredAt: r.created}, CreatedAt: r.created,
				Source: &rolelease.NoticeSource{EventID: "event-1", SourceEventID: "source-1", Source: "agent", SourceSession: sender, DedupeKey: "dedupe-1", Naming: contracts.NoticeNaming{Form: contracts.NoticeNamingSummary, Summary: "hello"}},
				Anchor: &rolelease.ImportAnchor{StreamID: notificationsStreamID, Sequence: 1, StoredAt: r.created},
			}})
			require.NoError(t, err)
			r.apply(t, rolelease.PutOp(key, value))
		}},
		{"the source generation's record had no first answer", func(t *testing.T, key string) {
			r.rewrite(t, key, func(record *rolelease.SendRecord) { record.AnsweredAt = time.Time{} })
		}},
		{"the copy is of another history of the stream", func(t *testing.T, key string) {
			r.rewrite(t, key, func(record *rolelease.SendRecord) { record.Copy.StreamID = mailboxStreamID })
		}},
		{"the copy is another publication's and no binding names it", func(t *testing.T, key string) {
			other := r.store(t, otherDigest)
			r.rewrite(t, key, func(record *rolelease.SendRecord) { record.Copy = &other })
		}},
		{"the copy was stored at another time", func(t *testing.T, key string) {
			r.rewrite(t, key, func(record *rolelease.SendRecord) {
				record.Copy.StoredAt = record.Copy.StoredAt.Add(time.Nanosecond)
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			key, _ := r.settled(t)
			stdout, stderr, code := r.show(t, publication)
			require.Zero(t, code, stderr)
			require.NotEmpty(t, stdout)
			c.change(t, key)
			require.NotEqual(t, absent, refused(t, publication), "an unproved relation reads as an absent record")
		})
	}
}

func TestAdmissionShowRepeatsNoInputAndNoCredential(t *testing.T) {
	const given = "GIVENVALUECANARY"
	r := newAdmissionRig(t)
	file := func(name, value string) string {
		path := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(path, []byte(value), 0o600))
		return path
	}
	all := map[string]string{"--session": sender, "--publication": publication, "--servers": r.url, "--token-file": r.tokenFile}
	args := func(change map[string]string, extra ...string) []string {
		args := []string{"admission", "show"}
		for _, name := range []string{"--session", "--publication", "--servers", "--token-file"} {
			value, changed := change[name]
			if !changed {
				value = all[name]
			}
			if value != "" {
				args = append(args, name, value)
			}
		}
		return append(args, extra...)
	}
	for _, c := range []struct {
		name string
		args []string
		code int
	}{
		{"no subcommand", []string{"admission"}, 2},
		{"another subcommand", []string{"admission", given}, 2},
		{"no session", args(map[string]string{"--session": ""}), 2},
		{"a session of two tokens", args(map[string]string{"--session": given + ".second"}), 2},
		{"no publication", args(map[string]string{"--publication": ""}), 2},
		{"a publication with a control character", args(map[string]string{"--publication": given + "\x01"}), 2},
		{"no servers", args(map[string]string{"--servers": ""}), 2},
		{"a server that holds a credential", args(map[string]string{"--servers": "nats://" + natscred.RoleStorageUser + ":" + given + "@" + strings.TrimPrefix(r.url, "nats://")}), 2},
		{"no token file", args(map[string]string{"--token-file": ""}), 2},
		{"another flag", args(nil, "--payload="+given), 2},
		{"a word after the flags", args(nil, given), 2},
		{"a token in place of its path", args(map[string]string{"--token-file": given}), 1},
		{"an empty token file", args(map[string]string{"--token-file": file("empty", "\n")}), 1},
		{"a token the hub refuses", args(map[string]string{"--token-file": file("refused", given)}), 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			stdout, stderr, code := run(t, c.args...)
			require.Equal(t, c.code, code, stderr)
			require.Empty(t, stdout)
			require.True(t, strings.HasPrefix(stderr, "envoy-infra roles admission"), stderr)
			require.NotContains(t, stderr, given)
			require.NotContains(t, stderr, storageToken)
		})
	}
}

func TestAdmissionShowEndsWithItsContextWhenTheServerIsSilent(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "nats")
	require.NoError(t, os.WriteFile(tokenFile, []byte(storageToken), 0o600))
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		cancel()
		_, _ = io.Copy(io.Discard, conn)
		_ = conn.Close()
	}()
	var stdout, stderr bytes.Buffer
	began := time.Now()
	code := roles.Command(ctx, []string{"admission", "show", "--session", sender, "--publication", publication,
		"--servers", "nats://" + listener.Addr().String(), "--token-file", tokenFile}, &stdout, &stderr)
	require.Equal(t, 1, code)
	require.Empty(t, stdout.String())
	require.Less(t, time.Since(began), 5*time.Second)
}
