package main

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// Each open check wait (checkWaitHandler) holds one consumer of the notification stream for as
// long as it waits, up to 24 hours (waitForCheckSettlement). The stream holds at most
// bus.StreamMaxConsumers consumers, 24,000, for every listener on the hub together, and each
// session needs one of them too: a session the stream has no room for receives nothing
// (consumer_limit). #2852 sized that cap at twice the sessions' population, so sessions hold up
// to half of it and the other half is their room to grow. The limits below keep the check waits
// of every listener on the hub inside a quarter of that room.
const (
	// checkWaitHubShare is what the check waits of every listener on the hub may hold together:
	// an eighth of the stream's cap, 3,000 consumers, a quarter of the sessions' room to grow.
	checkWaitHubShare = bus.StreamMaxConsumers / 8
	// checkWaitListenersPerHub is how many listener processes may share the hub's stream with these
	// limits still inside checkWaitHubShare: production's hub served three on 2 January 2027 (the
	// Envoy, Dispatch and hub listeners, one replica each), and this is twice that.
	checkWaitListenersPerHub = 6
	// checkWaitMaxPerListener is how many check waits one listener holds open at once: its part of
	// checkWaitHubShare, 500.
	checkWaitMaxPerListener = checkWaitHubShare / checkWaitListenersPerHub
	// checkWaitMaxPerCaller is how many of those one caller, a person or a service
	// (checkWaitCaller), holds open at once: a quarter of the listener's, 125, so a caller's
	// broken loop leaves the other three quarters to everyone else.
	checkWaitMaxPerCaller = checkWaitMaxPerListener / 4
	// checkWaitRetryAfter is the Retry-After of a refusal. A slot frees only when another wait
	// ends, and a wait ends when its checks settle, minutes away, so asking again sooner gains
	// little; the client obeys it and sends GitHub nothing meanwhile.
	checkWaitRetryAfter = 10 * time.Second
)

// checkWaitLimits counts the open check waits of one listener and of each caller, and refuses a
// wait past either limit before the wait makes its consumer.
type checkWaitLimits struct {
	perCaller, perListener int

	mu      sync.Mutex
	callers map[string]int
	open    int
}

func newCheckWaitLimits(perCaller, perListener int) *checkWaitLimits {
	return &checkWaitLimits{perCaller: perCaller, perListener: perListener, callers: map[string]int{}}
}

// admit takes one slot for caller and returns its release, or, past a limit, no release and the
// refusal to answer. The per-caller limit comes first, as the relay sockets' does
// (relaySockets.admit).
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

// refuseCheckWait writes a refusal from admit, with the Retry-After the client waits before it asks
// again.
func refuseCheckWait(w http.ResponseWriter, status int, refusal listenerwire.APIError) {
	w.Header().Set("Retry-After", strconv.Itoa(int(checkWaitRetryAfter/time.Second)))
	writeJSON(w, status, refusal)
}

// checkWaitCaller names the caller whose waits one limit counts: a broker token's person or
// service, as the relay sockets name it (relayCallerKey), else an identity token's principal, else
// "", one caller for every request with the listener's shared token or with no credential.
func checkWaitCaller(r *http.Request) string {
	if caller, ok := brokerCaller(r); ok {
		return relayCallerKey(caller)
	}
	if principal := verifiedPrincipal(r); principal != "" {
		return "identity " + principal
	}
	return ""
}
