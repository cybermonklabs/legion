//go:build natslive

package main

import (
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerwire"
)

var update = flag.Bool("update", false, "write testdata/served-series.txt from what fan-out serves now")

var servedSeriesFile = filepath.Join("testdata", "served-series.txt")

// A fan-out process serves on /metrics exactly the series of its list: each # TYPE line its
// /metrics answers once it reports healthy is a line of testdata/served-series.txt, and each line
// of the file is one it answers. With -update the test writes the file from what it read. The alert
// rules' check reads the file (alerts/README.md, "The check module").
func TestTheFanoutServesEverySeriesOfItsList(t *testing.T) {
	binary := cmdtest.Build(t, name)
	h := startHub(t, 1)
	p := startProgram(t, binary, h.environ("replica-series", h.URLs()[0]))
	healthy, running := p.waitHealth(t, name+" to report it is healthy, or that it refused to start", func(health listenerwire.Health) bool {
		return health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthUnhealthy
	})
	if !running || healthy.Status != listenerwire.HealthHealthy {
		t.Fatalf("%s ended or reports %+v, logging:\n%s\nwant it healthy", name, healthy, p.Output.String())
	}
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(p.port)) + "/metrics"
	response, err := healthClient.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d, %v: %s", url, response.StatusCode, err, body)
	}
	var served []string
	for line := range strings.Lines(string(body)) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "# TYPE ") {
			served = append(served, line)
		}
	}
	slices.Sort(served)
	if len(served) == 0 {
		t.Fatalf("/metrics answered no # TYPE line:\n%s", body)
	}
	p.signal(t, syscall.SIGTERM)
	p.exited(t, "its SIGTERM")
	if *update {
		if err := os.WriteFile(servedSeriesFile, []byte(strings.Join(served, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", servedSeriesFile, err)
		}
		return
	}
	raw, err := os.ReadFile(servedSeriesFile)
	if err != nil {
		t.Fatalf("read %s (go test -tags natslive -run '^TestTheFanoutServesEverySeriesOfItsList$' ./cmd/fanout/ -update writes it): %v", servedSeriesFile, err)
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
		t.Fatalf("fan-out's /metrics differs from %s (go test -tags natslive -run '^TestTheFanoutServesEverySeriesOfItsList$' ./cmd/fanout/ -update writes it again):\nlisted and not served:\n%s\nserved and not listed:\n%s",
			servedSeriesFile, strings.Join(missing, "\n"), strings.Join(unlisted, "\n"))
	}
}
