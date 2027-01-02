//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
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

// ReadAsBeforeLastSeen is the time that the listener names in its answers about roles, and when a stopped session
// was last seen.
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
	*envoytest.Envoy
	sessions map[string]ReadAsBeforeSession
	Calls    ListenerCalls

	mu     sync.Mutex
	gates  map[string]chan struct{}
	stalls []readAsBeforeStall

	unreadSuccessors map[string]bool
	registries       map[string]string
	nextReads        map[string][]readAsBeforeRead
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
	l.Replace(session, answer.Principal, answer.Successors...)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.unreadSuccessors[session] = answer.Unavailable
}

// AnswerRegistry makes the listener answer each later registry read of session as registry, one of
// the ReadAsBefore registry values, or as a running session where registry is empty.
func (l *ReadAsBeforeListener) AnswerRegistry(session, registry string) {
	l.mu.Lock()
	l.registries[session] = registry
	l.mu.Unlock()
	l.stand(session, registry)
}

func (l *ReadAsBeforeListener) stand(id, registry string) {
	session := l.sessions[id]
	row := envoytest.Live(id, session.Title, session.Capabilities...)
	switch registry {
	case ReadAsBeforeGone, ReadAsBeforeEnded:
		l.Forget(id)
		return
	case ReadAsBeforeStopped:
		row = envoytest.Stopped(id, session.Title, time.UnixMilli(ReadAsBeforeLastSeen), session.Capabilities...)
	case ReadAsBeforeUnresponsive:
		row = envoytest.Away(id, session.Title, time.Now(), session.Capabilities...)
	}
	row.MachineID, row.Host = "m1", "m1"
	l.Set(row)
}

func (l *ReadAsBeforeListener) unreadable(session string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.registries[session] == ReadAsBeforeUnreadable
}

func (l *ReadAsBeforeListener) takeNextReads(ctx context.Context, sessions []string) error {
	for _, session := range sessions {
		l.mu.Lock()
		registry, known := l.registries[session]
		queued, queues := l.nextReads[session]
		var after time.Duration
		if len(queued) > 0 {
			registry, after, l.nextReads[session] = queued[0].registry, queued[0].after, queued[1:]
		}
		l.mu.Unlock()
		if !queues || !known && len(queued) == 0 {
			continue
		}
		if after > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(after):
			}
		}
		l.stand(session, registry)
	}
	return nil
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
	listener := &ReadAsBeforeListener{Envoy: envoytest.New(t), sessions: sessions, gates: map[string]chan struct{}{},
		unreadSuccessors: map[string]bool{}, registries: map[string]string{}, nextReads: map[string][]readAsBeforeRead{}}
	for id, session := range sessions {
		listener.AnswerRegistry(id, session.Registry)
		if session.Answer == ReadAsBeforeDuplicate || session.Answer == ReadAsBeforeDuplicateStopped {
			listener.AlreadyHolds(id)
		}
	}
	for role, holder := range roles {
		listener.Hold(role, holder)
	}
	listener.Around(listener.Calls.Took)
	listener.Before(func(ctx context.Context, call envoytest.Call) error {
		if err := listener.wait(ctx, listener.gateOf(call)); err != nil {
			return err
		}
		if call.Ask == envoytest.AskPresent {
			if err := listener.takeNextReads(ctx, call.Sessions); err != nil {
				return err
			}
		}
		if call.LooksUp("") && slices.ContainsFunc(call.Sessions, listener.unreadable) {
			return envoytest.Unavailable("no responders")
		}
		if call.Ask == envoytest.AskSuccessors && listener.successorsUnread(call.Sessions[0]) {
			return envoytest.Unavailable("the known-session store did not answer")
		}
		if !call.Sends() {
			return nil
		}
		if err := listener.wait(ctx, listener.stalled(call.Send.Text, attemptOfSend(t, *call.Send))); err != nil {
			return err
		}
		if call.Ask == envoytest.AskResolve {
			switch sessions[call.Send.Session].Answer {
			case ReadAsBeforeNoReceiver:
				return envoytest.Outcome(listenerwire.DispatchOutcomeNoReceiver, "")
			case ReadAsBeforeAnswersStopped, ReadAsBeforeDuplicateStopped:
				if sessions[call.Send.Session].Registry != ReadAsBeforeStopped {
					return envoytest.Outcome(listenerwire.DispatchOutcomeStopped, "")
				}
			}
		}
		if call.Ask == envoytest.AskRoleSend {
			return listener.roleRefusal(call.Send.Session)
		}
		return listener.refusal(call.Send.Session)
	})
	listener.Landed(func(ctx context.Context, send envoytest.Send) error {
		switch sessions[send.Session].Answer {
		case ReadAsBeforeKept:
			if send.Role != "" {
				return envoytest.RoleAnswer(rolesend.Answer{Outcome: rolesend.Stored, EventID: send.EventID})
			}
		case ReadAsBeforeMaybeStored:
			return envoytest.Unacknowledged()
		case ReadAsBeforeSilent:
			defer listener.Calls.Holding()()
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	return listener
}

func attemptOfSend(t *testing.T, send envoytest.Send) int {
	t.Helper()
	var frame struct {
		Delivery struct {
			Attempt int `json:"attempt"`
		} `json:"delivery"`
	}
	if send.Payload != "" {
		if err := json.Unmarshal([]byte(send.Payload), &frame); err != nil {
			t.Errorf("decode the frame of a send: %v", err)
		}
	}
	return frame.Delivery.Attempt
}

func (l *ReadAsBeforeListener) refusal(session string) error {
	switch l.sessions[session].Answer {
	case ReadAsBeforeNoLiveSession:
		return envoytest.NoSession(session)
	case ReadAsBeforeOutage:
		return envoytest.Unavailable("no responders")
	case ReadAsBeforeModeRefused:
		return envoytest.Refused("session " + session + " (" + l.sessions[session].Title + ") does not advertise steer")
	case ReadAsBeforeOtherAnswer:
		return envoytest.BadRequest("message is required")
	}
	return nil
}

func (l *ReadAsBeforeListener) roleRefusal(session string) error {
	switch l.sessions[session].Answer {
	case ReadAsBeforeNoLiveSession, ReadAsBeforeRoleNotKept:
		return envoytest.RoleAnswer(rolesend.Answer{Outcome: rolesend.Refused, Reason: roleholder.Unclaimed})
	case ReadAsBeforeModeRefused:
		return envoytest.RoleAnswer(rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.ForbiddenMode})
	}
	return l.refusal(session)
}

func (l *ReadAsBeforeListener) successorsUnread(session string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.unreadSuccessors[session]
}

func (l *ReadAsBeforeListener) wait(ctx context.Context, held <-chan struct{}) error {
	if held == nil {
		return nil
	}
	select {
	case <-held:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *ReadAsBeforeListener) gateOf(call envoytest.Call) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	for target, gate := range l.gates {
		if session, isSession := strings.CutPrefix(target, "session:"); isSession && call.LooksUp(session) || call.Ask == envoytest.AskRole && target == "role:"+call.Role {
			return gate
		}
	}
	return nil
}

// HoldLookups holds each question what target is, until release.
func (l *ReadAsBeforeListener) HoldLookups(t *testing.T, target string) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	l.mu.Lock()
	l.gates[target] = gate
	l.mu.Unlock()
	release = sync.OnceFunc(func() {
		l.mu.Lock()
		delete(l.gates, target)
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
