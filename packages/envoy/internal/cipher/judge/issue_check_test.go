// packages/envoy/internal/cipher/judge/issue_check_test.go
// The judge's fixed check issue (R10): a judge-tier request reaches the model only when its
// reason names an open issue of a project the requester's credential names. Every other request
// goes to the key's owner with no model call and no refusal, and its verdict names the issue
// check and what failed.
package judge

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// The two judge-tier keys that declare no target kind, each by its own name (policy's
// judgeScopesWithNoTarget): the fake-value probe, and the RUM read.
const (
	probeKey = "AIRLOCK_JUDGE_PROBE"
	rumKey   = "DATADOG_DISPATCH_RUM_READ"
)

// exemptKey is the policy that gives the judge 900 seconds of name with testGuidance and no target
// tag, as the loader serves probeKey and rumKey, and the request for name alone, with no target.
func exemptKey(t *testing.T, name string) (*policy.Current, pendingRequest) {
	t.Helper()
	secret := policytest.Judged(policytest.Secret(name, testApprover, policy.TierHuman, "v"), 900, testGuidance)
	delete(secret.Tags, policy.TagTarget)
	p := pending()
	p.Secrets, p.Decided, p.Target = []string{name}, []string{name}, nil
	return policytest.Current(t, memory.New(secret)), p
}

// keyed is the request for key alone under opts, which it gives the policy that serves key: the
// test's own policy for testSecret, and exemptKey's for probeKey and rumKey.
func keyed(t *testing.T, key string, broker *fakeBroker, opts *Options) pendingRequest {
	t.Helper()
	if key == testSecret {
		return pending()
	}
	cur, p := exemptKey(t, key)
	retag(broker, opts, cur)
	return p
}

// requireIssueHandOver holds the one verdict the run posted to a hand-over to the key's owner
// that names the issue check as the check that failed, its detail starting with word, the check
// the run ended at; with no model call and no refusal. It answers that check's detail.
func requireIssueHandOver(t *testing.T, broker *fakeBroker, model *modelStandIn, word string) string {
	t.Helper()
	if calls := model.asked(); calls != 0 {
		t.Errorf("the model got %d calls; want none for a request the issue check hands over", calls)
	}
	v := theOneRow(t, broker)
	if v.Outcome != wire.VerdictHandOver || failedCheck(t, v) != checkIssue {
		t.Fatalf("the verdict is %q naming %q as the check that failed; want a hand-over naming %q", v.Outcome, failedCheck(t, v), checkIssue)
	}
	if last := v.Checks[len(v.Checks)-1]; last.Check != checkIssue || last.Passed || last.Final {
		t.Errorf("the run's last check is %+v; want the issue check, failed and not final: the run ends there", last)
	}
	detail := failedDetail(t, v)
	if !strings.HasPrefix(detail, word+": ") {
		t.Errorf("the issue check reads %q; want it to start %q", detail, word+": ")
	}
	if asked(v) {
		t.Errorf("the verdict holds calls %v; want a hand-over the model was never asked for", v.Calls)
	}
	return detail
}

// TestARequestNamingNoIssueReachesTheOwnerWithNoModelCall: a reason that names no issue key, and
// one whose issue key Dispatch holds no issue for (a 404), stop at the issue check: the request
// goes to the key's owner with no model call and no refusal, and the verdict names the issue check
// and what failed, no-key or not-found. A reason naming no key costs no Dispatch read; one naming
// a key Dispatch does not hold costs the issue's own GET alone, and no ask read even where it
// cites an ask: a reason whose first word of a key's form is no issue (SHA-256) before the ask it
// cites, as an ask reference always carries its issue's key, names no issue Dispatch holds.
func TestARequestNamingNoIssueReachesTheOwnerWithNoModelCall(t *testing.T) {
	for _, c := range []struct {
		name, reason, word string
		reads              []dispatchCall
	}{
		{"no issue key", "Running the broker's own tests", wire.IssueNoKey, nil},
		{"a key that Dispatch does not hold", "Running the broker's own tests for ACME-9999", wire.IssueNotFound,
			[]dispatchCall{{http.MethodGet, "/api/v1/issues/ACME-9999", "Bearer projected-token"}}},
		{"no issue Dispatch holds, citing an ask", "Checking the SHA-256 of the notes approved at dispatch://" + testIssue + "/ask/" + testAsk, wire.IssueNotFound,
			[]dispatchCall{{http.MethodGet, "/api/v1/issues/SHA-256", "Bearer projected-token"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
			dispatch.issueStatus = http.StatusNotFound
			p := pending()
			p.Reason = c.reason
			New(t.Context(), testOptions(t, dispatch, model, broker)).consider(t.Context(), broker.request(p))

			requireIssueHandOver(t, broker, model, c.word)
			if got := dispatch.got(); !slices.Equal(got, c.reads) {
				t.Errorf("Dispatch got %+v; want %+v", got, c.reads)
			}
			if reads := dispatch.askReads(); reads != 0 {
				t.Errorf("Dispatch got %d ask reads; want none for a request the issue check hands over", reads)
			}
		})
	}
}

// TestADoneIssueReachesTheOwnerWithNoModelCall: a reason that names an issue Dispatch holds as
// done stops at the issue check, for a key with guidance and for AIRLOCK_JUDGE_PROBE alike: no
// model call, no refusal, and a verdict naming the issue check, done. A reason that cites an ask
// on the done issue costs no ask read.
func TestADoneIssueReachesTheOwnerWithNoModelCall(t *testing.T) {
	for _, c := range []struct {
		name, key string
		citesAsk  bool
	}{
		{"a key with guidance", testSecret, false},
		{probeKey, probeKey, false},
		{"a key with guidance, citing an ask", testSecret, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, broker := newDispatch(t, "done", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
			opts := testOptions(t, dispatch, model, broker)
			p := keyed(t, c.key, broker, &opts)
			if c.citesAsk {
				p.Reason = citedPending().Reason
			}
			New(t.Context(), opts).consider(t.Context(), broker.request(p))

			if detail := requireIssueHandOver(t, broker, model, wire.IssueDone); !strings.Contains(detail, testIssue) {
				t.Errorf("the issue check reads %q; want it to name %s", detail, testIssue)
			}
			if reads := dispatch.askReads(); reads != 0 {
				t.Errorf("Dispatch got %d ask reads; want none for a request the issue check hands over", reads)
			}
		})
	}
}

// TestAnIssueOfAnotherProjectReachesTheOwnerWithNoModelCall: a reason that names an open issue of
// a public project, which the project check lets through, stops at the issue check when the
// requester's credential does not name that project: no model call, no refusal, and a verdict
// naming the issue check, project, with the issue's project and those the credential names.
func TestAnIssueOfAnotherProjectReachesTheOwnerWithNoModelCall(t *testing.T) {
	dispatch, model, broker := newDispatch(t, "in_progress", testSpec), newModel(t, verdictReply(Grant, "The work of PUB-7 needs it.")), newBroker()
	dispatch.issue["key"], dispatch.issue["project"] = "PUB-7", "PUB"
	p := pending()
	p.Reason = "Running the public project's own tests for PUB-7"
	New(t.Context(), testOptions(t, dispatch, model, broker)).consider(t.Context(), broker.request(p))

	detail := requireIssueHandOver(t, broker, model, wire.IssueProject)
	if !strings.Contains(detail, `"PUB"`) || !strings.Contains(detail, testProject) {
		t.Errorf("the issue check reads %q; want it to name the issue's project PUB and the credential's %s", detail, testProject)
	}
	v := theOneRow(t, broker)
	if i := slices.IndexFunc(v.Checks, func(c wire.JudgeCheck) bool { return c.Check == checkProject }); i < 0 || !v.Checks[i].Passed {
		t.Errorf("the verdict's checks are %+v; want the project check passed, the issue's project being public", v.Checks)
	}
}

// TestAnOpenIssueOfTheRequestersProjectReachesTheModel: a reason that names an open issue of the
// project the requester's credential names passes the issue check, and the model gets one call.
func TestAnOpenIssueOfTheRequestersProjectReachesTheModel(t *testing.T) {
	dispatch, model, broker := newDispatch(t, "in_progress", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	New(t.Context(), testOptions(t, dispatch, model, broker)).consider(t.Context(), broker.request(pending()))

	granted, handedOver := broker.rows()
	if len(granted) != 1 || len(handedOver) != 0 || model.asked() != 1 {
		t.Fatalf("the run posted %d grants and %d hand-overs after %d model calls; want the model's one grant", len(granted), len(handedOver), model.asked())
	}
	if i := slices.IndexFunc(granted[0].Checks, func(c wire.JudgeCheck) bool { return c.Check == checkIssue }); i < 0 || !granted[0].Checks[i].Passed {
		t.Errorf("the grant's checks are %+v; want the issue check passed", granted[0].Checks)
	}
}

// TestTheIssueCheckAppliesToEveryJudgeTierKey: for a key with guidance, AIRLOCK_JUDGE_PROBE and
// DATADOG_DISPATCH_RUM_READ alike, a reason that names no issue goes to the key's owner at the
// issue check with no model call, and a reason that names an open issue of the requester's project
// reaches the model.
func TestTheIssueCheckAppliesToEveryJudgeTierKey(t *testing.T) {
	for _, key := range []string{testSecret, probeKey, rumKey} {
		t.Run(key, func(t *testing.T) {
			t.Run("a reason naming no issue", func(t *testing.T) {
				dispatch, model, broker := newDispatch(t, "in_progress", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
				opts := testOptions(t, dispatch, model, broker)
				p := keyed(t, key, broker, &opts)
				p.Reason = "Running the broker's own tests"
				New(t.Context(), opts).consider(t.Context(), broker.request(p))
				requireIssueHandOver(t, broker, model, wire.IssueNoKey)
			})
			t.Run("a reason naming an open issue of the requester's project", func(t *testing.T) {
				dispatch, model, broker := newDispatch(t, "in_progress", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
				opts := testOptions(t, dispatch, model, broker)
				p := keyed(t, key, broker, &opts)
				New(t.Context(), opts).consider(t.Context(), broker.request(p))
				if granted, _ := broker.rows(); len(granted) != 1 || model.asked() != 1 {
					t.Fatalf("the run posted %d grants after %d model calls; want the model's one grant", len(granted), model.asked())
				}
			})
		})
	}
}

// TestAFirstMatchThatIsNoIssueHandsOver: the issue check reads the reason's first word of an issue
// key's form (record.IssueKeyInReason), as the model's grant must name it. A reason whose first
// such word is SHA-256, before the open issue it names, names no issue Dispatch holds, and goes to
// the key's owner at the issue check, not-found, with no model call.
func TestAFirstMatchThatIsNoIssueHandsOver(t *testing.T) {
	dispatch, model, broker := newDispatch(t, "in_progress", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	dispatch.issueStatus = http.StatusNotFound
	p := pending()
	p.Reason = "Check the SHA-256 of the bundle for " + testIssue
	New(t.Context(), testOptions(t, dispatch, model, broker)).consider(t.Context(), broker.request(p))

	if detail := requireIssueHandOver(t, broker, model, wire.IssueNotFound); !strings.Contains(detail, "SHA-256") {
		t.Errorf("the issue check reads %q; want it to name SHA-256, the reason's first issue key", detail)
	}
	if got, want := dispatch.got(), []dispatchCall{{http.MethodGet, "/api/v1/issues/SHA-256", "Bearer projected-token"}}; !slices.Equal(got, want) {
		t.Errorf("Dispatch got %+v; want the read of SHA-256 alone, %+v", got, want)
	}
}
