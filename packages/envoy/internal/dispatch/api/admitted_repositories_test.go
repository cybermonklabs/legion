package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// privacyReaderSubject is a private session watch's projected subject for the privacy rig's
// project PRIV, as its DISPATCH_PRIVACY_READERS entry names it.
const privacyReaderSubject = "system:serviceaccount:legion-priv-sessions:agent-session-watch"

func admittedRepositoriesPath(key string) string {
	return "/api/v1/access/projects/" + key + "/admitted-repositories"
}

// requireAdmittedAnswer holds raw to R13's 200: exactly project, the key asked, and repositories,
// sorted byte-wise, each once, and [] for none. It answers the repositories.
func requireAdmittedAnswer(t *testing.T, key string, raw []byte) []string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("admitted repositories answer %s: %v", raw, err)
	}
	if len(fields) != 2 || fields["project"] == nil || fields["repositories"] == nil {
		t.Fatalf("admitted repositories answer %s, want exactly project and repositories", raw)
	}
	var answer admittedRepositoriesAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Project != key || answer.Repositories == nil {
		t.Fatalf("admitted repositories answer %s, want project %s and a list", raw, key)
	}
	if len(answer.Repositories) == 0 && string(fields["repositories"]) != "[]" {
		t.Fatalf("admitted repositories answer %s, want [] for none", raw)
	}
	if !slices.IsSorted(answer.Repositories) || len(slices.Compact(slices.Clone(answer.Repositories))) != len(answer.Repositories) {
		t.Fatalf("admitted repositories %q are not sorted byte-wise and unique", answer.Repositories)
	}
	return answer.Repositories
}

// requireUnreadAnswer holds the answer of a read that failed: 503 DATABASE_UNAVAILABLE and no
// repositories, never a 200 with an empty or partial list.
func requireUnreadAnswer(t *testing.T, status int, raw []byte) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("a failed read answered %d %s: %v", status, raw, err)
	}
	var code string
	_ = json.Unmarshal(fields["code"], &code)
	if _, listed := fields["repositories"]; status != http.StatusServiceUnavailable || code != "DATABASE_UNAVAILABLE" || listed {
		t.Fatalf("a failed read answered %d %s, want 503 DATABASE_UNAVAILABLE with no repositories", status, raw)
	}
}

// on is r as the subtest t drives it: a request or a transition that fails fails t, from t's own
// goroutine. It shares every server, store and token with r, so it must not restart.
func (r *privacyRouteRig) on(t *testing.T) *privacyRouteRig {
	copied := *r
	copied.t = t
	return &copied
}

// admitted reads R13 for key as who over the rig's real HTTP and holds the answer to its shape.
func (r *privacyRouteRig) admitted(key, who string) []string {
	r.t.Helper()
	return requireAdmittedAnswer(r.t, key, r.expect(http.MethodGet, admittedRepositoriesPath(key), who, nil, http.StatusOK, ""))
}

// repositories reads R7 for key as the rig's access account.
func (r *privacyRouteRig) repositories(key string) projectRepositoriesAnswer {
	r.t.Helper()
	var answer projectRepositoriesAnswer
	if err := json.Unmarshal(r.expect(http.MethodGet, "/api/v1/access/projects/"+key+"/repositories", "access", nil, http.StatusOK, ""), &answer); err != nil {
		r.t.Fatal(err)
	}
	return answer
}

// faulted restarts r's server on a system store each of whose connections faults can cut, every
// other option kept: R13, the privacy reads of declared confirmers and privacy readers, and each
// caller's viewer resolution run on it.
func (r *privacyRouteRig) faulted(faults *statementFaults) {
	r.t.Helper()
	r.options.system = faults.store(r.t, r.database)
	r.restart()
}

// faultMode is how statementFaults cuts a connection under a statement it watches for.
type faultMode int

const (
	faultOff faultMode = iota
	// faultBeforeRead closes the connection as the statement is sent, once: the read never began.
	faultBeforeRead
	// faultAfterFirstRow hands the client the statement's answer up to and including its first
	// DataRow and then closes the connection, before the statement completes, once.
	faultAfterFirstRow
	// faultEveryRead closes the connection as each watched statement is sent, while armed: a
	// poisoned pool, on which any watched read fails.
	faultEveryRead
)

// statementFaults cuts the connections of a store of its own (store) under the statements it is
// armed for, as a database connection lost to Dispatch would cut them: the server side of a
// failed read, before or after it began, with no fake of any pool. The store sends every
// statement's text at each execution (pgx.QueryExecModeDescribeExec), so a statement prepared
// earlier on a connection is still seen.
type statementFaults struct {
	mu      sync.Mutex
	mode    faultMode
	markers [][]byte
	reached int
}

// arm watches for each of statements and cuts by mode; reached starts again from zero.
func (f *statementFaults) arm(mode faultMode, statements ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode, f.reached, f.markers = mode, 0, nil
	for _, statement := range statements {
		f.markers = append(f.markers, []byte(statement))
	}
}

func (f *statementFaults) disarm() { f.arm(faultOff) }

// times is how often the armed fault cut a connection.
func (f *statementFaults) times() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reached
}

// take is the fault a write of p meets: none, or the armed mode where p sends a watched
// statement. A one-shot mode is spent by it.
func (f *statementFaults) take(p []byte) faultMode {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mode == faultOff || !slices.ContainsFunc(f.markers, func(marker []byte) bool { return bytes.Contains(p, marker) }) {
		return faultOff
	}
	mode := f.mode
	if mode != faultEveryRead {
		f.mode = faultOff
	}
	if mode != faultAfterFirstRow {
		f.reached++
	}
	return mode
}

func (f *statementFaults) cutAfterRow() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reached++
}

// store is a store on database's database whose every connection dials through f, in plain text,
// so its answers can be read message by message.
func (f *statementFaults) store(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.TLSConfig = nil
		for _, fallback := range config.ConnConfig.Fallbacks {
			fallback.TLSConfig = nil
		}
		config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
		dial := config.ConnConfig.DialFunc
		if dial == nil {
			dial = (&net.Dialer{}).DialContext
		}
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &faultingConn{Conn: conn, faults: f}, nil
		}
	})
}

var errStatementFault = errors.New("the test cut the database connection under the statement")

// faultingConn is one connection of a statementFaults store. Write and Read run on different
// goroutines (pgx's background reader reads while a slow write goes on), so cutting, which Write
// sets, is atomic; held, pass and cut are Read's alone.
type faultingConn struct {
	net.Conn
	faults  *statementFaults
	cutting atomic.Bool
	held    []byte
	pass    []byte
	cut     bool
}

func (c *faultingConn) Write(p []byte) (int, error) {
	switch c.faults.take(p) {
	case faultBeforeRead, faultEveryRead:
		_ = c.Conn.Close()
		return 0, errStatementFault
	case faultAfterFirstRow:
		c.cutting.Store(true)
	}
	return c.Conn.Write(p)
}

// Read hands the server's bytes on as they come until a statement is armed to be cut after its
// first row. From then on it reads whole messages (a type byte and a four-byte length that counts
// itself), hands them on up to and including the first DataRow, and then closes the connection.
func (c *faultingConn) Read(p []byte) (int, error) {
	if !c.cutting.Load() && len(c.pass) == 0 && !c.cut {
		return c.Conn.Read(p)
	}
	for len(c.pass) == 0 {
		if c.cut {
			_ = c.Conn.Close()
			return 0, errStatementFault
		}
		buffer := make([]byte, 32<<10)
		n, err := c.Conn.Read(buffer)
		c.held = append(c.held, buffer[:n]...)
		c.release()
		if err != nil && len(c.pass) == 0 {
			return 0, err
		}
	}
	n := copy(p, c.pass)
	c.pass = c.pass[n:]
	return n, nil
}

func (c *faultingConn) release() {
	for !c.cut && len(c.held) >= 5 {
		end := 1 + int(binary.BigEndian.Uint32(c.held[1:5]))
		if len(c.held) < end {
			return
		}
		c.pass = append(c.pass, c.held[:end]...)
		if c.held[0] == 'D' {
			c.cut, c.held = true, nil
			c.faults.cutAfterRow()
			return
		}
		c.held = c.held[end:]
	}
}

// TestTheAdmittedRepositoriesRouteListsAdmittedRepositoriesAlone drives each state through
// Dispatch's real routes and reads R13 over real HTTP, beside R7's answer for the same project.
func TestTheAdmittedRepositoriesRouteListsAdmittedRepositoriesAlone(t *testing.T) {
	t.Parallel()
	const base, member, joined = "example/base", "example/member", "example/joined"
	for _, name := range []string{
		"publicProjectAnswersAsR7", "closingProjectListsMembersAndDefault", "privateProjectListsAdmittedRepositories",
		"openJoinNotListed", "readyJoinListedOnceAWriteMakesItAMember", "leftRepositoryStillListed",
		"renamedRepositoryListedUnderBothNames", "returnToPublicAnswersAsR7", "answerHoldsTheTwoKeysAlone",
		"failedReadIs503AndListsNothing", "failureAfterTheReadBeganIs503AndListsNothing", "allPublicAnswersAsR7",
		"r7AnswerUnchanged",
	} {
		t.Run(name, func(t *testing.T) {
			r := repositoryJoinRig(t)
			r.defaultRepository(base)
			r.create("Member workload", member, http.StatusCreated)
			switch name {
			case "publicProjectAnswersAsR7":
				r.create("Hyphenated sort probe", "example/a-c", http.StatusCreated)
				r.create("Adjacent letter ordering", "example/ab", http.StatusCreated)
				got := r.admitted(r.key, "access")
				if want := r.repositories(r.key).Repositories; !slices.Equal(got, want) {
					t.Fatalf("public R13 = %q, R7 = %q", got, want)
				}
				if want := []string{"example/a-c", "example/ab", member}; !slices.Equal(got, want) {
					t.Fatalf("public R13 = %q, want %q", got, want)
				}
			case "closingProjectListsMembersAndDefault":
				r.close()
				if got, want := r.admitted(r.key, "access"), []string{base, member}; !slices.Equal(got, want) {
					t.Fatalf("closing R13 = %q, want the default and the member %q", got, want)
				}
				if admitted := access.RepositoryNames(*r.privacy("alice").AdmittedRepositories); !slices.Equal(admitted, r.admitted(r.key, "access")) {
					t.Fatalf("R13 and the privacy answer's admitted repositories %q disagree", admitted)
				}
			case "privateProjectListsAdmittedRepositories":
				since := r.close()
				r.confirmExcept(since)
				r.ageFloor()
				r.completeCode("")
				if got, want := r.admitted(r.key, "access"), []string{base, member}; !slices.Equal(got, want) {
					t.Fatalf("private R13 = %q, want %q", got, want)
				}
			case "openJoinNotListed":
				r.close()
				join := r.join(joined)
				if got := r.admitted(r.key, "access"); slices.Contains(got, join.Repository) || !slices.Equal(got, []string{base, member}) {
					t.Fatalf("R13 with an open join = %q, want %q alone", got, []string{base, member})
				}
				if !slices.Contains(r.repositories(r.key).Repositories, join.Repository) {
					t.Fatal("R7 no longer lists an open join for discovery")
				}
			case "readyJoinListedOnceAWriteMakesItAMember":
				r.close()
				join := r.join(joined)
				r.ready(join)
				if slices.Contains(r.admitted(r.key, "access"), join.Repository) {
					t.Fatal("R13 lists a ready join no write has used")
				}
				r.create("Consume ready admission", join.Repository, http.StatusCreated)
				if got, want := r.admitted(r.key, "access"), []string{base, joined, member}; !slices.Equal(got, want) {
					t.Fatalf("R13 after the write that used the join = %q, want %q", got, want)
				}
			case "leftRepositoryStillListed":
				r.close()
				join := r.join(joined)
				r.ready(join)
				created := r.create("Departing contributor", join.Repository, http.StatusCreated)
				r.expect(http.MethodPatch, "/api/v2/issues/"+created, "alice", map[string]string{"repo": base}, http.StatusOK, "")
				if got, want := r.admitted(r.key, "access"), []string{base, joined, member}; !slices.Equal(got, want) {
					t.Fatalf("R13 after the repository left = %q, want %q", got, want)
				}
			case "renamedRepositoryListedUnderBothNames":
				r.close()
				id := stableSwitchHarnessRepositoryID(base)
				const renamed = "example/renamed"
				r.githubAnswer(renamed, switchHarnessRepository{ID: &id})
				pass := store.RewriteRenamedRepositories(t.Context(), r.database.Pool, []store.RepoRename{{From: base, To: renamed}}, r.server.deps.GitHub.RepositoryID)
				if err := pass.Err(); err != nil {
					t.Fatal(err)
				}
				if got := r.admitted(r.key, "access"); !slices.Contains(got, base) || !slices.Contains(got, renamed) {
					t.Fatalf("R13 after a rename = %q, want both %s and %s", got, base, renamed)
				}
			case "returnToPublicAnswersAsR7":
				r.close()
				join := r.join(joined)
				r.public()
				got := r.admitted(r.key, "access")
				if want := r.repositories(r.key).Repositories; !slices.Equal(got, want) || slices.Contains(got, join.Repository) {
					t.Fatalf("R13 after the return = %q, R7 = %q, the former join %s", got, want, join.Repository)
				}
			case "answerHoldsTheTwoKeysAlone":
				createSuggestionProject(t, r.handler, "NONE")
				if got := r.admitted("NONE", "access"); len(got) != 0 {
					t.Fatalf("a project with no repository = %q, want []", got)
				}
				// Byte order puts a-c before ab, and a repository two issues name is listed once.
				for _, work := range []struct{ title, repository string }{
					{"Alphabetic boundary", "example/ab"},
					{"Hyphenated sort probe", "example/a-c"},
					{"Repeated source reference", "example/ab"},
				} {
					r.create(work.title, work.repository, http.StatusCreated)
				}
				if got, want := r.admitted(r.key, "access"), []string{"example/a-c", "example/ab", member}; !slices.Equal(got, want) {
					t.Fatalf("public R13 = %q, want %q", got, want)
				}
				r.close()
				r.join(joined)
				raw := r.expect(http.MethodGet, admittedRepositoriesPath(r.key), "access", nil, http.StatusOK, "")
				if got, want := requireAdmittedAnswer(t, r.key, raw), []string{"example/a-c", "example/ab", base, member}; !slices.Equal(got, want) {
					t.Fatalf("closing R13 = %q, want %q", got, want)
				}
				if bytes.Contains(raw, []byte("repository_ids")) || bytes.Contains(raw, []byte(joined)) {
					t.Fatalf("the closing answer holds more than project and repositories: %s", raw)
				}
			case "failedReadIs503AndListsNothing", "failureAfterTheReadBeganIs503AndListsNothing":
				r.close()
				if name == "failedReadIs503AndListsNothing" {
					// A public chain Dispatch cannot follow to its end fails the read whole, as R7's does.
					createSuggestionProject(t, r.handler, "DEEP")
					if _, err := r.database.Pool.Exec(t.Context(), `insert into issues(key,project_key,number,title,parent_key,created_by,rank)
						select 'DEEP-'||n,'DEEP',n,'Legacy chain '||n,case when n=1 then null else 'DEEP-'||(n-1) end,
						'{"kind":"user","id":"alice"}',lpad(n::text,8,'0') from generate_series(1,$1) n`, refs.IssueDepthCap+3); err != nil {
						t.Fatal(err)
					}
					status, raw := r.request(http.MethodGet, admittedRepositoriesPath("DEEP"), "access", nil)
					requireUnreadAnswer(t, status, raw)
					r.expect(http.MethodGet, "/api/v1/access/projects/DEEP/repositories", "access", nil, http.StatusInternalServerError, "")
				}
				faults := &statementFaults{}
				r.faulted(faults)
				mode := faultBeforeRead
				if name == "failureAfterTheReadBeganIs503AndListsNothing" {
					mode = faultAfterFirstRow
				}
				for _, who := range []string{"access", "session-watch"} {
					faults.arm(mode, admittedRepositoriesQuery)
					status, raw := r.request(http.MethodGet, admittedRepositoriesPath(r.key), who, nil)
					requireUnreadAnswer(t, status, raw)
					if reached := faults.times(); reached != 1 {
						t.Fatalf("%s: the fault cut %d reads, want the one the request made", who, reached)
					}
				}
				faults.disarm()
				if got, want := r.admitted(r.key, "access"), []string{base, member}; !slices.Equal(got, want) {
					t.Fatalf("R13 once the database answers again = %q, want %q", got, want)
				}
			case "allPublicAnswersAsR7":
				createSuggestionProject(t, r.handler, "PUBB")
				createSuggestionProject(t, r.handler, "EMPTY")
				r.expect(http.MethodPut, "/api/v1/projects/EMPTY/default-repository", "alice", map[string]string{"repo": "example/unused"}, http.StatusOK, "")
				for _, work := range []struct{ title, repository string }{
					{"Zeta catalogue import", "example/zeta"},
					{"Alpha migration notes", "example/alpha"},
					{"Independent deployment repair", "example/zeta"},
				} {
					r.expect(http.MethodPost, "/api/v2/issues", "alice", map[string]any{"project": "PUBB", "title": work.title, "repo": work.repository}, http.StatusCreated, "")
				}
				for _, key := range []string{r.key, "PUBB", "EMPTY"} {
					if got, want := r.admitted(key, "access"), r.repositories(key).Repositories; !slices.Equal(got, want) {
						t.Fatalf("all public, %s: R13 = %q, R7 = %q", key, got, want)
					}
				}
				r.expect(http.MethodGet, admittedRepositoriesPath("MISSING"), "access", nil, http.StatusNotFound, "PROJECT_NOT_FOUND")
				var rows int
				if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from project_repository_admissions`).Scan(&rows); err != nil || rows != 0 {
					t.Fatalf("all public: %d admissions, %v", rows, err)
				}
			case "r7AnswerUnchanged":
				raw := r.expect(http.MethodGet, "/api/v1/access/projects/"+r.key+"/repositories", "access", nil, http.StatusOK, "")
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != 2 || fields["repository_ids"] != nil {
					t.Fatalf("public R7 answer changed shape: %s", raw)
				}
				since := r.close()
				join := r.join(joined)
				closed := r.repositories(r.key)
				if !slices.Contains(closed.Repositories, join.Repository) || closed.RepositoryIDs == nil ||
					!slices.ContainsFunc(*closed.RepositoryIDs, func(id access.RepositoryIdentity) bool { return id.Repository == join.Repository }) {
					t.Fatalf("closing R7 no longer answers its fenced set with ids: %+v", closed)
				}
				if slices.Contains(r.admitted(r.key, "access"), join.Repository) {
					t.Fatal("R13 lists the open join R7 lists")
				}
				r.confirmExcept(since)
				r.ageFloor()
				r.completeCode("")
				private := r.repositories(r.key)
				if !slices.Equal(private.Repositories, closed.Repositories) || private.RepositoryIDs == nil || len(*private.RepositoryIDs) != len(*closed.RepositoryIDs) {
					t.Fatalf("private R7 = %+v, want the closing fenced set %+v", private, closed)
				}
				if slices.Contains(r.admitted(r.key, "access"), join.Repository) {
					t.Fatal("private R13 lists the open join R7 lists")
				}
			}
		})
	}
}

// TestOnlyAccessAccountsReadTheAdmittedRepositoriesRoute holds R13's complete caller list on the
// package's server: the access accounts, the directly verified subject declared for session-watch
// and a privacy reader for its own key read it, and every other caller kind is refused before any
// project is looked up.
func TestOnlyAccessAccountsReadTheAdmittedRepositoriesRoute(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	const subject = "system:serviceaccount:example:broker"
	const watch = "system:serviceaccount:example:session-watch"
	const fence = "system:serviceaccount:example:store-fence"
	const reader = "system:serviceaccount:legion-brk-sessions:agent-session-watch"
	const stranger = "system:serviceaccount:example:stranger"
	mint := func(subject string) string {
		return issuer.Mint(t, issuer.signing, issuer.Claims(subject, serviceTokenAudience))
	}
	rig := newBrokerTokenRigOn(t, testServerOptions{
		oidc: issuer.verifier(t), accessAccounts: []string{subject},
		closingConfirmers: map[string]string{"session-watch": watch, "store-fence": fence},
		privacyReaders:    map[string]string{reader: brokerTestProject},
	})
	createSuggestionProject(t, rig.handler, brokerTestProject)
	createSuggestionProject(t, rig.handler, "OTHER")
	personal := mintPersonalToken(t, rig.handler, "alice", "admitted-repositories-reader", nil)
	caller := newBrokerCaller(t)
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	path := admittedRepositoriesPath(brokerTestProject)
	for _, row := range []struct {
		name    string
		status  int
		code    string
		request func() *httptest.ResponseRecorder
	}{
		{"accessAccount", http.StatusOK, "", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, mint(subject))
		}},
		{"sessionWatchConfirmer", http.StatusOK, "", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, mint(watch))
		}},
		{"privacyReaderOfTheProject", http.StatusOK, "", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, mint(reader))
		}},
		{"otherListedConfirmer", http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, mint(fence))
		}},
		{"unlistedServiceAccount", http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, mint(stranger))
		}},
		{"person", http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED", func() *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		}},
		{"personalToken", http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, personal.Token)
		}},
		{"sharedToken", http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, "agent-token")
		}},
		{"daemon", http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED", func() *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, http.MethodGet, path, "daemon", nil))
		}},
	} {
		response := row.request()
		requireAccessTokenStatus(t, response, row.status, row.code)
		if row.status == http.StatusOK {
			if got := requireAdmittedAnswer(t, brokerTestProject, response.Body.Bytes()); len(got) != 0 {
				t.Fatalf("%s: a project with no repository = %q", row.name, got)
			}
		}
	}
	missing := admittedRepositoriesPath("NONE")
	requireAccessTokenStatus(t, agentRequest(t, rig.handler, http.MethodGet, missing, nil, mint(subject)), http.StatusNotFound, "PROJECT_NOT_FOUND")
	requireAccessTokenStatus(t, agentRequest(t, rig.handler, http.MethodGet, missing, nil, mint(stranger)), http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
	requireAccessTokenStatus(t, agentRequest(t, rig.handler, http.MethodGet, admittedRepositoriesPath("OTHER"), nil, mint(reader)), http.StatusNotFound, "PROJECT_NOT_FOUND")
	// R7 keeps its own list: the session watch is refused it, and the reader is held to its reads.
	repositories := "/api/v1/access/projects/" + brokerTestProject + "/repositories"
	requireAccessTokenStatus(t, agentRequest(t, rig.handler, http.MethodGet, repositories, nil, mint(watch)), http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
	requireAccessTokenStatus(t, agentRequest(t, rig.handler, http.MethodGet, repositories, nil, mint(reader)), http.StatusForbidden, "PRIVACY_READER_ROUTE")
	requireAccessTokenStatus(t, agentRequest(t, rig.handler, http.MethodGet, repositories, nil, mint(subject)), http.StatusOK, "")
}

// TestTheAdmittedRouteUsesOnlyItsDeclaredCallerPermissions reads R13 over real HTTP with the real
// broker's tokens and the fixture issuer's projected tokens: the shared watch reads it for every
// project in every state by its own declared entry, a privacy reader for its own key, and no other
// confirmer, claimed name or broker token gains it.
func TestTheAdmittedRouteUsesOnlyItsDeclaredCallerPermissions(t *testing.T) {
	t.Parallel()
	const watched = "example/watched"
	r := newPrivacyRouteRig(t, func(c *privacyRigConfig) {
		c.daemon = true
		c.brokerOptions = append(c.brokerOptions, ciphertest.WithServiceExchangeAccount(c.confirmers["session-watch"], "shared-watch-broker-control"))
	})
	r.defaultRepository(watched)
	createSuggestionProject(t, r.handler, "PUBX")
	createSuggestionProject(t, r.handler, "PRVX")
	if _, err := r.database.Pool.Exec(t.Context(), `update projects set visibility='private' where key='PRVX'`); err != nil {
		t.Fatal(err)
	}
	service := r.confirmers["session-watch"]
	serviceToken, serviceClient, _ := r.exchange(service, "shared-watch-broker")
	requireServiceOnlyBrokerToken(t, r, serviceToken, service)
	r.options.privacyReaders = map[string]string{privacyReaderSubject: r.key}
	faults := &statementFaults{}
	r.faulted(faults)
	mint := func(subject string) string {
		return r.issuer.Mint(t, r.issuer.signing, r.issuer.Claims(subject, serviceTokenAudience))
	}
	r.tokens["reader"] = mint(privacyReaderSubject)
	r.tokens["broker-service-projected"] = mint(service)
	r.tokens["claimed-stopper"] = mint("session-watch")
	key := r.key
	path := admittedRepositoriesPath(key)

	t.Run("sharedWatchWithoutAccessAccountEntry", func(t *testing.T) {
		s := r.on(t)
		if slices.Contains(s.options.accessAccounts, s.confirmers["session-watch"]) {
			t.Fatal("the shared watch is an access account")
		}
		read := func(state string) {
			t.Helper()
			for _, project := range []string{key, "PUBX", "PRVX"} {
				if got, want := s.admitted(project, "session-watch"), s.admitted(project, "access"); !slices.Equal(got, want) {
					t.Fatalf("%s, %s: the shared watch read %q, an access account %q", state, project, got, want)
				}
			}
		}
		read("public")
		since := s.close()
		read("closing")
		s.confirmExcept(since)
		s.ageFloor()
		s.completeCode("")
		read("private")
		if got := s.admitted(key, "session-watch"); !slices.Equal(got, []string{watched}) {
			t.Fatalf("private R13 for the shared watch = %q, want %q", got, []string{watched})
		}
	})
	t.Run("privateReaderOwnKey", func(t *testing.T) {
		s := r.on(t)
		if got := s.admitted(key, "reader"); !slices.Equal(got, []string{watched}) {
			t.Fatalf("the reader's own private R13 = %q, want %q", got, []string{watched})
		}
	})
	for name, foreign := range map[string]string{"privateReaderForeignPublicKeyRefused": "PUBX", "privateReaderForeignPrivateKeyRefused": "PRVX"} {
		t.Run(name, func(t *testing.T) {
			s := r.on(t)
			defer faults.disarm()
			faults.arm(faultEveryRead, projectPrivacyQuery, admittedRepositoriesQuery, access.VisibleProjectsSQL())
			s.expect(http.MethodGet, admittedRepositoriesPath(foreign), "reader", nil, http.StatusNotFound, "PROJECT_NOT_FOUND")
			if reached := faults.times(); reached != 0 {
				t.Fatalf("%s: %d project reads before the refusal, want none", foreign, reached)
			}
			// The poisoned pool is live: the reader's own key is read, and fails whole.
			status, raw := s.request(http.MethodGet, path, "reader", nil)
			requireUnreadAnswer(t, status, raw)
			if faults.times() == 0 {
				t.Fatal("the own key's read did not reach the poisoned pool")
			}
		})
	}
	t.Run("otherCorrectlyAuthenticatedConfirmerRefused", func(t *testing.T) {
		s := r.on(t)
		for _, stopper := range []string{"store-fence", "ci-exchange", "scheduler", "scheduler-transcripts", "ctx-publish"} {
			s.expect(http.MethodGet, path, stopper, nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		}
		// Each keeps the privacy read its declaration gives it.
		s.expect(http.MethodGet, "/api/v2/projects/"+key+"/privacy", "store-fence", nil, http.StatusOK, "")
	})
	t.Run("claimedStopperNameRefused", func(t *testing.T) {
		s := r.on(t)
		s.expect(http.MethodGet, path, "claimed-stopper", nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		s.expect(http.MethodGet, path+"?stopper=session-watch", "store-fence", nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		s.expect(http.MethodGet, path, "alice", nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
	})
	t.Run("brokerServiceNameDoesNotImpersonateProjectedCaller", func(t *testing.T) {
		s := r.on(t)
		requireBrokerTokenIsItsService(t, s, serviceClient, serviceToken, service)
		if got := s.admitted(key, "broker-service-projected"); !slices.Equal(got, []string{watched}) {
			t.Fatalf("the directly verified shared-watch subject = %q", got)
		}
		status, raw := s.dpop(serviceClient, serviceToken, http.MethodGet, path)
		requireStatusCode(t, status, raw, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		// The independent K-listed daemon token also gains no R13 permission.
		s.expect(http.MethodGet, path, "daemon", nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
	})
	t.Run("sharedWatchGetsNoOtherAccessRoute", func(t *testing.T) {
		s := r.on(t)
		before := s.admitted(key, "access")
		for _, other := range []string{
			"/api/v1/access/projects/" + key + "/repositories", "/api/v2/access-answers/" + key + "/repositories",
			"/api/v2/access-answers/" + key + "/admitted-repositories",
			"/api/v1/access/projects/" + key, "/api/v2/access-answers/" + key, "/api/v2/access/person?person=alice",
		} {
			s.expect(http.MethodGet, other, "session-watch", nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		}
		s.expect(http.MethodHead, path, "session-watch", nil, http.StatusForbidden, "")
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			if status, raw := s.request(method, path, "session-watch", map[string]any{}); status < http.StatusBadRequest {
				t.Fatalf("%s R13 as the shared watch = %d %s, want a refusal", method, status, raw)
			}
		}
		if status, raw := s.request(http.MethodPut, "/api/v1/projects/"+key+"/default-repository", "session-watch", map[string]string{"repo": "example/moved"}); status < http.StatusBadRequest {
			t.Fatalf("a default repository write as the shared watch = %d %s, want a refusal", status, raw)
		}
		s.expect(http.MethodPut, "/api/v2/projects/"+key+"/privacy/confirmations/store-fence", "session-watch",
			map[string]any{"closing_since": "2026-01-01T00:00:00Z"}, http.StatusForbidden, "CLOSING_CONFIRMER_REQUIRED")
		if after := s.admitted(key, "access"); !slices.Equal(before, after) {
			t.Fatalf("the shared watch's refused writes changed R13: %q => %q", before, after)
		}
	})
	t.Run("sharedWatchRefusedDuringUnreadableRepositoryRead", func(t *testing.T) {
		s := r.on(t)
		defer faults.disarm()
		for _, mode := range []faultMode{faultBeforeRead, faultAfterFirstRow} {
			for _, who := range []string{"session-watch", "access", "reader"} {
				faults.arm(mode, admittedRepositoriesQuery)
				status, raw := s.request(http.MethodGet, path, who, nil)
				requireUnreadAnswer(t, status, raw)
				if reached := faults.times(); reached != 1 {
					t.Fatalf("%s, mode %d: the fault cut %d reads, want the one the request made", who, mode, reached)
				}
			}
		}
		faults.disarm()
		if got := s.admitted(key, "session-watch"); !slices.Equal(got, []string{watched}) {
			t.Fatalf("R13 once the database answers again = %q", got)
		}
	})
}
