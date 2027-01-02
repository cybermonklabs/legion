package notify_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

const (
	sessionReads   = "envoy.catchup.v1.session_state.daemon.demo"
	sessionStops   = "envoy.catchup.v1.session_stop.daemon.demo"
	sessionAnswers = "_INBOX_envoy.daemon.demo.catchup."

	notHere = `"result":{"status":"not_here"}`
	silence = ""
)

var (
	requestID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	endedAt   = time.UnixMilli(1_798_862_400_123)
)

func here(absenceKnown bool, entries string) string {
	return fmt.Sprintf(`"result":{"status":"here","absence_known":%t,"entries":[%s]}`, absenceKnown, entries)
}

func process(instance string, revision int, gone bool) string {
	return storedProcess(instance, revision, gone, endedAt.Add(-time.Second))
}

func storedProcess(instance string, revision int, gone bool, at time.Time) string {
	return fmt.Sprintf(`{"client_instance_id":%q,"revision":%d,"stored_at":%d,"gone":%t}`, instance, revision, at.UnixMilli(), gone)
}

// readService answers the daemon's calls about sessions as Envoy's read service does: on the address made of the
// daemon's prefix and the request's id, whatever reply address the request names. Each call takes the next of its
// answers, and the last one stands.
type readService struct {
	server  *testnats.RefusingProxy
	conn    *nats.Conn
	service *notify.SessionService
	passed  time.Duration

	mu             sync.Mutex
	reads, stops   []string
	asked, stopped []map[string]any
}

func newReadService(t *testing.T, reads, stops []string) *readService {
	t.Helper()
	_, url := testnats.StartInProcess(t)
	r := &readService{server: testnats.NewRefusingProxy(t, strings.TrimPrefix(url, "nats://")), reads: reads, stops: stops}
	r.conn = testnats.Connect(t, "nats://"+r.server.Addr, nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	var err error
	if r.service, err = notify.NewSessionService("DEMO", func() *nats.Conn { return r.conn }, func() time.Time { return time.Now().Add(r.passed) }); err != nil {
		t.Fatal(err)
	}
	if reads == nil {
		return r
	}
	answering := testnats.Connect(t, url)
	for subject, take := range map[string]func(map[string]any) string{
		sessionReads: func(request map[string]any) string {
			r.asked = append(r.asked, request)
			return next(&r.reads)
		},
		sessionStops: func(request map[string]any) string {
			r.stopped = append(r.stopped, request)
			return next(&r.stops)
		},
	} {
		if _, err := answering.Subscribe(subject, func(msg *nats.Msg) {
			var request map[string]any
			if err := json.Unmarshal(msg.Data, &request); err != nil {
				t.Errorf("the request on %s is %s: %v", subject, msg.Data, err)
				return
			}
			id, _ := request["request_id"].(string)
			if !requestID.MatchString(id) || msg.Reply != sessionAnswers+id {
				t.Errorf("the request on %s has the id %q and the reply address %q", subject, id, msg.Reply)
			}
			delete(request, "request_id")
			r.mu.Lock()
			defer r.mu.Unlock()
			if answer := take(request); answer != silence {
				if err := answering.Publish(sessionAnswers+id, fmt.Appendf(nil, `{"request_id":%q,%s}`, id, answer)); err != nil {
					t.Errorf("answer on %s: %v", subject, err)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := answering.Flush(); err != nil {
		t.Fatal(err)
	}
	return r
}

func next(answers *[]string) string {
	answer := (*answers)[0]
	if len(*answers) > 1 {
		*answers = (*answers)[1:]
	}
	return answer
}

func (r *readService) requests() (asked, stopped []map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked), slices.Clone(r.stopped)
}

func within(t *testing.T, bound time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), bound)
	t.Cleanup(cancel)
	return ctx
}

// A session counts as gone only where the read service knows that no live process of it is there. An answer that leaves
// that open is an error, and never "not registered".
func TestASessionIsGoneOnlyWhereTheReadServiceKnowsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, answer string
		registered   bool
		decides      bool
	}{
		{"a live process", here(true, process("inst-1", 7, false)), true, true},
		{"a live process where an absence is not known", here(false, process("inst-1", 7, false)), true, true},
		{"one live process beside one that is gone", here(true, process("inst-1", 7, true)+","+process("inst-2", 9, false)), true, true},
		{"no process", here(true, ""), false, true},
		{"every process gone", here(true, process("inst-1", 7, true)), false, true},
		{"no process where an absence is not known", here(false, ""), false, false},
		{"a gone process where an absence is not known", here(false, process("inst-1", 7, true)), false, false},
		{"a store that cannot be read", `"refusal":{"code":"unavailable","retry_after_ms":200}`, false, false},
		{"a request that the service refuses", `"refusal":{"code":"bad_request"}`, false, false},
		{"a status that the daemon does not know", `"result":{"status":"elsewhere"}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReadService(t, []string{tc.answer}, nil)
			got, err := r.service.ReadSessionRegistration(within(t, 10*time.Second), "ses_role")
			if (err == nil) != tc.decides || got.Registered != tc.registered || got.Gone || errors.Is(err, notify.ErrSessionNotServed) {
				t.Fatalf("the session reads %+v, %v; want registered %t, decided %t, and no turn to the listener", got, err, tc.registered, tc.decides)
			}
			if asked, _ := r.requests(); !reflect.DeepEqual(asked, []map[string]any{{"session": "ses_role"}}) {
				t.Fatalf("the service was asked %v, want the session once", asked)
			}
		})
	}
}

// The listener's routes serve a session where no read service listens, where the service does not hold it, and
// where the daemon's login may not ask. Silence is none of these.
func TestOnlyASessionThatTheReadServiceDoesNotServeGoesToTheListener(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		reads   []string
		refuse  bool
		bound   time.Duration
		notHere bool
	}{
		{name: "the service does not hold the session", reads: []string{notHere}, bound: 10 * time.Second, notHere: true},
		{name: "no service listens", bound: 10 * time.Second, notHere: true},
		{name: "the login may not ask", reads: []string{here(true, "")}, refuse: true, bound: 10 * time.Second, notHere: true},
		{name: "the service is silent", reads: []string{silence}, bound: 500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReadService(t, tc.reads, []string{notHere})
			if tc.refuse {
				r.server.Refuse(sessionReads)
				r.server.Refuse(sessionStops)
			}
			began := time.Now()
			_, err := r.service.ReadSessionRegistration(within(t, tc.bound), "ses_role")
			_, stopErr := r.service.StopEnded(within(t, tc.bound), "ses_role", endedAt)
			if err == nil || stopErr == nil || errors.Is(err, notify.ErrSessionNotServed) != tc.notHere || errors.Is(stopErr, notify.ErrSessionNotServed) != tc.notHere {
				t.Fatalf("the read ended with %v and the stop with %v, want errors that turn to the listener: %t", err, stopErr, tc.notHere)
			}
			if took := time.Since(began); tc.notHere && took >= tc.bound {
				t.Fatalf("the turn to the listener took %s, want it without a wait for an answer", took)
			}
		})
	}
}

// A service that starts to listen is asked with the next call. A login that the server refused is asked again with the next
// login, and after GrantRefusalLasts where the login stands.
func TestTheReadServiceIsAskedAnewOnceItCanAnswer(t *testing.T) {
	t.Parallel()
	for name, renew := range map[string]func(*testing.T, *readService){
		"with the next login": func(t *testing.T, r *readService) {
			back := make(chan struct{}, 1)
			r.conn.SetReconnectHandler(func(*nats.Conn) { back <- struct{}{} })
			r.server.Drop()
			select {
			case <-back:
			case <-time.After(10 * time.Second):
				t.Fatal("the daemon's connection did not come back")
			}
		},
		"in the login that stands, after the bound": func(_ *testing.T, r *readService) { r.passed = notify.GrantRefusalLasts },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newReadService(t, []string{here(true, process("inst-1", 7, false))}, []string{notHere})
			r.server.Refuse(sessionReads)
			for range 2 {
				if _, err := r.service.ReadSessionRegistration(within(t, 10*time.Second), "ses_role"); !errors.Is(err, notify.ErrSessionNotServed) {
					t.Fatalf("the read of a login without the right = %v, want the turn to the listener", err)
				}
			}
			if refused := r.server.Refused(sessionReads); refused != 1 {
				t.Fatalf("the server refused %d reads of one login, want 1", refused)
			}
			r.server.Allow(sessionReads)
			renew(t, r)
			if got, err := r.service.ReadSessionRegistration(within(t, 10*time.Second), "ses_role"); err != nil || !got.Registered {
				t.Fatalf("the read once the server allows it = %+v, %v; want the live session", got, err)
			}
		})
	}

	none := newReadService(t, nil, nil)
	if _, err := none.service.ReadSessionRegistration(within(t, 10*time.Second), "ses_role"); !errors.Is(err, notify.ErrSessionNotServed) {
		t.Fatalf("the read with no service = %v, want the turn to the listener", err)
	}
	late := testnats.Connect(t, "nats://"+none.server.Addr)
	if _, err := late.Subscribe(sessionReads, func(msg *nats.Msg) {
		_ = late.Publish(msg.Reply, fmt.Appendf(nil, `{"request_id":%q,%s}`, msg.Reply[len(sessionAnswers):], here(true, process("inst-1", 7, false))))
	}); err != nil {
		t.Fatal(err)
	}
	if err := late.Flush(); err != nil {
		t.Fatal(err)
	}
	if got, err := none.service.ReadSessionRegistration(within(t, 10*time.Second), "ses_role"); err != nil || !got.Registered {
		t.Fatalf("the read once a service listens = %+v, %v; want the live session", got, err)
	}
}

func stopOf(instance string, revision int) map[string]any {
	return map[string]any{"session": "ses_role", "client_instance_id": instance, "revision": float64(revision), "ended_at": float64(endedAt.UnixMilli())}
}

// A stop names the process, the revision of its own read and the time at which the process ended. Where the revision is
// no longer the current one, or where the service does not say what became of a stop, the daemon reads again and stops at
// the revision of that read. A process that registered after the end stays.
func TestAStopEndsTheProcessesThatTheReadNamed(t *testing.T) {
	t.Parallel()
	const stopped, newerWrite, registeredAfter = `"result":{"status":"stopped"}`, `"result":{"status":"kept","reason":"newer_write"}`, `"result":{"status":"kept","reason":"registered_after"}`
	first, second := here(true, process("inst-1", 7, false)), here(true, process("inst-1", 8, false))
	for _, tc := range []struct {
		name         string
		reads, stops []string
		want         notify.SessionStopped
		sent         []map[string]any
		read         int
	}{
		{name: "one live process", reads: []string{first}, stops: []string{stopped},
			want: notify.SessionStopped{Stopped: 1}, sent: []map[string]any{stopOf("inst-1", 7)}, read: 1},
		{name: "a process without an instance id", reads: []string{here(true, process("", 3, false))}, stops: []string{stopped},
			want: notify.SessionStopped{Stopped: 1}, sent: []map[string]any{stopOf("", 3)}, read: 1},
		{name: "two live processes beside one that is gone", reads: []string{here(true, process("inst-0", 2, true)+","+process("inst-1", 7, false)+","+process("inst-2", 9, false))},
			stops: []string{stopped, registeredAfter},
			want:  notify.SessionStopped{Stopped: 1, Kept: []string{"registered_after"}}, sent: []map[string]any{stopOf("inst-1", 7), stopOf("inst-2", 9)}, read: 1},
		{name: "a process that registered after the end", reads: []string{here(true, process("inst-1", 7, false)+","+storedProcess("inst-2", 9, false, endedAt.Add(time.Millisecond)))},
			stops: []string{stopped},
			want:  notify.SessionStopped{Stopped: 1, Kept: []string{"registered_after"}}, sent: []map[string]any{stopOf("inst-1", 7)}, read: 1},
		{name: "a process that is absent by the time of the stop", reads: []string{first}, stops: []string{`"result":{"status":"absent"}`},
			sent: []map[string]any{stopOf("inst-1", 7)}, read: 1},
		{name: "no live process", reads: []string{here(false, process("inst-1", 7, true))}, read: 1},
		{name: "a heartbeat between the read and the stop", reads: []string{first, second}, stops: []string{newerWrite, stopped},
			want: notify.SessionStopped{Stopped: 1}, sent: []map[string]any{stopOf("inst-1", 7), stopOf("inst-1", 8)}, read: 2},
		{name: "a stop whose end the service does not know", reads: []string{first, here(true, "")}, stops: []string{`"refusal":{"code":"unavailable","retry_after_ms":1}`},
			sent: []map[string]any{stopOf("inst-1", 7)}, read: 2},
		{name: "a store that can be read a little later", reads: []string{`"refusal":{"code":"unavailable","retry_after_ms":1}`, first}, stops: []string{stopped},
			want: notify.SessionStopped{Stopped: 1}, sent: []map[string]any{stopOf("inst-1", 7)}, read: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReadService(t, tc.reads, tc.stops)
			got, err := r.service.StopEnded(within(t, 10*time.Second), "ses_role", endedAt)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the stop = %+v, %v; want %+v", got, err, tc.want)
			}
			asked, sent := r.requests()
			if len(asked) != tc.read || len(sent) != len(tc.sent) || (len(sent) > 0 && !reflect.DeepEqual(sent, tc.sent)) {
				t.Fatalf("the service got %d reads and the stops %v, want %d and %v", len(asked), sent, tc.read, tc.sent)
			}
		})
	}
}

// A stop that meets no decision ends with its caller's time, and the daemon does not turn to the listener.
func TestAStopWithoutADecisionEndsWithItsTime(t *testing.T) {
	t.Parallel()
	for name, reads := range map[string][]string{
		"a silent service":          {silence},
		"a store that stays unread": {`"refusal":{"code":"unavailable","retry_after_ms":60000}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newReadService(t, reads, []string{silence})
			began := time.Now()
			got, err := r.service.StopEnded(within(t, 500*time.Millisecond), "ses_role", endedAt)
			if err == nil || errors.Is(err, notify.ErrSessionNotServed) || got.Stopped != 0 || time.Since(began) > 5*time.Second {
				t.Fatalf("the stop = %+v, %v after %s; want an error at its 500 ms", got, err, time.Since(began))
			}
		})
	}
}
