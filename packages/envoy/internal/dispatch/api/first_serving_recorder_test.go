package api

import (
	"bufio"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

var removalChangeForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

type recordedRequest struct {
	subject string
	reply   string
	body    []byte
	at      time.Time
	removal listenerwire.CatchupDispatchUnfollowRequest
}

type recordedAnswer struct {
	change       string
	noResponders bool
	body         []byte
}

type answerRule struct {
	drop bool
	hold time.Duration
}

type awaitedAnswer struct {
	request recordedRequest
	rule    answerRule
}

type removalRecorder struct {
	listener net.Listener
	target   string
	url      string
	unfollow string

	mu        sync.Mutex
	closed    bool
	conns     map[net.Conn]struct{}
	awaited   map[string]awaitedAnswer
	removals  []recordedRequest
	probes    []recordedRequest
	answers   []recordedAnswer
	rule      func(recordedRequest) answerRule
	onRemoval func(recordedRequest)
}

func startRemovalRecorder(t *testing.T, target, identity string) *removalRecorder {
	t.Helper()
	server, err := url.Parse(target)
	require.NoError(t, err)
	unfollow, err := listenerwire.CatchupDispatchUnfollowSubject(identity)
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &removalRecorder{
		listener: listener, target: server.Host, url: relayed.String(), unfollow: unfollow,
		conns: map[net.Conn]struct{}{}, awaited: map[string]awaitedAnswer{},
	}
	t.Cleanup(r.close)
	go r.serve()
	return r
}

func (r *removalRecorder) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.relay(client)
	}
}

func (r *removalRecorder) hold(conns ...net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range conns {
		if r.closed {
			_ = conn.Close()
			continue
		}
		r.conns[conn] = struct{}{}
	}
	return !r.closed
}

func (r *removalRecorder) close() {
	_ = r.listener.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	for conn := range r.conns {
		_ = conn.Close()
	}
}

func (r *removalRecorder) relay(client net.Conn) {
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		_ = client.Close()
		return
	}
	if !r.hold(client, server) {
		return
	}
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	go r.answered(server, client)
	lines := bufio.NewReader(client)
	for {
		line, payload, fields, err := testnats.ReadMessage(lines, "PUB", "HPUB")
		if err != nil {
			return
		}
		if request, ok := publishedRequest(fields, payload); ok {
			r.requested(request)
		}
		if _, err := server.Write(slices.Concat(line, payload)); err != nil {
			return
		}
	}
}

func publishedRequest(fields []string, payload []byte) (recordedRequest, bool) {
	headers := 0
	switch {
	case strings.EqualFold(fields[0], "PUB") && len(fields) == 4:
	case strings.EqualFold(fields[0], "HPUB") && len(fields) == 5:
		size, err := strconv.Atoi(fields[3])
		if err != nil {
			return recordedRequest{}, false
		}
		headers = size
	default:
		return recordedRequest{}, false
	}
	return recordedRequest{subject: fields[1], reply: fields[2], body: payload[headers : len(payload)-len("\r\n")], at: time.Now()}, true
}

func (r *removalRecorder) requested(request recordedRequest) {
	r.mu.Lock()
	isRemoval := false
	if request.subject == r.unfollow {
		if removal, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowRequest](request.body); err == nil {
			request.removal = removal
		}
		if isRemoval = removalChangeForm.MatchString(request.removal.Change); isRemoval {
			r.removals = append(r.removals, request)
		} else {
			r.probes = append(r.probes, request)
		}
	}
	awaited := awaitedAnswer{request: request}
	if r.rule != nil {
		awaited.rule = r.rule(request)
	}
	r.awaited[request.reply] = awaited
	hook := r.onRemoval
	r.mu.Unlock()
	if isRemoval && hook != nil {
		hook(request)
	}
}

func (r *removalRecorder) answered(server, client net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	var writing sync.Mutex
	forward := func(message []byte) error {
		writing.Lock()
		defer writing.Unlock()
		_, err := client.Write(message)
		return err
	}
	lines := bufio.NewReader(server)
	for {
		line, payload, fields, err := testnats.ReadMessage(lines, "MSG", "HMSG")
		if err != nil {
			return
		}
		message := slices.Concat(line, payload)
		if len(fields) >= 4 && (strings.EqualFold(fields[0], "MSG") || strings.EqualFold(fields[0], "HMSG")) {
			if awaited, ok := r.answer(fields, payload); ok {
				if awaited.rule.drop {
					continue
				}
				if left := time.Until(awaited.request.at.Add(awaited.rule.hold)); awaited.rule.hold > 0 && left > 0 {
					time.AfterFunc(left, func() { _ = forward(message) })
					continue
				}
			}
		}
		if err := forward(message); err != nil {
			return
		}
	}
}

func (r *removalRecorder) answer(fields []string, payload []byte) (awaitedAnswer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	awaited, ok := r.awaited[fields[1]]
	if !ok {
		return awaitedAnswer{}, false
	}
	delete(r.awaited, fields[1])
	if removalChangeForm.MatchString(awaited.request.removal.Change) {
		answer := recordedAnswer{change: awaited.request.removal.Change, body: payload[:len(payload)-len("\r\n")]}
		if strings.EqualFold(fields[0], "HMSG") {
			answer.noResponders = strings.HasPrefix(string(payload), "NATS/1.0 503")
		}
		r.answers = append(r.answers, answer)
	}
	return awaited, true
}

func (r *removalRecorder) ruling(rule func(recordedRequest) answerRule) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rule = rule
}

func (r *removalRecorder) hooking(hook func(recordedRequest)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onRemoval = hook
}

func (r *removalRecorder) sent() []recordedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.removals)
}

func (r *removalRecorder) probed() []recordedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.probes)
}

func (r *removalRecorder) returned() []recordedAnswer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.answers)
}

func (r *removalRecorder) sentFor(session string) []recordedRequest {
	return slices.DeleteFunc(r.sent(), func(request recordedRequest) bool { return request.removal.SessionID != session })
}

func (r *removalRecorder) requireOneChange(t *testing.T, session string) string {
	t.Helper()
	sent := r.sentFor(session)
	require.NotEmpty(t, sent, "the recorder holds no removal request for %s", session)
	for _, request := range sent {
		require.Equal(t, sent[0].removal.Change, request.removal.Change, "a later attempt for %s drew another change id", session)
	}
	return sent[0].removal.Change
}

func (r *removalRecorder) requireNoResponders(t *testing.T, change string) {
	t.Helper()
	for _, answer := range r.returned() {
		if answer.change == change && answer.noResponders {
			return
		}
	}
	t.Fatalf("NATS returned no no-responders status on the reply subject of change %s: %+v", change, r.returned())
}

func (r *removalRecorder) result(t *testing.T, change string) listenerwire.CatchupDispatchUnfollowResult {
	t.Helper()
	for _, answer := range slices.Backward(r.returned()) {
		if answer.change != change || answer.noResponders {
			continue
		}
		decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowAnswer](answer.body)
		require.NoError(t, err)
		require.NotNil(t, decoded.Result, "catch-up answered change %s with %s", change, answer.body)
		return *decoded.Result
	}
	t.Fatalf("the recorder holds no answer of catch-up to change %s", change)
	return listenerwire.CatchupDispatchUnfollowResult{}
}
