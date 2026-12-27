package bus

import (
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	closeHeldWindow = 500 * time.Millisecond
	closeHeldBound  = 2 * time.Minute
)

// If this test fails because it is brittle, delete it.
func TestAFailedStartTryHasFinishedClosingWhenItReturns(t *testing.T) {
	t.Parallel()
	errCheck := errors.New("the start check failed")
	for _, row := range []struct {
		name    string
		server  func(t *testing.T) (url string, environment func(string) (string, bool))
		connect func(urls []string, options ...ConnectOption) (*Client, error)
		options func(t *testing.T, options ...ConnectOption) []ConnectOption
		want    error
	}{
		{
			name: "a start check that fails",
			server: func(t *testing.T) (string, func(string) (string, bool)) {
				return testnats.URL(t), testnats.SeedOnly("")
			},
			connect: func(urls []string, options ...ConnectOption) (*Client, error) {
				return Connect(urls, append(options, WithStartCheck(func(*Client) error { return errCheck }))...)
			},
			options: func(t *testing.T, options ...ConnectOption) []ConnectOption {
				return append([]ConnectOption{startDeadline(t)}, options...)
			},
			want: errCheck,
		},
		{
			name: "an ensure of the stream the grant refuses",
			server: func(t *testing.T) (string, func(string) (string, bool)) {
				seed, public := testnats.User(t)
				grant := testnats.StartNkeyGranted(t, public, "_INBOX.>", jsAPI("INFO"), jsAPI("STREAM.CREATE", Stream))
				return grant.URL, testnats.SeedOnly(seed)
			},
			connect: ConnectOwningStream,
			options: answered,
			want:    ErrPublishDenied,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var records logtest.Recorder
			name := "failed-start-" + t.Name()
			url, environment := row.server(t)

			entered, release := make(chan struct{}), make(chan struct{})
			var enter, releasing sync.Once
			releaseClose := func() { releasing.Do(func() { close(release) }) }
			t.Cleanup(releaseClose)
			hold := func() {
				enter.Do(func() { close(entered) })
				<-release
			}
			type outcome struct {
				client *Client
				err    error
			}
			returned := make(chan outcome, 1)
			options := []ConnectOption{WithEnvironment(environment), WithName(name), WithLogger(slog.New(&records)), WithClosedHook(hold), WithCloseSettleBound(closeHeldBound)}
			if row.options != nil {
				options = row.options(t, options...)
			}
			go func() {
				client, err := row.connect([]string{url}, options...)
				returned <- outcome{client, err}
			}()
			fail := func(got outcome, when string) {
				t.Helper()
				if got.client != nil {
					got.client.Close()
				}
				t.Fatalf("the constructor returned %s, with %v", when, got.err)
			}

			select {
			case <-entered:
			case got := <-returned:
				fail(got, "before the client's handling of its close began")
			case <-testwait.Context(t).Done():
				t.Fatal("the client's handling of the failed start's close had not begun by the test's deadline")
			}
			testwait.Span(t, closeHeldWindow, "no state reaches a return while the close is held, since the client the constructor waits on is not the test's until it returns; no later action does, since the one left is the release, which ends the hold; synctest.Wait does not, since the constructor dials a real NATS server, whose network I/O a bubble does not wait for")
			select {
			case got := <-returned:
				fail(got, "while the client's handling of its close was held")
			default:
			}
			releaseClose()
			got := testwait.Receive(t, "the constructor to return once the close it held was released", returned)
			if got.client != nil {
				got.client.Close()
				t.Fatalf("the failed start returned a client, with %v", got.err)
			}
			if !errors.Is(got.err, row.want) {
				t.Fatalf("the start returned %v, want an error wrapping %v", got.err, row.want)
			}
			logged := map[string]bool{}
			for _, record := range records.Records() {
				record.Attrs(func(attr slog.Attr) bool {
					if attr.Key == "name" && attr.Value.String() == name {
						logged[record.Message] = true
					}
					return true
				})
			}
			for _, line := range []string{"envoy nats disconnected", "envoy nats connection closed", "envoy nats recovery cancelled"} {
				if !logged[line] {
					t.Errorf("the failed start had not logged %q when its constructor returned; it logged %v", line, logged)
				}
			}
		})
	}
}

func TestAFailedStartWhoseCloseOutlastsItsBoundWarnsOnItsClientsLogger(t *testing.T) {
	t.Parallel()
	errCheck := errors.New("the start check failed")
	var records logtest.Recorder
	name := "failed-start-" + t.Name()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	client, err := Connect([]string{testnats.URL(t)}, startDeadline(t), WithEnvironment(testnats.SeedOnly("")), WithName(name),
		WithLogger(slog.New(&records)), WithClosedHook(func() { <-release }), WithCloseSettleBound(time.Millisecond),
		WithStartCheck(func(*Client) error { return errCheck }))
	if client != nil {
		client.Close()
		t.Fatalf("the failed start returned a client, with %v", err)
	}
	if !errors.Is(err, errCheck) {
		t.Fatalf("the start returned %v, want an error wrapping %v", err, errCheck)
	}
	const warned = "envoy nats a failed start's connection close was not handled in time; the start goes on"
	logged := map[string]bool{}
	for _, record := range records.Records() {
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "name" && attr.Value.String() == name {
				logged[record.Message] = true
			}
			return true
		})
	}
	if !logged[warned] {
		t.Fatalf("the client's logger has no %q; it logged %v", warned, logged)
	}
}
