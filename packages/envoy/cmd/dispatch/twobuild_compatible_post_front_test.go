//go:build twobuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type sendAct int

const (
	sendTaken sendAct = iota
	sendRefused
	sendUnavailable
	sendLost
	sendLostIfNew
	sendGone
	sendHeld
	sendTimesOut
	sendCutOff
)

type frontSend struct {
	issue, post, target, mode string
	attempt                   int
	delivery                  contracts.DispatchCommentDelivery
	path                      string
	body                      []byte
}

type sendRule struct {
	issue, target, mode string
	attempt             int

	mu      sync.Mutex
	acts    []sendAct
	tries   int
	land    func() (int, string)
	changed chan struct{}
}

func (r *sendRule) names(send frontSend) bool {
	return r.issue == send.issue && r.target == send.target && r.mode == send.mode && (r.attempt == 0 || r.attempt == send.attempt)
}

func (r *sendRule) next() sendAct {
	r.mu.Lock()
	defer r.mu.Unlock()
	act := r.acts[0]
	if len(r.acts) > 1 {
		r.acts = r.acts[1:]
	}
	return act
}

func (r *sendRule) answered(land func() (int, string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tries++
	if land != nil && r.land == nil {
		r.land = land
	}
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *sendRule) becomes(acts ...sendAct) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.acts = acts
}

func (r *sendRule) awaitTries(t *testing.T, n int) {
	t.Helper()
	testwait.UntilChanged(t, fmt.Sprintf("try %d of the %s send to %s", n, r.mode, r.target), func() (int, bool, <-chan struct{}) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.tries, r.tries >= n, r.changed
	})
}

func (r *sendRule) landHeld(t *testing.T) {
	t.Helper()
	r.awaitTries(t, 1)
	r.mu.Lock()
	land := r.land
	r.mu.Unlock()
	if land == nil {
		t.Fatalf("the front holds no %s send to %s", r.mode, r.target)
	}
	if status, answer := land(); status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("the listener answered the held %s send to %s %d %s, want it taken", r.mode, r.target, status, answer)
	}
}

type listenerFront struct {
	server *httptest.Server
	proxy  *httputil.ReverseProxy

	mu    sync.Mutex
	rules []*sendRule
	sends []frontSend
}

func startListenerFront(t *testing.T, target string) *listenerFront {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	front := &listenerFront{proxy: httputil.NewSingleHostReverseProxy(upstream)}
	front.server = httptest.NewServer(front)
	t.Cleanup(front.server.Close)
	return front
}

func (f *listenerFront) rule(issue, target, mode string, attempt int, acts ...sendAct) *sendRule {
	rule := &sendRule{issue: issue, target: target, mode: mode, attempt: attempt, acts: acts, changed: make(chan struct{})}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = slices.Insert(f.rules, 0, rule)
	return rule
}

func (f *listenerFront) drop(rules ...*sendRule) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = slices.DeleteFunc(f.rules, func(rule *sendRule) bool { return slices.Contains(rules, rule) })
}

func (f *listenerFront) sentOf(post string) []frontSend {
	f.mu.Lock()
	defer f.mu.Unlock()
	var sent []frontSend
	for _, send := range f.sends {
		if send.post == post {
			sent = append(sent, send)
		}
	}
	return sent
}

func (f *listenerFront) take(send frontSend) *sendRule {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends = append(f.sends, send)
	at := slices.IndexFunc(f.rules, func(rule *sendRule) bool { return rule.names(send) })
	if at < 0 {
		return nil
	}
	return f.rules[at]
}

func dispatchSendOf(path string, body []byte) (frontSend, bool) {
	if path != "/v1/messages/send" && path != "/v1/messages/publish" {
		return frontSend{}, false
	}
	var request listenerwire.MessageBody
	if json.Unmarshal(body, &request) != nil || request.Payload == nil {
		return frontSend{}, false
	}
	var frame struct {
		Event struct {
			IssueKey string `json:"issue_key"`
			Payload  struct {
				ID     string `json:"id"`
				Target string `json:"target"`
			} `json:"payload"`
		} `json:"event"`
		Delivery *contracts.DispatchCommentDelivery `json:"delivery"`
	}
	if json.Unmarshal([]byte(*request.Payload), &frame) != nil || frame.Delivery == nil {
		return frontSend{}, false
	}
	send := frontSend{
		issue: frame.Event.IssueKey, post: frame.Event.Payload.ID, target: frame.Delivery.Target,
		mode: frame.Delivery.Mode, attempt: frame.Delivery.Attempt, delivery: *frame.Delivery,
	}
	if send.target == "" {
		send.target = frame.Event.Payload.Target
	}
	send.path, send.body = path, body
	return send, true
}

func (f *listenerFront) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	send, delivers := dispatchSendOf(r.URL.Path, body)
	if !delivers {
		f.proxy.ServeHTTP(w, r)
		return
	}
	rule := f.take(send)
	if rule == nil {
		f.proxy.ServeHTTP(w, r)
		return
	}
	forward := func() (int, string) {
		request := r.Clone(context.Background())
		request.Body, request.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		answer := httptest.NewRecorder()
		f.proxy.ServeHTTP(answer, request)
		return answer.Code, answer.Body.String()
	}
	switch rule.next() {
	case sendTaken:
		f.proxy.ServeHTTP(w, r)
		rule.answered(nil)
	case sendRefused:
		writeListenerError(w, http.StatusForbidden, listenerwire.APIError{Error: "the session does not advertise " + send.mode})
		rule.answered(nil)
	case sendUnavailable:
		writeListenerError(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: "service starting"})
		rule.answered(nil)
	case sendLost:
		forward()
		writeUnconfirmed(w)
		rule.answered(nil)
	case sendLostIfNew:
		status, answer := forward()
		var taken struct {
			Duplicate bool `json:"duplicate"`
		}
		if json.Unmarshal([]byte(answer), &taken) == nil && taken.Duplicate {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
		} else {
			writeUnconfirmed(w)
		}
		rule.answered(nil)
	case sendGone:
		writeUnconfirmed(w)
		rule.answered(nil)
	case sendHeld:
		writeUnconfirmed(w)
		rule.answered(forward)
	case sendTimesOut:
		forward()
		<-r.Context().Done()
		rule.answered(nil)
	case sendCutOff:
		forward()
		if connection, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = connection.Close()
		}
		rule.answered(nil)
	}
}

func writeUnconfirmed(w http.ResponseWriter) {
	writeListenerError(w, http.StatusServiceUnavailable, listenerwire.APIError{
		Code: listenerwire.CodeMaybeStored, Error: "the message bus did not acknowledge the message",
	})
}

func writeListenerError(w http.ResponseWriter, status int, answer listenerwire.APIError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

const copyRefusal = `{"error":{"code":503,"err_code":10008,"description":"the stand-in stores no copy now"}}`

type heldCopies struct {
	t       *testing.T
	conn    *natsgo.Conn
	rule    *testnats.Withheld
	subject string
	copies  chan *natsgo.Msg
}

func (r *copiesRig) holdCopies(t *testing.T, subject, contains string) *heldCopies {
	t.Helper()
	return r.holdCopiesOf(t, r.outbox, subject, contains)
}

func (r *copiesRig) holdCopiesOf(t *testing.T, sender *testnats.Proxy, subject, contains string) *heldCopies {
	t.Helper()
	held := &heldCopies{t: t, conn: r.conn, subject: subject, copies: make(chan *natsgo.Msg, 64)}
	aside := "copies.held." + uuid.NewString()
	watch, err := r.conn.ChanSubscribe(aside, held.copies)
	if err != nil {
		t.Fatalf("watch the held copies for %s: %v", subject, err)
	}
	if err := r.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	held.rule = sender.Redirect(subject, contains, aside)
	t.Cleanup(func() {
		held.rule.Release()
		_ = watch.Unsubscribe()
	})
	return held
}

func (h *heldCopies) next() *natsgo.Msg {
	h.t.Helper()
	return testwait.Receive(h.t, "a copy that Dispatch stores on "+h.subject, h.copies)
}

func (h *heldCopies) answer(msg *natsgo.Msg, answer string) {
	h.t.Helper()
	if err := msg.Respond([]byte(answer)); err != nil {
		h.t.Fatalf("answer Dispatch's copy on %s: %v", h.subject, err)
	}
}

func (h *heldCopies) refuse() *natsgo.Msg {
	h.t.Helper()
	msg := h.next()
	h.answer(msg, copyRefusal)
	return msg
}

func (h *heldCopies) refuseEach() (release func()) {
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case msg := <-h.copies:
				_ = msg.Respond([]byte(copyRefusal))
			}
		}
	}()
	h.t.Cleanup(func() { <-stopped })
	release = sync.OnceFunc(func() {
		h.rule.Release()
		close(stop)
	})
	h.t.Cleanup(release)
	return release
}

func (h *heldCopies) keep() *natsgo.Msg {
	h.t.Helper()
	msg := h.next()
	h.answer(msg, fmt.Sprintf(`{"stream":%q,"seq":1}`, bus.Stream))
	return msg
}

func (h *heldCopies) land(msg *natsgo.Msg) {
	h.t.Helper()
	h.publish(msg.Header, msg.Data)
}

func (h *heldCopies) store(msg *natsgo.Msg, data []byte) {
	h.t.Helper()
	stored := h.publish(msg.Header, data)
	h.answer(msg, fmt.Sprintf(`{"stream":%q,"seq":%d,"duplicate":%t}`, stored.Stream, stored.Sequence, stored.Duplicate))
}

func (h *heldCopies) publish(header natsgo.Header, data []byte) *natsgo.PubAck {
	h.t.Helper()
	h.rule.Release()
	js, err := h.conn.JetStream(testnats.MaxWait(h.t))
	if err != nil {
		h.t.Fatal(err)
	}
	stored := natsgo.NewMsg(h.subject)
	stored.Header, stored.Data = header, data
	ack, err := js.PublishMsg(stored)
	if err != nil {
		h.t.Fatalf("store the held copy on %s: %v", h.subject, err)
	}
	return ack
}

func envelopePayload(t *testing.T, msg *natsgo.Msg) string {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		t.Fatalf("decode a copy on %s: %v", msg.Subject, err)
	}
	return strings.TrimSpace(item.Payload)
}
