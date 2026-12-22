package api

// project_repositories_test.go holds GET /api/v2/access/projects/{key}/repositories and its
// /api/v1 path (project_repositories.go) to what it answers and to whom: the repositories every
// issue of the project resolves to, in the one body the broker's client reads
// (internal/cipher/projectrepos), and only to a verified service-account token whose subject and
// issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS names.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// projectRepositoryReader is the subject of the service-account token the tests' servers list as
// a reader, the broker's own in a deployment.
const projectRepositoryReader = "system:serviceaccount:cipher:cipherd"

// mintAs signs a service-account token for Dispatch's audience whose subject is subject.
func (ti *serviceTokenIssuer) mintAs(t *testing.T, subject string) string {
	t.Helper()
	return ti.Mint(t, ti.signing, ti.Claims(subject, serviceTokenAudience))
}

// projectRepositoriesServer is a test server verifying issuer's service-account tokens, which
// lists readers in DISPATCH_PROJECT_REPOSITORY_READERS as entries of its one bare issuer URL, wired
// to a stub broker for the broker tokens a test presents.
func projectRepositoriesServer(t *testing.T, issuer *serviceTokenIssuer, readers ...string) *brokerTokenRig {
	t.Helper()
	subjects := make([]ServiceSubject, len(readers))
	for i, reader := range readers {
		subjects[i] = ServiceSubject{Subject: reader}
	}
	return newBrokerTokenRigOn(t, testServerOptions{oidc: issuer.verifier(t), projectRepositoryReaders: subjects})
}

// seedPrivateProjectIssues writes the private project PRIV, owned by alice with the default
// repository acme/widgets, and its issues: PRIV-1 names acme/gadgets, PRIV-2 under it inherits
// it, PRIV-3 takes the default, and PRIV-4, closed, names Other/Thing in another case. OPEN-1, of
// another project, names acme/elsewhere, which is no repository of PRIV's.
func seedPrivateProjectIssues(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	createTestProject(t, handler, "PRIV", "OPEN")
	seedExec(t, database, "the private project's owner, visibility and default repository", `
		update projects set owner = 'alice', visibility = 'private', default_repo = 'acme/widgets' where key = 'PRIV'`)
	seedExec(t, database, "the issues", `
		insert into issues (key, project_key, number, title, status, parent_key, repo, created_by, rank, closed_at) values
			('PRIV-1', 'PRIV', 1, 'Names a repository', 'todo', null, 'acme/gadgets', '{"kind":"user","id":"alice"}', 'U1', null),
			('PRIV-2', 'PRIV', 2, 'Inherits it', 'in_progress', 'PRIV-1', null, '{"kind":"user","id":"alice"}', 'U2', null),
			('PRIV-3', 'PRIV', 3, 'Takes the default', 'todo', null, null, '{"kind":"user","id":"alice"}', 'U3', null),
			('PRIV-4', 'PRIV', 4, 'Closed', 'done', null, 'Other/Thing', '{"kind":"user","id":"alice"}', 'U4', now()),
			('OPEN-1', 'OPEN', 1, 'Another project''s', 'todo', null, 'acme/elsewhere', '{"kind":"user","id":"alice"}', 'U1', null)`)
}

// A listed reader's verified service-account token reads the repositories every issue of a
// project resolves to, a private project's included and a closed issue's among them: its own
// repository, its parent's and its project's default, each in lower case and once, sorted byte by
// byte, in exactly one body, {"project","repositories"}, at /api/v2 alone: /api/v1 serves no such
// path. A project none of whose issues resolves to a repository answers [] and never null.
func TestTheProjectRepositoriesAreWhatItsIssuesResolveToForAListedReader(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, projectRepositoryReader)
	seedPrivateProjectIssues(t, rig.handler, rig.database)
	createTestProject(t, rig.handler, "EMPTY")
	token := issuer.mintAs(t, projectRepositoryReader)

	for _, read := range []struct{ project, body string }{
		{"PRIV", `{"project":"PRIV","repositories":["acme/gadgets","acme/widgets","other/thing"]}`},
		{"EMPTY", `{"project":"EMPTY","repositories":[]}`},
	} {
		target := "/api/v2/access/projects/" + read.project + "/repositories"
		response := agentRequest(t, rig.handler, http.MethodGet, target, nil, token)
		if response.Code != http.StatusOK || response.Body.String() != read.body+"\n" {
			t.Errorf("GET %s answered %d %q, want 200 %q", target, response.Code, response.Body.String(), read.body)
		}
	}
	const v1 = "/api/v1/access/projects/PRIV/repositories"
	if response := agentRequest(t, rig.handler, http.MethodGet, v1, nil, token); response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "acme/") {
		t.Errorf("GET %s answered %d %q, want 404 and no list: the route is served at /api/v2 alone", v1, response.Code, response.Body.String())
	}
}

// The route answers a listed reader's verified service-account token alone. A request with no
// credential is 401 NO_IDENTITY, as on every route, and a verified service-account token whose
// subject the setting does not list is 401 UNAUTHORIZED, the answer of a bearer Dispatch does not
// know, while the setting lists any subject; every other caller is 403
// PROJECT_REPOSITORY_READER_REQUIRED before anything is read, naming no project: a person signed
// in at a browser, a personal token, the shared agent token, a session's broker token acting for
// its person, the broker token of an account entry naming no person and no project (which the
// covered repositories admit), even with its service listed, and the listed subject's token at a
// server that lists nobody.
func TestTheProjectRepositoriesRefuseEveryCallerButAListedReader(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, projectRepositoryReader, brokerTestAccount)
	unlisted := projectRepositoriesServer(t, issuer)
	seedPrivateProjectIssues(t, rig.handler, rig.database)
	seedPrivateProjectIssues(t, unlisted.handler, unlisted.database)
	const target = "/api/v2/access/projects/PRIV/repositories"
	broker := func(answer func(jkt string) ciphertoken.Introspection, token string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			caller := newBrokerCaller(t)
			rig.broker.Says(token, answer(caller.jkt))
			return rig.serve(caller.presenting(t, http.MethodGet, target, token, nil))
		}
	}

	for _, test := range []struct {
		name   string
		call   func() *httptest.ResponseRecorder
		status int
		code   apicode.Code
	}{
		{
			name: "the listed reader's verified service-account token",
			call: func() *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodGet, target, nil, issuer.mintAs(t, projectRepositoryReader))
			},
			status: http.StatusOK,
		},
		{
			name: "no credential",
			call: func() *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "")
			},
			status: http.StatusUnauthorized, code: apicode.NoIdentity,
		},
		{
			name: "a person signed in at a browser",
			call: func() *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
			},
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name: "a personal token",
			call: func() *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodGet, target, nil, personalTokenHolding(t, rig.database, model.ScopePerson))
			},
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name: "the deployment's shared agent token",
			call: func() *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodGet, target, nil, "agent-token")
			},
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name:   "a session's broker token, acting for its person",
			call:   broker(liveNamedToken, "a-token-acting-for-a-person"),
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name:   "an account entry's broker token, naming a listed service and no person and no project",
			call:   broker(personlessAccountToken, "a-token-of-an-account-entry"),
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
		{
			name: "a verified service-account token whose subject is not listed",
			call: func() *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodGet, target, nil, issuer.mint(t, serviceTokenAudience))
			},
			status: http.StatusUnauthorized, code: apicode.Unauthorized,
		},
		{
			name: "the reader's subject at a server whose setting lists nobody",
			call: func() *httptest.ResponseRecorder {
				return agentRequest(t, unlisted.handler, http.MethodGet, target, nil, issuer.mintAs(t, projectRepositoryReader))
			},
			status: http.StatusForbidden, code: apicode.ProjectRepositoryReaderRequired,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := test.call()
			body := response.Body.String()
			if response.Code != test.status {
				t.Fatalf("answered %d %s, want %d", response.Code, body, test.status)
			}
			if test.status == http.StatusOK {
				if want := `{"project":"PRIV","repositories":["acme/gadgets","acme/widgets","other/thing"]}` + "\n"; body != want {
					t.Fatalf("answered %q, want %q", body, want)
				}
				return
			}
			if code, _ := refusalOf(t, response); code != test.code.Name() {
				t.Fatalf("answered %d %s, want %d %s", response.Code, body, test.status, test.code.Name())
			}
			for _, named := range []string{"PRIV", "priv", "acme/widgets", "acme/gadgets", "other/thing", `"repositories":`} {
				if strings.Contains(body, named) {
					t.Errorf("the refusal %s names the private project (%q)", body, named)
				}
			}
		})
	}
}

// A project Dispatch does not hold is 404 PROJECT_NOT_FOUND to a listed reader, and a key is
// matched as written: the lower-case spelling of a held project's key is no project.
func TestTheProjectRepositoriesOfAProjectDispatchDoesNotHoldAreNotFound(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, projectRepositoryReader)
	seedPrivateProjectIssues(t, rig.handler, rig.database)
	token := issuer.mintAs(t, projectRepositoryReader)
	for _, project := range []string{"GONE", "priv"} {
		target := "/api/v2/access/projects/" + project + "/repositories"
		response := agentRequest(t, rig.handler, http.MethodGet, target, nil, token)
		if code, _ := refusalOf(t, response); response.Code != http.StatusNotFound || code != apicode.ProjectNotFound.Name() {
			t.Errorf("GET %s answered %d %s, want 404 PROJECT_NOT_FOUND", target, response.Code, response.Body.String())
		}
	}
}

// Beside named issuers, an entry binds its subject to its issuer, and the access-log line names a
// service-account token by its issuer and its subject. The cipher issuer's token of the listed
// subject reads the route, its line naming cipher/<subject>; the dispatch issuer's token of the
// same subject is 401 UNAUTHORIZED there, the answer of a bearer Dispatch does not know, its line
// naming dispatch/<subject>, so the two callers stay apart on the log. The control: a server of
// one bare issuer URL names the listed subject's token by its subject alone, as before.
func TestAListedSubjectIsHeldToItsIssuerAndItsLineNamesTheIssuer(t *testing.T) {
	t.Parallel()
	cipher, dispatch := newServiceTokenIssuer(t), newServiceTokenIssuer(t)
	const target = "/api/v2/access/projects/PRIV/repositories"
	type tokenOf struct {
		issuer *serviceTokenIssuer
		status int
		caller string
	}
	for _, server := range []struct {
		name    string
		oidc    ServiceTokenVerifier
		readers []ServiceSubject
		tokens  []tokenOf
	}{
		{
			name:    "two named issuers",
			oidc:    oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "cipher", URL: cipher.URL()}, {Name: "dispatch", URL: dispatch.URL()}}, serviceTokenAudience),
			readers: []ServiceSubject{{Issuer: "cipher", Subject: projectRepositoryReader}},
			tokens: []tokenOf{
				{cipher, http.StatusOK, "cipher/" + projectRepositoryReader},
				{dispatch, http.StatusUnauthorized, "dispatch/" + projectRepositoryReader},
			},
		},
		{
			name:    "the control: one bare issuer URL",
			oidc:    cipher.verifier(t),
			readers: []ServiceSubject{{Subject: projectRepositoryReader}},
			tokens:  []tokenOf{{cipher, http.StatusOK, projectRepositoryReader}},
		},
	} {
		t.Run(server.name, func(t *testing.T) {
			logged, logger := serverLog()
			handler, database, _ := newTestServer(t, testServerOptions{logger: logger, oidc: server.oidc, projectRepositoryReaders: server.readers})
			seedPrivateProjectIssues(t, handler, database)
			for _, token := range server.tokens {
				before := len(accessLines(t, logged))
				response := agentRequest(t, handler, http.MethodGet, target, nil, token.issuer.mintAs(t, projectRepositoryReader))
				if response.Code != token.status {
					t.Errorf("GET %s with %s's token answered %d %s, want %d", target, token.caller, response.Code, response.Body.String(), token.status)
				}
				fields := strings.Fields(oneAccessLogLine(t, logged, before))
				if !slices.Contains(fields, "caller_kind=service") || !slices.Contains(fields, "caller="+token.caller) {
					t.Errorf("the access-log line %q does not name caller_kind=service caller=%s", strings.Join(fields, " "), token.caller)
				}
			}
		})
	}
}

// One issue whose parent chain the walk cannot finish, one link past the depth cap, makes the
// answer a refusal, 500 INTERNAL_ERROR, and never a list without that issue's repository; the
// project's other issue names acme/gadgets, which the refusal does not carry.
func TestTheProjectRepositoriesOfAProjectWithAChainTooDeepAreARefusal(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, projectRepositoryReader)
	createTestProject(t, rig.handler, "DEEP")
	seedExec(t, rig.database, "a chain one link past the cap", `
		insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
		select 'DEEP-' || n, 'DEEP', n, 'Chain ' || n, 'todo',
		       case when n = 1 then null else 'DEEP-' || (n - 1) end,
		       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, $1::int) n
		order by n`, parentDepthCap+2)
	seedExec(t, rig.database, "an issue naming a repository", `
		insert into issues (key, project_key, number, title, status, repo, created_by, rank)
		values ('DEEP-100', 'DEEP', 100, 'Names a repository', 'todo', 'acme/gadgets', '{"kind":"user","id":"alice"}', 'Z')`)
	target := "/api/v2/access/projects/DEEP/repositories"
	response := agentRequest(t, rig.handler, http.MethodGet, target, nil, issuer.mintAs(t, projectRepositoryReader))
	if code, _ := refusalOf(t, response); response.Code != http.StatusInternalServerError || code != apicode.InternalError.Name() {
		t.Fatalf("GET %s answered %d %s, want 500 INTERNAL_ERROR", target, response.Code, response.Body.String())
	}
	if body := response.Body.String(); strings.Contains(body, "acme/gadgets") || strings.Contains(body, "repositories") {
		t.Errorf("the refusal %s carries a list", body)
	}
}

// The broker's own client of this route (projectrepos.Client), presenting the reader's projected
// token from a file as cipherd does, reads exactly what the route answers: the list for PRIV, the
// empty list, never nil, for a project with no issue, an error naming the 404 for a project
// Dispatch does not hold, and dispatchread.ErrBrokerRefused for a token whose subject the setting
// does not list. So the route and the client hold to one path and one body.
func TestTheBrokersProjectRepositoriesClientReadsThisRoute(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, projectRepositoryReader)
	seedPrivateProjectIssues(t, rig.handler, rig.database)
	createTestProject(t, rig.handler, "EMPTY")
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	tokenFile := func(token string) ciphertoken.Account {
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		return ciphertoken.NewAccountToken("BROKER_PROJECT_REPOSITORIES_TOKEN_FILE", path)
	}
	reader := projectrepos.New(server.URL, tokenFile(issuer.mintAs(t, projectRepositoryReader)), server.Client())
	ctx := t.Context()

	got, err := reader.Repositories(ctx, "PRIV")
	if want := []string{"acme/gadgets", "acme/widgets", "other/thing"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("the client read PRIV's repositories as %q, %v; want %q", got, err, want)
	}
	if got, err := reader.Repositories(ctx, "EMPTY"); err != nil || got == nil || len(got) != 0 {
		t.Errorf("the client read EMPTY's repositories as %#v, %v; want an empty list that is not nil", got, err)
	}
	if got, err := reader.Repositories(ctx, "GONE"); err == nil || got != nil || !strings.Contains(err.Error(), fmt.Sprint(http.StatusNotFound)) {
		t.Errorf("the client read a project Dispatch does not hold as %q, %v; want an error naming the 404", got, err)
	}
	unlisted := projectrepos.New(server.URL, tokenFile(issuer.mint(t, serviceTokenAudience)), server.Client())
	if got, err := unlisted.Repositories(ctx, "PRIV"); !errors.Is(err, dispatchread.ErrBrokerRefused) || got != nil {
		t.Errorf("an unlisted subject's client read PRIV's repositories as %q, %v; want dispatchread.ErrBrokerRefused", got, err)
	}
}

// The read of the project's row runs under the read's bound (refs.ProjectRepositoriesBegin): the
// statement_timeout the transaction's BEGIN carries is in force before PostgreSQL parses that read,
// so while another transaction holds projects ACCESS EXCLUSIVE, PostgreSQL ends the read waiting
// for the table with SQLSTATE 57014. The caller gives up at 6 s, past the bound, so a read that
// runs before any bound answers the caller's end instead.
func TestTheReadOfTheProjectsRowEndsAtTheRepositoriesReadsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedExec(t, database, "the project", `insert into projects (key, name, default_assignee) values ('WID', 'WID project', 'alice')`)
	reader := storetest.SingleConnection(t, database)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table projects in access exclusive mode`); err != nil {
		t.Fatalf("hold projects: %v", err)
	}
	caller, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	started := time.Now()
	_, err = readProjectRepositories(caller, reader.Pool, "WID", false)
	elapsed := time.Since(started)
	if code := store.ReadSQLState(err).Code(); code != "57014" {
		t.Fatalf("the read beside the held projects answered after %s with %v; want PostgreSQL to end it at the read's %s bound with 57014",
			elapsed, err, refs.ProjectRepositoriesBound)
	}
	t.Logf("the read ended after %s with %v", elapsed, err)
}

// The repositories read's transaction ends at its transaction_timeout, which its BEGIN carries
// (refs.ProjectRepositoriesBegin), whatever holds it: here its client, stalled between the round
// trip in which pgx prepares the read of the project's row and the one that runs it. Under
// REPEATABLE READ that prepare fixes the transaction's snapshot, which a concurrent index build
// waits for; a transaction with no bound armed by then holds it for as long as its client stalls.
// So while the client stays stalled, PostgreSQL ends the transaction's backend, and the read
// answers an error once its client resumes.
func TestTheRepositoriesReadEndsAtItsTransactionBoundWhileItsClientStallsAfterAPrepare(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedExec(t, database, "the project", `insert into projects (key, name, default_assignee) values ('WID', 'WID project', 'alice')`)
	stall := &prepareStall{statement: "from projects where key", stalled: make(chan uint32, 1), release: make(chan struct{})}
	reader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = stall
	})
	read := make(chan error, 1)
	go func() {
		_, err := readProjectRepositories(ctx, reader.Pool, "WID", false)
		read <- err
	}()
	released := false
	defer func() {
		if !released {
			close(stall.release)
		}
	}()
	backend := testwait.Receive(t, "the read of the project's row to be prepared", stall.stalled)
	described := func(value *string) string {
		if value == nil {
			return "none"
		}
		return *value
	}
	testwait.Until(t, "PostgreSQL to end the stalled read's transaction", func() (string, bool) {
		var state, xmin *string
		err := database.Pool.QueryRow(ctx, `select state, backend_xmin::text from pg_stat_activity
			where pid = $1 and datname = current_database()`, int64(backend)).Scan(&state, &xmin)
		if errors.Is(err, pgx.ErrNoRows) {
			return "ended", true
		}
		if err != nil {
			return "unread: " + err.Error(), false
		}
		return fmt.Sprintf("backend %d %s, holding a snapshot of xmin %s", backend, described(state), described(xmin)), false
	})
	released = true
	close(stall.release)
	err := testwait.Receive(t, "the read to answer once its client resumes", read)
	if err == nil {
		t.Fatal("the read answered no error once its client resumed past its transaction's end")
	}
	t.Logf("the read answered %v once its client resumed", err)
}

// prepareStall is a tracer that stalls its connection's client right after pgx has prepared a
// statement whose text holds statement, before the round trip that runs it, until release closes,
// and sends the connection's backend on stalled as it stalls.
type prepareStall struct {
	statement string
	stalled   chan uint32
	release   chan struct{}
}

type prepareStallKey struct{}

func (*prepareStall) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*prepareStall) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *prepareStall) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return context.WithValue(ctx, prepareStallKey{}, strings.Contains(data.SQL, s.statement))
}

func (s *prepareStall) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	if stall, _ := ctx.Value(prepareStallKey{}).(bool); !stall || data.Err != nil {
		return
	}
	s.stalled <- conn.PgConn().PID()
	<-s.release
}
