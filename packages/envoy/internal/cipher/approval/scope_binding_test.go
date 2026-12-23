package approval_test

import (
	"context"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/logtest"
)

const scopeKinds = `[{"name":"example","hosts":["api.example.com"],"headers":["authorization"],"ways":["swap"]},{"name":"other","hosts":["other.example.com"],"ways":["swap"]}]`

// readTokenProfile is the one profile of scopeRig's profiles file: READ_TOKEN, a profile of
// TEST_SECRET behind the example kind, granted for at most an hour.
const readTokenProfile = `{"name":"READ_TOKEN","source":"TEST_SECRET","proxy":"example","maxGrant":"1h"}`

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
	session.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	return newRig(t, func(s *rigSetup) {
		s.secrets = []memory.Secret{google, session, policytest.Proxied(policytest.Secret("TOKEN", ada, policy.TierHuman, "value"), "example")}
		s.profiles = policytest.KindsFileOf(scopeKinds, readTokenProfile)
	})
}

func changeScope(t *testing.T, r *rig, what string) {
	t.Helper()
	local := r.machine.Secrets.(*memory.Store)
	file := policytest.KindsFileOf(scopeKinds, readTokenProfile)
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
	var shared *rig
	var remainingLogins int
	launcherBurst := min(api.DefaultLauncherLimits.PerAddress.Burst, api.DefaultLauncherLimits.PerLogin.Burst)
	for i, row := range []struct{ name, secret, change, decision string }{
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
			var r *rig
			if row.change == "replica" {
				r = scopeRig(t)
			} else {
				if remainingLogins == 0 {
					shared = scopeRig(t)
					remainingLogins = launcherBurst
				}
				r = shared
				remainingLogins--
			}
			local := r.machine.Secrets.(*memory.Store)
			switch row.change {
			case "profile", "kind", "hosts", "headers", "other":
				defer func() {
					r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, policytest.KindsFileOf(scopeKinds, readTokenProfile))
				}()
			case "lifetime", "scopes", "reopen":
				original, ok := local.Get(policytest.ID(row.secret))
				if !ok {
					t.Fatalf("missing fixture secret %s", row.secret)
				}
				defer r.retag(t, original)
			}
			enr, key := r.benSession(t, "ben-box-"+strconv.Itoa(i))
			var lifetime *int
			if row.secret != "SESSION_TOKEN" {
				lifetime = new(600)
			}
			p := r.request(t, enr, key, "review this scope", lifetime, "", row.secret)
			defer func() {
				if r.state(t, p.recordID) == "pending" {
					if err := r.machine.Cancel(t.Context(), p.requestID, enr, nil); err != nil {
						t.Errorf("close this row's request: %v", err)
					}
				}
			}()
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
				replica := &requests.Machine{Store: r.st, Policy: policytest.BoundProfiled(t, r.machine.Secrets.(*memory.Store), r.st, policytest.KindsFileOf(scopeKinds, readTokenProfile)), Audience: r.machine.Audience, Skew: r.machine.Skew}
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
			case "other", "", "reopen":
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// staleRig is scopeRig whose request machine, the page's broker process, decides under a policy of
// its own, which reads the store through view, a policytest.StaleStore that counts each listing and
// can run a hook during one, with a chain verifier on that policy. ahead is the policy the rig's
// process held, which goes on as another replica's over the same database and store: its loads
// commit each change a row makes to the store (moveHead). Both start at the head.
func staleRig(t *testing.T) (r *rig, view *policytest.StaleStore, ahead *policy.Current) {
	t.Helper()
	r = scopeRig(t)
	view = &policytest.StaleStore{Store: r.machine.Secrets.(*memory.Store)}
	loader := policytest.Loader(view)
	loader.Profiles = policytest.Profiles(t, policytest.KindsFileOf(scopeKinds, readTokenProfile))
	ahead = r.machine.Policy
	r.machine.Policy = policytest.Bound(t, loader, r.st, nil)
	r.machine.Chain = requests.NewChainVerifier(r.st, r.machine.Audience, r.machine.Skew, r.machine.Policy)
	if r.machine.Policy.Get().Head.Revision != ahead.Get().Head.Revision {
		t.Fatalf("the replicas start at revisions %d and %d; want one head", r.machine.Policy.Get().Head.Revision, ahead.Get().Head.Revision)
	}
	return r, view, ahead
}

// moveHead puts changed into the rig's store and runs ahead's load (policytest.CommitThrough),
// which commits the revision it makes and so moves the head past the one the page's process
// publishes, and answers that head. It fails nothing itself, for a hook that runs on the page's
// own goroutine.
func moveHead(ctx context.Context, r *rig, ahead *policy.Current, changed memory.Secret) (policyrev.Head, error) {
	return policytest.CommitThrough(ctx, r.st, ahead, func() { r.machine.Secrets.(*memory.Store).Put(changed) })
}

// guided is THIRD_SECRET, which no row asks for, with guidance as its guidance tag: a change of the
// store that moves the head and no record's scope.
func guided(guidance string) memory.Secret {
	s := policytest.Secret("THIRD_SECRET", ada, policy.TierHuman, "third-v1")
	s.Tags[policy.TagGuidance] = guidance
	return s
}

// stalingDispatch is a Dispatch that calls every person a full member, and that runs during once,
// at the second time it is asked about person: Machine.ApplyPageDecision asks it about the
// requesting session's person before each record's fenced transaction (restrictedOperator), so
// during runs after the form's first record committed and before its second is fenced.
type stalingDispatch struct {
	person string
	asked  atomic.Int32
	during func(ctx context.Context)
}

func (d *stalingDispatch) Access(context.Context, string, string) (projectaccess.Answer, error) {
	return projectaccess.Answer{}, projectaccess.ErrProjectNotFound
}

func (d *stalingDispatch) MemberKind(ctx context.Context, person string) (string, error) {
	if person == d.person && d.asked.Add(1) == 2 {
		d.during(ctx)
	}
	return projectaccess.MemberFull, nil
}

func (d *stalingDispatch) States(_ context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	answers := make(map[string]projectaccess.Answer, len(projects))
	for _, project := range projects {
		answers[project] = projectaccess.Answer{Project: project, Missing: true, AskedAt: time.Now()}
	}
	return answers, nil
}

// TestAPageDecisionUnderAMovedRevision: the page was made under the revision the page's broker
// process publishes, and another replica's load then commits a new revision, so the process is
// behind the head when the form is posted.
//
// revision_changed_same_scope: the new revision changes THIRD_SECRET alone. The approval of
// TOKEN finds the head ahead in its fenced transaction, takes one catch-up load and decides under
// the new revision: it commits, records that revision, and the answer names no refusal.
//
// revision_changed_new_scope: the new revision takes default-grant=session off SESSION_TOKEN, so
// its grant would last fifteen minutes rather than the session the page showed. The approval takes
// one catch-up load and then finds the digest the page signed is not the new revision's: SCOPE_CHANGED,
// 303 naming the record, which stays pending.
//
// stale_policy_after_one_commit: a form approves TOKEN and SECOND_SECRET. The first record commits
// at the head; before the second is fenced, the other replica commits a revision, and once more
// during the process's one catch-up listing, so the process is still behind after it. The form
// stops there: 503 POLICY_STALE, naming the record it committed and the record it did not decide,
// which stays pending.
// If this test fails because it is brittle, delete it.
func TestAPageDecisionUnderAMovedRevision(t *testing.T) {
	for _, row := range []string{"revision_changed_same_scope", "revision_changed_new_scope", "stale_policy_after_one_commit"} {
		t.Run(row, func(t *testing.T) {
			r, view, ahead := staleRig(t)
			enr, key := r.benSession(t, "ben-box")
			b := r.browser(t)
			switch row {
			case "revision_changed_same_scope", "revision_changed_new_scope":
				name, lifetime, changed := "TOKEN", new(600), guided("read the ledger")
				if row == "revision_changed_new_scope" {
					name, lifetime, changed = "SESSION_TOKEN", nil, policytest.Secret("SESSION_TOKEN", ada, policy.TierHuman, "value")
				}
				p := r.request(t, enr, key, "review this scope", lifetime, "", name)
				b.SignIn(t, p.recordID, person(ada))
				form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
				head, err := moveHead(t.Context(), r, ahead, changed)
				if err != nil {
					t.Fatalf("move the head: %v", err)
				}
				if r.machine.Policy.Get().Head.Revision == head.Revision {
					t.Fatalf("the page's process already publishes revision %d; want it behind", head.Revision)
				}
				lists := view.ListCount.Load()
				res := b.FromPage(t, "/approve", decision(form, "approve"))
				to := res.Header.Get("Location")
				if row == "revision_changed_new_scope" {
					requireScopeRefused(t, r, p, res.Status, to)
				} else {
					if res.Status != http.StatusSeeOther || strings.Contains(to, "refused=") || r.terminalEvents(t, p.recordID) != 1 || r.grants(t, p.recordID) != 1 {
						t.Fatalf("the approval after the revision moved = %d %q, events %d, grants %d; want it committed under the new revision", res.Status, to, r.terminalEvents(t, p.recordID), r.grants(t, p.recordID))
					}
					var revision int64
					if err := r.st.Pool.QueryRow(t.Context(), `select policy_revision from requests where id=$1`, p.requestID).Scan(&revision); err != nil || revision != head.Revision {
						t.Fatalf("the approved request records policy revision %d, %v; want the new head's %d", revision, err, head.Revision)
					}
				}
				if got := view.ListCount.Load() - lists; got != 1 {
					t.Fatalf("the decision listed the store %d times; want exactly one catch-up load", got)
				}
				if got := r.machine.Policy.Get().Head.Revision; got != head.Revision {
					t.Fatalf("the page's process publishes revision %d after its catch-up; want the head's %d", got, head.Revision)
				}
			case "stale_policy_after_one_commit":
				first := r.request(t, enr, key, "first", new(600), "", "TOKEN")
				second := r.request(t, enr, key, "second", new(600), "", "SECOND_SECRET")
				b.SignIn(t, first.recordID, person(ada))
				form, _ := approveAll(t, b.Page(t, first.recordID).Body)
				if form == nil {
					t.Fatal("the page offers no form approving both records")
				}
				moved := make(chan error, 2)
				r.machine.Projects = &stalingDispatch{person: ben, during: func(ctx context.Context) {
					_, err := moveHead(ctx, r, ahead, guided("moved after the first record"))
					moved <- err
					view.FirstList = func() {
						_, err := moveHead(ctx, r, ahead, guided("moved during the catch-up"))
						moved <- err
					}
				}}
				lists := view.ListCount.Load()
				res := b.FromPage(t, "/approve", decision(form, "approve"))
				for range 2 {
					select {
					case err := <-moved:
						if err != nil {
							t.Fatalf("the other replica's commit: %v", err)
						}
					default:
						t.Fatalf("the form answered %d without both of the other replica's commits", res.Status)
					}
				}
				decided, undecided := first, second
				if r.state(t, first.recordID) == "pending" {
					decided, undecided = second, first
				}
				if r.state(t, decided.recordID) != "approved" || r.grants(t, decided.recordID) != 1 {
					t.Fatalf("record %s is %s with %d grants; want the form's first record committed", decided.recordID, r.state(t, decided.recordID), r.grants(t, decided.recordID))
				}
				r.requirePending(t, undecided.recordID)
				if events := r.terminalEvents(t, undecided.recordID); events != 0 {
					t.Fatalf("the record the form did not decide has %d terminal events", events)
				}
				text := pageText(t, res.Body)
				if res.Status != http.StatusServiceUnavailable || !strings.Contains(text, "Decided: "+decided.recordID+".") || !strings.Contains(text, "Not decided: "+undecided.recordID+".") {
					t.Fatalf("the form stopped by a stale policy = %d: %s; want 503 POLICY_STALE naming %s decided and %s not decided", res.Status, text, decided.recordID, undecided.recordID)
				}
				if got := view.ListCount.Load() - lists; got != 1 {
					t.Fatalf("the form listed the store %d times; want the second record's one catch-up load", got)
				}
			}
		})
	}
}
