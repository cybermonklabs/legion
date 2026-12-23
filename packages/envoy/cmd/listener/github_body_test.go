package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A listener started from its environment stores a pull request's body projection only with
// ENVOY_GITHUB_BODIES on.
func TestTheListenerPublishesBodiesOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	body := recordedDelivery(t, "pull_request-opened")
	for _, row := range []struct {
		name string
		env  []string
		on   bool
	}{
		{name: "unset"},
		{name: "on", env: []string{"ENVOY_GITHUB_BODIES=on"}, on: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			conn := testnats.Connect(t, uri)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			listener := startCILaneListener(t, uri, "github-bodies-"+row.name, true, ciLaneListenerEnv(row.env...)...)
			requireDelivered(t, listener, "pull_request", uuid.NewString(), body)
			var held [][]byte
			for _, msg := range streamMessages(t, js, bus.Stream) {
				if strings.HasPrefix(msg.Subject, contracts.GithubTopicPrefix) {
					held = append(held, msg.Data)
				}
			}
			if len(held) != 1 {
				t.Fatalf("%s holds %d messages on GitHub's lane, want the pull request's envelope", bus.Stream, len(held))
			}
			var stored contracts.Envelope
			if err := json.Unmarshal(held[0], &stored); err != nil {
				t.Fatalf("decode the stored envelope: %v", err)
			}
			if !row.on {
				if stored.GithubEvent != "" || stored.GithubBody != "" || stored.GithubBodyOmitted != nil {
					t.Fatalf("the stored envelope carries event %q, %d bytes of body and marker %v, want none", stored.GithubEvent, len(stored.GithubBody), stored.GithubBodyOmitted)
				}
				return
			}
			decode := func(envelope contracts.Envelope) githubbody.PullRequestEvent {
				t.Helper()
				body, err := githubbody.Of(envelope)
				if err != nil {
					t.Fatal(err)
				}
				event, err := githubbody.PullRequestOf(body)
				if err != nil {
					t.Fatal(err)
				}
				return event
			}
			original := stored
			original.GithubBody = string(body)
			if got, want := decode(stored), decode(original); !reflect.DeepEqual(got, want) {
				t.Errorf("stored pull request = %+v, want %+v", got, want)
			}
			var projected struct {
				Repository map[string]json.RawMessage
			}
			if err := json.Unmarshal([]byte(stored.GithubBody), &projected); err != nil {
				t.Fatal(err)
			}
			if projected.Repository["url"] != nil {
				t.Error("the stored projection retains repository.url")
			}
		})
	}
}
