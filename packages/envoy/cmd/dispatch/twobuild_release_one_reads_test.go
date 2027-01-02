package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func releaseOneTokenReader(broker *ciphertokentest.StubBroker, caller *ciphertokentest.Caller, session, project string) releaseOneReader {
	return releaseOneReader{name: "session " + session + "'s token", token: func(t *testing.T, path string) http.Header {
		t.Helper()
		target, _, _ := strings.Cut(path, "?")
		return releaseOneProjectToken(t, broker, caller, session, project, http.MethodGet, target)
	}}
}

func releaseOneProjectToken(t *testing.T, broker *ciphertokentest.StubBroker, caller *ciphertokentest.Caller, session, project, method, path string) http.Header {
	t.Helper()
	token := "project-" + session
	broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: session, Person: dispatchTestLogin, ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{project},
		Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: cipheroauth.ExchangeClientID,
		Thumbprint: caller.JKT(),
	})
	signed := caller.Signed(t, method, releaseOneBrokerOrigin+path, token)
	return http.Header{"Authorization": signed.Header.Values("Authorization"), "Dpop": signed.Header.Values("DPoP")}
}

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

func releaseOneEndBackOff(t *testing.T, database *store.Store, post string) {
	t.Helper()
	releaseOneExec(t, database, "end the back-off of "+post+"'s intent", `
		update delivery_intents set next_attempt_at = null where post_id = $1::uuid and state = 'pending'`, post)
	releaseOneExec(t, database, "wake the intent pass", `select pg_notify('dispatch_delivery_intents', '')`)
}

func requireReleaseOneParties(t *testing.T, database *store.Store, post string, want []string, when string) {
	t.Helper()
	slices.Sort(want)
	got, ok := releaseOneParties(t, database, post)
	if !ok || !slices.Equal(got, want) {
		t.Errorf("%s: the node of %s holds parties %v (node written %v), want %v", when, post, got, ok, want)
	}
}

type releaseOneSearchHit struct {
	Kind    string  `json:"kind"`
	ID      string  `json:"id"`
	BlockID *string `json:"block_id"`
}

func releaseOneSearch(t *testing.T, p *dispatchProcess, q string, reader releaseOneReader) []releaseOneSearchHit {
	t.Helper()
	return releaseOneSearchAt(t, p, q, reader, "")
}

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

func releaseOneFound(hits []releaseOneSearchHit, id string) (releaseOneSearchHit, bool) {
	at := slices.IndexFunc(hits, func(hit releaseOneSearchHit) bool { return hit.ID == id })
	if at < 0 {
		return releaseOneSearchHit{}, false
	}
	return hits[at], true
}

func releaseOneEmbedderEnv(fake *azureEmbeddingsFake, sender string) map[string]string {
	return fake.settingsKeyed("release-one-embed", "release-one-"+sender)
}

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

type releaseOneStreamCopy struct {
	subject, msgID string
	data           []byte
}

func (c releaseOneStreamCopy) brings(session, post string) bool {
	return (c.subject == contracts.LegacyAgentSubject(session) || strings.HasSuffix(c.subject, "."+session)) &&
		bytes.Contains(c.data, []byte(post))
}

func releaseOneStreamCopies(t *testing.T, js natsgo.JetStreamContext) []releaseOneStreamCopy {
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
		copies = append(copies, releaseOneStreamCopy{subject: msg.Subject, msgID: msg.Header.Get(natsgo.MsgIdHdr), data: msg.Data})
	}
}

func releaseOneOutboxCopies(t *testing.T, roll *releaseOneRoll, session, post string) []releaseOneStreamCopy {
	t.Helper()
	stream := releaseOneStreamCopies(t, roll.js)
	return releaseOneCopiesNotSent(stream, roll.listener.sends(), session, post)
}

func releaseOneCopiesNotSent(stream []releaseOneStreamCopy, sends []releaseOneSend, session, post string) []releaseOneStreamCopy {
	var copies []releaseOneStreamCopy
	for _, copied := range stream {
		if copied.brings(session, post) &&
			!slices.ContainsFunc(sends, func(send releaseOneSend) bool { return send.msgID == copied.msgID }) {
			copies = append(copies, copied)
		}
	}
	return copies
}
