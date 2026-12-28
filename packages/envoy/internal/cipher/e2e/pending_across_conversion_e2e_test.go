package e2e

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/testwait"
)

// openedBefore is a request that waits on its owner in a broker that has not converted, and the
// approval form the owner's browser printed for it there.
type openedBefore struct {
	r                   *policyRig
	member              session
	requestID, recordID string
	browser             *ciphertest.Browser
	approve             url.Values
	digest              string
}

// openRequestThenConvert opens the request and its page, and then converts the same database.
func openRequestThenConvert(t *testing.T, options policyRigOptions) openedBefore {
	t.Helper()
	options.convertLater = true
	r := newPolicyRig(t, options)
	if r.conversionRecorded(t) {
		t.Fatal("the database has converted before the request was opened, so this shows nothing across a conversion")
	}
	member := r.enrol(t, policyMember)
	compact := signAgentSecretRequest(t, member.key, r.URL, "the end-to-end policy scenarios", profileP)
	status, body := r.call(t, member, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("%s's request for %s = %d %s; want it pending on %s's decision", policyMember, profileP, status, body, policyOwner)
	}
	o := openedBefore{r: r, member: member, requestID: created.RequestID, recordID: *created.RecordID,
		browser: ciphertest.NewBrowser(t, r.URL, http.DefaultTransport, r.issuer)}
	o.browser.SignIn(t, o.recordID, ciphertest.Person(policyOwner))
	form := ciphertest.DecisionForm(t, o.browser.Page(t, o.recordID).Body, o.recordID)
	if form == nil {
		t.Fatalf("the page for %s offers %s no decision", o.recordID, policyOwner)
	}
	o.approve = ciphertest.Decision(form, "approve")
	digest, held := strings.CutPrefix(o.approve.Get("scope_digest"), o.recordID+"=")
	if !held || digest == "" {
		t.Fatalf("the form carries the scope %q; want the digest of the record %s", o.approve["scope_digest"], o.recordID)
	}
	o.digest = digest

	r.convert(t)
	if !r.conversionRecorded(t) {
		t.Fatal("the conversion committed nothing, so the approval below is decided as before it")
	}
	return o
}

// post sends the form as the browser printed it before the conversion and answers the refusal's
// code, "" for a decision that was taken.
func (o openedBefore) post(t *testing.T) string {
	t.Helper()
	answer := o.browser.FromPage(t, "/approve", o.approve)
	decided := "/approve/" + o.recordID + "?decided=" + o.recordID
	location := answer.Header.Get("Location")
	if answer.Status != http.StatusSeeOther || !strings.HasPrefix(location, decided) {
		t.Fatalf("the form printed before the conversion answered %d to %q, want 303 to %s: %s", answer.Status, location, decided, answer.Body)
	}
	return strings.TrimPrefix(strings.TrimPrefix(location, decided), "&refused="+o.recordID+":")
}

func (o openedBefore) state(t *testing.T) wireRequestStatus {
	t.Helper()
	status, body := o.r.call(t, o.member, http.MethodGet, "/v1/requests/"+o.requestID, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/requests/%s = %d %s", o.requestID, status, body)
	}
	return decode[wireRequestStatus](t, body)
}

// grantedScopes is the scope each approval of the request was recorded with.
func (o openedBefore) grantedScopes(t *testing.T) []string {
	t.Helper()
	var scopes []string
	if err := o.r.Store.Pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(detail->>'scope_digest' order by id), '{}')
		from audit where kind = 'request.granted' and request_id = $1 and detail->>'record_id' = $2`, o.requestID, o.recordID).Scan(&scopes); err != nil {
		t.Fatalf("read the approvals of %s: %v", o.requestID, err)
	}
	return scopes
}

func (o openedBefore) requireStillPending(t *testing.T, what string) {
	t.Helper()
	if state := o.state(t); state.State != "pending" || state.GrantID != nil {
		t.Fatalf("after %s the request is %+v; want it pending with no grant", what, state)
	}
	if scopes := o.grantedScopes(t); len(scopes) != 0 {
		t.Fatalf("%s is recorded as an approval of the scopes %v; want none", what, scopes)
	}
}

// TestAPendingRequestIsApprovedAcrossTheConversion follows one request through the conversion of its
// own database. A session asks and its owner opens the page while tags decide; the broker converts;
// and the owner then presses the button of the page she already had. The record, its ID and the
// scope she was shown are the same ones, so her approval is taken and the grant works.
//
// The other cases change what she was shown after the conversion, and the same form must then decide
// nothing: a scope the owner narrowed, and an App that has another owner. A new page of the narrowed
// scope is approved, so it is the old form that is refused and not the request.
//
// Two source mutants name this test. e2e-conversion-moves-the-fingerprint drops the fingerprint the
// conversion carries, and the first case is refused behind a block of its own; behind a declared kind
// the row's own fingerprint is the file's, so nothing is lost there. e2e-approval-ignores-the-scope
// drops the comparison of what was shown, and the changed scope is approved.
func TestAPendingRequestIsApprovedAcrossTheConversion(t *testing.T) {
	t.Parallel()

	// The profiles of a file that declares no kinds have a proxy block each. The conversion moves it into
	// the row under a name of its own, so there the converted profile keeps its fingerprint only because
	// the conversion carries it.
	shapes := map[string]policyRigOptions{"a declared kind": {}, "a block of its own": {inline: true}}
	for shape, options := range shapes {
		t.Run("nothing she was shown changed, behind "+shape, func(t *testing.T) {
			t.Parallel()
			o := openRequestThenConvert(t, options)
			if code := o.post(t); code != "" {
				t.Fatalf("the approval of a request opened before the conversion is refused %q; want it taken, since the conversion changes nothing she was shown", code)
			}
			state := o.state(t)
			if state.State != "granted" || state.GrantID == nil {
				t.Fatalf("the request is %+v after the approval; want it granted", state)
			}
			if scopes := o.grantedScopes(t); !slices.Equal(scopes, []string{o.digest}) {
				t.Fatalf("the approval is recorded with the scopes %v; want the one her page printed before the conversion, %s", scopes, o.digest)
			}
			password, slots := o.r.release(t, o.member, *state.GrantID)
			grant := heldGrant{id: *state.GrantID, password: password, placeholder: placeholder(t, slots, profileP)}
			o.r.read(t, grant, readWidgets).requireRead(t, "a read under the grant of a request opened before the conversion", readWidgets)
		})
	}

	for shape, options := range shapes {
		t.Run("the scope changed, behind "+shape, func(t *testing.T) {
			t.Parallel()
			o := openRequestThenConvert(t, options)
			row := o.r.repairRow(t, profileP)
			var block map[string]any
			if err := json.Unmarshal(row.GitHub, &block); err != nil {
				t.Fatalf("read the GitHub block of %s: %v", profileP, err)
			}
			if _, listed := block["repositories"]; listed {
				t.Fatalf("%s lists repositories already, so listing one may not change its scope", profileP)
			}
			block["repositories"] = []string{widgets}
			narrowed, err := json.Marshal(block)
			if err != nil {
				t.Fatal(err)
			}
			row.GitHub = narrowed
			o.r.putPolicy(t, policyOwner, policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{row}})

			if code := o.post(t); code != "SCOPE_CHANGED" {
				t.Fatalf("a form of the scope before the change is answered %q; want SCOPE_CHANGED", code)
			}
			o.requireStillPending(t, "the form of the old scope")

			o.browser.Decide(t, o.recordID, true)
			if state := o.state(t); state.State != "granted" || state.GrantID == nil {
				t.Fatalf("the request is %+v after an approval of the page as it is now; want it granted, so that only the old form was refused", state)
			}
			if scopes := o.grantedScopes(t); len(scopes) != 1 || scopes[0] == o.digest {
				t.Fatalf("the approval is recorded with the scopes %v; want one, and not the old page's %s", scopes, o.digest)
			}
		})
	}

	t.Run("the approver changed", func(t *testing.T) {
		t.Parallel()
		o := openRequestThenConvert(t, policyRigOptions{})
		handed := o.r.credentialRow(t, appA)
		if handed.Attributes.Owner != policyOwner {
			t.Fatalf("%s is owned by %s after the conversion; want %s, whose form is posted below", appA, handed.Attributes.Owner, policyOwner)
		}
		handed.Attributes.Owner = policyAdministrator
		o.r.putPolicy(t, policyOwner, policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{handed}})

		// Which of the two rules answers first is not this case's to say: the policy names another
		// approver now, and what was shown may name the owner as well.
		if code := o.post(t); code != "policy" && code != "SCOPE_CHANGED" {
			t.Fatalf("the former owner's form is answered %q; want it refused by the current policy or for the changed scope", code)
		}
		o.requireStillPending(t, "the former owner's form")
	})
}
