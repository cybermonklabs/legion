package githubrate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ScopeKind is the kind of scope a github_rate message (package githubrateevents) or a hold it
// carries names: an installation, an App's own key, the process's calls under no installation and
// no App (none), and, for a hold alone, a user.
type ScopeKind string

const (
	ScopeInstallation ScopeKind = "installation"
	ScopeApp          ScopeKind = "app"
	ScopeNone         ScopeKind = "none"
	ScopeUser         ScopeKind = "user"
)

// Stops is what a hold stops: every call of its scope, the calls of one rate resource of it
// (StopsName the resource), or the calls of one caller kind (StopsName the caller).
type Stops string

const (
	StopsAll      Stops = "all"
	StopsResource Stops = "resource"
	StopsCaller   Stops = "caller"
)

// Cause is why a hold was set: GitHub's primary limit (its answer named no request remaining, or a
// window refused), GitHub's secondary limit (its wording, or Retry-After), the program's own floor
// under a budget (Dispatch's webhook redelivery sweep holding until the App's budget resets), or
// the program's own back-off after repeated refusals.
type Cause string

const (
	CausePrimaryLimit   Cause = "primary_limit"
	CauseSecondaryLimit Cause = "secondary_limit"
	CauseBudgetFloor    Cause = "budget_floor"
	CauseOwnBackoff     Cause = "own_backoff"
)

// Status304 is the status class of an answer of 304 Not Modified in a github_rate message: a
// conditional read GitHub answered unchanged, taken apart from the other 3xx answers.
const Status304 = "304"

// StatusRefused is the status class of a call the program refused before sending it, a hold of its
// own being in force (Counter.Refused): GitHub was asked nothing, so it is taken apart from
// StatusError, a call GitHub did not answer. It is a github_rate message's class alone: no
// transport sees such a call, so the Counter's recorder and its own counts never take it.
const StatusRefused = "refused"

// CallCount is how many calls of one caller kind a message counts under one rate resource and one
// status class (2xx, 304, 3xx, 4xx, 5xx, error or refused).
type CallCount struct {
	Resource    string `json:"resource"`
	StatusClass string `json:"status_class"`
	Count       int    `json:"count"`
}

// CallerCalls is one caller kind's calls in a message, Calls empty, never nil, where it made none.
type CallerCalls struct {
	Caller string      `json:"caller"`
	Calls  []CallCount `json:"calls"`
}

// Window is one rate window of an installation as the Counter holds it from GitHub's answers: the
// resource, the limit, what remains of it, the largest used count an answer of the window named,
// and its reset.
type Window struct {
	Resource  string    `json:"resource"`
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	Used      int       `json:"used"`
	Reset     time.Time `json:"reset"`
}

// Hold is one hold a process set: its id (HoldID), the scope it holds, what it stops, when it was
// set and until when, its cause, and a line of detail. Times are UTC.
type Hold struct {
	HoldID    string    `json:"hold_id"`
	ScopeKind ScopeKind `json:"scope_kind"`
	ScopeID   string    `json:"scope_id"`
	Stops     Stops     `json:"stops"`
	StopsName string    `json:"stops_name"`
	StartedAt time.Time `json:"started_at"`
	Until     time.Time `json:"until"`
	Cause     Cause     `json:"cause"`
	Detail    string    `json:"detail"`
}

// HoldID is the id of a hold on scope, as the program that holds it names the scope, that started
// at started: <scope>@<started in Unix milliseconds>. A hold that stops one REST resource names
// the resource in its scope, <scope>/<resource>, so Dispatch reports an installation's REST-only
// limit as three holds, of core, search and code_search, and an App's or a user's as one, of core,
// each with an id of its own (the event store keeps one row for each hold id), which no hold of
// every call of the same scope shares. A hold keeps its start while it is extended
// (Accumulator.AddHold; Dispatch's github_rate_limits.started_at), so one continuous hold has one
// id, and two processes that write one live row name one hold.
func HoldID(scope string, started time.Time) string {
	return scope + "@" + strconv.FormatInt(started.UnixMilli(), 10)
}

// AppKey is the key an App's calls are counted under (WithApp), and its message scope's key in an
// Accumulator: app-<id>.
func AppKey(appID string) string {
	return "app-" + appID
}

// Accumulator is what a program's github_rate messages carry from its Counter (SetAccumulator):
// the calls since each scope's last message, by caller kind, rate resource and status class, and
// the holds the program set or extended since then. A scope is the key the Counter counts a call
// under: an installation's id, AppKey of an App, or None. Take hands a scope's calls and holds over
// and starts them again, so each call is in one message, and each hold in the message of the
// minute it was set and of each minute it was extended.
type Accumulator struct {
	callers []string

	mu    sync.Mutex
	calls map[string]map[callKey]int
	holds map[string][]Hold
	// held is the last hold of each kind of each scope, taken or not, so a hold that extends it is
	// the same hold (AddHold).
	held map[holdKey]Hold
}

type callKey struct{ caller, resource, class string }

// holdKey is what makes two holds one hold where they overlap: the message scope they are in, the
// scope they hold, what they stop and their cause.
type holdKey struct {
	scope     string
	kind      ScopeKind
	id        string
	stops     Stops
	stopsName string
	cause     Cause
}

// NewAccumulator is an empty Accumulator whose messages list each of callers, the program's caller
// kinds, also when it made no call.
func NewAccumulator(callers ...string) *Accumulator {
	return &Accumulator{callers: slices.Clone(callers), calls: map[string]map[callKey]int{}, holds: map[string][]Hold{}, held: map[holdKey]Hold{}}
}

// Record takes call under its installation, caller kind, resource and status class: the answer's
// class, 304 apart from the other 3xx, error where there was no answer, or refused for a call the
// program refused before sending it (Counter.Refused).
func (a *Accumulator) Record(call Call) {
	class := call.StatusClass
	if call.Status == http.StatusNotModified {
		class = Status304
	}
	key := callKey{caller: call.Caller, resource: call.Resource, class: class}
	a.mu.Lock()
	defer a.mu.Unlock()
	counts := a.calls[call.Installation]
	if counts == nil {
		counts = map[callKey]int{}
		a.calls[call.Installation] = counts
	}
	counts[key]++
}

// AddHold takes hold under scope, the scope of the message that reports it (an installation's id,
// AppKey of an App, or None for a user's hold), times in UTC. One continuous hold is one hold: a
// hold of the same scope, stops and cause as the last one held that starts before that one ends
// is that hold, under its id and its start, with the later end and the newer detail. One that ends
// no later is no news and is dropped; one that ends later is carried again, in the next message
// once more if an earlier message carried the hold. A hold that starts after the last one ended is
// a new hold, and the ended one is forgotten.
func (a *Accumulator) AddHold(scope string, hold Hold) {
	hold.StartedAt, hold.Until = hold.StartedAt.UTC(), hold.Until.UTC()
	key := holdKeyOf(scope, hold)
	a.mu.Lock()
	defer a.mu.Unlock()
	if held, ok := a.held[key]; ok && !hold.StartedAt.After(held.Until) {
		if !hold.Until.After(held.Until) {
			return
		}
		hold.HoldID = held.HoldID
		if held.StartedAt.Before(hold.StartedAt) {
			hold.StartedAt = held.StartedAt
		}
	}
	for other, ended := range a.held {
		if other.scope == scope && ended.Until.Before(hold.StartedAt) {
			delete(a.held, other)
		}
	}
	a.held[key] = hold
	pending := a.holds[scope]
	for i := range pending {
		if pending[i].HoldID == hold.HoldID && holdKeyOf(scope, pending[i]) == key {
			pending[i] = hold
			return
		}
	}
	a.holds[scope] = append(pending, hold)
}

// holdKeyOf is hold's holdKey in the message of scope.
func holdKeyOf(scope string, hold Hold) holdKey {
	return holdKey{scope: scope, kind: hold.ScopeKind, id: hold.ScopeID, stops: hold.Stops, stopsName: hold.StopsName, cause: hold.Cause}
}

// Refused counts a call the program refused before sending it, a hold of its own being in force,
// in the Accumulator alone (SetAccumulator), under status class StatusRefused: no transport sees
// such a call, and the github_rate messages count every call the program meant to make. It is
// counted under the installation of the registered installation token authorization (the call's
// Authorization header) carries, else under the App ctx names (WithApp), else under None; by the
// caller kind ctx carries (CallerOf); and under resource, the rate resource the call would have
// spent (core, search or code_search for a REST call, graphql for a query, as its caller names it).
// GitHub was asked nothing and charged nothing, so no window, no App count and no recorder takes
// it. A call ctx marks WithoutCounting is not counted, and a nil Counter, or one with no
// Accumulator, counts nothing.
func (c *Counter) Refused(ctx context.Context, authorization, resource string) {
	if c == nil || !Counted(ctx) {
		return
	}
	accumulator := c.accumulator.Load()
	if accumulator == nil {
		return
	}
	call := Call{Installation: None, Resource: resource, Caller: CallerOf(ctx), StatusClass: StatusRefused}
	if token, bearing := bearer(authorization); bearing {
		hash := sha256.Sum256([]byte(token))
		c.mu.Lock()
		if held, registered := c.tokens[hash]; registered && held.installationAt(c.now()) {
			call.Installation = held.installation
		}
		c.mu.Unlock()
	}
	if app, _ := ctx.Value(appKey{}).(string); call.Installation == None && app != "" {
		call.Installation = app
	}
	accumulator.Record(call)
}

// Take hands over scope's calls and holds since its last Take and starts both again: every listed
// caller kind, and every other one that called, by name, each with its calls by resource and
// status class (empty where it made none); and the holds in the order they were set. Neither is
// nil.
func (a *Accumulator) Take(scope string) ([]CallerCalls, []Hold) {
	a.mu.Lock()
	counts, holds := a.calls[scope], a.holds[scope]
	delete(a.calls, scope)
	delete(a.holds, scope)
	a.mu.Unlock()
	byCaller := make(map[string][]CallCount, len(a.callers))
	for _, caller := range a.callers {
		byCaller[caller] = []CallCount{}
	}
	for key, count := range counts {
		byCaller[key.caller] = append(byCaller[key.caller], CallCount{Resource: key.resource, StatusClass: key.class, Count: count})
	}
	callers := make([]CallerCalls, 0, len(byCaller))
	for caller, calls := range byCaller {
		slices.SortFunc(calls, func(x, y CallCount) int {
			return cmp.Or(strings.Compare(x.Resource, y.Resource), strings.Compare(x.StatusClass, y.StatusClass))
		})
		callers = append(callers, CallerCalls{Caller: caller, Calls: calls})
	}
	slices.SortFunc(callers, func(x, y CallerCalls) int { return strings.Compare(x.Caller, y.Caller) })
	if holds == nil {
		holds = []Hold{}
	}
	slices.SortStableFunc(holds, func(x, y Hold) int { return x.StartedAt.Compare(y.StartedAt) })
	return callers, holds
}

// Dropped is what Retain let go of one scope: how many calls and how many holds.
type Dropped struct{ Calls, Holds int }

// Retain keeps the calls and holds of each scope keep answers true for and lets go of every other
// scope's, answering what it let go of each. A program's messages take the scopes of its set; what
// it counted under any other scope no message takes, and would otherwise be kept for the life of
// the process.
func (a *Accumulator) Retain(keep func(scope string) bool) map[string]Dropped {
	a.mu.Lock()
	defer a.mu.Unlock()
	dropped := map[string]Dropped{}
	for scope, counts := range a.calls {
		if keep(scope) {
			continue
		}
		let := dropped[scope]
		for _, count := range counts {
			let.Calls += count
		}
		dropped[scope] = let
		delete(a.calls, scope)
	}
	for scope, holds := range a.holds {
		if keep(scope) {
			continue
		}
		let := dropped[scope]
		let.Holds += len(holds)
		dropped[scope] = let
		delete(a.holds, scope)
	}
	for key := range a.held {
		if !keep(key.scope) {
			delete(a.held, key)
		}
	}
	return dropped
}

// Windows is installation's live rate windows as the Counter holds them from GitHub's answers,
// core then graphql: each window whose reset is still ahead, with its limit, the largest used
// count an answer of it named, what remains of the limit after that, and its reset in UTC. It is
// empty where the Counter holds no live window of the installation, and for the App's and None's
// calls, which hold none.
func (c *Counter) Windows(installation string) []Window {
	c.mu.Lock()
	defer c.mu.Unlock()
	windows := []Window{}
	for _, resource := range []string{Core, GraphQL} {
		held := c.established(installation, resource)
		if held == nil || held.limit <= 0 || held.reset.IsZero() {
			continue
		}
		used := max(held.used, 0)
		windows = append(windows, Window{Resource: resource, Limit: held.limit, Remaining: max(held.limit-used, 0), Used: used, Reset: held.reset.UTC()})
	}
	return windows
}

// secondaryDetail is a secondary limit's line of detail: the message GitHub's refusal body names,
// and Retry-After where the answer carries it, held to ErrorLimit bytes.
func secondaryDetail(body []byte, retryAfter string) string {
	var refusal struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &refusal)
	detail := strings.TrimSpace(refusal.Message)
	if retryAfter != "" {
		if detail != "" {
			detail += "; "
		}
		detail += "Retry-After " + retryAfter
	}
	return errorText(detail)
}
