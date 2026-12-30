package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestListenerSessionUseCommitsBeforeAcknowledgementAndAuthorizationIsNotUse(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "FIRST", "SECOND")
	ctx := context.Background()
	first := envoybus.SessionCredential{Person: "alice", Projects: []string{"FIRST"}, Broker: true, HeldTo: "FIRST"}
	first.SessionUse = &oauthwire.NumberedUse{Kind: oauthwire.UseRecord, Session: "listener-only-user",
		Principal: new("principal-first"), TokenUse: oauthwire.TokenUse{Person: new("alice"), Projects: &first.Projects, ProjectScope: new("named")}}
	authorize := func(context.Context, store.Queryer, model.Actor, contracts.Envelope) (bool, error) { return true, nil }
	request := envoybus.SessionAccessRequest{Session: "listener-only-user", Credential: &first}
	answer, err := listenerSessionAccess(ctx, database, authorize, request, nil)
	if err != nil || !answer.Allowed {
		t.Fatalf("report answer %+v, %v", answer, err)
	}
	wantSessionUse(t, database, request.Session, "FIRST", "broker", "alice", "FIRST")
	second := envoybus.SessionCredential{Person: "bob", Projects: []string{"SECOND"}, Broker: true, HeldTo: "SECOND"}
	second.SessionUse = &oauthwire.NumberedUse{Kind: oauthwire.UseRecord, Session: "listener-only-user",
		Principal: new("principal-second"), TokenUse: oauthwire.TokenUse{Person: new("bob"), Projects: &second.Projects, ProjectScope: new("named")}}
	request.Credential = &second
	request.Item = &contracts.Envelope{Source: "dispatch"}
	answer, err = listenerSessionAccess(ctx, database, authorize, request, nil)
	if err != nil || !answer.Allowed {
		t.Fatalf("authorization answer %+v, %v", answer, err)
	}
	wantSessionUse(t, database, request.Session, "FIRST", "broker", "alice", "FIRST")
	request.Item = nil
	answer, err = listenerSessionAccess(ctx, database, authorize, request, nil)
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

func TestListenerPayloadComparisonIgnoresOnlyRoutingFacts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		body string
		want string
	}{
		{`null`, `null`},
		{`["entry"]`, `["entry"]`},
		{`"entry"`, `"entry"`},
		{`{"body":"entry","result_sources":["PRIVATE"],"event_projects":["PRIVATE"]}`, `{"body":"entry"}`},
	} {
		got, err := listenerPayloadWithoutRoutingFacts(json.RawMessage(row.body))
		if err != nil {
			t.Errorf("payload %s: %v", row.body, err)
			continue
		}
		if _, same, err := encodeUnlessSame(got, json.RawMessage(row.want)); err != nil || !same {
			t.Errorf("payload %s compares as %s, %v; want %s", row.body, got, err, row.want)
		}
	}
}
