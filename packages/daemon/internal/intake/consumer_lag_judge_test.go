package intake

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The not-found rule of INFRA-9065's consumer-lag judge (scripts/e2e/consumer-lag-judge.sh) reads
// the unavailable text the daemon records, as the pinned nats.go prints it. A sample built from Lag
// after the GitHub durable is deleted fails on that rule, and so does one after the stream is
// deleted; the same sample before either deletion fails only on the run rule, since one sample
// leaves the rest of its 24-hour window unread. So a nats.go that prints these errors another way
// fails this test, instead of turning the rule off unseen.
//
//nolint:paralleltest // Lag's reads are held to consumerLagBound, a wall-clock bound the load of tests beside it can cross.
func TestConsumerLagJudgeNamesWhatNATSNoLongerHas(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatalf("the judge runs jq: %v", err)
	}
	ctx := context.Background()
	js, stream := testJetStream(t)
	spec := consumerSpec(&logtest.Buffer{})
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	judge := func(lags []ConsumerLag) string {
		t.Helper()
		return judgeConsumerLagSample(t, spec.Project, lags)
	}

	if got := judge(consumers.Lag(ctx)); !strings.HasPrefix(got, "FAIL: 1439 minutes in a row with no counted sample, from ") {
		t.Fatalf("a healthy sample = %q, want only the run rule, which one sample in its 24-hour window must fail", got)
	}

	github := githubConsumerName(spec.Project)
	if err := js.DeleteConsumer(ctx, stream.CachedInfo().Config.Name, github); err != nil {
		t.Fatalf("delete the GitHub durable: %v", err)
	}
	lags := consumers.Lag(ctx)
	if got, want := judge(lags), "FAIL: NATS did not find "+github; got != want {
		t.Errorf("after the GitHub durable is deleted the judge says %q, want %q; the daemon recorded %q",
			got, want, lagNamed(t, lags, github).Unavailable)
	}

	if err := js.DeleteStream(ctx, stream.CachedInfo().Config.Name); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	dispatch := dispatchConsumerName(spec.Project)
	lags = consumers.Lag(ctx)
	if got, want := judge(lags), "FAIL: NATS did not find "+dispatch; got != want {
		t.Errorf("after the stream is deleted the judge says %q, want %q; the daemon recorded %q",
			got, want, lagNamed(t, lags, dispatch).Unavailable)
	}
}

// judgeConsumerLagSample runs scripts/e2e/consumer-lag-judge.sh over one sample of project's daemon
// built from lags as consumer-lag-sample.sh records `legion state --json`'s view of them (the state
// route's ConsumerLagView), over the 24 hours from the sample's minute, and answers its verdict line.
func judgeConsumerLagSample(t *testing.T, project string, lags []ConsumerLag) string {
	t.Helper()
	type entry struct {
		Name             string   `json:"name"`
		Waiting          uint64   `json:"waiting"`
		OldestAgeSeconds *float64 `json:"oldestAgeSeconds"`
		LastHandledAt    *string  `json:"lastHandledAt"`
		Stalled          bool     `json:"stalled"`
		Unavailable      *string  `json:"unavailable"`
	}
	at := time.Now().UTC()
	stamp := at.Format(time.RFC3339Nano)
	// The daemon this test opens has given nothing up: its state's intakeGiveUps.consumers is an empty
	// list, which the sampler records as one.
	sample := struct {
		At            string     `json:"at"`
		Project       string     `json:"project"`
		StartedAt     string     `json:"startedAt"`
		Boots         int        `json:"boots"`
		Consumers     []entry    `json:"consumers"`
		IntakeGiveUps []struct{} `json:"intakeGiveUps"`
	}{At: stamp, Project: project, StartedAt: stamp, Boots: 1, IntakeGiveUps: []struct{}{}}
	for _, lag := range lags {
		e := entry{Name: lag.Name, Waiting: lag.Waiting, Stalled: lag.Stalled}
		if !lag.LastHandledAt.IsZero() {
			handled := lag.LastHandledAt.UTC().Format(time.RFC3339Nano)
			e.LastHandledAt = &handled
		}
		if !lag.OldestAt.IsZero() {
			age := lag.OldestAge.Seconds()
			e.OldestAgeSeconds = &age
		}
		if lag.Unavailable != "" {
			e.Unavailable = &lag.Unavailable
		}
		sample.Consumers = append(sample.Consumers, e)
	}
	line, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	// The window is the 24 hours from the minute the sample is in, as the judge requires: the sample's
	// minute is counted and the 1,439 after it have no sample.
	from := at.Truncate(time.Minute)
	judge := exec.Command("bash", filepath.Join("..", "..", "..", "..", "scripts", "e2e", "consumer-lag-judge.sh"), "--project", project,
		"--from", from.Format(time.RFC3339Nano), "--to", from.Add(24*time.Hour).Format(time.RFC3339Nano), "--started", stamp)
	judge.Stdin = strings.NewReader(string(line) + "\n")
	out, err := judge.CombinedOutput()
	if _, exited := err.(*exec.ExitError); err != nil && !exited {
		t.Fatalf("run the judge: %v", err)
	}
	return strings.TrimSpace(string(out))
}
