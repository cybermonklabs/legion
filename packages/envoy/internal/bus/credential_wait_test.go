package bus

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

type fakeStartClock struct {
	at    time.Time
	late  []time.Duration
	slept []time.Duration
}

func (c *fakeStartClock) Now() time.Time { return c.at }

func (c *fakeStartClock) After(wait time.Duration) <-chan time.Time {
	if i := len(c.slept); i < len(c.late) {
		c.at = c.at.Add(c.late[i])
	}
	c.slept = append(c.slept, wait)
	c.at = c.at.Add(wait)
	reached := make(chan time.Time, 1)
	reached <- c.at
	return reached
}

type scriptedTry struct {
	err  error
	took time.Duration
}

func TestACredentialWaitWaitsOutRefusalsUpToItsBound(t *testing.T) {
	t.Parallel()
	refusal := fmt.Errorf("dial: %w", nats.ErrAuthorization)
	denied := fmt.Errorf("ensure stream: %w: nats: Permissions Violation for Publish to \"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS\"", ErrPublishDenied)
	uncertain := fmt.Errorf("ensure stream: %w", uncertainRefusalOf("$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"))
	other := errors.New("nats: no servers available for connection")
	repeat := func(n int, try scriptedTry) []scriptedTry { return slices.Repeat([]scriptedTry{try}, n) }
	second := time.Second
	for _, row := range []struct {
		name        string
		bound       time.Duration
		tries       []scriptedTry
		late        []time.Duration
		wantSlept   []time.Duration
		wantTries   int
		wantErr     error
		wantRefused int
	}{
		{
			name:        "refused until the bound",
			bound:       30 * time.Second,
			tries:       []scriptedTry{{err: refusal}},
			wantSlept:   []time.Duration{second, 2 * second, 4 * second, 8 * second, 10 * second, 5 * second},
			wantTries:   7,
			wantErr:     nats.ErrAuthorization,
			wantRefused: 7,
		},
		{
			name:        "a try in progress at the bound succeeds",
			bound:       30 * time.Second,
			tries:       append(repeat(6, scriptedTry{err: refusal}), scriptedTry{took: 3 * time.Second}),
			wantSlept:   []time.Duration{second, 2 * second, 4 * second, 8 * second, 10 * second, 5 * second},
			wantTries:   7,
			wantRefused: 6,
		},
		{
			name:        "a refusal of the stream's ensure is waited out",
			bound:       30 * time.Second,
			tries:       []scriptedTry{{err: denied}, {err: denied}, {}},
			wantSlept:   []time.Duration{second, 2 * second},
			wantTries:   3,
			wantRefused: 2,
		},
		{
			name:      "a refusal of the stream's ensure that another send could have drawn is no refusal of the credential",
			bound:     30 * time.Second,
			tries:     []scriptedTry{{err: uncertain}, {}},
			wantSlept: []time.Duration{second},
			wantTries: 2,
		},
		{
			name:      "other errors end the start after ten in a row",
			bound:     180 * time.Second,
			tries:     []scriptedTry{{err: other}},
			wantSlept: slices.Repeat([]time.Duration{second}, 10),
			wantTries: 10,
			wantErr:   other,
		},
		{
			name:  "a refusal ends a row of other errors",
			bound: 180 * time.Second,
			tries: slices.Concat(repeat(9, scriptedTry{err: other}), []scriptedTry{{err: refusal}}, repeat(9, scriptedTry{err: other}), []scriptedTry{{}}),
			wantSlept: slices.Concat(
				slices.Repeat([]time.Duration{second}, 9), []time.Duration{second},
				slices.Repeat([]time.Duration{second}, 9)),
			wantTries:   20,
			wantRefused: 1,
		},
		{
			name:        "other errors after a refusal still make main's ten tries past the bound",
			bound:       5 * time.Second,
			tries:       []scriptedTry{{err: refusal}, {err: other}},
			wantSlept:   slices.Repeat([]time.Duration{second}, 11),
			wantTries:   11,
			wantErr:     other,
			wantRefused: 1,
		},
		{
			name:      "a start begun with half a second of its bound left still makes main's ten tries",
			bound:     500 * time.Millisecond,
			tries:     []scriptedTry{{err: other}},
			wantSlept: slices.Repeat([]time.Duration{second}, 10),
			wantTries: 10,
			wantErr:   other,
		},
		{
			name:        "a wait the clock wakes the start from past the bound begins no try",
			bound:       3 * time.Second,
			tries:       []scriptedTry{{err: refusal}, {}},
			late:        []time.Duration{10 * time.Second},
			wantSlept:   []time.Duration{second},
			wantTries:   1,
			wantErr:     nats.ErrAuthorization,
			wantRefused: 1,
		},
		{
			name:        "the try at the bound begins though its wait ends a little late",
			bound:       3 * time.Second,
			tries:       []scriptedTry{{err: refusal}, {err: refusal}, {}},
			late:        []time.Duration{0, 200 * time.Millisecond},
			wantSlept:   []time.Duration{second, 2 * second},
			wantTries:   3,
			wantRefused: 2,
		},
		{
			name:        "the try at the bound begins no later than the start's lateness allows",
			bound:       3 * time.Second,
			tries:       []scriptedTry{{err: refusal}, {err: refusal}, {}},
			late:        []time.Duration{0, startTryLateness + time.Millisecond},
			wantSlept:   []time.Duration{second, 2 * second},
			wantTries:   2,
			wantErr:     nats.ErrAuthorization,
			wantRefused: 2,
		},
		{
			name:        "an error that ends the start ends it at once, as a failed start check's does",
			bound:       30 * time.Second,
			tries:       []scriptedTry{{err: refusal}, {err: endsStart{other}}, {}},
			wantSlept:   []time.Duration{second},
			wantTries:   2,
			wantErr:     other,
			wantRefused: 1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &fakeStartClock{at: time.Date(2026, 11, 22, 0, 3, 50, 0, time.UTC), late: row.late}
			made, tries, refused := &Client{}, 0, 0
			client, err := waitOutCredentialRefusals(row.bound, func(error, time.Duration) { refused++ }, clock, func() (*Client, error) {
				try := row.tries[min(tries, len(row.tries)-1)]
				tries++
				clock.at = clock.at.Add(try.took)
				if try.err != nil {
					return nil, try.err
				}
				return made, nil
			})
			if tries != row.wantTries {
				t.Errorf("the start made %d tries, want %d", tries, row.wantTries)
			}
			if !slices.Equal(clock.slept, row.wantSlept) {
				t.Errorf("the start waited %v, want %v", clock.slept, row.wantSlept)
			}
			if refused != row.wantRefused {
				t.Errorf("the start reported %d refusals, want %d", refused, row.wantRefused)
			}
			switch {
			case row.wantErr == nil && (err != nil || client != made):
				t.Fatalf("the start returned a client (%t) and %v; want the client its last try made", client != nil, err)
			case row.wantErr != nil && (err == nil || !errors.Is(err, row.wantErr)):
				t.Fatalf("the start returned a client (%t) and %v; want no client and an error wrapping %v", client != nil, err, row.wantErr)
			}
		})
	}
}

func TestAnUncertainRefusalAtTheStartCheckIsNoRefusalOfTheCredential(t *testing.T) {
	t.Parallel()
	const ensure = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
	for _, row := range []struct {
		name    string
		err     error
		refused bool
	}{
		{"control: a refusal only the ensure could have drawn", fmt.Errorf("ensure stream: %w", grantRefusalOf(ensure)), true},
		{"a refusal another send could have drawn as well", fmt.Errorf("ensure stream: %w", uncertainRefusalOf(ensure)), false},
		{"a refusal another send could have drawn, beside the timeout it ended on", fmt.Errorf("ensure stream: %w: %w", uncertainRefusalOf(ensure), nats.ErrTimeout), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := startRefusal(stepCheck, row.err); got != row.refused {
				t.Errorf("startRefusal of the start check's %v = %t, want %t: only a refusal no other send could have drawn waits out the credential", row.err, got, row.refused)
			}
		})
	}
}

func TestACredentialWaitThatEndsNamesTheLastRefusal(t *testing.T) {
	t.Parallel()
	refusal := fmt.Errorf("dial: %w", nats.ErrAuthorization)
	other := errors.New("nats: no servers available for connection")
	for _, row := range []struct {
		name string
		try  func(n int) error
		want []string
		is   []error
	}{
		{
			name: "refused until the bound",
			try:  func(int) error { return refusal },
			want: []string{"5s", refusal.Error()},
			is:   []error{nats.ErrAuthorization},
		},
		{
			name: "refused once, then ten other errors",
			try: func(n int) error {
				if n == 1 {
					return refusal
				}
				return other
			},
			want: []string{refusal.Error(), other.Error()},
			is:   []error{nats.ErrAuthorization, other},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &fakeStartClock{at: time.Date(2026, 11, 22, 0, 3, 50, 0, time.UTC)}
			tries := 0
			_, err := waitOutCredentialRefusals(5*time.Second, nil, clock, func() (*Client, error) {
				tries++
				return nil, row.try(tries)
			})
			for _, want := range row.is {
				if !errors.Is(err, want) {
					t.Fatalf("the start ended with %v, want an error wrapping %v", err, want)
				}
			}
			for _, want := range row.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("the start ended with %q, want it to name %q", err, want)
				}
			}
		})
	}
}
