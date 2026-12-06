package api

// merge_after is an issue's merge order: the issues whose merge must complete before the
// dependent's merge enters the queue. It is a relation of its own beside blocked_by, which holds
// the dependent's start: a write of one list never changes the other, and Legion's admission reads
// blocked_by alone. A nonempty merge order is written only for an issue whose repository's merge
// window enforces it (refuseUnenforcedMergeOrder). The tests need DISPATCH_TEST_DATABASE_URL, as
// every test of this package that opens a store.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// mergeOrderRepo is the repository every merge-order rig's issues resolve to, and the one its
// merge window covers.
const mergeOrderRepo = "acme/widgets"

// mergeOrderTrunk is the window trunk of every repository of a rig.
const mergeOrderTrunk = "refs/heads/main"

// mergeOrderWriterApp is the App the rig's window posts its check as, and the one its observed
// ruleset binds the required check to.
const mergeOrderWriterApp = 4242

// mergeOrderRules is a fixture of the merge window's rules contract (mergewindow.RulesSource and
// mergewindow.TrunkSource): the observation each repository's read answers, the window trunk of
// every repository, and an error a test makes every read fail with. A repository it holds no
// observation of answers the zero observation, as a producer that has not read it does. It proves
// the API's consumer of the contract only: activation on a repository needs the producer's own
// captured observation.
type mergeOrderRules struct {
	mu           sync.Mutex
	observations map[string]mergewindow.RulesObservation
	fail         error
}

func (rules *mergeOrderRules) Rules(_ context.Context, repo string) (mergewindow.RulesObservation, error) {
	rules.mu.Lock()
	defer rules.mu.Unlock()
	if rules.fail != nil {
		return mergewindow.RulesObservation{}, rules.fail
	}
	return rules.observations[repo], nil
}

func (rules *mergeOrderRules) Trunk(_ context.Context, _ string) (string, error) {
	return mergeOrderTrunk, nil
}

// mergeOrderRig is a server whose DISPATCH_MERGE_WINDOW_REPOS names mergeOrderRepo, whose rules
// source is the rig's fixture, with projects CORE and SIDE whose default repository is that one.
type mergeOrderRig struct {
	handler  http.Handler
	database *store.Store
	rules    *mergeOrderRules
	// deps is the server's, from which a test builds a handler on a connection of its own
	// (oneConnectionHandler) to watch one request's lock wait.
	deps Deps
}

func newMergeOrderRig(t *testing.T, repos ...string) mergeOrderRig {
	t.Helper()
	return newMergeOrderRigOn(t, &mergeOrderRules{observations: map[string]mergewindow.RulesObservation{}}, repos...)
}

// newMergeOrderRigOn is newMergeOrderRig with rules as its source, nil for a deployment whose
// window wires no producer.
func newMergeOrderRigOn(t *testing.T, rules *mergeOrderRules, repos ...string) mergeOrderRig {
	t.Helper()
	if repos == nil {
		repos = []string{mergeOrderRepo}
	}
	options := testServerOptions{mergeWindowRepos: repos}
	if rules != nil {
		options.mergeWindowRules, options.mergeWindowTrunks = rules, rules
	}
	rig := newMergeOrderRigWith(t, options)
	rig.rules = rules
	return rig
}

// newMergeOrderRigWith is a merge-order rig of the server options describe, with projects CORE and
// SIDE whose default repository is mergeOrderRepo, and no fixture of the rules contract.
func newMergeOrderRigWith(t *testing.T, options testServerOptions) mergeOrderRig {
	t.Helper()
	handler, database, deps := newTestServer(t, options)
	rig := mergeOrderRig{handler: handler, database: database, deps: deps}
	for _, project := range []string{"CORE", "SIDE"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
		if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/default-repository", map[string]any{
			"repo": mergeOrderRepo,
		}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("set %s's default repository: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	return rig
}

// enforcedCoverage is the observation of a window that enforces merge order on repo: a fresh,
// known read of its trunk's rules that require merge-window, bound to the App the window's
// active writer posts as.
func enforcedCoverage(repo string) mergewindow.RulesObservation {
	return mergewindow.RulesObservation{
		Repo: repo, Trunk: mergeOrderTrunk, Known: true, RequiredCheck: true,
		IntegrationID: mergeOrderWriterApp, WriterAppID: mergeOrderWriterApp,
		WriterRevision: "0123456789abcdef0123456789abcdef01234567", ObservedAt: time.Now(),
	}
}

func (rig mergeOrderRig) observe(t *testing.T, seen mergewindow.RulesObservation) {
	t.Helper()
	rig.rules.mu.Lock()
	defer rig.rules.mu.Unlock()
	rig.rules.observations[seen.Repo] = seen
}

func (rig mergeOrderRig) forget(t *testing.T, repo string) {
	t.Helper()
	rig.rules.mu.Lock()
	defer rig.rules.mu.Unlock()
	delete(rig.rules.observations, repo)
}

// mergeOrderIssue is the slice of an issue's read these tests check.
type mergeOrderIssue struct {
	Key         string   `json:"key"`
	BlockedBy   []string `json:"blocked_by"`
	MergeAfter  []string `json:"merge_after"`
	Blocks      []string `json:"blocks"`
	MergeBefore []string `json:"merge_before"`
	LastSeq     int      `json:"last_seq"`
}

func (rig mergeOrderRig) create(t *testing.T, project, title string, fields map[string]any) mergeOrderIssue {
	t.Helper()
	response := rig.send(t, http.MethodPost, "/api/v1/issues", mergeOrderBody(map[string]any{"project": project, "title": title, "force": true}, fields))
	if response.Code != http.StatusCreated {
		t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[mergeOrderIssue](t, response)
}

func (rig mergeOrderRig) patch(t *testing.T, key string, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.send(t, http.MethodPatch, "/api/v1/issues/"+key, fields)
}

func (rig mergeOrderRig) send(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, rig.handler, method, path, body, "alice")
}

func (rig mergeOrderRig) read(t *testing.T, key string) mergeOrderIssue {
	t.Helper()
	response := rig.send(t, http.MethodGet, "/api/v1/issues/"+key, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return decodeBody[mergeOrderIssue](t, response)
}

func mergeOrderBody(base, fields map[string]any) map[string]any {
	for name, value := range fields {
		base[name] = value
	}
	return base
}

func refusedWithCode(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
}

// both is the read's two relation lists, so a refusal can be shown to have changed neither.
func (issue mergeOrderIssue) both() string {
	return fmt.Sprintf("blocked_by=%v merge_after=%v", issue.BlockedBy, issue.MergeAfter)
}

// merge_after round-trips through every read that carries blocked_by - the create's and the
// PATCH's answers, the issue read, the listing, the children read and the events - sorted and
// without duplicates; the issue it names lists the dependent under merge_before, never under
// blocks; and a write of either list leaves the other as it stood.
func TestIssueMergeOrderRoundTrip(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderRig(t)
	rig.observe(t, enforcedCoverage(mergeOrderRepo))

	first := rig.create(t, "CORE", "First predecessor", nil)
	second := rig.create(t, "SIDE", "Second predecessor, of another project", nil)
	start := rig.create(t, "CORE", "A real prerequisite", nil)
	parent := rig.create(t, "CORE", "Parent", nil)
	dependent := rig.create(t, "CORE", "Dependent", map[string]any{
		"parent":      parent.Key,
		"merge_after": []string{second.Key, first.Key, second.Key},
	})
	want := []string{first.Key, second.Key}
	if !slices.Equal(dependent.MergeAfter, want) || len(dependent.BlockedBy) != 0 {
		t.Fatalf("created %s, want merge_after=%v and no blocked_by", dependent.both(), want)
	}
	if read := rig.read(t, dependent.Key); !slices.Equal(read.MergeAfter, want) || len(read.BlockedBy) != 0 {
		t.Fatalf("read %s, want merge_after=%v and no blocked_by", read.both(), want)
	}
	predecessor := rig.read(t, first.Key)
	if !slices.Equal(predecessor.MergeBefore, []string{dependent.Key}) || len(predecessor.Blocks) != 0 {
		t.Fatalf("the predecessor reads merge_before=%v blocks=%v, want merge_before=[%s] and no blocks", predecessor.MergeBefore, predecessor.Blocks, dependent.Key)
	}

	listed := rig.send(t, http.MethodGet, "/api/v1/issues?project=CORE", nil)
	if listed.Code != http.StatusOK {
		t.Fatalf("list: status=%d body=%s", listed.Code, listed.Body.String())
	}
	var row *mergeOrderIssue
	for _, each := range decodeBody[[]mergeOrderIssue](t, listed) {
		if each.Key == dependent.Key {
			row = &each
		}
	}
	if row == nil || !slices.Equal(row.MergeAfter, want) {
		t.Fatalf("listing row = %+v, want merge_after=%v", row, want)
	}

	children := rig.send(t, http.MethodGet, "/api/v1/issues/"+parent.Key, nil)
	var detail struct {
		Children []struct {
			Key        string   `json:"key"`
			Needs      []string `json:"needs"`
			MergeAfter []string `json:"merge_after"`
		} `json:"children"`
	}
	if err := json.Unmarshal(children.Body.Bytes(), &detail); err != nil || len(detail.Children) != 1 {
		t.Fatalf("parent read: %v %s", err, children.Body.String())
	}
	if child := detail.Children[0]; !slices.Equal(child.MergeAfter, want) || len(child.Needs) != 0 {
		t.Fatalf("child row = %+v, want merge_after=%v and no needs", child, want)
	}

	// A write of blocked_by alone keeps merge_after, and a write of merge_after alone keeps
	// blocked_by; [] clears only its own list.
	if response := rig.patch(t, dependent.Key, map[string]any{"blocked_by": []string{start.Key}}); response.Code != http.StatusOK {
		t.Fatalf("set blocked_by: status=%d body=%s", response.Code, response.Body.String())
	} else if got := decodeBody[mergeOrderIssue](t, response); !slices.Equal(got.MergeAfter, want) || !slices.Equal(got.BlockedBy, []string{start.Key}) {
		t.Fatalf("after a blocked_by write: %s", got.both())
	}
	if response := rig.patch(t, dependent.Key, map[string]any{"merge_after": []string{}}); response.Code != http.StatusOK {
		t.Fatalf("clear merge_after: status=%d body=%s", response.Code, response.Body.String())
	} else if got := decodeBody[mergeOrderIssue](t, response); len(got.MergeAfter) != 0 || !slices.Equal(got.BlockedBy, []string{start.Key}) {
		t.Fatalf("after clearing merge_after: %s, want blocked_by=[%s] alone", got.both(), start.Key)
	}
	if response := rig.patch(t, dependent.Key, map[string]any{"merge_after": []string{first.Key}, "blocked_by": []string{}}); response.Code != http.StatusOK {
		t.Fatalf("swap the lists: status=%d body=%s", response.Code, response.Body.String())
	} else if got := decodeBody[mergeOrderIssue](t, response); !slices.Equal(got.MergeAfter, []string{first.Key}) || len(got.BlockedBy) != 0 {
		t.Fatalf("after swapping: %s", got.both())
	}

	// The events carry the list, and a write of it names merge_after in the changed fields.
	events := rig.send(t, http.MethodGet, "/api/v1/issues/"+dependent.Key+"/events", nil)
	var log []struct {
		Type    string `json:"type"`
		Payload struct {
			MergeAfter []string `json:"merge_after"`
			Changed    []string `json:"changed"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(events.Body.Bytes(), &log); err != nil {
		t.Fatalf("decode events: %v %s", err, events.Body.String())
	}
	created, cleared := false, false
	for _, event := range log {
		switch {
		case event.Type == "issue.created":
			created = slices.Equal(event.Payload.MergeAfter, want) && slices.Contains(event.Payload.Changed, "merge_after")
		case event.Type == "issue.updated" && len(event.Payload.MergeAfter) == 0 && slices.Equal(event.Payload.Changed, []string{"merge_after"}):
			cleared = true
		}
	}
	if !created || !cleared {
		t.Fatalf("events = %s, want an issue.created carrying merge_after=%v and an issue.updated changing merge_after alone", events.Body.String(), want)
	}

	// The graph names the relation by its own kind.
	edges := rig.send(t, http.MethodGet, "/api/v1/references?from=dispatch://"+dependent.Key+"&kind=merge_after", nil)
	if edges.Code != http.StatusOK || !strings.Contains(edges.Body.String(), `"merge_after"`) || !strings.Contains(edges.Body.String(), first.Key) {
		t.Fatalf("merge_after links of %s: status=%d body=%s, want a merge_after edge to %s", dependent.Key, edges.Code, edges.Body.String(), first.Key)
	}
}

// merge_after takes at most 20 entries before duplicates are removed, as blocked_by does, and an
// issue cannot merge after itself.
func TestIssueMergeOrderInputLimits(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderRig(t)
	rig.observe(t, enforcedCoverage(mergeOrderRepo))
	predecessor := rig.create(t, "CORE", "Predecessor", nil)
	twenty := slices.Repeat([]string{predecessor.Key}, 20)
	atCap := rig.create(t, "CORE", "At the cap", map[string]any{"merge_after": twenty})
	if !slices.Equal(atCap.MergeAfter, []string{predecessor.Key}) {
		t.Fatalf("20 entries of one key = %v, want that key once", atCap.MergeAfter)
	}
	over := append(twenty, predecessor.Key)
	refusedWithCode(t, "a create of 21 entries", rig.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Over the cap", "merge_after": over, "force": true,
	}), http.StatusBadRequest, "MERGE_AFTER_INPUT")
	refusedWithCode(t, "a PATCH of 21 entries", rig.patch(t, atCap.Key, map[string]any{"merge_after": over}), http.StatusBadRequest, "MERGE_AFTER_INPUT")
	refusedWithCode(t, "an issue merging after itself", rig.patch(t, atCap.Key, map[string]any{"merge_after": []string{atCap.Key}}), http.StatusBadRequest, "MERGE_AFTER_INPUT")
	refusedWithCode(t, "a predecessor no issue holds", rig.patch(t, atCap.Key, map[string]any{"merge_after": []string{"CORE-999"}}), http.StatusBadRequest, "MERGE_AFTER_INPUT")
	if read := rig.read(t, atCap.Key); !slices.Equal(read.MergeAfter, []string{predecessor.Key}) {
		t.Fatalf("after the refusals %s, want merge_after=[%s]", read.both(), predecessor.Key)
	}
}

// The one wait graph: an issue's start waits for its parent's start and for each blocked_by
// target's completion; its merge waits for its own start, for each merge_after target's merge and
// for each child's completion; its completion waits for its merge. A merge order that closes a
// ring in that graph is refused, as a blocked_by or a parent that closes one is.
func TestMergeOrderRejectsAncestorAndChildWaitCycle(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderRig(t)
	rig.observe(t, enforcedCoverage(mergeOrderRepo))
	cycle := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		refusedWithCode(t, what, response, http.StatusConflict, "DEPENDENCY_CYCLE")
	}
	accepted := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusOK && response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s, want it accepted", what, response.Code, response.Body.String())
		}
	}

	grandparent := rig.create(t, "CORE", "Grandparent", nil)
	parent := rig.create(t, "CORE", "Parent", map[string]any{"parent": grandparent.Key})
	child := rig.create(t, "CORE", "Child", map[string]any{"parent": parent.Key})
	sibling := rig.create(t, "CORE", "Sibling", map[string]any{"parent": parent.Key})

	// A parent's merge waits for its children's completion, so a child that must merge after an
	// ancestor waits on itself.
	cycle("a child merging after its parent", rig.patch(t, child.Key, map[string]any{"merge_after": []string{parent.Key}}))
	cycle("a child merging after its grandparent", rig.patch(t, child.Key, map[string]any{"merge_after": []string{grandparent.Key}}))
	// Siblings may be ordered either way, and a parent may merge after its own child.
	accepted("a child merging after its sibling", rig.patch(t, child.Key, map[string]any{"merge_after": []string{sibling.Key}}))
	accepted("a parent merging after its child", rig.patch(t, parent.Key, map[string]any{"merge_after": []string{child.Key}}))
	cycle("two siblings merging after each other", rig.patch(t, sibling.Key, map[string]any{"merge_after": []string{child.Key}}))

	// C under P merges after S, and S cannot start until P is done: P's merge waits for C's
	// completion, C's merge for S's merge, S's start for P's completion. Refused whichever link
	// comes last, while each alone stands.
	outside := rig.create(t, "CORE", "Outside the tree", map[string]any{"blocked_by": []string{parent.Key}})
	cycle("a child merging after an issue that waits for its parent", rig.patch(t, sibling.Key, map[string]any{"merge_after": []string{outside.Key}}))
	other := rig.create(t, "CORE", "Ordered first", nil)
	accepted("a child merging after an issue outside the tree", rig.patch(t, sibling.Key, map[string]any{"merge_after": []string{other.Key}}))
	cycle("that issue then waiting for the parent to finish", rig.patch(t, other.Key, map[string]any{"blocked_by": []string{parent.Key}}))
	// The same shape with the two children of one parent: a child cannot start before its parent
	// is done, which the start rule refused before merge order existed.
	cycle("a child that waits for its own parent", rig.patch(t, sibling.Key, map[string]any{"blocked_by": []string{parent.Key}}))

	// A start prerequisite and a merge order between two issues may not point at each other.
	before := rig.create(t, "CORE", "Before", nil)
	after := rig.create(t, "CORE", "After", map[string]any{"blocked_by": []string{before.Key}})
	cycle("an issue merging after the issue that waits for its completion", rig.patch(t, before.Key, map[string]any{"merge_after": []string{after.Key}}))
	accepted("an issue merging after the issue it waits on", rig.patch(t, after.Key, map[string]any{"merge_after": []string{before.Key}}))

	// A reparent that puts a dependent under its own predecessor is refused; one that puts the
	// predecessor under the dependent is a parent waiting for its child, which stands.
	ordered := rig.create(t, "CORE", "Ordered", nil)
	predecessor := rig.create(t, "CORE", "Its predecessor", nil)
	accepted("a root merging after another root", rig.patch(t, ordered.Key, map[string]any{"merge_after": []string{predecessor.Key}}))
	cycle("moving the dependent under its predecessor", rig.patch(t, ordered.Key, map[string]any{"parent": predecessor.Key}))
	accepted("moving the predecessor under the dependent", rig.patch(t, predecessor.Key, map[string]any{"parent": ordered.Key}))

	// The start order of a parent and its children is untouched: a child created under a parent,
	// and a sibling that waits on a sibling, stand as before. A sibling cannot wait for the
	// completion of a sibling that merges after it, which would wait on itself.
	cycle("a sibling waiting for a sibling that merges after it", rig.patch(t, sibling.Key, map[string]any{"blocked_by": []string{child.Key}}))
	first := rig.create(t, "CORE", "First child", map[string]any{"parent": parent.Key})
	second := rig.create(t, "CORE", "Second child", map[string]any{"parent": parent.Key, "blocked_by": []string{first.Key}})
	accepted("a sibling merging after the sibling it waits on", rig.patch(t, second.Key, map[string]any{"merge_after": []string{first.Key}}))
	if read := rig.read(t, second.Key); !slices.Equal(read.BlockedBy, []string{first.Key}) || !slices.Equal(read.MergeAfter, []string{first.Key}) {
		t.Fatalf("the second child reads %s after the writes", read.both())
	}
}

// A nonempty merge order is written only where the dependent's repository has a merge window that
// enforces it: a repository DISPATCH_MERGE_WINDOW_REPOS names, whose rules observation
// (mergewindow.RulesSource, here a fixture of it) is a known read of the window's exact trunk, at
// most 15 minutes old, requiring merge-window bound to the App the window's active writer posts
// as. Anything less is refused 409 MERGE_ORDER_UNAVAILABLE naming the reason, changing neither
// list, and so is a move that takes a dependent with a live order to a repository without such a
// window.
func TestMergeOrderRequiresEnforcedWindow(t *testing.T) {
	t.Parallel()
	changed := func(change func(*mergewindow.RulesObservation)) func(rig mergeOrderRig, t *testing.T) {
		return func(rig mergeOrderRig, t *testing.T) {
			seen := enforcedCoverage(mergeOrderRepo)
			change(&seen)
			rig.observe(t, seen)
		}
	}
	for _, row := range []struct {
		name    string
		repos   []string
		unwired bool
		observe func(rig mergeOrderRig, t *testing.T)
		reason  string
	}{
		{name: "a repository the window does not name", repos: []string{"acme/other"}, observe: func(rig mergeOrderRig, t *testing.T) {
			rig.observe(t, enforcedCoverage(mergeOrderRepo))
		}, reason: "DISPATCH_MERGE_WINDOW_REPOS"},
		{name: "no source wired", unwired: true, reason: "(unread)"},
		{name: "no observation", observe: func(mergeOrderRig, *testing.T) {}, reason: "(unread)"},
		{name: "unread rules", observe: changed(func(seen *mergewindow.RulesObservation) { seen.Known, seen.Unread = false, "rules" }), reason: "(unread)"},
		{name: "a source error", observe: func(rig mergeOrderRig, t *testing.T) {
			rig.observe(t, enforcedCoverage(mergeOrderRepo))
			rig.rules.mu.Lock()
			rig.rules.fail = errors.New("the rules read failed")
			rig.rules.mu.Unlock()
		}, reason: "(unread)"},
		{name: "read for another trunk", observe: changed(func(seen *mergewindow.RulesObservation) { seen.Trunk = "refs/heads/release" }), reason: "(wrong_trunk)"},
		{name: "configured but not required", observe: changed(func(seen *mergewindow.RulesObservation) { seen.RequiredCheck = false }), reason: "(not_required)"},
		{name: "required check bound to another App", observe: changed(func(seen *mergewindow.RulesObservation) { seen.IntegrationID = 99 }), reason: "(wrong_app)"},
		{name: "required check bound to no App", observe: changed(func(seen *mergewindow.RulesObservation) { seen.IntegrationID = 0 }), reason: "(wrong_app)"},
		{name: "an empty writer revision", observe: changed(func(seen *mergewindow.RulesObservation) { seen.WriterRevision = "" }), reason: "(no_writer)"},
		{name: "older than 15 minutes", observe: changed(func(seen *mergewindow.RulesObservation) { seen.ObservedAt = time.Now().Add(-16 * time.Minute) }), reason: "(stale)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var rig mergeOrderRig
			if row.unwired {
				rig = newMergeOrderRigOn(t, nil, row.repos...)
			} else {
				rig = newMergeOrderRig(t, row.repos...)
				row.observe(rig, t)
			}
			predecessor := rig.create(t, "CORE", "Predecessor", nil)
			start := rig.create(t, "CORE", "Start prerequisite", nil)
			dependent := rig.create(t, "CORE", "Dependent", map[string]any{"blocked_by": []string{start.Key}})
			created := rig.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "CORE", "title": "Created ordered", "merge_after": []string{predecessor.Key}, "force": true,
			})
			refusedWithCode(t, "a create naming a merge order", created, http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
			if !strings.Contains(created.Body.String(), row.reason) {
				t.Fatalf("the refusal %s names no %s", created.Body.String(), row.reason)
			}
			// The refusal says what to write instead, so a caller tries no second merge_after
			// where the window does not enforce one (mergeOrderUnavailableRule).
			for _, rule := range []string{"Record the wait as blocked_by instead", "write no more merge_after"} {
				if !strings.Contains(created.Body.String(), rule) {
					t.Fatalf("the refusal %s does not say %q", created.Body.String(), rule)
				}
			}
			refusedWithCode(t, "a conversion", rig.patch(t, dependent.Key, map[string]any{
				"blocked_by": []string{}, "merge_after": []string{start.Key},
			}), http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
			if read := rig.read(t, dependent.Key); !slices.Equal(read.BlockedBy, []string{start.Key}) || len(read.MergeAfter) != 0 {
				t.Fatalf("after the refused conversion %s, want blocked_by=[%s] and no merge_after", read.both(), start.Key)
			}
			// Clearing an order the window cannot enforce is no order, and is always taken.
			if response := rig.patch(t, dependent.Key, map[string]any{"merge_after": []string{}}); response.Code != http.StatusOK {
				t.Fatalf("an empty merge order: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}

	// The control: the same rig with an enforcing window takes the conversion.
	t.Run("an enforcing window", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		start := rig.create(t, "CORE", "Start prerequisite", nil)
		dependent := rig.create(t, "CORE", "Dependent", map[string]any{"blocked_by": []string{start.Key}})
		response := rig.patch(t, dependent.Key, map[string]any{"blocked_by": []string{}, "merge_after": []string{start.Key}})
		if response.Code != http.StatusOK {
			t.Fatalf("a conversion under an enforcing window: status=%d body=%s", response.Code, response.Body.String())
		}
		if got := decodeBody[mergeOrderIssue](t, response); len(got.BlockedBy) != 0 || !slices.Equal(got.MergeAfter, []string{start.Key}) {
			t.Fatalf("after the conversion %s", got.both())
		}
	})

	// A move of a dependent with a live order to a repository whose window does not enforce it is
	// refused as the write of the order would be: a change of its own repository, a move under a
	// parent that names another repository, and a change of its project's default it inherits.
	t.Run("a move away from the enforcing window", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t, mergeOrderRepo, "acme/elsewhere")
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor := rig.create(t, "CORE", "Predecessor", nil)
		dependent := rig.create(t, "CORE", "Dependent", map[string]any{"merge_after": []string{predecessor.Key}})
		unordered := rig.create(t, "CORE", "Unordered", nil)
		elsewhere := rig.create(t, "CORE", "A parent elsewhere", map[string]any{"repo": "acme/elsewhere"})
		refusedWithCode(t, "a repository change", rig.patch(t, dependent.Key, map[string]any{"repo": "acme/elsewhere"}),
			http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
		refusedWithCode(t, "a move under a parent elsewhere", rig.patch(t, dependent.Key, map[string]any{"parent": elsewhere.Key}),
			http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
		refusedWithCode(t, "a move of its parent elsewhere", func() *httptest.ResponseRecorder {
			holder := rig.create(t, "CORE", "Its parent", nil)
			if response := rig.patch(t, dependent.Key, map[string]any{"parent": holder.Key}); response.Code != http.StatusOK {
				t.Fatalf("move the dependent under a parent: status=%d body=%s", response.Code, response.Body.String())
			}
			return rig.patch(t, holder.Key, map[string]any{"repo": "acme/elsewhere"})
		}(), http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
		refusedWithCode(t, "a change of the project's default", rig.send(t, http.MethodPut, "/api/v1/projects/CORE/default-repository", map[string]any{
			"repo": "acme/elsewhere",
		}), http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
		if response := rig.patch(t, unordered.Key, map[string]any{"repo": "acme/elsewhere"}); response.Code != http.StatusOK {
			t.Fatalf("moving an issue with no order: status=%d body=%s", response.Code, response.Body.String())
		}
		// Once the window's coverage is lost, the order stands as it was written, and a move
		// within the same repository needs no new observation.
		rig.forget(t, mergeOrderRepo)
		if read := rig.read(t, dependent.Key); !slices.Equal(read.MergeAfter, []string{predecessor.Key}) {
			t.Fatalf("after the refused moves %s, want merge_after=[%s]", read.both(), predecessor.Key)
		}
		if response := rig.patch(t, dependent.Key, map[string]any{"title": "Dependent, retitled"}); response.Code != http.StatusOK {
			t.Fatalf("a retitle of an ordered issue after coverage was lost: status=%d body=%s", response.Code, response.Body.String())
		}
	})

	// A closed issue merges nothing more, so a move that carries a closed holder of an order away
	// from the enforcing window is taken, and its links stand as they were; its order is judged
	// again when it reopens (TestMergeOrderDoesNotReturnToLifeOutsideTheWindow). While the holder
	// is open, the same move is refused.
	t.Run("a move above a closed holder", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t, mergeOrderRepo, "acme/elsewhere")
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor := rig.create(t, "CORE", "Predecessor", nil)
		parent := rig.create(t, "CORE", "An open parent", nil)
		holder := rig.create(t, "CORE", "A child holding an order", map[string]any{
			"parent": parent.Key, "merge_after": []string{predecessor.Key},
		})
		refusedWithCode(t, "a move of the parent above an open holder", rig.patch(t, parent.Key, map[string]any{"repo": "acme/elsewhere"}),
			http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
		closeIssue(t, rig.handler, holder.Key)
		if response := rig.patch(t, parent.Key, map[string]any{"repo": "acme/elsewhere"}); response.Code != http.StatusOK {
			t.Fatalf("a move of the open parent above a done holder: status=%d body=%s", response.Code, response.Body.String())
		}
		if read := rig.read(t, holder.Key); len(read.BlockedBy) != 0 || !slices.Equal(read.MergeAfter, []string{predecessor.Key}) {
			t.Fatalf("after the move the done holder has %s, want no blocked_by and merge_after=[%s]", read.both(), predecessor.Key)
		}
	})

	// The same for a change of the project's default that a closed holder inherits.
	t.Run("a change of the project's default under a closed holder", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t, mergeOrderRepo, "acme/elsewhere")
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor := rig.create(t, "SIDE", "Predecessor", nil)
		holder := rig.create(t, "SIDE", "An issue holding an order", map[string]any{"merge_after": []string{predecessor.Key}})
		change := map[string]any{"repo": "acme/elsewhere"}
		refusedWithCode(t, "a change of the default under an open holder", rig.send(t, http.MethodPut, "/api/v1/projects/SIDE/default-repository", change),
			http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
		closeIssue(t, rig.handler, holder.Key)
		if response := rig.send(t, http.MethodPut, "/api/v1/projects/SIDE/default-repository", change); response.Code != http.StatusOK {
			t.Fatalf("a change of the default under a done holder: status=%d body=%s", response.Code, response.Body.String())
		}
		if read := rig.read(t, holder.Key); len(read.BlockedBy) != 0 || !slices.Equal(read.MergeAfter, []string{predecessor.Key}) {
			t.Fatalf("after the change the done holder has %s, want no blocked_by and merge_after=[%s]", read.both(), predecessor.Key)
		}
	})
}

// A move may carry a closed holder of a merge order to a repository whose window does not enforce
// it, since a closed issue merges nothing more. The order must not come back to life there: once
// the holder is open again, by whatever write, it must not hold a merge order in a repository that
// DISPATCH_MERGE_WINDOW_REPOS does not name, where no window enforces the order and none reports
// it.
func TestMergeOrderDoesNotReturnToLifeOutsideTheWindow(t *testing.T) {
	t.Parallel()
	// liveOutside fails the test when key is open, resolves to acme/elsewhere and holds a merge
	// order.
	liveOutside := func(t *testing.T, rig mergeOrderRig, key, after string) {
		t.Helper()
		response := rig.send(t, http.MethodGet, "/api/v1/issues/"+key, nil)
		var read struct {
			ClosedAt     *string  `json:"closed_at"`
			ResolvedRepo *string  `json:"resolved_repo"`
			MergeAfter   []string `json:"merge_after"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
			t.Fatalf("decode %s: %v %s", key, err, response.Body.String())
		}
		if read.ClosedAt == nil && read.ResolvedRepo != nil && *read.ResolvedRepo == "acme/elsewhere" && len(read.MergeAfter) > 0 {
			t.Fatalf("after %s, %s is open in acme/elsewhere, which runs no merge window, and holds merge_after=%v", after, key, read.MergeAfter)
		}
	}
	reopen := func(rig mergeOrderRig, t *testing.T, key string) {
		t.Helper()
		rig.patch(t, key, map[string]any{"status": "todo"})
	}

	t.Run("a move of its parent, then a reopen", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor := rig.create(t, "CORE", "Predecessor", nil)
		parent := rig.create(t, "CORE", "An open parent", nil)
		holder := rig.create(t, "CORE", "A child holding an order", map[string]any{
			"parent": parent.Key, "merge_after": []string{predecessor.Key},
		})
		closeIssue(t, rig.handler, holder.Key)
		rig.patch(t, parent.Key, map[string]any{"repo": "acme/elsewhere"})
		reopen(rig, t, holder.Key)
		liveOutside(t, rig, holder.Key, "a close, a move of its parent to acme/elsewhere and a reopen")
	})

	t.Run("a change of the project's default, then a reopen", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor := rig.create(t, "SIDE", "Predecessor", nil)
		holder := rig.create(t, "SIDE", "An issue holding an order", map[string]any{"merge_after": []string{predecessor.Key}})
		closeIssue(t, rig.handler, holder.Key)
		rig.send(t, http.MethodPut, "/api/v1/projects/SIDE/default-repository", map[string]any{"repo": "acme/elsewhere"})
		reopen(rig, t, holder.Key)
		liveOutside(t, rig, holder.Key, "a close, a change of its project's default to acme/elsewhere and a reopen")
	})

	// The reopen is refused while the issue holds its order there, and a clear of the order, which
	// the closed issue takes alone or beside the reopen, lets it reopen. closedElsewhere closes a
	// holder of an order under an open parent and moves the parent to acme/elsewhere, which the
	// rig's window does not name, and answers the predecessor and the holder.
	closedElsewhere := func(t *testing.T, rig mergeOrderRig) (predecessor, holder mergeOrderIssue) {
		t.Helper()
		predecessor = rig.create(t, "CORE", "Predecessor", nil)
		parent := rig.create(t, "CORE", "An open parent", nil)
		holder = rig.create(t, "CORE", "A child holding an order", map[string]any{
			"parent": parent.Key, "merge_after": []string{predecessor.Key},
		})
		closeIssue(t, rig.handler, holder.Key)
		if response := rig.patch(t, parent.Key, map[string]any{"repo": "acme/elsewhere"}); response.Code != http.StatusOK {
			t.Fatalf("a move of the open parent above the done holder: status=%d body=%s", response.Code, response.Body.String())
		}
		return predecessor, holder
	}

	t.Run("a move of its parent, then a reopen, which is refused and changes nothing", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor, holder := closedElsewhere(t, rig)
		refused := rig.patch(t, holder.Key, map[string]any{"status": "todo"})
		refusedWithCode(t, "a reopen of the holder in acme/elsewhere", refused, http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
		// The refusal names the order and the write that clears it beside the status.
		for _, named := range []string{predecessor.Key, "merge_after: []"} {
			if !strings.Contains(refused.Body.String(), named) {
				t.Fatalf("the refusal %s does not name %q", refused.Body.String(), named)
			}
		}
		if read := rig.send(t, http.MethodGet, "/api/v1/issues/"+holder.Key, nil); !strings.Contains(read.Body.String(), `"status":"done"`) {
			t.Fatalf("after the refused reopen %s reads %s, want it still done", holder.Key, read.Body.String())
		}
		if read := rig.read(t, holder.Key); len(read.BlockedBy) != 0 || !slices.Equal(read.MergeAfter, []string{predecessor.Key}) {
			t.Fatalf("after the refused reopen %s has %s, want no blocked_by and merge_after=[%s]", holder.Key, read.both(), predecessor.Key)
		}
	})

	t.Run("a move of its parent, then a clear of the order alone, then a reopen", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		_, holder := closedElsewhere(t, rig)
		if response := rig.patch(t, holder.Key, map[string]any{"merge_after": []string{}}); response.Code != http.StatusOK {
			t.Fatalf("a clear of the done holder's order: status=%d body=%s", response.Code, response.Body.String())
		}
		if read := rig.send(t, http.MethodGet, "/api/v1/issues/"+holder.Key, nil); !strings.Contains(read.Body.String(), `"status":"done"`) {
			t.Fatalf("after the clear %s reads %s, want it still done", holder.Key, read.Body.String())
		}
		if read := rig.read(t, holder.Key); len(read.BlockedBy) != 0 || len(read.MergeAfter) != 0 {
			t.Fatalf("after the clear %s has %s, want neither list", holder.Key, read.both())
		}
		if response := rig.patch(t, holder.Key, map[string]any{"status": "todo"}); response.Code != http.StatusOK {
			t.Fatalf("a reopen of the holder whose order was cleared: status=%d body=%s", response.Code, response.Body.String())
		}
		liveOutside(t, rig, holder.Key, "a close, a move of its parent to acme/elsewhere, a clear of its order and a reopen")
	})

	t.Run("a move of its parent, then a reopen that clears the order", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		_, holder := closedElsewhere(t, rig)
		if response := rig.patch(t, holder.Key, map[string]any{"status": "todo", "merge_after": []string{}}); response.Code != http.StatusOK {
			t.Fatalf("a reopen that clears the order: status=%d body=%s", response.Code, response.Body.String())
		}
		if read := rig.send(t, http.MethodGet, "/api/v1/issues/"+holder.Key, nil); !strings.Contains(read.Body.String(), `"status":"todo"`) {
			t.Fatalf("after the reopen %s reads %s, want it open at todo", holder.Key, read.Body.String())
		}
		if read := rig.read(t, holder.Key); len(read.BlockedBy) != 0 || len(read.MergeAfter) != 0 {
			t.Fatalf("after the reopen %s has %s, want neither list", holder.Key, read.both())
		}
	})

	// The control: where the window enforces the order, the reopen is taken and keeps it.
	t.Run("a reopen where the window enforces the order, which keeps it", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor := rig.create(t, "CORE", "Predecessor", nil)
		holder := rig.create(t, "CORE", "An issue holding an order", map[string]any{"merge_after": []string{predecessor.Key}})
		closeIssue(t, rig.handler, holder.Key)
		if response := rig.patch(t, holder.Key, map[string]any{"status": "todo"}); response.Code != http.StatusOK {
			t.Fatalf("a reopen in %s, whose window enforces the order: status=%d body=%s", mergeOrderRepo, response.Code, response.Body.String())
		}
		if read := rig.send(t, http.MethodGet, "/api/v1/issues/"+holder.Key, nil); !strings.Contains(read.Body.String(), `"status":"todo"`) {
			t.Fatalf("after the reopen %s reads %s, want it open at todo", holder.Key, read.Body.String())
		}
		if read := rig.read(t, holder.Key); len(read.BlockedBy) != 0 || !slices.Equal(read.MergeAfter, []string{predecessor.Key}) {
			t.Fatalf("after the reopen %s has %s, want no blocked_by and merge_after=[%s]", holder.Key, read.both(), predecessor.Key)
		}
	})

	// A closed issue takes a clear of its order and no other write of it: a nonempty merge_after,
	// alone or beside the reopen, waits for a reopen, even where the window enforces it.
	t.Run("a nonempty merge order on the closed issue, which is refused", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor := rig.create(t, "CORE", "Predecessor", nil)
		other := rig.create(t, "CORE", "Another predecessor", nil)
		holder := rig.create(t, "CORE", "An issue holding an order", map[string]any{"merge_after": []string{predecessor.Key}})
		closeIssue(t, rig.handler, holder.Key)
		refusedWithCode(t, "a nonempty merge order on the closed issue", rig.patch(t, holder.Key, map[string]any{
			"merge_after": []string{other.Key},
		}), http.StatusConflict, "ISSUE_CLOSED")
		refusedWithCode(t, "a nonempty merge order beside the reopen", rig.patch(t, holder.Key, map[string]any{
			"status": "todo", "merge_after": []string{other.Key},
		}), http.StatusConflict, "ISSUE_CLOSED")
		if read := rig.send(t, http.MethodGet, "/api/v1/issues/"+holder.Key, nil); !strings.Contains(read.Body.String(), `"status":"done"`) {
			t.Fatalf("after the refusals %s reads %s, want it still done", holder.Key, read.Body.String())
		}
		if read := rig.read(t, holder.Key); len(read.BlockedBy) != 0 || !slices.Equal(read.MergeAfter, []string{predecessor.Key}) {
			t.Fatalf("after the refusals %s has %s, want no blocked_by and merge_after=[%s]", holder.Key, read.both(), predecessor.Key)
		}
	})

	// A reopen of a holder runs under the dependency lock every move takes, so a move and the
	// reopen cannot each judge the other's old state: while another transaction holds the lock,
	// the reopen waits, and it is judged once the lock is free.
	t.Run("a reopen of the closed holder, which waits for the dependency lock", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		_, holder := closedElsewhere(t, rig)
		gate, err := rig.database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer gate.Rollback(context.Background())
		if err := lockDeploymentIssueDependencies(context.Background(), gate); err != nil {
			t.Fatal(err)
		}
		// The reopen runs on a connection of its own, and the test goes on once that backend is
		// queued behind the held lock: a count of every backend queued behind it would also take
		// another session's wait.
		handler, pid := oneConnectionHandler(t, rig.deps)
		request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+holder.Key, map[string]any{"status": "todo"}, "alice")
		answers := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answers <- response
		}()
		if response, early := storetest.WaitForQueuedBehind(t, gate, pid, answers); early {
			t.Fatalf("the reopen was answered before it queued behind the dependency lock: status=%d body=%s", response.Code, response.Body.String())
		}
		if err := gate.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		refusedWithCode(t, "the reopen once the dependency lock is free", awaitResponse(t, answers), http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
	})

	// A reopen that read its issue open took no dependency lock, and cannot take it behind its
	// owner lock: an issue closed holding an order after that read is refused 409 ISSUE_CHANGED,
	// to be sent again, even where the window enforces the order.
	t.Run("a close after the reopen began, which refuses the reopen as a changed issue", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor := rig.create(t, "CORE", "Predecessor", nil)
		holder := rig.create(t, "CORE", "An issue holding an order", map[string]any{"merge_after": []string{predecessor.Key}})
		gate, err := rig.database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer gate.Rollback(context.Background())
		if err := lockPatchOwners(context.Background(), gate, holder.Key); err != nil {
			t.Fatal(err)
		}
		// The reopen's read before any lock must see the issue open, so the test closes it only
		// once the reopen's own backend is queued behind the owner lock, after that read: a count of
		// every backend queued behind the lock would also take another session's wait, and a close
		// before the read would make the reopen take the dependency lock.
		handler, pid := oneConnectionHandler(t, rig.deps)
		request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+holder.Key, map[string]any{"status": "todo"}, "alice")
		answers := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answers <- response
		}()
		if response, early := storetest.WaitForQueuedBehind(t, gate, pid, answers); early {
			t.Fatalf("the reopen was answered before it queued behind the owner lock: status=%d body=%s", response.Code, response.Body.String())
		}
		if _, err := gate.Exec(context.Background(), `update issues set status = 'done', closed_at = now() where key = $1`, holder.Key); err != nil {
			t.Fatalf("close %s under its owner lock: %v", holder.Key, err)
		}
		if err := gate.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		refusedWithCode(t, "the reopen of an issue closed after it began", awaitResponse(t, answers), http.StatusConflict, "ISSUE_CHANGED")
		if read := rig.send(t, http.MethodGet, "/api/v1/issues/"+holder.Key, nil); !strings.Contains(read.Body.String(), `"status":"done"`) {
			t.Fatalf("after the refused reopen %s reads %s, want it still done", holder.Key, read.Body.String())
		}
		if read := rig.read(t, holder.Key); !slices.Equal(read.MergeAfter, []string{predecessor.Key}) {
			t.Fatalf("after the refused reopen %s has %s, want merge_after=[%s]", holder.Key, read.both(), predecessor.Key)
		}
	})

	// Every write that can reopen a closed holder of an order, or move an open one, judges the
	// order before it writes any issue, so a refusal leaves every issue of the write as it stood,
	// and a status change's dry run is refused the same way. standing is an issue as standings
	// reads it: its status, its parent ("no parent" for none) and its merge order.
	standing := func(status, parent string, order ...string) string {
		return fmt.Sprintf("%s under %s with merge_after=%v", status, parent, order)
	}
	// standings reads each issue of keys as the issue read answers it, by key.
	standings := func(t *testing.T, rig mergeOrderRig, keys ...string) map[string]string {
		t.Helper()
		read := make(map[string]string, len(keys))
		for _, key := range keys {
			response := rig.send(t, http.MethodGet, "/api/v1/issues/"+key, nil)
			var issue struct {
				Status     string   `json:"status"`
				Parent     *string  `json:"parent"`
				MergeAfter []string `json:"merge_after"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &issue); response.Code != http.StatusOK || err != nil {
				t.Fatalf("read %s: status=%d %v body=%s", key, response.Code, err, response.Body.String())
			}
			read[key] = standing(issue.Status, fixParentName(issue.Parent), issue.MergeAfter...)
		}
		return read
	}
	// requireStandings fails t unless each issue of want stands as want holds it.
	requireStandings := func(t *testing.T, rig mergeOrderRig, after string, want map[string]string) {
		t.Helper()
		for key, wanted := range want {
			if got := standings(t, rig, key)[key]; got != wanted {
				t.Errorf("after %s, %s is %s, want %s", after, key, got, wanted)
			}
		}
	}
	// refusedOrder fails t unless response is a 409 MERGE_ORDER_UNAVAILABLE that names each of
	// named.
	refusedOrder := func(t *testing.T, what string, response *httptest.ResponseRecorder, named ...string) {
		t.Helper()
		refusedWithCode(t, what, response, http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
		for _, name := range named {
			if !strings.Contains(response.Body.String(), name) {
				t.Fatalf("%s: the refusal %s does not name %q", what, response.Body.String(), name)
			}
		}
	}
	// refusedBeforeAnyStep is refusedOrder for a status change, whose refusal lists no step that
	// committed before it.
	refusedBeforeAnyStep := func(t *testing.T, what string, response *httptest.ResponseRecorder, named ...string) {
		t.Helper()
		refusedOrder(t, what, response, named...)
		if !strings.Contains(response.Body.String(), `"changed":[]`) {
			t.Fatalf("%s: the refusal %s lists steps that committed before it, want changed []", what, response.Body.String())
		}
	}
	// reopenRefusal is what the refusal of holder's reopen names: the issue, its order and the
	// clear that answers the refusal.
	reopenRefusal := func(holder, predecessor mergeOrderIssue) []string {
		return []string{holder.Key + " cannot reopen", predecessor.Key, "merge_after: []"}
	}
	changeStatus := func(t *testing.T, rig mergeOrderRig, key string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.send(t, http.MethodPost, "/api/v1/issues/"+key+"/status-change", body)
	}
	// closedTreeElsewhere files in SIDE a parent holding no order and a child of it holding one,
	// closes the child and then the parent, and moves SIDE's default repository to acme/elsewhere,
	// which the rig's window does not name. It answers the predecessor, the parent and the child.
	closedTreeElsewhere := func(t *testing.T, rig mergeOrderRig) (predecessor, parent, child mergeOrderIssue) {
		t.Helper()
		predecessor = rig.create(t, "CORE", "Predecessor", nil)
		parent = rig.create(t, "SIDE", "A parent holding no order", nil)
		child = rig.create(t, "SIDE", "A child holding an order", map[string]any{
			"parent": parent.Key, "merge_after": []string{predecessor.Key},
		})
		closeIssue(t, rig.handler, child.Key)
		closeIssue(t, rig.handler, parent.Key)
		if response := rig.send(t, http.MethodPut, "/api/v1/projects/SIDE/default-repository", map[string]any{"repo": "acme/elsewhere"}); response.Code != http.StatusOK {
			t.Fatalf("a change of SIDE's default under the done parent and child: status=%d body=%s", response.Code, response.Body.String())
		}
		return predecessor, parent, child
	}

	t.Run("a move of its parent, then a reopen through the v2 PATCH, which is refused and changes nothing", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor, holder := closedElsewhere(t, rig)
		before := standings(t, rig, holder.Key)
		refusedOrder(t, "a v2 reopen of the holder in acme/elsewhere", rig.send(t, http.MethodPatch, "/api/v2/issues/"+holder.Key, map[string]any{
			"status": "todo",
		}), reopenRefusal(holder, predecessor)...)
		requireStandings(t, rig, "the refused v2 reopen", before)
	})

	t.Run("a move of its parent, then a status change with no option, which is refused, its dry run too, and changes nothing", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor, holder := closedElsewhere(t, rig)
		before := standings(t, rig, holder.Key)
		for _, dryRun := range []bool{true, false} {
			refusedBeforeAnyStep(t, fmt.Sprintf("a status change reopening the holder (dry_run %t)", dryRun), changeStatus(t, rig, holder.Key, map[string]any{
				"status": "todo", "dry_run": dryRun,
			}), reopenRefusal(holder, predecessor)...)
		}
		requireStandings(t, rig, "the refused status changes", before)
	})

	// The reopen of an ancestor with include_parent comes before the reopen of the issue the call
	// names, each in a write of its own, and the issue's order refuses the whole call.
	t.Run("a change of the project's default, then a status change with include_parent, which is refused, its dry run too, and changes nothing", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor, parent, child := closedTreeElsewhere(t, rig)
		before := standings(t, rig, parent.Key, child.Key)
		for _, dryRun := range []bool{true, false} {
			refusedBeforeAnyStep(t, fmt.Sprintf("a status change reopening the child and its parent (dry_run %t)", dryRun), changeStatus(t, rig, child.Key, map[string]any{
				"status": "in_progress", "include_parent": true, "dry_run": dryRun,
			}), reopenRefusal(child, predecessor)...)
		}
		requireStandings(t, rig, "the refused status changes", before)
	})

	t.Run("a change of the project's default, then the v2 status change with include_parent, which is refused and changes nothing", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor, parent, child := closedTreeElsewhere(t, rig)
		before := standings(t, rig, parent.Key, child.Key)
		refusedBeforeAnyStep(t, "a v2 status change reopening the child and its parent", rig.send(t, http.MethodPatch, "/api/v2/issues/"+child.Key, map[string]any{
			"status": "in_progress", "include_parent": true,
		}), reopenRefusal(child, predecessor)...)
		requireStandings(t, rig, "the refused v2 status change", before)
	})

	// The refusal's remedy for a status change: a write of its own that clears the order, then the
	// same call again, which reopens the parent and the child.
	t.Run("a change of the project's default, then a clear of the order, then a status change with include_parent", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		_, parent, child := closedTreeElsewhere(t, rig)
		if response := rig.patch(t, child.Key, map[string]any{"merge_after": []string{}}); response.Code != http.StatusOK {
			t.Fatalf("a clear of the done child's order: status=%d body=%s", response.Code, response.Body.String())
		}
		if response := changeStatus(t, rig, child.Key, map[string]any{"status": "in_progress", "include_parent": true}); response.Code != http.StatusOK {
			t.Fatalf("a status change reopening the child whose order was cleared, and its parent: status=%d body=%s", response.Code, response.Body.String())
		}
		requireStandings(t, rig, "the clear and the status change", map[string]string{
			parent.Key: standing("in_progress", "no parent"),
			child.Key:  standing("in_progress", parent.Key),
		})
		liveOutside(t, rig, child.Key, "a close, a change of its project's default to acme/elsewhere, a clear of its order and a status change")
	})

	// include_children out of work moves the open issues under the issue the call names before
	// the issue itself, so the named issue's reopen refuses the moves before it too.
	t.Run("a move of its parent, then a status change with include_children, which is refused, its dry run too, and changes nothing", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor := rig.create(t, "CORE", "Predecessor", nil)
		parent := rig.create(t, "CORE", "An open parent", nil)
		holder := rig.create(t, "CORE", "A child holding an order", map[string]any{
			"parent": parent.Key, "merge_after": []string{predecessor.Key},
		})
		running := rig.create(t, "CORE", "An open child of the holder", map[string]any{"parent": holder.Key})
		if response := rig.patch(t, running.Key, map[string]any{"status": "in_progress"}); response.Code != http.StatusOK {
			t.Fatalf("start the holder's child: status=%d body=%s", response.Code, response.Body.String())
		}
		closeIssue(t, rig.handler, holder.Key)
		if response := rig.patch(t, parent.Key, map[string]any{"repo": "acme/elsewhere"}); response.Code != http.StatusOK {
			t.Fatalf("a move of the open parent above the done holder: status=%d body=%s", response.Code, response.Body.String())
		}
		before := standings(t, rig, holder.Key, running.Key)
		for _, dryRun := range []bool{true, false} {
			refusedBeforeAnyStep(t, fmt.Sprintf("a status change reopening the holder and moving its child (dry_run %t)", dryRun), changeStatus(t, rig, holder.Key, map[string]any{
				"status": "backlog", "include_children": true, "dry_run": dryRun,
			}), reopenRefusal(holder, predecessor)...)
		}
		requireStandings(t, rig, "the refused status changes", before)
	})

	// include_children moves no done issue, so a done child's order, which no window enforces any
	// more, refuses nothing, and the child stays done with it.
	t.Run("a move of the issue above a done holder, then a status change of that issue into work with include_children", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		predecessor := rig.create(t, "CORE", "Predecessor", nil)
		parent := rig.create(t, "CORE", "An open parent", nil)
		holder := rig.create(t, "CORE", "A child holding an order", map[string]any{
			"parent": parent.Key, "merge_after": []string{predecessor.Key},
		})
		closeIssue(t, rig.handler, holder.Key)
		if response := rig.patch(t, parent.Key, map[string]any{"repo": "acme/elsewhere"}); response.Code != http.StatusOK {
			t.Fatalf("a move of the open parent above the done holder: status=%d body=%s", response.Code, response.Body.String())
		}
		for _, dryRun := range []bool{true, false} {
			response := changeStatus(t, rig, parent.Key, map[string]any{
				"status": "in_progress", "include_children": true, "dry_run": dryRun,
			})
			var answer struct {
				Changed []struct {
					Key string `json:"key"`
				} `json:"changed"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); response.Code != http.StatusOK || err != nil {
				t.Fatalf("a status change of the parent into work with include_children (dry_run %t): status=%d %v body=%s, want 200",
					dryRun, response.Code, err, response.Body.String())
			}
			for _, entry := range answer.Changed {
				if entry.Key != parent.Key {
					t.Fatalf("a status change of the parent into work with include_children (dry_run %t) changed %s, want only %s: %s",
						dryRun, entry.Key, parent.Key, response.Body.String())
				}
			}
		}
		requireStandings(t, rig, "the status change into work", map[string]string{
			parent.Key: standing("in_progress", "no parent"),
			holder.Key: standing("done", parent.Key, predecessor.Key),
		})
	})

	// unlink_children makes each open child a root, and a child that took its repository from the
	// issue the call names takes its project's default then. One unlinked child's order refuses
	// the whole call, the unlinks before it included.
	t.Run("a status change with unlink_children that carries a holder out of the window, which is refused, its dry run too, and changes nothing", func(t *testing.T) {
		t.Parallel()
		rig := newMergeOrderRig(t, mergeOrderRepo, "acme/elsewhere")
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		if response := rig.send(t, http.MethodPut, "/api/v1/projects/SIDE/default-repository", map[string]any{"repo": "acme/elsewhere"}); response.Code != http.StatusOK {
			t.Fatalf("a change of SIDE's default: status=%d body=%s", response.Code, response.Body.String())
		}
		predecessor := rig.create(t, "CORE", "Predecessor", nil)
		named := rig.create(t, "SIDE", "A parent in the window's repository", map[string]any{"repo": mergeOrderRepo})
		plain := rig.create(t, "SIDE", "A child holding no order", map[string]any{"parent": named.Key})
		ordered := rig.create(t, "SIDE", "A child holding an order", map[string]any{
			"parent": named.Key, "merge_after": []string{predecessor.Key},
		})
		before := standings(t, rig, named.Key, plain.Key, ordered.Key)
		for _, dryRun := range []bool{true, false} {
			refusedBeforeAnyStep(t, fmt.Sprintf("a close of the parent unlinking its children (dry_run %t)", dryRun), changeStatus(t, rig, named.Key, map[string]any{
				"status": "done", "unlink_children": true, "dry_run": dryRun,
			}), ordered.Key+" cannot hold a merge order", "acme/elsewhere")
		}
		requireStandings(t, rig, "the refused status changes", before)
		requireStandings(t, rig, "the refused status changes", map[string]string{
			named.Key:   standing("triage", "no parent"),
			plain.Key:   standing("triage", named.Key),
			ordered.Key: standing("triage", named.Key, predecessor.Key),
		})
	})

	// R25's fix unlinks each open issue from its done parent, at boot, each in a write of its own.
	// One unlink's order refuses the whole fix before its first write: it writes no step and no
	// record, and its earlier unlink, of a pair whose child holds no order, stands as it was.
	t.Run("the parent status fix whose unlink carries a holder out of the window, which is refused and changes nothing", func(t *testing.T) {
		t.Parallel()
		repos := []string{mergeOrderRepo, "acme/elsewhere"}
		rig := newMergeOrderRig(t, repos...)
		rig.observe(t, enforcedCoverage(mergeOrderRepo))
		if response := rig.send(t, http.MethodPut, "/api/v1/projects/SIDE/default-repository", map[string]any{"repo": "acme/elsewhere"}); response.Code != http.StatusOK {
			t.Fatalf("a change of SIDE's default: status=%d body=%s", response.Code, response.Body.String())
		}
		predecessor := rig.create(t, "CORE", "Predecessor", nil)
		// The fix's unlinks run in key order, so this pair's comes first.
		first := rig.create(t, "SIDE", "A done parent of an open child holding no order", nil)
		plain := rig.create(t, "SIDE", "An open child holding no order", map[string]any{"parent": first.Key})
		parent := rig.create(t, "SIDE", "A done parent in the window's repository", map[string]any{"repo": mergeOrderRepo})
		ordered := rig.create(t, "SIDE", "An open child holding an order", map[string]any{
			"parent": parent.Key, "merge_after": []string{predecessor.Key},
		})
		closeIssue(t, rig.handler, first.Key)
		closeIssue(t, rig.handler, parent.Key)
		before := standings(t, rig, first.Key, plain.Key, parent.Key, ordered.Key)
		// A second process's boot on the rig's database, with the rig's merge window.
		_, _, deps := newTestServer(t, testServerOptions{
			store: rig.database, mergeWindowRepos: repos, mergeWindowRules: rig.rules, mergeWindowTrunks: rig.rules,
		})
		_, err := RunParentStatusFixAtBoot(t.Context(), deps, storetest.Leases(t, rig.database.Pool), true)
		var refusal *apiError
		if !errors.As(err, &refusal) || refusal.code != apicode.MergeOrderUnavailable || !strings.Contains(err.Error(), ordered.Key+" cannot hold a merge order") {
			t.Fatalf("the fix answered %v, want the refusal MERGE_ORDER_UNAVAILABLE of %s's order", err, ordered.Key)
		}
		requireStandings(t, rig, "the refused fix", before)
		if recorded, err := parentStatusFixRecorded(context.Background(), rig.database.Pool); err != nil || recorded {
			t.Fatalf("after the refused fix the record of the fix exists=%t (%v), want none", recorded, err)
		}
	})
}

// A create refused for its merge order makes no issue, so its refusal names no issue key: the key
// the create would have taken goes to the project's next issue, and a caller that follows the
// refusal's rule there ("Record the wait as blocked_by instead") on the key it names writes the
// wait onto that other issue.
func TestMergeOrderCreateRefusalNamesNoIssueItDidNotMake(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderRigOn(t, nil)
	predecessor := rig.create(t, "CORE", "Predecessor", nil)
	refused := rig.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Created ordered", "merge_after": []string{predecessor.Key}, "force": true,
	})
	refusedWithCode(t, "a create naming a merge order", refused, http.StatusConflict, "MERGE_ORDER_UNAVAILABLE")
	next := rig.create(t, "CORE", "The project's next issue", nil)
	if strings.Contains(refused.Body.String(), next.Key+" ") {
		t.Fatalf("the refusal %s names %s, which the refused create did not make: the project's next issue holds that key", refused.Body.String(), next.Key)
	}
}

// A create refused for a wait cycle makes no issue either, so that refusal names no key the create
// would have taken. A new issue C under P that merges after S, where S cannot start until P is
// done, would wait on itself: P's merge waits for C's completion, C's merge for S's merge, and S's
// start for P's completion.
func TestMergeOrderCreateCycleRefusalNamesNoIssueItDidNotMake(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderRig(t)
	rig.observe(t, enforcedCoverage(mergeOrderRepo))
	parent := rig.create(t, "CORE", "Parent", nil)
	waiting := rig.create(t, "CORE", "Waits for the parent to finish", map[string]any{"blocked_by": []string{parent.Key}})
	refused := rig.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Child ordered after it", "parent": parent.Key, "merge_after": []string{waiting.Key}, "force": true,
	})
	refusedWithCode(t, "a create whose merge order closes a wait cycle", refused, http.StatusConflict, "DEPENDENCY_CYCLE")
	next := rig.create(t, "CORE", "The project's next issue", nil)
	if strings.Contains(refused.Body.String(), next.Key+" ") {
		t.Fatalf("the refusal %s names %s, which the refused create did not make: the project's next issue holds that key", refused.Body.String(), next.Key)
	}
}

// A PATCH carrying a stale expected_sequence is refused whole: a conversion of one list into the
// other through it changes neither.
func TestMergeOrderConversionIsFencedBySequence(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderRig(t)
	rig.observe(t, enforcedCoverage(mergeOrderRepo))
	start := rig.create(t, "CORE", "Start prerequisite", nil)
	dependent := rig.create(t, "CORE", "Dependent", map[string]any{"blocked_by": []string{start.Key}})
	read := rig.read(t, dependent.Key)
	if response := rig.patch(t, dependent.Key, map[string]any{"title": "Dependent, retitled"}); response.Code != http.StatusOK {
		t.Fatalf("a concurrent edit: status=%d body=%s", response.Code, response.Body.String())
	}
	refusedWithCode(t, "a conversion at the sequence read before the edit", rig.patch(t, dependent.Key, map[string]any{
		"blocked_by": []string{}, "merge_after": []string{start.Key}, "expected_sequence": read.LastSeq,
	}), http.StatusConflict, "ISSUE_CHANGED")
	if after := rig.read(t, dependent.Key); !slices.Equal(after.BlockedBy, []string{start.Key}) || len(after.MergeAfter) != 0 {
		t.Fatalf("after the stale conversion %s, want it as it stood", after.both())
	}
	current := rig.read(t, dependent.Key)
	if response := rig.patch(t, dependent.Key, map[string]any{
		"blocked_by": []string{}, "merge_after": []string{start.Key}, "expected_sequence": current.LastSeq,
	}); response.Code != http.StatusOK {
		t.Fatalf("a conversion at the current sequence: status=%d body=%s", response.Code, response.Body.String())
	}
}

// The status-change form of PATCH /api/v2/issues/{key} writes status and parent moves alone, so a
// merge order sent with it is refused rather than dropped.
func TestV2StatusChangeRejectsMergeOrder(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderRig(t)
	rig.observe(t, enforcedCoverage(mergeOrderRepo))
	predecessor := rig.create(t, "CORE", "Predecessor", nil)
	dependent := rig.create(t, "CORE", "Dependent", nil)
	refusedWithCode(t, "a status change carrying merge_after", rig.send(t, http.MethodPatch, "/api/v2/issues/"+dependent.Key, map[string]any{
		"status": "todo", "include_children": true, "merge_after": []string{predecessor.Key},
	}), http.StatusBadRequest, "STATUS_CHANGE_INPUT")
	if read := rig.read(t, dependent.Key); len(read.MergeAfter) != 0 {
		t.Fatalf("after the refusal %s, want no merge_after", read.both())
	}
}

// An issue whose merge order names a predecessor is a backlink of it, labelled by its own kind,
// and the merge order of an issue at a past cut is the one it held then.
func TestMergeOrderReferencesAndHistory(t *testing.T) {
	t.Parallel()
	rules := &mergeOrderRules{observations: map[string]mergewindow.RulesObservation{}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, mergeWindowRepos: []string{mergeOrderRepo}, mergeWindowRules: rules, mergeWindowTrunks: rules,
	})
	rig := mergeOrderRig{handler: handler, database: database, rules: rules}
	settle := func() {
		t.Helper()
		asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		awaitBackgroundWrites(t, served)
		safeHorizon(t, served)
	}
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "CORE", "name": "Core"}, "alice")
	asOfWrite(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-repository", map[string]any{"repo": mergeOrderRepo}, "alice")
	rig.observe(t, enforcedCoverage(mergeOrderRepo))
	predecessor := rig.create(t, "CORE", "Predecessor", nil)
	dependent := rig.create(t, "CORE", "Dependent", map[string]any{"merge_after": []string{predecessor.Key}})

	backlinks := rig.send(t, http.MethodGet, "/api/v1/references?to=dispatch://"+predecessor.Key+"&kind=merge_after", nil)
	if backlinks.Code != http.StatusOK || !strings.Contains(backlinks.Body.String(), dependent.Key) {
		t.Fatalf("merge_after backlinks of %s: status=%d body=%s, want %s", predecessor.Key, backlinks.Code, backlinks.Body.String(), dependent.Key)
	}
	if blocked := rig.send(t, http.MethodGet, "/api/v1/references?to=dispatch://"+predecessor.Key+"&kind=blocked_by", nil); strings.Contains(blocked.Body.String(), dependent.Key) {
		t.Fatalf("blocked_by backlinks of %s name %s: %s", predecessor.Key, dependent.Key, blocked.Body.String())
	}
	var counted int
	if err := json.Unmarshal(rig.send(t, http.MethodGet, "/api/v2/issues/"+predecessor.Key+"?include=referenced_by_count", nil).Body.Bytes(), &struct {
		Count *int `json:"referenced_by_count"`
	}{Count: &counted}); err != nil || counted < 1 {
		t.Fatalf("referenced_by_count of %s = %d (%v), want the merge order counted", predecessor.Key, counted, err)
	}

	settle()
	cut := databaseCut(t, database)
	time.Sleep(5 * time.Millisecond)
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+dependent.Key, map[string]any{"merge_after": []string{}}, "alice")
	settle()
	if present := rig.read(t, dependent.Key); len(present.MergeAfter) != 0 {
		t.Fatalf("%s reads %s now, want no merge_after, so the read at the cut proves nothing", dependent.Key, present.both())
	}
	read, _ := readAsAlice[mergeOrderIssue](t, handler, withAsOf(t, "/api/v1/issues/"+dependent.Key, cut))
	if !slices.Equal(read.MergeAfter, []string{predecessor.Key}) || len(read.BlockedBy) != 0 {
		t.Errorf("%s read at the cut = %s, want merge_after=[%s] alone", dependent.Key, read.both(), predecessor.Key)
	}
	before, _ := readAsAlice[mergeOrderIssue](t, handler, withAsOf(t, "/api/v1/issues/"+predecessor.Key, cut))
	if !slices.Equal(before.MergeBefore, []string{dependent.Key}) || len(before.Blocks) != 0 {
		t.Errorf("%s read at the cut lists merge_before=%v blocks=%v, want merge_before=[%s] alone", predecessor.Key, before.MergeBefore, before.Blocks, dependent.Key)
	}
}

// A link's created_at is its generation: a write that names a link the issue already holds keeps
// the row and its time, and only a removal and a later re-add renews it. The merge window's
// attention outbox keys a notice on that generation (merge_order_attention.relation_created_at), so
// a write that sends the same list again must not make an order look new.
func TestIssueLinkGenerationSurvivesARewrite(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderRig(t)
	rig.observe(t, enforcedCoverage(mergeOrderRepo))
	first := rig.create(t, "CORE", "First", nil)
	second := rig.create(t, "CORE", "Second", nil)
	dependent := rig.create(t, "CORE", "Dependent", map[string]any{
		"merge_after": []string{first.Key}, "blocked_by": []string{second.Key},
	})
	generation := func(kind, target string) time.Time {
		t.Helper()
		var at time.Time
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select created_at from issue_links where issue_key = $1 and kind = $2 and target_key = $3
		`, dependent.Key, kind, target).Scan(&at); err != nil {
			t.Fatalf("read the %s link to %s: %v", kind, target, err)
		}
		return at
	}
	order, start := generation("merge_after", first.Key), generation("blocked_by", second.Key)
	time.Sleep(5 * time.Millisecond)
	if response := rig.patch(t, dependent.Key, map[string]any{
		"merge_after": []string{first.Key, second.Key}, "blocked_by": []string{second.Key},
	}); response.Code != http.StatusOK {
		t.Fatalf("rewrite the lists: status=%d body=%s", response.Code, response.Body.String())
	}
	if again := generation("merge_after", first.Key); !again.Equal(order) {
		t.Fatalf("the merge_after link to %s was renewed by a write that kept it: %s, then %s", first.Key, order, again)
	}
	if again := generation("blocked_by", second.Key); !again.Equal(start) {
		t.Fatalf("the blocked_by link to %s was renewed by a write that kept it: %s, then %s", second.Key, start, again)
	}
	for _, lists := range []map[string]any{{"merge_after": []string{second.Key}}, {"merge_after": []string{first.Key, second.Key}}} {
		if response := rig.patch(t, dependent.Key, lists); response.Code != http.StatusOK {
			t.Fatalf("write %v: status=%d body=%s", lists, response.Code, response.Body.String())
		}
	}
	if renewed := generation("merge_after", first.Key); !renewed.After(order) {
		t.Fatalf("the merge_after link to %s kept %s across a removal and a re-add, want a later time", first.Key, renewed)
	}
}
