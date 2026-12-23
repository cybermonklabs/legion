//go:build basebuild

// This named-build comparison uses named_builds_test.go's inputs and pass rule. BASELINE_SHA
// names main, whose executable is $TMPDIR/base-dispatch; HEAD_SHA names the clean checkout this
// harness builds. EVIDENCE_DIR is required: cases.json records the fixed window and fixture IDs,
// answers/*.http holds both builds' unmodified responses, and manifest.json identifies every
// request, commit, executable digest, source archive digest and served /healthz revision.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	targetedBuildSession = "session-answers"
	targetedBuildOther   = "session-other"
)

// targetedBuildRole is the role the listener's role lookup names targetedBuildSession the live
// holder of.
const targetedBuildRole = "reviewer"

type targetedAnswersBuildCase struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Text           string `json:"text"`
	Targeted       bool   `json:"targeted"`
	CommandOutcome string `json:"command_outcome,omitempty"`
}

func TestSessionAnswersPreservedAcrossNamedBuilds(t *testing.T) {
	if strings.TrimSpace(os.Getenv(evidenceVariable)) == "" {
		couldNotRun(t, "EVIDENCE_DIR is unset: name a directory outside the checkout for the raw responses and case map")
	}
	builds := prepareNamedBuilds(t)
	databaseURL := storetest.Empty(t)
	baseline := builds.start(t, baselineBuild, databaseURL, dispatchOptions{})
	baseline.Terminate(t)
	baseline.WaitExit(t, "the baseline's schema preparation")
	if code := baseline.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("baseline schema preparation exited %d: %s", code, baseline.Output.String())
	}
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("seed: connect to the shared database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	var holds int
	if err := conn.QueryRow(ctx, `select count(*) from duty_holds where name = 'dispatch-outbox'`).Scan(&holds); err != nil {
		t.Fatalf("read the baseline's publisher hold: %v", err)
	}
	if holds != 0 {
		t.Fatal("baseline retained the publisher hold after exit")
	}
	_, natsURL := testnats.Start(t)
	var storeOnly atomic.Bool
	listener := targetedAnswersBuildListener(t, &storeOnly)
	head := builds.start(t, headBuild, databaseURL, dispatchOptions{
		NATSURL: natsURL, Env: map[string]string{"ENVOY_URL": listener.URL},
	})
	var since time.Time
	if err := conn.QueryRow(ctx, `select clock_timestamp() - interval '1 minute'`).Scan(&since); err != nil {
		t.Fatalf("seed: read the fixed window's start: %v", err)
	}
	since = since.UTC()
	cases, otherCases := seedTargetedAnswersBuildCases(t, ctx, head, conn, &storeOnly)
	testwait.Until(t, "the seeded events and delivery intents to settle", func() ([2]int, bool) {
		var pending [2]int
		if err := conn.QueryRow(ctx, `
			select (select count(*) from events where published_at is null),
			       (select count(*) from delivery_intents where state = 'pending')
		`).Scan(&pending[0], &pending[1]); err != nil {
			t.Fatalf("read pending fixture work: %v", err)
		}
		return pending, pending == [2]int{}
	})
	bySession := map[string]map[string]targetedAnswersBuildCase{
		targetedBuildSession: cases, targetedBuildOther: otherCases,
	}
	kept, err := json.MarshalIndent(struct {
		Since    time.Time                                      `json:"since"`
		Sessions map[string]map[string]targetedAnswersBuildCase `json:"sessions"`
	}{Since: since, Sessions: bySession}, "", "  ")
	if err != nil {
		t.Fatalf("encode the case map: %v", err)
	}
	if err := os.WriteFile(filepath.Join(builds.evidence, "cases.json"), append(kept, '\n'), 0o644); err != nil {
		t.Fatalf("keep the case map: %v", err)
	}
	type comparison struct {
		path    string
		session string
		cases   map[string]targetedAnswersBuildCase
		before  httpAnswer
	}
	var comparisons []comparison
	for _, session := range []string{targetedBuildSession, targetedBuildOther} {
		for _, version := range []int{1, 2} {
			query := url.Values{"command_outcomes": {"true"}}
			if version == 1 {
				query.Set("since", since.Format(time.RFC3339Nano))
				query.Set("max_chars", "100000")
			} else {
				query.Set("from", since.Format(time.RFC3339Nano))
				query.Set("limit", "200")
			}
			path := fmt.Sprintf("/api/v%d/agents/%s/answers?%s", version, session, query.Encode())
			comparisons = append(comparisons, comparison{
				path: path, session: session, cases: bySession[session],
				before: builds.get(t, headBuild, path),
			})
		}
	}
	builds.start(t, baselineBuild, databaseURL, dispatchOptions{})
	for _, read := range comparisons {
		baseline := builds.get(t, baselineBuild, read.path)
		answer := builds.get(t, headBuild, read.path)
		requirePreservedAnswersBuildResponse(t, read.path+" before baseline restart", read.session, read.cases, read.before, answer)
		requirePreservedAnswersBuildResponse(t, read.path, read.session, read.cases, baseline, answer)
	}
}

// The listener stands in only for Envoy's registry, its role lookup and its send, as the API
// metadata fixture's newBroadcastListener does. It never answers a Dispatch route. A stopped
// receipt means the listener stored the command but the session never took it; Dispatch records
// that attempt queued.
func targetedAnswersBuildListener(t *testing.T, storeOnly *atomic.Bool) *httptest.Server {
	t.Helper()
	sessions := map[string]string{
		targetedBuildSession: `{"session_id":"` + targetedBuildSession + `","title":"Answers","capabilities":["aside","btw","steer"],"last_seen":200}`,
		targetedBuildOther:   `{"session_id":"` + targetedBuildOther + `","title":"Other","capabilities":["aside","btw","steer"],"last_seen":100}`,
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch session, registry := strings.CutPrefix(r.URL.Path, "/v1/registry/"); {
		case r.Method == http.MethodGet && registry:
			if row, ok := sessions[session]; ok {
				_, _ = w.Write([]byte(row))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = fmt.Fprintf(w, "[%s,%s]", sessions[targetedBuildSession], sessions[targetedBuildOther])
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/"+targetedBuildRole:
			// The role lookup (Client.Role) names the session as the role's live holder.
			_, _ = fmt.Fprintf(w, `{"role":%q,"holder":%q,"title":"Answers","capabilities":["aside","btw","steer"]}`, targetedBuildRole, targetedBuildSession)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var sent struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Errorf("decode the listener's send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if _, ok := sessions[sent.TargetSession]; !ok {
				t.Errorf("send names unknown recipient %q", sent.TargetSession)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if storeOnly.Load() {
				_, _ = fmt.Fprintf(w, `{"event_id":"envelope-stored","recipient":%q,"state":"stopped","last_seen":1700000000000}`, sent.TargetSession)
			} else {
				_, _ = fmt.Fprintf(w, `{"event_id":%q,"recipient":%q}`, "envelope-"+sent.TargetSession, sent.TargetSession)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
	return listener
}

func seedTargetedAnswersBuildCases(t *testing.T, ctx context.Context, head *dispatchProcess, conn *pgx.Conn, storeOnly *atomic.Bool) (map[string]targetedAnswersBuildCase, map[string]targetedAnswersBuildCase) {
	t.Helper()
	idOf := func(body []byte) string {
		t.Helper()
		var row struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &row); err != nil || row.ID == "" {
			t.Fatalf("seed: read a created ID: %v: %s", err, body)
		}
		return row.ID
	}
	personPost := func(path string, body map[string]any) string {
		t.Helper()
		return idOf(head.call(t, http.MethodPost, path, encodeJSON(t, body), http.StatusCreated))
	}
	actor := func(session string) map[string]any { return map[string]any{"kind": "session", "id": session} }
	newIssue := func(title string) string {
		t.Helper()
		key, _ := createCensusIssue(t, head, "ANS", title, "The issue's spec.")
		return key
	}
	head.createProject(t, "ANS", "Session answers")
	issue := newIssue("Session answers")
	head.call(t, http.MethodPatch, "/api/v1/issues/"+issue, encodeJSON(t, map[string]string{"route": "session:" + targetedBuildSession}), http.StatusOK)
	cases := map[string]targetedAnswersBuildCase{}
	add := func(name, id, kind, text string, targeted bool, outcome string) {
		cases[name] = targetedAnswersBuildCase{ID: id, Kind: kind, Text: text, Targeted: targeted, CommandOutcome: outcome}
	}
	direct := func(body string) string {
		t.Helper()
		return personPost("/api/v1/agents/"+targetedBuildSession+"/messages", map[string]any{"body": body, "delivery": "steer"})
	}
	onIssue := func(body map[string]any) string {
		t.Helper()
		return personPost("/api/v1/issues/"+issue+"/messages", body)
	}
	add("a direct Send", direct("Status, please."), "message", "Status, please.", true, "")
	add("a message on the routed issue sent to the session", onIssue(map[string]any{
		"body": "Pick this up.", "target": "session:" + targetedBuildSession, "delivery": "btw",
	}), "message", "Pick this up.", true, "")
	bothSources := onIssue(map[string]any{
		"body": "Read the queue's notes.", "target": "session:" + targetedBuildSession, "delivery": "btw",
	})
	add("a message sent to the session that both sources hold", bothSources, "message", "Read the queue's notes.", true, "")
	broadcast := head.send(t, http.MethodPost, "/api/v1/broadcasts", encodeJSON(t, map[string]any{
		"body": "Stand down and report status.", "delivery": "btw", "session_ids": []string{targetedBuildSession, targetedBuildOther},
	}), asKeyed(dispatchTestLogin, "targeted-answers-broadcast"))
	if broadcast.status != http.StatusCreated {
		t.Fatalf("seed: broadcast: %s", broadcast)
	}
	broadcastID := idOf(broadcast.body)
	copies := testwait.Until(t, "both broadcast copies to settle sent through the listener", func() (map[string]string, bool) {
		var read struct {
			Recipients []struct {
				SessionID string `json:"session_id"`
				Message   struct {
					ID         string `json:"id"`
					Deliveries []struct {
						State string `json:"state"`
					} `json:"deliveries"`
				} `json:"message"`
			} `json:"recipients"`
		}
		body := head.call(t, http.MethodGet, "/api/v1/broadcasts/"+broadcastID, "", http.StatusOK)
		if err := json.Unmarshal(body, &read); err != nil {
			t.Fatalf("seed: decode the broadcast: %v: %s", err, body)
		}
		copies := map[string]string{}
		for _, recipient := range read.Recipients {
			if len(recipient.Message.Deliveries) == 0 || recipient.Message.Deliveries[0].State == "pending" {
				continue
			}
			if len(recipient.Message.Deliveries) != 1 || recipient.Message.Deliveries[0].State != "sent" || recipient.Message.ID == "" {
				t.Fatalf("seed: broadcast recipient did not settle one sent attempt: %s", body)
			}
			copies[recipient.SessionID] = recipient.Message.ID
		}
		return copies, len(read.Recipients) == 2 && copies[targetedBuildSession] != "" && copies[targetedBuildOther] != ""
	})
	add("the session's broadcast copy", copies[targetedBuildSession], "message", "Stand down and report status.", true, "")
	// sentToSession fails unless the newest attempt of message id was sent to the session.
	sentToSession := func(id string) {
		t.Helper()
		var session, state string
		if err := conn.QueryRow(ctx, `
			select session_id, state from message_deliveries where message_id = $1 order by attempt desc limit 1
		`, id).Scan(&session, &state); err != nil || session != targetedBuildSession || state != "sent" {
			t.Fatalf("seed: message %s's newest attempt went to %q in state %q (%v), want sent to %s", id, session, state, err, targetedBuildSession)
		}
	}
	toRole := "role:" + targetedBuildRole
	roleRoot := onIssue(map[string]any{"body": "Review the pool change.", "target": toRole, "delivery": "btw"})
	sentToSession(roleRoot)
	add("a Send to the session's role on the issue", roleRoot, "message", "Review the pool change.", true, "")
	// A person's reply that names no target takes its thread root's target and mode, so the role's
	// holder is sent it too.
	roleReply := onIssue(map[string]any{"body": "The diff is up.", "in_reply_to": roleRoot})
	sentToSession(roleReply)
	add("a person's reply in the role's thread on the issue", roleReply, "message", "The diff is up.", true, "")
	// No route creates an issue-less role target, and events.agentEventSessionID cannot assign
	// its events to an owner. Seed each message and its delivery directly to test classification
	// of these rows without claiming an HTTP create or delivery path. The on-issue role cases
	// above exercise role resolution and delivery through the real routes.
	issueless := func(statement, from, body string) string {
		t.Helper()
		var id string
		if err := conn.QueryRow(ctx, statement, from, body).Scan(&id); err != nil {
			t.Fatalf("seed: write %q on no issue to %s: %v", body, toRole, err)
		}
		if _, err := conn.Exec(ctx, `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			select id, 1, 'btw', $2, 'sent', author from messages where id = $1
		`, id, targetedBuildSession); err != nil {
			t.Fatalf("seed: write message %s's attempt sent to %s: %v", id, targetedBuildSession, err)
		}
		return id
	}
	issuelessRoot := issueless(`
		insert into messages (author, body, target)
		select author, $2::text, target from messages where id = $1
		returning id::text
	`, roleRoot, "Review the queue.")
	add("an issue-less Send to the session's role", issuelessRoot, "message", "Review the queue.", true, "")
	add("a person's reply in the issue-less role thread", issueless(`
		insert into messages (author, body, target, in_reply_to)
		select author, $2::text, target, id from messages where id = $1
		returning id::text
	`, issuelessRoot, "Any news on the queue?"), "message", "Any news on the queue?", true, "")
	command := func(name, line, outcome string, reply map[string]any, status int) {
		t.Helper()
		id := direct(line)
		censusAgentCall(t, head, http.MethodPost, "/api/v1/messages/"+id+"/deliveries/1/accept", map[string]any{"actor": actor(targetedBuildSession)}, http.StatusOK)
		if reply != nil {
			reply["attempt"], reply["actor"] = 1, actor(targetedBuildSession)
			censusAgentCall(t, head, http.MethodPost, "/api/v1/messages/"+id+"/reply", reply, status)
		}
		add(name, id, "message", line, true, outcome)
	}
	command("a command that ran", "/effort high", "ran", map[string]any{
		"body": "Thinking set to high.", "command_outcome": "ran",
	}, http.StatusCreated)
	command("a command the session refused", "/new", "refused", map[string]any{
		"body": "/new runs only in the session's own terminal; nothing was sent.", "command_outcome": "refused",
	}, http.StatusCreated)
	command("a command the session did not send", "!echo hello", "not_sent", map[string]any{
		"error": "Canceled before handoff.", "command_outcome": "not_sent",
	}, http.StatusOK)
	command("a command still running, its notice posted", "/cost", "not_known", map[string]any{
		"body": "/cost is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.",
	}, http.StatusCreated)
	command("a command accepted with no reply", "/silent", "not_known", nil, 0)
	storeOnly.Store(true)
	stored := direct("/usage")
	storeOnly.Store(false)
	var state string
	var unaccepted, noReply, noOutcome bool
	if err := conn.QueryRow(ctx, `
		select state, accepted_at is null, reply_id is null, command_outcome is null
		from message_deliveries where message_id = $1 and attempt = 1
	`, stored).Scan(&state, &unaccepted, &noReply, &noOutcome); err != nil || state != "queued" || !unaccepted || !noReply || !noOutcome {
		t.Fatalf("seed: listener-only command: state=%q unaccepted=%t noReply=%t noOutcome=%t (%v), want queued and no acceptance, reply or outcome", state, unaccepted, noReply, noOutcome, err)
	}
	add("a command the listener only stored", stored, "message", "/usage", true, "not_known")

	routed := onIssue(map[string]any{"body": "Ship it today."})
	add("a message on the routed issue with no target", routed, "message", "Ship it today.", false, "")
	comment := personPost("/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The queue needs an index."})
	add("a comment on the routed issue", comment, "comment", "The queue needs an index.", false, "")
	claimed := newIssue("Claimed by the session")
	claimActor := actor(targetedBuildSession)
	claimActor["origin"] = map[string]string{"session_title": "Answers"}
	censusAgentCall(t, head, http.MethodPost, "/api/v1/issues/"+claimed+"/claim", map[string]any{"actor": claimActor}, http.StatusOK)
	onClaimed := personPost("/api/v1/issues/"+claimed+"/messages", map[string]any{"body": "The claim is yours."})
	add("a message on the issue the session claims", onClaimed, "message", "The claim is yours.", false, "")
	followed := newIssue("An ask the session follows")
	askID := idOf(censusAgentCall(t, head, http.MethodPost, "/api/v1/issues/"+followed+"/asks", map[string]any{
		"question": "Which queue drains first?", "options": []map[string]string{{"label": "Retry"}, {"label": "Dead letter"}}, "actor": actor(targetedBuildOther),
	}, http.StatusCreated))
	censusAgentCall(t, head, http.MethodPut, "/api/v1/asks/"+askID+"/followers/"+targetedBuildSession, map[string]any{"actor": actor(targetedBuildSession)}, http.StatusNoContent)
	// Only ask and comment events get follower routes; an untargeted message cannot exercise one.
	onFollowed := personPost("/api/v1/issues/"+followed+"/comments", map[string]any{"body": "The retry queue drains first.", "ask_id": askID})
	add("a reply on an ask the session follows", onFollowed, "comment", "The retry queue drains first.", false, "")
	authored := newIssue("Where the session wrote")
	root := idOf(censusAgentCall(t, head, http.MethodPost, "/api/v1/issues/"+authored+"/messages", map[string]any{
		"body": "The deploy is blocked on review.", "actor": actor(targetedBuildSession),
	}, http.StatusCreated))
	authorReply := personPost("/api/v1/issues/"+authored+"/messages", map[string]any{"body": "I will review it now.", "in_reply_to": root})
	add("a reply to a message the session wrote", authorReply, "message", "I will review it now.", false, "")
	asked := newIssue("An ask the session wrote")
	ownAsk := idOf(censusAgentCall(t, head, http.MethodPost, "/api/v1/issues/"+asked+"/asks", map[string]any{
		"question": "Which database backs the queue?", "options": []map[string]string{{"label": "Postgres"}, {"label": "SQLite"}}, "actor": actor(targetedBuildSession),
	}, http.StatusCreated))
	head.call(t, http.MethodPost, "/api/v1/asks/"+ownAsk+"/answer", encodeJSON(t, map[string]any{
		"selected": []string{"Postgres"}, "text": "Postgres, for the pool.", "expected_edited_at": nil,
	}), http.StatusOK)
	add("the person's answer to the session's ask", ownAsk, "answer", "Postgres, for the pool.", false, "")

	testwait.Until(t, "head's outbox to publish every event that can enter either answers list", func() (int, bool) {
		var pending int
		if err := conn.QueryRow(ctx, `
			select count(*) from events where published_at is null
			and type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
		`).Scan(&pending); err != nil {
			t.Fatalf("seed: count unpublished events: %v", err)
		}
		return pending, pending == 0
	})
	topic := contracts.LegacyAgentSubject(targetedBuildSession)
	destinations := func(eventType, id string) []string {
		t.Helper()
		var topics []string
		var published bool
		if err := conn.QueryRow(ctx, `
			select published_destinations, published_at is not null from events where type = $1 and payload->>'id' = $2
		`, eventType, id).Scan(&topics, &published); err != nil || !published {
			t.Fatalf("seed: read published %s destinations of %s: %v, published=%t", eventType, id, err, published)
		}
		return topics
	}
	for _, reached := range []struct{ eventType, id string }{
		{"message.created", routed}, {"comment.created", comment}, {"message.created", onClaimed},
		{"comment.created", onFollowed}, {"message.answered", authorReply}, {"ask.answered", ownAsk},
	} {
		if topics := destinations(reached.eventType, reached.id); !slices.Contains(topics, topic) {
			t.Fatalf("seed: %s of %s reached %v, want %s", reached.eventType, reached.id, topics, topic)
		}
	}
	for _, sent := range []struct{ eventType, id string }{
		{"message.created", roleRoot}, {"message.answered", roleReply}, {"message.created", bothSources},
	} {
		if topics := destinations(sent.eventType, sent.id); slices.Contains(topics, topic) {
			t.Fatalf("seed: targeted %s of %s naturally reached %v, want no session-topic copy before the explicit two-source seed", sent.eventType, sent.id, topics)
		}
	}
	var delivered bool
	if err := conn.QueryRow(ctx, `
		select exists (
			select 1 from message_deliveries
			where message_id = $1 and session_id = $2 and state = 'sent'
		)
	`, bothSources, targetedBuildSession).Scan(&delivered); err != nil || !delivered {
		t.Fatalf("seed: two-source message %s has no real sent delivery to %s: %v", bothSources, targetedBuildSession, err)
	}
	// The one synthetic write: the same targeted message now has its real delivery and a
	// publication copy, the session's topic among its event's destinations, with the row of
	// event_recipients that the catch-up pass writes for it, which the head's list reads. Both
	// servers must still list it once, not once per source.
	if tag, err := conn.Exec(ctx, `
		update events set published_destinations = published_destinations || $2::text
		where type = 'message.created' and payload->>'id' = $1
	`, bothSources, topic); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed: add the explicit second source for %s: %v %v", bothSources, tag, err)
	}
	if tag, err := conn.Exec(ctx, `
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select id, 'session', $2, 'published', 1, true, false, created_at
		from events where type = 'message.created' and payload->>'id' = $1
	`, bothSources, targetedBuildSession); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed: add the explicit second source's row for %s: %v %v", bothSources, tag, err)
	}
	otherCases := map[string]targetedAnswersBuildCase{
		"the other recipient's broadcast copy": {ID: copies[targetedBuildOther], Kind: "message", Text: "Stand down and report status.", Targeted: true},
		"a reply on the other session's ask":   cases["a reply on an ask the session follows"],
	}
	return cases, otherCases
}

func requirePreservedAnswersBuildResponse(t *testing.T, path, session string, cases map[string]targetedAnswersBuildCase, baseline, head httpAnswer) {
	t.Helper()
	if baseline.status != http.StatusOK || head.status != http.StatusOK ||
		baseline.header.Get("Content-Type") != head.header.Get("Content-Type") || !strings.HasPrefix(head.header.Get("Content-Type"), "application/json") {
		t.Fatalf("GET %s: baseline %s (%q), head %s (%q), want 200 JSON from both", path, baseline, baseline.header.Get("Content-Type"), head, head.header.Get("Content-Type"))
	}
	decode := func(role string, answer httpAnswer) map[string]any {
		t.Helper()
		var body map[string]any
		decoder := json.NewDecoder(bytes.NewReader(answer.body))
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil || body == nil {
			t.Fatalf("GET %s: decode %s's response object: %v: %s", path, role, err, answer.body)
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			t.Fatalf("GET %s: %s has trailing JSON or bytes: %v: %s", path, role, err, answer.body)
		}
		return body
	}
	mainBody, headBody := decode("baseline", baseline), decode("head", head)
	byID := make(map[string]targetedAnswersBuildCase, len(cases))
	for name, want := range cases {
		if _, duplicate := byID[want.ID]; duplicate || want.ID == "" {
			t.Fatalf("case %q has an empty or repeated ID %q", name, want.ID)
		}
		byID[want.ID] = want
	}
	for _, read := range []struct {
		role string
		body map[string]any
	}{{"baseline", mainBody}, {"head", headBody}} {
		if _, present := read.body["cursor"]; present {
			t.Errorf("GET %s: %s returned a cursor for a full-list comparison", path, read.role)
		}
		items, ok := read.body["items"].([]any)
		if !ok || len(items) != len(cases) || read.body["total"] != json.Number(fmt.Sprint(len(cases))) || read.body["session_id"] != session {
			t.Fatalf("GET %s: %s lists %d items with total %v for %v, want %d for %s: %s", path, read.role, len(items), read.body["total"], read.body["session_id"], len(cases), session, encodeJSON(t, read.body))
		}
		seen := make(map[string]bool, len(items))
		for index, raw := range items {
			item, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("GET %s: %s item %d is not an object: %v", path, read.role, index, raw)
			}
			id, _ := item["id"].(string)
			want, expected := byID[id]
			if !expected || seen[id] {
				t.Fatalf("GET %s: %s item %d has unexpected or repeated ID %q", path, read.role, index, id)
			}
			seen[id] = true
			if item["kind"] != want.Kind || item["text"] != want.Text {
				t.Errorf("GET %s: %s item %s is %v text %q, want %s text %q", path, read.role, id, item["kind"], item["text"], want.Kind, want.Text)
			}
			outcome, sentOutcome := item["command_outcome"]
			if sentOutcome != (want.CommandOutcome != "") || (sentOutcome && outcome != want.CommandOutcome) {
				t.Errorf("GET %s: %s item %s command_outcome=%v present=%t, want %q present only when nonempty", path, read.role, id, outcome, sentOutcome, want.CommandOutcome)
			}
			mark, present := item["targeted"]
			marked := want.Targeted
			if present != marked || (present && mark != true) {
				t.Errorf("GET %s: %s item %s targeted=%v present=%t, want present as true only when marked (%t)", path, read.role, id, mark, present, marked)
			}
		}
	}
	if !reflect.DeepEqual(mainBody, headBody) {
		t.Errorf("GET %s: the builds differ; item order and every field must match\nbaseline: %s\nhead: %s", path, encodeJSON(t, mainBody), encodeJSON(t, headBody))
	}
}
