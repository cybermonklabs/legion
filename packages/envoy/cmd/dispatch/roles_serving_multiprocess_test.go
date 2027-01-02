//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type roleRoute struct{ Method, Path string }

func roleHTTPRoutes(t *testing.T) []roleRoute {
	t.Helper()
	var routes []roleRoute
	for _, version := range []int{1, 2} {
		var body bytes.Buffer
		if err := app.WriteRouteIndex(&body, version); err != nil {
			t.Fatal(err)
		}
		var index struct{ Routes, Items []roleRoute }
		if err := json.Unmarshal(body.Bytes(), &index); err != nil {
			t.Fatal(err)
		}
		routes = append(routes, slices.Concat(index.Routes, index.Items)...)
	}
	for _, row := range routing.All() {
		if row.Mux != routing.RouterMux || slices.Contains(roleRoutesProbedApart, row.Pattern) {
			continue
		}
		method := row.Method
		if method == "" {
			method = http.MethodGet
		}
		routes = append(routes, roleRoute{method, row.Pattern})
	}
	composition := app.Build(app.Modules(), core.Deps{TestHooks: core.TestHooks{Enabled: true}})
	if len(composition.Faults) != 0 {
		t.Fatalf("compose the routes with the test hooks on: %v", composition.Faults)
	}
	for _, route := range composition.Routes {
		if route.Route.Route.TestHook {
			routes = append(routes, roleRoute{route.Method(), route.Pattern()})
		}
	}
	return routes
}

var roleRoutesProbedApart = []string{"/", "/ws/live", "/ws/doc/{room}", "/auth/logout"}

var roleRoutesAnsweredOnlyWhereTheWorkerRuns = []roleRoute{{http.MethodPut, "/api/v1/issues/_test/task-progress-worker/pause"}}

func roleRouteAnsweredOnlyWhereTheWorkerRuns(route roleRoute) bool {
	return slices.ContainsFunc(roleRoutesAnsweredOnlyWhereTheWorkerRuns, func(waits roleRoute) bool {
		return route.Method == waits.Method && (route.Path == waits.Path || route.Path == core.TestHookV2Pattern(waits.Path))
	})
}

const roleRouteOrigin = "http://127.0.0.1"

func roleRouteRequest(t *testing.T, p *dispatchProcess, method, path, body string, session *http.Cookie) httpAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, p.url(path), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "127.0.0.1"
	request.Header.Set("Origin", roleRouteOrigin)
	request.Header.Set("Content-Type", "application/json")
	if session != nil {
		request.AddCookie(session)
	}
	client := http.Client{Timeout: testwait.Bounded(t, 30*time.Second, time.Second),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = response.Body.Close() }()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: payload}
}

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestEachRoleServesOnlyItsRoutes(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(t, tx, 1, "Role route fixture", "Role route text")
	})
	webDist := t.TempDir()
	const shell = "<!doctype html><title>Role route shell</title>"
	if err := os.WriteFile(filepath.Join(webDist, "index.html"), []byte(shell), 0o600); err != nil {
		t.Fatal(err)
	}
	routes := roleHTTPRoutes(t)
	probe := regexp.MustCompile(`\{[^}]+\}`)
	var session *http.Cookie
	for set := roles.Set(1); set <= roles.All; set++ {
		t.Run(set.String(), func(t *testing.T) {
			p := startTaggedRole(t, database, fmt.Sprintf("role-routes-%d", set), set.String(), dispatchOptions{
				WebDist: webDist,
				Env: map[string]string{
					"DISPATCH_DEV_SIGNIN": "1", "DISPATCH_DEV_SIGNIN_SHARED_KEY": multiprocessSigningKey,
					"DISPATCH_IDENTITY": "cookie", "DISPATCH_INSECURE_COOKIE": "1", "DISPATCH_SERVER_URL": roleRouteOrigin,
				},
				Without: []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
			})
			p.waitHealthy(t)
			id := roleProcessID(t, p)
			hasAPI := set.Has(roles.API)
			if hasAPI {
				session = roleRouteSession(t, p)
			}
			if session == nil {
				t.Fatal("the API role did not mint a session for the remaining role sets")
			}
			wantStatus := http.StatusNotFound
			if hasAPI {
				wantStatus = http.StatusOK
			}
			for path, wantBody := range map[string]string{"/": shell, "/issues/" + issue.Key: shell, "/api/v1/issues/" + issue.Key: issue.Title} {
				answer := roleRouteRequest(t, p, http.MethodGet, path, "", session)
				if answer.status != wantStatus || (hasAPI && !strings.Contains(string(answer.body), wantBody)) {
					t.Errorf("process %s GET %s = %s, want %d (with %q when mounted)", id, path, answer, wantStatus, wantBody)
				}
			}
			var wantedLogs []lineWant
			for _, route := range routes {
				if hasAPI && !set.Has(roles.Worker) && roleRouteAnsweredOnlyWhereTheWorkerRuns(route) {
					continue
				}
				path := probe.ReplaceAllString(route.Path, "00000000-0000-4000-8000-000000000001")
				if path == "/api/github/rest/" {
					path += "user"
				}
				answer := roleRouteRequest(t, p, route.Method, path, "{", session)
				if hasAPI {
					wantedLogs = append(wantedLogs, logLine(accesslog.Message, "method", route.Method, "route", route.Path, "path", accesslog.ClipShown(logform.Path(route.Path, path))))
				} else if answer.status != http.StatusNotFound || string(answer.body) != "404 page not found\n" {
					t.Errorf("process %s %s %s = %s, want the unmounted route's 404", id, route.Method, path, answer)
				}
			}
			roleSocketUpgrade(t, p, "/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", session, hasAPI, false)
			_, docPath, _ := strings.Cut(p.documentURL(issue.Artifact), "/ws/doc/")
			roleSocketUpgrade(t, p, "/ws/doc/"+docPath, session, set.Has(roles.Rooms), hasAPI)
			logout := roleRouteRequest(t, p, http.MethodPost, "/auth/logout", "", session)
			if hasAPI {
				if logout.status != http.StatusOK {
					t.Errorf("POST /auth/logout = %s, want 200", logout)
				}
				wantedLogs = append(wantedLogs, logLine(accesslog.Message, "method", http.MethodPost, "route", "/auth/logout", "path", "/auth/logout"))
				session = roleRouteSession(t, p)
			} else if logout.status != http.StatusNotFound {
				t.Errorf("POST /auth/logout = %s, want 404", logout)
			}
			if hasAPI {
				testwait.Until(t, "access logs for the API route probes", func() ([]lineWant, bool) {
					lines := p.linesMatching(logLine(accesslog.Message))
					var missing []lineWant
					for _, want := range wantedLogs {
						if !slices.ContainsFunc(lines, want.holds) {
							missing = append(missing, want)
						}
					}
					return missing, len(missing) == 0
				})
			}
			stopRepairBoot(t, p)
		})
	}
}

func roleRouteSession(t *testing.T, p *dispatchProcess) *http.Cookie {
	t.Helper()
	answer := roleRouteRequest(t, p, http.MethodGet, "/auth/_dev/signin?login="+url.QueryEscape(dispatchTestLogin), "", nil)
	response := http.Response{Header: answer.header}
	if cookies := response.Cookies(); answer.status == http.StatusFound && len(cookies) == 1 {
		return cookies[0]
	}
	t.Fatalf("dev sign-in answered %s; want 302 and a session cookie", answer)
	return nil
}

func roleSocketUpgrade(t *testing.T, p *dispatchProcess, path string, session *http.Cookie, mounted, apiFallback bool) {
	t.Helper()
	headers := http.Header{"Host": {"127.0.0.1"}, "Origin": {roleRouteOrigin}, "Cookie": {session.Name + "=" + session.Value}}
	socket, response, err := websocket.DefaultDialer.DialContext(testwait.Context(t), "ws"+strings.TrimPrefix(p.url(path), "http"), headers)
	if mounted {
		if err != nil || response.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("upgrade %s: response %v, error %v; want 101", path, response, err)
		}
		_ = socket.Close()
		return
	}
	if socket != nil {
		_ = socket.Close()
	}
	if !errors.Is(err, websocket.ErrBadHandshake) || response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("upgrade %s: response %v, error %v; want 404", path, response, err)
	}
	defer func() { _ = response.Body.Close() }()
	if apiFallback {
		var body struct{ Code, Error string }
		target, _, _ := strings.Cut(path, "?")
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil || body.Code != "NOT_FOUND" || body.Error != "no route for GET "+target {
			t.Errorf("upgrade %s: API fallback answered %+v (%v), want its no-route refusal", path, body, err)
		}
	}
}

//nolint:paralleltest // it holds each poll of A and B to its client's 5 s timeout, a wall-clock bound that the package's parallel tests could break by slowing each connection A or B opens on the shared Postgres.
func TestTheAPIServesWithNoFailedRequestWhileAWorkerDies(t *testing.T) {
	dispatchSlots.reserve(t, 4)
	database := storetest.Open(t)
	_, natsURL := multiprocessNATS(t)
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey}
	a := startTaggedRole(t, database, "split-a", "api,rooms", options)
	b := startTaggedRole(t, database, "split-b", "api,rooms", options)
	c := startTaggedRole(t, database, "split-c", "worker", options)
	cHolder := roleLogFields(t, c, "dispatch outbox: took the publisher hold")["instance"]
	testwait.Eventually(t, "C's live outbox hold", func() bool {
		return workerHoldIs(t, database, outboxPublisherHold, cHolder)
	})
	d := startTaggedRole(t, database, "split-d", "worker", options)
	for _, p := range []*dispatchProcess{a, b, c, d} {
		p.waitHealthy(t)
		roleProcessID(t, p)
	}

	const project = "SPLIT"
	a.createProject(t, project, "Split serving")
	issue, artifact := a.createIssueIn(t, project, "Before the kill", "Before either edit")
	one := a.openEditorAs(t, dispatchTestLogin, artifact, "Before either edit\n")
	two := b.openEditorAs(t, dispatchTestLogin, artifact, "Before either edit\n")
	replaceText(t, one, "Before either edit", "A edited")
	if err := two.WaitForText(markdown, "A edited\n", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	replaceText(t, two, "A edited", "B edited")
	if err := one.WaitForText(markdown, "B edited\n", 10*time.Second); err != nil {
		t.Fatal(err)
	}

	nc := testnats.Connect(t, natsURL)
	t.Cleanup(nc.Close)
	subject := contracts.DispatchIssueSubject(project, project+"-2", "issue.created")
	sub, err := nc.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}

	targets := []string{
		a.url("/api/v1/agents/" + resumeSession.SessionID + "/answers"),
		a.url("/api/v1/issues/" + issue),
		b.url("/api/v1/agents/" + resumeSession.SessionID + "/answers"),
		b.url("/api/v1/issues/" + issue),
	}
	const period, beforeKill, afterKill = 250 * time.Millisecond, 10 * time.Second, 20 * time.Second
	stopPolls := make(chan struct{})
	endPolls := sync.OnceFunc(func() { close(stopPolls) })
	defer endPolls()
	polls := make(chan splitRolePoll, len(targets)*int((beforeKill+afterKill)/period+1))
	started := time.Now()
	go pollSplitRoles(t.Context(), stopPolls, period, targets, polls)
	testwait.Span(t, time.Until(started.Add(beforeKill)), "the length of the sampling before the kill")
	testwait.Eventually(t, "C to hold the outbox's hold at the kill", func() bool {
		return workerHoldIs(t, database, outboxPublisherHold, cHolder)
	})
	killed := c.signal(t, syscall.SIGKILL)
	pollsEnd := time.Now().Add(afterKill)
	c.WaitExit(t, "SIGKILL")
	written, _ := a.createIssueIn(t, project, "After the kill", "")
	if written != project+"-2" {
		t.Fatalf("the post-kill write made %q, want %s-2", written, project)
	}
	requireWorkerOutboxTakeover(t, database, d, cHolder, killed)
	msg, err := sub.NextMsg(testwait.Bounded(t, 10*time.Second, time.Second))
	if err != nil {
		t.Fatalf("read the post-kill issue.created event: %v", err)
	}
	var envelope contracts.Envelope
	var event model.Event
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatalf("decode the outbox envelope: %v", err)
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil || event.Type != "issue.created" || event.IssueKey == nil || *event.IssueKey != written {
		t.Fatalf("event = %+v (%v), want issue.created for %s", event, err, written)
	}
	testwait.Span(t, time.Until(pollsEnd), "the length of the sampling after the kill")
	endPolls()
	attempted, completed := make([]int, len(targets)), make([]int, len(targets))
	type pollTimes struct {
		count   int
		slowest time.Duration
	}
	before, after := make([]pollTimes, len(targets)), make([]pollTimes, len(targets))
	for poll := range polls {
		attempted[poll.target]++
		if poll.err != nil {
			t.Errorf("%s: %v", targets[poll.target], poll.err)
		} else {
			completed[poll.target]++
		}
		side := &after[poll.target]
		if poll.started.Before(killed) {
			side = &before[poll.target]
		}
		side.count++
		side.slowest = max(side.slowest, poll.took)
	}
	for i, target := range targets {
		t.Logf("%s: attempted %d, completed %d; %d polls before the kill, the slowest %v; %d after it, the slowest %v",
			target, attempted[i], completed[i], before[i].count, before[i].slowest.Round(time.Millisecond), after[i].count, after[i].slowest.Round(time.Millisecond))
		if least := int((beforeKill + afterKill) / period); attempted[i] < least || completed[i] != attempted[i] {
			t.Errorf("%s: want at least %d attempts, each completed", target, least)
		}
	}
	if duplicate, _, err := sub.Pending(); err != nil || duplicate != 0 {
		t.Fatalf("the post-kill subscriber has %d additional messages (error %v)", duplicate, err)
	}
}

// A direct post that an `api` process takes while no process holds the outbox is stored with its
// attempt pending and sent by nobody. The `worker` that then takes the outbox sends it, once and
// under the attempt's own key.
func TestADirectPostWaitsForTheWorkerThatHoldsTheOutbox(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	_, natsURL := multiprocessNATS(t)
	listener := startFakeListener(t, resumeSession)
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey, Env: listener.processEnv()}
	serving := startTaggedRole(t, database, "direct-post-api", "api", options)
	serving.waitHealthy(t)

	var post struct {
		ID string `json:"id"`
	}
	answer := serving.call(t, http.MethodPost, "/api/v2/agents/"+resumeSession.SessionID+"/comments",
		`{"body":"Written while no worker runs.","delivery":"steer"}`, http.StatusCreated)
	if err := json.Unmarshal(answer, &post); err != nil || post.ID == "" {
		t.Fatalf("read the direct post's id: %v: %s", err, answer)
	}
	delivery := commentDelivery("the direct post",
		model.CommentMentionIdempotencyKey(post.ID, "session:"+resumeSession.SessionID, "steer", 1))
	states, sends := delivery.attempts(t, database), listener.sendsUnder(delivery.key)
	if !slices.Equal(states, []string{"1:pending"}) || len(sends) != 0 {
		t.Fatalf("with no worker, the direct post reads %v and the listener answered %+v; want attempt 1 pending and no send", states, sends)
	}

	worker := startTaggedRole(t, database, "direct-post-worker", "worker", options)
	worker.waitHealthy(t)
	holder := roleLogFields(t, worker, "dispatch outbox: took the publisher hold")["instance"]
	testwait.Eventually(t, "the worker's live outbox hold", func() bool {
		return workerHoldIs(t, database, outboxPublisherHold, holder)
	})
	requireDeliveredOnce(t, &dispatchPair{database: database, a: serving, b: worker}, listener, relayWait, delivery)
}

type splitRolePoll struct {
	target  int
	err     error
	started time.Time
	took    time.Duration
}

func pollSplitRoles(ctx context.Context, stop <-chan struct{}, period time.Duration, targets []string, results chan<- splitRolePoll) {
	defer close(results)
	client := &http.Client{Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var inFlight sync.WaitGroup
	defer inFlight.Wait()
	tick := time.NewTicker(period)
	defer tick.Stop()
	for {
		for i, target := range targets {
			inFlight.Go(func() {
				started := time.Now()
				err := splitRoleRead(ctx, client, target)
				select {
				case results <- splitRolePoll{i, err, started, time.Since(started)}:
				case <-ctx.Done():
				}
			})
		}
		select {
		case <-stop:
			return
		case <-tick.C:
		}
	}
}

func splitRoleRead(ctx context.Context, client *http.Client, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Dispatch-User", dispatchTestLogin)
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	_, err = io.Copy(io.Discard, res.Body)
	return err
}

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestAKeyedWriteWhoseCommitFailsOnARolesProcessLeavesNoWriteAndNoMark(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	a := startTaggedRole(t, database, "key-commit-a", "api,rooms", dispatchOptions{})
	a.waitHealthy(t)
	roleProcessID(t, a)
	a.createProject(t, "KEYMARK", "Keyed commit")

	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_keyed_issue_commit() returns trigger language plpgsql as $$
		begin
			if not exists (
				select from request_keys where idempotency_key = 'roles-commit' and committed_at is not null
			) then
				raise exception 'keyed issue reached commit before the mark' using errcode = 'RK001';
			end if;
			raise exception 'refused keyed issue at commit after the mark' using errcode = 'RK002';
		end $$;
		create constraint trigger refuse_keyed_issue_commit after insert on issues
			deferrable initially deferred for each row when (new.title = 'Commit with its key')
			execute function refuse_keyed_issue_commit();
	`); err != nil {
		t.Fatalf("install the deferred commit refusal: %v", err)
	}
	post := func() httpAnswer {
		t.Helper()
		return a.requestInBackground(http.MethodPost, "/api/v1/issues",
			`{"project":"KEYMARK","title":"Commit with its key","spec":"The keyed write.","force":true}`,
			asKeyed(dispatchTestLogin, "roles-commit")).await(t, "the keyed issue write on A", a)
	}
	if first := post(); first.status != http.StatusInternalServerError {
		t.Fatalf("A answered %v, want a 500 from the deferred constraint", first)
	}
	a.awaitLoggedLine(t, logLine("dispatch: API handler failed").at("ERROR"))
	if !a.loggedLine(logLineStarting("").at("ERROR").where("SQLSTATE RK002", func(line dispatchlog.Line) bool {
		return slices.Contains(sqlStateFields(line), "RK002")
	})) {
		t.Fatalf("A's 500 is not the trigger's refusal after the key's mark (RK002); RK001 is its refusal before the mark, and no SQLSTATE is another failure:\n%s", a.Output.String())
	}
	requireRows := func(wantIssues, wantKeys, wantMarks int) {
		t.Helper()
		var issues, keys, marks int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from issues where project_key = 'KEYMARK' and title = 'Commit with its key'),
			       count(*), count(committed_at)
			from request_keys where login = $1 and idempotency_key = 'roles-commit'
		`, dispatchTestLogin).Scan(&issues, &keys, &marks); err != nil {
			t.Fatalf("read the issue and its key: %v", err)
		}
		if issues != wantIssues || keys != wantKeys || marks != wantMarks {
			t.Fatalf("store holds %d issues, %d key rows, %d committed marks; want %d, %d, %d",
				issues, keys, marks, wantIssues, wantKeys, wantMarks)
		}
	}
	requireRows(0, 0, 0)
	if _, err := database.Pool.Exec(ctx, `drop trigger refuse_keyed_issue_commit on issues`); err != nil {
		t.Fatalf("drop the deferred commit refusal: %v", err)
	}
	created := post()
	if created.status != http.StatusCreated || created.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("repeat after dropping the trigger answered %v, want a fresh 201", created)
	}
	if replay := post(); replay.status != http.StatusCreated ||
		replay.header.Get(contracts.IdempotencyReplayedHeader) != "?1" || !bytes.Equal(replay.body, created.body) {
		t.Fatalf("repeat after the successful commit answered %v, want the same 201 replayed", replay)
	}
	requireRows(1, 1, 1)
}
