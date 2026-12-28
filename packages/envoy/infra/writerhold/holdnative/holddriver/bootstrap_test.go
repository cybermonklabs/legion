//go:build linux

package holddriver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestBootstrapPlacementRequiresTheTypedOfflineReason(t *testing.T) {
	t.Parallel()
	offline := &nats.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement, peer offline"}
	var nilLegacy *nats.APIError
	var nilCurrent *jetstream.APIError
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"legacy offline", offline, true},
		{"wrapped legacy offline", fmt.Errorf("create: %w", offline), true},
		{"wrapped current offline", fmt.Errorf("create: %w", &jetstream.APIError{Code: 400, ErrorCode: 10005, Description: offline.Description}), true},
		{"wrong legacy status", &nats.APIError{Code: 500, ErrorCode: 10005, Description: offline.Description}, false},
		{"wrong current status", &jetstream.APIError{Code: 500, ErrorCode: 10005, Description: offline.Description}, false},
		{"wrong API code", &nats.APIError{Code: 400, ErrorCode: 10047, Description: offline.Description}, false},
		{"generic no peers", &nats.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement"}, false},
		{"insufficient storage", &nats.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement, insufficient storage"}, false},
		{"invalid placement", &jetstream.APIError{Code: 400, ErrorCode: 10005, Description: "invalid placement"}, false},
		{"offline plus another reason", &nats.APIError{Code: 400, ErrorCode: 10005, Description: offline.Description + ", insufficient storage"}, false},
		{"trailing text", &nats.APIError{Code: 400, ErrorCode: 10005, Description: offline.Description + " "}, false},
		{"text alone", errors.New("400/10005: " + offline.Description), false},
		{"joined permission error", errors.Join(offline, nats.ErrPermissionViolation), false},
		{"wrapped joined ambiguity", fmt.Errorf("create: %w", errors.Join(offline, nats.ErrTimeout)), false},
		{"nil legacy", nilLegacy, false},
		{"nil current", nilCurrent, false},
		{"nil", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := bootstrapPlacementOffline(row.err); got != row.want {
				t.Fatalf("bootstrapPlacementOffline(%v) = %t, want %t", row.err, got, row.want)
			}
		})
	}
}

func TestBootstrapFailureMasksCredentialsWithoutLosingItsCause(t *testing.T) {
	t.Parallel()
	secret := "fixture-route-secret"
	api := &nats.APIError{Code: 400, ErrorCode: 10005, Description: "invalid placement " + secret + " nats://route:password@127.0.0.1:4222\nnext line"}
	s := &stack{secrets: []string{secret}}
	err := s.bootstrapError(fmt.Errorf("member /raftz: %w", api))
	var got *nats.APIError
	if !errors.Is(err, api) || !errors.As(err, &got) || got != api {
		t.Fatalf("sanitized error lost its typed cause: %v", err)
	}
	for _, forbidden := range []string{secret, "password", "\n"} {
		if strings.Contains(err.Error(), forbidden) {
			t.Fatalf("sanitized error contains %q: %q", forbidden, err.Error())
		}
	}
	if !strings.Contains(err.Error(), "member /raftz") || !strings.Contains(err.Error(), "invalid placement") {
		t.Fatalf("sanitized error lost the failing condition: %q", err.Error())
	}
}

// Only AddStream is implemented: using a bucket open here would hide its own
// retries/fallbacks instead of testing the qualifier's one-shot request boundary.
type bootstrapJS struct {
	nats.JetStreamContext
	add func(context.Context) (*nats.StreamInfo, error)
}

func (j bootstrapJS) AddStream(_ *nats.StreamConfig, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	for _, opt := range opts {
		if supplied, ok := opt.(nats.ContextOpt); ok && supplied.Context != nil {
			return j.add(supplied.Context)
		}
	}
	return nil, errors.New("bootstrap AddStream has no explicit request context")
}

// Two typed offline refusals, legacy then current, are each followed by another create, and the
// third create's success ends the stage before the original bootstrap deadline, which earlier
// bootstrap work has mostly consumed: each request carries that deadline, not a fresh allowance.
func TestBootstrapPlacementSucceedsAfterTypedOfflineRefusalsWithinTheRemainingDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &stack{bootstrapEnds: time.Now().Add(45 * time.Second)}
		// Metadata and service/setup-hold work consumed this part of the same
		// deadline. This is virtual test time, not a fixture startup sleep.
		time.Sleep(44 * time.Second)
		calls := 0
		js := bootstrapJS{add: func(ctx context.Context) (*nats.StreamInfo, error) {
			calls++
			if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(s.bootstrapEnds) {
				t.Errorf("create %d request deadline = %v, %t; want the original bootstrap deadline %v", calls, deadline, ok, s.bootstrapEnds)
			}
			switch calls {
			case 1:
				return nil, fmt.Errorf("create: %w", &nats.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement, peer offline"})
			case 2:
				return nil, fmt.Errorf("create: %w", &jetstream.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement, peer offline"})
			default:
				return &nats.StreamInfo{}, nil
			}
		}}
		if err := s.qualifyBootstrapPlacement(t.Context(), js); err != nil {
			t.Fatal(err)
		}
		if calls != 3 {
			t.Fatalf("qualifier made %d creates, want 3: two typed offline refusals, then the create that succeeded", calls)
		}
		if !time.Now().Before(s.bootstrapEnds) {
			t.Fatalf("qualifier succeeded at %v, not before the original bootstrap deadline %v", time.Now(), s.bootstrapEnds)
		}
	})
}

// An error that comes before the try's own limit, other than the typed offline refusal, ends the
// stage with its own cause and no further create, whether it answers the first create or one after a typed
// offline refusal. A create after it would succeed, so a retry shows as a nil error or an extra call.
func TestBootstrapPlacementDoesNotRetryAmbiguousOrOtherRefusals(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
	}{
		{"request timeout", nats.ErrTimeout},
		{"context timeout", context.DeadlineExceeded},
		{"disconnected", nats.ErrDisconnected},
		{"connection closed", nats.ErrConnectionClosed},
		{"lost reply", bus.ErrRequestLostWithConnection},
		{"no responders", nats.ErrNoResponders},
		{"permission", nats.ErrPermissionViolation},
		{"authentication", nats.ErrAuthorization},
		{"already in use", nats.ErrStreamNameAlreadyInUse},
		{"generic no peers", &nats.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement"}},
		{"insufficient storage", &nats.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement, insufficient storage"}},
		{"invalid placement", &jetstream.APIError{Code: 400, ErrorCode: 10005, Description: "invalid placement"}},
	} {
		for _, failedAttempt := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/attempt-%d", row.name, failedAttempt), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					calls := 0
					s := &stack{bootstrapEnds: time.Now().Add(45 * time.Second)}
					js := bootstrapJS{add: func(context.Context) (*nats.StreamInfo, error) {
						calls++
						if calls < failedAttempt {
							return nil, &nats.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement, peer offline"}
						}
						if calls == failedAttempt {
							return nil, fmt.Errorf("one-shot request: %w", row.err)
						}
						return &nats.StreamInfo{}, nil
					}}
					err := s.qualifyBootstrapPlacement(t.Context(), js)
					if !errors.Is(err, row.err) || calls != failedAttempt {
						t.Fatalf("qualifier = %v after %d creates; want the original cause after exactly %d creates, with no create after it", err, calls, failedAttempt)
					}
				})
			})
		}
	}
}

// Every later store of the setup is created again after the offline refusal and after a try with no
// answer, up to the bootstrap's deadline, and any other answer ends it.
func TestUntilPlacedCreatesAgainAfterAnOfflinePeerOrNoAnswer(t *testing.T) {
	t.Parallel()
	offline := &jetstream.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement, peer offline"}
	storage := &nats.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement, insufficient storage"}
	for _, row := range []struct {
		name    string
		answers []error
		want    error
	}{
		{"offline twice, then placed", []error{offline, offline, nil}, nil},
		{"offline, then another refusal", []error{offline, storage}, storage},
		{"another refusal at once", []error{storage}, storage},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				s := &stack{bootstrapEnds: time.Now().Add(45 * time.Second)}
				err := s.untilPlaced(t.Context(), "a bucket", func(context.Context) error {
					calls++
					if answer := row.answers[calls-1]; answer != nil {
						return fmt.Errorf("create: %w", answer)
					}
					return nil
				})
				if !errors.Is(err, row.want) || calls != len(row.answers) {
					t.Fatalf("untilPlaced = %v after %d creates, want %v after %d", err, calls, row.want, len(row.answers))
				}
			})
		})
	}
	t.Run("no answer, then placed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start, calls := time.Now(), 0
			s := &stack{bootstrapEnds: start.Add(45 * time.Second)}
			err := s.untilPlaced(t.Context(), "a bucket", func(ctx context.Context) error {
				if calls++; calls > 1 {
					return nil
				}
				<-ctx.Done()
				return fmt.Errorf("create: %w", ctx.Err())
			})
			if took := time.Since(start); err != nil || calls != 2 || took != placementTry+150*time.Millisecond {
				t.Fatalf("untilPlaced = %v after %d creates and %s, want the second create once the first try ended", err, calls, took)
			}
		})
	})
	t.Run("offline until the deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			s := &stack{bootstrapEnds: start.Add(45 * time.Second)}
			err := s.untilPlaced(t.Context(), "a bucket", func(context.Context) error { return offline })
			if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, offline) || took != 45*time.Second {
				t.Fatalf("untilPlaced = %v after %s, want the deadline and the last refusal after 45s", err, took)
			}
		})
	})
}

// The stage ends at its earliest absolute deadline, whichever that is: what earlier bootstrap work
// left of the original deadline, the one first-create hang guard measured from the stage's start,
// or the caller's limit. Typed offline refusals never extend it, no create starts at or after it,
// no request outlives it, and the failure keeps the last typed refusal. A deadline that has
// already passed sends no create.
func TestBootstrapPlacementKeepsTheEarliestAbsoluteDeadline(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		preparation time.Duration // bootstrap allowance consumed before the stage starts
		callerLimit time.Duration
		stageLimit  time.Duration // the earliest absolute deadline, from the stage's start
	}{
		{"bootstrap remainder", 44700 * time.Millisecond, time.Minute, 300 * time.Millisecond},
		{"one hang guard from the stage's start", 5 * time.Second, time.Minute, 36 * time.Second},
		{"earlier caller", 0, 200 * time.Millisecond, 200 * time.Millisecond},
		{"already expired", 45 * time.Second, time.Minute, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &stack{bootstrapEnds: time.Now().Add(45 * time.Second)}
				time.Sleep(row.preparation)
				ctx, cancel := context.WithTimeout(t.Context(), row.callerLimit)
				defer cancel()
				stageStart := time.Now()
				ends := stageStart.Add(row.stageLimit)
				var last *nats.APIError
				calls := 0
				js := bootstrapJS{add: func(ctx context.Context) (*nats.StreamInfo, error) {
					calls++
					if at := time.Since(stageStart); at >= row.stageLimit {
						t.Errorf("create %d started %s into the stage, at or after its earliest absolute deadline %s", calls, at, row.stageLimit)
					}
					if deadline, ok := ctx.Deadline(); !ok || deadline.After(ends) {
						t.Errorf("create %d request deadline = %v, %t; want none later than the earliest absolute deadline %v", calls, deadline, ok, ends)
					}
					last = &nats.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement, peer offline"}
					return nil, fmt.Errorf("attempt %d: %w", calls, last)
				}}
				err := s.qualifyBootstrapPlacement(ctx, js)
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("qualifier = %v, want context.DeadlineExceeded", err)
				}
				if ended := time.Since(stageStart); ended != row.stageLimit {
					t.Fatalf("qualifier ended %s into the stage, want at its earliest absolute deadline %s", ended, row.stageLimit)
				}
				switch {
				case row.stageLimit == 0 && calls != 0:
					t.Fatalf("qualifier sent %d creates after its deadline had passed, want none", calls)
				case row.stageLimit > 0 && calls == 0:
					t.Fatalf("qualifier sent no create within the %s left", row.stageLimit)
				}
				if !strings.Contains(err.Error(), "KV_envoy_interests") {
					t.Fatalf("deadline failure lost the missing condition: %v", err)
				}
				var got *nats.APIError
				if last != nil && (!errors.As(err, &got) || got != last) {
					t.Fatalf("deadline failure lost the last typed refusal: got %p, want %p: %v", got, last, err)
				}
			})
		})
	}
}

// A create that draws no answer is sent again once its try ended, and the stage succeeds on the
// create that is answered. Creates that all draw no answer end with the stage. The count is atomic
// because an abandoned send may still be running when the qualifier returns.
func TestBootstrapPlacementSendsAnUnansweredCreateAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		answered int32 // the create that is answered, 0 for none
		want     error
		calls    int32
		took     time.Duration
	}{
		{"the second is answered", 2, nil, 2, placementTry + 150*time.Millisecond},
		{"none is answered", 0, context.DeadlineExceeded, 4, 36 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				s := &stack{bootstrapEnds: start.Add(45 * time.Second)}
				var calls atomic.Int32
				js := bootstrapJS{add: func(ctx context.Context) (*nats.StreamInfo, error) {
					if calls.Add(1) == row.answered {
						return &nats.StreamInfo{}, nil
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}}
				err := s.qualifyBootstrapPlacement(t.Context(), js)
				if took := time.Since(start); !errors.Is(err, row.want) || calls.Load() != row.calls || took != row.took {
					t.Fatalf("qualifier = %v after %d creates and %s, want %v after %d and %s", err, calls.Load(), took, row.want, row.calls, row.took)
				}
			})
		})
	}
}
