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

type ScopeKind string

const (
	ScopeInstallation ScopeKind = "installation"
	ScopeApp          ScopeKind = "app"
	ScopeNone         ScopeKind = "none"
	ScopeUser         ScopeKind = "user"
)

type Stops string

const (
	StopsAll      Stops = "all"
	StopsResource Stops = "resource"
	StopsCaller   Stops = "caller"
)

type Cause string

const (
	CausePrimaryLimit   Cause = "primary_limit"
	CauseSecondaryLimit Cause = "secondary_limit"
	CauseBudgetFloor    Cause = "budget_floor"
	CauseOwnBackoff     Cause = "own_backoff"
)

const Status304 = "304"

const StatusRefused = "refused"

type CallCount struct {
	Resource    string `json:"resource"`
	StatusClass string `json:"status_class"`
	Count       int    `json:"count"`
}

type CallerCalls struct {
	Caller string      `json:"caller"`
	Calls  []CallCount `json:"calls"`
}

type Window struct {
	Resource  string    `json:"resource"`
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	Used      int       `json:"used"`
	Reset     time.Time `json:"reset"`
}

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

func HoldID(scope string, started time.Time) string {
	return scope + "@" + strconv.FormatInt(started.UnixMilli(), 10)
}

func AppKey(appID string) string {
	return "app-" + appID
}

type Accumulator struct {
	callers []string

	mu    sync.Mutex
	calls map[string]map[callKey]int
	holds map[string][]Hold
	held  map[holdKey]Hold
}

type callKey struct{ caller, resource, class string }

type holdKey struct {
	scope     string
	kind      ScopeKind
	id        string
	stops     Stops
	stopsName string
	cause     Cause
}

func NewAccumulator(callers ...string) *Accumulator {
	return &Accumulator{callers: slices.Clone(callers), calls: map[string]map[callKey]int{}, holds: map[string][]Hold{}, held: map[holdKey]Hold{}}
}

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

func holdKeyOf(scope string, hold Hold) holdKey {
	return holdKey{scope: scope, kind: hold.ScopeKind, id: hold.ScopeID, stops: hold.Stops, stopsName: hold.StopsName, cause: hold.Cause}
}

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

type Dropped struct{ Calls, Holds int }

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

// Windows answers installation's live counter windows, each with the higher of the count the
// window took and, until that answer's own reset, the highest count of an answer it did not take
// for a conflicting reset.
func (c *Counter) Windows(installation string) []Window {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	windows := []Window{}
	for _, resource := range []string{Core, GraphQL} {
		held := c.established(installation, resource)
		if held == nil || held.limit <= 0 || held.reset.IsZero() {
			continue
		}
		used := max(held.used, 0)
		if now.Before(held.conflictedReset) {
			used = max(used, held.conflicted)
		}
		windows = append(windows, Window{Resource: resource, Limit: held.limit, Remaining: max(held.limit-used, 0), Used: used, Reset: held.reset.UTC()})
	}
	return windows
}

// Named answers when an answer the Counter took last named installation's live window of resource,
// and false where the Counter holds no live window of it.
func (c *Counter) Named(installation, resource string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := c.established(installation, resource)
	if held == nil || held.named.IsZero() {
		return time.Time{}, false
	}
	return held.named, true
}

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
	return Clip(detail)
}
