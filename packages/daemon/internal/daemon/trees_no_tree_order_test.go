package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// pullView is pull request number of the rig's repository as GitHub shows it once a message has
// happened: open or closed, its head and base, its updated_at, and whether its head merges into
// its base (clean) or conflicts with it (dirty).
type pullView struct {
	state   string
	head    string
	base    string
	updated time.Time
	clean   bool
}

// noTreeMessage is one message of a c-no-tree-order pair: its webhook, which the test publishes,
// the fact the consumer decodes from it, under the event id the consumer marks it by, and GitHub's
// pull request once it happened.
type noTreeMessage struct {
	name    string
	publish func(r *treesRig) string
	id      string
	fact    intake.Fact
	// is matches the fact the consumer delivers from the webhook.
	is   func(intake.Fact) bool
	view pullView
}

// noTreeGitHub is GitHub's REST and GraphQL API for the rig's repository as the daemon's reads of
// one pull request ask it. It answers each read with the pull request as the messages the daemon
// has applied before that read describe it, the last of them in stream order, and with no pull
// request before any of them is applied: so a read restores no message the daemon dropped. It
// counts the requests it served and the ones it is serving, which the settling wait reads.
type noTreeGitHub struct {
	t        *testing.T
	r        *treesRig
	number   int
	branch   string
	url      string
	mu       sync.Mutex
	stream   []noTreeMessage
	served   int
	inFlight int
	paths    []string
}

func newNoTreeGitHub(t *testing.T, number int, branch string) *noTreeGitHub {
	g := &noTreeGitHub{t: t, number: number, branch: branch}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.handle})
	return g
}

// view is the pull request as the messages applied now describe it, false where none is.
func (g *noTreeGitHub) view() (pullView, bool) {
	g.mu.Lock()
	stream, r := g.stream, g.r
	g.mu.Unlock()
	var last *pullView
	for i := range stream {
		if r != nil && r.applied("github", stream[i].id) {
			last = &stream[i].view
		}
	}
	if last == nil {
		return pullView{}, false
	}
	return *last, true
}

func (g *noTreeGitHub) handle(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.inFlight++
	g.paths = append(g.paths, r.Method+" "+r.URL.Path)
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.inFlight--
		g.served++
		g.mu.Unlock()
	}()
	pull := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, g.number)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == pull:
		view, ok := g.view()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		_, _ = io.WriteString(w, g.restPull(view))
	case r.Method == http.MethodGet && r.URL.Path == "/repos/"+liveRepo+"/pulls":
		// GitHub lists the pull requests in the state the query names, open where it names none.
		state := r.URL.Query().Get("state")
		if state == "" {
			state = "open"
		}
		view, ok := g.view()
		if !ok || (state != "all" && state != view.state) {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		_, _ = io.WriteString(w, "["+g.restPull(view)+"]")
	case r.Method == http.MethodGet && (r.URL.Path == pull+"/reviews" || r.URL.Path == "/repos/"+liveRepo+"/activity" ||
		strings.HasPrefix(r.URL.Path, "/repos/"+liveRepo+"/rules/branches/")):
		_, _ = io.WriteString(w, `[]`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/"+liveRepo+"/branches/"):
		_, _ = io.WriteString(w, `{"name":"`+strings.TrimPrefix(r.URL.Path, "/repos/"+liveRepo+"/branches/")+`","protected":false}`)
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		asked := readBatchRequestOf(g.t, r)
		view, ok := g.view()
		if !ok {
			_, _ = io.WriteString(w, batchAnswer(g.t, asked))
			return
		}
		_, _ = io.WriteString(w, batchAnswer(g.t, asked, g.graphPull(view)))
	case r.Method == http.MethodGet && r.URL.Path == "/repos/"+liveRepo:
		_, _ = io.WriteString(w, `{"full_name":"`+liveRepo+`","default_branch":"main"}`)
	default:
		if answerRoleFileRead(w, r) {
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

// restPull is view as GET /pulls/{number} answers it.
func (g *noTreeGitHub) restPull(view pullView) string {
	closedAt := "null"
	if view.state == "closed" {
		closedAt = `"` + view.updated.UTC().Format(time.RFC3339) + `"`
	}
	mergeable, state := "true", "clean"
	if !view.clean {
		mergeable, state = "false", "dirty"
	}
	return fmt.Sprintf(`{"number":%d,"state":%q,"merged":false,"html_url":"https://github.com/%s/pull/%d","body":"",`+
		`"base":{"ref":%q,"sha":"base-tip","repo":{"full_name":%q}},"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},`+
		`"updated_at":%q,"closed_at":%s,"mergeable":%s,"mergeable_state":%q}`,
		g.number, view.state, liveRepo, g.number, view.base, liveRepo, g.branch, view.head, liveRepo,
		view.updated.UTC().Format(time.RFC3339), closedAt, mergeable, state)
}

// graphPull is view as a base's batch query answers it.
func (g *noTreeGitHub) graphPull(view pullView) map[string]any {
	mergeable, state := "MERGEABLE", "CLEAN"
	if !view.clean {
		mergeable, state = "CONFLICTING", "DIRTY"
	}
	return map[string]any{"number": g.number, "state": strings.ToUpper(view.state), "headRefOid": view.head, "headRefName": g.branch,
		"baseRefName": view.base, "baseRefOid": "base-tip", "mergeable": mergeable, "mergeStateStatus": state,
		"reviewRequests": map[string]any{"totalCount": 0}, "commits": rollupOf(view.head, "SUCCESS")}
}

// readBatchRequestOf is the numbers a base's batch query asks for, as readBatchRequest reads them,
// without that helper's checks of the token and the repository.
func readBatchRequestOf(t *testing.T, r *http.Request) []int {
	var request batchRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Errorf("decode the GraphQL request: %v", err)
		return nil
	}
	var numbers []int
	for _, match := range askedAlias.FindAllStringSubmatch(request.Query, -1) {
		var number int
		_, _ = fmt.Sscan(match[2], &number)
		numbers = append(numbers, number)
	}
	return numbers
}

// counts is the requests served and in flight.
func (g *noTreeGitHub) counts() (int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.served, g.inFlight
}

// settle waits until the daemon has applied every read the facts asked for: no read is in flight
// and, over a quiet window, the stand-in served no request and no fact committed (processed_events).
// A read the facts asked for is dispatched within milliseconds of their commit, so a read still to
// come would break the window.
func (g *noTreeGitHub) settle(r *treesRig, what string) {
	r.t.Helper()
	const quiet = 750 * time.Millisecond
	deadline := time.Now().Add(treesWait)
	snapshot := func() string {
		served, inFlight := g.counts()
		var marks int
		if err := r.pool.QueryRow(context.Background(), `select count(*) from processed_events`).Scan(&marks); err != nil {
			r.t.Fatalf("count the applied facts: %v", err)
		}
		return fmt.Sprintf("served %d, in flight %d, marks %d", served, inFlight, marks)
	}
	last, since := snapshot(), time.Now()
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		now := snapshot()
		if now != last {
			last, since = now, time.Now()
			continue
		}
		if _, inFlight := g.counts(); inFlight == 0 && time.Since(since) >= quiet {
			return
		}
	}
	r.t.Fatalf("%s: the daemon's reads did not settle within %s (%s)", what, treesWait, last)
}

// noTreeRecord is the final record c-no-tree-order compares: the pull request's row (its head,
// base, state, base move and merge state) and the merge-forward ask of its issue. A conflict's
// merge forward is asked by a second read conflictConfirmWait (a minute) after the first
// conflicting read (workflow's mergeability), so the record also holds that first read, which the
// row keeps (conflict_read), and the second read queued for the issue (record.ConflictConfirm),
// beside the ask the row holds once one was made. A dequeue changes none of the row: what it writes
// is the issue's merge-queue read and, once that read finds no merge, the merger's message
// (record.MergeQueueRead, MergeQueueRemoval), so the record holds those outbox rows of the issue
// too, or the run that loses a dequeue would read as equal.
func (r *treesRig) noTreeRecord(number int) string {
	r.t.Helper()
	var record string
	if err := r.pool.QueryRow(context.Background(), `select coalesce((select format('head %s, base %s, %s, base moved %s, merge state %s, '
		|| 'conflict read %s, second reads queued %s, merge forward %s, merge queue rows [%s]',
		p.head_sha, p.base, p.state, coalesce(p.base_moved, ''), coalesce(p.merge_state::text, ''),
		coalesce(p.conflict_read->>'head', '') || ' on ' || coalesce(p.conflict_read->>'base', ''),
		(select count(*) from outbox o where o.issue = p.issue and o.kind = 'conflict_confirm'),
		coalesce(p.merge_forward->>'head', '') || ' to ' || coalesce(p.merge_forward->>'role', ''),
		(select coalesce(string_agg(o.kind, ',' order by o.id), '') from outbox o
			where o.issue = p.issue and o.kind in ('merge_queue_read', 'merge_queue_removal')))
		from pull_requests p where lower(p.repo) = lower($1) and p.number = $2), 'no pull request')`, liveRepo, number).Scan(&record); err != nil {
		r.t.Fatalf("read the record of #%d: %v", number, err)
	}
	return record
}

// noTreeHead is the head of the pull request the pairs open, the same on every rig, whose roots'
// own heads differ by their keys.
var noTreeHead = strings.Repeat("1", 40)

// noTreePair is one interleaving test's pair, built for the clocks of its stream order: the fact
// with no tree, and the opened fact that records its pull request.
type noTreePair func(root treesRoot, first, second time.Time, noTreeFirst bool) (noTree, opened noTreeMessage)

// openedOf is the opened fact of root's pull request on base at head, updated at at.
func openedOf(root treesRoot, base, head string, at time.Time) noTreeMessage {
	event := pullEvent{action: "opened", number: root.number, branch: claim.IssueBranch(root.key), base: base, head: head, updated: at}
	return noTreeMessage{name: "opened", publish: func(r *treesRig) string { return r.publishPull(event) }, id: event.eventID(),
		fact: intake.PullRequestOpened{Repo: liveRepo, Number: root.number, Branch: event.branch, HeadSHA: head, Base: base,
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, root.number), UpdatedAt: at.UTC().Truncate(time.Second)},
		is: func(fact intake.Fact) bool {
			f, ok := fact.(intake.PullRequestOpened)
			return ok && f.Number == root.number
		},
		view: pullView{state: "open", head: head, base: base, updated: at, clean: true}}
}

// pullEventMessage is the message of a pull request event of root that is not its opened: the
// consumer delivers fact, of fact's type, from it.
func pullEventMessage(root treesRoot, event pullEvent, fact intake.Fact, view pullView) noTreeMessage {
	is := func(delivered intake.Fact) bool {
		return reflect.TypeOf(delivered) == reflect.TypeOf(fact) && reflect.ValueOf(delivered).FieldByName("Number").Int() == int64(root.number)
	}
	return noTreeMessage{name: event.action, publish: func(r *treesRig) string { return r.publishPull(event) }, id: event.eventID(), fact: fact, is: is, view: view}
}

// runNoTreeOrder runs pair in both stream orders and both commit orders, each run on a rig of its
// own, and requires each run's final record to equal that of the same two messages applied one at
// a time in their stream order (the serial run of that order, on a rig of its own).
//
// The consumer delivers the first message of the stream, and the test applies the second with the
// daemon's own handlers on a pool of its own (applyOutside), which meets the daemon's facts at the
// database's barrier alone. The order of the two commits is forced with hooks:
//   - the opened commits first: the opened is held holding the barrier exclusive while the fact
//     with no tree has taken nothing and waits for the barrier shared (pg_locks), so whatever that
//     fact read before its take, it read before the opened committed. The opened is let go and
//     commits; the fact with no tree takes the shared barrier and is held there, before its
//     handlers read anything, until the reads the opened asked for are applied, and is let go.
//   - the fact with no tree commits first: it is held holding the shared barrier and no tree key
//     while the opened waits for the barrier exclusive (pg_locks), and both are let go.
//
// The message the test applied is then published at its place in the stream, after the first, and
// the consumer answers it as one already applied.
func runNoTreeOrder(t *testing.T, at phase.Phase, pair noTreePair) {
	for _, noTreeFirst := range []bool{true, false} {
		stream := map[bool]string{true: "no-tree-fact-first", false: "opened-first"}[noTreeFirst]
		var reference string
		t.Run(stream+"/serial", func(t *testing.T) {
			r, g, noTree, opened := newNoTreeRun(t, at, pair, noTreeFirst, nil, nil)
			for _, m := range orderOf(noTreeFirst, noTree, opened) {
				r.awaitApplied("github", m.publish(r))
				g.settle(r, "after "+m.name)
			}
			reference = r.noTreeRecord(r.roots[0].number)
			t.Logf("stream order %s applied one at a time: %s", stream, reference)
		})
		for _, openedCommitsFirst := range []bool{true, false} {
			commits := map[bool]string{true: "opened-commits-first", false: "no-tree-fact-commits-first"}[openedCommitsFirst]
			t.Run(stream+"/"+commits, func(t *testing.T) {
				if reference == "" {
					t.Fatal("the serial run of this stream order recorded nothing")
				}
				runNoTreeCommits(t, at, pair, noTreeFirst, openedCommitsFirst, reference)
			})
		}
	}
}

// workflowApply is what overrides.applyOn hands a test: a function that applies one fact with the
// workflow's own handlers on the pool it names.
type workflowApply = func(ctx context.Context, pool store.TxPool, source, eventID string, fact intake.Fact) (intake.Result, error)

// runNoTreeCommits is one run of runNoTreeOrder: stream order noTreeFirst and commit order
// openedCommitsFirst, whose final record must be reference.
func runNoTreeCommits(t *testing.T, at phase.Phase, pair noTreePair, noTreeFirst, openedCommitsFirst bool, reference string) {
	got := make(chan workflowApply, 1)
	// heldDelivered holds the delivered fact after its handlers, inside its transaction, where it
	// is the one held first: the opened in its exclusive attempt, or the fact with no tree in its
	// attempt with no tree, which wrote nothing.
	heldDelivered := newTreesFactHold(func(intake.Fact) bool { return false })
	var delivered, applied noTreeMessage
	r, g, noTree, opened := newNoTreeRun(t, at, pair, noTreeFirst, func(o *overrides) {
		o.applyOn = func(apply workflowApply) { got <- apply }
	}, func(noTree, opened noTreeMessage) func(context.Context, intake.Fact) {
		ordered := orderOf(noTreeFirst, noTree, opened)
		delivered, applied = ordered[0], ordered[1]
		if (delivered.name == "opened") == openedCommitsFirst {
			heldDelivered = newTreesFactHold(delivered.is)
		}
		return afterFactHolds(t, heldDelivered)
	})
	var applyOn workflowApply
	select {
	case applyOn = <-got:
	case <-time.After(treesWait):
		t.Fatal("the daemon handed over no function that applies a fact with the workflow's handlers")
	}
	outside := r.outsidePool()
	noTreeTake := func(scope treelock.Scope, roots []string) bool {
		return scope.Kind != treelock.KindExclusive && len(roots) == 0
	}
	byTest := func(match func(treelock.Scope, []string) bool) func(context.Context, treelock.Scope, []string) bool {
		return func(ctx context.Context, scope treelock.Scope, roots []string) bool {
			return marked("applied")(ctx, scope, roots) && match(scope, roots)
		}
	}
	never := func(context.Context, treelock.Scope, []string) bool { return false }
	// heldApplied holds the applied fact after its take where it is the one held first: the opened
	// holding the barrier exclusive, or the fact with no tree holding it shared and no key.
	heldApplied := newTreesTakeHold(never)
	if (applied.name == "opened") == openedCommitsFirst {
		heldApplied = newTreesTakeHold(byTest(func(scope treelock.Scope, roots []string) bool {
			if applied.name == "opened" {
				return scope.Kind == treelock.KindExclusive
			}
			return noTreeTake(scope, roots)
		}))
	}
	// heldNoTree holds the fact with no tree after its shared take, before its handlers read
	// anything, once the opened committed: by the test's mark where the test applied it, and as the
	// one unmarked take with no tree once armed where the consumer delivered it.
	var armed atomic.Bool
	heldNoTree := newTreesTakeHold(never)
	if openedCommitsFirst {
		if applied.name == "opened" {
			heldNoTree = newTreesTakeHold(func(ctx context.Context, scope treelock.Scope, roots []string) bool {
				name, _ := ctx.Value(holdKey{}).(string)
				return name == "" && armed.Load() && noTreeTake(scope, roots)
			})
		} else {
			heldNoTree = newTreesTakeHold(byTest(noTreeTake))
		}
	}
	useTakeHolds(t, nil, heldApplied, heldNoTree)
	apply := func() chan error {
		done := make(chan error, 1)
		go func() {
			_, err := applyOn(pg.InClass(markHold(context.Background(), "applied"), pg.ClassFacts), outside, "github", applied.id, applied.fact)
			done <- err
		}()
		return done
	}
	var done chan error
	if (delivered.name == "opened") == openedCommitsFirst {
		delivered.publish(r)
		heldDelivered.await(t, "the delivered "+delivered.name)
		done = apply()
	} else {
		done = apply()
		heldApplied.await(t, "the applied "+applied.name)
		armed.Store(true)
		delivered.publish(r)
	}
	waiting := map[bool]string{true: "ShareLock", false: "ExclusiveLock"}[openedCommitsFirst]
	r.awaitWhile("the fact held second did not wait for the barrier "+waiting, func() bool {
		for _, mode := range r.barrierWaiters() {
			if mode == waiting {
				return true
			}
		}
		return false
	}, func() string { return fmt.Sprintf("waiters %v", r.barrierWaiters()) })
	heldDelivered.let()
	heldApplied.let()
	if openedCommitsFirst {
		heldNoTree.await(t, "the shared take of the "+noTree.name+" after the opened committed")
		r.awaitApplied("github", opened.id)
		g.settle(r, "the opened's reads, with the "+noTree.name+" held")
		heldNoTree.let()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("apply the %s: %v", applied.name, err)
		}
	case <-time.After(treesWait):
		t.Fatalf("the %s the test applied did not end", applied.name)
	}
	r.awaitApplied("github", delivered.id)
	r.awaitApplied("github", applied.publish(r))
	g.settle(r, "after both facts")
	if got := r.noTreeRecord(r.roots[0].number); got != reference {
		t.Fatalf("the run ends with\n  %s\nwant, as the two applied one at a time in stream order,\n  %s\nfallbacks %v", got, reference, r.fallbacks())
	}
	t.Logf("fallbacks %v", r.fallbacks())
}

// orderOf is the two messages in stream order.
func orderOf(noTreeFirst bool, noTree, opened noTreeMessage) []noTreeMessage {
	if noTreeFirst {
		return []noTreeMessage{noTree, opened}
	}
	return []noTreeMessage{opened, noTree}
}

// newNoTreeRun boots a rig of one root standing in at, whose pull request the daemon does not
// record, with the pair's GitHub stand-in, and builds the pair's two messages for the stream order.
// tune changes the boot's overrides, and holds, where set, gives its afterFactHandlers seam from
// the two messages.
func newNoTreeRun(t *testing.T, at phase.Phase, pair noTreePair, noTreeFirst bool, tune func(*overrides),
	holds func(noTree, opened noTreeMessage) func(context.Context, intake.Fact)) (*treesRig, *noTreeGitHub, noTreeMessage, noTreeMessage) {
	r := newTreesRig(t, 1, at)
	a := r.roots[0]
	a.head = noTreeHead
	r.forgetPullRequest(a)
	base := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	noTree, opened := pair(a, base.Add(time.Second), base.Add(2*time.Second), noTreeFirst)
	g := newNoTreeGitHub(t, a.number, claim.IssueBranch(a.key))
	g.stream = orderOf(noTreeFirst, noTree, opened)
	r.boot(func(o *overrides) {
		o.githubAPI = g.url
		if tune != nil {
			tune(o)
		}
		if holds != nil {
			o.afterFactHandlers = holds(noTree, opened)
		}
	})
	g.mu.Lock()
	g.r = r
	g.mu.Unlock()
	g.settle(r, "the boot")
	return r, g, noTree, opened
}

// clocksOf is the noTree and opened messages' clocks: the first and the second in stream order.
func clocksOf(first, second time.Time, noTreeFirst bool) (noTreeAt, openedAt time.Time) {
	if noTreeFirst {
		return first, second
	}
	return second, first
}

// The interleaving of a base push of release, on which no recorded pull request is based when it
// begins, with the opened fact of a pull request based on release. GitHub shows the pull request
// clean once it opened and dirty once the push moved its base. The issue stands in merging, where a
// read that finds the head conflicting asks the merger to merge the base forward. Each stream
// order's final record, the merge forward included, is that of the two applied one at a time in
// that order, in both commit orders.
//
// Control (c-no-tree-order): give the base push its condition from a read before its transaction
// and skip the read in it, and in the opened-first stream, with the opened committing first, the
// push writes nothing, the record keeps the opened's clean state and lacks the base move and the
// merge forward, and the run fails.
func TestASharedBasePushAndABasedOpenedEndAsStreamOrder(t *testing.T) {
	// Not parallel: treelock.UseHooks and a daemon's boot set the process's state.
	runNoTreeOrder(t, phase.Merging, func(a treesRoot, first, second time.Time, noTreeFirst bool) (noTreeMessage, noTreeMessage) {
		pushAt, openedAt := clocksOf(first, second, noTreeFirst)
		after := strings.Repeat("c", 40)
		pushID := fmt.Sprintf("push-%s-%s", "release", after)
		push := noTreeMessage{name: "base push", publish: func(r *treesRig) string { return r.publishPush("release", strings.Repeat("b", 40), after) },
			id: pushID, fact: intake.BasePush{Repo: liveRepo, Branch: "release", After: after}, is: basePushTo("release"),
			view: pullView{state: "open", head: a.head, base: "release", updated: pushAt, clean: false}}
		return push, openedOf(a, "release", a.head, openedAt)
	})
}

// The interleaving of the synchronize, the close and the dequeue of a pull request the daemon does
// not record, each with the opened fact of that pull request. GitHub shows the pull request at the
// synchronize's new head, closed, or open as it was, once each happened. Each stream order's final
// record is that of the two applied one at a time in that order, in both commit orders, so no head
// and no close is lost.
//
// Control (c-no-tree-order): give these facts their condition from a read before their
// transactions and skip the read in them, and in the opened-first stream, with the opened
// committing first, the synchronize or close writes nothing, the record keeps the opened's head
// and state, and the run fails.
func TestAnUnrecordedPullRequestsEventAndItsOpenedEndAsStreamOrder(t *testing.T) {
	// Not parallel: treelock.UseHooks and a daemon's boot set the process's state.
	t.Run("synchronize", func(t *testing.T) {
		runNoTreeOrder(t, phase.Merging, func(a treesRoot, first, second time.Time, noTreeFirst bool) (noTreeMessage, noTreeMessage) {
			syncAt, openedAt := clocksOf(first, second, noTreeFirst)
			head := strings.Repeat("e", 40)
			event := pullEvent{action: "synchronize", number: a.number, branch: claim.IssueBranch(a.key), base: "main", before: a.head, head: head, updated: syncAt}
			sync := pullEventMessage(a, event, intake.PullRequestSynchronized{Repo: liveRepo, Number: a.number, Branch: event.branch, Before: a.head,
				Sender: "author", HeadSHA: head, Base: "main", UpdatedAt: syncAt.UTC().Truncate(time.Second)},
				pullView{state: "open", head: head, base: "main", updated: syncAt, clean: true})
			return sync, openedOf(a, "main", a.head, openedAt)
		})
	})
	t.Run("close", func(t *testing.T) {
		runNoTreeOrder(t, phase.Merging, func(a treesRoot, first, second time.Time, noTreeFirst bool) (noTreeMessage, noTreeMessage) {
			closeAt, openedAt := clocksOf(first, second, noTreeFirst)
			event := pullEvent{action: "closed", number: a.number, branch: claim.IssueBranch(a.key), base: "main", head: a.head, updated: closeAt}
			closed := pullEventMessage(a, event, intake.PullRequestClosed{Repo: liveRepo, Number: a.number, HeadSHA: a.head,
				UpdatedAt: closeAt.UTC().Truncate(time.Second)},
				pullView{state: "closed", head: a.head, base: "main", updated: closeAt, clean: true})
			return closed, openedOf(a, "main", a.head, openedAt)
		})
	})
	t.Run("dequeue", func(t *testing.T) {
		runNoTreeOrder(t, phase.Merging, func(a treesRoot, first, second time.Time, noTreeFirst bool) (noTreeMessage, noTreeMessage) {
			dequeueAt, openedAt := clocksOf(first, second, noTreeFirst)
			event := pullEvent{action: "dequeued", number: a.number, branch: claim.IssueBranch(a.key), base: "main", head: a.head, updated: dequeueAt}
			dequeued := pullEventMessage(a, event, intake.PullRequestDequeued{Repo: liveRepo, Number: a.number, HeadSHA: a.head},
				pullView{state: "open", head: a.head, base: "main", updated: openedAt, clean: true})
			return dequeued, openedOf(a, "main", a.head, openedAt)
		})
	})
}
