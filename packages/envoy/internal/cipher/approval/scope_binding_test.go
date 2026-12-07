package approval_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/logtest"
)

const scopeKinds = `[{"name":"example","hosts":["api.example.com"],"headers":["authorization"],"ways":["swap"]},{"name":"other","hosts":["other.example.com"],"ways":["swap"]}]`

func shownScope(t *testing.T, m *requests.Machine, id string) string {
	t.Helper()
	_, digest, err := m.RecordScope(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func scopeRig(t *testing.T) *rig {
	t.Helper()
	google := policytest.TypeSecret("GOOGLE_TOKEN", ben, policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	google.Tags[policy.TagRequesters] = ben
	google.Tags[policy.TagScopes] = "cloud-platform.read-only"
	session := policytest.Secret("SESSION_TOKEN", ada, policy.TierHuman, "value")
	session.Tags[policy.TagDefaultGrant] = "session"
	return newRig(t, func(s *rigSetup) {
		s.secrets = []memory.Secret{google, session, policytest.Proxied(policytest.Secret("TOKEN", ada, policy.TierHuman, "value"), "example")}
		s.profiles = policytest.KindsFileOf(scopeKinds, `{"name":"READ_TOKEN","source":"TEST_SECRET","proxy":"example","maxGrant":"1h"}`)
	})
}

func changeScope(t *testing.T, r *rig, what string) {
	t.Helper()
	local := r.machine.Secrets.(*memory.Store)
	file := policytest.KindsFileOf(scopeKinds, `{"name":"READ_TOKEN","source":"TEST_SECRET","proxy":"example","maxGrant":"1h"}`)
	switch what {
	case "profile":
		file = strings.Replace(file, `"maxGrant":"1h"`, `"maxGrant":"2h"`, 1)
	case "kind":
		file = strings.Replace(file, `"ways":["swap"]`, `"ways":["swap","mint"]`, 1)
	case "hosts":
		file = strings.Replace(file, `"api.example.com"`, `"api.example.com","files.example.com"`, 1)
	case "headers":
		file = strings.Replace(file, `"authorization"`, `"x-api-key"`, 1)
	case "other":
		file = strings.Replace(file, `"other.example.com"`, `"new.other.example.com"`, 1)
	case "lifetime":
		r.retag(t, policytest.Secret("SESSION_TOKEN", ada, policy.TierHuman, "value"))
		return
	case "scopes":
		secret, ok := local.Get(policytest.ID("GOOGLE_TOKEN"))
		if !ok {
			t.Fatal("missing google fixture")
		}
		secret.Tags[policy.TagScopes] = "cloud-platform"
		r.retag(t, secret)
		return
	}
	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, file)
}

func requireScopeRefused(t *testing.T, r *rig, p pending, status int, to string) {
	t.Helper()
	if want := "refused=" + p.recordID + ":SCOPE_CHANGED"; status != http.StatusSeeOther || !strings.Contains(to, want) {
		t.Fatalf("stale decision = %d to %q, state=%s events=%d grants=%d; want 303 %s", status, to, r.state(t, p.recordID), r.terminalEvents(t, p.recordID), r.grants(t, p.recordID), want)
	}
	r.requirePending(t, p.recordID)
	if events := r.terminalEvents(t, p.recordID); events != 0 {
		t.Fatalf("refused request has %d terminal events", events)
	}
	if audits := r.count(t, `select count(*) from audit where request_id=$1`, p.requestID); audits != 1 {
		t.Fatalf("refused request has %d audit rows; want only its creation row", audits)
	}
}

func TestADecisionOfAScopeThatChangedAfterThePageIsRefused(t *testing.T) {
	for _, row := range []struct{ name, secret, change, decision string }{
		{"approve_profile_changed", "READ_TOKEN", "profile", "approve"},
		{"approve_lifetime_changed", "SESSION_TOKEN", "lifetime", "approve"},
		{"approve_kind_changed", "TOKEN", "kind", "approve"},
		{"approve_kind_hosts_gained", "TOKEN", "hosts", "approve"},
		{"approve_kind_headers_changed", "TOKEN", "headers", "approve"},
		{"approve_scopes_tag_changed", "GOOGLE_TOKEN", "scopes", "approve"},
		{"deny_profile_changed", "READ_TOKEN", "profile", "deny"},
		{"deny_lifetime_changed", "SESSION_TOKEN", "lifetime", "deny"},
		{"other_kind_changed", "TOKEN", "other", "approve"},
		{"valid_approve", "TOKEN", "", "approve"},
		{"valid_deny", "TOKEN", "", "deny"},
		{"same_scope_other_pod", "TOKEN", "replica", "approve"},
		{"expired_form", "TOKEN", "expired", "approve"},
		{"decided_by_other", "SHARED_SECRET", "decided", "approve"},
		{"session_ended", "TOKEN", "ended", "approve"},
		{"judge_holds", "TOKEN", "held", "approve"},
		{"reopen_after_change", "SESSION_TOKEN", "reopen", "approve"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := scopeRig(t)
			enr, key := r.benSession(t, "ben-box")
			var lifetime *int
			if row.secret != "SESSION_TOKEN" {
				lifetime = new(600)
			}
			p := r.request(t, enr, key, "review this scope", lifetime, "", row.secret)
			login := ada
			if row.secret == "GOOGLE_TOKEN" {
				login = ben
			}
			b := r.browser(t)
			b.SignIn(t, p.recordID, person(login))
			page := b.Page(t, p.recordID)
			form := decisionForm(t, page.Body, p.recordID)
			if row.secret == "GOOGLE_TOKEN" && !strings.Contains(pageText(t, page.Body), "https://www.googleapis.com/auth/cloud-platform.read-only") {
				t.Fatal("the page omitted the unproxied secret's OAuth scopes")
			}
			if row.secret == "TOKEN" && !strings.Contains(pageText(t, page.Body), "Proxy headers authorization") {
				t.Fatal("the page omitted the kind's effective headers")
			}
			switch row.change {
			case "replica":
				replica := &requests.Machine{Store: r.st, Policy: policytest.BoundProfiled(t, r.machine.Secrets.(*memory.Store), r.st, policytest.KindsFileOf(scopeKinds, `{"name":"READ_TOKEN","source":"TEST_SECRET","proxy":"example","maxGrant":"1h"}`)), Audience: r.machine.Audience, Skew: r.machine.Skew}
				page, err := approval.ReplicaWithMachine(r.page, replica)
				if err != nil {
					t.Fatal(err)
				}
				post := httptest.NewRequest(http.MethodPost, r.url+"/approve", strings.NewReader(decision(form, "approve").Encode()))
				post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				post.Header.Set("Origin", r.url)
				post.AddCookie(&http.Cookie{Name: "__Host-broker-session", Value: b.Cookie(t, "__Host-broker-session")})
				answer := httptest.NewRecorder()
				session, ok := page.Authenticate(answer, post)
				if !ok {
					t.Fatal("second pod rejected the page's session")
				}
				page.ServeDecide(answer, post, session)
				if answer.Code != http.StatusSeeOther || strings.Contains(answer.Header().Get("Location"), "refused=") || r.grants(t, p.recordID) != 1 {
					t.Fatalf("second pod = %d %q; grants=%d", answer.Code, answer.Header().Get("Location"), r.grants(t, p.recordID))
				}
				return
			case "expired":
				secret, _ := base64.RawURLEncoding.DecodeString(b.Cookie(t, "__Host-broker-session"))
				expires := time.Now().Add(-time.Second).Unix()
				form.Set("expires", strconv.FormatInt(expires, 10))
				form.Set("token", approval.PageToken(secret, expires, form["printed"], form["scope_digest"]))
			case "decided":
				other := r.browser(t)
				other.SignIn(t, p.recordID, person(carol))
				other.Decide(t, p.recordID, false)
			case "ended":
				b.FromPage(t, "/signin/logout", url.Values{"next": {"/approve/" + p.recordID}})
			case "held":
				if _, err := r.st.Pool.Exec(t.Context(), `update requests set judge_until=now()+interval '1 minute' where id=$1`, p.requestID); err != nil {
					t.Fatal(err)
				}
			case "reopen":
				changeScope(t, r, "lifetime")
				res := b.FromPage(t, "/approve", decision(form, row.decision))
				requireScopeRefused(t, r, p, res.Status, res.Header.Get("Location"))
				form = decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
			case "":
			default:
				changeScope(t, r, row.change)
			}
			res := b.FromPage(t, "/approve", decision(form, row.decision))
			to := res.Header.Get("Location")
			switch row.change {
			case "expired":
				if res.Status != http.StatusForbidden || !strings.Contains(res.Body, "Page expired") {
					t.Fatalf("expired form = %d %s", res.Status, res.Body)
				}
				r.requirePending(t, p.recordID)
			case "ended":
				if res.Status != http.StatusOK || !strings.Contains(res.Body, "sign-in to the secrets broker has ended") {
					t.Fatalf("ended session = %d %s", res.Status, res.Body)
				}
				r.requirePending(t, p.recordID)
			case "held":
				if res.Status != http.StatusSeeOther || r.terminalEvents(t, p.recordID) != 0 {
					t.Fatalf("held request = %d, events %d", res.Status, r.terminalEvents(t, p.recordID))
				}
				r.requirePending(t, p.recordID)
			case "decided":
				if res.Status != http.StatusSeeOther || strings.Contains(to, "SCOPE_CHANGED") || !strings.Contains(pageText(t, b.Get(t, to).Body), "already decided") {
					t.Fatalf("second decider = %d %q", res.Status, to)
				}
			case "other", "", "reopen", "replica":
				if res.Status != http.StatusSeeOther || strings.Contains(to, "refused=") || r.terminalEvents(t, p.recordID) != 1 {
					t.Fatalf("valid decision = %d %q, events %d", res.Status, to, r.terminalEvents(t, p.recordID))
				}
			default:
				requireScopeRefused(t, r, p, res.Status, to)
				if text := pageText(t, b.Get(t, to).Body); !strings.Contains(text, "changed after the page was made") || !strings.Contains(text, "Open the request again") {
					t.Fatalf("refusal page says: %s", text)
				}
			}
		})
	}
}

func TestAFormThatDoesNotMatchThePageMACDecidesNothing(t *testing.T) {
	for _, name := range []string{"edited_digest", "page_before_deploy"} {
		t.Run(name, func(t *testing.T) {
			r := scopeRig(t)
			enr, key := r.benSession(t, "ben-box")
			p := r.request(t, enr, key, "deploy", new(600), "", "TOKEN")
			b := r.browser(t)
			b.SignIn(t, p.recordID, person(ada))
			form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
			if name == "edited_digest" {
				form.Set("scope_digest", p.recordID+"="+strings.Repeat("0", 64))
			} else {
				secret, _ := base64.RawURLEncoding.DecodeString(b.Cookie(t, "__Host-broker-session"))
				mac := hmac.New(sha256.New, secret)
				mac.Write([]byte("approve-page\n" + form.Get("expires") + "\n" + strings.Join(slices.Sorted(slices.Values(form["printed"])), "\n")))
				form.Set("token", hex.EncodeToString(mac.Sum(nil)))
				form.Del("scope_digest")
			}
			res := b.FromPage(t, "/approve", decision(form, "approve"))
			if res.Status != http.StatusForbidden || !strings.Contains(res.Body, "form does not match the page") {
				t.Fatalf("edited or old form = %d, state=%s, want 403 PAGE_TOKEN_INVALID: %s", res.Status, r.state(t, p.recordID), res.Body)
			}
			r.requirePending(t, p.recordID)
			if r.terminalEvents(t, p.recordID) != 0 {
				t.Fatal("invalid form wrote an event")
			}
			if audits := r.count(t, `select count(*) from audit where request_id=$1`, p.requestID); audits != 1 {
				t.Fatalf("invalid form left %d audit rows; want only its creation row", audits)
			}
		})
	}
}

func TestAMixedFormCommitsTheRecordsWhoseScopeHeld(t *testing.T) {
	r := scopeRig(t)
	enr, key := r.benSession(t, "ben-box")
	a := r.request(t, enr, key, "first", new(600), "", "READ_TOKEN")
	breq := r.request(t, enr, key, "second", new(600), "", "TOKEN")
	b := r.browser(t)
	b.SignIn(t, a.recordID, person(ada))
	form, _ := approveAll(t, b.Page(t, a.recordID).Body)
	changeScope(t, r, "profile")
	res := b.FromPage(t, "/approve", decision(form, "approve"))
	to := res.Header.Get("Location")
	requireScopeRefused(t, r, a, res.Status, to)
	if !strings.Contains(to, breq.recordID) || r.grants(t, breq.recordID) != 1 {
		t.Fatalf("mixed answer %q did not commit and name the unchanged record", to)
	}
}

func TestASecondPostOfOneFormDecidesNothingMore(t *testing.T) {
	r := scopeRig(t)
	enr, key := r.benSession(t, "ben-box")
	p := r.request(t, enr, key, "deploy", new(600), "", "TOKEN")
	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	first := b.FromPage(t, "/approve", decision(form, "approve"))
	if first.Status != http.StatusSeeOther {
		t.Fatal(first.Status)
	}
	changeScope(t, r, "hosts")
	second := b.FromPage(t, "/approve", decision(form, "approve"))
	if second.Status != http.StatusSeeOther || strings.Contains(second.Header.Get("Location"), "SCOPE_CHANGED") {
		t.Fatalf("replay = %d %q, want already decided", second.Status, second.Header.Get("Location"))
	}
	if text := pageText(t, b.Get(t, second.Header.Get("Location")).Body); !strings.Contains(text, "already decided") {
		t.Fatalf("replay answer does not say already decided: %s", text)
	}
	if r.terminalEvents(t, p.recordID) != 1 || r.grants(t, p.recordID) != 1 {
		t.Fatal("replay wrote a second decision")
	}
	if r.count(t, `select count(*) from audit where request_id=$1 and kind='request.granted'`, p.requestID) != 1 {
		t.Fatal("replay wrote another audit")
	}
}

func TestTheDecisionRowNamesTheShownScopeDigest(t *testing.T) {
	for _, word := range []string{"approve", "deny"} {
		t.Run(word, func(t *testing.T) {
			r := scopeRig(t)
			enr, key := r.benSession(t, "ben-box")
			p := r.request(t, enr, key, "deploy", new(600), "", "TOKEN")
			b := r.browser(t)
			b.SignIn(t, p.recordID, person(ada))
			form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
			capture := &logtest.Recorder{}
			r.machine.Log = slog.New(capture)
			want := strings.TrimPrefix(form.Get("scope_digest"), p.recordID+"=")
			res := b.FromPage(t, "/approve", decision(form, word))
			if res.Status != http.StatusSeeOther {
				t.Fatal(res.Status)
			}
			var got string
			if err := r.st.Pool.QueryRow(t.Context(), `select detail->>'scope_digest' from audit where request_id=$1 and kind in ('request.granted','request.denied')`, p.requestID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if len(want) != 64 || got != want {
				t.Fatalf("decision digest %q, shown %q", got, want)
			}
			logged := 0
			for _, line := range capture.Records() {
				fields := logFields(line)
				if fields["request_id"] != p.requestID {
					continue
				}
				raw, ok := fields["raw"].(string)
				if !ok {
					continue
				}
				var detail map[string]any
				if err := json.Unmarshal([]byte(raw), &detail); err != nil {
					t.Fatal(err)
				}
				if detail["scope_digest"] != want {
					t.Errorf("grant-log scope digest=%v, want %s", detail["scope_digest"], want)
				}
				logged++
			}
			if logged != 1 {
				t.Fatalf("got %d decision grant-log lines, want one", logged)
			}
		})
	}
}

func TestThePagePrintsTheEffectiveLifetimeThatItsDigestCovers(t *testing.T) {
	r := scopeRig(t)
	enr, key := r.benSession(t, "ben-box")
	p := r.request(t, enr, key, "deploy", nil, "", "SESSION_TOKEN")
	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	before := b.Page(t, p.recordID)
	if !strings.Contains(pageText(t, before.Body), "until the session ends") {
		t.Fatal("initial page does not print session lifetime")
	}
	changeScope(t, r, "lifetime")
	after := b.Page(t, p.recordID)
	if !strings.Contains(pageText(t, after.Body), "Lasts once approved for 15m0s") {
		t.Fatalf("reopened page does not print effective fifteen minutes: %s", pageText(t, after.Body))
	}
	old := decisionForm(t, before.Body, p.recordID)
	form := decisionForm(t, after.Body, p.recordID)
	if form.Get("scope_digest") == "" || form.Get("scope_digest") == old.Get("scope_digest") {
		t.Fatal("changed effective lifetime kept its shown digest")
	}
	b.FromPage(t, "/approve", decision(form, "approve"))
	var seconds int
	if err := r.st.Pool.QueryRow(t.Context(), `select lifetime_seconds from requests where id=$1`, p.requestID).Scan(&seconds); err != nil || seconds != 900 {
		t.Fatalf("approved lifetime %d, %v", seconds, err)
	}
}
