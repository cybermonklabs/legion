package approval_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const bob = "bob@example.com"

const heldWords = "Your credentials are held by the sign-in service. Sign in to Dispatch again to end the hold. Nothing needs to be issued again."

const uncheckableWords = "Cipher cannot reach the sign-in service, so it cannot check holds. Nothing is revoked. Try again in a few minutes. A new sign-in does not help."

type holdRig struct {
	*rig
	source *projectaccesstest.Server
}

func (h *holdRig) hold(person string) {
	h.source.SetHeld(person, true)
}

func (h *holdRig) release(person string) {
	h.source.SetHeld(person, false)
}

func (h *holdRig) makeUncheckable() {
	h.source.SetHoldUncheckable(true)
}

func newHoldRig(t *testing.T) *holdRig {
	t.Helper()
	h := &holdRig{source: projectaccesstest.NewServer(t, nil, nil)}
	h.rig = newRig(t, withHold(func(*store.Store) *hold.Gate {
		return hold.New(h.source.HoldSource)
	}))
	return h
}

// If this test fails because it is brittle, delete it.
func TestHeldApproverDecisionIsRefused(t *testing.T) {
	r := newHoldRig(t)
	enrollmentID, key := r.benSession(t, "ben-box")
	otherID, otherKey := r.benSession(t, "ben-other-box")
	asked := r.request(t, enrollmentID, key, "deploy", nil, "", "TEST_SECRET")
	shared := r.request(t, enrollmentID, key, "shared deploy", nil, "", "SHARED_SECRET")
	later := r.request(t, otherID, otherKey, "a later shared deploy", nil, "", "SHARED_SECRET")
	adaBrowser := r.browser(t)
	adaBrowser.SignIn(t, asked.recordID, person(ada))
	adaForm := decisionForm(t, adaBrowser.Page(t, asked.recordID).Body, asked.recordID)
	bobBrowser := r.browser(t)
	bobBrowser.SignIn(t, shared.recordID, person(bob))
	bobForm := decisionForm(t, bobBrowser.Page(t, shared.recordID).Body, shared.recordID)
	laterForm := decisionForm(t, bobBrowser.Page(t, later.recordID).Body, later.recordID)
	if adaForm == nil || bobForm == nil || laterForm == nil {
		t.Fatalf("a page offers no decision form for a record this test decides: ada's %v, bob's %v and %v", adaForm != nil, bobForm != nil, laterForm != nil)
	}
	r.hold(ada)

	for _, value := range []string{"approve", "deny"} {
		res := adaBrowser.FromPage(t, "/approve", decision(adaForm, value))
		if res.Status != http.StatusForbidden || !strings.Contains(pageText(t, res.Body), heldWords) {
			t.Errorf("ada's %s while held = %d, want 403 saying %q:\n%s", value, res.Status, heldWords, pageText(t, res.Body))
		}
		if id := res.Header.Get("X-Broker-Answer-Id"); id == "" || !strings.Contains(res.Body, id) {
			t.Errorf("the refusal of ada's %s prints no answer id (%q)", value, id)
		}
		r.requirePending(t, asked.recordID)
	}
	if res := adaBrowser.Get(t, "/approve/"+asked.recordID); res.Status != http.StatusOK || !strings.Contains(res.Body, asked.recordID) {
		t.Errorf("the record's page for ada while she is held = %d, want it served", res.Status)
	}
	if res := bobBrowser.FromPage(t, "/approve", decision(bobForm, "approve")); res.Status != http.StatusSeeOther {
		t.Errorf("bob's approval = %d, want 303:\n%s", res.Status, pageText(t, res.Body))
	}
	if state := r.state(t, shared.recordID); state != "approved" {
		t.Errorf("the record bob approved is %s, want approved", state)
	}

	r.makeUncheckable()
	for _, c := range []struct {
		who      string
		browser  *ciphertest.Browser
		form     url.Values
		recordID string
	}{{ada, adaBrowser, adaForm, asked.recordID}, {bob, bobBrowser, laterForm, later.recordID}} {
		res := c.browser.FromPage(t, "/approve", decision(c.form, "approve"))
		if res.Status != http.StatusServiceUnavailable || !strings.Contains(pageText(t, res.Body), uncheckableWords) {
			t.Errorf("%s's approval while the hold source is unavailable = %d, want 503 saying %q:\n%s", c.who, res.Status, uncheckableWords, pageText(t, res.Body))
		}
		r.requirePending(t, c.recordID)
	}
}
