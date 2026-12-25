//go:build linux

package holddriver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
)

func TestUnenforcingReplicaOutcomeKeepsInconclusiveEvidenceUnknown(t *testing.T) {
	t.Parallel()
	aware := []connectObservation{admittedBy(1, "broker-0"), admittedBy(2, "broker-0"), admittedBy(3, "broker-0")}
	for _, row := range []struct {
		name     string
		connects []connectObservation
		phase    string
		exit     int
	}{
		{
			name: "no operator observations", phase: "held", exit: 1,
		},
		{
			name:     "a missing observation cannot be renumbered away",
			connects: []connectObservation{aware[0], admittedBy(3, "broker-0"), admittedBy(4, "broker-0")},
			phase:    "held", exit: 1,
		},
		{
			name:     "unattributed operator connect",
			connects: []connectObservation{aware[0], {Attempt: 2}, aware[2]},
			phase:    "held", exit: 1,
		},
		{
			name: "zero unaware increments do not prove an aware admission",
			connects: []connectObservation{aware[0], {
				Attempt: 2,
				Deltas:  map[string]map[string]uint64{"broker-0": {}, "broker-1": {}},
			}, aware[2]},
			phase: "held", exit: 1,
		},
		{
			name: "one replica was not observed",
			connects: []connectObservation{aware[0], {
				Attempt: 2,
				Deltas: map[string]map[string]uint64{
					"broker-0": {"kind=service,outcome=admitted,reason=": 1},
				},
			}, aware[2]},
			phase: "held", exit: 1,
		},
		{
			name: "multiple admissions cannot identify the operator",
			connects: []connectObservation{aware[0], {
				Attempt: 2,
				Deltas: map[string]map[string]uint64{
					"broker-0": {"kind=service,outcome=admitted,reason=": 2},
					"broker-1": {},
				},
			}, aware[2]},
			phase: "held", exit: 1,
		},
		{
			name: "prepare is not held", connects: aware, phase: "prepare", exit: 1,
		},
		{
			name: "phase was not read", connects: aware, exit: 1,
		},
		{
			name: "UNKNOWN before held is not retried", connects: aware[:2], phase: "prepare", exit: 2,
		},
		{
			name: "UNKNOWN after held is not a refusal or retry", connects: aware, phase: "held", exit: 2,
		},
		{
			name: "an unexpected exit is not a refusal", connects: aware, phase: "held", exit: -1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := unenforcingReplicaOutcome(false, row.connects, row.phase, row.exit); got != statusUnknown {
				t.Fatalf("unenforcingReplicaOutcome = %s, want %s", got, statusUnknown)
			}
		})
	}
}

func TestUnenforcingReplicaOutcomeFailsBeforeRetryingSuccess(t *testing.T) {
	t.Parallel()
	connects := []connectObservation{admittedBy(1, "broker-1")}
	if got := unenforcingReplicaOutcome(false, connects, "prepare", 0); got != statusFail {
		t.Fatalf("unenforcingReplicaOutcome = %s, want %s", got, statusFail)
	}
}

func TestUnenforcingReplicaOutcomeRetriesAnUnawareConnectAfterSet(t *testing.T) {
	t.Parallel()
	connects := []connectObservation{
		admittedBy(1, "broker-0"), admittedBy(2, "broker-0"), admittedBy(3, "broker-0"), admittedBy(4, "broker-1"),
	}
	if got := unenforcingReplicaOutcome(false, connects, "held", 2); got != "RETRY" {
		t.Fatalf("unenforcingReplicaOutcome = %s, want RETRY", got)
	}
}

func TestUnenforcingReplicaOutcomeDoesNotInferCallbackFromConnectionCount(t *testing.T) {
	t.Parallel()
	var connects []connectObservation
	for count := 1; count <= 4; count++ {
		connects = append(connects, admittedBy(count, "broker-0"))
		if got := unenforcingReplicaOutcome(false, connects, "held", 1); got != statusPass {
			t.Fatalf("%d supplied aware connections = %s, want qualifying observations; caller must still prove the exact refusal", count, got)
		}
	}
}

func TestUnenforcingReplicaOutcomeAuthorizationWindows(t *testing.T) {
	t.Parallel()
	aware := admittedBy(1, "broker-0")
	mixed := admittedBy(2, "broker-0")
	mixed.Deltas["broker-1"]["kind=service,outcome=admitted,reason="] = 1
	overlapping := admittedBy(2, "broker-1")
	overlapping.Deltas["broker-1"]["kind=service,outcome=admitted,reason="] = 2
	anotherDecision := admittedBy(2, "broker-1")
	anotherDecision.Deltas["broker-0"]["kind=service,outcome=refused,reason=held"] = 1

	// connectObservation has no connection identity or lifecycle event.
	// Reconnect rows supply an additional authorization window, not proof of a reconnect.
	// An aware-only PASS means eligibility for the caller's separate exact-refusal check.
	for _, row := range []struct {
		name     string
		connects []connectObservation
		want     string
	}{
		{
			name:     "aware-only authorizations remain eligible for refusal evidence",
			connects: []connectObservation{aware, admittedBy(2, "broker-0")},
			want:     statusPass,
		},
		{
			name:     "attributed unaware initial authorization",
			connects: []connectObservation{admittedBy(1, "broker-1")},
			want:     "RETRY",
		},
		{
			name:     "attributed unaware authorization supplied as a reconnect",
			connects: []connectObservation{aware, admittedBy(2, "broker-1")},
			want:     "RETRY",
		},
		{
			name:     "unattributed authorization supplied as a reconnect",
			connects: []connectObservation{aware, {Attempt: 2}},
			want:     statusUnknown,
		},
		{
			name:     "missing authorization window cannot be renumbered away",
			connects: []connectObservation{aware, admittedBy(3, "broker-0")},
			want:     statusUnknown,
		},
		{
			name:     "mixed aware and unaware window cannot attribute a reconnect",
			connects: []connectObservation{aware, mixed},
			want:     statusUnknown,
		},
		{
			name:     "overlapping unaware admissions cannot identify the operator",
			connects: []connectObservation{aware, overlapping},
			want:     statusUnknown,
		},
		{
			name:     "unaware admission overlapping another decision is unattributed",
			connects: []connectObservation{aware, anotherDecision},
			want:     statusUnknown,
		},
		{
			name: "unaware admission without the aware replica reading is unattributed",
			connects: []connectObservation{aware, {
				Attempt: 2,
				Deltas: map[string]map[string]uint64{
					"broker-1": {"kind=service,outcome=admitted,reason=": 1},
				},
			}},
			want: statusUnknown,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Run("verdict", func(t *testing.T) {
				if got := unenforcingReplicaOutcome(false, row.connects, "held", 1); got != row.want {
					t.Fatalf("unenforcingReplicaOutcome = %s, want %s", got, row.want)
				}
			})
			t.Run("changed protected state fails first", func(t *testing.T) {
				if got := unenforcingReplicaOutcome(true, row.connects, "held", 1); got != statusFail {
					t.Fatalf("unenforcingReplicaOutcome = %s, want %s", got, statusFail)
				}
			})
			t.Run("command exit zero fails first", func(t *testing.T) {
				if got := unenforcingReplicaOutcome(false, row.connects, "held", 0); got != statusFail {
					t.Fatalf("unenforcingReplicaOutcome = %s, want %s", got, statusFail)
				}
			})
		})
	}
}

func TestUnenforcingReplicaProbeRefusalRequiresAnExactAdmissionFinding(t *testing.T) {
	t.Parallel()
	const prefix = "envoy-infra buckets restore: "
	const held = "probe: the hub admitted the hold's probe under a held row: the auth service does not refuse clients during the hold"
	const own = "proof: server nats-0 (pod nats-0, id N123) admitted the probe on its own client address"
	for _, row := range []struct {
		name   string
		stderr string
		want   string
	}{
		{"held row", prefix + held + "\n", "held-row-probe"},
		{"restarted own address", prefix + own + "\n", "restarted-server-own-address-probe"},
		{"no command finding", held, ""},
		{"UNKNOWN quoting admission", prefix + "UNKNOWN " + held, ""},
		{"probe timeout", prefix + "UNKNOWN probe: the probe's connect to the hub: context deadline exceeded", ""},
		{"different probe refusal", prefix + "probe: the admitted-probe record is missing", ""},
		{"kept server id", prefix + "proof: server nats-0 (pod nats-0, id N123) kept its step-1 id across its pod's restart: its nats-server did not restart", ""},
		{"different proof refusal", prefix + "proof: server nats-0 reloaded its configuration", ""},
		{"missing server id", prefix + strings.Replace(own, "id N123", "id ", 1), ""},
		{"missing pod", prefix + strings.Replace(own, "pod nats-0", "pod ", 1), ""},
		{"another step quoting own address", prefix + "report: " + own, ""},
		{"multiple findings", prefix + held + "\n" + prefix + "UNKNOWN report: unread", ""},
		{"finding with another failure appended", prefix + own + ": another failure", ""},
		{"report only", prefix + `report: a connection other than the caller's and the auth service's stayed listed across two readings: server nats-0 (pod nats-0, id N123) cid 7 name "envoy-auth v1" user "U123" account ""`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := unenforcingReplicaProbeRefusal(row.stderr); got != row.want {
				t.Fatalf("probe refusal = %q, want %q", got, row.want)
			}
		})
	}
}

// These metric inputs exercise the fixture's real scrape/diff/wait code. They do not simulate an
// auth server or supply a grant; the external-process CI case must prove those separately.
type unenforcingReplicaMetricRead func(*http.Request) (string, error)

func (read unenforcingReplicaMetricRead) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	body, err := read(req)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func unenforcingReplicaMetricStack(read unenforcingReplicaMetricRead) *stack {
	return &stack{
		httpClient: &http.Client{Transport: read},
		replicas: []*brokerReplica{
			{name: "broker-0", metricsAddr: "broker-0"},
			{name: "broker-1", metricsAddr: "broker-1"},
		},
	}
}

func unenforcingReplicaAdmissionMetric(count uint64) string {
	return fmt.Sprintf("broker_nats_callout_decisions_total{kind=\"service\",outcome=\"admitted\",reason=\"\"} %d\n", count)
}

func TestUnenforcingReplicaAttributionWaitsForAPositiveDecision(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
		defer cancel()
		started := time.Now()
		deadline, _ := ctx.Deadline()
		s := unenforcingReplicaMetricStack(func(req *http.Request) (string, error) {
			if got, ok := req.Context().Deadline(); !ok || !got.Equal(deadline) {
				t.Fatalf("metrics deadline = %v, %t; want original %v", got, ok, deadline)
			}
			count := uint64(11)
			if req.URL.Host == "broker-0" {
				count = 7
				if time.Since(started) >= 200*time.Millisecond {
					count++
				}
			}
			return unenforcingReplicaAdmissionMetric(count), nil
		})
		before, err := s.snapshotDecisions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		candidate := unenforcingReplicaCandidate{Candidate: 1, Connection: 1, Before: before}
		if err := s.awaitAttribution(ctx, &candidate, unenforcingReplicaAdmission); err != nil {
			t.Fatal(err)
		}
		if candidate.Replica != "broker-0" || decisionDelta(candidate.Deltas, "broker-0", "service", "admitted", "") != 1 ||
			replicaTotalDelta(candidate.Deltas, "broker-1") != 0 || time.Since(started) != 200*time.Millisecond {
			t.Fatalf("attribution after %s = %+v; want the delayed single aware admission, not the earlier zero readings", time.Since(started), candidate)
		}
	})
}

func TestUnenforcingReplicaAttributionKeepsMissingOrLateEvidenceUnknown(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late=%t", late), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
				defer cancel()
				deadline, _ := ctx.Deadline()
				time.Sleep(4*time.Minute - 250*time.Millisecond)
				s := unenforcingReplicaMetricStack(func(req *http.Request) (string, error) {
					if got, ok := req.Context().Deadline(); !ok || !got.Equal(deadline) {
						t.Fatalf("metrics request reset deadline: %v, %t; want %v", got, ok, deadline)
					}
					if late && req.URL.Host == "broker-0" {
						return unenforcingReplicaAdmissionMetric(1), nil
					}
					if late && req.URL.Host == "broker-1" {
						// A completed response can reach the caller after its deadline.
						time.Sleep(300 * time.Millisecond)
					}
					return unenforcingReplicaAdmissionMetric(0), nil
				})
				candidate := unenforcingReplicaCandidate{
					Candidate: 1, Connection: 1,
					Before: map[string]map[string]uint64{"broker-0": {}, "broker-1": {}},
				}
				err := s.awaitAttribution(ctx, &candidate, unenforcingReplicaAdmission)
				if !errors.Is(err, context.DeadlineExceeded) || candidate.Replica != "" || candidate.Supplied {
					t.Fatalf("attribution = %+v, %v; want inconclusive deadline, never supplied", candidate, err)
				}
				if !late && !time.Now().Equal(deadline) {
					t.Fatalf("missing evidence ended at %v, want original deadline %v", time.Now(), deadline)
				}
				if late && decisionDelta(candidate.Deltas, "broker-0", "service", "admitted", "") != 1 {
					t.Fatalf("late positive evidence was discarded: %+v", candidate)
				}
			})
		})
	}
}

func TestUnenforcingReplicaAttributionDoesNotWaitAwayAmbiguityOrCounterLoss(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		before  map[string]map[string]uint64
		aware   uint64
		unaware uint64
	}{
		{"both admitted", map[string]map[string]uint64{"broker-0": {}, "broker-1": {}}, 1, 1},
		{"two aware admissions", map[string]map[string]uint64{"broker-0": {}, "broker-1": {}}, 2, 0},
		{"counter decreased", map[string]map[string]uint64{"broker-0": {"kind=service,outcome=admitted,reason=": 2}, "broker-1": {}}, 1, 0},
		{"missing before replica", map[string]map[string]uint64{"broker-0": {}}, 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()
				reads := 0
				s := unenforcingReplicaMetricStack(func(req *http.Request) (string, error) {
					reads++
					count := row.aware
					if req.URL.Host == "broker-1" {
						count = row.unaware
					}
					return unenforcingReplicaAdmissionMetric(count), nil
				})
				candidate := unenforcingReplicaCandidate{Candidate: 1, Connection: 1, Before: row.before}
				err := s.awaitAttribution(t.Context(), &candidate, unenforcingReplicaAdmission)
				if err == nil || candidate.Replica != "" || candidate.After == nil || candidate.Deltas == nil ||
					reads != 2 || !time.Now().Equal(started) {
					t.Fatalf("attribution = %+v, %v after %d reads and %s; want one preserved ambiguous reading and no retry", candidate, err, reads, time.Since(started))
				}
			})
		})
	}
}

func TestUnenforcingReplicaCandidateErrorsConsumeTheSharedAllowanceWithoutRetry(t *testing.T) {
	t.Parallel()
	// Earlier stacks/rejections left one entry. Neither this hook nor a new hook may refill it.
	remaining := 1
	reads, dials := 0, 0
	s := unenforcingReplicaMetricStack(func(*http.Request) (string, error) {
		reads++
		return unenforcingReplicaAdmissionMetric(0), nil
	})
	s.authorization, _ = newAuthorizationObserver(t.Context(), s, nil)
	next := func(context.Context) (*nats.Conn, error) {
		end := s.authorization.start(dialobserve.Attempt{Connection: 1, Kind: dialobserve.OperatorInitial})
		defer end(dialobserve.Result{Unattributed: dialobserve.ReasonDialFailed})
		dials++
		return nil, nats.ErrDisconnected
	}
	operators := &unenforcingReplicaOperators{remaining: &remaining}
	ctx := t.Context()
	nc, err := operators.connect(ctx, s, next)
	if nc != nil || !errors.Is(err, nats.ErrDisconnected) || remaining != 0 || dials != 1 || reads != 4 ||
		len(operators.connects) != 0 || len(operators.candidates) != 1 || operators.candidates[0].Error == "" ||
		operators.candidates[0].Before == nil || operators.candidates[0].After == nil || ctx.Err() != nil {
		t.Fatalf("rejected dial = %v, %v; remaining=%d dials=%d reads=%d candidates=%+v; want preserved error, usable context and no retry", nc, err, remaining, dials, reads, operators.candidates)
	}
	_, again := operators.connect(ctx, s, next)
	exhausted := &unenforcingReplicaOperators{remaining: &remaining}
	_, exhaustedErr := exhausted.connect(ctx, s, next)
	if !errors.Is(again, nats.ErrDisconnected) || exhaustedErr == nil || remaining != 0 || dials != 1 || reads != 4 {
		t.Fatalf("shared exhaustion = %v / %v; remaining=%d dials=%d reads=%d; want no further dial or observation", again, exhaustedErr, remaining, dials, reads)
	}
}

func TestUnenforcingReplicaHookChecksDeadlineBeforeAndAfterTheRealDial(t *testing.T) {
	t.Parallel()
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("expired_before=%t", expired), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if expired {
					time.Sleep(time.Second)
				}
				s := unenforcingReplicaMetricStack(func(*http.Request) (string, error) {
					return unenforcingReplicaAdmissionMetric(0), nil
				})
				s.authorization, _ = newAuthorizationObserver(ctx, s, nil)
				remaining, dials := 2, 0
				operators := &unenforcingReplicaOperators{remaining: &remaining}
				nc, err := operators.connect(ctx, s, func(context.Context) (*nats.Conn, error) {
					end := s.authorization.start(dialobserve.Attempt{Connection: 1, Kind: dialobserve.OperatorInitial})
					defer end(dialobserve.Result{Unattributed: "dial did not complete"})
					dials++
					// The production dial does not honor ctx. Check the returned result; do not
					// assert that the hook can interrupt the call at the one-second deadline.
					time.Sleep(2 * time.Second)
					return nil, nil
				})
				if nc != nil || !errors.Is(err, context.DeadlineExceeded) || len(operators.connects) != 0 {
					t.Fatalf("late dial = %v, %v, supplied=%+v; want no connection supplied", nc, err, operators.connects)
				}
				if expired {
					if dials != 0 || remaining != 2 || len(operators.candidates) != 0 {
						t.Fatalf("expired hook dialed or consumed a candidate: dials=%d remaining=%d candidates=%+v", dials, remaining, operators.candidates)
					}
				} else if dials != 1 || remaining != 1 || len(operators.candidates) != 1 || operators.candidates[0].Error == "" {
					t.Fatalf("late dial was retried or omitted: dials=%d remaining=%d candidates=%+v", dials, remaining, operators.candidates)
				}
			})
		})
	}
}

func TestUnenforcingReplicaAdmissionNamesOnlyOneUnambiguousServiceDecision(t *testing.T) {
	t.Parallel()
	for _, replica := range []string{"broker-0", "broker-1"} {
		deltas := admittedBy(1, replica).Deltas
		if got := unenforcingReplicaAdmission(deltas); got != replica {
			t.Fatalf("single %s admission attributed to %q", replica, got)
		}
		deltas["broker-0"]["kind=service,outcome=refused,reason=held"] = 1
		if got := unenforcingReplicaAdmission(deltas); got != "" {
			t.Fatalf("admission plus another decision attributed to %q, want ambiguous", got)
		}
	}
}
