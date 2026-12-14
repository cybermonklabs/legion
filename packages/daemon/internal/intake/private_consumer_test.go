package intake

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// privateFamilies is Envoy's notification stream's subject list, including the private forms.
var privateFamilies = testnatscallout.NotificationStreamSubjects()

// privateIssueSubject is the subject of CAPTURE-3's issue.updated in the private form of CAPTURE.
var privateIssueSubject = subjectforms.PrivateSubject("CAPTURE", "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated")

// A private consumer created for the first time starts at the first stored message of its filter
// (DeliverAll): a private issue event of CAPTURE stored before the daemon's first boot is applied.
// The public Dispatch consumer made in the same boot starts at the next message, so it holds
// nothing of what was stored before it: the private consumer's start is its own.
func TestAPrivateConsumerStartsAtTheFirstStoredMessageOfItsFilter(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: privateFamilies})
	spec := consumerSpec(&lockedBuffer{})
	feed := newDispatchFeed()
	spec.ReadDispatchEvent = feed.read
	publish(t, js, "notifications.dispatch.issue.CAPTURE.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	stored := publish(t, js, privateIssueSubject, feed.renumbered(t, capturedIssueUpdatedEnvelope(t), 1001))

	consumers, err := OpenConsumers(context.Background(), js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	private := privateDispatchConsumerName(spec.Project)
	if info := consumerInfo(t, stream, private); info.Config.DeliverPolicy != jetstream.DeliverAllPolicy || info.Config.FilterSubject != tableRow(spec.Project, "private-dispatch").Filter {
		t.Fatalf("the private Dispatch consumer starts %v on %q, want at the first stored message of %s", info.Config.DeliverPolicy, info.Config.FilterSubject, tableRow(spec.Project, "private-dispatch").Filter)
	}
	if pending := consumerInfo(t, stream, dispatchConsumerName(spec.Project)).NumPending; pending != 0 {
		t.Fatalf("the public Dispatch consumer holds %d messages stored before the boot, want none: it starts at the next message", pending)
	}
	defer runConsumers(t, consumers, writeHandler("private", nil))()
	assertAcknowledgedThrough(t, stream, private, stored)
	if got := readAppliedEventIDs(t, pool); !slices.Equal(got, []string{"dispatch-1001"}) {
		t.Fatalf("applied %q, want the private event stored before the boot, and nothing the public consumer was not given", got)
	}
}

// A private consumer's create on a stream that carries no private family succeeds: nats-server
// takes a consumer whose filter no stream subject matches yet. Once the admin adds the private
// families to the stream, an event stored in the private form is delivered to that consumer and
// applied, with no boot between.
func TestAPrivateCreateOnAStreamWithoutThePrivateFormsSucceedsAndReadsThemLater(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	feed := newDispatchFeed()
	spec.ReadDispatchEvent = feed.read
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers on a stream without the private families: %v", err)
	}
	for _, row := range []string{"private-dispatch", "private-wake"} {
		if info := consumerInfo(t, stream, tableRow(spec.Project, row).Name); info.Config.FilterSubject != tableRow(spec.Project, row).Filter {
			t.Fatalf("%s filters %q, want %s", info.Name, info.Config.FilterSubject, tableRow(spec.Project, row).Filter)
		}
	}
	if line := logLine(logs.String(), "level=WARN", "a private consumer was not opened"); line != "" {
		t.Fatalf("a private create on a stream without the private families was not opened: %s", line)
	}
	defer runConsumers(t, consumers, writeHandler("private", nil))()

	config := stream.CachedInfo().Config
	config.Subjects = privateFamilies
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("add the private families to the stream: %v", err)
	}
	stored := publish(t, js, privateIssueSubject, feed.renumbered(t, capturedIssueUpdatedEnvelope(t), 1002))
	assertAcknowledgedThrough(t, stream, privateDispatchConsumerName(spec.Project), stored)
	testwait.Eventually(t, "the private event applied", func() bool { return slices.Equal(readAppliedEventIDs(t, pool), []string{"dispatch-1002"}) })
}

// The daemon decodes its private issue events and wakes as it does their public forms.
// A private subject of another project returns no fact or error, even with an invalid payload.
func TestAPrivateSubjectDecodesAsItsPublicForm(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, public string
		data         []byte
	}{
		{"an issue event", "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t)},
		{"a wake", legionWakeSubject, envelopeJSON(t, "listener-wake-private", "envoy", `{"kind":"listener_ready","at":1}`)},
		{"a project update", projectUpdatedSubject("CAPTURE"), envelopeJSON(t, "project-private", "dispatch", `{"project":"CAPTURE","seq":6,"type":"project.updated","payload":{"key":"CAPTURE"}}`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, err := decodeMessage(row.public, "CAPTURE", capturedRepositories, nil, nil, row.data, nil)
			if err != nil || want.Fact == nil {
				t.Fatalf("decode the public form %s: %#v, %v; want a fact, so this row shows nothing", row.public, want.Fact, err)
			}
			got, err := decodeMessage(subjectforms.PrivateSubject("CAPTURE", row.public), "CAPTURE", capturedRepositories, nil, nil, row.data, nil)
			if err != nil {
				t.Fatalf("decode the private form: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the private form decodes %#v, want the public form's %#v", got, want)
			}
		})
	}
	t.Run("another project's private issue event", func(t *testing.T) {
		other := subjectforms.PrivateSubject("OTHER", "notifications.dispatch.issue.OTHER.OTHER-9.issue.updated")
		for _, data := range [][]byte{capturedIssueUpdatedEnvelope(t), []byte(`{`)} {
			got, err := decodeMessage(other, "CAPTURE", capturedRepositories, nil, nil, data, nil)
			if err != nil || !reflect.DeepEqual(got, decodedMessage{}) {
				t.Fatalf("decode of %s = %#v, %v; want no fact and no error", other, got, err)
			}
		}
	})
}
