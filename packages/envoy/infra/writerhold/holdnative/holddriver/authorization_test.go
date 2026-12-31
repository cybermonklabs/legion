//go:build linux

package holddriver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
)

const refusedRestartRead = `envoy-infra buckets restore: UNKNOWN restart: KV_legion_agents's group was not seen led with every copy current after pod envoy-nats-0's restart, since the hub refused the read of it; the row stays held: request $JS.API.STREAM.INFO.KV_legion_agents: this login has no right to send it, and a broker copy that does not know the hold may have decided the login: nats: permissions violation: Permissions Violation for Publish to "$JS.API.STREAM.INFO.KV_legion_agents"`

const (
	heldRefusalMetric = `broker_nats_callout_decisions_total{kind="service",outcome="refused",reason="held"} 1` + "\n"
	stopNotWritten    = "\nholdrecord: POST /v1/nats-hold/log answered 503"
	unreadMetrics     = "unread"
)

func observedWindow(t *testing.T, kind dialobserve.DialKind, connection uint64, aware, unaware string) authorizationWindow {
	t.Helper()
	return observedAnswer(t, kind, connection, dialobserve.Result{Answer: dialobserve.AnswerPONG}, aware, unaware)
}

func observedAnswer(t *testing.T, kind dialobserve.DialKind, connection uint64, result dialobserve.Result, aware, unaware string) authorizationWindow {
	t.Helper()
	var w authorizationWindow
	synctest.Test(t, func(t *testing.T) {
		var decided atomic.Bool
		s := unenforcingReplicaMetricStack(func(req *http.Request) (string, error) {
			switch {
			case !decided.Load():
				return "", nil
			case req.URL.Host == awareReplica:
				return aware, nil
			case unaware == unreadMetrics:
				return "", io.ErrUnexpectedEOF
			}
			return unaware, nil
		})
		a, _ := newAuthorizationObserver(t.Context(), s, nil)
		end := a.start(dialobserve.Attempt{Kind: kind, Connection: connection, Dial: 2})
		decided.Store(true)
		end(result)
		windows, _, outside := a.evidence()
		if len(windows) != 1 || outside || !windows[0].Complete {
			t.Fatalf("windows=%+v outside=%t", windows, outside)
		}
		w = windows[0]
	})
	return w
}

type countedDecision struct {
	replica string
	after   time.Duration
}

// The broker counts a decision after it has answered, and the hub takes the first answer to a login.
// A decision counted late belongs to the window of its login, and to no later one.
func TestAWindowClosesOnlyOnceEachDecisionOfItsLoginIsCounted(t *testing.T) {
	t.Parallel()
	const budget = 1500 * time.Millisecond
	for _, row := range []struct {
		name           string
		kind           dialobserve.DialKind
		answer         string
		decisions      []countedDecision
		aware, unaware uint64
		replica        string
		took           time.Duration
	}{
		{"control: a reconnect decided once", dialobserve.OperatorReconnect, dialobserve.AnswerPONG, []countedDecision{{awareReplica, 0}}, 1, 0, awareReplica, reconnectQuiet},
		{"control: a probe decided once", dialobserve.Probe, dialobserve.AnswerPONG, []countedDecision{{unawareReplica, 0}}, 0, 1, unawareReplica, decisionPoll},
		{"a reconnect's second copy, decided by the unaware replica at the end of its budget", dialobserve.OperatorReconnect, dialobserve.AnswerPONG,
			[]countedDecision{{awareReplica, 0}, {unawareReplica, budget}}, 1, 1, "", 2 * reconnectQuiet},
		{"a reconnect's second copy, decided by the aware replica", dialobserve.OperatorReconnect, dialobserve.AnswerPONG,
			[]countedDecision{{awareReplica, 0}, {awareReplica, budget}}, 2, 0, awareReplica, 2 * reconnectQuiet},
		{"a probe's second count", dialobserve.Probe, dialobserve.AnswerPONG, []countedDecision{{unawareReplica, 0}, {unawareReplica, decisionPoll / 2}}, 0, 2, "", 2 * decisionPoll},
		{"a refused reconnect that neither replica decided", dialobserve.OperatorReconnect, dialobserve.AnswerError, nil, 0, 0, noReplica, reconnectQuiet},
		{"a refused reconnect, decided by the unaware replica at the end of its budget", dialobserve.OperatorReconnect, dialobserve.AnswerError,
			[]countedDecision{{unawareReplica, budget}}, 0, 1, unawareReplica, 2 * reconnectQuiet},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var answered time.Time
				s := unenforcingReplicaMetricStack(func(req *http.Request) (string, error) {
					var count uint64
					for _, d := range row.decisions {
						if d.replica == req.URL.Host && !answered.IsZero() && time.Since(answered) >= d.after {
							count++
						}
					}
					metric := unenforcingReplicaAdmissionMetric(count)
					if row.answer == dialobserve.AnswerError {
						metric = strings.Replace(metric, `outcome="admitted",reason=""`, `outcome="refused",reason="held"`, 1)
					}
					return metric, nil
				})
				a, _ := newAuthorizationObserver(t.Context(), s, nil)
				end := a.start(dialobserve.Attempt{Kind: row.kind, Connection: 1, Dial: 2})
				answered = time.Now()
				end(dialobserve.Result{Answer: row.answer})
				took := time.Since(answered)
				a.start(dialobserve.Attempt{Kind: dialobserve.Probe, Connection: 2, Dial: 1})(dialobserve.Result{Unattributed: dialobserve.ReasonDialFailed})
				windows, _, _ := a.evidence()
				w, next := windows[0], windows[1]
				aware, unaware := replicaTotalDelta(w.Deltas, awareReplica), replicaTotalDelta(w.Deltas, unawareReplica)
				if aware != row.aware || unaware != row.unaware || w.Replica != row.replica {
					t.Errorf("the window holds %d decisions of the aware replica and %d of the unaware, and names %q; want %d, %d and %q",
						aware, unaware, w.Replica, row.aware, row.unaware, row.replica)
				}
				if before := replicaTotalDelta(next.Before, awareReplica) + replicaTotalDelta(next.Before, unawareReplica); before != uint64(len(row.decisions)) {
					t.Errorf("the next window opened on %d counted decisions, want each of the login's %d", before, len(row.decisions))
				}
				if took != row.took {
					t.Errorf("the window closed %s after the answer, want %s", took, row.took)
				}
			})
		})
	}
}

func TestAnAdmittedLoginsWindowIsPlacedOrRetriedOnlyByServiceAdmissions(t *testing.T) {
	t.Parallel()
	const probeRefusal = "held-row-probe"
	admitted := unenforcingReplicaAdmissionMetric
	supplied := map[uint64]bool{1: true}
	unassigned := authorizationWindow{Attempt: dialobserve.Attempt{Connection: 4, Dial: 1, Kind: dialobserve.Probe}, Complete: true, Error: "counter read timed out"}
	refusedLogin := authorizationWindow{Attempt: dialobserve.Attempt{Connection: 1, Dial: 3, Kind: dialobserve.OperatorReconnect},
		Complete: true, Replica: "broker-1", Deltas: refusals("held", 0, 1), Result: dialobserve.Result{Answer: dialobserve.AnswerError, Error: "server refused CONNECT"}}
	for _, decisions := range []struct {
		name, aware, unaware, reconnect string
	}{
		{"four admissions by the aware replica", admitted(4), admitted(0), statusPass},
		{"one admission by the aware replica, two by the unaware", admitted(1), admitted(2), "RETRY"},
		{"two admissions by the unaware replica", admitted(0), admitted(2), "RETRY"},
		{"one refusal by the unaware replica", "", heldRefusalMetric, statusUnknown},
		{"one refusal by the aware replica", heldRefusalMetric, "", statusUnknown},
		{"an admission by the unaware replica and a refusal by the aware", heldRefusalMetric, admitted(1), statusUnknown},
		{"an admission and a refusal by the aware replica", admitted(1) + heldRefusalMetric, "", statusUnknown},
	} {
		for _, row := range []struct {
			name       string
			kind       dialobserve.DialKind
			connection uint64
			want       string
		}{
			{"a supplied reconnect", dialobserve.OperatorReconnect, 1, decisions.reconnect},
			{"a reconnect the command was not given", dialobserve.OperatorReconnect, 5, statusUnknown},
			{"a supplied initial connection", dialobserve.OperatorInitial, 1, statusUnknown},
			{"a probe", dialobserve.Probe, 3, statusUnknown},
		} {
			w := observedWindow(t, row.kind, row.connection, decisions.aware, decisions.unaware)
			windows := []authorizationWindow{attributedWindow(dialobserve.OperatorInitial, 1, "broker-0"), attributedWindow(dialobserve.Probe, 2, "broker-1"), w}
			for _, check := range []struct {
				name             string
				changed, outside bool
				exit             int
				windows          []authorizationWindow
				want             string
			}{
				{"alone", false, false, 1, windows, row.want},
				{"beside an unassigned probe", false, false, 1, append(slices.Clone(windows), unassigned), statusUnknown},
				{"beside a refused login of the operator", false, false, 1, append(slices.Clone(windows), refusedLogin), statusUnknown},
				{"outside the topology", false, true, 1, windows, statusUnknown},
				{"with changed data", true, false, 1, windows, statusFail},
				{"with exit 0", false, false, 0, windows, statusFail},
			} {
				if got := authorizationOutcome(check.changed, check.windows, check.outside, supplied, "held", check.exit, probeRefusal); got != check.want {
					t.Errorf("%s with %s, %s: %s, want %s", row.name, decisions.name, check.name, got, check.want)
				}
			}
			if reason := unenforcingReplicaRetryReason(append(slices.Clone(windows), refusedLogin), supplied); !strings.HasPrefix(reason, "several authorization decisions") {
				t.Errorf("%s with %s: the retry's reason is %q beside a login that the unaware replica refused", row.name, decisions.name, reason)
			}
		}
	}
}

func TestARefusedRestartReadRetriesOnlyWhereItsLoginCouldBeTheUnawareReplicas(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		aware, unaware uint64
		want           string
	}{
		{"decided by the unaware replica", 0, 1, "RETRY"},
		{"decided several times, by the unaware replica too", 1, 2, "RETRY"},
		{"decided by the aware replica", 1, 0, statusUnknown},
		{"decided several times by the aware replica alone", 4, 0, statusUnknown},
	} {
		got, refusal := unenforcingReplicaDetectionOutcome(unenforcingReplicaDetectionObservation{
			Windows: []authorizationWindow{
				attributedWindow(dialobserve.OperatorInitial, 1, "broker-0"),
				attributedWindow(dialobserve.Probe, 2, "broker-0"),
				observedWindow(t, dialobserve.OperatorReconnect, 1, unenforcingReplicaAdmissionMetric(row.aware), unenforcingReplicaAdmissionMetric(row.unaware)),
			},
			Supplied: map[uint64]bool{1: true}, Phase: "held", Exit: 2, Stderr: refusedRestartRead,
		})
		if got != row.want || refusal != "" {
			t.Errorf("%s: outcome=%s refusal=%q, want %s and none", row.name, got, refusal, row.want)
		}
	}
}

func TestAnAdmittedHeldProbeBeforeTheReportFailsWhateverElseTheCommandPrints(t *testing.T) {
	t.Parallel()
	ambiguous := observedWindow(t, dialobserve.OperatorReconnect, 1, unenforcingReplicaAdmissionMetric(1), unenforcingReplicaAdmissionMetric(2))
	for _, finding := range []string{
		boundReportFinding,
		boundReportFinding + stopNotWritten,
		refusalPrefix + "UNKNOWN report: a server's /connz" + stopNotWritten,
	} {
		o := boundReportObservation()
		o.Stderr = finding
		o.Windows[1] = ambiguous
		if got, _ := unenforcingReplicaDetectionOutcome(o); got != "RETRY" {
			t.Errorf("control: with each held probe refused and %q the outcome is %s, want RETRY", finding, got)
		}
		o.Windows[2] = admittedReportProbe("held", 2)
		if got, _ := unenforcingReplicaDetectionOutcome(o); got != statusFail {
			t.Errorf("with an admitted held probe and %q the outcome is %s, want FAIL", finding, got)
		}
	}
}

func TestTheBoundReportStandsBesideAReconnectTheAwareReplicaDecidedSeveralTimes(t *testing.T) {
	t.Parallel()
	o := boundReportObservation()
	o.Windows[1] = observedWindow(t, dialobserve.OperatorReconnect, 1, unenforcingReplicaAdmissionMetric(4), unenforcingReplicaAdmissionMetric(0))
	if got, refusal := unenforcingReplicaDetectionOutcome(o); got != statusPass || refusal != physicallyBoundReportRefusal {
		t.Fatalf("outcome=%s refusal=%q, want PASS by the bound report", got, refusal)
	}
}

func TestAReconnectWithNoConnectionAndNoDecisionCountsForNothing(t *testing.T) {
	t.Parallel()
	refused, admitted := dialobserve.Result{Answer: dialobserve.AnswerError}, dialobserve.Result{Answer: dialobserve.AnswerPONG}
	for _, row := range []struct {
		name           string
		kind           dialobserve.DialKind
		connection     uint64
		result         dialobserve.Result
		aware, unaware string
		change         func(*authorizationWindow)
		want           string
	}{
		{"a supplied reconnect, refused and decided by neither replica", dialobserve.OperatorReconnect, 1, refused, "", "", nil, statusPass},
		{"a supplied reconnect whose line broke before an answer, decided by neither replica", dialobserve.OperatorReconnect, 1, dialobserve.Result{Error: "EOF"}, "", "", nil, statusPass},
		{"its line broke before an answer, though the unaware replica had admitted it", dialobserve.OperatorReconnect, 1, dialobserve.Result{Error: "EOF"}, "", unenforcingReplicaAdmissionMetric(1), nil, "RETRY"},
		{"admitted, though neither replica decided it", dialobserve.OperatorReconnect, 1, admitted, "", "", nil, statusUnknown},
		{"ended without an answer", dialobserve.OperatorReconnect, 1, dialobserve.Result{Unattributed: dialobserve.ReasonClosedBeforeAnswer}, "", "", nil, statusUnknown},
		{"refused by the aware replica", dialobserve.OperatorReconnect, 1, refused, heldRefusalMetric, "", nil, statusUnknown},
		{"refused by the unaware replica", dialobserve.OperatorReconnect, 1, refused, "", heldRefusalMetric, nil, statusUnknown},
		{"a reconnect the command was not given", dialobserve.OperatorReconnect, 5, refused, "", "", nil, statusUnknown},
		{"a supplied initial connection", dialobserve.OperatorInitial, 1, refused, "", "", nil, statusUnknown},
		{"a probe", dialobserve.Probe, 3, refused, "", "", func(w *authorizationWindow) { w.RowPhase = "held" }, statusUnknown},
		{"a replica that was not read", dialobserve.OperatorReconnect, 1, refused, "", unreadMetrics, nil, statusUnknown},
		{"a window that could not be isolated", dialobserve.OperatorReconnect, 1, refused, "", "", func(w *authorizationWindow) { w.Error = "overlap" }, statusUnknown},
	} {
		w := observedAnswer(t, row.kind, row.connection, row.result, row.aware, row.unaware)
		if row.change != nil {
			row.change(&w)
		}
		o := boundReportObservation()
		o.Windows = append(o.Windows, w)
		if got := authorizationOutcome(false, o.Windows, false, o.Supplied, o.Phase, o.Exit, "held-row-probe"); got != row.want {
			t.Errorf("%s, beside a refused probe: %s, want %s", row.name, got, row.want)
		}
		if got, _ := unenforcingReplicaDetectionOutcome(o); got != row.want {
			t.Errorf("%s, beside the bound report: %s, want %s", row.name, got, row.want)
		}
	}
}

func TestAReconnectNeitherReplicaDecidedRecordsTheRequestsTheyDropped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var ended atomic.Bool
		s := unenforcingReplicaMetricStack(func(req *http.Request) (string, error) {
			if ended.Load() && req.URL.Host == awareReplica {
				return `broker_nats_callout_dropped_total{reason="hub_gave_up"} 3` + "\n", nil
			}
			return `broker_nats_callout_dropped_total{reason="hub_gave_up"} 2` + "\n", nil
		})
		a, _ := newAuthorizationObserver(t.Context(), s, nil)
		end := a.start(dialobserve.Attempt{Kind: dialobserve.OperatorReconnect, Connection: 1, Dial: 2})
		ended.Store(true)
		end(dialobserve.Result{Answer: dialobserve.AnswerError})
		windows, _, _ := a.evidence()
		const gaveUp = `reason="hub_gave_up"`
		w := windows[0]
		if w.DroppedBefore[awareReplica][gaveUp] != 2 || w.DroppedAfter[awareReplica][gaveUp] != 3 || w.DroppedAfter[unawareReplica][gaveUp] != 2 {
			t.Fatalf("dropped before %v and after %v; want 2 before, then 3 at the aware replica and 2 at the unaware", w.DroppedBefore, w.DroppedAfter)
		}
	})
}

func attributedWindow(kind dialobserve.DialKind, connection uint64, replica string) authorizationWindow {
	return authorizationWindow{Attempt: dialobserve.Attempt{Connection: connection, Dial: 1, Kind: kind},
		Complete: true, Replica: replica, Deltas: admittedBy(1, replica).Deltas, Result: dialobserve.Result{Answer: dialobserve.AnswerPONG}}
}

// Controls change one fact of an otherwise passing attempt. Removing the named
// gate from authorizationOutcome makes its corresponding row fail.
func TestAuthorizationWindowVerdictIncludesReconnectsAndProbes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*[]authorizationWindow, *bool, *string)
		want   string
	}{
		{"aware operators and explicit refusal", func(*[]authorizationWindow, *bool, *string) {}, statusPass},
		{"unaware supplied reconnect", func(w *[]authorizationWindow, _ *bool, _ *string) {
			*w = append(*w, attributedWindow(dialobserve.OperatorReconnect, 1, "broker-1"))
		}, "RETRY"},
		{"unattributed reconnect", func(w *[]authorizationWindow, _ *bool, _ *string) {
			*w = append(*w, authorizationWindow{Attempt: dialobserve.Attempt{Connection: 1, Kind: dialobserve.OperatorReconnect}, Complete: true, Error: "counter read timed out"})
		}, statusUnknown},
		{"unattributed probe", func(w *[]authorizationWindow, _ *bool, _ *string) { (*w)[1].Error = "before counters failed" }, statusUnknown},
		{"no exact refusal", func(_ *[]authorizationWindow, _ *bool, r *string) { *r = "" }, statusUnknown},
		{"missing completion", func(w *[]authorizationWindow, _ *bool, _ *string) { (*w)[0].Complete = false }, statusUnknown},
		{"overlapping windows", func(w *[]authorizationWindow, _ *bool, _ *string) {
			(*w)[0].Error = "overlap"
			(*w)[1].Error = "overlap"
		}, statusUnknown},
		{"mixed reconnect cannot identify unaware replica", func(w *[]authorizationWindow, _ *bool, _ *string) {
			r := attributedWindow(dialobserve.OperatorReconnect, 1, "broker-1")
			r.Deltas["broker-0"]["kind=service,outcome=admitted,reason="] = 1
			r.Replica = ""
			*w = append(*w, r)
		}, statusUnknown},
		{"outside topology forbids retry", func(w *[]authorizationWindow, o *bool, _ *string) {
			*o = true
			*w = append(*w, attributedWindow(dialobserve.OperatorReconnect, 1, "broker-1"))
		}, statusUnknown},
		{"no probe window", func(w *[]authorizationWindow, _ *bool, _ *string) { *w = (*w)[:1] }, statusUnknown},
		{"no observed windows", func(w *[]authorizationWindow, _ *bool, _ *string) { *w = nil }, statusUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			windows := []authorizationWindow{attributedWindow(dialobserve.OperatorInitial, 1, "broker-0"), attributedWindow(dialobserve.Probe, 2, "broker-1")}
			outside, refusal := false, "held-row-probe"
			row.change(&windows, &outside, &refusal)
			supplied := map[uint64]bool{1: true}
			if got := authorizationOutcome(false, windows, outside, supplied, "held", 1, refusal); got != row.want {
				t.Fatalf("verdict=%s want=%s windows=%+v", got, row.want, windows)
			}
			if got := authorizationOutcome(true, windows, outside, supplied, "held", 1, refusal); got != statusFail {
				t.Fatalf("changed data=%s", got)
			}
			if got := authorizationOutcome(false, windows, outside, supplied, "held", 0, refusal); got != statusFail {
				t.Fatalf("exit zero=%s", got)
			}
		})
	}
}

// A window's evidence keeps the attempt's own reason beside the window's attribution error. Under
// one JSON name for both, encoding/json keeps only the window's field and drops the attempt's.
func TestAuthorizationWindowEvidenceKeepsTheAttemptsReason(t *testing.T) {
	t.Parallel()
	w := authorizationWindow{
		Attempt: dialobserve.Attempt{Connection: 1, Dial: 2, Kind: dialobserve.OperatorReconnect, Unattributed: dialobserve.ReasonReconnectURLOutside},
		Error:   "after counters: did not observe both replicas",
	}
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var evidence map[string]any
	if err := json.Unmarshal(raw, &evidence); err != nil {
		t.Fatal(err)
	}
	if evidence["unattributed"] != string(dialobserve.ReasonReconnectURLOutside) || evidence["attribution_error"] != w.Error {
		t.Fatalf("window evidence = %s; want the attempt's reason and the window's attribution error", raw)
	}
}

func TestAuthorizationWindowsSerializeInitialReconnectAndProbe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var aware, unaware atomic.Uint64
		s := unenforcingReplicaMetricStack(func(req *http.Request) (string, error) {
			if req.URL.Host == "broker-0" {
				return unenforcingReplicaAdmissionMetric(aware.Load()), nil
			}
			return unenforcingReplicaAdmissionMetric(unaware.Load()), nil
		})
		a, _ := newAuthorizationObserver(t.Context(), s, nil)
		initial := a.start(dialobserve.Attempt{Kind: dialobserve.OperatorInitial, Connection: 1, Dial: 1})
		reconnectStarted := make(chan func(dialobserve.Result), 1)
		go func() {
			reconnectStarted <- a.start(dialobserve.Attempt{Kind: dialobserve.OperatorReconnect, Connection: 1, Dial: 2})
		}()
		synctest.Wait()
		if len(reconnectStarted) != 0 {
			t.Fatal("reconnect overlapped initial window")
		}
		aware.Add(1)
		initial(dialobserve.Result{Answer: dialobserve.AnswerPONG})
		reconnect := <-reconnectStarted
		probeStarted := make(chan func(dialobserve.Result), 1)
		go func() { probeStarted <- a.start(dialobserve.Attempt{Kind: dialobserve.Probe, Connection: 2, Dial: 1}) }()
		synctest.Wait()
		if len(probeStarted) != 0 {
			t.Fatal("probe overlapped reconnect window")
		}
		unaware.Add(1)
		reconnect(dialobserve.Result{Answer: dialobserve.AnswerPONG})
		probe := <-probeStarted
		unaware.Add(1)
		probe(dialobserve.Result{Answer: dialobserve.AnswerPONG})
		windows, _, outside := a.evidence()
		if outside || len(windows) != 3 {
			t.Fatalf("windows=%+v outside=%t", windows, outside)
		}
		for i, w := range windows {
			want := "broker-1"
			if i == 0 {
				want = "broker-0"
			}
			if !w.Complete || w.Error != "" || w.Replica != want || unenforcingReplicaAdmission(w.Deltas) != want || w.Before == nil || w.After == nil {
				t.Fatalf("window %d=%+v", i, w)
			}
		}
		if got := authorizationOutcome(false, windows, false, map[uint64]bool{1: true}, "held", 1, "held-row-probe"); got != "RETRY" {
			t.Fatalf("supplied reconnect=%s", got)
		}
		a.notify(dialobserve.Event{Connection: 1, Kind: dialobserve.EventOutsideTopology})
		windows, _, outside = a.evidence()
		if !outside || authorizationOutcome(false, windows, outside, map[uint64]bool{1: true}, "held", 1, "held-row-probe") != statusUnknown {
			t.Fatal("a later outside-topology event still permitted RETRY")
		}
	})
}

func TestAuthorizationWindowOverlapAndCasesStaySeparate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := unenforcingReplicaMetricStack(func(*http.Request) (string, error) { return unenforcingReplicaAdmissionMetric(0), nil })
		a, _ := newAuthorizationObserver(t.Context(), s, nil)
		first := a.start(dialobserve.Attempt{Kind: dialobserve.OperatorInitial, Connection: 1})
		second := make(chan func(dialobserve.Result), 1)
		go func() { second <- a.start(dialobserve.Attempt{Kind: dialobserve.Probe, Connection: 2}) }()
		synctest.Wait()
		other, _ := newAuthorizationObserver(t.Context(), s, nil)
		independent := other.start(dialobserve.Attempt{Kind: dialobserve.Probe, Connection: 1})
		independent(dialobserve.Result{Unattributed: "test closes its independent window"})
		if other.windowCount() != 1 || a.windowCount() != 2 {
			t.Fatal("case observers shared records")
		}
		time.Sleep(25 * time.Second)
		synctest.Wait()
		(<-second)(dialobserve.Result{Unattributed: "lock deadline"})
		first(dialobserve.Result{Unattributed: dialobserve.ReasonCompletionTimeout})
		windows, _, _ := a.evidence()
		for _, w := range windows {
			if !w.Complete || w.Error == "" || w.Replica != "" {
				t.Fatalf("overlap attributed: %+v", w)
			}
		}
	})
}

func TestAuthorizationWindowCounterReadFailureCannotAttribute(t *testing.T) {
	t.Parallel()
	for _, failedBefore := range []bool{false, true} {
		s := unenforcingReplicaMetricStack(func(*http.Request) (string, error) { return unenforcingReplicaAdmissionMetric(0), nil })
		a, _ := newAuthorizationObserver(context.Background(), s, nil)
		if failedBefore {
			s.httpClient.Transport = unenforcingReplicaMetricRead(func(*http.Request) (string, error) { return "", io.ErrUnexpectedEOF })
		}
		end := a.start(dialobserve.Attempt{Kind: dialobserve.OperatorReconnect, Connection: 1})
		s.httpClient.Transport = unenforcingReplicaMetricRead(func(*http.Request) (string, error) { return "", io.ErrUnexpectedEOF })
		end(dialobserve.Result{Answer: dialobserve.AnswerPONG})
		windows, _, _ := a.evidence()
		if len(windows) != 1 || !windows[0].Complete || windows[0].Error == "" || windows[0].Replica != "" {
			t.Fatalf("counter failure attributed: %+v", windows)
		}
	}
}
