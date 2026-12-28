package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ownerGroup is a group of people that may own a credential, and its one member.
type ownerGroup struct{ address, member string }

func (g ownerGroup) owner() string { return record.GroupPrefix + g.address }

var (
	northOwners = ownerGroup{address: "north-owners@example.com", member: "nora@example.com"}
	southOwners = ownerGroup{address: "south-owners@example.com", member: "sam@example.com"}
)

// Each deployment stores commonApp, and its own owner table says who owns it there.
const (
	commonApp   = "COMMON_APP"
	commonRead  = "COMMON_READ"
	assignedApp = "ASSIGNED_APP"
)

func appOwnedBy(name, owner string) memory.Secret {
	secret := policytest.Proxied(policytest.TypeSecret(name, owner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github")
	secret.Tags[policy.TagGitHubOwners] = standAccount
	return secret
}

func readProfileOf(name, app string) string {
	return `{"name": "` + name + `", "source": "` + app + `", "github": {"value": "installations", ` +
		`"accounts": ["` + standAccount + `"], "permissions": {"contents": "read", "metadata": "read"}}}`
}

// bothGroups is one deployment's own view of the directory. Every deployment can read both groups, so
// a member of the other one is refused because of who owns the credential, and not because their
// group is unknown.
func bothGroups() map[string][]string {
	return map[string][]string{northOwners.address: {northOwners.member}, southOwners.address: {southOwners.member}}
}

// ownerIn is the owner the policy of the rig's deployment holds for credential.
func (r *policyRig) ownerIn(t *testing.T, credential string) string {
	t.Helper()
	held, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the policy: %v", err)
	}
	index := slices.IndexFunc(held.Credentials, func(row policyrev.CredentialRow) bool { return row.Name == credential })
	if index < 0 {
		t.Fatalf("the policy holds no credential %s", credential)
	}
	return held.Credentials[index].Attributes.Owner
}

// settle applies file as author, with the approval of a member of each group it waits for. It only
// sets a deployment up. Under the control a change waits for the wrong group here too, and the
// checks that follow must be what finds that out.
func (r *policyRig) settle(t *testing.T, author string, directory map[string][]string, file policyfile.File) {
	t.Helper()
	change, err := r.propose(t, author, "command", file)
	if err != nil {
		t.Fatalf("propose the set-up as %s: %v", author, err)
	}
	for _, owner := range change.OwnersWaiting {
		address, _ := record.GroupOf(owner)
		if len(directory[address]) == 0 {
			t.Fatalf("the set-up waits for %s, which has no member here", owner)
		}
		approver := directory[address][0]
		r.signInAs(t, approver)
		if err := r.Writes.Approve(testwait.Context(t), change.ID, approver, change.ReportHash); err != nil {
			t.Fatalf("approve the set-up as %s: %v", approver, err)
		}
	}
	if _, err := r.confirm(t, author, change.ID, change.ReportHash); err != nil {
		t.Fatalf("confirm the set-up as %s: %v", author, err)
	}
}

// TestOnlyTheConfiguredGroupApproves runs one build as two deployments that share nothing: each has
// its own database, profiles file and owner table, and gives the same credential name to another
// group. In each, only a member of the group its own table names can approve a change.
//
// Its control is the source mutant e2e-one-group-for-every-deployment, a build that puts the north
// group in place of whichever group is configured. The north deployment cannot see that, and in the
// south one a member of the north group approves.
func TestOnlyTheConfiguredGroupApproves(t *testing.T) {
	t.Parallel()
	for _, deployment := range []struct {
		name       string
		own, other ownerGroup
	}{
		{"north", northOwners, southOwners},
		{"south", southOwners, northOwners},
	} {
		t.Run(deployment.name, func(t *testing.T) {
			t.Parallel()
			onlyTheConfiguredGroupApproves(t, deployment.own, deployment.other)
		})
	}
}

func onlyTheConfiguredGroupApproves(t *testing.T, own, other ownerGroup) {
	directory := bothGroups()
	r := newPolicyRig(t, policyRigOptions{
		noApps: true, secrets: []memory.Secret{appOwnedBy(commonApp, own.owner())}, owners: map[string]string{commonApp: own.owner()},
		groups: directory, profiles: []string{readProfileOf(commonRead, commonApp)},
	})
	if owner := r.ownerIn(t, commonApp); owner != own.owner() {
		t.Fatalf("the conversion gave %s to %s; this deployment's table names %s", commonApp, owner, own.owner())
	}
	// Proposing takes a permit, so the owners let one person who is not among them propose.
	r.settle(t, own.member, directory, policyfile.File{Format: policyfile.Format, Policies: []policyfile.Policy{{
		ID: "common/administrator", Text: `permit (principal in Person::"` + policyAdministrator +
			`", action == Action::"administer", resource == Credential::"` + commonApp + `") when { context.decision == "automatic" };`,
	}}})

	const permit = "common/administrator-reads"
	change := r.machineOf(t, policyAdministrator).proposed(t, policyfile.File{Format: policyfile.Format,
		Policies: []policyfile.Policy{permitUse(permit, policyAdministrator, commonRead, "")}})
	written := r.writes(t)

	r.signInAs(t, other.member)
	if err := r.Writes.Approve(testwait.Context(t), change.ID, other.member, change.ReportHash); !errors.Is(err, policyfile.ErrChangeNotFound) {
		t.Fatalf("%s of %s approves a change of a credential that %s owns here, answered %v; want %v",
			other.member, other.owner(), own.owner(), err, policyfile.ErrChangeNotFound)
	}
	browser, path, page := r.changePage(t, other.member, change.ID)
	if page.Status != http.StatusNotFound {
		t.Fatalf("%s of %s is shown the change: %d %s", other.member, other.owner(), page.Status, page.Body)
	}
	if res := browser.FromPage(t, path+"/approve", pageForm(t, browser.Get(t, "/policy/new"))); res.Status != http.StatusNotFound {
		t.Fatalf("%s's approval on the page = %d %s; want 404", other.member, res.Status, res.Body)
	}
	waiting, err := r.Writes.View(testwait.Context(t), change.ID, policyAdministrator)
	if err != nil || !slices.Equal(waiting.OwnersWaiting, []string{own.owner()}) || len(waiting.Approvals) != 0 {
		t.Fatalf("after those the change waits for %v with the approvals %+v (%v); want it to wait for %s with none",
			waiting.OwnersWaiting, waiting.Approvals, err, own.owner())
	}

	browser, path, page = r.changePage(t, own.member, change.ID)
	if res := browser.FromPage(t, path+"/approve", pageForm(t, page)); res.Status != http.StatusSeeOther {
		t.Fatalf("the approval of %s, a member of %s, = %d %s; want 303", own.member, own.owner(), res.Status, res.Body)
	}
	approved, err := r.Writes.View(testwait.Context(t), change.ID, policyAdministrator)
	if err != nil || len(approved.OwnersWaiting) != 0 || len(approved.Approvals) != 1 ||
		approved.Approvals[0].Owner != own.owner() || approved.Approvals[0].Approver != own.member {
		t.Fatalf("the change waits for %v with the approvals %+v (%v); want %s's alone, for %s",
			approved.OwnersWaiting, approved.Approvals, err, own.member, own.owner())
	}

	// The approver leaves the group at the last moment: the confirmation has found every approval in
	// place and waits for its author's session, which this transaction holds.
	browser, path, page = r.changePage(t, policyAdministrator, change.ID)
	form, cookie := pageForm(t, page), browser.Cookie(t, pageSessionCookie)
	secret, err := base64.RawURLEncoding.DecodeString(cookie)
	if err != nil {
		t.Fatalf("the author's browser holds no page session: %v", err)
	}
	holder, err := r.Store.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	session := store.BrowserSessionRef{Hash: sha256.Sum256(secret), Login: policyAdministrator}
	if err := store.HoldBrowserSessionTx(testwait.Context(t), holder, session, time.Now()); err != nil {
		t.Fatalf("hold the author's session: %v", err)
	}
	confirmed := make(chan pageAnswer, 1)
	go postFromPage(testwait.Context(t), r.URL, cookie, path+"/confirm", form, confirmed)
	storetest.AwaitLockWaiters(t, r.Store.Pool, holder, 1)
	r.Groups.Set(own.address)
	if err := holder.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("let the author's session go: %v", err)
	}
	refused := testwait.Receive(t, "the confirmation's answer", confirmed)
	if refused.err != nil || refused.status != http.StatusConflict || !strings.Contains(refused.body, "this change waits for "+own.owner()) {
		t.Fatalf("the confirmation after %s left %s = %d (%v) %s; want 409, waiting for that group again",
			own.member, own.owner(), refused.status, refused.err, refused.body)
	}
	if now := r.writes(t); now != written {
		t.Fatalf("the approvals and the refused confirmation left %+v; want nothing written, %+v", now, written)
	}

	// Back in the group, the same approval carries the same form.
	r.Groups.Set(own.address, own.member)
	if res := browser.FromPage(t, path+"/confirm", form); res.Status != http.StatusSeeOther {
		t.Fatalf("the author's confirmation = %d %s; want 303", res.Status, res.Body)
	}
	written.revisions, written.audits, written.rows = written.revisions+1, written.audits+1, written.rows+1
	if now := r.writes(t); now != written {
		t.Fatalf("the confirmation left %+v; want one revision, one audit row and one row, %+v", now, written)
	}
	applied := []appliedItem{{Actor: policyAdministrator, Revision: r.head(t).RevisionString(), Item: "policy", Key: permit, Op: "put", Via: "command"}}
	if audited := r.appliedItems(t, change.ID); !slices.Equal(audited, applied) {
		t.Fatalf("the audit holds %+v; want %+v", audited, applied)
	}
}

// anyAddress finds an owner, or anyone else, that a text names.
var anyAddress = regexp.MustCompile(`[[:alnum:]._%+-]+@[[:alnum:]-]+(\.[[:alnum:]-]+)+`)

// TestAConversionRefusesACredentialWithNoAssignedOwner starts a deployment whose owner table leaves
// one of its two credentials out. The conversion names that credential and nobody who could own it,
// and commits nothing, the assigned credential included. The same database then converts once the
// table names an owner, so the missing entry alone stopped it.
//
// Its control is the source mutant e2e-owner-from-tag, a build that takes the secret's own owner tag
// for the missing entry, and so converts. The test is not parallel, since it reads the whole log.
func TestAConversionRefusesACredentialWithNoAssignedOwner(t *testing.T) {
	logged := policytest.CaptureLog(t)
	st := storetest.Open(t)
	secrets := []memory.Secret{appOwnedBy(commonApp, northOwners.owner()), appOwnedBy(assignedApp, southOwners.owner())}
	profiles := []string{readProfileOf(commonRead, commonApp), readProfileOf("ASSIGNED_READ", assignedApp)}
	owners := map[string]string{assignedApp: southOwners.owner()}

	stored := memory.New(secrets...)
	loader := policytest.Bind(policytest.Loader(stored), st)
	// Built beside the rig, so the opt-in the rig derives is written here: both Apps the store holds.
	loader.Profiles = policytest.Profiles(t, policytest.PolicyStore(policytest.KindsFileOf(policyKinds, profiles...), commonApp, assignedApp))
	source := &cedarsource.Source{
		DB: st.Pool, Secrets: stored, Configuration: loader.Configuration, Profiles: loader.Profiles,
		Persons:  []string{policyOwner, policyMember},
		Owners:   func() (map[string]string, error) { return owners, nil },
		Evidence: func(context.Context) (cedarsource.Evidence, error) { return cedarsource.Evidence{}, nil },
		Gate:     policygate.Run,
	}
	loader.Policies, loader.Converted = source, source.Converted
	_, err := policy.NewCurrentOn(t.Context(), loader, reloadInterval, clocktest.New(time.Now()))
	if err == nil {
		t.Fatalf("a deployment that assigns %s no owner converted", commonApp)
	}
	if !strings.Contains(err.Error(), commonApp+" (missing from the owner table)") || strings.Contains(err.Error(), assignedApp) {
		t.Fatalf("the conversion is refused with %v; want it to name %s as missing from the owner table, and not %s", err, commonApp, assignedApp)
	}
	for what, text := range map[string]string{"refusal": err.Error(), "log": logged.String()} {
		if named := anyAddress.FindString(text); named != "" || strings.Contains(text, policy.OwnerShared) {
			t.Errorf("the %s names an owner that nobody assigned (%q): %s", what, named, text)
		}
	}
	if held := policyWritesIn(t, st); held != (policyWrites{}) {
		t.Fatalf("the refused conversion left %+v; want nothing", held)
	}
	var conversions int
	if err := st.Pool.QueryRow(testwait.Context(t), `select count(*) from policy_conversions`).Scan(&conversions); err != nil || conversions != 0 {
		t.Fatalf("the refused conversion is recorded %d times (%v); want none", conversions, err)
	}

	owners[commonApp] = northOwners.owner()
	r := newPolicyRig(t, policyRigOptions{noApps: true, store: st, secrets: secrets, owners: owners, groups: bothGroups(), profiles: profiles})
	for credential, owner := range owners {
		if held := r.ownerIn(t, credential); held != owner {
			t.Errorf("with every credential assigned, %s is owned by %s; the table names %s", credential, held, owner)
		}
	}
}
