package e2e

import (
	"bytes"
	"encoding/json"
	"html"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/policywrite"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The deployment of this file. UNPROXIED_APP and LIMITED_APP are stored with no proxy tag, so a
// profile of either is held to a kind by its own row alone, and TAGGED_APP is tagged with the
// github kind, so every profile of it is held to that kind whatever its row says.
// UNPROXIED_BARE is the profile that has no proxy before any of this: it lists two repositories,
// and its release hands the session a token of the stand, which is the control of every "no
// token" below.
const (
	unproxiedApp  = "UNPROXIED_APP"
	unproxiedRead = "UNPROXIED_READ"
	unproxiedBare = "UNPROXIED_BARE"
	taggedApp     = "TAGGED_APP"
	taggedRead    = "TAGGED_READ"
	limitedApp    = "LIMITED_APP"
	limitedRead   = "LIMITED_READ"

	// outsideRepository is a repository of the stand's account that its installation does not
	// hold: the stand holds two, both of them on the lists here, so a third is outside both.
	outsideRepository = standAccount + "/tools"

	reasonProfileNeedsProxy = "profile-needs-proxy"

	// handedBareWords is what the change page says of every profile that comes to have no proxy,
	// before its author confirms it (scopediff's handedBare).
	handedBareWords = "the token is handed to the session, and no host limits it"
)

func unproxiedOptions() policyRigOptions {
	app := func(name string, tagged bool) memory.Secret {
		secret := policytest.TypeSecret(name, policyOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		secret.Tags[policy.TagGitHubOwners] = standAccount
		if tagged {
			secret = policytest.Proxied(secret, "github")
		}
		return secret
	}
	installations := `"github": {"value": "installations", "accounts": ["` + standAccount + `"], ` +
		`"permissions": {"contents": "read", "metadata": "read", "statuses": "write"}}`
	return policyRigOptions{
		noApps:  true,
		secrets: []memory.Secret{app(unproxiedApp, false), app(taggedApp, true), app(limitedApp, false)},
		owners:  map[string]string{unproxiedApp: policyOwner, taggedApp: policyOwner, limitedApp: policyOwner},
		profiles: []string{
			`{"name": "` + unproxiedRead + `", "source": "` + unproxiedApp + `", "proxy": "github", ` + installations + `}`,
			`{"name": "` + unproxiedBare + `", "source": "` + unproxiedApp + `", "github": {"value": "token", "accounts": ["` + standAccount + `"], ` +
				`"repositories": ["` + widgets + `", "` + gadgets + `"], "permissions": {"contents": "read", "metadata": "read"}}}`,
			`{"name": "` + taggedRead + `", "source": "` + taggedApp + `", ` + installations + `}`,
			`{"name": "` + limitedRead + `", "source": "` + limitedApp + `", "proxy": "github", ` + installations + `}`,
		},
	}
}

// bareRow is a new profile of credential with no proxy, whose token reads repositories, or every
// repository of the installation where none is given.
func bareRow(name, credential string, repositories ...string) policyrev.ProfileRow {
	github := map[string]any{"value": "token", "accounts": []string{standAccount}, "permissions": map[string]string{"contents": "read", "metadata": "read"}}
	if len(repositories) != 0 {
		github["repositories"] = repositories
	}
	raw, err := json.Marshal(github)
	if err != nil {
		panic(err)
	}
	return policyrev.ProfileRow{Name: name, Credential: credential, GitHub: raw}
}

// useLike is the converted automatic use permit of from, with to named in its place: the permit a
// new profile needs, since a profile row by itself admits nobody.
func (r *policyRig) useLike(t *testing.T, credential, from, to string) policyfile.Policy {
	t.Helper()
	id := "converted/" + credential + "/use/" + from + "/1"
	text, named := r.policyText(t, id), `Profile::"`+from+`"`
	if strings.Count(text, named) != 1 {
		t.Fatalf("%s names %s other than once: %s", id, from, text)
	}
	return policyfile.Policy{ID: "unproxied/use-" + strings.ToLower(to), Text: strings.Replace(text, named, `Profile::"`+to+`"`, 1) + ";"}
}

// tokenOf releases grantID and answers the token of the stand it hands the session for name, or
// "" where it hands none. The token is never printed.
func (r *policyRig) tokenOf(t *testing.T, s session, grantID, name string) string {
	t.Helper()
	status, body := r.releaseOf(t, s, grantID)
	if status != http.StatusOK || !holdsStandToken(body) {
		return ""
	}
	var answer struct {
		Values map[string]string `json:"values"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("the release of %s is no JSON document: %v", grantID, err)
	}
	value := answer.Values[name]
	if strings.HasPrefix(value, standTokenPrefix) {
		return value
	}
	var installations struct {
		Installations map[string]struct {
			Token string `json:"token"`
		} `json:"installations"`
	}
	if json.Unmarshal([]byte(value), &installations) == nil && strings.HasPrefix(installations.Installations[standAccount].Token, standTokenPrefix) {
		return installations.Installations[standAccount].Token
	}
	t.Fatalf("the release of %s holds a token of the stand, but not as the value of %s", grantID, name)
	return ""
}

// readWithToken sends GET path to GitHub with token as the session that holds it does, with Cipher
// nowhere between, and answers the call the stand recorded: GitHub holds the token's scope.
func (r *policyRig) readWithToken(t *testing.T, token, path string) proxyrulestest.GitHubCall {
	t.Helper()
	from := r.mark()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, r.mint.URL()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s at the stand: %v", path, err)
	}
	_, _ = io.Copy(io.Discard, answer.Body)
	answer.Body.Close()
	call, seen := r.standCallSince(from, http.MethodGet, path)
	if !seen {
		t.Fatalf("the stand recorded no GET %s", path)
	}
	return call
}

// bareWorks is UNPROXIED_BARE as it has always worked: its grant hands the session a token of the
// stand. It is also the control of the token search: a search that cannot find this token finds
// no token anywhere.
func (r *policyRig) bareWorks(t *testing.T, what string, s session) {
	t.Helper()
	if token := r.tokenOf(t, s, r.grant(t, s, unproxiedBare), unproxiedBare); token == "" {
		t.Fatalf("%s: the release of %s holds no token of the stand; want one, as before, or the search for a token cannot see one", what, unproxiedBare)
	}
}

// requireNotGranted requires that a request for name is not granted and hands out no token, and
// answers its body, which is searched and never printed.
func (r *policyRig) requireNotGranted(t *testing.T, what string, s session, name string) []byte {
	t.Helper()
	from := r.mark()
	status, body := r.requestFor(t, s, name)
	if holdsStandToken(body) {
		t.Fatalf("%s: the answer to a request for %s holds a token of the stand", what, name)
	}
	if status == http.StatusOK {
		if created := decode[wireCreateRequestResponse](t, body); created.State == "granted" || created.GrantID != nil {
			t.Fatalf("%s: the request for %s was %s; want it refused", what, name, created.State)
		}
	}
	r.requireNoTokenRequestSince(t, what, from)
	return body
}

// requireRefusedAs requires that answer is 400 POLICY_INVALID with a problem of reason on item,
// whose detail holds each of named.
func (r *policyRig) requireRefusedAs(t *testing.T, what string, answer changeAnswer, reason, item string, named ...string) {
	t.Helper()
	if answer.status != http.StatusBadRequest || answer.code != codePolicyInvalid {
		t.Fatalf("%s answered %d %s; want 400 %s with %s", what, answer.status, answer.code, codePolicyInvalid, reason)
	}
	for _, problem := range answer.refuse {
		if problem.Reason != reason || problem.Item != item {
			continue
		}
		for _, name := range named {
			if !strings.Contains(problem.Detail, name) {
				t.Fatalf("%s was refused %s on %s, but its detail does not name %s", what, reason, item, name)
			}
		}
		return
	}
	t.Fatalf("%s was refused with %+v; want %s on %s", what, answer.refuse, reason, item)
}

// requireNothingWrittenSince requires that the revision, the applied items, the recorded changes
// and the audit rows are where they were.
func (r *policyRig) requireNothingWrittenSince(t *testing.T, what string, revision int64, items, changes, audit int) {
	t.Helper()
	nowRevision, nowItems := r.state(t)
	nowChanges, nowAudit := r.recordedChanges(t)
	if nowRevision != revision || nowItems != items || nowChanges != changes || nowAudit != audit {
		t.Fatalf("%s left revision %d, %d applied items, %d recorded changes and %d audit rows (were %d, %d, %d and %d); want nothing written",
			what, nowRevision, nowItems, nowChanges, nowAudit, revision, items, changes, audit)
	}
}

// confirmSeeing confirms change in the browser as its author does, having first required that its
// page, before the confirmation, shows each of shown.
func (r *policyRig) confirmSeeing(t *testing.T, author string, change policyfile.Change, shown ...string) int {
	t.Helper()
	path := "/policy/changes/" + change.ID.String()
	browser := ciphertest.NewBrowser(t, r.URL, http.DefaultTransport, r.issuer)
	signInToPolicyPage(t, browser, path, author)
	page := browser.Get(t, path)
	if page.Status != http.StatusOK {
		t.Fatalf("the change page answered %d, want 200", page.Status)
	}
	text := html.UnescapeString(page.Body)
	for _, want := range shown {
		if !strings.Contains(text, want) {
			t.Fatalf("the change page does not show %q before the confirmation", want)
		}
	}
	return browser.FromPage(t, path+"/confirm", url.Values{
		"token": {policyFormValue(t, page.Body, "token")}, "expires": {policyFormValue(t, page.Body, "expires")},
	}).Status
}

// proposeAndConfirm proposes file through the API as its author and confirms it on the page, where
// it must show each of shown first.
func (r *policyRig) proposeAndConfirm(t *testing.T, what, author string, file policyfile.File, shown ...string) {
	t.Helper()
	answer := r.proposeOverAPI(t, author, file)
	if answer.status != http.StatusCreated {
		t.Fatalf("%s answered %d %s %+v; want it taken", what, answer.status, answer.code, answer.refuse)
	}
	if status := r.confirmSeeing(t, author, answer.change, shown...); status != http.StatusSeeOther {
		t.Fatalf("the confirmation of %s answered %d, want 303", what, status)
	}
	if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("load the policy after %s: %v", what, err)
	}
}

// TestABareProfileKeepsItsGrantAcrossTheConversion is the profile that had no proxy before: its
// grant, taken before the conversion, goes on handing the session its token after it.
func TestABareProfileKeepsItsGrantAcrossTheConversion(t *testing.T) {
	t.Parallel()
	options := unproxiedOptions()
	options.convertLater = true
	r := newPolicyRig(t, options)
	s := r.enrol(t, policyOwner)
	grantID := r.grant(t, s, unproxiedBare)
	if r.tokenOf(t, s, grantID, unproxiedBare) == "" {
		t.Fatalf("before the conversion the release of %s holds no token of the stand", unproxiedBare)
	}
	r.convert(t)
	if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("refresh the converting build: %v", err)
	}
	if !r.conversionRecorded(t) {
		t.Fatal("the store records no conversion after the converting build loaded")
	}
	if r.tokenOf(t, s, grantID, unproxiedBare) == "" {
		t.Fatalf("after the conversion the grant of %s taken before it hands out no token; want it kept", unproxiedBare)
	}
	r.bareWorks(t, "a new grant after the conversion", s)
}

// unproxiedPermits is every policy of the head that names profile, and the ids a removal takes
// them out by. A profile row by itself admits nobody, so these are what admit it.
func (r *policyRig) unproxiedPermits(t *testing.T, profile string) ([]policyfile.Policy, []string) {
	t.Helper()
	rows, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the head: %v", err)
	}
	var policies []policyfile.Policy
	var ids []string
	for _, held := range rows.Policies {
		if strings.Contains(held.Text, `Profile::"`+profile+`"`) {
			policies = append(policies, policyfile.Policy{ID: held.ID, Text: held.Text})
			ids = append(ids, held.ID)
		}
	}
	if len(policies) == 0 {
		t.Fatalf("no policy of the head names %s; want the permits that admit it", profile)
	}
	return policies, ids
}

// unproxiedRenamed is each of naming with the profile to in the place of from, under an id of
// prefix and its position: the permits a copy of that profile's row needs.
func unproxiedRenamed(naming []policyfile.Policy, from, to, prefix string) []policyfile.Policy {
	renamed := make([]policyfile.Policy, 0, len(naming))
	for i, held := range naming {
		renamed = append(renamed, policyfile.Policy{ID: prefix + string(rune('a'+i)),
			Text: strings.ReplaceAll(held.Text, `Profile::"`+from+`"`, `Profile::"`+to+`"`)})
	}
	return renamed
}

// TestAProxiedProfileIsNeverRecreatedBare covers a proxied profile removed and written again. The
// same name with no kind is refused as a repair that takes the kind off, with nothing written and
// nothing released. The identical row is taken while a second live profile of its credential binds
// the hosts of its kind, and refused once none does: each host a written row binds is weighed
// against the hosts the live revision binds for that credential, so a host no live profile binds
// any longer stays gone (policywrite's proxyHostProblems). The grant taken before the removal stays
// refused for good, a new request is decided fresh, the same row under a new name is decided fresh
// too, and the old grant gives nothing under either name and is used nowhere between the removal
// and the restoration.
func TestAProxiedProfileIsNeverRecreatedBare(t *testing.T) {
	t.Parallel()
	const twin = unproxiedRead + "_TWIN"
	r := newPolicyRig(t, unproxiedOptions())
	s := r.enrol(t, policyOwner)
	r.bareWorks(t, "before", s)
	old := r.grant(t, s, unproxiedRead)
	if status, body := r.releaseOf(t, s, old); status != http.StatusOK || holdsStandToken(body) {
		t.Fatalf("the release of %s answered %d and holds a token of the stand: %t; want placeholders alone", unproxiedRead, status, holdsStandToken(body))
	}

	row := r.repairRow(t, unproxiedRead)
	policies, ids := r.unproxiedPermits(t, unproxiedRead)

	// A second profile of the same credential behind the same kind, taken because a live profile
	// of that credential binds those hosts today: it is what holds them bound over the removal.
	second := row
	second.Name = twin
	secondPolicies := unproxiedRenamed(policies, unproxiedRead, twin, "unproxied/twin-")
	r.proposeAndConfirm(t, "a second profile of "+unproxiedApp+" behind the kind "+row.ProxyKind, policyOwner,
		policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{second}, Policies: secondPolicies}, twin)

	r.putPolicy(t, policyOwner, policyfile.File{Format: policyfile.Format,
		Remove: policyfile.Remove{Profiles: []string{unproxiedRead}, Policies: ids}})
	if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("load the policy after the removal: %v", err)
	}

	// The same name with no kind.
	bare := row
	bare.ProxyKind, bare.PrivateKind = "", nil
	revision, items := r.state(t)
	changes, audit := r.recordedChanges(t)
	answer := r.proposeOverAPI(t, policyOwner, policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{bare}, Policies: policies})
	r.requireRefusedAs(t, "the re-creation of "+unproxiedRead+" with no kind", answer, reasonPrivateKindRemoved, "profile "+unproxiedRead)
	r.requireNothingWrittenSince(t, "the refused re-creation", revision, items, changes, audit)
	r.requireNotGranted(t, "after the refused re-creation", s, unproxiedRead)

	// The identical row again, which the hosts twin still binds let back in, and the same row under
	// a new name.
	r.proposeAndConfirm(t, "the identical row of "+unproxiedRead, policyOwner,
		policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{row}, Policies: policies})
	again := row
	again.Name = unproxiedRead + "_AGAIN"
	renamed := unproxiedRenamed(policies, unproxiedRead, again.Name, "unproxied/again-")
	r.proposeAndConfirm(t, "the same row as "+again.Name, policyOwner,
		policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{again}, Policies: renamed})

	for _, at := range []string{"after the identical row was written again", "after a new grant was taken"} {
		if status, body := r.releaseOf(t, s, old); status == http.StatusOK || holdsStandToken(body) ||
			bytes.Contains(body, []byte(again.Name)) {
			t.Fatalf("%s the grant taken before the removal answered %d (code %q), holds a token: %t, and names %s: %t; want it refused for good, giving nothing under either name",
				at, status, cipherCode(body), holdsStandToken(body), again.Name, bytes.Contains(body, []byte(again.Name)))
		}
		for _, name := range []string{unproxiedRead, again.Name} {
			fresh := r.grant(t, s, name)
			if fresh == old {
				t.Fatalf("%s a request for %s answered the grant taken before the removal; want it decided fresh", at, name)
			}
			if status, body := r.releaseOf(t, s, fresh); status != http.StatusOK || holdsStandToken(body) {
				t.Fatalf("%s the new grant of %s answered %d and holds a token: %t; want placeholders alone", at, name, status, holdsStandToken(body))
			}
			password, slots := r.release(t, s, fresh)
			if status, body := r.through(t, password, placeholder(t, slots, name), proxyCall{path: readWidgets}); status != http.StatusOK {
				t.Fatalf("%s the read under %s answered %d (code %q); want it served through the proxy", at, name, status, cipherCode(body))
			}
		}
	}

	// The same change again, once no live profile of the credential binds those hosts.
	_, twinIDs := r.unproxiedPermits(t, twin)
	_, againIDs := r.unproxiedPermits(t, again.Name)
	_, readIDs := r.unproxiedPermits(t, unproxiedRead)
	r.putPolicy(t, policyOwner, policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{
		Profiles: []string{unproxiedRead, twin, again.Name}, Policies: append(append(readIDs, twinIDs...), againIDs...)}})
	if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("load the policy after the second removal: %v", err)
	}
	revision, items = r.state(t)
	changes, audit = r.recordedChanges(t)
	refused := r.proposeOverAPI(t, policyOwner, policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{row}, Policies: policies})
	what := "the identical row of " + unproxiedRead + " once no live profile of " + unproxiedApp + " binds its hosts"
	r.requireRefusedAs(t, what, refused, policywrite.ReasonProxyHostNotApproved, "profile "+unproxiedRead, unproxiedApp)
	named := map[string]bool{}
	for _, problem := range refused.refuse {
		if problem.Reason != policywrite.ReasonProxyHostNotApproved || problem.Item != "profile "+unproxiedRead {
			continue
		}
		for _, host := range []string{gitHubAPIHost, gitHubGitHost} {
			named[host] = named[host] || strings.Contains(problem.Detail, "the host "+host+",")
		}
	}
	if !named[gitHubAPIHost] || !named[gitHubGitHost] {
		t.Fatalf("%s was refused naming %s: %t and %s: %t (%+v); want a problem for each host of the kind it is behind",
			what, gitHubAPIHost, named[gitHubAPIHost], gitHubGitHost, named[gitHubGitHost], refused.refuse)
	}
	r.requireNothingWrittenSince(t, "the refused restoration", revision, items, changes, audit)
	r.requireNotGranted(t, "after the refused restoration", s, unproxiedRead)
	r.bareWorks(t, "after", s)
}

// TestANewProfileWithNoProxyIsShownAndNeedsItsOwner is a new profile with no proxy: its owner's
// change page says, before the confirmation, that its token is handed to the session with no host
// limiting it; once confirmed, a grant of it hands out the token. A person who administers the App
// and does not own it cannot have such a profile confirmed until the owner approves it.
func TestANewProfileWithNoProxyIsShownAndNeedsItsOwner(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, unproxiedOptions())
	s := r.enrol(t, policyOwner)
	r.bareWorks(t, "before", s)

	const fresh = "UNPROXIED_NEW"
	r.proposeAndConfirm(t, "a new profile with no proxy", policyOwner, policyfile.File{Format: policyfile.Format,
		Profiles: []policyrev.ProfileRow{bareRow(fresh, unproxiedApp)}, Policies: []policyfile.Policy{r.useLike(t, unproxiedApp, unproxiedBare, fresh)}},
		fresh, handedBareWords)
	if r.tokenOf(t, s, r.grant(t, s, fresh), fresh) == "" {
		t.Fatalf("the release of %s holds no token of the stand; a profile with no proxy hands its token out", fresh)
	}

	r.putPolicy(t, policyOwner, policyFile("unproxied/member-administers", `permit (principal in Person::"`+policyMember+
		`", action == Action::"administer", resource == Credential::"`+unproxiedApp+`") when { context.decision == "automatic" };`))
	const members = "UNPROXIED_MEMBER"
	revision, _ := r.state(t)
	answer := r.proposeOverAPI(t, policyMember, policyfile.File{Format: policyfile.Format,
		Profiles: []policyrev.ProfileRow{bareRow(members, unproxiedApp)}, Policies: []policyfile.Policy{r.useLike(t, unproxiedApp, unproxiedBare, members)}})
	if answer.status != http.StatusCreated || !slices.Contains(answer.change.OwnersWaiting, policyOwner) {
		t.Fatalf("the administrator's new profile with no proxy answered %d %s, waiting for %v; want it recorded, waiting for the owner %s",
			answer.status, answer.code, answer.change.OwnersWaiting, policyOwner)
	}
	if _, err := r.confirm(t, policyMember, answer.change.ID, answer.change.ReportHash); err == nil {
		t.Fatalf("the administrator confirmed a new profile with no proxy without its owner %s", policyOwner)
	}
	if now, _ := r.state(t); now != revision {
		t.Fatalf("the administrator's unapproved confirmation moved the head from %d to %d", revision, now)
	}
	r.signInAs(t, policyOwner)
	if err := r.Writes.Approve(testwait.Context(t), answer.change.ID, policyOwner, answer.change.ReportHash); err != nil {
		t.Fatalf("the owner's approval of the administrator's profile: %v", err)
	}
	if _, err := r.confirm(t, policyMember, answer.change.ID, answer.change.ReportHash); err != nil {
		t.Fatalf("the administrator's confirmation once the owner approved: %v", err)
	}
	r.bareWorks(t, "after", s)
}

// TestAPolicyByRepositoryBoundsAProfileWithNoProxy is a profile with no proxy under a policy of its
// App that permits two repositories and reads nothing but the repository. GitHub holds such a
// profile's token to the repositories it lists, so a list inside the policy is taken and a list
// past it is refused at the grant, naming the repository it does not permit; a profile of every
// repository, or an edit that removes a list, would reach what the policy refuses with nothing to
// hold it, and is refused profile-needs-proxy.
func TestAPolicyByRepositoryBoundsAProfileWithNoProxy(t *testing.T) {
	t.Parallel()
	const permitID = "limited/two-repositories"
	r := newPolicyRig(t, unproxiedOptions())
	s := r.enrol(t, policyOwner)
	r.putPolicy(t, policyOwner, policyFile(permitID, `permit (principal in Person::"`+policyOwner+`", action == Action::"use", `+
		`resource in Credential::"`+limitedApp+`") when { context.decision == "automatic" && context.target has repository && `+
		`[GitHubRepository::"`+widgets+`", GitHubRepository::"`+gadgets+`"].contains(context.target.repository) };`))
	r.bareWorks(t, "before", s)

	t.Run("two listed, both permitted", func(t *testing.T) {
		const name = "LIMITED_TWO"
		r.proposeAndConfirm(t, name, policyOwner, policyfile.File{Format: policyfile.Format,
			Profiles: []policyrev.ProfileRow{bareRow(name, limitedApp, widgets, gadgets)}}, name, handedBareWords)
		token := r.tokenOf(t, s, r.grant(t, s, name), name)
		if token == "" {
			t.Fatalf("the release of %s holds no token of the stand", name)
		}
		for path, want := range map[string]int{readWidgets: http.StatusOK, readGadgets: http.StatusOK, "/repos/" + outsideRepository: http.StatusNotFound} {
			if call := r.readWithToken(t, token, path); call.Status != want || !call.Minted {
				t.Fatalf("GET %s with the token of %s answered %d (minted: %t); want %d, GitHub's own answer to that token's scope", path, name, call.Status, call.Minted, want)
			}
		}
	})
	t.Run("two listed, one permitted", func(t *testing.T) {
		const name = "LIMITED_HALF"
		r.proposeAndConfirm(t, name, policyOwner, policyfile.File{Format: policyfile.Format,
			Profiles: []policyrev.ProfileRow{bareRow(name, limitedApp, widgets, outsideRepository)}}, name, handedBareWords)
		if body := r.requireNotGranted(t, "a grant of "+name, s, name); !bytes.Contains(body, []byte(outsideRepository)) {
			t.Fatalf("the refusal of a grant of %s does not name %s, the repository the policy does not permit", name, outsideRepository)
		}
	})
	t.Run("every repository", func(t *testing.T) {
		revision, items := r.state(t)
		changes, audit := r.recordedChanges(t)
		answer := r.proposeOverAPI(t, policyOwner, policyfile.File{Format: policyfile.Format,
			Profiles: []policyrev.ProfileRow{bareRow("LIMITED_EVERY", limitedApp)}})
		r.requireRefusedAs(t, "a new profile of every repository with no proxy", answer, reasonProfileNeedsProxy, "profile LIMITED_EVERY", permitID)
		r.requireNothingWrittenSince(t, "the refused profile of every repository", revision, items, changes, audit)
	})
	t.Run("an edit that removes the list", func(t *testing.T) {
		const name = "LIMITED_ONE"
		r.proposeAndConfirm(t, name, policyOwner, policyfile.File{Format: policyfile.Format,
			Profiles: []policyrev.ProfileRow{bareRow(name, limitedApp, widgets)}}, name, handedBareWords)
		live := r.grant(t, s, name)
		reads := func(at string) {
			token := r.tokenOf(t, s, live, name)
			if token == "" {
				t.Fatalf("%s the release of %s holds no token of the stand", at, name)
			}
			if call := r.readWithToken(t, token, readWidgets); call.Status != http.StatusOK {
				t.Fatalf("%s GET %s with the token of %s answered %d, want 200", at, readWidgets, name, call.Status)
			}
			if call := r.readWithToken(t, token, readGadgets); call.Status != http.StatusNotFound {
				t.Fatalf("%s GET %s with the token of %s answered %d; want GitHub's 404, since the token lists %s alone", at, readGadgets, name, call.Status, widgets)
			}
		}
		reads("before the edit,")
		revision, items := r.state(t)
		changes, audit := r.recordedChanges(t)
		answer := r.proposeOverAPI(t, policyOwner, policyfile.File{Format: policyfile.Format,
			Profiles: []policyrev.ProfileRow{bareRow(name, limitedApp)}})
		r.requireRefusedAs(t, "the edit that removes the list of "+name, answer, reasonProfileNeedsProxy, "profile "+name, permitID)
		r.requireNothingWrittenSince(t, "the refused edit", revision, items, changes, audit)
		reads("after the refused edit,")
	})
	r.bareWorks(t, "after", s)
}

// TestAPolicyOfTheWholeAppIsShownAgainstItsBareProfile is a policy that reads the request's method,
// on the App whose UNPROXIED_BARE has no proxy. It is not refused for that profile: the change
// page lists the profile, what its token reaches, and the policy that does not limit it, before
// the confirmation; the report holds it in unproxied_profiles. Once it applies, the proxied
// profile is held to it, and the bare profile's token works as before. A new profile with no proxy
// under such a policy is refused profile-needs-proxy, naming it.
func TestAPolicyOfTheWholeAppIsShownAgainstItsBareProfile(t *testing.T) {
	t.Parallel()
	const forbidID = "unproxied/no-writes"
	r := newPolicyRig(t, unproxiedOptions())
	s := r.enrol(t, policyOwner)
	r.bareWorks(t, "before", s)

	file := policyFile(forbidID, `forbid (principal, action == Action::"use", resource in Credential::"`+unproxiedApp+`") `+
		`when { context.target has method && context.target.method == "POST" };`)
	answer := r.proposeOverAPI(t, policyOwner, file)
	if answer.status != http.StatusCreated {
		t.Fatalf("a policy of %s that reads method answered %d %s %+v; want it taken, whatever profile of it has no proxy", unproxiedApp, answer.status, answer.code, answer.refuse)
	}
	var report map[string]json.RawMessage
	if err := json.Unmarshal(answer.change.Report, &report); err != nil || !bytes.Contains(report["unproxied_profiles"], []byte(unproxiedBare)) {
		t.Fatalf("the report's unproxied_profiles is %s (%v); want it to name %s, which the policy does not limit", report["unproxied_profiles"], err, unproxiedBare)
	}
	if status := r.confirmSeeing(t, policyOwner, answer.change, unproxiedBare, widgets, gadgets, forbidID); status != http.StatusSeeOther {
		t.Fatalf("the confirmation of the policy answered %d, want 303", status)
	}
	if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("load the policy after it applied: %v", err)
	}

	_, password, held, _ := r.under(t, s, unproxiedRead)
	if status, body := r.through(t, password, held, proxyCall{path: readWidgets}); status != http.StatusOK {
		t.Fatalf("the read under %s answered %d (code %q); want it served, since the policy refuses writes alone", unproxiedRead, status, cipherCode(body))
	}
	status, body := r.through(t, password, held, proxyCall{method: http.MethodPost, path: writeWidgets, body: statusBody})
	if status != http.StatusForbidden || cipherReason(body) != "forbid" {
		t.Fatalf("the write under %s answered %d (code %q, reason %q); want 403 refused by the policy", unproxiedRead, status, cipherCode(body), cipherReason(body))
	}
	r.requireStandNotSeen(t, "the write the policy refuses", http.MethodPost, writeWidgets)
	token := r.tokenOf(t, s, r.grant(t, s, unproxiedBare), unproxiedBare)
	if call := r.readWithToken(t, token, readWidgets); call.Status != http.StatusOK || !call.Minted {
		t.Fatalf("GET %s with the token of %s answered %d; want it to work as before", readWidgets, unproxiedBare, call.Status)
	}

	revision, items := r.state(t)
	changes, audit := r.recordedChanges(t)
	refused := r.proposeOverAPI(t, policyOwner, policyfile.File{Format: policyfile.Format,
		Profiles: []policyrev.ProfileRow{bareRow("UNPROXIED_UNDER_POLICY", unproxiedApp, widgets)},
		Policies: []policyfile.Policy{r.useLike(t, unproxiedApp, unproxiedBare, "UNPROXIED_UNDER_POLICY")}})
	r.requireRefusedAs(t, "a new profile with no proxy under a policy that reads method", refused, reasonProfileNeedsProxy, "profile UNPROXIED_UNDER_POLICY", forbidID)
	r.requireNothingWrittenSince(t, "the refused profile", revision, items, changes, audit)
	r.bareWorks(t, "after", s)
}

// TestATaggedAppKeepsItsProfilesBehindItsProxy is a source whose stored tag names a kind. A new
// profile of it that names none is stored behind that kind, and its release hands out no token.
// Once the store's own tag is taken away, after the conversion, the App's profiles stay behind
// their proxy, and the owner's edit that writes the store's tag into the row is refused: the
// row's tag never changes, even to what the store says now.
func TestATaggedAppKeepsItsProfilesBehindItsProxy(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, unproxiedOptions())
	s := r.enrol(t, policyOwner)
	r.bareWorks(t, "before", s)

	const fresh = "TAGGED_NEW"
	untagged := r.repairRow(t, taggedRead)
	untagged.Name, untagged.ProxyKind, untagged.PrivateKind = fresh, "", nil
	r.proposeAndConfirm(t, "a new profile of the tagged App that names no kind", policyOwner, policyfile.File{Format: policyfile.Format,
		Profiles: []policyrev.ProfileRow{untagged}, Policies: []policyfile.Policy{r.useLike(t, taggedApp, taggedRead, fresh)}}, fresh)
	if stored := r.repairRow(t, fresh); stored.ProxyKind != "github" {
		t.Fatalf("%s is stored behind the kind %q; want github, which its source's tag names", fresh, stored.ProxyKind)
	}
	behind := func(at string) {
		for _, name := range []string{taggedRead, fresh} {
			grantID := r.grant(t, s, name)
			if status, body := r.releaseOf(t, s, grantID); status != http.StatusOK || holdsStandToken(body) {
				t.Fatalf("%s the release of %s answered %d and holds a token: %t; want placeholders alone", at, name, status, holdsStandToken(body))
			}
			password, slots := r.release(t, s, grantID)
			if status, body := r.through(t, password, placeholder(t, slots, name), proxyCall{path: readWidgets}); status != http.StatusOK {
				t.Fatalf("%s the read under %s answered %d (code %q); want it served through the proxy", at, name, status, cipherCode(body))
			}
		}
	}
	behind("before the store's tag changed,")

	stored, held := r.Secrets.Get(policytest.ID(taggedApp))
	if !held {
		t.Fatalf("the store holds no %s", taggedApp)
	}
	stored.Tags = maps.Clone(stored.Tags)
	delete(stored.Tags, policy.TagProxy)
	r.Secrets.Put(stored)
	if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("load the policy after the store's tag changed: %v", err)
	}
	behind("after the store's tag was taken away,")

	credential := r.credentialRow(t, taggedApp)
	credential.Attributes.Legacy = maps.Clone(credential.Attributes.Legacy)
	delete(credential.Attributes.Legacy, policy.TagProxy)
	revision, items := r.state(t)
	changes, audit := r.recordedChanges(t)
	answer := r.proposeOverAPI(t, policyOwner, policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{credential}})
	r.requireRefusedAs(t, "the edit that writes the store's tag into the row", answer, reasonCredentialStore, "credential "+taggedApp)
	r.requireNothingWrittenSince(t, "the refused tag edit", revision, items, changes, audit)
	r.bareWorks(t, "after", s)
}

// credentialRow is the live credential row of name at the head.
func (r *policyRig) credentialRow(t *testing.T, name string) policyrev.CredentialRow {
	t.Helper()
	rows, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the head: %v", err)
	}
	for _, row := range rows.Credentials {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("the head holds no credential row %s", name)
	return policyrev.CredentialRow{}
}

// TestAProfileStaysInsideItsCredential is the two ceilings of a new profile. An account its
// credential's row does not list is refused by the rule a file profile is held to, as a block its
// credential does not fit (policy.CheckProfileRow), with nothing written. A profile that asks for a
// permission the App's installation does not hold gets no token: the minter cuts each request to
// what the installation's listing holds before it asks, and a cut that leaves none but metadata
// refuses the release before any call (secrets.ErrMintEmptyCut), so GitHub is asked for no token at
// all. Every github block names metadata read, which GitHub grants with every installation token
// and the shape of a block requires (policy's GitHubBlock.check), so the unheld permission is asked
// for beside it. The profile that asks for a permission the installation does hold is the control:
// without its token the refusal below would say as much of the shape of these profiles as of the
// permission.
func TestAProfileStaysInsideItsCredential(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, unproxiedOptions())
	s := r.enrol(t, policyOwner)
	r.bareWorks(t, "before", s)

	outside := bareRow("UNPROXIED_OTHER_ACCOUNT", unproxiedApp)
	outside.GitHub = json.RawMessage(`{"value": "token", "accounts": ["another-org"], "permissions": {"contents": "read", "metadata": "read"}}`)
	revision, items := r.state(t)
	changes, audit := r.recordedChanges(t)
	answer := r.proposeOverAPI(t, policyOwner, policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{outside},
		Policies: []policyfile.Policy{r.useLike(t, unproxiedApp, unproxiedBare, outside.Name)}})
	r.requireRefusedAs(t, "a profile of an account its credential does not list", answer, policywrite.ReasonProfileInvalid, "profile "+outside.Name,
		policy.ReasonProfileBlockMismatch, "another-org")
	r.requireNothingWrittenSince(t, "the refused account", revision, items, changes, audit)

	heldRow := bareRow("UNPROXIED_STATUSES", unproxiedApp)
	heldRow.GitHub = json.RawMessage(`{"value": "token", "accounts": ["` + standAccount + `"], "permissions": {"metadata": "read", "statuses": "write"}}`)
	r.proposeAndConfirm(t, "a profile that asks for a permission the installation holds", policyOwner, policyfile.File{Format: policyfile.Format,
		Profiles: []policyrev.ProfileRow{heldRow}, Policies: []policyfile.Policy{r.useLike(t, unproxiedApp, unproxiedBare, heldRow.Name)}}, heldRow.Name)
	if r.tokenOf(t, s, r.grant(t, s, heldRow.Name), heldRow.Name) == "" {
		t.Fatalf("the release of %s holds no token of the stand; want one, since the installation holds statuses at write", heldRow.Name)
	}

	unheld := bareRow("UNPROXIED_WORKFLOWS", unproxiedApp)
	unheld.GitHub = json.RawMessage(`{"value": "token", "accounts": ["` + standAccount + `"], "permissions": {"metadata": "read", "workflows": "write"}}`)
	r.proposeAndConfirm(t, "a profile that asks for workflows", policyOwner, policyfile.File{Format: policyfile.Format,
		Profiles: []policyrev.ProfileRow{unheld}, Policies: []policyfile.Policy{r.useLike(t, unproxiedApp, unproxiedBare, unheld.Name)}}, unheld.Name)
	from := r.mark()
	status, body := r.requestFor(t, s, unheld.Name)
	if status == http.StatusOK {
		if created := decode[wireCreateRequestResponse](t, body); created.GrantID != nil {
			status, body = r.releaseOf(t, s, *created.GrantID)
		}
	}
	if status == http.StatusOK || holdsStandToken(body) {
		t.Fatalf("the release of %s answered %d and holds a token of the stand: %t; want no token for a permission the installation does not hold",
			unheld.Name, status, holdsStandToken(body))
	}
	for _, call := range r.Stand.Calls()[from.calls:] {
		if call.Method == http.MethodPost && strings.HasSuffix(call.Path, "/access_tokens") && call.Status < 300 {
			t.Fatalf("GitHub minted a token (%d) for %s, asking %v; want none", call.Status, unheld.Name, call.AskedPermissions)
		}
	}
	r.bareWorks(t, "after", s)
}
