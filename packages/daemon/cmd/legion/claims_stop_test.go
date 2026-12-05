package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const stoppedWorker = legionclaim.Token("legion-legion-legion-209-implementer")

type stopSeen struct{ state, incarnation string }

var (
	heldIdle    = stopSeen{"idle", "first"}
	stopRetired = stopSeen{"retired", ""}
)

func heldDaemon(t *testing.T, answers ...stopSeen) (string, func() int) {
	t.Helper()
	claimAs := func(seen stopSeen) api.OperatorClaim {
		c := api.OperatorClaim{Token: stoppedWorker, Tree: "LEGION-208", Issue: "LEGION-209", Role: "implementer", State: seen.state, Generation: 1,
			Pending: &api.DeliveryView{ID: "delivery-7", Task: "implement the plan"}}
		if seen.incarnation != "" {
			c.Locator = &runtime.Locator{Runtime: "tmux", Claim: stoppedWorker, Incarnation: seen.incarnation}
		}
		return c
	}
	var mu sync.Mutex
	served := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == claimsRoute+"/"+string(stoppedWorker)+"/stop":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(claimAs(heldIdle))
		case r.Method == http.MethodGet && r.URL.Path == claimsRoute:
			mu.Lock()
			seen := answers[min(served, len(answers)-1)]
			served++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(api.OperatorClaims{Claims: []api.OperatorClaim{claimAs(seen)}})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Port(), func() int { mu.Lock(); defer mu.Unlock(); return served }
}

func claimsAgainst(t *testing.T, port, wait string, extra ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	args := append([]string{"legion", "claims", "stop", "--port", port, "--operator-token-file", operatorTokenFile(t), "--claim", string(stoppedWorker), "--wait", wait}, extra...)
	code := run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestClaimsStopSaysAStopHeldForTheReportIsHeldAndWaitsForIt(t *testing.T) {
	t.Parallel()
	port, lists := heldDaemon(t, heldIdle, heldIdle, stopRetired)
	code, out, errb := claimsAgainst(t, port, "10s")
	if want := "legion-legion-legion-209-implementer implementer LEGION-209 retired - 1 0 - - - -\n"; code != 0 || out != want {
		t.Fatalf("stop = %d, stdout %q, stderr %q, want 0 and %q", code, out, errb, want)
	}
	for _, want := range []string{
		"the stop of legion-legion-legion-209-implementer is held for the report of the turn of its task delivery-7",
		"the report wait's bound (worker_turn_start_timeout_seconds)",
		"counted from that turn's end, or from the reconnect or the stop where the daemon restarted or the worker's connection was cut since that turn ended",
		"the daemon's log line of the hold names when it comes (due)", "the reconnect deadline",
	} {
		if !strings.Contains(errb, want) {
			t.Fatalf("stop said %q, want %q", errb, want)
		}
	}
	if got := lists(); got != 3 {
		t.Fatalf("listed %d times, want 3", got)
	}
}

func TestClaimsStopJSONPrintsTheStoppedClaimAsOneLine(t *testing.T) {
	t.Parallel()
	port, _ := heldDaemon(t, heldIdle, stopRetired)
	code, out, errb := claimsAgainst(t, port, "10s", "--json")
	var got api.OperatorClaim
	if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil || got.State != "retired" || !strings.HasSuffix(out, "}\n") || strings.Count(out, "\n") != 1 {
		t.Fatalf("stop --json = %d, %q, %q (%v), want retired on one JSON line", code, out, errb, err)
	}
	if !strings.Contains(errb, "is held for the report") {
		t.Fatalf("stop said %q, want the hold on stderr", errb)
	}
}

func TestClaimsStopStopsAtEveryOtherEndOfAHeldStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		seen stopSeen
		want string
	}{
		{stopSeen{"failed", ""}, "is failed, so the held stop was dropped and it is not stopped"},
		{stopSeen{"suspended", ""}, "is suspended, so the held stop was dropped and it is not stopped"},
		{stopSeen{"launching", ""}, "no longer holds the stop of legion-legion-legion-209-implementer, which is launching: the process the stop waited on was let go"},
		{stopSeen{"idle", "second"}, "no longer holds the stop of legion-legion-legion-209-implementer, which is idle: the process the stop waited on was let go"},
	} {
		t.Run(tc.seen.state+" "+tc.seen.incarnation, func(t *testing.T) {
			port, lists := heldDaemon(t, heldIdle, tc.seen)
			code, out, errb := claimsAgainst(t, port, "1h")
			if code != 1 || out != "" || !strings.Contains(errb, tc.want) || lists() != 2 {
				t.Fatalf("stop = %d, stdout %q, stderr %q, %d lists; want 1, no output and %q after two lists", code, out, errb, lists(), tc.want)
			}
		})
	}
}

func TestClaimsStopFailsWhenTheHeldStopOutlastsTheWait(t *testing.T) {
	// Not parallel: its call has 1 s to be refused as still idle, time the load of tests running beside it could use up, which ends the call as unanswered instead.
	port, _ := heldDaemon(t, heldIdle)
	code, out, errb := claimsAgainst(t, port, "1s")
	if want := "is still idle after the --wait bound of 1s, its stop held for the report of its take's turn"; code != 1 || out != "" || !strings.Contains(errb, want) {
		t.Fatalf("stop = %d, stdout %q, stderr %q; want 1 with %q on stderr", code, out, errb, want)
	}
}
