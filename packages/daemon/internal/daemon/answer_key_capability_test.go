package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// capabilityConversations is the conversation history of one session the daemon runs.
type capabilityConversations struct{ rows []store.AgentConversation }

func (c capabilityConversations) RegisterConversation(context.Context, store.AgentConversation) (store.AgentConversation, error) {
	return store.AgentConversation{}, errors.New("the mirror registers nothing here")
}

func (c capabilityConversations) ScanConversations(context.Context, []store.AgentConversation) (int, error) {
	return 0, errors.New("the mirror scans nothing here")
}

func (c capabilityConversations) AgentConversations(context.Context, string) ([]store.AgentConversation, error) {
	return c.rows, nil
}

func (c capabilityConversations) HeldSessions(context.Context, string) ([]store.HeldSession, error) {
	return nil, nil
}

// Dispatch moves a role between writers only when both declare listenerwire.AnswerKeyCapability on
// their registry entries. So the daemon whose answers mirror declares it must send answer_key, with
// the reply recipient and delivery, on each reply to an answer origin. The test reads the entry the
// answers mirror (answersMirror) writes, then the reply that the answers loop's Dispatch client
// (answersReplyDispatch) posts.
func TestTheDaemonThatDeclaresTheAnswerKeyCapabilitySendsTheKey(t *testing.T) {
	t.Parallel()
	const project, session = "LEGION", "ses-answer-key-capability"
	entries := make(chan listenerwire.LegionAgentEntry, 8)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/v1/legion/agents" {
			var batch listenerwire.LegionAgentBatch
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				http.Error(w, `{"error":"bad batch"}`, http.StatusBadRequest)
				return
			}
			for _, entry := range batch.Entries {
				select {
				case entries <- entry:
				default:
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer registry.Close()

	row := store.AgentConversation{
		Session: session, Project: project, Role: claim.RoleController, Token: claim.ControllerToken(project),
		Harness: runtime.BackendOmp, Location: "/sessions/" + session + ".jsonl",
		StartedAt: time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC), Source: store.ConversationRegistered,
	}
	log := slog.New(slog.DiscardHandler)
	mirror := answersMirror(registry.URL, "envoy-bearer", project, capabilityConversations{rows: []store.AgentConversation{row}}, log, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		mirror.Run(ctx, nil)
	}()
	var entry listenerwire.LegionAgentEntry
	select {
	case entry = <-entries:
	case <-time.After(20 * time.Second):
		cancel()
		<-done
		t.Fatal("the answers mirror wrote no registry entry")
	}
	cancel()
	<-done
	if entry.SessionID != session {
		t.Fatalf("the answers mirror wrote session %q, want %q", entry.SessionID, session)
	}
	if !slices.Contains(entry.Capabilities, listenerwire.AnswerKeyCapability) {
		t.Fatalf("the answers mirror's entry declares %q, want %q: a daemon whose reply client sends answer_key declares it", entry.Capabilities, listenerwire.AnswerKeyCapability)
	}

	replies := make(chan map[string]any, 1)
	dispatchServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, `{"error":"bad reply"}`, http.StatusBadRequest)
			return
		}
		select {
		case replies <- body:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer dispatchServer.Close()
	origin := listenerwire.AnswerOrigin{Recipient: "role:" + string(row.Token), Delivery: "delivery-1", Route: listenerwire.AnswerMessageReply, Origin: "message-1"}
	if !origin.Valid() {
		t.Fatalf("the test's answer origin %+v is not valid", origin)
	}
	replyCtx, replyCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer replyCancel()
	// The stand-in's answer may not be the shape Dispatch answers with; the test reads the request.
	_ = answersReplyDispatch(dispatchServer.URL, http.DefaultTransport, log).ReplyWithGrant(replyCtx, origin, 1, session, "the answer")
	var reply map[string]any
	select {
	case reply = <-replies:
	default:
		t.Fatal("the answers loop's Dispatch client posted no reply for the answer origin")
	}
	for field, want := range map[string]string{
		"answer_key":       origin.Key(),
		"answer_recipient": origin.Recipient,
		"answer_delivery":  origin.Delivery,
	} {
		if got, _ := reply[field].(string); got != want {
			t.Errorf("the daemon declares %s, and its reply to the answer origin carries %s %q, want %q",
				listenerwire.AnswerKeyCapability, field, got, want)
		}
	}
}
