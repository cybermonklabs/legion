package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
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
	drivePerson            = "ada@example.com"
	driveSession           = "ses_d71e0a5b3c9f"
	driveUntiedSession     = "ses_4a8c2e6f0b1d"
	driveProject           = "DRV"
	driveRelatedProject    = "RELB"
	precheckRelatedProject = "RELA"
	driveRepo              = "acme/widgets"
	driveSpecRepo          = "legion/arch"
	driveWindowRepo        = "acme/gadgets"
	driveWindowCap         = 2
	driveSessionsJSON      = `[{"session_id":"` + driveSession + `","title":"The drive's session","roles":["implementer"],` +
		`"capabilities":["aside","btw","steer"],"state":"live","last_seen":1763600000000}]`
)

type driveWorld struct {
	rig                                                *brokerTokenRig
	raw                                                *store.Store
	tracer                                             *poolStatements
	github                                             *driveGitHub
	caller                                             *brokerCaller
	readOnly, writer, personalReadOnly, personalWriter string
	untiedReadOnly                                     string
	outsideGrant                                       rosterGrant
	outsideGrantPair                                   [2]driveSend
	values                                             map[string]string
	resultIssues                                       map[string]string
	entries                                            *clocktest.Fake
	reportRead                                         stepReportRead
	taskReportRead                                     report.Receipt
}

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

// newDriveWorld is one world of the drive: a clone of the drive's seeded store (driveTemplate)
// with a server, a tracer, a GitHub and a broker of its own. Its broker answers the seed's machine
// tokens to the seed's caller (stageMachineTokens) and the daemons of the seed's outside-task
// grant (answerOutsideGrant), its GitHub answers as the seed's did (serveDriveResults), and it
// uploads prose of its own (seedProse). So the pre-check's first reads are the world's own: its
// untied session, which no request of the seed sends, and a version no other test of this process
// has shown.
func newDriveWorld(t *testing.T) *driveWorld {
	t.Helper()
	raw := storetest.OpenFilled(t, driveTemplate(t))
	driveSeeded.mu.Lock()
	seed := driveSeeded.seed
	driveSeeded.mu.Unlock()
	if seed == nil {
		t.Fatal("the drive's template holds its rows, but no seed beside them: only driveTemplate's Fill makes the template, and it keeps its seed in driveSeeded")
	}
	world := newDriveRigOn(t, raw, seed.keys, 1, true)
	maps.Copy(world.values, seed.values)
	world.personalReadOnly, world.personalWriter = seed.personalReadOnly, seed.personalWriter
	world.reportRead, world.taskReportRead = seed.reportRead, seed.taskReportRead
	world.resultIssues = maps.Clone(seed.resultIssues)
	world.stageMachineTokens(seed.machine)
	world.checkMachineTokens(t)
	world.requirePersonalTokens(t)
	world.github.serveDriveResults(world.resultIssues)
	world.answerOutsideGrant(seed.outsideGrant, seed.outsideDaemon)
	// Main's seed read the agents on the world's own server, so that server's roster cache held
	// the roster the pre-check's stale roster then made stale. A cloned world's server starts
	// with an empty cache, which would leave the pre-check only the cold-cache case: the world
	// reads the agents through its own server to keep main's warm-cache case. The read runs
	// before the tracer's checked mark, as main's did.
	world.as(t, "alice", http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
	world.seedProse(t)
	world.settle(t)
	world.tracer.checked = world.tracer.count()
	world.tracer.checkGaps = true
	return world
}

// settle waits for the world's documents to settle, has its test hooks quiesce the work they
// started, waits again and drains its search items.
func (w *driveWorld) settle(t *testing.T) {
	t.Helper()
	awaitSettledDocuments(t, w.raw)
	w.as(t, "alice", http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	awaitSettledDocuments(t, w.raw)
	drainSearchItems(t, t.Context(), w.raw)
}

// driveTemplate is the drive's seeded store, which each world clones (newDriveWorld). Its Fill
// runs once in the test binary, under t, the test of the first world that asks: it seeds through a
// server of its own on the template (newDriveSeeder) the rows of sample 0 (seedSampleRows), the
// route roster of a read of the agents, the step report (seedReportReads), the task workflow and
// launch reads (seedWorkflowReads) and the outside-task grant (seedOutsideTaskGrantRead), lets the
// server's work end (settle, waitReadWork) and stops the server. The drive project names the
// process's Legion daemon (driveDaemon). driveSeeded keeps what the seed's requests answered
// beside the rows.
func driveTemplate(t *testing.T) storetest.Filled {
	return storetest.Filled{Key: "the read drive's seeded store (driveTemplate)", Fill: func(_ context.Context, database *store.Store) error {
		keys := newDriveKeys(t)
		world, stop := newDriveSeeder(t, database, keys)
		defer stop()
		seedPeople(t, database, drivePerson)
		machine := world.mintTokensUntil(t, time.Now().Add(pastTheRun))
		world.seedSampleRows(t, 0, driveDaemon().URL)
		world.as(t, "alice", http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
		world.seedReportReads(t)
		world.seedWorkflowReads(t)
		grant, daemon := seedOutsideTaskGrantRead(t, world.rig)
		world.settle(t)
		if err := world.waitReadWork(t.Context()); err != nil {
			return fmt.Errorf("wait for the read work of the drive's seed: %w", err)
		}
		driveSeeded.mu.Lock()
		defer driveSeeded.mu.Unlock()
		driveSeeded.seed = &driveSeed{keys: keys, machine: machine, values: maps.Clone(world.values),
			personalReadOnly: world.personalReadOnly, personalWriter: world.personalWriter,
			reportRead: world.reportRead, taskReportRead: world.taskReportRead, resultIssues: maps.Clone(world.resultIssues),
			outsideGrant: grant, outsideDaemon: daemon}
		return nil
	}}
}

// driveSeed is what the requests of the drive template's seed answered beside its rows, which
// every world cloned from it needs: the keys its broker tokens are bound to, the machine tokens,
// the values the drive's targets name, P's personal tokens, the step and task reports, the issue
// GitHub's pull request of each repository names, and the outside-task grant with the executing
// project's daemon.
type driveSeed struct {
	keys                             driveKeys
	machine                          driveMachineTokens
	values                           map[string]string
	personalReadOnly, personalWriter string
	reportRead                       stepReportRead
	taskReportRead                   report.Receipt
	resultIssues                     map[string]string
	outsideGrant                     rosterGrant
	outsideDaemon                    tourCaller
}

// driveSeeded holds the seed of the drive's template, which storetest makes once in the test
// binary.
var driveSeeded struct {
	mu   sync.Mutex
	seed *driveSeed
}

// driveDaemon is the Legion daemon the drive template's project names: the process's, since every
// world cloned from the template names its one URL. As a world's own daemon does (seedSample), it
// answers every request 404. It ends with the process.
var driveDaemon = sync.OnceValue(func() *httptest.Server { return httptest.NewServer(http.NotFoundHandler()) })

const v1SampleSize = 30

func driveRepository(i int) (owner, repo string) {
	if i == 0 {
		owner, repo, _ := strings.Cut(driveRepo, "/")
		return owner, repo
	}
	return fmt.Sprintf("org-%02d", i), fmt.Sprintf("repo-%02d", i)
}

func driveWindowRepository(i int) (owner, repo string) {
	if i == 0 {
		owner, repo, _ := strings.Cut(driveWindowRepo, "/")
		return owner, repo
	}
	return fmt.Sprintf("org-%02d", i), fmt.Sprintf("gadgets-%02d", i)
}

type driveKeys struct {
	AppPEM string
	Caller []byte
}

func newDriveKeys(t *testing.T) driveKeys {
	t.Helper()
	caller, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the caller's key: %v", err)
	}
	encoded, err := x509.MarshalECPrivateKey(caller)
	if err != nil {
		t.Fatalf("marshal the caller's key: %v", err)
	}
	return driveKeys{
		AppPEM: fixtureAppPEM(t),
		Caller: encoded,
	}
}

func newDriveRig(t *testing.T) *driveWorld {
	t.Helper()
	raw := storetest.Open(t)
	world := newDriveRigOn(t, raw, newDriveKeys(t), 1, true)
	seedPeople(t, raw, drivePerson)
	world.mintTokens(t)
	return world
}

// newDriveRigOn is a world of the drive on raw, before any seed: its tracer, GitHub and entries
// clock, and a server that verifies broker tokens bound to the caller of keys (driveCaller),
// answers samples sample identities (serving) and is traced through the tracer when trace is set.
func newDriveRigOn(t *testing.T, raw *store.Store, keys driveKeys, samples int, trace bool) *driveWorld {
	t.Helper()
	world := &driveWorld{raw: raw, tracer: &poolStatements{}, github: &driveGitHub{}, values: map[string]string{}, entries: clocktest.New(time.Now()),
		caller: driveCaller(t, keys)}
	options := world.serving(t, keys, samples)
	if trace {
		options.tracer = world.tracer
	}
	world.rig = newBrokerTokenRigOn(t, options)
	world.rig.served.readWorkers = &duty.Work{}
	world.tracer.waitWork = world.waitReadWork
	return world
}

// driveCaller is the broker caller of keys' saved key.
func driveCaller(t *testing.T, keys driveKeys) *brokerCaller {
	t.Helper()
	key, err := x509.ParseECPrivateKey(keys.Caller)
	if err != nil {
		t.Fatalf("parse the caller's saved key: %v", err)
	}
	caller := ciphertokentest.NewCallerWith(t, key)
	return &brokerCaller{caller: caller, jkt: caller.JKT()}
}

// newDriveSeeder is the world through which driveTemplate's Fill seeds database, the template: its
// server is not traced, since a traced pool would outlive the Fill, and stop ends it.
func newDriveSeeder(t *testing.T, database *store.Store, keys driveKeys) (*driveWorld, func()) {
	t.Helper()
	world := &driveWorld{raw: database, github: &driveGitHub{}, values: map[string]string{}, entries: clocktest.New(time.Now()), caller: driveCaller(t, keys)}
	broker := ciphertokentest.NewStubBroker(t)
	serving := world.serving(t, keys, 1)
	serving.brokerTokens = stubBrokerTokens(t, broker)
	handler, deps, served, stop := newStoppableTestServer(t, serving)
	world.rig = &brokerTokenRig{handler: handler, deps: deps, database: database, broker: broker, served: served}
	world.rig.served.readWorkers = &duty.Work{}
	return world, stop
}

// serving is the options of the drive's server on the world's store, untraced: its GitHub, the
// app of keys, and a listener and merge window that answer samples sample identities
// (driveSampleIdentity, driveWindowRepository).
func (w *driveWorld) serving(t *testing.T, keys driveKeys, samples int) testServerOptions {
	t.Helper()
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
	githubBase := w.github.serve(t)
	return testServerOptions{
		store:                 w.raw,
		testHooks:             true,
		searchItemsWorkerRuns: true,
		identityCache:         identity.NewCache(w.entries),
		app:                   &auth.AppConfig{ClientID: driveAppClientID, PEM: keys.AppPEM},
		githubAPIBase:         githubBase,
		identity:              &onePrincipalIdentity{header: headerIdentity(w.raw), login: drivePerson, principal: drivePrincipal},
		githubOAuth:           githuboauth.New(driveAppClientID, driveAppClientSecret, githubBase, githubBase),
		envoyURL:              driveListener(t, "["+strings.Join(sessions, ",")+"]", interests),
		mergeWindowRepos:      windowRepos,
		mergeWindowQueueCaps:  windowCaps,
		dashboardAssets:       holdingSourceMap(driveSourceMap),
		ciStamps:              stampedCIStamps{},
	}
}

const driveSourceMap = "index-drive.js.map"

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

func (w *driveWorld) mintTokens(t *testing.T) {
	t.Helper()
	w.mintTokensUntil(t, time.Now().Add(pastTheRun))
}

func (w *driveWorld) mintTokensUntil(t *testing.T, expiry time.Time) driveMachineTokens {
	t.Helper()
	tokens := w.machineTokens(t, expiry)
	w.stageMachineTokens(tokens)
	w.checkMachineTokens(t)
	for _, token := range w.personalTokens() {
		*token.target = mintPersonalToken(t, w.rig.handler, drivePerson, fmt.Sprintf("the drive's %v token", token.scopes), token.scopes).Token
	}
	w.requirePersonalTokens(t)
	return tokens
}

type drivePersonalToken struct {
	target   *string
	scopes   []string
	readOnly bool
}

// personalTokens are P's personal tokens of the drive: one holding read and person, read-only, and
// its writer, holding person.
func (w *driveWorld) personalTokens() []drivePersonalToken {
	return []drivePersonalToken{
		{&w.personalReadOnly, []string{model.ScopeRead, model.ScopePerson}, true},
		{&w.personalWriter, []string{model.ScopePerson}, false},
	}
}

// requirePersonalTokens holds each of P's personal tokens to a credential of P holding person,
// read-only where the token is.
func (w *driveWorld) requirePersonalTokens(t *testing.T) {
	t.Helper()
	for _, token := range w.personalTokens() {
		actor, _, err := w.rig.served.optionalActor(brokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, "Bearer "+*token.target, ""))
		if credential := actor.Credential; err != nil || credential == nil || credential.ReadOnly != token.readOnly ||
			!credential.Holds(model.ScopePerson) || actor.Owner == nil || *actor.Owner != drivePerson {
			t.Fatalf("P's personal token holding %v: Dispatch's credential is %+v (%v), want one of %s holding person, read-only %v",
				token.scopes, credential, err, drivePerson, token.readOnly)
		}
	}
}

func (w *driveWorld) machineTokens(t *testing.T, expiry time.Time) driveMachineTokens {
	t.Helper()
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

func (w *driveWorld) as(t *testing.T, login, method, target string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, w.rig.handler, method, target, body, login)
	if response.Code != want {
		t.Fatalf("seed %s %s as %s: status=%d body=%s, want %d", method, target, login, response.Code, response.Body.String(), want)
	}
	return response
}

func (w *driveWorld) asSession(t *testing.T, session, method, target string, body map[string]any, want int) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": session}
	response := sessionRequest(t, w.rig.handler, method, target, body)
	if response.Code != want {
		t.Fatalf("seed %s %s as session %s: status=%d body=%s, want %d", method, target, session, response.Code, response.Body.String(), want)
	}
	return response
}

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

func (w *driveWorld) seedReportReads(t *testing.T) {
	t.Helper()
	issue := decodeBody[tourIssue](t, w.as(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": driveProject, "title": "The drive reads an accepted step report", "force": true,
	}, http.StatusCreated))
	w.reportRead = seedStepReportForWorker(t, w.rig, issue.Key, `{"summary":"The step report belongs to the machine login."}`, driveSession,
		tourCaller{Token: w.writer, Broker: w.caller})
	w.values["reportIssue"], w.values["reportRun"], w.values["reportReceipt"] = issue.Key, w.reportRead.Run, w.reportRead.ID
}

const readProbeTask = "read-probe"

func taskReportReadRig(t *testing.T, broker *brokerTokenRig, issue string) taskWorkflowRig {
	t.Helper()
	tour := &routeTour{handler: broker.handler, brokerTokens: broker.broker}
	return taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: issue},
		daemon: outageByItsDaemon(t, tour, legionProjectOf(issue), nil).As}
}

func seedTaskLaunchRead(t *testing.T, rig taskWorkflowRig, worker tourCaller) (run, binding string) {
	t.Helper()
	rig.setPlan(t, map[string]any{"id": readProbeTask, "role": "implementer"})
	team := uuid.NewString()
	run = rig.take(t, readProbeTask, team)
	binding = rig.confirm(t, run, team, worker)
	return run, binding
}

func seedTaskReportRead(t *testing.T, rig taskWorkflowRig, worker tourCaller) report.Receipt {
	t.Helper()
	run, binding := seedTaskLaunchRead(t, rig, worker)
	facts := report.Facts{Summary: "Work for the read audits", Commit: taskWorkflowHead, Body: `{"summary":"The task report belongs to the confirmed launch."}`}
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "seed a report for the confirmed launch",
		rig.submit(t, run, binding, worker, facts), http.StatusOK))
	if !receipt.ForLaunch(rig.issue.Key, run, 1, worker.Token) || receipt.Status != report.Accepted ||
		receipt.HandoffID == "" || !receipt.Facts.SameAs(facts) {
		t.Fatalf("the seeded report returned %+v, want the accepted report and handoff for %s/%s/1 from %s",
			receipt, rig.issue.Key, run, worker.Token)
	}
	return receipt
}

func (w *driveWorld) seedWorkflowReads(t *testing.T) {
	t.Helper()
	created := w.as(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": driveProject, "title": "The drive reads a task workflow", "force": true,
	}, http.StatusCreated)
	issue := decodeBody[tourIssue](t, created)
	rig := taskReportReadRig(t, w.rig, issue.Key)
	worker := tourCaller{Token: driveSession, Broker: w.caller}
	answer := liveNamedToken(w.caller.jkt)
	answer.Session, answer.Person, answer.Projects = driveSession, drivePerson, []string{driveProject}
	rig.brokerSays(worker.Token, answer)
	w.taskReportRead = seedTaskReportRead(t, rig, worker)
	w.values["workflowIssue"], w.values["workflowRun"], w.values["workflowReceipt"] = issue.Key, w.taskReportRead.Run, w.taskReportRead.ID

	live := decodeBody[tourIssue](t, w.as(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": driveProject, "title": "The drive reads an eligible task launch", "force": true,
	}, http.StatusCreated))
	liveRig := taskWorkflowRig{routeTour: rig.routeTour, issue: live, daemon: rig.daemon}
	liveRun, _ := seedTaskLaunchRead(t, liveRig, worker)
	w.values["liveLaunchIssue"], w.values["liveLaunchRun"] = live.Key, liveRun
}

func (w *driveWorld) seedOutsideGrantRead(t *testing.T) {
	t.Helper()
	grant, daemon := seedOutsideTaskGrantRead(t, w.rig)
	w.answerOutsideGrant(grant, daemon)
}

// answerOutsideGrant has the world's broker answer the executing project's daemon of grant: its
// proven token, as outageByItsDaemon answered it on the broker of the seed, and the same daemon
// narrowed to a read-only credential; and keeps the grant, the executing project and the pair the
// outside-task grants row sends.
func (w *driveWorld) answerOutsideGrant(grant rosterGrant, daemon tourCaller) {
	project := legionProjectOf(grant.TeamIssue)
	w.rig.broker.Says(daemon.Token, liveDaemonTokenOf(daemon.Broker.jkt, project))
	const readToken = "the-drive-outside-grant-read-only-token"
	narrowed := liveDaemonTokenOf(daemon.Broker.jkt, project)
	narrowed.ProjectScope, narrowed.Scope = oauthwire.ProjectScopeReadNamed, ciphertoken.ScopeRead
	w.rig.broker.Says(readToken, narrowed)
	w.outsideGrant = grant
	w.values["outsideExecutor"] = project
	w.outsideGrantPair = [2]driveSend{
		{who: "the executing project's daemon session with a read-only credential", request: func(t *testing.T, target string) *http.Request {
			return drivenRequest(daemon.Broker.presenting(t, http.MethodGet, target, readToken, nil))
		}},
		{who: "the executing project's proven daemon", request: func(t *testing.T, target string) *http.Request {
			return drivenRequest(daemon.Broker.presenting(t, http.MethodGet, target, daemon.Token, nil))
		}},
	}
}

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

// seedSample writes the rows of sample i through the world's server, as seedSampleRows says, with
// a Legion daemon of the world's own, then the world's prose (seedProse), and reads the agents
// once, which stores the route roster.
func (w *driveWorld) seedSample(t *testing.T, i int) {
	t.Helper()
	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	w.seedSampleRows(t, i, daemon.URL)
	w.seedProse(t)
	w.as(t, "alice", http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
}

// seedSampleRows writes every row of sample i but the prose: its projects, its issue and their
// work, documents, posts, asks, results, the pull request GitHub answers (serveDriveResults) and
// the merge window's reads. Its project names the Legion daemon at daemonURL.
func (w *driveWorld) seedSampleRows(t *testing.T, i int, daemonURL string) {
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
	w.values["historySession"] = plannerSessionID
	if i != 0 {
		w.values["historySession"] = fmt.Sprintf("01a0e090-4848-7473-acc5-%012x", i)
	}

	for _, key := range []string{project, related, precheck} {
		if key != "" {
			w.as(t, alice, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": "The " + key + " project"}, http.StatusCreated)
		}
	}
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/default-repository", map[string]any{"repo": repo}, http.StatusOK)
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/default-assignee", map[string]any{"assignee": ada}, http.StatusOK)
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/architecture-sources/legion/arch", map[string]any{"branch": "main"}, http.StatusOK)
	w.as(t, alice, http.MethodPost, "/api/v1/projects/"+project+"/architecture-sources/legion/arch/sync", nil, http.StatusOK)

	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/legion/daemon", map[string]any{"state_url": daemonURL}, http.StatusOK)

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
	w.values["pullRequestIssue"] = finished
	writePullRequestHeads(t, w.raw, pullRequestHead{repo: "acme/finished-work" + suffix, number: 1, state: "closed", issue: finished})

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

	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, w.rig.handler, owner, "notes"+suffix+".md", "# Notes\n\nThe first version.\n")
	notes := uploadDocument(t, w.rig.handler, owner, "notes"+suffix+".md", "# Notes\n\nThe second version.\n")
	w.values["notes"] = notes.Artifact.ID
	w.values["notesSlug"] = notes.Artifact.Slug
	openApprovalAsk(t, w.rig.handler, notes.Artifact.ID)
	w.as(t, ada, http.MethodPost, "/api/v1/artifacts/"+notes.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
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

	remark := createThreadComment(t, w.rig.handler, issue.Key, map[string]any{"body": "A remark on the drive."}, alice)
	w.values["comment"] = remark.ID
	createThreadComment(t, w.rig.handler, issue.Key, map[string]any{"body": "P's reply to the remark.", "in_reply_to": remark.ID}, ada)
	createThreadComment(t, w.rig.handler, issue.Key, map[string]any{
		"body": "A comment on the cut.", "anchor": map[string]any{"artifact": "spec", "quote": "before the cut"},
	}, alice)

	message := createIssueMessage(t, w.rig.handler, issue.Key, map[string]any{
		"body": "P's message to the session.", "target": "session:" + session, "delivery": "btw",
	}, ada)
	w.values["message"] = message.ID
	w.asSession(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": "The session's reply.", "in_reply_to": message.ID}, http.StatusCreated)
	if direct := postAgentMessage(t, w.rig.handler, session, map[string]any{"body": "P's direct note to the session.", "delivery": "btw"}, ada); direct.Code != http.StatusCreated {
		t.Fatalf("P's direct message to S: status=%d body=%s", direct.Code, direct.Body.String())
	}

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

	w.as(t, alice, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way does the drive go?", "options": []map[string]string{{"label": "North"}, {"label": "South"}},
	}, http.StatusCreated)
	answered := openAskAs(t, w.rig.handler, issue.Key, session, "Shall the session go on?")
	w.values["followedAsk"] = answered
	w.as(t, ada, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, http.StatusOK)
	w.values["ask"] = openAnchoredAsk(t, w.rig.handler, issue.Key, "spec", "after it", "Is the cut in the right place?")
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

	broadcast := postBroadcast(t, w.rig.handler, map[string]any{"body": "Report your state.", "delivery": "btw", "session_ids": []string{session}}, ada)
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("broadcast to S: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	w.values["broadcast"] = idOf(t, "broadcast", broadcast)

	w.values["priority"] = createTestPriority(t, w.rig.handler, map[string]any{
		"id": "drive-every-row" + suffix, "title": "Drive every row", "description": "Every read row is driven.", "owner": alice,
	}, alice).ID
	w.as(t, alice, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"advances": []string{w.values["priority"]}}, http.StatusOK)

	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/spec-sources/"+driveSpecRepo, map[string]any{"branch": "main"}, http.StatusOK)

	w.as(t, ada, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{"pinned": true}, http.StatusOK)
	w.as(t, ada, http.MethodPut, "/api/v1/me/documents/"+notes.Artifact.ID+"/read", map[string]any{"version": 1}, http.StatusOK)
	putAgentState(t, w.rig.handler, ada, session, map[string]any{"pinned": true})

	w.values["goingRun"] = stoppedGoingRun(t, w.rig.handler, w.personalWriter)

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
	if w.resultIssues == nil {
		w.resultIssues = map[string]string{}
	}
	w.resultIssues[repo] = issue.Key
	w.github.serveDriveResults(w.resultIssues)

	w.seedWrites(t)
	w.values["answersSince"] = url.QueryEscape(databaseNow(t, w.raw.Pool).UTC().Truncate(time.Second).Add(-time.Hour).Format(time.RFC3339))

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
}

// seedProse uploads the world's prose to the issue of its last sample: a version whose text no
// other test of this process has shown, so the pre-check's read of it stores its display tree
// (precheck).
func (w *driveWorld) seedProse(t *testing.T) {
	t.Helper()
	prose := uploadDocument(t, w.rig.handler, "/api/v1/issues/"+w.values["issue"], "prose.md",
		"# Prose\n\nProse no other test of this process has shown: "+uuid.NewString()+".\n")
	w.values["prose"] = prose.Artifact.ID
}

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
			"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}]`,
			issue+" the work", repo, baseMergeCommit, headCommit, repo)
	})
	g.answersCompare(func(base, head string) string {
		if base == "main" && (head == integrationCommit || head == mergeCommit) {
			return "behind"
		}
		return "diverged"
	})
}

func (w *driveWorld) seedWrites(t *testing.T) {
	t.Helper()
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
