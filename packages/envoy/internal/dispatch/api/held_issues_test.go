package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type heldIssuesTrace struct{ statements atomic.Int32 }

func (h *heldIssuesTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	// Select the handler by its SQL text, excluding viewer middleware reads.
	if strings.Contains(data.SQL, "/* held-issues */") {
		h.statements.Add(1)
	}
	return ctx
}
func (*heldIssuesTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type heldIssuesRig struct {
	handler  http.Handler
	database *store.Store
	token    string
	trace    *heldIssuesTrace
}

func newHeldIssuesRig(t *testing.T, fault *heldIssuesFaultConns) *heldIssuesRig {
	t.Helper()
	const subject = "system:serviceaccount:example:held-issues"
	issuer := newServiceTokenIssuer(t)
	database := storetest.Open(t)
	serving := database
	if fault != nil {
		serving = fault.store(t, database)
	}
	trace := &heldIssuesTrace{}
	handler, _, _ := newTestServer(t, testServerOptions{
		store: serving, tracer: trace, oidc: issuer.verifier(t), accessAccounts: []string{subject},
	})
	for _, key := range []string{"KEY", "HIDE", "THIRD", "OFF"} {
		createSuggestionProject(t, handler, key)
	}
	return &heldIssuesRig{handler: handler, database: database, token: issuer.Mint(t, issuer.signing, issuer.Claims(subject, serviceTokenAudience)), trace: trace}
}

func (h *heldIssuesRig) issue(t *testing.T, project string, number int, parent string) string {
	t.Helper()
	key := fmt.Sprintf("%s-%d", project, number)
	if _, err := h.database.Pool.Exec(t.Context(), `insert into issues(key,project_key,number,title,parent_key,created_by,rank)
		values($1,$2,$3,$4,nullif($5,''),'{"kind":"user","id":"alice"}',$6)`, key, project, number, "The "+key+" issue", parent, fmt.Sprintf("%08d", number)); err != nil {
		t.Fatal(err)
	}
	return key
}

func (h *heldIssuesRig) state(t *testing.T, project, state string) {
	t.Helper()
	if _, err := h.database.Pool.Exec(t.Context(), `update projects set visibility=case when $2='private' then 'private' else 'public' end,
		closing_since=case when $2='closing' then statement_timestamp() else null end where key=$1`, project, state); err != nil {
		t.Fatal(err)
	}
}

func (h *heldIssuesRig) read(t *testing.T, project string, want ...string) *httptest.ResponseRecorder {
	t.Helper()
	before := h.trace.statements.Load()
	res := agentRequest(t, h.handler, http.MethodGet, "/api/v1/access/projects/"+project+"/held-issues", nil, h.token)
	requireAccessTokenStatus(t, res, http.StatusOK, "")
	if got := h.trace.statements.Load() - before; got != 1 {
		t.Fatalf("handler statements = %d, want one (middleware excluded)", got)
	}
	var body struct {
		Project string   `json:"project"`
		Held    []string `json:"held_issues"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	fields := decodeBody[map[string]json.RawMessage](t, res)
	if len(fields) != 2 || fields["project"] == nil || fields["held_issues"] == nil || body.Project != project || body.Held == nil || !slices.Equal(body.Held, want) {
		t.Fatalf("held answer = %s, want only project %s and keys %v", res.Body.String(), project, want)
	}
	if len(want) == 0 && string(fields["held_issues"]) != "[]" {
		t.Fatalf("empty list is not literal []: %s", res.Body.String())
	}
	return res
}

func requireHeldIssuesUnavailable(t *testing.T, res *httptest.ResponseRecorder) {
	t.Helper()
	requireAccessTokenStatus(t, res, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
	body := decodeBody[map[string]json.RawMessage](t, res)
	if body["held_issues"] != nil || body["project"] != nil || bytes.Contains(res.Body.Bytes(), []byte("KEY-")) {
		t.Fatalf("database failure leaked a list or partial success: %s", res.Body.String())
	}
}

func seedHeldIssuesDepthBoundary(t *testing.T, h *heldIssuesRig) []string {
	t.Helper()
	if _, err := h.database.Pool.Exec(t.Context(), `insert into issues(key,project_key,number,title,parent_key,created_by,rank)
		select 'KEY-'||n,'KEY',n,'Legacy public chain',case when n=1 then null else 'KEY-'||(n-1) end,
		'{"kind":"user","id":"alice"}',lpad(n::text,8,'0') from generate_series(1,$1) n`, parentDepthCap+2); err != nil {
		t.Fatal(err)
	}
	beyond := fmt.Sprintf("KEY-%d", parentDepthCap+2)
	left := h.issue(t, "THIRD", 1, "")
	right := h.issue(t, "THIRD", 2, left)
	if _, err := h.database.Pool.Exec(t.Context(), `update issues set parent_key=$1 where key=$2`, right, left); err != nil {
		t.Fatal(err)
	}
	loop := h.issue(t, "KEY", parentDepthCap+3, left)
	want := []string{beyond, loop}
	slices.Sort(want)
	return want
}

func TestTheHeldIssuesRouteNamesEveryIssueUnderAClosingOrPrivateAncestor(t *testing.T) {
	t.Parallel()
	t.Run("parentlessPublicIssueNotHeld", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		h.issue(t, "KEY", 1, "")
		h.state(t, "OFF", "private")
		h.read(t, "KEY")
	})
	t.Run("publicChildOfAHiddenPrivateParentHeld", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		parent := h.issue(t, "HIDE", 1, "")
		child := h.issue(t, "KEY", 1, parent)
		h.state(t, "HIDE", "private")
		h.read(t, "KEY", child)
	})
	t.Run("publicDescendantHeldAtEveryDepth", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		parent := h.issue(t, "HIDE", 1, "")
		h.state(t, "HIDE", "private")
		ancestor := parent
		want := []string{}
		for depth := 1; depth <= parentDepthCap; depth++ {
			parent = h.issue(t, "KEY", depth, parent)
			want = append(want, parent)
		}
		// An additional branch crosses a third, public project before the private ancestor.
		third := h.issue(t, "THIRD", 1, ancestor)
		want = append(want, h.issue(t, "KEY", parentDepthCap+1, third))
		slices.Sort(want)
		h.read(t, "KEY", want...)
	})
	t.Run("closingAncestorHeld", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		parent := h.issue(t, "HIDE", 1, "")
		child := h.issue(t, "KEY", 1, parent)
		h.state(t, "HIDE", "closing")
		h.read(t, "KEY", child)
	})
	t.Run("loopOrDepthCapHeld", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		want := seedHeldIssuesDepthBoundary(t, h)
		h.state(t, "OFF", "closing") // Closed project is deliberately off every chain.
		h.read(t, "KEY", want...)
	})
	t.Run("allPublicLoopOrDepthCapNotHeld", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		seedHeldIssuesDepthBoundary(t, h)
		h.read(t, "KEY")
	})
	t.Run("neverReadIssueHeldOnItsFirstRead", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		h.state(t, "HIDE", "private")
		parent := h.issue(t, "HIDE", 1, "")
		child := h.issue(t, "KEY", 1, parent)
		// No ordinary issue GET or earlier held-issues read precedes this call.
		h.read(t, "KEY", child)
	})
	t.Run("closingOrPrivateProjectListsEveryIssue", func(t *testing.T) {
		for _, state := range []string{"closing", "private"} {
			t.Run(state, func(t *testing.T) {
				h := newHeldIssuesRig(t, nil)
				first := h.issue(t, "KEY", 1, "")
				second := h.issue(t, "KEY", 2, first)
				h.state(t, "KEY", state)
				h.read(t, "KEY", first, second)
			})
		}
	})
	t.Run("answerNamesTheAskedProjectsKeysAlone", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		grandparent := h.issue(t, "HIDE", 1, "")
		parent := h.issue(t, "HIDE", 2, grandparent)
		h.state(t, "HIDE", "private")
		want := []string{}
		for number := 1; number <= 10; number++ {
			want = append(want, h.issue(t, "KEY", number, parent))
		}
		slices.Sort(want) // KEY-10 precedes KEY-2, not numeric order.
		before := h.read(t, "KEY", want...).Body.String()
		third := h.issue(t, "HIDE", 3, "")
		if _, err := h.database.Pool.Exec(t.Context(), `update issues set title='Changed hidden content',parent_key=$1 where key=$2`, third, grandparent); err != nil {
			t.Fatal(err)
		}
		if after := h.read(t, "KEY", want...).Body.String(); after != before {
			t.Fatalf("hidden ancestor count/content changed the answer:\nbefore %s\nafter %s", before, after)
		}
	})
	t.Run("returnToPublicReleasesTheHold", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		parent := h.issue(t, "HIDE", 1, "")
		child := h.issue(t, "KEY", 1, parent)
		for _, state := range []string{"closing", "private"} {
			h.state(t, "HIDE", state)
			h.read(t, "KEY", child)
			h.state(t, "HIDE", "public")
			h.read(t, "KEY")
			h.state(t, "KEY", state)
			h.read(t, "KEY", child)
			h.state(t, "KEY", "public")
			h.read(t, "KEY")
		}
	})
	t.Run("ordinaryReaderStillReadsTheParentAsNull", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		parent := h.issue(t, "HIDE", 1, "")
		child := h.issue(t, "KEY", 1, parent)
		h.state(t, "HIDE", "private")
		read := func() string {
			res := dispatchRequest(t, h.handler, http.MethodGet, "/api/v1/issues/"+child, nil, "bob")
			requireAccessTokenStatus(t, res, http.StatusOK, "")
			fields := decodeBody[map[string]json.RawMessage](t, res)
			if string(fields["parent"]) != "null" || bytes.Contains(res.Body.Bytes(), []byte(parent)) {
				t.Fatalf("ordinary reader saw a hidden parent: %s", res.Body.String())
			}
			return res.Body.String()
		}
		before := read()
		h.read(t, "KEY", child)
		if after := read(); after != before {
			t.Fatal("held-issues read changed the ordinary masked answer")
		}
	})
	for _, row := range []struct {
		name  string
		after bool
	}{
		{"failedReadIs503AndListsNothing", false},
		{"failureAfterTheReadBeganIs503AndListsNothing", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			fault := &heldIssuesFaultConns{afterRow: row.after}
			h := newHeldIssuesRig(t, fault)
			h.issue(t, "KEY", 1, "")
			h.issue(t, "KEY", 2, "")
			h.state(t, "KEY", "closing")
			fault.armed.Store(true)
			res := agentRequest(t, h.handler, http.MethodGet, "/api/v1/access/projects/KEY/held-issues", nil, h.token)
			requireHeldIssuesUnavailable(t, res)
			fault.requireReached(t)
		})
	}
	t.Run("allPublicAnswersEmpty", func(t *testing.T) {
		h := newHeldIssuesRig(t, nil)
		parent := h.issue(t, "HIDE", 1, "")
		child := h.issue(t, "KEY", 1, parent)
		h.issue(t, "THIRD", 1, child)
		before := dispatchRequest(t, h.handler, http.MethodGet, "/api/v1/issues/"+child, nil, "alice")
		requireAccessTokenStatus(t, before, http.StatusOK, "")
		for _, project := range []string{"KEY", "HIDE", "THIRD", "OFF"} {
			h.read(t, project)
		}
		after := dispatchRequest(t, h.handler, http.MethodGet, "/api/v1/issues/"+child, nil, "alice")
		requireAccessTokenStatus(t, after, http.StatusOK, "")
		if !bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) {
			t.Fatal("all-public held-issues reads changed the ordinary issue answer")
		}
	})
}

func TestOnlyAccessAccountsReadTheHeldIssuesRoute(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	const listed = "system:serviceaccount:example:held-issues"
	const confirmer = "system:serviceaccount:example:confirmer"
	const unlisted = "system:serviceaccount:example:unlisted"
	mint := func(subject string) string {
		return issuer.Mint(t, issuer.signing, issuer.Claims(subject, serviceTokenAudience))
	}
	rig := newBrokerTokenRigOn(t, testServerOptions{oidc: issuer.verifier(t), accessAccounts: []string{listed}, closingConfirmers: map[string]string{"store-fence": confirmer}})
	createSuggestionProject(t, rig.handler, brokerTestProject)
	personal := mintPersonalToken(t, rig.handler, "alice", "held-issues-reader", nil)
	caller := newBrokerCaller(t)
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	service := serviceOnlyToken(caller.jkt)
	service.Service = listed // Naming a listed service does not make this a direct service-account token.
	rig.broker.Says("broker-service", service)
	rig.broker.Says("broker-session", liveNamedToken(caller.jkt))
	for _, prefix := range []string{"/api/v1/access/projects/", "/api/v2/access-answers/"} {
		t.Run(prefix, func(t *testing.T) {
			for _, project := range []string{brokerTestProject, "NONE"} {
				path := prefix + project + "/held-issues"
				for _, row := range []struct {
					name          string
					accessAccount bool
					request       func(*testing.T) *httptest.ResponseRecorder
				}{
					{"listedServiceAccount", true, func(t *testing.T) *httptest.ResponseRecorder {
						return agentRequest(t, rig.handler, http.MethodGet, path, nil, mint(listed))
					}},
					{"unlistedServiceAccount", false, func(t *testing.T) *httptest.ResponseRecorder {
						return agentRequest(t, rig.handler, http.MethodGet, path, nil, mint(unlisted))
					}},
					{"closingConfirmer", false, func(t *testing.T) *httptest.ResponseRecorder {
						return agentRequest(t, rig.handler, http.MethodGet, path, nil, mint(confirmer))
					}},
					{"daemon", false, func(t *testing.T) *httptest.ResponseRecorder {
						return rig.serve(caller.presenting(t, http.MethodGet, path, "daemon", nil))
					}},
					{"brokerService", false, func(t *testing.T) *httptest.ResponseRecorder {
						return rig.serve(caller.presenting(t, http.MethodGet, path, "broker-service", nil))
					}},
					{"brokerSession", false, func(t *testing.T) *httptest.ResponseRecorder {
						return rig.serve(caller.presenting(t, http.MethodGet, path, "broker-session", nil))
					}},
					{"personSignIn", false, func(t *testing.T) *httptest.ResponseRecorder {
						return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
					}},
					{"personalToken", false, func(t *testing.T) *httptest.ResponseRecorder {
						return agentRequest(t, rig.handler, http.MethodGet, path, nil, personal.Token)
					}},
					{"sharedToken", false, func(t *testing.T) *httptest.ResponseRecorder {
						return agentRequest(t, rig.handler, http.MethodGet, path, nil, "agent-token")
					}},
				} {
					t.Run(project+"/"+row.name, func(t *testing.T) {
						res := row.request(t)
						status, code := http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED"
						if row.accessAccount {
							status, code = http.StatusOK, ""
							if project == "NONE" {
								status, code = http.StatusNotFound, "PROJECT_NOT_FOUND"
							}
						}
						requireAccessTokenStatus(t, res, status, code)
					})
				}
			}
		})
	}
}

//ci:reads packages/contracts/fixtures/dispatch-held-issues/*
func TestTheHeldIssuesAnswersAreFixtures(t *testing.T) {
	t.Parallel()
	fault := &heldIssuesFaultConns{}
	h := newHeldIssuesRig(t, fault)
	parent := h.issue(t, "HIDE", 1, "")
	child := h.issue(t, "KEY", 1, parent)
	h.issue(t, "KEY", 2, "")
	capture := func(name string, res *httptest.ResponseRecorder) {
		requirePrivacyFixture(t, "dispatch-held-issues", name, res.Code, res.Body.Bytes())
	}
	// Drop the first execution, before any connection has cached this statement.
	h.state(t, "KEY", "closing")
	fault.armed.Store(true)
	res := agentRequest(t, h.handler, http.MethodGet, "/api/v1/access/projects/KEY/held-issues", nil, h.token)
	requireHeldIssuesUnavailable(t, res)
	fault.requireReached(t)
	capture("unavailable", res)
	h.state(t, "KEY", "public")
	capture("public", h.read(t, "KEY"))
	h.state(t, "HIDE", "private")
	capture("held", h.read(t, "KEY", child))
	h.state(t, "KEY", "closing")
	capture("closing-project", h.read(t, "KEY", "KEY-1", "KEY-2"))
}
