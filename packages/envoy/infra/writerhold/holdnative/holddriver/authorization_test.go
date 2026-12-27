//go:build linux

package holddriver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
)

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
