package approval_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

func nativePageRig(t *testing.T, secondOwner string) *rig {
	t.Helper()
	r := newRig(t)
	r.retag(t,
		policytest.Judged(policytest.Secret("TEST_SECRET", ada, policy.TierJudge, "test-v1"), 900, "ordinary work"),
		policytest.Judged(policytest.Secret("SECOND_SECRET", secondOwner, policy.TierJudge, "second-v1"), 900, "ordinary work"))
	r.machine.Judge = func(requests.PendingRequest) {}
	return r
}

func pageGrantKey(t *testing.T, r *rig, id, name string) {
	t.Helper()
	_, shown, err := r.machine.KeyScope(t.Context(), id, name)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := r.machine.ClaimJudgeKey(t.Context(), id, name, shown)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := r.machine.ApplyJudgeKeyResult(t.Context(), claim, requests.JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant", Reason: "ordinary work"}); err != nil || d.AdmissionError != nil || d.FinalizeError != nil {
		t.Fatalf("judge key = %+v,%v", d, err)
	}
}

func TestTheNativeBrokerPageShowsOnlyTheOwnersKeys(t *testing.T) {
	for _, unresolved := range []string{"TEST_SECRET", "SECOND_SECRET"} {
		t.Run(unresolved, func(t *testing.T) {
			r := nativePageRig(t, carol)
			enr, key := r.benSession(t, "ben-box")
			p := r.request(t, enr, key, "ordinary work", new(600), "", "TEST_SECRET", "SECOND_SECRET")
			completed := "TEST_SECRET"
			if unresolved == completed {
				completed = "SECOND_SECRET"
			}
			pageGrantKey(t, r, p.recordID, completed)
			if _, err := r.machine.HandOverJudgeKeys(t.Context(), p.recordID, nil, "model did not answer", false); err != nil {
				t.Fatal(err)
			}
			for _, owner := range []struct{ login, own, hidden string }{{ada, "TEST_SECRET", "SECOND_SECRET"}, {carol, "SECOND_SECRET", "TEST_SECRET"}} {
				b := r.browser(t)
				b.SignIn(t, p.recordID, person(owner.login))
				body := b.Page(t, p.recordID).Body
				if !strings.Contains(body, owner.own) || strings.Contains(body, owner.hidden) || strings.Contains(body, base64.RawURLEncoding.EncodeToString([]byte(owner.hidden))) {
					t.Fatalf("%s's page did not contain only its admitted names, including hidden fields:\n%s", owner.login, body)
				}
				form := decisionForm(t, body, p.recordID)
				if (form != nil) != (owner.own == unresolved) {
					t.Fatalf("%s's decision form = %v", owner.login, form)
				}
				if owner.own == completed && !strings.Contains(body, "judge:"+judgeModel) {
					t.Fatal("the completed key lost its judge actor")
				}
				if form != nil {
					for _, field := range form["key_scope"] {
						if !strings.Contains(field, "="+base64.RawURLEncoding.EncodeToString([]byte(owner.own))) {
							t.Fatalf("the page signed a companion: %s", field)
						}
					}
					b.Decide(t, p.recordID, true)
				}
			}
			if r.grants(t, p.recordID) != 1 || r.terminalEvents(t, p.recordID) != 1 {
				t.Fatal("the owner's decision did not produce exactly one aggregate grant")
			}
		})
	}
}

func TestTheNativePageBindsOnlyItsPrintedKeyActions(t *testing.T) {
	r := nativePageRig(t, ada)
	enr, key := r.benSession(t, "ben-box")
	p := r.request(t, enr, key, "ordinary work", new(600), "", "TEST_SECRET", "SECOND_SECRET")
	if _, err := r.machine.HandOverJudgeKeys(t.Context(), p.recordID, []string{"TEST_SECRET"}, "first handover", false); err != nil {
		t.Fatal(err)
	}
	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	old := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	if old == nil || len(old["key_scope"]) != 1 {
		t.Fatalf("the first page's native targets = %v", old)
	}
	if _, err := r.machine.HandOverJudgeKeys(t.Context(), p.recordID, []string{"SECOND_SECRET"}, "later handover", false); err != nil {
		t.Fatal(err)
	}
	current := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	if len(current["key_scope"]) != 2 {
		t.Fatalf("the new page did not gain its second admitted key: %v", current)
	}
	for _, change := range []string{"add-later-key", "remove-key", "digest", "action"} {
		t.Run(change, func(t *testing.T) {
			form := decision(old, "approve")
			switch change {
			case "add-later-key":
				form["key_scope"] = slices.Clone(current["key_scope"])
			case "remove-key":
				form.Del("key_scope")
			case "digest":
				parts := strings.Split(form["key_scope"][0], "=")
				parts[2] = strings.Repeat("0", 64)
				form.Set("key_scope", strings.Join(parts, "="))
			case "action":
				form.Set("key_scope", strings.TrimSuffix(form["key_scope"][0], "approve,deny")+"approve")
			}
			res := b.FromPage(t, "/approve", form)
			if res.Status != http.StatusForbidden || !strings.Contains(res.Body, "form does not match the page") {
				t.Fatalf("tampered native form = %d %s", res.Status, res.Body)
			}
		})
	}
	res := b.FromPage(t, "/approve", decision(old, "approve"))
	if res.Status != http.StatusSeeOther || strings.Contains(res.Header.Get("Location"), "refused=") {
		t.Fatalf("old admitted subset = %d %s", res.Status, res.Body)
	}
	s, err := r.machine.ReadKeyRequest(t.Context(), p.recordID)
	if err != nil || s.State != "pending" || r.grants(t, p.recordID) != 0 {
		t.Fatalf("partial old-form decision = %+v,%v", s, err)
	}
	for _, k := range s.Keys {
		want := "pending"
		if k.Name == "TEST_SECRET" {
			want = "granted"
		}
		if k.Result != want {
			t.Fatalf("the old page expanded its target set: %+v", s.Keys)
		}
	}
	b.Decide(t, p.recordID, true)
	if r.grants(t, p.recordID) != 1 || r.terminalEvents(t, p.recordID) != 1 {
		t.Fatal("the fresh page did not complete the aggregate once")
	}
	b.FromPage(t, "/approve", decision(old, "approve"))
	if r.grants(t, p.recordID) != 1 || r.terminalEvents(t, p.recordID) != 1 {
		t.Fatal("native replay added another aggregate")
	}
}

func TestNativeKeyFormsKeepOriginAndReplacedAccountFences(t *testing.T) {
	r := nativePageRig(t, carol)
	enr, key := r.benSession(t, "ben-box")
	p := r.request(t, enr, key, "ordinary work", new(600), "", "TEST_SECRET", "SECOND_SECRET")
	if _, err := r.machine.HandOverJudgeKeys(t.Context(), p.recordID, nil, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	old := r.browser(t)
	claims := person(ada)
	claims["sub"] = "old-account"
	old.SignIn(t, p.recordID, claims)
	form := decisionForm(t, old.Page(t, p.recordID).Body, p.recordID)
	res := old.Post(t, "/approve", decision(form, "approve"), map[string]string{"Origin": "https://another.example"})
	if res.Status != http.StatusForbidden {
		t.Fatalf("native cross-origin post = %d", res.Status)
	}
	held := httptest.NewRequest(http.MethodPost, r.url+"/approve", strings.NewReader(decision(form, "approve").Encode()))
	held.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	held.Header.Set("Origin", r.url)
	held.AddCookie(&http.Cookie{Name: "__Host-broker-session", Value: old.Cookie(t, "__Host-broker-session")})
	session, live := r.page.Authenticate(httptest.NewRecorder(), held)
	if !live {
		t.Fatal("the original account was not signed in")
	}
	if ended := r.revokeSubject(t, ada, "old-account", "new-account"); ended != 1 {
		t.Fatalf("native account replacement ended %d sessions", ended)
	}
	answer := httptest.NewRecorder()
	r.page.ServeDecide(answer, held, session)
	requireSignInLink(t, ciphertest.Response{Status: answer.Code, Header: answer.Header(), Body: answer.Body.String()}, p.recordID)
	s, err := r.machine.ReadKeyRequest(t.Context(), p.recordID)
	if err != nil || s.State != "pending" || r.grants(t, p.recordID) != 0 || r.terminalEvents(t, p.recordID) != 0 {
		t.Fatalf("replaced native account decided: %+v,%v", s, err)
	}
	for _, k := range s.Keys {
		if k.Result != "pending" {
			t.Fatal("the revoked page session changed a scoped decision")
		}
	}
}

func TestNativePageHidesAPrivateCompanionInEveryField(t *testing.T) {
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{privProject: {Visibility: "public", Owner: carol}}, nil)
	r := newRig(t, func(s *rigSetup) {
		s.projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
	})
	private := policytest.Judged(policytest.Secret("SECOND_SECRET", carol, policy.TierJudge, "second-value"), 900, "ordinary")
	private.Tags[policy.TagProject] = privProject
	r.retag(t, policytest.Judged(policytest.Secret("TEST_SECRET", ada, policy.TierJudge, "own-value"), 900, "ordinary"), private)
	r.machine.Judge = func(requests.PendingRequest) {}
	enr, key := r.benSession(t, "ben-box")
	p := r.request(t, enr, key, "ordinary work", new(600), "", "TEST_SECRET", "SECOND_SECRET")
	if _, err := r.machine.HandOverJudgeKeys(t.Context(), p.recordID, nil, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	dispatch.SetRow(privProject, projectaccesstest.Row{Visibility: "private", Owner: carol})
	r.machine.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	body := b.Page(t, p.recordID).Body
	for _, hidden := range []string{"SECOND_SECRET", base64.RawURLEncoding.EncodeToString([]byte("SECOND_SECRET")), carol, privProject} {
		if strings.Contains(body, hidden) {
			t.Fatalf("the private companion reached a visible or hidden field (%s): %s", hidden, body)
		}
	}
	if decisionForm(t, body, p.recordID) == nil {
		t.Fatal("a private companion hid the owner's untagged admitted key")
	}
}

// nativeOwnerDiagnosticView checks the whole serialized record, broker list and
// rendered page, not only the key labels. This includes every hidden form field.
// The list must answer 200 and, where ownPending, list the record with own as its
// one key, so the list read is the owner's own; where own is already decided, the
// list must leave the record out, since it asks the owner nothing.
func nativeOwnerDiagnosticView(t *testing.T, r *rig, p pending, login, own, hidden string, ownPending bool) (*ciphertest.Browser, string) {
	t.Helper()
	detail, err := r.machine.ReadRecordFor(t.Context(), p.recordID, login)
	if err != nil || !slices.Equal(detail.Identifiers, []string{own}) || len(detail.Keys) != 1 {
		t.Fatalf("owner's record = %+v,%v", detail, err)
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	status, listed := r.call(t, http.MethodGet, "/v1/pending?approver="+login, map[string]string{"Authorization": "Bearer " + r.accountToken}, nil)
	if status != http.StatusOK {
		t.Fatalf("owner's pending list = %d %s", status, listed)
	}
	type listedRow struct {
		RecordID    string                 `json:"record_id"`
		Identifiers []string               `json:"identifiers"`
		Keys        []wire.KeyDecisionResp `json:"keys"`
	}
	rows := decode[struct {
		Pending []listedRow `json:"pending"`
	}](t, listed).Pending
	i := slices.IndexFunc(rows, func(row listedRow) bool { return row.RecordID == p.recordID })
	switch {
	case ownPending && (i < 0 || !slices.Equal(rows[i].Identifiers, []string{own}) || len(rows[i].Keys) != 1 || rows[i].Keys[0].Name != own):
		t.Fatalf("%s's pending list = %s; want record %s listed with %s as its one key", login, listed, p.recordID, own)
	case !ownPending && i >= 0:
		t.Fatalf("%s's pending list = %s; want record %s left out, its key %s already decided", login, listed, p.recordID, own)
	}
	b := r.browser(t)
	b.SignIn(t, p.recordID, person(login))
	body := b.Page(t, p.recordID).Body
	for _, shown := range []string{string(raw), string(listed), body} {
		if strings.Contains(shown, hidden) || strings.Contains(shown, base64.RawURLEncoding.EncodeToString([]byte(hidden))) {
			t.Fatalf("%s's projection disclosed its companion %s:\n%s", login, hidden, shown)
		}
	}
	return b, body
}

func TestNativeOwnerViewsHideRequestWideJudgeDiagnostics(t *testing.T) {
	t.Parallel()
	r := nativePageRig(t, carol)
	enr, key := r.benSession(t, "diagnostic-box")
	created := make(chan requests.PendingRequest, 1)
	r.machine.Judge = func(p requests.PendingRequest) { created <- p }
	p := r.request(t, enr, key, "ordinary work", new(600), "", "TEST_SECRET", "SECOND_SECRET")
	work := testwait.Receive(t, "the committed judge request", created)
	var original string
	if err := r.st.Pool.QueryRow(t.Context(), `select body from credential_requests where id=$1`, p.recordID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Pool.Exec(t.Context(), `insert into withheld_secrets(enrollment_id,name) values($1,'SECOND_SECRET')`, enr); err != nil {
		t.Fatal(err)
	}
	// Use the real runner and request machine: the whole-request withheld
	// check supplies both keys' reason and the rejected-decision error.
	runner := judge.New(t.Context(), judge.Options{Policy: r.machine.Policy, Requests: r.machine, Model: judge.Model{ID: judgeModel}})
	runner.Consider(work)
	state := testwait.Until(t, "both durable judge handovers", func() (requests.KeyRequestState, bool) {
		s, err := r.machine.ReadKeyRequest(t.Context(), p.recordID)
		return s, err == nil && len(s.Keys) == 2 && slices.ContainsFunc(s.Keys, func(k requests.KeyDecisionState) bool { return k.Name == "TEST_SECRET" && k.Controller == "person" }) &&
			slices.ContainsFunc(s.Keys, func(k requests.KeyDecisionState) bool { return k.Name == "SECOND_SECRET" && k.Controller == "person" })
	})
	if state.State != "pending" || r.grants(t, p.recordID) != 0 || r.terminalEvents(t, p.recordID) != 0 {
		t.Fatalf("the whole-request veto granted or denied instead of handing over: %+v", state)
	}
	for _, k := range state.Keys {
		if !strings.Contains(k.Reason, "SECOND_SECRET is withheld") || !strings.Contains(k.Error, "SECOND_SECRET is withheld") ||
			!strings.Contains(k.HandoverReason, "TEST_SECRET:") || !strings.Contains(k.HandoverReason, "SECOND_SECRET:") {
			t.Fatalf("the fixture lost the real aggregate diagnostics: %+v", k)
		}
	}
	status, raw := r.session(t, key, enr, http.MethodGet, "/v1/requests/"+p.requestID, nil)
	requester := decode[struct {
		Keys []wire.KeyDecisionResp `json:"keys"`
	}](t, raw)
	if status != http.StatusOK || len(requester.Keys) != 2 {
		t.Fatalf("requester's complete status = %d %s", status, raw)
	}
	for i, k := range requester.Keys {
		if k.Reason != state.Keys[i].Reason || k.Error != state.Keys[i].Error || k.HandoverReason != state.Keys[i].HandoverReason {
			t.Fatalf("requester's evidence was redacted: %+v", requester.Keys)
		}
	}
	var audited string
	if err := r.st.Pool.QueryRow(t.Context(), `select string_agg(detail::text,chr(10) order by id) from audit where request_id=$1 and kind in ('request.judged','request.key-handed-over')`, p.requestID).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	for _, k := range state.Keys {
		if !strings.Contains(audited, k.Reason) || !strings.Contains(audited, k.Error) || !strings.Contains(audited, k.HandoverReason) {
			t.Fatalf("the audit lost original request-wide evidence: %s", audited)
		}
	}
	for _, owner := range []struct{ login, own, hidden string }{{ada, "TEST_SECRET", "SECOND_SECRET"}, {carol, "SECOND_SECRET", "TEST_SECRET"}} {
		b, body := nativeOwnerDiagnosticView(t, r, p, owner.login, owner.own, owner.hidden, true)
		detail, err := r.machine.ReadRecordFor(t.Context(), p.recordID, owner.login)
		if err != nil || detail.Keys[0].Reason != "" || detail.Keys[0].Error != "" || detail.Keys[0].HandoverReason != "" ||
			detail.Keys[0].HandedOverAt == nil || detail.Keys[0].Model != judgeModel || decisionForm(t, body, p.recordID) == nil {
			t.Fatalf("owner's scoped diagnostic facts = %+v,%v", detail, err)
		}
		if !strings.Contains(ciphertest.PageText(t, body), detail.Keys[0].HandedOverAt.UTC().Format("2006-01-02 15:04:05 UTC")) {
			t.Fatal("the page hid the admitted key's actual handover time with the request-wide text")
		}
		b.Decide(t, p.recordID, true)
	}
	operated, err := r.machine.GrantsForApprover(t.Context(), ben)
	if err != nil || len(operated) != 1 || len(operated[0].Keys) != 2 {
		t.Fatalf("operator's complete grant = %+v,%v", operated, err)
	}
	for i, k := range operated[0].Keys {
		if k.Reason != state.Keys[i].Reason || k.Error != state.Keys[i].Error || k.HandoverReason != state.Keys[i].HandoverReason {
			t.Fatalf("operator lost the original diagnostics: %+v", operated[0].Keys)
		}
	}
	var unchanged string
	if err := r.st.Pool.QueryRow(t.Context(), `select body from credential_requests where id=$1`, p.recordID).Scan(&unchanged); err != nil || unchanged != original {
		t.Fatalf("the immutable request changed: %v", err)
	}
}

func TestNativeOwnerViewsRetainKeyLocalModelDiagnostics(t *testing.T) {
	t.Parallel()
	r := nativePageRig(t, carol)
	enr, key := r.benSession(t, "local-diagnostic-box")
	p := r.request(t, enr, key, "ordinary work", new(600), "", "TEST_SECRET", "SECOND_SECRET")
	for _, name := range []string{"TEST_SECRET", "SECOND_SECRET"} {
		_, shown, err := r.machine.KeyScope(t.Context(), p.recordID, name)
		if err != nil {
			t.Fatal(err)
		}
		claim, err := r.machine.ClaimJudgeKey(t.Context(), p.recordID, name, shown)
		if err != nil {
			t.Fatal(err)
		}
		result := requests.JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Reason: "model rationale for " + name, Error: "invalid model answer for " + name}
		if _, err := r.machine.ApplyJudgeKeyResult(t.Context(), claim, result); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.machine.HandOverJudgeKeys(t.Context(), p.recordID, nil, "TEST_SECRET: invalid model answer; SECOND_SECRET: invalid model answer", false); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []struct{ login, own, hidden string }{{ada, "TEST_SECRET", "SECOND_SECRET"}, {carol, "SECOND_SECRET", "TEST_SECRET"}} {
		b, body := nativeOwnerDiagnosticView(t, r, p, owner.login, owner.own, owner.hidden, true)
		for _, fact := range []string{"model rationale for " + owner.own, "invalid model answer for " + owner.own} {
			if !strings.Contains(ciphertest.PageText(t, body), fact) {
				t.Fatalf("owner lost its key-local model diagnostic %q: %s", fact, body)
			}
		}
		b.Decide(t, p.recordID, true)
	}
	for _, owner := range []struct{ login, own, hidden string }{{ada, "TEST_SECRET", "SECOND_SECRET"}, {carol, "SECOND_SECRET", "TEST_SECRET"}} {
		grants, err := r.machine.GrantsForApprover(t.Context(), owner.login)
		if err != nil || len(grants) != 1 || len(grants[0].Keys) != 1 || grants[0].Keys[0].Reason != "model rationale for "+owner.own ||
			grants[0].Keys[0].Error != "invalid model answer for "+owner.own || grants[0].Keys[0].HandoverReason != "" {
			t.Fatalf("owner's retained model grant evidence = %+v,%v", grants, err)
		}
		raw, err := json.Marshal(grants)
		if err != nil || strings.Contains(string(raw), owner.hidden) {
			t.Fatalf("grant projection disclosed its companion: %s,%v", raw, err)
		}
	}
}

func TestNativeDecisionOutcomeDoesNotDiscloseACompanionVeto(t *testing.T) {
	t.Parallel()
	r := nativePageRig(t, carol)
	enr, key := r.benSession(t, "denial-diagnostic-box")
	p := r.request(t, enr, key, "ordinary work", new(600), "", "TEST_SECRET", "SECOND_SECRET")
	if _, err := r.machine.HandOverJudgeKeys(t.Context(), p.recordID, nil, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	first := r.browser(t)
	first.SignIn(t, p.recordID, person(ada))
	first.Decide(t, p.recordID, true)
	r.retag(t, policytest.Judged(policytest.ListedSecret("TEST_SECRET", ada, policy.TierJudge, carol, "test-v1"), 900, "ordinary work"))
	second, body := nativeOwnerDiagnosticView(t, r, p, carol, "SECOND_SECRET", "TEST_SECRET", true)
	answer := second.FromPage(t, "/approve", decision(decisionForm(t, body, p.recordID), "approve"))
	if answer.Status != http.StatusSeeOther {
		t.Fatalf("last owner's decision = %d %s", answer.Status, answer.Body)
	}
	landing := second.Get(t, answer.Header.Get("Location"))
	if landing.Status != http.StatusOK || strings.Contains(landing.Body, "TEST_SECRET") ||
		strings.Contains(landing.Body, base64.RawURLEncoding.EncodeToString([]byte("TEST_SECRET"))) {
		t.Fatalf("the owner's full outcome page disclosed the companion veto: %d %s", landing.Status, landing.Body)
	}
	full, err := r.machine.ReadRecord(t.Context(), p.recordID)
	if err != nil || full.State != "denied" || full.Decided == nil || full.Decided.Actor != requests.PolicyDeniedActor ||
		!strings.Contains(full.Decided.Detail, "TEST_SECRET") || r.grants(t, p.recordID) != 0 || r.terminalEvents(t, p.recordID) != 1 {
		t.Fatalf("the aggregate veto or its full evidence changed: %+v,%v", full, err)
	}
	scoped, err := r.machine.ReadRecordFor(t.Context(), p.recordID, carol)
	if err != nil || scoped.Decided == nil || scoped.Decided.Detail != "" || scoped.Decided.Actor != requests.PolicyDeniedActor {
		t.Fatalf("the owner's parent summary bypassed diagnostic scope: %+v,%v", scoped, err)
	}
}

func TestNativePartialHandoverScopesRequestWideFailure(t *testing.T) {
	t.Parallel()
	r := nativePageRig(t, carol)
	enr, key := r.benSession(t, "partial-diagnostic-box")
	created := make(chan requests.PendingRequest, 1)
	r.machine.Judge = func(p requests.PendingRequest) { created <- p }
	p := r.request(t, enr, key, "ordinary work", new(600), "", "TEST_SECRET", "SECOND_SECRET")
	work := testwait.Receive(t, "the committed partial judge request", created)
	pageGrantKey(t, r, p.recordID, "TEST_SECRET")
	before, err := r.machine.ReadRecordFor(t.Context(), p.recordID, ada)
	if err != nil || len(before.Keys) != 1 || before.Keys[0].Result != "granted" || before.Keys[0].Reason != "ordinary work" {
		t.Fatalf("completed model decision prerequisite = %+v,%v", before, err)
	}
	if _, err := r.st.Pool.Exec(t.Context(), `insert into withheld_secrets(enrollment_id,name) values($1,'TEST_SECRET')`, enr); err != nil {
		t.Fatal(err)
	}
	runner := judge.New(t.Context(), judge.Options{Policy: r.machine.Policy, Requests: r.machine, Model: judge.Model{ID: judgeModel}})
	runner.Consider(work)
	state := testwait.Until(t, "the unresolved key's durable handover", func() (requests.KeyRequestState, bool) {
		s, err := r.machine.ReadKeyRequest(t.Context(), p.recordID)
		return s, err == nil && slices.ContainsFunc(s.Keys, func(k requests.KeyDecisionState) bool { return k.Name == "SECOND_SECRET" && k.Controller == "person" })
	})
	for _, k := range state.Keys {
		if k.Name == "SECOND_SECRET" && (!strings.Contains(k.Reason, "TEST_SECRET is withheld") || !strings.Contains(k.Error, "TEST_SECRET is withheld")) {
			t.Fatalf("the real request-wide failure was not retained: %+v", k)
		}
	}
	_, completedPage := nativeOwnerDiagnosticView(t, r, p, ada, "TEST_SECRET", "SECOND_SECRET", false)
	after, err := r.machine.ReadRecordFor(t.Context(), p.recordID, ada)
	if err != nil || len(after.Keys) != 1 || after.Keys[0].Reason != before.Keys[0].Reason || after.Keys[0].RecordID != before.Keys[0].RecordID ||
		after.Keys[0].Actor != before.Keys[0].Actor || after.Keys[0].Actionable || decisionForm(t, completedPage, p.recordID) != nil {
		t.Fatalf("handover hid or replaced a legitimate completed model decision: %+v,%v", after, err)
	}
	b, body := nativeOwnerDiagnosticView(t, r, p, carol, "SECOND_SECRET", "TEST_SECRET", true)
	scoped, err := r.machine.ReadRecordFor(t.Context(), p.recordID, carol)
	if err != nil || len(scoped.Keys) != 1 || scoped.Keys[0].Reason != "" || scoped.Keys[0].Error != "" ||
		scoped.Keys[0].HandoverReason != "" || decisionForm(t, body, p.recordID) == nil {
		t.Fatalf("partial handover leaked the companion's failure: %+v,%v", scoped, err)
	}
	b.Decide(t, p.recordID, true)
	if r.grants(t, p.recordID) != 0 {
		t.Fatal("scoping a diagnostic turned a whole-request withholding veto into a grant")
	}
}
