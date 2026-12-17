package approval_test

import (
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/hold/holdtest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// bob is a person of the domain whom the Dispatch stand-in never holds: the control who decides a
// shared secret's request beside ada, whom it answers held once the test holds her.
const bob = "bob@example.com"

// heldWords is the broker's refusal of a held person's credential, naming person: what the page
// answers a held approver's decision.
func heldWords(person string) string {
	return person + "'s credentials are held by Dispatch; they work again when " + person +
		" signs in to Dispatch, or when Dispatch can confirm " + person + " with Google again"
}

// brokerAccount is the bearer the broker presents to the Dispatch stand-in: the stand-in's own, or,
// once refused is set, one the stand-in answers 403, as a Dispatch that does not list the broker's
// account answers it.
type brokerAccount struct {
	bearer  string
	refused atomic.Bool
}

func (a *brokerAccount) Read() (string, error) {
	if a.refused.Load() {
		return "a bearer Dispatch does not take", nil
	}
	return a.bearer, nil
}

// holdRig is newRig's broker with the hold of refused people wired as cmd/cipherd wires it where
// BROKER_PROJECT_ACCESS_URL is set: one real hold.Gate over the entitlement view's stand-in, the
// Dispatch stand-in and the rig's own database, given to the approval page and to the API's routes
// (withHold). The gate and its Dispatch client read a clock the test moves past the client's cache
// of an answer; the view entitles everyone until a test says otherwise.
type holdRig struct {
	*rig
	dispatch *projectaccesstest.Server
	view     *holdtest.View
	account  *brokerAccount
	ahead    atomic.Int64
}

func (h *holdRig) now() time.Time { return time.Now().Add(time.Duration(h.ahead.Load())) }

// pastCache moves the clock past every answer the gate's client keeps.
func (h *holdRig) pastCache() { h.ahead.Add(int64(projectaccess.CacheTTL + time.Second)) }

// hold has Dispatch answer person held from the gate's next check of them.
func (h *holdRig) hold(person string) {
	h.dispatch.SetHeld(person, true)
	h.pastCache()
}

// release has Dispatch answer person not held again from the gate's next check of them, as
// their next sign-in does.
func (h *holdRig) release(person string) {
	h.dispatch.SetHeld(person, false)
	h.pastCache()
}

// refuseAccount has Dispatch refuse the broker's own account from the gate's next check on.
func (h *holdRig) refuseAccount() {
	h.account.refused.Store(true)
	h.pastCache()
}

// newHoldRig is newRig with the hold, over a stand-in holding every person of the rig as a full
// member.
func newHoldRig(t *testing.T) *holdRig {
	t.Helper()
	h := &holdRig{dispatch: projectaccesstest.NewServer(t, nil, map[string]string{
		ada: projectaccess.MemberFull, ben: projectaccess.MemberFull, bob: projectaccess.MemberFull, carol: projectaccess.MemberFull,
	}), view: &holdtest.View{}}
	h.account = &brokerAccount{bearer: h.dispatch.Token}
	access := projectaccess.New(h.dispatch.URL, h.account, nil)
	access.UseClock(h.now)
	h.rig = newRig(t, withHold(func(st *store.Store) *hold.Gate {
		access.Keep(st, nil, nil)
		return hold.New(hold.Config{Access: access, Entitlement: h.view, Now: h.now})
	}))
	return h
}

// TestHeldApproverDecisionIsRefused: a decision on the approval page by a person Dispatch holds,
// whose session signed in before the hold, is refused with the page's refusal, 403 in the
// broker's words, approve and deny alike, and decides nothing, while the record's own page is
// served to her; bob's decision is made. While Dispatch refuses the broker's own account every
// decision is the page's 503 refusal and decides nothing.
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
		if res.Status != http.StatusForbidden || !strings.Contains(pageText(t, res.Body), heldWords(ada)) {
			t.Errorf("ada's %s while Dispatch holds her = %d, want 403 saying %q:\n%s", value, res.Status, heldWords(ada), pageText(t, res.Body))
		}
		if id := res.Header.Get("X-Broker-Answer-Id"); id == "" || !strings.Contains(res.Body, id) {
			t.Errorf("the refusal of ada's %s prints no answer id (%q)", value, id)
		}
		r.requirePending(t, asked.recordID)
	}
	if res := adaBrowser.Get(t, "/approve/"+asked.recordID); res.Status != http.StatusOK || !strings.Contains(res.Body, asked.recordID) {
		t.Errorf("the record's page for ada while Dispatch holds her = %d, want it served", res.Status)
	}
	if res := bobBrowser.FromPage(t, "/approve", decision(bobForm, "approve")); res.Status != http.StatusSeeOther {
		t.Errorf("bob's approval = %d, want 303:\n%s", res.Status, pageText(t, res.Body))
	}
	if state := r.state(t, shared.recordID); state != "approved" {
		t.Errorf("the record bob approved is %s, want approved", state)
	}

	r.refuseAccount()
	for _, c := range []struct {
		who      string
		browser  *ciphertest.Browser
		form     url.Values
		recordID string
	}{{ada, adaBrowser, adaForm, asked.recordID}, {bob, bobBrowser, laterForm, later.recordID}} {
		says := "Whether Dispatch holds " + c.who + " cannot be read: Dispatch refused the broker's own account"
		res := c.browser.FromPage(t, "/approve", decision(c.form, "approve"))
		if res.Status != http.StatusServiceUnavailable || !strings.Contains(pageText(t, res.Body), says) {
			t.Errorf("%s's approval while Dispatch refuses the broker's account = %d, want 503 saying %q:\n%s", c.who, res.Status, says, pageText(t, res.Body))
		}
		r.requirePending(t, c.recordID)
	}
}

// TestANotEntitledApproverDecisionIsRefused: a decision on the approval page by a person the
// broker's entitlement view no longer entitles, whose session signed in before, is refused with
// the page's 403 saying so, printing its answer id, and decides nothing; while the view cannot
// tell of her, the decision is the page's 503 refusal carrying the view's reason and decides
// nothing; bob's decision is made throughout.
//
// The fault: refuseHeld answering every kind but Served and Held as one that decides nothing (the
// 403 row's page is the 503's "Unavailable" page, in words that do not end the person's own
// sentence).
func TestANotEntitledApproverDecisionIsRefused(t *testing.T) {
	r := newHoldRig(t)
	enrollmentID, key := r.benSession(t, "ben-box")
	asked := r.request(t, enrollmentID, key, "deploy", nil, "", "TEST_SECRET")
	shared := r.request(t, enrollmentID, key, "shared deploy", nil, "", "SHARED_SECRET")
	adaBrowser := r.browser(t)
	adaBrowser.SignIn(t, asked.recordID, person(ada))
	adaForm := decisionForm(t, adaBrowser.Page(t, asked.recordID).Body, asked.recordID)
	bobBrowser := r.browser(t)
	bobBrowser.SignIn(t, shared.recordID, person(bob))
	bobForm := decisionForm(t, bobBrowser.Page(t, shared.recordID).Body, shared.recordID)
	if adaForm == nil || bobForm == nil {
		t.Fatalf("a page offers no decision form for a record this test decides: ada's %v, bob's %v", adaForm != nil, bobForm != nil)
	}

	for _, c := range []struct {
		name   string
		set    func()
		status int
		says   string
	}{
		{"while the view does not entitle her", func() { r.view.NotEntitled(ada) }, http.StatusForbidden,
			ada + " is not entitled: no roster group of this deployment lists them, or their membership has ended."},
		{"while the view cannot tell of her", func() { r.view.Unknown(ada, "the roster groups have not been read yet") }, http.StatusServiceUnavailable,
			"Whether " + ada + " is entitled cannot be read: the roster groups have not been read yet."},
	} {
		c.set()
		res := adaBrowser.FromPage(t, "/approve", decision(adaForm, "approve"))
		if res.Status != c.status || !strings.Contains(pageText(t, res.Body), c.says) {
			t.Errorf("ada's approval %s = %d, want %d saying %q:\n%s", c.name, res.Status, c.status, c.says, pageText(t, res.Body))
		}
		if id := res.Header.Get("X-Broker-Answer-Id"); c.status < http.StatusInternalServerError && (id == "" || !strings.Contains(res.Body, id)) {
			t.Errorf("the refusal of ada's approval %s prints no answer id (%q)", c.name, id)
		}
		r.requirePending(t, asked.recordID)
	}
	if res := bobBrowser.FromPage(t, "/approve", decision(bobForm, "approve")); res.Status != http.StatusSeeOther {
		t.Errorf("bob's approval = %d, want 303:\n%s", res.Status, pageText(t, res.Body))
	}
	if state := r.state(t, shared.recordID); state != "approved" {
		t.Errorf("the record bob approved is %s, want approved", state)
	}
}
