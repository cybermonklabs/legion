package access

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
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

func TestWhatBecameOfAMessageIsReadByThoseWhoseOwnTheAgentIs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_owners (session_id, login, first_at) values
			('ses_bobs', 'bob@other.example', now()),
			('ses_left', 'bob@other.example', now() - interval '1 hour'), ('ses_left', 'carol@example.com', now());
		insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Hidden', 'olga@example.com', 'private');
		insert into agent_sessions (id, person, target_project_keys) values
			('ses_named', 'bob@other.example', '{}'), ('ses_working', 'carol@example.com', '{PRIV}'), ('ses_in_hidden', 'carol@example.com', '{PRIV,HIDDEN}');
		insert into session_projects_filled default values
	`); err != nil {
		t.Fatalf("seed the agents: %v", err)
	}
	const limited, limitedsAgent, full, server = "a limited member", "an agent of theirs", "a full member", "the server"
	viewers := map[string]model.Viewer{
		limited:       {Person: bob, Restricted: true, Sees: []string{"PRIV", "OTHER"}, AnyPrivate: true},
		limitedsAgent: {Person: bob, Session: "ses_running", Restricted: true, Sees: []string{"PRIV", "OTHER"}, AnyPrivate: true},
		full:          {Person: carol, Open: true, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true},
		server:        *model.ServerViewer,
	}
	everyone := passes(limited, limitedsAgent, full, server)
	for _, row := range []struct {
		name, target, session, state string
		read                         map[string]bool
	}{
		{"a message that failed for an agent that the limited member signed in", "session:ses_bobs", "", "failed", everyone},
		{"a message that reached one that a full member signed in since", "session:ses_left", "", "sent", passes(full, server)},
		{"a message that failed for one that the limited member only named", "session:ses_named", "", "failed", passes(full, server)},
		{"a message that failed for an id that nobody has", "session:ses_nobody", "", "failed", passes(full, server)},
		{"a message that failed for the agent that reads", "session:ses_running", "", "failed", passes(limitedsAgent, full, server)},
		{"a message that reached an agent of their project", "session:ses_working", "", "sent", everyone},
		{"a message that an agent of their project accepted", "session:ses_working", "", "", everyone},
		{"a message that waits for an agent of their project", "session:ses_working", "", "queued", passes(full, server)},
		{"a message that failed for an agent of their project", "session:ses_working", "", "failed", passes(full, server)},
		{"a message that reached an agent with a login for a hidden project too", "session:ses_in_hidden", "", "sent", passes(full, server)},
		{"a message that failed for a role", "role:legion-priv-tester", "", "failed", everyone},
		{"a message that failed, and nothing tells for whom", "", "", "failed", passes(full, server)},
		{"a message that reached an agent of their project, and nothing tells whom it was for", "", "ses_working", "sent", passes(full, server)},
		{"a message that reached the agent that reads, and nothing tells whom it was for", "", "ses_running", "sent", passes(limitedsAgent, full, server)},
		{"a mention of an id that nobody has", "session:ses_nobody", "", "failed", everyone},
	} {
		message := strings.HasPrefix(row.name, "a message ")
		for name, viewer := range viewers {
			agents, err := ReadAddressedAgents(ctx, database.Pool, []string{strings.TrimPrefix(row.target, "session:")}, viewer)
			if err != nil {
				t.Fatalf("%s for %s: %v", row.name, name, err)
			}
			var sql bool
			if err := database.Pool.QueryRow(ctx, "select "+ReceiptClause("$2::boolean", "$3::text", "$4::text", "$5::text", "$1"), VisibilityArgument(viewer), message, row.target, row.session, row.state).Scan(&sql); err != nil {
				t.Fatalf("%s for %s: %v", row.name, name, err)
			}
			reads := ReadsDelivery(viewer, row.target, row.session)
			if message {
				reads = ReadsMessageDelivery(viewer, row.target, row.session, row.state, agents)
			}
			if reads != row.read[name] || sql != row.read[name] {
				t.Errorf("%s: %s reads what became of it %t in Go and %t in SQL, want %t", row.name, name, reads, sql, row.read[name])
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
