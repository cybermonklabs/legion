package e2e

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The App of this file is stored with no proxy tag, so each of its profiles is held to a kind by
// its own row alone: the shape in which a profile's kind is all that stands between its
// credential and a bare release.
const (
	repairApp = "REPAIR_APP"
	// Behind repairGone, which the first profiles file declares and the second does not.
	repairRead = "REPAIR_READ"
	// Behind a private kind of its own, written through the write path, whose stored row is then
	// damaged.
	repairOwn = "REPAIR_OWN"
	// Behind no kind at all, as its owner wrote it: its release hands the session a token of the
	// stand, which is what the search for a token must be able to find.
	repairBare = "REPAIR_BARE"
	// Behind repairKept, which both profiles files declare, so it is served in each process. A
	// profile may bind only a host that a live profile of its credential binds already, and the two
	// unread profiles bind none: without this one, no repair of theirs could name a kind.
	repairBeside = "REPAIR_BESIDE"

	repairGone = "repairgone"
	repairKept = "repairkept"

	reasonPrivateKindRemoved = "private-kind-removed"
)

// repairGoneKind and repairKeptKind are the two declared kinds: the first lets a profile's token
// reach GitHub's API by any method, and the second by GET alone, so a repair's limit can be seen.
const (
	repairGoneKind = `{"name": "` + repairGone + `", "hosts": ["` + gitHubAPIHost + `"], "headers": ["Authorization"], "ways": ["swap", "mint"]}`
	repairKeptKind = `{"name": "` + repairKept + `", "hosts": ["` + gitHubAPIHost + `"], "headers": ["Authorization"], "ways": ["swap", "mint"], ` +
		`"allow": [{"method": "GET", "pathPrefix": "/"}]}`

	repairGitHub = `"github": {"value": "installations", "accounts": ["` + standAccount + `"], ` +
		`"permissions": {"contents": "read", "metadata": "read", "statuses": "write"}}`
)

// repairFirstFile is the profiles file the App is converted under: both kinds declared, a profile
// behind each, and the profile behind none.
func repairFirstFile() string {
	return policytest.KindsFileOf("["+repairGoneKind+", "+repairKeptKind+"]",
		`{"name": "`+repairRead+`", "source": "`+repairApp+`", "proxy": "`+repairGone+`", `+repairGitHub+`}`,
		`{"name": "`+repairBeside+`", "source": "`+repairApp+`", "proxy": "`+repairKept+`", `+repairGitHub+`}`,
		`{"name": "`+repairBare+`", "source": "`+repairApp+`", "github": {"value": "token", "accounts": ["`+standAccount+`"], `+
			`"permissions": {"contents": "read", "metadata": "read"}}}`)
}

func repairOptions(file string) policyRigOptions {
	secret := policytest.TypeSecret(repairApp, policyOwner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	secret.Tags[policy.TagGitHubOwners] = standAccount
	return policyRigOptions{
		noApps: true, secrets: []memory.Secret{secret},
		owners: map[string]string{repairApp: policyOwner}, profilesFile: file,
	}
}

// requestFor asks for name as the session does and answers what the broker answered, a refusal
// included. Its body is searched, never printed.
func (r *policyRig) requestFor(t *testing.T, s session, name string) (int, []byte) {
	t.Helper()
	compact := signAgentSecretRequest(t, s.key, r.URL, "the unread-kind repair", name)
	return r.call(t, s, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil})
}

// releaseOf reads grantID's values as the session does. Its body is searched, never printed.
func (r *policyRig) releaseOf(t *testing.T, s session, grantID string) (int, []byte) {
	t.Helper()
	return r.call(t, s, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
}

// requireTokenSearchSees is the control of every "no token" below: a release of the profile its
// owner wrote behind no kind hands the session a token of the stand, and the search finds it there.
func (r *policyRig) requireTokenSearchSees(t *testing.T, what string, s session) {
	t.Helper()
	status, body := r.releaseOf(t, s, r.grant(t, s, repairBare))
	if status != http.StatusOK || !holdsStandToken(body) {
		t.Fatalf("%s: the release of %s answered %d and holds a token of the stand: %t; want one, or the search below cannot find a token",
			what, repairBare, status, holdsStandToken(body))
	}
}

// requireNoTokenRequestSince requires that the stand was asked for no installation token after
// from: an unserved profile mints nothing.
func (r *policyRig) requireNoTokenRequestSince(t *testing.T, what string, from standMark) {
	t.Helper()
	for _, call := range r.Stand.Calls()[from.calls:] {
		if call.Method == http.MethodPost && strings.HasSuffix(call.Path, "/access_tokens") {
			t.Fatalf("%s: the stand was asked for an installation token (%s %s); an unserved profile mints nothing", what, call.Method, call.Path)
		}
	}
}

// requireRequestRefused requires that a request for name is refused, with no token of the stand in
// what the session receives and none minted for it.
func (r *policyRig) requireRequestRefused(t *testing.T, what string, s session, name string) {
	t.Helper()
	from := r.mark()
	status, body := r.requestFor(t, s, name)
	if status != http.StatusForbidden || cipherCode(body) != "PROFILE_REFUSED" || holdsStandToken(body) {
		t.Fatalf("%s: the request for %s answered %d %s and holds a token of the stand: %t; want 403 PROFILE_REFUSED and no token",
			what, name, status, cipherCode(body), holdsStandToken(body))
	}
	r.requireNoTokenRequestSince(t, what, from)
}

// requireWorksBehind requires that a new grant of name releases no token of the stand, that a read
// under it reaches the stand under a minted token, and, where only GET is allowed, that a write
// under it is refused by the proxy and reaches nothing.
func (r *policyRig) requireWorksBehind(t *testing.T, what string, s session, name string, getOnly bool) {
	t.Helper()
	grantID := r.grant(t, s, name)
	if status, body := r.releaseOf(t, s, grantID); status != http.StatusOK || holdsStandToken(body) {
		t.Fatalf("%s: the release of %s answered %d and holds a token of the stand: %t; want a release of placeholders alone",
			what, name, status, holdsStandToken(body))
	}
	password, slots := r.release(t, s, grantID)
	held := placeholder(t, slots, name)
	from := r.mark()
	status, body := r.through(t, password, held, proxyCall{path: readWidgets})
	if call, seen := r.standCallSince(from, http.MethodGet, readWidgets); status != http.StatusOK || !seen || !call.Minted {
		t.Fatalf("%s: the read of %s under %s answered %d (code %q) and reached GitHub under a minted token: %t; want it served",
			what, widgets, name, status, cipherCode(body), seen && call.Minted)
	}
	if !getOnly {
		return
	}
	from = r.mark()
	status, body = r.through(t, password, held, proxyCall{method: http.MethodPost, path: writeWidgets, body: statusBody})
	if !proxyRefusal(body) || status == http.StatusOK {
		t.Fatalf("%s: the write of a commit status under %s answered %d; want the proxy's refusal, since %s allows GET alone", what, name, status, repairKept)
	}
	if _, seen := r.standCallSince(from, http.MethodPost, writeWidgets); seen {
		t.Fatalf("%s: the write under %s reached GitHub; the kind allows GET alone", what, name)
	}
}

// repairRow is the stored row of profile name at the head, which a repair writes back changed.
func (r *policyRig) repairRow(t *testing.T, name string) policyrev.ProfileRow {
	t.Helper()
	rows, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the head: %v", err)
	}
	for _, row := range rows.Profiles {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("the head holds no profile row %s", name)
	return policyrev.ProfileRow{}
}

// TestAnUnreadKindIsRepairedOnlyWithAKind is a profile whose proxy kind nobody can read any more,
// repaired by its owner. Two ways to get there: a declared kind the profiles file stopped
// declaring, and a private kind whose stored row is damaged. Such a profile is served to nobody,
// and its credential has never been released bare, so a repair that names no kind would release
// it bare for the first time: it is refused, writes nothing, and mints nothing. A repair that names
// a declared kind, whose host a live profile of the same credential binds already, is taken, and
// the profile then works behind that kind, within its limits.
//
// Every "no token" is a search of what the session receives for a token of the stand, and its
// control is the profile its owner wrote behind no kind, whose release the same search must find
// a token in. No token is printed. The source mutant e2e-unread-kind-is-none.patch takes an unread
// kind for none, and fails this test.
func TestAnUnreadKindIsRepairedOnlyWithAKind(t *testing.T) {
	t.Parallel()
	first := newPolicyRig(t, repairOptions(repairFirstFile()))
	s := first.enrol(t, policyOwner)
	first.requireTokenSearchSees(t, "the first process", s)

	// 1. Both profiles work behind their kinds, with no token in any release. REPAIR_OWN is
	// written here, through the write path, with a private kind of its own and its credential's
	// permit; a converted file of this build gives no profile a private kind.
	first.requireWorksBehind(t, "before the kind was lost", s, repairRead, false)
	own := proxyrules.Kind{Name: policyrev.PrivateKindName(repairOwn), Hosts: []string{gitHubAPIHost}, Headers: []string{"Authorization"}, Ways: []string{"swap", "mint"}}
	written, err := policyrev.EncodePrivateKind(own)
	if err != nil {
		t.Fatalf("encode %s's private kind: %v", repairOwn, err)
	}
	row := first.repairRow(t, repairRead)
	row.Name, row.ProxyKind, row.PrivateKind = repairOwn, own.Name, written
	readUse := "converted/" + repairApp + "/use/" + repairRead + "/1"
	text := first.policyText(t, readUse)
	if strings.Count(text, `Profile::"`+repairRead+`"`) != 1 {
		t.Fatalf("%s names %s other than once: %s", readUse, repairRead, text)
	}
	first.putPolicy(t, policyOwner, policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{row},
		Policies: []policyfile.Policy{{ID: "repair/use-own", Text: strings.Replace(text, `Profile::"`+repairRead+`"`, `Profile::"`+repairOwn+`"`, 1) + ";"}}})
	if err := first.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("load the policy after %s was written: %v", repairOwn, err)
	}
	first.requireWorksBehind(t, "before its private kind was damaged", s, repairOwn, false)
	liveGrant := first.grant(t, s, repairRead)

	tag, err := first.Store.Pool.Exec(testwait.Context(t),
		`update cedar_profiles set private_kind = private_kind || '{"damaged": true}'::jsonb where name = $1 and removed_revision is null`, repairOwn)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("damage the stored private kind of %s: %v (%d rows)", repairOwn, err, tag.RowsAffected())
	}

	// 2. A new process over the same database, whose profiles file no longer declares repairGone,
	// at the next generation as a changed file must be. Neither profile is served: a request is
	// refused and mints nothing, and a release of the live grant holds no token.
	options := repairOptions(policytest.NextGeneration(t, first.Policy, policytest.KindsFileOf("["+repairKeptKind+"]")))
	options.store = first.Store
	next := newPolicyRig(t, options)
	next.requireTokenSearchSees(t, "the new process", s)
	for _, name := range []string{repairRead, repairOwn} {
		next.requireRequestRefused(t, "once its kind cannot be read", s, name)
	}
	from := next.mark()
	if status, body := next.releaseOf(t, s, liveGrant); status == http.StatusOK || holdsStandToken(body) {
		t.Fatalf("the release of the earlier grant of %s answered %d (code %q) and holds a token of the stand: %t; want it refused, with no token",
			repairRead, status, cipherCode(body), holdsStandToken(body))
	}
	next.requireNoTokenRequestSince(t, "the release of the earlier grant", from)
	// The profile beside them is still served, behind repairKept and within its limit, so a live
	// profile of the App binds the one host each repair below binds.
	next.requireWorksBehind(t, "beside the unread profiles", s, repairBeside, true)

	for _, name := range []string{repairRead, repairOwn} {
		t.Run(name, func(t *testing.T) {
			// 3. The repair that names no kind, through the API.
			bare := next.repairRow(t, name)
			bare.ProxyKind, bare.PrivateKind = "", nil
			revision, items := next.state(t)
			changes, audit := next.recordedChanges(t)
			from := next.mark()
			answer := next.proposeOverAPI(t, policyOwner, policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{bare}})
			if answer.status == http.StatusCreated {
				t.Errorf("the repair of %s with no kind was taken as the change %s; want it refused 400 %s", name, answer.change.ID, reasonPrivateKindRemoved)
				if status := next.confirmOnThePage(t, policyOwner, answer.change); status != http.StatusSeeOther {
					t.Fatalf("the author's confirmation of the repair with no kind answered %d", status)
				}
				if err := next.Policy.Refresh(testwait.Context(t)); err != nil {
					t.Fatalf("load the policy after the repair with no kind: %v", err)
				}
				if status, body := next.requestFor(t, s, name); status == http.StatusOK {
					created := decode[wireCreateRequestResponse](t, body)
					if created.GrantID != nil {
						if _, released := next.releaseOf(t, s, *created.GrantID); holdsStandToken(released) {
							t.Fatalf("after the repair with no kind, a release of %s holds a token of the stand: its credential is handed out bare", name)
						}
					}
				}
				return
			}
			if answer.status != http.StatusBadRequest || answer.code != codePolicyInvalid {
				t.Fatalf("the repair of %s with no kind answered %d %s; want 400 %s", name, answer.status, answer.code, codePolicyInvalid)
			}
			removed := false
			for _, problem := range answer.refuse {
				removed = removed || problem.Reason == reasonPrivateKindRemoved && problem.Item == "profile "+name
			}
			if !removed {
				t.Fatalf("the repair of %s with no kind was refused with %+v; want %s of profile %s", name, answer.refuse, reasonPrivateKindRemoved, name)
			}
			if now, nowItems := next.state(t); now != revision || nowItems != items {
				t.Fatalf("the refused repair left revision %d and %d applied items (were %d and %d); want neither moved", now, nowItems, revision, items)
			}
			if nowChanges, nowAudit := next.recordedChanges(t); nowChanges != changes || nowAudit != audit {
				t.Fatalf("the refused repair left %d recorded changes and %d audit rows (were %d and %d); want nothing recorded", nowChanges, nowAudit, changes, audit)
			}
			next.requireNoTokenRequestSince(t, "the refused repair", from)
			next.requireRequestRefused(t, "after the refused repair", s, name)

			// 4. The repair that names a declared kind: taken, confirmed in the browser, and then
			// the profile works behind that kind, within its limit.
			kept := next.repairRow(t, name)
			kept.ProxyKind, kept.PrivateKind = repairKept, nil
			answer = next.proposeOverAPI(t, policyOwner, policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{kept}})
			if answer.status != http.StatusCreated {
				t.Fatalf("the repair of %s behind %s answered %d %s %+v; want it taken", name, repairKept, answer.status, answer.code, answer.refuse)
			}
			if status := next.confirmOnThePage(t, policyOwner, answer.change); status != http.StatusSeeOther {
				t.Fatalf("the author's confirmation of the repair behind %s answered %d, want 303", repairKept, status)
			}
			if err := next.Policy.Refresh(testwait.Context(t)); err != nil {
				t.Fatalf("load the policy after the repair: %v", err)
			}
			next.requireWorksBehind(t, "after the repair behind "+repairKept, s, name, true)
		})
	}
}
