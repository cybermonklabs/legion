package policy_test

// A profile's podNamespaces holds a google-service-account source's token to the person pods of
// the role namespaces it lists: the policy serves the profile only to a pod whose namespace's
// roster group admits its person now (Requester.PodNamespace), and only behind Cipher's proxy,
// since a token released as its value goes wherever the pod's processes send it.

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const (
	// boxAccount is the role's box account as a deployment stores it: a google-service-account
	// secret the role's roster group owns at agent tier, which its members may ask for.
	boxAccount = "BOX_ENGINEERING"
	boxGroup   = "engineering@example.com"
	boxOwner   = record.GroupPrefix + boxGroup
	// boxHosts are the hosts a deployment binds the box account's token to: Google's APIs, its
	// package registries, GKE's DNS endpoints and the IAP tunnel.
	boxHosts = `["*.googleapis.com", "*.pkg.dev", "*.gke.goog", "tunnel.cloudproxy.app"]`
)

// boxSecret is boxAccount as the store holds it.
func boxSecret() memory.Secret {
	return policytest.TypeSecret(boxAccount, boxOwner, policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
}

// boxProfile is the profile of name that serves boxAccount behind a proxy block on boxHosts, as a
// profiles file that declares no kinds writes it, with namespaces, a JSON list, as its
// podNamespaces, or none for "".
func boxProfile(name, namespaces string) string {
	entry := `{"name": "` + name + `", "source": "` + boxAccount + `", "tier": "agent", "requesters": ["` + boxOwner + `"]`
	if namespaces != "" {
		entry += `, "podNamespaces": ` + namespaces
	}
	return entry + `, "proxy": {"hosts": ` + boxHosts + `, "headers": ["Authorization"]}}`
}

// boxSet is the live set of a store holding stored and a profiles file of profiles that declares
// no kinds, with fake as the group reader.
func boxSet(t *testing.T, fake *groupstest.Directory, stored []memory.Secret, profiles ...string) *policy.Set {
	t.Helper()
	loader := policytest.Loader(memory.New(stored...), daemonService)
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(profiles...), daemonService)
	loader.Groups = fake
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	return cur.Get()
}

// TestAProfilesPodNamespacesAreReadSortedAndEachOnce: the profiles file's podNamespaces is a
// list of Kubernetes namespace names, which the broker serves sorted; a profile that leaves it
// out holds none. The file is refused for an empty list, which would serve the profile to no
// pod, for a name that is no namespace's, for a name given twice, and on a profile of kind dpop,
// which serves no stored secret.
func TestAProfilesPodNamespacesAreReadSortedAndEachOnce(t *testing.T) {
	t.Parallel()
	profiles, err := policy.ParseProfiles([]byte(policytest.ProfilesFile(
		boxProfile(boxAccount, `["research", "engineering"]`), boxProfile("BOX_ANY", ""))))
	if err != nil {
		t.Fatalf("ParseProfiles: %v", err)
	}
	if got, want := profiles.Lookup(boxAccount).PodNamespaces, []string{"engineering", "research"}; !slices.Equal(got, want) {
		t.Errorf("%s's podNamespaces = %q, want %q", boxAccount, got, want)
	}
	if got := profiles.Lookup("BOX_ANY").PodNamespaces; got != nil {
		t.Errorf("BOX_ANY's podNamespaces = %q, want none", got)
	}
	for _, row := range []struct{ name, profile string }{
		{"an empty list", boxProfile(boxAccount, `[]`)},
		{"an upper-case name", boxProfile(boxAccount, `["Engineering"]`)},
		{"a name with a dot", boxProfile(boxAccount, `["engineering.example"]`)},
		{"a name too long for a namespace", boxProfile(boxAccount, `["`+strings.Repeat("a", 64)+`"]`)},
		{"a name given twice", boxProfile(boxAccount, `["engineering", "engineering"]`)},
		{"a profile of kind dpop", `{"name": "DISPATCH_APPROVE_TOKEN", "podNamespaces": ["engineering"], "proxy": {"kind": "dpop", "hosts": ["dispatch.example.com"], "headers": ["Authorization"], "allow": [{"method": "POST", "pathPrefix": "/api/v1/asks/"}]}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// The refusal of the profile's own field, `profiles[0] "NAME": podNamespaces ...`,
			// and not the strict read's refusal of a field the broker does not know.
			_, err := policy.ParseProfiles([]byte(policytest.ProfilesFile(row.profile)))
			if err == nil || !strings.Contains(err.Error(), `": podNamespaces`) {
				t.Fatalf("ParseProfiles(%s) = %v; want the profile's refusal naming podNamespaces", row.profile, err)
			}
		})
	}
}

// TestABoxAccountProfileGoesOnlyToAPodOfAListedNamespace: a profile whose podNamespaces lists
// engineering is granted at once to an engineering pod of a member of the source's owner group,
// and denied pod-namespace-not-listed to every other session: the same member's pod of another
// role namespace, the member's own box session, and a service's pod or machine session, none of
// which acts as a pod of a listed namespace. The namespace does not stand in for the rest of the
// policy: an engineering pod whose person the group does not list is still denied by the
// requesters list. The control: a profile of the same source with no podNamespaces is granted to
// the member's box session at once, so the refusals above are the namespaces' alone.
func TestABoxAccountProfileGoesOnlyToAPodOfAListedNamespace(t *testing.T) {
	t.Parallel()
	fake := groupstest.New()
	fake.Set(boxGroup, groupMember)
	set := boxSet(t, fake, []memory.Secret{boxSecret()}, boxProfile(boxAccount, `["engineering"]`), boxProfile("BOX_ANY", ""))
	if served := servedProfile(t, set, boxAccount); served.Proxy == "" {
		t.Fatalf("%s is served behind no kind (%+v); want it behind its proxy block's", boxAccount, served)
	}
	evaluated(t, set, boxAccount, "the member's engineering pod", policy.Requester{Operator: groupMember, PodNamespace: "engineering"}, policy.Automatic, "")
	for _, row := range []struct {
		what string
		r    policy.Requester
	}{
		{"the member's research pod", policy.Requester{Operator: groupMember, PodNamespace: "research"}},
		{"the member's box session", policy.Requester{Operator: groupMember}},
		{"a service's pod or a machine's session", policy.Requester{Service: daemonService}},
		{"a session of nobody", policy.Requester{}},
	} {
		evaluated(t, set, boxAccount, row.what, row.r, policy.Deny, policy.ReasonPodNamespaceNotListed)
	}
	evaluated(t, set, boxAccount, "an engineering pod of an outsider", policy.Requester{Operator: groupOutsider, PodNamespace: "engineering"}, policy.Deny, policy.ReasonRequesterNotListed)
	evaluated(t, set, "BOX_ANY", "the control: the member's box session, the profile listing no namespace", policy.Requester{Operator: groupMember}, policy.Automatic, "")
}

// TestPodNamespacesNeedAGoogleServiceAccountBehindTheProxy: the policy load refuses a profile with
// podNamespaces that is behind no kind (profile-source-not-proxied), since its release would hand
// the pod the token itself, which no namespace then bounds; and one whose source is no
// google-service-account secret (profile-block-mismatch), whose credential is no box account's.
// Each refusal's detail names podNamespaces.
func TestPodNamespacesNeedAGoogleServiceAccountBehindTheProxy(t *testing.T) {
	t.Parallel()
	fake := groupstest.New()
	fake.Set(boxGroup, groupMember)
	stored := policytest.ListedSecret("TEAM_TOKEN", boxOwner, policy.TierAgent, boxOwner, "team-token-value")
	set := boxSet(t, fake, []memory.Secret{boxSecret(), stored},
		`{"name": "BOX_RAW", "source": "`+boxAccount+`", "podNamespaces": ["engineering"]}`,
		`{"name": "TEAM_POD", "source": "TEAM_TOKEN", "podNamespaces": ["engineering"], "proxy": {"hosts": ["api.example.com"], "headers": ["Authorization"]}}`)
	for _, row := range []struct{ name, reason string }{
		{"BOX_RAW", policy.ReasonProfileSourceNotProxied},
		{"TEAM_POD", policy.ReasonProfileBlockMismatch},
	} {
		if refusal := refusedProfile(t, set, row.name, row.reason); !strings.Contains(refusal.Detail, "podNamespaces") {
			t.Errorf("%s's refusal = %+v; want its detail to name podNamespaces", row.name, refusal)
		}
	}
}

// TestPodNamespacesAreInTheProfilesFingerprint: a change of a profile's podNamespaces moves the
// profile's fingerprint, which each grant of it records, so the next release of a grant decided
// under the old list ends it.
func TestPodNamespacesAreInTheProfilesFingerprint(t *testing.T) {
	t.Parallel()
	digest := func(namespaces string) string {
		t.Helper()
		return policytest.Profiles(t, policytest.ProfilesFile(boxProfile(boxAccount, namespaces))).Digest(boxAccount)
	}
	engineering, both, none := digest(`["engineering"]`), digest(`["engineering", "research"]`), digest("")
	if engineering == both || engineering == none || both == none {
		t.Fatalf("fingerprints: engineering %s, engineering and research %s, none %s; want three", engineering, both, none)
	}
}
