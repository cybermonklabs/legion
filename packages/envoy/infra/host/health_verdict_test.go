package host_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/listenerwire"
)

// healthResult is one read of a listener's /healthz: the HTTP code, and the status and error its
// body names (listenerwire.Health), or err, what kept the read or the decode of its body from
// ending. code is 0 when no answer came.
type healthResult struct {
	code    int
	status  string
	errText string
	err     error
}

// healthAnswer reads url, a listener's /healthz, once, with a 3-s client, and decodes the status
// and the error of its body whatever the HTTP code: the answer that names a refusal of the
// listener's NATS credential is a 503 with the body every answer has (natsStart.healthz in
// cmd/listener).
func healthAnswer(url string) healthResult {
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return healthResult{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	var body listenerwire.Health
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return healthResult{code: resp.StatusCode, err: err}
	}
	return healthResult{code: resp.StatusCode, status: body.Status, errText: body.Error}
}

// healthVerdict is what one /healthz answer tells the negative control of a listener whose NATS
// credential the server refuses (requireRefused).
type healthVerdict int

const (
	// verdictWait: the answer proves neither outcome, so the control reads /healthz again.
	verdictWait healthVerdict = iota
	// verdictRefused: the answer names the server's refusal of the credential, so the control ends.
	verdictRefused
	// verdictHealthy: the listener answers healthy, so the control fails at once.
	verdictHealthy
)

func (v healthVerdict) String() string {
	switch v {
	case verdictWait:
		return "verdictWait"
	case verdictRefused:
		return "verdictRefused"
	case verdictHealthy:
		return "verdictHealthy"
	}
	return "healthVerdict(" + strconv.Itoa(int(v)) + ")"
}

// natsCredentialRefused opens the error of the 503 a listener answers while its start waits out a
// refusal of its NATS credential (natsStart.healthz in cmd/listener).
const natsCredentialRefused = "nats credential refused: "

// refusalVerdict reads one /healthz answer of a listener whose NATS credential the server refuses.
// An answer whose status is healthy fails the control whatever its code: a listener answers
// healthy only once its NATS connection is up. A 503 unhealthy whose error names the refusal of
// the credential ends it. Every other answer, a dial or read that failed and a body that does not
// decode prove neither, so the control reads again: starting comes before the first refusal, and
// a degraded answer or an unhealthy one that names another fault is no proof that NATS refused
// the credential.
func refusalVerdict(r healthResult) healthVerdict {
	switch {
	case r.err != nil:
		return verdictWait
	case r.status == listenerwire.HealthHealthy:
		return verdictHealthy
	case r.code == http.StatusServiceUnavailable && r.status == listenerwire.HealthUnhealthy &&
		strings.HasPrefix(r.errText, natsCredentialRefused):
		return verdictRefused
	}
	return verdictWait
}

// readHealthz returns a /healthz body captured from the listener, under testdata/healthz.
func readHealthz(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "healthz", name))
	if err != nil {
		t.Fatalf("read the captured /healthz body %s: %v", name, err)
	}
	return string(b)
}

// TestRefusalVerdict holds refusalVerdict to one row per answer the negative control of
// TestLiveSeedReachesNATS can read. Each row serves its answer from a server of its own, or names
// an address that refuses every dial, and reads it through healthAnswer, so each body passes the
// decoder before its verdict. The bodies under testdata/healthz are the listener's own, captured:
// starting, refused and healthy from a built envoy-listener over the network, and
// degraded and other-unhealthy from its /healthz handler (healthzHandler in cmd/listener), which no
// start of the process reaches.
func TestRefusalVerdict(t *testing.T) {
	t.Parallel()
	refused := readHealthz(t, "refused.json")
	rows := []struct {
		name string
		// code is the HTTP code the row's server answers; 0 is no server, a dial that is refused.
		code int
		body string
		// status is the status healthAnswer decodes; "" is an answer it cannot decode, or none.
		status string
		want   healthVerdict
	}{
		{"transport_error", 0, "", "", verdictWait},
		{"starting_200", http.StatusOK, readHealthz(t, "starting.json"), listenerwire.HealthStarting, verdictWait},
		{"refused_503", http.StatusServiceUnavailable, refused, listenerwire.HealthUnhealthy, verdictRefused},
		{"healthy_200", http.StatusOK, readHealthz(t, "healthy.json"), listenerwire.HealthHealthy, verdictHealthy},
		// Built from a captured body, not captured: the refused answer's body with the status
		// healthy and its 503 kept, as a listener that says healthy at the refusal would answer.
		{"healthy_503", http.StatusServiceUnavailable,
			strings.Replace(refused, `"status":"unhealthy"`, `"status":"healthy"`, 1), listenerwire.HealthHealthy, verdictHealthy},
		{"degraded_200", http.StatusOK, readHealthz(t, "degraded.json"), listenerwire.HealthDegraded, verdictWait},
		{"other_unhealthy_503", http.StatusServiceUnavailable, readHealthz(t, "other-unhealthy.json"), listenerwire.HealthUnhealthy, verdictWait},
		// Built, not captured: a 503 whose body is no JSON.
		{"undecodable_503", http.StatusServiceUnavailable, "not json", "", verdictWait},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var url string
			if row.code == 0 {
				url = "http://" + testport.Refused(t) + "/healthz"
			} else {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(row.code)
					_, _ = w.Write([]byte(row.body))
				}))
				t.Cleanup(server.Close)
				url = server.URL + "/healthz"
			}
			r := healthAnswer(url)
			if r.code != row.code || r.status != row.status || (r.err == nil) != (row.status != "") {
				t.Fatalf("healthAnswer read %+v, want code %d and status %q", r, row.code, row.status)
			}
			if got := refusalVerdict(r); got != row.want {
				t.Fatalf("refusalVerdict(%+v) = %s, want %s", r, got, row.want)
			}
		})
	}
}
