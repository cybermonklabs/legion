package main

import (
	"flag"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/metrics/metricstest"
)

var update = flag.Bool("update", false, "write testdata/served-series.txt from what the program serves now")

func TestTheProgramServesTheSeriesOfItsListAndNoOther(t *testing.T) {
	t.Parallel()
	answer := httptest.NewRecorder()
	noSlices(service.Values{}, slog.New(slog.DiscardHandler)).Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	served, err := metricstest.ServedSeries(answer.Body.String())
	if err != nil {
		t.Fatalf("read /metrics: %v, its answer:\n%s", err, answer.Body)
	}
	file := filepath.Join("testdata", "served-series.txt")
	now := strings.Join(served, "\n") + "\n"
	if *update {
		if err := os.WriteFile(file, []byte(now), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(listed) != now {
		t.Errorf("%s holds\n%s\nand the program serves\n%s\ngo test -run '^TestTheProgramServesTheSeriesOfItsListAndNoOther$' ./cmd/fanout/ -update writes the list again", file, listed, now)
	}
}
