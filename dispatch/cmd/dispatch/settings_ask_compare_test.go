package main

import (
	"errors"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/modelpace"
	"github.com/cybermonklabs/legion/dispatch/internal/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
)

const askCompareModel = "DISPATCH_ASK_COMPARE_MODEL_"

func askCompareGroup(w writingSettings) modelGroup { return w.AskCompareModel }

var _ = declareSettingReaderCases(modelGroupCases(askCompareModel, askCompareGroup))

func TestAskCompareModelUnsetIsOff(t *testing.T) {
	boot := resolveWith(t, anthropicGroup(rewriteDefineModel, nil))
	made, err := newAskCompare(boot.Writing.AskCompareModel, modelpace.New(modelpace.Config{}))
	if err != nil || made != nil {
		t.Fatalf("beside another group alone the comparison's model is %+v (%v), want none", made, err)
	}
}

func TestAskCompareModelIsTheMeasuredRequestsModel(t *testing.T) {
	for kind, env := range map[string]map[string]string{
		"anthropic": anthropicGroup(askCompareModel, map[string]string{askCompareModel + "DEPLOYMENT": "claude-opus-5-5"}),
		"azure":     azureGroup(askCompareModel, map[string]string{askCompareModel + "DEPLOYMENT": "claude-opus-5-5"}),
	} {
		boot := resolveWith(t, env)
		made, err := newAskCompare(boot.Writing.AskCompareModel, modelpace.New(modelpace.Config{}))
		if err != nil || made == nil {
			t.Fatalf("%s: the comparison's model is %+v (%v), want one", kind, made, err)
		}
		if got := made.Model.Model; got.ID != "claude-opus-5-5" || got.Effort != agentloop.EffortUnset {
			t.Errorf("%s: the comparison calls %q with the effort %q, want claude-opus-5-5 with %q", kind, got.ID, got.Effort, agentloop.EffortUnset)
		}
		if made.Model.Pace == nil {
			t.Errorf("%s: no pacer holds the comparison's calls to its quota", kind)
		}
	}
}

func TestAskCompareModelSetInPartRefusesBoot(t *testing.T) {
	for _, field := range []string{"KIND", "ENDPOINT", "DEPLOYMENT", "KEY_FILE", "TOKENS_PER_MINUTE"} {
		refusedWith(t, mapWithout(anthropicGroup(askCompareModel, nil), askCompareModel+field), askCompareModel+field+" missing: the ask comparison's model group is set whole or not at all")
	}
}

func TestAskCompareModelQuotaNoCallFitsRefusesBoot(t *testing.T) {
	const (
		quotas     = "DISPATCH_MODEL_DEPLOYMENT_QUOTAS"
		ceiling    = askCompareModel + "TOKENS_PER_MINUTE"
		deployment = "claude-haiku-4-5-20251001"
	)
	least := modelpace.Charge(reviewer.LeastSettleRunes(), reviewer.SettleReplyBound)
	if least <= reviewer.SettleReplyBound {
		t.Fatalf("the least charge %d is not more than the reply bound %d: the prompt adds nothing", least, reviewer.SettleReplyBound)
	}
	at, over := strconv.Itoa(least), strconv.Itoa(least+1)
	charged := at + ", the least the ask comparison's calls are charged (a reply bound of " + strconv.Itoa(reviewer.SettleReplyBound) + " tokens"
	refusedWith(t, anthropicGroup(askCompareModel, map[string]string{ceiling: at}), ceiling+"="+at+" is not more than "+charged)
	refusedWith(t, anthropicGroup(askCompareModel, map[string]string{quotas: deployment + "=" + at}), quotas+" names "+deployment+"="+at+", not more than "+charged)
	resolveWith(t, anthropicGroup(askCompareModel, map[string]string{quotas: deployment + "=" + over}))

	boot := resolveWith(t, anthropicGroup(askCompareModel, map[string]string{ceiling: over}))
	made, err := newAskCompare(boot.Writing.AskCompareModel, modelpace.New(modelpace.Config{}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := made.Model.Pace.Reserve(t.Context(), reviewer.LeastSettleRunes(), reviewer.SettleReplyBound); err != nil {
		t.Errorf("a quota one over the least charge serves no least call: %v", err)
	}
	if _, err := made.Model.Pace.Reserve(t.Context(), reviewer.LeastSettleRunes()+2*modelpace.CharsPerToken, reviewer.SettleReplyBound); !errors.Is(err, modelpace.ErrPastDeadline) {
		t.Errorf("a call over the whole quota: %v, want %v", err, modelpace.ErrPastDeadline)
	}
}
