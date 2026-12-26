//go:build natslive

package main

import (
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// The program, started and scraped before any fault, exports each kind of
// envoy_catchup_budget_faults_total, envoy_catchup_retirement_record_fault_total,
// envoy_catchup_transfer_latch_written_back_total, envoy_catchup_transfer_key_missing_total and
// envoy_catchup_transfer_key_latch_place_total at 0,
// and the gauge envoy_catchup_transfer_key_missing_held at 0, so each counter's first count is a rise
// that a rule on its increase reads, and the gauge's first sample at 1 follows one at 0.
func TestTheProgramExportsItsFaultCountersAndTheMissingKeyGaugeAtZero(t *testing.T) {
	binary := cmdtest.Build(t, name)
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	catchuptest.CreateStores(t, cluster)
	p := startProgram(t, binary, catchuptest.Environ(t, cluster))
	if health, running := p.waitHealth(t, "the program to start before its first fault", func(h listenerwire.Health) bool { return h.Status == listenerwire.HealthHealthy }); !running || health.Status != listenerwire.HealthHealthy {
		t.Fatalf("program ended before metrics: %s", p.Output.String())
	}
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(p.port)) + "/metrics"
	request, err := http.NewRequestWithContext(p.requests, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := healthClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var zeros []string
	for _, kind := range []string{"unanswered_counted", "refund_unknown", "store_unanswered", "refund_late", "refund_dropped", "refunded"} {
		zeros = append(zeros, `envoy_catchup_budget_faults_total{kind="`+kind+`"} 0`)
	}
	for _, series := range []string{catchup.RetirementRecordFaultsSeries, catchup.TransferLatchWrittenBackSeries, catchup.TransferKeyMissingSeries, catchup.TransferKeyMissingHeldSeries, catchup.TransferKeyLatchPlaceSeries} {
		zeros = append(zeros, series+" 0")
	}
	for _, want := range zeros {
		if !strings.Contains(string(body), want+"\n") {
			t.Errorf("program's first metrics lack %s", want)
		}
	}
	p.signal(t, syscall.SIGTERM)
	if _, status := p.exited(t, "the zero-fault metrics scrape"); !status.Exited() || status.ExitStatus() != 0 {
		t.Errorf("program exited %v: %s", status, p.Output.String())
	}
}
