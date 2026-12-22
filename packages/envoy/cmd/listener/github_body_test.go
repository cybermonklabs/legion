package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A listener started from its environment stores GitHub's body on a pull request's envelope only
// with ENVOY_GITHUB_BODIES on: the start reads the setting and hands it to the route.
func TestTheListenerPublishesBodiesOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	body := recordedDelivery(t, "pull_request-opened")
	for _, row := range []struct {
		name  string
		env   []string
		whole bool
	}{
		{name: "unset"},
		{name: "on", env: []string{"ENVOY_GITHUB_BODIES=on"}, whole: true},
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
			if row.whole && (stored.GithubEvent != "pull_request" || stored.GithubBody != string(body)) {
				t.Fatalf("the stored envelope carries event %q and %d bytes of body, want pull_request and the %d bytes posted", stored.GithubEvent, len(stored.GithubBody), len(body))
			}
			if !row.whole && (stored.GithubEvent != "" || stored.GithubBody != "" || stored.GithubBodyOmitted != nil) {
				t.Fatalf("the stored envelope carries event %q, %d bytes of body and marker %v, want none", stored.GithubEvent, len(stored.GithubBody), stored.GithubBodyOmitted)
			}
		})
	}
}
