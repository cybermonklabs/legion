package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestListenerSessionUseCommitsBeforeAcknowledgementAndAuthorizationIsNotUse(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "FIRST", "SECOND")
	ctx := context.Background()
	first := listenerwire.SessionCredential{Person: "alice", Projects: []string{"FIRST"}, Broker: true, HeldTo: "FIRST"}
	authorize := func(context.Context, store.Queryer, model.Actor, contracts.Envelope) (bool, error) { return true, nil }
	request := envoybus.SessionAccessRequest{Session: "listener-only-user", Credential: &first}
	answer, err := listenerSessionAccess(ctx, database, authorize, request)
	if err != nil || !answer.Allowed {
		t.Fatalf("report answer %+v, %v", answer, err)
	}
	wantSessionUse(t, database, request.Session, "FIRST", "broker", "alice", "FIRST")
	second := listenerwire.SessionCredential{Person: "bob", Projects: []string{"SECOND"}, Broker: true, HeldTo: "SECOND"}
	request.Credential = &second
	request.Item = &contracts.Envelope{Source: "dispatch"}
	answer, err = listenerSessionAccess(ctx, database, authorize, request)
	if err != nil || !answer.Allowed {
		t.Fatalf("authorization answer %+v, %v", answer, err)
	}
	wantSessionUse(t, database, request.Session, "FIRST", "broker", "alice", "FIRST")
	request.Item = nil
	answer, err = listenerSessionAccess(ctx, database, authorize, request)
	if err != nil || !answer.Allowed {
		t.Fatalf("second report answer %+v, %v", answer, err)
	}
	wantSessionUse(t, database, request.Session, "FIRST", "broker", "", "FIRST", "SECOND")
}

func TestPrivacyAnswerIncludesClosingPrivateAndRestrictedMembership(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "STATUS")
	for _, step := range []struct {
		name      string
		statement string
		public    bool
	}{
		{"public", "", true},
		{"first preparation", `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('STATUS', 1, 'preparing', 'alice', now())`, false},
		{"cancelled latest preparation", `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('STATUS', 2, 'cancelled', 'alice', now())`, true},
		{"committed latest preparation", `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('STATUS', 3, 'committed', 'alice', now())`, false},
		{"retired preparation", `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('STATUS', 4, 'cancelled', 'alice', now())`, true},
		{"private project", `update projects set visibility = 'private' where key = 'STATUS'`, false},
		{"restricted member in otherwise public deployment", `update projects set visibility = 'public' where key = 'STATUS'; insert into people(email, member_kind) values ('status@example.com', 'restricted')`, false},
		{"full membership restored", `update people set member_kind = 'full' where email = 'status@example.com'`, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			if step.statement != "" {
				if _, err := database.Pool.Exec(t.Context(), step.statement); err != nil {
					t.Fatal(err)
				}
			}
			required, err := privacyanswer.Required(t.Context(), database.Pool)
			if err != nil || !required != step.public {
				t.Fatalf("restriction required=%t, %v; public=%t, want %t", required, err, !required, step.public)
			}
		})
	}
}

func TestAListenerItemIsProjectedForTheReceiverItsContextHolds(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	summarized := func(_ contracts.Envelope, _, projected model.Event) (string, error) {
		if projected.IssueKey == nil {
			return "no issue", nil
		}
		return *projected.IssueKey, nil
	}
	const (
		references = `{"type":"issue.updated","issue_key":"OPEN-1","project":"OPEN","actor":{"kind":"user","id":"alice"},"quiet":false,` +
			`"payload":{"key":"OPEN-1","references_changed":[{"kind":"issue","id":"OPEN-1"},{"kind":"issue","id":"VAULT-1"}]}}`
		record = `{"type":"step.recorded","issue_key":"VAULT-1","project":"VAULT","actor":{"kind":"user","id":"alice"},"quiet":false,` +
			`"payload":{"issue":"VAULT-1","role":"implementer"}}`
		message = `{"event":{"type":"message.created","issue_key":"OPEN-1","project":"","actor":{"kind":"user","id":"alice"},` +
			`"payload":{"id":"m1","body":"Read this","references_changed":[{"kind":"issue","id":"VAULT-1"}]}},"delivery":{"attempt":1,"mode":"steer"}}`
	)
	outside := model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"OPEN"}}
	inside := model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"OPEN", "VAULT"}}
	for _, row := range []struct {
		name, payload, want, summary string
		viewer                       model.Viewer
	}{
		{"a hidden reference", references, strings.Replace(references, `,{"kind":"issue","id":"VAULT-1"}`, "", 1), "OPEN-1", outside},
		{"a readable reference", references, "", "", inside},
		{"a reader of every row", references, "", "", everyProjectViewer},
		{"a hidden issue's record", record, strings.NewReplacer(`"issue_key":"VAULT-1","project":"VAULT"`, `"issue_key":null,"project":""`, `"issue":"VAULT-1",`, "").Replace(record), "no issue", outside},
		{"a readable issue's record", record, "", "", inside},
		{"a hidden reference of a targeted message", message, strings.Replace(message, `,"references_changed":[{"kind":"issue","id":"VAULT-1"}]`, "", 1), "OPEN-1", outside},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := contracts.Envelope{Source: "dispatch", EventID: "dispatch-1", Payload: row.payload}
			projection, err := served.projectListenerItem(served.requestContext(withHeldViewer(t.Context(), row.viewer)), item, summarized)
			if err != nil || projection.summary != row.summary {
				t.Fatalf("the projection answers the summary %q, %v; want %q", projection.summary, err, row.summary)
			}
			if row.want == "" {
				if projection.payload != "" {
					t.Fatalf("an unchanged item answers the payload %s, want none", projection.payload)
				}
				return
			}
			if _, same, err := encodeUnlessSame(json.RawMessage(row.want), json.RawMessage(projection.payload)); err != nil || !same {
				t.Fatalf("the projection answers %s (%v), want %s", projection.payload, err, row.want)
			}
		})
	}
	t.Run("no receiver in the context", func(t *testing.T) {
		item := contracts.Envelope{Source: "dispatch", EventID: "dispatch-1", Payload: references}
		if projection, err := served.projectListenerItem(served.requestContext(t.Context()), item, summarized); !errors.Is(err, errNoRequestViewer) || projection != (listenerItemProjection{}) {
			t.Errorf("a projection for nobody answers %+v, %v; want %v", projection, err, errNoRequestViewer)
		}
	})
	t.Run("no event to project", func(t *testing.T) {
		for _, unreadable := range []string{"", "[]", `{"key":"OPEN-1"}`, `{"delivery":{"attempt":1,"mode":"steer"}}`} {
			item := contracts.Envelope{Source: "dispatch", EventID: "dispatch-1", Payload: unreadable}
			if projection, err := served.projectListenerItem(served.requestContext(withHeldViewer(t.Context(), outside)), item, summarized); err == nil || projection != (listenerItemProjection{}) {
				t.Errorf("the payload %q answers %+v, %v; want an error", unreadable, projection, err)
			}
		}
	})
	for _, row := range []struct {
		name, kind, members, inReplyTo string
		viewer                         model.Viewer
		omitted                        bool
	}{
		{"a message whose payload names its parent", "message.created", `"in_reply_to":"parent"`, "parent", outside, false},
		{"a message whose payload lost its parent", "message.created", `"in_reply_to":null`, "parent", outside, true},
		{"a comment whose payload names its question", "comment.created", `"reply_to":"root","ask_id":"question"`, "question", outside, false},
		{"a comment whose payload lost its question", "comment.created", `"reply_to":"root","ask_id":null`, "question", outside, true},
		{"a comment whose payload lost its root", "comment.created", `"reply_to":null`, "root", outside, true},
		{"a message that replies to nothing", "message.created", `"in_reply_to":null`, "", outside, false},
		{"a reader of every row", "message.created", `"in_reply_to":null`, "parent", everyProjectViewer, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := contracts.Envelope{Source: "dispatch", EventID: "dispatch-1", InReplyTo: row.inReplyTo,
				Payload: `{"type":"` + row.kind + `","issue_key":"OPEN-1","project":"OPEN","actor":{"kind":"user","id":"alice"},"payload":{"id":"own","body":"Yes",` + row.members + `}}`}
			projection, err := served.projectListenerItem(served.requestContext(withHeldViewer(t.Context(), row.viewer)), item, summarized)
			if err != nil || projection != (listenerItemProjection{omitInReplyTo: row.omitted}) {
				t.Errorf("the projection answers %+v, %v; want the payload as it is and in_reply_to omitted %t", projection, err, row.omitted)
			}
		})
	}
}

func listenerExpiryService(t *testing.T, system, requests *store.Store) (*bus.DispatchSessionAccess, *bus.DispatchSessionAccess) {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(testnats.SeedOnly("")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	service, err := envoybus.ConnectSessionAccess("expiry-authorization", []string{uri}, testnats.SeedOnly(""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	policy := withRecipientAccess(outbox.Deps{})
	stop, err := ServeListenerSessionAccess(t.Context(), service, system, requests, policy.RecipientMayReadEnvelope, outbox.ProjectedSummary)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	testwait.Eventually(t, "Dispatch's session-access subscription", func() bool {
		return len(testnats.Subscriptions(t, client.Connection(), bus.DispatchSessionAccessSubject)) != 0
	})
	return bus.NewDispatchSessionAccess(client), bus.NewEdgeDispatchSessionAccess(client, "expiry-edge")
}

func TestListenerExpiryAuthorizationUsesStoredRowsWithoutProjection(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	system := storetest.SecondProcess(t, database)
	cluster, edge := listenerExpiryService(t, system, served.deps.Store)
	ctx := t.Context()
	seedSessionProjects(t, database, "OPEN", "VAULT")
	storetest.CompleteSessionHistory(t, database)
	seedExec(t, database, "expiry recipients and issues", `
		update projects set visibility = 'private' where key = 'VAULT';
		insert into project_access(project_key, principal_kind, principal, added_by)
			values ('VAULT', 'person', 'alice', '{"kind":"user","id":"alice"}');
		insert into people(email, member_kind) values ('party@example.com', 'restricted'), ('stranger@example.com', 'restricted');
		insert into issues(key, project_key, number, title, created_by, rank) values
			('OPEN-1', 'OPEN', 1, 'Open issue', '{"kind":"user","id":"alice"}', 'U'),
			('VAULT-1', 'VAULT', 1, 'Hidden issue', '{"kind":"user","id":"alice"}', 'U');
		insert into agent_sessions(id, person, target_project_keys) values ('expiry-receiver', 'party@example.com', array['OPEN'])
	`)
	readUse := func() string {
		t.Helper()
		var row string
		if err := database.Pool.QueryRow(ctx, `select to_jsonb(held)::text || xmin from agent_sessions held where id = 'expiry-receiver'`).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	beforeUse := readUse()
	var eventID int64
	if err := database.Pool.QueryRow(ctx, `
		insert into events(issue_key, seq, type, actor, payload, notify)
		values ('VAULT-1', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{"key":"VAULT-1"}', false)
		returning id
	`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	var messageID string
	if err := database.Pool.QueryRow(ctx, `
		insert into messages(author, body, target)
		values ('{"kind":"user","id":"party@example.com"}', 'Party-only message', 'session:expiry-receiver')
		returning id::text
	`).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	var partyEventID int64
	if err := database.Pool.QueryRow(ctx, `
		insert into events(seq, type, actor, payload, notify)
		values (1, 'message.created', '{"kind":"user","id":"party@example.com"}', jsonb_build_object('id', $1::text, 'body', 'Party-only message'), false)
		returning id
	`, messageID).Scan(&partyEventID); err != nil {
		t.Fatal(err)
	}
	inside := listenerwire.SessionCredential{Person: "alice", Projects: []string{"OPEN", "VAULT"}, Broker: true}
	outside := listenerwire.SessionCredential{Person: "bob", Projects: []string{"OPEN", "VAULT"}, Broker: true}
	party := listenerwire.SessionCredential{Person: "party@example.com", Broker: true}
	stranger := listenerwire.SessionCredential{Person: "stranger@example.com", Broker: true}
	issue := contracts.Envelope{Source: "dispatch", Topic: contracts.DispatchIssueSubject("VAULT", "VAULT-1", "issue.updated")}
	event := contracts.Envelope{Source: "dispatch", EventID: fmt.Sprintf("dispatch-%d", eventID), SourceEventID: fmt.Sprint(eventID),
		Topic: contracts.DispatchIssueSubject("VAULT", "VAULT-1", "issue.updated")}
	partyEvent := contracts.Envelope{Source: "dispatch", EventID: fmt.Sprintf("dispatch-%d", partyEventID), SourceEventID: fmt.Sprint(partyEventID)}
	post := contracts.Envelope{Source: "dispatch", EventID: "targeted-message",
		SourceEventID: bus.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: messageID})}
	check := func(t *testing.T, client *bus.DispatchSessionAccess, credential *listenerwire.SessionCredential, item contracts.Envelope, want bool) {
		t.Helper()
		answer, err := client.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "expiry-receiver", Credential: credential, Item: &item})
		if err != nil || answer != (bus.DispatchSessionAccessAnswer{Allowed: want}) {
			t.Fatalf("authorization-only item %+v answered %+v (%v), want allowed=%t and no content or use acknowledgement", item, answer, err, want)
		}
	}
	for _, row := range []struct {
		name       string
		credential *listenerwire.SessionCredential
		item       contracts.Envelope
		want       bool
	}{
		{"readable issue", &inside, issue, true},
		{"hidden issue", &outside, issue, false},
		{"readable numeric event", &inside, event, true},
		{"hidden numeric event", &outside, event, false},
		{"party's numeric event", &party, partyEvent, true},
		{"nonparty's numeric event", &stranger, partyEvent, false},
		{"party's targeted post", &party, post, true},
		{"nonparty's targeted post", &stranger, post, false},
		{"unknown receiving credential", nil, issue, false},
	} {
		t.Run(row.name, func(t *testing.T) { check(t, cluster, row.credential, row.item, row.want) })
	}
	t.Run("malformed numeric identities never authorize", func(t *testing.T) {
		for _, identity := range [][2]string{
			{"dispatch-0", "0"},
			{"dispatch--1", "-1"},
			{"different-event", fmt.Sprint(eventID)},
			{"dispatch-1", ""},
		} {
			item := event
			item.EventID, item.SourceEventID = identity[0], identity[1]
			answer, _ := cluster.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "expiry-receiver", Credential: &inside, Item: &item})
			if answer.Allowed {
				t.Errorf("malformed event identity %v authorized: %+v", identity, answer)
			}
		}
	})
	t.Run("edge authorization carries no content", func(t *testing.T) {
		check(t, edge, &inside, issue, true)
		check(t, edge, &inside, event, true)
		check(t, edge, &party, post, true)
	})
	t.Run("missing and hidden issues have the same verdict", func(t *testing.T) {
		missing := issue
		missing.Topic = contracts.DispatchIssueSubject("VAULT", "VAULT-999", "issue.updated")
		check(t, cluster, &outside, missing, false)
		check(t, cluster, &inside, missing, false)
	})
	t.Run("a role named by an answer keeps the writer-to-holder rule", func(t *testing.T) {
		seedExec(t, database, "hidden role holder", `
			insert into agent_sessions(id, person, project_key, placed_by_broker, target_project_keys)
			values ('expiry-hidden-holder', 'alice', 'VAULT', true, array['VAULT'])
		`)
		var askID string
		if err := database.Pool.QueryRow(ctx, `
			insert into asks(issue_key, author, question)
			values ('OPEN-1', '{"kind":"user","id":"alice"}', 'Which build?') returning id::text
		`).Scan(&askID); err != nil {
			t.Fatal(err)
		}
		for index, row := range []struct {
			name, writer, kind string
			want               bool
		}{
			{"writer cannot see holder", "bob", "ask.answered", false},
			{"writer sees holder", "alice", "ask.answered", true},
			{"another stored event type has no named-answer target", "bob", "ask.updated", true},
		} {
			t.Run(row.name, func(t *testing.T) {
				var id int64
				if err := database.Pool.QueryRow(ctx, `
					insert into events(issue_key, seq, type, actor, payload, notify)
					values ('OPEN-1', $1, $2, jsonb_build_object('kind', 'user', 'id', $3::text),
						jsonb_build_object('id', $4::text, 'named_targets', jsonb_build_array('role:expiry-reviewer')), false)
					returning id
				`, 100+index, row.kind, row.writer, askID).Scan(&id); err != nil {
					t.Fatal(err)
				}
				for _, roleField := range []string{"role", "topic"} {
					item := contracts.Envelope{Source: "dispatch", EventID: fmt.Sprintf("dispatch-%d", id), SourceEventID: fmt.Sprint(id)}
					if roleField == "role" {
						item.Role = "expiry-reviewer"
					} else {
						item.Topic = contracts.RoleTopicPrefix + "expiry-reviewer"
					}
					answer, err := cluster.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{
						Session: "expiry-hidden-holder", Credential: &inside, Item: &item,
					})
					if err != nil || answer != (bus.DispatchSessionAccessAnswer{Allowed: row.want}) {
						t.Fatalf("stored %s by %s on %s answered %+v (%v), want allowed=%t with no content",
							row.kind, row.writer, roleField, answer, err, row.want)
					}
				}
			})
		}
	})
	t.Run("current grants revoke both questions", func(t *testing.T) {
		seedExec(t, database, "revoked expiry grant", `delete from project_access where project_key = 'VAULT' and principal = 'alice'`)
		check(t, cluster, &inside, issue, false)
		check(t, cluster, &inside, event, false)
	})
	t.Run("normal item projection still removes hidden references", func(t *testing.T) {
		var publicID int64
		payload := `{"key":"OPEN-1","references_changed":[{"kind":"issue","id":"OPEN-1"},{"kind":"issue","id":"VAULT-1"}]}`
		if err := database.Pool.QueryRow(ctx, `
			insert into events(issue_key, seq, type, actor, payload, notify)
			values ('OPEN-1', 1, 'issue.updated', '{"kind":"user","id":"alice"}', $1::jsonb, false) returning id
		`, payload).Scan(&publicID); err != nil {
			t.Fatal(err)
		}
		item := contracts.Envelope{Source: "dispatch", EventID: fmt.Sprintf("dispatch-%d", publicID), SourceEventID: fmt.Sprint(publicID),
			Topic: contracts.DispatchIssueSubject("OPEN", "OPEN-1", "issue.updated"),
			Payload: `{"id":` + fmt.Sprint(publicID) + `,"type":"issue.updated","issue_key":"OPEN-1","project":"OPEN","actor":{"kind":"user","id":"alice"},"payload":` + payload + `}`}
		answer, err := cluster.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "expiry-receiver", Credential: &outside, Item: &item})
		if err != nil || !answer.Allowed || answer.Payload == "" || strings.Contains(answer.Payload, "VAULT") {
			t.Fatalf("normal item answered %+v (%v), want its hidden reference projected away", answer, err)
		}
		var projected struct {
			Payload struct {
				Key        string `json:"key"`
				References []struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				} `json:"references_changed"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(answer.Payload), &projected); err != nil || projected.Payload.Key != "OPEN-1" ||
			len(projected.Payload.References) != 1 || projected.Payload.References[0].Kind != "issue" || projected.Payload.References[0].ID != "OPEN-1" {
			t.Fatalf("normal projection %s (%v), want the public key and its public reference", answer.Payload, err)
		}
		edgeAnswer, err := edge.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "expiry-receiver", Credential: &outside, Item: &item})
		if err != nil || edgeAnswer != (bus.DispatchSessionAccessAnswer{PartHidden: true}) {
			t.Fatalf("edge normal item answered %+v (%v), want a content-free partial-privacy refusal", edgeAnswer, err)
		}
		seedExec(t, database, "all-public expiry baseline", `update projects set visibility = 'public'; update people set member_kind = 'full' where member_kind = 'restricted'`)
		check(t, cluster, &outside, item, true)
	})
	t.Run("all-public issue questions still require a durable issue", func(t *testing.T) {
		check(t, cluster, &inside, issue, true)
		missing := issue
		missing.Topic = contracts.DispatchIssueSubject("VAULT", "VAULT-999", "issue.updated")
		check(t, cluster, &inside, missing, false)
		check(t, cluster, nil, issue, false)
		check(t, cluster, nil, missing, false)
	})
	t.Run("malformed issue-only questions never authorize", func(t *testing.T) {
		for _, topic := range []string{
			"notifications.dispatch.issue.VAULT-1.issue.updated",
			"notifications.dispatch.issue.*.VAULT-1.issue.updated",
			"notifications.dispatch.issue.OPEN.VAULT-1.issue.updated",
			"notifications.dispatch.issue.VAULT.VAULT-1.>",
			"notifications.dispatch.issue.VAULT.VAULT-1.issue.updated.extra",
			"notifications.dispatch.issue.VAULT.VAULT-1.comment.created",
		} {
			item := contracts.Envelope{Source: "dispatch", Topic: topic}
			answer, _ := cluster.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "expiry-receiver", Credential: &inside, Item: &item})
			if answer.Allowed || answer.Payload != "" || answer.PayloadSummary != "" {
				t.Errorf("malformed issue topic %q authorized or returned content: %+v", topic, answer)
			}
		}
		for _, field := range []string{"role", "summary", "event id", "source event id"} {
			item := issue
			switch field {
			case "role":
				item.Role = "reviewer"
			case "summary":
				item.PayloadSummary = "An issue"
			case "event id":
				item.EventID = "dispatch-1"
			case "source event id":
				item.SourceEventID = "1"
			}
			answer, _ := cluster.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "expiry-receiver", Credential: &inside, Item: &item})
			if answer.Allowed {
				t.Errorf("issue-only question with %s authorized: %+v", field, answer)
			}
		}
	})
	t.Run("item checks leave session-use history unchanged", func(t *testing.T) {
		wantSessionUse(t, database, "expiry-receiver", "", "", "party@example.com", "OPEN")
		if after := readUse(); after != beforeUse {
			t.Fatalf("an item check changed session-use history: before=%s after=%s", beforeUse, after)
		}
	})
	t.Run("storage failure stays unknown", func(t *testing.T) {
		system.Pool.Close()
		for _, item := range []contracts.Envelope{issue, event} {
			answer, err := cluster.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "expiry-receiver", Credential: &inside, Item: &item})
			if err == nil || answer != (bus.DispatchSessionAccessAnswer{}) {
				t.Fatalf("unavailable storage answered %+v (%v), want an unknown verdict with no content", answer, err)
			}
		}
	})
}
