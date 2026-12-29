package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock/clocktest"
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
	values                                             map[string]string
	entries                                            *clocktest.Fake
	reportRead                                         stepReportRead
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
// with a server, a tracer, a GitHub and a broker of its own. Its broker answers the seed's broker
// tokens to the seed's caller (sayTokens), its GitHub answers as the seed's did (answerGitHub), and
// it uploads prose of its own (seedProse). So the pre-check's first reads are the world's own: its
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
	world := newDriveServed(t, raw, seed.caller)
	maps.Copy(world.values, seed.values)
	world.personalReadOnly, world.personalWriter, world.reportRead = seed.personalReadOnly, seed.personalWriter, seed.reportRead
	world.sayTokens(t)
	world.requirePersonalTokens(t)
	world.answerGitHub()
	if !plantOn("DP-tmpl-prose") {
		world.seedProse(t)
	}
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
// server of its own on the template (newDriveSeeder) the rows of seedRows, the route roster of a
// read of the agents and the step report (seedReportReads), lets the server's work end (settle,
// waitReadWork) and stops the server. The drive project names the process's Legion daemon
// (driveDaemon). driveSeeded keeps what the seed's requests answered beside the rows.
func driveTemplate(t *testing.T) storetest.Filled {
	return storetest.Filled{Key: "the read drive's seeded store (driveTemplate)", Fill: func(_ context.Context, database *store.Store) error {
		world, stop := newDriveSeeder(t, database)
		defer stop()
		seedPeople(t, database, drivePerson)
		world.mintTokens(t)
		if plantOn("DP-tmpl-untied") {
			world.rig.serve(drivenRequest(world.caller.presenting(t, http.MethodGet, "/api/v1/whoami", world.untiedReadOnly, nil)))
		}
		world.seedRows(t, driveDaemon().URL)
		world.as(t, "alice", http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
		world.seedReportReads(t)
		if plantOn("DP-tmpl-prose") {
			world.seedProse(t)
		}
		if plantOn("DP-tmpl-prose") {
			plantStoredTrees(t, world, func() {
				planted := world.brokerSend("the machine login's narrowed token", world.readOnly)
				if answer := world.rig.serve(planted.request(t, world.fill(t, "/api/v1/artifacts/$prose/versions/1"))); answer.Code != http.StatusOK {
					t.Fatalf("PLANT: the pre-check's read of the prose version answered %d %s", answer.Code, answer.Body.String())
				}
			})
			t.Logf("PLANT: the prose version %s was read before the pre-check, by the pre-check's own request", world.values["prose"])
		}
		if plantOn("DP-tmpl-rela") {
			world.as(t, "alice", http.MethodGet, world.fill(t, "/api/v1/projects/$precheckProject/related?title=Drive+every+row&text=The+issue+page+lists+every+open+ask"), nil, http.StatusOK)
			if err := world.waitReadWork(t.Context()); err != nil {
				t.Fatalf("PLANT: wait for the related read: %v", err)
			}
			t.Logf("PLANT: the related project's term statistics were refreshed before the pre-check")
		}
		world.settle(t)
		if err := world.waitReadWork(t.Context()); err != nil {
			return fmt.Errorf("wait for the read work of the drive's seed: %w", err)
		}
		driveSeeded.mu.Lock()
		defer driveSeeded.mu.Unlock()
		driveSeeded.seed = &driveSeed{caller: world.caller, values: maps.Clone(world.values),
			personalReadOnly: world.personalReadOnly, personalWriter: world.personalWriter, reportRead: world.reportRead}
		return nil
	}}
}

// driveSeed is what the requests of the drive template's seed answered beside its rows, which
// every world cloned from it needs: the caller its broker tokens are bound to, the values the
// drive's targets name, P's personal tokens and the step report.
type driveSeed struct {
	caller                           *brokerCaller
	values                           map[string]string
	personalReadOnly, personalWriter string
	reportRead                       stepReportRead
}

// driveSeeded holds the seed of the drive's template, which storetest makes once in the test
// binary.
var driveSeeded struct {
	mu   sync.Mutex
	seed *driveSeed
}

// driveDaemon is the Legion daemon the drive template's project names: the process's, since every
// world cloned from the template names its one URL. As a world's own daemon does (seed), it
// answers every request 404. It ends with the process.
var driveDaemon = sync.OnceValue(func() *httptest.Server { return httptest.NewServer(http.NotFoundHandler()) })

// newDriveRig is a world of the drive on a store of its own, with no seed but P's people and the
// drive's tokens (mintTokens).
func newDriveRig(t *testing.T) *driveWorld {
	t.Helper()
	raw := storetest.Open(t)
	world := newDriveServed(t, raw, newBrokerCaller(t))
	seedPeople(t, raw, drivePerson)
	world.mintTokens(t)
	return world
}

// newDriveServed is a world of the drive on raw, before any seed: its tracer, GitHub and entries
// clock, and a server, traced through the tracer, that verifies broker tokens bound to caller.
func newDriveServed(t *testing.T, raw *store.Store, caller *brokerCaller) *driveWorld {
	t.Helper()
	world := &driveWorld{raw: raw, tracer: &poolStatements{}, github: &driveGitHub{}, values: map[string]string{}, entries: clocktest.New(time.Now()), caller: caller}
	world.rig = newBrokerTokenRigOn(t, world.serving(t))
	world.rig.served.readWorkers = &duty.Work{}
	world.tracer.waitWork = world.waitReadWork
	return world
}

// newDriveSeeder is the world through which driveTemplate's Fill seeds database, the template: its
// server is not traced, since a traced pool would outlive the Fill, and stop ends it.
func newDriveSeeder(t *testing.T, database *store.Store) (*driveWorld, func()) {
	t.Helper()
	world := &driveWorld{raw: database, github: &driveGitHub{}, values: map[string]string{}, entries: clocktest.New(time.Now()), caller: newBrokerCaller(t)}
	broker := ciphertokentest.NewStubBroker(t)
	serving := world.serving(t)
	serving.brokerTokens = stubBrokerTokens(t, broker)
	handler, deps, served, stop := newStoppableTestServer(t, serving)
	world.rig = &brokerTokenRig{handler: handler, deps: deps, database: database, broker: broker, served: served}
	world.rig.served.readWorkers = &duty.Work{}
	return world, stop
}

// serving is the options of the drive's server on the world's store, traced through the world's
// tracer where it has one.
func (w *driveWorld) serving(t *testing.T) testServerOptions {
	t.Helper()
	pemText := fixtureAppPEM(t)
	githubBase := w.github.serve(t)
	options := testServerOptions{
		store:                 w.raw,
		testHooks:             true,
		searchItemsWorkerRuns: true,
		identityCache:         identity.NewCache(w.entries),
		app:                   &auth.AppConfig{ClientID: driveAppClientID, PEM: pemText},
		githubAPIBase:         githubBase,
		identity:              &onePrincipalIdentity{header: headerIdentity(w.raw), login: drivePerson, principal: drivePrincipal},
		githubOAuth:           githuboauth.New(driveAppClientID, driveAppClientSecret, githubBase, githubBase),
		envoyURL: driveListener(t, driveSessionsJSON, map[string][]string{
			driveSession: {"notifications.dispatch.issue." + driveProject + "-1.>", "notifications.dispatch.document." + driveProject + ".>"},
		}),
		mergeWindowRepos:     []string{driveWindowRepo},
		mergeWindowQueueCaps: mergewindow.QueueCaps{driveWindowRepo: driveWindowCap},
		dashboardAssets:      holdingSourceMap(driveSourceMap),
		ciStamps:             stampedCIStamps{},
	}
	if w.tracer != nil {
		options.tracer = w.tracer
	}
	return options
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

// mintTokens has the world's broker answer the drive's broker tokens (sayTokens) and mints P's
// personal tokens, each held to its credential (requirePersonalTokens).
func (w *driveWorld) mintTokens(t *testing.T) {
	t.Helper()
	w.sayTokens(t)
	for _, token := range w.personalTokens() {
		*token.target = mintPersonalToken(t, w.rig.handler, drivePerson, fmt.Sprintf("the drive's %v token", token.scopes), token.scopes).Token
	}
	w.requirePersonalTokens(t)
}

// sayTokens has the world's broker answer the drive's broker tokens, bound to the world's caller:
// the golden machine-login answer of session S as the read-only token, the same answer with the
// project scope person and no read as its writer, and the read-only answer of a session no request
// has tied. Dispatch must resolve the read-only token and the writer to S of P.
func (w *driveWorld) sayTokens(t *testing.T) {
	t.Helper()
	answer := ciphertokentest.NarrowedAnswers(t, w.caller.jkt, driveSession, time.Now().Add(pastTheRun).Unix())["machine-login"]
	if answer.Person != drivePerson || answer.AsOf != "" {
		t.Fatalf("the golden machine-login answer names %q with the cut %q, want %s and no cut", answer.Person, answer.AsOf, drivePerson)
	}
	writer := answer
	writer.ProjectScope, writer.Scope = ciphertoken.ProjectScopePerson, ""
	w.readOnly, w.writer = "the-drive-read-only-token", "the-drive-writer-token"
	w.rig.broker.Says(w.readOnly, answer)
	w.rig.broker.Says(w.writer, writer)
	untied := answer
	untied.Session = driveUntiedSession
	w.untiedReadOnly = "the-drive-untied-read-only-token"
	w.rig.broker.Says(w.untiedReadOnly, untied)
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

const driveSpec = "# The drive\n\n" +
	":::requirement{#r1}\nThe issue page lists every open ask.\n:::\n\n" +
	"A paragraph the anchors quote: before the cut, and after it.\n\n" +
	"- [ ] A task of the spec\n"

// seed writes the drive's rows through the world's server, as seedRows says, with a Legion daemon
// of the world's own, then the world's prose (seedProse), and reads the agents once, which stores
// the route roster.
func (w *driveWorld) seed(t *testing.T) {
	t.Helper()
	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	w.seedRows(t, daemon.URL)
	w.seedProse(t)
	w.as(t, "alice", http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
}

// seedRows writes every row of the drive's seed but the prose: the projects, the drive issue and
// its work, documents, posts, asks, results, the pull request GitHub answers (answerGitHub) and
// the merge window's reads. The drive project names the Legion daemon at daemonURL.
func (w *driveWorld) seedRows(t *testing.T, daemonURL string) {
	t.Helper()
	alice, ada := "alice", drivePerson
	w.values["session"] = driveSession
	w.values["person"] = drivePerson
	w.values["project"] = driveProject
	w.values["relatedProject"] = driveRelatedProject
	w.values["precheckProject"] = precheckRelatedProject

	for _, project := range []string{driveProject, driveRelatedProject, precheckRelatedProject} {
		w.as(t, alice, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+driveProject+"/default-repository", map[string]any{"repo": driveRepo}, http.StatusOK)
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+driveProject+"/default-assignee", map[string]any{"assignee": ada}, http.StatusOK)
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+driveProject+"/architecture-sources/legion/arch", map[string]any{"branch": "main"}, http.StatusOK)
	w.as(t, alice, http.MethodPost, "/api/v1/projects/"+driveProject+"/architecture-sources/legion/arch/sync", nil, http.StatusOK)

	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+driveProject+"/legion/daemon", map[string]any{"state_url": daemonURL}, http.StatusOK)

	issue := decodeBody[model.Issue](t, w.as(t, alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": driveProject, "title": "The drive reads every row", "spec": driveSpec,
	}, http.StatusCreated))
	w.values["issue"] = issue.Key
	w.values["issueRef"] = url.QueryEscape("dispatch://" + issue.Key)
	w.values["spec"] = issue.PrimaryArtifactID
	w.values["specRef"] = url.QueryEscape("dispatch://" + issue.Key + "/spec")
	w.as(t, alice, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "session:" + driveSession, "assignee": ada}, http.StatusOK)
	w.as(t, alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": driveProject, "title": "A child the drive issue holds", "parent": issue.Key,
	}, http.StatusCreated)
	finished := decodeBody[model.Issue](t, w.as(t, alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": driveProject, "title": "Finished work with a plan",
	}, http.StatusCreated)).Key
	daemonActor := daemonSessionOf(driveProject)
	putPlanRecordOK(t, w.rig.handler, finished, uuid.NewString(), defaultPlanBody(daemonActor, 1))
	recordRuns(t, w.rig.handler, driveProject, finished,
		run{"step", "planner", 1, new(at(0)), new(at(5)), "passed"},
		run{"step", "implementer", 2, new(at(5)), new(at(20)), "passed"},
	)
	closeIssue(t, w.rig.handler, finished)
	w.values["pullRequestIssue"] = finished
	writePullRequestHeads(t, w.raw, pullRequestHead{repo: "acme/finished-work", number: 1, state: "closed", issue: finished})

	putStepOK(t, w.rig.handler, issue.Key, uuid.NewString(), implementerStart(daemonActor))
	w.values["phase"] = "planning"
	handoff := w.asSession(t, driveSession, http.MethodPost, "/api/v1/issues/"+issue.Key+"/handoffs/planning",
		map[string]any{"body": `{"plan":"handed on"}`}, http.StatusCreated)
	w.values["handoff"] = idOf(t, "handoff", handoff)
	if published := putRoleHoldersAs(t, w.rig.handler, issue.Key, map[string]any{
		"holders": []issueRoleHolder{{Role: "implementer", Session: driveSession}}, "actor": daemonActor,
	}); published.Code != http.StatusOK {
		t.Fatalf("publish the drive issue's role holders: status=%d body=%s", published.Code, published.Body.String())
	}

	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, w.rig.handler, owner, "notes.md", "# Notes\n\nThe first version.\n")
	notes := uploadDocument(t, w.rig.handler, owner, "notes.md", "# Notes\n\nThe second version.\n")
	w.values["notes"] = notes.Artifact.ID
	w.values["notesSlug"] = notes.Artifact.Slug
	openApprovalAsk(t, w.rig.handler, notes.Artifact.ID)
	w.as(t, ada, http.MethodPost, "/api/v1/artifacts/"+notes.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	links := uploadDocument(t, w.rig.handler, owner, "links.md",
		"## Read every row\n\nShapes dispatch://"+issue.Key+"/spec#r1.\n")
	w.values["linksRef"] = url.QueryEscape("dispatch://" + issue.Key + "/artifact/" + links.Artifact.Slug)
	guide := uploadDocument(t, w.rig.handler, "/api/v1/projects/"+driveProject, "guide.md", "# Guide\n\nHow the drive project works.\n")
	w.values["guide"] = guide.Artifact.ID
	w.values["guideSlug"] = guide.Artifact.Slug
	file := multipartRequest(t, w.rig.handler, "/api/v1/agents/"+driveSession+"/artifacts", map[string]string{"name": "notes.txt"},
		"notes.txt", "text/plain", []byte("Plain notes in S's conversation."), ada)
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
		"body": "P's message to the session.", "target": "session:" + driveSession, "delivery": "btw",
	}, ada)
	w.values["message"] = message.ID
	w.asSession(t, driveSession, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": "The session's reply.", "in_reply_to": message.ID}, http.StatusCreated)
	if direct := postAgentMessage(t, w.rig.handler, driveSession, map[string]any{"body": "P's direct note to the session.", "delivery": "btw"}, ada); direct.Code != http.StatusCreated {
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
	answered := openAskAs(t, w.rig.handler, issue.Key, driveSession, "Shall the session go on?")
	w.values["followedAsk"] = answered
	w.as(t, ada, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, http.StatusOK)
	w.values["ask"] = openAnchoredAsk(t, w.rig.handler, issue.Key, "spec", "after it", "Is the cut in the right place?")
	var definition string
	if err := w.raw.Pool.QueryRow(context.Background(), `
		insert into definitions (id, person, ask_id, project, words, inputs, definitions, calls)
		values (gen_random_uuid(), $1, $2::uuid, $3, '{cut}', '{text}', '[]', '[]') returning id::text`,
		drivePerson, w.values["ask"], driveProject).Scan(&definition); err != nil {
		t.Fatalf("seed P's definition: %v", err)
	}
	w.values["definition"] = definition
	if err := w.raw.RecordDefineUse(context.Background(), w.raw.Pool, store.DefineUse{
		DefinitionID: definition, Person: drivePerson, Project: driveProject, Words: []string{"cut"}, Answers: "ask:" + w.values["ask"],
	}); err != nil {
		t.Fatalf("seed P's Define use: %v", err)
	}

	broadcast := postBroadcast(t, w.rig.handler, map[string]any{"body": "Report your state.", "delivery": "btw", "session_ids": []string{driveSession}}, ada)
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("broadcast to S: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	w.values["broadcast"] = idOf(t, "broadcast", broadcast)

	w.values["priority"] = createTestPriority(t, w.rig.handler, map[string]any{
		"id": "drive-every-row", "title": "Drive every row", "description": "Every read row is driven.", "owner": alice,
	}, alice).ID
	w.as(t, alice, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"advances": []string{w.values["priority"]}}, http.StatusOK)

	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+driveProject+"/spec-sources/"+driveSpecRepo, map[string]any{"branch": "main"}, http.StatusOK)

	w.as(t, ada, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{"pinned": true}, http.StatusOK)
	w.as(t, ada, http.MethodPut, "/api/v1/me/documents/"+notes.Artifact.ID+"/read", map[string]any{"version": 1}, http.StatusOK)
	putAgentState(t, w.rig.handler, ada, driveSession, map[string]any{"pinned": true})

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
	w.answerGitHub()

	w.seedWrites(t)
	w.values["answersSince"] = url.QueryEscape(databaseNow(t, w.raw.Pool).UTC().Truncate(time.Second).Add(-time.Hour).Format(time.RFC3339))

	openCIPass(t, w.raw, uuid.NewString(), time.Minute)
	var nearCopy string
	if err := w.raw.Pool.QueryRow(context.Background(), `
		select id::text from near_copy_checks where project_key = $1 order by created_at limit 1
	`, driveProject).Scan(&nearCopy); err != nil {
		t.Fatalf("read the near-copy gate's answer to a drive project create: %v", err)
	}
	w.values["nearCopy"] = nearCopy

	if _, err := w.raw.Pool.Exec(context.Background(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', $3, now() + make_interval(secs => $2));
		`, driveWindowRepo, runLeft(t).Seconds(), []string{checknames.MergeWindowCheck}); err != nil {
		t.Fatalf("record the merge window's read of %s: %v", driveWindowRepo, err)
	}
	if _, err := w.raw.Pool.Exec(context.Background(), `
		insert into merge_window_queues (repo, read_at, entries) values ($1, now() + make_interval(secs => $2),
			'[{"number": 21, "head": "head-21", "group": "group-21", "position": 1, "state": "AWAITING_CHECKS"},
			  {"number": 22, "head": "head-22", "position": 2, "state": "QUEUED"}, {"number": 23, "head": "head-23", "position": 3, "state": "QUEUED", "against_held": true}]')
		`, driveWindowRepo, runLeft(t).Seconds()); err != nil {
		t.Fatalf("record the merge window's read of the queue of %s: %v", driveWindowRepo, err)
	}
}

// answerGitHub has the world's GitHub answer the drive issue's pull request at headCommit, merged
// at baseMergeCommit, and compare integrationCommit and mergeCommit as behind main.
func (w *driveWorld) answerGitHub() {
	issue := w.values["issue"]
	w.github.answersPulls(func(repo, sha string) string {
		if sha != headCommit {
			return `[]`
		}
		return fmt.Sprintf(`[{"number":50,"title":%q,"body":"","html_url":"https://github.com/%s/pull/50",
			"state":"closed","merged_at":"2026-11-05T07:15:08Z","merge_commit_sha":%q,
			"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}]`,
			issue+" the work", repo, baseMergeCommit, headCommit, repo)
	})
	w.github.answersCompare(func(base, head string) string {
		if base == "main" && (head == integrationCommit || head == mergeCommit) {
			return "behind"
		}
		return "diverged"
	})
}

// seedProse uploads the world's prose to the drive issue: a version whose text no other test of
// this process has shown, so the pre-check's read of it stores its display tree (precheck).
func (w *driveWorld) seedProse(t *testing.T) {
	t.Helper()
	prose := uploadDocument(t, w.rig.handler, "/api/v1/issues/"+w.values["issue"], "prose.md",
		"# Prose\n\nProse no other test of this process has shown: "+uuid.NewString()+".\n")
	w.values["prose"] = prose.Artifact.ID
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
