//go:build linux

package holddriver

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/holdnative"
	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
)

type observedHost struct {
	writerhold.Host
	observer *dialobserve.Observer
}

func (h observedHost) DialObserver() *dialobserve.Observer { return h.observer }

type authorizationWindow struct {
	dialobserve.Attempt
	Result    dialobserve.Result           `json:"result"`
	Complete  bool                         `json:"complete"`
	Candidate int                          `json:"window"`
	Before    map[string]map[string]uint64 `json:"before"`
	After     map[string]map[string]uint64 `json:"after"`
	Deltas    map[string]map[string]uint64 `json:"deltas"`
	Replica   string                       `json:"replica,omitempty"`
	Error     string                       `json:"attribution_error,omitempty"`
	// Ambiguous marks an admitted login's window that holds several service admissions, the unaware
	// replica's among them. One login can bring several: an auth replica that has just reconnected
	// holds a queue for each login level it offers until the hub settles its level, and each queue
	// is given the login.
	Ambiguous bool `json:"ambiguous,omitempty"`
	// Each auth replica counts by reason the requests that it dropped unanswered. A reconnect that
	// neither decided records both readings, and no verdict rests on them.
	DroppedBefore map[string]map[string]uint64 `json:"dropped_before,omitempty"`
	DroppedAfter  map[string]map[string]uint64 `json:"dropped_after,omitempty"`
	// RowPhase is the row's phase at dial time; empty means it could not be placed.
	RowPhase string `json:"row_phase,omitempty"`
}

var errAmbiguousDecision = errors.New("authorization decision is ambiguous")

const (
	decisionPoll = 100 * time.Millisecond

	// A replica that has just reconnected holds several queues, and the hub gives a login to each. The
	// broker decides and counts each copy on its own, for up to its decideBudget of 1.5 s, while the
	// hub takes the first answer. So a second equal reading any sooner leaves a slower copy out.
	reconnectQuiet = 1500*time.Millisecond + decisionPoll

	// noReplica is the replica of a login that ended with no connection and no decision. The hub ends
	// a login by itself when no auth service answers it in time.
	noReplica = "none"
)

// The qualifier mutex never protects these records or the window semaphore.
// No holder of either lock calls a *nats.Conn method. A timer may end a window
// on a different goroutine from the dial that acquired its semaphore.
type authorizationObserver struct {
	ctx       context.Context
	stack     *stack
	semaphore chan struct{}
	mu        sync.Mutex
	windows   []*authorizationWindow
	events    []map[string]any
	outside   bool
	overlap   bool
}

func newAuthorizationObserver(ctx context.Context, s *stack, addresses map[string]struct{}) (*authorizationObserver, *dialobserve.Observer) {
	a := &authorizationObserver{ctx: ctx, stack: s, semaphore: make(chan struct{}, 1)}
	o := &dialobserve.Observer{Addresses: addresses, Start: a.start, Notify: a.notify}
	return a, o
}

func (a *authorizationObserver) notify(e dialobserve.Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e.Kind == dialobserve.EventOutsideTopology {
		a.outside = true
	}
	record := map[string]any{"connection": e.Connection, "event": e.Kind}
	if e.Error != nil {
		record["error"] = e.Error.Error()
	}
	a.events = append(a.events, record)
}

func (a *authorizationObserver) start(attempt dialobserve.Attempt) func(dialobserve.Result) {
	w := &authorizationWindow{Attempt: attempt}
	// The handshake has its own socket timeout. Counter reads and lock waits
	// retain the case deadline and get a separate finite 25-second upper bound.
	ctx, cancel := context.WithTimeout(a.ctx, 25*time.Second)
	a.mu.Lock()
	w.Candidate = len(a.windows) + 1
	a.windows = append(a.windows, w)
	if attempt.Unattributed != "" {
		a.outside = true
		w.Error = string(attempt.Unattributed)
	}
	a.mu.Unlock()
	locked := false
	select {
	case a.semaphore <- struct{}{}:
		locked = true
	case <-ctx.Done():
		a.mu.Lock()
		a.overlap = true
		for _, pending := range a.windows {
			if !pending.Complete {
				pending.Error = "authorization windows could not be isolated"
				pending.Replica = ""
			}
		}
		a.mu.Unlock()
	}
	var droppedBefore map[string]map[string]uint64
	if locked {
		if attempt.Kind == dialobserve.OperatorReconnect {
			droppedBefore, _ = a.stack.snapshotDrops(ctx)
		}
		before, err := a.stack.snapshotDecisions(ctx)
		a.mu.Lock()
		w.Before = before
		if err != nil {
			w.Error = fmt.Sprintf("before counters: %v", err)
		}
		a.mu.Unlock()
		// Metric-only fixture stacks have no native row reader. Their probe
		// phase stays unplaced, which is UNKNOWN on the report path.
		if attempt.Kind == dialobserve.Probe && len(a.stack.replicas) != 0 && a.stack.replicas[0].proc != nil {
			// Status reads the signed row over HTTP, not an observed NATS dial.
			// Read after acquiring the window, immediately before the real dial.
			status := a.stack.readHoldStatus(ctx, "")
			a.mu.Lock()
			if status.ExitCode == 0 {
				w.RowPhase = status.Phase
			}
			a.mu.Unlock()
		}
	}
	var once sync.Once
	return func(result dialobserve.Result) {
		once.Do(func() {
			// The record is private to this completion until it is published below.
			candidate := unenforcingReplicaCandidate{Candidate: w.Candidate, Before: w.Before}
			var err error
			if locked {
				attribute, quiet := unenforcingReplicaAdmission, decisionPoll
				if attempt.Kind == dialobserve.OperatorReconnect {
					attribute, quiet = reconnectAdmission, reconnectQuiet
				}
				if result.Unattributed == "" && result.Answer == dialobserve.AnswerPONG {
					err = a.stack.settledAttribution(ctx, &candidate, attribute, quiet)
				} else if result.Unattributed == "" {
					// A refused dial still needs one isolated service decision.
					attribute = isolatedServiceDecision
					if attempt.Kind == dialobserve.OperatorReconnect {
						attribute = failedReconnect
					}
					err = a.stack.settledAttribution(ctx, &candidate, attribute, quiet)
				} else {
					candidate.After, err = a.stack.snapshotDecisions(ctx)
					if err == nil {
						candidate.Deltas = diffDecisions(candidate.Before, candidate.After)
					}
				}
			}
			var droppedAfter map[string]map[string]uint64
			if candidate.Replica == noReplica {
				droppedAfter, _ = a.stack.snapshotDrops(ctx)
			}
			a.mu.Lock()
			w.After, w.Deltas = candidate.After, candidate.Deltas
			w.Result, w.Complete = result, true
			if result.Unattributed != "" {
				w.Error = string(result.Unattributed)
			}
			if err != nil {
				w.Error = fmt.Sprintf("after counters: %v", err)
			}
			if result.Unattributed == dialobserve.ReasonCompletionTimeout || result.Unattributed == dialobserve.ReasonNextDial {
				a.overlap = true
			}
			if a.overlap {
				w.Error = "authorization windows could not be isolated"
			}
			w.Ambiguous = !a.overlap && errors.Is(err, errAmbiguousDecision) &&
				result.Unattributed == "" && result.Answer == dialobserve.AnswerPONG &&
				decisionDelta(w.Deltas, unawareReplica, "service", "admitted", "") > 0 &&
				serviceAdmissionsOnly(w.Deltas)
			if w.Error == "" {
				w.Replica = candidate.Replica
			}
			if w.Replica == noReplica {
				w.DroppedBefore, w.DroppedAfter = droppedBefore, droppedAfter
			}
			a.mu.Unlock()
			cancel()
			if locked {
				<-a.semaphore
			}
		})
	}
}

func (s *stack) settledAttribution(ctx context.Context, c *unenforcingReplicaCandidate, attribute func(map[string]map[string]uint64) string, quiet time.Duration) error {
	for {
		err := s.awaitAttribution(ctx, c, attribute)
		if c.After == nil || err != nil && ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			c.Replica = ""
			return fmt.Errorf("window %d decisions were not read again: %w", c.Candidate, ctx.Err())
		case <-time.After(quiet):
		}
		again, readErr := s.snapshotDecisions(ctx)
		if readErr != nil {
			c.Replica = ""
			return fmt.Errorf("window %d decisions read again: %w", c.Candidate, readErr)
		}
		if reflect.DeepEqual(again, c.After) {
			return err
		}
	}
}

// awaitAttribution reads both auth replicas' decision counters until attribute names the replica
// that decided c's window. A counter read may trail the server's answer, so a reading with no
// decision yet is read again, never redialled. A decision attribute does not place, a counter that
// went back and a replica with no counters each end the wait with an error.
func (s *stack) awaitAttribution(ctx context.Context, c *unenforcingReplicaCandidate, attribute func(map[string]map[string]uint64) string) error {
	return waitUntil(ctx, decisionPoll, "authorization decision", func() (bool, error) {
		if err := unenforcingReplicaContextErr(ctx); err != nil {
			return false, err
		}
		var err error
		c.After, err = s.snapshotDecisions(ctx)
		if err != nil {
			return false, fmt.Errorf("window %d after decisions: %w", c.Candidate, err)
		}
		c.Deltas = diffDecisions(c.Before, c.After)
		if err := unenforcingReplicaContextErr(ctx); err != nil {
			return false, err
		}
		if err := authorizationCounters(c.Before, c.After); err != nil {
			return false, fmt.Errorf("window %d: %w", c.Candidate, err)
		}
		if c.Replica = attribute(c.Deltas); c.Replica != "" {
			return true, nil
		}
		total := replicaTotalDelta(c.Deltas, awareReplica) + replicaTotalDelta(c.Deltas, unawareReplica)
		if total > 1 {
			return false, fmt.Errorf("window %d %w", c.Candidate, errAmbiguousDecision)
		}
		if total == 1 {
			return false, fmt.Errorf("window %d authorization decision does not match its answer", c.Candidate)
		}
		return false, nil
	})
}

func serviceAdmissionsOnly(deltas map[string]map[string]uint64) bool {
	if len(deltas) != len(authReplicas) || deltas[awareReplica] == nil || deltas[unawareReplica] == nil {
		return false
	}
	for _, replica := range authReplicas {
		if decisionDelta(deltas, replica, "service", "admitted", "") != replicaTotalDelta(deltas, replica) {
			return false
		}
	}
	return true
}

func reconnectAdmission(deltas map[string]map[string]uint64) string {
	if decisionDelta(deltas, awareReplica, "service", "admitted", "") > 0 &&
		replicaTotalDelta(deltas, unawareReplica) == 0 && serviceAdmissionsOnly(deltas) {
		return awareReplica
	}
	return unenforcingReplicaAdmission(deltas)
}

func failedReconnect(deltas map[string]map[string]uint64) string {
	if replicaTotalDelta(deltas, awareReplica)+replicaTotalDelta(deltas, unawareReplica) == 0 {
		return noReplica
	}
	return isolatedServiceDecision(deltas)
}

// A reconnect with no connection and no decision gave the workflow nothing, so it shows neither that
// the hold was enforced nor that it was not.
func undecidedReconnect(w authorizationWindow, supplied map[uint64]bool) bool {
	return w.Complete && w.Error == "" && w.Replica == noReplica && supplied[w.Attempt.Connection]
}

func windowAdmission(w authorizationWindow) string {
	if w.Kind == dialobserve.OperatorReconnect {
		return reconnectAdmission(w.Deltas)
	}
	return unenforcingReplicaAdmission(w.Deltas)
}

func unawareOperatorAdmission(w authorizationWindow, supplied map[uint64]bool) bool {
	return w.Complete && w.Error == "" && w.Replica == unawareReplica && supplied[w.Attempt.Connection] &&
		(w.Kind == dialobserve.OperatorInitial || w.Kind == dialobserve.OperatorReconnect) &&
		unenforcingReplicaAdmission(w.Deltas) == unawareReplica
}

// isolatedServiceDecision is the replica that made the one decision deltas hold, when that
// decision is a service decision.
func isolatedServiceDecision(deltas map[string]map[string]uint64) string {
	if replicaTotalDelta(deltas, awareReplica)+replicaTotalDelta(deltas, unawareReplica) != 1 {
		return ""
	}
	for _, replica := range authReplicas {
		for key, count := range deltas[replica] {
			if count == 1 && strings.HasPrefix(key, "kind=service,") {
				return replica
			}
		}
	}
	return ""
}

func authorizationCounters(before, after map[string]map[string]uint64) error {
	if len(before) != len(authReplicas) || len(after) != len(authReplicas) {
		return fmt.Errorf("did not observe both replicas")
	}
	for _, replica := range authReplicas {
		if before[replica] == nil || after[replica] == nil {
			return fmt.Errorf("missing %s decisions", replica)
		}
		for key, count := range before[replica] {
			if after[replica][key] < count {
				return fmt.Errorf("%s decision counter decreased", replica)
			}
		}
	}
	return nil
}

func (a *authorizationObserver) windowCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.windows)
}

func (a *authorizationObserver) candidate(from int, c *unenforcingReplicaCandidate) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	found := false
	for _, w := range a.windows[from:] {
		if w.Kind != dialobserve.OperatorInitial {
			continue
		}
		if !found {
			c.Before = w.Before
			c.Replica = w.Replica
			c.ObservedConnection = w.Attempt.Connection
			found = true
		}
		c.After, c.Deltas = w.After, w.Deltas
		if !w.Complete || w.Error != "" || w.Replica == "" || w.Replica != c.Replica {
			return fmt.Errorf("operator window %d is unattributed: %s", w.Candidate, w.Error)
		}
	}
	if !found {
		return fmt.Errorf("operator constructor had no observed authorization window")
	}
	return nil
}

func (a *authorizationObserver) evidence() ([]authorizationWindow, []map[string]any, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	windows := make([]authorizationWindow, len(a.windows))
	for i, w := range a.windows {
		windows[i] = *w
		if !windows[i].Complete {
			windows[i].Error = "authorization completion not observed"
		}
	}
	return windows, append([]map[string]any(nil), a.events...), a.outside
}

// FAIL precedes attribution. An address outside the established topology forbids
// RETRY as well as PASS. No unattributed window supplies a PASS: a supplied operator's ambiguous
// reconnect is a RETRY where each other window is attributed and no other login of a supplied
// operator was refused, and each other one is UNKNOWN. Several service admissions of the aware
// replica alone attribute a supplied operator's reconnect to it. A supplied operator's reconnect
// with no connection and no decision counts for nothing.
func authorizationOutcome(changed bool, windows []authorizationWindow, outside bool, supplied map[uint64]bool, phase string, exit int, refusal string) string {
	if changed || exit == 0 {
		return statusFail
	}
	if outside {
		return statusUnknown
	}
	var operators []connectObservation
	unknown, ambiguous := false, false
	probes := 0
	for _, w := range windows {
		if undecidedReconnect(w, supplied) {
			continue
		}
		several := unenforcingReplicaAdmission(w.Deltas) == "" && windowAdmission(w) == awareReplica
		attributed := w.Complete && w.Error == "" && w.Replica != "" && w.Replica != noReplica && (!several || supplied[w.Attempt.Connection])
		switch {
		case attributed:
		case w.Complete && w.Ambiguous && w.Kind == dialobserve.OperatorReconnect && supplied[w.Attempt.Connection]:
			ambiguous = true
		default:
			unknown = true
		}
		if w.Kind == dialobserve.Probe {
			probes++
			continue
		}
		if w.Kind != dialobserve.OperatorInitial && w.Kind != dialobserve.OperatorReconnect {
			unknown = true
			continue
		}
		if !supplied[w.Attempt.Connection] {
			continue
		}
		if unawareOperatorAdmission(w, supplied) {
			return "RETRY"
		}
		if attributed && several {
			continue
		}
		if attributed && windowAdmission(w) != awareReplica {
			unknown = true
		}
		operators = append(operators, connectObservation{Attempt: len(operators) + 1, Deltas: w.Deltas})
	}
	if ambiguous && !unknown {
		return "RETRY"
	}
	if unknown || probes == 0 || refusal == "" {
		return statusUnknown
	}
	return unenforcingReplicaOutcome(false, operators, phase, exit)
}

// reportSocketObservation holds only sockets whose inodes appeared in the
// inspected generation's fd table. State is the kernel's /proc/net/tcp state.
type reportSocketObservation = holdnative.TCPSocket

// An empty socket list is evidence only when the generation was read on both
// sides of the socket inspection without an error.
type reportSocketOwnership struct {
	Expected, Before, After holdnative.Identity
	Sockets                 []reportSocketObservation
	Err                     error
}

type reportRefusalObservation struct {
	ExpectedUser, ExpectedAccount, ExpectedName string
	ConnzPhase                                  string
	Connz                                       writerhold.Connz
	ConnzErr                                    error
	Server                                      netip.AddrPort
	Unaware, Aware                              reportSocketOwnership
}

type unenforcingReplicaDetectionObservation struct {
	Changed  bool
	Windows  []authorizationWindow
	Outside  bool
	Supplied map[uint64]bool
	Phase    string
	Exit     int
	Stderr   string
	Report   *reportRefusalObservation
}

// A probe finding and a physically bound report are distinct detection paths.
// An admitted held probe followed by report is a failure, not a report detector.
func unenforcingReplicaDetectionOutcome(o unenforcingReplicaDetectionObservation) (outcome, refusal string) {
	if o.Changed || o.Exit == 0 {
		return statusFail, ""
	}
	refusal = unenforcingReplicaProbeRefusal(o.Stderr)
	if refusal != "" {
		return authorizationOutcome(false, o.Windows, o.Outside, o.Supplied, o.Phase, o.Exit, refusal), refusal
	}
	reportStep := false
	for line := range strings.SplitSeq(o.Stderr, "\n") {
		line = strings.TrimPrefix(line, "envoy-infra buckets restore: ")
		if strings.HasPrefix(line, "report: ") || strings.HasPrefix(line, "UNKNOWN report: ") {
			reportStep = true
		}
	}
	if reportStep {
		for _, w := range o.Windows {
			if w.Kind == dialobserve.Probe && w.RowPhase == "held" &&
				w.Complete && w.Result.Answer == dialobserve.AnswerPONG && w.Result.Unattributed == "" {
				return statusFail, ""
			}
		}
	}
	// Preserve measured operator RETRY precedence even when report facts are unavailable.
	outcome = authorizationOutcome(false, o.Windows, o.Outside, o.Supplied, o.Phase, o.Exit, physicallyBoundReportRefusal)
	if outcome != statusPass {
		return outcome, ""
	}
	if !reportProbesRefused(o.Windows, o.Supplied) || !physicallyBoundReport(o.Stderr, o.Report) {
		return statusUnknown, ""
	}
	return statusPass, physicallyBoundReportRefusal
}
