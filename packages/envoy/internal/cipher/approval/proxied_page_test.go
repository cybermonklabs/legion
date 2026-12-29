package approval_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

const proxiedKinds = `[` +
	`{"name": "deel", "hosts": ["api.deel.example"], "ways": ["swap"], "allow": [{"method": "GET", "pathPrefix": "/v1/payroll/"}, {"method": "POST", "pathPrefix": "/v1/payroll/exports"}]}, ` +
	`{"name": "open", "hosts": ["api.open.example", "uploads.open.example"], "ways": ["swap"]}, ` +
	`{"name": "sealed", "hosts": ["api.sealed.example"], "ways": ["swap"], "allow": []}]`

func proxiedSecret(kind string) memory.Secret {
	secret := policytest.Secret("DEEL_TOKEN", ada, policy.TierHuman, "deel-v1")
	if kind != "" {
		secret = policytest.Proxied(secret, kind)
	}
	return secret
}

func TestTheApprovalPagePrintsTheKindOfASecretWithNoProfile(t *testing.T) {
	r := newRig(t)
	local := r.machine.Secrets.(*memory.Store)
	local.Put(proxiedSecret("deel"))
	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, policytest.KindsFileOf(proxiedKinds))
	enrollmentID, key := r.benSession(t, "ben-box")
	for _, c := range []struct {
		kind string
		rows []string
	}{
		{"deel", []string{"Behind the proxy DEEL_TOKEN", "Kind deel", "Proxy hosts api.deel.example", "Allowed requests GET /v1/payroll/, POST /v1/payroll/exports"}},
		{"open", []string{"Kind open", "Proxy hosts api.open.example, uploads.open.example", "Allowed requests any method on any path of these hosts"}},
		{"sealed", []string{"Kind sealed", "Proxy hosts api.sealed.example", "Allowed requests none: the kind allows no request"}},
	} {
		t.Run(c.kind, func(t *testing.T) {
			r.retag(t, proxiedSecret(c.kind))
			served := r.machine.Policy.Get().Secrets["DEEL_TOKEN"]
			if served.Proxy != c.kind || served.Profile != nil || served.ProfileDigest == "" {
				t.Fatalf("DEEL_TOKEN is served behind %q with profile %v and fingerprint %q; want behind %s by its tag alone, with a fingerprint", served.Proxy, served.Profile, served.ProfileDigest, c.kind)
			}
			p := r.request(t, enrollmentID, key, "export the payroll", nil, "", "DEEL_TOKEN")
			defer func() {
				if err := r.machine.Cancel(t.Context(), p.requestID, enrollmentID, nil); err != nil {
					t.Errorf("close this row's request: %v", err)
				}
			}()

			b := r.browser(t)
			b.SignIn(t, p.recordID, person(ada))
			body := b.Page(t, p.recordID).Body
			block := pageText(t, recordBlock(t, body, p.recordID))
			for _, row := range c.rows {
				if !strings.Contains(block, row) {
					t.Errorf("the record's block does not print %q:\n%s", row, block)
				}
			}
			for _, absent := range []string{"Profile DEEL_TOKEN", "Source"} {
				if strings.Contains(block, absent) {
					t.Errorf("the block of a secret with no profile prints %q:\n%s", absent, block)
				}
			}
			form := decisionForm(t, body, p.recordID)
			if form == nil {
				t.Fatalf("the page for %s offers no decision", p.recordID)
			}
			if want := p.recordID + "=" + shownScope(t, r.machine, p.recordID); len(form["scope_digest"]) != 1 || form["scope_digest"][0] != want {
				t.Fatalf("the decision form carries scope digests %q; want [%q]", form["scope_digest"], want)
			}
		})
	}
}

func TestAnApprovalIsBoundToTheKindOfASecretWithNoProfile(t *testing.T) {
	r := newRig(t)
	local := r.machine.Secrets.(*memory.Store)
	local.Put(proxiedSecret("deel"))
	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, policytest.KindsFileOf(proxiedKinds))
	for i, c := range []struct {
		name, printed, live string
		moved               bool
	}{
		{"the control: no retag", "deel", "deel", false},
		{"the proxy tag names another kind", "deel", "open", true},
		{"the proxy tag is taken off", "deel", "", true},
		{"a proxy tag is put on", "", "deel", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r.retag(t, proxiedSecret(c.printed))
			enrollmentID, key := r.benSession(t, "ben-box-"+strconv.Itoa(i))
			p := r.request(t, enrollmentID, key, "export the payroll", nil, "", "DEEL_TOKEN")

			b := r.browser(t)
			b.SignIn(t, p.recordID, person(ada))
			form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
			if form == nil {
				t.Fatalf("the page for %s offers no decision", p.recordID)
			}
			if c.printed != c.live {
				local.Put(proxiedSecret(c.live))
				if err := r.machine.Policy.Refresh(t.Context()); err != nil {
					t.Fatalf("policy refresh: %v", err)
				}
				if got := r.machine.Policy.Get().Secrets["DEEL_TOKEN"].Proxy; got != c.live {
					t.Fatalf("after the retag DEEL_TOKEN is served behind %q; want %q", got, c.live)
				}
			}
			res := b.FromPage(t, "/approve", decision(form, "approve"))
			if !c.moved {
				if res.Status != http.StatusSeeOther || r.grants(t, p.recordID) != 1 {
					t.Fatalf("an approval from the page with no retag since = %d with %d grants; want 303 and one grant:\n%s", res.Status, r.grants(t, p.recordID), res.Body)
				}
				return
			}
			if res.Status != http.StatusSeeOther || !strings.Contains(res.Header.Get("Location"), p.recordID+":SCOPE_CHANGED") {
				t.Fatalf("approval before the retag = %d to %q; want 303 SCOPE_CHANGED", res.Status, res.Header.Get("Location"))
			}
			r.requirePending(t, p.recordID)

			b.Decide(t, p.recordID, true)
			if grants := r.grants(t, p.recordID); grants != 1 {
				t.Fatalf("the approval from the page opened again made %d grants; want one", grants)
			}
		})
	}
}
