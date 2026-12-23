package api

// read_class_drive_seed_test.go builds the seeded store each world of the read drive in
// read_class_drive_test.go reads: every kind of state a GET row of the table can read, written
// through the API's own write routes where it has one and through the package's own fixtures where
// it has none, so the data is the data the server writes.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	// drivePerson is P: the person the golden file's machine-login answer names, whom every
	// token the drives send acts for, and the person the seeded work waits on.
	drivePerson = "ada@example.com"
	// driveSession is S: the session those broker tokens prove, and the one session the
	// listener stand-in lists.
	driveSession = "ses_d71e0a5b3c9f"
	// driveUntiedSession is the session of the pre-check's read-only token, which no request
	// ties to P before that read, so its first request in the process is the read's own.
	driveUntiedSession = "ses_4a8c2e6f0b1d"
	// driveProject holds the seeded work. driveRelatedProject and precheckRelatedProject hold
	// none and have no term statistics, so a related read of either starts their refresh: the
	// related row's read of the first, and the pre-check's of the second.
	driveProject           = "DRV"
	driveRelatedProject    = "RELB"
	precheckRelatedProject = "RELA"
	// driveRepo is the repository the drive project's issues name, on driveGitHub.
	driveRepo = "acme/widgets"
	// driveSpecRepo is the repository the drive project names a spec source: the architecture
	// repository, the one whose branches driveGitHub answers for, since a save proves its branch
	// (checkSourceAccess).
	driveSpecRepo = "legion/arch"
	// driveWindowRepo is the repository the server's merge window serves, with a queue cap of
	// driveWindowCap. It is not driveRepo, so the window owes no read of a pull request the drive
	// project's issues link, which would add to what the seed writes.
	driveWindowRepo = "acme/gadgets"
	driveWindowCap  = 2
	// driveSessionsJSON is every session the listener stand-in lists: S alone, live, seen at a
	// fixed moment, so two reads of the roster answer alike.
	driveSessionsJSON = `[{"session_id":"` + driveSession + `","title":"The drive's session","roles":["implementer"],` +
		`"capabilities":["aside","btw","steer"],"state":"live","last_seen":1763600000000}]`
)

// driveWorld is the seeded store and the server that serves it: the rig with its stub broker,
// the untraced store a fixture writes through, the tracer on the server's whole pool, the GitHub
// stand-in, the caller whose key every broker token is bound to, the tokens the drives send, and
// the value of every placeholder a drive's target names ($name, filled by fill).
type driveWorld struct {
	rig    *brokerTokenRig
	raw    *store.Store
	tracer *poolStatements
	github *driveGitHub
	caller *brokerCaller
	// readOnly is the golden machine-login narrowed answer's token (read-person, P, S) and
	// writer the same answer with the project scope person and no read; personalReadOnly is P's
	// personal token holding read and person, and personalWriter P's holding person.
	readOnly, writer, personalReadOnly, personalWriter string
	// untiedReadOnly is readOnly's answer for driveUntiedSession, which no request ties before
	// the pre-check's read of it (precheck).
	untiedReadOnly string
	values         map[string]string
	resultIssues   map[string]string
	// entries is the clock of the server's identity cache, which each personal pair moves past
	// the entries the requests before it kept (startPersonalPair).
	entries *clocktest.Fake
}

// fill is target with every $name it names replaced by the world's value, failing for a name
// the world holds no value of.
func (w *driveWorld) fill(t *testing.T, target string) string {
	t.Helper()
	return os.Expand(target, func(name string) string {
		value, ok := w.values[name]
		if !ok {
			t.Fatalf("the target %s names $%s, which the seeded store holds no value of", target, name)
		}
		return value
	})
}

// newDriveWorld is the drive rig (newDriveRig) seeded with every kind of state a GET row reads,
// its documents settled and its rooms closed.
func newDriveWorld(t *testing.T) *driveWorld {
	t.Helper()
	world := newDriveRig(t)
	world.seed(t)
	awaitSettledDocuments(t, world.raw)
	// Every room the seed's writes opened, closed before the drive, once their settlements are
	// done: the document service evicts an idle room a minute after its last write, on its own
	// clock, which would change what the resident rooms row answers between a read-only request
	// and its writer's.
	world.as(t, "alice", http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	awaitSettledDocuments(t, world.raw)
	// The coverage route answers 503 SEARCH_COVERAGE_NOT_FILLED until a fill ends, and no test
	// server runs the counts loop: the fill runs once here, before the drive's windows, and the
	// triggers of every write after it keep the counts.
	fillCoverageCounts(t, world.raw)
	// The rig's server runs as one whose process runs the search items worker
	// (searchItemsWorkerRuns), so a search writes nothing before it reads: search_items_queue is
	// drained once here instead, as the worker would have, so a search reads the seed.
	drainSearchItems(t, t.Context(), world.raw)
	world.tracer.checked = world.tracer.count()
	world.tracer.checkGaps = true
	return world
}

const v1SampleSize = 30

func driveRepository(i int) (owner, repo string) {
	if i == 0 {
		owner, repo, _ := strings.Cut(driveRepo, "/")
		return owner, repo
	}
	return fmt.Sprintf("org-%02d", i), fmt.Sprintf("repo-%02d", i)
}

// The dump requires distinct owner and repository selectors for every sample. Window repositories
// differ from driveRepository so the window owes no read of a pull request the sample's issues
// link, which would add to what the seed writes.
func driveWindowRepository(i int) (owner, repo string) {
	if i == 0 {
		owner, repo, _ := strings.Cut(driveWindowRepo, "/")
		return owner, repo
	}
	return fmt.Sprintf("org-%02d", i), fmt.Sprintf("gadgets-%02d", i)
}

// driveKeys are the two signing keys a replay must use again.
type driveKeys struct {
	AppPEM string
	Caller []byte
}

func newDriveKeys(t *testing.T) driveKeys {
	t.Helper()
	app, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate the GitHub App's key: %v", err)
	}
	caller, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the caller's key: %v", err)
	}
	encoded, err := x509.MarshalECPrivateKey(caller)
	if err != nil {
		t.Fatalf("marshal the caller's key: %v", err)
	}
	return driveKeys{
		AppPEM: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(app)})),
		Caller: encoded,
	}
}

// newDriveRig builds a drive on its own database with fresh credentials (newDriveRigOn), and mints
// the four tokens; it seeds nothing else.
func newDriveRig(t *testing.T) *driveWorld {
	t.Helper()
	raw := storetest.Open(t)
	world := newDriveRigOn(t, raw, newDriveKeys(t), 1, true)
	seedPeople(t, raw, drivePerson)
	world.mintTokens(t, time.Now().Add(pastTheRun))
	return world
}

// newDriveRigOn installs the same stand-ins on a supplied database without minting credentials:
// the server, traced whole where trace says, with a GitHub, a listener of samples sessions, a merge
// window serving samples repositories (driveWindowRepository), the test hooks, a sign-in that holds
// a verified principal for P at a browser (onePrincipalIdentity) and the App's OAuth client of the
// account link, at the stand-in GitHub. Its server is one whose process runs the search items
// worker (searchItemsWorkerRuns), as production's is, so a search on it makes no write of
// search_items_queue or search_items, which no read may make.
func newDriveRigOn(t *testing.T, raw *store.Store, keys driveKeys, samples int, trace bool) *driveWorld {
	t.Helper()
	world := &driveWorld{raw: raw, tracer: &poolStatements{}, github: &driveGitHub{}, values: map[string]string{}, resultIssues: map[string]string{}, entries: clocktest.New(time.Now())}
	key, err := x509.ParseECPrivateKey(keys.Caller)
	if err != nil {
		t.Fatalf("parse the caller's saved key: %v", err)
	}
	caller := ciphertokentest.NewCallerWith(t, key)
	world.caller = &brokerCaller{caller: caller, jkt: caller.JKT()}
	var tracer pgx.QueryTracer
	if trace {
		tracer = world.tracer
	}
	sessions := make([]string, 0, samples)
	interests := make(map[string][]string, samples)
	windowRepos := make([]string, 0, samples)
	windowCaps := make(mergewindow.QueueCaps, samples)
	for i := range samples {
		project, session, _ := driveSampleIdentity(i)
		sessions = append(sessions, strings.ReplaceAll(driveSessionsJSON[1:len(driveSessionsJSON)-1], driveSession, session))
		interests[session] = []string{"notifications.dispatch.issue." + project + "-1.>", "notifications.dispatch.document." + project + ".>"}
		owner, repo := driveWindowRepository(i)
		windowRepos = append(windowRepos, owner+"/"+repo)
		windowCaps[owner+"/"+repo] = driveWindowCap
	}
	githubBase := world.github.serve(t)
	world.rig = newBrokerTokenRigOn(t, testServerOptions{
		store:                 raw,
		tracer:                tracer,
		testHooks:             true,
		searchItemsWorkerRuns: true,
		identityCache:         identity.NewCache(world.entries),
		app:                   &auth.AppConfig{ClientID: driveAppClientID, PEM: keys.AppPEM},
		githubAPIBase:         githubBase,
		// The sign-in's header identity runs on the untraced store, so the record of the person
		// each sign-in names is no statement of a window, since it is the sign-in's and no read's.
		identity:             &onePrincipalIdentity{header: headerIdentity(raw), login: drivePerson, principal: drivePrincipal},
		githubOAuth:          githuboauth.New(driveAppClientID, driveAppClientSecret, githubBase, githubBase),
		envoyURL:             driveListener(t, "["+strings.Join(sessions, ",")+"]", interests),
		mergeWindowRepos:     windowRepos,
		mergeWindowQueueCaps: windowCaps,
		dashboardAssets:      holdingSourceMap(driveSourceMap),
		ciStamps:             stampedCIStamps{},
	})
	world.rig.served.readWorkers = &duty.Work{}
	world.tracer.waitWork = world.waitReadWork
	return world
}

// driveSourceMap is the one source map the drive's store of the dashboard builds' files holds,
// under source-maps/<it>.
const driveSourceMap = "index-drive.js.map"

// waitReadWork joins the startup marker, every read stage (including a timed-out stage), the
// statistics those stages started, and the writes the request or its stages detached. No request
// is in flight when it starts. Stages register before launching, and finish before statistics
// are joined, so none can start a refresh after this barrier looked for it. The raw pool keeps
// this barrier's own project lookup out of the request's traced SQL.
func (w *driveWorld) waitReadWork(ctx context.Context) error {
	s := w.rig.served
	if s.bootMark != nil {
		select {
		case <-s.bootMark:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := s.readWorkers.WaitContext(ctx); err != nil {
		return fmt.Errorf("read stages: %w", err)
	}
	rows, err := w.raw.Pool.Query(ctx, `select key from projects`)
	if err != nil {
		return fmt.Errorf("read the projects whose statistics may be refreshing: %w", err)
	}
	var projects []string
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			rows.Close()
			return err
		}
		projects = append(projects, project)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, project := range projects {
		select {
		case <-s.termStats.DoChan(project, func() (any, error) { return nil, nil }):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.detached.WaitContext(ctx)
}

type driveMachineTokens struct {
	ReadOnly, Writer             string
	ReadOnlyAnswer, WriterAnswer ciphertoken.Introspection
}

// mintTokens says the two broker tokens to the stub broker, for the caller's key, and mints P's
// two personal tokens through the route a person mints one on; each is held to be the credential
// it must be.
func (w *driveWorld) mintTokens(t *testing.T, expiry time.Time) driveMachineTokens {
	t.Helper()
	tokens := w.machineTokens(t, expiry)
	w.stageMachineTokens(tokens)
	w.checkMachineTokens(t)
	for _, token := range []struct {
		target   *string
		scopes   []string
		readOnly bool
	}{
		{&w.personalReadOnly, []string{model.ScopeRead, model.ScopePerson}, true},
		{&w.personalWriter, []string{model.ScopePerson}, false},
	} {
		minted := mintPersonalToken(t, w.rig.handler, drivePerson, fmt.Sprintf("the drive's %v token", token.scopes), token.scopes)
		actor, _, err := w.rig.served.optionalActor(brokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, "Bearer "+minted.Token, ""))
		if credential := actor.Credential; err != nil || credential == nil || credential.ReadOnly != token.readOnly ||
			!credential.Holds(model.ScopePerson) || actor.Owner == nil || *actor.Owner != drivePerson {
			t.Fatalf("P's personal token holding %v: Dispatch's credential is %+v (%v), want one of %s holding person, read-only %v",
				token.scopes, credential, err, drivePerson, token.readOnly)
		}
		*token.target = minted.Token
	}
	return tokens
}

func (w *driveWorld) machineTokens(t *testing.T, expiry time.Time) driveMachineTokens {
	t.Helper()
	// The narrowed token expires past the run (pastTheRun), staged state: one that lapsed in the
	// middle of the run would be refused as expired.
	answer := ciphertokentest.NarrowedAnswers(t, w.caller.jkt, driveSession, expiry.Unix())["machine-login"]
	if answer.Person != drivePerson || answer.AsOf != "" {
		t.Fatalf("the golden machine-login answer names %q with the cut %q, want %s and no cut", answer.Person, answer.AsOf, drivePerson)
	}
	writer := answer
	writer.ProjectScope, writer.Scope = ciphertoken.ProjectScopePerson, ""
	return driveMachineTokens{
		ReadOnly: "the-drive-read-only-token", Writer: "the-drive-writer-token",
		ReadOnlyAnswer: answer, WriterAnswer: writer,
	}
}

func (w *driveWorld) stageMachineTokens(tokens driveMachineTokens) {
	w.readOnly, w.writer = tokens.ReadOnly, tokens.Writer
	w.rig.broker.Says(w.readOnly, tokens.ReadOnlyAnswer)
	w.rig.broker.Says(w.writer, tokens.WriterAnswer)
	// The untied token is the read-only answer for another session, said and never verified here:
	// a verification ties its session, so its first request would hold no tie to see.
	untied := tokens.ReadOnlyAnswer
	untied.Session = driveUntiedSession
	w.untiedReadOnly = "the-drive-untied-read-only-token"
	w.rig.broker.Says(w.untiedReadOnly, untied)
}

func (w *driveWorld) checkMachineTokens(t *testing.T) {
	t.Helper()
	for _, token := range []struct {
		name     string
		readOnly bool
	}{{w.readOnly, true}, {w.writer, false}} {
		actor, _, err := w.rig.served.brokerTokenActor(w.caller.presenting(t, http.MethodGet, "/api/v1/whoami", token.name, nil))
		if err != nil || actor.Credential == nil || actor.Credential.ReadOnly != token.readOnly ||
			actor.Owner == nil || *actor.Owner != drivePerson || actor.ID != driveSession {
			t.Fatalf("%s: Dispatch's actor is %+v (%v), want session %s of %s, read-only %v", token.name, actor, err, driveSession, drivePerson, token.readOnly)
		}
	}
}

// startPersonalPair leaves P's read-only token with no last use, so the read-only request makes
// its last-use write (agentTokenUse), and P's writer with one staged past the run (runLeft), so
// the writer's request makes none however late in the run it comes and no row of the drive checks
// agentTokenUse's minute. Both answers then read one state: the read-only request's own write is
// under each, and the writer's request writes nothing a token list (GET /api/v1/me/agent-tokens)
// shows. It writes through the untraced store, before the window opens, and moves the server's
// identity cache past every entry it holds (identity.IdentityCacheTTL), so each request of the
// pair looks its token up and reads the last use written here.
func (w *driveWorld) startPersonalPair(t *testing.T) {
	t.Helper()
	for _, statement := range []struct {
		text string
		args []any
	}{
		{`update agent_read_tokens set last_used_at = null where owner = $1`, []any{drivePerson}},
		{`update agent_tokens set last_used_at = now() + make_interval(secs => $2) where owner = $1`, []any{drivePerson, runLeft(t).Seconds()}},
	} {
		if _, err := w.raw.Pool.Exec(context.Background(), statement.text, statement.args...); err != nil {
			t.Fatalf("set the last use of %s's personal tokens (%s): %v", drivePerson, statement.text, err)
		}
	}
	w.entries.Advance(identity.IdentityCacheTTL)
}

// expireLinkedAccount links P's verified principal (drivePrincipal) to a GitHub account through
// the store's own link flow (StartLink, ClaimLink and CompleteLink, which seal the pair for that
// principal and account), holding driveRefreshToken, which driveGitHub's token endpoint rotates,
// and then moves the access token's expiry into the past, so P's next read at a browser refreshes
// it (snippetReader). It links again each time it runs, so every window starts from the same
// expired pair whatever an earlier refresh left. It writes through the untraced store, before the
// window opens.
func (w *driveWorld) expireLinkedAccount(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	connections := store.NewGitHubConnections(w.raw.Pool, testSigningKey)
	nonce := uuid.NewString()
	if err := connections.StartLink(ctx, nonce, drivePerson, drivePrincipal, time.Hour); err != nil {
		t.Fatalf("start the link of %s's GitHub account: %v", drivePerson, err)
	}
	claim, err := connections.ClaimLink(ctx, nonce, drivePerson, drivePrincipal, time.Hour)
	if err != nil {
		t.Fatalf("claim the link of %s's GitHub account: %v", drivePerson, err)
	}
	// The refresh token expires past the run (pastTheRun), staged state: one that lapsed before the
	// read would end the link rather than refresh it.
	tokens := githuboauth.Tokens{AccessToken: "replaced-access-token-not-a-secret", RefreshToken: driveRefreshToken, AccessExpiresIn: time.Hour, RefreshExpiresIn: pastTheRun}
	if err := connections.CompleteLink(ctx, claim, githuboauth.User{ID: 7001, Login: "ada-on-github"}, tokens, nil); err != nil {
		t.Fatalf("complete the link of %s's GitHub account: %v", drivePerson, err)
	}
	expired, err := w.raw.Pool.Exec(ctx, `update github_connections set access_expires_at = clock_timestamp() - interval '1 second'
		where issuer = $1 and subject = $2`, drivePrincipal.Issuer, drivePrincipal.Subject)
	if err != nil || expired.RowsAffected() != 1 {
		t.Fatalf("expire the access token of %s's linked GitHub account: %d rows (%v)", drivePerson, expired.RowsAffected(), err)
	}
}

// as is one write of the seed, as login through the header identity, which must answer want.
func (w *driveWorld) as(t *testing.T, login, method, target string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, w.rig.handler, method, target, body, login)
	if response.Code != want {
		t.Fatalf("seed %s %s as %s: status=%d body=%s, want %d", method, target, login, response.Code, response.Body.String(), want)
	}
	return response
}

// asSession is one write of the seed as session, over the deployment's shared token, which names
// its writer in the body.
func (w *driveWorld) asSession(t *testing.T, session, method, target string, body map[string]any, want int) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": session}
	response := sessionRequest(t, w.rig.handler, method, target, body)
	if response.Code != want {
		t.Fatalf("seed %s %s as session %s: status=%d body=%s, want %d", method, target, session, response.Code, response.Body.String(), want)
	}
	return response
}

// idOf is the id member of response's body, failing for none.
func idOf(t *testing.T, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	id := decodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
	if id == "" {
		t.Fatalf("the seeded %s has no id: %s", what, response.Body.String())
	}
	return id
}

// stoppedGoingRun starts a command-bar run as P and stops it, through the routes a person does both
// on, and answers the run's id. Both are sent with P's personal token holding person: a run's grant
// is its person's own sign-in or personal token (goingGrantOf), and this rig's sign-in is no
// identity a grant names. The run is stopped so that a read of its frames sends the run's ending
// and closes, as no worker of this rig takes a queued run.
func (w *driveWorld) stoppedGoingRun(t *testing.T) string {
	t.Helper()
	send := func(method, target string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		w.rig.handler.ServeHTTP(response, brokerRequest(t, method, target, body, "Bearer "+w.personalWriter, ""))
		if response.Code != want {
			t.Fatalf("seed %s %s as P's personal token: status=%d body=%s, want %d", method, target, response.Code, response.Body.String(), want)
		}
		return response
	}
	run := idOf(t, "command-bar run", send(http.MethodPost, "/api/v2/going-runs", map[string]any{"words": "What does the drive read?"}, http.StatusCreated))
	send(http.MethodPut, "/api/v2/going-runs/"+run+"/state", map[string]any{"state": "stopped"}, http.StatusOK)
	return run
}

// driveSpec is the drive issue's spec: a requirement, a paragraph the anchors quote, and a task.
const driveSpec = "# The drive\n\n" +
	":::requirement{#r1}\nThe issue page lists every open ask.\n:::\n\n" +
	"A paragraph the anchors quote: before the cut, and after it.\n\n" +
	"- [ ] A task of the spec\n"

func driveSampleIdentity(i int) (project, session, person string) {
	if i == 0 {
		return driveProject, driveSession, drivePerson
	}
	return fmt.Sprintf("DRV%02d", i), fmt.Sprintf("ses_%012x", i), fmt.Sprintf("drive%02d@example.com", i)
}

func (w *driveWorld) seed(t *testing.T) {
	t.Helper()
	w.seedSample(t, 0)
}

// seedSample writes every kind of state the GET rows read. Each step says which rows read it.
func (w *driveWorld) seedSample(t *testing.T, i int) {
	t.Helper()
	project, session, ada := driveSampleIdentity(i)
	alice := "alice"
	repoOwner, repoName := driveRepository(i)
	repo := repoOwner + "/" + repoName
	related, precheck, suffix := driveRelatedProject, precheckRelatedProject, ""
	if i != 0 {
		seedPeople(t, w.raw, ada)
		related, precheck, suffix = fmt.Sprintf("RELB%02d", i), "", fmt.Sprintf("-%02d", i)
	}
	w.values["session"], w.values["person"], w.values["project"] = session, ada, project
	w.values["relatedProject"], w.values["precheckProject"] = related, precheck
	w.values["githubOwner"], w.values["githubRepo"] = repoOwner, repoName
	windowOwner, windowName := driveWindowRepository(i)
	windowRepo := windowOwner + "/" + windowName
	w.values["windowOwner"], w.values["windowRepo"] = windowOwner, windowName
	// The relay's history names a session by a UUID (agentStreamSessionID), which no sample's
	// session is, so each sample names one of its own; the first keeps the planner's.
	w.values["historySession"] = plannerSessionID
	if i != 0 {
		w.values["historySession"] = fmt.Sprintf("01a0e090-4848-7473-acc5-%012x", i)
	}

	// The drive project has a default repository and assignee and reads its architecture from
	// legion/arch. The related projects have no work and no term statistics.
	for _, key := range []string{project, related, precheck} {
		if key != "" {
			w.as(t, alice, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": "The " + key + " project"}, http.StatusCreated)
		}
	}
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/default-repository", map[string]any{"repo": repo}, http.StatusOK)
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/default-assignee", map[string]any{"assignee": ada}, http.StatusOK)
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/architecture-sources/legion/arch", map[string]any{"branch": "main"}, http.StatusOK)
	w.as(t, alice, http.MethodPost, "/api/v1/projects/"+project+"/architecture-sources/legion/arch/sync", nil, http.StatusOK)

	// The Legion daemon setting, naming a daemon nothing samples here.
	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/legion/daemon", map[string]any{"state_url": daemon.URL}, http.StatusOK)

	// The drive issue, routed to S, with a child, and a finished issue with its plan and steps.
	issue := decodeBody[model.Issue](t, w.as(t, alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "The drive reads every row", "spec": strings.Replace(driveSpec, "#r1}", "#r1"+suffix+"}", 1),
	}, http.StatusCreated))
	w.values["issue"] = issue.Key
	w.values["issueRef"] = url.QueryEscape("dispatch://" + issue.Key)
	w.values["spec"] = issue.PrimaryArtifactID
	w.values["specRef"] = url.QueryEscape("dispatch://" + issue.Key + "/spec")
	w.as(t, alice, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "session:" + session, "assignee": ada}, http.StatusOK)
	w.as(t, alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "A child the drive issue holds", "parent": issue.Key,
	}, http.StatusCreated)
	finished := decodeBody[model.Issue](t, w.as(t, alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Finished work with a plan",
	}, http.StatusCreated)).Key
	daemonActor := daemonSessionOf(project)
	putPlanRecordOK(t, w.rig.handler, finished, uuid.NewString(), defaultPlanBody(daemonActor, 1))
	recordRuns(t, w.rig.handler, project, finished,
		run{"step", "planner", 1, new(at(0)), new(at(5)), "passed"},
		run{"step", "implementer", 2, new(at(5)), new(at(20)), "passed"},
	)
	closeIssue(t, w.rig.handler, finished)

	// The drive issue's steps, handoff and role holders.
	putStepOK(t, w.rig.handler, issue.Key, uuid.NewString(), implementerStart(daemonActor))
	w.values["phase"] = "planning"
	handoff := w.asSession(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/handoffs/planning",
		map[string]any{"body": `{"plan":"handed on"}`}, http.StatusCreated)
	w.values["handoff"] = idOf(t, "handoff", handoff)
	if published := putRoleHoldersAs(t, w.rig.handler, issue.Key, map[string]any{
		"holders": []issueRoleHolder{{Role: "implementer", Session: session}}, "actor": daemonActor,
	}); published.Code != http.StatusOK {
		t.Fatalf("publish the drive issue's role holders: status=%d body=%s", published.Code, published.Body.String())
	}

	// Documents: notes in two versions, reviewed; the decisions; a project document; and a file in
	// S's conversation.
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, w.rig.handler, owner, "notes"+suffix+".md", "# Notes\n\nThe first version.\n")
	notes := uploadDocument(t, w.rig.handler, owner, "notes"+suffix+".md", "# Notes\n\nThe second version.\n")
	w.values["notes"] = notes.Artifact.ID
	w.values["notesSlug"] = notes.Artifact.Slug
	openApprovalAsk(t, w.rig.handler, notes.Artifact.ID)
	w.as(t, ada, http.MethodPost, "/api/v1/artifacts/"+notes.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	// A document whose block links into the spec, for the block-links read: links.md, since an
	// issue takes no new decisions.md (409 DECISIONS_ARE_NODES).
	links := uploadDocument(t, w.rig.handler, owner, "links.md",
		"## Read every row\n\nShapes dispatch://"+issue.Key+"/spec#r1"+suffix+".\n")
	w.values["linksRef"] = url.QueryEscape("dispatch://" + issue.Key + "/artifact/" + links.Artifact.Slug)
	guide := uploadDocument(t, w.rig.handler, "/api/v1/projects/"+project, "guide"+suffix+".md", "# Guide\n\nHow the drive project works.\n")
	w.values["guide"] = guide.Artifact.ID
	w.values["guideSlug"] = guide.Artifact.Slug
	fileName := "notes" + suffix + ".txt"
	file := multipartRequest(t, w.rig.handler, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": fileName},
		fileName, "text/plain", []byte("Plain notes in S's conversation."), ada)
	if file.Code != http.StatusCreated {
		t.Fatalf("upload a file to S's conversation: status=%d body=%s", file.Code, file.Body.String())
	}
	w.values["fileSlug"] = decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, file).Artifact.Slug

	// The spec's requirement block, whose path the block path row reads.
	blocks := decodeBody[[]struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}](t, w.as(t, alice, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, http.StatusOK))
	for _, block := range blocks {
		if block.Type == "requirement" {
			w.values["block"] = block.ID
		}
	}
	if w.values["block"] == "" {
		t.Fatalf("the drive issue's spec holds no requirement block: %+v", blocks)
	}

	// Comments: a remark, P's reply to it and a comment anchored on the spec. P's reply is what
	// ties P to a node of the graph, so P's page (GET /api/v1/people/{login}/nodes) lists it.
	remark := createThreadComment(t, w.rig.handler, issue.Key, map[string]any{"body": "A remark on the drive."}, alice)
	w.values["comment"] = remark.ID
	createThreadComment(t, w.rig.handler, issue.Key, map[string]any{"body": "P's reply to the remark.", "in_reply_to": remark.ID}, ada)
	createThreadComment(t, w.rig.handler, issue.Key, map[string]any{
		"body": "A comment on the cut.", "anchor": map[string]any{"artifact": "spec", "quote": "before the cut"},
	}, alice)

	// Messages: P's message to S on the issue and S's reply; P's direct message to S.
	message := createIssueMessage(t, w.rig.handler, issue.Key, map[string]any{
		"body": "P's message to the session.", "target": "session:" + session, "delivery": "btw",
	}, ada)
	w.values["message"] = message.ID
	w.asSession(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": "The session's reply.", "in_reply_to": message.ID}, http.StatusCreated)
	if direct := postAgentMessage(t, w.rig.handler, session, map[string]any{"body": "P's direct note to the session.", "delivery": "btw"}, ada); direct.Code != http.StatusCreated {
		t.Fatalf("P's direct message to S: status=%d body=%s", direct.Code, direct.Body.String())
	}

	// A comment and an issue message, each corrected once by its author, so the history row of
	// each reads the one body the correction kept.
	correctedComment := createThreadComment(t, w.rig.handler, issue.Key, map[string]any{"body": "A remark its author corrects."}, alice)
	w.as(t, alice, http.MethodPatch, "/api/v1/comments/"+correctedComment.ID, map[string]any{"body": "A remark its author corrected."}, http.StatusOK)
	w.values["correctedComment"] = correctedComment.ID
	correctedMessage := createIssueMessage(t, w.rig.handler, issue.Key, map[string]any{"body": "A message its author corrects."}, alice)
	w.as(t, alice, http.MethodPatch, "/api/v1/messages/"+correctedMessage.ID, map[string]any{"body": "A message its author corrected."}, http.StatusOK)
	w.values["correctedMessage"] = correctedMessage.ID
	for _, history := range []string{"/api/v1/comments/" + correctedComment.ID + "/history", "/api/v1/messages/" + correctedMessage.ID + "/history"} {
		if kept := readPostHistory(t, w.rig.handler, history); len(kept.Entries) != 1 {
			t.Fatalf("GET %s holds %d kept bodies, want the one the correction kept", history, len(kept.Entries))
		}
	}

	// Asks: one open on the issue, which waits on P; one S asked, which P answered; and one
	// anchored on the spec.
	w.as(t, alice, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way does the drive go?", "options": []map[string]string{{"label": "North"}, {"label": "South"}},
	}, http.StatusCreated)
	answered := openAskAs(t, w.rig.handler, issue.Key, session, "Shall the session go on?")
	w.values["followedAsk"] = answered
	w.as(t, ada, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, http.StatusOK)
	w.values["ask"] = openAnchoredAsk(t, w.rig.handler, issue.Key, "spec", "after it", "Is the cut in the right place?")
	// A definition of P's words in that ask, and its Define use, which the reader's words read. The
	// rig sets no model group for Rewrite and Define, so the row is written as a Define writes it.
	var definition string
	if err := w.raw.Pool.QueryRow(context.Background(), `
		insert into definitions (id, person, ask_id, project, words, inputs, definitions, calls)
		values (gen_random_uuid(), $1, $2::uuid, $3, '{cut}', '{text}', '[]', '[]') returning id::text`,
		ada, w.values["ask"], project).Scan(&definition); err != nil {
		t.Fatalf("seed P's definition: %v", err)
	}
	w.values["definition"] = definition
	if err := w.raw.RecordDefineUse(context.Background(), w.raw.Pool, store.DefineUse{
		DefinitionID: definition, Person: ada, Project: project, Words: []string{"cut"}, Answers: "ask:" + w.values["ask"],
	}); err != nil {
		t.Fatalf("seed P's Define use: %v", err)
	}

	// A broadcast to S.
	broadcast := postBroadcast(t, w.rig.handler, map[string]any{"body": "Report your state.", "delivery": "btw", "session_ids": []string{session}}, ada)
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("broadcast to S: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	w.values["broadcast"] = idOf(t, "broadcast", broadcast)

	// A priority the drive issue advances.
	w.values["priority"] = createTestPriority(t, w.rig.handler, map[string]any{
		"id": "drive-every-row" + suffix, "title": "Drive every row", "description": "Every read row is driven.", "owner": alice,
	}, alice).ID
	w.as(t, alice, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"advances": []string{w.values["priority"]}}, http.StatusOK)

	// A spec source of the drive project, named as a person names one, which the spec sources row
	// lists.
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/spec-sources/"+driveSpecRepo, map[string]any{"branch": "main"}, http.StatusOK)

	// P's own state: the issue pinned, the notes read, and S's conversation pinned.
	w.as(t, ada, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{"pinned": true}, http.StatusOK)
	w.as(t, ada, http.MethodPut, "/api/v1/me/documents/"+notes.Artifact.ID+"/read", map[string]any{"version": 1}, http.StatusOK)
	putAgentState(t, w.rig.handler, ada, session, map[string]any{"pinned": true})

	// P's command-bar run, stopped, which the run's read and its frame stream read.
	w.values["goingRun"] = w.stoppedGoingRun(t)

	// The results: a verification document with a before_merge, an after_merge and a
	// default_branch check, each with a result. GitHub names, once they are recorded, the pull
	// request whose head is the before_merge result's commit, merged into integration/x, which
	// no row holds; and it answers which branches carry the other results' commits.
	verification := ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result against a check.\n:::\n\n" +
		afterMergeAndDefaultChecks
	uploadDocument(t, w.rig.handler, owner, "verification.md", verification)
	for _, result := range []struct{ check, commit string }{
		{"k1", headCommit}, {"k4", baseMergeCommit}, {"k4", integrationCommit}, {"k5", mergeCommit},
	} {
		if recorded := recordResult(t, w.rig.handler, issue.Key, resultBody(result.check, "pass", result.commit, nil)); recorded.Code != http.StatusCreated {
			t.Fatalf("record %s at %s: status=%d body=%s", result.check, result.commit, recorded.Code, recorded.Body.String())
		}
	}
	w.resultIssues[repo] = issue.Key
	w.github.serveDriveResults(w.resultIssues)

	// The delivery and going state the GETs that write read (seedWrites), and the session answers
	// row's window, which starts at a moment fixed here, an hour back on the database's clock, the
	// one that stamps the answers the row reads (now()), so it starts before every write the seed
	// made and two reads of it answer one since rather than each its own three days back.
	w.seedWriteSample(t, i)
	w.values["answersSince"] = url.QueryEscape(databaseNow(t, w.raw.Pool).UTC().Truncate(time.Second).Add(-time.Hour).Format(time.RFC3339))

	// A CI reconcile pass, and the near-copy gate's answer to a drive project create.
	if i == 0 {
		openCIPass(t, w.raw, uuid.NewString(), time.Minute)
	}
	var nearCopy string
	if err := w.raw.Pool.QueryRow(context.Background(), `
		select id::text from near_copy_checks where project_key = $1 order by created_at limit 1
	`, project).Scan(&nearCopy); err != nil {
		t.Fatalf("read the near-copy gate's answer to a drive project create: %v", err)
	}
	w.values["nearCopy"] = nearCopy

	// The merge window's facts of the sample's repository it serves, as its reconcile records them,
	// which the tail row plans from: a complete read of the repository and a read of its queue, one
	// entry being built and two behind it, which the plan removes. The recorded base-branch required
	// checks include the exact name merge-window, so the configured cap applies. Both reads are
	// stamped at the end of the run (runLeft), since the window holds a read older than 15 minutes as
	// not read, and the plan then lists however late in the run the drive reads it.
	if _, err := w.raw.Pool.Exec(context.Background(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', $3, now() + make_interval(secs => $2));
		`, windowRepo, runLeft(t).Seconds(), []string{checknames.MergeWindowCheck}); err != nil {
		t.Fatalf("record the merge window's read of %s: %v", windowRepo, err)
	}
	if _, err := w.raw.Pool.Exec(context.Background(), `
		insert into merge_window_queues (repo, read_at, entries) values ($1, now() + make_interval(secs => $2),
			'[{"number": 21, "head": "head-21", "group": "group-21", "position": 1, "state": "AWAITING_CHECKS"},
			  {"number": 22, "head": "head-22", "position": 2, "state": "QUEUED"}, {"number": 23, "head": "head-23", "position": 3, "state": "QUEUED", "against_held": true}]')
		`, windowRepo, runLeft(t).Seconds()); err != nil {
		t.Fatalf("record the merge window's read of the queue of %s: %v", windowRepo, err)
	}

	// The pre-check's prose: a document no other test or world of this process has shown. A write
	// stores the tree of a document's text in the latest mode (and of a body in the body mode), and
	// only a read of a version stores a tree in the version mode, so the pre-check's read of this
	// version is where its tree first reaches the table. The text is this world's own: the
	// display cache is the process's, keyed by the text's sum (pmdoc.HeldDisplayTree), and a read
	// of a text another world has shown takes the tree from it and stores none.
	prose := uploadDocument(t, w.rig.handler, owner, "prose.md", "# Prose\n\nProse no other test of this process has shown: "+uuid.NewString()+".\n")
	w.values["prose"] = prose.Artifact.ID

	// The route roster S is on, stored by one read that needs it.
	w.as(t, alice, http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
}

// serveDriveResults restores what GitHub knew about the recorded checks at seed time.
func (g *driveGitHub) serveDriveResults(issues map[string]string) {
	issues = maps.Clone(issues)
	g.answersPulls(func(repo, sha string) string {
		issue, known := issues[repo]
		if !known || sha != headCommit {
			return `[]`
		}
		return fmt.Sprintf(`[{"number":50,"title":%q,"body":"","html_url":"https://github.com/%s/pull/50",
			"state":"closed","merged_at":"2026-11-05T07:15:08Z","merge_commit_sha":%q,
			"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"integration/x"}}]`,
			issue+" the work", repo, baseMergeCommit, headCommit, repo)
	})
	g.answersCompare(func(base, head string) string {
		if (base == "integration/x" && head == integrationCommit) || (base == "main" && head == mergeCommit) {
			return "behind"
		}
		return "diverged"
	})
}

// seedWrites writes the state the GETs that write read (getWriteDrives): the delivery settings and
// three deploy runs on main with no job the settings name as production's, each the unmatched run
// of one delivery read, the newest the timeline's, the middle the measures', the oldest the
// pipeline's; and a going run past its deadline with no ending stored, asked by the writer's
// credential.
func (w *driveWorld) seedWrites(t *testing.T) {
	t.Helper()
	w.seedWriteSample(t, 0)
}

func (w *driveWorld) seedWriteSample(t *testing.T, i int) {
	t.Helper()
	if i == 0 {
		settings := pipelineSettings()
		if _, err := delivery.PutSettings(t.Context(), w.raw.Pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
			t.Fatalf("seed the delivery settings: %v", err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	runs := []struct {
		name string
		id   int64
		at   time.Time
	}{{"pipelineRun", 9001, now.Add(-30 * time.Hour)}, {"measuresRun", 9002, now.Add(-20 * time.Hour)}, {"timelineRun", 9003, now.Add(-10 * time.Hour)}}
	if i != 0 {
		runs = runs[:1]
		runs[0].id += int64(10 * i)
	}
	for _, unmatched := range runs {
		seedPipelineRun(t, w.raw.Pool, delivery.DeliveryRun{
			RunID: unmatched.id, Kind: delivery.DeliveryRunKindDeploy, StartedAt: unmatched.at,
			CompletedAt: new(unmatched.at.Add(10 * time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionSuccess),
			HeadBranch: new("main"), Event: new("push"),
		}, []pipelineFixtureJob{{name: "build / unit", conclusion: "success", start: unmatched.at, end: unmatched.at.Add(5 * time.Minute)}})
		w.values[unmatched.name] = strconv.FormatInt(unmatched.id, 10)
	}
	if i == 0 {
		window := func(at time.Time) (string, string) {
			return url.QueryEscape(at.Add(-time.Minute).Format(time.RFC3339)), url.QueryEscape(at.Add(time.Minute).Format(time.RFC3339))
		}
		w.values["timelineFrom"], w.values["timelineTo"] = window(runs[2].at)
		w.values["measuresFrom"], w.values["measuresTo"] = window(runs[1].at)
		w.values["pipelineAt"] = url.QueryEscape(now.Format(time.RFC3339))
	}

	writerActor, _, err := w.rig.served.brokerTokenActor(w.caller.presenting(t, http.MethodGet, "/api/v1/whoami", w.writer, nil))
	if err != nil {
		t.Fatalf("resolve the writer's actor: %v", err)
	}
	author, err := json.Marshal(writerActor)
	if err != nil {
		t.Fatalf("encode the writer's actor: %v", err)
	}
	var going string
	if err := w.raw.Pool.QueryRow(context.Background(), `
		insert into going_requests (author, project, words, created_at, ends_at)
		values ($1::jsonb, '', 'what happened to the pod?', now() - interval '2 minutes', now() - interval '90 seconds')
		returning id::text
	`, author).Scan(&going); err != nil {
		t.Fatalf("write a going run past its deadline: %v", err)
	}
	w.values["going"] = going
}

// staleRoster makes the stored route roster an hour past its expiry, so the next read that needs
// it fetches it again.
func (w *driveWorld) staleRoster(t *testing.T) {
	t.Helper()
	tag, err := w.raw.Pool.Exec(context.Background(), `update route_roster set expires_at = now() - interval '1 hour'`)
	if err != nil {
		t.Fatalf("make the route roster stale: %v", err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("made %d route roster rows stale, want the one row", tag.RowsAffected())
	}
}
