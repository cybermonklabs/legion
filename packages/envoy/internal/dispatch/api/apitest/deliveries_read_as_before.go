//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

type ReadAsBeforeShape struct {
	Row  string          `json:"row"`
	Body json.RawMessage `json:"body"`
}

type ReadAsBeforeCommentReads struct {
	V1, V2 map[string]json.RawMessage
}

func ReadDecoded[T any](t *testing.T, handler http.Handler, target string) T {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return DecodeBody[T](t, response)
}

func EncodeReadAsBefore(t *testing.T, entry any) []byte {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("  ", "  ")
	if err := encoder.Encode(entry); err != nil {
		t.Fatalf("encode a golden entry: %v", err)
	}
	return normalizeEventIDs(normalizeReadAsBefore(withoutReleaseOneDeliveryMembers(bytes.TrimSuffix(encoded.Bytes(), []byte("\n")))))
}

var releaseOneDeliveryMembers = []string{
	`"requested_by":`, `"accepted_at":`, `"accepted_as":`, `"withdrawn_at":`, `"urgency":`, `"connected_only":`, `"command_outcome":`,
}

func withoutReleaseOneDeliveryMembers(encoded []byte) []byte {
	lines := strings.Split(string(encoded), "\n")
	kept := make([]string, 0, len(lines))
	attempt := ""
	for index := 0; index < len(lines); index++ {
		line := lines[index]
		trimmed := strings.TrimLeft(line, " ")
		indent := line[:len(line)-len(trimmed)]
		switch {
		case strings.HasPrefix(trimmed, `"comment_id":`):
			attempt = indent
		case attempt != "" && len(indent) < len(attempt):
			attempt = ""
		}
		if attempt == "" || indent != attempt || !slices.ContainsFunc(releaseOneDeliveryMembers, func(member string) bool {
			return strings.HasPrefix(trimmed, member)
		}) {
			kept = append(kept, line)
			continue
		}
		if strings.HasSuffix(trimmed, "{") || strings.HasSuffix(trimmed, "[") {
			for index+1 < len(lines) {
				index++
				if next := lines[index]; strings.HasPrefix(next, indent) && !strings.HasPrefix(next, indent+" ") {
					break
				}
			}
		}
		if index+1 < len(lines) && strings.HasPrefix(strings.TrimLeft(lines[index+1], " "), "}") && len(kept) > 0 {
			kept[len(kept)-1] = strings.TrimSuffix(kept[len(kept)-1], ",")
		}
	}
	return []byte(strings.Join(kept, "\n"))
}

var (
	readAsBeforeEventIDs = regexp.MustCompile(`"event_ids": \[([^\]]*)\]`)
	readAsBeforeNumber   = regexp.MustCompile(`\d+`)
)

func normalizeEventIDs(encoded []byte) []byte {
	places := map[string]int{}
	return readAsBeforeEventIDs.ReplaceAllFunc(encoded, func(list []byte) []byte {
		return readAsBeforeNumber.ReplaceAllFunc(list, func(id []byte) []byte {
			place, seen := places[string(id)]
			if !seen {
				place = len(places) + 1
				places[string(id)] = place
			}
			return fmt.Appendf(nil, "%d", place)
		})
	})
}

var readAsBeforeVarying = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` +
	`|\b([0-9a-f]{32})\b` +
	`|(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))`)

var readAsBeforeVaryingKinds = []string{1: "uuid", 2: "envelope", 3: "time"}

func normalizeReadAsBefore(encoded []byte) []byte {
	epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	placeholders := map[string]string{}
	counts := map[string]int{}
	var normalized []byte
	last := 0
	for _, match := range readAsBeforeVarying.FindAllSubmatchIndex(encoded, -1) {
		for group := 1; group < len(readAsBeforeVaryingKinds); group++ {
			start, end := match[2*group], match[2*group+1]
			if start < 0 {
				continue
			}
			kind, value := readAsBeforeVaryingKinds[group], string(encoded[start:end])
			stand, known := placeholders[kind+" "+value]
			if !known {
				counts[kind]++
				switch kind {
				case "uuid":
					stand = fmt.Sprintf("00000000-0000-4000-8000-%012d", counts[kind])
				case "envelope":
					stand = fmt.Sprintf("%032d", counts[kind])
				default:
					stand = epoch.Add(time.Duration(counts[kind]) * time.Second).Format(time.RFC3339)
				}
				placeholders[kind+" "+value] = stand
			}
			normalized = append(normalized, encoded[last:start]...)
			normalized = append(normalized, stand...)
			last = end
			break
		}
	}
	return append(normalized, encoded[last:]...)
}

const ReadAsBeforeLastSeen = 1762000000000

const (
	ReadAsBeforeStopped      = "stopped"
	ReadAsBeforeGone         = "gone"
	ReadAsBeforeUnreadable   = "unreadable"
	ReadAsBeforeEnded        = "ended"
	ReadAsBeforeUnresponsive = "unresponsive"
)

const (
	ReadAsBeforeNoReceiver       = "no_receiver"
	ReadAsBeforeAnswersStopped   = "stopped"
	ReadAsBeforeDuplicate        = "duplicate"
	ReadAsBeforeDuplicateStopped = "duplicate of a stopped session"
	ReadAsBeforeKept             = "kept"
	ReadAsBeforeNoLiveSession    = "no live session"
	ReadAsBeforeRoleNotKept      = "role not kept"
	ReadAsBeforeOutage           = "outage"
	ReadAsBeforeMaybeStored      = "maybe stored"
	ReadAsBeforeModeRefused      = "mode refused"
	ReadAsBeforeOtherAnswer      = "other"
	ReadAsBeforeOncePerKey       = "once per key"
	ReadAsBeforeSilent           = "silent"
)

type ReadAsBeforeSession struct {
	Title        string
	Capabilities []string
	Registry     string
	Answer       string
}

type ReadAsBeforeListener struct {
	Url      string
	sessions map[string]ReadAsBeforeSession
	roles    map[string]string
	Calls    ListenerCalls

	mu         sync.Mutex
	gates      map[string]chan struct{}
	stalls     []readAsBeforeStall
	keys       map[string]bool
	successors map[string]ReadAsBeforeSuccessors
	registries map[string]string
	nextReads  map[string][]readAsBeforeRead
}

type readAsBeforeRead struct {
	registry string
	after    time.Duration
}

type ReadAsBeforeSuccessors struct {
	Successors  []string
	Principal   string
	Unavailable bool
}

func (l *ReadAsBeforeListener) NameSuccessors(session string, answer ReadAsBeforeSuccessors) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.successors[session] = answer
}

// AnswerRegistry makes the listener answer each later registry read of session as registry, one of
// the ReadAsBefore registry values, or as a running session where registry is empty.
func (l *ReadAsBeforeListener) AnswerRegistry(session, registry string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.registries[session] = registry
}

// AnswerNextReads makes the listener answer the next registry reads of session, one each, as
// registries, before it goes back to its standing answer.
func (l *ReadAsBeforeListener) AnswerNextReads(session string, registries ...string) {
	for _, registry := range registries {
		l.AnswerNextReadAfter(session, registry, 0)
	}
}

// AnswerNextReadAfter makes the listener answer the next registry read of session as registry, after
// it waits for after.
func (l *ReadAsBeforeListener) AnswerNextReadAfter(session, registry string, after time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nextReads[session] = append(l.nextReads[session], readAsBeforeRead{registry: registry, after: after})
}

type readAsBeforeStall struct {
	body    string
	attempt int
	release chan struct{}
}

func NewReadAsBeforeListener(t *testing.T, sessions map[string]ReadAsBeforeSession, roles map[string]string) *ReadAsBeforeListener {
	t.Helper()
	listener := &ReadAsBeforeListener{sessions: sessions, roles: roles, gates: map[string]chan struct{}{}, keys: map[string]bool{},
		successors: map[string]ReadAsBeforeSuccessors{}, registries: map[string]string{}, nextReads: map[string][]readAsBeforeRead{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer listener.Calls.Took()()
		if r.Method == http.MethodGet {
			listener.mu.Lock()
			gate := listener.gates[r.URL.Path]
			listener.mu.Unlock()
			if gate != nil {
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
			}
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			listener.writeRegistry(w, r)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			listener.writeRole(w, strings.TrimPrefix(r.URL.Path, "/v1/roles/"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			rows := []map[string]any{}
			for id, session := range sessions {
				if session.Registry == "" {
					rows = append(rows, ReadAsBeforeLiveRow(id, session.Title, session.Capabilities))
				}
			}
			_ = json.NewEncoder(w).Encode(rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sessions/") && strings.HasSuffix(r.URL.Path, "/successors"):
			listener.writeSuccessors(w, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/successors"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			listener.writeSend(t, w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, server.Close)
	listener.Url = server.URL
	return listener
}

func ReadAsBeforeLiveRow(id, title string, capabilities []string) map[string]any {
	return map[string]any{
		"session_id": id, "title": title, "machine_id": "m1", "host": "m1",
		"capabilities": capabilities, "topics": []string{}, "roles": []string{},
		"last_seen": ReadAsBeforeLastSeen, "state": envoy.StateLive,
	}
}

func (l *ReadAsBeforeListener) writeRegistry(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
	session, known := l.sessions[id]
	withStopped := slices.Contains(strings.Split(r.URL.Query().Get("include"), ","), envoy.StateStopped)
	l.mu.Lock()
	if registry, set := l.registries[id]; set {
		session.Registry, known = registry, true
	}
	var after time.Duration
	if next := l.nextReads[id]; len(next) > 0 && !withStopped {
		session.Registry, known, after = next[0].registry, true, next[0].after
		l.nextReads[id] = next[1:]
	}
	l.mu.Unlock()
	if after > 0 {
		select {
		case <-r.Context().Done():
		case <-time.After(after):
		}
	}
	switch {
	case session.Registry == ReadAsBeforeUnreadable:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"service starting"}`))
	case !known || session.Registry == ReadAsBeforeGone || (session.Registry == ReadAsBeforeStopped && !withStopped):
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ` + id + `","state":"gone"}`))
	case session.Registry == ReadAsBeforeStopped:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": id, "state": envoy.StateStopped, "last_seen": ReadAsBeforeLastSeen,
			"title": session.Title, "capabilities": session.Capabilities, "topics": []string{},
		})
	case session.Registry == ReadAsBeforeEnded, session.Registry == ReadAsBeforeUnresponsive:
		row := ReadAsBeforeLiveRow(id, session.Title, session.Capabilities)
		row["state"] = envoy.StateUnresponsive
		if session.Registry == ReadAsBeforeEnded {
			row["state"] = envoy.StateGone
		}
		_ = json.NewEncoder(w).Encode(row)
	default:
		_ = json.NewEncoder(w).Encode(ReadAsBeforeLiveRow(id, session.Title, session.Capabilities))
	}
}

func (l *ReadAsBeforeListener) writeRole(w http.ResponseWriter, role string) {
	holder, held := l.roles[role]
	if !held {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no holder for role ` + role + `","reason":"unclaimed"}`))
		return
	}
	session := l.sessions[holder]
	_ = json.NewEncoder(w).Encode(map[string]any{
		"role": role, "holder": holder, "title": session.Title, "capabilities": session.Capabilities,
		"holder_state": envoy.StateLive, "last_seen": ReadAsBeforeLastSeen,
	})
}

func (l *ReadAsBeforeListener) writeSuccessors(w http.ResponseWriter, session string) {
	l.mu.Lock()
	answer, named := l.successors[session]
	l.mu.Unlock()
	switch {
	case !named:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no session ` + session + `"}`))
	case answer.Unavailable:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"the known-session store did not answer"}`))
	default:
		_ = json.NewEncoder(w).Encode(listenerwire.SessionSuccessors{
			SessionID: session, Principal: answer.Principal, Successors: answer.Successors,
		})
	}
}

func (l *ReadAsBeforeListener) writeSend(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var send listenerwire.SendRequest
	if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
		t.Errorf("decode a send: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	attempt := 0
	if send.Payload != nil {
		var frame struct {
			Delivery struct {
				Attempt int `json:"attempt"`
			} `json:"delivery"`
		}
		if err := json.Unmarshal([]byte(*send.Payload), &frame); err != nil {
			t.Errorf("decode the frame of a send: %v", err)
		}
		attempt = frame.Delivery.Attempt
	}
	if release := l.stalled(send.Message, attempt); release != nil {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
	}
	target := send.TargetSession
	session := l.sessions[target]
	if send.ConnectedOnly && session.Registry == ReadAsBeforeStopped {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"the session is stopped"}`))
		return
	}
	envelope := "envelope-" + target + "-" + strconv.Itoa(attempt)
	answer := map[string]any{
		"event_id": envelope, "recipient": target, "recipient_state": envoy.StateLive, "state": envoy.SendStateConnected,
	}
	switch session.Answer {
	case ReadAsBeforeNoReceiver:
		answer["state"] = "no_receiver"
		delete(answer, "recipient_state")
	case ReadAsBeforeAnswersStopped:
		answer["state"], answer["recipient_state"] = envoy.SendStateStopped, envoy.StateGone
	case ReadAsBeforeDuplicate:
		answer["duplicate"] = true
	case ReadAsBeforeDuplicateStopped:
		answer["state"], answer["recipient_state"], answer["duplicate"] = envoy.SendStateStopped, envoy.StateGone, true
	case ReadAsBeforeOncePerKey:
		l.mu.Lock()
		repeat := l.keys[target+" "+send.IdempotencyKey]
		l.keys[target+" "+send.IdempotencyKey] = true
		l.mu.Unlock()
		if repeat {
			answer["duplicate"] = true
		}
	case ReadAsBeforeKept:
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": "kept-" + envelope, "recipient": target, "holder": "s-took-the-role",
			"kept": true, "kept_until": ReadAsBeforeLastSeen,
		})
		return
	case ReadAsBeforeNoLiveSession:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ` + target + `","state":"gone"}`))
		return
	case ReadAsBeforeRoleNotKept:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "no holder for role " + send.Role + "; nothing was kept, because the send names no source_session: " +
				"a kept copy that no session took within its hour would expire with no notice to its sender",
			"reason": "unclaimed", "code": listenerwire.CodeRoleNotKept,
		})
		return
	case ReadAsBeforeOutage:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"service starting"}`))
		return
	case ReadAsBeforeMaybeStored:
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "the stream did not acknowledge the publish", "code": listenerwire.CodeMaybeStored,
		})
		return
	case ReadAsBeforeModeRefused:
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"session ` + target + ` (` + session.Title + `) does not advertise steer"}`))
		return
	case ReadAsBeforeOtherAnswer:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"message is required"}`))
		return
	case ReadAsBeforeSilent:
		defer l.Calls.Holding()()
		<-r.Context().Done()
		return
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (l *ReadAsBeforeListener) HoldLookups(t *testing.T, path string) func() {
	t.Helper()
	gate := make(chan struct{})
	l.mu.Lock()
	l.gates[path] = gate
	l.mu.Unlock()
	release := sync.OnceFunc(func() {
		l.mu.Lock()
		delete(l.gates, path)
		l.mu.Unlock()
		close(gate)
	})
	testcleanup.Add(t, release)
	return release
}

func (l *ReadAsBeforeListener) Stall(t *testing.T, body string, attempt int) func() {
	t.Helper()
	stall := readAsBeforeStall{body: body, attempt: attempt, release: make(chan struct{})}
	l.mu.Lock()
	l.stalls = append(l.stalls, stall)
	l.mu.Unlock()
	release := sync.OnceFunc(func() { close(stall.release) })
	testcleanup.Add(t, release)
	return release
}

func (l *ReadAsBeforeListener) stalled(body string, attempt int) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, stall := range l.stalls {
		if stall.body == body && (stall.attempt == 0 || stall.attempt == attempt) {
			return stall.release
		}
	}
	return nil
}
