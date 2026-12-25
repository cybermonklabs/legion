package catchup_test

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
)

var updateServedSeries = flag.Bool("update", false, "write testdata/served-series.txt from the service's /metrics")

// The service's /metrics serves the # TYPE line of each series of testdata/served-series.txt and
// of no other, and from its start each sample of a counter or a histogram that the list holds and
// no other, each at 0: a rule on a counter's increase sees no rise at a first sample of 1.
func TestTheServiceServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	body := freshServiceMetrics(t)
	var served []string
	counted := false
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		switch fields := strings.Fields(line); {
		case len(fields) == 4 && fields[0] == "#" && fields[1] == "TYPE":
			served = append(served, line)
			counted = fields[3] == "counter" || fields[3] == "histogram"
		case counted && line != "" && !strings.HasPrefix(line, "#"):
			served = append(served, line)
		}
	}
	slices.Sort(served)
	if len(served) == 0 {
		t.Fatal("/metrics answered no # TYPE line")
	}
	path := filepath.Join("testdata", "served-series.txt")
	if *updateServedSeries {
		if err := os.WriteFile(path, []byte(strings.Join(served, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var listed []string
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line != "" {
			listed = append(listed, line)
		}
	}
	var missing, unlisted []string
	for _, line := range listed {
		if !slices.Contains(served, line) {
			missing = append(missing, line)
		}
	}
	for _, line := range served {
		if !slices.Contains(listed, line) {
			unlisted = append(unlisted, line)
		}
	}
	if len(missing) > 0 || len(unlisted) > 0 {
		t.Fatalf("/metrics differs from %s (go test -run '^TestTheServiceServesEverySeriesOfItsList$' ./internal/catchup -update writes it again):\nlisted and not served:\n%s\nserved and not listed:\n%s", path, strings.Join(missing, "\n"), strings.Join(unlisted, "\n"))
	}
}

// A service that has met no fault serves envoy_catchup_retirement_record_fault_total at 0, so its
// first count is a rise that EnvoyCatchupRetirementRecordFault reads.
func TestAFreshServiceExportsTheRetirementRecordFaultCounterAtZero(t *testing.T) {
	t.Parallel()
	if want := catchup.RetirementRecordFaultsSeries + " 0\n"; !strings.Contains(freshServiceMetrics(t), "\n"+want) {
		t.Errorf("a fresh service's metrics lack %q", want)
	}
}

func freshServiceMetrics(t *testing.T) string {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("unused-before-start"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := catchup.ReadSettings([]string{
		catchup.NATSURLsSetting + "=nats://127.0.0.1:4222",
		catchup.IdentitySetting + "=served-series",
		catchup.NATSTokenFileSetting + "=" + token,
		catchup.ContextCapSetting + "=2",
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := catchup.New(catchup.Config{Settings: settings, ProfileHistory: servedSeriesHistory{}})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

type servedSeriesHistory struct{}

func (servedSeriesHistory) ReadProfile(context.Context, string) (catchup.ProfileReading, error) {
	return catchup.ProfileReading{}, errors.New("the service's series list reads no session history")
}
