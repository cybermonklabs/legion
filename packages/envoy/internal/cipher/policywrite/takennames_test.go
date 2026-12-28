package policywrite

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// heldRead is a profile of the App, behind the same kind as its others, for the tests of names in use.
const heldRead = "HELD_READ"

func heldFixture() policyrev.Rows {
	rows := teamFixture()
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: heldRead, Credential: app, GitHub: json.RawMessage(githubScope), ProxyKind: "github"})
	return rows
}

// supersede has the store answer that every secret of the rig is superseded by credential, "" for none.
func (r *rig) supersede(credential string) {
	stored := r.service.StoredSecret
	r.service.StoredSecret = func(ctx context.Context, name string) (StoredSecret, bool, error) {
		secret, found, err := stored(ctx, name)
		secret.SupersededBy = credential
		return secret, found, err
	}
}

// TestAProfileTakesNoNameThatSomethingElseHas: Ada owns the App alone and may write its profiles, and a
// profile takes its name from whatever was served by it. So a new profile under the name of Carol's
// stored secret is refused, and so is one under the name of a profiles-file entry that reads Carol's
// secret, or under an access word of Carol's dotted App. Nobody would have asked Carol. The neighbours
// save: a free name, a secret that has given its name to this App, a file entry whose App the policy
// store decides, and a profile that had its name before a secret was stored under it. A secret that gave
// its name to another App has not given it to this one.
//
// A name of neither form an agent-secret name has is refused for its form. In small letters the name of
// Carol's entry is no name that anything has, and its row would still take that entry's proxy kind.
//
// Its controls are the source mutants policywrite-profile-takes-a-secrets-name,
// policywrite-profile-takes-a-file-entrys-name and policywrite-profile-of-no-name-form.
func TestAProfileTakesNoNameThatSomethingElseHas(t *testing.T) {
	t.Parallel()
	const key, entry, moved, free = "CAROL_KEY", "CAROL_READ", "SPARE_READ", "FREE_READ"
	const carolsApp, carolsWord = "github.legion.carol", "github.legion.carol.read"
	file := policytest.Declaring(policytest.KindsFile(
		`{"name": "`+entry+`", "source": "CAROL_OTHER_KEY", "tier": "human"}`,
		`{"name": "`+moved+`", "source": "`+app+`", "github": `+githubScope+`}`), "legion")
	for _, row := range []struct {
		name, profile string
		secret        string // a secret of Carol's that the store holds, "" for none
		supersededBy  string // that secret's superseded-by tag
		reason        string // why the change is refused, "" where it is saved
	}{
		{"a stored secret's name", key, key, "", ReasonProfileNameTaken},
		{"a secret that gave its name to another App", key, key, team, ReasonProfileNameTaken},
		{"a secret that gave its name to this App", key, key, app, ""},
		{"a file entry of a secret the policy store does not decide", entry, "", "", ReasonProfileNameTaken},
		{"a file entry of an App the policy store decides", moved, "", "", ""},
		{"an access word of a stored App", carolsWord, carolsApp, "", ReasonProfileNameTaken},
		{"an access word of no App", carolsWord, "", "", ""},
		{"a profile that had the name first", heldRead, heldRead, "", ""},
		{"a free name", free, "", "", ""},
		{"a file entry's name in small letters", strings.ToLower(entry), "", "", ReasonProfileInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, heldFixture())
			kinds := policytest.Profiles(t, file)
			r.service.Kinds = func() policy.Profiles { return kinds }
			r.signIn(ada)
			if row.secret != "" {
				r.owners[row.secret] = carol
			}
			r.supersede(row.supersededBy)

			change := profilePut(policyrev.ProfileRow{Name: row.profile, Credential: app, GitHub: json.RawMessage(githubScope), Tier: "human"})
			if row.reason == "" {
				if head := r.confirm(r.propose(ada, "api", change)); head.Revision != 2 {
					t.Fatalf("%s committed revision %d; want 2", row.name, head.Revision)
				}
				return
			}
			refusal := refusalOf(t, row.name, mustRefuse(r, ada, change))
			requireProblem(t, row.name, refusal, "profile "+row.profile, row.reason)
			for _, problem := range refusal.Problems {
				if strings.Contains(problem.Detail, carol) {
					t.Errorf("%s tells the author whose name it is: %q", row.name, problem.Detail)
				}
			}
			r.wroteNothing(row.name)
		})
	}
}

// TestACredentialTakesNoNameOfAnothersProfile: a name that is a credential and a profile of another one
// means the profile where a person withholds it, and the credential where that credential's own profiles
// are decided. So Ada's new App under the name of a profile that her other App has is refused. It is saved
// where its stored secret says that this other App superseded it, which is how a name is handed over, and
// under a name that no profile has.
//
// Its control is the source mutant policywrite-credential-takes-a-profiles-name.
func TestACredentialTakesNoNameOfAnothersProfile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, credential, supersededBy string
		refused                        bool
	}{
		{"a profile's name", heldRead, "", true},
		{"a profile's name, superseded by another App than the profile's", heldRead, team, true},
		{"a profile's name, superseded by the profile's App", heldRead, app, false},
		{"a name no profile has", "WIDGETS_APP", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := rigWithKinds(t, heldFixture())
			r.signIn(ada)
			r.owners[row.credential] = ada
			r.supersede(row.supersededBy)
			change := newCredential(row.credential, ada)
			if !row.refused {
				if head := r.confirm(r.propose(ada, "api", change)); head.Revision != 2 {
					t.Fatalf("%s committed revision %d; want 2", row.name, head.Revision)
				}
				return
			}
			requireProblem(t, row.name, refusalOf(t, row.name, mustRefuse(r, ada, change)), "credential "+row.credential, ReasonProfileNameIsCredential)
			r.wroteNothing(row.name)
		})
	}
}

// TestASharedNameIsAdministeredByEachItemsOwner: Carol's App gave its name up to Ada's, so the policy holds
// one name twice: Carol's credential and a profile of Ada's App. Each of them may write her own item, and
// neither the other's. A profile that has the name must not lock Carol out of her own App.
//
// Its controls are the source mutants policywrite-shared-name-owned-by-the-profile and
// policywrite-shared-name-gives-the-profile.
func TestASharedNameIsAdministeredByEachItemsOwner(t *testing.T) {
	t.Parallel()
	rows := heldFixture()
	rows.Credentials = append(rows.Credentials, newCredential(heldRead, carol).Credentials[0])
	r := rigWithKinds(t, rows)
	r.owners[heldRead] = carol
	r.supersede(app)
	edit := newCredential(heldRead, carol)
	edit.Credentials[0].Attributes.Accounts = []string{"acme", "acme-two"}
	removal := policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Profiles: []string{heldRead}}}

	for _, other := range []struct {
		what, author, item string
		file               policyfile.File
	}{
		{"an edit of Carol's App by the profile's owner", ada, "credential " + heldRead, edit},
		{"a removal of Ada's profile by the App's owner", carol, "profile " + heldRead, removal},
	} {
		refusal := refusalOf(t, other.what, mustRefuse(r, other.author, other.file))
		if refusal.Code != "POLICY_NOT_ADMINISTERED" || !slices.Equal(refusal.Items, []string{other.item}) {
			t.Errorf("%s was refused %s %v; want POLICY_NOT_ADMINISTERED for %s", other.what, refusal.Code, refusal.Items, other.item)
		}
		r.wroteNothing(other.what)
	}

	r.signIn(carol)
	if head := r.confirm(r.propose(carol, "api", edit)); head.Revision != 2 {
		t.Fatalf("Carol's edit of her own App committed revision %d; want 2", head.Revision)
	}
	r.signIn(ada)
	if head := r.confirm(r.propose(ada, "api", removal)); head.Revision != 3 {
		t.Fatalf("Ada's removal of her own profile committed revision %d; want 3", head.Revision)
	}
}

// TestNoNameIsAskedUnderTheHeadsLock: whether a profile's name is a stored secret's is asked of the secret
// store, which may take as long as its deadline. The confirmation asks before its transaction, and not
// inside it, where every other change and an activation would wait for the answer. A change that is only
// shown asks nothing.
//
// Its control is the source mutant policywrite-name-asked-under-the-lock.
func TestNoNameIsAskedUnderTheHeadsLock(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, heldFixture())
	r.signIn(ada)
	stored, asked, locked := r.service.StoredSecret, 0, false
	r.service.StoredSecret = func(ctx context.Context, name string) (StoredSecret, bool, error) {
		if asked++; locked {
			t.Errorf("the secret store was asked for %s inside the apply transaction", name)
		}
		return stored(ctx, name)
	}
	r.service.hooks.BeforeTransaction = func(context.Context) { locked = true }
	change := r.propose(ada, "api", profilePut(policyrev.ProfileRow{Name: "FREE_READ", Credential: app, GitHub: json.RawMessage(githubScope), Tier: "human"}))

	asked = 0
	if _, err := r.service.Get(t.Context(), change.ID); err != nil {
		t.Fatalf("read the proposed change: %v", err)
	}
	if asked != 0 {
		t.Errorf("showing the change asked the secret store %d times; want none", asked)
	}
	r.confirm(change)
	if asked == 0 {
		t.Error("the confirmation asked the secret store for no name before its transaction")
	}
}
