package main

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/session"
)

func TestDeliveryModeDiagnosticPreparesOnlyItsTitle(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, title, shown string
	}{
		{"ordinary", "planner alpha beta", "planner alpha beta"},
		{"lf", "planner alpha\nbeta", "planner alpha\nbeta"},
		{"crlf", "planner alpha\r\nbeta", "planner alpha\r\nbeta"},
		{"literal backslash r", `planner alpha\rbeta`, `planner alpha\rbeta`},
		{"leading", "\rplanner alpha beta", "\nplanner alpha beta"},
		{"interior", "planner alpha\rbeta", "planner alpha\nbeta"},
		{"trailing", "planner alpha beta\r", "planner alpha beta\n"},
		{"mixed", "planner alpha\r\nbeta\rgamma", "planner alpha\r\nbeta\ngamma"},
	} {
		t.Run(form.name, func(t *testing.T) {
			const id = "session-mode-target"
			live := session.SessionEntry{Title: form.title, Capabilities: []string{"btw"}}
			known := session.KnownSession{Title: form.title, Capabilities: []string{"btw"}}
			for _, reader := range []struct {
				name string
				read func(string) forwardVerdict
			}{
				{"live", func(payload string) forwardVerdict { return deliveryModeVerdict(id, live, payload) }},
				{"known", func(payload string) forwardVerdict { return stoppedDeliveryModeVerdict(id, known, payload) }},
			} {
				t.Run(reader.name, func(t *testing.T) {
					for _, branch := range []struct {
						name, payload, mode, words string
						kind                       forwardVerdictKind
					}{
						{"unreadable", `{"delivery":{"mode":false}}`, "", "sent a delivery mode that cannot be read unambiguously", forwardModeUnreadable},
						{"unadvertised", `{"delivery":{"mode":"steer"}}`, "steer", "does not advertise steer", forwardModeUnadvertised},
					} {
						t.Run(branch.name, func(t *testing.T) {
							got := reader.read(branch.payload)
							if got.kind != branch.kind || got.mode != branch.mode {
								t.Fatal("title preparation changed the delivery verdict or mode")
							}
							if got.refusal != fmt.Sprintf("session %s (%s) %s", id, form.shown, branch.words) {
								t.Fatal("native refusal did not prepare only its title component")
							}
						})
					}
					if got := reader.read(`{"delivery":{"mode":"btw"}}`); got.kind != forwardAllowed || got.refusal != "" {
						t.Fatal("title preparation changed a supported delivery")
					}
				})
			}
			if live.Title != form.title || known.Title != form.title {
				t.Fatal("diagnostic preparation changed the live or known-session record")
			}
		})
	}
}
