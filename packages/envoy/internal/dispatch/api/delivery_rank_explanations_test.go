package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

func TestDeliveryRankOrderExplainsLinkRemovalAndDoneReopening(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": otherTestProject, "name": "Other"}); created.Code != http.StatusCreated {
				t.Fatalf("create project: %d %s", created.Code, created.Body.String())
			}
			n := rig.issue(t, otherTestProject, "N", nil)
			u := rig.issue(t, otherTestProject, "U", nil)
			m := rig.issue(t, brokerTestProject, "M", map[string]any{"blocked_by": []string{n}})
			h := rig.issue(t, brokerTestProject, "H", map[string]any{"blocked_by": []string{m}})
			for key, rank := range map[string]string{h: "a", u: "m", m: "x", n: "z"} {
				setBoardRank(t, rig.database, key, rank)
			}
			request := deliveryRankOrderRequest{Issues: []string{n, u, m, h}}
			path := "/api/" + version + "/delivery-rank"
			read := func(want []deliveryrank.OrderEntry) {
				t.Helper()
				before := rig.written(t, request.Issues...)
				answer := requireDeliveryRankOrder(t, rig.send(t, scopedToken, http.MethodPost, path, request))
				if !reflect.DeepEqual(answer.Order, want) {
					t.Fatalf("order = %+v, want %+v", answer.Order, want)
				}
				if after := rig.written(t, request.Issues...); after != before {
					t.Fatalf("rank read wrote data: before %s; after %s", before, after)
				}
			}
			patch := func(fields map[string]any) {
				t.Helper()
				response := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+m, fields)
				if response.Code != http.StatusOK {
					t.Fatalf("patch M: %d %s", response.Code, response.Body.String())
				}
			}
			inherited := wantRankOrder(
				deliveryrank.OrderEntry{Issue: h},
				deliveryrank.OrderEntry{Issue: m, Inherits: true, RankSource: h,
					RankChain: []deliveryrank.RankLink{{Issue: h, BlockedBy: m}}, RankInputs: []string{h}},
				deliveryrank.OrderEntry{Issue: n, Inherits: true, RankSource: h,
					RankChain: []deliveryrank.RankLink{{Issue: h, BlockedBy: m}, {Issue: m, BlockedBy: n}}, RankInputs: []string{h, m}},
				deliveryrank.OrderEntry{Issue: u},
			)
			read(inherited)
			patch(map[string]any{"blocked_by": []string{}})
			read(wantRankOrder(inherited[0], inherited[1], deliveryrank.OrderEntry{Issue: u}, deliveryrank.OrderEntry{Issue: n}))
			patch(map[string]any{"blocked_by": []string{n}})
			read(inherited)
			patch(map[string]any{"status": "done"})
			read(wantRankOrder(deliveryrank.OrderEntry{Issue: h}, deliveryrank.OrderEntry{Issue: u}, deliveryrank.OrderEntry{Issue: m},
				deliveryrank.OrderEntry{Issue: n, DoneBoundary: []string{m}}))
			patch(map[string]any{"status": "todo"})
			read(inherited)
		})
	}
}

func TestDeliveryRankOrderHidesPrivateDoneBoundaries(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			n := rig.issue(t, brokerTestProject, "Readable prerequisite", nil)
			path := "/api/" + version + "/delivery-rank"
			request := deliveryRankOrderRequest{Issues: []string{n}}
			// Save the whole answer before the private done issues exist, except its snapshot time.
			body := func() map[string]any {
				t.Helper()
				response := rig.send(t, scopedToken, http.MethodPost, path, request)
				requireDeliveryRankOrder(t, response)
				var out map[string]any
				if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil {
					t.Fatal(err)
				}
				delete(out, "read_at")
				return out
			}
			absent := body()
			q := rig.issue(t, privateTestProject, "Private done boundary", map[string]any{"blocked_by": []string{n}})
			behind := rig.issue(t, privateTestProject, "Behind the private done boundary", map[string]any{"blocked_by": []string{q}})
			for _, key := range []string{q, behind} {
				response := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"})
				if response.Code != http.StatusOK {
					t.Fatalf("close %s: %d %s", key, response.Code, response.Body.String())
				}
			}
			rig.makePrivate(t)
			if hidden := body(); !reflect.DeepEqual(hidden, absent) {
				t.Fatalf("hidden boundary changed the answer: %+v, want absent %+v", hidden, absent)
			}
			want := wantRankOrder(deliveryrank.OrderEntry{Issue: n, DoneBoundary: []string{q}})
			for name, response := range map[string]*httptest.ResponseRecorder{
				"authorized token": rig.send(t, namingToken, http.MethodPost, path, request),
				"person":           rig.asPerson(t, http.MethodPost, path, request),
			} {
				if got := requireDeliveryRankOrder(t, response); !reflect.DeepEqual(got.Order, want) {
					t.Fatalf("%s: order = %+v, want %+v", name, got.Order, want)
				}
			}
			unread := func(key string) deliveryrank.Unread {
				t.Helper()
				response := rig.send(t, scopedToken, http.MethodPost, path, deliveryRankOrderRequest{Issues: []string{key}})
				if response.Code != http.StatusOK {
					t.Fatalf("unread: %d %s", response.Code, response.Body.String())
				}
				return decodeStrict[deliveryRankOrderUnread](t, response).Unread
			}
			if hidden, missing := unread(q), unread(missingIssue); hidden.Code != deliveryrank.RankInputMissing || !reflect.DeepEqual(hidden, missing) {
				t.Fatalf("private done key = %+v, missing = %+v", hidden, missing)
			}
			seedExec(t, rig.database, "current public visibility", `update projects set visibility = 'public' where key = $1`, privateTestProject)
			if got := requireDeliveryRankOrder(t, rig.send(t, scopedToken, http.MethodPost, path, request)); !reflect.DeepEqual(got.Order, want) {
				t.Fatalf("public boundary = %+v, want %+v", got.Order, want)
			}
			seedExec(t, rig.database, "current private visibility", `update projects set visibility = 'private' where key = $1`, privateTestProject)
			if hidden := body(); !reflect.DeepEqual(hidden, absent) {
				t.Fatalf("private boundary remained visible: %+v, want %+v", hidden, absent)
			}
		})
	}
}
