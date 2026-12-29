//go:build testhooks

package testserver

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

type DriveWorld struct {
	Rig                                                *BrokerTokenRig
	Raw                                                *store.Store
	Tracer                                             *apitest.PoolStatements
	Github                                             *DriveGitHub
	Caller                                             *BrokerCaller
	ReadOnly, Writer, PersonalReadOnly, PersonalWriter string
	untiedReadOnly                                     string
	outsideGrant                                       apitest.RosterGrant
	outsideGrantPair                                   [2]apitest.DriveSend
	Values                                             map[string]string
	ResultIssues                                       map[string]string
	Entries                                            *clocktest.Fake
	reportRead                                         stepReportRead
	taskReportRead                                     report.Receipt
	Rows                                               *http.ServeMux
}

func (w *DriveWorld) Fill(t *testing.T, target string) string {
	t.Helper()
	return os.Expand(target, func(name string) string {
		value, ok := w.Values[name]
		if !ok {
			t.Fatalf("the target %s names $%s, which the seeded store holds no value of", target, name)
		}
		return value
	})
}

func NewDriveRig(t *testing.T) *DriveWorld {
	t.Helper()
	return NewDriveRigServing(t, nil)
}

func NewDriveRigServing(t *testing.T, register RegisterServer) *DriveWorld {
	t.Helper()
	raw := storetest.Open(t)
	world := newDriveRigOn(t, raw, apitest.NewDriveKeys(t), 1, true, register)
	apitest.SeedPeople(t, raw, apitest.DrivePerson)
	world.MintTokens(t)
	return world
}

func NewDriveRigOn(t *testing.T, raw *store.Store, keys apitest.DriveKeys, samples int, trace bool) *DriveWorld {
	t.Helper()
	return newDriveRigOn(t, raw, keys, samples, trace, nil)
}

func newDriveRigOn(t *testing.T, raw *store.Store, keys apitest.DriveKeys, samples int, trace bool, register RegisterServer) *DriveWorld {
	t.Helper()
	world := &DriveWorld{Raw: raw, Tracer: &apitest.PoolStatements{}, Github: &DriveGitHub{}, Values: map[string]string{}, Entries: clocktest.New(time.Now())}
	key, err := x509.ParseECPrivateKey(keys.Caller)
	if err != nil {
		t.Fatalf("parse the caller's saved key: %v", err)
	}
	caller := ciphertokentest.NewCallerWith(t, key)
	world.Caller = &BrokerCaller{Caller: caller, Jkt: caller.JKT()}
	var tracer pgx.QueryTracer
	if trace {
		tracer = world.Tracer
	}
	sessions := make([]string, 0, samples)
	interests := make(map[string][]string, samples)
	windowRepos := make([]string, 0, samples)
	windowCaps := make(mergewindow.QueueCaps, samples)
	for i := range samples {
		project, session, _ := apitest.DriveSampleIdentity(i)
		sessions = append(sessions, strings.ReplaceAll(apitest.DriveSessionsJSON[1:len(apitest.DriveSessionsJSON)-1], apitest.DriveSession, session))
		interests[session] = []string{"notifications.dispatch.issue." + project + "-1.>", "notifications.dispatch.document." + project + ".>"}
		owner, repo := apitest.DriveWindowRepository(i)
		windowRepos = append(windowRepos, owner+"/"+repo)
		windowCaps[owner+"/"+repo] = apitest.DriveWindowCap
	}
	githubBase := world.Github.Serve(t)
	world.Rig = NewBrokerTokenRigOn(t, TestServerOptions{
		Store:                 raw,
		Tracer:                tracer,
		TestHooks:             true,
		SearchItemsWorkerRuns: true,
		IdentityCache:         identity.NewCache(world.Entries),
		App:                   &auth.AppConfig{ClientID: apitest.DriveAppClientID, PEM: keys.AppPEM},
		GithubAPIBase:         githubBase,
		Identity:              &apitest.OnePrincipalIdentity{Header: apitest.HeaderIdentity(raw), LoginField: apitest.DrivePerson, PrincipalField: apitest.DrivePrincipal},
		GithubOAuth:           githuboauth.New(apitest.DriveAppClientID, apitest.DriveAppClientSecret, githubBase, githubBase),
		EnvoyURL:              DriveListener(t, "["+strings.Join(sessions, ",")+"]", interests),
		MergeWindowRepos:      windowRepos,
		MergeWindowQueueCaps:  windowCaps,
		DashboardAssets:       HoldingSourceMap(apitest.DriveSourceMap),
		CiStamps:              StampedCIStamps{},
		Register:              register,
	})
	(*api.ServerReadWorkersForTest(world.Rig.Served)) = &duty.Work{}
	world.Tracer.WaitWork = world.WaitReadWork
	return world
}

func (w *DriveWorld) WaitReadWork(ctx context.Context) error {
	s := w.Rig.Served
	if api.ServerBootMarkForTest(s) != nil {
		select {
		case <-api.ServerBootMarkForTest(s):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := (*api.ServerReadWorkersForTest(s)).WaitContext(ctx); err != nil {
		return fmt.Errorf("read stages: %w", err)
	}
	rows, err := w.Raw.Pool.Query(ctx, `select key from projects`)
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
		case <-api.ServerTermStatsForTest(s).DoChan(project, func() (any, error) { return nil, nil }):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return api.ServerDetachedForTest(s).WaitContext(ctx)
}

func (w *DriveWorld) MintTokens(t *testing.T) {
	t.Helper()
	w.MintTokensUntil(t, time.Now().Add(apitest.PastTheRun))
}

func (w *DriveWorld) MintTokensUntil(t *testing.T, expiry time.Time) apitest.DriveMachineTokens {
	t.Helper()
	tokens := w.machineTokens(t, expiry)
	w.StageMachineTokens(tokens)
	w.checkMachineTokens(t)
	for _, token := range []struct {
		target   *string
		scopes   []string
		readOnly bool
	}{
		{&w.PersonalReadOnly, []string{model.ScopeRead, model.ScopePerson}, true},
		{&w.PersonalWriter, []string{model.ScopePerson}, false},
	} {
		minted := apitest.MintPersonalToken(t, w.Rig.Handler, apitest.DrivePerson, fmt.Sprintf("the drive's %v token", token.scopes), token.scopes)
		actor, _, err := api.ServerOptionalActorForTest(w.Rig.Served, apitest.BrokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, "Bearer "+minted.Token, ""))
		if credential := actor.Credential; err != nil || credential == nil || credential.ReadOnly != token.readOnly ||
			!credential.Holds(model.ScopePerson) || actor.Owner == nil || *actor.Owner != apitest.DrivePerson {
			t.Fatalf("P's personal token holding %v: Dispatch's credential is %+v (%v), want one of %s holding person, read-only %v",
				token.scopes, credential, err, apitest.DrivePerson, token.readOnly)
		}
		*token.target = minted.Token
	}
	return tokens
}

func (w *DriveWorld) machineTokens(t *testing.T, expiry time.Time) apitest.DriveMachineTokens {
	t.Helper()
	answer := ciphertokentest.NarrowedAnswers(t, w.Caller.Jkt, apitest.DriveSession, expiry.Unix())["machine-login"]
	if answer.Person != apitest.DrivePerson || answer.AsOf != "" {
		t.Fatalf("the golden machine-login answer names %q with the cut %q, want %s and no cut", answer.Person, answer.AsOf, apitest.DrivePerson)
	}
	writer := answer
	writer.ProjectScope, writer.Scope = ciphertoken.ProjectScopePerson, ""
	return apitest.DriveMachineTokens{
		ReadOnly: "the-drive-read-only-token", Writer: "the-drive-writer-token",
		ReadOnlyAnswer: answer, WriterAnswer: writer,
	}
}

func (w *DriveWorld) StageMachineTokens(tokens apitest.DriveMachineTokens) {
	w.ReadOnly, w.Writer = tokens.ReadOnly, tokens.Writer
	w.Rig.Broker.Says(w.ReadOnly, tokens.ReadOnlyAnswer)
	w.Rig.Broker.Says(w.Writer, tokens.WriterAnswer)
	untied := tokens.ReadOnlyAnswer
	untied.Session = apitest.DriveUntiedSession
	w.untiedReadOnly = "the-drive-untied-read-only-token"
	w.Rig.Broker.Says(w.untiedReadOnly, untied)
}

func (w *DriveWorld) checkMachineTokens(t *testing.T) {
	t.Helper()
	for _, token := range []struct {
		name     string
		readOnly bool
	}{{w.ReadOnly, true}, {w.Writer, false}} {
		actor, _, err := api.ServerBrokerTokenActorForTest(w.Rig.Served, w.Caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token.name, nil))
		if err != nil || actor.Credential == nil || actor.Credential.ReadOnly != token.readOnly ||
			actor.Owner == nil || *actor.Owner != apitest.DrivePerson || actor.ID != apitest.DriveSession {
			t.Fatalf("%s: Dispatch's actor is %+v (%v), want session %s of %s, read-only %v", token.name, actor, err, apitest.DriveSession, apitest.DrivePerson, token.readOnly)
		}
	}
}

func (w *DriveWorld) startPersonalPair(t *testing.T) {
	t.Helper()
	for _, statement := range []struct {
		text string
		args []any
	}{
		{`update agent_read_tokens set last_used_at = null where owner = $1`, []any{apitest.DrivePerson}},
		{`update agent_tokens set last_used_at = now() + make_interval(secs => $2) where owner = $1`, []any{apitest.DrivePerson, apitest.RunLeft(t).Seconds()}},
	} {
		if _, err := w.Raw.Pool.Exec(context.Background(), statement.text, statement.args...); err != nil {
			t.Fatalf("set the last use of %s's personal tokens (%s): %v", apitest.DrivePerson, statement.text, err)
		}
	}
	w.Entries.Advance(identity.IdentityCacheTTL)
}

func (w *DriveWorld) expireLinkedAccount(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	connections := store.NewGitHubConnections(w.Raw.Pool, apitest.TestSigningKey)
	nonce := uuid.NewString()
	if err := connections.StartLink(ctx, nonce, apitest.DrivePerson, apitest.DrivePrincipal, time.Hour); err != nil {
		t.Fatalf("start the link of %s's GitHub account: %v", apitest.DrivePerson, err)
	}
	claim, err := connections.ClaimLink(ctx, nonce, apitest.DrivePerson, apitest.DrivePrincipal, time.Hour)
	if err != nil {
		t.Fatalf("claim the link of %s's GitHub account: %v", apitest.DrivePerson, err)
	}
	tokens := githuboauth.Tokens{AccessToken: "replaced-access-token-not-a-secret", RefreshToken: apitest.DriveRefreshToken, AccessExpiresIn: time.Hour, RefreshExpiresIn: apitest.PastTheRun}
	if err := connections.CompleteLink(ctx, claim, githuboauth.User{ID: 7001, Login: "ada-on-github"}, tokens, nil); err != nil {
		t.Fatalf("complete the link of %s's GitHub account: %v", apitest.DrivePerson, err)
	}
	expired, err := w.Raw.Pool.Exec(ctx, `update github_connections set access_expires_at = clock_timestamp() - interval '1 second'
		where issuer = $1 and subject = $2`, apitest.DrivePrincipal.Issuer, apitest.DrivePrincipal.Subject)
	if err != nil || expired.RowsAffected() != 1 {
		t.Fatalf("expire the access token of %s's linked GitHub account: %d rows (%v)", apitest.DrivePerson, expired.RowsAffected(), err)
	}
}

func (w *DriveWorld) As(t *testing.T, login, method, target string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := apitest.DispatchRequest(t, w.Rig.Handler, method, target, body, login)
	if response.Code != want {
		t.Fatalf("seed %s %s as %s: status=%d body=%s, want %d", method, target, login, response.Code, response.Body.String(), want)
	}
	return response
}

func (w *DriveWorld) AsSession(t *testing.T, session, method, target string, body map[string]any, want int) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": session}
	response := apitest.SessionRequest(t, w.Rig.Handler, method, target, body)
	if response.Code != want {
		t.Fatalf("seed %s %s as session %s: status=%d body=%s, want %d", method, target, session, response.Code, response.Body.String(), want)
	}
	return response
}

func IdOf(t *testing.T, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	id := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
	if id == "" {
		t.Fatalf("the seeded %s has no id: %s", what, response.Body.String())
	}
	return id
}

func (w *DriveWorld) SeedReportReads(t *testing.T) {
	t.Helper()
	issue := apitest.DecodeBody[apitest.TourIssue](t, w.As(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.DriveProject, "title": "The drive reads an accepted step report", "force": true,
	}, http.StatusCreated))
	w.reportRead = seedStepReportForWorker(t, w.Rig, issue.Key, `{"summary":"The step report belongs to the machine login."}`, apitest.DriveSession,
		TourCaller{Token: w.Writer, Broker: w.Caller})
	w.Values["reportIssue"], w.Values["reportRun"], w.Values["reportReceipt"] = issue.Key, w.reportRead.Run, w.reportRead.ID
}

func TaskReportReadRig(t *testing.T, broker *BrokerTokenRig, issue string) TaskWorkflowRig {
	t.Helper()
	tour := &RouteTour{Handler: broker.Handler, BrokerTokens: broker.Broker}
	return TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: issue},
		Daemon: OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue), nil).As}
}

func SeedTaskLaunchRead(t *testing.T, rig TaskWorkflowRig, worker TourCaller) (run, binding string) {
	t.Helper()
	rig.SetPlan(t, map[string]any{"id": apitest.ReadProbeTask, "role": "implementer"})
	team := uuid.NewString()
	run = rig.Take(t, apitest.ReadProbeTask, team)
	binding = rig.Confirm(t, run, team, worker)
	return run, binding
}

func SeedTaskReportRead(t *testing.T, rig TaskWorkflowRig, worker TourCaller) report.Receipt {
	t.Helper()
	run, binding := SeedTaskLaunchRead(t, rig, worker)
	facts := report.Facts{Summary: "Work for the read audits", Commit: apitest.TaskWorkflowHead, Body: `{"summary":"The task report belongs to the confirmed launch."}`}
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "seed a report for the confirmed launch",
		rig.Submit(t, run, binding, worker, facts), http.StatusOK))
	if !receipt.ForLaunch(rig.Issue.Key, run, 1, worker.Token) || receipt.Status != report.Accepted ||
		receipt.HandoffID == "" || !receipt.Facts.SameAs(facts) {
		t.Fatalf("the seeded report returned %+v, want the accepted report and handoff for %s/%s/1 from %s",
			receipt, rig.Issue.Key, run, worker.Token)
	}
	return receipt
}

func (w *DriveWorld) SeedWorkflowReads(t *testing.T) {
	t.Helper()
	created := w.As(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.DriveProject, "title": "The drive reads a task workflow", "force": true,
	}, http.StatusCreated)
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	rig := TaskReportReadRig(t, w.Rig, issue.Key)
	worker := TourCaller{Token: apitest.DriveSession, Broker: w.Caller}
	answer := apitest.LiveNamedToken(w.Caller.Jkt)
	answer.Session, answer.Person, answer.Projects = apitest.DriveSession, apitest.DrivePerson, []string{apitest.DriveProject}
	rig.BrokerSays(worker.Token, answer)
	w.taskReportRead = SeedTaskReportRead(t, rig, worker)
	w.Values["workflowIssue"], w.Values["workflowRun"], w.Values["workflowReceipt"] = issue.Key, w.taskReportRead.Run, w.taskReportRead.ID

	live := apitest.DecodeBody[apitest.TourIssue](t, w.As(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.DriveProject, "title": "The drive reads an eligible task launch", "force": true,
	}, http.StatusCreated))
	liveRig := TaskWorkflowRig{RouteTour: rig.RouteTour, Issue: live, Daemon: rig.Daemon}
	liveRun, _ := SeedTaskLaunchRead(t, liveRig, worker)
	w.Values["liveLaunchIssue"], w.Values["liveLaunchRun"] = live.Key, liveRun
}

func (w *DriveWorld) SeedOutsideGrantRead(t *testing.T) {
	t.Helper()
	grant, daemon := SeedOutsideTaskGrantRead(t, w.Rig)
	project := core.LegionProjectOfForTest(grant.TeamIssue)
	const readToken = "the-drive-outside-grant-read-only-token"
	narrowed := LiveDaemonTokenOf(daemon.Broker.Jkt, project)
	narrowed.ProjectScope, narrowed.Scope = oauthwire.ProjectScopeReadNamed, ciphertoken.ScopeRead
	w.Rig.Broker.Says(readToken, narrowed)
	w.outsideGrant = grant
	w.Values["outsideExecutor"] = project
	w.outsideGrantPair = [2]apitest.DriveSend{
		{Who: "the executing project's daemon session with a read-only credential", Request: func(t *testing.T, target string) *http.Request {
			return drivenRequest(daemon.Broker.Presenting(t, http.MethodGet, target, readToken, nil))
		}},
		{Who: "the executing project's proven daemon", Request: func(t *testing.T, target string) *http.Request {
			return drivenRequest(daemon.Broker.Presenting(t, http.MethodGet, target, daemon.Token, nil))
		}},
	}
}

func (w *DriveWorld) Seed(t *testing.T) {
	t.Helper()
	w.SeedSample(t, 0)
}

func (w *DriveWorld) SeedSample(t *testing.T, i int) {
	t.Helper()
	project, session, ada := apitest.DriveSampleIdentity(i)
	alice := "alice"
	repoOwner, repoName := apitest.DriveRepository(i)
	repo := repoOwner + "/" + repoName
	related, precheck, suffix := apitest.DriveRelatedProject, apitest.PrecheckRelatedProject, ""
	if i != 0 {
		apitest.SeedPeople(t, w.Raw, ada)
		related, precheck, suffix = fmt.Sprintf("RELB%02d", i), "", fmt.Sprintf("-%02d", i)
	}
	w.Values["session"], w.Values["person"], w.Values["project"] = session, ada, project
	w.Values["relatedProject"], w.Values["precheckProject"] = related, precheck
	w.Values["githubOwner"], w.Values["githubRepo"] = repoOwner, repoName
	windowOwner, windowName := apitest.DriveWindowRepository(i)
	windowRepo := windowOwner + "/" + windowName
	w.Values["windowOwner"], w.Values["windowRepo"] = windowOwner, windowName
	w.Values["historySession"] = apitest.PlannerSessionID
	if i != 0 {
		w.Values["historySession"] = fmt.Sprintf("01a0e090-4848-7473-acc5-%012x", i)
	}

	for _, key := range []string{project, related, precheck} {
		if key != "" {
			w.As(t, alice, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": "The " + key + " project"}, http.StatusCreated)
		}
	}
	w.As(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/default-repository", map[string]any{"repo": repo}, http.StatusOK)
	w.As(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/default-assignee", map[string]any{"assignee": ada}, http.StatusOK)
	w.As(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/architecture-sources/legion/arch", map[string]any{"branch": "main"}, http.StatusOK)
	w.As(t, alice, http.MethodPost, "/api/v1/projects/"+project+"/architecture-sources/legion/arch/sync", nil, http.StatusOK)

	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	w.As(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/legion/daemon", map[string]any{"state_url": daemon.URL}, http.StatusOK)

	issue := apitest.DecodeBody[model.Issue](t, w.As(t, alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "The drive reads every row", "spec": strings.Replace(apitest.DriveSpec, "#r1}", "#r1"+suffix+"}", 1),
	}, http.StatusCreated))
	w.Values["issue"] = issue.Key
	w.Values["issueRef"] = url.QueryEscape("dispatch://" + issue.Key)
	w.Values["spec"] = issue.PrimaryArtifactID
	w.Values["specRef"] = url.QueryEscape("dispatch://" + issue.Key + "/spec")
	w.As(t, alice, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "session:" + session, "assignee": ada}, http.StatusOK)
	w.As(t, alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "A child the drive issue holds", "parent": issue.Key,
	}, http.StatusCreated)
	finished := apitest.DecodeBody[model.Issue](t, w.As(t, alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Finished work with a plan",
	}, http.StatusCreated)).Key
	daemonActor := apitest.DaemonSessionOf(project)
	apitest.PutPlanRecordOK(t, w.Rig.Handler, finished, uuid.NewString(), apitest.DefaultPlanBody(daemonActor, 1))
	apitest.RecordRuns(t, w.Rig.Handler, project, finished,
		apitest.Run{Kind: "step", Role: "planner", Place: 1, Started: new(apitest.At(0)), Ended: new(apitest.At(5)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(5)), Ended: new(apitest.At(20)), Result: "passed"},
	)
	apitest.CloseIssue(t, w.Rig.Handler, finished)
	w.Values["pullRequestIssue"] = finished
	apitest.WritePullRequestHeads(t, w.Raw, apitest.PullRequestHead{Repo: "acme/finished-work" + suffix, Number: 1, State: "closed", Issue: finished})

	apitest.PutStepOK(t, w.Rig.Handler, issue.Key, uuid.NewString(), apitest.ImplementerStart(daemonActor))
	w.Values["phase"] = "planning"
	handoff := w.AsSession(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/handoffs/planning",
		map[string]any{"body": `{"plan":"handed on"}`}, http.StatusCreated)
	w.Values["handoff"] = IdOf(t, "handoff", handoff)
	if published := apitest.PutRoleHoldersAs(t, w.Rig.Handler, issue.Key, map[string]any{
		"holders": []api.IssueRoleHolderForTest{{Role: "implementer", Session: session}}, "actor": daemonActor,
	}); published.Code != http.StatusOK {
		t.Fatalf("publish the drive issue's role holders: status=%d body=%s", published.Code, published.Body.String())
	}

	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, w.Rig.Handler, owner, "notes"+suffix+".md", "# Notes\n\nThe first version.\n")
	notes := apitest.UploadDocument(t, w.Rig.Handler, owner, "notes"+suffix+".md", "# Notes\n\nThe second version.\n")
	w.Values["notes"] = notes.Artifact.ID
	w.Values["notesSlug"] = notes.Artifact.Slug
	OpenApprovalAsk(t, w.Rig.Handler, notes.Artifact.ID)
	w.As(t, ada, http.MethodPost, "/api/v1/artifacts/"+notes.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	links := apitest.UploadDocument(t, w.Rig.Handler, owner, "links.md",
		"## Read every row\n\nShapes dispatch://"+issue.Key+"/spec#r1"+suffix+".\n")
	w.Values["linksRef"] = url.QueryEscape("dispatch://" + issue.Key + "/artifact/" + links.Artifact.Slug)
	guide := apitest.UploadDocument(t, w.Rig.Handler, "/api/v1/projects/"+project, "guide"+suffix+".md", "# Guide\n\nHow the drive project works.\n")
	w.Values["guide"] = guide.Artifact.ID
	w.Values["guideSlug"] = guide.Artifact.Slug
	fileName := "notes" + suffix + ".txt"
	file := apitest.MultipartRequest(t, w.Rig.Handler, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": fileName},
		fileName, "text/plain", []byte("Plain notes in S's conversation."), ada)
	if file.Code != http.StatusCreated {
		t.Fatalf("upload a file to S's conversation: status=%d body=%s", file.Code, file.Body.String())
	}
	w.Values["fileSlug"] = apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, file).Artifact.Slug

	blocks := apitest.DecodeBody[[]struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}](t, w.As(t, alice, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, http.StatusOK))
	for _, block := range blocks {
		if block.Type == "requirement" {
			w.Values["block"] = block.ID
		}
	}
	if w.Values["block"] == "" {
		t.Fatalf("the drive issue's spec holds no requirement block: %+v", blocks)
	}

	remark := apitest.CreateThreadComment(t, w.Rig.Handler, issue.Key, map[string]any{"body": "A remark on the drive."}, alice)
	w.Values["comment"] = remark.ID
	apitest.CreateThreadComment(t, w.Rig.Handler, issue.Key, map[string]any{"body": "P's reply to the remark.", "in_reply_to": remark.ID}, ada)
	apitest.CreateThreadComment(t, w.Rig.Handler, issue.Key, map[string]any{
		"body": "A comment on the cut.", "anchor": map[string]any{"artifact": "spec", "quote": "before the cut"},
	}, alice)

	message := apitest.CreateIssueMessage(t, w.Rig.Handler, issue.Key, map[string]any{
		"body": "P's message to the session.", "target": "session:" + session, "delivery": "btw",
	}, ada)
	w.Values["message"] = message.ID
	w.AsSession(t, session, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": "The session's reply.", "in_reply_to": message.ID}, http.StatusCreated)
	if direct := apitest.PostAgentMessage(t, w.Rig.Handler, session, map[string]any{"body": "P's direct note to the session.", "delivery": "btw"}, ada); direct.Code != http.StatusCreated {
		t.Fatalf("P's direct message to S: status=%d body=%s", direct.Code, direct.Body.String())
	}

	correctedComment := apitest.CreateThreadComment(t, w.Rig.Handler, issue.Key, map[string]any{"body": "A remark its author corrects."}, alice)
	w.As(t, alice, http.MethodPatch, "/api/v1/comments/"+correctedComment.ID, map[string]any{"body": "A remark its author corrected."}, http.StatusOK)
	w.Values["correctedComment"] = correctedComment.ID
	correctedMessage := apitest.CreateIssueMessage(t, w.Rig.Handler, issue.Key, map[string]any{"body": "A message its author corrects."}, alice)
	w.As(t, alice, http.MethodPatch, "/api/v1/messages/"+correctedMessage.ID, map[string]any{"body": "A message its author corrected."}, http.StatusOK)
	w.Values["correctedMessage"] = correctedMessage.ID
	for _, history := range []string{"/api/v1/comments/" + correctedComment.ID + "/history", "/api/v1/messages/" + correctedMessage.ID + "/history"} {
		if kept := ReadPostHistory(t, w.Rig.Handler, history); len(kept.Entries) != 1 {
			t.Fatalf("GET %s holds %d kept bodies, want the one the correction kept", history, len(kept.Entries))
		}
	}

	w.As(t, alice, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way does the drive go?", "options": []map[string]string{{"label": "North"}, {"label": "South"}},
	}, http.StatusCreated)
	answered := OpenAskAs(t, w.Rig.Handler, issue.Key, session, "Shall the session go on?")
	w.Values["followedAsk"] = answered
	w.As(t, ada, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, http.StatusOK)
	w.Values["ask"] = apitest.OpenAnchoredAsk(t, w.Rig.Handler, issue.Key, "spec", "after it", "Is the cut in the right place?")
	var definition string
	if err := w.Raw.Pool.QueryRow(context.Background(), `
		insert into definitions (id, person, ask_id, project, words, inputs, definitions, calls)
		values (gen_random_uuid(), $1, $2::uuid, $3, '{cut}', '{text}', '[]', '[]') returning id::text`,
		ada, w.Values["ask"], project).Scan(&definition); err != nil {
		t.Fatalf("seed P's definition: %v", err)
	}
	w.Values["definition"] = definition
	if err := w.Raw.RecordDefineUse(context.Background(), w.Raw.Pool, store.DefineUse{
		DefinitionID: definition, Person: ada, Project: project, Words: []string{"cut"}, Answers: "ask:" + w.Values["ask"],
	}); err != nil {
		t.Fatalf("seed P's Define use: %v", err)
	}

	broadcast := apitest.PostBroadcast(t, w.Rig.Handler, map[string]any{"body": "Report your state.", "delivery": "btw", "session_ids": []string{session}}, ada)
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("broadcast to S: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	w.Values["broadcast"] = IdOf(t, "broadcast", broadcast)

	w.Values["priority"] = apitest.CreateTestPriority(t, w.Rig.Handler, map[string]any{
		"id": "drive-every-row" + suffix, "title": "Drive every row", "description": "Every read row is driven.", "owner": alice,
	}, alice).ID
	w.As(t, alice, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"advances": []string{w.Values["priority"]}}, http.StatusOK)

	w.As(t, alice, http.MethodPut, "/api/v1/projects/"+project+"/spec-sources/"+apitest.DriveSpecRepo, map[string]any{"branch": "main"}, http.StatusOK)

	w.As(t, ada, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{"pinned": true}, http.StatusOK)
	w.As(t, ada, http.MethodPut, "/api/v1/me/documents/"+notes.Artifact.ID+"/read", map[string]any{"version": 1}, http.StatusOK)
	apitest.PutAgentState(t, w.Rig.Handler, ada, session, map[string]any{"pinned": true})

	w.Values["goingRun"] = StoppedGoingRun(t, w.Rig.Handler, w.PersonalWriter)

	verification := ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result against a check.\n:::\n\n" +
		apitest.AfterMergeAndDefaultChecks
	apitest.UploadDocument(t, w.Rig.Handler, owner, "verification.md", verification)
	for _, result := range []struct{ check, commit string }{
		{"k1", apitest.HeadCommit}, {"k4", apitest.BaseMergeCommit}, {"k4", apitest.IntegrationCommit}, {"k5", apitest.MergeCommit},
	} {
		if recorded := RecordResult(t, w.Rig.Handler, issue.Key, apitest.ResultBody(result.check, "pass", result.commit, nil)); recorded.Code != http.StatusCreated {
			t.Fatalf("record %s at %s: status=%d body=%s", result.check, result.commit, recorded.Code, recorded.Body.String())
		}
	}
	if w.ResultIssues == nil {
		w.ResultIssues = map[string]string{}
	}
	w.ResultIssues[repo] = issue.Key
	w.Github.ServeDriveResults(w.ResultIssues)

	w.SeedWrites(t)
	w.Values["answersSince"] = url.QueryEscape(DatabaseNow(t, w.Raw.Pool).UTC().Truncate(time.Second).Add(-time.Hour).Format(time.RFC3339))

	if i == 0 {
		apitest.OpenCIPass(t, w.Raw, uuid.NewString(), time.Minute)
	}
	var nearCopy string
	if err := w.Raw.Pool.QueryRow(context.Background(), `
		select id::text from near_copy_checks where project_key = $1 order by created_at limit 1
	`, project).Scan(&nearCopy); err != nil {
		t.Fatalf("read the near-copy gate's answer to a drive project create: %v", err)
	}
	w.Values["nearCopy"] = nearCopy

	if _, err := w.Raw.Pool.Exec(context.Background(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', $3, now() + make_interval(secs => $2));
		`, windowRepo, apitest.RunLeft(t).Seconds(), []string{checknames.MergeWindowCheck}); err != nil {
		t.Fatalf("record the merge window's read of %s: %v", windowRepo, err)
	}
	if _, err := w.Raw.Pool.Exec(context.Background(), `
		insert into merge_window_queues (repo, read_at, entries) values ($1, now() + make_interval(secs => $2),
			'[{"number": 21, "head": "head-21", "group": "group-21", "position": 1, "state": "AWAITING_CHECKS"},
			  {"number": 22, "head": "head-22", "position": 2, "state": "QUEUED"}, {"number": 23, "head": "head-23", "position": 3, "state": "QUEUED", "against_held": true}]')
		`, windowRepo, apitest.RunLeft(t).Seconds()); err != nil {
		t.Fatalf("record the merge window's read of the queue of %s: %v", windowRepo, err)
	}

	prose := apitest.UploadDocument(t, w.Rig.Handler, owner, "prose.md", "# Prose\n\nProse no other test of this process has shown: "+uuid.NewString()+".\n")
	w.Values["prose"] = prose.Artifact.ID

	w.As(t, alice, http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
}

func (g *DriveGitHub) ServeDriveResults(issues map[string]string) {
	issues = maps.Clone(issues)
	g.answersPulls(func(repo, sha string) string {
		issue, known := issues[repo]
		if !known || sha != apitest.HeadCommit {
			return `[]`
		}
		return fmt.Sprintf(`[{"number":50,"title":%q,"body":"","html_url":"https://github.com/%s/pull/50",
			"state":"closed","merged_at":"2026-11-05T07:15:08Z","merge_commit_sha":%q,
			"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}]`,
			issue+" the work", repo, apitest.BaseMergeCommit, apitest.HeadCommit, repo)
	})
	g.answersCompare(func(base, head string) string {
		if base == "main" && (head == apitest.IntegrationCommit || head == apitest.MergeCommit) {
			return "behind"
		}
		return "diverged"
	})
}

func (w *DriveWorld) SeedWrites(t *testing.T) {
	t.Helper()
	writerActor, _, err := api.ServerBrokerTokenActorForTest(w.Rig.Served, w.Caller.Presenting(t, http.MethodGet, "/api/v1/whoami", w.Writer, nil))
	if err != nil {
		t.Fatalf("resolve the writer's actor: %v", err)
	}
	author, err := json.Marshal(writerActor)
	if err != nil {
		t.Fatalf("encode the writer's actor: %v", err)
	}
	var going string
	if err := w.Raw.Pool.QueryRow(context.Background(), `
		insert into going_requests (author, project, words, created_at, ends_at)
		values ($1::jsonb, '', 'what happened to the pod?', now() - interval '2 minutes', now() - interval '90 seconds')
		returning id::text
	`, author).Scan(&going); err != nil {
		t.Fatalf("write a going run past its deadline: %v", err)
	}
	w.Values["going"] = going
}

func (w *DriveWorld) staleRoster(t *testing.T) {
	t.Helper()
	tag, err := w.Raw.Pool.Exec(context.Background(), `update route_roster set expires_at = now() - interval '1 hour'`)
	if err != nil {
		t.Fatalf("make the route roster stale: %v", err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("made %d route roster rows stale, want the one row", tag.RowsAffected())
	}
}
