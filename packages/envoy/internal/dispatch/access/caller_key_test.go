package access

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTwoCallersShareAKeyOnlyWhereTheyResolveAlike(t *testing.T) {
	t.Parallel()
	alice, bob, pod, private := alice, bob, "system:serviceaccount:team:agent", "PRIV"
	callers := map[string]model.Actor{
		"alice's browser":                    {Kind: "user", ID: alice},
		"bob's browser":                      {Kind: "user", ID: bob},
		"a session of alice's name":          {Kind: "session", ID: alice},
		"alice's token":                      {Kind: "session", Owner: &alice, Credential: &model.Credential{TokenID: "one"}},
		"another token of alice's":           {Kind: "session", Owner: &alice, Credential: &model.Credential{TokenID: "two"}},
		"bob's token":                        {Kind: "session", Owner: &bob, Credential: &model.Credential{TokenID: "one"}},
		"alice's token that lists a project": {Kind: "session", Owner: &alice, Credential: &model.Credential{Projects: []string{"PRIV"}}},
		"alice's token fixed to a project":   {Kind: "session", Owner: &alice, Project: &private, Credential: &model.Credential{Projects: []string{private}}},
		"alice's token of a session":         {Kind: "session", Owner: &alice, Credential: &model.Credential{Session: "ses_1"}},
		"alice's token acting for a person":  {Kind: "session", Owner: &alice, Act: &model.ActorAct{}, Credential: &model.Credential{TokenID: "one"}},
		"a pod":                              {Kind: "session", Service: &pod, Credential: &model.Credential{}},
		"alice's name with no credential":    {Kind: "session", Owner: &alice},
		"alice's command bar":                {Kind: "user", ID: alice, Act: &model.ActorAct{Agent: model.ActAgentCommandBar}, Credential: &model.Credential{}},
		"alice's token acting as her":        {Kind: "user", ID: alice, Act: &model.ActorAct{TokenID: "one"}, Credential: &model.Credential{TokenID: "one"}},
	}
	shared := 0
	for one, a := range callers {
		for other, b := range callers {
			if one == other {
				continue
			}
			if sameKey, alike := CallerKey(a) == CallerKey(b), ResolvesAlike(a, b); (sameKey || alike) && HeldTo(a, false) != HeldTo(b, false) {
				t.Errorf("%s is held to %q and %s to %q, but they share a key (%t) or resolve alike (%t)", one, HeldTo(a, false), other, HeldTo(b, false), sameKey, alike)
			}
			if CallerKey(a) != CallerKey(b) {
				continue
			}
			shared++
			if !ResolvesAlike(a, b) {
				t.Errorf("%s and %s share a key, but see what each may see alone", one, other)
			}
			resolvedA, errA := visibilityCredentialOf(a)
			resolvedB, errB := visibilityCredentialOf(b)
			if !reflect.DeepEqual(resolvedA, resolvedB) || (errA == nil) != (errB == nil) {
				t.Errorf("%s and %s share a key, but are read by the credentials %+v (%v) and %+v (%v)", one, other, resolvedA, errA, resolvedB, errB)
			}
		}
	}
	if shared == 0 {
		t.Error("alice's two tokens share no key")
	}
}
