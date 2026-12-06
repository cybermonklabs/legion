package api

// rls_world_test.go is the fixture the row-security tests of plan.md (INFRA-6168) share: a test
// server built as production builds it, the request store and the system store from testDeps,
// and a world of people, projects and content in which some projects are private, some people
// are limited members, and every kind of object exists on each side of a project's visibility.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The people of the world. Every login is one the test header identity signs in.
const (
	// rlsOwner is a full member who owns the two private projects, so she sees every project.
	rlsOwner = "alice"
	// rlsMember is a full member no access list names: he sees every public project and no
	// private one.
	rlsMember = "bob"
	// rlsGrouped is a limited member of the group rlsGroup, which rlsHush's access list names.
	rlsGrouped = "lena"
	// rlsListed is a limited member rlsVeil's and rlsList's access lists name directly.
	rlsListed = "liam"
	// rlsUnlisted is a limited member no access list names, directly or through a group: he sees
	// no project at all, a public one included (the architect's ruling on departure 6).
	rlsUnlisted = "una"
	// rlsGroup is the access group rlsHush's list names.
	rlsGroup = "crew"
)

// The projects of the world.
const (
	// rlsOpen is public and lists nobody.
	rlsOpen = "OPEN"
	// rlsHush is private, owned by rlsOwner, and lists the group rlsGroup.
	rlsHush = "HUSH"
	// rlsVeil is private, owned by rlsOwner, and lists rlsListed.
	rlsVeil = "VEIL"
	// rlsList is public and lists rlsListed.
	rlsList = "LIST"
	// rlsMissingProject and rlsMissingIssue name a project and an issue nobody holds.
	rlsMissingProject = "NONE"
	rlsMissingIssue   = "NONE-1"
)

// rlsWord is the word only one project's content holds, so a search, a list or a read that
// answers it answers a row of that project; every project's content also holds rlsCommonWord.
var rlsWord = map[string]string{rlsOpen: "pangolin", rlsHush: "quokka", rlsVeil: "narwhal", rlsList: "axolotl"}

// rlsCommonWord is the word every project's content holds.
const rlsCommonWord = "lantern"

// rlsPriorityName is the name of the priority seeded beside each project's content: a word no
// project's content holds, since a priority belongs to no project (plan D4) and every open viewer
// reads it and its events whichever project's issue advances it.
var rlsPriorityName = map[string]string{rlsOpen: "heron", rlsHush: "ibis", rlsVeil: "egret", rlsList: "stork"}

// rlsMeaningQuery is the words a meaning search sends: the fake embedder answers them with the
// vector it answers every text it holds no vector for, so every embedded item is as close to them
// as it can be and the meaning leg finds each one the viewer may read.
const rlsMeaningQuery = "meaning probe"

// rlsContent is what the world holds of one project: its first issue and the objects on it.
type rlsContent struct {
	project, word string
	// issue is the project's first issue, "<project>-1", and spec its primary document.
	issue, spec string
	// comment is a remark of rlsOwner's; bobComment a note of rlsMember's, made while the
	// project was public, which reply answers; bobDoomed a second note of his, which a delete
	// is aimed at; sessionComment a remark of session.
	comment, bobComment, reply, bobDoomed, sessionComment string
	// session is the session that wrote sessionComment, and only in this project.
	session string
	// ask is an ask of rlsOwner's handed to rlsMember; message a message of rlsOwner's; guide a
	// project document; priority a priority the issue advances.
	ask, message, guide, priority string
	// cite is a remark of this project that cites another project's issue (HUSH's cites OPEN-1),
	// empty for a project whose content cites nothing.
	cite string
}

// ids is every object id the content holds.
func (c rlsContent) ids() []string {
	return []string{c.spec, c.comment, c.bobComment, c.reply, c.bobDoomed, c.sessionComment, c.ask, c.message, c.guide, c.cite}
}

// rlsServerConfig is what a row-security test server is built with beside its stores.
type rlsServerConfig struct {
	// embedder wires meaning search; nil is the deployment with none.
	embedder embed.Embedder
	// broker, when set, is the stub secrets broker the server asks about a broker token.
	broker *ciphertokentest.StubBroker
	// parentStatusRule turns DISPATCH_PARENT_STATUS_RULE on.
	parentStatusRule bool
	// system replaces the system store testDeps answers: a traced store on the same database.
	system *store.Store
	// asOwner builds the baseline server of TestAllPublicDeploymentUnchanged: a request store that
	// sends the viewer's settings as the owner (storetest.RequestAsOwner), meeting no policy.
	asOwner bool
	// app and githubAPIBase wire the GitHub App at a fake GitHub (architectureAppOptions); nil
	// and empty leave the client in its "no app credentials" state.
	app           *auth.AppConfig
	githubAPIBase string
	// streamHeartbeat replaces the sockets' fifteen-second heartbeat (Deps.StreamHeartbeat), on
	// which a live socket and a document socket resolve their caller again; zero keeps it.
	streamHeartbeat time.Duration
	// liveSocketClock is Deps.LiveSocketClock: a socket row passes clocktest.Held(), so no pong
	// deadline a loaded machine runs past ends a socket the row reads.
	liveSocketClock clock.Clock
	// agentStream is the live agent conversation relay (Deps.AgentStream); nil is the deployment
	// with none.
	agentStream agentstream.Source
	// envoyURL points the listener client at a fake listener; empty leaves it unconfigured.
	envoyURL string
	// requestTracer, when set, sees every statement of the request store and of nothing else: the
	// request store is opened from a traced store on database (storetest.TracedStore), and the
	// system store stays database itself.
	requestTracer pgx.QueryTracer
	// answerer is Deps.Answerer, the model a going run asks; nil is a deployment with none.
	answerer Answerer
	// oidc verifies a workload's service-account token (Deps.OIDC); nil admits none.
	oidc ServiceTokenVerifier
	// closingConfirmers binds each stopper to the projected subject that may confirm its joins.
	closingConfirmers map[string]string
	// searchHedgeAfter is Deps.SearchHedgeAfter (DISPATCH_SEARCH_HEDGE_AFTER): how long a search of
	// the present lets its meaning statement run alone before its keyword read starts beside it
	// (runHedgedMeaningSearch); zero is the deployment that does not hedge.
	searchHedgeAfter time.Duration
	// mergeWindowRepos is DepsInput.MergeWindowRepos (DISPATCH_MERGE_WINDOW_REPOS): the
	// repositories the merge window runs for; nil is the window off.
	mergeWindowRepos []string
}

// rlsServer is one test server and what it was built of.
type rlsServer struct {
	handler  http.Handler
	served   *server
	deps     Deps
	mux      *recordingMux
	database *store.Store
}

// recordingMux is the mux register mounts a server on, keeping the pattern of each mount, as
// routes' TestAKeyedWriteNeverRunsUnkeyed reads the mounting.
type recordingMux struct {
	*http.ServeMux
	mu       sync.Mutex
	patterns []string
}

func newRecordingMux() *recordingMux { return &recordingMux{ServeMux: http.NewServeMux()} }

func (m *recordingMux) Handle(pattern string, handler http.Handler) {
	m.record(pattern)
	m.ServeMux.Handle(pattern, handler)
}

func (m *recordingMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.record(pattern)
	m.ServeMux.HandleFunc(pattern, handler)
}

func (m *recordingMux) record(pattern string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.patterns = append(m.patterns, pattern)
}

// mounted is every pattern register mounted, in its order.
func (m *recordingMux) mounted() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.patterns)
}

// newRLSServer builds a server on database as production builds one: Store the request store and
// System database (testDeps), a document service on the system store whose socket admission reads
// on the request store (docs.Deps.Request), the header identity, the deployment's shared token,
// and what config adds.
func newRLSServer(t *testing.T, database *store.Store, config rlsServerConfig) *rlsServer {
	t.Helper()
	requestBase := database
	if config.requestTracer != nil {
		requestBase = storetest.TracedStore(t, database, config.requestTracer)
	}
	var input DepsInput
	if config.asOwner {
		input = DepsInput{Store: storetest.RequestAsOwner(t, requestBase), System: database}
	} else {
		input = testDeps(t, requestBase)
		input.System = database
	}
	if config.system != nil {
		input.System = config.system
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Request: input.Store, Events: broker, Origins: testOrigins, Settle: 20 * time.Millisecond, Identity: headerIdentity(database)})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	input.Identity = headerIdentity(database)
	input.AgentTokens = sharedAgentTokens(t, "agent-token")
	input.ServerURL = testServerURL
	input.Docs = documents
	input.Events = broker
	input.SpecForm = specFormOn(t, "", testOrigins, documents)
	input.AgentPublisher = NewAgentPublishRecorder()
	input.ListenerTakeoverWindow = testTakeoverWindow
	input.HorizonStallAfter = horizontest.StallWarning
	input.HorizonWarnEvery = horizontest.StallWarning
	input.Embedder = config.embedder
	input.StreamHeartbeat = config.streamHeartbeat
	input.AgentStream = config.agentStream
	input.EnvoyURL, input.EnvoyAccountTokenFile = config.envoyURL, testEnvoyAccountTokenFile(t, config.envoyURL)
	input.App, input.GitHubAPIBase = config.app, config.githubAPIBase
	input.Answerer, input.OIDC = config.answerer, config.oidc
	input.ClosingConfirmers = config.closingConfirmers
	input.SearchHedgeAfter = config.searchHedgeAfter
	input.MergeWindowRepos = config.mergeWindowRepos
	input.ParentStatusRule = ParentStatusRule{on: config.parentStatusRule}
	if config.broker != nil {
		input.BrokerTokens = rlsBrokerVerifier(t, database, config.broker)
	}
	deps, err := NewDeps(input)
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = config.liveSocketClock
	mux := newRecordingMux()
	served := register(mux, t.Context(), deps)
	// The quiet wait (awaitQuietDatabase) finds the server by its database's name and waits out its
	// background work and its document service's; the registration counts its read workers too,
	// which awaitWork waits for.
	registerQuietServer(t, database, served, documents)
	t.Cleanup(func() { waitBackgroundOf(t, served) })
	return &rlsServer{handler: mux, served: served, deps: deps, mux: mux, database: database}
}

// rlsBrokerVerifier is the broker-token check newBrokerTokenRigOn builds, asking broker.
func rlsBrokerVerifier(t *testing.T, database *store.Store, broker *ciphertokentest.StubBroker) *ciphertoken.Verifier {
	t.Helper()
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL:         broker.Server.URL,
		Account:           ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile(t, credentialTestAccountToken)),
		Origins:           []string{testServerURL},
		Replay:            store.NewDPoPProofs(database.Pool),
		Address:           auth.ForwardedAddress,
		ServesReadOnly:    true,
		ServesResults:     true,
		ServesApproveOnly: true,
	})
	if err != nil {
		t.Fatalf("build the broker token verifier: %v", err)
	}
	return verifier
}

// serve carries one request through the server and answers what it answered, waiting through
// the shared wait, whose one bound is the test binary's deadline.
func (s *rlsServer) serve(t *testing.T, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		s.handler.ServeHTTP(response, request)
		answered <- response
	}()
	return testwait.Receive(t, request.Method+" "+request.URL.String()+" to answer", answered)
}

// as is one request of login's browser: the test header identity's sign-in.
func (s *rlsServer) as(t *testing.T, login, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return s.serve(t, withPerson(brokerRequest(t, method, target, body, "", ""), login))
}

// asOK is as, failing the test unless the answer's status is want.
func (s *rlsServer) asOK(t *testing.T, login, method, target string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := s.as(t, login, method, target, body)
	if response.Code != want {
		t.Fatalf("%s %s as %s: status=%d body=%s, want %d", method, target, login, response.Code, response.Body.String(), want)
	}
	return response
}

// readHolding is login's GET of target, holding etag in If-None-Match where it is not empty.
func (s *rlsServer) readHolding(t *testing.T, login, target, etag string) *httptest.ResponseRecorder {
	t.Helper()
	request := withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), login)
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	return s.serve(t, request)
}

// bearer is one request presenting token as a bearer: a personal token, or the shared token.
func (s *rlsServer) bearer(t *testing.T, token, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return s.serve(t, brokerRequest(t, method, target, body, "Bearer "+token, ""))
}

// awaitWork waits until no work the server's earlier requests left running is left: every comment
// mention send, the boot mark, every read stage, the term statistics refreshes of every project
// and every detached run.
func (s *rlsServer) awaitWork(t *testing.T) {
	t.Helper()
	// A comment's request queues its mention sends before it answers, and the mention sender makes
	// them after (comment_create.go), so a row that reads the listener after a write waits until the
	// sender holds no send, queued, parked or in flight: a "nothing sent" check then counts every
	// send the write could cause. The settles those sends write are awaited below with the rest.
	if mentions := s.served.mentions; mentions != nil {
		waitUntil(t, "the mention sender to hold no send", func() bool {
			queued, inFlight := queuedAndInFlight(mentions)
			return queued+inFlight == 0
		})
	}
	rows, err := s.database.Pool.Query(context.Background(), `select key from projects`)
	if err != nil {
		t.Fatalf("list the projects whose statistics may be refreshing: %v", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the project keys: %v", err)
	}
	idle := make(chan struct{})
	go func() {
		defer close(idle)
		if mark := s.served.bootMark; mark != nil {
			<-mark
		}
		s.served.readWorkers.wait()
		for _, project := range projects {
			<-s.served.termStats.DoChan(project, func() (any, error) { return nil, nil })
		}
		s.served.detached.wait()
	}()
	testwait.Receive(t, "the server's background work to end", idle)
}

// text is the one text a statement answers, read on the server's database.
func (s *rlsServer) text(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var text string
	if err := s.database.Pool.QueryRow(context.Background(), sql, args...).Scan(&text); err != nil {
		t.Fatalf("read %q: %v", sql, err)
	}
	return text
}

// rlsWorld is the world TestDispatchRLSReadsWritesAndSearch reads: the system store, the server
// on its request store, the stub broker and the caller whose key every broker token is bound to,
// the fake embedder, and what each project holds.
type rlsWorld struct {
	*rlsServer
	broker   *ciphertokentest.StubBroker
	caller   *brokerCaller
	embedder *fakeEmbedder
	content  map[string]rlsContent
	// tokens counts the broker tokens said to the stub broker, for their names.
	tokens int
}

// seedRLSPeople records the world's people with their member kinds and the group rlsGroup with
// rlsGrouped in it, written straight to the tables (a group's write takes a limited member too,
// access.PutGroup, since INFRA-6168's work step 4).
func seedRLSPeople(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into people (email, member_kind) values
			('alice', 'full'), ('bob', 'full'), ('lena', 'restricted'), ('liam', 'restricted'), ('una', 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind;
		insert into access_groups (name, owner) values ('crew', 'alice');
		insert into access_group_members (group_name, person) values ('crew', 'lena');
		-- The session ties are filled, as the backfill cmd/dispatch runs at start
		-- (access.FillSessionProjects) leaves them: an open viewer reads a session that wrote in
		-- no project it does not see (access.SessionClause).
		insert into session_projects_filled default values;
	`); err != nil {
		t.Fatalf("seed the world's people: %v", err)
	}
}

// listOnProject writes one entry of project's access list, a person or a group, as an owner's
// write of it would.
func listOnProject(t *testing.T, database *store.Store, project, kind, principal string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, $2, $3, '{"kind":"user","id":"alice"}')
	`, project, kind, principal); err != nil {
		t.Fatalf("list %s %s on %s: %v", kind, principal, project, err)
	}
}

// makeRLSPrivate makes project private with rlsOwner its owner, in one transaction of the system
// store, as the project-owner command does, writing no bucket (access.NoBucket).
func makeRLSPrivate(t *testing.T, database *store.Store, broker *events.Broker, project string) {
	t.Helper()
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: rlsOwner}
	if err := access.WriteWithBucket(ctx, database.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		if _, _, err := access.SetOwner(ctx, tx, bucket, broker, project, rlsOwner, by); err != nil {
			return fmt.Errorf("give %s to %s: %w", project, rlsOwner, err)
		}
		if _, _, err := access.SetVisibility(ctx, tx, bucket, broker, project, model.ProjectPrivate, by); err != nil {
			return fmt.Errorf("make %s private: %w", project, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("the visibility write: %v", err)
	}
}

// makeRLSPrivateAdmittingMembers prepares an already-populated project's private fixture.
// Its closing admits the existing members with the ids read from GitHub before the transaction.
// makeRLSPrivate stays the fixture for projects with no repository members.
func makeRLSPrivateAdmittingMembers(t *testing.T, database *store.Store, broker *events.Broker, project string) {
	t.Helper()
	ctx := t.Context()
	members, err := access.RepositoryMembers(ctx, database.Pool, project)
	if err != nil {
		t.Fatalf("read %s's repository members before closing: %v", project, err)
	}
	fake := newSwitchHarnessGitHub(t, t.TempDir())
	github, err := githubapp.New(fake.app(t), fake.server.URL)
	if err != nil {
		t.Fatalf("open the closing fixture's GitHub client: %v", err)
	}
	ids := make(map[string]int64, len(members))
	for _, repository := range members {
		owner, name, _ := strings.Cut(repository, "/")
		id, err := github.RepositoryID(ctx, owner, name)
		if err != nil {
			t.Fatalf("read %s's identity before closing %s: %v", repository, project, err)
		}
		ids[repository] = id
	}
	by := model.Actor{Kind: "user", ID: rlsOwner}
	if err := access.WriteWithBucket(ctx, database.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		if _, _, err := access.SetOwner(ctx, tx, bucket, broker, project, rlsOwner, by); err != nil {
			return err
		}
		if _, _, err := access.StartClosing(ctx, tx, bucket, broker, project, by, ids); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, bucket, broker, project, model.ProjectPrivate, by)
		return err
	}); err != nil {
		t.Fatalf("admit %s's members and make it private: %v", project, err)
	}
}

// newRLSWorld builds the world: the people, the server, the four projects and their content,
// written while every project is public, then the access lists, then HUSH and VEIL made private,
// then the projects each session acted in filled as Dispatch fills them at start.
func newRLSWorld(t *testing.T) *rlsWorld {
	t.Helper()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	world := &rlsWorld{
		broker:   ciphertokentest.NewStubBroker(t),
		caller:   newBrokerCaller(t),
		embedder: &fakeEmbedder{vectors: map[string][]float32{rlsMeaningQuery: defaultVector()}},
		content:  map[string]rlsContent{},
	}
	world.rlsServer = newRLSServer(t, database, rlsServerConfig{embedder: world.embedder, broker: world.broker})
	for _, project := range []string{rlsOpen, rlsHush, rlsVeil, rlsList} {
		world.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	for _, project := range []string{rlsOpen, rlsHush} {
		world.content[project] = world.seedContent(t, project)
	}
	for _, project := range []string{rlsVeil, rlsList} {
		word := rlsWord[project]
		issue := createdIssue(t, "file "+project+"'s issue", world.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": fmt.Sprintf("The %s %s issue", word, rlsCommonWord), "spec": fmt.Sprintf("# Spec\n\nThe %s %s spec.\n", word, rlsCommonWord), "force": true,
		}))
		world.content[project] = rlsContent{project: project, word: word, issue: issue.Key, spec: issue.PrimaryArtifactID}
	}
	// HUSH's comment cites OPEN-1: a source in a project bob does not see, pointing at an issue he
	// does.
	cite := createThreadComment(t, world.handler, world.content[rlsHush].issue, map[string]any{
		"body": "The " + rlsWord[rlsHush] + " " + rlsCommonWord + " cites dispatch://" + world.content[rlsOpen].issue + ".",
	}, rlsOwner)
	hush := world.content[rlsHush]
	hush.cite = cite.ID
	world.content[rlsHush] = hush
	listOnProject(t, database, rlsHush, "group", rlsGroup)
	listOnProject(t, database, rlsVeil, "person", rlsListed)
	listOnProject(t, database, rlsList, "person", rlsListed)
	makeRLSPrivate(t, database, world.deps.Events, rlsHush)
	makeRLSPrivate(t, database, world.deps.Events, rlsVeil)
	// seedRLSPeople wrote session_projects_filled's row, the stand-in a world had before the
	// backfill existed. This world's sessions act under the shared token that names them in the
	// body, an act whose append records no pair (events' queueSessionProject records proven
	// sessions alone), so that row placed no session in any project, and while HUSH is private
	// SessionClause passed bob no session but his own. The backfill Dispatch runs at start records
	// each such act's pair, every one of them stored before its line (access.FillSessionProjects),
	// and writes the row again.
	if _, err := database.Pool.Exec(context.Background(), `delete from session_projects_filled`); err != nil {
		t.Fatalf("take back the stand-in filled row: %v", err)
	}
	actsFill(t, database)
	awaitSettledDocuments(t, database)
	processAllPending(t, database, world.embedder)
	world.awaitWork(t)
	return world
}

// writerAdmitting prepares a legacy repository fixture without changing the world's read server.
// Public writes need no join. A private write uses a server on the same request/system stores,
// as the architecture fixtures do, with GitHub and the real service-token join routes configured.
// The caller's membership write still has to consume the ready join in its own transaction.
func (w *rlsWorld) writerAdmitting(t *testing.T, project, repository string) *rlsServer {
	t.Helper()
	closed, err := access.ProjectClosed(t.Context(), w.database.Pool, project)
	if err != nil {
		t.Fatalf("read %s's state before preparing %s: %v", project, repository, err)
	}
	if !closed {
		return w.rlsServer
	}
	fake := newSwitchHarnessGitHub(t, t.TempDir())
	issuer := newServiceTokenIssuer(t)
	confirmers := map[string]string{"ci-exchange": "system:serviceaccount:rls-fixture:ci-exchange"}
	writer := newRLSServer(t, w.database, rlsServerConfig{
		app: fake.app(t), githubAPIBase: fake.server.URL, oidc: issuer.verifier(t), closingConfirmers: confirmers,
	})
	id, err := writer.served.verifiedRepositoryID(t.Context(), repository)
	if err != nil {
		t.Fatalf("read %s's identity before its join to %s: %v", repository, project, err)
	}
	path := "/api/v2/projects/" + project + "/privacy"
	requested := writer.as(t, rlsOwner, http.MethodPost, path+"/repository-joins", map[string]string{"repository": repository})
	if requested.Code == http.StatusConflict {
		if code, _ := refusalOf(t, requested); code == "REPOSITORY_ALREADY_ADMITTED" {
			current := decodeBody[projectPrivacy](t, writer.asOK(t, rlsOwner, http.MethodGet, path, nil, http.StatusOK))
			if current.AdmittedRepositories == nil || !slices.ContainsFunc(*current.AdmittedRepositories, func(entry access.RepositoryIdentity) bool {
				return entry.Repository == repository && entry.RepositoryID == id
			}) {
				t.Fatalf("%s's already-admitted answer has no matching identity for %s (%d): %+v", project, repository, id, current)
			}
			return writer
		}
	}
	if requested.Code != http.StatusCreated && requested.Code != http.StatusOK {
		t.Fatalf("request %s's join to %s: status=%d body=%s", repository, project, requested.Code, requested.Body.String())
	}
	join := decodeBody[access.RepositoryJoin](t, requested)
	if join.Project != project || join.Repository != repository || join.RepositoryID != id || join.RequestedAt == "" ||
		(join.State != "pending" && join.State != "ready") {
		t.Fatalf("join of %s to %s has an unexpected identity or state: %+v, want repository id %d", repository, project, join, id)
	}
	for _, stopper := range writer.served.repositoryStopperNames() {
		subject := confirmers[stopper]
		if subject == "" {
			t.Fatalf("repository stopper %s has no fixture subject", stopper)
		}
		token := issuer.Mint(t, issuer.signing, issuer.Claims(subject, serviceTokenAudience))
		confirmed := writer.bearer(t, token, http.MethodPut, path+"/repository-joins/confirmations/"+stopper,
			map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt, "count": 0})
		if confirmed.Code != http.StatusOK {
			t.Fatalf("confirm %s's join to %s as %s: status=%d body=%s", repository, project, stopper, confirmed.Code, confirmed.Body.String())
		}
		answer := decodeBody[repositoryJoinConfirmationAnswer](t, confirmed)
		if answer.Project != project || answer.Repository != repository || answer.RequestedAt != join.RequestedAt || answer.Stopper != stopper || answer.Count != 0 {
			t.Fatalf("confirmation of %s's join to %s as %s answered %+v", repository, project, stopper, answer)
		}
	}
	current := decodeBody[projectPrivacy](t, writer.asOK(t, rlsOwner, http.MethodGet, path, nil, http.StatusOK))
	if current.RepositoryJoins == nil || !slices.ContainsFunc(*current.RepositoryJoins, func(entry access.RepositoryJoin) bool {
		return entry.Repository == repository && entry.RepositoryID == id && entry.RequestedAt == join.RequestedAt && entry.State == "ready"
	}) {
		t.Fatalf("%s's confirmed join of %s (%d) is not ready: %+v", project, repository, id, current)
	}
	return writer
}

// seedContent writes project's issue and every object on it, as rlsOwner, rlsMember and a session
// of the project's own write them.
func (w *rlsWorld) seedContent(t *testing.T, project string) rlsContent {
	t.Helper()
	word := rlsWord[project]
	content := rlsContent{project: project, word: word, session: "ses_" + word + "0001"}
	issue := createdIssue(t, "file "+project+"'s issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": fmt.Sprintf("The %s %s issue", word, rlsCommonWord), "spec": fmt.Sprintf("# Spec\n\nThe %s %s spec.\n", word, rlsCommonWord), "force": true,
	}))
	content.issue, content.spec = issue.Key, issue.PrimaryArtifactID
	content.comment = createThreadComment(t, w.handler, issue.Key, map[string]any{"body": fmt.Sprintf("A %s %s remark.", word, rlsCommonWord)}, rlsOwner).ID
	content.bobComment = createThreadComment(t, w.handler, issue.Key, map[string]any{"body": fmt.Sprintf("Bob's %s %s note.", word, rlsCommonWord)}, rlsMember).ID
	content.reply = createThreadComment(t, w.handler, issue.Key, map[string]any{
		"body": fmt.Sprintf("Alice's %s %s reply.", word, rlsCommonWord), "reply_to": content.bobComment,
	}, rlsOwner).ID
	content.bobDoomed = createThreadComment(t, w.handler, issue.Key, map[string]any{"body": fmt.Sprintf("Bob's %s %s aside.", word, rlsCommonWord)}, rlsMember).ID
	sessionComment := sessionRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": fmt.Sprintf("The session's %s %s remark.", word, rlsCommonWord), "actor": map[string]any{"kind": "session", "id": content.session},
	})
	if sessionComment.Code != http.StatusCreated {
		t.Fatalf("comment on %s as %s: status=%d body=%s", issue.Key, content.session, sessionComment.Code, sessionComment.Body.String())
	}
	content.sessionComment = decodeBody[model.Comment](t, sessionComment).ID
	content.ask = decodeBody[model.Ask](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": fmt.Sprintf("Is the %s %s lit?", word, rlsCommonWord), "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, http.StatusCreated)).ID
	w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+content.ask+"/asked-of", map[string]any{"asked_of": rlsMember}, http.StatusOK)
	content.message = decodeBody[model.Message](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": fmt.Sprintf("A %s %s message.", word, rlsCommonWord),
	}, http.StatusCreated)).ID
	content.guide = uploadDocument(t, w.handler, "/api/v1/projects/"+project, "guide.md", fmt.Sprintf("# Guide\n\nThe %s %s guide.\n", word, rlsCommonWord)).Artifact.ID
	content.priority = createTestPriority(t, w.handler, map[string]any{
		"id": rlsPriorityName[project] + "-" + rlsCommonWord, "title": fmt.Sprintf("The %s %s priority", rlsPriorityName[project], rlsCommonWord),
		"description": "What the issue advances.", "owner": rlsOwner,
	}, rlsOwner).ID
	w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"advances": []string{content.priority}}, http.StatusOK)
	// Bob's own state of the session's conversation, which an upsert of his reaches later.
	w.asOK(t, rlsMember, http.MethodPut, "/api/v1/me/agents/"+content.session+"/state", map[string]any{
		"cleared_before": time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano),
	}, http.StatusOK)
	return content
}

// brokerToken says answer to the stub broker for a new token and answers the token.
func (w *rlsWorld) brokerToken(answer ciphertoken.Introspection) string {
	w.tokens++
	token := fmt.Sprintf("an-rls-broker-token-%d", w.tokens)
	w.broker.Says(token, answer)
	return token
}

// personToken is a broker token of person's own (the project scope person) bound to the world's
// caller, carrying projects as its list.
func (w *rlsWorld) personToken(person string, projects ...string) string {
	answer := personScopedTokenAnswer(w.caller.jkt)
	answer.Person, answer.Projects = person, projects
	return w.brokerToken(answer)
}

// presenting is one request of the world's caller under the broker token token.
func (w *rlsWorld) presenting(t *testing.T, token, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return w.serve(t, w.caller.presenting(t, method, target, token, body))
}

// personalToken mints a personal token of owner's holding the person scope, with projects as its
// list (agent_tokens.projects, which only INFRA-6170 will let a person write).
func (w *rlsWorld) personalToken(t *testing.T, owner string, projects ...string) string {
	t.Helper()
	token := personalTokenOwnedBy(t, w.database, owner, model.ScopePerson)
	w.setTokenList(t, token, projects...)
	return token
}

// setTokenList writes the personal token's list.
func (w *rlsWorld) setTokenList(t *testing.T, token string, projects ...string) {
	t.Helper()
	if projects == nil {
		projects = []string{}
	}
	if _, err := w.database.Pool.Exec(context.Background(), `update agent_tokens set projects = $2 where id = $1::uuid`,
		personalTokenID(t, w.database, token), projects); err != nil {
		t.Fatalf("write the personal token's list %v: %v", projects, err)
	}
}

// rlsSend is one caller's request.
type rlsSend func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder

// browser is login's browser.
func (w *rlsWorld) browser(login string) rlsSend {
	return func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return w.as(t, login, method, target, body)
	}
}

// broker is the world's caller under the broker token token.
func (w *rlsWorld) brokered(token string) rlsSend {
	return func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return w.presenting(t, token, method, target, body)
	}
}

// personal is an agent presenting the personal token token.
func (w *rlsWorld) personal(token string) rlsSend {
	return func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return w.bearer(t, token, method, target, body)
	}
}

// answeredAsMissing fails t unless hidden, the request naming an object of a project the caller
// does not see, answers exactly what missing, the same request naming an object nobody holds,
// answers, once missingName is read as hiddenName in missing's body.
func answeredAsMissing(t *testing.T, what string, hidden, missing *httptest.ResponseRecorder, hiddenName, missingName string) {
	t.Helper()
	want := strings.ReplaceAll(missing.Body.String(), missingName, hiddenName)
	if hidden.Code != missing.Code || hidden.Body.String() != want {
		t.Errorf("%s: the hidden object's answer is %d %s, and the missing object's %d %s, want one answer",
			what, hidden.Code, cutBody(hidden.Body.String()), missing.Code, cutBody(missing.Body.String()))
	}
}

// sees reports whether send's caller reads key: 200 is true, and the answer an issue nobody holds
// gets (key read as rlsMissingIssue) is false; any other answer fails t.
func sees(t *testing.T, send rlsSend, key string) bool {
	t.Helper()
	read := send(t, http.MethodGet, "/api/v1/issues/"+key, nil)
	if read.Code == http.StatusOK {
		return true
	}
	missing := send(t, http.MethodGet, "/api/v1/issues/"+rlsMissingIssue, nil)
	if want := strings.ReplaceAll(missing.Body.String(), rlsMissingIssue, key); read.Code != missing.Code || read.Body.String() != want {
		t.Fatalf("GET %s answered %d %s, which is neither the issue nor the answer %s gets (%d %s)",
			key, read.Code, cutBody(read.Body.String()), rlsMissingIssue, missing.Code, cutBody(missing.Body.String()))
	}
	return false
}

// requireSight fails t unless send's caller sees exactly the issues of want among the first issues
// of the world's four projects.
func (w *rlsWorld) requireSight(t *testing.T, who string, send rlsSend, want ...string) {
	t.Helper()
	for _, project := range []string{rlsOpen, rlsHush, rlsVeil, rlsList} {
		key := w.content[project].issue
		if got, expected := sees(t, send, key), slices.Contains(want, project); got != expected {
			t.Errorf("%s reads %s: %t, want %t (the projects it sees are %v)", who, key, got, expected, want)
		}
	}
}

// listedProjects is the projects GET /api/v1/projects lists to send's caller.
func listedProjects(t *testing.T, send rlsSend) []string {
	t.Helper()
	response := send(t, http.MethodGet, "/api/v1/projects", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/projects: status=%d body=%s", response.Code, response.Body.String())
	}
	keys := []string{}
	for _, project := range decodeBody[[]model.Project](t, response) {
		keys = append(keys, project.Key)
	}
	slices.Sort(keys)
	return keys
}

// hiddenMarks is what an answer naming a row of one of projects carries: the row's key and
// project in the members that name them, its project's own word, and the id of each of its
// objects. Only free text a person writes (a body) is public text, which the root's residual
// accepts naming a hidden key in. A checked reference field (parent, blocked_by) is not public
// text: it names no issue its reader does not see (issue_sight.go), which the rows of
// rls_hidden_parent_test.go hold, since this world files no reference across its projects.
func (w *rlsWorld) hiddenMarks(projects ...string) []string {
	var marks []string
	for _, project := range projects {
		content := w.content[project]
		marks = append(marks,
			`"key":"`+project+`-`, `"issue_key":"`+project+`-`, `"project_key":"`+project+`"`, `"project":"`+project+`"`, `"key":"`+project+`"`,
			content.word)
		for _, id := range content.ids() {
			if id != "" {
				marks = append(marks, id)
			}
		}
	}
	return marks
}

// requireNothingHidden fails t unless body carries none of marks.
func requireNothingHidden(t *testing.T, what, body string, marks []string) {
	t.Helper()
	for _, mark := range marks {
		if strings.Contains(body, mark) {
			t.Errorf("%s names a row the caller does not see (%q): %s", what, mark, cutBody(body))
			return
		}
	}
}

// requireHolds fails t unless body carries mark, the row of a visible project the answer must
// hold, so a check that it holds no hidden row is not passed by an empty answer.
func requireHolds(t *testing.T, what, body, mark string) {
	t.Helper()
	if !strings.Contains(body, mark) {
		t.Errorf("%s does not name the visible row %q: %s", what, mark, cutBody(body))
	}
}

// cutAtNow is the database's now() as RFC 3339: the latest cut a read at a past time takes, and a
// moment no clock of the test's runs ahead of.
func cutAtNow(t *testing.T, database *store.Store) string {
	t.Helper()
	return databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
}

// missingUUID is an id no object holds.
func missingUUID() string { return uuid.NewString() }
