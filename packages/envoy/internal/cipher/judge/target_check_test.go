// packages/envoy/internal/cipher/judge/target_check_test.go
// The judge's target check (R12): a key that declares a target kind (its target tag, which the
// held answer gives as wire.JudgeKey.TargetKind) is decided only for a request whose signed
// locations name one target of that kind, and the model is shown that target.
package judge

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// TestARequestWithNoTargetReachesTheOwnerWithNoModelCall: a request for a key that declares a
// target kind and names no target, or names GitHub's account form, or a target of another kind, or
// names no target because it asks for several names, stops at the target check: the verdict is a
// hand-over whose failed check is target, saying what to ask for, the model is never asked, and
// nothing is refused. The target check comes after the issue check (the record's checks are the
// six, then dispatch, issue and target), so Dispatch got the issue read alone. A request that
// names a target of the key's kind goes on to the model, which is shown that target, and so does
// a request with no target for a key that declares no kind, as AIRLOCK_JUDGE_PROBE declares none.
func TestARequestWithNoTargetReachesTheOwnerWithNoModelCall(t *testing.T) {
	gitHub := func(locations ...string) *wire.JudgeTarget {
		return &wire.JudgeTarget{Kind: record.TargetGitHubRepository, Locations: locations}
	}
	for _, c := range []struct {
		name   string
		target *wire.JudgeTarget
		names  []string
		says   string
	}{
		{"no target", nil, nil, "takes a target of kind github-repository, and the request names none: ask again with --target"},
		{"the account form", gitHub("https://github.com/acme-org"), nil, "names the account acme-org whole: ask again with --target acme-org/REPOSITORY"},
		{"a target of another kind", &wire.JudgeTarget{Kind: record.TargetGoogleProject, Locations: []string{"https://cloudresourcemanager.googleapis.com/projects/p-a"}}, nil, "of kind google-project"},
		{"a target that is no target", &wire.JudgeTarget{Kind: record.TargetGitHubRepository, Locations: []string{"https://example.com/acme-org/widgets"}}, nil, "could not be read"},
		{"several names with no target", nil, []string{testSecret, shortJudgeSecret}, "a request of several names names none: ask for"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
			opts := testOptions(t, dispatch, model, broker)
			p := pending()
			p.Target = c.target
			if c.names != nil {
				p.Secrets, p.Decided, p.LifetimeSeconds = c.names, c.names, new(shortJudgeSeconds)
			}
			New(t.Context(), opts).consider(t.Context(), broker.request(p))

			v := theOneRow(t, broker)
			if v.Outcome != wire.VerdictHandOver || failedCheck(t, v) != checkTarget {
				t.Fatalf("the verdict is %q naming %q as the check that failed; want a hand-over naming %q", v.Outcome, failedCheck(t, v), checkTarget)
			}
			if detail := failedDetail(t, v); !strings.Contains(detail, c.says) {
				t.Errorf("the target check reads %q; want it to say %q", detail, c.says)
			}
			if asked(v) || model.asked() != 0 {
				t.Errorf("the verdict holds calls %v, and the model got %d requests; want a hand-over the model was never asked for", v.Calls, model.asked())
			}
			if got, want := sortedCalls(dispatch.got()), issueReads("Bearer projected-token"); !slices.Equal(got, want) {
				t.Errorf("Dispatch got %v; want the issue read's four GETs alone, %v: the issue check comes before the target check", got, want)
			}
			if last := v.Checks[len(v.Checks)-2]; last.Check != checkIssue || !last.Passed {
				t.Errorf("the check before target is %+v; want the issue check, passed", last)
			}
			if refused := broker.refused(); len(refused) != 0 {
				t.Errorf("the judge refused the request (%+v); want it handed to its person", refused)
			}
		})
	}

	t.Run("a target of the key's kind", func(t *testing.T) {
		dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
		New(t.Context(), testOptions(t, dispatch, model, broker)).consider(t.Context(), broker.request(pending()))
		if granted, _ := broker.rows(); len(granted) != 1 || model.asked() != 1 {
			t.Fatalf("the run posted %d grants after %d model calls; want the model's one grant", len(granted), model.asked())
		}
		if shown := model.data(t).Target; shown == nil || shown.Kind != record.TargetGitHubRepository || len(shown.Locations) != 1 || shown.Locations[0] != policytest.JudgedTarget {
			t.Errorf("the model was shown the target %+v; want the request's %s", shown, policytest.JudgedTarget)
		}
	})

	t.Run("no target for a key that declares no kind", func(t *testing.T) {
		dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
		opts := testOptions(t, dispatch, model, broker)
		probe := policytest.Judged(policytest.Secret("AIRLOCK_JUDGE_PROBE", testApprover, policy.TierHuman, "v"), 900, testGuidance)
		delete(probe.Tags, policy.TagTarget)
		retag(broker, &opts, policytest.Current(t, memory.New(probe)))
		p := pending()
		p.Secrets, p.Decided, p.Target = []string{"AIRLOCK_JUDGE_PROBE"}, []string{"AIRLOCK_JUDGE_PROBE"}, nil
		New(t.Context(), opts).consider(t.Context(), broker.request(p))
		if granted, _ := broker.rows(); len(granted) != 1 || model.asked() != 1 || model.data(t).Target != nil {
			t.Fatalf("the run posted %d grants after %d model calls; want the model's one grant, shown no target", len(granted), model.asked())
		}
	})
}
