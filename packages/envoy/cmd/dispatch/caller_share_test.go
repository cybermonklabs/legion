package main

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheServedProcessChargesEachCaller holds production's wiring: the built binary gives its
// router and its API one ledger on the registry /metrics serves (cmd/dispatch's main). A person's
// requests and the shared token's with no session each charge their line's db_ms to their kind,
// so once each caller's lines carry database time, a scrape of /metrics shows the person counter
// and the address counter each at the sum of the db_ms on that kind's lines, above 0.
func TestTheServedProcessChargesEachCaller(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	sent := 0
	for _, caller := range []struct {
		name, header, value, kind string
	}{
		{"the person", "X-Dispatch-User", dispatchTestLogin, "person"},
		{"the shared token with no session", "Authorization", "Bearer " + dispatchTestAgentToken, "address"},
	} {
		testwait.Until(t, caller.name+"'s requests to spend database time", func() (withOutput[string], bool) {
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, process.url("/api/v1/projects"), nil)
			if err != nil {
				t.Fatalf("build the request: %v", err)
			}
			request.Header.Set(caller.header, caller.value)
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatalf("GET /api/v1/projects as %s: %v", caller.name, err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("GET /api/v1/projects as %s answered %s:\n%s", caller.name, response.Status, process.Output.String())
			}
			sent++
			testwait.Until(t, fmt.Sprintf("the access line for %s's request %d", caller.name, sent), func() (withOutput[string], bool) {
				seen := len(accesslogtest.Lines(process.Output.String()))
				return readWith(fmt.Sprintf("%d of %d access lines", seen, sent), process.Output), seen >= sent
			})
			spent := chargedOnLines(t, process.Output.String())[caller.kind]
			return readWith(fmt.Sprintf("%d ms on the %s lines", spent, caller.kind), process.Output), spent > 0
		})
	}
	// The ledger is charged before the access line is written, and each request above waited for
	// its line to reach process.Output before the next went out, so no request is in flight
	// between shares.charge and slog.Info: every line is on the counter and every charge on the
	// counter is on a line, so the scraped counter equals the logged sum.
	charged := chargedOnLines(t, process.Output.String())
	scraped := scrapeMetrics(t, process)
	for _, kind := range []string{"person", "address"} {
		want := fmt.Sprintf(`%s{caller_kind=%q} %d.%03d`, accesslog.CallerDatabaseSeconds, kind, charged[kind]/1000, charged[kind]%1000)
		if !strings.Contains(scraped, "\n"+want+"\n") {
			t.Errorf("/metrics does not carry %q, the %d ms on the %s lines:\n%s\nthe process's output:\n%s",
				want, charged[kind], kind, metricLines(scraped, accesslog.CallerDatabaseSeconds), process.Output.String())
		}
	}
}

// callerKindField is an access line's caller_kind.
var callerKindField = regexp.MustCompile(` caller_kind=(\S+) `)

// chargedOnLines is the db_ms of each access line in output, summed by the kind the ledger charges
// that line to: a person's line (caller_kind=user) to person, a session's to session, and every
// other line this test makes to address.
func chargedOnLines(t *testing.T, output string) map[string]int64 {
	t.Helper()
	sums := map[string]int64{}
	for _, line := range accesslogtest.Lines(output) {
		kind := "address"
		if match := callerKindField.FindStringSubmatch(line); match != nil {
			switch match[1] {
			case accesslog.KindUser:
				kind = "person"
			case accesslog.KindSession:
				kind = "session"
			}
		}
		sums[kind] += accesslogtest.Timings(t, line)[0]
	}
	return sums
}

// scrapeMetrics is the process's /metrics as it answers now.
func scrapeMetrics(t *testing.T, process *dispatchProcess) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, process.url("/metrics"), nil)
	if err != nil {
		t.Fatalf("build the scrape: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics answered %s (%v):\n%s", response.Status, err, body)
	}
	return "\n" + string(body)
}

// metricLines are the lines of scraped that name metric.
func metricLines(scraped, metric string) string {
	var lines []string
	for _, line := range strings.Split(scraped, "\n") {
		if strings.Contains(line, metric) {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}
