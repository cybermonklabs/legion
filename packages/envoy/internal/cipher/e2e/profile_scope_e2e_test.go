package e2e

import (
	"encoding/json"
	"html"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fixture of TestProfileScopeWidenedThroughTheWritePath: two installations-valued profiles of
// the converted App A, each held to acme/widgets, behind the github kind, which allows every method
// and path, so a read of acme/gadgets is forwarded under either and only the token's own scope can
// refuse it.
const (
	scopeOne  = "WIDGETS_ONE"
	scopeSame = "WIDGETS_SAME"

	scopeOneEntry = `{"name": "` + scopeOne + `", "source": "` + appA + `", "github": {"value": "installations", ` +
		`"accounts": ["` + standAccount + `"], "repositories": ["` + widgets + `"], "permissions": {"contents": "read", "metadata": "read"}}}`
	scopeSameEntry = `{"name": "` + scopeSame + `", "source": "` + appA + `", "github": {"value": "installations", ` +
		`"accounts": ["` + standAccount + `"], "repositories": ["` + widgets + `"], "permissions": {"contents": "read", "metadata": "read"}}}`
)

// mintsSinceMark is how many installation-token mints the stand recorded after mark.
func (r *policyRig) mintsSinceMark(mark int) int {
	minted := 0
	for _, call := range r.Stand.Calls()[mark:] {
		if call.Method == http.MethodPost && strings.HasSuffix(call.Path, "/access_tokens") {
			minted++
		}
	}
	return minted
}

// scopeRead is one read through the proxy under a grant: its answer, the call GitHub's host
// received, and the mints made for it.
type scopeRead struct {
	status int
	code   string
	call   *proxyrulestest.GitHubCall
	minted int
}

func (r *policyRig) readScope(t *testing.T, password, held, path string) scopeRead {
	t.Helper()
	mark := len(r.Stand.Calls())
	status, body := r.through(t, password, held, proxyCall{path: path})
	read := scopeRead{status: status, code: cipherCode(body), minted: r.mintsSinceMark(mark)}
	for _, call := range r.requestsSince(t, mark) {
		if call.Method == http.MethodGet && call.Path == path {
			read.call = &call
		}
	}
	return read
}

// profileScope is one entry of the dry-run report's profile_scopes, as policywrite's dry run writes
// it: one entry for each written profile whose effective scope differs, with null repositories for
// every repository of the installation.
type profileScope struct {
	Profile    string   `json:"profile"`
	Credential string   `json:"credential"`
	Wider      []string `json:"wider"`
	Before     *struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	} `json:"before"`
	After *struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	} `json:"after"`
}

// scopeReport is what this test reads of a dry-run report: the scopes and the replayed cases.
type scopeReport struct {
	ProfileScopes []profileScope    `json:"profile_scopes"`
	Entries       []json.RawMessage `json:"entries"`
	Counts        map[string]any    `json:"counts"`
}

// rewrittenSameMeaning is raw written again with its keys in reverse order and other spacing:
// the same meaning, which a report must not read as a change.
func rewrittenSameMeaning(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("a profile's github block is no JSON object: %v", err)
	}
	keys := slices.Sorted(maps.Keys(fields))
	slices.Reverse(keys)
	var b strings.Builder
	b.WriteString("{ ")
	for i, key := range keys {
		if i > 0 {
			b.WriteString(" ,  ")
		}
		value := fields[key]
		if key == "permissions" {
			var permissions map[string]string
			if err := json.Unmarshal(value, &permissions); err != nil {
				t.Fatalf("the github block's permissions are no object: %v", err)
			}
			names := slices.Sorted(maps.Keys(permissions))
			slices.Reverse(names)
			var p strings.Builder
			p.WriteString("{")
			for j, name := range names {
				if j > 0 {
					p.WriteString(", ")
				}
				p.WriteString(`"` + name + `" : "` + permissions[name] + `"`)
			}
			p.WriteString("}")
			value = json.RawMessage(p.String())
		}
		b.WriteString(`"` + key + `":` + string(value))
	}
	b.WriteString(" }")
	rewritten := json.RawMessage(b.String())
	if !json.Valid(rewritten) || string(rewritten) == string(raw) {
		t.Fatalf("the rewritten github block is not a different spelling of %s", raw)
	}
	return rewritten
}

// TestProfileScopeWidenedThroughTheWritePath proves a scope that gets wider through an actual
// profile proposal, the browser confirmation and the token scope the GitHub stand observes, with
// an unchanged profile beside it that is not read as widened.
//
//  1. Before: a grant's token is minted for acme/widgets alone, read from what the stand was asked,
//     and a read of acme/gadgets through the same profile, which its kind forwards, gets nothing.
//  2. The proposal, through the API: the profile without its repositories, and a second profile of
//     the same App rewritten to the same meaning. The report says the first reaches every
//     repository of the installation, has no entry for the second, and keeps this apart from the
//     replayed decisions, of which none changed.
//  3. The page shows the wider scope, and the owner confirms in the browser session with the form
//     bound to the report's hash.
//  4. After: a new grant's mint asks the stand for no repository list, and the read of acme/gadgets
//     through the same profile succeeds; the second profile's mint is the same as before and its
//     live grant has not ended.
//
// No token is printed: a scope may be, a token never.
func TestProfileScopeWidenedThroughTheWritePath(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{profiles: []string{scopeOneEntry, scopeSameEntry}})
	s := r.enrol(t, policyOwner)

	// 1. Before. A profile cut to named repositories is checked with GitHub at its release, which
	// asks for one token, and the release hands that token to this pod's proxy
	// (requests.AirlockPod), so the reads that spend it ask for none.
	since := r.mark()
	oneGrant, onePassword, oneHeld, _ := r.under(t, s, scopeOne)
	before := r.readScope(t, onePassword, oneHeld, readWidgets)
	if before.status != http.StatusOK || before.call == nil || !before.call.Minted {
		t.Fatalf("before the change the read of %s under %s answered %d (code %q) and reached GitHub: %t; want it served under a minted token",
			widgets, scopeOne, before.status, before.code, before.call != nil)
	}
	reach := r.readScope(t, onePassword, oneHeld, readGadgets)
	if reach.call == nil || reach.status != http.StatusNotFound || reach.call.Status != http.StatusNotFound {
		t.Fatalf("before the change the read of %s under %s answered %d (code %q), and GitHub's host received it: %t; want it forwarded and answered 404 by GitHub, since the token reaches %s alone",
			gadgets, scopeOne, reach.status, reach.code, reach.call != nil, widgets)
	}
	r.requireTokenRequests(t, "before the change, "+scopeOne+"'s release and its two reads", since, ledgerToken("widgets"))

	since = r.mark()
	sameGrant, samePassword, sameHeld, _ := r.under(t, s, scopeSame)
	sameBefore := r.readScope(t, samePassword, sameHeld, readWidgets)
	if sameBefore.status != http.StatusOK || sameBefore.call == nil {
		t.Fatalf("before the change the read under %s answered %d (code %q); want it served", scopeSame, sameBefore.status, sameBefore.code)
	}
	r.requireTokenRequests(t, "before the change, "+scopeSame+"'s release and its read", since, ledgerToken("widgets"))

	// 2. The proposal, through the API.
	exported, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the head: %v", err)
	}
	var rows []policyrev.ProfileRow
	for _, row := range exported.Profiles {
		switch row.Name {
		case scopeOne:
			scope := decode[policy.GitHubBlock](t, row.GitHub)
			if !slices.Equal(scope.Repositories, []string{widgets}) {
				t.Fatalf("%s's row is held to %v; the fixture holds it to %s", scopeOne, scope.Repositories, widgets)
			}
			scope.Repositories = nil
			if row.GitHub, err = json.Marshal(scope); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		case scopeSame:
			row.GitHub = rewrittenSameMeaning(t, row.GitHub)
			rows = append(rows, row)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("the head holds %d of the two profiles; want both", len(rows))
	}
	revision, audit := r.state(t)
	owner := r.machineOf(t, policyOwner)
	status, body := owner.call(t, http.MethodPost, "/v1/policy/changes",
		policyfile.Submission{File: policyfile.File{Format: policyfile.Format, Profiles: rows}, Via: "api"})
	if status != http.StatusCreated {
		t.Fatalf("the proposal through the API = %d (code %q); want 201", status, cipherCode(body))
	}
	change := decode[policyfile.Change](t, body)
	if change.State != "pending" || change.ReportHash == "" {
		t.Fatalf("the proposal is %q with report hash %q; want a pending change with its report's hash", change.State, change.ReportHash)
	}
	r.requireNothingWritten(t, "the proposal, before its confirmation", revision, audit)
	report := decode[scopeReport](t, change.Report)
	var widened []string
	for _, scope := range report.ProfileScopes {
		switch scope.Profile {
		case scopeSame:
			t.Fatalf("the report holds a scope entry for %s, which was written with the same meaning: %+v", scopeSame, scope)
		case scopeOne:
			if scope.Credential != appA || scope.Before == nil || scope.After == nil {
				t.Fatalf("the report's scope of %s names the credential %q, before %v and after %v; want %s and both sides", scopeOne, scope.Credential, scope.Before, scope.After, appA)
			}
			if !slices.Equal(scope.Before.Repositories, []string{widgets}) || scope.After.Repositories != nil {
				t.Fatalf("the report's scope of %s goes from the repositories %v to %v; want %s to null, every repository of the installation",
					scopeOne, scope.Before.Repositories, scope.After.Repositories, widgets)
			}
			if !maps.Equal(scope.Before.Permissions, scope.After.Permissions) {
				t.Fatalf("the report's scope of %s changes the permissions from %v to %v; the proposal changed none", scopeOne, scope.Before.Permissions, scope.After.Permissions)
			}
			if len(scope.Wider) == 0 {
				t.Fatalf("the report's scope of %s says nothing got wider: %+v", scopeOne, scope)
			}
			widened = scope.Wider
		default:
			t.Fatalf("the report holds a scope entry for %s, which the proposal does not write", scope.Profile)
		}
	}
	if widened == nil {
		t.Fatalf("the report holds no scope entry for %s, whose repositories the proposal removed: %s", scopeOne, change.Report)
	}
	if len(report.Entries) != 0 {
		t.Fatalf("the report lists %d altered cases; a change of a token's scope alters no decision, so the replayed cases and the scope must be kept apart", len(report.Entries))
	}
	if notCompared, held := report.Counts["not_compared"].(map[string]any); held && notCompared["count"] != float64(0) {
		t.Fatalf("the report could not compare %v of the cases it read: %v", notCompared["count"], notCompared["cases"])
	}

	// 3. The page.
	path := "/policy/changes/" + change.ID.String()
	browser := ciphertest.NewBrowser(t, r.URL, http.DefaultTransport, r.issuer)
	signInToPolicyPage(t, browser, path, policyOwner)
	page := browser.Get(t, path)
	if page.Status != http.StatusOK {
		t.Fatalf("the change page answered %d, want 200", page.Status)
	}
	shown := html.UnescapeString(page.Body)
	for _, sentence := range widened {
		if !strings.Contains(shown, sentence) {
			t.Fatalf("the change page does not show %q, which the report says got wider", sentence)
		}
	}
	confirmed := browser.FromPage(t, path+"/confirm", url.Values{
		"token": {policyFormValue(t, page.Body, "token")}, "expires": {policyFormValue(t, page.Body, "expires")},
	})
	if confirmed.Status != http.StatusSeeOther {
		t.Fatalf("the owner's confirmation on the page answered %d, want 303", confirmed.Status)
	}
	if now, _ := r.state(t); now != revision+1 {
		t.Fatalf("the confirmation left the head at revision %d, want %d", now, revision+1)
	}
	if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
		t.Fatalf("refresh the policy after the confirmation: %v", err)
	}

	// 4. After. A profile of every repository needs no check at its release, so its one token is
	// asked for by the first read, with no repository list: the installation's whole reach, with
	// the permissions as before.
	since = r.mark()
	_, newPassword, newHeld, _ := r.under(t, s, scopeOne)
	after := r.readScope(t, newPassword, newHeld, readWidgets)
	if after.status != http.StatusOK || after.call == nil || !after.call.Minted {
		t.Fatalf("after the change a new grant's read of %s under %s answered %d (code %q); want it served under a minted token",
			widgets, scopeOne, after.status, after.code)
	}
	reached := r.readScope(t, newPassword, newHeld, readGadgets)
	if reached.status != http.StatusOK || reached.call == nil || reached.call.Status != http.StatusOK {
		t.Fatalf("after the change the read of %s under %s answered %d (code %q); want GitHub's 200, the reach the report said",
			gadgets, scopeOne, reached.status, reached.code)
	}
	r.requireTokenRequests(t, "after the change, "+scopeOne+"'s new grant and its two reads", since, ledgerToken(everyRepository))

	// The unchanged profile's live grant still carries the token its release was handed, or, if
	// the proxy asks for another, asks for the same reach as before.
	since = r.mark()
	sameAfter := r.readScope(t, samePassword, sameHeld, readWidgets)
	if sameAfter.status != http.StatusOK || sameAfter.call == nil {
		t.Fatalf("after the change the read under %s's live grant answered %d (code %q); want it served", scopeSame, sameAfter.status, sameAfter.code)
	}
	if sameAfter.minted == 0 {
		if sameAfter.call.TokenSHA256 != sameBefore.call.TokenSHA256 {
			t.Fatalf("after the change %s's read carried another token than before with no request for it at the stand", scopeSame)
		}
	} else {
		r.requireTokenRequests(t, "after the change, the read under "+scopeSame+"'s live grant", since, ledgerToken("widgets"))
	}
	r.requireGrantReleases(t, s, sameGrant, scopeSame)
	// The grant of the widened profile was decided under the scope the change replaced, so it has
	// ended: nobody's narrower grant grows with its profile.
	since = r.mark()
	if status, body := r.call(t, s, http.MethodPost, "/v1/grants/"+oneGrant+"/values", nil); status == http.StatusOK || cipherCode(body) != "GRANT_NOT_LIVE" {
		t.Fatalf("after the change the release of %s's earlier grant answered %d (code %q); want GRANT_NOT_LIVE", scopeOne, status, cipherCode(body))
	}
	r.requireTokenRequests(t, "the release of a grant its profile's change ended", since)
}
