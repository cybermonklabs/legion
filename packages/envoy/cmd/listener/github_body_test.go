package main

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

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
			held := map[string][]byte{}
			var subjects []string
			for _, msg := range streamMessages(t, js, bus.Stream) {
				if strings.HasPrefix(msg.Subject, contracts.GithubTopicPrefix) {
					held[msg.Subject] = msg.Data
					subjects = append(subjects, msg.Subject)
				}
			}
			const own, copied = "notifications.github.scrubbed-login-1.Hello-World.pr.2", "notifications.github.scrubbed-login-1.Hello-World.body"
			want := []string{own}
			if row.on {
				want = append(want, copied)
			}
			if !slices.Equal(subjects, want) {
				t.Fatalf("%s holds GitHub's lane messages on %q, want %q", bus.Stream, subjects, want)
			}
			var stored contracts.Envelope
			if err := json.Unmarshal(held[own], &stored); err != nil {
				t.Fatalf("decode the stored envelope: %v", err)
			}
			if !row.on {
				if stored.GithubEvent != "" || stored.GithubBody != "" || stored.GithubBodyOmitted != nil {
					t.Fatalf("the stored envelope carries event %q, %d bytes of body and marker %v, want none", stored.GithubEvent, len(stored.GithubBody), stored.GithubBodyOmitted)
				}
				return
			}
			var bodyCopy contracts.Envelope
			if err := json.Unmarshal(held[copied], &bodyCopy); err != nil {
				t.Fatalf("decode the stored body copy: %v", err)
			}
			bodyCopy.Topic = stored.Topic
			if !reflect.DeepEqual(bodyCopy, stored) {
				t.Errorf("the body copy differs from the pull request's envelope beyond its subject:\n copy %+v\n own  %+v", bodyCopy, stored)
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
