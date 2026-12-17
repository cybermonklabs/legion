package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/entitlementwire"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/entitlement"
	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// The accounts the entitlement routes' tests list in BROKER_ENTITLEMENT_CALLERS: rosterAccount may
// read the whole list, askerAccount may ask about the fixtures' two groups and no other.
const (
	rosterAccount = "system:serviceaccount:person-namespaces:namespace-admin"
	askerAccount  = "system:serviceaccount:model-gateway:gateway"
)

// wireFixtures is the contract's fixture directory (packages/envoy/entitlementwire/testdata).
const wireFixtures = "../../../entitlementwire/testdata"

// stubView is the entitlement view as the routes read it: the list it answers, or the error, and
// what each call was given.
type stubView struct {
	mu       sync.Mutex
	list     entitlementwire.List
	err      error
	afters   []string
	waits    []time.Duration
	received int
}

func (v *stubView) List() (entitlementwire.List, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.list, v.err
}

func (v *stubView) Wait(ctx context.Context, after string) (entitlementwire.List, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.afters = append(v.afters, after)
	if deadline, ok := ctx.Deadline(); ok {
		v.waits = append(v.waits, time.Until(deadline))
	}
	return v.list, v.err
}

func (v *stubView) Receive(w http.ResponseWriter, _ *http.Request) {
	v.mu.Lock()
	v.received++
	v.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// stubMembership answers each group's members, as the membership reader's last read listed them
// (nested members included, as members.list's derived membership gives them), and records each
// group it was asked about.
type stubMembership struct {
	mu      sync.Mutex
	members map[string][]string
	stale   map[string]bool
	asked   []string
}

func (m *stubMembership) Membership(group, login string) (bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked = append(m.asked, group)
	for _, member := range m.members[group] {
		if member == login {
			return true, !m.stale[group]
		}
	}
	return false, !m.stale[group]
}

// membershipFixture is one file of the contract's membership fixtures.
type membershipFixture struct {
	Request entitlementwire.MembershipRequest `json:"request"`
	Status  int                               `json:"status"`
	Answer  json.RawMessage                   `json:"answer"`
}

func readFixture(t *testing.T, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(wireFixtures, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// entitlementRig is a test server with the entitlement routes mounted over the two stubs, and the
// two listed callers' tokens.
type entitlementRig struct {
	ts                 *testServer
	view               *stubView
	membership         *stubMembership
	rosterToken, asker string
}

func newEntitlementRig(t *testing.T) *entitlementRig {
	t.Helper()
	r := &entitlementRig{
		view: &stubView{},
		membership: &stubMembership{
			members: map[string][]string{
				"engineering@example.com": {"alice@example.com"},
				// alice is a member of research@ through a group nested in it.
				"research@example.com": {"alice@example.com"},
			},
			stale: map[string]bool{},
		},
	}
	readFixture(t, "list.json", &r.view.list)
	r.ts = newTestServerWith(t, func(d *api.Deps) {
		d.Entitlement, d.Membership = r.view, r.membership
		d.EntitlementCallers = map[identity.Account]api.EntitlementCaller{
			inCluster(rosterAccount): {Name: "namespace-admin", Roster: true},
			inCluster(askerAccount):  {Name: "gateway", Groups: []string{"engineering@example.com", "research@example.com"}},
		}
	})
	r.rosterToken = r.ts.accountToken(t, rosterAccount, "", time.Hour)
	r.asker = r.ts.accountToken(t, askerAccount, "", time.Hour)
	return r
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

// TestTheEntitlementListAnswersItsRosterCallers: a caller whose entry holds the roster right reads
// the whole list as the view answers it, in the contract's form; a listed caller without the right
// is 403 ROSTER_NOT_ALLOWED, an account the list does not name 403 ACCOUNT_NOT_LISTED, and a request
// with no token 401; while the view cannot tell, the answer is 503 ENTITLEMENT_UNAVAILABLE. With
// after and wait the route waits on the view for at most 30 seconds, however long it is asked to.
func TestTheEntitlementListAnswersItsRosterCallers(t *testing.T) {
	t.Parallel()
	r := newEntitlementRig(t)

	status, body := r.ts.req(t, http.MethodGet, entitlementwire.ListPath, bearer(r.rosterToken), nil)
	var got entitlementwire.List
	if status != http.StatusOK || json.Unmarshal(body, &got) != nil {
		t.Fatalf("GET %s as the roster caller = %d %s; want 200 and the list", entitlementwire.ListPath, status, body)
	}
	if !reflect.DeepEqual(got, r.view.list) {
		t.Fatalf("the list answered %+v; want the view's, the contract fixture %+v", got, r.view.list)
	}

	for _, c := range []struct {
		name    string
		headers map[string]string
		status  int
		code    string
	}{
		{"a listed caller without the roster right", bearer(r.asker), http.StatusForbidden, "ROSTER_NOT_ALLOWED"},
		{"an account BROKER_ENTITLEMENT_CALLERS does not name", bearer(r.ts.uiToken), http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
		{"no token", nil, http.StatusUnauthorized, ""},
	} {
		status, body := r.ts.req(t, http.MethodGet, entitlementwire.ListPath, c.headers, nil)
		if status != c.status || c.code != "" && refusal(body).Code != c.code {
			t.Errorf("GET %s as %s = %d %s; want %d %s", entitlementwire.ListPath, c.name, status, body, c.status, c.code)
		}
	}

	status, body = r.ts.req(t, http.MethodGet, entitlementwire.ListPath+"?after="+r.view.list.Digest+"&wait=50", bearer(r.rosterToken), nil)
	if status != http.StatusOK {
		t.Fatalf("a wait after the list's digest = %d %s; want 200", status, body)
	}
	r.view.mu.Lock()
	afters, waits := r.view.afters, r.view.waits
	r.view.mu.Unlock()
	if len(afters) != 1 || afters[0] != r.view.list.Digest || len(waits) != 1 || waits[0] > entitlementwire.MaxWait || waits[0] < entitlementwire.MaxWait-5*time.Second {
		t.Fatalf("the view was asked to wait after %q for %v; want one wait after the digest, bounded by %v", afters, waits, entitlementwire.MaxWait)
	}

	r.view.mu.Lock()
	r.view.err = entitlement.ErrUnavailable
	r.view.mu.Unlock()
	status, body = r.ts.req(t, http.MethodGet, entitlementwire.ListPath, bearer(r.rosterToken), nil)
	if status != http.StatusServiceUnavailable || refusal(body).Code != "ENTITLEMENT_UNAVAILABLE" {
		t.Fatalf("GET %s while the view cannot tell = %d %s; want 503 ENTITLEMENT_UNAVAILABLE", entitlementwire.ListPath, status, body)
	}
}

// TestTheMembershipAnswerHoldsToTheContractFixtures: each of the contract's membership fixtures,
// asked by a caller whose entry lists the fixtures' two groups, answers as the fixture says: a
// direct member and a member through a nested group true, a non-member false, and a group the entry
// does not list 403 GROUP_NOT_ALLOWED with the reader never asked. A group whose last read is no
// longer fresh is 503 MEMBERSHIP_UNAVAILABLE, and the roster right alone lets a caller ask about no
// group.
func TestTheMembershipAnswerHoldsToTheContractFixtures(t *testing.T) {
	t.Parallel()
	r := newEntitlementRig(t)
	for _, name := range []string{"direct-member.json", "nested-member.json", "non-member.json", "group-not-allowed.json"} {
		t.Run(name, func(t *testing.T) {
			var fixture membershipFixture
			readFixture(t, filepath.Join("membership", name), &fixture)
			r.membership.mu.Lock()
			r.membership.asked = nil
			r.membership.mu.Unlock()
			status, body := r.ts.req(t, http.MethodPost, entitlementwire.MembershipPath, bearer(r.asker), fixture.Request)
			if status != fixture.Status {
				t.Fatalf("POST %s of %+v = %d %s; want %d", entitlementwire.MembershipPath, fixture.Request, status, body, fixture.Status)
			}
			if status == http.StatusOK {
				var got, want entitlementwire.MembershipAnswer
				if json.Unmarshal(body, &got) != nil || json.Unmarshal(fixture.Answer, &want) != nil || got != want {
					t.Fatalf("the answer %s; want the fixture's %s", body, fixture.Answer)
				}
				return
			}
			var want entitlementwire.Refusal
			if json.Unmarshal(fixture.Answer, &want) != nil || refusal(body).Code != want.Code || refusal(body).Error != want.Error {
				t.Fatalf("the refusal %s; want the fixture's %s", body, fixture.Answer)
			}
			r.membership.mu.Lock()
			asked := r.membership.asked
			r.membership.mu.Unlock()
			if len(asked) != 0 {
				t.Fatalf("a refused request asked the reader about %v; want no question", asked)
			}
		})
	}

	r.membership.mu.Lock()
	r.membership.stale["engineering@example.com"] = true
	r.membership.mu.Unlock()
	status, body := r.ts.req(t, http.MethodPost, entitlementwire.MembershipPath, bearer(r.asker), entitlementwire.MembershipRequest{Group: "engineering@example.com", Member: "alice@example.com"})
	if status != http.StatusServiceUnavailable || refusal(body).Code != "MEMBERSHIP_UNAVAILABLE" {
		t.Fatalf("a membership of a group with no fresh read = %d %s; want 503 MEMBERSHIP_UNAVAILABLE", status, body)
	}
	status, body = r.ts.req(t, http.MethodPost, entitlementwire.MembershipPath, bearer(r.rosterToken), entitlementwire.MembershipRequest{Group: "research@example.com", Member: "alice@example.com"})
	if status != http.StatusForbidden || refusal(body).Code != "GROUP_NOT_ALLOWED" {
		t.Fatalf("a membership asked by the roster caller, whose entry lists no group = %d %s; want 403 GROUP_NOT_ALLOWED", status, body)
	}
}

// TestTheEntitlementRoutesAreMountedWithWhatTheyRead: with no view and no membership reader the
// three routes are not there (404); with them, a push reaches the view's receiver with no caller
// token.
func TestTheEntitlementRoutesAreMountedWithWhatTheyRead(t *testing.T) {
	t.Parallel()
	bare := newTestServer(t)
	token := bare.accountToken(t, rosterAccount, "", time.Hour)
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, entitlementwire.ListPath},
		{http.MethodPost, entitlementwire.MembershipPath},
		{http.MethodPost, "/v1/entitlement/notifications"},
	} {
		if status, body := bare.req(t, route.method, route.path, bearer(token), map[string]string{}); status != http.StatusNotFound {
			t.Errorf("%s %s on a broker with no view = %d %s; want 404", route.method, route.path, status, body)
		}
	}

	r := newEntitlementRig(t)
	if status, body := r.ts.req(t, http.MethodPost, "/v1/entitlement/notifications", nil, map[string]string{}); status != http.StatusOK {
		t.Fatalf("a push = %d %s; want the receiver's 200", status, body)
	}
	r.view.mu.Lock()
	received := r.view.received
	r.view.mu.Unlock()
	if received != 1 {
		t.Fatalf("the receiver read %d pushes; want 1", received)
	}
}
