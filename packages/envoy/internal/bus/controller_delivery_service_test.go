package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

type silentAdmissionMember struct {
	mu     sync.Mutex
	copies map[string]int
}

func startSilentAdmissionMember(t *testing.T, url string) *silentAdmissionMember {
	t.Helper()
	conn, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	member := &silentAdmissionMember{copies: map[string]int{}}
	if _, err := conn.QueueSubscribe(ControllerDeliveryServicePrefix+"*", ControllerDeliveryServiceQueue, func(msg *nats.Msg) {
		var request ControllerDeliveryStateRequest
		_ = json.Unmarshal(msg.Data, &request)
		member.mu.Lock()
		defer member.mu.Unlock()
		member.copies[msg.Subject+" "+request.SessionID]++
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return member
}

func (m *silentAdmissionMember) took(operation, session string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.copies[ControllerDeliveryServicePrefix+operation+" "+session]
}

func admissionClient(t *testing.T, url string) *Client {
	t.Helper()
	client, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	return client
}

func TestAnAdmissionReadThatAMemberNeverAnswersIsAnsweredByTheLiveMember(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := admissionClient(t, url)
	const epoch = 7
	if _, err := client.ServeControllerDelivery(t.Context(), func(_ context.Context, operation string, _ []byte) ControllerDeliveryAnswer {
		if operation != ControllerDeliveryStateOperation {
			return ControllerDeliveryAnswer{Error: "unexpected operation " + operation}
		}
		encoded, _ := json.Marshal(listenerwire.ControllerDeliveryState{Epoch: epoch})
		return ControllerDeliveryAnswer{Value: encoded}
	}); err != nil {
		t.Fatal(err)
	}
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	silent := startSilentAdmissionMember(t, url)

	const requests = 96
	type outcome struct {
		state listenerwire.ControllerDeliveryState
		err   error
		took  time.Duration
	}
	outcomes := make([]outcome, requests)
	var sent sync.WaitGroup
	for i := range requests {
		sent.Go(func() {
			started := time.Now()
			state, err := client.ControllerDeliveryState(t.Context(), fmt.Sprintf("ses_admission_%d", i))
			outcomes[i] = outcome{state: state, err: err, took: time.Since(started)}
		})
	}
	sent.Wait()

	var answered, rescued, missed int
	var slowest, total time.Duration
	for i, got := range outcomes {
		session := fmt.Sprintf("ses_admission_%d", i)
		copies := silent.took(ControllerDeliveryStateOperation, session)
		total += got.took
		switch {
		case got.err == nil:
			answered++
			slowest = max(slowest, got.took)
			if got.state.Epoch != epoch {
				t.Errorf("request %s was answered with %+v, want the live member's epoch %d", session, got.state, epoch)
			}
			if copies > 0 {
				rescued++
			}
		case errors.Is(got.err, context.DeadlineExceeded):
			missed++
			if copies < 11 {
				t.Errorf("request %s missed its %s bound after %s with %d copies at the member that never answers; want it sent at 0, 0.25 and 0.75 seconds and every second after, and missed only when that member took all 11 or 12",
					session, storedMessageWait, got.took.Round(time.Millisecond), copies)
			}
		default:
			t.Errorf("request %s: %v", session, got.err)
		}
	}
	if rescued == 0 {
		t.Errorf("none of the %d answered requests had a copy at the member that never answers: no request was shown answered after it was sent again", answered)
	}
	if mean := total / requests; mean >= time.Second {
		t.Errorf("the %d requests took %s on average to be answered past a member that never answers, want under 1s: each sent again at 0.25 and 0.75 seconds and every second after",
			requests, mean.Round(time.Millisecond))
	}
	t.Logf("%d requests: %d answered (%d after a copy went to the member that never answers, the slowest in %s), %d missed, %s on average",
		requests, answered, rescued, slowest.Round(time.Millisecond), missed, (total / requests).Round(time.Millisecond))
}

func TestOnlyAdmissionOperationsWhoseRepeatAnswersAsTheFirstAreSentAgain(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := admissionClient(t, url)
	silent := startSilentAdmissionMember(t, url)
	sentAgain := []string{
		ControllerDeliveryStateOperation, ControllerDeliveryPendingClaimsOperation, ControllerHistoricalMailListOperation,
		ControllerDeliveryReserveOperation, ControllerDeliveryFinishOperation,
		ControllerDeliveryBatchReserveOperation, ControllerDeliveryBatchFinishOperation,
	}
	sentOnce := []string{
		ControllerDeliveryBeginClaimOperation, ControllerDeliveryCompleteOperation, ControllerDeliveryInitializeOperation,
		ControllerDeliveryReturnArchitectOperation, ControllerDeliveryAcceptArchitectOperation,
		ControllerDeliveryArchitectDispositionOperation, ControllerHistoricalMailOperation,
		WorkerOutboxReleaseOperationPrefix + "worker",
	}
	operations := slices.Concat(sentAgain, sentOnce)
	failures := make([]error, len(operations))
	took := make([]time.Duration, len(operations))
	var sent sync.WaitGroup
	for i, operation := range operations {
		sent.Go(func() {
			started := time.Now()
			_, failures[i] = client.CallControllerDelivery(t.Context(), operation, struct{}{})
			took[i] = time.Since(started)
		})
	}
	sent.Wait()
	for i, operation := range operations {
		if !errors.Is(failures[i], context.DeadlineExceeded) || took[i] < storedMessageWait {
			t.Errorf("%s with no member to answer it ended after %s with %v, want the deadline of its %s bound",
				operation, took[i].Round(time.Millisecond), failures[i], storedMessageWait)
		}
		if slices.Contains(sentAgain, operation) {
			if copies := silent.took(operation, ""); copies < 11 || copies > 12 {
				t.Errorf("%s was sent %d times within its bound, want 12: at 0, 0.25 and 0.75 seconds and every second to 9.75 seconds, or 11 when the last falls past the bound",
					operation, copies)
			}
			continue
		}
		if copies := silent.took(operation, ""); copies != 1 {
			t.Errorf("%s was sent %d times within its bound, want 1", operation, copies)
		}
	}
}
