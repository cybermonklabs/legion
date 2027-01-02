package cievents

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/contracts/contractstest"
)

// A replay's copy token is a status's state, and every other event's action: the last token of the
// subject the listener's copy of that delivery publishes on (contracts.GithubCICopySubject).
func TestACopyTokenIsAStatussStateAndAnotherEventsAction(t *testing.T) {
	t.Parallel()
	for event, body := range map[string]string{
		"check_run": `{"action":"completed","state":"ignored"}`,
		"status":    `{"action":"ignored","state":"failure"}`,
	} {
		want := map[string]string{"check_run": "completed", "status": "failure"}[event]
		if got := copyToken(event, []byte(body)); got != want {
			t.Errorf("copyToken(%q, %s) = %q, want %q", event, body, got, want)
		}
	}
}

// A replay message is decoded as the delivery it stands for, on that delivery's copy subject: its
// kind's event and the original body's action, or a status's state. Mutant: the CI lane's subject
// kept (notifications.ci.<owner>.<repo>.<kind>; fails).
func TestAReplayStandsForItsDeliveryOnTheDeliverysCopySubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ kind, body, want string }{
		{contracts.GithubCheckRun, `{"action":"completed","check_run":{"id":7}}`, "notifications.github.octo-org.octo-repo.ci.check_run.completed"},
		{contracts.GithubStatusKind, `{"state":"success","sha":"abc"}`, "notifications.github.octo-org.octo-repo.ci.status.success"},
	} {
		item := contractstest.Replay{
			Kind: row.kind, Repo: "octo-org/octo-repo", Delivery: "delivery-replayed",
			Of:   contracts.ReplayOf{PublishedAt: time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC), StreamEpoch: applyEpoch, StreamSeq: 9},
			Body: json.RawMessage(row.body),
		}.Envelope()
		msg, err := Decode(envelopeRaw(t, item, applyEpoch, 20))
		if err != nil || !msg.Replayed || msg.Kind != row.kind || msg.ID != "delivery-replayed" || msg.Envelope.Topic != row.want {
			t.Errorf("the replay of a %s = kind %q, id %q, replayed %t, topic %q, %v; want the delivery on %s",
				row.kind, msg.Kind, msg.ID, msg.Replayed, msg.Envelope.Topic, err, row.want)
		}
		if msg.Envelope.DedupeKey != "github-ci.delivery-replayed" {
			t.Errorf("replay dedupe key = %q, want the GitHub CI copy key", msg.Envelope.DedupeKey)
		}
	}
}
