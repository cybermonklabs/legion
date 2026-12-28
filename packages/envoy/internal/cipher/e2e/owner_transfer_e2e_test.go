package e2e

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/testwait"
)

// transferThird is a person who neither owns, proposes nor is waited for: the third party of a
// transfer, who signs in like anyone else.
const transferThird = "dora@example.com"

// transferForbid is a policy on appA that only a person who administers appA may write: the
// change the old owner can make before a transfer and the new owner after it.
const transferForbid = `forbid (principal, action == Action::"use", resource in Credential::"` + appA + `") ` +
	`when { context.target has method && context.target.method == "DELETE" };`

// handedTo is credential's live row with its owner set to owner, as a transfer writes it.
func (r *policyRig) handedTo(t *testing.T, credential, owner string) policyrev.CredentialRow {
	t.Helper()
	rows, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the head: %v", err)
	}
	for _, row := range rows.Credentials {
		if row.Name == credential {
			row.Attributes.Owner = owner
			return row
		}
	}
	t.Fatalf("the head holds no credential row %s", credential)
	return policyrev.CredentialRow{}
}

// requireWaiting requires that change, read as its author reads it, still waits for owner alone and
// holds no approval.
func (r *policyRig) requireWaiting(t *testing.T, what string, change uuid.UUID, owner string) {
	t.Helper()
	waiting, err := r.Writes.View(testwait.Context(t), change, policyOwner)
	if err != nil || waiting.State != "pending" || !slices.Equal(waiting.OwnersWaiting, []string{owner}) || len(waiting.Approvals) != 0 {
		t.Fatalf("after %s the change is %q, waits for %v with the approvals %+v (%v); want it pending, waiting for %s with none",
			what, waiting.State, waiting.OwnersWaiting, waiting.Approvals, err, owner)
	}
}

// postJSONFromPage posts body as JSON to the page's path from the page's own origin, under the
// browser session cookie holds, as a script with that cookie would, and answers the status.
func postJSONFromPage(t *testing.T, broker, cookie, path, body string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, broker+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", broker)
	request.AddCookie(&http.Cookie{Name: pageSessionCookie, Value: cookie})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	answer.Body.Close()
	return answer.StatusCode
}

// TestAnOwnerTransfersACredentialOnlyWithTheNewOwnersApproval: the owner of one converted credential
// hands it to one other person. The old owner's confirmation alone is refused, and the new owner's
// approval counts only from the change's own page, signed in, with that page's form. The old owner
// on the approve route, a third person, the new owner's machine and a JSON call, the new owner's
// form with no session, and the new owner's form of another change are each refused, and each
// leaves the change waiting with nothing written. Once the new owner approves in the browser and
// the old owner confirms there, the transfer applies as one revision with one audit row for its
// item, and a second confirmation or approval writes nothing more. After it the old owner can no
// longer change the credential and the new owner can.
//
// Its control is the source mutant e2e-owner-confirmation-is-enough.patch, under which the old
// owner's confirmation applies the transfer by itself.
func TestAnOwnerTransfersACredentialOnlyWithTheNewOwnersApproval(t *testing.T) {
	t.Parallel()
	const newOwner = policyMember
	r := newPolicyRig(t, policyRigOptions{})
	if owner := r.ownerIn(t, appA); owner != policyOwner {
		t.Fatalf("the conversion gave %s to %s; this scenario needs it owned by %s", appA, owner, policyOwner)
	}
	revision, audit := r.state(t)
	transfer := r.machineOf(t, policyOwner).proposed(t, policyfile.File{Format: policyfile.Format,
		Credentials: []policyrev.CredentialRow{r.handedTo(t, appA, newOwner)}})
	if !slices.Equal(transfer.OwnersWaiting, []string{newOwner}) {
		t.Fatalf("the transfer of %s to %s waits for %v; want the new owner alone", appA, newOwner, transfer.OwnersWaiting)
	}
	// A second transfer, of another credential to the same person, whose page form the new owner
	// holds too: a form of another report.
	other := r.machineOf(t, policyOwner).proposed(t, policyfile.File{Format: policyfile.Format,
		Credentials: []policyrev.CredentialRow{r.handedTo(t, appB, newOwner)}})
	r.requireNothingWritten(t, "the two proposals", revision, audit)

	// The old owner alone: the page offers the author no form while the change waits, and the
	// confirmation behind it is refused.
	oldBrowser, path, oldPage := r.changePage(t, policyOwner, transfer.ID)
	if oldPage.Status != http.StatusOK || strings.Contains(oldPage.Body, path+"/confirm") || strings.Contains(oldPage.Body, path+"/approve") {
		t.Fatalf("the old owner's page of the waiting transfer = %d, offering a decision form; want 200 with none", oldPage.Status)
	}
	if _, err := r.confirm(t, policyOwner, transfer.ID, transfer.ReportHash); policyRefusal(err) != "POLICY_OWNERS_WAITING" {
		t.Fatalf("the old owner's confirmation before the new owner approved = %v; want POLICY_OWNERS_WAITING", err)
	}
	r.requireWaiting(t, "the old owner's confirmation", transfer.ID, newOwner)
	r.requireNothingWritten(t, "the old owner's confirmation", revision, audit)

	// The new owner's own browser, signed in, and the form its page holds: what counts. Taken
	// now, before the refusals below, and posted only at the end.
	newBrowser, _, newPage := r.changePage(t, newOwner, transfer.ID)
	if newPage.Status != http.StatusOK || !strings.Contains(newPage.Body, path+"/approve") {
		t.Fatalf("the new owner's page of the transfer = %d, offering an approval: %t; want 200 with the approval form",
			newPage.Status, strings.Contains(newPage.Body, path+"/approve"))
	}
	approval := pageForm(t, newPage)
	_, otherPath, otherPage := r.changePage(t, newOwner, other.ID)
	otherForm := pageForm(t, otherPage)

	for _, refused := range []struct {
		what  string
		check func(t *testing.T)
	}{
		{"the old owner on the approve route", func(t *testing.T) {
			if res := oldBrowser.FromPage(t, path+"/approve", pageForm(t, oldBrowser.Get(t, "/policy/new"))); res.Status == http.StatusSeeOther {
				t.Fatalf("the old owner's approval on the page = %d; want a refusal", res.Status)
			}
			r.signInAs(t, policyOwner)
			if err := r.Writes.Approve(testwait.Context(t), transfer.ID, policyOwner, transfer.ReportHash); err == nil {
				t.Fatal("the old owner approved the transfer behind the page; only the new owner may")
			}
		}},
		{"a third person", func(t *testing.T) {
			browser, _, page := r.changePage(t, transferThird, transfer.ID)
			if page.Status != http.StatusNotFound {
				t.Fatalf("%s is shown the transfer: %d", transferThird, page.Status)
			}
			if res := browser.FromPage(t, path+"/approve", pageForm(t, browser.Get(t, "/policy/new"))); res.Status != http.StatusNotFound {
				t.Fatalf("%s's approval on the page = %d; want 404", transferThird, res.Status)
			}
			r.signInAs(t, transferThird)
			if err := r.Writes.Approve(testwait.Context(t), transfer.ID, transferThird, transfer.ReportHash); err == nil {
				t.Fatalf("%s approved the transfer behind the page", transferThird)
			}
		}},
		{"the new owner's machine", func(t *testing.T) {
			machine := r.machineOf(t, newOwner)
			for _, route := range []string{"/v1/policy/changes/" + transfer.ID.String() + "/approve", path + "/approve"} {
				if status, _ := machine.call(t, http.MethodPost, route, map[string]string{"report_hash": transfer.ReportHash}); status == http.StatusSeeOther ||
					status/100 == 2 && route != path+"/approve" {
					t.Fatalf("the new owner's machine's POST %s = %d; want a refusal", route, status)
				}
			}
		}},
		{"the new owner's JSON call", func(t *testing.T) {
			body := fmt.Sprintf(`{"report_hash": %q, "token": %q, "expires": %q}`, transfer.ReportHash, approval.Get("token"), approval.Get("expires"))
			if status := postJSONFromPage(t, r.URL, newBrowser.Cookie(t, pageSessionCookie), path+"/approve", body); status != http.StatusForbidden {
				t.Fatalf("the new owner's JSON approval under the page's session = %d; want 403, since the page reads its own form alone", status)
			}
		}},
		{"the new owner's form with no session", func(t *testing.T) {
			signedOut := ciphertest.NewBrowser(t, r.URL, http.DefaultTransport, r.issuer)
			if res := signedOut.FromPage(t, path+"/approve", approval); res.Status == http.StatusSeeOther {
				t.Fatalf("the new owner's form posted with no session = %d; want a refusal", res.Status)
			}
		}},
		{"the new owner's form of another report", func(t *testing.T) {
			if res := newBrowser.FromPage(t, path+"/approve", otherForm); res.Status != http.StatusForbidden {
				t.Fatalf("the form of %s posted to the transfer = %d; want 403, since a form is made for one report", otherPath, res.Status)
			}
			r.signInAs(t, newOwner)
			if err := r.Writes.Approve(testwait.Context(t), transfer.ID, newOwner, other.ReportHash); policyRefusal(err) != "POLICY_REPORT_STALE" {
				t.Fatalf("the new owner's approval with another report's hash = %v; want POLICY_REPORT_STALE", err)
			}
		}},
	} {
		t.Run(refused.what, func(t *testing.T) {
			refused.check(t)
			r.requireWaiting(t, refused.what, transfer.ID, newOwner)
			r.requireNothingWritten(t, refused.what, revision, audit)
		})
	}

	// The approval that counts, and the old owner's confirmation after it.
	if res := newBrowser.FromPage(t, path+"/approve", approval); res.Status != http.StatusSeeOther {
		t.Fatalf("the new owner's approval on the page = %d %s; want 303", res.Status, res.Body)
	}
	approved, err := r.Writes.View(testwait.Context(t), transfer.ID, policyOwner)
	if err != nil || len(approved.OwnersWaiting) != 0 || len(approved.Approvals) != 1 ||
		approved.Approvals[0].Owner != newOwner || approved.Approvals[0].Approver != newOwner || approved.Approvals[0].ReportHash != transfer.ReportHash {
		t.Fatalf("after the new owner's approval the transfer waits for %v with the approvals %+v (%v); want the new owner's alone, on its report",
			approved.OwnersWaiting, approved.Approvals, err)
	}
	r.requireNothingWritten(t, "the new owner's approval", revision, audit)
	oldBrowser, _, oldPage = r.changePage(t, policyOwner, transfer.ID)
	confirmation := pageForm(t, oldPage)
	if res := oldBrowser.FromPage(t, path+"/confirm", confirmation); res.Status != http.StatusSeeOther {
		t.Fatalf("the old owner's confirmation once the new owner approved = %d %s; want 303", res.Status, res.Body)
	}
	applied, appliedAudit := r.state(t)
	if applied != revision+1 {
		t.Fatalf("the transfer moved the head from %d to %d; want exactly one revision", revision, applied)
	}
	items := r.appliedItems(t, transfer.ID)
	if len(items) != 1 || items[0].Key != appA || items[0].Revision != fmt.Sprint(applied) {
		t.Fatalf("the transfer wrote the item rows %+v; want one, of %s, at revision %d", items, appA, applied)
	}
	if owner := r.ownerIn(t, appA); owner != newOwner {
		t.Fatalf("%s is owned by %s after the transfer; want %s", appA, owner, newOwner)
	}

	// Once applied, neither decision writes anything more.
	if res := oldBrowser.FromPage(t, path+"/confirm", confirmation); res.Status == http.StatusSeeOther {
		t.Fatalf("a second confirmation on the page = %d; want a refusal", res.Status)
	}
	if _, err := r.confirm(t, policyOwner, transfer.ID, transfer.ReportHash); policyRefusal(err) != "POLICY_CHANGE_NOT_PENDING" {
		t.Fatalf("a second confirmation = %v; want POLICY_CHANGE_NOT_PENDING", err)
	}
	if res := newBrowser.FromPage(t, path+"/approve", approval); res.Status == http.StatusSeeOther {
		t.Fatalf("a second approval on the page = %d; want a refusal", res.Status)
	}
	r.signInAs(t, newOwner)
	if err := r.Writes.Approve(testwait.Context(t), transfer.ID, newOwner, transfer.ReportHash); policyRefusal(err) != "POLICY_CHANGE_NOT_PENDING" {
		t.Fatalf("a second approval = %v; want POLICY_CHANGE_NOT_PENDING", err)
	}
	r.requireNothingWritten(t, "a second confirmation and a second approval", applied, appliedAudit)
	if again := r.appliedItems(t, transfer.ID); len(again) != 1 {
		t.Fatalf("after the second decisions the transfer holds %d item rows; want the one", len(again))
	}

	// The old owner can no longer change the credential, and the new owner can.
	status, body := r.machineOf(t, policyOwner).propose(t, policyFile("transfer/old-owner", transferForbid))
	if refusal := decode[wireError](t, body); status != http.StatusForbidden || refusal.Code != "POLICY_NOT_ADMINISTERED" {
		t.Fatalf("the old owner's policy on %s after the transfer = %d %s; want 403 POLICY_NOT_ADMINISTERED", appA, status, refusal.Code)
	}
	r.requireNothingWritten(t, "the old owner's refused change", applied, appliedAudit)
	mine := r.machineOf(t, newOwner).proposed(t, policyFile("transfer/new-owner", transferForbid))
	if len(mine.OwnersWaiting) != 0 {
		t.Fatalf("the new owner's own change of %s waits for %v; want nobody", appA, mine.OwnersWaiting)
	}
	browser, minePath, page := r.changePage(t, newOwner, mine.ID)
	if res := browser.FromPage(t, minePath+"/confirm", pageForm(t, page)); res.Status != http.StatusSeeOther {
		t.Fatalf("the new owner's confirmation of a change of %s = %d %s; want 303", appA, res.Status, res.Body)
	}
	if now, _ := r.state(t); now != applied+1 {
		t.Fatalf("the new owner's change left the head at %d; want %d", now, applied+1)
	}
}
