package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type rankedIssue struct {
	Key  string `json:"key"`
	Rank string `json:"rank"`
}

func TestPatchIssueRankPlacesCardBetweenProjectNeighbors(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, project := range []string{"TEST", "OTHER"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	create := func(project, title string) rankedIssue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": title, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[rankedIssue](t, response)
	}
	first := create("TEST", "First")
	second := create("TEST", "Second")
	third := create("TEST", "Third")
	if !(first.Rank < second.Rank && second.Rank < third.Rank) {
		t.Fatalf("new issue ranks = first=%q second=%q third=%q, want creation order", first.Rank, second.Rank, third.Rank)
	}
	other := create("OTHER", "Other")

	patchRank := func(key string, input map[string]any) rankedIssue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, input, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("patch %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		return decodeBody[rankedIssue](t, response)
	}

	third = patchRank(third.Key, map[string]any{"rank": map[string]string{"before": first.Key}})
	if !(third.Rank < first.Rank) {
		t.Fatalf("before rank %q must precede first %q", third.Rank, first.Rank)
	}
	first = patchRank(first.Key, map[string]any{"rank": map[string]string{"after": second.Key}})
	if !(second.Rank < first.Rank) {
		t.Fatalf("after rank %q must follow second %q", first.Rank, second.Rank)
	}
	second = patchRank(second.Key, map[string]any{"rank": map[string]string{
		"after": third.Key, "before": first.Key,
	}})
	if !(third.Rank < second.Rank && second.Rank < first.Rank) {
		t.Fatalf("both-neighbor rank order = third=%q second=%q first=%q", third.Rank, second.Rank, first.Rank)
	}

	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+second.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("list issue events: status=%d body=%s", events.Code, events.Body.String())
	}
	storedEvents := decodeBody[[]model.Event](t, events)
	if len(storedEvents) == 0 {
		t.Fatal("rank update produced no event")
	}
	last := storedEvents[len(storedEvents)-1]
	payload, ok := last.Payload.(map[string]any)
	if !ok || last.Type != "issue.updated" || payload["rank"] != second.Rank {
		t.Fatalf("rank event = %#v, want issue.updated with rank %q", last, second.Rank)
	}

	if moved := patchRank(first.Key, map[string]any{"rank": map[string]string{"after": other.Key}}); !(other.Rank < moved.Rank) {
		t.Fatalf("a move after %s of another project gave rank %q, not above its %q", other.Key, moved.Rank, other.Rank)
	}

	for _, input := range []map[string]any{
		{"rank": map[string]string{"before": "MISSING-1"}},
		{"rank": map[string]string{"after": first.Key}},
	} {
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+first.Key, input, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"RANK_INPUT"`) {
			t.Fatalf("invalid rank input: status=%d body=%s", response.Code, response.Body.String())
		}
	}
}

func TestPatchIssueRankAllocatesDistinctRanksForSequentialMovesIntoSameGap(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string) rankedIssue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": title, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[rankedIssue](t, response)
	}
	first := create("First")
	second := create("Second")
	third := create("Third")
	fourth := create("Fourth")
	moveIntoGap := func(issue rankedIssue) rankedIssue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"rank": map[string]string{"after": first.Key, "before": second.Key},
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("move %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
		}
		return decodeBody[rankedIssue](t, response)
	}
	third = moveIntoGap(third)
	fourth = moveIntoGap(fourth)

	ranks := []string{first.Rank, second.Rank, third.Rank, fourth.Rank}
	sort.Strings(ranks)
	for index := 1; index < len(ranks); index++ {
		if ranks[index-1] >= ranks[index] {
			t.Fatalf("ranks must be distinct and strictly ordered: %#v", ranks)
		}
	}
	if !(first.Rank < third.Rank && third.Rank < second.Rank) {
		t.Fatalf("third rank %q must remain between %q and %q", third.Rank, first.Rank, second.Rank)
	}
	if !(first.Rank < fourth.Rank && fourth.Rank < second.Rank) {
		t.Fatalf("fourth rank %q must remain between %q and %q", fourth.Rank, first.Rank, second.Rank)
	}
}

// Each move runs on a connection of its own, and the wait watches those two backends
// (storetest.WaitForEachQueuedBehind), so the rank lock is released only once both moves have
// queued behind it, and no other session queued there is taken for one of them.
func TestPatchIssueRankSerializesConcurrentMovesIntoSameGap(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string) rankedIssue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": title, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[rankedIssue](t, response)
	}
	first := create("First")
	second := create("Second")
	third := create("Third")
	fourth := create("Fourth")

	ctx := context.Background()
	lock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin rank allocation lock: %v", err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, "TEST"); err != nil {
		t.Fatalf("lock project rank allocation: %v", err)
	}

	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	moving := make([]uint32, 0, 2)
	for _, issue := range []rankedIssue{third, fourth} {
		moveHandler, pid := oneConnectionHandler(t, deps)
		moving = append(moving, pid)
		go func(issue rankedIssue) {
			<-start
			responses <- dispatchRequest(t, moveHandler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
				"rank": map[string]string{"after": first.Key, "before": second.Key},
			}, "alice")
		}(issue)
	}
	close(start)
	storetest.WaitForEachQueuedBehind(t, lock, moving[0], moving[1:]...)
	if err := lock.Commit(ctx); err != nil {
		t.Fatalf("release rank allocation lock: %v", err)
	}

	moved := make([]rankedIssue, 0, 2)
	for range 2 {
		response := awaitResponse(t, responses)
		if response.Code != http.StatusOK {
			t.Fatalf("move into shared gap: status=%d body=%s", response.Code, response.Body.String())
		}
		moved = append(moved, decodeBody[rankedIssue](t, response))
	}
	ranks := []string{first.Rank, second.Rank, moved[0].Rank, moved[1].Rank}
	sort.Strings(ranks)
	for index := 1; index < len(ranks); index++ {
		if ranks[index-1] >= ranks[index] {
			t.Fatalf("concurrent ranks must be distinct and strictly ordered: %#v", ranks)
		}
	}
}

// The create runs on a connection of its own, and the wait watches its backend
// (storetest.WaitForQueuedBehind), so the lock is released only once the create has queued behind
// it, and no other session queued there is taken for it.
func TestCreateIssueWaitsForProjectRankAllocationLock(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}

	ctx := context.Background()
	lock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin rank allocation lock: %v", err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, "TEST"); err != nil {
		t.Fatalf("lock project rank allocation: %v", err)
	}

	createHandler, createPID := oneConnectionHandler(t, deps)
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- dispatchRequest(t, createHandler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": "Blocked issue", "force": true,
		}, "alice")
	}()
	if response, early := storetest.WaitForQueuedBehind(t, lock, createPID, responses); early {
		t.Fatalf("the create answered %d %s before it queued behind the project's rank allocation lock", response.Code, response.Body.String())
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatalf("release rank allocation lock: %v", err)
	}
	response := awaitResponse(t, responses)
	if response.Code != http.StatusCreated {
		t.Fatalf("create after rank allocation lock: status=%d body=%s", response.Code, response.Body.String())
	}
}

// TestNewChildRanksBelowItsParent: a new issue under a same-project parent takes the rank right
// after that parent's lowest-ranked open descendant in the project, or right below the parent
// when none is open. The subtree walk includes open descendants below done issues.
// Creation leaves existing ranks unchanged, including manual board moves.
// A parent at the end of the board takes its child at the end. A child under another project's
// parent goes after its own project's last issue, as an issue with no parent does.
func TestNewChildRanksBelowItsParent(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, project := range []string{"TEST", "OTHER"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	create := func(project, title, parent string) rankedIssue {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[rankedIssue](t, response)
	}
	parent := create("TEST", "Parent", "")
	follower := create("TEST", "Follower", "")
	last := create("TEST", "Last", "")

	child := create("TEST", "Child", parent.Key)
	if !(parent.Rank < child.Rank && child.Rank < follower.Rank) {
		t.Fatalf("child rank %q, want between its parent %q and the follower %q", child.Rank, parent.Rank, follower.Rank)
	}
	grandchild := create("TEST", "Grandchild", child.Key)
	if !(child.Rank < grandchild.Rank && grandchild.Rank < follower.Rank) {
		t.Fatalf("grandchild rank %q, want between its parent %q and the follower %q", grandchild.Rank, child.Rank, follower.Rank)
	}
	second := create("TEST", "Second child", parent.Key)
	if !(grandchild.Rank < second.Rank && second.Rank < follower.Rank) {
		t.Fatalf("second child rank %q, want between the first child's subtree, last %q, and the follower %q", second.Rank, grandchild.Rank, follower.Rank)
	}
	underLast := create("TEST", "Under the last", last.Key)
	if !(last.Rank < underLast.Rank) {
		t.Fatalf("child of the last issue rank %q, want after its parent %q", underLast.Rank, last.Rank)
	}

	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
	}
	issues := decodeBody[[]rankedIssue](t, listed)
	want := []string{parent.Key, child.Key, grandchild.Key, second.Key, follower.Key, last.Key, underLast.Key}
	if len(issues) != len(want) {
		t.Fatalf("listed issues = %#v, want %d rows", issues, len(want))
	}
	for index, key := range want {
		if issues[index].Key != key {
			t.Fatalf("listed issue %d = %s, want %s (%#v)", index, issues[index].Key, key, issues)
		}
	}

	other := create("OTHER", "Other", "")
	foreign := create("OTHER", "Under TEST's parent", parent.Key)
	if !(other.Rank < foreign.Rank) {
		t.Fatalf("child of another project's parent rank %q, want after its own project's last issue %q", foreign.Rank, other.Rank)
	}
	afterForeign := create("TEST", "After the foreign child", parent.Key)
	if !(second.Rank < afterForeign.Rank && afterForeign.Rank < follower.Rank) {
		t.Fatalf("child after a foreign descendant rank %q, want between the last local descendant %q and follower %q", afterForeign.Rank, second.Rank, follower.Rank)
	}

	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{
		"rank": map[string]string{"after": afterForeign.Key, "before": follower.Key},
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("move the older child: status=%d body=%s", response.Code, response.Body.String())
	}
	child = decodeBody[rankedIssue](t, response)
	if !(afterForeign.Rank < child.Rank && child.Rank < follower.Rank) {
		t.Fatalf("moved child rank %q, want between the newest child %q and follower %q", child.Rank, afterForeign.Rank, follower.Rank)
	}
	afterMove := create("TEST", "After the moved child", parent.Key)
	if !(child.Rank < afterMove.Rank && afterMove.Rank < follower.Rank) {
		t.Fatalf("child after a rank move %q, want between the lowest-ranked descendant %q and follower %q", afterMove.Rank, child.Rank, follower.Rank)
	}
}

// TestNewChildPlaceSkipsDoneIssues checks placement around done descendants, traversal through
// them, parent fallback, and preservation of existing ranks after manual board moves.
// It compares stored rank strings because the list orders issues by status before rank.
func TestNewChildPlaceSkipsDoneIssues(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "TEST", "OTHER")
	readBoard := func() map[string]string {
		t.Helper()
		listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
		}
		ranks := map[string]string{}
		for _, issue := range decodeBody[[]rankedIssue](t, listed) {
			ranks[issue.Key] = issue.Rank
		}
		return ranks
	}
	// board is each issue's rank as the board held it right after the last create.
	var board map[string]string
	// create files an issue in project, under parent when one is named, and fails when the create
	// changed the rank of any issue already on the board.
	create := func(project, title, parent string) string {
		t.Helper()
		before := readBoard()
		body := map[string]any{"project": project, "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		created := decodeBody[rankedIssue](t, response)
		board = readBoard()
		if board[created.Key] != created.Rank {
			t.Fatalf("board after creating %s at %q = %#v, want the board before it %#v and the new issue", created.Key, created.Rank, board, before)
		}
		for key, rank := range before {
			if board[key] != rank {
				t.Fatalf("creating %s moved %s from rank %q to %q", created.Key, key, rank, board[key])
			}
		}
		return created.Key
	}
	placed := func(key, above, below string) {
		t.Helper()
		if !(board[above] < board[key] && board[key] < board[below]) {
			t.Fatalf("%s rank %q, want between %s %q and %s %q", key, board[key], above, board[above], below, board[below])
		}
	}

	// A done issue at the bottom of the subtree anchors nothing: the child goes after the
	// lowest-ranked open one, above the done one.
	lastDoneParent := create("TEST", "Parent of a done last child", "")
	lastDoneFollower := create("TEST", "After the parent of a done last child", "")
	openChild := create("TEST", "Open child", lastDoneParent)
	doneLast := create("TEST", "Done last child", lastDoneParent)
	placed(doneLast, openChild, lastDoneFollower)
	closeIssue(t, handler, doneLast)
	aboveDone := create("TEST", "Child after the open child", lastDoneParent)
	placed(aboveDone, openChild, doneLast)

	// The walk goes through a done child to the open issues under it: an open grandchild under a
	// done child, at the bottom of the subtree, anchors.
	throughParent := create("TEST", "Parent of a done child with an open child", "")
	throughFollower := create("TEST", "After the parent of a done child with an open child", "")
	firstChild := create("TEST", "Open first child", throughParent)
	doneChild := create("TEST", "Done child with an open child", throughParent)
	openGrandchild := create("TEST", "Open grandchild under the done child", doneChild)
	placed(doneChild, firstChild, openGrandchild)
	placed(openGrandchild, doneChild, throughFollower)
	closeIssue(t, handler, doneChild)
	belowGrandchild := create("TEST", "Child after the open grandchild", throughParent)
	placed(belowGrandchild, openGrandchild, throughFollower)

	// With every issue under the parent in the project done, the child goes right below its
	// parent, above the done ones; an open child of it in another project changes nothing.
	allDoneParent := create("TEST", "Parent whose issues in the project are all done", "")
	allDoneFollower := create("TEST", "After the parent whose issues are all done", "")
	doneFirst := create("TEST", "Done child", allDoneParent)
	doneGrandchild := create("TEST", "Done grandchild", doneFirst)
	create("OTHER", "Open child in another project", allDoneParent)
	placed(doneGrandchild, doneFirst, allDoneFollower)
	closeIssue(t, handler, doneGrandchild)
	closeIssue(t, handler, doneFirst)
	belowParent := create("TEST", "Child right below its parent", allDoneParent)
	placed(belowParent, allDoneParent, doneFirst)

	// A create keeps a board move a person made: the child goes after the open child the person
	// moved to the bottom of the open ones, not after the child made last, and the moved child
	// keeps the rank the move gave it.
	movedParent := create("TEST", "Parent of a moved child", "")
	movedFollower := create("TEST", "After the parent of a moved child", "")
	moved := create("TEST", "Child a person moves down", movedParent)
	staying := create("TEST", "Child that stays", movedParent)
	doneBelow := create("TEST", "Done child below the moved one", movedParent)
	placed(doneBelow, staying, movedFollower)
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{
		"rank": map[string]string{"after": staying, "before": doneBelow},
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("move %s: status=%d body=%s", moved, response.Code, response.Body.String())
	}
	movedRank := decodeBody[rankedIssue](t, response).Rank
	closeIssue(t, handler, doneBelow)
	afterMoved := create("TEST", "Child after the moved child", movedParent)
	if board[moved] != movedRank {
		t.Fatalf("moved child %s rank %q after the create, want %q, the rank the move gave it", moved, board[moved], movedRank)
	}
	placed(moved, staying, doneBelow)
	placed(afterMoved, moved, doneBelow)
}

func TestListIssuesOrdersStatusColumnsThenRank(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string) rankedIssue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": title, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[rankedIssue](t, response)
	}
	triage := create("Triage")
	todoFirst := create("Todo first")
	todoSecond := create("Todo second")
	done := create("Done")
	for key, status := range map[string]string{
		todoFirst.Key:  "todo",
		todoSecond.Key: "todo",
		done.Key:       "done",
	} {
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": status}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("set %s status: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+todoSecond.Key, map[string]any{
		"rank": map[string]string{"before": todoFirst.Key},
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("reorder todo: status=%d body=%s", response.Code, response.Body.String())
	}

	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
	}
	issues := decodeBody[[]rankedIssue](t, listed)
	want := []string{triage.Key, todoSecond.Key, todoFirst.Key, done.Key}
	if len(issues) != len(want) {
		t.Fatalf("listed issues = %#v, want %d rows", issues, len(want))
	}
	for index, key := range want {
		if issues[index].Key != key {
			t.Fatalf("listed issue %d = %s, want %s (%#v)", index, issues[index].Key, key, issues)
		}
	}
}

// TestIssueRanksStayOrderedPastLowercaseDigitsAndProductionShapedMoves creates enough issues by
// plain append (no rank input) that a rank must carry a lowercase digit, and checks that
// Postgres's own "order by rank" agrees with the byte-order comparison the rank field assumes
// everywhere it sorts issues. It then exercises every shape a PATCH .../issues/{key}
// {"rank": ...} body can take -- {} (move to the project's end), {after} alone, {before}
// alone, both neighbors, and neighbors that are themselves byte-wise prefixes of each other
// (the shape the pre-existing append rule always produced) -- against ranks that already carry
// a lowercase digit, asserting the project's list order after each move.
func TestIssueRanksStayOrderedPastLowercaseDigitsAndProductionShapedMoves(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)

	// This test's whole point is a database whose default collation disagrees with byte order
	// on a lowercase digit. On a database whose default already is byte order, it would pass
	// with or without migration 0049, proving nothing.
	var collationIsNotByteOrder bool
	if err := database.Pool.QueryRow(context.Background(), `select 'a' < 'B'`).Scan(&collationIsNotByteOrder); err != nil {
		t.Fatalf("check the test database's default collation: %v", err)
	}
	if !collationIsNotByteOrder {
		t.Fatal(`this test's database already orders "a" after "B" (byte order: select 'a' < 'B' is false), so it cannot tell migration 0049's collate "C" apart from no fix at all; run it against a database whose default collation is not already byte order (e.g. en_US.utf8, Postgres's own default)`)
	}

	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "RANKORD", "name": "Rank Ordering",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string) rankedIssue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "RANKORD", "title": title, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[rankedIssue](t, response)
	}

	const issueCount = 40
	issues := make([]rankedIssue, issueCount)
	for i := range issues {
		issues[i] = create(fmt.Sprintf("Issue %d", i))
	}

	rows, err := database.Pool.Query(context.Background(), `select rank from issues where project_key = $1 order by rank`, "RANKORD")
	if err != nil {
		t.Fatalf("read ranked issues: %v", err)
	}
	defer rows.Close()
	var ranks []string
	for rows.Next() {
		var rank string
		if err := rows.Scan(&rank); err != nil {
			t.Fatalf("scan rank: %v", err)
		}
		ranks = append(ranks, rank)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ranked issues: %v", err)
	}
	if len(ranks) != issueCount {
		t.Fatalf("got %d ranks, want %d", len(ranks), issueCount)
	}
	for i := 1; i < len(ranks); i++ {
		if !(ranks[i-1] < ranks[i]) {
			t.Fatalf("Postgres's rank order disagrees with Go byte order at index %d: %q then %q (full order: %v)", i, ranks[i-1], ranks[i], ranks)
		}
	}

	patchRank := func(key string, rank map[string]string) rankedIssue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"rank": rank}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("move %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		return decodeBody[rankedIssue](t, response)
	}
	assertRelativeOrder := func(want ...string) {
		t.Helper()
		listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=RANKORD", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
		}
		positions := map[string]int{}
		for index, issue := range decodeBody[[]rankedIssue](t, listed) {
			positions[issue.Key] = index
		}
		for i := 1; i < len(want); i++ {
			if positions[want[i-1]] >= positions[want[i]] {
				t.Fatalf("want %s before %s in project order, got positions %#v", want[i-1], want[i], positions)
			}
		}
	}

	// issues[6]'s rank ("a") is the first of the 40 to carry a lowercase digit.
	if !strings.ContainsAny(issues[6].Rank, "abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("issue 6's rank %q should already carry a lowercase digit", issues[6].Rank)
	}

	// rank:{} moves an issue to the project's end (lastProjectRank, no before/after).
	issues[0] = patchRank(issues[0].Key, map[string]string{})
	assertRelativeOrder(issues[39].Key, issues[0].Key)

	// rank:{after} alone, anchored on a lowercase-ranked neighbor: open-ended toward the end.
	issues[1] = patchRank(issues[1].Key, map[string]string{"after": issues[6].Key})
	assertRelativeOrder(issues[6].Key, issues[1].Key, issues[7].Key)

	// rank:{before} alone, anchored on the same lowercase-ranked neighbor: open-ended toward
	// the start.
	issues[2] = patchRank(issues[2].Key, map[string]string{"before": issues[6].Key})
	assertRelativeOrder(issues[5].Key, issues[2].Key, issues[6].Key)

	// Both neighbors lowercase-ranked: the two moves above left issues[1] and issues[0] each
	// carrying a lowercase digit.
	if !strings.ContainsAny(issues[1].Rank, "abcdefghijklmnopqrstuvwxyz") || !strings.ContainsAny(issues[0].Rank, "abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("both anchors should carry a lowercase digit: %q, %q", issues[1].Rank, issues[0].Rank)
	}
	issues[3] = patchRank(issues[3].Key, map[string]string{"after": issues[1].Key, "before": issues[0].Key})
	assertRelativeOrder(issues[1].Key, issues[3].Key, issues[7].Key)

	// Neighbors that are byte-wise prefixes of each other -- the shape the pre-existing append
	// rule always produced (prev + "U") -- exercising Between's common == len(prev) branch.
	prefixParent, prefixChild := create("Prefix parent"), create("Prefix child")
	const prefixParentRank = "00000000000000000100"
	for key, rank := range map[string]string{prefixParent.Key: prefixParentRank, prefixChild.Key: prefixParentRank + "U"} {
		if _, err := database.Pool.Exec(context.Background(), `update issues set rank = $1 where key = $2`, rank, key); err != nil {
			t.Fatalf("seed production-shaped rank for %s: %v", key, err)
		}
	}
	moved := create("Moved between prefixed neighbors")
	moved = patchRank(moved.Key, map[string]string{"after": prefixParent.Key, "before": prefixChild.Key})
	if !(prefixParentRank < moved.Rank && moved.Rank < prefixParentRank+"U") {
		t.Fatalf("moved rank %q must sit between %q and %q", moved.Rank, prefixParentRank, prefixParentRank+"U")
	}
	assertRelativeOrder(prefixParent.Key, moved.Key, prefixChild.Key)
}
