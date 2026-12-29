package approval_test

import (
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheReplacedAccountsApprovalPageEndsWithTheRevoke(t *testing.T) {
	r := newRig(t)
	enrollmentID, key := r.benSession(t, "ben-box")
	p := r.request(t, enrollmentID, key, "deploy", nil, "", "TEST_SECRET")
	page := "/approve/" + p.recordID
	const replacedSub, holderSub = "sub-replaced-" + ada, "sub-holder-" + ada

	old := r.browser(t)
	old.SignIn(t, p.recordID, accountClaims(replacedSub))
	form := decisionForm(t, old.Page(t, p.recordID).Body, p.recordID)
	if form == nil {
		t.Fatal("the replaced account's page offers no decision before the revoke")
	}
	send, held := gatedApprovalPost(t, r, old, decision(form, "approve"))
	holder := r.browser(t)
	holder.SignIn(t, p.recordID, accountClaims(holderSub))

	if ended := r.revokeSubject(t, ada, replacedSub, holderSub); ended != 1 {
		t.Errorf("the revoke ended %d approval-page session(s), want 1: the replaced account's, and not the holder's", ended)
	}

	t.Run("the old page decides nothing", func(t *testing.T) {
		for _, value := range []string{"approve", "deny"} {
			requireSignInLink(t, old.FromPage(t, "/approve", decision(form, value)), p.recordID)
		}
		r.requirePending(t, p.recordID)
		if res := old.Get(t, page); res.Status != http.StatusFound {
			t.Errorf("the old browser opening the page again = %d, want 302 to the sign-in provider: its session ended", res.Status)
		}
	})

	t.Run("a decision whose body arrives after the revoke decides nothing", func(t *testing.T) {
		send()
		requireSignInLink(t, readApprovalPost(t, held), p.recordID)
		r.requirePending(t, p.recordID)
	})

	t.Run("a new sign-in of the replaced account is refused", func(t *testing.T) {
		before := r.sessions(t)
		fresh := r.browser(t)
		res := fresh.Get(t, fresh.Authorize(t, fresh.StartSignIn(t, page), accountClaims(replacedSub)))
		if res.Status != http.StatusForbidden || !strings.Contains(pageText(t, res.Body), "no longer holds "+ada+": another account holds that address now") {
			t.Fatalf("the replaced account's sign-in after the revoke = %d, want 403 saying another account holds %s:\n%s", res.Status, ada, res.Body)
		}
		if res.Cookie("__Host-broker-session") != nil {
			t.Error("the refused sign-in set a session cookie")
		}
		if after := r.sessions(t); after != before {
			t.Errorf("the refused sign-in left %d sessions, want the %d before it", after, before)
		}
		r.requirePending(t, p.recordID)
	})

	t.Run("the holder's session survives and decides", func(t *testing.T) {
		holder.Decide(t, p.recordID, true)
		if state, grants := r.state(t, p.recordID), r.grants(t, p.recordID); state != "approved" || grants != 1 {
			t.Fatalf("after the holder's approval the record is %s with %d grants, want approved with 1", state, grants)
		}
	})
}

func TestARevokeAndAPageDecisionOfTheReplacedAccountNeverLeaveADecisionAfterIt(t *testing.T) {
	for _, first := range []string{"decision", "revoke"} {
		t.Run(first+"_first", func(t *testing.T) {
			r := newRig(t)
			ctx := t.Context()
			enrollmentID, key := r.benSession(t, "ben-box")
			p := r.request(t, enrollmentID, key, "deploy", nil, "", "TEST_SECRET")
			const replaced, holder = "sub-replaced-" + ada, "sub-holder-" + ada
			b := r.browser(t)
			b.SignIn(t, p.recordID, accountClaims(replaced))
			form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
			if form == nil {
				t.Fatal("the replaced account's page offers no decision before the revoke")
			}
			send, decided := gatedApprovalPost(t, r, b, decision(form, "approve"))

			gate, err := r.st.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(ctx)
			if first == "decision" {
				_, err = gate.Exec(ctx, `select 1 from requests where id=$1 for update`, p.requestID)
			} else {
				_, err = gate.Exec(ctx, `select 1 from browser_sessions where login=$1 and subject=$2 for update`, ada, replaced)
			}
			if err != nil {
				t.Fatal(err)
			}

			type revocation struct {
				revoked enroll.SubjectRevoked
				err     error
			}
			revoked := make(chan revocation, 1)
			revoke := func() {
				go func() {
					res, err := r.enrollments.RevokePersonSubject(ctx, ada, r.issuer.URL(), replaced, holder, 1)
					revoked <- revocation{res, err}
				}()
			}
			if first == "decision" {
				send()
			} else {
				revoke()
			}
			pid := gate.Conn().PgConn().PID()
			await := func(n int) {
				testwait.Until(t, "the decision and revoke to queue on their transaction locks", func() ([]int32, bool) {
					select {
					case res := <-decided:
						t.Fatalf("decision returned %+v before the gate was released", res)
					case res := <-revoked:
						t.Fatalf("revocation returned %+v before the gate was released", res)
					default:
					}
					waiting := storetest.LockWaitersBehind(t, r.st.Pool, pid)
					return waiting, len(waiting) == n
				})
			}
			await(1)
			if first == "decision" {
				revoke()
			} else {
				send()
			}
			await(2)
			r.requirePending(t, p.recordID)
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			revokeResult := testwait.Receive(t, "the revoke to commit", revoked)
			if revokeResult.err != nil || revokeResult.revoked.ApprovalSessions != 1 || r.sessions(t) != 0 {
				t.Fatalf("revoke result = %+v, error = %v, remaining sessions = %d", revokeResult.revoked, revokeResult.err, r.sessions(t))
			}
			res := readApprovalPost(t, decided)
			if first == "decision" {
				if res.Status != http.StatusSeeOther || res.Header.Get("Location") != "/approve/"+p.recordID+"?decided="+p.recordID {
					t.Fatalf("decision before revoke = %d to %q, want 303 to the decided record", res.Status, res.Header.Get("Location"))
				}
				if state, grants, events := r.state(t, p.recordID), r.grants(t, p.recordID), r.terminalEvents(t, p.recordID); state != "approved" || grants != 1 || events != 1 {
					t.Fatalf("decision before revoke left state=%s grants=%d events=%d", state, grants, events)
				}
			} else {
				requireSignInLink(t, res, p.recordID)
				r.requirePending(t, p.recordID)
				if events := r.terminalEvents(t, p.recordID); events != 0 {
					t.Fatalf("decision after revoke wrote %d terminal events", events)
				}
			}
		})
	}
}

func accountClaims(subject string) map[string]any {
	claims := person(ada)
	claims["sub"] = subject
	return claims
}

type approvalPostResult struct {
	response ciphertest.Response
	err      error
}

func gatedApprovalPost(t *testing.T, r *rig, b *ciphertest.Browser, fields url.Values) (func(), <-chan approvalPostResult) {
	t.Helper()
	encoded := fields.Encode()
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	started := make(chan struct{}, 1)
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{Got100Continue: func() { started <- struct{}{} }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url+"/approve", reader)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(encoded))
	req.Header.Set("Expect", "100-continue")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", r.url)
	req.AddCookie(&http.Cookie{Name: "__Host-broker-session", Value: b.Cookie(t, "__Host-broker-session")})
	client := *r.srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	done := make(chan approvalPostResult, 1)
	go func() {
		res, err := client.Do(req)
		if err != nil {
			done <- approvalPostResult{err: err}
			return
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		done <- approvalPostResult{response: ciphertest.Response{Status: res.StatusCode, Header: res.Header, Body: string(body)}, err: err}
	}()
	testwait.Receive(t, "the authenticated HTTP route to ask for the decision body", started)
	return func() {
		defer writer.Close()
		if _, err := io.WriteString(writer, encoded); err != nil {
			t.Fatalf("send the decision body: %v", err)
		}
	}, done
}

func readApprovalPost(t *testing.T, done <-chan approvalPostResult) ciphertest.Response {
	t.Helper()
	got := testwait.Receive(t, "the decision HTTP response", done)
	if got.err != nil {
		t.Fatal(got.err)
	}
	return got.response
}
