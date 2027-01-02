package notify_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify/rolestandin"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	testerRole  = "legion-demo-demo-1-tester"
	testerTopic = notify.RoleTopicPrefix + testerRole
)

func undecided(err error) bool { return errors.As(err, new(*notify.UndecidedError)) }

func TestASendReachesTheRoleServiceWhole(t *testing.T) {
	service := rolestandin.New(t, "Demo", rolestandin.Delivers("ses_a", 7))
	payload := map[string]any{"text": "<b> & \u2028", "n": 1}
	for range 2 {
		got, err := service.Client().Publish(t.Context(), testerTopic, "\n  first line\nsecond line", payload, "legion-outbox:1:2")
		if want := (notify.Published{Holder: "ses_a", Epoch: 7}); err != nil || got != want {
			t.Fatalf("the send = %+v, %v; want %+v", got, err, want)
		}
	}
	want := rolestandin.Send{Topic: testerTopic, Message: "first line", Payload: `{"n":1,"text":"\u003cb\u003e \u0026 \u2028"}`, Key: "legion-outbox:1:2"}
	if got := service.Sends(); !slices.Equal(got, []rolestandin.Send{want, want}) {
		t.Fatalf("the service got %+v, want twice %+v", got, want)
	}
	if reached := service.KeysThatReached("ses_a"); len(reached) != 1 {
		t.Fatalf("the holder got the message under %v, want once", reached)
	}
}

func TestWhatDoesNotLeaveTheDaemonIsARefusalOfTheMessage(t *testing.T) {
	service := rolestandin.New(t, "demo", rolestandin.Delivers("ses_a", 0))
	for _, tc := range []struct {
		name, key string
		payload   any
	}{
		{"a message that the NATS client refuses", "k-1", strings.Repeat("a", rolestandin.MaxPayload)},
		{"a message past the contract's longest request", "k-2", strings.Repeat("a", native.RoleServiceRequestMaxBytes)},
		{"a payload with no JSON form", "k-3", make(chan int)},
		{"a message with no id", "", "text"},
	} {
		_, err := service.Client().Publish(t.Context(), testerTopic, "a message", tc.payload, tc.key)
		var refused notify.ErrMessageRefused
		if !errors.As(err, &refused) || !errors.Is(err, notify.ErrPublishRefused) || undecided(err) {
			t.Errorf("%s = %v, want a refusal of the message itself", tc.name, err)
		}
	}
	if sends := service.Sends(); len(sends) != 0 {
		t.Fatalf("the service got %d sends, want none", len(sends))
	}
	if _, err := service.Client().Publish(t.Context(), testerTopic, "a message", "text", "k-5"); err != nil {
		t.Fatalf("a send after the refused ones: %v", err)
	}
}

// TestTheBrokersRefusalOfALongMessageIsTheWaysRefusalForItsSize publishes, through the role
// service's client, a message longer than the NATS server of the daemon's connection takes. The
// NATS client refuses it before it leaves the daemon, so the role service has refused nothing:
// the refusal is ErrRequestTooLarge, as a 413 with no reason of the listener's is on the
// listener's side. The control is a message past the contract's longest request, which no role
// service takes: it is a refusal of the message and no ErrRequestTooLarge.
func TestTheBrokersRefusalOfALongMessageIsTheWaysRefusalForItsSize(t *testing.T) {
	service := rolestandin.New(t, "demo", rolestandin.Delivers("ses_a", 0))
	_, err := service.Client().Publish(t.Context(), testerTopic, "a message", strings.Repeat("a", rolestandin.MaxPayload), "k-1")
	if !errors.Is(err, notify.ErrRequestTooLarge) || !errors.Is(err, notify.ErrPublishRefused) || undecided(err) {
		t.Errorf("a message that the NATS client refuses = %v, want a refusal of the way for its size", err)
	}
	_, err = service.Client().Publish(t.Context(), testerTopic, "a message", strings.Repeat("a", native.RoleServiceRequestMaxBytes), "k-2")
	if errors.Is(err, notify.ErrRequestTooLarge) || !errors.Is(err, notify.ErrPublishRefused) {
		t.Errorf("control: a message past the contract's longest request = %v, want a refusal of the message, no refusal of the way", err)
	}
	if sends := service.Sends(); len(sends) != 0 {
		t.Fatalf("the service got %d sends, want none", len(sends))
	}
}

func TestWhatDecidesNothingKeepsTheSendOpen(t *testing.T) {
	unheard, another := rolestandin.Delivers("ses_a", 7), rolestandin.Delivers("ses_a", 7)
	unheard.Unheard, another.About = true, "k-0"
	for _, tc := range []struct {
		name    string
		reply   rolestandin.Reply
		silence bool
	}{
		{"a subject that nobody serves", rolestandin.Reply{Silent: true}, true},
		{"an answer that cannot be read", unheard, false},
		{"an answer about another publication", another, false},
		{"the error 500", rolestandin.Reply{Code: 500}, false},
		{"unavailable", rolestandin.Example("unavailable"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := rolestandin.New(t, "demo", tc.reply)
			_, err := service.Client().Publish(t.Context(), testerTopic, "a message", "text", "k-1")
			if !undecided(err) || errors.Is(err, notify.ErrPublishRefused) || errors.Is(err, notify.ErrNoAnswer) != tc.silence {
				t.Fatalf("the send = %v, want an outcome that decides nothing, with no answer at all: %t", err, tc.silence)
			}
			if !strings.Contains(err.Error(), string(notify.RoleService)) {
				t.Fatalf("%v does not name the role service", err)
			}
			if tc.silence && !strings.Contains(err.Error(), "envoy.roles.v1.send.daemon.demo") {
				t.Fatalf("%v does not name the subject that the daemon needs a right to", err)
			}
		})
	}

	t.Run("a service that takes the call and gives no answer", func(t *testing.T) {
		service := rolestandin.New(t, "demo", rolestandin.Delivers("ses_a", 7))
		release := make(chan struct{})
		service.OnAnswer(func(rolestandin.Reply) { <-release })
		defer close(release)
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if _, err := service.Client().Publish(ctx, testerTopic, "a message", "text", "k-1"); !undecided(err) || !errors.Is(err, notify.ErrNoAnswer) {
			t.Fatalf("the send = %v, want no answer", err)
		}
	})

	t.Run("no NATS connection", func(t *testing.T) {
		client, err := notify.NewRoleService("demo", func() *nats.Conn { return nil })
		if err != nil {
			t.Fatal(err)
		}
		own := func(err error) bool {
			return undecided(err) && errors.Is(err, notify.ErrNoAnswer) && strings.Contains(err.Error(), "the daemon's own NATS connection") && !strings.Contains(err.Error(), "auth service")
		}
		if _, err := client.Publish(t.Context(), testerTopic, "a message", "text", "k-1"); !own(err) {
			t.Fatalf("the send = %v, want no answer, by the daemon's own connection", err)
		}
		if _, err := client.RoleHolder(t.Context(), testerRole); !own(err) {
			t.Fatalf("the question = %v, want no answer, by the daemon's own connection", err)
		}
	})
}

func TestWhoHoldsARoleAtTheRoleService(t *testing.T) {
	service := rolestandin.New(t, "demo", rolestandin.Delivers("ses_a", 7))
	client := service.Client()
	want := func(when string, holder notify.Holder) {
		t.Helper()
		if got, err := client.RoleHolder(t.Context(), testerRole); err != nil || got != holder {
			t.Fatalf("%s the holder is %+v, %v; want %+v", when, got, err, holder)
		}
	}
	want("before anybody claims the role", notify.Holder{Side: notify.RoleService})
	for _, state := range []string{notify.StateLive, notify.StateUnresponsive, "gone"} {
		service.Holds(testerRole, "ses_a", state, 9)
		want("with a holder that is "+state, notify.Holder{Session: "ses_a", State: state, Gone: state == "gone", Epoch: 9, Side: notify.RoleService})
	}
	service.AnswersEachQuestion(&native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 9})
	want("once the role is released", notify.Holder{Epoch: 9, Side: notify.RoleService})

	service.AnswersEachQuestion(&native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: 5000})
	_, err := client.RoleHolder(t.Context(), testerRole)
	if asked := (*notify.UndecidedError)(nil); !errors.As(err, &asked) || asked.AfterMS != 5000 {
		t.Fatalf("unavailable = %v, want an outcome that decides nothing and asks for 5 seconds", err)
	}
	service.AnswersEachQuestion(&native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})
	_, err = client.RoleHolder(t.Context(), testerRole)
	if setup := (*notify.SetupError)(nil); !errors.As(err, &setup) || setup.Fault != notify.FaultCaller || setup.Role != testerRole ||
		!strings.Contains(err.Error(), "ENVOY_ROLE_TRUSTED_SCOPES") || undecided(err) {
		t.Fatalf("not_allowed = %v, want a setup fault that names the setting", err)
	}
	for _, broken := range []rolestandin.Reply{{Unheard: true}, {Code: 500}} {
		service.BreaksEachQuestion(broken)
		if _, err = client.RoleHolder(t.Context(), testerRole); !undecided(err) || errors.Is(err, notify.ErrNoAnswer) {
			t.Fatalf("the answer %+v = %v, want an outcome that decides nothing", broken, err)
		}
	}
	service.BreaksEachQuestion(rolestandin.Reply{Code: 400})
	_, err = client.RoleHolder(t.Context(), testerRole)
	if setup := (*notify.SetupError)(nil); !errors.As(err, &setup) || undecided(err) {
		t.Fatalf("the error 400 = %v, want a setup fault", err)
	}
	service.Mute(true)
	if _, err = client.RoleHolder(t.Context(), testerRole); !undecided(err) || !errors.Is(err, notify.ErrNoAnswer) || !strings.Contains(err.Error(), "envoy.roles.v1.read.daemon.demo") {
		t.Fatalf("no answer = %v, want one that names the subject", err)
	}
}

func TestEachWaitThatTheRoleServiceNamesKeepsItsLength(t *testing.T) {
	service := rolestandin.New(t, "demo", rolestandin.Delivers("ses_a", 7))
	client := service.Client()
	now := time.Date(2026, 12, 31, 23, 59, 59, 999_600_000, time.UTC)
	for i, wait := range []uint64{1, 9223372036854, 9223372036855, native.JSONSequenceMax} {
		limited := rolestandin.Example("unavailable to a sender past its rate")
		limited.Answer.RetryAfterMS = wait
		service.Answers(limited)
		service.AnswersEachQuestion(&native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: wait})
		_, sent := client.Publish(t.Context(), testerTopic, "a message", "text", "k-"+string(rune('a'+i)))
		_, asked := client.RoleHolder(t.Context(), testerRole)
		for what, err := range map[string]error{"the send": sent, "the question": asked} {
			var undecided *notify.UndecidedError
			if !errors.As(err, &undecided) {
				t.Fatalf("%s = %v, want an outcome that decides nothing", what, err)
			}
			if got := undecided.NotBefore(now).UnixMilli() - now.UnixMilli(); got != int64(wait) {
				t.Errorf("%s may be repeated after %d ms, want the %d ms of the answer", what, got, wait)
			}
		}
	}
}

func TestEachTopicGoesToItsOwnSide(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer listener.Close()
	service := rolestandin.New(t, "demo", rolestandin.Delivers("ses_a", 7))
	service.Holds(testerRole, "ses_a", notify.StateLive, 7)
	sides := notify.BySide(service.Client(), notify.New(listener.URL, ""))
	for i, topic := range []string{testerTopic, notify.WorkerTopic("demo"), notify.StateTopic("demo")} {
		key := string(rune('a' + i))
		if _, err := sides.Publish(t.Context(), topic, "a message", "text", key); err != nil {
			t.Fatalf("publish to %s: %v", topic, err)
		}
	}
	for i, topic := range []string{testerTopic, notify.WorkerTopic("demo")} {
		if _, err := sides.PublishKept(t.Context(), topic, "a message", "text", string(rune('a'+i))+"-kept"); err != nil {
			t.Fatalf("keep a message for %s: %v", topic, err)
		}
	}
	if holder, err := sides.RoleHolder(t.Context(), testerRole); err != nil || holder.Session != "ses_a" {
		t.Fatalf("the holder is %+v, %v; want ses_a", holder, err)
	}
	if keys := service.Keys(); !slices.Equal(keys, []string{"a", "a-kept"}) || service.Asked() != 1 {
		t.Fatalf("the role service got the sends %v and %d questions, want the two role messages and one", keys, service.Asked())
	}
	mu.Lock()
	defer mu.Unlock()
	if want := slices.Repeat([]string{"POST /v1/messages/publish"}, 3); !slices.Equal(asked, want) {
		t.Fatalf("the listener got %v, want the publishes to the state and the worker topic alone", asked)
	}
}
