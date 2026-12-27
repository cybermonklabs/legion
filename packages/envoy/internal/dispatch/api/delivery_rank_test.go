package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestDeliveryRankRouteOrdersTheLineInOneBandWithoutWriting(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	key := brokerTestProject
	p1 := rig.issue(t, key, "P1 starting issue lower on the board", map[string]any{"priority": 1})
	p3 := rig.issue(t, key, "P3 starting issue higher on the board", map[string]any{"priority": 3})
	older := rig.issue(t, key, "Older returned issue", map[string]any{"priority": 3})
	newer := rig.issue(t, key, "Newer returned issue", map[string]any{"priority": 1})
	setBoardRank(t, rig.database, p3, "a")
	setBoardRank(t, rig.database, p1, "b")
	request := deliveryRankRequest{Returned: []string{newer, older}, Starting: []string{p1, p3}}
	beforeSeq := func() deliveryrank.ReadSet {
		issues := map[string]int64{}
		for _, issue := range []string{p1, p3, older, newer} {
			issues[issue] = int64(issueLastSeq(t, rig.database, issue))
		}
		return deliveryrank.ReadSet{Issues: issues, Projects: map[string]int64{key: rankProjectSeq(t, rig.database, key)}}
	}
	before := beforeSeq()
	var eventCount int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events`).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/projects/" + key + "/delivery-rank"
			call := rig.caller.presenting(t, http.MethodPost, path, scopedToken, request)
			call.Header.Set("Idempotency-Key", "rank-"+version)
			response := rig.serve(call)
			answer := requireDeliveryRank(t, response, key, []deliveryrank.BandEntries{
				{Band: deliveryrank.All, Returned: []string{newer, older}, Starting: []string{p3, p1}},
			})
			if !reflect.DeepEqual(answer.ReadSet, before) || answer.HiddenInputs || answer.First != nil {
				t.Fatalf("rank inputs = %+v, hidden = %v, want %+v and no hidden inputs", answer.ReadSet, answer.HiddenInputs, before)
			}
		})
	}
	if after := beforeSeq(); !reflect.DeepEqual(before, after) {
		t.Fatalf("sequences changed: before %+v, after %+v", before, after)
	}
	var afterEvents, requestKeys int
	if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from events), (select count(*) from request_keys)`).Scan(&afterEvents, &requestKeys); err != nil {
		t.Fatal(err)
	}
	if afterEvents != eventCount || requestKeys != 0 {
		t.Fatalf("delivery rank changed the event count from %d to %d or stored request keys (%d)", eventCount, afterEvents, requestKeys)
	}
}

func TestDeliveryRankRouteNamesTheFirstWaitingKey(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	key := brokerTestProject
	lower := rig.issue(t, key, "Starting issue lower on the board", map[string]any{"priority": 1})
	higher := rig.issue(t, key, "Starting issue higher on the board", map[string]any{"priority": 3})
	older := rig.issue(t, key, "Older return", nil)
	newer := rig.issue(t, key, "Newer return", nil)
	setBoardRank(t, rig.database, higher, "a")
	setBoardRank(t, rig.database, lower, "b")
	for _, tc := range []struct {
		waiting  []string
		want     string
		standing string
	}{
		{[]string{higher, older, newer}, newer, "the returned keys in the order sent, before starting"},
		{[]string{newer, higher}, newer, "returned before starting in the one band"},
		{[]string{lower, higher}, higher, "the starting keys in board order"},
	} {
		response := rig.send(t, scopedToken, http.MethodPost, "/api/v2/projects/"+key+"/delivery-rank",
			deliveryRankRequest{Returned: []string{newer, older}, Starting: []string{lower, higher}, Waiting: tc.waiting})
		answer := requireDeliveryRank(t, response, key, []deliveryrank.BandEntries{
			{Band: deliveryrank.All, Returned: []string{newer, older}, Starting: []string{higher, lower}},
		})
		if answer.First == nil || *answer.First != tc.want {
			t.Errorf("waiting %v: %s; want first %s, %s", tc.waiting, response.Body.String(), tc.want, tc.standing)
		}
	}
}

func TestDeliveryRankRouteComparesHoldersWithoutUnreadableInputs(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	key := brokerTestProject
	waiter := rig.issue(t, key, "Waiting issue", nil)
	low := rig.issue(t, key, "Lower holder", nil)
	borrower := rig.issue(t, key, "Holder with higher inherited rank", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden holder lender", map[string]any{"blocked_by": []string{borrower}})
	for issue, rank := range map[string]string{hidden: "a", waiter: "m", borrower: "y", low: "z"} {
		setBoardRank(t, rig.database, issue, rank)
	}
	rig.makePrivate(t)
	seedExec(t, rig.database, "lender sequence", `update issues set last_seq = 800003123 where key = $1`, hidden)
	request := deliveryRankRequest{
		Returned: []string{low}, Starting: []string{waiter}, Holding: []string{borrower, low}, Waiting: []string{waiter},
	}
	response := rig.send(t, scopedToken, http.MethodPost, "/api/v2/projects/"+key+"/delivery-rank", request)
	got := requireDeliveryRank(t, response, key, []deliveryrank.BandEntries{
		{Band: deliveryrank.All, Returned: []string{low}, Starting: []string{waiter}},
	})
	want := []deliveryrank.Holder{{Issue: borrower, BelowFirst: true}, {Issue: low, BelowFirst: true}}
	if got.First == nil || *got.First != waiter || !reflect.DeepEqual(got.Holders, want) {
		t.Errorf("first %v, holders = %+v, want first %s and holders %+v", got.First, got.Holders, waiter, want)
	}
	if got.HiddenInputs || len(got.ReadSet.Issues) != 3 || len(got.ReadSet.Projects) != 1 ||
		got.ReadSet.Issues[borrower] != int64(issueLastSeq(t, rig.database, borrower)) {
		t.Errorf("read set = %+v, hidden = %t; want the three readable issues and one project, without hidden inputs", got.ReadSet, got.HiddenInputs)
	}
	for _, secret := range []string{hidden, privateTestProject, "Hidden holder lender", "800003123"} {
		if strings.Contains(response.Body.String(), secret) {
			t.Errorf("rank decision exposes %q: %s", secret, response.Body.String())
		}
	}
}

func TestDeliveryRankRouteDecidesA33LinkChain(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	project := brokerTestProject
	candidate := rig.issue(t, project, "Prerequisite", nil)
	middle := rig.issue(t, project, "Issue at the middle of the board", nil)
	previous := candidate
	for link := 1; link <= 33; link++ {
		previous = rig.issue(t, project, fmt.Sprintf("Dependent %d", link), map[string]any{"blocked_by": []string{previous}})
		setBoardRank(t, rig.database, previous, fmt.Sprintf("y%02d", link))
	}
	setBoardRank(t, rig.database, previous, "a")
	setBoardRank(t, rig.database, middle, "m")
	setBoardRank(t, rig.database, candidate, "z")
	request := deliveryRankRequest{Returned: []string{}, Starting: []string{middle, candidate}}
	response := rig.send(t, scopedToken, http.MethodPost, "/api/v2/projects/"+project+"/delivery-rank", request)
	answer := requireDeliveryRank(t, response, project,
		[]deliveryrank.BandEntries{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{candidate, middle}}})
	if !reflect.DeepEqual(answer.Holders, []deliveryrank.Holder{}) || answer.First != nil || !strings.Contains(response.Body.String(), `"first":null`) {
		t.Errorf("omitting holding and waiting must return an empty holders array and a null first, got %s", response.Body.String())
	}
	if len(answer.ReadSet.Issues) != 35 || answer.ReadSet.Issues[previous] == 0 {
		t.Fatalf("read set = %+v, want all 35 issues including the last dependent", answer.ReadSet)
	}
}

func TestDeliveryRankRouteReadsOnlyReadableInputs(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	key := brokerTestProject
	path := "/api/v2/projects/" + key + "/delivery-rank"
	candidate := rig.issue(t, key, "Prerequisite", nil)
	middle := rig.issue(t, key, "Issue at the middle of the board", nil)
	lender := rig.issue(t, privateTestProject, "Dependency lending its rank", map[string]any{"blocked_by": []string{candidate}})
	for issue, rank := range map[string]string{lender: "a", middle: "m", candidate: "z"} {
		setBoardRank(t, rig.database, issue, rank)
	}
	seedExec(t, rig.database, "lender sequence", `update issues set last_seq = 800001123 where key = $1`, lender)
	publicProjectSeq := rankProjectSeq(t, rig.database, privateTestProject)

	read := func() *httptest.ResponseRecorder {
		return rig.send(t, scopedToken, http.MethodPost, path, deliveryRankRequest{Returned: []string{}, Starting: []string{middle, candidate}})
	}
	want := []deliveryrank.BandEntries{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{candidate, middle}}}
	public := requireDeliveryRank(t, read(), key, want)
	if public.HiddenInputs || public.ReadSet.Issues[lender] != 800001123 || public.ReadSet.Projects[privateTestProject] != publicProjectSeq {
		t.Fatalf("public lender was not reported: %+v", public)
	}
	rig.makePrivate(t)
	seedExec(t, rig.database, "private lender project sequence", `update projects set last_seq = 800002123 where key = $1`, privateTestProject)
	response := read()
	private := requireDeliveryRank(t, response, key, []deliveryrank.BandEntries{
		{Band: deliveryrank.All, Returned: []string{}, Starting: []string{middle, candidate}},
	})
	if private.HiddenInputs || len(private.ReadSet.Projects) != 1 || len(private.ReadSet.Issues) != 2 {
		t.Fatalf("unreadable lender changed the read set: %+v", private)
	}
	for _, hidden := range []string{lender, privateTestProject, "800001123", "800002123"} {
		if bytes.Contains(response.Body.Bytes(), []byte(hidden)) {
			t.Errorf("rank answer exposes %q: %s", hidden, response.Body.String())
		}
	}
	authorized := requireDeliveryRank(t, rig.asPerson(t, http.MethodPost, path,
		deliveryRankRequest{Returned: []string{}, Starting: []string{middle, candidate}}), key, want)
	if authorized.HiddenInputs || authorized.ReadSet.Issues[lender] != 800001123 ||
		authorized.ReadSet.Projects[privateTestProject] != 800002123 {
		t.Fatalf("readable private lender was not reported: %+v", authorized)
	}
}

func TestDeliveryRankRouteRefusesBadInputAndWrongScope(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	key := brokerTestProject
	issue := rig.issue(t, key, "A candidate", nil)
	foreign := rig.issue(t, privateTestProject, "Candidate of another project", nil)
	tooMany := make([]string, deliveryrank.MaxCandidates+1)
	for i := range tooMany {
		tooMany[i] = key + "-" + strconv.Itoa(i+1)
	}
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/" + key + "/delivery-rank"
		for _, test := range []struct {
			name, body, code string
		}{
			{"malformed JSON", `{"returned":[`, "INVALID_JSON"},
			{"omitted array", `{"returned":[]}`, "INVALID_BODY"},
			{"null array", `{"returned":[],"starting":null}`, "INVALID_BODY"},
			{"non-array", `{"returned":{},"starting":[]}`, "INVALID_JSON"},
			{"bad key", `{"returned":["no key"],"starting":[]}`, "INVALID_BODY"},
			{"within one part", fmt.Sprintf(`{"returned":[%q,%q],"starting":[]}`, issue, issue), "INVALID_BODY"},
			{"across parts", fmt.Sprintf(`{"returned":[%q],"starting":[%q]}`, issue, issue), "INVALID_BODY"},
			{"null holding", `{"returned":[],"starting":[],"holding":null}`, "INVALID_BODY"},
			{"null uppercase holding", `{"returned":[],"starting":[],"HOLDING":null}`, "INVALID_BODY"},
			{"duplicate holding", fmt.Sprintf(`{"returned":[],"starting":[],"holding":[%q,%q]}`, issue, issue), "INVALID_BODY"},
			{"null waiting", `{"returned":[],"starting":[],"waiting":null}`, "INVALID_BODY"},
			{"null uppercase waiting", `{"returned":[],"starting":[],"WAITING":null}`, "INVALID_BODY"},
			{"waiting outside the line", fmt.Sprintf(`{"returned":[],"starting":[],"holding":[%q],"waiting":[%q]}`, issue, issue), "INVALID_BODY"},
			{"waiting key with no part", fmt.Sprintf(`{"returned":[%q],"starting":[],"waiting":["no key"]}`, issue), "INVALID_BODY"},
			{"duplicate waiting", fmt.Sprintf(`{"returned":[%q],"starting":[],"waiting":[%q,%q]}`, issue, issue, issue), "INVALID_BODY"},
		} {
			t.Run(version+"/"+test.name, func(t *testing.T) {
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(test.body))
				request.Header.Set("Content-Type", "application/json")
				assertRankRouteRefusal(t, rig.serve(withPerson(request, brokerTestPerson)), http.StatusBadRequest, test.code)
			})
		}
		valid := deliveryRankRequest{Returned: []string{issue}, Starting: []string{}}
		assertRankRouteRefusal(t, rig.serve(brokerRequest(t, http.MethodPost, path, valid, "", "")), http.StatusUnauthorized, "NO_IDENTITY")
		assertRankRouteRefusal(t, rig.send(t, namingToken, http.MethodPost, path, valid), http.StatusForbidden, "PROJECT_SCOPE")
		assertRankRouteRefusal(t, rig.asPerson(t, http.MethodPost, "/api/"+version+"/projects/NONE/delivery-rank", valid), http.StatusNotFound, "PROJECT_NOT_FOUND")
		assertRankRouteRefusal(t, rig.asPerson(t, http.MethodPost, path, deliveryRankRequest{Returned: []string{}, Starting: []string{}, Holding: tooMany}), http.StatusBadRequest, "CAP_EXCEEDED")
		unread := rig.send(t, scopedToken, http.MethodPost, path, deliveryRankRequest{Returned: []string{}, Starting: []string{issue}, Holding: []string{foreign}})
		if unread.Code != http.StatusOK || strings.Contains(unread.Body.String(), foreign) {
			t.Fatalf("foreign holder: %d %s", unread.Code, unread.Body.String())
		}
		out := decodeStrict[deliveryRankUnread](t, unread)
		if out.Project != key || out.Unread.Code != deliveryrank.RankInputMissing || out.Unread.Reason == "" || out.ReadAt.IsZero() {
			t.Fatalf("foreign holder: %s", unread.Body.String())
		}
		duplicate := rig.send(t, scopedToken, http.MethodPost, path,
			deliveryRankRequest{Returned: []string{}, Starting: []string{}, Holding: []string{foreign, foreign}})
		assertRankRouteRefusal(t, duplicate, http.StatusBadRequest, "INVALID_BODY")
		if strings.Contains(duplicate.Body.String(), foreign) {
			t.Fatalf("duplicate refusal exposes the foreign holder: %s", duplicate.Body.String())
		}
	}
}

func setBoardRank(t *testing.T, db *store.Store, issue, rank string) {
	t.Helper()
	seedExec(t, db, "the board rank of "+issue, `update issues set rank = $2 where key = $1`, issue, rank)
}

func rankProjectSeq(t *testing.T, db *store.Store, project string) int64 {
	t.Helper()
	var seq int64
	if err := db.Pool.QueryRow(t.Context(), `select last_seq from projects where key = $1`, project).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

func requireDeliveryRank(t *testing.T, response *httptest.ResponseRecorder, project string, bands []deliveryrank.BandEntries) deliveryRankDecision {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("rank decision: %d %s", response.Code, response.Body.String())
	}
	answer := decodeStrict[deliveryRankDecision](t, response)
	if answer.Project != project || answer.Setting != deliveryrank.BoardRankAlone || answer.ReadAt.IsZero() || !reflect.DeepEqual(answer.Bands, bands) {
		t.Fatalf("rank answer %s, want project %s, board_rank_alone, bands %+v and snapshot time", response.Body.String(), project, bands)
	}
	return answer
}

func assertRankRouteRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var refusal struct{ Code string }
	if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || response.Code != status || refusal.Code != code {
		t.Fatalf("refusal: %d %s, want %d %s", response.Code, response.Body.String(), status, code)
	}
}

type rankOrderPublication struct {
	Notify  bool
	Payload struct {
		Changed      []string               `json:"changed"`
		RankRevision int64                  `json:"rank_revision"`
		RankOrder    model.ProjectRankOrder `json:"rank_order"`
	}
}

func rankOrderPublications(t *testing.T, database *store.Store, project string) []rankOrderPublication {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select notify, payload from events
		where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
		order by seq`, project)
	if err != nil {
		t.Fatalf("read the order publications of %s: %v", project, err)
	}
	published, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rankOrderPublication, error) {
		var publication rankOrderPublication
		err := row.Scan(&publication.Notify, &publication.Payload)
		return publication, err
	})
	if err != nil {
		t.Fatalf("read the order publications of %s: %v", project, err)
	}
	return published
}

func requirePublishedOrder(t *testing.T, handler http.Handler, database *store.Store, what, project string, count int, keys ...string) {
	t.Helper()
	published := rankOrderPublications(t, database, project)
	if len(published) != count {
		t.Fatalf("after %s, %s holds %d order publications %+v, want %d", what, project, len(published), published, count)
	}
	if count == 0 {
		return
	}
	newest := published[count-1]
	if keys == nil {
		keys = []string{}
	}
	if !slices.Equal(newest.Payload.RankOrder.Keys, keys) {
		t.Errorf("after %s, %s published the order %v, want %v", what, project, newest.Payload.RankOrder.Keys, keys)
	}
	if newest.Notify || !slices.Equal(newest.Payload.Changed, []string{model.ProjectRankOrderField}) || newest.Payload.RankRevision != newest.Payload.RankOrder.Revision {
		t.Errorf("after %s, %s published %+v, want a quiet project.updated naming rank_order alone, its rank_revision the order's", what, project, newest)
	}
	if count > 1 && newest.Payload.RankOrder.Revision <= published[count-2].Payload.RankOrder.Revision {
		t.Errorf("after %s, %s published revision %d after %d, want it advanced", what, project, newest.Payload.RankOrder.Revision, published[count-2].Payload.RankOrder.Revision)
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+project+"/rank-order", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the rank order of %s: %d %s", project, response.Code, response.Body.String())
	}
	read := decodeBody[projectRankOrderAnswer](t, response)
	if read.Project != project || read.Revision != newest.Payload.RankOrder.Revision || !slices.Equal(read.Keys, keys) {
		t.Errorf("after %s, the rank-order read of %s answered %+v, want revision %d and keys %v", what, project, read, newest.Payload.RankOrder.Revision, keys)
	}
}

func rankOrderIssues(t *testing.T, handler http.Handler, database *store.Store, project string, ranks ...string) []string {
	t.Helper()
	keys := createListedIssues(t, handler, project, len(ranks))
	for index, key := range keys {
		setBoardRank(t, database, key, ranks[index])
	}
	return keys
}

func patchRankOrderIssue(t *testing.T, handler http.Handler, key string, body map[string]any) {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice"); response.Code != http.StatusOK {
		t.Fatalf("PATCH %s %v: %d %s", key, body, response.Code, response.Body.String())
	}
}

// A board move of an issue in a project's committed order publishes the new order in the move's
// transaction, as a quiet project.updated whose changed is [rank_order], with the project's
// delivery-rank revision advanced; the rank-order read answers that order and revision.
func TestABoardMoveOfAnIssueInTheOrderPublishesTheNewOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	keys := rankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	seedExec(t, database, "a and b to do", `update issues set status = 'todo' where key = any($1)`, []string{a, b})
	patchRankOrderIssue(t, handler, c, map[string]any{"status": "todo"})
	requirePublishedOrder(t, handler, database, "the move of "+c+" to todo", "CORE", 1, a, b, c)
	patchRankOrderIssue(t, handler, c, map[string]any{"rank": map[string]string{"before": a}})
	requirePublishedOrder(t, handler, database, "the board move of "+c+" above "+a, "CORE", 2, c, a, b)
}

// A write that leaves a project's committed order as it stands publishes nothing, whether or not
// the project has published an order before: a move between two statuses that both wait for a
// slot, a retitle and a priority.
func TestAWriteThatKeepsTheOrderPublishesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	keys := rankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	seedExec(t, database, "a, b and c to do", `update issues set status = 'todo' where key = any($1)`, keys)
	patchRankOrderIssue(t, handler, b, map[string]any{"status": "in_progress"})
	requirePublishedOrder(t, handler, database, "the start of "+b+" in a project that never published its order", "CORE", 0)
	patchRankOrderIssue(t, handler, c, map[string]any{"status": "backlog"})
	requirePublishedOrder(t, handler, database, "the move of "+c+" to backlog", "CORE", 1, a, b)
	patchRankOrderIssue(t, handler, b, map[string]any{"status": "testing"})
	patchRankOrderIssue(t, handler, a, map[string]any{"title": "A retitled issue"})
	patchRankOrderIssue(t, handler, a, map[string]any{"priority": 1})
	requirePublishedOrder(t, handler, database, "three writes that keep the order", "CORE", 1, a, b)
}

// An issue takes in a project's committed order the rank of each issue of any project that it
// blocks: a link from an issue of another project at the top of the board moves its blocker to the
// top of the blocker's project's order, in the link write's transaction, and the link's removal
// moves it back.
func TestABlockerTakesTheRankOfTheIssueItBlocks(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	keys := rankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	seedExec(t, database, "a, b and c to do", `update issues set status = 'todo' where key = any($1)`, keys)
	top := rankOrderIssues(t, handler, database, "SIDE", "a")[0]
	patchRankOrderIssue(t, handler, top, map[string]any{"needs_add": []string{c}})
	requirePublishedOrder(t, handler, database, "the link from "+top+" to "+c, "CORE", 1, c, a, b)
	patchRankOrderIssue(t, handler, top, map[string]any{"needs_remove": []string{c}})
	requirePublishedOrder(t, handler, database, "the removal of the link from "+top+" to "+c, "CORE", 2, a, b, c)
}

// A close takes the issue out of its project's committed order, and a project with no issue that
// waits for a slot reads an empty order.
func TestAClosedIssueLeavesTheOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	keys := rankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	empty := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE/rank-order", nil, "alice")
	if read := decodeBody[projectRankOrderAnswer](t, empty); empty.Code != http.StatusOK || read.Project != "CORE" || read.Keys == nil || len(read.Keys) != 0 {
		t.Errorf("the rank-order read of a project with no issue in its order answered %d %s, want keys []", empty.Code, empty.Body.String())
	}
	seedExec(t, database, "a and b to do", `update issues set status = 'todo' where key = any($1)`, []string{a, b})
	patchRankOrderIssue(t, handler, c, map[string]any{"status": "in_progress"})
	requirePublishedOrder(t, handler, database, "the start of "+c, "CORE", 1, a, b, c)
	patchRankOrderIssue(t, handler, b, map[string]any{"status": "done"})
	requirePublishedOrder(t, handler, database, "the close of "+b, "CORE", 2, a, c)
}

// R48: at one rank, the committed order a project publishes and answers puts an eligible active
// issue before the issue in todo, whatever their creation order. A rank of its own still decides
// first; an active issue with an unmet blocker takes no turn from the issue in todo, and takes it
// back when that blocker is done; and two issues that carry no rank keep the order of their
// creation. The general delivery-rank endpoint is no admission: it keeps ordering one rank by own
// rank, as its route text says, so it answers the older issue in todo first.
func TestTheCommittedOrderPlacesAnEligibleActiveIssueBeforeTheTodoOfItsRank(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	keys := rankOrderIssues(t, handler, database, "CORE", "a", "m", "m")
	higher, waiting, active := keys[0], keys[1], keys[2]
	seedExec(t, database, "the higher issue and the older one of the pair to do",
		`update issues set status = 'todo' where key = any($1)`, []string{higher, waiting})
	patchRankOrderIssue(t, handler, active, map[string]any{"status": "in_progress"})
	requirePublishedOrder(t, handler, database, "the start of "+active, "CORE", 1, higher, active, waiting)
	general := dispatchRequest(t, handler, http.MethodPost, "/api/v2/delivery-rank", map[string]any{"issues": []string{active, waiting}}, "alice")
	read := decodeBody[deliveryRankOrder](t, general)
	var ranked []string
	for _, entry := range read.Order {
		ranked = append(ranked, entry.Issue)
	}
	if general.Code != http.StatusOK || !slices.Equal(ranked, []string{waiting, active}) {
		t.Errorf("POST /api/v2/delivery-rank of %s and %s answered %d with the order %v, want [%s %s]: one board rank by own rank, the older first, as the route says; R48's tie-break belongs to the committed order alone (body %s)",
			active, waiting, general.Code, ranked, waiting, active, general.Body.String())
	}

	blocker := rankOrderIssues(t, handler, database, "SIDE", "b")[0]
	patchRankOrderIssue(t, handler, active, map[string]any{"needs_add": []string{blocker}})
	requirePublishedOrder(t, handler, database, "the blocker "+blocker+" of "+active, "CORE", 2, higher, waiting, active)
	patchRankOrderIssue(t, handler, blocker, map[string]any{"status": "done"})
	requirePublishedOrder(t, handler, database, "the close of "+blocker, "CORE", 3, higher, active, waiting)

	unranked := createListedIssues(t, handler, "EDGE", 2)
	seedExec(t, database, "the older unranked issue to do",
		`update issues set status = 'todo' where key = $1`, unranked[0])
	patchRankOrderIssue(t, handler, unranked[1], map[string]any{"status": "in_progress"})
	requirePublishedOrder(t, handler, database, "the start of the newer unranked issue", "EDGE", 1, unranked[0], unranked[1])
}

// A board move takes its project's board-rank lock before the issues' owner locks and the owner
// lock of the project whose committed order it publishes, and a create takes the board-rank lock
// before its project's owner lock. A create beside a move waiting for an issue's owner lock so
// waits at the board-rank lock holding no lock the move needs, and both land, the move publishing
// the new order.
func TestACreateDoesNotDeadlockWithABoardMoveThatPublishesItsProjectsOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := rankOrderIssues(t, handler, database, "CORE", "m", "n")
	anchor, moving := keys[0], keys[1]
	seedExec(t, database, "both to do", `update issues set status = 'todo' where key = any($1)`, keys)
	gate, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), gate, store.IssueOwner(moving)); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moving, map[string]any{
			"rank": map[string]string{"before": anchor},
		}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "CORE", "title": "An issue filed beside the board move", "force": true,
		}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 2)
	if err := gate.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if response := awaitResponse(t, responses); response.Code != http.StatusOK && response.Code != http.StatusCreated {
			t.Errorf("a create beside a board move of its project: %d %s", response.Code, response.Body.String())
		}
	}
	requirePublishedOrder(t, handler, database, "the board move of "+moving+" above "+anchor, "CORE", 1, moving, anchor)
}

// A link write takes the owner lock of each project whose committed order it can move, as a status
// write does, so it reads that order only after a write already holding the project commits, and
// it publishes the order both writes leave. The status write is held after it publishes and before
// it commits, at its project's row, which the publication's event stamps; the link write is sent
// beside it. Without the lock the link write reads the order without the status write's move and
// publishes that order last.
func TestALinkWriteBesideAStatusWriteOfItsTargetsProjectPublishesTheOrderBothLeave(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := rankOrderIssues(t, handler, database, "CORE", "m", "n", "o")
	a, b, c := keys[0], keys[1], keys[2]
	seedExec(t, database, "a, b and c to do", `update issues set status = 'todo' where key = any($1)`, keys)
	top := rankOrderIssues(t, handler, database, "SIDE", "a")[0]
	gate, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(t.Context())
	if _, err := gate.Exec(t.Context(), `select 1 from projects where key = 'CORE' for no key update`); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+b, map[string]any{"status": "backlog"}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 1)
	go func() {
		responses <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+top, map[string]any{"needs_add": []string{c}}, "alice")
	}()
	waitForDatabaseLocks(t, gate, 2)
	if err := gate.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if response := awaitResponse(t, responses); response.Code != http.StatusOK {
			t.Errorf("a status write and a link write of one project's order side by side: %d %s", response.Code, response.Body.String())
		}
	}
	requirePublishedOrder(t, handler, database, "the move of "+b+" to backlog beside the link from "+top+" to "+c, "CORE", 2, c, a)
}

// A project's Legion daemon reads its project's committed order on its own broker token, which
// proves legion-daemon:<project>, names the project and holds legion-status, as it reads the
// project's issues; the shared agent token reads it too.
func TestAProjectsDaemonReadsItsCommittedOrder(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	caller := newBrokerCaller(t)
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": brokerTestProject, "name": brokerTestProject}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", brokerTestProject, created.Code, created.Body.String())
	}
	issue := createdIssue(t, "file an issue of the order", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "title": "An issue that waits for a slot", "force": true,
	})).Key
	seedExec(t, rig.database, "the issue to do", `update issues set status = 'todo' where key = $1`, issue)
	const daemonToken = "the-daemons-broker-token"
	rig.broker.Says(daemonToken, liveDaemonTokenOf(caller.jkt, brokerTestProject))
	path := "/api/v2/projects/" + brokerTestProject + "/rank-order"
	for name, response := range map[string]*httptest.ResponseRecorder{
		"the daemon's broker token": rig.serve(caller.presenting(t, http.MethodGet, path, daemonToken, nil)),
		"the shared agent token":    bearerRequest(t, rig.handler, http.MethodGet, path, nil),
	} {
		requireTaken(t, name+"'s read of "+brokerTestProject+"'s committed order", response, http.StatusOK)
		read := decodeBody[projectRankOrderAnswer](t, response)
		if read.Project != brokerTestProject || !slices.Equal(read.Keys, []string{issue}) {
			t.Errorf("%s read %+v, want project %s and keys [%s]", name, read, brokerTestProject, issue)
		}
	}
}
