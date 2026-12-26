package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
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
	entries                                            *clocktest.Fake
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

func newDriveWorld(t *testing.T) *driveWorld {
	t.Helper()
	world := newDriveRig(t)
	world.seed(t)
	world.seedWorkflowReads(t)
	world.seedOutsideGrantRead(t)
	awaitSettledDocuments(t, world.raw)
	world.as(t, "alice", http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	awaitSettledDocuments(t, world.raw)
	fillCoverageCounts(t, world.raw)
	drainSearchItems(t, t.Context(), world.raw)
	world.tracer.checked = world.tracer.count()
	world.tracer.checkGaps = true
	return world
}

func newDriveRig(t *testing.T) *driveWorld {
	t.Helper()
	raw := storetest.Open(t)
	world := &driveWorld{raw: raw, tracer: &poolStatements{}, github: &driveGitHub{}, values: map[string]string{}, entries: clocktest.New(time.Now())}
	pemText := fixtureAppPEM(t)
	githubBase := world.github.serve(t)
	world.rig = newBrokerTokenRigOn(t, testServerOptions{
		store:                 raw,
		tracer:                world.tracer,
		testHooks:             true,
		searchItemsWorkerRuns: true,
		identityCache:         identity.NewCache(world.entries),
		app:                   &auth.AppConfig{ClientID: driveAppClientID, PEM: pemText},
		githubAPIBase:         githubBase,
		identity:              &onePrincipalIdentity{header: headerIdentity(raw), login: drivePerson, principal: drivePrincipal},
		githubOAuth:           githuboauth.New(driveAppClientID, driveAppClientSecret, githubBase, githubBase),
		envoyURL: driveListener(t, driveSessionsJSON, map[string][]string{
			driveSession: {"notifications.dispatch.issue." + driveProject + "-1.>", "notifications.dispatch.document." + driveProject + ".>"},
		}),
		mergeWindowRepos:     []string{driveWindowRepo},
		mergeWindowQueueCaps: mergewindow.QueueCaps{driveWindowRepo: driveWindowCap},
		dashboardAssets:      holdingSourceMap(driveSourceMap),
		ciStamps:             stampedCIStamps{},
	})
	world.rig.served.readWorkers = &duty.Work{}
	world.tracer.waitWork = world.waitReadWork
	world.caller = newBrokerCaller(t)
	seedPeople(t, raw, drivePerson)
	world.mintTokens(t)
	return world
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

func (w *driveWorld) mintTokens(t *testing.T) {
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
	facts := report.Facts{Summary: "Work for the read audits", Commit: taskWorkflowHead, Body: "{}"}
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "seed a report for the confirmed launch",
		rig.submit(t, run, binding, worker, facts), http.StatusOK))
	if receipt.ID == "" || receipt.Issue != rig.issue.Key || receipt.Run != run ||
		receipt.Launch != 1 || receipt.Session != worker.Token || receipt.Status != report.Accepted {
		t.Fatalf("the seeded report returned %+v, want an accepted receipt for %s/%s/1 from %s",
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
	receipt := seedTaskReportRead(t, rig, worker)
	w.values["workflowIssue"], w.values["workflowRun"], w.values["workflowReceipt"] = issue.Key, receipt.Run, receipt.ID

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
	project := legionProjectOf(grant.TeamIssue)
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

func (w *driveWorld) seed(t *testing.T) {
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

	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	w.as(t, alice, http.MethodPut, "/api/v1/projects/"+driveProject+"/legion/daemon", map[string]any{"state_url": daemon.URL}, http.StatusOK)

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

	w.values["goingRun"] = w.stoppedGoingRun(t)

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
	w.github.answersPulls(func(repo, sha string) string {
		if sha != headCommit {
			return `[]`
		}
		return fmt.Sprintf(`[{"number":50,"title":%q,"body":"","html_url":"https://github.com/%s/pull/50",
			"state":"closed","merged_at":"2026-11-05T07:15:08Z","merge_commit_sha":%q,
			"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}]`,
			issue.Key+" the work", repo, baseMergeCommit, headCommit, repo)
	})
	w.github.answersCompare(func(base, head string) string {
		if base == "main" && (head == integrationCommit || head == mergeCommit) {
			return "behind"
		}
		return "diverged"
	})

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

	prose := uploadDocument(t, w.rig.handler, owner, "prose.md", "# Prose\n\nProse no other test of this process has shown: "+uuid.NewString()+".\n")
	w.values["prose"] = prose.Artifact.ID

	w.as(t, alice, http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
}

func (w *driveWorld) seedWrites(t *testing.T) {
	t.Helper()
	settings := pipelineSettings()
	if _, err := delivery.PutSettings(t.Context(), w.raw.Pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed the delivery settings: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	runs := []struct {
		name string
		id   int64
		at   time.Time
	}{{"pipelineRun", 9001, now.Add(-30 * time.Hour)}, {"measuresRun", 9002, now.Add(-20 * time.Hour)}, {"timelineRun", 9003, now.Add(-10 * time.Hour)}}
	for _, unmatched := range runs {
		seedPipelineRun(t, w.raw.Pool, delivery.DeliveryRun{
			RunID: unmatched.id, Kind: delivery.DeliveryRunKindDeploy, StartedAt: unmatched.at,
			CompletedAt: new(unmatched.at.Add(10 * time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionSuccess),
			HeadBranch: new("main"), Event: new("push"),
		}, []pipelineFixtureJob{{name: "build / unit", conclusion: "success", start: unmatched.at, end: unmatched.at.Add(5 * time.Minute)}})
		w.values[unmatched.name] = strconv.FormatInt(unmatched.id, 10)
	}
	window := func(at time.Time) (string, string) {
		return url.QueryEscape(at.Add(-time.Minute).Format(time.RFC3339)), url.QueryEscape(at.Add(time.Minute).Format(time.RFC3339))
	}
	w.values["timelineFrom"], w.values["timelineTo"] = window(runs[2].at)
	w.values["measuresFrom"], w.values["measuresTo"] = window(runs[1].at)
	w.values["pipelineAt"] = url.QueryEscape(now.Format(time.RFC3339))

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
