package main

import (
	"context"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord/cirecordtest"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func ciStateBucket(t *testing.T, natsURL string) natsgo.KeyValue {
	t.Helper()
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	bucket, err := js.KeyValue(cievidence.BucketName)
	if err != nil {
		t.Fatalf("open the CI bucket: %v", err)
	}
	return bucket
}

func makeCIStateBucket(t *testing.T, natsURL string) *cirecordtest.Store {
	t.Helper()
	conn := envoybustest.ConnectFixture(t, natsURL)
	t.Cleanup(conn.Close)
	return cirecordtest.OpenStore(t, conn, cirecordtest.WithTTL(time.Hour), cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
}

func recordLegacyActionsRun(ctx context.Context, legacy *cirecordtest.Store, number, head string, started time.Time) error {
	suite := strconv.FormatInt(bootReadsSuiteU, 10)
	observed := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := legacy.RecordSuiteEvent(ctx, contracts.SuiteEventObservation{
		Owner: bootReadsOwner, Repo: bootReadsName, Number: number, SHA: head, SuiteID: suite, Event: "pull_request",
		Path: ".github/workflows/ci.yaml", RunID: strconv.FormatInt(bootReadsWorkflowU, 10), Attempt: 1,
		RunStartedAt: started.Add(-time.Second).Format(time.RFC3339),
	}); err != nil {
		return err
	}
	if _, err := legacy.Record(ctx, contracts.CIObservation{
		Owner: bootReadsOwner, Repo: bootReadsName, Number: number, SHA: head, AppID: contracts.GithubActionsAppID,
		CheckName: bootReadsNameR2, CheckRunID: uint64(bootReadsRunR2), SuiteID: suite, Status: "completed", Conclusion: "success",
		ObservedAt: observed, StartedAt: started.Format(time.RFC3339), CompletedAt: started.Add(time.Minute).Format(time.RFC3339), RunAttempt: 1,
	}); err != nil {
		return err
	}
	_, err := legacy.Record(ctx, contracts.CIObservation{
		Owner: bootReadsOwner, Repo: bootReadsName, Number: number, SHA: head, AppID: contracts.GithubActionsAppID,
		SuiteID: suite, Status: "completed", Conclusion: "success", ObservedAt: observed, SuiteLatestRuns: 1,
	})
	return err
}
