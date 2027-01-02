package cicopy

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ghrename"
)

func TestWhatAReferenceIs(t *testing.T) {
	t.Parallel()
	const (
		present = "notifications.github.acme.widgets.ci.workflow_job.completed"
		former  = "notifications.github.acme.old-widgets.ci.workflow_job.completed"
		renamed = "acme/old-widgets=acme/widgets"
	)
	for _, row := range []struct {
		name       string
		renames    string
		repository string
		topic      string
		change     func(*contracts.Envelope)
		found      Finding
		subject    string
		present    string
	}{
		{name: "under the present name", repository: "acme/widgets", topic: present, found: Good, subject: present, present: present},
		{name: "under the present name of a repository that had another", renames: renamed, repository: "acme/widgets", topic: present, found: Good, subject: present, present: present},
		{name: "copied to the former name", renames: renamed, repository: "acme/widgets", topic: former, found: Good, subject: present, present: present},
		{name: "from before the new name", renames: renamed, repository: "acme/old-widgets", topic: former, found: Good, subject: former, present: present},
		{name: "from before a new name that the settings lack", repository: "acme/old-widgets", topic: former, found: Good, subject: former, present: former},
		{name: "copied to a former name that the settings lack", repository: "acme/widgets", topic: former, found: FormerUnknown},
		{name: "copied to a former name that the settings give another repository", renames: "acme/old-widgets=acme/gadgets", repository: "acme/widgets", topic: former, found: FormerUnknown},
		{name: "a text that names another topic", repository: "acme/widgets", topic: present, change: func(e *contracts.Envelope) { e.Topic = former }, found: Broken},
		{name: "the key of another delivery", repository: "acme/widgets", topic: present, change: func(e *contracts.Envelope) { e.DedupeKey = "github-ci.delivery-2" }, found: Broken},
		{name: "no receipt", repository: "acme/widgets", topic: present, change: func(e *contracts.Envelope) { e.Payload = "hello" }, found: Broken},
		{name: "a text that is not the listener's", repository: "acme/widgets", topic: present, change: func(e *contracts.Envelope) { e.Source = "github" }, found: None},
		{name: "an event of another kind", repository: "acme/widgets", topic: "notifications.github.acme.widgets.push", found: None},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			renames, err := ghrename.Parse(row.renames)
			require.NoError(t, err)
			body := `{"action":"completed","repository":{"full_name":"` + row.repository + `"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
			input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "delivery-1", EventID: "event-1", TraceID: "trace-1"}
			require.NoError(t, json.Unmarshal([]byte(body), &input.Body))
			event, is := contracts.GithubCICopy(input, []byte(body))
			require.True(t, is)
			receipt, err := contracts.GitHubCIReceiptForCopy(input, 9, 1)
			require.NoError(t, err)
			event.Topic = row.topic
			reference, err := contracts.GitHubCICopyReference(event, receipt, 0)
			require.NoError(t, err)
			if row.change != nil {
				row.change(&reference)
			}
			data, err := json.Marshal(reference)
			require.NoError(t, err)

			got, found := ReferenceIn(renames, row.topic, data)
			require.Equal(t, row.found, found)
			require.Equal(t, row.subject, got.Subject)
			require.Equal(t, row.present, got.Present)
			if row.found == Good {
				require.Equal(t, "event-1", got.Envelope.EventID)
				require.Equal(t, row.subject, got.Envelope.Topic)
				require.Equal(t, "delivery-1", got.DeliveryGUID)
				require.Equal(t, uint64(9), got.RawSequence)
			}
		})
	}
	_, found := ReferenceIn(ghrename.Renames{}, present, []byte("hello"))
	require.Equal(t, None, found, "a text that is no envelope")

	event := contracts.Envelope{EventID: "event-1", Source: "envoy", Topic: present}
	data, err := json.Marshal(event)
	require.NoError(t, err)
	_, found = ReferenceIn(ghrename.Renames{}, present, anotherKey(data))
	require.Equal(t, Broken, found, "a source whose key is in another case")
}

func anotherKey(envelope []byte) []byte {
	return append(bytes.TrimSuffix(envelope, []byte("}")), `,"Source":"agent"}`...)
}

func TestTheEventBehindAReference(t *testing.T) {
	t.Parallel()
	const (
		body    = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"run_attempt":1}}`
		subject = "notifications.github.acme.widgets.ci.workflow_job.completed"
		lane    = "envoy.ci.copies.acme.widgets.workflow_job.completed"
	)
	referred := time.UnixMilli(1798387190000)
	reference := Reference{
		GitHubCIReceipt: contracts.GitHubCIReceipt{Repository: contracts.GitHubCIReceiptRepository{FullName: "Acme/Widgets"}, DeliveryGUID: "delivery-1", RawSequence: 9},
		Subject:         subject,
	}
	for _, row := range []struct {
		name  string
		event func(*contracts.Envelope)
		at    func(*bus.StreamValue)
		is    bool
	}{
		{name: "the one that it names", is: true},
		{name: "stored after the reference", at: func(v *bus.StreamValue) { v.StoredAt = referred.Add(time.Nanosecond) }},
		{name: "another number", at: func(v *bus.StreamValue) { v.Seq = 10 }},
		{name: "the lane of another repository", at: func(v *bus.StreamValue) { v.Subject = "envoy.ci.copies.acme.gadgets.workflow_job.completed" }},
		{name: "a text that names another lane", event: func(e *contracts.Envelope) { e.Topic = "envoy.ci.copies.acme.gadgets.workflow_job.completed" }},
		{name: "another delivery", event: func(e *contracts.Envelope) { e.SourceEventID = "delivery-2" }},
		{name: "the key of another delivery", event: func(e *contracts.Envelope) { e.DedupeKey = "github-ci.delivery-2" }},
		{name: "a source that is not GitHub", event: func(e *contracts.Envelope) { e.Source = "agent" }},
		{name: "a body of another repository", event: func(e *contracts.Envelope) { e.Payload = `{"repository":{"full_name":"acme/gadgets"}}` }},
		{name: "a body without a repository", event: func(e *contracts.Envelope) { e.Payload = `{}` }},
		{name: "a repository without an owner", event: func(e *contracts.Envelope) { e.Payload = `{"repository":{"name":"widgets"}}` }},
		{name: "a bare name in place of the repository", event: func(e *contracts.Envelope) { e.Payload = `{"repository":"acme/widgets"}` }},
		{name: "the marker of a body that was left out", event: func(e *contracts.Envelope) {
			e.Payload = `{"repository":"acme/widgets","body_omitted":"too_large"}`
		}, is: true},
		{name: "no text", at: func(v *bus.StreamValue) { v.Data = nil }},
		{name: "a source whose key is in another case", at: func(v *bus.StreamValue) { v.Data = anotherKey(v.Data) }, is: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			event := contracts.Envelope{EventID: "event-1", Source: "github", SourceEventID: "delivery-1", Topic: lane, DedupeKey: "github-ci.delivery-1", Payload: body}
			if row.event != nil {
				row.event(&event)
			}
			data, err := json.Marshal(event)
			require.NoError(t, err)
			stored := bus.StreamValue{Subject: lane, Seq: 9, Data: data, StoredAt: referred}
			if row.at != nil {
				row.at(&stored)
			}
			got, is := reference.Event(referred, stored)
			require.Equal(t, row.is, is)
			if row.is {
				require.Equal(t, event.Payload, got.Payload)
				require.Equal(t, "event-1", got.EventID)
			}
		})
	}
	push := Reference{Subject: "notifications.github.acme.widgets.push"}
	_, is := push.Event(referred, bus.StreamValue{})
	require.False(t, is, "a subject without a lane of CI events has no event")
}
