package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/lonecr"
)

func TestDeliveryDiagnosticAndReceiptPrepareTheirOwnTitle(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, title, shown string
	}{
		{"ordinary", "planner alpha beta", "planner alpha beta"},
		{"lf", "planner alpha\nbeta", "planner alpha\nbeta"},
		{"crlf", "planner alpha\r\nbeta", "planner alpha\r\nbeta"},
		{"literal backslash r", `planner alpha\rbeta`, `planner alpha\rbeta`},
		{"leading", "\rplanner alpha beta", "\nplanner alpha beta"},
		{"interior", "planner alpha\rbeta", "planner alpha\nbeta"},
		{"trailing", "planner alpha beta\r", "planner alpha beta\n"},
		{"mixed", "planner alpha\r\nbeta\rgamma", "planner alpha\r\nbeta\ngamma"},
	} {
		t.Run(form.name, func(t *testing.T) {
			for _, id := range []struct{ raw, shown string }{
				{"target", "target"},
				{"legacy-alpha\rbeta", lonecr.LoneCRWords},
			} {
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/v1/registry/requested-target" {
						t.Error("diagnostic preparation changed the lookup")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"session_id": id.raw, "title": form.title, "state": "live", "capabilities": []string{"btw"}})
				}))
				s := &server{deps: Deps{Envoy: envoy.New(listener.URL)}}
				resolved := s.resolveDeliveryTarget(t.Context(), model.Route{Kind: "session", ID: "requested-target"}, "steer")
				listener.Close()
				if resolved.resolveError != fmt.Sprintf("session %s (%s) does not advertise steer", id.shown, form.shown) || resolved.sessionID != id.raw || resolved.title != form.title {
					t.Fatal("delivery diagnostic changed typed identity or title, or did not prepare its components")
				}
				key, failure := "TEST-1", "fixed refusal"
				message := model.Message{ID: "message-id", IssueKey: &key}
				attempt := model.MessageDelivery{MessageID: "message-id", Attempt: 3, Delivery: "steer", SessionID: id.raw, State: "failed", Duplicate: true, Error: &failure}
				event := messageDeliveryReceipt(message, model.Actor{Kind: "session", ID: "actor"}, attempt, form.title)
				payload, ok := event.Payload.(model.MessageDeliveryEventPayload)
				if !ok || event.Type != "message.delivery" || payload.Title != form.shown || payload.SessionID != id.raw || payload.MessageID != "message-id" || payload.Attempt != 3 || payload.Delivery != "steer" || payload.State != "failed" || !payload.Duplicate || payload.Error != failure || payload.Target != "" {
					t.Fatal("receipt did not prepare only its title at the shared builder")
				}
			}
		})
	}
}

func TestReplyLookupDiagnosticKeepsStoredTargets(t *testing.T) {
	t.Parallel()
	for _, form := range []struct{ name, raw, shown string }{
		{"ordinary", "legacy-alpha-beta", "legacy-alpha-beta"},
		{"lf", "legacy-alpha\nbeta", "legacy-alpha\nbeta"},
		{"crlf", "legacy-alpha\r\nbeta", "legacy-alpha\r\nbeta"},
		{"literal backslash r", `legacy-alpha\rbeta`, `legacy-alpha\rbeta`},
		{"leading", "\rlegacy-alpha-beta", lonecr.LoneCRWords},
		{"interior", "legacy-alpha\rbeta", lonecr.LoneCRWords},
		{"trailing", "legacy-alpha-beta\r", lonecr.LoneCRWords},
		{"mixed", "legacy-alpha\r\nbeta\rgamma", lonecr.LoneCRWords},
	} {
		t.Run(form.name, func(t *testing.T) {
			for _, pending := range []bool{false, true} {
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.EscapedPath() != "/v1/sessions/"+url.PathEscape(form.raw)+"/successors" {
						t.Error("reply lookup changed its stored target")
					}
					if pending {
						_ = json.NewEncoder(w).Encode(map[string]bool{"read_pending": true})
					} else {
						w.WriteHeader(http.StatusServiceUnavailable)
						_ = json.NewEncoder(w).Encode(map[string]string{"error": "service unavailable"})
					}
				}))
				s := &server{deps: Deps{Envoy: envoy.New(listener.URL)}}
				target := form.raw
				verdict, err := s.lookUpRoleHolderReply(t.Context(), "session:original", &target, model.Actor{Kind: "session", ID: "replying"}, "")
				listener.Close()
				var refusal *apiError
				if !errors.As(err, &refusal) || refusal.code != apicode.EnvoyUnavailable || verdict.named || verdict.route != "session:original" || target != form.raw {
					t.Fatal("diagnostic preparation changed the reply refusal or its original route and session")
				}
				words := "the Envoy listener did not say which sessions replaced " + form.shown
				if pending {
					words = "the Envoy listener cannot yet read which sessions replaced " + form.shown
				}
				if !strings.HasPrefix(err.Error(), words) {
					t.Fatal("reply refusal did not protect the stored session identifier")
				}
			}
		})
	}
}
