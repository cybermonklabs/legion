package main

import (
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// update has a test that holds a golden file write it from what the code serves now, rather than
// compare against it: go test -run '^TestTheListenerServesEverySeriesOfItsList$' ./cmd/listener/ -update.
var update = flag.Bool("update", false, "write the golden files of the tests that hold one (testdata/served-series.txt) from what the listener serves now")

// servedSeriesFile is the list of every series a listener process serves: each # TYPE line of its
// /metrics, sorted. The alert rules' test reads it, and a change that adds or removes a series
// writes it again with -update.
var servedSeriesFile = filepath.Join("testdata", "served-series.txt")

// A listener process serves on /metrics exactly the series of its list: each # TYPE line its
// /metrics answers once it holds its binding and its census store has opened its bucket is a line
// of testdata/served-series.txt, and each line of the file is one it answers. The census series
// register once the listener's grant to the session consumers' calls is proven, in the background
// and before the store's open (censusStore.openOnceGranted), so the store's open line follows
// their registration. With -update the test writes the file from what it read.
func TestTheListenerServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	started := listenertest.Start(t, listenertest.Options{NATSURL: testnats.URL(t), MachineID: "served-series", Token: listenerTestToken})
	started.WaitForOutput(t, readyLine, "the census bucket is open")
	status, body := callListener(t, started.Port, http.MethodGet, "/metrics", "")
	if status != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", status, body)
	}
	var served []string
	for line := range strings.Lines(body) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "# TYPE ") {
			served = append(served, line)
		}
	}
	slices.Sort(served)
	if len(served) == 0 {
		t.Fatalf("/metrics answered no # TYPE line:\n%s", body)
	}
	if *update {
		if err := os.WriteFile(servedSeriesFile, []byte(strings.Join(served, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", servedSeriesFile, err)
		}
		return
	}
	raw, err := os.ReadFile(servedSeriesFile)
	if err != nil {
		t.Fatalf("read %s (go test -run '^TestTheListenerServesEverySeriesOfItsList$' ./cmd/listener/ -update writes it): %v", servedSeriesFile, err)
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
		t.Fatalf("the listener's /metrics differs from %s (go test -run '^TestTheListenerServesEverySeriesOfItsList$' ./cmd/listener/ -update writes it again):\nlisted and not served:\n%s\nserved and not listed:\n%s",
			servedSeriesFile, strings.Join(missing, "\n"), strings.Join(unlisted, "\n"))
	}
}
