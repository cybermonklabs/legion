package collect

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The kinds of GitHub request whose spending a collection counts apart, each against a rate
// limit of its own: REST requests of GitHub's core limit, REST reads of an organization's audit
// log, which GitHub counts against a limit of the audit log's own, and GraphQL queries, which
// GitHub counts in points.
const (
	SpendREST     = "rest-core"
	SpendAuditLog = "rest-audit-log"
	SpendGraphQL  = "graphql"
)

// collectBudgetFile is the collector's record of what the collection spent of each rate limit in
// the reset window it stands in, written after each answer, so a resume in the same window takes
// the count on and a resume in a later window starts a new one. It is no input of the window: the
// manifest names it nowhere, the window's reader does not read it, and a collection that finishes
// removes it.
const collectBudgetFile = "collect-budget.json"

// GitHubSpend is what a collection spent of one GitHub rate limit: the kind of request, the
// resource GitHub's answers name it by (X-RateLimit-Resource, or graphql), the token's owner it
// is the limit of, the requests this collection sent of that kind, and the units counted in the
// reset window of the last answer (requests, or the GraphQL points rateLimit.cost reports), with
// that window's limit and reset. Limit and Reset are zero where no answer named them.
type GitHubSpend struct {
	Kind     string
	Resource string
	Grant    string
	Requests int
	Spent    int
	Limit    int
	Reset    time.Time
}

// BudgetStop is a collection that stopped before a GitHub request that would take its own
// spending in the current reset window above half of that window's limit: the kind of request
// and the resource and token it counts against, the units this collection has spent in the window
// and the units the next request would take, the limit, the moment the window resets, and every
// kind's spending at the stop. The collection writes no manifest, every file it finished stays,
// and a resume after Reset carries it on.
type BudgetStop struct {
	Kind, Resource, Grant string
	Spent, Next, Limit    int
	Reset                 time.Time
	Spending              []GitHubSpend
	Bound, Reported       int
	Query                 string
}

func (e *BudgetStop) Error() string {
	if e.Reported > e.Bound && e.Bound > 0 {
		return fmt.Sprintf("collect: GraphQL budget stopped: reported cost %d exceeded preflight bound %d for query %q; "+
			"charged all %d points, spending %d of limit %d until %s with %s; operator review is required before continuing",
			e.Reported, e.Bound, e.Query, e.Reported, e.Spent, e.Limit, stamp(e.Reset), e.Grant)
	}
	return fmt.Sprintf("collect: stopped before a %s request of the %s: this collection has spent %d of the %d %s an hour of "+
		"GitHub's %s limit until %s, and the next request would take %d more, past the half (%d) a collection spends of "+
		"a limit in one hour; every finished file stays, and --resume after %s carries the collection on",
		e.Kind, e.Grant, e.Spent, e.Limit, unitsOf(e.Kind), cmp.Or(e.Resource, e.Kind), stamp(e.Reset), e.Next, e.Limit/2,
		stamp(e.Reset))
}

// unitsOf is what one kind's limit counts.
func unitsOf(kind string) string {
	if kind == SpendGraphQL {
		return "points"
	}
	return "requests"
}

// budgetWindow is one rate limit as the collection counts its own spending of it: the kind of
// request and the token's grant, the resource GitHub names, the limit and reset of the last
// answer, the units spent in that window and, for GraphQL, the largest cost one query took, which
// the next query is held to. requests counts this collection's own requests and is no part of the
// record.
type budgetWindow struct {
	Grant    string    `json:"grant"`
	Kind     string    `json:"kind"`
	Resource string    `json:"resource,omitempty"`
	Limit    int       `json:"limit"`
	Reset    time.Time `json:"reset"`
	Spent    int       `json:"spent"`
	Largest  int       `json:"largest,omitempty"`
	requests int
}

// budgetRecord is collectBudgetFile.
type budgetRecord struct {
	Windows []budgetWindow `json:"windows"`
}

// budgetKey is one rate limit: GitHub keeps a limit for each token, so two owners whose reads
// carry one token spend one limit.
type budgetKey struct{ token, kind string }

// githubBudget is the collection's count of its own spending of each rate limit, under its own
// lock. keep, where set, writes the record of the windows after each answer.
type githubBudget struct {
	mu      sync.Mutex
	windows map[budgetKey]*budgetWindow
	grants  map[string]string
	keep    func(budgetRecord) error
}

// newBudget is the budget of the tokens given, each named by the owners whose reads carry it.
func newBudget(tokens, admin map[string]string) *githubBudget {
	names := map[string][]string{}
	for owner, token := range tokens {
		names[token] = append(names[token], cmp.Or(owner, "every owner no other names")+"'s read token")
	}
	for owner, token := range admin {
		names[token] = append(names[token], owner+"'s admin read token")
	}
	grants := make(map[string]string, len(names))
	for token, held := range names {
		slices.Sort(held)
		grants[token] = strings.Join(held, " and ")
	}
	return &githubBudget{windows: map[budgetKey]*budgetWindow{}, grants: grants}
}

// window is the count of the key's limit, made where the collection holds none. The caller holds
// the lock.
func (b *githubBudget) window(key budgetKey) *budgetWindow {
	w := b.windows[key]
	if w == nil {
		w = &budgetWindow{Grant: b.grants[key.token], Kind: key.kind}
		b.windows[key] = w
	}
	return w
}

// checkCost refuses the next request of kind carrying token where the units it is held to, bound
// (at least one, and for GraphQL at least the largest cost a query of the token took), would take
// the collection's own spending in the reset window that stands at now above half of the window's
// limit. A window whose reset has passed holds no count, and a limit no answer has named holds no
// request back; a known limit whose half one unit passes holds back even the first request.
func (b *githubBudget) checkCost(token, kind string, now time.Time, bound int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.windows[budgetKey{token, kind}]
	if w == nil || w.Limit <= 0 || w.Reset.IsZero() || !now.Before(w.Reset) {
		return nil
	}
	next := max(1, bound)
	if kind == SpendGraphQL {
		next = max(next, w.Largest)
	}
	if w.Spent+next <= w.Limit/2 {
		return nil
	}
	return &BudgetStop{Kind: kind, Resource: w.Resource, Grant: w.Grant, Spent: w.Spent, Next: next, Limit: w.Limit,
		Reset: w.Reset, Spending: b.spendingLocked()}
}

// spend counts one answered request of kind carrying token: units of the limit an answer names
// with resource, limit and reset, at now. An answer whose reset is later than the window's, once
// that window has reset, opens a new window; one that names no reset counts in the window that
// stands, where one does. The record is written after each count.
func (b *githubBudget) spend(token, kind string, units int, resource string, limit int, reset, now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.window(budgetKey{token, kind})
	w.requests++
	switch {
	case !reset.IsZero() && (w.Reset.IsZero() || (reset.After(w.Reset) && !now.Before(w.Reset))):
		w.Reset, w.Spent = reset.UTC(), units
	case !reset.IsZero():
		w.Reset, w.Spent = maxTime(w.Reset, reset.UTC()), w.Spent+units
	case !w.Reset.IsZero() && now.Before(w.Reset):
		w.Spent += units
	}
	if limit > 0 {
		w.Limit = limit
	}
	if resource != "" {
		w.Resource = resource
	}
	if kind == SpendGraphQL && units > w.Largest {
		w.Largest = units
	}
	if b.keep == nil {
		return nil
	}
	record := b.recordLocked()
	if len(record.Windows) == 0 {
		return nil
	}
	return b.keep(record)
}

// spendREST counts one REST answer by its rate limit headers.
func (b *githubBudget) spendREST(token, kind string, header http.Header, now time.Time) error {
	resource, limit, reset := rateHeaders(header)
	return b.spend(token, kind, 1, resource, limit, reset, now)
}

// rateHeaders is the resource, the limit of an hour and the reset an answer's rate limit headers
// name, each zero where the answer names none.
func rateHeaders(header http.Header) (string, int, time.Time) {
	limit, _ := strconv.Atoi(header.Get("X-RateLimit-Limit"))
	var reset time.Time
	if epoch, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil && epoch > 0 {
		reset = time.Unix(epoch, 0).UTC()
	}
	return header.Get("X-RateLimit-Resource"), limit, reset
}

// predicted is the units the next query of kind carrying token is held to: one, or the largest
// cost a GraphQL query of that limit has taken.
func (b *githubBudget) predicted(token, kind string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.windows[budgetKey{token, kind}]; w != nil && kind == SpendGraphQL {
		return max(1, w.Largest)
	}
	return 1
}

func (b *githubBudget) surprise(token string, bound, reported int, query string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.window(budgetKey{token, SpendGraphQL})
	return &BudgetStop{Kind: SpendGraphQL, Resource: w.Resource, Grant: w.Grant, Spent: w.Spent,
		Limit: w.Limit, Reset: w.Reset, Spending: b.spendingLocked(), Bound: bound, Reported: reported, Query: query}
}

// recordLocked is the record of every window an answer has named a reset of, in a stable order.
func (b *githubBudget) recordLocked() budgetRecord {
	var record budgetRecord
	for _, key := range b.sortedKeysLocked() {
		if w := b.windows[key]; !w.Reset.IsZero() {
			record.Windows = append(record.Windows, *w)
		}
	}
	return record
}

// sortedKeysLocked is every key of the budget by its grant and kind, which names it.
func (b *githubBudget) sortedKeysLocked() []budgetKey {
	return slices.SortedFunc(maps.Keys(b.windows), func(x, y budgetKey) int {
		return cmp.Or(strings.Compare(b.grants[x.token], b.grants[y.token]), strings.Compare(x.kind, y.kind))
	})
}

// spending is what the collection has spent of each limit, by its grant and kind.
func (b *githubBudget) spending() []GitHubSpend {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spendingLocked()
}

func (b *githubBudget) spendingLocked() []GitHubSpend {
	var spent []GitHubSpend
	for _, key := range b.sortedKeysLocked() {
		w := b.windows[key]
		spent = append(spent, GitHubSpend{Kind: w.Kind, Resource: w.Resource, Grant: w.Grant, Requests: w.requests,
			Spent: w.Spent, Limit: w.Limit, Reset: w.Reset})
	}
	return spent
}

// load takes the windows of the record the collection before this one left in dir, each by the
// grant and kind that name it: a grant no token of this collection carries is left out.
func (b *githubBudget) load(dir string) error {
	content, err := os.ReadFile(filepath.Join(dir, collectBudgetFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("collect: read %s of the collection before this one: %w", collectBudgetFile, err)
	}
	var record budgetRecord
	if err := json.Unmarshal(content, &record); err != nil {
		return fmt.Errorf("collect: read %s of the collection before this one: %w", collectBudgetFile, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, held := range record.Windows {
		for token, grant := range b.grants {
			if grant == held.Grant {
				w := b.window(budgetKey{token, held.Kind})
				w.Resource, w.Limit, w.Reset, w.Spent, w.Largest = held.Resource, held.Limit, held.Reset, held.Spent, held.Largest
			}
		}
	}
	return nil
}

// keepBudget has the budget write its record into the output directory after each answer, whole
// (writeWhole), so a collection a stop ends leaves the count it had made.
func (c *collection) keepBudget() {
	if c.out == "" {
		return
	}
	c.github.budget.keep = func(record budgetRecord) error {
		content, err := json.MarshalIndent(record, "", "  ")
		if err != nil {
			return fmt.Errorf("collect: encode %s: %w", collectBudgetFile, err)
		}
		return writeWhole(c.out, collectBudgetFile, bytes.NewReader(append(content, '\n')))
	}
}

// maxTime is the later of two times.
func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
