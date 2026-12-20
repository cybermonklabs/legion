package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

// TestDeliveryRankOrderAnswersTheStackLendingTheCallerReads: the merge window's last pass of
// acme/widgets stored that b2's layer #2 lends its rank to b1's layer #1, and that h's layer #3,
// an issue of the private PRIV, lends to b1's layer #6; its last completed pass of acme/other
// stored that b1's layer #5 lends to the layer #4 of other, an issue no request names. An order
// of b1 and b2 answers the lending whose lower issue and lender the caller reads: a token that
// names BRK alone, and a person with no access to PRIV, read b2's lending and nothing of h's,
// and the owner of PRIV reads both. No answer holds the lending to other, and an unread answer
// holds no stack_lending at all.
func TestDeliveryRankOrderAnswersTheStackLendingTheCallerReads(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	b1 := rig.issue(t, brokerTestProject, "Lower layer", nil)
	b2 := rig.issue(t, brokerTestProject, "Upper layer", nil)
	other := rig.issue(t, brokerTestProject, "Lower layer no request names", nil)
	const hiddenTitle = "Private upper layer"
	h := rig.issue(t, privateTestProject, hiddenTitle, nil)
	rig.makePrivate(t)
	const stranger = "bob@example.com"
	seedExec(t, rig.database, "a full member with no access to the private project", `
		insert into people (email, member_kind) values ($1, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind
	`, stranger)
	passAt := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)
	seedExec(t, rig.database, "the merge window's stored stack lending", `
		insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at) values
		  ('acme/widgets', 1, $1, 2, $2, 7, 'main', $4),
		  ('acme/widgets', 6, $1, 3, $3, 7, 'main', $4),
		  ('acme/other', 4, $5, 5, $1, 9, 'trunk', $4)
	`, b1, b2, h, passAt, other)
	fromB2 := deliveryrank.StackLending{Issue: b1, PullRequest: deliveryrank.PullRequestRef{Repository: "acme/widgets", Number: 1},
		Lender: b2, LenderPullRequest: deliveryrank.PullRequestRef{Repository: "acme/widgets", Number: 2},
		Stack: deliveryrank.StackRef{Repository: "acme/widgets", Number: 7, Trunk: "main"}, PassAt: passAt}
	fromH := deliveryrank.StackLending{Issue: b1, PullRequest: deliveryrank.PullRequestRef{Repository: "acme/widgets", Number: 6},
		Lender: h, LenderPullRequest: deliveryrank.PullRequestRef{Repository: "acme/widgets", Number: 3},
		Stack: deliveryrank.StackRef{Repository: "acme/widgets", Number: 7, Trunk: "main"}, PassAt: passAt}
	request := deliveryRankOrderRequest{Issues: []string{b2, b1}}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/delivery-rank"
		for _, caller := range []struct {
			name    string
			send    func(t *testing.T) *httptest.ResponseRecorder
			readsH  bool
			lending []deliveryrank.StackLending
		}{
			{"a token that names the public project alone", func(t *testing.T) *httptest.ResponseRecorder {
				return rig.send(t, scopedToken, http.MethodPost, path, request)
			}, false, []deliveryrank.StackLending{fromB2}},
			{"an unscoped person with no access to the private project", func(t *testing.T) *httptest.ResponseRecorder {
				return rig.serve(withPerson(brokerRequest(t, http.MethodPost, path, request, "", ""), stranger))
			}, false, []deliveryrank.StackLending{fromB2}},
			{"the private project's owner", func(t *testing.T) *httptest.ResponseRecorder {
				return rig.asPerson(t, http.MethodPost, path, request)
			}, true, []deliveryrank.StackLending{fromB2, fromH}},
		} {
			t.Run(version+"/"+caller.name, func(t *testing.T) {
				response := caller.send(t)
				answer := requireDeliveryRankOrder(t, response)
				if !reflect.DeepEqual(answer.StackLending, caller.lending) {
					t.Fatalf("stack_lending %+v, want %+v: %s", answer.StackLending, caller.lending, response.Body.String())
				}
				hidden := []string{other, "acme/other"}
				if !caller.readsH {
					hidden = append(hidden, h, privateTestProject, hiddenTitle, `"lender_pull_request":{"repository":"acme/widgets","number":3}`)
				}
				for _, secret := range hidden {
					if strings.Contains(response.Body.String(), secret) {
						t.Errorf("the order exposes %q: %s", secret, response.Body.String())
					}
				}
			})
		}
		t.Run(version+"/an unread answer holds no stack_lending", func(t *testing.T) {
			response := rig.asPerson(t, http.MethodPost, path, deliveryRankOrderRequest{Issues: []string{b1, missingIssue}})
			var members map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
				t.Fatal(err)
			}
			if _, unread := members["unread"]; response.Code != http.StatusOK || !unread {
				t.Fatalf("a missing key: %d %s, want 200 and unread", response.Code, response.Body.String())
			}
			if _, set := members["stack_lending"]; set {
				t.Fatalf("the unread answer sets stack_lending: %s", response.Body.String())
			}
		})
	}
}
