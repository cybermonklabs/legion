package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	checkWaitHubShare        = bus.StreamMaxConsumers / 8
	checkWaitListenersPerHub = 6
	checkWaitMaxPerListener  = checkWaitHubShare / checkWaitListenersPerHub
	checkWaitMaxPerCaller    = checkWaitMaxPerListener / 4
	checkWaitRetryAfter      = 10 * time.Second
)

type checkWaitLimits struct {
	perCaller, perListener int

	mu      sync.Mutex
	callers map[string]int
	open    int
}

func newCheckWaitLimits(perCaller, perListener int) *checkWaitLimits {
	return &checkWaitLimits{perCaller: perCaller, perListener: perListener, callers: map[string]int{}}
}

func (l *checkWaitLimits) admit(caller string) (release func(), status int, refusal listenerwire.APIError) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.callers[caller] >= l.perCaller {
		return nil, http.StatusTooManyRequests, listenerwire.APIError{Code: listenerwire.CodeCheckWaitsCallerFull,
			Error: "this token's person or service already holds the most check waits this listener serves one; ask again after Retry-After"}
	}
	if l.open >= l.perListener {
		return nil, http.StatusServiceUnavailable, listenerwire.APIError{Code: listenerwire.CodeCheckWaitsFull,
			Error: "this listener holds the most check waits it serves; ask again after Retry-After"}
	}
	l.callers[caller]++
	l.open++
	var once sync.Once
	return func() { once.Do(func() { l.release(caller) }) }, 0, listenerwire.APIError{}
}

func (l *checkWaitLimits) release(caller string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open--
	if l.callers[caller]--; l.callers[caller] == 0 {
		delete(l.callers, caller)
	}
}

func refuseCheckWait(w http.ResponseWriter, status int, refusal listenerwire.APIError) {
	w.Header().Set("Retry-After", strconv.Itoa(int(checkWaitRetryAfter/time.Second)))
	writeJSON(w, status, refusal)
}

// openWait is one wait's place among the listener's open waits (limits). admit takes the place, or answers the refusal;
// keep records a consumer of the wait that its cleanup could not show removed; and the release that admit returns gives
// the place back once the wait ends, or, for a kept consumer, once gone reads the consumer removed.
type openWait struct {
	client *bus.Client
	limits *checkWaitLimits
	// body refuses a wait that sends a request body: net/http notices a client that goes away only once it has read the
	// body to its end, so such a wait would keep its place and its consumer after its client left.
	body string
	gone func(*bus.Client, string) bool

	consumer string
	settles  time.Time
}

func (o *openWait) admit(w http.ResponseWriter, r *http.Request) (release func()) {
	if r.ContentLength != 0 {
		writeJSONError(w, http.StatusBadRequest, o.body)
		return nil
	}
	freed, status, refusal := o.limits.admit(checkWaitCaller(r))
	if freed == nil {
		refuseCheckWait(w, status, refusal)
		return nil
	}
	return func() {
		if o.consumer != "" {
			releaseOnceGone(o.client, o.gone, o.consumer, o.settles, freed)
			return
		}
		freed()
	}
}

func (o *openWait) keep(name string, settles time.Time) {
	o.consumer, o.settles = name, settles
}

func releaseOnceGone(client *bus.Client, gone func(*bus.Client, string) bool, name string, settles time.Time, release func()) {
	time.AfterFunc(max(checkWaitRetryAfter, time.Until(settles)), func() {
		select {
		case <-client.Stopped():
			return
		default:
		}
		if gone(client, name) {
			release()
			return
		}
		releaseOnceGone(client, gone, name, time.Time{}, release)
	})
}

func checkWaitCreateMadeNothing(err error) bool {
	var answer *jetstream.APIError
	if errors.As(err, &answer) {
		return answer.ErrorCode == jetstream.JSErrCodeMaximumConsumersLimit
	}
	return errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, bus.ErrUnsent) || bus.RequestUnsent(err)
}

func checkWaitCreateUnanswered(err error) bool {
	var answer *jetstream.APIError
	if errors.As(err, &answer) {
		return answer.Code >= http.StatusInternalServerError
	}
	return !checkWaitCreateMadeNothing(err)
}

func checkWaitConsumerGone(client *bus.Client, name string) bool {
	deleting, cancelDelete := context.WithTimeout(context.Background(), checkWaitCleanupTimeout)
	defer cancelDelete()
	if client.DeleteNotificationConsumer(deleting, name) == nil {
		return true
	}
	reading, cancelRead := context.WithTimeout(context.Background(), checkWaitCleanupTimeout)
	defer cancelRead()
	missing, err := client.NotificationConsumerMissing(reading, name)
	return err == nil && missing
}

func checkWaitCaller(r *http.Request) string {
	if caller, ok := brokerCaller(r); ok {
		return relayCallerKey(caller)
	}
	if principal := verifiedPrincipal(r); principal != "" {
		return relayCallerKey(ciphertoken.Caller{Service: principal})
	}
	return ""
}
