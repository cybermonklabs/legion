package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type connectResult struct {
	client *Client
	err    error
	took   time.Duration
}

func connectUnder(t *testing.T, url string, options ...ConnectOption) <-chan connectResult {
	t.Helper()
	ended, returned := make(chan connectResult, 1), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-returned:
		case <-time.After(10 * time.Second):
			t.Error("Connect did not return within 10s of the test's end")
			return
		}
		select {
		case late := <-ended:
			if late.client != nil {
				late.client.Close()
			}
		default:
		}
	})
	go func() {
		defer close(returned)
		started := time.Now()
		client, err := Connect([]string{url}, options...)
		ended <- connectResult{client, err, time.Since(started)}
	}()
	return ended
}

func TestAStartContextThatEndsDuringTheFirstSubjectsReadEndsConnectWithItsCause(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	held := hold.Hold(streamInfoSubject)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	ended := connectUnder(t, hold.URL(), WithStartContext(ctx))
	testwait.Receive(t, "the hold to withhold the answer to the first read of the stream's subjects", held.Withheld())
	cause := errors.New("the caller's start ended")
	cancel(cause)
	const bound = firstStreamSubjectsRead / 2
	got, ok := testwait.Within(ended, bound)
	if !ok {
		t.Fatalf("Connect ran on for %s after its start context ended during the first read of the stream's subjects, whose own bound is %s", bound, firstStreamSubjectsRead)
	}
	if got.client != nil {
		got.client.Close()
		t.Fatalf("Connect returned a live client after its start context ended during the first read of the stream's subjects (error %v)", got.err)
	}
	if !errors.Is(got.err, cause) {
		t.Fatalf("Connect after its start context ended = %v, want the context's cause %v", got.err, cause)
	}
}

func TestALongerStartContextKeepsTheFirstSubjectsReadsOwnBound(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	held := hold.Hold(streamInfoSubject)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ended := connectUnder(t, hold.URL(), WithStartContext(ctx))
	const margin = 3 * time.Second
	got, ok := testwait.Within(ended, firstStreamSubjectsRead+margin)
	if !ok {
		t.Fatalf("Connect under a 30 s start context ran on past the first subjects read's own %s and %s more", firstStreamSubjectsRead, margin)
	}
	if got.err != nil {
		t.Fatalf("Connect under a 30 s start context whose subjects read went unanswered = %v, want a client", got.err)
	}
	t.Cleanup(got.client.Close)
	select {
	case <-held.Withheld():
	default:
		t.Fatal("control: the hold withheld no answer to the subjects read, so the row did not hold the read")
	}
	if got.took < firstStreamSubjectsRead {
		t.Fatalf("control: Connect returned after %s, before the subjects read's own %s ended, so the read was not held", got.took, firstStreamSubjectsRead)
	}
}

func TestAStartContextThatEndsDuringACredentialWaitEndsConnectWithItsCause(t *testing.T) {
	t.Parallel()
	hub := testnats.StartGranted(t, testnats.GrantedUser{User: "other", Password: "the-right-password", Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}})
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	cause := errors.New("the caller's start ended")
	refusals := make(chan time.Time, 16)
	ended := connectUnder(t, hub.URL(), WithStartContext(ctx), WithCredential(nats.UserInfo("other", "a-wrong-password"), nil),
		WithCredentialWait(time.Minute, func(error) {
			select {
			case refusals <- time.Now():
			default:
			}
			cancel(cause)
		}, nil))
	refused := testwait.Receive(t, "the hub's first refusal of the credential", refusals)
	const bound = credentialRetryFirst / 2
	got, ok := testwait.Within(ended, bound)
	if !ok {
		t.Fatalf("Connect ran on for %s after its start context ended during the credential wait, whose first wait is %s", bound, credentialRetryFirst)
	}
	if got.client != nil {
		got.client.Close()
		t.Fatalf("Connect returned a client after its start context ended during the credential wait (error %v)", got.err)
	}
	if !errors.Is(got.err, cause) {
		t.Fatalf("Connect after its start context ended during the credential wait = %v, want the context's cause %v", got.err, cause)
	}
	if len(refusals) != 0 {
		t.Fatalf("the hub refused %d more logins after the first refusal at %s ended the start context", len(refusals), refused.Format(time.RFC3339Nano))
	}
}
