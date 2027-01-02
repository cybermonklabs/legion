package access

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

func TestADeliveryIsReadByWhoReadsTheProjectsOfItsRole(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	const byNewbie, byServer, byUnclosed = "the agent of a person with no people row", "the server", "a person while no project is private"
	viewers := map[string]model.Viewer{
		byServer:   *model.ServerViewer,
		byUnclosed: {Person: alice, Open: true, Sees: []string{"OTHER", "PRIV", "PUB"}},
		byNewbie:   {Person: newbie, Session: "ses_newbie", Open: true, Sees: []string{"PUB"}, AnyPrivate: true},
	}
	for _, caller := range seededCallers() {
		switch caller.name {
		case byAlice, byBob, byCarol:
			viewers[caller.name] = caller.want
		}
	}
	if len(viewers) != 6 {
		t.Fatalf("the test reads as %d viewers, want 6", len(viewers))
	}
	everyone := passes(byAlice, byBob, byCarol, byNewbie, byServer, byUnclosed)
	for _, row := range []struct {
		name, target, session string
		read                  map[string]bool
	}{
		{"a role of a public project", "role:legion-pub-tester", "", passes(byAlice, byCarol, byNewbie, byServer, byUnclosed)},
		{"a role of a private project", "role:legion-priv-tester", "", passes(byBob, byCarol, byServer, byUnclosed)},
		{"a claim on a role in a private project", "role:PRIV.tester", "", passes(byBob, byCarol, byServer, byUnclosed)},
		{"a worker of one project on an issue of another", "role:legion-priv-pub-3-tester", "", passes(byCarol, byServer, byUnclosed)},
		{"a role of a project that nobody made", "role:legion-nosuch-tester", "", passes(byServer, byUnclosed)},
		{"a role of no project", "role:reviewer", "", everyone},
		{"a role of a private project, held by the reader", "role:legion-priv-tester", "ses_newbie", passes(byBob, byCarol, byNewbie, byServer, byUnclosed)},
		{"a role of a private project, held by another agent", "role:legion-priv-tester", "ses_other", passes(byBob, byCarol, byServer, byUnclosed)},
		{"an agent", "session:ses_other", "ses_other", everyone},
	} {
		for name, viewer := range viewers {
			var sql bool
			if err := database.Pool.QueryRow(ctx, "select "+DeliveryClause("$2::text", "$3::text", "$1"), VisibilityArgument(viewer), row.target, row.session).Scan(&sql); err != nil {
				t.Fatalf("%s for %s: %v", row.name, name, err)
			}
			if in := ReadsDelivery(viewer, row.target, row.session); in != row.read[name] || sql != row.read[name] {
				t.Errorf("a delivery to %s (%s) that reached %q: %s reads it %t in Go and %t in SQL, want %t", row.name, row.target, row.session, name, in, sql, row.read[name])
			}
		}
	}
}

func TestADeliveryKeptForARoleReadsAsOneThatWaits(t *testing.T) {
	t.Parallel()
	ran := model.SessionAnswerCommandRan
	told, when := "told", time.Date(2027, time.January, 1, 1, 0, 0, 0, time.UTC)
	writer := &model.Actor{Kind: "user", ID: "writer@example.com"}
	members := func(name string, delivery any) map[string]json.RawMessage {
		t.Helper()
		encoded, err := json.Marshal(delivery)
		if err != nil {
			t.Fatalf("encode %s: %v", name, err)
		}
		var decoded map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
		return decoded
	}
	for _, row := range []struct {
		name, none      string
		became, waiting any
	}{
		{
			"a mention", `null`,
			model.CommentDelivery{
				CommentID: "c1", Target: "role:legion-priv-tester", Attempt: 2, Delivery: "steer", SessionID: &told, EnvelopeID: &told, Duplicate: true,
				State: model.DeliveryStateSent, Error: &told, ResolveError: &told, ReplyID: &told, CreatedAt: when, RequestedBy: writer, AcceptedAt: &when, AcceptedAs: &told,
				WithdrawnAt: &when, Urgency: &told, ConnectedOnly: true, CommandOutcome: &ran, QueuesUnknownSession: true, FirstTriedAt: &when, StoppedAt: &when,
				WriteReceipt: &told, WriteReceiptAt: &when,
			},
			model.CommentDelivery{CommentID: "c1", Target: "role:legion-priv-tester", Attempt: 2, Delivery: "steer", State: model.DeliveryStateQueued, CreatedAt: when, RequestedBy: writer},
		},
		{
			"a message", `""`,
			model.MessageDelivery{
				MessageID: "m1", Attempt: 2, Delivery: "steer", SessionID: told, EnvelopeID: &told, Duplicate: true, State: model.DeliveryStateSent, Error: &told,
				ReplyID: &told, CreatedAt: when, RequestedBy: writer, AcceptedAt: &when, AcceptedAs: &told, WithdrawnAt: &when, FirstTriedAt: &when, StoppedAt: &when,
			},
			model.MessageDelivery{MessageID: "m1", Attempt: 2, Delivery: "steer", State: model.DeliveryStateQueued, CreatedAt: when, RequestedBy: writer},
		},
	} {
		for index, value := 0, reflect.ValueOf(row.became); index < value.NumField(); index++ {
			if value.Field(index).IsZero() {
				t.Errorf("%s fills no %s, so the test doesn't say what becomes of it", row.name, value.Type().Field(index).Name)
			}
		}
		kept := members(row.name, row.became)
		frameprojects.KeptForRole(kept, row.none)
		if want := members(row.name, row.waiting); !reflect.DeepEqual(kept, want) {
			t.Errorf("%s reads %s, want %s", row.name, kept, want)
		}
	}
}
