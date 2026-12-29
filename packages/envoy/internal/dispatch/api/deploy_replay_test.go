package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type deployReplayRig struct {
	itemConsumerFixture
	served http.Handler
	github *commitPullsFake
}

type storedDeployState struct{ rows, keys string }

func newDeployReplayRig(t *testing.T) deployReplayRig {
	t.Helper()
	return newDeployReplayRigWithTrace(t, nil)
}

func newDeployReplayRigWithTrace(t *testing.T, tracer pgx.QueryTracer) deployReplayRig {
	t.Helper()
	f := newItemConsumerFixture(t)
	standIn := newReadThroughStandIn(t, itemConsumerRepo, closedDeployRepo, unnamedDeployRepo)
	database := f.database
	if tracer != nil {
		database = storetest.TracedStore(t, database, tracer)
	}
	handler, _, _ := standIn.process(t, database)
	standIn.fake.holdsCommits()
	return deployReplayRig{itemConsumerFixture: f, served: handler, github: standIn.fake}
}

func (rig deployReplayRig) hiddenWork(t *testing.T, what, method string) {
	t.Helper()
	wantStatus(t, what, rig.send(t, method, "/api/v2/projects/ITEMHIDE/access/persons/"+accessFull, nil, accessOwner), http.StatusOK)
}

func (rig deployReplayRig) ship(t *testing.T, deploy int64, number int) {
	t.Helper()
	runID := 900000 + deploy
	seedPipelineRun(t, rig.database.Pool, delivery.DeliveryRun{
		RunID: runID, Kind: delivery.DeliveryRunKindDeploy, PRNumber: new(number),
		StartedAt: rig.at, CompletedAt: new(rig.at.Add(time.Minute)), HeadBranch: new("main"),
	}, nil)
	seedExec(t, rig.database, "attach a hidden delivery run to a deploy",
		`update deploys set source = 'delivery_run', run_id = $1 where id = $2`, runID, deploy)
}

func (rig deployReplayRig) stored(t *testing.T) storedDeployState {
	t.Helper()
	var state storedDeployState
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		jsonb_build_object(
			'deploys', (select coalesce(jsonb_agg(to_jsonb(d) order by d.id), '[]'::jsonb) from deploys d),
			'events', (select count(*) from events where type like 'deploy.%'))::text,
		(select coalesce(jsonb_agg(to_jsonb(k) order by k.login, k.idempotency_key), '[]'::jsonb)::text from request_keys k)
	`).Scan(&state.rows, &state.keys); err != nil {
		t.Fatal(err)
	}
	return state
}

type savedDeployWrite struct {
	key    string
	commit string
	body   map[string]any
	first  *httptest.ResponseRecorder
}

func deployIDIn(t *testing.T, version string, response *httptest.ResponseRecorder) int64 {
	t.Helper()
	if version == "v1" {
		return decodeBody[deployResponse](t, response).Deploy.ID
	}
	return decodeBody[displaymodel.Deploy](t, response).ID
}

func TestADeployReplayAnswersOnlyWhileItsSavedDeployIsVisible(t *testing.T) {
	t.Parallel()
	rig := newDeployReplayRig(t)
	rig.makePrivate(t, "ITEMHIDE")
	for _, served := range []struct {
		version  string
		shipped  int
		hexDigit string
	}{{"v1", 7105, "a"}, {"v2", 7102, "b"}} {
		t.Run(served.version, func(t *testing.T) {
			path := "/api/" + served.version + "/deploys"
			write := func(name, program, last string, status int) savedDeployWrite {
				t.Helper()
				sent := savedDeployWrite{key: served.version + "-" + name, commit: strings.Repeat(served.hexDigit, 39) + last}
				sent.body = deployBody(program+"-"+served.version, sent.commit)
				rig.land(t, itemConsumerRepo, sent.commit)
				sent.first = keyedRequest(t, rig.served, http.MethodPost, path, sent.body, accessFull, sent.key)
				wantStatus(t, "record the "+name+" deploy", sent.first, status)
				if asks := rig.github.commitAsks(sent.commit); asks != 1 {
					t.Fatalf("GitHub was asked for the %s deploy's commit %d times, want 1", name, asks)
				}
				return sent
			}
			repeat := func(what string, sent savedDeployWrite) *httptest.ResponseRecorder {
				t.Helper()
				before := rig.stored(t)
				answer := keyedRequest(t, rig.served, http.MethodPost, path, sent.body, accessFull, sent.key)
				if rig.stored(t) != before {
					t.Errorf("%s: the repeat under %s changed a deploy, its events or a saved key", what, sent.key)
				}
				if asks := rig.github.commitAsks(sent.commit); asks != 1 {
					t.Errorf("%s: the repeat under %s brought GitHub's commit reads to %d, want 1", what, sent.key, asks)
				}
				return answer
			}
			requireSaved := func(what string, writes ...savedDeployWrite) {
				t.Helper()
				for _, sent := range writes {
					keyedReplaySameAnswer(t, sent.first, repeat(what, sent), []string{"write_recipients"})
				}
			}

			rig.hiddenWork(t, "list the full member on the hidden work", http.MethodPut)
			older := write("older", "replayed", "1", http.StatusCreated)
			newest := write("newest", "replayed", "2", http.StatusCreated)
			again := newest
			again.key = served.version + "-again"
			again.first = keyedRequest(t, rig.served, http.MethodPost, path, again.body, accessFull, again.key)
			wantStatus(t, "name the current build again", again.first, http.StatusOK)
			gone := write("gone", "removed", "3", http.StatusCreated)
			newestID := deployIDIn(t, served.version, newest.first)
			if named := deployIDIn(t, served.version, again.first); named != newestID {
				t.Fatalf("the current build again answered deploy %d, want %d", named, newestID)
			}
			rig.ship(t, newestID, served.shipped)
			requireSaved("while every deploy is visible", older, newest, again, gone)

			seedExec(t, rig.database, "remove a recorded deploy", `delete from deploys where id = $1`, deployIDIn(t, served.version, gone.first))
			rig.hiddenWork(t, "take the full member off the hidden work", http.MethodDelete)
			requireSaved("an older deploy that stays visible", older)
			missing := repeat("a deploy that is gone", gone)
			keyedReplayRequireWithheld(t, gone.first, missing)
			for _, sent := range []savedDeployWrite{newest, again} {
				keyedReplayRequireWithheld(t, sent.first, repeat("a deploy that became hidden", sent))
			}
			missing.Header().Set(contracts.IdempotencyKeyHeader, newest.key)
			keyedReplaySameMissingAnswer(t, repeat("a deploy that became hidden", newest), missing)

			rig.hiddenWork(t, "list the full member on the hidden work again", http.MethodPut)
			requireSaved("once the deploy is visible again", older, newest, again)
		})
	}
}

type freshDeployWrite struct {
	what     string
	body     map[string]any
	status   int
	names    string
	withheld bool
	public   *httptest.ResponseRecorder
}

type freshDeployCase struct {
	version  string
	digit    string
	current  int
	newest   int
	commit   string
	secrets  []string
	attempts []freshDeployWrite
}

func TestAFreshDeployWriteNamesNoFieldOfAHiddenDeploy(t *testing.T) {
	t.Parallel()
	statements := &listReadStatements{}
	rig := newDeployReplayRigWithTrace(t, statements)
	rig.project(t, "ITEMOTHER")
	send := func(t *testing.T, version string, body map[string]any, key string) (answer *httptest.ResponseRecorder, admissions int) {
		t.Helper()
		request := newDispatchRequest(t, http.MethodPost, "/api/"+version+"/deploys", body, accessFull)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
		answer = httptest.NewRecorder()
		rig.served.ServeHTTP(answer, request)
		sent := statements.take()
		if len(sent) == 0 {
			t.Fatal("the deploy post sent no statement the request trace saw")
		}
		for _, statement := range sent {
			if strings.Contains(statement.sql, "left join delivery_runs item on d.source = 'delivery_run'") {
				admissions++
			}
		}
		return answer, admissions
	}
	sameAnswer := func(t *testing.T, what string, got, want *httptest.ResponseRecorder) {
		t.Helper()
		recipients := []string{"write_recipients"}
		if got.Code != want.Code || !jsonEqual(t, withoutMembers(t, got.Body.Bytes(), recipients), string(withoutMembers(t, want.Body.Bytes(), recipients))) {
			t.Errorf("%s: %d %s, want %d %s", what, got.Code, got.Body, want.Code, want.Body)
		}
	}
	at := func(body map[string]any, deployedAt time.Time) map[string]any {
		body["deployed_at"] = deployedAt
		return body
	}
	cases := []freshDeployCase{{version: "v1", digit: "a", current: 7105, newest: 7103}, {version: "v2", digit: "b", current: 7103, newest: 7105}}
	for index := range cases {
		served := &cases[index]
		commit := func(last string) string { return strings.Repeat(served.digit, 39) + last }
		record := func(body map[string]any) int64 {
			t.Helper()
			response := dispatchRequest(t, rig.served, http.MethodPost, "/api/"+served.version+"/deploys", body, accessOwner)
			return deployIDIn(t, served.version, wantStatus(t, "record a deploy to hide", response, http.StatusCreated))
		}
		fresh, split, plain := "fresh-"+served.version, "split-"+served.version, "plain-"+served.version
		served.commit = commit("1")
		other, unknown := commit("2"), commit("f")
		rig.github.goneAt(unknown)
		rig.land(t, itemConsumerRepo, served.commit, commit("3"), commit("4"), commit("5"))

		body := at(generationBody(fresh, served.commit, 5, "hidden-config-"+served.version), rig.at)
		body["url"] = "https://ci.example/hidden-" + served.version
		body["image_digest"] = "sha256:" + strings.Repeat(served.digit, 64)
		rig.ship(t, record(body), served.current)
		rig.ship(t, record(at(generationBody(split, commit("3"), 7, ""), rig.at)), served.newest)
		record(at(deployBody(split, commit("4")), rig.at.Add(time.Hour)))
		record(at(deployBody(plain, commit("5")), rig.at))

		served.secrets = []string{served.commit, commit("3"), "hidden-config", "ci.example", "sha256:", accessOwner, rig.at.Format(time.DateOnly)}
		served.attempts = []freshDeployWrite{
			{what: "the current commit", body: deployBody(fresh, served.commit), status: http.StatusOK, names: served.commit, withheld: true},
			{what: "the stored generation at its commit", body: generationBody(fresh, served.commit, 5, ""), status: http.StatusOK, names: served.commit, withheld: true},
			{what: "the stored generation at another commit", body: generationBody(fresh, other, 5, ""), status: http.StatusOK, names: served.commit, withheld: true},
			{what: "a generation below the newest", body: generationBody(fresh, other, 4, ""), status: http.StatusConflict, names: "the newest generation of the program is 5", withheld: true},
			{what: "a deploy before the current one", body: at(deployBody(fresh, other), rig.at.Add(-time.Hour)), status: http.StatusConflict, names: "the current deploy is " + served.commit, withheld: true},
			{what: "a new generation before the current one", body: at(generationBody(fresh, other, 6, ""), rig.at.Add(-time.Hour)), status: http.StatusConflict, names: "the current deploy is " + served.commit, withheld: true},
			{what: "a repeat of a visible deploy on an affected program", body: deployBody(split, commit("4")), status: http.StatusOK, names: commit("4"), withheld: true},
			{what: "a generation below a hidden newest one, under a visible current deploy", body: generationBody(split, other, 6, ""), status: http.StatusConflict, names: "the newest generation of the program is 7", withheld: true},
			{what: "a new generation before a visible current deploy, over a hidden newest one", body: at(generationBody(split, other, 8, ""), rig.at), status: http.StatusConflict, names: "the current deploy is " + commit("4"), withheld: true},
			{what: "an unknown commit on an affected program", body: deployBody(fresh, unknown), status: http.StatusBadRequest, names: "DEPLOY_COMMIT_UNKNOWN", withheld: true},
			{what: "an unknown commit at the stored generation", body: generationBody(fresh, unknown, 5, ""), status: http.StatusBadRequest, names: "DEPLOY_COMMIT_UNKNOWN", withheld: true},
			{what: "a repeat on an unaffected program", body: deployBody(plain, commit("5")), status: http.StatusOK, names: commit("5")},
		}
		for index := range served.attempts {
			attempt := &served.attempts[index]
			before := rig.stored(t)
			answer, admissions := send(t, served.version, attempt.body, "")
			if answer.Code != attempt.status || !strings.Contains(answer.Body.String(), attempt.names) {
				t.Fatalf("%s: %s while every project is public: %d %s, want %d naming %q", served.version, attempt.what, answer.Code, answer.Body, attempt.status, attempt.names)
			}
			if admissions != 0 {
				t.Errorf("%s: %s while every project is public read item admission %d times, want none", served.version, attempt.what, admissions)
			}
			if rig.stored(t) != before {
				t.Errorf("%s: %s while every project is public wrote a deploy, an event or a key", served.version, attempt.what)
			}
			attempt.public = answer
		}
	}

	rig.makePrivate(t, "ITEMHIDE")
	rig.makePrivate(t, "ITEMOTHER")
	requireVisible := func(t *testing.T, what string, served freshDeployCase) {
		t.Helper()
		asks := rig.github.commitAsks(served.commit)
		for _, attempt := range served.attempts {
			answer, admissions := send(t, served.version, attempt.body, "")
			sameAnswer(t, attempt.what+" "+what, answer, attempt.public)
			if attempt.withheld && admissions == 0 {
				t.Errorf("%s %s read no item admission beside a private project", attempt.what, what)
			}
		}
		if got := rig.github.commitAsks(served.commit); got != asks {
			t.Errorf("repeats of the visible stored commit %s asked GitHub for it %d times, want none", what, got-asks)
		}
	}
	for _, served := range cases {
		t.Run(served.version, func(t *testing.T) {
			commit := func(last string) string { return strings.Repeat(served.digit, 39) + last }
			fresh := "fresh-" + served.version
			rig.hiddenWork(t, "list the full member on the hidden work", http.MethodPut)
			requireVisible(t, "while the hidden work is visible", served)

			rig.hiddenWork(t, "take the full member off the hidden work", http.MethodDelete)
			neutral := ""
			probes := append(slices.Clone(served.attempts),
				freshDeployWrite{what: "a newer time on an affected program", body: at(deployBody(fresh, commit("6")), rig.at.Add(2*time.Hour)), withheld: true},
				freshDeployWrite{what: "a newer generation on an affected program", body: at(generationBody(fresh, commit("7"), 9, ""), rig.at.Add(3*time.Hour)), withheld: true},
			)
			asksBefore := rig.github.commitAsks(served.commit) + rig.github.commitAsks(commit("6")) + rig.github.commitAsks(commit("7"))
			for index, attempt := range probes {
				for _, key := range []string{"", fmt.Sprintf("fresh-%s-%d", served.version, index)} {
					what := fmt.Sprintf("%s under the key %q", attempt.what, key)
					before := rig.stored(t)
					answer, _ := send(t, served.version, attempt.body, key)
					if rig.stored(t).rows != before.rows {
						t.Errorf("%s wrote a deploy or an event beside a hidden deploy", what)
					}
					if !attempt.withheld {
						sameAnswer(t, what+" beside a hidden deploy", answer, attempt.public)
						continue
					}
					if code, text := refusalOf(t, answer); answer.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
						t.Errorf("%s: %d %s, want 409 DEPLOY_NOT_NEWEST %q", what, answer.Code, answer.Body, hiddenDeployStands)
					}
					if neutral == "" {
						neutral = answer.Body.String()
					}
					if answer.Body.String() != neutral {
						t.Errorf("%s answers %s, which tells its hidden deploy from another's %s", what, answer.Body, neutral)
					}
					for _, secret := range served.secrets {
						if strings.Contains(answer.Body.String()+fmt.Sprint(answer.Header()), secret) {
							t.Errorf("%s discloses %q of a hidden deploy: %v %s", what, secret, answer.Header(), answer.Body)
						}
					}
				}
			}
			if got := rig.github.commitAsks(served.commit) + rig.github.commitAsks(commit("6")) + rig.github.commitAsks(commit("7")); got != asksBefore {
				t.Errorf("affected-program refusals asked GitHub %d times, want none", got-asksBefore)
			}

			rig.hiddenWork(t, "list the full member on the hidden work again", http.MethodPut)
			requireVisible(t, "once the hidden work is visible again", served)
		})
	}

}

func TestConfiguredDeployRecorderBypassesAffectedProgramRestriction(t *testing.T) {
	t.Parallel()
	type form struct {
		name, program string
		deploysOnly   bool
	}
	for _, form := range []form{{"a deploy token and its program", "recorded", true}, {"a job's token and every program", everyDeployProgram, false}} {
		for _, version := range deployVersions {
			t.Run(form.name+"/"+version, func(t *testing.T) {
				policy := deploysTokenService + "=" + deploysTokenSession + "=" + itemConsumerRepo + "=" + form.program
				rig := newBrokerTokenRigOn(t, testServerOptions{
					deployRecorderRows: mustDeployRecorderRows(t, policy),
				})
				caller := newBrokerCaller(t)
				const token = "deploy-recorder-affected-token"
				recorder := deploysOnlyToken(caller.jkt)
				if !form.deploysOnly {
					recorder.ProjectScope, recorder.Scope = ciphertoken.ProjectScopePublic, ""
				}
				rig.broker.Says(token, recorder)
				const otherToken = "another-workflow-token"
				other := recorder
				other.ProjectScope, other.Scope = ciphertoken.ProjectScopePublic, ""
				other.Service, other.Session = "example-org/example-repo/.github/workflows/other.yaml@refs/heads/main", "another-workflow"
				rig.broker.Says(otherToken, other)
				path := "/api/" + version + "/deploys"
				seedMember(t, rig.database, rig.deps, accessOwner, "full", "")
				seedMember(t, rig.database, rig.deps, accessFull, "full", "")
				wantStatus(t, "create public project", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
					map[string]any{"key": "RECPUB", "name": "Recorder public", "default_assignee": accessOwner}, accessOwner), http.StatusCreated)
				seedExec(t, rig.database, "open the repository for the public project",
					`update projects set default_repo = $1 where key = 'RECPUB'`, itemConsumerRepo)
				wantStatus(t, "create private project", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
					map[string]any{"key": "RECPRIV", "name": "Recorder private", "default_assignee": accessOwner}, accessOwner), http.StatusCreated)
				issue := decodeBody[struct{ Key string }](t, wantStatus(t, "create private issue", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": "RECPRIV", "title": "Private shipped issue"}, accessOwner), http.StatusCreated)).Key
				baseAt := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
				hiddenCommit := strings.Repeat("c", 39) + "1"
				hiddenResp := wantStatus(t, "record deploy to hide", dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{
					"repo": itemConsumerRepo, "program": "recorded", "commit": hiddenCommit, "deployed_at": baseAt, "generation": 5,
				}, accessOwner), http.StatusCreated)
				hiddenID := deployIDIn(t, version, hiddenResp)
				seedExec(t, rig.database, "seed hidden PR", `
				insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
				values ($1, 8801, 'Hidden PR', 'https://github.com/' || $1 || '/pull/8801', 'alice', $2)
			`, itemConsumerRepo, issue)
				runID := 910000 + hiddenID
				seedPipelineRun(t, rig.database.Pool, delivery.DeliveryRun{
					RunID: runID, Kind: delivery.DeliveryRunKindDeploy, PRNumber: new(8801),
					StartedAt: baseAt, CompletedAt: new(baseAt.Add(time.Minute)), HeadBranch: new("main"),
				}, nil)
				seedExec(t, rig.database, "attach hidden run to deploy",
					`update deploys set source = 'delivery_run', run_id = $1 where id = $2`, runID, hiddenID)
				fixture := accessFixture{handler: rig.handler, database: rig.database, deps: rig.deps}
				fixture.makePrivate(t, "RECPRIV")

				outsider := dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{
					"repo": itemConsumerRepo, "program": "recorded", "commit": strings.Repeat("c", 39) + "2", "deployed_at": baseAt.Add(time.Hour), "generation": 6,
				}, accessFull)
				if code, text := refusalOf(t, outsider); outsider.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
					t.Fatalf("outsider on affected program: %d %s, want neutral 409", outsider.Code, outsider.Body)
				}

				refused := rig.serve(caller.presenting(t, http.MethodPost, path, otherToken, map[string]any{
					"repo": itemConsumerRepo, "program": "recorded", "commit": strings.Repeat("c", 39) + "2", "deployed_at": baseAt.Add(time.Hour), "generation": 6,
				}))
				if code, text := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
					t.Fatalf("another workflow on affected program: %d %s, want neutral 409", refused.Code, refused.Body)
				}

				older := rig.serve(caller.presenting(t, http.MethodPost, path, token, map[string]any{
					"repo": itemConsumerRepo, "program": "recorded", "commit": strings.Repeat("c", 39) + "3", "deployed_at": baseAt.Add(time.Hour), "generation": 4,
				}))
				if older.Code != http.StatusConflict || !strings.Contains(older.Body.String(), "the newest generation of the program is 5") {
					t.Fatalf("recorder older generation = %d %s, want main's generation refusal", older.Code, older.Body)
				}

				repeat := rig.serve(caller.presenting(t, http.MethodPost, path, token, map[string]any{
					"repo": itemConsumerRepo, "program": "recorded", "commit": hiddenCommit, "deployed_at": baseAt, "generation": 5,
				}))
				if repeat.Code != http.StatusOK || !strings.Contains(repeat.Body.String(), hiddenCommit) {
					t.Fatalf("recorder repeat = %d %s, want 200 naming %s", repeat.Code, repeat.Body, hiddenCommit)
				}

				nextCommit := strings.Repeat("c", 39) + "4"
				nextBody := map[string]any{
					"repo": itemConsumerRepo, "program": "recorded", "commit": nextCommit, "deployed_at": baseAt.Add(2 * time.Hour), "generation": 6,
				}
				sendKeyed := func() *httptest.ResponseRecorder {
					req := caller.presenting(t, http.MethodPost, path, token, nextBody)
					req.Header.Set(contracts.IdempotencyKeyHeader, "recorder-affected-key-"+version)
					return rig.serve(req)
				}
				created := wantStatus(t, "recorder records newer deploy", sendKeyed(), http.StatusCreated)
				replayedAns := wantStatus(t, "recorder replays its own keyed deploy", sendKeyed(), http.StatusCreated)
				if !replayed(replayedAns) || !strings.Contains(replayedAns.Body.String(), nextCommit) || replayedAns.Body.String() != created.Body.String() {
					t.Fatalf("recorder keyed replay = %d replayed=%t %s, want replay of %s", replayedAns.Code, replayed(replayedAns), replayedAns.Body, created.Body)
				}
			})
		}
	}
}

func TestDeployWriteRechecksHiddenDeploysAfterItsProgramLockWait(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			rig := newDeployReplayRig(t)
			rig.makePrivate(t, "ITEMHIDE")
			ctx := t.Context()
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			const program = "waiting"
			const programLock = `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`
			if _, err := holder.Exec(ctx, programLock, itemConsumerRepo, program); err != nil {
				t.Fatal(err)
			}
			body := generationBody(program, strings.Repeat("d", 40), 10, "")
			body["deployed_at"] = rig.at.Add(time.Hour)
			request := newDispatchRequest(t, http.MethodPost, "/api/"+version+"/deploys", body, accessFull)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				rig.served.ServeHTTP(response, request)
				answered <- response
			}()
			storetest.WaitForStatementBehind(t, rig.database, holder, programLock)
			const runID int64 = 990001
			seedPipelineRun(t, rig.database.Pool, delivery.DeliveryRun{
				RunID: runID, Kind: delivery.DeliveryRunKindDeploy, PRNumber: new(7105),
				StartedAt: rig.at, CompletedAt: new(rig.at.Add(time.Minute)), HeadBranch: new("main"),
			}, nil)
			if _, err := holder.Exec(ctx, `insert into deploys
				(repo, program, commit_sha, deployed_at, source, run_id, recorded_by, generation)
				values ($1, $2, $3, $4, 'delivery_run', $5, '{"kind":"user","id":"owner@example.com"}', 5)`,
				itemConsumerRepo, program, strings.Repeat("c", 40), rig.at, runID); err != nil {
				t.Fatal(err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "the deploy post after its program lock wait", answered)
			if code, text := refusalOf(t, response); response.Code != http.StatusConflict ||
				code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
				t.Fatalf("post after a hidden deploy committed: %d %s, want neutral 409", response.Code, response.Body)
			}
			var rows, events int
			if err := rig.database.Pool.QueryRow(ctx, `select
				(select count(*) from deploys where repo = $1 and program = $2),
				(select count(*) from events where type = 'deploy.written' and payload->>'program' = $2)`,
				itemConsumerRepo, program).Scan(&rows, &events); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || events != 0 {
				t.Fatalf("refused post left %d deploys and %d events, want only its predecessor and no event", rows, events)
			}
		})
	}
}

// ITEMHIDE's issue names closedDeployRepo where a test says so. No project names unnamedDeployRepo.
const (
	closedDeployRepo  = "acme/closed"
	unnamedDeployRepo = "acme/unnamed"
)

func restrictDeploysToOpenRepositories(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "restrict deploys to open repositories for the request role", `
		alter table public.deploys enable row level security;
		do $$
		begin
			if not exists (
				select 1 from pg_policies
				where schemaname = 'public' and tablename = 'deploys' and policyname = 'dispatch_row_security'
			) then
				create policy dispatch_row_security on public.deploys to dispatch_app
					using (public.dispatch_viewer_open() and not (lower(repo) = any(public.dispatch_viewer_closed_repositories())))
					with check (public.dispatch_viewer_open() and not (lower(repo) = any(public.dispatch_viewer_closed_repositories())));
				create policy dispatch_other_roles on public.deploys
					using (not public.dispatch_request_role())
					with check (not public.dispatch_request_role());
			end if;
		end
		$$;
	`)
}

func TestDeployPostRefusesClosedRepositoryBeforeReadingDeploysOrGitHub(t *testing.T) {
	t.Parallel()
	statements := &listReadStatements{}
	rig := newDeployReplayRigWithTrace(t, statements)
	seedExec(t, rig.database, "name the closed repository on the hidden issue",
		`update issues set repo = $1 where key = $2`, closedDeployRepo, rig.hidden)
	rig.makePrivate(t, "ITEMHIDE")

	send := func(t *testing.T, version string, body map[string]any, login, key string) (*httptest.ResponseRecorder, []listReadStatement) {
		t.Helper()
		request := newDispatchRequest(t, http.MethodPost, "/api/"+version+"/deploys", body, login)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
		answer := httptest.NewRecorder()
		rig.served.ServeHTTP(answer, request)
		return answer, statements.take()
	}

	for index, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			digit := string(rune('a' + index))
			commit := func(last string) string { return strings.Repeat(digit, 39) + last }
			existing := "existing-" + version
			unused := "unused-" + version
			existingCommit := commit("1")
			unknownCommit := commit("f")
			rig.github.goneAt(unknownCommit)
			seedBody := map[string]any{"repo": closedDeployRepo, "program": existing, "commit": existingCommit, "deployed_at": rig.at}
			seeded, _ := send(t, version, seedBody, accessOwner, "")
			wantStatus(t, "owner records a deploy in the closed repository", seeded, http.StatusCreated)
			if asks := rig.github.commitAsks(existingCommit); asks != 1 {
				t.Fatalf("owner control asked GitHub %d times for %s, want 1", asks, existingCommit)
			}

			probes := []struct {
				what string
				body map[string]any
				sha  string
			}{
				{"existing program repeat", map[string]any{"repo": closedDeployRepo, "program": existing, "commit": existingCommit}, existingCommit},
				{"existing program newer deploy", map[string]any{"repo": closedDeployRepo, "program": existing, "commit": commit("2"), "deployed_at": rig.at.Add(time.Hour)}, commit("2")},
				{"unused program name", map[string]any{"repo": closedDeployRepo, "program": unused, "commit": commit("3")}, commit("3")},
				{"unused program mixed case with git suffix and absent commit", map[string]any{"repo": "ACME/Closed.git", "program": unused, "commit": unknownCommit}, unknownCommit},
			}
			neutral := ""
			for _, probe := range probes {
				for _, key := range []string{"", "closed-" + version + "-" + strings.ReplaceAll(probe.what, " ", "-")} {
					before := rig.stored(t)
					asksBefore := rig.github.commitAsks(probe.sha)
					answer, sent := send(t, version, probe.body, accessFull, key)
					if code, text := refusalOf(t, answer); answer.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
						t.Fatalf("%s (key=%q): %d %s, want 409 DEPLOY_NOT_NEWEST %q", probe.what, key, answer.Code, answer.Body, hiddenDeployStands)
					}
					if neutral == "" {
						neutral = answer.Body.String()
					} else if answer.Body.String() != neutral {
						t.Errorf("%s (key=%q) answered %s, differs from %s", probe.what, key, answer.Body, neutral)
					}
					if key == "" {
						if rig.stored(t) != before {
							t.Errorf("%s wrote a deploy, event or request key", probe.what)
						}
					} else if rig.stored(t).rows != before.rows {
						t.Errorf("%s (key=%q) wrote a deploy or event", probe.what, key)
					}
					if got := rig.github.commitAsks(probe.sha); got != asksBefore {
						t.Errorf("%s (key=%q) asked GitHub %d times, want none", probe.what, key, got-asksBefore)
					}
					sawClosedCheck := false
					for _, stmt := range sent {
						if strings.Contains(stmt.sql, "dispatch_viewer_closed_repositories()") {
							sawClosedCheck = true
						}
						if strings.Contains(stmt.sql, "from deploys") || strings.Contains(stmt.sql, "into deploys") {
							t.Errorf("%s (key=%q) touched deploys before closed-repository refusal: %s", probe.what, key, stmt.sql)
						}
					}
					if !sawClosedCheck {
						t.Errorf("%s (key=%q) ran no closed-repository check in traced SQL", probe.what, key)
					}
				}
			}

			openCommit := commit("4")
			rig.land(t, itemConsumerRepo, openCommit)
			openResp, _ := send(t, version, deployBody("open-"+version, openCommit), accessFull, "")
			wantStatus(t, "open repository still records", openResp, http.StatusCreated)
			if asks := rig.github.commitAsks(openCommit); asks != 1 {
				t.Errorf("open repository asked GitHub %d times, want 1", asks)
			}
		})
	}

	rig.hiddenWork(t, "grant access to the closed repository's project", http.MethodPut)
	for index, version := range deployVersions {
		digit := string(rune('c' + index))
		opened, _ := send(t, version, map[string]any{
			"repo": closedDeployRepo, "program": "opened-" + version, "commit": strings.Repeat(digit, 40),
		}, accessFull, "")
		wantStatus(t, "opened repository records on "+version, opened, http.StatusCreated)
	}
}

func TestDeployWriteRechecksClosedRepositoryAfterProgramLockWait(t *testing.T) {
	t.Parallel()
	const programLock = `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`
	for _, version := range deployVersions {
		for _, how := range []string{"private-project-names-repo", "sole-project-turns-private"} {
			t.Run(version+"/"+how, func(t *testing.T) {
				rig := newDeployReplayRig(t)
				if how == "private-project-names-repo" {
					rig.makePrivate(t, "ITEMHIDE")
				} else {
					seedExec(t, rig.database, "name the repository on the project that will turn private",
						`update issues set repo = $1 where key = $2`, closedDeployRepo, rig.hidden)
					// The holder and the waiting post must begin after the switch: no project can be made private while an
					// older transaction is open.
					storetest.TurnRowSecurityOn(t, rig.database)
				}
				ctx := t.Context()
				holder, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(ctx)
				const program = "closing"
				if _, err := holder.Exec(ctx, programLock, closedDeployRepo, program); err != nil {
					t.Fatal(err)
				}
				body := map[string]any{
					"repo": closedDeployRepo, "program": program, "commit": strings.Repeat("e", 40),
					"deployed_at": rig.at.Add(time.Hour),
				}
				request := newDispatchRequest(t, http.MethodPost, "/api/"+version+"/deploys", body, accessFull)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					response := httptest.NewRecorder()
					rig.served.ServeHTTP(response, request)
					answered <- response
				}()
				storetest.WaitForStatementBehind(t, rig.database, holder, programLock)
				if how == "private-project-names-repo" {
					if _, err := holder.Exec(ctx, `update issues set repo = $1 where key = $2`, closedDeployRepo, rig.hidden); err != nil {
						t.Fatal(err)
					}
				} else {
					rig.makePrivate(t, "ITEMHIDE")
				}
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				response := testwait.Receive(t, "the deploy post after the repository closed during its lock wait", answered)
				if code, text := refusalOf(t, response); response.Code != http.StatusConflict ||
					code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
					t.Fatalf("post after repository closed: %d %s, want neutral 409", response.Code, response.Body)
				}
				var rows, written int
				if err := rig.database.Pool.QueryRow(ctx, `select
					(select count(*) from deploys where repo = $1 and program = $2),
					(select count(*) from events where type = 'deploy.written' and payload->>'repo' = $1)`,
					closedDeployRepo, program).Scan(&rows, &written); err != nil {
					t.Fatal(err)
				}
				if rows != 0 || written != 0 {
					t.Fatalf("refused post left %d deploys and %d events, want none", rows, written)
				}
			})
		}
	}
}

func TestConfiguredDeployRecorderRecordsInClosedRepository(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			policy := deploysTokenService + "=" + deploysTokenSession + "=" + closedDeployRepo + "=recorded"
			rig := newBrokerTokenRigOn(t, testServerOptions{
				deployRecorderRows: mustDeployRecorderRows(t, policy),
			})
			restrictDeploysToOpenRepositories(t, rig.database)

			caller := newBrokerCaller(t)
			const deploysToken = "closed-repo-deploys-token"
			const publicJobToken = "closed-repo-public-job-token"
			rig.broker.Says(deploysToken, deploysOnlyToken(caller.jkt))
			publicJob := deploysOnlyToken(caller.jkt)
			publicJob.ProjectScope, publicJob.Scope = ciphertoken.ProjectScopePublic, ""
			rig.broker.Says(publicJobToken, publicJob)

			path := "/api/" + version + "/deploys"
			seedMember(t, rig.database, rig.deps, accessOwner, "full", "")
			seedMember(t, rig.database, rig.deps, accessFull, "full", "")
			wantStatus(t, "create private project", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
				map[string]any{"key": "RECPRIV", "name": "Recorder private", "default_assignee": accessOwner}, accessOwner), http.StatusCreated)
			wantStatus(t, "create second private project", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
				map[string]any{"key": "RECOTHER", "name": "Recorder other private", "default_assignee": accessOwner}, accessOwner), http.StatusCreated)
			const otherClosedRepo = "acme/closed-other"
			seedExec(t, rig.database, "assign closed repository to RECPRIV",
				`update projects set default_repo = $1 where key = 'RECPRIV'`, closedDeployRepo)
			seedExec(t, rig.database, "assign second closed repository to RECOTHER",
				`update projects set default_repo = $1 where key = 'RECOTHER'`, otherClosedRepo)
			fixture := accessFixture{handler: rig.handler, database: rig.database, deps: rig.deps}
			fixture.makePrivate(t, "RECPRIV")
			fixture.makePrivate(t, "RECOTHER")

			baseAt := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
			controlDeploy := displaymodel.Deploy{
				Repo: closedDeployRepo, Program: "recorded", Commit: strings.Repeat("a", 40),
				DeployedAt: baseAt, Source: "route", RecordedBy: model.Actor{Kind: "session", ID: deploysTokenSession},
			}
			requests := storetest.Request(t, rig.database)
			controlCtx := store.WithViewer(t.Context(), store.Viewer{Open: true})
			controlCtx = store.WithOwnerRules(controlCtx, "POST "+path+" without recorder rule", []store.OwnerRule{store.OwnerReadsRepositoryReferences})
			if _, _, err := delivery.RecordDeploy(controlCtx, requests.Pool, events.NewBroker(), controlDeploy); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Fatalf("RecordDeploy without owner rule under restrictive deploys policy = %v, want SQLSTATE 42501", err)
			}
			if _, _, err := delivery.RecordConfiguredDeploy(controlCtx, requests.Pool, events.NewBroker(), controlDeploy); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
				t.Fatalf("RecordConfiguredDeploy without route declaration = %v, want ErrOwnerRuleNotDeclared", err)
			}

			firstCommit := strings.Repeat("c", 39) + "1"
			firstBody := map[string]any{
				"repo": closedDeployRepo, "program": "recorded", "commit": firstCommit,
				"deployed_at": baseAt, "generation": 5,
			}
			sendKeyed := func() *httptest.ResponseRecorder {
				req := caller.presenting(t, http.MethodPost, path, deploysToken, firstBody)
				req.Header.Set(contracts.IdempotencyKeyHeader, "recorder-closed-"+version)
				return rig.serve(req)
			}
			created := wantStatus(t, "recorder writes in closed repository", sendKeyed(), http.StatusCreated)
			createdID := deployIDIn(t, version, created)
			replayedAns := wantStatus(t, "recorder replays its keyed write in closed repository", sendKeyed(), http.StatusCreated)
			if !replayed(replayedAns) || replayedAns.Body.String() != created.Body.String() {
				t.Fatalf("recorder keyed replay = %d replayed=%t %s, want replay of %s",
					replayedAns.Code, replayed(replayedAns), replayedAns.Body, created.Body)
			}

			var eventCount int
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select count(*) from events
				where project_key = 'RECPRIV' and type = 'deploy.written'
					and payload->>'repo' = $1 and payload->>'program' = 'recorded' and (payload->>'id')::bigint = $2`,
				closedDeployRepo, createdID).Scan(&eventCount); err != nil || eventCount != 1 {
				t.Fatalf("private project RECPRIV got %d deploy.written events (%v), want 1", eventCount, err)
			}

			repeat := rig.serve(caller.presenting(t, http.MethodPost, path, deploysToken, firstBody))
			if repeat.Code != http.StatusOK || !strings.Contains(repeat.Body.String(), firstCommit) {
				t.Fatalf("recorder repeat in closed repository = %d %s, want 200 naming %s", repeat.Code, repeat.Body, firstCommit)
			}
			older := rig.serve(caller.presenting(t, http.MethodPost, path, deploysToken, map[string]any{
				"repo": closedDeployRepo, "program": "recorded", "commit": strings.Repeat("c", 39) + "2",
				"deployed_at": baseAt.Add(time.Hour), "generation": 4,
			}))
			if older.Code != http.StatusConflict || !strings.Contains(older.Body.String(), "the newest generation of the program is 5") {
				t.Fatalf("recorder older generation = %d %s, want generation 5 refusal", older.Code, older.Body)
			}

			for _, scope := range []struct{ what, repo, program string }{
				{"other program in configured closed repository", closedDeployRepo, "unconfigured"},
				{"same program in other closed repository", otherClosedRepo, "recorded"},
			} {
				body := map[string]any{"repo": scope.repo, "program": scope.program, "commit": strings.Repeat("d", 40)}
				deploysRefused := rig.serve(caller.presenting(t, http.MethodPost, path, deploysToken, body))
				if deploysRefused.Code != http.StatusForbidden || gateRefusalOf(deploysRefused).Code != apicode.DeploysOnlyToken.Name() {
					t.Errorf("deploys token on %s = %d %s, want 403 DEPLOYS_ONLY_TOKEN", scope.what, deploysRefused.Code, deploysRefused.Body)
				}
				jobRefused := rig.serve(caller.presenting(t, http.MethodPost, path, publicJobToken, body))
				if code, text := refusalOf(t, jobRefused); jobRefused.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
					t.Errorf("same workflow/session job token on %s = %d %s, want neutral 409", scope.what, jobRefused.Code, jobRefused.Body)
				}
			}
			secondCommit := strings.Repeat("c", 39) + "3"
			wantStatus(t, "configured workflow/session job token records configured row",
				rig.serve(caller.presenting(t, http.MethodPost, path, publicJobToken, map[string]any{
					"repo": closedDeployRepo, "program": "recorded", "commit": secondCommit,
					"deployed_at": baseAt.Add(time.Hour), "generation": 6,
				})), http.StatusCreated)

			outsider := dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{
				"repo": closedDeployRepo, "program": "recorded", "commit": strings.Repeat("c", 39) + "4",
				"deployed_at": baseAt.Add(2 * time.Hour), "generation": 7,
			}, accessFull)
			if code, text := refusalOf(t, outsider); outsider.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
				t.Fatalf("outsider on closed repository = %d %s, want neutral 409", outsider.Code, outsider.Body)
			}

			var extraRows, otherEvents int
			if err := rig.database.Pool.QueryRow(t.Context(), `select
				(select count(*) from deploys where (repo, program) <> ($1, 'recorded')),
				(select count(*) from events where project_key = 'RECOTHER' and type = 'deploy.written')`,
				closedDeployRepo).Scan(&extraRows, &otherEvents); err != nil {
				t.Fatal(err)
			}
			if extraRows != 0 || otherEvents != 0 {
				t.Fatalf("out-of-scope posts left %d deploys and %d RECOTHER events, want none", extraRows, otherEvents)
			}
		})
	}
}

func TestARecordedDeployReachesAProjectItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newDeployReplayRig(t)
			rig.makePrivate(t, "ITEMHIDE")
			path := "/api/" + version + "/deploys"
			written := func(project, program string) int {
				t.Helper()
				var count int
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events
					where project_key = $1 and type = 'deploy.written' and payload->>'program' = $2`, project, program).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			requireEach := func(what, program string, visible, hidden int) {
				t.Helper()
				if got, held := written("ITEMOPEN", program), written("ITEMHIDE", program); got != visible || held != hidden {
					t.Errorf("%s left %d deploy.written on ITEMOPEN and %d on ITEMHIDE, want %d and %d", what, got, held, visible, hidden)
				}
			}
			commit := strings.Repeat("b", 39) + "1"
			rig.land(t, itemConsumerRepo, commit)
			created := wantStatus(t, "record a deploy without seeing ITEMHIDE",
				dispatchRequest(t, rig.served, http.MethodPost, path, deployBody("reaches", commit), accessFull), http.StatusCreated)
			requireEach("the new deploy", "reaches", 1, 1)
			var receipt struct {
				Recipients model.WriteRecipients `json:"write_recipients"`
			}
			if err := json.Unmarshal(created.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
			if receipt.Recipients.Known || strings.Contains(created.Body.String(), "ITEMHIDE") {
				t.Errorf("the write answered %s, want no name of ITEMHIDE and recipients not known", created.Body)
			}
			var hiddenEvent int64
			if err := rig.database.Pool.QueryRow(t.Context(), `select id from events
				where project_key = 'ITEMHIDE' and type = 'deploy.written'`).Scan(&hiddenEvent); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(receipt.Recipients.EventIDs, hiddenEvent) {
				t.Errorf("the write answered the hidden project's event %d: %s", hiddenEvent, created.Body)
			}

			wantStatus(t, "repeat the deploy",
				dispatchRequest(t, rig.served, http.MethodPost, path, deployBody("reaches", commit), accessFull), http.StatusOK)
			older := deployBody("reaches", strings.Repeat("b", 39)+"2")
			older["deployed_at"] = "2026-01-01T00:00:00Z"
			wantStatus(t, "refuse an older deploy",
				dispatchRequest(t, rig.served, http.MethodPost, path, older, accessFull), http.StatusConflict)
			requireEach("a repeat and a refusal", "reaches", 1, 1)

			// The policy judges the event by the stored deploy that its id names, so the control keeps the server's payload.
			var payload map[string]any
			if err := rig.database.Pool.QueryRow(t.Context(), `select payload || '{"program": "control"}' from events
				where project_key = 'ITEMOPEN' and type = 'deploy.written' and payload->>'program' = 'reaches'`).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			requests := storetest.Request(t, rig.database)
			err := pgx.BeginFunc(store.WithViewer(t.Context(), store.Viewer{Open: true, Sees: []string{"ITEMOPEN"}}), requests.Pool, func(tx pgx.Tx) error {
				projects, err := events.RepositoryProjects(t.Context(), tx, itemConsumerRepo)
				if err != nil {
					return err
				}
				if !slices.Equal(projects, []string{"ITEMOPEN"}) {
					return fmt.Errorf("the request role reads the projects %v of the repository, want ITEMOPEN alone", projects)
				}
				_, err = events.NewBroker().AppendOnProjects(t.Context(), tx, projects, model.Event{
					Type: delivery.DeployWrittenEventType, Actor: model.BrowserActor(accessFull), Payload: payload,
				})
				return err
			})
			if err != nil {
				t.Fatalf("append under the request role: %v", err)
			}
			requireEach("control, an append under the request role,", "control", 1, 0)
		})
	}
}

func TestDeployShippingHiddenPullRequestInOpenRepositoryStaysReadable(t *testing.T) {
	t.Parallel()
	rig := newDeployReplayRig(t)
	shippedNumbers := []int{7105, 7103}
	for index, version := range deployVersions {
		digit := string(rune('a' + index))
		shippedProgram := "shipped-" + version
		runProgram := "run-" + version
		shippedCommit := strings.Repeat(digit, 39) + "1"
		runCommit := strings.Repeat(digit, 39) + "2"
		rig.land(t, itemConsumerRepo, shippedCommit, runCommit)
		shippedResp := wantStatus(t, "record deploy that will ship a hidden PR",
			dispatchRequest(t, rig.served, http.MethodPost, "/api/"+version+"/deploys", deployBody(shippedProgram, shippedCommit), accessOwner),
			http.StatusCreated)
		shippedID := deployIDIn(t, version, shippedResp)
		runResp := wantStatus(t, "record deploy whose run belongs to a hidden PR",
			dispatchRequest(t, rig.served, http.MethodPost, "/api/"+version+"/deploys", deployBody(runProgram, runCommit), accessOwner),
			http.StatusCreated)
		runDeployID := deployIDIn(t, version, runResp)
		seedExec(t, rig.database, "ship hidden PR in deploy",
			`update delivery_pull_requests set deploy_id = $1 where repo = $2 and number = $3`, shippedID, itemConsumerRepo, shippedNumbers[index])
		rig.ship(t, runDeployID, 7105)
	}
	rig.makePrivate(t, "ITEMHIDE")

	for index, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			digit := string(rune('a' + index))
			shippedProgram := "shipped-" + version
			runProgram := "run-" + version
			shippedCommit := strings.Repeat(digit, 39) + "1"

			listed := wantStatus(t, "list deploys in open repository as outsider",
				dispatchRequest(t, rig.served, http.MethodGet, "/api/"+version+"/deploys?repo=acme%2Fwidgets", nil, accessFull),
				http.StatusOK)
			var deploys []displaymodel.Deploy
			if version == "v1" {
				deploys = decodeBody[deploysResponse](t, listed).Deploys
			} else {
				deploys = decodeBody[page[displaymodel.Deploy]](t, listed).Items
			}
			var programs []string
			for _, d := range deploys {
				programs = append(programs, d.Program)
			}
			if !slices.Contains(programs, shippedProgram) {
				t.Errorf("GET /api/%s/deploys omitted %s (ships hidden PR in open repo): got %v", version, shippedProgram, programs)
			}
			if slices.Contains(programs, runProgram) {
				t.Errorf("GET /api/%s/deploys returned %s (hidden PR run control): got %v", version, runProgram, programs)
			}

			repeat := wantStatus(t, "repeat shipped-PR deploy as outsider",
				dispatchRequest(t, rig.served, http.MethodPost, "/api/"+version+"/deploys", deployBody(shippedProgram, shippedCommit), accessFull),
				http.StatusOK)
			if !strings.Contains(repeat.Body.String(), shippedCommit) {
				t.Errorf("repeat of shipped-PR deploy = %s, want %s", repeat.Body, shippedCommit)
			}
		})
	}
}

func TestARepeatedDeployKeepsItsAnswerOnceItsRowIsGoneUntilAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newDeployReplayRig(t)
	saved := make([]savedDeployWrite, len(deployVersions))
	send := func(version string, sent savedDeployWrite) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.served, http.MethodPost, "/api/"+version+"/deploys", sent.body, accessFull, sent.key)
	}
	for index, version := range deployVersions {
		commit := strings.Repeat(string(rune('a'+index)), 40)
		sent := savedDeployWrite{key: "replay-gone-" + version, commit: commit, body: deployBody("gone-replay-"+version, commit)}
		sent.first = send(version, sent)
		wantStatus(t, "record the deploy", sent.first, http.StatusCreated)
		seedExec(t, rig.database, "remove the recorded deploy", `delete from deploys where id = $1`, deployIDIn(t, version, sent.first))
		saved[index] = sent
	}
	for _, private := range []bool{false, true} {
		if private {
			rig.makePrivate(t, "ITEMHIDE")
		}
		for index, version := range deployVersions {
			t.Run(fmt.Sprintf("private=%t/%s", private, version), func(t *testing.T) {
				sent, before := saved[index], rig.stored(t)
				again := send(version, sent)
				if private {
					keyedReplayRequireWithheld(t, sent.first, again)
				} else {
					keyedReplaySameAnswer(t, sent.first, again, []string{"write_recipients"})
				}
				if rig.stored(t) != before {
					t.Error("the repeat changed a deploy, its events or a saved key")
				}
			})
		}
	}
}

func TestADeployReplayRefusesOnceItsRepositoryCloses(t *testing.T) {
	t.Parallel()
	rig := newDeployReplayRig(t)
	restrictDeploysToOpenRepositories(t, rig.database)
	seedExec(t, rig.database, "name the closed repository on the hidden issue",
		`update issues set repo = $1 where key = $2`, closedDeployRepo, rig.hidden)
	saved := make([]savedDeployWrite, len(deployVersions))
	for index, version := range deployVersions {
		digit := string(rune('a' + index))
		sent := savedDeployWrite{
			key:    "replay-closed-" + version,
			commit: strings.Repeat(digit, 40),
			body:   map[string]any{"repo": closedDeployRepo, "program": "closed-replay-" + version, "commit": strings.Repeat(digit, 40)},
		}
		sent.first = keyedRequest(t, rig.served, http.MethodPost, "/api/"+version+"/deploys", sent.body, accessFull, sent.key)
		wantStatus(t, "record deploy before repository closes", sent.first, http.StatusCreated)
		saved[index] = sent
	}
	rig.makePrivate(t, "ITEMHIDE")
	for index, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			sent := saved[index]
			before := rig.stored(t)
			refused := keyedRequest(t, rig.served, http.MethodPost, "/api/"+version+"/deploys", sent.body, accessFull, sent.key)
			keyedReplayRequireWithheld(t, sent.first, refused)
			if rig.stored(t) != before {
				t.Error("refused closed-repository replay modified deploys, events or request keys")
			}
		})
	}
	rig.hiddenWork(t, "reopen the repository to the caller", http.MethodPut)
	for index, version := range deployVersions {
		sent := saved[index]
		keyedReplaySameAnswer(t, sent.first, keyedRequest(t, rig.served, http.MethodPost, "/api/"+version+"/deploys", sent.body, accessFull, sent.key), []string{"write_recipients"})
	}
}
