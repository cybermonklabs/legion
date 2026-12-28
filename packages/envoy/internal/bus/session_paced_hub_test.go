package bus

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	longestPause = 50 * time.Millisecond
	longestBound = time.Second

	aheadOfRealTime = time.Hour
)

type pacedHub struct {
	url    string
	target string

	mu       sync.Mutex
	fake     *clocktest.Fake
	each     time.Duration
	atOnce   int
	silent   func(subject string) bool
	asked    []string
	waiting  map[string]time.Time
	withheld []withheldAnswer
	unheard  bool
	noCheck  bool
	conns    []net.Conn
}

type withheldAnswer struct {
	client net.Conn
	data   []byte
	due    time.Time
}

func startPacedHub(t *testing.T, uri string) *pacedHub {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("read the server's address %q: %v", uri, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the paced hub: %v", err)
	}
	hub := &pacedHub{target: server.Host, waiting: map[string]time.Time{}}
	server.Host = listener.Addr().String()
	hub.url = server.String()
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go hub.relay(client)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		hub.mu.Lock()
		defer hub.mu.Unlock()
		for _, conn := range hub.conns {
			_ = conn.Close()
		}
	})
	return hub
}

func (h *pacedHub) relay(client net.Conn) {
	server, err := net.Dial("tcp", h.target)
	if err != nil {
		_ = client.Close()
		return
	}
	h.mu.Lock()
	h.conns = append(h.conns, client, server)
	h.mu.Unlock()
	defer client.Close()
	defer server.Close()
	go h.answers(server, client)
	for lines := bufio.NewReader(client); ; {
		line, payload, fields, err := testnats.ReadMessage(lines, "PUB", "HPUB")
		if err != nil {
			return
		}
		verb := strings.ToUpper(fields[0])
		if (verb == "PUB" && len(fields) == 4 || verb == "HPUB" && len(fields) == 5) && !h.passes(fields[1], fields[2], payload) {
			continue
		}
		if _, err := server.Write(append(line, payload...)); err != nil {
			return
		}
	}
}

func readOfALossCheck(subject string, request []byte) bool {
	var read struct {
		Seq   uint64 `json:"seq"`
		Next  string `json:"next_by_subj"`
		Last  string `json:"last_by_subj"`
		Since string `json:"start_time"`
	}
	return subject == storedMessageAPI && json.Unmarshal(request, &read) == nil &&
		(read.Last == SessionResumeSubjectPrefix+">" || read.Since != "" || read.Seq != 0 && read.Next == "" && read.Last == "")
}

func (h *pacedHub) passes(subject, reply string, payload []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fake == nil {
		return true
	}
	if readOfALossCheck(subject, payload) {
		return !h.noCheck
	}
	h.asked = append(h.asked, subject)
	silent := h.silent != nil && h.silent(subject)
	h.unheard = silent || h.unheard && len(h.asked) <= h.atOnce
	if silent {
		return false
	}
	h.waiting[reply] = h.fake.Now().Add(h.each)
	return true
}

func (h *pacedHub) answers(server, client net.Conn) {
	defer client.Close()
	for lines := bufio.NewReader(server); ; {
		line, payload, fields, err := testnats.ReadMessage(lines, "MSG", "HMSG")
		if err != nil {
			return
		}
		data := append(line, payload...)
		if verb := strings.ToUpper(fields[0]); (verb == "MSG" || verb == "HMSG") && h.withholds(client, fields[1], data) {
			continue
		}
		if _, err := client.Write(data); err != nil {
			return
		}
	}
}

func (h *pacedHub) withholds(client net.Conn, reply string, data []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	due, ok := h.waiting[reply]
	if !ok {
		return false
	}
	delete(h.waiting, reply)
	h.withheld = append(h.withheld, withheldAnswer{client, data, due})
	return true
}

func (h *pacedHub) step() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.asked) < h.atOnce || len(h.waiting) > 0 {
		return
	}
	now, armed := h.fake.Now(), h.fake.Armed()
	within := func(wait time.Duration) (time.Time, bool) {
		if len(armed) == 0 || armed[0].After(now.Add(wait)) {
			return time.Time{}, false
		}
		return armed[0], true
	}
	if len(h.withheld) == 0 {
		wait := longestPause
		if h.unheard {
			wait = longestBound
		}
		if at, ok := within(wait); ok {
			h.fake.Set(at)
		}
		return
	}
	due := h.withheld[0].due
	if at, ok := within(due.Sub(now)); ok && at.Before(due) {
		h.fake.Set(at)
		h.withheld, h.unheard = nil, false
		return
	}
	h.fake.Set(due)
	for _, answer := range h.withheld {
		_, _ = answer.client.Write(answer.data)
	}
	h.withheld = nil
}

type pacedCall struct {
	limit, each time.Duration
	atOnce      int
	silent      func(subject string) bool
	noCheck     bool
}

type paced[T any] struct {
	value T
	err   error
	took  time.Duration
	asked []string
}

func onPacedHub[T any](t *testing.T, hub *pacedHub, consumers *SessionConsumers, how pacedCall, call func(ctx context.Context) (T, error)) paced[T] {
	t.Helper()
	fake := consumers.client.ownClock().(*clocktest.Fake)
	limited, cancel := fake.WithTimeout(testwait.Context(t), how.limit)
	defer cancel()
	began := fake.Now()
	hub.mu.Lock()
	hub.fake, hub.each, hub.atOnce, hub.silent, hub.noCheck, hub.asked = fake, how.each, how.atOnce, how.silent, how.noCheck, nil
	hub.mu.Unlock()
	running := runCall(func() (T, error) { return call(limitShown{limited, began.Add(how.limit)}) })
	testwait.Until(t, "the call on the paced hub to end", func() (string, bool) {
		if running.ended() {
			return "ended", true
		}
		hub.step()
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return fmt.Sprintf("%s after its start the hub has got %q, holds %d answers and awaits %d; armed: %v", fake.Now().Sub(began), hub.asked, len(hub.withheld), len(hub.waiting), fake.Armed()), false
	})
	value, err := running.await(t, "the call on the paced hub")
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for _, answer := range hub.withheld {
		_, _ = answer.client.Write(answer.data)
	}
	hub.fake, hub.withheld, hub.unheard = nil, nil, false
	clear(hub.waiting)
	return paced[T]{value, err, fake.Now().Sub(began), slices.Clone(hub.asked)}
}

type limitShown struct {
	context.Context
	at time.Time
}

func (l limitShown) Deadline() (time.Time, bool) { return l.at, true }

func onSubject(prefix string) func(string) bool {
	return func(subject string) bool { return strings.HasPrefix(subject, prefix) }
}

func onceOnSubject(prefix string, after int) func(string) bool {
	got := 0
	return func(subject string) bool {
		if strings.HasPrefix(subject, prefix) {
			got++
		}
		return got == after+1 && strings.HasPrefix(subject, prefix)
	}
}

func pacedListener(t *testing.T, hub *pacedHub, logger *slog.Logger) *SessionConsumers {
	t.Helper()
	consumers := sessionListener(t, hub.url, logger, WithClock(movedAtTheGiveUp(t, clocktest.New(time.Now().Add(aheadOfRealTime)))))
	consumers.losses.clock = clocktest.New(time.Now())
	return consumers
}
