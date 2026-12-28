package policywrite

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// TestNobodyWritesAProfileOfACapabilitysName: the owner of an App may not give it a profile under the
// name of a capability that Cipher mints, whether Cipher itself reserves the name or the profiles file
// does, in any spelling Cipher takes for it, and may not edit one that is stored. A change proposed while
// the name was free is refused at its confirmation once the file has made it a capability's. The next
// name is accepted, and a stored row of such a name can be removed.
//
// Its control is the mutant policywrite-capability-name-taken.
func TestNobodyWritesAProfileOfACapabilitysName(t *testing.T) {
	t.Parallel()
	const reserved, later, stored, next = "APP_CAPABILITY", "APP_LATER", "dispatch_results_token", oauthwire.AirlockResultsName + "S"
	fileOf := func(capabilities ...string) policy.Profiles {
		entries := make([]string, len(capabilities))
		for i, name := range capabilities {
			entries[i] = `{"name": "` + name + `", "proxy": {"kind": "dpop", "hosts": ["dispatch.example.test"], "headers": ["Authorization"], ` +
				`"allow": [{"method": "POST", "pathPrefix": "/api/v1/"}]}}`
		}
		return policytest.Profiles(t, policytest.Declaring(policytest.KindsFile(entries...), "legion"))
	}
	r := newRig(t, hostRows(t, bareRowOf(stored, app)))
	file := fileOf(reserved)
	r.service.Kinds = func() policy.Profiles { return file }
	r.signIn(ada)
	refused := func(what, name string, err error) {
		t.Helper()
		requireProblem(t, what, refusalOf(t, what, err), "profile "+name, ReasonProfileNameMinted)
	}

	for _, name := range []string{oauthwire.AirlockResultsName, "Dispatch-Results-Token", oauthwire.AirlockResultsName + " ", reserved, "app_capability"} {
		_, err := r.service.Propose(t.Context(), ada, "api", profilePut(bareRowOf(name, app)))
		refused("a new profile named "+name, name, err)
	}
	edit := bareRowOf(stored, app)
	edit.Tier = policy.TierHuman
	_, err := r.service.Propose(t.Context(), ada, "api", profilePut(edit))
	refused("an edit of the stored "+stored, stored, err)
	r.wroteNothing("a profile of a capability's name")

	r.confirm(r.propose(ada, "api", profilePut(bareRowOf(next, app))))
	if _, held := r.liveProfile(next); !held {
		t.Fatalf("%s is no capability's name, and its profile is not live once confirmed", next)
	}

	change := r.propose(ada, "api", profilePut(bareRowOf(later, app)))
	file = fileOf(reserved, later)
	_, err = r.service.Confirm(t.Context(), change.ID, ada, change.ReportHash)
	refused("the confirmation of "+later+" once it is a capability's name", later, err)
	if _, held := r.liveProfile(later); held {
		t.Fatalf("the refused confirmation left %s live", later)
	}

	r.confirm(r.propose(ada, "api", removeProfile(stored)))
	if _, held := r.liveProfile(stored); held {
		t.Fatalf("%s is live after its owner removed it", stored)
	}
}
