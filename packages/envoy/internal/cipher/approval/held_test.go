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
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const bob = "bob@example.com"

func heldWords(person string) string {
	return person + "'s credentials are held by Dispatch; they work again when " + person +
		" signs in to Dispatch, or when Dispatch can confirm " + person + " with Google again"
}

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

type holdRig struct {
	*rig
	dispatch *projectaccesstest.Server
	account  *brokerAccount
	ahead    atomic.Int64
}

func (h *holdRig) now() time.Time { return time.Now().Add(time.Duration(h.ahead.Load())) }

func (h *holdRig) pastCache() { h.ahead.Add(int64(projectaccess.CacheTTL + time.Second)) }

func (h *holdRig) hold(person string) {
	h.dispatch.SetHeld(person, true)
	h.pastCache()
}

func (h *holdRig) release(person string) {
	h.dispatch.SetHeld(person, false)
	h.pastCache()
}

func (h *holdRig) refuseAccount() {
	h.account.refused.Store(true)
	h.pastCache()
}

func newHoldRig(t *testing.T) *holdRig {
	t.Helper()
	h := &holdRig{dispatch: projectaccesstest.NewServer(t, nil, map[string]string{
		ada: projectaccess.MemberFull, ben: projectaccess.MemberFull, bob: projectaccess.MemberFull, carol: projectaccess.MemberFull,
	})}
	h.account = &brokerAccount{bearer: h.dispatch.Token}
	access := projectaccess.New(h.dispatch.URL, h.account, nil)
	access.UseClock(h.now)
	h.rig = newRig(t, withHold(func(st *store.Store) *hold.Gate {
		access.Keep(st, nil, nil)
		return hold.New(hold.Config{Access: access, Now: h.now})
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

// activateChecking has the rig's process hold a next policy, which checks projects where checks is
// true, and activates it as another process does. Nothing here switches the process to it.
func (r *rig) activateChecking(t *testing.T, checks bool) {
	t.Helper()
	current := r.machine.Policy
	loader := policytest.Loader(r.machine.Secrets.(*memory.Store))
	loader.Configuration = *current.Get().Configuration()
	loader.Configuration.ProjectChecks = checks
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, current, policytest.ProfilesFile()))
	candidate, err := policy.NewCandidateOn(t.Context(), policytest.Bind(loader, r.st), nil)
	if err != nil {
		t.Fatalf("load the next policy: %v", err)
	}
	current.HoldCandidate(t.Context(), candidate, nil)
	if err := policytest.ActivateGeneration(t.Context(), loader, r.st, nil); err != nil {
		t.Fatalf("activate the next policy: %v", err)
	}
}

// TestThePagesHoldGateFollowsTheCommittedPolicysProjectChecks: Dispatch holds ada, and the page asks
// it only under a policy that checks projects. Her approval is made while the policy checks none,
// refused as held once one that checks them activates, and made once one that does not activates.
//
// Control: ask the gate under every policy, and her approvals under the two that check no project are
// refused.
func TestThePagesHoldGateFollowsTheCommittedPolicysProjectChecks(t *testing.T) {
	r := newHoldRig(t)
	r.machine.ProjectsUnder = requests.ProjectsByPolicy
	enrollmentID, key := r.benSession(t, "ben-box")
	first := r.request(t, enrollmentID, key, "deploy", nil, "", "TEST_SECRET")
	second := r.request(t, enrollmentID, key, "deploy again", nil, "", "SECOND_SECRET")
	b := r.browser(t)
	b.SignIn(t, first.recordID, person(ada))
	forms := map[string]url.Values{}
	for _, recordID := range []string{first.recordID, second.recordID} {
		if forms[recordID] = decisionForm(t, b.Page(t, recordID).Body, recordID); forms[recordID] == nil {
			t.Fatalf("ada's page of %s offers no decision form", recordID)
		}
	}
	approves := func(recordID string) ciphertest.Response {
		t.Helper()
		return b.FromPage(t, "/approve", decision(forms[recordID], "approve"))
	}
	r.hold(ada)

	if res := approves(first.recordID); res.Status != http.StatusSeeOther || r.state(t, first.recordID) != "approved" {
		t.Fatalf("held ada's approval under a policy that checks no project = %d, the record %s; want 303 and approved:\n%s", res.Status, r.state(t, first.recordID), pageText(t, res.Body))
	}
	r.activateChecking(t, true)
	if res := approves(second.recordID); res.Status != http.StatusForbidden || !strings.Contains(pageText(t, res.Body), heldWords(ada)) {
		t.Fatalf("held ada's approval once a policy that checks projects activated = %d; want 403 saying %q:\n%s", res.Status, heldWords(ada), pageText(t, res.Body))
	}
	r.requirePending(t, second.recordID)
	r.activateChecking(t, false)
	if res := approves(second.recordID); res.Status != http.StatusSeeOther || r.state(t, second.recordID) != "approved" {
		t.Fatalf("held ada's approval once a policy that checks no project activated = %d, the record %s; want 303 and approved:\n%s", res.Status, r.state(t, second.recordID), pageText(t, res.Body))
	}
}
