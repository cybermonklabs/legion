package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/listenerwire"
)

func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	var failed *agentsocket.Error
	if !errors.As(err, &failed) || failed.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func TestRoleIsGrantedReplacedAndRestored(t *testing.T) {
	mux := http.NewServeMux()
	config := configFor(t, mux)
	var mu sync.Mutex
	holders := map[string]listenerwire.RoleHolder{}
	var claims []listenerwire.RoleSetRequest
	var releases []listenerwire.UnsubscribeRequest
	var topics []string
	roleTopic := func(role string) string { return "notifications.role." + role }
	mux.HandleFunc("POST /v1/interests/subscribe", func(w http.ResponseWriter, r *http.Request) {
		body := readBody[listenerwire.SubscribeRequest](t, r)
		mu.Lock()
		defer mu.Unlock()
		topics = slices.Clone(body.Topics)
		writeBody(t, w, http.StatusOK, registered(body.Topics...))
	})
	mux.HandleFunc("POST /v1/roles/set", func(w http.ResponseWriter, r *http.Request) {
		body := readBody[listenerwire.RoleSetRequest](t, r)
		mu.Lock()
		defer mu.Unlock()
		claims = append(claims, body)
		if body.Role == "held" {
			writeBody(t, w, http.StatusConflict, listenerwire.RoleRefusal{Holder: "different-session", Error: "another session holds it", Reason: "role_held"})
			return
		}
		epoch := uint64(len(claims))
		holders[body.Role] = listenerwire.RoleHolder{Holder: owner, ClientInstanceID: body.ClientInstanceID, Role: body.Role, HolderEpoch: epoch}
		writeBody(t, w, http.StatusOK, listenerwire.RoleSetResponse{Interest: interest(roleTopic(body.Role)), HolderEpoch: epoch, Warnings: []string{"claim warning"}})
	})
	mux.HandleFunc("GET /v1/roles/{role}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if held, ok := holders[r.PathValue("role")]; ok {
			writeBody(t, w, http.StatusOK, held)
			return
		}
		writeBody(t, w, http.StatusNotFound, listenerwire.RoleRefusal{Reason: "unclaimed"})
	})
	mux.HandleFunc("POST /v1/interests/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		body := readBody[listenerwire.UnsubscribeRequest](t, r)
		mu.Lock()
		defer mu.Unlock()
		releases = append(releases, body)
		for role := range holders {
			if slices.Contains(body.Topics, roleTopic(role)) {
				delete(holders, role)
			}
		}
		writeBody(t, w, http.StatusOK, listenerwire.UnsubscribeResponse{Removed: body.Topics})
	})
	endHandler(t, mux, func(string) {
		mu.Lock()
		defer mu.Unlock()
		clear(holders)
	})

	ctx := t.Context()
	first := open(t, config)
	input := request()
	if _, err := first.Register(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Follow(ctx, []string{kept}); err != nil {
		t.Fatal(err)
	}
	grant, err := first.Role(ctx, "_.first")
	if err != nil || grant.Role != "first" || grant.Released != "" || !slices.Equal(grant.Warnings, []string{"claim warning"}) {
		t.Fatalf("new role = %+v, %v", grant, err)
	}
	_, err = first.Role(ctx, "held")
	assertCode(t, err, "role_held")
	if view, err := first.Describe(ctx); err != nil || view.Role != "first" {
		t.Fatalf("after refusal: %+v, %v", view, err)
	}
	grant, err = first.Role(ctx, "second")
	if err != nil || grant.Role != "second" || grant.Released != "first" {
		t.Fatalf("replace role = %+v, %v", grant, err)
	}
	if err := first.End(ctx); err != nil {
		t.Fatal(err)
	}

	second := open(t, config)
	input.ClientInstanceID = "process-two"
	if _, err := second.Register(ctx, input); err != nil {
		t.Fatal(err)
	}
	view, err := second.Describe(ctx)
	if err != nil || view.Role != "second" || !slices.Contains(view.Topics, abi.Topic{Topic: kept, Source: "both"}) {
		t.Fatalf("restored view = %+v, %v", view, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(topics, []string{kept}) || len(claims) != 4 || claims[3].Role != "second" || !claims[3].Soft || claims[3].PreviousSessionID != owner || claims[3].ClientInstanceID != "process-two" {
		t.Fatalf("restored registration %v, claims %+v", topics, claims)
	}
	if len(releases) != 1 || !slices.Equal(releases[0].Topics, []string{roleTopic("first")}) || releases[0].ClientInstanceID != "process-one" || releases[0].HolderEpochs["first"] != 1 {
		t.Fatalf("old role release = %+v", releases)
	}
}

func TestFixedRoleRefusesReplacementBeforeCallingListener(t *testing.T) {
	mux := http.NewServeMux()
	config := configFor(t, mux)
	config.FixedRole = "_.fixed"
	mux.HandleFunc("POST /v1/interests/subscribe", func(w http.ResponseWriter, _ *http.Request) { writeBody(t, w, 200, registered()) })
	mux.HandleFunc("GET /v1/roles/fixed", func(w http.ResponseWriter, _ *http.Request) {
		writeBody(t, w, 200, listenerwire.RoleHolder{Role: "fixed", Holder: owner, ClientInstanceID: request().ClientInstanceID})
	})
	mux.HandleFunc("POST /v1/roles/set", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a fixed role sent %s", readBody[listenerwire.RoleSetRequest](t, r).Role)
		w.WriteHeader(http.StatusBadRequest)
	})
	registrar := open(t, config)
	if _, err := registrar.Register(t.Context(), request()); err != nil {
		t.Fatal(err)
	}
	_, err := registrar.Role(t.Context(), "other")
	assertCode(t, err, "role_fixed")
	grant, err := registrar.Role(t.Context(), "_.fixed")
	if err != nil || grant.Role != "fixed" || grant.Released != "" {
		t.Fatalf("same fixed role = %+v, %v", grant, err)
	}
}

func TestUnansweredRoleRetriesConditionally(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "conditional"
		if legacy {
			name = "method-not-allowed"
		}
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			config := configFor(t, mux)
			mux.HandleFunc("POST /v1/interests/subscribe", func(w http.ResponseWriter, _ *http.Request) { writeBody(t, w, 200, registered()) })
			var paths []string
			var mu sync.Mutex
			mux.HandleFunc("POST /v1/roles/{method}", func(w http.ResponseWriter, r *http.Request) {
				body := readBody[listenerwire.RoleSetRequest](t, r)
				mu.Lock()
				paths = append(paths, r.PathValue("method"))
				n := len(paths)
				mu.Unlock()
				if body.Role != "new" || body.ClientInstanceID != request().ClientInstanceID || body.SessionID != owner {
					t.Errorf("claim = %+v", body)
				}
				if n == 1 {
					w.WriteHeader(http.StatusOK)
					return
				}
				if r.PathValue("method") == "set-if-holder" {
					var expected string
					if json.Unmarshal(body.IfHolderSessionID, &expected) != nil || expected != owner {
						t.Errorf("conditional claim = %+v", body)
					}
					if legacy {
						w.WriteHeader(http.StatusMethodNotAllowed)
						return
					}
				} else if len(body.IfHolderSessionID) != 0 {
					t.Errorf("unconditional claim carries a condition: %+v", body)
				}
				writeBody(t, w, 200, listenerwire.RoleSetResponse{Interest: interest(), HolderEpoch: 5})
			})
			r := open(t, config)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if _, err := r.Register(ctx, request()); err != nil {
				t.Fatal(err)
			}
			grant, err := r.Role(ctx, "new")
			if err != nil || grant.Role != "new" {
				t.Fatalf("claim retry = %+v, %v", grant, err)
			}
			want := []string{"set", "set-if-holder"}
			if legacy {
				want = append(want, "set")
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(paths, want) {
				t.Fatalf("claims used %v, want %v", paths, want)
			}
		})
	}
}

func TestALostRoleIsToldToTheDelivery(t *testing.T) {
	mux := http.NewServeMux()
	config := configFor(t, mux)
	var mu sync.Mutex
	holder := owner
	registrations := make(chan struct{}, 16)
	mux.HandleFunc("POST /v1/interests/subscribe", func(w http.ResponseWriter, r *http.Request) {
		body := readBody[listenerwire.SubscribeRequest](t, r)
		writeBody(t, w, http.StatusOK, registered(body.Topics...))
		registrations <- struct{}{}
	})
	mux.HandleFunc("POST /v1/roles/set", func(w http.ResponseWriter, r *http.Request) {
		body := readBody[listenerwire.RoleSetRequest](t, r)
		mu.Lock()
		defer mu.Unlock()
		if holder != body.SessionID {
			writeBody(t, w, http.StatusConflict, listenerwire.RoleRefusal{Holder: holder, Error: "another session holds it", Reason: "role_held"})
			return
		}
		writeBody(t, w, http.StatusOK, listenerwire.RoleSetResponse{Interest: interest("notifications.role." + body.Role), HolderEpoch: 1})
	})
	mux.HandleFunc("GET /v1/roles/{role}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		writeBody(t, w, http.StatusOK, listenerwire.RoleHolder{Holder: holder, Role: r.PathValue("role"), HolderEpoch: 1})
	})
	endHandler(t, mux, nil)
	ended := make(chan string, 4)
	config.RoleEnded = func(role string) { ended <- role }
	registrar := open(t, config)
	ctx := t.Context()
	if _, err := registrar.Register(ctx, request()); err != nil {
		t.Fatal(err)
	}
	<-registrations
	if grant, err := registrar.Role(ctx, "reviewer"); err != nil || grant.Role != "reviewer" {
		t.Fatalf("claim = %+v, %v", grant, err)
	}
	registrar.Refresh()
	select {
	case <-registrations:
	case <-time.After(2 * time.Second):
		t.Fatal("the refresh did not register")
	}
	registrar.Refresh()
	select {
	case <-registrations:
	case <-time.After(2 * time.Second):
		t.Fatal("the second refresh did not register")
	}
	select {
	case role := <-ended:
		t.Fatalf("the delivery was told that the held role %s ended", role)
	default:
	}
	mu.Lock()
	holder = "different-session"
	mu.Unlock()
	registrar.Refresh()
	select {
	case role := <-ended:
		if role != "reviewer" {
			t.Fatalf("the delivery was told that the role %q ended; the session lost reviewer", role)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the delivery was not told that the session lost its role")
	}
}
