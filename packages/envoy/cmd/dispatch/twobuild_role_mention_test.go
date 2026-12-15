//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── a role no live session holds ─────────────────────────────────────────

// unheldRoleListener stands in for the Envoy listener both builds deliver through (ENVOY_URL), as
// a listener of this tree answers while no live session holds any role and the role token's
// project last said its Legion daemon answers: its read of a role (GET /v1/roles/<role>) is the
// no-holder 404 carrying answering true (listenerwire.RoleRefusal.Answering), and it keeps a role
// publish for the role's first holder, its 202 (cmd/listener/confirmed.go). It records every
// publish and every send it is asked for, and answers a send 404 no live session, as a listener
// with no session answers one. The live list is empty, and every other route is a 404.
type unheldRoleListener struct {
	*httptest.Server

	mu        sync.Mutex
	publishes []map[string]any
	sends     []string
}

func startUnheldRoleListener(t *testing.T) *unheldRoleListener {
	t.Helper()
	listener := &unheldRoleListener{}
	listener.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "no holder for role " + role, "reason": "unclaimed", "answering": true,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode a publish to the listener: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listener.mu.Lock()
			listener.publishes = append(listener.publishes, input)
			count := len(listener.publishes)
			listener.mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"event_id": "kept-" + strconv.Itoa(count), "topic": input["topic"], "kept": true,
				"kept_reason": "unclaimed", "kept_until": 1793003600000,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			body, _ := io.ReadAll(r.Body)
			listener.mu.Lock()
			listener.sends = append(listener.sends, string(body))
			listener.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	t.Cleanup(listener.Close)
	return listener
}

// asked is every publish and every send the listener has been asked for, in order.
func (l *unheldRoleListener) asked() (publishes []map[string]any, sends []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]map[string]any{}, l.publishes...), append([]string{}, l.sends...)
}

// unheldRoleAttempt is one delivery attempt as its row records it: the state, the failure, the
// session and whether it names an envelope.
type unheldRoleAttempt struct {
	State, Error, Session string
	Envelope              bool
}

func (a unheldRoleAttempt) String() string {
	return fmt.Sprintf("%s/%q/session %q/envelope %t", a.State, a.Error, a.Session, a.Envelope)
}

// settledAttempts waits for every attempt query reads to have left pending, and answers them in
// attempt order.
func settledAttempts(t *testing.T, builds *twoBuilds, what, query, id string) []unheldRoleAttempt {
	t.Helper()
	return testwait.Until(t, what+" to settle", func() ([]unheldRoleAttempt, bool) {
		rows, err := builds.database.Pool.Query(context.Background(), query, id)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		defer rows.Close()
		var attempts []unheldRoleAttempt
		for rows.Next() {
			var attempt unheldRoleAttempt
			if err := rows.Scan(&attempt.State, &attempt.Error, &attempt.Session, &attempt.Envelope); err != nil {
				t.Fatalf("read %s: %v", what, err)
			}
			attempts = append(attempts, attempt)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		for _, attempt := range attempts {
			if attempt.State == "pending" {
				return attempts, false
			}
		}
		return attempts, len(attempts) > 0
	})
}

// A person's mention of a role, and a person's targeted message to it, while no live session holds
// the role, fail on both builds with the listener's own no-holder answer, naming no session and no
// envelope, and neither build publishes anything for the role. The release before this one never
// publishes for such a role: it records the listener's refusal whatever else that refusal says. So
// this tree records the same failure even where the listener's read says the role token's project
// answers (answering true), rather than publish the message for the role's first holder and record
// the attempt queued with no session. Such a queued attempt is one the release before cannot
// settle: its outbox passes the listener's notice of that copy's end over, moving the shared cursor
// past it, so after a rollback, or whenever its process holds the outbox while both serve, the
// attempt reads queued for good, and its page describes it as waiting for a stopped session.
//
// The previous build is the control: it records the failure the row requires of both, against the
// same listener and its answering true. It is judged only where it holds that rule, which its
// binary says: it resolves a role mention (dispatch://role/) and holds no route to publish a post
// for a role (/v1/messages/publish). A release that keeps such a post for the role's first holder
// holds that route, and beside it this tree's mention and message are judged alone.
func TestTwoBuildsFailAMentionAndAMessageOfARoleNoLiveSessionHolds(t *testing.T) {
	t.Parallel()
	listener := startUnheldRoleListener(t)
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	env := map[string]string{"ENVOY_URL": listener.URL}
	previous := builds.startPrevious(t, env)
	current := builds.startCurrent(t, env)

	processes := []*dispatchProcess{current}
	previousRule := builds.build.holds(t, "envoy-dispatch", "dispatch://role/") &&
		!builds.build.holds(t, "envoy-dispatch", "/v1/messages/publish")
	if builds.judgesPrevious(t, previousRule,
		"the rule that fails a post to a role no live session holds: its envoy-dispatch resolves no dispatch://role/, or holds a route to publish a post for a role") {
		processes = []*dispatchProcess{previous, current}
	}

	project := uniqueProjectKey(t, "ROLE")
	processes[0].createProject(t, project, "A role no live session holds")
	role := "legion-" + strings.ToLower(project) + "-" + strings.ToLower(project) + "-1-reviewer"
	target := "role:" + role
	want := unheldRoleAttempt{State: "failed", Error: "no holder for role " + role}

	posts := map[string]string{}
	for _, process := range processes {
		name := builds.buildName(process)
		key, _ := process.createIssueIn(t, project, "Asked of an unheld role on the "+name, "before")

		commentID := process.mention(t, key, "Can the reviewer look at this?", target)
		posts[commentID] = "the " + name + "'s mention"
		mention := settledAttempts(t, builds, "the "+name+"'s mention attempts", `
			select state, coalesce(error, ''), coalesce(session_id, ''), envelope_id is not null
			from comment_deliveries where comment_id = $1 order by attempt
		`, commentID)
		if len(mention) != 1 || mention[0] != want {
			t.Errorf("the %s records the mention of %s as %v, want one attempt %v", name, target, mention, want)
		}

		created := process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/messages",
			jsonBody(t, map[string]any{"body": "Who reviews this?", "target": target, "delivery": "aside"}), http.StatusCreated)
		var message struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(created, &message); err != nil || message.ID == "" {
			t.Fatalf("the %s's message to %s: %v: %s", name, target, err, created)
		}
		posts[message.ID] = "the " + name + "'s message"
		sent := settledAttempts(t, builds, "the "+name+"'s message attempts", `
			select state, coalesce(error, ''), coalesce(session_id, ''), envelope_id is not null
			from message_deliveries where message_id = $1 order by attempt
		`, message.ID)
		if len(sent) != 1 || sent[0] != want {
			t.Errorf("the %s records the message to %s as %v, want one attempt %v", name, target, sent, want)
		}
	}

	publishes, sends := listener.asked()
	for _, publish := range publishes {
		post, _ := publish["dispatch_post"].(map[string]any)
		id, _ := post["id"].(string)
		t.Errorf("%s was published for %v, kept for its first holder (%v); want nothing published for a role no live session holds",
			posts[id], publish["topic"], publish)
	}
	if len(sends) != 0 {
		t.Errorf("the listener was sent %q, want nothing sent for a role no live session holds", sends)
	}
}
