package policywrite

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// graceAddress is another owner's stored key, which is what a redirect would point at.
const graceAddress = "secrets/grace-app"

// storedRows is the fixture: Ada's credential as the store holds it, with the address, type and
// App id the rig's stored secret answers for that name.
func storedRows() policyrev.Rows {
	rows := appRows()
	for i := range rows.Credentials {
		rows.Credentials[i].StoreID = "secrets/" + rows.Credentials[i].Name
		rows.Credentials[i].Attributes.AppID = fixtureAppID
		rows.Credentials[i].Attributes.Legacy = map[string]string{"type": "github-app"}
	}
	return rows
}

// edited is Ada's own credential row with one field changed.
func edited(change func(*policyrev.CredentialRow)) policyfile.File {
	row := storedRows().Credentials[0]
	change(&row)
	return policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{row}}
}

// TestAPersonCannotRedirectACredential requires every edit of where a credential's secret is kept
// and of what it is to be refused: an owner who could write them would point their own row at
// another owner's stored key and make Cipher sign with it, and the change touches their own
// credential alone, so nobody else is asked.
//
// Its control is testdata/mutants/policywrite-no-store-facts.patch, which takes the rule out: the
// first case below then saves.
func TestAPersonCannotRedirectACredential(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		edit  func(*policyrev.CredentialRow)
		field string
	}{
		"another owner's address": {func(r *policyrev.CredentialRow) { r.StoreID = graceAddress }, "store_id"},
		"another type":            {func(r *policyrev.CredentialRow) { r.Attributes.Legacy["type"] = "github-app-kms" }, "type"},
		"another kind":            {func(r *policyrev.CredentialRow) { r.Attributes.Kind = "github-app-kms" }, "kind"},
		"another App id":          {func(r *policyrev.CredentialRow) { r.Attributes.AppID = "999" }, "app_id"},
		"the address and the type together": {func(r *policyrev.CredentialRow) {
			r.StoreID, r.Attributes.Legacy["type"] = graceAddress, "github-app-kms"
		}, "store_id"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, storedRows())
			r.owners[app] = ada
			r.signIn(ada)
			_, err := r.service.Propose(t.Context(), ada, "api", edited(c.edit))
			refusal := refusalOf(t, "an edit naming "+name, err)
			requireProblem(t, "an edit naming "+name, refusal, "credential "+app, ReasonCredentialStoreFact)
			named := false
			for _, p := range refusal.Problems {
				if p.Reason == ReasonCredentialStoreFact && len(p.Detail) > len(c.field) && p.Detail[:len(c.field)] == c.field {
					named = true
				}
			}
			if !named {
				t.Errorf("the refusal does not name %s: %+v", c.field, refusal.Problems)
			}
			r.wroteNothing("an edit naming " + name)
			if changes := r.changeRows(); changes != 1 {
				t.Fatalf("the refused edit left %d change rows; want the fixture's 1", changes)
			}
		})
	}
}

// TestARowIsBroughtUpToWhatTheStoreSaysNow requires an owner to be able to replace a stale fact
// with the one the store holds now: an App whose key really moves to Cloud KMS is brought up to
// date by its owner, which "the row never changes" would have locked out.
func TestARowIsBroughtUpToWhatTheStoreSaysNow(t *testing.T) {
	t.Parallel()
	rows := storedRows()
	rows.Credentials[0].StoreID = "secrets/stale"
	rows.Credentials[0].Attributes.Legacy["type"] = "github-app-kms"
	rows.Credentials[0].Attributes.Kind = "github-app-kms"
	r := newRig(t, rows)
	r.owners[app] = ada
	r.signIn(ada)
	change := r.propose(ada, "api", edited(func(*policyrev.CredentialRow) {}))
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("a row brought up to what the store says committed revision %d; want 2", head.Revision)
	}
	r.wrote("a row brought up to date", 2, 1)
}

// TestANewRowTakesTheStoresFacts requires a new row to be written with the store's address, type
// and App id where the file leaves them out, and refused where it names another owner's.
func TestANewRowTakesTheStoresFacts(t *testing.T) {
	t.Parallel()
	const widgets = "WIDGETS_APP"
	t.Run("a file that leaves them out", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, storedRows())
		r.owners[widgets] = ada
		r.signIn(ada)
		bare := policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{{
			Name: widgets, Attributes: policyrev.CredentialAttributes{Owner: ada, Tier: "agent"}}}}
		change := r.propose(ada, "api", bare)
		if head := r.confirm(change); head.Revision != 2 {
			t.Fatalf("a new row with no store facts committed revision %d; want 2", head.Revision)
		}
		for _, row := range r.rowsAt(2).Credentials {
			if row.Name != widgets {
				continue
			}
			if row.StoreID != "secrets/"+widgets || row.Attributes.Kind != "github-app" || row.Attributes.AppID != fixtureAppID {
				t.Fatalf("the stored row is %+v; want the store's address, type and App id", row)
			}
			return
		}
		t.Fatalf("the revision holds no %s row", widgets)
	})
	t.Run("a file that names another owner's address", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, storedRows())
		r.owners[widgets] = ada
		r.signIn(ada)
		theirs := policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{{
			Name: widgets, StoreID: graceAddress,
			Attributes: policyrev.CredentialAttributes{Owner: ada, Tier: "agent"}}}}
		_, err := r.service.Propose(t.Context(), ada, "api", theirs)
		requireProblem(t, "a new row naming another owner's address",
			refusalOf(t, "a new row naming another owner's address", err), "credential "+widgets, ReasonCredentialStoreFact)
		r.wroteNothing("a new row naming another owner's address")
	})
}

// TestACredentialOfAnUnconvertedKindGetsNoRow requires the write path to take GitHub Apps alone,
// which are what the conversion has moved. Ada owns a Google login and a plain secret as well. A row
// of either would keep a policy that decides nothing and that nothing compared with the rules that
// decide the secret. A policy on such a name without a row is refused too, and so is the row of an App
// that becomes a login with the stored secret. Her new App beside them is saved, so the kind is what
// each refusal rests on.
//
// Its control is the source mutant policywrite-unconverted-kind-written.
func TestACredentialOfAnUnconvertedKindGetsNoRow(t *testing.T) {
	t.Parallel()
	const login, plain, widgets = "ADA_GOOGLE_LOGIN", "ADA_API_KEY", "WIDGETS_APP"
	newRow := func(name string) policyrev.CredentialRow {
		return policyrev.CredentialRow{Name: name, Attributes: policyrev.CredentialAttributes{Owner: ada, Tier: "agent"}}
	}
	permit := func(name string) policyfile.Policy {
		return policyfile.Policy{ID: "ada/later", Text: `permit (principal, action == Action::"use", resource == Credential::"` + name +
			`") when { context.decision == "automatic" };`}
	}
	moved := edited(func(row *policyrev.CredentialRow) {
		row.Attributes.Kind, row.Attributes.AppID = policy.TypeGoogleLogin, ""
		row.Attributes.Legacy = map[string]string{policy.TagType: policy.TypeGoogleLogin}
	})
	for _, row := range []struct {
		name         string
		change       policyfile.File
		item, reason string // the refused problem, "" for a change that nobody administers
	}{
		{"a row of a login", policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{newRow(login)}},
			"credential " + login, ReasonCredentialNotConverted},
		{"a row of a secret with no type", policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{newRow(plain)}},
			"credential " + plain, ReasonCredentialNotConverted},
		{"a login and its policy", policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{newRow(login)},
			Policies: []policyfile.Policy{permit(login)}}, "credential " + login, ReasonCredentialNotConverted},
		{"a login beside a new App", policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{newRow(widgets), newRow(login)}},
			"credential " + login, ReasonCredentialNotConverted},
		{"an App whose stored secret is a login now", moved, "credential " + app, ReasonCredentialNotConverted},
		{"a policy on a login with no row", policyFile(permit(login)), "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, storedRows())
			r.owners[login], r.owners[plain], r.owners[widgets], r.owners[app] = ada, ada, ada, ada
			r.signIn(ada)
			stored := r.service.StoredSecret
			r.service.StoredSecret = func(ctx context.Context, name string) (StoredSecret, bool, error) {
				secret, found, err := stored(ctx, name)
				if kind, other := map[string]string{login: policy.TypeGoogleLogin, plain: "", app: policy.TypeGoogleLogin}[name]; other {
					secret.Type, secret.AppID = kind, func(context.Context) (string, error) { return "", nil }
				}
				return secret, found, err
			}
			refusal := refusalOf(t, row.name, mustRefuse(r, ada, row.change))
			if row.reason == "" {
				if refusal.Code != "POLICY_NOT_ADMINISTERED" {
					t.Fatalf("%s was refused %s %+v; want POLICY_NOT_ADMINISTERED", row.name, refusal.Code, refusal.Problems)
				}
			} else {
				requireProblem(t, row.name, refusal, row.item, row.reason)
			}
			r.wroteNothing(row.name)
			r.confirm(r.propose(ada, "api", policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{newRow(widgets)}}))
		})
	}
}

// TestAnExportedCredentialProposedBackIsNoChange requires an owner's own credential, taken from an
// export and proposed back as it is, to be no change at all: the rule above refuses nothing that an
// export carries.
func TestAnExportedCredentialProposedBackIsNoChange(t *testing.T) {
	t.Parallel()
	r := newRig(t, storedRows())
	r.owners[app] = ada
	r.signIn(ada)
	exported, err := r.service.Export(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	own := policyfile.File{Format: policyfile.Format}
	for _, row := range exported.Credentials {
		if row.Name == app {
			own.Credentials = append(own.Credentials, row)
		}
	}
	if len(own.Credentials) != 1 {
		t.Fatalf("the export holds %d rows of %s; want one", len(own.Credentials), app)
	}
	_, err = r.service.Propose(t.Context(), ada, "api", own)
	if refusal := refusalOf(t, "an exported credential proposed back", err); refusal.Code != "POLICY_NO_CHANGE" {
		t.Fatalf("an exported credential proposed back was refused %s %q; want POLICY_NO_CHANGE", refusal.Code, refusal.Detail)
	}
}

// TestAnUnreadableStoredSecretFailsTheProposal requires a store that cannot be read to fail a
// change of these facts as the outage it is, and not to be taken for a store with nothing to check:
// a reader whose error was ignored would let every edit of these fields through. A change that
// leaves the facts as they are asks the store nothing, so an outage stops no other edit.
func TestAnUnreadableStoredSecretFailsTheProposal(t *testing.T) {
	t.Parallel()
	r := newRig(t, storedRows())
	r.owners[app] = ada
	r.signIn(ada)
	unreachable := errors.New("the secret store is unreachable")
	r.service.StoredSecret = func(context.Context, string) (StoredSecret, bool, error) {
		return StoredSecret{}, false, unreachable
	}
	_, err := r.service.Propose(t.Context(), ada, "api", edited(func(r *policyrev.CredentialRow) { r.StoreID = graceAddress }))
	var refusal *Refusal
	if !errors.Is(err, unreachable) || errors.As(err, &refusal) {
		t.Fatalf("an edit of the address with no store to read = %v; want the store's own failure and no refusal", err)
	}
	r.wroteNothing("an edit whose store cannot be read")
	r.propose(ada, "api", edited(func(r *policyrev.CredentialRow) { r.Attributes.Tier = "human" }))
}

// TestAGuessOfAnothersAddressLearnsNothing requires one answer for a right and for a wrong guess of
// where another owner's key is kept: a person could otherwise find it by proposing rows of its name
// until one was refused for another reason. Neither answer holds the address.
func TestAGuessOfAnothersAddressLearnsNothing(t *testing.T) {
	t.Parallel()
	const graceApp = "GRACE_APP"
	answers := map[string]string{}
	for guess, address := range map[string]string{"right": "secrets/" + graceApp, "wrong": "secrets/a-guess"} {
		r := newRig(t, storedRows())
		r.owners[graceApp] = "grace@example.com"
		r.signIn(ada)
		theirs := newCredential(graceApp, ada)
		theirs.Credentials[0].StoreID = address
		_, err := r.service.Propose(t.Context(), ada, "api", theirs)
		refusal := refusalOf(t, "a row of another owner's name with a "+guess+" guess", err)
		answers[guess] = refusal.Code + " " + refusal.Error()
		if refusal.Code != "POLICY_NOT_ADMINISTERED" || strings.Contains(refusal.Error(), "secrets/"+graceApp) {
			t.Errorf("a %s guess was answered %v; want POLICY_NOT_ADMINISTERED with no address in it", guess, refusal)
		}
		r.wroteNothing("a row of another owner's name with a " + guess + " guess")
	}
	if answers["right"] != answers["wrong"] {
		t.Fatalf("a right guess is answered %q and a wrong one %q; want one answer", answers["right"], answers["wrong"])
	}
}

// TestANewCredentialIsWrittenBeforeItsProfile: a person administers a credential from the revision
// that holds its row, so a file that adds the credential and a profile of it at once is refused for
// the profile, and the two in turn are saved.
func TestANewCredentialIsWrittenBeforeItsProfile(t *testing.T) {
	t.Parallel()
	const widgets, read = "WIDGETS_APP", "WIDGETS_READ"
	r := newRig(t, storedRows())
	r.owners[widgets] = ada
	r.signIn(ada)
	credential := policyrev.CredentialRow{Name: widgets, Attributes: policyrev.CredentialAttributes{Owner: ada, Tier: "agent", Accounts: []string{"acme"}}}
	profile := policyrev.ProfileRow{Name: read, Credential: widgets, GitHub: json.RawMessage(githubScope)}

	_, err := r.service.Propose(t.Context(), ada, "api", policyfile.File{Format: policyfile.Format,
		Credentials: []policyrev.CredentialRow{credential}, Profiles: []policyrev.ProfileRow{profile}})
	refusal := refusalOf(t, "a new credential and its profile in one file", err)
	if refusal.Code != "POLICY_NOT_ADMINISTERED" || !slices.Equal(refusal.Items, []string{"profile " + read}) {
		t.Fatalf("a new credential and its profile in one file was refused %s %v; want POLICY_NOT_ADMINISTERED for the profile alone", refusal.Code, refusal.Items)
	}
	r.wroteNothing("a new credential and its profile in one file")

	r.confirm(r.propose(ada, "api", policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{credential}}))
	if head := r.confirm(r.propose(ada, "api", profilePut(profile))); head.Revision != 3 {
		t.Fatalf("the credential and then its profile committed revision %d; want 3", head.Revision)
	}
}

// TestACredentialWhoseOwnerMovesInTheCheckIsRefused: the owner tag is read once to decide whether a
// new row is held to the store's facts and once more for the author's right to it. A tag that moves
// to the author between the two would save a row whose address nobody compared with the store's.
func TestACredentialWhoseOwnerMovesInTheCheckIsRefused(t *testing.T) {
	t.Parallel()
	const graceApp = "GRACE_APP"
	r := newRig(t, storedRows())
	r.owners[graceApp] = "grace@example.com"
	r.signIn(ada)
	stored, reads := r.service.StoredSecret, 0
	r.service.StoredSecret = func(ctx context.Context, name string) (StoredSecret, bool, error) {
		secret, found, err := stored(ctx, name)
		if name == graceApp {
			if reads++; reads > 1 {
				secret.Owner = ada
			}
		}
		return secret, found, err
	}
	theirs := newCredential(graceApp, ada)
	theirs.Credentials[0].StoreID = "secrets/a-guess"
	_, err := r.service.Propose(t.Context(), ada, "api", theirs)
	refusal := refusalOf(t, "a new row whose owner tag moved during the check", err)
	if reads < 2 {
		t.Fatalf("the owner tag was read %d times; this case is about the second read", reads)
	}
	if refusal.Code != "POLICY_NOT_ADMINISTERED" || !slices.Contains(refusal.Items, "credential "+graceApp) {
		t.Fatalf("a new row whose owner tag moved during the check was refused %s %v; want POLICY_NOT_ADMINISTERED naming it", refusal.Code, refusal.Items)
	}
	r.wroteNothing("a new row whose owner tag moved during the check")
}

// TestNoStoredSecretIsReadUnderTheHeadsLock: a new credential is held to its stored secret, whose owner
// tag, address and App id the confirmation reads again before its transaction, and not inside it, where
// every decision would wait for the secret store. An owner tag that moved after the proposal still
// refuses the confirmation.
//
// Its control is testdata/mutants/policywrite-stored-secret-read-under-the-lock.patch.
func TestNoStoredSecretIsReadUnderTheHeadsLock(t *testing.T) {
	t.Parallel()
	const widgets = "WIDGETS_APP"
	r := newRig(t, storedRows())
	r.owners[widgets] = ada
	r.signIn(ada)
	stored, reads, locked := r.service.StoredSecret, map[string]int{}, false
	read := func(what string) {
		if reads[what]++; locked {
			t.Errorf("the secret store was asked for the %s of %s inside the apply transaction", what, widgets)
		}
	}
	r.service.StoredSecret = func(ctx context.Context, name string) (StoredSecret, bool, error) {
		read("tags")
		secret, found, err := stored(ctx, name)
		id := secret.AppID
		secret.AppID = func(ctx context.Context) (string, error) {
			read("App id")
			return id(ctx)
		}
		return secret, found, err
	}
	change := r.propose(ada, "api", newCredential(widgets, ada))

	r.owners[widgets] = "grace@example.com"
	_, err := r.service.Confirm(t.Context(), change.ID, ada, change.ReportHash)
	if refusal := refusalOf(t, "a confirmation after the owner tag moved", err); refusal.Code != "POLICY_NOT_ADMINISTERED" {
		t.Fatalf("a confirmation after the owner tag moved was refused %s %q; want POLICY_NOT_ADMINISTERED", refusal.Code, refusal.Detail)
	}
	r.owners[widgets] = ada

	clear(reads)
	r.service.hooks.BeforeTransaction = func(context.Context) { locked = true }
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("the confirmation committed revision %d; want 2", head.Revision)
	}
	if reads["tags"] != 1 || reads["App id"] != 1 {
		t.Errorf("the confirmation read the stored secret's tags %d times and its App id %d times; want each once, before its transaction", reads["tags"], reads["App id"])
	}
}

// TestTheCheckUnderTheHeadsLockTakesNoSecondConnection: from its transaction on, a confirmation takes one
// connection of the pool. The decisions that wait for the policy head can hold every other connection, so a
// check that needed a second one would wait for them while they wait for its lock. The change adds a profile
// behind no proxy, whose earlier rows the check reads, and the groups are taken at the head, as a deployment
// takes them.
//
// Its controls are testdata/mutants/policywrite-groups-taken-again-under-the-lock.patch and
// testdata/mutants/policywrite-old-rows-read-beside-the-lock.patch.
func TestTheCheckUnderTheHeadsLockTakesNoSecondConnection(t *testing.T) {
	t.Parallel()
	r := newRig(t, storedRows())
	r.signIn(ada)
	groups := r.service.Groups
	r.service.Groups = func(ctx context.Context) (record.Groups, error) {
		if _, err := r.st.PolicyHead(ctx); err != nil {
			return nil, err
		}
		return groups(ctx)
	}
	change := r.propose(ada, "api", profilePut(policyrev.ProfileRow{Name: "SITE_READ", Credential: app, GitHub: json.RawMessage(githubScope)}))
	before := int64(-1)
	r.service.hooks.BeforeTransaction = func(context.Context) { before = r.st.Pool.Stat().AcquireCount() }
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("the confirmation committed revision %d; want 2", head.Revision)
	}
	if before < 0 {
		t.Fatal("the confirmation did not reach its transaction")
	}
	if taken := r.st.Pool.Stat().AcquireCount() - before; taken != 1 {
		t.Errorf("the confirmation took %d connections from its transaction on; want its transaction's own alone", taken)
	}
}

// TestAPersonCannotMoveACredentialsProxyFloor requires a credential's proxy tag to stay what its row
// says, whatever the secret store's own tag says now: without it a profile of the credential could
// be served with no proxy, and a tag written after the conversion is not one anybody reviewed.
func TestAPersonCannotMoveACredentialsProxyFloor(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ tag, stored string }{
		"removed while the store names it":      {"", "github"},
		"removed after the store dropped it":    {"", ""},
		"another kind":                          {"elsewhere", "github"},
		"another kind that the store names now": {"elsewhere", "elsewhere"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rows := profileFixture()
			// No profile of the credential is left to refuse the change on its own account.
			rows.Profiles = slices.DeleteFunc(rows.Profiles, func(row policyrev.ProfileRow) bool { return row.Credential == app })
			r := rigWithKinds(t, rows)
			r.signIn(ada)
			stored := r.service.StoredSecret
			r.service.StoredSecret = func(ctx context.Context, name string) (StoredSecret, bool, error) {
				secret, found, err := stored(ctx, name)
				secret.Proxy = c.stored
				return secret, found, err
			}
			edit := newCredential(app, ada)
			edit.Credentials[0].StoreID = "secrets/github-app"
			if c.tag != "" {
				edit.Credentials[0].Attributes.Legacy[policy.TagProxy] = c.tag
			}
			_, err := r.service.Propose(t.Context(), ada, "api", edit)
			requireProblem(t, name, refusalOf(t, name, err), "credential "+app, ReasonCredentialStoreFact)
			r.wroteNothing(name)

			// The same edit with the tag as it is goes through, so the refusal is of the tag.
			edit.Credentials[0].Attributes.Legacy[policy.TagProxy] = "github"
			edit.Credentials[0].Attributes.Accounts = []string{"acme", "widgets"}
			r.confirm(r.propose(ada, "api", edit))
		})
	}
}

// TestANewCredentialTakesItsProxyFloorFromTheStore requires a new credential to be written with the
// proxy tag its stored secret has, and a file that names another to be refused.
func TestANewCredentialTakesItsProxyFloorFromTheStore(t *testing.T) {
	t.Parallel()
	const widgets = "WIDGETS_APP"
	r := newRig(t, storedRows())
	r.owners[widgets] = ada
	r.signIn(ada)
	stored := r.service.StoredSecret
	r.service.StoredSecret = func(ctx context.Context, name string) (StoredSecret, bool, error) {
		secret, found, err := stored(ctx, name)
		secret.Proxy = "github"
		return secret, found, err
	}
	other := newCredential(widgets, ada)
	other.Credentials[0].Attributes.Legacy[policy.TagProxy] = "elsewhere"
	_, err := r.service.Propose(t.Context(), ada, "api", other)
	requireProblem(t, "a new credential of another proxy", refusalOf(t, "a new credential of another proxy", err), "credential "+widgets, ReasonCredentialStoreFact)
	r.wroteNothing("a new credential of another proxy")

	r.confirm(r.propose(ada, "api", newCredential(widgets, ada)))
	exported, err := r.service.Export(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range exported.Credentials {
		if row.Name == widgets {
			if tag := row.Attributes.Legacy[policy.TagProxy]; tag != "github" {
				t.Fatalf("a new credential was written with the proxy tag %q; want the store's, github", tag)
			}
			return
		}
	}
	t.Fatalf("the export holds no row of %s", widgets)
}
