package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

// otherTestProject is a third public project of the rig, beside brokerTestProject and
// privateTestProject.
const otherTestProject = "OTH"

// TestDeliveryRankOrderRanksIssuesOfAnyProjects asks for issues of BRK and OTH. In the one board
// order a1 of BRK sits between b1 and b2 of OTH. a2 and b3 share one board rank string and b3 was
// made first, though a2's key sorts first. top, at the top of the board, is blocked by x1, which is
// blocked by x2, which is blocked by x3, three links down, across the two projects. The done mid
// ends the chain from broken to foot.
func TestDeliveryRankOrderRanksIssuesOfAnyProjects(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": otherTestProject, "name": "Other"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", otherTestProject, created.Code, created.Body.String())
	}
	a, b := brokerTestProject, otherTestProject
	a1 := rig.issue(t, a, "a1", nil)
	b1 := rig.issue(t, b, "b1", nil)
	b2 := rig.issue(t, b, "b2", nil)
	a2 := rig.issue(t, a, "a2", nil)
	b3 := rig.issue(t, b, "b3", nil)
	x3 := rig.issue(t, a, "Three links down", nil)
	x2 := rig.issue(t, b, "Two links down", map[string]any{"blocked_by": []string{x3}})
	x1 := rig.issue(t, a, "One link down", map[string]any{"blocked_by": []string{x2}})
	top := rig.issue(t, b, "Top of the board", map[string]any{"blocked_by": []string{x1}})
	nonWinning := rig.issue(t, a, "Non-winning dependent", map[string]any{"blocked_by": []string{x2}})
	foot := rig.issue(t, b, "Beyond the done link end", nil)
	mid := rig.issue(t, a, "Done link end", map[string]any{"blocked_by": []string{foot}})
	broken := rig.issue(t, b, "Top of a broken chain", map[string]any{"blocked_by": []string{mid}})
	for issue, rank := range map[string]string{
		top: "a", broken: "b", b1: "f", a1: "m", a2: "q", b3: "q", b2: "t", foot: "w", x1: "x", x2: "y", x3: "z", nonWinning: "zz",
	} {
		setBoardRank(t, rig.database, issue, rank)
	}
	seedExec(t, rig.database, "creation times", `update issues set created_at = case key when $1 then '2026-01-02T00:00:00Z'::timestamptz else '2026-01-01T00:00:00Z'::timestamptz end
		where key = any($2)`, a2, []string{a2, b3})
	seedExec(t, rig.database, "a done link end", `update issues set status = 'done', closed_at = now() where key = $1`, mid)
	var eventCount int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events`).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, tc := range []struct {
			name   string
			issues []string
			want   []deliveryrank.OrderEntry
		}{
			{"one order across projects", []string{b2, a1, b1}, []deliveryrank.OrderEntry{{Issue: b1}, {Issue: a1}, {Issue: b2}}},
			{"one board rank string, earlier creation first", []string{a2, b3}, []deliveryrank.OrderEntry{{Issue: b3}, {Issue: a2}}},
			{"three links down inherits the top's rank", []string{b1, x3, x2}, []deliveryrank.OrderEntry{
				{Issue: x2, Inherits: true, RankSource: top,
					RankChain: []deliveryrank.RankLink{{Issue: top, BlockedBy: x1}, {Issue: x1, BlockedBy: x2}}, RankInputs: []string{top, x1, nonWinning}},
				{Issue: x3, Inherits: true, RankSource: top,
					RankChain: []deliveryrank.RankLink{{Issue: top, BlockedBy: x1}, {Issue: x1, BlockedBy: x2}, {Issue: x2, BlockedBy: x3}}, RankInputs: []string{top, x1, x2, nonWinning}},
				{Issue: b1},
			}},
			{"a done link end breaks inheritance", []string{foot, a1}, []deliveryrank.OrderEntry{{Issue: a1}, {Issue: foot, DoneBoundary: []string{mid}}}},
		} {
			t.Run(version+"/"+tc.name, func(t *testing.T) {
				tc.want = wantRankOrder(tc.want...)
				call := rig.caller.presenting(t, http.MethodPost, "/api/"+version+"/delivery-rank", scopedToken, deliveryRankOrderRequest{Issues: tc.issues})
				call.Header.Set("Idempotency-Key", "order-"+version+"-"+tc.name)
				answer := requireDeliveryRankOrder(t, rig.serve(call))
				if !reflect.DeepEqual(answer.Order, tc.want) {
					t.Fatalf("order %+v, want %+v", answer.Order, tc.want)
				}
			})
		}
	}
	var afterEvents, requestKeys int
	if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from events), (select count(*) from request_keys)`).Scan(&afterEvents, &requestKeys); err != nil {
		t.Fatal(err)
	}
	if afterEvents != eventCount || requestKeys != 0 {
		t.Fatalf("the order changed the event count from %d to %d or stored request keys (%d)", eventCount, afterEvents, requestKeys)
	}
}

// TestDeliveryRankOrderAnswersAnUnreadableIssueAsAMissingOne: a token that names BRK asks for an
// issue of the private PRIV, and for a key no issue holds, and is answered alike, naming neither.
// The token that names PRIV, and the person, are answered the order.
func TestDeliveryRankOrderAnswersAnUnreadableIssueAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	visible := rig.issue(t, brokerTestProject, "A visible issue", nil)
	hidden := rig.issue(t, privateTestProject, "An issue of the private project", nil)
	setBoardRank(t, rig.database, hidden, "a")
	setBoardRank(t, rig.database, visible, "b")
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/delivery-rank"
		unreadOf := func(issue string) (*httptest.ResponseRecorder, map[string]any) {
			t.Helper()
			response := rig.send(t, scopedToken, http.MethodPost, path, deliveryRankOrderRequest{Issues: []string{visible, issue}})
			out := decodeStrict[deliveryRankOrderUnread](t, response)
			if response.Code != http.StatusOK || out.Unread.Code != deliveryrank.RankInputMissing || out.Unread.Reason == "" || out.ReadAt.IsZero() {
				t.Fatalf("%s for %s: %d %s, want 200 and unread %s", version, issue, response.Code, response.Body.String(), deliveryrank.RankInputMissing)
			}
			var body map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			delete(body, "read_at")
			return response, body
		}
		private, privateBody := unreadOf(hidden)
		missing, missingBody := unreadOf(missingIssue)
		if !reflect.DeepEqual(privateBody, missingBody) || private.Header().Get("Content-Type") != missing.Header().Get("Content-Type") {
			t.Fatalf("%s: the private issue answers %s, and a missing one %s, want one answer", version, private.Body.String(), missing.Body.String())
		}
		for _, named := range []string{hidden, privateTestProject, missingIssue} {
			if strings.Contains(private.Body.String(), named) || strings.Contains(missing.Body.String(), named) {
				t.Fatalf("%s: a refusal names %s: %s / %s", version, named, private.Body.String(), missing.Body.String())
			}
		}
		want := wantRankOrder(deliveryrank.OrderEntry{Issue: hidden}, deliveryrank.OrderEntry{Issue: visible})
		for name, response := range map[string]*httptest.ResponseRecorder{
			"the token that names the private project": rig.send(t, namingToken, http.MethodPost, path, deliveryRankOrderRequest{Issues: []string{visible, hidden}}),
			"the person": rig.asPerson(t, http.MethodPost, path, deliveryRankOrderRequest{Issues: []string{visible, hidden}}),
		} {
			if answer := requireDeliveryRankOrder(t, response); !reflect.DeepEqual(answer.Order, want) {
				t.Fatalf("%s, %s: order %+v, want %+v", version, name, answer.Order, want)
			}
		}
	}
}

// TestDeliveryRankOrderReadsNoIssueTheCallerCannotRead: h, an issue of the private PRIV above b1,
// is blocked by b2, and top, near the top of the board, is blocked by mid of PRIV, which is blocked
// by foot. For a token that names BRK the order is as if h and mid did not exist: b2 and foot keep
// their own places, and the answer holds nothing of h or mid. The token that names PRIV, and the
// person, read both: b2 ranks above b1 by h's rank, and foot by top's.
func TestDeliveryRankOrderReadsNoIssueTheCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	b1 := rig.issue(t, brokerTestProject, "b1", nil)
	a1 := rig.issue(t, brokerTestProject, "a1", nil)
	b2 := rig.issue(t, brokerTestProject, "b2", nil)
	foot := rig.issue(t, brokerTestProject, "Foot of a chain through a private issue", nil)
	const title, middle = "Hidden dependent lending its rank", "Hidden middle of a chain"
	hidden := rig.issue(t, privateTestProject, title, map[string]any{"blocked_by": []string{b2}})
	mid := rig.issue(t, privateTestProject, middle, map[string]any{"blocked_by": []string{foot}})
	top := rig.issue(t, brokerTestProject, "Top of a chain through a private issue", map[string]any{"blocked_by": []string{mid}})
	for issue, rank := range map[string]string{hidden: "a", top: "b", b1: "f", a1: "m", mid: "n", b2: "t", foot: "w"} {
		setBoardRank(t, rig.database, issue, rank)
	}
	rig.makePrivate(t)
	seedExec(t, rig.database, "hidden sequences", `update issues set last_seq = 800006123 where key = any($1)`, []string{hidden, mid})
	seedExec(t, rig.database, "hidden project sequence", `update projects set last_seq = 800007123 where key = $1`, privateTestProject)
	request := deliveryRankOrderRequest{Issues: []string{a1, b1, foot, b2}}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/delivery-rank"
		response := rig.send(t, scopedToken, http.MethodPost, path, request)
		answer := requireDeliveryRankOrder(t, response)
		if want := wantRankOrder(deliveryrank.OrderEntry{Issue: b1}, deliveryrank.OrderEntry{Issue: a1}, deliveryrank.OrderEntry{Issue: b2}, deliveryrank.OrderEntry{Issue: foot}); !reflect.DeepEqual(answer.Order, want) {
			t.Fatalf("%s: order %+v, want %+v, as if no private issue existed", version, answer.Order, want)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
			t.Fatal(err)
		}
		if _, set := members["hidden_inputs"]; set {
			t.Fatalf("%s: the order sets hidden_inputs: %s", version, response.Body.String())
		}
		for _, secret := range []string{hidden, mid, privateTestProject, title, middle, "800006123", "800007123"} {
			if strings.Contains(response.Body.String(), secret) {
				t.Errorf("%s: the order exposes %q: %s", version, secret, response.Body.String())
			}
		}
		want := wantRankOrder(
			deliveryrank.OrderEntry{Issue: b2, Inherits: true, RankSource: hidden,
				RankChain: []deliveryrank.RankLink{{Issue: hidden, BlockedBy: b2}}, RankInputs: []string{hidden}},
			deliveryrank.OrderEntry{Issue: foot, Inherits: true, RankSource: top,
				RankChain: []deliveryrank.RankLink{{Issue: top, BlockedBy: mid}, {Issue: mid, BlockedBy: foot}}, RankInputs: []string{top, mid}},
			deliveryrank.OrderEntry{Issue: b1}, deliveryrank.OrderEntry{Issue: a1},
		)
		for name, response := range map[string]*httptest.ResponseRecorder{
			"the token that names the private project": rig.send(t, namingToken, http.MethodPost, path, request),
			"the person": rig.asPerson(t, http.MethodPost, path, request),
		} {
			if got := requireDeliveryRankOrder(t, response); !reflect.DeepEqual(got.Order, want) {
				t.Fatalf("%s, %s: order %+v, want %+v", version, name, got.Order, want)
			}
		}
	}
}

func TestDeliveryRankOrderRefusesBadInput(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "An issue", nil)
	hidden := rig.issue(t, privateTestProject, "An issue of the private project", nil)
	rig.makePrivate(t)
	tooMany := make([]string, deliveryrank.MaxCandidates+1)
	for i := range tooMany {
		tooMany[i] = brokerTestProject + "-" + strconv.Itoa(i+1)
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/delivery-rank"
		for _, test := range []struct {
			name, body, code string
		}{
			{"malformed JSON", `{"issues":[`, "INVALID_JSON"},
			{"omitted issues", `{}`, "INVALID_BODY"},
			{"null issues", `{"issues":null}`, "INVALID_BODY"},
			{"non-array", `{"issues":{}}`, "INVALID_JSON"},
			{"bad key", `{"issues":["no key"]}`, "INVALID_BODY"},
			{"duplicate key", fmt.Sprintf(`{"issues":[%q,%q]}`, issue, issue), "INVALID_BODY"},
		} {
			t.Run(version+"/"+test.name, func(t *testing.T) {
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(test.body))
				request.Header.Set("Content-Type", "application/json")
				assertRankRouteRefusal(t, rig.serve(withPerson(request, brokerTestPerson)), http.StatusBadRequest, test.code)
			})
		}
		valid := deliveryRankOrderRequest{Issues: []string{issue}}
		assertRankRouteRefusal(t, rig.serve(brokerRequest(t, http.MethodPost, path, valid, "", "")), http.StatusUnauthorized, "NO_IDENTITY")
		assertRankRouteRefusal(t, rig.asPerson(t, http.MethodPost, path, deliveryRankOrderRequest{Issues: tooMany}), http.StatusBadRequest, "CAP_EXCEEDED")
		duplicate := rig.send(t, scopedToken, http.MethodPost, path, deliveryRankOrderRequest{Issues: []string{hidden, hidden}})
		assertRankRouteRefusal(t, duplicate, http.StatusBadRequest, "INVALID_BODY")
		if strings.Contains(duplicate.Body.String(), hidden) {
			t.Fatalf("%s: the duplicate refusal names the private issue: %s", version, duplicate.Body.String())
		}
	}
}

// requireDeliveryRankOrder fails t unless response is an order across projects with a snapshot
// time and a stack lending array, empty where none is stored, never null or omitted.
func requireDeliveryRankOrder(t *testing.T, response *httptest.ResponseRecorder) deliveryRankOrder {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("rank order: %d %s", response.Code, response.Body.String())
	}
	answer := decodeStrict[deliveryRankOrder](t, response)
	if answer.Order == nil || answer.StackLending == nil || answer.ReadAt.IsZero() {
		t.Fatalf("rank order %s, want an order, a stack lending array and a snapshot time", response.Body.String())
	}
	for _, entry := range answer.Order {
		if entry.RankChain == nil || entry.RankInputs == nil || entry.DoneBoundary == nil {
			t.Fatalf("rank order %s has a null or omitted explanation array for %s", response.Body.String(), entry.Issue)
		}
	}
	return answer
}

// wantRankOrder fills empty arrays and sorts the expected key sets, never the path or order.
func wantRankOrder(entries ...deliveryrank.OrderEntry) []deliveryrank.OrderEntry {
	for i := range entries {
		if entries[i].RankChain == nil {
			entries[i].RankChain = []deliveryrank.RankLink{}
		}
		if entries[i].RankInputs == nil {
			entries[i].RankInputs = []string{}
		}
		if entries[i].DoneBoundary == nil {
			entries[i].DoneBoundary = []string{}
		}
		slices.Sort(entries[i].RankInputs)
		slices.Sort(entries[i].DoneBoundary)
	}
	return entries
}
