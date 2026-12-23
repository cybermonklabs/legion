//go:build natslive

package catchup_test

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

// The rig's storage identity, connected through the callout as catch-up connects it, stores a
// witness and a confirmation record on the new pair, each acknowledged by ENVOY_CONTROL. The witness
// expects the last sequence of ENVOY_CONTROL's pass subject, the leading copy the writer stored, as
// catch-up's witness does, which the server checks only within the stream the witness is stored in;
// the confirmation record names that copy. The identity's leader reads of ENVOY_CONTROL, STREAM.INFO
// and STREAM.MSG.GET, are taken and read each record back. A direct get of ENVOY_CONTROL in either
// form, and a publish on either subject of the old pair, which no stream captures, draw permissions
// violations; and ENVOY_CONTROL, which allows no message TTL, refuses a witness that carries Nats-TTL.
func TestTheClosingRecordsLiveInEnvoyControl(t *testing.T) {
	r := newRig(t, rigConfig{})
	operator := &bus.Client{Conn: r.operator}
	control, err := operator.StreamStatus(testnats.Context(t), native.ControlStream, "")
	if err != nil || !native.ValidStreamID(control.ID) {
		t.Fatalf("the rig's %s reads as %+v (%v), want a stream that names its identity", native.ControlStream, control, err)
	}
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{}})
	copied, err := operator.LastBySubject(testnats.Context(t), native.ControlStream, native.ControlPassSubject)
	if err != nil {
		t.Fatalf("the leading copy on %s: %v", native.ControlPassSubject, err)
	}

	storage := r.cluster.ConnectCatchup(t, 0, natscred.CatchupStoreUser)
	js, err := jetstream.New(storage, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the storage identity's JetStream: %v", err)
	}
	witness, err := listenerwire.EncodeCatchup(listenerwire.CatchupWitness{StreamID: control.ID, PassSeq: copied.Sequence, Connection: id.New(), Attempt: 1})
	if err != nil {
		t.Fatalf("encode a witness: %v", err)
	}
	now := time.Now().UTC()
	confirmation, err := listenerwire.EncodeCatchup(listenerwire.CatchupVisibilityConfirmation{
		StreamID: control.ID, Confirmed: copied.Sequence, ConfirmedAt: copied.Time.UTC(),
		SendingLifeMs: uint64(contracts.CatchupSendingLife.Milliseconds()), WaitBegan: now, WaitEnded: now,
	})
	if err != nil {
		t.Fatalf("encode a confirmation record: %v", err)
	}
	stored := map[string]uint64{}
	for _, msg := range []*natsgo.Msg{
		{Subject: native.CatchupWitnessSubject, Data: witness, Header: natsgo.Header{
			jetstream.MsgIDHeader:                               {id.New()},
			native.HeaderNatsExpectedLastSubjectSequence:        {native.FormatSequence(copied.Sequence)},
			native.HeaderNatsExpectedLastSubjectSequenceSubject: {native.ControlPassSubject},
		}},
		{Subject: native.CatchupVisibilitySubject, Data: confirmation},
	} {
		ack, err := js.PublishMsg(testnats.Context(t), msg)
		if err != nil || ack.Stream != native.ControlStream || ack.Duplicate {
			t.Fatalf("the storage identity's store on %s was answered %+v (%v), want an acknowledgement of %s that is no duplicate", msg.Subject, ack, err, native.ControlStream)
		}
		stored[msg.Subject] = ack.Sequence
	}

	for _, read := range []string{"$JS.API.STREAM.INFO." + native.ControlStream, "$JS.API.STREAM.MSG.GET." + native.ControlStream} {
		if err := storage.Publish(read, nil); err != nil {
			t.Fatalf("send the publish on %s: %v", read, err)
		}
		requireTaken(t, storage, "the publish on "+read)
	}
	reader := &bus.Client{Conn: storage}
	if status, err := reader.StreamStatus(testnats.Context(t), native.ControlStream, ""); err != nil || status.ID != control.ID {
		t.Errorf("the storage identity's read of %s's state answered %+v (%v), want its identity %s", native.ControlStream, status, err, control.ID)
	}
	for subject, data := range map[string][]byte{native.CatchupWitnessSubject: witness, native.CatchupVisibilitySubject: confirmation} {
		msg, err := reader.LastBySubject(testnats.Context(t), native.ControlStream, subject)
		if err != nil || msg.Sequence != stored[subject] || !bytes.Equal(msg.Data, data) {
			t.Errorf("the storage identity's leader read of %s answered %d %s (%v), want the record it stored at %d", subject, msg.Sequence, msg.Data, err, stored[subject])
		}
	}

	requirePublishRefused(t, storage, "$JS.API.DIRECT.GET."+native.ControlStream, []byte(`{"last_by_subj":"`+native.CatchupWitnessSubject+`"}`), storage.NewRespInbox())
	requirePublishRefused(t, storage, "$JS.API.DIRECT.GET."+native.ControlStream+"."+native.CatchupWitnessSubject, nil, storage.NewRespInbox())
	for _, old := range oldClosingPair {
		requirePublishRefused(t, storage, old, witness)
		if stream, err := r.js.StreamNameBySubject(testnats.Context(t), old); !errors.Is(err, jetstream.ErrStreamNotFound) {
			t.Errorf("the stream that captures %s is %q (%v), want none", old, stream, err)
		}
	}

	ttl := &natsgo.Msg{Subject: native.CatchupWitnessSubject, Data: witness, Header: natsgo.Header{jetstream.MsgIDHeader: {id.New()}, jetstream.MsgTTLHeader: {"1h"}}}
	ack, err := js.PublishMsg(testnats.Context(t), ttl)
	var refused *jetstream.APIError
	if !errors.As(err, &refused) || refused.ErrorCode != messageTTLDisabled {
		t.Errorf("a witness with a Nats-TTL was answered %+v (%v), want %s's refusal of a per-message TTL", ack, err, native.ControlStream)
	}
}

// messageTTLDisabled is nats-server's error code for a message whose stream allows no per-message
// TTL (JSMessageTTLDisabledErr), which nats.go's jetstream package names no constant for.
const messageTTLDisabled = 10166

// catchuptest.Writer writes each pass record as fan-out does: its leading copy first, on
// ENVOY_CONTROL's pass subject, then the pass record in ENVOY_NOTIFICATIONS. The two carry the same
// decided fields, among them ENVOY_CONTROL's and ENVOY_NOTIFICATIONS's identities and the covered
// pair at ENVOY_NOTIFICATIONS's newest message when the writer stores them, and each names as
// predecessor_seq the message before it on its own stream's pass subject. The copy is stored first
// by the stored times the two streams' leaders give, which run on the one clock of the rig's
// process. A copy stored alone, as fan-out stores one while its pass record waits, names the
// covered pair its caller names, ENVOY_CONTROL's identity now and the last copy as its predecessor,
// and stores no pass record; a validation record on ENVOY_CONTROL's pass subject naming that copy
// lands after it there.
func TestTheWriterStoresTheLeadingCopyBeforeThePassRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	operator := &bus.Client{Conn: r.operator}
	control, err := operator.StreamStatus(testnats.Context(t), native.ControlStream, "")
	if err != nil || !native.ValidStreamID(control.ID) {
		t.Fatalf("the rig's %s reads as %+v (%v), want a stream that names its identity", native.ControlStream, control, err)
	}
	notifications := r.writer.NotificationsIdentity()
	index := r.writer.AuthorityIndex(listenerwire.CatchupAuthorityIndex{Keys: []listenerwire.CatchupAuthorityIndexKey{}})
	var copySeq, passSeq uint64
	for pass := range 2 {
		newestSeq := r.writer.Notification(alphaTopic, []byte("newest"))
		newest, err := operator.LastBySubject(testnats.Context(t), bus.Stream, alphaTopic)
		if err != nil || newest.Sequence != newestSeq {
			t.Fatalf("the newest message of %s reads as %d (%v), want %d", bus.Stream, newest.Sequence, err, newestSeq)
		}
		stored := r.writer.PassRecord(listenerwire.CatchupPassRecord{AuthorityIndexSeq: index, Projects: []listenerwire.CatchupPassProject{
			{Project: catchuptest.CopyProject, Outcome: listenerwire.CatchupPassSucceeded, Visibility: native.ProjectVisibilityPublic},
		}})
		copied, err := operator.LastBySubject(testnats.Context(t), native.ControlStream, native.ControlPassSubject)
		if err != nil {
			t.Fatalf("pass %d: the leading copy on %s: %v", pass, native.ControlPassSubject, err)
		}
		passed, err := operator.LastBySubject(testnats.Context(t), bus.Stream, native.AuthorityPassSubject)
		if err != nil || passed.Sequence != stored {
			t.Fatalf("pass %d: the pass record on %s reads at %d (%v), want the writer's %d", pass, native.AuthorityPassSubject, passed.Sequence, err, stored)
		}
		if !copied.Time.Before(passed.Time) {
			t.Errorf("pass %d: the copy was stored at %s and its pass record at %s, want the copy first", pass, copied.Time.Format(time.RFC3339Nano), passed.Time.Format(time.RFC3339Nano))
		}
		copyLink, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](copied.Sequence, nil, copied.Data)
		if err != nil || copyLink.Validation {
			t.Fatalf("pass %d: the copy at %d reads as a validation record %t (%v), want a record", pass, copied.Sequence, copyLink.Validation, err)
		}
		passLink, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](passed.Sequence, nil, passed.Data)
		if err != nil || passLink.Validation {
			t.Fatalf("pass %d: the pass record at %d reads as a validation record %t (%v), want a record", pass, passed.Sequence, passLink.Validation, err)
		}
		copyRecord, passRecord := copyLink.Record, passLink.Record
		if copyRecord.PredecessorSeq != copySeq || passRecord.PredecessorSeq != passSeq {
			t.Errorf("pass %d: the copy names predecessor_seq %d and its pass record %d, want %d and %d, each its own pass subject's last sequence", pass, copyRecord.PredecessorSeq, passRecord.PredecessorSeq, copySeq, passSeq)
		}
		if copyRecord.ControlStreamID != control.ID || copyRecord.NotificationsStreamID != notifications ||
			copyRecord.CoveredSeq != newest.Sequence || !copyRecord.CoveredAt.Equal(newest.Time) {
			t.Errorf("pass %d: the copy names %s and %s, covering %d at %s; want %s's identity %s, %s's identity %s, and %s's newest message %d at %s",
				pass, copyRecord.ControlStreamID, copyRecord.NotificationsStreamID, copyRecord.CoveredSeq, copyRecord.CoveredAt.Format(time.RFC3339Nano),
				native.ControlStream, control.ID, bus.Stream, notifications, bus.Stream, newest.Sequence, newest.Time.Format(time.RFC3339Nano))
		}
		copyRecord.PredecessorSeq, passRecord.PredecessorSeq = 0, 0
		if !reflect.DeepEqual(copyRecord, passRecord) {
			t.Errorf("pass %d: the copy holds the decided fields %+v and its pass record %+v, want the same", pass, copyRecord, passRecord)
		}
		copySeq, passSeq = copied.Sequence, passed.Sequence
	}

	moved := id.New()
	r.writer.SetControlIdentity(moved)
	coveredAt := time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC)
	alone := r.writer.PassCopy(listenerwire.CatchupPassRecord{AuthorityIndexSeq: index, CoveredSeq: 1, CoveredAt: coveredAt, Projects: []listenerwire.CatchupPassProject{}})
	copied, err := operator.LastBySubject(testnats.Context(t), native.ControlStream, native.ControlPassSubject)
	if err != nil || copied.Sequence != alone {
		t.Fatalf("the copy stored alone reads at %d (%v), want the writer's %d", copied.Sequence, err, alone)
	}
	copyLink, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](copied.Sequence, nil, copied.Data)
	if err != nil || copyLink.Validation {
		t.Fatalf("the copy stored alone reads as a validation record %t (%v), want a record", copyLink.Validation, err)
	}
	if got := copyLink.Record; got.PredecessorSeq != copySeq || got.ControlStreamID != moved || got.NotificationsStreamID != notifications ||
		got.CoveredSeq != 1 || !got.CoveredAt.Equal(coveredAt) {
		t.Errorf("the copy stored alone names predecessor_seq %d, %s and %s, covering %d at %s; want %d, %s, %s and 1 at %s",
			got.PredecessorSeq, got.ControlStreamID, got.NotificationsStreamID, got.CoveredSeq, got.CoveredAt.Format(time.RFC3339Nano),
			copySeq, moved, notifications, coveredAt.Format(time.RFC3339Nano))
	}
	if passed, err := operator.LastBySubject(testnats.Context(t), bus.Stream, native.AuthorityPassSubject); err != nil || passed.Sequence != passSeq {
		t.Errorf("after the copy stored alone the pass subject's newest record is at %d (%v), want the last pass record's %d", passed.Sequence, err, passSeq)
	}
	validation := r.writer.ValidationRecord(native.ControlPassSubject, alone)
	newest, err := operator.LastBySubject(testnats.Context(t), native.ControlStream, native.ControlPassSubject)
	if err != nil || newest.Sequence != validation || len(newest.Data) != 0 ||
		!slices.Equal(newest.Header[listenerwire.CatchupAuthorityValidationHeader], []string{native.FormatSequence(alone)}) {
		t.Errorf("the newest message on %s is at %d, %q with %v (%v); want the validation record at %d naming %d", native.ControlPassSubject, newest.Sequence, newest.Data, newest.Header, err, validation, alone)
	}
}
