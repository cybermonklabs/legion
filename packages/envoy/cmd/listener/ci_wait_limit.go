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
	// ENVOY_CI_COPIES declares no max_consumers (topology.CICopiesStream), so the server takes any number of consumers on
	// it and no share of a cap bounds the event waits that read it; its one other consumer is Dispatch's durable
	// (cievidence.CopiesDurable). The listener holds these waits, each a memory consumer for up to 24 hours, to the bound
	// of the waits on the notification stream instead, in a pool of their own.
	ciCopyWaitMaxPerListener = checkWaitMaxPerListener
	ciCopyWaitMaxPerCaller   = checkWaitMaxPerCaller
)

// checkWaitLimits is one pool of the listener's open long-poll waits. The check waits share theirs with the event waits
// on the notification stream, whose consumers count against that stream's cap (bus.StreamMaxConsumers); the event waits
// on the CI copy stream have their own. waits names the pool's waits in its refusals.
type checkWaitLimits struct {
	perCaller, perListener int
	waits                  string

	mu      sync.Mutex
	callers map[string]int
	open    int
}

func newCheckWaitLimits(perCaller, perListener int) *checkWaitLimits {
	return &checkWaitLimits{perCaller: perCaller, perListener: perListener, waits: "check waits", callers: map[string]int{}}
}

func newCICopyWaitLimits(perCaller, perListener int) *checkWaitLimits {
	limits := newCheckWaitLimits(perCaller, perListener)
	limits.waits = "event waits on the CI copy stream"
	return limits
}

// waitLimits returns the listener's two pools of open waits: the one the check waits share with the event waits on the
// notification stream, and the one of the event waits on the CI copy stream. Each pool the deps leave unset is new.
func (d *listenerDeps) waitLimits() (notifications, ciCopies *checkWaitLimits) {
	notifications, ciCopies = d.checkWaitLimits, d.ciCopyWaitLimits
	if notifications == nil {
		notifications = newCheckWaitLimits(checkWaitMaxPerCaller, checkWaitMaxPerListener)
	}
	if ciCopies == nil {
		ciCopies = newCICopyWaitLimits(ciCopyWaitMaxPerCaller, ciCopyWaitMaxPerListener)
	}
	return notifications, ciCopies
}

func (l *checkWaitLimits) admit(caller string) (release func(), status int, refusal listenerwire.APIError) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.callers[caller] >= l.perCaller {
		return nil, http.StatusTooManyRequests, listenerwire.APIError{Code: listenerwire.CodeCheckWaitsCallerFull,
			Error: "this token's person or service already holds the most " + l.waits + " this listener serves one; ask again after Retry-After"}
	}
	if l.open >= l.perListener {
		return nil, http.StatusServiceUnavailable, listenerwire.APIError{Code: listenerwire.CodeCheckWaitsFull,
			Error: "this listener holds the most " + l.waits + " it serves; ask again after Retry-After"}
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
	return waitConsumerGone(client.DeleteNotificationConsumer, client.NotificationConsumerMissing, name)
}

func ciCopyWaitConsumerGone(client *bus.Client, name string) bool {
	return waitConsumerGone(client.DeleteCICopyConsumer, client.CICopyConsumerMissing, name)
}

func waitConsumerGone(remove func(context.Context, string) error, missing func(context.Context, string) (bool, error), name string) bool {
	deleting, cancelDelete := context.WithTimeout(context.Background(), checkWaitCleanupTimeout)
	defer cancelDelete()
	if remove(deleting, name) == nil {
		return true
	}
	reading, cancelRead := context.WithTimeout(context.Background(), checkWaitCleanupTimeout)
	defer cancelRead()
	gone, err := missing(reading, name)
	return err == nil && gone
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
