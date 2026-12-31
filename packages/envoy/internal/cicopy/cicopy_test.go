package cicopy

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheEventBehindAReference(t *testing.T) {
	t.Parallel()
	const (
		body    = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"run_attempt":1}}`
		subject = "notifications.github.acme.widgets.ci.workflow_job.completed"
		lane    = "envoy.ci.copies.acme.widgets.workflow_job.completed"
	)
	referred := time.UnixMilli(1798387190000)
	reference := contracts.GitHubCIReceipt{Repository: contracts.GitHubCIReceiptRepository{FullName: "Acme/Widgets"}, DeliveryGUID: "delivery-1", RawSequence: 9}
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
		{name: "no text", at: func(v *bus.StreamValue) { v.Data = nil }},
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
			got, is := Event(reference, subject, referred, stored)
			require.Equal(t, row.is, is)
			if row.is {
				require.Equal(t, body, got.Payload)
				require.Equal(t, "event-1", got.EventID)
			}
		})
	}
	_, is := Event(reference, "notifications.github.acme.widgets.push", referred, bus.StreamValue{})
	require.False(t, is, "a subject without a lane of CI events has no event")
}

func TestTheRepositoryOfAPayload(t *testing.T) {
	t.Parallel()
	for payload, want := range map[string]string{
		`{"repository":{"full_name":"acme/widgets"}}`:                     "acme/widgets",
		`{"repository":{"owner":{"login":"acme"},"name":"widgets"}}`:      "acme/widgets",
		`{"repository":"acme/widgets","body_omitted":"it was too large"}`: "acme/widgets",
		`{"repository":{"name":"widgets"}}`:                               "",
		`{"action":"completed"}`:                                          "",
	} {
		got, named, err := Repository([]byte(payload))
		require.NoError(t, err, payload)
		require.Equal(t, want, got, payload)
		require.Equal(t, want != "", named, payload)
	}
	_, named, err := Repository([]byte(`{"repository":"acme/widgets"}`))
	require.NoError(t, err)
	require.False(t, named, "a name alone is no marker of a body that was left out")
}
