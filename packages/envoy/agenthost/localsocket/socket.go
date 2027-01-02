// Package localsocket serves the Envoy command’s local terminal interface.
package localsocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	conversationWait = 10 * time.Second
	recentMost       = 50
	unreadable       = "the request cannot be read"
)

// Binding holds the registrar and inbox of one terminal conversation.
// Close Ready when the conversation has started. A nil Ready means it has already started.
// Recent returns up to the requested number of messages, newest first.
type Binding struct {
	Ready     <-chan struct{}
	Registrar abi.Registrar
	Recent    func(limit int) []abi.Message
}

// Fault is a local contract refusal returned by the registrar. The socket maps Code to HTTP status.
// Detail is the text given to the caller.
type Fault = agentsocket.Error

// Start binds path to sessionKey and serves until ctx ends. The key is set by the host when it
// creates the socket. Each request uses that key to find its conversation, including after rebind.
func Start(ctx context.Context, path, sessionKey string, resolve func(string) Binding) error {
	if err := removeStaleSocket(ctx, path); err != nil {
		return err
	}
	listener, err := new(net.ListenConfig).Listen(ctx, "unix", path)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: routes(func() Binding { return resolve(sessionKey) }), ReadHeaderTimeout: 30 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	go func() {
		defer stop()
		_ = server.Serve(listener)
	}()
	return nil
}

func removeStaleSocket(ctx context.Context, path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s is not a Unix socket", path)
	}
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", path)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("Unix socket %s already has a listener", path)
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		err = os.Remove(path)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

type route func(*http.Request, Binding) (any, error)

func routes(resolve func() Binding) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /session", handler(resolve, describe))
	mux.HandleFunc("POST /subscribe", handler(resolve, subscribe))
	mux.HandleFunc("POST /unsubscribe", handler(resolve, unsubscribe))
	mux.HandleFunc("POST /role", handler(resolve, takeRole))
	mux.HandleFunc("GET /inbox", handler(resolve, inbox))
	return mux
}

func handler(resolve func() Binding, act route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		binding := resolve()
		var answer any
		var err error
		if binding.Ready != nil || binding.Registrar == nil {
			wait := time.NewTimer(conversationWait)
			defer wait.Stop()
			select {
			case <-binding.Ready:
				binding = resolve()
			case <-r.Context().Done():
				return
			case <-wait.C:
				err = noSession()
			}
		}
		if err == nil && binding.Registrar == nil {
			err = noSession()
		}
		if err == nil {
			answer, err = act(r, binding)
		}
		status := http.StatusOK
		if err != nil {
			var fault *Fault
			if errors.As(err, &fault) {
				status = faultStatus(fault.Code)
			} else {
				status = http.StatusInternalServerError
				fault = &Fault{Code: "failed", Detail: err.Error()}
			}
			answer = struct {
				Code   string `json:"code"`
				Detail string `json:"error"`
			}{Code: fault.Code, Detail: fault.Detail}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(answer)
	}
}

func faultStatus(code string) int {
	switch code {
	case "invalid":
		return http.StatusBadRequest
	case "refused":
		return http.StatusForbidden
	case "role_held", "role_fixed":
		return http.StatusConflict
	case "no_session", "not_connected":
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func describe(r *http.Request, binding Binding) (any, error) {
	view, err := binding.Registrar.Describe(r.Context())
	if err == nil && view.Session == "" {
		return nil, noSession()
	}
	view.Topics = array(view.Topics)
	view.Refused = array(view.Refused)
	return view, err
}

func noSession() error {
	return &Fault{Code: "no_session", Detail: "the agent has no conversation yet"}
}

func read(r *http.Request, into any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return invalid(unreadable)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return invalid(unreadable)
	}
	return nil
}

func invalid(detail string) error { return &Fault{Code: "invalid", Detail: detail} }

func readTopics(r *http.Request) ([]string, error) {
	var body *struct {
		Topics []string `json:"topics"`
	}
	if err := read(r, &body); err != nil {
		return nil, err
	}
	if body == nil {
		return nil, invalid(unreadable)
	}
	var named []string
	for _, topic := range body.Topics {
		if !wellFormed(topic) {
			return nil, invalid(topic + " is not a topic name")
		}
		if first, _, _ := strings.Cut(topic, "."); slices.Contains(contracts.ShortTopicNamespaces, first) {
			topic = "notifications." + topic
		}
		if !slices.Contains(named, topic) {
			named = append(named, topic)
		}
	}
	return named, nil
}

func wellFormed(topic string) bool {
	tokens := strings.Split(topic, ".")
	for i, token := range tokens {
		if token != "*" && (token != ">" || i != len(tokens)-1) && !native.ValidSubjectToken(token) {
			return false
		}
	}
	return true
}

func subscribe(r *http.Request, binding Binding) (any, error) {
	topics, err := readTopics(r)
	if err != nil {
		return nil, err
	}
	if len(topics) == 0 {
		return nil, invalid("name at least one topic")
	}
	for _, topic := range topics {
		if strings.HasPrefix(topic, contracts.RoleTopicPrefix) {
			return nil, invalid(topic + " is a role's topic: its mail goes to who has the role, so take the role")
		}
		if strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
			view, err := binding.Registrar.Describe(r.Context())
			if err != nil {
				return nil, err
			}
			if topic != contracts.AgentTopicPrefix+view.Session {
				return nil, invalid(topic + " is another agent's inbox: its mail goes to that agent only")
			}
		}
	}
	answer, err := binding.Registrar.Follow(r.Context(), topics)
	answer.Added = array(answer.Added)
	answer.Already = array(answer.Already)
	answer.Refused = array(answer.Refused)
	answer.Warnings = array(answer.Warnings)
	return answer, err
}

func unsubscribe(r *http.Request, binding Binding) (any, error) {
	topics, err := readTopics(r)
	if err != nil {
		return nil, err
	}
	answer, err := binding.Registrar.Unfollow(r.Context(), topics)
	answer.Removed = array(answer.Removed)
	answer.Kept = array(answer.Kept)
	return answer, err
}

func takeRole(r *http.Request, binding Binding) (any, error) {
	var body struct {
		Role string `json:"role"`
	}
	if err := read(r, &body); err != nil {
		return nil, err
	}
	role, err := contracts.RoleClaimOf(body.Role)
	if err != nil || !native.ValidRole(role.Role) {
		return nil, invalid(body.Role + " is not a role name")
	}
	answer, err := binding.Registrar.Role(r.Context(), body.Role)
	answer.Warnings = array(answer.Warnings)
	return answer, err
}

func inbox(r *http.Request, binding Binding) (any, error) {
	limit := recentMost
	if asked := r.URL.Query().Get("limit"); asked != "" {
		var err error
		limit, err = strconv.Atoi(asked)
		if err != nil || limit < 1 {
			return nil, invalid(unreadable)
		}
		limit = min(limit, recentMost)
	}
	var messages []abi.Message
	if binding.Recent != nil {
		messages = binding.Recent(limit)
	}
	return struct {
		Messages []abi.Message `json:"messages"`
	}{Messages: array(messages)}, nil
}

func array[S ~[]E, E any](items S) S {
	if items == nil {
		return S{}
	}
	return items
}
