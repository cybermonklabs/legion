package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type deployReplayRig struct {
	itemConsumerFixture
	served http.Handler
	server *server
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
	standIn := newReadThroughStandIn(t, itemConsumerRepo)
	database := f.database
	if tracer != nil {
		database = storetest.TracedStore(t, database, tracer)
	}
	handler, _, served := standIn.process(t, database)
	standIn.fake.holdsCommits()
	return deployReplayRig{itemConsumerFixture: f, served: handler, server: served, github: standIn.fake}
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
			for _, sent := range []savedDeployWrite{newest, again} {
				refused := repeat("a deploy that became hidden", sent)
				if code, _ := refusalOf(t, refused); refused.Code != http.StatusNotFound || code != "NOT_FOUND" || replayed(refused) {
					t.Errorf("the repeat under %s of a hidden deploy: %d replayed=%t %s, want 404 NOT_FOUND", sent.key, refused.Code, replayed(refused), refused.Body)
				}
				missing.Header().Set(contracts.IdempotencyKeyHeader, sent.key)
				keyedReplaySameMissingAnswer(t, refused, missing)
			}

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
			if strings.Contains(statement.sql, "delivery_pull_requests p") {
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

	t.Run("negative-control-after-comparison", func(t *testing.T) {
		rig.hiddenWork(t, "hide the work for the negative control", http.MethodDelete)
		rig.server.deployHiddenCheckAfterCompare = true
		t.Cleanup(func() { rig.server.deployHiddenCheckAfterCompare = false })
		for _, served := range cases {
			commit := func(last string) string { return strings.Repeat(served.digit, 39) + last }
			fresh := "fresh-" + served.version
			newerTime := at(deployBody(fresh, commit("8")), rig.at.Add(4*time.Hour))
			timeAnswer, _ := send(t, served.version, newerTime, "")
			if timeAnswer.Code == http.StatusConflict {
				t.Errorf("%s control: newer time returned 409 %s, want moving the check behind comparison to fail the invariant by admitting a write", served.version, timeAnswer.Body)
			}
			newerGen := at(generationBody(fresh, commit("9"), 10, ""), rig.at.Add(5*time.Hour))
			genAnswer, _ := send(t, served.version, newerGen, "")
			if genAnswer.Code == http.StatusConflict {
				t.Errorf("%s control: newer generation returned 409 %s, want moving the check behind comparison to fail the invariant by admitting a write", served.version, genAnswer.Body)
			}
		}
	})
}

func TestConfiguredDeployRecorderBypassesAffectedProgramRestriction(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			policy := deploysTokenService + "=" + deploysTokenSession + "=" + itemConsumerRepo + "=recorded"
			rig := newBrokerTokenRigOn(t, testServerOptions{
				deployRecorderRows: mustDeployRecorderRows(t, policy),
			})
			caller := newBrokerCaller(t)
			const token = "deploy-recorder-affected-token"
			rig.broker.Says(token, deploysOnlyToken(caller.jkt))
			path := "/api/" + version + "/deploys"
			seedMember(t, rig.database, rig.deps, accessOwner, "full", "")
			seedMember(t, rig.database, rig.deps, accessFull, "full", "")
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
			seedExec(t, rig.database, "link hidden PR to deploy", `
				insert into delivery_pull_requests (repo, number, title, url, author, issue_key, deploy_id)
				values ($1, 8801, 'Hidden PR', 'https://github.com/' || $1 || '/pull/8801', 'alice', $2, $3)
			`, itemConsumerRepo, issue, hiddenID)
			makeProjectPrivateTo(t, rig.database, rig.deps.Events, "RECPRIV", accessOwner)

			outsider := dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{
				"repo": itemConsumerRepo, "program": "recorded", "commit": strings.Repeat("c", 39) + "2", "deployed_at": baseAt.Add(time.Hour), "generation": 6,
			}, accessFull)
			if code, text := refusalOf(t, outsider); outsider.Code != http.StatusConflict || code != "DEPLOY_NOT_NEWEST" || text != hiddenDeployStands {
				t.Fatalf("outsider on affected program: %d %s, want neutral 409", outsider.Code, outsider.Body)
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
