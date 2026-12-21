package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestDeliveryRankRouteOrdersTheLineInOneBandWithoutWriting: the P3 issue sits above the P1 issue
// on the board. The decision is board rank alone, in the one band all: the returned keys in the
// order sent, then the starting keys in board order.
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

// TestDeliveryRankRouteNamesTheFirstWaitingKey reads first along the one band: its returned keys
// in the order sent, then its starting keys in board order.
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

// TestDeliveryRankRouteComparesHoldersWithoutUnreadableInputs checks that an unreadable issue lends no rank to its holder.
// The waiting issue ranks above both holders by their own ranks.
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
	// The lower issue is both returned and holding; it must not be above itself.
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

// TestDeliveryRankRouteDecidesA33LinkChain: the last of 33 dependents in a chain sits at the top of
// the board, and the prerequisite at the chain's foot, at the bottom, inherits that place through
// every link: it starts before an issue at the middle of the board.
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

// TestDeliveryRankRouteReadsOnlyReadableInputs checks that a public dependent lends its rank.
// After its project becomes private, a credential that cannot read it gets no rank from it.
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
	// Use distinct sequences so the raw-byte check can distinguish a leak from visible inputs.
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

// setBoardRank puts issue at board place rank, written straight to its row.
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

// requireDeliveryRank fails t unless response is a decision of project by board rank alone with
// bands and a snapshot time.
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
