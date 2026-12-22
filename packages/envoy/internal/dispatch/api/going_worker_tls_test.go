package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	workerTLSAudience = "dispatch-command-worker-api"
	workerTLSSubject  = "system:serviceaccount:dispatch:dispatch-command-worker"
	workerTLSKeyID    = "fixture-worker"
	workerTLSName     = "example.com" // A DNS name in the standard httptest certificate.
	workerChatCanary  = "fixture-worker-chat"
	serverDecisionKey = "fixture-server-decision"
)

func TestS7PrivateWorkerTLSAuthority(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	var routes, decisions atomic.Int32
	originalReads := served.agentReads
	served.agentReads = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes.Add(1)
		originalReads.ServeHTTP(w, r)
	})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := decisions.Add(1)
		if r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer "+serverDecisionKey {
			t.Error("typed request did not use the Dispatch decision credential")
		}
		noul := `,"noul":0`
		switch call {
		case 2:
			noul = ""
		case 3:
			noul = `,"noul":null`
		}
		_, _ = io.WriteString(w, `{"model":"fixture-decision","answers":{"zero":{"type":"noul"`+noul+`}},"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer provider.Close()
	served.deps.Decider = &Decider{timeout: 2 * time.Second, model: agentloop.Model{ID: "fixture-decision", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return serverDecisionKey, nil },
	}}}
	id, _ := s7SignedInQueue(t, mux, db, served, "Read my current Dispatch identity")
	var noChatKey atomic.Bool
	listener, roots, tokenFile, issuer, key := newWorkerTLSFixture(t, served, func(context.Context) (string, error) {
		if noChatKey.Load() {
			return "", errors.New("scoped chat key is unavailable")
		}
		return workerChatCanary, nil
	})
	good := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	const instance = "private-loopback"
	hello := agentwire.HelloRequest{Instance: instance}
	if _, err := good.Hello(ctx, hello); err != nil {
		t.Fatal("authenticated hello failed")
	}
	chat, err := good.Chat(ctx, agentwire.Lease{})
	if err != nil || chat != workerChatCanary {
		t.Fatal("pre-claim chat authorization did not return only the worker chat canary")
	}
	noChatKey.Store(true)
	chat, err = good.Chat(ctx, agentwire.Lease{})
	workerTLSRequireCode(t, err, agentwire.CodeCallFailed)
	if chat != "" {
		t.Fatal("missing worker chat key returned a fallback credential")
	}
	noChatKey.Store(false)
	valid := issuer.Mint(t, key, issuer.Claims(workerTLSSubject, workerTLSAudience))
	wrongName := newWorkerTLSClient(t, listener.Addr().String(), "not-worker.example", tokenFile, roots)
	_, err = wrongName.Hello(ctx, hello)
	var nameError x509.HostnameError
	if !errors.As(err, &nameError) {
		t.Fatal("same listener and token with the wrong TLS name must fail certificate name verification")
	}

	read := agentwire.CallRequest{Run: id, Kind: agentwire.KindRoute, Tool: "dispatch_whoami"}
	decision := agentwire.CallRequest{Run: id, Kind: agentwire.KindDecision,
		Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`), Questions: map[string]agentloop.Question{"zero": {Type: "noul"}}}}
	refuse := func(t *testing.T, route, ask agentwire.CallRequest, code string) {
		t.Helper()
		beforeRoutes, beforeDecisions := routes.Load(), decisions.Load()
		for _, req := range []agentwire.CallRequest{route, ask} {
			answer, err := good.Call(ctx, req)
			workerTLSRequireCode(t, err, code)
			if len(answer.Body) != 0 || answer.Decision != nil {
				t.Error("refusal returned route or decision data")
			}
		}
		token, err := good.Chat(ctx, agentwire.Lease{Run: route.Run, LeaseToken: route.LeaseToken})
		workerTLSRequireCode(t, err, code)
		if token != "" {
			t.Error("refused leased chat authorization returned a credential")
		}
		if routes.Load() != beforeRoutes || decisions.Load() != beforeDecisions {
			t.Error("refused request reached a route or decision provider")
		}
	}
	t.Run("worker-only-cannot-read-before-claim", func(t *testing.T) {
		refuse(t, read, decision, agentwire.CodeBadRequest)
	})
	claim := s7Claim(t, good, id, instance)
	read.LeaseToken, decision.LeaseToken = claim.LeaseToken, claim.LeaseToken
	answer, err := good.Call(ctx, read)
	if err != nil || answer.Status != http.StatusOK || answer.Cut || !bytes.Contains(answer.Body, []byte("alice")) || routes.Load() != 1 {
		t.Fatal("active lease did not reach the route as the signed-in person")
	}
	known, _ := readTypeOverSocket(t, good, claim, "issue")
	unknown, _ := readTypeOverSocket(t, good, claim, "not_an_installed_type_s7")
	if known.Type != "issue" || len(known.Fields) == 0 ||
		unknown.Type != "" || len(unknown.Fields)+len(unknown.Relations)+len(unknown.Blocks) != 0 || len(unknown.KnownTypes) == 0 {
		t.Fatal("schema query did not distinguish an installed type from an unknown type without disclosing instance data")
	}
	answer, err = good.Call(ctx, decision)
	if err != nil || answer.Decision == nil || decisions.Load() != 1 {
		t.Fatal("active lease did not return the typed decision")
	}
	zero, ok := answer.Decision.Answers["zero"]
	if !ok || zero.Type != "noul" || zero.Noul == nil || *zero.Noul != 0 {
		t.Fatal("the typed numeric zero was lost or changed on the wire")
	}
	for i, name := range []string{"missing-probability", "null-probability"} {
		t.Run(name, func(t *testing.T) {
			answer, err := good.Call(ctx, decision)
			if err != nil || answer.Decision == nil || answer.Decision.Fault != agentloop.FaultMalformed ||
				len(answer.Decision.Answers) != 0 || decisions.Load() != int32(i+2) {
				t.Fatalf("missing and null must not become a numeric zero: %+v, %v", answer, err)
			}
		})
	}
	if token, err := good.Chat(ctx, agentwire.Lease{Run: id, LeaseToken: claim.LeaseToken}); err != nil || token != workerChatCanary {
		t.Fatal("active lease did not return the scoped chat credential")
	}

	t.Run("untrusted-signature", func(t *testing.T) {
		claims := issuer.Claims(workerTLSSubject, workerTLSAudience)
		neighbor := issuer.Mint(t, key, claims)
		writeWorkerTLSToken(t, tokenFile, neighbor)
		if _, err := good.Hello(ctx, hello); err != nil {
			t.Fatal("the trusted token with the same claims was not accepted")
		}
		if answer, err := good.Call(ctx, read); err != nil || answer.Status != http.StatusOK || !bytes.Contains(answer.Body, []byte("alice")) {
			t.Fatal("the trusted token with the same claims could not read under the current lease")
		}

		// Use the published key ID but not its signing key. The claims and
		// key lookup stay the same, so refusal must check the signature.
		unpublished := oidctest.NewKey(t, workerTLSKeyID)
		writeWorkerTLSToken(t, tokenFile, issuer.Mint(t, unpublished, claims))
		testcleanup.Add(t, func() { writeWorkerTLSToken(t, tokenFile, valid) })
		_, err := good.Hello(ctx, hello)
		workerTLSRequireCode(t, err, agentwire.CodeUnauthorized)
		refuse(t, read, decision, agentwire.CodeUnauthorized)
	})

	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"expired-token", func(c map[string]any) { c["exp"] = time.Now().Add(-30 * time.Second).Unix() }},
		{"wrong-issuer", func(c map[string]any) { c["iss"] = "https://another-issuer.example" }},
		{"wrong-audience", func(c map[string]any) { c["aud"] = []string{"other-service"} }},
		{"shared-audience", func(c map[string]any) { c["aud"] = []string{workerTLSAudience, "other-service"} }},
		{"wrong-account", func(c map[string]any) { c["sub"] = "system:serviceaccount:dispatch:other-worker" }},
		{"wrong-namespace", func(c map[string]any) { c["sub"] = "system:serviceaccount:other:dispatch-command-worker" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims := issuer.Claims(workerTLSSubject, workerTLSAudience)
			tc.change(claims)
			// Change one signed claim and replace the same token file. The same
			// production client must read it again even with live run authority.
			writeWorkerTLSToken(t, tokenFile, issuer.Mint(t, key, claims))
			testcleanup.Add(t, func() { writeWorkerTLSToken(t, tokenFile, valid) })
			_, err := good.Hello(ctx, hello)
			workerTLSRequireCode(t, err, agentwire.CodeUnauthorized)
			_, err = good.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
			workerTLSRequireCode(t, err, agentwire.CodeUnauthorized)
			got, err := good.Chat(ctx, agentwire.Lease{})
			workerTLSRequireCode(t, err, agentwire.CodeUnauthorized)
			if got != "" {
				t.Error("refused chat authorization still returned a credential")
			}
			refuse(t, read, decision, agentwire.CodeUnauthorized)
		})
	}
	t.Run("restored-token", func(t *testing.T) {
		if _, err := good.Hello(ctx, hello); err != nil {
			t.Fatal("restored projected token was not accepted")
		}
	})
	t.Run("wrong-lease", func(t *testing.T) {
		r, d := read, decision
		r.LeaseToken = uuid.NewString()
		d.LeaseToken = r.LeaseToken
		refuse(t, r, d, agentwire.CodeStaleLease)
	})
	t.Run("wrong-person", func(t *testing.T) {
		s7Exec(t, db, `update going_run_grants set login = 'bob' where run_id = $1`, id)
		refuse(t, read, decision, agentwire.CodeGrantEnded)
		err := good.End(ctx, agentwire.EndRequest{Run: id, LeaseToken: claim.LeaseToken, State: agentwire.StateDone})
		workerTLSRequireCode(t, err, agentwire.CodeGrantEnded)
	})
	t.Run("ended-person-grant", func(t *testing.T) {
		s7Exec(t, db, `delete from going_run_grants where run_id = $1`, id)
		refuse(t, read, decision, agentwire.CodeGrantEnded)
	})
	t.Run("expired-lease", func(t *testing.T) {
		s7Exec(t, db, `insert into going_run_grants (run_id, kind, login) values ($1, 'header', 'alice')`, id)
		s7Exec(t, db, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, id)
		refuse(t, read, decision, agentwire.CodeStaleLease)
	})
}

func TestS7PrivateWorkerTLSRenewAuthority(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	id, sessions := s7SignedInQueue(t, mux, db, served, "Renew before Stop")
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	const instance = "private-tls-renew-authority"
	run := s7Claim(t, client, id, instance)
	current := agentwire.RenewRequest{Instance: instance, Leases: []agentwire.Lease{{Run: id, LeaseToken: run.LeaseToken}}}

	healthy, err := client.Renew(t.Context(), current)
	if err != nil || len(healthy.Stopped) != 0 || len(healthy.Lost) != 0 || len(healthy.Renewed) != 1 ||
		healthy.Renewed[0].Run != id || !healthy.Renewed[0].EndsAt.After(run.LeaseEndsAt) {
		t.Fatalf("current lease did not renew: %+v, %v", healthy, err)
	}

	generation, err := sessions.EnsureSession(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice", generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	origin := served.deps.Origins.Canonical()
	req := newDispatchRequest(t, http.MethodPut, origin+commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "")
	req.AddCookie(cookie)
	req.Header.Set("Origin", origin)

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	type renewal struct {
		answer agentwire.RenewAnswer
		err    error
	}
	result := make(chan renewal, 1)
	go func() {
		answer, err := client.Renew(ctx, current)
		result <- renewal{answer, err}
	}()
	// The renewal is the only request that can register a global waiter
	// here. Wait for registration after the real store renewal, not just
	// for the client goroutine to start.
	signal := served.goingRunEvents
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		signal.mu.Lock()
		held := signal.runs[""] != nil
		signal.mu.Unlock()
		select {
		case early := <-result:
			t.Fatalf("current renewal answered before Stop: %+v, %v", early.answer, early.err)
		default:
		}
		if held {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("current renewal never reached its long poll")
		case <-tick.C:
		}
	}
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("signed-in Stop returned status %d", res.Code)
	}
	select {
	case held := <-result:
		if held.err != nil || !slices.Equal(held.answer.Stopped, []string{id}) || len(held.answer.Renewed) != 0 || len(held.answer.Lost) != 0 {
			t.Fatalf("the renewal already held at Stop did not receive Stopped only: %+v, %v", held.answer, held.err)
		}
	case <-ctx.Done():
		t.Fatal("the renewal already held at Stop did not answer")
	}

	t.Run("wrong-initial-lease", func(t *testing.T) {
		wrongLease, nonexistent := uuid.NewString(), uuid.NewString()
		answer, err := client.Renew(t.Context(), agentwire.RenewRequest{Instance: instance, Leases: []agentwire.Lease{
			{Run: id, LeaseToken: wrongLease}, {Run: nonexistent, LeaseToken: wrongLease},
		}})
		if err != nil || !slices.Equal(answer.Lost, []string{id, nonexistent}) || len(answer.Stopped) != 0 || len(answer.Renewed) != 0 {
			t.Fatalf("a wrong initial lease must see both stopped and nonexistent runs as Lost only: %+v, %v", answer, err)
		}
	})
}

func TestS7PrivateWorkerTLSStop(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	id, sessions := s7SignedInQueue(t, mux, db, served, "Read before Stop")
	generation, err := sessions.EnsureSession(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice", generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	entered, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error("could not read the typed request")
			return
		}
		entered <- struct{}{}
		<-r.Context().Done()
		canceled <- struct{}{}
	}))
	defer provider.Close()
	served.deps.Decider = &Decider{timeout: 15 * time.Second, model: agentloop.Model{ID: "fixture-stop", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return serverDecisionKey, nil },
	}}}
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	run := s7Claim(t, client, id, "private-tls-stop")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Kind: agentwire.KindDecision,
			Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`),
				Questions: map[string]agentloop.Question{"stop": {Type: "noul"}}}})
		result <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the leased decision never reached its provider")
	}
	origin := served.deps.Origins.Canonical()
	req := newDispatchRequest(t, http.MethodPut, origin+commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "")
	req.AddCookie(cookie)
	req.Header.Set("Origin", origin)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("signed-in Stop returned status %d", res.Code)
	}
	select {
	case err := <-result:
		workerTLSRequireCode(t, err, agentwire.CodeStaleLease)
	case <-ctx.Done():
		t.Fatal("Stop did not refuse the in-flight decision")
	}
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("Stop did not cancel the in-flight provider")
	}
	var state string
	var steps, plans, rows int
	err = db.Pool.QueryRow(ctx, `select state,
		(select count(*) from going_run_steps where run_id = $1),
		(select count(*) from going_plans where run_id = $1),
		(select count(*) from going_plan_rows where run_id = $1)
		from going_runs where id = $1`, id).Scan(&state, &steps, &plans, &rows)
	if err != nil || state != "stopped" || steps != 0 || plans != 0 || rows != 0 {
		t.Fatalf("after Stop: state=%q, steps=%d, plans=%d, rows=%d, database error=%v", state, steps, plans, rows, err)
	}
}

func TestS7PrivateWorkerTLSStopReadsStoredPlan(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	const original, proposed = "Original ferry label", "Rename to departure times"
	issue := createTestIssue(t, mux, "FERRY", original)
	id, sessions := s7SignedInQueue(t, mux, db, served, e4PlanWords)
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	run := s7Claim(t, client, id, "private-tls-plan-stop")
	stored, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: id, LeaseToken: run.LeaseToken, Kind: agentwire.KindPlan, Step: 1, Call: 1,
		Proposal: &agentwire.PlanProposal{
			Summary: "Worker proposal", Changes: []agentwire.PlanChange{e4Rename(t, issue, proposed)},
		},
	})
	if err != nil || stored.Status != http.StatusOK || stored.Cut {
		t.Fatalf("plan proposal over private TLS: status=%d cut=%t error=%v", stored.Status, stored.Cut, err)
	}
	e4RequirePlanCounts(t, db, id, e4PlanCounts{plans: 1, rows: 1, events: 1})

	generation, err := sessions.EnsureSession(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice", generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	origin := served.deps.Origins.Canonical()
	req := newDispatchRequest(t, http.MethodPut, origin+commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "")
	req.AddCookie(cookie)
	req.Header.Set("Origin", origin)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("signed-in Stop returned status %d", res.Code)
	}
	view := decodeBody[struct {
		ID, State string
		Plan      *e4PlanView
	}](t, res)
	if view.ID != id || view.State != "stopped" || view.Plan == nil || view.Plan.Run != id ||
		view.Plan.Summary != "Worker proposal" || len(view.Plan.Rows) != 1 ||
		view.Plan.Rows[0].Tool != "dispatch_issue_update" || view.Plan.Rows[0].State != "waiting" {
		t.Fatalf("Stop did not return the stored pending proposal and row: %s", res.Body)
	}
	read := newDispatchRequest(t, http.MethodGet, origin+"/api/v2/issues/"+issue, nil, "")
	read.AddCookie(cookie)
	readResult := httptest.NewRecorder()
	mux.ServeHTTP(readResult, read)
	if readResult.Code != http.StatusOK || decodeBody[struct{ Title string }](t, readResult).Title != original {
		t.Fatalf("Stop changed the issue or hid it from its reader: %d %s", readResult.Code, readResult.Body)
	}
}

// Check the injector itself without an agent or a credential. A successful
// request on each socket before the cut distinguishes a cut from a bad target.
func TestS7PrivateWorkerTLSFaultInstrument(t *testing.T) {
	t.Parallel()
	for _, silent := range []bool{false, true} {
		name := "close"
		if silent {
			name = "silent-drop"
		}
		t.Run(name, func(t *testing.T) {
			entered, respond, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/held" {
					close(entered)
					<-respond
					_, err := io.WriteString(w, "canary")
					if err == nil {
						err = http.NewResponseController(w).Flush()
					}
					finished <- err
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			listener := &workerFaultListener{Listener: srv.Listener, connections: make(map[*workerFaultConn]struct{})}
			srv.Listener = listener
			srv.StartTLS()
			defer srv.Close()
			release := sync.OnceFunc(func() { close(respond) })
			defer release()
			control, err := srv.Client().Get(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			control.Body.Close()
			if control.StatusCode != http.StatusNoContent {
				t.Fatalf("healthy TLS control returned status %d", control.StatusCode)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/held", nil)
			if err != nil {
				t.Fatal(err)
			}
			reply := make(chan error, 1)
			go func() {
				res, err := srv.Client().Do(req)
				if res != nil {
					res.Body.Close()
				}
				reply <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("held request did not enter the TLS handler")
			}
			listener.inject(silent, false)
			release()
			if silent {
				select {
				case <-reply:
					t.Fatal("silence delivered a response or an explicit close")
				case <-finished:
					t.Fatal("silence let the held HTTP handler finish sending its reply")
				case <-time.After(100 * time.Millisecond):
				}
				cancel()
			}
			select {
			case err := <-reply:
				if silent {
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("silent request ended without caller cancellation: %v", err)
					}
				} else if err == nil || ctx.Err() != nil {
					t.Fatalf("explicit close was not observed before caller cancellation: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("client did not observe explicit close or its own cancellation")
			}
		})
	}
}

func workerTLSRequireCode(t *testing.T, err error, code string) {
	t.Helper()
	var refusal *agentwire.Error
	if !errors.As(err, &refusal) {
		t.Fatalf("want protocol refusal %s, got error type %T", code, err)
	}
	if refusal.Code != code {
		t.Fatalf("want protocol refusal %s, got %s", code, refusal.Code)
	}
}

func newWorkerTLSFixture(t *testing.T, served *server, chatToken func(context.Context) (string, error)) (*workerFaultListener, *x509.CertPool, string, *oidctest.Issuer, *oidctest.Key) {
	t.Helper()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, workerTLSKeyID)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeWorkerTLSToken(t, tokenFile, issuer.Mint(t, key, issuer.Claims(workerTLSSubject, workerTLSAudience)))
	cert, roots := workerTLSCertificate()
	raw, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := &workerFaultListener{Listener: raw, connections: make(map[*workerFaultConn]struct{})}
	testcleanup.Add(t, func() { _ = listener.Close() })
	if chatToken == nil {
		chatToken = func(context.Context) (string, error) { return workerChatCanary, nil }
	}
	endpoint, err := served.background().ListenWorkerTLS(listener, cert, WorkerTLSConfig{
		Issuer: issuer.URL(), Audience: workerTLSAudience, Namespace: "dispatch", Account: "dispatch-command-worker",
		ChatToken: chatToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, endpoint.Stop)
	return listener, roots, tokenFile, issuer, key
}

func workerTLSCertificate() (tls.Certificate, *x509.CertPool) {
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	return fixture.TLS.Certificates[0], roots
}

func newWorkerTLSClient(t *testing.T, address, name, tokenFile string, roots *x509.CertPool) agentwire.Client {
	t.Helper()
	client, err := agentwire.NewTLSClient(address, name, tokenFile, roots)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func writeWorkerTLSToken(t *testing.T, path, token string) {
	t.Helper()
	if err := os.WriteFile(path+".next", []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".next", path); err != nil {
		t.Fatal(err)
	}
}

func TestS7PrivateWorkerTLSPanic(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, mux, "DEMO", "Private panic fixture", "").Key
	words := "What is the title of " + issue + "?"
	target, _ := s7SignedInQueue(t, mux, db, served, words)
	neighbor, _ := s7SignedInQueue(t, mux, db, served, words)
	// Give the run that receives the panicking reply an explicit queue lead.
	s7Exec(t, db, `update going_runs set created_at = created_at - interval '1 second' where id = $1`, target)
	const reply = "The neighboring run finished normally."
	model := goingtest.NewModel(t, goingtest.Reply{Text: "[[test_panic]]"}, goingtest.Reply{Text: reply})
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	workerTLSStart(t, client, agent.Config{Hooks: true, Slots: 1, Model: agentloop.Model{ID: "fixture-prose",
		Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: model.URL}}})

	// The reply hook panics synchronously after the provider returns. It
	// unwinds through the watchdog cleanup to agent.work's outer recovery.
	// With one slot, the neighbor finishing also proves recovery returned.
	if state := s7Wait(t, db, neighbor); state != "done" || s7Replies(t, db, neighbor) != reply || model.Calls() != 2 {
		t.Fatalf("same private worker did not finish its neighbor: state=%q, model calls=%d", state, model.Calls())
	}
	got := workerTLSReadRun(t, db, target)
	if got.state != "failed" || got.ends != 1 || got.replies != 0 ||
		got.endState != "failed" || !strings.HasPrefix(got.reason, "AGENT_FAILED:") || !strings.Contains(got.reason, "test panic in run") {
		t.Fatalf("live panicking run must fail exactly once without publishing its reply: %+v", got)
	}
}

type workerTLSRun struct {
	state, endState, reason, offers string
	ends, replies                   int
}

func workerTLSReadRun(t *testing.T, db *store.Store, id string) workerTLSRun {
	t.Helper()
	var run workerTLSRun
	err := db.Pool.QueryRow(t.Context(), `select r.state, count(*) filter (where e.name = 'end'),
		count(*) filter (where e.name = 'reply'), coalesce(max(e.data->>'state') filter (where e.name = 'end'), ''),
		coalesce(max(e.data->>'reason') filter (where e.name = 'end'), ''),
		coalesce(max(e.data->>'offers') filter (where e.name = 'end'), '')
		from going_runs r left join going_run_events e on e.run_id = r.id where r.id = $1 group by r.id`,
		id).Scan(&run.state, &run.ends, &run.replies, &run.endState, &run.reason, &run.offers)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

type workerTLSRunExit struct {
	done chan struct{}
	err  error // Read only after done closes.
}

func workerTLSStart(t *testing.T, client agentwire.Client, config agent.Config) *workerTLSRunExit {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	exit := &workerTLSRunExit{done: make(chan struct{})}
	go func() {
		defer close(exit.done)
		exit.err = agent.Run(ctx, client, config)
	}()
	testcleanup.Add(t, func() {
		stop()
		select {
		case <-exit.done:
		case <-time.After(3 * time.Second):
			t.Error("worker did not exit after fixture cancellation")
		}
	})
	return exit
}

type workerTLSRoundTrip func(*http.Request) (*http.Response, error)

func (f workerTLSRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestS7PrivateWorkerTLSConnectionLoss(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		limit time.Duration
	}{
		{"close", time.Second},
		{"silent-drop", 11 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, mux, "DEMO", "Fixture status", "").Key
			id, _ := s7SignedInQueue(t, mux, db, served, "What is the title of "+issue+"?")
			listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
			client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
			entered, canceled := make(chan struct{}, 1), make(chan time.Time, 1)
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != workerChatCanary || r.Header.Get("Authorization") != "" {
					t.Error("prose request did not use the worker chat credential")
					http.Error(w, "wrong fixture credential", http.StatusUnauthorized)
					return
				}
				var input struct{ Tools []json.RawMessage }
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Tools) != 0 {
					t.Error("prose must have valid input and no tools")
					http.Error(w, "wrong fixture input", http.StatusBadRequest)
					return
				}
				entered <- struct{}{}
				<-r.Context().Done()
				canceled <- time.Now()
			}))
			testcleanup.Add(t, gateway.Close)
			unwind := make(chan struct{})
			release := sync.OnceFunc(func() { close(unwind) })
			defer release()
			transport := workerTLSRoundTrip(func(r *http.Request) (*http.Response, error) {
				res, err := gateway.Client().Transport.RoundTrip(r)
				<-unwind
				return res, err
			})
			// A fixture deadline during the measurement could cancel the chat
			// even if the worker never detected the lost connection.
			exit := workerTLSStart(t, client, agent.Config{Slots: 1, Model: agentloop.Model{ID: "fixture-prose",
				Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: gateway.URL, Transport: transport}}})
			select {
			case <-entered:
			case <-time.After(8 * time.Second):
				t.Fatal("no active chat request before fault injection")
			}
			// With its only slot occupied, the worker cannot be polling Claim.
			// The global waiter is its live Renew, after the lease was renewed.
			waitCtx, stopWaiting := context.WithTimeout(t.Context(), 3*time.Second)
			defer stopWaiting()
			var lease string
			events := served.goingRunEvents
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			for {
				events.mu.Lock()
				renewing := events.runs[""] != nil
				events.mu.Unlock()
				if renewing {
					break
				}
				select {
				case <-waitCtx.Done():
					t.Fatal("the occupied private worker never held a Renew")
				case <-tick.C:
				}
			}
			if err := db.Pool.QueryRow(waitCtx, `select lease_token::text from going_runs where id = $1`, id).Scan(&lease); err != nil {
				t.Fatal(err)
			}
			select {
			case <-canceled:
				t.Fatal("chat canceled before fault injection")
			default:
			}
			// Cut the established sockets, but route every new connection to
			// the real listener before letting canceled prose unwind into End.
			injected := listener.inject(tc.name == "silent-drop", true)
			select {
			case ended := <-canceled:
				if elapsed := ended.Sub(injected); elapsed < 0 || elapsed > tc.limit {
					t.Fatalf("local fault to chat cancellation took %v, want at most %v", elapsed, tc.limit)
				} else {
					t.Logf("local fault to chat cancellation: %v", elapsed)
				}
			case <-time.After(time.Until(injected.Add(tc.limit))):
				t.Fatalf("active chat did not cancel within %v of local fault injection", tc.limit)
			}
			release()
			select {
			case <-exit.done:
				if exit.err == nil || !strings.Contains(exit.err.Error(), "lost the private Dispatch connection") {
					t.Fatalf("worker did not report loss of its private connection: %v", exit.err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("worker did not exit after its private connection was lost")
			}
			var state string
			var count, replies, ends int
			err := db.Pool.QueryRow(t.Context(), `select state,
				(select count(*) from going_runs),
				(select count(*) from going_run_events where run_id = $1 and name = 'reply'),
				(select count(*) from going_run_events where run_id = $1 and name = 'end')
				from going_runs where id = $1`, id).Scan(&state, &count, &replies, &ends)
			if err != nil || state != "working" || count != 1 || replies != 0 || ends != 0 {
				t.Fatalf("after disconnect with a working route: state=%q, runs=%d, replies=%d, ends=%d, database error=%v",
					state, count, replies, ends, err)
			}
			// Positive control: the exact old lease can still write an End
			// on the restored route. The preceding zero cannot be explained
			// by a dead socket, an expired lease, or a server refusal.
			proof, stopProof := context.WithTimeout(t.Context(), 3*time.Second)
			defer stopProof()
			if err := client.End(proof, agentwire.EndRequest{Run: id, LeaseToken: lease, State: agentwire.StateFailed,
				Reason: "fixture live-lease control"}); err != nil {
				t.Fatalf("restored route did not accept a terminal write under the old lease: %v", err)
			}
			if got := workerTLSReadRun(t, db, id); got.state != "failed" || got.ends != 1 ||
				got.reason != "fixture live-lease control" || got.replies != 0 {
				t.Fatalf("positive control did not persist the only terminal write: %+v", got)
			}
		})
	}
}

// Cut a live stream or stop passing bytes without sending EOF. This wraps the
// socket below TLS: it neither parses frames nor has access to credentials.
type workerFaultListener struct {
	net.Listener
	mu          sync.Mutex
	connections map[*workerFaultConn]struct{}
	blocked     bool
	silenceNew  bool
}

type workerFaultConn struct {
	net.Conn
	owner  *workerFaultListener
	ended  chan struct{}
	once   sync.Once
	silent bool // Protected by owner.mu.
}

func (l *workerFaultListener) Accept() (net.Conn, error) {
	raw, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.blocked {
		_ = raw.Close()
		return nil, net.ErrClosed
	}
	c := &workerFaultConn{Conn: raw, owner: l, ended: make(chan struct{}), silent: l.silenceNew}
	l.connections[c] = struct{}{}
	return c, nil
}

func (l *workerFaultListener) inject(silent, keepAccepting bool) time.Time {
	l.mu.Lock()
	injected := time.Now()
	l.blocked = !silent && !keepAccepting
	l.silenceNew = silent && !keepAccepting
	var closing []*workerFaultConn
	for c := range l.connections {
		if silent {
			c.silent = true
		} else {
			closing = append(closing, c)
		}
	}
	l.mu.Unlock()
	if !silent && !keepAccepting {
		_ = l.Listener.Close()
	}
	for _, c := range closing {
		_ = c.Close()
	}
	return injected
}

func (l *workerFaultListener) Close() error {
	err := l.Listener.Close()
	l.mu.Lock()
	l.blocked = true
	connections := make([]*workerFaultConn, 0, len(l.connections))
	for c := range l.connections {
		connections = append(connections, c)
	}
	l.mu.Unlock()
	for _, c := range connections {
		_ = c.Close()
	}
	return err
}

func (c *workerFaultConn) Close() error {
	c.once.Do(func() {
		close(c.ended)
		c.owner.mu.Lock()
		delete(c.owner.connections, c)
		c.owner.mu.Unlock()
	})
	return c.Conn.Close()
}

func (c *workerFaultConn) pass() error {
	c.owner.mu.Lock()
	silent := c.silent
	c.owner.mu.Unlock()
	if silent {
		<-c.ended
		return net.ErrClosed
	}
	return nil
}

func (c *workerFaultConn) Read(p []byte) (int, error) {
	if err := c.pass(); err != nil {
		return 0, err
	}
	n, err := c.Conn.Read(p)
	if blocked := c.pass(); blocked != nil {
		return 0, blocked
	}
	return n, err
}

func (c *workerFaultConn) Write(p []byte) (int, error) {
	if err := c.pass(); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}
