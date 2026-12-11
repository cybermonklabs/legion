// packages/envoy/internal/cipher/proxy/target_test.go
//
// The target a judged grant is held to (R12), on the rig's fake grants: the release answers it
// beside the values (requests.AirlockSecret.Target), and serveBound decides and swaps under it
// (proxyrules.Grant.Target), refusing a call off the target or on a route no confined route holds
// 403 with a code of the target rule's own, before anything reaches the service.
package proxy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// TestAJudgedGrantsTargetReachesTheDecision: the target the release answers for a name is the one
// the decision reads. Under a target of o/a, a write on o/a reaches the service with the value
// swapped in; one on o/b of the same account, GraphQL and a fork each get the airlock's 403 with
// their code - TARGET_MISMATCH, TARGET_NO_RESOURCE, ROUTE_NOT_CONFINED - the service sees none of
// them, and the refusal line names the grant and, where the path named one, the resource. The
// control: the same values with no target carry each call to the service, so the target the
// release answered is what refused them.
func TestAJudgedGrantsTargetReachesTheDecision(t *testing.T) {
	const api = "api.github.com"
	rules := proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("github", []string{api}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, "github")},
	}
	released := func(target *proxyrules.Target) map[string]requests.AirlockSecret {
		return map[string]requests.AirlockSecret{workerName: {Slots: map[string]string{requests.SlotValue: workerValue}, Target: target}}
	}
	oa := &proxyrules.Target{Kind: proxyrules.TargetGitHubRepository, Resources: []string{"o/a"}}
	for _, row := range []struct {
		name, path, code, reason string
	}{
		{"the target", "/repos/o/a/statuses/5fd1c0a5", "", ""},
		{"another repository of the account", "/repos/o/b/statuses/5fd1c0a5", codeTargetMismatch, proxyrules.ReasonOtherResource + "o/b"},
		{"GraphQL", "/graphql", codeTargetNoResource, proxyrules.ReasonNoResource + proxyrules.TargetGitHubRepository},
		{"a fork", "/repos/o/a/forks", codeRouteNotConfined, proxyrules.ReasonNotConfined + http.MethodPost + " on o/a"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, held := range []struct {
				what   string
				target *proxyrules.Target
			}{{"under the target", oa}, {"with no target", nil}} {
				r := newServedRig(t, []string{api}, rules, Options{})
				r.grants.setValues(testGrantID, released(held.target))
				answer, body := r.do(r.client(workerPlaceholder), http.MethodPost, "https://"+api+row.path, "{}", "Authorization", "Bearer "+workerPlaceholder)
				if row.code == "" || held.target == nil {
					sent := r.requests()
					if answer.StatusCode != http.StatusOK || len(sent) != 1 || sent[0].Path != row.path || sent[0].Header.Get("Authorization") != "Bearer "+workerValue {
						t.Fatalf("POST %s %s answered %d %q, and the service was sent %+v; want 200 and the call with the value swapped in", row.path, held.what, answer.StatusCode, body, sent)
					}
					continue
				}
				if answer.StatusCode != http.StatusForbidden || answer.Header.Get("Cipher-Proxy-Code") != row.code || !strings.Contains(body, row.reason) {
					t.Errorf("POST %s %s answered %d, Cipher-Proxy-Code %q, %q; want 403 %s naming %q", row.path, held.what, answer.StatusCode, answer.Header.Get("Cipher-Proxy-Code"), body, row.code, row.reason)
				}
				if sent := r.requests(); len(sent) != 0 {
					t.Errorf("the service was sent %+v; want nothing", sent)
				}
				lines := r.logs.refusals()
				caller := testGrantID + "@" + testEnrollID
				if len(lines) != 1 || lines[0].fields["code"] != row.code || lines[0].fields["reason"] != row.reason || lines[0].fields["caller"] != caller {
					t.Errorf("the refusal logged %+v; want one line of the caller %s, %s, %q", lines, caller, row.code, row.reason)
				}
			}
		})
	}
}
