package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	workerTLSAudience = "dispatch-command-worker-api"
	workerTLSSubject  = "system:serviceaccount:dispatch:dispatch-command-worker"
	workerTLSKeyID    = "fixture-worker"
	workerTLSName     = "example.com"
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
	if err := good.End(ctx, agentwire.EndRequest{Run: id, LeaseToken: claim.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	newLease := func(t *testing.T) *agentwire.ClaimedRun {
		t.Helper()
		id, _ := s7SignedInQueue(t, mux, db, served, "Check the worker grant")
		return s7Claim(t, good, id, instance)
	}
	s7Exec(t, db, `insert into user_sessions (login, generation) select 'bob', generation from user_sessions where login = 'alice'`)
	for _, tc := range []struct{ name, write string }{
		{"wrong-person", `update going_run_grants set login = 'bob' where run_id = $1`},
		{"ended-person-grant", `delete from going_run_grants where run_id = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, request := range []agentwire.CallRequest{read, decision} {
				run := newLease(t)
				s7Exec(t, db, tc.write, run.ID)
				lease := agentwire.Lease{Run: run.ID, LeaseToken: run.LeaseToken}
				token, err := good.Chat(ctx, lease)
				workerTLSRequireCode(t, err, agentwire.CodeGrantEnded)
				if token != "" {
					t.Error("refused leased chat authorization returned a credential")
				}
				workerTLSRequireRefusalEnd(t, db, good, run, agentwire.StateStopped, agentwire.CodeGrantEnded)
				request.Run, request.LeaseToken = run.ID, run.LeaseToken
				_, err = good.Call(ctx, request)
				workerTLSRequireCode(t, err, agentwire.CodeStaleLease)
				run = newLease(t)
				s7Exec(t, db, tc.write, run.ID)
				beforeRoutes, beforeDecisions := routes.Load(), decisions.Load()
				request.Run, request.LeaseToken = run.ID, run.LeaseToken
				answer, err := good.Call(ctx, request)
				workerTLSRequireCode(t, err, agentwire.CodeGrantEnded)
				if len(answer.Body) != 0 || answer.Decision != nil || routes.Load() != beforeRoutes || decisions.Load() != beforeDecisions {
					t.Error("refused request reached a route or decision provider or returned data")
				}
				workerTLSRequireRefusalEnd(t, db, good, run, agentwire.StateStopped, agentwire.CodeGrantEnded)
			}
		})
	}
	t.Run("expired-lease", func(t *testing.T) {
		run := newLease(t)
		s7Exec(t, db, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run.ID)
		read.Run, read.LeaseToken = run.ID, run.LeaseToken
		decision.Run, decision.LeaseToken = run.ID, run.LeaseToken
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

func TestS7PrivateWorkerTLSReplyRequiresVisibleEvidence(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"step", "frames"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			const title = "Private ferry departure timetable"
			issue := createInteractionIssue(t, mux, "HIDE", title, "").Key
			s7Exec(t, db, `update projects set visibility = 'private', owner = 'bob' where key = 'HIDE'`)
			s7Exec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by)
				values ('HIDE', 'person', 'alice', '{"kind":"user","id":"bob"}')`)
			id, _ := s7SignedInQueue(t, mux, db, served, "What is the title of "+issue+"?")
			listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
			client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
			run := s7Claim(t, client, id, "private-tls-reply")
			s7ReadAndSave(t, client, run, agentwire.CallRequest{
				Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress,
				Arguments: commandJSON(t, map[string]string{"issue": issue}),
			}, title)

			frames := []agentwire.Frame{{Name: "reply", Data: commandJSON(t, map[string]string{"text": title})}}
			publish := func(step int) error {
				if method == "step" {
					_, err := client.Step(t.Context(), agentwire.StepRequest{
						Run: id, LeaseToken: run.LeaseToken, Step: step, Kind: agentwire.StepModel,
						Body: json.RawMessage(`{}`), Frames: frames,
					})
					return err
				}
				_, err := client.Frames(t.Context(), agentwire.FramesRequest{
					Run: id, LeaseToken: run.LeaseToken, Frames: frames,
				})
				return err
			}
			if err := publish(2); err != nil {
				t.Fatalf("reply with visible evidence was refused: %v", err)
			}
			if got := s7Replies(t, db, id); got != title {
				t.Fatalf("reply with visible evidence stored %q, want %q", got, title)
			}

			removed, err := db.Pool.Exec(t.Context(), `delete from project_access
				where project_key = 'HIDE' and principal_kind = 'person' and principal = 'alice'`)
			if err != nil || removed.RowsAffected() != 1 {
				t.Fatalf("remove Alice's access to HIDE: %s, %v", removed, err)
			}
			replyErr := publish(3)
			if got := s7Replies(t, db, id); got != title {
				t.Errorf("reply after project access was revoked changed stored replies to %q", got)
			}
			var refusal *agentwire.Error
			if !errors.As(replyErr, &refusal) || refusal.Code != agentwire.CodeCallRefused ||
				refusal.Message != "a saved evidence source is no longer readable" {
				t.Fatalf("reply after project access was revoked returned %v, want saved-evidence refusal", replyErr)
			}
		})
	}
	for _, method := range []string{"step", "frames", "call"} {
		t.Run(method+"_settles_saved_evidence_under_expiring_lease", func(t *testing.T) {
			t.Parallel()
			query := "from going_run_steps where run_id = $1::uuid and kind = 'tool' order by step"
			if method == "call" {
				query = "from going_run_steps where run_id = $1::uuid and kind = $2 and step = any"
			}
			held := newHeldStatement(t, query)
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{tracer: held})
			const title = "Private ferry departure timetable"
			issue := workerTLSProjectIssue(t, mux, db, served, "VAULT", title, true)
			id, _ := workerTLSQueueAs(t, mux, db, served, commandWitnessAlice, "Read the ferry timetable")
			client := workerTLSClientFor(t, served)
			run := s7Claim(t, client, id, "saved-evidence-"+method)
			s7ReadAndSave(t, client, run, agentwire.CallRequest{
				Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress,
				Arguments: commandJSON(t, map[string]string{"issue": issue}),
			}, title)
			s7Exec(t, db, `update going_runs set lease_ends_at = clock_timestamp() + interval '2 seconds' where id = $1`, id)
			held.armed.Store(true)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			frames := []agentwire.Frame{{Name: "block", Data: json.RawMessage(`{}`)}}
			answer := make(chan error, 1)
			go func() {
				var err error
				switch method {
				case "step":
					_, err = client.Step(ctx, agentwire.StepRequest{
						Run: id, LeaseToken: run.LeaseToken, Step: 2, Kind: agentwire.StepModel,
						Body: json.RawMessage(`{}`), Frames: frames,
					})
				case "frames":
					_, err = client.Frames(ctx, agentwire.FramesRequest{Run: id, LeaseToken: run.LeaseToken, Frames: frames})
				case "call":
					_, err = client.Call(ctx, agentwire.CallRequest{
						Run: id, LeaseToken: run.LeaseToken, Kind: agentwire.KindBlock,
						Block: json.RawMessage(`{"kind":"metric","title":"Issues","steps":[{"step":1,"call":1}],"chain":[{"op":"count"}],"field":"count"}`),
					})
				}
				answer <- err
			}()
			select {
			case <-held.reached:
			case err := <-answer:
				t.Fatalf("publication returned before the saved evidence check: %v", err)
			case <-ctx.Done():
				t.Fatal("publication did not reach the saved evidence check")
			}
			writer := workerTLSWithdrawProject(t, ctx, db, served, "VAULT")
			defer writer.Rollback(context.WithoutCancel(ctx))
			if _, err := writer.Exec(ctx, `select pg_sleep_until(lease_ends_at) from going_runs where id = $1`, id); err != nil {
				t.Fatal(err)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			held.let()
			err := <-answer
			workerTLSRequireRefusalEnd(t, db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
			workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
		})
	}
	t.Run("local_reply_checks_evidence_with_invalid_clarification", func(t *testing.T) {
		t.Parallel()
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
		const marker = "Private dock schedule"
		issue := workerTLSProjectIssue(t, mux, db, served, "VAULT", marker, true)
		id, _ := workerTLSQueueAs(t, mux, db, served, commandWitnessAlice, "Read the dock schedule")
		client, _, stop := s7Socket(t, served)
		defer stop()
		run := s7Claim(t, client, id, "local-evidence-clarification")
		s7ReadAndSave(t, client, run, agentwire.CallRequest{
			Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress,
			Arguments: commandJSON(t, map[string]string{"issue": issue}),
		}, marker)
		writer := workerTLSWithdrawProject(t, t.Context(), db, served, "VAULT")
		defer writer.Rollback(context.WithoutCancel(t.Context()))
		workerTLSRequireWriter(t, "withdraw saved read access", writer.Commit(t.Context()))
		_, err := client.Step(t.Context(), agentwire.StepRequest{Run: id, LeaseToken: run.LeaseToken, Step: 2,
			Kind: agentwire.StepModel, Body: json.RawMessage(`{"sourced_prose_used":{},"clarification":"wrong type"}`),
			Frames: []agentwire.Frame{{Name: "reply", Data: commandJSON(t, map[string]string{"text": marker})}},
		})
		if got := s7Replies(t, db, id); got != "" {
			t.Errorf("local reply published withdrawn evidence: %q", got)
		}
		workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
	})
}

func TestS7PrivateWorkerTLSWaitingPlanRequiresGrant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		revoke    bool
		wantState string
	}{
		{name: "live-grant", wantState: agentwire.StateWaiting},
		{name: "ended-grant", revoke: true, wantState: agentwire.StateStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createTestIssue(t, mux, "FERRY", "Original ferry label")
			id, _ := s7SignedInQueue(t, mux, db, served, e4PlanWords)
			listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
			client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
			run := s7Claim(t, client, id, "private-tls-waiting-plan")
			workerTLSProposeRename(t, client, run, issue, "Rename to departure times")
			if got := workerTLSReadRun(t, db, id).state; got != "working" {
				t.Fatalf("run before End is %q, want working", got)
			}
			if tc.revoke {
				removed, err := db.Pool.Exec(t.Context(), `delete from going_run_grants where run_id = $1`, id)
				if err != nil || removed.RowsAffected() != 1 {
					t.Fatalf("remove the run grant: %s, %v", removed, err)
				}
			}

			err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: run.LeaseToken, State: agentwire.StateWaiting})
			if got := workerTLSReadRun(t, db, id).state; got != tc.wantState {
				t.Errorf("run after End is %q, want %q", got, tc.wantState)
			}
			if tc.revoke {
				workerTLSRequireCode(t, err, agentwire.CodeGrantEnded)
				workerTLSRequireRefusalEnd(t, db, client, run, agentwire.StateStopped, agentwire.CodeGrantEnded)
			} else if err != nil {
				t.Fatalf("park the waiting plan with a live grant: %v", err)
			}
		})
	}
}

func TestS7PrivateWorkerTLSApprovedWriteRequiresProjectAccess(t *testing.T) {
	t.Parallel()
	t.Run("approved_create_and_publication_lock_order", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		parent := createTestIssue(t, w.alice, commandWitnessProject, "Work to split")
		id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "Split the work"}, ""))
		client := workerTLSClientFor(t, w.server)
		claimed := s7Claim(t, client, id, "approved-create-lock-order")
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: id, LeaseToken: claimed.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan,
			Proposal: &agentwire.PlanProposal{Summary: "Split the work", Changes: []agentwire.PlanChange{{
				Tool: "dispatch_issue", Arguments: commandJSON(t, map[string]string{
					"project": commandWitnessProject, "parent": parent, "title": "Split work",
				}),
			}}},
		})
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			t.Fatalf("propose the split: %+v, %v", answer, err)
		}
		path := commandBarRuns + "/" + id
		plan := w.readPlan(t, path)
		requireCommandStatus(t, "approve the split", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		run, step := claimCommandRows(t, client, plan.Run, []int{0})
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		reachedCreate, startCreate := make(chan struct{}), make(chan struct{})
		canonical := w.server.goingWrites
		writes := http.NewServeMux()
		writes.HandleFunc("/", func(out http.ResponseWriter, req *http.Request) {
			close(reachedCreate)
			select {
			case <-startCreate:
				canonical.ServeHTTP(out, req)
			case <-req.Context().Done():
			}
		})
		w.server.goingWrites = writes
		type outcome struct {
			answer agentwire.CallAnswer
			err    error
		}
		sent := make(chan outcome, 1)
		row := run.Rows[0]
		go func() {
			answer, err := client.Call(ctx, agentwire.CallRequest{
				Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindRoute,
				Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
			})
			sent <- outcome{answer: answer, err: err}
		}()
		select {
		case <-reachedCreate:
		case got := <-sent:
			t.Fatalf("approved write returned before reaching create: status %d, error %v", got.answer.Status, got.err)
		case <-ctx.Done():
			t.Fatal("approved write did not reach create")
		}
		holder, err := w.db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.WithoutCancel(ctx))
		if err := goingrun.LockLease(ctx, holder, run.ID, run.LeaseToken); err != nil {
			t.Fatal(err)
		}
		close(startCreate)
		storetest.WaitForLockWaiters(t, holder, 1)
		listener := &AgentListener{s: w.server}
		if err := listener.confirmWorkerPublication(ctx, holder, run.ID, run.LeaseToken); err != nil {
			t.Errorf("confirm publication beside the approved create: %v", err)
			_ = holder.Rollback(context.WithoutCancel(ctx))
		} else {
			workerTLSRequireWriter(t, "publication", holder.Commit(ctx))
		}
		got := <-sent
		if got.err != nil || got.answer.Status != http.StatusCreated || got.answer.Cut {
			t.Fatalf("approved create beside publication: status %d, cut %t, error %v", got.answer.Status, got.answer.Cut, got.err)
		}
	})
	t.Run("stale_row_refresh", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		const original, marker = "Original private dock name", "Private dock name after approval"
		issue := createTestIssue(t, w.bob, commandWitnessProject, original)
		s7Exec(t, w.db, `update projects set visibility = 'private', owner = $1 where key = $2`, commandWitnessBob, commandWitnessProject)
		seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", commandWitnessProject)
		id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: e4PlanWords}, ""))
		path := commandBarRuns + "/" + id
		listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
		client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
		run := s7Claim(t, client, id, "private-tls-stale-row")
		workerTLSProposeRename(t, client, run, issue, "Approved dock name")
		plan := w.readPlan(t, path)
		requireCommandStatus(t, "approve the private rename", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		run, step := claimCommandRows(t, client, id, []int{0})
		requireCommandStatus(t, "edit the issue after approval", dispatchRequest(t, w.bob, http.MethodPatch,
			"/api/v2/issues/"+issue, map[string]string{"title": marker}, ""), http.StatusOK)

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		holder, err := w.db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.WithoutCancel(ctx))
		if _, err := holder.Exec(ctx, `select 1 from going_runs where id = $1 for no key update`, id); err != nil {
			t.Fatal(err)
		}
		resolved := make(chan error, 1)
		row := run.Rows[0]
		go func() {
			_, err := client.Call(ctx, agentwire.CallRequest{
				Run: id, LeaseToken: run.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindRoute,
				Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
			})
			resolved <- err
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		tag, err := holder.Exec(ctx, `delete from project_access
			where project_key = $1 and principal_kind = 'person' and principal = $2`, commandWitnessProject, commandWitnessAlice)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("revoke the reader's access while refresh waits for the run lock: %s %v", tag, err)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		callErr := <-resolved
		var state, shown string
		err = w.db.Pool.QueryRow(t.Context(), `select state, shown::text from going_plan_rows
			where run_id = $1 and plan = $2 and row = 0`, id, plan.Number).Scan(&state, &shown)
		if err != nil {
			t.Fatal(err)
		}
		if state != "approved" || !strings.Contains(shown, original) || strings.Contains(shown, marker) {
			t.Errorf("after the reader lost access the row was %s and showed %s, want the original approved observation", state, shown)
		}
		workerTLSRequireCode(t, callErr, agentwire.CodeWriteNotApproved)
	})
	for _, name := range []string{"refresh_expires_during_park", "approved_landing_expires_during_write", "approved_landing_retains_expiring_lease", "refresh_retains_lease_on_refusal", "finish_retains_lease_on_refusal"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			const original, approved, changed = "Original dock name", "Approved dock name", "Changed dock name"
			issue := createTestIssue(t, w.alice, commandWitnessProject, original)
			id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: e4PlanWords}, ""))
			client := workerTLSClientFor(t, w.server)
			run := s7Claim(t, client, id, name)
			workerTLSProposeRename(t, client, run, issue, approved)
			path := commandBarRuns + "/" + id
			plan := w.readPlan(t, path)
			requireCommandStatus(t, "approve the rename", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			run, step := claimCommandRows(t, client, id, []int{0})
			row := run.Rows[0]
			request := agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			wantTitle := original
			var err error
			reason := goingGrantSignInExpired
			if name == "refresh_expires_during_park" || name == "approved_landing_expires_during_write" || name == "approved_landing_retains_expiring_lease" {
				target := "before insert on going_plan_landings for each row"
				if name == "refresh_expires_during_park" {
					requireCommandStatus(t, "change the approved issue", dispatchRequest(t, w.alice, http.MethodPatch,
						"/api/v2/issues/"+issue, map[string]string{"title": changed}, ""), http.StatusOK)
					wantTitle = changed
					target = "before update of state on going_runs for each row when (new.state = 'waiting')"
				}
				runColumn := "new.run_id"
				if name == "refresh_expires_during_park" {
					runColumn = "new.id"
				}
				s7Exec(t, w.db, `create function await_approved_write_expiry() returns trigger language plpgsql as $$
					begin
						perform pg_sleep_until((select expires_at from going_run_grants where run_id = `+runColumn+`));
						return new;
					end $$`)
				s7Exec(t, w.db, `create trigger await_approved_write_expiry `+target+` execute function await_approved_write_expiry()`)
				s7Exec(t, w.db, `update going_run_grants set expires_at = clock_timestamp() + interval '2 seconds' where run_id = $1`, id)
				if name == "approved_landing_retains_expiring_lease" {
					s7Exec(t, w.db, `update going_runs set lease_ends_at = (select expires_at from going_run_grants where run_id = $1) where id = $1`, id)
				}
				_, err = client.Call(ctx, request)
			} else {
				reason = agentwire.CodeGrantEnded
				writer, writeErr := w.db.Pool.Begin(ctx)
				if writeErr != nil {
					t.Fatal(writeErr)
				}
				defer writer.Rollback(context.WithoutCancel(ctx))
				if _, err := writer.Exec(ctx, `delete from going_run_grants where run_id = $1`, id); err != nil {
					t.Fatal(err)
				}
				s7Exec(t, w.db, `update going_runs set lease_ends_at = clock_timestamp() + interval '2 seconds' where id = $1`, id)
				listener := &AgentListener{s: w.server, private: &privateWorker{}}
				settled := make(chan error, 1)
				go func() {
					if name == "refresh_retains_lease_on_refusal" {
						settled <- listener.refreshGoingRow(ctx, request, plan, 0)
					} else {
						settled <- listener.finishGoingCall(ctx, request, goingplan.Landing{Plan: plan.Number, Row: 0, Step: step, Call: 1}, "failed")
					}
				}()
				storetest.WaitForLockWaiters(t, writer, 1)
				if _, err := writer.Exec(ctx, `select pg_sleep_until(lease_ends_at) from going_runs where id = $1`, id); err != nil {
					t.Fatal(err)
				}
				workerTLSRequireWriter(t, "grant withdrawal", writer.Commit(ctx))
				err = <-settled
			}
			var title, rowState string
			var landings int
			if check := w.db.Pool.QueryRow(t.Context(), `select i.title, r.state,
				(select count(*) from going_plan_landings where run_id = r.run_id)
				from issues i, going_plan_rows r where i.key = $1 and r.run_id = $2 and r.plan = $3 and r.row = 0`,
				issue, id, plan.Number).Scan(&title, &rowState, &landings); check != nil {
				t.Fatal(check)
			}
			if title != wantTitle || rowState != "approved" || landings != 0 {
				t.Errorf("refused write changed the issue or approval: title=%q, row=%s, landings=%d", title, rowState, landings)
			}
			workerTLSRequireRefusalEnd(t, w.db, client, run, agentwire.StateStopped, reason)
			workerTLSRequireCode(t, err, agentwire.CodeGrantEnded)
		})
	}
	for _, name := range []string{
		"approved_landing_shared_cookie_expires",
		"approved_landing_shared_cookie_expires_after_statement_error",
		"unix_approved_landing_shared_cookie_expires",
		"unix_approved_landing_shared_cookie_expires_after_statement_error",
		"finish_shared_cookie_expires",
		"plan_changed_with_live_authority",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original dock name")
			id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: e4PlanWords}, ""))
			transport := "tls"
			kind, unix := strings.CutPrefix(name, "unix_")
			if unix {
				transport = "unix"
			}
			client := workerReleaseTestClient(t, w.server, transport)
			run := s7Claim(t, client, id, name)
			workerTLSProposeRename(t, client, run, issue, "Approved dock name")
			path := commandBarRuns + "/" + id
			plan := w.readPlan(t, path)
			requireCommandStatus(t, "approve the rename", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			run, step := claimCommandRows(t, client, id, []int{0})
			row := run.Rows[0]
			request := agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
			before := w.issues(t)

			var sameCookie bool
			if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(g.kind = 'sign_in' and p.approver_kind = g.kind
				and p.approver_generation = g.generation and p.approver_expires_at = g.expires_at, false)
				from going_run_grants g join going_plans p using (run_id) where g.run_id = $1 and p.plan = $2`,
				id, plan.Number).Scan(&sameCookie); err != nil || !sameCookie {
				t.Fatalf("run and approval do not share a cookie: %v", err)
			}
			planChanged := name == "plan_changed_with_live_authority"
			change := `perform pg_sleep_until((select expires_at from going_run_grants where run_id = new.run_id));`
			if planChanged {
				change = `update going_plan_rows set state = 'waiting'
					where run_id = new.run_id and plan = new.plan and row = new.row;`
			} else if kind == "approved_landing_shared_cookie_expires_after_statement_error" {
				change += ` raise exception 'cannot record the plan landing';`
			}
			s7Exec(t, w.db, `create sequence landing_attempted`)
			s7Exec(t, w.db, `create function interrupt_plan_landing() returns trigger language plpgsql as $$
				begin
					perform nextval('landing_attempted');
					`+change+`
					return new;
				end $$`)
			s7Exec(t, w.db, `create trigger interrupt_plan_landing before insert on going_plan_landings
				for each row execute function interrupt_plan_landing()`)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			if !planChanged {
				s7Exec(t, w.db, `with grant_expiry as (
					update going_run_grants set expires_at = clock_timestamp() + interval '2 seconds'
					where run_id = $1 returning expires_at
				), approval_expiry as (
					update going_plans set approver_expires_at = (select expires_at from grant_expiry)
					where run_id = $1 and plan = $2
				)
				update going_runs set lease_ends_at = (select expires_at from grant_expiry) where id = $1`, id, plan.Number)
			}
			var callErr error
			if strings.HasPrefix(kind, "approved_landing_") {
				_, callErr = client.Call(ctx, request)
			} else {
				listener := &AgentListener{s: w.server, private: &privateWorker{}}
				callErr = listener.finishGoingCall(ctx, request, goingplan.Landing{Plan: plan.Number, Row: 0, Step: step, Call: 1}, "failed")
			}
			var attempted bool
			if err := w.db.Pool.QueryRow(t.Context(), `select is_called from landing_attempted`).Scan(&attempted); err != nil || !attempted {
				t.Fatalf("call did not attempt to record the landing: %v (call error: %v)", err, callErr)
			}
			w.unchanged(t, before)
			var rowState string
			var landings int
			if err := w.db.Pool.QueryRow(t.Context(), `select state,
				(select count(*) from going_plan_landings where run_id = r.run_id)
				from going_plan_rows r where run_id = $1 and plan = $2 and row = 0`,
				id, plan.Number).Scan(&rowState, &landings); err != nil {
				t.Fatal(err)
			}
			if rowState != "approved" || landings != 0 {
				t.Errorf("refused landing left row state %q and %d landings, want approved and zero", rowState, landings)
			}
			if !planChanged {
				workerTLSRequireRefusalEnd(t, w.db, client, run, agentwire.StateStopped, goingGrantSignInExpired)
				workerTLSRequireCode(t, callErr, agentwire.CodeGrantEnded)
				return
			}
			refusal := goingWorkerError(agentwire.CallCall, id, callErr)
			workerTLSRequireCode(t, refusal, agentwire.CodeCallFailed)
			if !strings.Contains(refusal.Message, "the plan row is no longer approved") {
				t.Errorf("changed plan returned %q, want the plan row refusal", refusal.Message)
			}
			if got := workerTLSReadRun(t, w.db, id); got.state != "working" || got.ends != 0 {
				t.Errorf("changed plan left run %+v, want working with no end", got)
			}
			const reason = "Worker finished after the plan changed"
			if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: run.LeaseToken, State: agentwire.StateDone, Reason: reason}); err != nil {
				t.Fatalf("worker could not end the run after the plan changed: %v", err)
			}
			if got := workerTLSReadRun(t, w.db, id); got.state != agentwire.StateDone || got.endState != agentwire.StateDone || got.ends != 1 || got.reason != reason {
				t.Errorf("worker End left run %+v, want one done end with reason %q", got, reason)
			}
		})
	}
	w := newCommandWitness(t)
	const original, revised = "Original private ferry label", "Approved private ferry label"
	issue := createTestIssue(t, w.bob, commandWitnessProject, original)
	s7Exec(t, w.db, `update projects set visibility = 'private', owner = $1 where key = $2`, commandWitnessBob, commandWitnessProject)
	seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", commandWitnessProject)
	created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: e4PlanWords}, "")
	id := s7CreatedRun(t, created)
	path := commandBarRuns + "/" + id
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	run := s7Claim(t, client, id, "private-tls-propose-write")
	workerTLSProposeRename(t, client, run, issue, revised)
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the private rename", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)

	run, step := claimCommandRows(t, client, id, []int{0})
	row := run.Rows[0]
	call := agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
	before := w.issues(t)
	removed, err := w.db.Pool.Exec(t.Context(), `delete from project_access
		where project_key = $1 and principal_kind = 'person' and principal = $2`, commandWitnessProject, commandWitnessAlice)
	if err != nil || removed.RowsAffected() != 1 {
		t.Fatalf("remove Alice's access to the private project: %s, %v", removed, err)
	}
	_, err = client.Call(t.Context(), call)
	w.unchanged(t, before)
	workerTLSRequireCode(t, err, agentwire.CodeWriteNotApproved)

	seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", commandWitnessProject)
	answer, err := client.Call(t.Context(), call)
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("approved write after project access was restored: status=%d cut=%t error=%v", answer.Status, answer.Cut, err)
	}
	var title string
	if err := w.db.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, issue).Scan(&title); err != nil || title != revised {
		t.Fatalf("private issue title after the approved write = %q, %v; want %q", title, err, revised)
	}
}

func TestS7PrivateWorkerTLSRevokedPublication(t *testing.T) {
	t.Parallel()
	for _, beforeRelease := range []bool{true, false} {
		name := "issue_relationship_revoked_before_publication"
		if beforeRelease {
			name = "issue_relationship_revoked_before_release"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			parent := workerTLSProjectIssue(t, mux, db, served, "OPEN", "Public ferry", false)
			blocker := workerTLSProjectIssue(t, mux, db, served, "VAULT", "Private blocker", true)
			s7Exec(t, db, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, parent, blocker)
			id, _ := workerTLSQueueAs(t, mux, db, served, commandWitnessAlice, "Read the ferry issue")
			client := workerTLSClientFor(t, served)
			run := s7Claim(t, client, id, name)
			rendered, release := make(chan []byte, 1), make(chan struct{})
			if beforeRelease {
				original := served.agentReads
				served.agentReads = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					original.ServeHTTP(w, r)
					rendered <- bytes.Clone(w.(*goingAgentResponse).body.Bytes())
					select {
					case <-release:
					case <-r.Context().Done():
					}
				})
			}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			type result struct {
				answer agentwire.CallAnswer
				err    error
			}
			got := make(chan result, 1)
			request := agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress,
				Step: 1, Call: 1, Arguments: commandJSON(t, map[string]string{"issue": parent})}
			go func() {
				answer, err := client.Call(ctx, request)
				got <- result{answer, err}
			}()
			var body []byte
			if beforeRelease {
				select {
				case body = <-rendered:
				case <-ctx.Done():
					t.Fatal("issue response did not reach the release boundary")
				}
			} else {
				first := <-got
				if first.err != nil || first.answer.Status != http.StatusOK || first.answer.Cut {
					t.Fatalf("initial read = %+v, %v", first.answer, first.err)
				}
				body = first.answer.Body
			}
			var relation struct {
				BlockedBy []string `json:"blocked_by"`
			}
			if err := json.Unmarshal(body, &relation); err != nil || !slices.Equal(relation.BlockedBy, []string{blocker}) {
				t.Fatalf("fixture rendered blocked_by = %v, %v. Want %s", relation.BlockedBy, err, blocker)
			}
			writer := workerTLSWithdrawProject(t, ctx, db, served, "VAULT")
			defer writer.Rollback(context.WithoutCancel(ctx))
			workerTLSRequireWriter(t, "revoke blocker access", writer.Commit(ctx))
			close(release)
			if beforeRelease {
				answer := <-got
				if len(answer.answer.Body) != 0 {
					t.Errorf("released %d bytes of stale issue detail", len(answer.answer.Body))
				}
				workerTLSRequireCode(t, answer.err, agentwire.CodeCallRefused)
			} else {
				workerTLSRequireCode(t, workerTLSText(ctx, client, run, blocker), agentwire.CodeCallRefused)
			}
			workerTLSRequireRefusalEnd(t, db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
		})
	}
	t.Run("read_release_after_revocation", func(t *testing.T) {
		t.Parallel()
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
		issue := workerTLSProjectIssue(t, mux, db, served, "VAULT", "Private passenger list", true)
		id, _ := workerTLSQueueAs(t, mux, db, served, commandWitnessAlice, "Read the passenger list")
		client := workerTLSClientFor(t, served)
		run := s7Claim(t, client, id, "read-release-after-revocation")
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		writer := workerTLSWithdrawProject(t, ctx, db, served, "VAULT")
		defer writer.Rollback(context.WithoutCancel(ctx))
		body := make(chan agentwire.CallAnswer, 1)
		sent := make(chan error, 1)
		args := commandJSON(t, map[string]string{"issue": issue})
		go func() {
			got, err := client.Call(ctx, agentwire.CallRequest{
				Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: 1, Tool: agentwire.ReadProgress,
				Kind: agentwire.KindRoute, Arguments: args,
			})
			body <- got
			sent <- err
		}()
		waited := workerTLSWaitWhileLocked(t, ctx, writer, 1, sent)
		workerTLSRequireWriter(t, "access writer", writer.Commit(ctx))
		if !waited.answered {
			waited.err = <-sent
		}
		if got := <-body; len(got.Body) != 0 {
			t.Errorf("released a response body after access withdrawal: %d bytes", len(got.Body))
		}
		var saved int
		if err := db.Pool.QueryRow(ctx, `select count(*) from going_run_sources where run_id = $1`, id).Scan(&saved); err != nil || saved != 0 {
			t.Errorf("saved %d sources for the withheld read: %v", saved, err)
		}
		workerTLSRequireCode(t, waited.err, agentwire.CodeCallRefused)
	})
	t.Run("refresh_after_revocation", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.bob, commandWitnessProject, "Private launch timetable")
		s7Exec(t, w.db, `update projects set visibility = 'private', owner = $1 where key = $2`, commandWitnessBob, commandWitnessProject)
		seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", commandWitnessProject)
		id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: e4PlanWords}, ""))
		client := workerTLSClientFor(t, w.server)
		run := s7Claim(t, client, id, "refresh-after-revocation")
		workerTLSProposeRename(t, client, run, issue, "Rename the launch timetable")
		path := commandBarRuns + "/" + id
		plan := w.readPlan(t, path)
		requireCommandStatus(t, "approve the rename", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		run, step := claimCommandRows(t, client, id, []int{0})
		requireCommandStatus(t, "create a stale observation", dispatchRequest(t, w.bob, http.MethodPatch, "/api/v2/issues/"+issue,
			map[string]string{"title": "Private new timetable"}, ""), http.StatusOK)
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		writer := workerTLSWithdrawProject(t, ctx, w.db, w.server, commandWitnessProject)
		defer writer.Rollback(context.WithoutCancel(ctx))
		row := run.Rows[0]
		sent := make(chan error, 1)
		go func() {
			_, err := client.Call(ctx, agentwire.CallRequest{
				Run: id, LeaseToken: run.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindRoute,
				Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
			})
			sent <- err
		}()
		waited := workerTLSWaitWhileLocked(t, ctx, writer, 1, sent)
		workerTLSRequireWriter(t, "access writer", writer.Commit(ctx))
		if !waited.answered {
			waited.err = <-sent
		}
		var state, before string
		err := w.db.Pool.QueryRow(ctx, `select state, shown->'before'->>'title' from going_plan_rows
			where run_id = $1 and plan = $2 and row = 0`, id, plan.Number).Scan(&state, &before)
		if err != nil || state != "approved" || before != "Private launch timetable" {
			t.Errorf("refreshed row = %s, %q, %v", state, before, err)
		}
		workerTLSRequireCode(t, waited.err, agentwire.CodeWriteNotApproved)
	})
	t.Run("related_plan_observation_after_revocation", func(t *testing.T) {
		t.Parallel()
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
		issue := workerTLSProjectIssue(t, mux, db, served, "OPEN", "Public route", false)
		other := workerTLSProjectIssue(t, mux, db, served, "VAULT", "Private blocker", true)
		added := createProjectIssue(t, mux, "OPEN", "New blocker", "")
		s7Exec(t, db, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, issue, other)
		id, _ := workerTLSQueueAs(t, mux, db, served, commandWitnessAlice, e4PlanWords)
		client := workerTLSClientFor(t, served)
		run := s7Claim(t, client, id, "related-plan-observation")
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan,
			Proposal: &agentwire.PlanProposal{Summary: "Add a blocker", Changes: []agentwire.PlanChange{{
				Tool: "dispatch_issue_blocker_add", Arguments: commandJSON(t, map[string]any{"issue": issue, "blocked_by": []string{added}}),
			}}},
		})
		var plan agentwire.PlanAnswer
		if err != nil || answer.Status != http.StatusOK || answer.Cut || json.Unmarshal(answer.Body, &plan) != nil || len(plan.Rows) != 1 {
			t.Fatalf("read one plan observation: status %d, error %v", answer.Status, err)
		}
		e4RequireBlockers(t, "private worker observation", plan.Rows[0].Now, other)
		accessWrite(t, db, "withdraw access to the observed blocker", func(tx pgx.Tx) error {
			return workerTLSRemoveProjectAccess(t.Context(), tx, served, "VAULT")
		})
		workerTLSRequireCode(t, workerTLSText(t.Context(), client, run, other), agentwire.CodeCallRefused)
	})
	for _, deadline := range []struct{ name, reason string }{
		{"cookie_expires_during_publication", goingGrantSignInExpired},
		{"token_expires_during_publication", goingGrantTokenExpired},
		{"iap_expires_during_publication", goingGrantSignInExpired},
	} {
		t.Run(deadline.name, func(t *testing.T) {
			t.Parallel()
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			id, _ := s7SignedInQueue(t, mux, db, served, "Read the timetable")
			client := workerTLSClientFor(t, served)
			run := s7Claim(t, client, id, deadline.name)
			s7Exec(t, db, `create function await_publication_expiry() returns trigger language plpgsql as $$
				begin
					if new.name = 'text' then
						perform pg_sleep_until((select case when g.kind = 'iap' then transaction_timestamp() + interval '2 seconds'
							else coalesce(g.expires_at, token.expires_at) end
							from going_run_grants g left join agent_tokens token on token.id = g.token_id where g.run_id = new.run_id));
					end if;
					return new;
				end $$`)
			s7Exec(t, db, `create trigger await_publication_expiry before insert on going_run_events
				for each row execute function await_publication_expiry()`)
			if deadline.reason == goingGrantTokenExpired {
				s7Exec(t, db, `with token as (
					insert into agent_tokens (owner, name, token_hash, prefix, expires_at)
					values ('alice', 'expiry control', 'expiry-control'::bytea, 'probe', clock_timestamp() + interval '2 seconds')
					returning id
				) update going_run_grants set kind = 'token', token_id = token.id, generation = null, expires_at = null
					from token where run_id = $1`, id)
			} else if deadline.name == "iap_expires_during_publication" {
				s7Exec(t, db, `update going_runs set level = 'fast', budget_used = '{"working_ms":88000}' where id = $1`, id)
				s7Exec(t, db, `update going_run_grants set kind = 'iap', generation = null, expires_at = null where run_id = $1`, id)
			} else {
				s7Exec(t, db, `update going_run_grants set expires_at = clock_timestamp() + interval '2 seconds' where run_id = $1`, id)
			}
			err := workerTLSText(t.Context(), client, run, "Text must not commit after the deadline")
			var textRows int
			if readErr := db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1 and name = 'text'`, id).Scan(&textRows); readErr != nil || textRows != 0 {
				t.Errorf("committed %d text rows: %v", textRows, readErr)
			}
			workerTLSRequireCode(t, err, agentwire.CodeGrantEnded)
			workerTLSRequireRefusalEnd(t, db, client, run, agentwire.StateStopped, deadline.reason)
		})
	}
	t.Run("renew_refreshes_lapsed_membership", func(t *testing.T) {
		t.Parallel()
		w, issuer := newRenewableCommandWitness(t)
		id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
			goingRunInput{Words: "Read the timetable"}, ""))
		const instance = "renew-refreshes-membership"
		client := workerTLSClientFor(t, w.server)
		run := s7Claim(t, client, id, instance)
		tag, err := w.db.Pool.Exec(t.Context(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, commandWitnessAlice)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("age the membership confirmation: %s, %v", tag, err)
		}
		before := issuer.Refreshes()
		answer, err := client.Renew(t.Context(), agentwire.RenewRequest{
			Instance: instance, Leases: []agentwire.Lease{{Run: id, LeaseToken: run.LeaseToken}},
		})
		if err != nil || len(answer.Renewed) != 1 || len(answer.Stopped)+len(answer.Lost) != 0 ||
			answer.Renewed[0].Run != id || !answer.Renewed[0].EndsAt.After(run.LeaseEndsAt) {
			t.Fatalf("renewal with lapsed membership = %+v, %v", answer, err)
		}
		if got := issuer.Refreshes() - before; got != 1 {
			t.Errorf("issuer refreshes during renewal = %d, want 1", got)
		}
		if got := workerTLSReadRun(t, w.db, id); got.state != "working" || got.ends != 0 {
			t.Errorf("renewed run = %+v, want working with no terminal event", got)
		}
	})
	for _, method := range []string{"chat", "renew"} {
		t.Run(method+"_ends_revoked_run", func(t *testing.T) {
			t.Parallel()
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			id, _ := s7SignedInQueue(t, mux, db, served, "Read the timetable")
			listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, func(context.Context) (string, error) { return workerChatCanary, nil })
			client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
			run := s7Claim(t, client, id, method)
			s7Exec(t, db, `delete from going_run_grants where run_id = $1`, id)
			lease := agentwire.Lease{Run: id, LeaseToken: run.LeaseToken}
			if method == "chat" {
				token, err := client.Chat(t.Context(), lease)
				workerTLSRequireCode(t, err, agentwire.CodeGrantEnded)
				if token != "" {
					t.Fatal("the revoked worker got a chat credential")
				}
			} else {
				renewed, err := client.Renew(t.Context(), agentwire.RenewRequest{Instance: method, Leases: []agentwire.Lease{lease}})
				if err != nil || !slices.Equal(renewed.Lost, []string{id}) {
					t.Fatalf("renew with withdrawn grant = %+v, %v", renewed, err)
				}
			}
			workerTLSRequireRefusalEnd(t, db, client, run, agentwire.StateStopped, agentwire.CodeGrantEnded)
		})
	}
	t.Run("large_roster_publication", func(t *testing.T) {
		t.Parallel()
		envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/sessions" {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, "[]")
		}))
		testcleanup.Add(t, envoy.Close)
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: envoy.URL})
		createInteractionIssue(t, mux, "FERRY", "Ferry route", "")
		s7Exec(t, db, `insert into issues (key, project_key, number, title, claimed_by, claimed_at, created_by, rank)
			select 'FERRY-' || i, 'FERRY', i, 'Ferry', '{"kind":"session","id":"ses_many_ferries"}',
				now(), '{"kind":"user","id":"alice"}', 'R' || i from generate_series(100, 239) i`)
		id, _ := s7SignedInQueue(t, mux, db, served, "Read the roster")
		client := workerTLSClientFor(t, served)
		run := s7Claim(t, client, id, "large-roster-publication")
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: 1, Tool: agentwire.ReadRoster, Kind: agentwire.KindRoute,
		})
		var roster goingRoster
		if err != nil || answer.Status != http.StatusOK || answer.Cut || json.Unmarshal(answer.Body, &roster) != nil ||
			len(roster.Sessions) != 1 || len(roster.Sessions[0].Claims) != 140 {
			t.Fatalf("large roster did not return its 140 claims: status %d, cut %t, error %v", answer.Status, answer.Cut, err)
		}
		if err := workerTLSText(t.Context(), client, run, "The roster is still visible"); err != nil {
			t.Fatalf("publish from the unchanged roster: %v", err)
		}
	})
	for _, route := range []string{"step", "frames", "end", "call"} {
		t.Run("preflight_"+route, func(t *testing.T) {
			t.Parallel()
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			id, _ := s7SignedInQueue(t, mux, db, served, "Read the ferry timetable")
			client := workerTLSClientFor(t, served)
			run := s7Claim(t, client, id, "preflight-"+route)
			s7Exec(t, db, `delete from going_run_grants where run_id = $1`, id)
			const marker = "Worker-owned reason"
			var err error
			switch route {
			case "step":
				_, err = client.Step(t.Context(), agentwire.StepRequest{
					Run: id, LeaseToken: run.LeaseToken, Step: 1, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: marker,
				})
			case "frames":
				_, err = client.Frames(t.Context(), agentwire.FramesRequest{
					Run: id, LeaseToken: run.LeaseToken, Frames: []agentwire.Frame{{Name: "block", Data: json.RawMessage(`{}`)}},
				})
			case "end":
				err = client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: run.LeaseToken, State: agentwire.StateFailed, Reason: marker})
			case "call":
				_, err = client.Call(t.Context(), agentwire.CallRequest{
					Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindRoute, Tool: "dispatch_whoami",
				})
			}
			workerTLSRequireCode(t, err, agentwire.CodeGrantEnded)
			workerTLSRequireRefusalEnd(t, db, client, run, agentwire.StateStopped, agentwire.CodeGrantEnded)
		})
	}
	t.Run("refusal_retains_expiring_lease", func(t *testing.T) {
		t.Parallel()
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
		id, _ := s7SignedInQueue(t, mux, db, served, "Read the ferry timetable")
		client := workerTLSClientFor(t, served)
		run := s7Claim(t, client, id, "refusal-retains-expiring-lease")
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		writer, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback(context.WithoutCancel(ctx))
		if _, err := writer.Exec(ctx, `delete from going_run_grants where run_id = $1`, id); err != nil {
			t.Fatal(err)
		}
		s7Exec(t, db, `update going_runs set lease_ends_at = clock_timestamp() + interval '2 seconds' where id = $1`, id)
		answer := make(chan error, 1)
		go func() { answer <- workerTLSText(ctx, client, run, "Worker-owned text") }()
		storetest.WaitForLockWaiters(t, writer, 1)
		if _, err := writer.Exec(ctx, `select pg_sleep_until(lease_ends_at) from going_runs where id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if err := writer.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		workerTLSRequireCode(t, <-answer, agentwire.CodeGrantEnded)
		workerTLSRequireRefusalEnd(t, db, client, run, agentwire.StateStopped, agentwire.CodeGrantEnded)
	})
	for _, name := range []string{"plan_observation", "plan_observation_replay"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			const title = "Private ferry boarding timetable"
			issue := workerTLSProjectIssue(t, mux, db, served, "VAULT", title, true)
			id, _ := workerTLSQueueAs(t, mux, db, served, commandWitnessAlice, e4PlanWords)
			client := workerTLSClientFor(t, served)
			run := s7Claim(t, client, id, name)
			req := agentwire.CallRequest{
				Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan,
				Proposal: &agentwire.PlanProposal{Summary: "Rename the timetable", Changes: []agentwire.PlanChange{e4Rename(t, issue, "Boarding schedule")}},
			}
			observe := func() {
				t.Helper()
				got, err := client.Call(t.Context(), req)
				var plan agentwire.PlanAnswer
				if err != nil || got.Status != http.StatusOK || got.Cut || json.Unmarshal(got.Body, &plan) != nil ||
					len(plan.Rows) != 1 || !bytes.Contains(plan.Rows[0].Now, []byte(title)) {
					t.Fatalf("plan call did not issue current title %q: %+v, %v", title, plan, err)
				}
			}
			observe()
			if name == "plan_observation_replay" {
				s7Exec(t, db, `delete from going_run_sources where run_id = $1`, id)
				observe()
			}
			accessWrite(t, db, "remove access to the observation", func(tx pgx.Tx) error {
				return workerTLSRemoveProjectAccess(t.Context(), tx, served, "VAULT")
			})
			workerTLSRequireCode(t, workerTLSText(t.Context(), client, run, title), agentwire.CodeCallRefused)
			workerTLSRequireRefusalEnd(t, db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
		})
	}
	for _, name := range []string{
		"roster_projection_after_access_loss", "priorities_after_demotion",
		"revocation_during_publication", "visible_turns_private", "demotion_during_publication",
		"roster_after_revocation", "cross_project_revocation", "lock_order_no_cycle",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workerTLSAccessPublication(t, name)
		})
	}
	t.Run("planner_page_withdrawn_before_release", func(t *testing.T) {
		t.Parallel()
		held := newHeldStatement(t, access.VisibleProjectsSQL)
		db := storetest.Reopened(t, storetest.Open(t), func(conf *pgxpool.Config) {
			conf.ConnConfig.Tracer = held
		})
		w := newCookieCommandWitness(t, db, false)
		issue := createTestIssue(t, w.bob, commandWitnessProject, "Private timetable")
		s7Exec(t, db, `update projects set visibility = 'private', owner = $1 where key = $2`, commandWitnessBob, commandWitnessProject)
		seedMember(t, db, w.server.deps, commandWitnessAlice, "full", commandWitnessProject)
		id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{
			Words: "Assign this issue to me.", Line: agentwire.LineDo, Context: &goingContextInput{Issue: issue},
		}, ""))
		client := workerTLSClientFor(t, w.server)
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		type result struct {
			answer agentwire.ClaimAnswer
			err    error
		}
		got := make(chan result, 1)
		held.armed.Store(true)
		go func() {
			answer, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "planner-page-withdrawn"})
			got <- result{answer, err}
		}()
		select {
		case <-held.reached:
		case <-ctx.Done():
			t.Fatal("claim did not reach the page visibility check")
		}
		writer := workerTLSWithdrawProject(t, ctx, db, w.server, commandWitnessProject)
		defer writer.Rollback(context.WithoutCancel(ctx))
		workerTLSRequireWriter(t, "withdraw page access", writer.Commit(ctx))
		held.let()
		answer := <-got
		if answer.answer.Run != nil && len(answer.answer.Run.Context) > 0 {
			t.Errorf("claim released the page after withdrawal: %s", answer.answer.Run.Context)
		}
		assertNoPlannerReleasedSources(t, db, id)
		workerTLSRequireCode(t, answer.err, agentwire.CodeCallRefused)
	})
	t.Run("planner_candidate_child_withdrawn_before_release", func(t *testing.T) {
		t.Parallel()
		held := newHeldStatement(t, "select candidate.key from unnest($1::text[]) as candidate(key)")
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{tracer: held})
		parent := workerTLSProjectIssue(t, mux, db, served, "OPEN", "Public parent", false)
		child := workerTLSProjectIssue(t, mux, db, served, "VAULT", "Private child", true)
		s7Exec(t, db, `update issues set parent_key = $1 where key = $2`, parent, child)
		id, _ := workerTLSQueueAs(t, mux, db, served, commandWitnessAlice, e4PlanWords)
		client := workerTLSClientFor(t, served)
		run := s7Claim(t, client, id, "planner-child-withdrawn")
		original := served.agentReads
		served.agentReads = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			original.ServeHTTP(w, r)
			if r.URL.Path == "/api/v2/issues/"+parent {
				held.armed.Store(true)
			}
		})
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		type result struct {
			answer agentwire.CallAnswer
			err    error
		}
		got := make(chan result, 1)
		request := agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: 1,
			Kind: agentwire.KindIssueCandidates, Tool: "dispatch_read",
			Arguments: commandJSON(t, map[string]string{"ref": "dispatch://" + parent + "/children"})}
		go func() {
			answer, err := client.Call(ctx, request)
			got <- result{answer, err}
		}()
		select {
		case <-held.reached:
		case <-ctx.Done():
			t.Fatal("candidate read did not reach the release boundary")
		}
		writer := workerTLSWithdrawProject(t, ctx, db, served, "VAULT")
		defer writer.Rollback(context.WithoutCancel(ctx))
		workerTLSRequireWriter(t, "withdraw child access", writer.Commit(ctx))
		held.let()
		answer := <-got
		if len(answer.answer.Body) != 0 {
			t.Errorf("candidate call released data after withdrawal: child %s present=%t", child, bytes.Contains(answer.answer.Body, []byte(child)))
		}
		assertNoPlannerReleasedSources(t, db, id)
		workerTLSRequireCode(t, answer.err, agentwire.CodeCallRefused)
		workerTLSRequireRefusalEnd(t, db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
	})
	t.Run("planner_page_source", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.bob, commandWitnessProject, "Private ferry timetable")
		s7Exec(t, w.db, `update projects set visibility = 'private', owner = $1 where key = $2`, commandWitnessBob, commandWitnessProject)
		seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", commandWitnessProject)
		id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{
			Words: "Assign this issue to me.", Line: agentwire.LineDo, Context: &goingContextInput{Issue: issue},
		}, ""))
		client := workerTLSClientFor(t, w.server)
		run := s7Claim(t, client, id, "planner-page-source")
		var page struct{ Issue string }
		if err := json.Unmarshal(run.Context, &page); err != nil || page.Issue != issue {
			t.Fatalf("claim context = %s, want issue %s: %v", run.Context, issue, err)
		}
		accessWrite(t, w.db, "remove access to the planner page", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(t.Context(), tx, w.server.deps.Events, commandWitnessProject, access.PrincipalPerson,
				commandWitnessAlice, model.BrowserActor(commandWitnessBob))
			return err
		})
		workerTLSRequireCode(t, workerTLSText(t.Context(), client, run, issue), agentwire.CodeCallRefused)
		workerTLSRequireRefusalEnd(t, w.db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
	})
	t.Run("candidate_view_refused", func(t *testing.T) {
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
		issue := createInteractionIssue(t, mux, "OPEN", "Ferry timetable", "").Key
		id, _ := s7SignedInQueue(t, mux, db, served, e4PlanWords)
		listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
		client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
		run := s7Claim(t, client, id, "candidate-view-refusal")
		req := agentwire.CallRequest{
			Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindIssueCandidates,
			Tool: "dispatch_read", Arguments: commandJSON(t, map[string]string{"issue": issue}),
		}
		if answer, err := client.Call(t.Context(), req); err != nil || answer.Status != http.StatusOK || answer.Cut {
			t.Fatalf("read the candidate issue without a selector: status=%d cut=%t err=%v", answer.Status, answer.Cut, err)
		}
		req.Call++
		req.Arguments = commandJSON(t, map[string]string{"issue": issue, "view": "plan"})
		answer, err := client.Call(t.Context(), req)
		if len(answer.Body) != 0 {
			t.Errorf("the plan view returned ordinary issue detail: %s", answer.Body)
		}
		workerTLSRequireCode(t, err, agentwire.CodeBadRequest)
	})
	t.Run("clarification_sign_in_expires_before_commit", func(t *testing.T) {
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
		id, _ := s7SignedInQueue(t, mux, db, served, e4PlanWords)
		listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
		client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
		run := s7Claim(t, client, id, "clarification-sign-in-expiry")
		s7Exec(t, db, `create function wait_for_planner_sign_in_expiry() returns trigger language plpgsql as $$
			begin
				perform pg_sleep_until((select expires_at from going_run_grants where run_id = new.run_id));
				return new;
			end $$`)
		s7Exec(t, db, `create trigger wait_for_planner_sign_in_expiry before insert on going_run_steps
			for each row execute function wait_for_planner_sign_in_expiry()`)
		s7Exec(t, db, `update going_run_grants set expires_at = clock_timestamp() + interval '2 seconds' where run_id = $1`, id)
		const words = "Which ferry do you mean?"
		_, err := client.Step(t.Context(), agentwire.StepRequest{
			Run: id, LeaseToken: run.LeaseToken, Step: 1, Kind: agentwire.StepModel,
			Body: json.RawMessage(`{"clarification":true}`), Note: words,
			Frames: []agentwire.Frame{{Name: "reply", Data: commandJSON(t, map[string]string{"text": words})}},
		})
		if got := s7Replies(t, db, id); got != "" {
			t.Errorf("published a clarification after sign-in expiry: %q", got)
		}
		var count int
		if err := db.Pool.QueryRow(t.Context(), `select count(*) from going_run_steps where run_id = $1`, id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Errorf("saved %d steps after sign-in expiry, want zero", count)
		}
		workerTLSRequireCode(t, err, agentwire.CodeGrantEnded)
	})
	t.Run("clarification_composes", func(t *testing.T) {
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
		const marker = "Private boarding procedure"
		issue := createInteractionIssue(t, mux, "VAULT", marker, "").Key
		s7Exec(t, db, `update projects set visibility = 'private', owner = 'bob' where key = 'VAULT'`)
		s7Exec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by)
			values ('VAULT', 'person', 'alice', '{"kind":"user","id":"bob"}')`)
		id, _ := s7SignedInQueue(t, mux, db, served, e4PlanWords)
		listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
		client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
		run := s7Claim(t, client, id, "clarification-source-confirmation")
		publish := func(step int, words string) error {
			_, err := client.Step(t.Context(), agentwire.StepRequest{
				Run: id, LeaseToken: run.LeaseToken, Step: step, Kind: agentwire.StepModel,
				Body: json.RawMessage(`{"clarification":true}`), Note: words,
				Frames: []agentwire.Frame{{Name: "reply", Data: commandJSON(t, map[string]string{"text": words})}},
			})
			return err
		}
		const original = "Which ferry do you mean?"
		if err := publish(1, original); err != nil || s7Replies(t, db, id) != original {
			t.Fatalf("the signed-in planner could not publish its initial clarification: %v", err)
		}
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: id, LeaseToken: run.LeaseToken, Step: 2, Call: 1, Kind: agentwire.KindRoute,
			Tool: agentwire.ReadProgress, Arguments: commandJSON(t, map[string]string{"issue": issue}),
		})
		if err != nil || answer.Status != http.StatusOK || answer.Cut || !bytes.Contains(answer.Body, []byte(marker)) {
			t.Fatalf("read the private clarification source: status=%d cut=%t err=%v", answer.Status, answer.Cut, err)
		}
		tag, err := db.Pool.Exec(t.Context(), `delete from project_access where project_key = 'VAULT' and principal_kind = 'person' and principal = 'alice'`)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("remove the clarification source's access: %s %v", tag, err)
		}
		err = publish(2, marker)
		if got := s7Replies(t, db, id); got != original {
			t.Errorf("clarification after loss of access changed stored replies to %q", got)
		}
		workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
	})
	t.Run("candidate_read_source", func(t *testing.T) {
		t.Run("child", func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			const marker = "Private candidate child"
			child := createInteractionIssue(t, mux, "VAULT", marker, "").Key
			parent := createInteractionIssue(t, mux, "OPEN", "Public candidate parent", "").Key
			requireCommandStatus(t, "attach the cross-project child", dispatchRequest(t, mux, http.MethodPatch,
				"/api/v2/issues/"+child, map[string]string{"parent": parent}, "alice"), http.StatusOK)
			s7Exec(t, db, `update projects set visibility = 'private', owner = 'bob' where key = 'VAULT'`)
			s7Exec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by)
				values ('VAULT', 'person', 'alice', '{"kind":"user","id":"bob"}')`)
			id, _ := s7SignedInQueue(t, mux, db, served, e4PlanWords)
			listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
			client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
			run := s7Claim(t, client, id, "candidate-child-source")
			request := agentwire.CallRequest{
				Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindIssueCandidates,
				Tool: "dispatch_read", Arguments: commandJSON(t, map[string]string{"issue": parent}),
			}
			if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK || answer.Cut || bytes.Contains(answer.Body, []byte(marker)) {
				t.Fatalf("candidate detail should return the public parent without the private child: %+v, %v", answer, err)
			}
			request.Call++
			request.Arguments = commandJSON(t, map[string]string{"ref": "dispatch://" + parent + "/children"})
			if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK || !answer.CompleteChildren || !bytes.Contains(answer.Body, []byte(marker)) {
				t.Fatalf("the child projection did not return the private child: %+v, %v", answer, err)
			}
			tag, err := db.Pool.Exec(t.Context(), `delete from project_access where project_key = 'VAULT' and principal_kind = 'person' and principal = 'alice'`)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("remove the child's project access: %s %v", tag, err)
			}
			request.Call++
			if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK || answer.CompleteChildren || bytes.Contains(answer.Body, []byte(marker)) {
				t.Fatalf("public parent should remain visible with the private child omitted: %+v, %v", answer, err)
			}
			_, err = client.Frames(t.Context(), agentwire.FramesRequest{Run: id, LeaseToken: run.LeaseToken,
				Frames: []agentwire.Frame{{Name: "reply", Data: commandJSON(t, map[string]string{"text": marker})}},
			})
			if got := s7Replies(t, db, id); strings.Contains(got, marker) {
				t.Errorf("reply exposed the revoked child: %q", got)
			}
			workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
		})
		t.Run("people", func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			const first, second = "first-fixture@example.com", "second-fixture@example.com"
			seedPeople(t, db, first, second)
			id, _ := s7SignedInQueue(t, mux, db, served, e4PlanWords)
			listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
			client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
			run := s7Claim(t, client, id, "candidate-people-source")
			for index, email := range []string{first, second} {
				answer, err := client.Call(t.Context(), agentwire.CallRequest{
					Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: index + 1, Kind: agentwire.KindPeopleCandidates,
					Arguments: commandJSON(t, map[string]any{"query": " " + strings.ToUpper(email) + " ", "limit": 1}),
				})
				var people []directoryPerson
				if err != nil || answer.Status != http.StatusOK || answer.Cut || json.Unmarshal(answer.Body, &people) != nil || len(people) != 1 || people[0].Email != email {
					t.Fatalf("one directory match for %q: %+v, %v", email, answer, err)
				}
			}
			tag, err := db.Pool.Exec(t.Context(), `delete from people where email = $1`, second)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("remove the second directory match: %s %v", tag, err)
			}
			_, err = client.Frames(t.Context(), agentwire.FramesRequest{Run: id, LeaseToken: run.LeaseToken,
				Frames: []agentwire.Frame{{Name: "reply", Data: commandJSON(t, map[string]string{"text": second})}},
			})
			if got := s7Replies(t, db, id); strings.Contains(got, second) {
				t.Errorf("reply exposed the removed second match: %q", got)
			}
			workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
		})
	})
	t.Run("transaction_local_source", func(t *testing.T) {
		t.Parallel()
		one := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		})
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{store: one})
		const title = "Public ferry schedule"
		issue := createInteractionIssue(t, mux, "DEMO", title, "").Key
		id, _ := s7SignedInQueue(t, mux, db, served, "Read the ferry schedule")
		listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
		client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
		run := s7Claim(t, client, id, "single-publication-connection")
		publish := func(text string) {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			_, err := client.Frames(ctx, agentwire.FramesRequest{
				Run: run.ID, LeaseToken: run.LeaseToken, Frames: []agentwire.Frame{{
					Name: "text", Data: commandJSON(t, map[string]string{"text": text}),
				}},
			})
			if err != nil {
				t.Fatalf("publish %q with one database connection: %v", text, err)
			}
			var count int
			err = db.Pool.QueryRow(ctx, `select count(*) from going_run_events
				where run_id = $1 and name = 'text' and data->>'text' = $2`, run.ID, text).Scan(&count)
			if err != nil || count != 1 {
				t.Fatalf("stored %q in %d text events, want one: %v", text, count, err)
			}
		}
		publish("Reading the schedule")
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: run.ID, LeaseToken: run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress,
			Step: 1, Call: 1, Arguments: commandJSON(t, map[string]string{"issue": issue}),
		})
		if err != nil || answer.Status != http.StatusOK || answer.Cut || !bytes.Contains(answer.Body, []byte(title)) {
			t.Fatalf("read schedule: status=%d cut=%t err=%v", answer.Status, answer.Cut, err)
		}
		publish(title)
	})
	t.Run("roster_publication", func(t *testing.T) {
		t.Parallel()
		envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/sessions" {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, "[]")
		}))
		testcleanup.Add(t, envoy.Close)
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: envoy.URL})
		id, _ := s7SignedInQueue(t, mux, db, served, "Read the roster")
		listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
		client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
		run := s7Claim(t, client, id, "roster-publication")
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: run.ID, LeaseToken: run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster, Step: 1, Call: 1,
		})
		if err != nil || answer.Status != http.StatusOK || answer.Cut || !bytes.Contains(answer.Body, []byte(`"total":0`)) {
			t.Fatalf("read empty roster: status=%d cut=%t body=%s err=%v", answer.Status, answer.Cut, answer.Body, err)
		}
		var count int
		err = db.Pool.QueryRow(t.Context(), `select count(*) from going_run_sources
			where run_id = $1 and tool = $2`, run.ID, agentwire.ReadRoster).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("recorded %d roster sources, want one: %v", count, err)
		}
		if err := client.End(t.Context(), agentwire.EndRequest{
			Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone,
		}); err != nil {
			t.Fatalf("finish after reading the roster: %v", err)
		}
		if got := workerTLSReadRun(t, db, id); got.state != "done" || got.ends != 1 {
			t.Fatalf("run after reading the roster = %+v, want one done result", got)
		}
	})
	t.Run("continued_turn_source", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		const marker = "Private ferry maintenance journal"
		private := createTestIssue(t, w.bob, commandWitnessProject, marker)
		public := createTestIssue(t, w.alice, "OPEN", "Public ferry timetable")
		s7Exec(t, w.db, `update projects set visibility = 'private', owner = $1 where key = $2`, commandWitnessBob, commandWitnessProject)
		seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", commandWitnessProject)
		id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
			goingRunInput{Words: "Read the ferry timetable"}, ""))
		listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
		client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
		prior := s7Claim(t, client, id, "continued-turn-source")
		s7ReadAndSave(t, client, prior, agentwire.CallRequest{
			Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress,
			Arguments: commandJSON(t, map[string]string{"issue": public}),
		}, "Public ferry timetable")
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: id, LeaseToken: prior.LeaseToken, Step: 1, Call: 2, Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress,
			Arguments: commandJSON(t, map[string]string{"issue": private}),
		})
		if err != nil || answer.Status != http.StatusOK || answer.Cut || !bytes.Contains(answer.Body, []byte(marker)) {
			t.Fatalf("read the private source of the note: status=%d cut=%t err=%v", answer.Status, answer.Cut, err)
		}
		if _, err := client.Step(t.Context(), agentwire.StepRequest{
			Run: id, LeaseToken: prior.LeaseToken, Step: 2, Kind: agentwire.StepModel,
			Body: json.RawMessage(`{"sourced_prose_used":{}}`), Note: marker,
		}); err != nil {
			t.Fatal(err)
		}
		if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: prior.LeaseToken, State: agentwire.StateDone}); err != nil {
			t.Fatal(err)
		}
		next := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
			goingRunInput{Words: "Continue with the timetable", Continues: id}, ""))
		continued := s7Claim(t, client, next, "continued-turn-source")
		if len(continued.Turns) != 1 || continued.Turns[0].Run != id || !slices.Equal(continued.Turns[0].Notes, []string{marker}) {
			t.Fatalf("the continued run did not receive the note from the first turn: %+v", continued.Turns)
		}
		tag, err := w.db.Pool.Exec(t.Context(), `delete from project_access
			where project_key = $1 and principal_kind = 'person' and principal = $2`, commandWitnessProject, commandWitnessAlice)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("revoke the note's private source after the claim: %s %v", tag, err)
		}
		_, refused := client.Frames(t.Context(), agentwire.FramesRequest{
			Run: next, LeaseToken: continued.LeaseToken,
			Frames: []agentwire.Frame{{Name: "text", Data: commandJSON(t, map[string]string{"text": marker})}},
		})
		var count int
		err = w.db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events
			where run_id = $1 and data->>'text' = $2`, next, marker).Scan(&count)
		if err != nil || count != 0 {
			t.Errorf("continued run stored %d events quoting the note after access ended: %v", count, err)
		}
		workerTLSRequireCode(t, refused, agentwire.CodeCallRefused)
	})
	for _, path := range []string{
		"frameless_step", "text_frame", "terminal_reason", "reply_without_recorded_read", "plan_summary", "park_grant_race",
		"denied_worker_not_stuck",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			const marker = "Private ferry maintenance schedule"
			issue := createInteractionIssue(t, mux, "HIDE", marker, "").Key
			s7Exec(t, db, `update projects set visibility = 'private', owner = 'bob' where key = 'HIDE'`)
			s7Exec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by)
				values ('HIDE', 'person', 'alice', '{"kind":"user","id":"bob"}')`)
			var target string
			words := "Read progress"
			if path == "plan_summary" || path == "park_grant_race" {
				words = e4PlanWords
				target = createTestIssue(t, mux, "FERRY", "Public ferry label")
			}
			id, sessions := s7SignedInQueue(t, mux, db, served, words)
			listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
			client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
			run := s7Claim(t, client, id, "private-tls-revoked-publication")
			read := agentwire.CallRequest{
				Run: id, LeaseToken: run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress,
				Step: 1, Call: 1, Arguments: commandJSON(t, map[string]string{"issue": issue}),
			}
			answer, err := client.Call(t.Context(), read)
			if err != nil || answer.Status != http.StatusOK || answer.Cut || !bytes.Contains(answer.Body, []byte(marker)) {
				t.Fatalf("authorized read did not return the marker: status=%d cut=%t err=%v", answer.Status, answer.Cut, err)
			}
			if path == "frameless_step" || path == "text_frame" || path == "terminal_reason" {
				s7SaveRead(t, client, run, read.Tool, read.Arguments, answer.Body, marker)
			}
			if path != "park_grant_race" {
				removed, err := db.Pool.Exec(t.Context(), `delete from project_access
					where project_key = 'HIDE' and principal_kind = 'person' and principal = 'alice'`)
				if err != nil || removed.RowsAffected() != 1 {
					t.Fatalf("revoke project access: %s %v", removed, err)
				}
				read.Call++
				answer, err := client.Call(t.Context(), read)
				if err != nil || answer.Status != http.StatusNotFound {
					t.Fatalf("read after revocation: status=%d err=%v, want 404", answer.Status, err)
				}
			}

			frameData := commandJSON(t, map[string]string{"text": marker})
			var publishErr error
			switch path {
			case "frameless_step":
				_, publishErr = client.Step(t.Context(), agentwire.StepRequest{
					Run: id, LeaseToken: run.LeaseToken, Step: 2, Kind: agentwire.StepModel,
					Body: frameData, Note: marker, Whole: frameData,
				})
			case "text_frame", "reply_without_recorded_read", "denied_worker_not_stuck":
				name := "text"
				if path == "reply_without_recorded_read" {
					name = "reply"
				}
				_, publishErr = client.Frames(t.Context(), agentwire.FramesRequest{
					Run: id, LeaseToken: run.LeaseToken, Frames: []agentwire.Frame{{Name: name, Data: frameData}},
				})
				if path == "denied_worker_not_stuck" {
					workerTLSRequireCode(t, publishErr, agentwire.CodeCallRefused)
					got := workerTLSReadRun(t, db, id)
					if got.state != "failed" || got.ends != 1 || got.endState != "failed" || got.reason != agentwire.CodeCallRefused {
						t.Errorf("run after publication refusal = %+v, want one server-owned CALL_REFUSED end", got)
					}
					retry := client.End(t.Context(), agentwire.EndRequest{
						Run: id, LeaseToken: run.LeaseToken, State: agentwire.StateFailed, Reason: marker,
					})
					workerTLSRequireCode(t, retry, agentwire.CodeStaleLease)
					if after := workerTLSReadRun(t, db, id); after != got {
						t.Errorf("worker's fallback changed server-owned result from %+v to %+v", got, after)
					}
				}
			case "terminal_reason":
				publishErr = client.End(t.Context(), agentwire.EndRequest{
					Run: id, LeaseToken: run.LeaseToken, State: agentwire.StateFailed, Reason: marker,
				})
			case "plan_summary":
				_, publishErr = client.Call(t.Context(), agentwire.CallRequest{
					Run: id, LeaseToken: run.LeaseToken, Kind: agentwire.KindPlan, Step: 2, Call: 1,
					Proposal: &agentwire.PlanProposal{Summary: marker, Changes: []agentwire.PlanChange{e4Rename(t, target, marker)}},
				})
			case "park_grant_race":
				workerTLSProposeRename(t, client, run, target, "Renamed public ferry label")
				publishErr = workerTLSParkAfterGrantRevoked(t, db, client, run, marker)
				if got := workerTLSReadRun(t, db, id); got.state != "stopped" || got.ends != 1 || got.reason != agentwire.CodeGrantEnded {
					t.Errorf("run after the grant was revoked during confirmation = %+v, want one server-owned GRANT_ENDED end", got)
				}
			}

			var leaked string
			if err := db.Pool.QueryRow(t.Context(), `
				select concat_ws(', ',
					case when exists (select 1 from going_run_steps s
						where s.run_id = r.id and s.step > 1 and strpos(to_jsonb(s)::text, $2) > 0) then 'step' end,
					case when strpos(r.stop_reason, $2) > 0 then 'stop reason' end,
					case when exists (select 1 from going_plans p
						where p.run_id = r.id and strpos(to_jsonb(p)::text, $2) > 0) then 'plan' end,
					case when exists (select 1 from going_plan_rows p
						where p.run_id = r.id and strpos(to_jsonb(p)::text, $2) > 0) then 'plan row' end,
					case when exists (select 1 from going_run_events e
						where e.run_id = r.id and strpos(e.data::text, $2) > 0) then 'run event' end)
				from going_runs r where r.id = $1`, id, marker).Scan(&leaked); err != nil {
				t.Fatal(err)
			}
			if leaked != "" {
				t.Errorf("private marker reached storage after revocation: %s", leaked)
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
			runURL := origin + commandBarRuns + "/" + id
			if workerTLSReadRun(t, db, id).ends == 0 {
				stop := newDispatchRequest(t, http.MethodPut, runURL+"/state", map[string]string{"state": "stopped"}, "")
				stop.AddCookie(cookie)
				stop.Header.Set("Origin", origin)
				stopped := httptest.NewRecorder()
				mux.ServeHTTP(stopped, stop)
				requireCommandStatus(t, "end the run so the stream finishes replaying", stopped, http.StatusOK)
			}
			stream := newDispatchRequest(t, http.MethodGet, runURL+"/events", nil, "")
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			stream.AddCookie(cookie)
			received := httptest.NewRecorder()
			mux.ServeHTTP(received, stream.WithContext(ctx))
			if received.Code != http.StatusOK || !strings.Contains(received.Body.String(), "event: end\n") {
				t.Fatalf("run stream did not replay through the terminal event: %d %s", received.Code, received.Body)
			}
			if strings.Contains(received.Body.String(), marker) {
				t.Error("private marker reached the run stream after revocation")
			}
			switch path {
			case "park_grant_race":
				workerTLSRequireCode(t, publishErr, agentwire.CodeGrantEnded)
			case "terminal_reason":
				if publishErr == nil {
					break
				}
				fallthrough
			default:
				workerTLSRequireCode(t, publishErr, agentwire.CodeCallRefused)
			}
		})
	}
}

func workerTLSQueueAs(t *testing.T, mux http.Handler, db *store.Store, served *server, login, words string) (string, *peoplestore.PgSessionStore) {
	t.Helper()
	sessions := peoplestore.NewPgSessionStore(db.Pool)
	generation, err := sessions.EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	served.deps.Identity = identity.CookieIdentity{Sessions: sessions, SigningKey: testSigningKey}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	origin := served.deps.Origins.Canonical()
	req := newDispatchRequest(t, http.MethodPost, origin+commandBarRuns, goingRunInput{Words: words}, "")
	req.AddCookie(cookie)
	req.Header.Set("Origin", origin)
	result := httptest.NewRecorder()
	mux.ServeHTTP(result, req)
	return s7CreatedRun(t, result), sessions
}

func assertNoPlannerReleasedSources(t *testing.T, db *store.Store, run string) {
	t.Helper()
	var count int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from going_run_sources where run_id = $1`, run).Scan(&count); err != nil || count != 0 {
		t.Errorf("withheld planner read recorded %d sources, %v", count, err)
	}
}

func workerTLSClientFor(t *testing.T, served *server) agentwire.Client {
	t.Helper()
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
	return newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
}

func workerTLSText(ctx context.Context, client agentwire.Client, run *agentwire.ClaimedRun, text string) error {
	body, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return err
	}
	_, err = client.Frames(ctx, agentwire.FramesRequest{
		Run: run.ID, LeaseToken: run.LeaseToken, Frames: []agentwire.Frame{{Name: "text", Data: body}},
	})
	return err
}

func workerTLSRequireRefusalEnd(t *testing.T, db *store.Store, client agentwire.Client, run *agentwire.ClaimedRun, state, reason string) {
	t.Helper()
	got := workerTLSReadRun(t, db, run.ID)
	if got.state != state || got.endState != state || got.reason != reason || got.ends != 1 {
		t.Errorf("run after refusal = %+v, want one %s end with reason %q", got, state, reason)
	}
	fallback := client.End(t.Context(), agentwire.EndRequest{
		Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateFailed, Reason: "Worker-owned reason",
	})
	workerTLSRequireCode(t, fallback, agentwire.CodeStaleLease)
	if after := workerTLSReadRun(t, db, run.ID); after != got {
		t.Errorf("fallback changed the server-owned end from %+v to %+v", got, after)
	}
}

func workerTLSProjectIssue(t *testing.T, mux http.Handler, db *store.Store, served *server, project, title string, private bool) string {
	t.Helper()
	issue := createInteractionIssue(t, mux, project, title, "").Key
	s7Exec(t, db, `update projects set owner = $2 where key = $1`, project, commandWitnessBob)
	seedMember(t, db, served.deps, commandWitnessAlice, "full", "")
	if private {
		accessWrite(t, db, "make "+project+" private and admit Alice", func(tx pgx.Tx) error {
			by := model.BrowserActor(commandWitnessBob)
			if _, _, err := access.SetVisibility(t.Context(), tx, served.deps.Events, project, model.ProjectPrivate, by); err != nil {
				return err
			}
			_, _, err := access.AddPrincipal(t.Context(), tx, served.deps.Events, project, access.PrincipalPerson, commandWitnessAlice, by)
			return err
		})
	}
	return issue
}

func workerTLSRemoveProjectAccess(ctx context.Context, tx pgx.Tx, served *server, project string) error {
	_, _, err := access.RemovePrincipal(ctx, tx, served.deps.Events, project, access.PrincipalPerson, commandWitnessAlice, model.BrowserActor(commandWitnessBob))
	return err
}

func workerTLSAccessPublication(t *testing.T, name string) {
	t.Helper()
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "[]")
	}))
	testcleanup.Add(t, envoy.Close)
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: envoy.URL})
	const title, project, secondProject = "Complete ferry timetable", "VAULT", "WHARF"
	roster := name == "roster_projection_after_access_loss" || name == "roster_after_revocation"
	priorities := name == "priorities_after_demotion" || name == "demotion_during_publication"
	private := name == "revocation_during_publication" || name == "cross_project_revocation" || roster
	issue := workerTLSProjectIssue(t, mux, db, served, project, title, private)
	var other string
	if roster || name == "cross_project_revocation" || name == "lock_order_no_cycle" {
		other = workerTLSProjectIssue(t, mux, db, served, secondProject, "Secondary ferry timetable", private)
	}
	if roster {
		s7Exec(t, db, `insert into session_projects_filled default values on conflict do nothing`)
		s7Exec(t, db, `insert into session_projects (session_id, project_key) values ('ses_ferry_claim', $1)`, secondProject)
		s7Exec(t, db, `update issues set claimed_by = '{"kind":"session","id":"ses_ferry_claim"}', claimed_at = now() where key = $1`, issue)
	}
	id, _ := workerTLSQueueAs(t, mux, db, served, commandWitnessAlice, "Read the ferry timetable")
	client := workerTLSClientFor(t, served)
	run := s7Claim(t, client, id, name)
	read := func(call int, tool string, args json.RawMessage, markers ...string) {
		t.Helper()
		got, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: call, Kind: agentwire.KindRoute, Tool: tool, Arguments: args,
		})
		if err != nil || got.Status != http.StatusOK || got.Cut || len(got.Body) == 0 {
			t.Fatalf("read %s: status=%d cut=%t body=%s err=%v", tool, got.Status, got.Cut, got.Body, err)
		}
		for _, marker := range markers {
			if !bytes.Contains(got.Body, []byte(marker)) {
				t.Fatalf("read %s body %s omitted %q", tool, got.Body, marker)
			}
		}
	}
	switch {
	case roster:
		read(1, agentwire.ReadRoster, nil, "ses_ferry_claim", issue)
		if err := workerTLSText(t.Context(), client, run, "The published roster still grants access"); err != nil {
			t.Fatalf("publish while the issued roster remains visible: %v", err)
		}
	case priorities:
		read(1, "dispatch_priorities", nil)
	default:
		if name == "cross_project_revocation" {
			read(1, agentwire.ReadProgress, commandJSON(t, map[string]string{"issue": other}), "Secondary ferry timetable")
		}
		read(2, agentwire.ReadProgress, commandJSON(t, map[string]string{"issue": issue}), title)
	}
	marker := title
	if roster {
		marker = "ses_ferry_claim holds " + issue
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	change := func(tx pgx.Tx) error {
		switch name {
		case "visible_turns_private":
			_, _, err := access.SetVisibility(ctx, tx, served.deps.Events, project, model.ProjectPrivate, model.BrowserActor(commandWitnessBob))
			return err
		case "priorities_after_demotion", "demotion_during_publication", "lock_order_no_cycle":
			_, err := access.SetMemberKind(ctx, tx, commandWitnessAlice, model.MemberRestricted)
			return err
		case "cross_project_revocation", "roster_projection_after_access_loss":
			return workerTLSRemoveProjectAccess(ctx, tx, served, secondProject)
		default:
			return workerTLSRemoveProjectAccess(ctx, tx, served, project)
		}
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.WithoutCancel(ctx))
	if name == "lock_order_no_cycle" {
		finishRaces := workerTLSParallelGrantWriters(t, ctx, mux, db, served, client)
		if err := store.LockOwner(ctx, writer, store.ProjectOwner(secondProject)); err != nil {
			t.Fatal(err)
		}
		restricted := make(chan error, 1)
		go func() {
			tx, err := db.Pool.Begin(ctx)
			if err == nil {
				defer tx.Rollback(context.WithoutCancel(ctx))
				err = change(tx)
				if err == nil {
					err = tx.Commit(ctx)
				}
			}
			restricted <- err
		}()
		storetest.WaitForLockWaiters(t, writer, 1)
		held, probeErr := store.TryLockOwners(ctx, writer, store.ProjectOwner(project))
		if probeErr != nil || len(held) != 0 {
			t.Fatalf("restriction must hold %s before waiting on %s: acquired %v, error %v", project, secondProject, held, probeErr)
		}
		err = workerTLSPublishWhileLocked(t, ctx, writer, 2, client, run, marker)
		workerTLSRequireWriter(t, "restriction", <-restricted)
		finishRaces()
	} else {
		if err := change(writer); err != nil {
			t.Fatalf("run the access writer: %v", err)
		}
		if name == "roster_projection_after_access_loss" || name == "priorities_after_demotion" {
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			err = workerTLSText(ctx, client, run, marker)
		} else {
			err = workerTLSPublishWhileLocked(t, ctx, writer, 1, client, run, marker)
		}
	}
	var leaked int
	if checkErr := db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events
		where run_id = $1 and name = 'text' and data->>'text' = $2`, id, marker).Scan(&leaked); checkErr != nil || leaked != 0 {
		t.Errorf("access change left %d copies of %q in the run stream: %v", leaked, marker, checkErr)
	}
	workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
	workerTLSRequireRefusalEnd(t, db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
}

func workerTLSParallelGrantWriters(t *testing.T, ctx context.Context, mux http.Handler, db *store.Store, served *server, client agentwire.Client) func() {
	t.Helper()
	deleteID, _ := workerTLSQueueAs(t, mux, db, served, commandWitnessAlice, "Read the ferry schedule")
	deleting := s7Claim(t, client, deleteID, "grant-deleted-during-publication")
	signOutID, sessions := workerTLSQueueAs(t, mux, db, served, commandWitnessBob, e4PlanWords)
	signingOut := s7Claim(t, client, signOutID, "sign-out-during-publication")
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
		return tx
	}
	grant := begin()
	if _, err := grant.Exec(ctx, `delete from going_run_grants where run_id = $1`, deleteID); err != nil {
		t.Fatal(err)
	}
	grantAnswer := make(chan error, 1)
	go func() { grantAnswer <- workerTLSText(ctx, client, deleting, "Grant deletion must win") }()
	storetest.WaitForLockWaiters(t, grant, 1)

	session := begin()
	if _, err := session.Exec(ctx, `select 1 from user_sessions where login = $1 for update`, commandWitnessBob); err != nil {
		t.Fatal(err)
	}
	signedOut := make(chan error, 1)
	go func() { signedOut <- sessions.RevokeSessions(ctx, commandWitnessBob) }()
	storetest.WaitForLockWaiters(t, session, 1)
	signOutAnswer := make(chan error, 1)
	go func() {
		_, err := client.Step(ctx, agentwire.StepRequest{
			Run: signOutID, LeaseToken: signingOut.LeaseToken, Step: 1, Kind: agentwire.StepModel,
			Body:   json.RawMessage(`{"clarification":true}`),
			Frames: []agentwire.Frame{{Name: "reply", Data: json.RawMessage(`{"text":"Which ferry?"}`)}},
		})
		signOutAnswer <- err
	}()
	finishedEarly := workerTLSWaitWhileLocked(t, ctx, session, 2, signOutAnswer)
	return func() {
		t.Helper()
		workerTLSRequireWriter(t, "grant deletion", grant.Commit(ctx))
		workerTLSRequireWriter(t, "sign-out gate", session.Commit(ctx))
		workerTLSRequireWriter(t, "sign-out", <-signedOut)
		workerTLSRequireCode(t, <-grantAnswer, agentwire.CodeGrantEnded)
		workerTLSRequireRefusalEnd(t, db, client, deleting, agentwire.StateStopped, agentwire.CodeGrantEnded)
		err := finishedEarly.err
		if !finishedEarly.answered {
			err = <-signOutAnswer
		}
		if reply := s7Replies(t, db, signOutID); reply != "" {
			t.Errorf("the signed-out worker published %q", reply)
		}
		workerTLSRequireCode(t, err, agentwire.CodeGrantEnded)
		workerTLSRequireRefusalEnd(t, db, client, signingOut, agentwire.StateStopped, goingGrantSessionEnded)
	}
}

func workerTLSRequireWriter(t *testing.T, writer string, err error) {
	t.Helper()
	var sqlError interface{ SQLState() string }
	if errors.As(err, &sqlError) && sqlError.SQLState() == "40P01" {
		t.Fatalf("%s deadlocked: %v", writer, err)
	}
	if err != nil {
		t.Fatalf("%s failed: %v", writer, err)
	}
}

func workerTLSWithdrawProject(t *testing.T, ctx context.Context, db *store.Store, served *server, project string) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := workerTLSRemoveProjectAccess(ctx, tx, served, project); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		t.Fatal(err)
	}
	return tx
}

func workerTLSPublishWhileLocked(t *testing.T, ctx context.Context, writer pgx.Tx, waiters int, client agentwire.Client, run *agentwire.ClaimedRun, marker string) error {
	t.Helper()
	answer := make(chan error, 1)
	go func() { answer <- workerTLSText(ctx, client, run, marker) }()
	got := workerTLSWaitWhileLocked(t, ctx, writer, waiters, answer)
	workerTLSRequireWriter(t, "access writer commit", writer.Commit(ctx))
	if got.answered {
		return got.err
	}
	return <-answer
}

type workerTLSPublicationOutcome struct {
	err      error
	answered bool
}

func workerTLSWaitWhileLocked(t *testing.T, ctx context.Context, writer pgx.Tx, waiters int, answer <-chan error) workerTLSPublicationOutcome {
	t.Helper()
	return testwait.Until(t, "publication to wait behind the writer or answer", func() (workerTLSPublicationOutcome, bool) {
		select {
		case err := <-answer:
			return workerTLSPublicationOutcome{err: err, answered: true}, true
		default:
		}
		count, err := storetest.LockWaiters(ctx, writer)
		if err != nil {
			t.Fatal(err)
		}
		return workerTLSPublicationOutcome{}, count >= waiters
	})
}

func workerTLSParkAfterGrantRevoked(t *testing.T, db *store.Store, client agentwire.Client, run *agentwire.ClaimedRun, marker string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.WithoutCancel(ctx))
	if _, err := holder.Exec(ctx, `select 1 from going_runs where id = $1 for no key update`, run.ID); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		ended <- client.End(ctx, agentwire.EndRequest{
			Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateWaiting, Reason: marker,
		})
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	removed, err := holder.Exec(ctx, `delete from going_run_grants where run_id = $1`, run.ID)
	if err != nil || removed.RowsAffected() != 1 {
		t.Fatalf("revoke the grant while park waits for the run lock: %s %v", removed, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
		t.Fatal("worker did not answer after the run lock was released")
		return ctx.Err()
	}
}

func workerTLSProposeRename(t *testing.T, client agentwire.Client, run *agentwire.ClaimedRun, issue, title string) {
	t.Helper()
	answer, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: run.ID, LeaseToken: run.LeaseToken, Kind: agentwire.KindPlan, Step: 1, Call: 1,
		Proposal: &agentwire.PlanProposal{
			Summary: "Rename the ferry issue", Changes: []agentwire.PlanChange{e4Rename(t, issue, title)},
		},
	})
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("propose the rename over private TLS: status=%d cut=%t error=%v", answer.Status, answer.Cut, err)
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
	s7Exec(t, db, `update going_runs set created_at = created_at - interval '1 second' where id = $1`, target)
	const reply = "The neighboring run finished normally."
	model := goingtest.NewModel(t, goingtest.Reply{Text: "[[test_panic]]"}, goingtest.Reply{Text: reply})
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	workerTLSStart(t, client, agent.Config{Hooks: true, Slots: 1, Model: agentloop.Model{ID: "fixture-prose",
		Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: model.URL}}})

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
	err  error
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
			exit := workerTLSStart(t, client, agent.Config{Slots: 1, Model: agentloop.Model{ID: "fixture-prose",
				Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: gateway.URL, Transport: transport}}})
			select {
			case <-entered:
			case <-time.After(8 * time.Second):
				t.Fatal("no active chat request before fault injection")
			}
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
	silent bool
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

func workerReleaseTestClient(t *testing.T, served *server, transport string) agentwire.Client {
	t.Helper()
	if transport == "tls" {
		return workerTLSClientFor(t, served)
	}
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	return agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
}

func TestWorkerProjectReadTracksReleasedRelations(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{"tls", "unix"} {
		t.Run(transport, func(t *testing.T) {
			for _, relation := range []string{"parent", "blocker", "priority", "hidden_parent", "takeover", "live_takeover", "replay", "legacy_replay"} {
				t.Run(relation, func(t *testing.T) {
					w := newCommandWitness(t)
					client := workerReleaseTestClient(t, w.server, transport)
					child := createTestIssue(t, w.alice, "BOAT", "Public ferry schedule")
					private := workerTLSProjectIssue(t, w.alice, w.db, w.server, "VAULT", "Private ferry plans", true)
					switch relation {
					case "blocker":
						s7Exec(t, w.db, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, child, private)
					case "priority":
						parent := createTestIssue(t, w.alice, "PIER", "Public intermediate issue")
						s7Exec(t, w.db, `update issues set parent_key = $2 where key = $1`, child, parent)
						s7Exec(t, w.db, `update issues set parent_key = $2 where key = $1`, parent, private)
						s7Exec(t, w.db, `update issues set priority = 1 where key = $1`, private)
					default:
						s7Exec(t, w.db, `update issues set parent_key = $2 where key = $1`, child, private)
					}
					revoke := func() {
						t.Helper()
						accessWrite(t, w.db, "withdraw VAULT from Alice", func(tx pgx.Tx) error {
							return workerTLSRemoveProjectAccess(t.Context(), tx, w.server, "VAULT")
						})
						requireCommandStatus(t, "withdrawn source", dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+private, nil, ""), http.StatusNotFound)
					}
					if relation == "hidden_parent" {
						revoke()
					}
					id := startCommandBarRun(t, w.alice, "")
					run := s7Claim(t, client, id, transport)
					answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken,
						Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: json.RawMessage(`{"project":"BOAT"}`)})
					var page issueListPageV2
					if err != nil || answer.Status != http.StatusOK || answer.Cut || json.Unmarshal(answer.Body, &page) != nil {
						t.Fatalf("read project list = %d, cut %t, error %v, body %s", answer.Status, answer.Cut, err, answer.Body)
					}
					index := slices.IndexFunc(page.Items, func(item issueListItemV2) bool { return item.Key == child })
					if index < 0 {
						t.Fatalf("project list did not include %s", child)
					}
					item := page.Items[index]
					switch relation {
					case "blocker":
						if !slices.Equal(item.BlockedBy, []string{private}) {
							t.Fatalf("project list blocker = %v, want %s", item.BlockedBy, private)
						}
					case "priority":
						if item.Parent == nil || *item.Parent == private || item.PriorityFrom == nil || *item.PriorityFrom != private {
							t.Fatalf("project list did not distinguish the public parent and private inherited priority source: %+v", item)
						}
					case "hidden_parent":
						if item.Parent != nil || strings.Contains(string(answer.Body), private) {
							t.Fatalf("project list exposed a hidden parent: %s", answer.Body)
						}
					default:
						if item.Parent == nil || *item.Parent != private {
							t.Fatalf("project list did not release parent %s: %s", private, answer.Body)
						}
					}
					if err := workerTLSText(t.Context(), client, run, "Visible publication control"); err != nil {
						t.Fatal(err)
					}
					var tracked bool
					if err := w.db.Pool.QueryRow(t.Context(), `select exists (select from going_run_sources
						where run_id = $1 and path = $2)`, id, "/api/v2/issues/"+private).Scan(&tracked); err != nil {
						t.Fatal(err)
					}
					const marker = "Derived ferry summary"
					switch relation {
					case "takeover", "live_takeover":
						if _, err := client.Step(t.Context(), agentwire.StepRequest{Run: id, LeaseToken: run.LeaseToken,
							Step: 1, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: marker}); err != nil {
							t.Fatal(err)
						}
						if relation == "takeover" {
							revoke()
						}
						s7Exec(t, w.db, `update going_runs set lease_ends_at = clock_timestamp() - interval '1 second' where id = $1`, id)
						resumed, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: transport})
						if relation == "live_takeover" {
							if err != nil || resumed.Run == nil || resumed.Run.ID != id || len(resumed.Run.History) != 1 ||
								resumed.Run.History[0].Note != marker {
								t.Fatalf("live takeover = %+v, %v", resumed, err)
							}
						} else {
							workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
							if resumed.Run != nil {
								t.Fatal("withdrawn takeover returned a run")
							}
						}
					case "replay", "legacy_replay":
						if relation == "legacy_replay" {
							body := commandJSON(t, map[string]any{
								"call":   map[string]any{"tool": agentwire.ReadProgress, "arguments": map[string]string{"project": "BOAT"}},
								"result": "step 1, call 1: status 200\n" + string(answer.Body),
							})
							_, err := client.Step(t.Context(), agentwire.StepRequest{Run: id, LeaseToken: run.LeaseToken,
								Step: 1, Kind: agentwire.StepTool, Body: body, Note: "Read Dispatch evidence"})
							if err != nil {
								t.Fatal(err)
							}
						}
						if err := workerTLSText(t.Context(), client, run, marker); err != nil {
							t.Fatal(err)
						}
						if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: run.LeaseToken,
							State: agentwire.StateDone, Reason: marker}); err != nil {
							t.Fatal(err)
						}
						if relation == "legacy_replay" {
							// The legacy Unix producer stored no sources. The earlier private
							// transport could store just the project and omit a related issue.
							s7Exec(t, w.db, `update going_runs set shape=1 where id=$1`, id)
							if transport == "unix" {
								s7Exec(t, w.db, `delete from going_run_sources where run_id=$1`, id)
							} else {
								s7Exec(t, w.db, `delete from going_run_sources where run_id=$1 and path <> '/api/v2/projects/BOAT/issues'`, id)
							}
						}
						path := commandBarRuns + "/" + id + "/events"
						before := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
						if before.Code != http.StatusOK || strings.Count(before.Body.String(), marker) != 2 {
							t.Fatalf("live replay lacked text or terminal reason: %d %s", before.Code, before.Body)
						}
						revoke()
						after := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
						if after.Code != http.StatusOK || strings.Contains(after.Body.String(), marker) ||
							strings.Contains(after.Body.String(), "id:") || !strings.Contains(after.Body.String(), agentwire.CodeCallRefused) {
							t.Fatalf("withdrawn replay = %d %s", after.Code, after.Body)
						}
					case "hidden_parent":
						if tracked {
							t.Fatal("the ledger retained a parent that the project list omitted")
						}
					default:
						revoke()
						workerTLSRequireCode(t, workerTLSText(t.Context(), client, run, marker), agentwire.CodeCallRefused)
						var saved bool
						if err := w.db.Pool.QueryRow(t.Context(), `select exists (select from going_run_events
							where run_id = $1 and strpos(data::text, $2) > 0)`, id, marker).Scan(&saved); err != nil || saved {
							t.Fatalf("withdrawn publication stored derived text = %t (error %v)", saved, err)
						}
						workerTLSRequireRefusalEnd(t, w.db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
						if relation == "parent" {
							requireStoredRefusalCursor(t, w, id, private)
						}
					}
					if relation != "hidden_parent" && !tracked {
						t.Fatal("the ledger did not record the visible relation")
					}
				})
			}
		})
	}
}

func requireStoredRefusalCursor(t *testing.T, w commandWitness, id, source string) {
	t.Helper()
	var preceding, end int64
	if err := w.db.Pool.QueryRow(t.Context(), `select
		(select sequence from going_run_events where run_id=$1 and name='text'),
		(select sequence from going_run_events where run_id=$1 and name='end')`, id).Scan(&preceding, &end); err != nil {
		t.Fatal(err)
	}
	if preceding <= 0 || end <= preceding {
		t.Fatalf("invalid persisted sequences: text %d, end %d", preceding, end)
	}
	read := func(last int64) string {
		t.Helper()
		req := newDispatchRequest(t, http.MethodGet, commandBarRuns+"/"+id+"/events", nil, "")
		req.Header.Set("Last-Event-ID", strconv.FormatInt(last, 10))
		out := httptest.NewRecorder()
		w.alice.ServeHTTP(out, req)
		requireCommandStatus(t, "resume the event stream", out, http.StatusOK)
		return out.Body.String()
	}
	if reply := read(preceding); strings.Count(reply, "\n\n") != 1 ||
		!strings.HasPrefix(reply, "event: end\n") || !strings.Contains(reply, agentwire.CodeCallRefused) {
		t.Fatalf("withdrawn source must return an unnumbered refusal: %q", reply)
	}
	accessWrite(t, w.db, "restore VAULT access to Alice", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, w.server.deps.Events, "VAULT", access.PrincipalPerson,
			commandWitnessAlice, model.BrowserActor(commandWitnessBob))
		return err
	})
	requireCommandStatus(t, "the original reader has access again", dispatchRequest(t, w.alice, http.MethodGet,
		"/api/v2/issues/"+source, nil, ""), http.StatusOK)
	reply := read(preceding)
	if prefix := fmt.Sprintf("id: %d\nevent: end\ndata: ", end); strings.Count(reply, "\n\n") != 1 ||
		!strings.HasPrefix(reply, prefix) || !strings.Contains(reply, agentwire.CodeCallRefused) {
		t.Fatalf("expected exactly the persisted end at sequence %d: %q", end, reply)
	}
	if reply := read(end); reply != "" {
		t.Fatalf("cursor at terminal sequence returned frames: %q", reply)
	}
}

func TestWorkerSourceBudgetReservesBeforeConcurrentRelease(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	first := createTestIssue(t, w.alice, "DOCK", "Inspect schedule")
	created := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "DOCK", "title": "Inspect manifests",
	}, "")
	requireCommandStatus(t, "create a second issue in DOCK", created, http.StatusCreated)
	second := decodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	id := startCommandBarRun(t, w.alice, "")
	client := workerTLSClientFor(t, w.server)
	run := s7Claim(t, client, id, "source-budget")
	s7Exec(t, w.db, `insert into issues (key, project_key, number, title, created_by, rank)
		select 'DOCK-' || i, 'DOCK', i, 'Barge sailing', '{"kind":"user","id":"alice"}', 'R' || i from generate_series(100,226) i`)
	paths := make([]string, 127)
	for i := range paths {
		paths[i] = "/api/v2/issues/DOCK-" + strconv.Itoa(i+100)
	}
	if err := recordGoingSources(t.Context(), w.db.Pool, id, agentwire.ReadProgress, paths, nil); err != nil {
		t.Fatal(err)
	}
	type result struct {
		target string
		answer agentwire.CallAnswer
		err    error
	}
	read := func(target string, step int) result {
		answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: commandJSON(t, map[string]string{"issue": target})})
		return result{target: target, answer: answer, err: err}
	}
	results := make(chan result, 2)
	go func() { results <- read(first, 1) }()
	go func() { results <- read(second, 2) }()
	var released string
	refused := 0
	for range 2 {
		got := <-results
		if got.err != nil {
			workerTLSRequireCode(t, got.err, agentwire.CodeCallRefused)
			if len(got.answer.Body) != 0 {
				t.Fatalf("refused read released %s", got.answer.Body)
			}
			refused++
		} else {
			if got.answer.Status != http.StatusOK || !strings.Contains(string(got.answer.Body), got.target) || got.answer.Cut {
				t.Fatalf("accepted read = %+v", got)
			}
			released = got.target
		}
	}
	if refused != 1 || released == "" {
		t.Fatalf("concurrent reads refused = %d, released = %q", refused, released)
	}
	if got := read(released, 3); got.err != nil || got.answer.Status != http.StatusOK || got.answer.Cut {
		t.Fatalf("repeated source at the limit = %+v", got)
	}
	var stored, arguments int
	if err := w.db.Pool.QueryRow(t.Context(), `select count(*), count(arguments)
		from going_run_sources where run_id = $1`, id).Scan(&stored, &arguments); err != nil {
		t.Fatal(err)
	}
	if stored != 128 || arguments != 0 {
		t.Fatalf("recorded %d sources and %d arguments, want 128 sources and no arguments", stored, arguments)
	}
}

func TestWorkerBoundsUnauthenticatedFramesDuringAuthenticatedClaim(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	type claimResult struct {
		answer agentwire.ClaimAnswer
		err    error
	}
	claimed := make(chan claimResult, 1)
	go func() {
		answer, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "long-poll"})
		claimed <- claimResult{answer: answer, err: err}
	}()
	testwait.UntilBeforeAnswer(t, "the authenticated claim to enter its long poll", "claim", claimed, func() (struct{}, bool) {
		events := w.server.goingRunEvents
		events.mu.Lock()
		defer events.mu.Unlock()
		return struct{}{}, events.runs[""] != nil
	})
	dial := func() (net.Conn, error) {
		d := tls.Dialer{Config: &tls.Config{ServerName: workerTLSName, RootCAs: roots, MinVersion: tls.VersionTLS13}}
		return d.DialContext(ctx, "tcp", listener.Addr().String())
	}
	var incomplete []net.Conn
	defer func() {
		for _, conn := range incomplete {
			_ = conn.Close()
		}
	}()
	for i := range 16 {
		conn, err := dial()
		if err != nil {
			t.Fatalf("handshake %d while an authenticated claim waits: %v", i+1, err)
		}
		incomplete = append(incomplete, conn)
		var header [4]byte
		binary.BigEndian.PutUint32(header[:], agentwire.MaxRequestLimit)
		if _, err := conn.Write(header[:]); err != nil {
			t.Fatalf("send the header on connection %d: %v", i+1, err)
		}
	}
	if excess, err := dial(); err == nil {
		_ = excess.Close()
		t.Fatal("accepted a seventeenth unauthenticated maximum-size frame")
	}
	if ctx.Err() != nil {
		t.Fatal("admission stalled instead of actively closing the excess connection")
	}
	id := startCommandBarRun(t, w.alice, "")
	select {
	case got := <-claimed:
		if got.err != nil || got.answer.Run == nil || got.answer.Run.ID != id {
			t.Fatalf("established claim after saturation = %+v, %v", got.answer, got.err)
		}
	case <-ctx.Done():
		t.Fatal("the established authenticated claim stopped answering under load")
	}
}

func TestWorkerKeepsTwoLiveRunsBoundToTheirOwners(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	client := workerTLSClientFor(t, w.server)
	const aliceTitle = "Alice's private ferry matrix"
	const bobTitle = "Bob's independent ferry itinerary"
	aliceIssue := workerTLSProjectIssue(t, w.alice, w.db, w.server, "VAULT", aliceTitle, true)
	s7Exec(t, w.db, `update projects set owner = $1 where key = 'VAULT'`, commandWitnessAlice)
	bobIssue := createTestIssue(t, w.bob, "BOAT", bobTitle)
	s7Exec(t, w.db, `update projects set visibility = 'private', owner = $1 where key = 'BOAT'`, commandWitnessBob)
	aliceID := startCommandBarRun(t, w.alice, "")
	alice := s7Claim(t, client, aliceID, "two-owners")
	bobID := startCommandBarRun(t, w.bob, "")
	bob := s7Claim(t, client, bobID, "two-owners")
	ctx := t.Context()
	read := func(run, lease, issue string) (agentwire.CallAnswer, error) {
		return client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: lease,
			Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: commandJSON(t, map[string]string{"issue": issue})})
	}
	for _, tc := range []struct {
		run, other                     *agentwire.ClaimedRun
		ownIssue, otherIssue, ownTitle string
	}{
		{alice, bob, aliceIssue, bobIssue, aliceTitle},
		{bob, alice, bobIssue, aliceIssue, bobTitle},
	} {
		mixed, err := read(tc.run.ID, tc.other.LeaseToken, tc.ownIssue)
		workerTLSRequireCode(t, err, agentwire.CodeStaleLease)
		if len(mixed.Body) != 0 {
			t.Fatal("a mismatched run and lease returned data")
		}
		other, err := read(tc.run.ID, tc.run.LeaseToken, tc.otherIssue)
		if err != nil || other.Status != http.StatusNotFound || len(other.Body) != 0 {
			t.Fatalf("worker read another person's issue: status=%d error=%v", other.Status, err)
		}
		own, err := read(tc.run.ID, tc.run.LeaseToken, tc.ownIssue)
		var issue struct {
			Title string `json:"title"`
		}
		if err != nil || own.Status != http.StatusOK || own.Cut || json.Unmarshal(own.Body, &issue) != nil || issue.Title != tc.ownTitle {
			t.Fatalf("owner's issue read failed: %d %s %v", own.Status, own.Body, err)
		}
		step := agentwire.StepRequest{Run: tc.run.ID, LeaseToken: tc.run.LeaseToken, Step: 1,
			Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: issue.Title,
			Frames: []agentwire.Frame{{Name: "text", Data: commandJSON(t, map[string]string{"text": issue.Title})}}}
		for range 2 {
			if _, err := client.Step(ctx, step); err != nil {
				t.Fatal(err)
			}
		}
	}
	s7Exec(t, w.db, `update going_runs set lease_ends_at = clock_timestamp() - interval '1 second' where id = $1`, aliceID)
	replacement := s7Claim(t, client, aliceID, "alice-replacement")
	if len(replacement.History) != 1 || replacement.History[0].Note != aliceTitle {
		t.Fatalf("replacement received history %+v", replacement.History)
	}
	_, err := read(aliceID, alice.LeaseToken, aliceIssue)
	workerTLSRequireCode(t, err, agentwire.CodeStaleLease)
	for _, tc := range []struct {
		run               *agentwire.ClaimedRun
		actor, other      http.Handler
		title, otherTitle string
	}{
		{replacement, w.alice, w.bob, aliceTitle, bobTitle},
		{bob, w.bob, w.alice, bobTitle, aliceTitle},
	} {
		if err := client.End(ctx, agentwire.EndRequest{Run: tc.run.ID, LeaseToken: tc.run.LeaseToken, State: agentwire.StateDone}); err != nil {
			t.Fatal(err)
		}
		path := commandBarRuns + "/" + tc.run.ID + "/events"
		own := dispatchRequest(t, tc.actor, http.MethodGet, path, nil, "")
		if own.Code != http.StatusOK || strings.Count(own.Body.String(), tc.title) != 1 || strings.Contains(own.Body.String(), tc.otherTitle) {
			t.Fatalf("owner replay = %d %s", own.Code, own.Body)
		}
		requireCommandStatus(t, "different person's replay", dispatchRequest(t, tc.other, http.MethodGet, path, nil, ""), http.StatusNotFound)
	}
}

func TestWorkerPublicationKeepsTheCurrentTokenBoundary(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{"tls", "unix"} {
		t.Run(transport, func(t *testing.T) {
			for _, mode := range []string{"listed", "scope", "expired_wait", "live_wait"} {
				t.Run(mode, func(t *testing.T) {
					w := newCommandWitness(t)
					listed := createTestIssue(t, w.bob, "BERTH", "Allowed berth")
					unlisted := createTestIssue(t, w.bob, "PIER", "Unlisted pier")
					for _, key := range []string{"BERTH", "PIER"} {
						seedMember(t, w.db, w.server.deps, commandWitnessAlice, "restricted", key)
					}
					minted := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/me/agent-tokens",
						map[string]any{"name": "restricted member", "projects": []string{"BERTH"}}, "")
					requireCommandStatus(t, "mint restricted token", minted, http.StatusCreated)
					token := decodeBody[agentTokenResponse](t, minted)
					id := s7CreatedRun(t, agentRequest(t, w.handler, http.MethodPost, commandBarRuns,
						goingRunInput{Words: "Check the berth"}, token.Token))
					client := workerReleaseTestClient(t, w.server, transport)
					run := s7Claim(t, client, id, transport)
					read := func(issue string) (agentwire.CallAnswer, error) {
						return client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken,
							Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: commandJSON(t, map[string]string{"issue": issue})})
					}
					if answer, err := read(listed); err != nil || answer.Status != http.StatusOK || answer.Cut ||
						!strings.Contains(string(answer.Body), "Allowed berth") {
						t.Fatalf("listed read = %d %s %v", answer.Status, answer.Body, err)
					}
					const marker = "Ferry publication after the grant boundary"
					if mode == "listed" {
						route := "/api/v2/issues/" + unlisted
						requireCommandStatus(t, "unlisted issue as member", dispatchRequest(t, w.alice, http.MethodGet, route, nil, ""), http.StatusOK)
						requireCommandStatus(t, "unlisted issue under token", agentRequest(t, w.handler, http.MethodGet, route, nil, token.Token), http.StatusNotFound)
						if answer, err := read(unlisted); err != nil || answer.Status != http.StatusNotFound || len(answer.Body) != 0 {
							t.Fatalf("unlisted worker read = %d %s %v", answer.Status, answer.Body, err)
						}
						return
					}
					if err := workerTLSText(t.Context(), client, run, "Allowed publication control"); err != nil {
						t.Fatal(err)
					}
					var publicationErr error
					wantReason := goingGrantScopeLost
					if mode == "scope" {
						s7Exec(t, w.db, `update agent_tokens set scopes = '{}' where id = $1`, token.ID)
						publicationErr = workerTLSText(t.Context(), client, run, marker)
					} else {
						wantReason = goingGrantTokenExpired
						ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
						defer cancel()
						gate, err := w.db.Pool.Begin(ctx)
						if err != nil {
							t.Fatal(err)
						}
						defer gate.Rollback(t.Context())
						if err := store.LockOwner(ctx, gate, store.ProjectOwner("BERTH")); err != nil {
							t.Fatal(err)
						}
						if mode == "expired_wait" {
							s7Exec(t, w.db, `update agent_tokens set expires_at = clock_timestamp() + interval '2 seconds' where id = $1`, token.ID)
						}
						released := make(chan error, 1)
						go func() { released <- workerTLSText(ctx, client, run, marker) }()
						if early := workerTLSWaitWhileLocked(t, ctx, gate, 1, released); early.answered {
							t.Fatalf("publication did not wait for the source owner lock: %v", early.err)
						}
						valid := func() bool {
							t.Helper()
							var live bool
							if err := gate.QueryRow(ctx, `select expires_at > clock_timestamp() from agent_tokens where id = $1`, token.ID).Scan(&live); err != nil {
								t.Fatal(err)
							}
							return live
						}
						if !valid() {
							t.Fatal("token was already expired when the worker reached the lock")
						}
						if mode == "expired_wait" {
							if _, err := gate.Exec(ctx, `select pg_sleep(greatest(0, extract(epoch from expires_at - clock_timestamp()))::float8 + 0.05)
								from agent_tokens where id = $1`, token.ID); err != nil {
								t.Fatal(err)
							}
						}
						if valid() != (mode == "live_wait") {
							t.Fatal("token validity at lock release did not match the fixture")
						}
						if err := gate.Commit(ctx); err != nil {
							t.Fatal(err)
						}
						publicationErr = <-released
					}
					var saved bool
					if err := w.db.Pool.QueryRow(t.Context(), `select exists (select from going_run_events
						where run_id = $1 and strpos(data::text, $2) > 0)`, id, marker).Scan(&saved); err != nil {
						t.Fatal(err)
					}
					if mode == "live_wait" {
						if publicationErr != nil || !saved {
							t.Fatalf("live publication stored = %t, error %v", saved, publicationErr)
						}
						return
					}
					var refusal *agentwire.Error
					if !errors.As(publicationErr, &refusal) || refusal.Code != agentwire.CodeGrantEnded || refusal.Reason != wantReason || saved {
						t.Fatalf("expired or withdrawn publication stored = %t, error %v, want %s", saved, publicationErr, wantReason)
					}
				})
			}
		})
	}
}
