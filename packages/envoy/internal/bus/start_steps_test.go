package bus

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

func startTriesOf(t *testing.T, server *testnats.Server, name string) (tries int, sent []int) {
	t.Helper()
	for _, connection := range server.Connections(t) {
		if connection.Name != name {
			continue
		}
		if connection.InMsgs > 0 {
			sent = append(sent, tries)
		}
		tries++
	}
	return tries, sent
}

func TestAnEnsureThatFailsForAnotherReasonEndsTheStartAtItsFirstTry(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	name := "ensure-fails-" + t.Name()
	var refused atomic.Int32
	started := time.Now()
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithName(name), WithReplicas(3),
		WithCredentialWait(time.Minute, func(error) { refused.Add(1) }, nil))...)
	took := time.Since(started)
	if client != nil {
		client.Close()
		t.Fatalf("a start whose ensure the server refused for its replica count started, after %s", took)
	}
	tries, sent := startTriesOf(t, server, name)
	t.Logf("the start ended %s after it began, after %d tries: %v", took, tries, err)
	if err == nil || !strings.Contains(err.Error(), "ENVOY_NATS_REPLICAS=3") {
		t.Fatalf("the start ended with %v, want the ensure's own failure, naming ENVOY_NATS_REPLICAS=3", err)
	}
	if strings.Contains(err.Error(), "credential wait") || credentialRefusal(err) {
		t.Fatalf("the start ended with %q, which names the credential wait or reads as a refusal of the credential, though nothing refused it", err)
	}
	if len(sent) != 1 || sent[0] != tries-1 {
		t.Fatalf("of the start's %d tries, those at %v (from 0) sent the server a message, want the last alone: the ensure's failure ends the start at the try that made it", tries, sent)
	}
	if n := refused.Load(); n != 0 {
		t.Fatalf("the start reported %d refusals of its credential, want none", n)
	}
}

func TestACredentialWaitThatMetNoRefusalEndsWithItsLastTrysOwnError(t *testing.T) {
	t.Parallel()
	other := errors.New("nats: no servers available for connection")
	clock := &fakeStartClock{at: time.Date(2026, 11, 22, 0, 3, 50, 0, time.UTC)}
	tries := 0
	_, err := waitOutCredentialRefusals(context.Background(), connectTries, 3*time.Second, nil, clock, func() (*Client, error) {
		tries++
		return nil, other
	})
	if tries != connectTries {
		t.Errorf("the start made %d tries, want main's %d, a second apart, its bound of 3 s notwithstanding", tries, connectTries)
	}
	if want := slices.Repeat([]time.Duration{connectRetryWait}, connectTries); !slices.Equal(clock.slept, want) {
		t.Errorf("the start waited %v, want main's %v, a wait after each try, the tenth too", clock.slept, want)
	}
	if !errors.Is(err, other) {
		t.Fatalf("the start ended with %v, want its last try's error", err)
	}
	if strings.Contains(err.Error(), "credential") || strings.Contains(err.Error(), "refus") {
		t.Fatalf("the start ended with %q, which names a credential wait or a refusal it never met", err)
	}
}
