package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// blocked_by is an issue-to-issue dependency: create and PATCH replace its complete target
// set, every issue payload exposes it, and list rows include it with the primary artifact id.
// Each of them also says whether the issue is eligible: unmet_blockers, the targets that are not
// done, sorted, and eligible exactly when that list is empty, so a link write moves eligibility in
// the issue's own issue.updated with no status change.
func TestIssueBlockedByRoundTrip(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	type issueRead struct {
		Key               string   `json:"key"`
		BlockedBy         []string `json:"blocked_by"`
		PrimaryArtifactID string   `json:"primary_artifact_id"`
		Eligible          *bool    `json:"eligible"`
		UnmetBlockers     []string `json:"unmet_blockers"`
	}
	requireEligibility := func(what string, got issueRead, eligible bool, unmet []string) {
		t.Helper()
		if got.Eligible == nil || *got.Eligible != eligible || got.UnmetBlockers == nil || !slices.Equal(got.UnmetBlockers, unmet) {
			t.Errorf("%s says eligible %v and unmet_blockers %#v, want %t and %#v", what, got.Eligible, got.UnmetBlockers, eligible, unmet)
		}
	}
	create := func(title string, fields map[string]any) issueRead {
		t.Helper()
		body := map[string]any{"project": "CORE", "title": title}
		for name, value := range fields {
			body[name] = value
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[issueRead](t, response)
	}
	first := create("First blocker", nil)
	second := create("Second blocker", nil)
	dependent := create("Dependent", map[string]any{"blocked_by": []string{second.Key, first.Key}})
	want := []string{first.Key, second.Key}
	if !slices.Equal(dependent.BlockedBy, want) {
		t.Fatalf("created blocked_by = %v, want %v", dependent.BlockedBy, want)
	}
	requireEligibility("the create's answer", dependent, false, want)
	requireEligibility("the create's answer of a first blocker with none of its own", first, true, []string{})

	detail := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+dependent.Key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read issue: status=%d body=%s", detail.Code, detail.Body.String())
	}
	read := decodeBody[issueRead](t, detail)
	if !slices.Equal(read.BlockedBy, want) {
		t.Fatalf("read blocked_by = %v, want %v", read.BlockedBy, want)
	}
	requireEligibility("the /api/v1 read", read, false, want)
	v2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+dependent.Key, nil, "alice")
	if v2.Code != http.StatusOK {
		t.Fatalf("read issue on /api/v2: status=%d body=%s", v2.Code, v2.Body.String())
	}
	requireEligibility("the /api/v2 read", decodeBody[issueRead](t, v2), false, want)

	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
	}
	var listedDependent *issueRead
	for _, row := range decodeBody[[]issueRead](t, listed) {
		if row.Key == dependent.Key {
			listedDependent = &row
			break
		}
	}
	if listedDependent == nil || !slices.Equal(listedDependent.BlockedBy, want) || listedDependent.PrimaryArtifactID == "" {
		t.Fatalf("list row = %#v, want blocked_by=%v and a primary_artifact_id", listedDependent, want)
	}
	requireEligibility("the list row", *listedDependent, false, want)

	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+dependent.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("list events: status=%d body=%s", events.Code, events.Body.String())
	}
	var log []struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.NewDecoder(events.Body).Decode(&log); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	foundCreated := false
	for _, event := range log {
		if event.Type != "issue.created" {
			continue
		}
		foundCreated = true
		var payload issueRead
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode issue.created payload: %v", err)
		}
		if !slices.Equal(payload.BlockedBy, want) {
			t.Fatalf("issue.created blocked_by = %v, want %v", payload.BlockedBy, want)
		}
		requireEligibility("the issue.created", payload, false, want)
	}
	if !foundCreated {
		t.Fatalf("issue events = %s, want issue.created", events.Body.String())
	}

	lastUpdate := func(what string) issueRead {
		t.Helper()
		var payload issueRead
		var changed []string
		if err := database.Pool.QueryRow(context.Background(), `
			select payload, coalesce(payload->'changed', '[]'::jsonb) from events
			where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1
		`, dependent.Key).Scan(&payload, &changed); err != nil {
			t.Fatalf("read the issue.updated of %s: %v", what, err)
		}
		if slices.Contains(changed, "status") {
			t.Errorf("the issue.updated of %s changed %v, want no status move", what, changed)
		}
		return payload
	}
	cleared := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+dependent.Key, map[string]any{
		"blocked_by": []string{},
	}, "alice")
	if cleared.Code != http.StatusOK {
		t.Fatalf("clear blocked_by: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	answer := decodeBody[issueRead](t, cleared)
	if len(answer.BlockedBy) != 0 {
		t.Fatalf("patched blocked_by = %v, want []", answer.BlockedBy)
	}
	requireEligibility("the clear's answer", answer, true, []string{})
	requireEligibility("the clear's issue.updated", lastUpdate("the clear"), true, []string{})

	added := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+dependent.Key, map[string]any{
		"needs_add": []string{second.Key},
	}, "alice")
	if added.Code != http.StatusOK {
		t.Fatalf("add %s back: status=%d body=%s", second.Key, added.Code, added.Body.String())
	}
	requireEligibility("the add's issue.updated", lastUpdate("the add"), false, []string{second.Key})
}

// A blocker that plans no merge takes a verified close (R40): with no pull request attributed to
// it, it has no planned protected integration to deliver, so a close short of done — as a child
// cancelled without delivery is — still blocks. The dependent's read, its row of the issue list
// and its row of a priority's list keep it ineligible with that blocker unmet, and the same
// blocker's status at done frees it.
// Dispatch refuses writes to a closed issue, so the test sets both states in the store.
func TestABlockerClosedShortOfDoneStillBlocks(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	blocker, dependent, priority := waiterOnABlocker(t, handler)
	seedExec(t, database, "close "+blocker+" short of done", `update issues set closed_at = now() where key = $1`, blocker)
	requireWaiterEligibility(t, handler, dependent, priority, "with "+blocker+" closed short of done", false, []string{blocker})

	seedExec(t, database, "mark "+blocker+" done", `update issues set status = 'done' where key = $1`, blocker)
	requireWaiterEligibility(t, handler, dependent, priority, "with "+blocker+" done", true, []string{})
}

// A blocker is met when its status is done, however Dispatch recorded its close: a close by hand
// that carries no disposition, a close by hand recorded ordinary and a close recorded verified each
// meet the waiter of a blocker that merges nothing. The blocker blocks while it is not done, before
// its close and again once it is reopened.
func TestADoneBlockerMeetsItsWaiterHoweverItsCloseWasRecorded(t *testing.T) {
	t.Parallel()
	for _, closing := range []struct{ name, disposition string }{
		{name: "closed by hand"},
		{name: "closed by hand, recorded ordinary", disposition: "ordinary"},
		{name: "recorded verified", disposition: "verified"},
	} {
		t.Run(closing.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := newTestServer(t, testServerOptions{})
			blocker, dependent, priority := waiterOnABlocker(t, handler)
			requireWaiterEligibility(t, handler, dependent, priority, "with "+blocker+" open", false, []string{blocker})

			setIssueStatus(t, handler, blocker, "done")
			if closing.disposition != "" {
				marked, err := database.Pool.Exec(t.Context(), `
					update events set payload = jsonb_set(payload, '{close}', jsonb_build_object('disposition', $2::text))
					where issue_key = $1 and type = 'issue.closed'
					  and seq = (select max(e.seq) from events e where e.issue_key = $1 and e.type = 'issue.closed')`,
					blocker, closing.disposition)
				if err != nil || marked.RowsAffected() != 1 {
					t.Fatalf("record the close of %s %s: %d rows, %v", blocker, closing.disposition, marked.RowsAffected(), err)
				}
			}
			requireWaiterEligibility(t, handler, dependent, priority, "with "+blocker+" done, "+closing.name, true, []string{})

			setIssueStatus(t, handler, blocker, "in_progress")
			requireWaiterEligibility(t, handler, dependent, priority, "with "+blocker+" reopened", false, []string{blocker})
		})
	}
}

func waiterOnABlocker(t *testing.T, handler http.Handler) (blocker, dependent, priority string) {
	t.Helper()
	keys := createListedIssues(t, handler, "CORE", 2)
	blocker, dependent = keys[0], keys[1]
	priority = createTestPriority(t, handler, map[string]any{
		"id": "ship-the-dependent", "title": "Ship the dependent", "owner": "alice",
	}, "alice").ID
	setBlockerLinks(t, handler, dependent, blocker)
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+dependent, map[string]any{
		"advances": []string{priority},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("make %s advance %s: status=%d body=%s", dependent, priority, response.Code, response.Body.String())
	}
	return blocker, dependent, priority
}

func requireWaiterEligibility(t *testing.T, handler http.Handler, dependent, priority, what string, eligible bool, unmet []string) {
	t.Helper()
	for read, got := range map[string]model.IssueEligibility{
		"the read":                readTestIssue(t, handler, dependent).IssueEligibility,
		"the issue list's row":    listedIssue(t, handler, "/api/v1/issues?project=CORE", dependent).IssueEligibility,
		"the priority list's row": listedIssue(t, handler, "/api/v1/issues?advances="+priority, dependent).IssueEligibility,
	} {
		if got.Eligible == nil || *got.Eligible != eligible || got.UnmetBlockers == nil || !slices.Equal(got.UnmetBlockers, unmet) {
			t.Errorf("%s, %s of %s says eligible %v and unmet_blockers %#v, want %t and %#v",
				what, read, dependent, got.Eligible, got.UnmetBlockers, eligible, unmet)
		}
	}
}

type eligibilityNotice struct {
	Type    string
	Payload struct {
		Key           string   `json:"key"`
		Eligible      *bool    `json:"eligible"`
		UnmetBlockers []string `json:"unmet_blockers"`
	}
	Notify bool
	Xmin   string
}

func eventsAfterSeq(t *testing.T, database *store.Store, key string, seq int) []eligibilityNotice {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, payload, notify, xmin::text from events where issue_key = $1 and seq > $2 order by seq
	`, key, seq)
	if err != nil {
		t.Fatalf("read the events of %s after %d: %v", key, seq, err)
	}
	notices, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (eligibilityNotice, error) {
		var notice eligibilityNotice
		err := row.Scan(&notice.Type, &notice.Payload, &notice.Notify, &notice.Xmin)
		return notice, err
	})
	if err != nil {
		t.Fatalf("read the events of %s after %d: %v", key, seq, err)
	}
	return notices
}

// A change of an issue's done-ness tells each issue it blocks that is not done, in the transaction
// of that change, with one quiet issue.eligibility_changed on that issue: its key, eligible and its
// unmet blockers after the change, as a read of it answers them. A done dependent is told nothing,
// and a status move that leaves the blocker as done as it was tells nobody.
func TestADoneMoveOfABlockerTellsEachOpenDependentItsEligibility(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	keys := createListedIssues(t, handler, "CORE", 5)
	blocker, other, alone, both, finished := keys[0], keys[1], keys[2], keys[3], keys[4]
	setBlockerLinks(t, handler, alone, blocker)
	setBlockerLinks(t, handler, both, blocker, other)
	setBlockerLinks(t, handler, finished, blocker)
	setIssueStatus(t, handler, finished, "done")

	move := func(status string) (map[string]int, string) {
		t.Helper()
		seq := map[string]int{}
		for _, key := range keys {
			seq[key] = issueLastSeq(t, database, key)
		}
		setIssueStatus(t, handler, blocker, status)
		written := eventsAfterSeq(t, database, blocker, seq[blocker])
		if len(written) == 0 {
			t.Fatalf("the move of %s to %s appended no event on it", blocker, status)
		}
		return seq, written[0].Xmin
	}
	requireNotice := func(what, key string, seq int, xmin string, eligible bool, unmet []string) {
		t.Helper()
		written := eventsAfterSeq(t, database, key, seq)
		if len(written) != 1 || written[0].Type != "issue.eligibility_changed" {
			t.Errorf("%s appended %+v on %s, want one issue.eligibility_changed", what, written, key)
			return
		}
		notice := written[0]
		if notice.Payload.Key != key || notice.Payload.Eligible == nil || *notice.Payload.Eligible != eligible ||
			notice.Payload.UnmetBlockers == nil || !slices.Equal(notice.Payload.UnmetBlockers, unmet) {
			t.Errorf("%s told %s %+v, want key %s, eligible %t and unmet_blockers %#v", what, key, notice.Payload, key, eligible, unmet)
		}
		if notice.Notify {
			t.Errorf("%s told %s with a notice that notifies, want it quiet", what, key)
		}
		if notice.Xmin != xmin {
			t.Errorf("%s told %s in transaction %s, and moved the blocker in %s: want one transaction", what, key, notice.Xmin, xmin)
		}
		read := readTestIssue(t, handler, key)
		if read.Eligible == nil || *read.Eligible != eligible || !slices.Equal(read.UnmetBlockers, unmet) {
			t.Errorf("after %s the read of %s says eligible %v and unmet_blockers %#v, want %t and %#v",
				what, key, read.Eligible, read.UnmetBlockers, eligible, unmet)
		}
	}
	requireSilent := func(what string, seq map[string]int, silent ...string) {
		t.Helper()
		for _, key := range silent {
			if written := eventsAfterSeq(t, database, key, seq[key]); len(written) != 0 {
				t.Errorf("%s appended %+v on %s, want nothing", what, written, key)
			}
		}
	}

	seq, xmin := move("done")
	requireNotice("the close of "+blocker, alone, seq[alone], xmin, true, []string{})
	requireNotice("the close of "+blocker, both, seq[both], xmin, false, []string{other})
	requireSilent("the close of "+blocker, seq, finished, other)

	seq, xmin = move("todo")
	requireNotice("the reopen of "+blocker, alone, seq[alone], xmin, false, []string{blocker})
	requireNotice("the reopen of "+blocker, both, seq[both], xmin, false, slices.Sorted(slices.Values([]string{blocker, other})))
	requireSilent("the reopen of "+blocker, seq, finished, other)

	seq, _ = move("in_progress")
	requireSilent("a move of "+blocker+" from todo to in_progress", seq, alone, both, finished, other)
}

// A close of a blocker appends a notice on each open issue it blocks, so it locks those issues with
// the blocker itself, in owner lock order, as a board move locks the issue it moves with its
// neighbours. The close is held once it has read the blocker under its first owner locks
// (server.afterIssueLoad), and a board move of the dependent next to the blocker is sent beside it:
// the move waits on an owner lock the close holds, holding none the close needs, and both writes
// land, the dependent told it is eligible. The dependent sorts first in owner lock order, so a
// close that locked it only after the blocker would find it held by the move, which holds it while
// it waits for the blocker.
func TestABlockerCloseDoesNotDeadlockWithABoardMoveOfItsDependentBesideIt(t *testing.T) {
	t.Parallel()
	var holding atomic.Pointer[string]
	held, release := make(chan struct{}), make(chan struct{})
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour, afterIssueLoad: func(_ context.Context, key string) {
		if want := holding.Load(); want != nil && *want == key && holding.CompareAndSwap(want, nil) {
			close(held)
			<-release
		}
	}})
	keys := createListedIssues(t, handler, "CORE", 2)
	rows, err := database.Pool.Query(context.Background(), `select key from unnest($1::text[]) as key order by hashtext('issue:' || key)`, keys)
	if err != nil {
		t.Fatal(err)
	}
	ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	dependent, blocker := ordered[0], ordered[1]
	requireOwnerLockOrder(t, database, dependent, blocker)
	setBlockerLinks(t, handler, dependent, blocker)
	seq := issueLastSeq(t, database, dependent)

	holding.Store(&blocker)
	responses := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocker, map[string]string{"status": "done"}, "alice")
	}()
	testwait.Receive(t, "the close of the blocker to hold its first owner locks", held)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+dependent, map[string]any{
			"rank": map[string]string{"after": blocker},
		}, "alice")
	}()
	testwait.Until(t, "the board move to wait on an owner lock the held close holds (the owner-lock waiters while it has not)", func() (int, bool) {
		waiting, _ := storetest.OwnerLockWaiters(t, database)
		return waiting, waiting >= 1
	})
	close(release)
	for range 2 {
		if response := awaitResponse(t, responses); response.Code != http.StatusOK {
			t.Errorf("a close of a blocker beside a board move of its dependent next to it: %d %s", response.Code, response.Body.String())
		}
	}
	if status := readTestIssue(t, handler, blocker).Status; status != "done" {
		t.Errorf("%s is %s after its close, want done", blocker, status)
	}
	var told bool
	for _, event := range eventsAfterSeq(t, database, dependent, seq) {
		if event.Type == "issue.eligibility_changed" {
			told = event.Payload.Eligible != nil && *event.Payload.Eligible && len(event.Payload.UnmetBlockers) == 0
		}
	}
	if !told {
		t.Errorf("%s holds no issue.eligibility_changed saying it is eligible after the close of %s: %+v", dependent, blocker, eventsAfterSeq(t, database, dependent, seq))
	}
	issues := map[string]model.Issue{}
	for _, key := range keys {
		issues[key] = readTestIssue(t, handler, key)
	}
	if !(issues[blocker].Rank < issues[dependent].Rank) {
		t.Errorf("the board move did not put %s after %s: %q, %q", dependent, blocker, issues[blocker].Rank, issues[dependent].Rank)
	}
}

// A blocked_by dependency cannot make a child wait on its parent, a parent wait on its descendant,
// or any issue wait on itself. One sibling may wait on another, and a blocker in another project
// is a wait like any other: it is accepted, and a ring closed through it is refused as a ring
// inside one project is.
func TestIssueBlockedByRefusesDependencyCycles(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, project := range []string{"CORE", "SIDE"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	create := func(project, title string, fields map[string]any) model.Issue {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response)
	}
	expectRefusal := func(name string, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if response.Code != status || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
			t.Fatalf("%s: status=%d body=%s, want %d %s", name, response.Code, response.Body.String(), status, code)
		}
	}

	first := create("CORE", "First", nil)
	second := create("CORE", "Second", map[string]any{"blocked_by": []string{first.Key}})
	expectRefusal("dependency loop", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+first.Key, map[string]any{
		"blocked_by": []string{second.Key},
	}, "alice"), http.StatusConflict, "DEPENDENCY_CYCLE")

	parent := create("CORE", "Parent", nil)
	child := create("CORE", "Child", map[string]any{"parent": parent.Key})
	expectRefusal("child waits on its parent", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{
		"blocked_by": []string{parent.Key},
	}, "alice"), http.StatusConflict, "DEPENDENCY_CYCLE")
	create("CORE", "Sibling", map[string]any{"parent": parent.Key, "blocked_by": []string{child.Key}})

	childToReparent := create("CORE", "Child to reparent", nil)
	intermediate := create("CORE", "Intermediate", map[string]any{"blocked_by": []string{childToReparent.Key}})
	parentWithBlocker := create("CORE", "Parent with blocker", map[string]any{
		"blocked_by": []string{intermediate.Key},
	})
	expectRefusal("reparent closes dependency loop", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+childToReparent.Key, map[string]any{
		"parent": parentWithBlocker.Key,
	}, "alice"), http.StatusConflict, "DEPENDENCY_CYCLE")

	foreign := create("SIDE", "Foreign", nil)
	crossing := create("CORE", "Cross-project dependency", map[string]any{"blocked_by": []string{foreign.Key}})
	if !slices.Equal(crossing.BlockedBy, []string{foreign.Key}) {
		t.Fatalf("a blocker in another project = %v, want %v", crossing.BlockedBy, []string{foreign.Key})
	}
	expectRefusal("cross-project dependency loop", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+foreign.Key, map[string]any{
		"blocked_by": []string{crossing.Key},
	}, "alice"), http.StatusConflict, "DEPENDENCY_CYCLE")
}

func TestIssueBlockedByConcurrentWritesDoNotDeadlock(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"reciprocal blockers", "blocker and reparent", "old parent and reparent"} {
		t.Run(scenario, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
			if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
				"key": "CORE", "name": "Core",
			}, "alice"); response.Code != http.StatusCreated {
				t.Fatalf("create project: %d %s", response.Code, response.Body.String())
			}
			create := func(title string, parent *string) string {
				t.Helper()
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": "CORE", "title": title, "force": true, "parent": parent,
				}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("create issue: %d %s", response.Code, response.Body.String())
				}
				return decodeBody[model.Issue](t, response).Key
			}
			for round := range 8 {
				first := create(fmt.Sprintf("First %d", round), nil)
				second := create(fmt.Sprintf("Second %d", round), nil)
				gateKey := first
				firstKey, secondKey := first, second
				firstBody := map[string]any{"blocked_by": []string{second}}
				secondBody := map[string]any{"blocked_by": []string{first}}
				wantConflicts := 1
				switch scenario {
				case "blocker and reparent":
					firstBody = map[string]any{"parent": second}
				case "old parent and reparent":
					child := create(fmt.Sprintf("Child %d", round), &first)
					gateKey, firstKey, secondKey = child, child, first
					firstBody = map[string]any{"parent": second}
					secondBody = map[string]any{"blocked_by": []string{child}}
					wantConflicts = 0
				}
				gate, err := database.Pool.Begin(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { _ = gate.Rollback(context.Background()) })
				if err := store.LockOwner(context.Background(), gate, store.IssueOwner(gateKey)); err != nil {
					t.Fatal(err)
				}
				responses := make(chan *httptest.ResponseRecorder, 2)
				go func() {
					responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+firstKey, firstBody, "alice")
				}()
				waitForDatabaseLocks(t, gate, 1)
				go func() {
					responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+secondKey, secondBody, "alice")
				}()
				waitForDatabaseLocks(t, gate, 2)
				if err := gate.Commit(context.Background()); err != nil {
					t.Fatal(err)
				}
				successes, conflicts := 0, 0
				for range 2 {
					response := awaitResponse(t, responses)
					switch response.Code {
					case http.StatusOK:
						successes++
					case http.StatusConflict:
						refusal := decodeBody[struct {
							Code string `json:"code"`
						}](t, response)
						if refusal.Code != "DEPENDENCY_CYCLE" {
							t.Fatalf("round %d: refusal = %s, want DEPENDENCY_CYCLE", round, response.Body.String())
						}
						conflicts++
					default:
						t.Errorf("round %d: %d %s", round, response.Code, response.Body.String())
					}
				}
				if successes != 2-wantConflicts || conflicts != wantConflicts {
					t.Fatalf("round %d: successes=%d conflicts=%d, want %d and %d",
						round, successes, conflicts, 2-wantConflicts, wantConflicts)
				}
			}
		})
	}
}

func TestIssueBlockedByCountLimitOnCreateAndPatch(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", response.Code, response.Body.String())
	}
	var blockers []string
	for index := range 21 {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "CORE", "title": fmt.Sprintf("Blocker %d", index), "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create blocker: %d %s", response.Code, response.Body.String())
		}
		blockers = append(blockers, decodeBody[model.Issue](t, response).Key)
	}
	atCap := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Dependent at cap", "blocked_by": blockers[:20],
	}, "alice")
	if atCap.Code != http.StatusCreated {
		t.Fatalf("create at cap: %d %s", atCap.Code, atCap.Body.String())
	}
	dependent := decodeBody[model.Issue](t, atCap)
	for _, method := range []string{http.MethodPost, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			path := "/api/v1/issues"
			body := map[string]any{"project": "CORE", "title": "Too many blockers", "blocked_by": blockers, "force": true}
			if method == http.MethodPatch {
				path += "/" + dependent.Key
				body = map[string]any{"blocked_by": blockers}
			}
			response := dispatchRequest(t, handler, method, path, body, "alice")
			if response.Code != http.StatusBadRequest {
				t.Fatalf("over cap: %d %s, want 400", response.Code, response.Body.String())
			}
			refusal := decodeBody[struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}](t, response)
			if refusal.Code != "BLOCKED_BY_INPUT" || !strings.Contains(refusal.Error, "20") || !strings.Contains(refusal.Error, "blocked_by") {
				t.Fatalf("over-cap refusal must name blocked_by and its limit: %+v", refusal)
			}
		})
	}
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+dependent.Key, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read after refusal: %d %s", read.Code, read.Body.String())
	}
	if got := decodeBody[model.Issue](t, read).BlockedBy; !slices.Equal(got, dependent.BlockedBy) {
		t.Fatalf("refused replacement changed blockers: %v, want %v", got, dependent.BlockedBy)
	}
}

func TestIssueBlockedByIgnoresIndirectRowActivity(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", response.Code, response.Body.String())
	}
	var keys []string
	for index := range 3 {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "CORE", "title": fmt.Sprintf("Node %d", index), "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create node: %d %s", response.Code, response.Body.String())
		}
		keys = append(keys, decodeBody[model.Issue](t, response).Key)
	}
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{
		"blocked_by": []string{keys[2]},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("seed dependency: %d %s", response.Code, response.Body.String())
	}
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), gate, store.IssueOwner(keys[2])); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	body := map[string]any{"blocked_by": []string{keys[1]}}
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], body, "alice")
	}()
	response := awaitResponse(t, responses)
	if response.Code != http.StatusOK || !slices.Equal(decodeBody[model.Issue](t, response).BlockedBy, []string{keys[1]}) {
		t.Fatalf("busy indirect target must not block the dependency write: %d %s", response.Code, response.Body.String())
	}
}

func TestStatusPatchRacingReparentUsesCommittedParent(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 3)
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), gate, store.IssueOwner(keys[2])); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, keys[1], keys[2]); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[2], map[string]string{"status": "todo"}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 1)
	if err := gate.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	response := awaitResponse(t, responses)
	if response.Code != http.StatusOK {
		t.Fatalf("status after reparent: %d %s", response.Code, response.Body.String())
	}
	issue := decodeBody[model.Issue](t, response)
	if issue.Status != "todo" || issue.Parent == nil || *issue.Parent != keys[1] {
		t.Fatalf("status write lost the committed parent: %+v", issue)
	}
}

func TestReparentIgnoresUnrelatedGrandchildRowActivity(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 4)
	if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, keys[3], keys[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, keys[0], keys[1]); err != nil {
		t.Fatal(err)
	}
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), gate, store.IssueOwner(keys[1])); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]string{"parent": keys[2]}, "alice")
	}()
	response := awaitResponse(t, responses)
	if response.Code != http.StatusOK {
		t.Fatalf("reparent with a busy descendant: %d %s", response.Code, response.Body.String())
	}
	if parent := decodeBody[model.Issue](t, response).Parent; parent == nil || *parent != keys[2] {
		t.Fatalf("reparent did not persist: %v", parent)
	}
}

// A status write locks its issue and then its parent. Reparenting that issue's sibling under it
// must not hold the shared parent while it waits for the new parent's lock: the status write would
// hold that lock and wait for the shared parent, and Postgres would abort one of them.
func TestReparentUnderSiblingDoesNotDeadlockWithItsStatusWrite(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 3)
	parent, moving, sibling := keys[0], keys[1], keys[2]
	if _, err := database.Pool.Exec(context.Background(), `
		update issues set parent_key = $1 where key = any($2::text[])
	`, parent, []string{moving, sibling}); err != nil {
		t.Fatal(err)
	}
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), gate, store.IssueOwner(parent)); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moving, map[string]string{"parent": sibling}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+sibling, map[string]string{"status": "todo"}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 2)
	if err := gate.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if response := awaitResponse(t, responses); response.Code != http.StatusOK {
			t.Errorf("reparent beside a status write on the new parent: %d %s", response.Code, response.Body.String())
		}
	}
	if issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+moving, nil, "alice")); issue.Parent == nil || *issue.Parent != sibling {
		t.Fatalf("reparent did not persist: %v", issue.Parent)
	}
	if issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+sibling, nil, "alice")); issue.Status != "todo" {
		t.Fatalf("status write did not persist: %s", issue.Status)
	}
}

// A board move locks its two rank neighbours, and a reparent locks the issue and its new parent,
// each pair in owner lock order (store.LockOwners). Reparenting one neighbour under the other while
// an issue moves between them therefore queues one write behind the other, whichever of the two the
// board shows first, rather than each holding one neighbour while waiting on the other.
func TestReparentDoesNotDeadlockWithBoardMoveBetweenItsEnds(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name                  string
		moving, parent, child int
		childFirst            bool
	}{
		{name: "board order matches key order", moving: 0, parent: 1, child: 2},
		{name: "board order reverses key order", moving: 2, parent: 0, child: 1, childFirst: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
			keys := createListedIssues(t, handler, "CORE", 3)
			requireOwnerLockOrder(t, database, keys...)
			moving, parent, child := keys[scenario.moving], keys[scenario.parent], keys[scenario.child]
			after, before := parent, child
			if scenario.childFirst {
				if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{
					"rank": map[string]string{"before": parent},
				}, "alice"); response.Code != http.StatusOK {
					t.Fatalf("rank the child first: %d %s", response.Code, response.Body.String())
				}
				after, before = child, parent
			}
			gate, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(context.Background())
			if err := store.LockOwner(context.Background(), gate, store.IssueOwner(before)); err != nil {
				t.Fatal(err)
			}
			responses := make(chan *httptest.ResponseRecorder, 2)
			go func() {
				responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"parent": parent}, "alice")
			}()
			waitForDatabaseLocks(t, gate, 1)
			go func() {
				responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moving, map[string]any{
					"rank": map[string]string{"after": after, "before": before},
				}, "alice")
			}()
			waitForDatabaseLocks(t, gate, 2)
			if err := gate.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if response := awaitResponse(t, responses); response.Code != http.StatusOK {
					t.Errorf("reparent beside a board move between its ends: %d %s", response.Code, response.Body.String())
				}
			}
			issues := map[string]model.Issue{}
			for _, key := range keys {
				issues[key] = decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice"))
			}
			if got := issues[child].Parent; got == nil || *got != parent {
				t.Fatalf("reparent did not persist: %v", got)
			}
			if !(issues[after].Rank < issues[moving].Rank && issues[moving].Rank < issues[before].Rank) {
				t.Fatalf("board move did not put the issue between its neighbours: %q < %q < %q",
					issues[after].Rank, issues[moving].Rank, issues[before].Rank)
			}
		})
	}
}

// A PATCH locks the issue, its new parent and its rank neighbours together, in one owner lock
// order. Moving an issue on the board while it is reparented under one of its neighbours therefore
// never has one write holding the issue while the other holds the neighbour: a move waiting for its
// gated first neighbour holds nothing yet, so the reparent finishes before the gate opens.
func TestReparentDoesNotDeadlockWithABoardMoveOfTheSameIssue(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 3)
	after, before, moving := keys[0], keys[1], keys[2]
	requireOwnerLockOrder(t, database, after, before, moving)
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), gate, store.IssueOwner(after)); err != nil {
		t.Fatal(err)
	}
	moves := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		moves <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moving, map[string]any{
			"rank": map[string]string{"after": after, "before": before},
		}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 1)
	reparents := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reparents <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moving, map[string]string{"parent": before}, "alice")
	}()
	var reparented *httptest.ResponseRecorder
	testwait.Until(t, "the reparent to answer beside the waiting board move (the owner-lock waiters while it has not)", func() (int, bool) {
		select {
		case reparented = <-reparents:
			return 0, true
		default:
		}
		waiting, _ := storetest.OwnerLockWaiters(t, database)
		return waiting, waiting >= 2
	})
	if reparented == nil {
		if err := gate.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		reparent, move := awaitResponse(t, reparents), awaitResponse(t, moves)
		t.Fatalf("reparent waited for a board move of the same issue; once the gate opened the reparent answered %d %s and the move %d %s",
			reparent.Code, reparent.Body.String(), move.Code, move.Body.String())
	}
	if reparented.Code != http.StatusOK {
		t.Fatalf("reparent beside a waiting board move of the same issue: %d %s", reparented.Code, reparented.Body.String())
	}
	if err := gate.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if response := awaitResponse(t, moves); response.Code != http.StatusOK {
		t.Fatalf("board move after the gate opened: %d %s", response.Code, response.Body.String())
	}
	issues := map[string]model.Issue{}
	for _, key := range keys {
		issues[key] = decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice"))
	}
	if got := issues[moving].Parent; got == nil || *got != before {
		t.Fatalf("reparent did not persist: %v", got)
	}
	if !(issues[after].Rank < issues[moving].Rank && issues[moving].Rank < issues[before].Rank) {
		t.Fatalf("board move did not put the issue between its neighbours: %q < %q < %q",
			issues[after].Rank, issues[moving].Rank, issues[before].Rank)
	}
}

// A status write appends to its issue's parent, so it locks the issue and that parent together, in
// owner lock order, as a board move locks its neighbours. A child shown above its parent on the
// board, with an issue moved between the two while the child's status is written, therefore never
// has the move holding the parent while the status write holds the child.
func TestStatusWriteDoesNotDeadlockWithBoardMoveBetweenTheIssueAndItsParent(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 3)
	parent, child, moving := keys[0], keys[1], keys[2]
	requireOwnerLockOrder(t, database, parent, child, moving)
	if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, parent, child); err != nil {
		t.Fatal(err)
	}
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{
		"rank": map[string]string{"before": parent},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("rank the child above its parent: %d %s", response.Code, response.Body.String())
	}
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), gate, store.IssueOwner(child)); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "todo"}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moving, map[string]any{
			"rank": map[string]string{"after": child, "before": parent},
		}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 2)
	if err := gate.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if response := awaitResponse(t, responses); response.Code != http.StatusOK {
			t.Errorf("status write beside a board move between the issue and its parent: %d %s", response.Code, response.Body.String())
		}
	}
	issues := map[string]model.Issue{}
	for _, key := range keys {
		issues[key] = decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice"))
	}
	if issues[child].Status != "todo" {
		t.Fatalf("status write did not persist: %s", issues[child].Status)
	}
	if !(issues[child].Rank < issues[moving].Rank && issues[moving].Rank < issues[parent].Rank) {
		t.Fatalf("board move did not put the issue between its neighbours: %q < %q < %q",
			issues[child].Rank, issues[moving].Rank, issues[parent].Rank)
	}
}

// A reparent locks the issue's old parent together with the issue and its new parent, in owner
// lock order. Moving an issue up to its grandparent while its old parent's status is written
// therefore never has the reparent holding the grandparent while the status write holds the old
// parent.
func TestReparentToGrandparentDoesNotDeadlockWithAStatusWriteOnTheOldParent(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 3)
	grandparent, parent, child := keys[0], keys[1], keys[2]
	requireOwnerLockOrder(t, database, grandparent, parent, child)
	for _, link := range [][2]string{{parent, grandparent}, {child, parent}} {
		if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, link[1], link[0]); err != nil {
			t.Fatal(err)
		}
	}
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), gate, store.IssueOwner(grandparent)); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"parent": grandparent}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+parent, map[string]string{"status": "todo"}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 2)
	if err := gate.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if response := awaitResponse(t, responses); response.Code != http.StatusOK {
			t.Errorf("reparent to the grandparent beside a status write on the old parent: %d %s", response.Code, response.Body.String())
		}
	}
	if issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child, nil, "alice")); issue.Parent == nil || *issue.Parent != grandparent {
		t.Fatalf("reparent did not persist: %v", issue.Parent)
	}
	if issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+parent, nil, "alice")); issue.Status != "todo" {
		t.Fatalf("status write did not persist: %s", issue.Status)
	}
}

// A status write reads its issue's parent before it locks the pair, and a reparent of the issue
// can commit in between. It then takes its locks again for the parent that stands; a parent that
// moves at every attempt is refused with 409 PARENT_CONTENDED and nothing applied, never locked
// out of owner lock order.
func TestStatusWriteRefusesAParentThatMovesAtEveryAttempt(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 4)
	first, second, third, child := keys[0], keys[1], keys[2], keys[3]
	requireOwnerLockOrder(t, database, first, second, third, child)
	if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, first, child); err != nil {
		t.Fatal(err)
	}
	childGate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer childGate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), childGate, store.IssueOwner(child)); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "todo"}, "alice")
	}()
	waitForDatabaseLocks(t, childGate, 1)
	parentGate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer parentGate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), parentGate, store.IssueOwner(second)); err != nil {
		t.Fatal(err)
	}
	if _, err := childGate.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, second, child); err != nil {
		t.Fatal(err)
	}
	if err := childGate.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForDatabaseLocks(t, parentGate, 1)
	if _, err := parentGate.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, third, child); err != nil {
		t.Fatal(err)
	}
	if err := parentGate.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	response := awaitResponse(t, responses)
	if response.Code != http.StatusConflict {
		t.Fatalf("status write whose parent moved at every attempt: %d %s", response.Code, response.Body.String())
	}
	if refusal := decodeBody[struct {
		Code string `json:"code"`
	}](t, response); refusal.Code != "PARENT_CONTENDED" {
		t.Fatalf("refusal = %s, want PARENT_CONTENDED", response.Body.String())
	}
	issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child, nil, "alice"))
	if issue.Status == "todo" || issue.Parent == nil || *issue.Parent != third {
		t.Fatalf("the refused write applied something: status %s, parent %v", issue.Status, issue.Parent)
	}
}

func TestChildCreateWithoutBlockersDoesNotWaitOnParentRow(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	parent := createListedIssues(t, handler, "CORE", 1)[0]
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), gate, store.IssueOwner(parent)); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "CORE", "title": "Child while parent is busy", "parent": parent, "force": true,
		}, "alice")
	}()
	response := awaitResponse(t, responses)
	if response.Code != http.StatusCreated {
		t.Fatalf("child with a busy parent: %d %s", response.Code, response.Body.String())
	}
	if actual := decodeBody[model.Issue](t, response).Parent; actual == nil || *actual != parent {
		t.Fatalf("created parent = %v, want %s", actual, parent)
	}
}

func TestConcurrentThreeWayDependenciesDoNotCommitCycle(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	keys := createListedIssues(t, handler, "CORE", 3)
	for round := range 20 {
		for _, key := range keys {
			response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"blocked_by": []string{}}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("clear round %d: %d %s", round, response.Code, response.Body.String())
			}
		}
		start := make(chan struct{})
		responses := make(chan *httptest.ResponseRecorder, 3)
		for index, key := range keys {
			go func() {
				<-start
				responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
					"blocked_by": []string{keys[(index+1)%3]},
				}, "alice")
			}()
		}
		close(start)
		successes, refused := 0, 0
		for range 3 {
			response := awaitResponse(t, responses)
			switch {
			case response.Code == http.StatusOK:
				successes++
			case response.Code == http.StatusConflict && strings.Contains(response.Body.String(), `"code":"DEPENDENCY_CYCLE"`):
				refused++
			default:
				t.Fatalf("ring round %d: %d %s", round, response.Code, response.Body.String())
			}
		}
		edges := 0
		for index, key := range keys {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read ring: %d %s", response.Code, response.Body.String())
			}
			targets := decodeBody[model.Issue](t, response).BlockedBy
			if slices.Equal(targets, []string{keys[(index+1)%3]}) {
				edges++
			} else if len(targets) != 0 {
				t.Fatalf("unexpected ring edge: %s -> %v", key, targets)
			}
		}
		if successes != 2 || refused != 1 || edges != 2 {
			t.Fatalf("ring round %d: successes=%d refusals=%d committed edges=%d", round, successes, refused, edges)
		}
	}
}

// A board move takes the owner locks of its rank neighbours with every other issue it names, in one
// lock order (store.LockOwners), so while it waits for its gated anchor it holds its other
// neighbour, which sorts first. A status write on that neighbour waits for the move and finishes
// once the gate opens; a dependency write naming the neighbour finishes while the move still waits.
func TestBoardMoveStatusAndDependencyWriteDoNotDeadlock(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 6)
	anchor, parent, moving, neighbor, dependent := keys[1], keys[2], keys[3], keys[4], keys[5]
	requireOwnerLockOrder(t, database, neighbor, anchor)
	if _, err := database.Pool.Exec(context.Background(), `
		update issues set parent_key = $1 where key = any($2::text[])
	`, parent, []string{moving, neighbor}); err != nil {
		t.Fatal(err)
	}
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), gate, store.IssueOwner(anchor)); err != nil {
		t.Fatal(err)
	}
	moves := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		moves <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moving, map[string]any{
			"rank": map[string]string{"after": anchor, "before": neighbor}, "status": "todo",
		}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 1)
	statusWrites := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		statusWrites <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+neighbor, map[string]string{"status": "todo"}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 2)
	dependencyWrites := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		dependencyWrites <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+dependent, map[string]any{"blocked_by": []string{neighbor}}, "alice")
	}()
	if response := awaitResponse(t, dependencyWrites); response.Code != http.StatusOK {
		t.Fatalf("dependency write beside a waiting board move: %d %s", response.Code, response.Body.String())
	}
	if err := gate.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if response := awaitResponse(t, moves); response.Code != http.StatusOK || decodeBody[model.Issue](t, response).Status != "todo" {
		t.Fatalf("board move: %d %s", response.Code, response.Body.String())
	}
	if response := awaitResponse(t, statusWrites); response.Code != http.StatusOK || decodeBody[model.Issue](t, response).Status != "todo" {
		t.Fatalf("status write on the board move's neighbour: %d %s", response.Code, response.Body.String())
	}
}

func TestDependencyWaitDoesNotHoldIssueRankOrNumberLocks(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 3)
	other := createListedIssues(t, handler, "SIDE", 2)
	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := lockProjectIssueDependencies(context.Background(), gate, "CORE"); err != nil {
		t.Fatal(err)
	}
	waiting := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		waiting <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{
			"blocked_by": []string{keys[1]}, "rank": map[string]string{"after": keys[1]},
		}, "alice")
	}()
	go func() {
		waiting <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "CORE", "title": "Waiting dependent", "blocked_by": []string{keys[1]}, "force": true,
		}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 2)
	for _, write := range []struct {
		method string
		path   string
		body   map[string]any
		status int
	}{
		{http.MethodPatch, "/api/v1/issues/" + keys[0], map[string]any{"status": "todo"}, http.StatusOK},
		{http.MethodPatch, "/api/v1/issues/" + keys[2], map[string]any{"rank": map[string]string{"after": keys[1]}}, http.StatusOK},
		{http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Independent root", "force": true}, http.StatusCreated},
		{http.MethodPatch, "/api/v1/issues/" + other[0], map[string]any{"blocked_by": []string{other[1]}}, http.StatusOK},
	} {
		responses := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			responses <- dispatchRequest(t, handler, write.method, write.path, write.body, "alice")
		}()
		response := awaitResponse(t, responses)
		if response.Code != write.status {
			t.Fatalf("unrelated write during dependency wait: %s %s: %d %s", write.method, write.path, response.Code, response.Body.String())
		}
	}
	if err := gate.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		response := awaitResponse(t, waiting)
		if response.Code != http.StatusOK && response.Code != http.StatusCreated {
			t.Fatalf("dependency write after release: %d %s", response.Code, response.Body.String())
		}
		if got := decodeBody[model.Issue](t, response).BlockedBy; !slices.Equal(got, []string{keys[1]}) {
			t.Fatalf("dependency write lost its target: %v", got)
		}
	}
}

func requireOwnerLockOrder(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select key from unnest($1::text[]) as key order by hashtext('issue:' || key)
	`, keys)
	if err != nil {
		t.Fatalf("order the issues by owner lock: %v", err)
	}
	ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("order the issues by owner lock: %v", err)
	}
	if !slices.Equal(ordered, keys) {
		t.Fatalf("the scenario wants issues %v in owner lock order, but store.LockOwners takes them as %v", keys, ordered)
	}
}

// A PATCH that resends an issue's blocker set changes no delivery-rank input, so the issue's rank
// revision stays where it was. Removing a blocker does change one, and advances it.
// If this test fails because it is brittle, delete it.
func TestIssuePatchKeepsRankRevisionForAnUnchangedBlockerSet(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 3)
	patch := func(body map[string]any) {
		t.Helper()
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("patch %v: %d %s", body, response.Code, response.Body.String())
		}
	}
	revision := func() int64 {
		t.Helper()
		var value int64
		if err := database.Pool.QueryRow(context.Background(), `select `+store.IssueRankRevisionOf("$1"), keys[0]).Scan(&value); err != nil {
			t.Fatalf("read the rank revision: %v", err)
		}
		return value
	}
	patch(map[string]any{"blocked_by": []string{keys[1], keys[2]}})
	before := revision()
	patch(map[string]any{"title": "Renamed with the same blockers", "blocked_by": []string{keys[2], keys[1]}})
	if got := revision(); got != before {
		t.Fatalf("unchanged blocker set assertion: rank revision %d became %d", before, got)
	}
	patch(map[string]any{"blocked_by": []string{keys[1]}})
	if got := revision(); got <= before {
		t.Fatalf("removing a blocker left the rank revision at %d (was %d)", got, before)
	}
}
