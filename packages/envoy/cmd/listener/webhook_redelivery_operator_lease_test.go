package main

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestContinuousRedeliveryTakesOverBetweenHealthyScheduledPasses(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	env, github, _ := continuousListenerCommand(t, url)
	settings := func() *webhookRedelivery {
		t.Helper()
		value, err := webhookRedeliverySetting(func(name string) string { return env[name] })
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	automaticClient := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	operatorClient := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	var automaticLog, operatorLog logtest.Buffer
	automatic := newWebhookRedeliverySweeper(settings(), automaticClient, 1, slog.New(slog.NewTextHandler(&automaticLog, nil)))
	operator := newWebhookRedeliverySweeper(settings(), operatorClient, 1, slog.New(slog.NewTextHandler(&operatorLog, nil)))
	automaticClock := clocktest.New(time.Now().UTC())
	automatic.Holder, automatic.Clock = "healthy-scheduled-listener", automaticClock
	operator.Holder = "redeliver-webhooks/test-operator"

	automaticCtx, cancelAutomatic := context.WithCancel(t.Context())
	automaticDone := make(chan struct{})
	go func() {
		defer close(automaticDone)
		automatic.Run(automaticCtx, 45*time.Second)
	}()
	t.Cleanup(func() {
		cancelAutomatic()
		testwait.Receive(t, "the scheduled listener to stop", automaticDone)
	})

	secondPassAt := automaticClock.AwaitArmed(t, "the scheduled listener to finish its first pass", 1)[0]
	firstListings := github.Listings()
	if firstListings == 0 {
		t.Fatalf("the first scheduled pass made no GitHub listing requests:\n%s", automaticLog.String())
	}
	automaticClock.Set(secondPassAt)
	thirdPassAt := automaticClock.AwaitArmed(t, "the scheduled listener to finish its second pass", 1)[0]
	beforeOperator := github.Listings()
	if beforeOperator <= firstListings {
		t.Fatalf("the second scheduled pass did not add a GitHub listing request:\n%s", automaticLog.String())
	}
	if thirdPassAt.Sub(secondPassAt) >= redeliver.LeaseFor {
		t.Fatalf("scheduled interval %s lets the incumbent lease expire before the next pass", thirdPassAt.Sub(secondPassAt))
	}
	operatorClock := clocktest.New(secondPassAt.Add(time.Second))
	operator.Clock = operatorClock
	github.FailListingAfter(0, http.StatusServiceUnavailable)

	operatorCtx, cancelOperator := context.WithCancel(t.Context())
	operatorDone := make(chan struct{})
	var operatorErr error
	go func() {
		defer close(operatorDone)
		operatorErr = runRedeliveryContinuously(operatorCtx, operator, operatorClient.Conn)
	}()
	t.Cleanup(func() {
		cancelOperator()
		testwait.Receive(t, "the continuous operator to stop", operatorDone)
	})

	var retryAt time.Time
	for {
		retryAt = operatorClock.AwaitArmed(t, "the continuous operator to wait after its pass", 1)[0]
		if github.Listings() > beforeOperator {
			break
		}
		if !retryAt.Before(thirdPassAt) {
			t.Fatalf("continuous operator made 0 GitHub listing requests before the healthy listener's next scheduled pass, want 1:\n%s", operatorLog.String())
		}
		operatorClock.Set(retryAt)
	}
	if got := github.Listings() - beforeOperator; got != 1 {
		t.Fatalf("continuous operator made %d GitHub listing requests before retrying, want 1", got)
	}

	if !thirdPassAt.Before(retryAt) {
		t.Fatalf("the scheduled pass at %s must fall before the operator's retry at %s", thirdPassAt, retryAt)
	}
	operatorClock.Set(thirdPassAt)
	automaticClock.Set(thirdPassAt)
	fourthPassAt := automaticClock.AwaitArmed(t, "the scheduled listener to finish its pass during the operator's retry wait", 1)[0]
	if got := github.Listings() - beforeOperator; got != 1 {
		t.Fatalf("healthy listener sent %d GitHub listing requests during the continuous operator's retry wait, want 0:\n%s", got-1, automaticLog.String())
	}
	for fourthPassAt.Before(retryAt) {
		operatorClock.Set(fourthPassAt)
		automaticClock.Set(fourthPassAt)
		fourthPassAt = automaticClock.AwaitArmed(t, "the scheduled listener to stay out during the operator's retry wait", 1)[0]
	}
	if got := github.Listings() - beforeOperator; got != 1 {
		t.Fatalf("healthy listener sent %d more GitHub listing requests before the operator's retry, want 0:\n%s", got-1, automaticLog.String())
	}
	operatorClock.Set(retryAt)
	testwait.Receive(t, "the continuous operator to complete its retry", operatorDone)
	if operatorErr != nil {
		t.Fatalf("continuous operator returned %v after retrying its listing:\n%s", operatorErr, operatorLog.String())
	}
	if got := github.Listings() - beforeOperator; got != 2 {
		t.Fatalf("continuous operator made %d GitHub listing requests across the failed pass and its retry, want 2", got)
	}
}
