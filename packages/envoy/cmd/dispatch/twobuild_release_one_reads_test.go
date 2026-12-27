// The release-one helpers rows of both inners call (twobuild_release_one_test.go, tag
// twobuild_release_one, and twobuild_release_one_moved_test.go, tag twobuild): a comment's read,
// the reads under the session rule, the searches, a role message written as the base leaves one,
// the embedder fixture's settings, a pending window, a post's copies on the stream and the start of
// row (1)'s two parts. It carries no build tag, so both inners hold it.

package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseOneComment is the comment id as p's comment route reads it for the person.
func releaseOneComment(t *testing.T, p *dispatchProcess, id string) map[string]any {
	t.Helper()
	answer := requireReleaseOneStatus(t, "read comment "+id, releaseOneCall(t, p, http.MethodGet, "/api/v1/comments/"+id, nil, asReleaseOnePerson()), http.StatusOK)
	var read map[string]any
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode comment %s: %v", id, err)
	}
	if comment, ok := read["comment"].(map[string]any); ok {
		return comment
	}
	return read
}

// ───── reads under the session rule ─────────────────────────────────────────

// releaseOneReader is a caller a row reads a post as: the person scope, an open viewer (the shared
// agent bearer naming no session), a session (that bearer naming it), or a session token (token,
// the headers a request to path presents one with).
type releaseOneReader struct {
	name    string
	header  http.Header
	session string
	token   func(t *testing.T, path string) http.Header
}

func releaseOnePersonReader() releaseOneReader {
	return releaseOneReader{name: "the person scope", header: asReleaseOnePerson()}
}

func releaseOneOpenViewer() releaseOneReader {
	return releaseOneReader{name: "an open viewer", header: agentBearer()}
}

func releaseOneSessionReader(session string) releaseOneReader {
	return releaseOneReader{name: "session " + session, header: agentBearer(), session: session}
}

// releaseOneTokenReader is session under a session token: a broker token proving session, scoped
// to project (releaseOneProjectToken), which a process started with releaseOneBrokerEnv(broker)
// checks. The credential that releaseOneSessionReader presents proves no session, and a reference read
// admits a session only where its credential proves it (refs.directPostReader).
func releaseOneTokenReader(broker *ciphertokentest.StubBroker, caller *ciphertokentest.Caller, session, project string) releaseOneReader {
	return releaseOneReader{name: "session " + session + "'s token", token: func(t *testing.T, path string) http.Header {
		t.Helper()
		target, _, _ := strings.Cut(path, "?")
		return releaseOneProjectToken(t, broker, caller, session, project, http.MethodGet, target)
	}}
}

// releaseOneProjectToken is a broker token the stub broker answers as one scoped to project that
// proves session, acting for alice, bound to caller's key, and the headers a request presents it
// with to path: its Authorization and a fresh DPoP proof of it. Both builds refuse a token whose
// introspection names neither a person nor a service as no session's (ciphertoken's Verify).
func releaseOneProjectToken(t *testing.T, broker *ciphertokentest.StubBroker, caller *ciphertokentest.Caller, session, project, method, path string) http.Header {
	t.Helper()
	token := "project-" + session
	broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: session, Person: dispatchTestLogin, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{project},
		Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: ciphertoken.ExchangeClientID,
		Thumbprint: caller.JKT(),
	})
	signed := caller.Signed(t, method, releaseOneBrokerOrigin+path, token)
	return http.Header{"Authorization": signed.Header.Values("Authorization"), "Dpop": signed.Header.Values("DPoP")}
}

// releaseOneReadStatuses is the status p answers reader for post read by id, by an id prefix and by
// reference, by read.
func releaseOneReadStatuses(t *testing.T, p *dispatchProcess, issue, post string, reader releaseOneReader) map[string]int {
	t.Helper()
	paths := map[string]string{
		"by id":        "/api/v1/comments/" + post,
		"by prefix":    "/api/v2/comments/" + post[:13],
		"by reference": "/api/v1/references?to=dispatch://" + issue + "/comment/" + post,
	}
	statuses := map[string]int{}
	for read, path := range paths {
		header := reader.header
		switch {
		case reader.token != nil:
			header = reader.token(t, path)
		case reader.session != "":
			path = releaseOneAs(path, reader.session)
		}
		statuses[read] = releaseOneCall(t, p, http.MethodGet, path, nil, header).status
	}
	return statuses
}

// requireReleaseOneReads fails the test unless every read of post by reader answers 200 where
// admitted, and a 4xx where not.
func requireReleaseOneReads(t *testing.T, p *dispatchProcess, issue, post string, reader releaseOneReader, admitted bool, when string) {
	t.Helper()
	for read, status := range releaseOneReadStatuses(t, p, issue, post, reader) {
		switch {
		case admitted && status != http.StatusOK:
			t.Errorf("%s: %s reading %s %s answered %d, want 200", when, reader.name, post, read, status)
		case !admitted && (status < 400 || status > 499):
			t.Errorf("%s: %s reading %s %s answered %d, want a refusal", when, reader.name, post, read, status)
		}
	}
}

// releaseOneAnsweredID is the id an answer names: the post's, or a broadcast's.
func releaseOneAnsweredID(t *testing.T, answer httpAnswer) string {
	t.Helper()
	var read struct {
		ID      string `json:"id"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	_ = json.Unmarshal(answer.body, &read)
	if read.ID != "" {
		return read.ID
	}
	return read.Message.ID
}

// releaseOneRoleMessage writes, by SQL as the base's writer leaves one, alice's message with no
// issue to role, its attempt 1 pending with no session, which the base writes as the empty string
// (api/messages.go at the base pin), and its delivery intent, and answers its id: the base serves
// no route that writes such a message, and a base relay sends it. With held, the intent is written
// in back-off, so no relay takes it until releaseOneEndBackOff: either build's relay writes the
// holder it resolves onto the attempt when it takes the intent, before it sends, and the bridge
// then makes that holder the post's owner. The message and its attempt are two statements, as the
// base's writer sends them.
func releaseOneRoleMessage(t *testing.T, database *store.Store, role, body string, held bool) string {
	t.Helper()
	var id string
	releaseOneScan(t, database, "write alice's message to the role", `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice","proven":true}', $2, 'role:' || $1)
		returning id::text`, []any{role, body}, &id)
	releaseOneExec(t, database, "write the attempt of alice's message to the role", `
		with attempt as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			values ($1::uuid, 1, 'steer', '', 'pending', '{"kind":"user","id":"alice","proven":true}')
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, dedupe_id, next_attempt_at)
		values ('message', $1::uuid, 'role:' || $2, 1, 'agent:' || $2, $2, 'direct', 'steer', $1::uuid::text || ':steer',
		        case when $3::boolean then now() + interval '1 hour' end)`, id, role, held)
	return id
}

// releaseOneEndBackOff ends the back-off of post's pending intents and wakes the intent pass of
// the process holding the outbox, which armed its timer at the back-off's end: an update notifies
// nothing, so this sends the notice an intent's insert sends (delivery_intents_notify).
func releaseOneEndBackOff(t *testing.T, database *store.Store, post string) {
	t.Helper()
	releaseOneExec(t, database, "end the back-off of "+post+"'s intent", `
		update delivery_intents set next_attempt_at = null where post_id = $1::uuid and state = 'pending'`, post)
	releaseOneExec(t, database, "wake the intent pass", `select pg_notify('dispatch_delivery_intents', '')`)
}

// requireReleaseOneParties fails the test unless the node of post holds parties.
func requireReleaseOneParties(t *testing.T, database *store.Store, post string, want []string, when string) {
	t.Helper()
	slices.Sort(want)
	got, ok := releaseOneParties(t, database, post)
	if !ok || !slices.Equal(got, want) {
		t.Errorf("%s: the node of %s holds parties %v (node written %v), want %v", when, post, got, ok, want)
	}
}

// ───── searches ─────────────────────────────────────────────────────────────

// releaseOneSearchHit is one hit of GET /api/v1/search.
type releaseOneSearchHit struct {
	Kind    string  `json:"kind"`
	ID      string  `json:"id"`
	BlockID *string `json:"block_id"`
}

// releaseOneSearch is every hit p answers reader's search for q.
func releaseOneSearch(t *testing.T, p *dispatchProcess, q string, reader releaseOneReader) []releaseOneSearchHit {
	t.Helper()
	return releaseOneSearchAt(t, p, q, reader, "")
}

// releaseOneSearchAt is releaseOneSearch at the cut at, the present where at is "".
func releaseOneSearchAt(t *testing.T, p *dispatchProcess, q string, reader releaseOneReader, at string) []releaseOneSearchHit {
	t.Helper()
	query := url.Values{"q": {q}, "limit": {"50"}}
	if at != "" {
		query.Set("as_of", at)
	}
	path := "/api/v1/search?" + query.Encode()
	if reader.session != "" {
		path = releaseOneAs(path, reader.session)
	}
	answer := requireReleaseOneStatus(t, reader.name+"'s search for "+q, releaseOneCall(t, p, http.MethodGet, path, nil, reader.header), http.StatusOK)
	var page struct {
		Results []releaseOneSearchHit `json:"results"`
	}
	if err := json.Unmarshal(answer.body, &page); err != nil {
		t.Fatalf("decode the search for %s: %v: %s", q, err, answer)
	}
	return page.Results
}

// releaseOneFound is the hit of id among hits, and whether there is one.
func releaseOneFound(hits []releaseOneSearchHit, id string) (releaseOneSearchHit, bool) {
	at := slices.IndexFunc(hits, func(hit releaseOneSearchHit) bool { return hit.ID == id })
	if at < 0 {
		return releaseOneSearchHit{}, false
	}
	return hits[at], true
}

// releaseOneEmbedderEnv is each build's DISPATCH_EMBEDDER settings for the one fixture embedder: the
// same deployment, so both share one active identity, under a key of each build's own, so each call
// names its build.
func releaseOneEmbedderEnv(fake *azureEmbeddingsFake, sender string) map[string]string {
	return fake.settingsKeyed("release-one-embed", "release-one-"+sender)
}

// ───── the start of row (1) ─────────────────────────────────────────────────

// releaseOneBaseHolds is the start of row (1)'s two parts: a base process holding the publisher,
// release 1 beside it, and release 1's direct post to S, broadcast copies to S and another session,
// and Ask Rewrite side question to the writer, all written while the base holds the publisher.
type releaseOneBaseHolds struct {
	base, head       *dispatchProcess
	issue, s, other  string
	direct, question string
	copies           map[string]string
	posts            []string
}

func startReleaseOneBaseHolds(t *testing.T, roll *releaseOneRoll) releaseOneBaseHolds {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	held := releaseOneBaseHolds{base: roll.startBase(t)}
	awaitReleaseOnePublisher(t, held.base, "the base")
	held.head = roll.startHead(t)
	held.issue = roll.makeIssue(t, held.base, "RBF")
	held.s, held.other = releaseOneSessionID(), releaseOneSessionID()
	held.direct = releaseOneDirectPost(t, held.head, held.s, "A release-1 direct post the base must leave alone.", "steer", nil)
	_, held.copies = releaseOneBroadcast(t, held.head, "A release-1 broadcast the base must leave alone.", held.s, held.other)
	ask := releaseOneWriterAsk(t, held.head, held.issue, "Should the store keep the drafts for a week?")
	releaseOneRewrite(t, held.head, ask)
	held.question = releaseOneSideQuestion(t, roll.database, ask)
	held.posts = []string{held.direct, held.copies[held.s], held.copies[held.other], held.question}
	return held
}

// releaseOneSideQuestion is the post the Rewrite of ask sent its writer, once it is written.
func releaseOneSideQuestion(t *testing.T, database *store.Store, ask string) string {
	t.Helper()
	return testwait.Until(t, "the Rewrite of "+ask+" to write its side question", func() (string, bool) {
		ids := releaseOneStrings(t, database, "read the side question of "+ask,
			`select question_comment::text from ask_rewrites where ask_id = $1::uuid and question_comment is not null`, ask)
		if len(ids) == 0 {
			return "", false
		}
		return ids[0], true
	})
}

// releaseOneStreamCopy is one message the stream holds on a session's subject.
type releaseOneStreamCopy struct {
	subject, msgID string
	data           []byte
}

// releaseOneStreamCopies is every message the stream holds on one of session's subjects (its
// agent subject under any project, and its legacy one) whose data names post.
func releaseOneStreamCopies(t *testing.T, js natsgo.JetStreamContext, session, post string) []releaseOneStreamCopy {
	t.Helper()
	subscription, err := js.SubscribeSync("notifications.agent.>", natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the session subjects: %v", err)
	}
	defer func() { _ = subscription.Unsubscribe() }()
	var copies []releaseOneStreamCopy
	for {
		msg, err := subscription.NextMsg(time.Second)
		if err != nil {
			return copies
		}
		if (msg.Subject == contracts.LegacyAgentSubject(session) || strings.HasSuffix(msg.Subject, "."+session)) &&
			strings.Contains(string(msg.Data), post) {
			copies = append(copies, releaseOneStreamCopy{subject: msg.Subject, msgID: msg.Header.Get(natsgo.MsgIdHdr), data: msg.Data})
		}
	}
}

// releaseOneOutboxCopies is each copy releaseOneStreamCopies reads of post on session's subjects
// that no send the listener stand-in answered published: a copy the outbox's publisher put there.
func releaseOneOutboxCopies(t *testing.T, roll *releaseOneRoll, session, post string) []releaseOneStreamCopy {
	t.Helper()
	sent := map[string]bool{}
	for _, send := range roll.listener.sends() {
		sent[send.msgID] = true
	}
	var copies []releaseOneStreamCopy
	for _, copied := range releaseOneStreamCopies(t, roll.js, session, post) {
		if !sent[copied.msgID] {
			copies = append(copies, copied)
		}
	}
	return copies
}
