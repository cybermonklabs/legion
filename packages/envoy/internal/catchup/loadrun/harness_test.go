//go:build catchupload

package loadrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

func artifactDir(t *testing.T) string {
	if dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); dir != "" {
		return dir
	}
	return t.TempDir()
}

func TestCatchupMemberProcess(t *testing.T) {
	if !testnats.IsCatchupMemberProcess() {
		return
	}
	if err := testnats.ServeCatchupMemberProcess(); err != nil {
		t.Fatal(err)
	}
}

func TestTheHarnessRecordsEachSecondsAdmissionsAndRefusals(t *testing.T) {
	run := FromFlags(Run{Name: t.Name(), Replicas: 3, Offers: []Offer{{Kind: "session", PerSecond: 120, Contexts: 32}}, Duration: 20 * time.Second, WarmUp: 5 * time.Second})
	load := newLoad(t, run, options{})
	load.installRefusalFixtures(t)
	load.execute(t, artifactDir(t))
	dir := t.TempDir()
	if err := load.Artifact(dir); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, artifactName(run.Name)))
	if err != nil {
		t.Fatal(err)
	}
	var artifact Report
	if err := json.Unmarshal(body, &artifact); err != nil {
		t.Fatal(err)
	}
	if err := artifact.CheckAccounting(); err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{"context_held", "context_rate"} {
		if artifact.Unavailable[reason] == 0 {
			t.Errorf("service metrics recorded no unavailable answer for %s", reason)
		}
	}
	if artifact.Latency.Count != uint64(artifact.Requests.Len()) || artifact.Latency.Unavailable == 0 || artifact.Receipts.Unavailable != artifact.Latency.Unavailable {
		t.Fatalf("p99/receipts omit unavailable answers: latency %+v, receipts %+v, requests %d", artifact.Latency, artifact.Receipts, artifact.Requests.Len())
	}
	for _, reason := range []string{"context_held", "context_rate"} {
		if artifact.Latency.UnavailableReasons[reason] == 0 || artifact.Receipts.UnavailableReasons[reason] == 0 {
			t.Errorf("p99 or receipt measure omits service reason %s", reason)
		}
	}
	if len(artifact.ProcessRuntime.Seconds) != len(artifact.Seconds) {
		t.Errorf("the process runtime was observed in %d of %d measured seconds", len(artifact.ProcessRuntime.Seconds), len(artifact.Seconds))
	}
}

func TestTheRolloutReplacesEachReplicaAfterItsSuccessorIsReady(t *testing.T) {
	run := FromFlags(Run{Name: t.Name(), Replicas: 3, Offers: []Offer{{Kind: "session", PerSecond: 120, Contexts: 32}}, Duration: 30 * time.Second, WarmUp: 5 * time.Second, Rollout: true})
	load := Start(t, run, artifactDir(t))
	if err := load.Report.CheckRollout(); err != nil {
		t.Fatal(err)
	}
	if load.Report.MeasuredUntil.Before(load.Report.RolloutCompletedAt.Add(time.Second)) {
		t.Fatalf("rollout measurements ended at %s, before a full second after completion at %s", load.Report.MeasuredUntil, load.Report.RolloutCompletedAt)
	}
	wantSeconds := int(load.Report.MeasuredUntil.Sub(load.Report.Started) / time.Second)
	if len(load.Report.Seconds) != wantSeconds {
		t.Fatalf("rollout artifact records %d seconds, want all %d through its actual measured end", len(load.Report.Seconds), wantSeconds)
	}
	for request, err := range load.Report.Requests.All() {
		if err != nil {
			t.Fatal(err)
		}
		if !request.OfferedAt.Before(load.Report.Started.Add(run.Duration)) {
			t.Fatalf("rollout extended offered arrivals past the configured duration: %+v", request)
		}
	}
}

func TestAnInvalidRunStartsNoLoad(t *testing.T) {
	for _, run := range []Run{
		{Name: "bad", Replicas: 0, Duration: time.Second},
		{Name: "bad", Replicas: 3, Duration: -time.Second},
		{Name: "bad", Replicas: 3, Duration: time.Second, Offers: []Offer{{Kind: "other", PerSecond: 1, Contexts: 1}}},
		{Name: "bad", Replicas: 3, Duration: time.Second, Offers: []Offer{{Kind: "session", PerSecond: -1, Contexts: 1}}},
	} {
		if err := validateRun(run); err == nil {
			t.Errorf("accepted invalid run %+v", run)
		}
	}
}
