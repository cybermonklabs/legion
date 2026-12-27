package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCreateProjectWaitsForProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			_, database, deps := newTestServer(t, testServerOptions{})
			handler, pid := oneConnectionHandler(t, deps)
			awaitSettledDocuments(t, database)
			var baseline int64
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&baseline); err != nil {
				t.Fatalf("read event baseline: %v", err)
			}
			var answer *httptest.ResponseRecorder
			holdWriterBehindOwnerLock(t, "createProjectFrom through "+version, lockedItemWrite{
				database: database,
				owner:    store.ProjectOwner("CREATE"),
				pid:      pid,
				writes:   "the new project, its rank-order row and project.created",
				call: func() string {
					answer = dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/projects", map[string]string{
						"key": "CREATE", "name": "Owner-first project", "default_assignee": "bob",
					}, "alice")
					return fmt.Sprintf("status=%d body=%s", answer.Code, answer.Body.String())
				},
				meanwhile: func(t *testing.T, holder pgx.Tx) {
					requireCreateWindowWithoutXID(t, holder, pid, store.ProjectOwner("CREATE"))
					var projects, ranks int
					if err := holder.QueryRow(t.Context(), `
						select (select count(*) from projects where key = 'CREATE'),
							(select count(*) from project_rank_orders where project_key = 'CREATE')
					`).Scan(&projects, &ranks); err != nil || projects != 0 || ranks != 0 {
						t.Fatalf("project/rank rows before owner release = %d/%d: %v", projects, ranks, err)
					}
				},
				wrote: func(t *testing.T) {
					if answer.Code != http.StatusCreated {
						t.Fatalf("create after owner release: status=%d body=%s", answer.Code, answer.Body.String())
					}
					created := decodeBody[projectResponse](t, answer)
					if created.Key != "CREATE" || created.Name != "Owner-first project" || created.DefaultAssignee != "bob" || created.CreatedAt == "" {
						t.Fatalf("created project = %+v", created)
					}
					requireCreatedProjectState(t, database, "CREATE", "Owner-first project", "bob", "alice", baseline)
				},
			})
		})
	}
}

func requireCreatedProjectState(t *testing.T, database *store.Store, key, name, assignee, actor string, baseline int64) {
	t.Helper()
	var project model.Project
	var storedAssignee, storedOwner, visibility string
	var nextNumber, lastSeq, ranks int
	if err := database.Pool.QueryRow(t.Context(), `
		select key, name, gated_steps, default_repo, proven_sessions, created_at,
			default_assignee, owner, visibility, next_number, last_seq,
			(select count(*) from project_rank_orders where project_key = projects.key), `+store.ProjectRankRevisionOf("projects.key")+`
		from projects where key = $1
	`, key).Scan(&project.Key, &project.Name, &project.GatedSteps, &project.DefaultRepo, &project.ProvenSessions, &project.CreatedAt,
		&storedAssignee, &storedOwner, &visibility, &nextNumber, &lastSeq, &ranks, &project.RankRevision); err != nil {
		t.Fatalf("read created project: %v", err)
	}
	if project.Key != key || project.Name != name || storedAssignee != assignee || storedOwner != assignee || visibility != model.ProjectPublic || nextNumber != 1 || lastSeq != 1 || ranks != 1 {
		t.Fatalf("project=%+v assignee=%q owner=%q visibility=%q next_number=%d last_seq=%d rank rows=%d", project, storedAssignee, storedOwner, visibility, nextNumber, lastSeq, ranks)
	}
	var count, seq int
	var eventType, eventProject string
	var eventIssue, eventArtifact *string
	var eventActor model.Actor
	var actorJSON, payloadJSON []byte
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where id > $1`, baseline).Scan(&count); err != nil || count != 1 {
		t.Fatalf("new event count = %d, want exactly one: %v", count, err)
	}
	if err := database.Pool.QueryRow(t.Context(), `
		select type, project_key, issue_key, artifact_id::text, seq, actor, payload from events where id > $1
	`, baseline).Scan(&eventType, &eventProject, &eventIssue, &eventArtifact, &seq, &actorJSON, &payloadJSON); err != nil {
		t.Fatalf("read project creation event: %v", err)
	}
	var payload model.ProjectCreatedPayload
	if err := json.Unmarshal(actorJSON, &eventActor); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		t.Fatal(err)
	}
	if eventType != "project.created" || eventProject != key || eventIssue != nil || eventArtifact != nil || seq != 1 || eventActor.Kind != "user" || eventActor.ID != actor || payload.Visibility != visibility {
		t.Fatalf("project event type=%q project=%q issue=%v artifact=%v seq=%d actor=%+v payload=%+v", eventType, eventProject, eventIssue, eventArtifact, seq, eventActor, payload)
	}
	project.CreatedAt = project.CreatedAt.UTC()
	payload.CreatedAt = payload.CreatedAt.UTC()
	if !reflect.DeepEqual(payload.Project, project) {
		t.Fatalf("event project = %+v, want stored project %+v", payload.Project, project)
	}
}

func TestProjectCreatesAcrossSupportedBuildsPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	t.Logf("preceding release %s create excerpt=%s; successor pre-fix input=%s", sourceRollPrecedingRelease, sourceRollPrecedingCommit, sourceRollPreFixCommit)
	for _, precedingFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("preceding_first=%t", precedingFirst), func(t *testing.T) {
			_, database, deps := newTestServer(t, testServerOptions{})
			trace := &sourceRollTrace{StatementGate: storetest.NewStatementGate()}
			config := database.Pool.Config()
			config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
			handler, newPID := oneConnectionHandlerOn(t, deps, config)
			oldStore, oldPID := oneConnectionStoreOn(t, database.Pool.Config())
			awaitSettledDocuments(t, database)
			var baseline int64
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&baseline); err != nil {
				t.Fatal(err)
			}
			oldAtRow, newAtRow := make(chan struct{}), make(chan struct{})
			oldResume, newResume := make(chan struct{}), make(chan struct{})
			var oldOnce, newOnce sync.Once
			releaseOld := func() { oldOnce.Do(func() { close(oldResume) }) }
			releaseNew := func() { newOnce.Do(func() { close(newResume) }) }
			testcleanup.Add(t, releaseOld)
			testcleanup.Add(t, releaseNew)
			defer releaseOld()
			defer releaseNew()
			trace.Arm(func(data pgx.TraceQueryStartData) bool {
				return strings.HasPrefix(strings.TrimSpace(data.SQL), "insert into projects (key, name, default_assignee)")
			}, func(ctx context.Context, _ *pgx.Conn) {
				close(newAtRow)
				select {
				case <-newResume:
				case <-ctx.Done():
				}
			})
			oldAnswered := make(chan sourceRollOldResult, 1)
			newAnswered := make(chan *httptest.ResponseRecorder, 1)
			ctx := testwait.Context(t)
			startOld := func() {
				go func() {
					oldAnswered <- createRollPrecedingProject(ctx, oldStore, func() {
						close(oldAtRow)
						if precedingFirst {
							select {
							case <-oldResume:
							case <-ctx.Done():
							}
						}
					})
				}()
			}
			request := func() *http.Request {
				return newDispatchRequest(t, http.MethodPost, "/api/v1/projects", map[string]string{
					"key": "CREATE", "name": "Successor project", "default_assignee": "alice",
				}, "alice").WithContext(ctx)
			}
			startNew := func() {
				go func() {
					answer := httptest.NewRecorder()
					handler.ServeHTTP(answer, request())
					newAnswered <- answer
				}()
			}
			if precedingFirst {
				startOld()
				sourceRollAwaitMilestone(t, "preceding create's project and rank-order inserts", oldAtRow, oldAnswered)
				startNew()
				sourceRollAwaitMilestone(t, "successor create before its project insert", newAtRow, newAnswered)
			} else {
				startNew()
				sourceRollAwaitMilestone(t, "successor create before its project insert", newAtRow, newAnswered)
				startOld()
				sourceRollAwaitMilestone(t, "preceding create's project and rank-order inserts", oldAtRow, oldAnswered)
			}
			requireCreateRollOwner(t, database, newPID, store.ProjectOwner("CREATE"))
			if precedingFirst {
				releaseNew()
				if answer, early := storetest.WaitForQueuedBehindBackend(t, database, oldPID, newPID, newAnswered); early {
					t.Fatalf("successor answered before waiting on the preceding insert: status=%d body=%s", answer.Code, answer.Body.String())
				}
				releaseOld()
			} else {
				if answer, early := storetest.WaitForQueuedBehindBackend(t, database, newPID, oldPID, oldAnswered); early {
					t.Fatalf("preceding create answered before waiting on the successor owner: status=%d error=%v", answer.status, answer.err)
				}
				releaseNew()
			}
			oldAnswer := testwait.Receive(t, "preceding project's create result", oldAnswered)
			newAnswer := testwait.Receive(t, "successor project's create result", newAnswered)
			var pgErr *pgconn.PgError
			oldDeadlocked := errors.As(oldAnswer.err, &pgErr) && pgErr.Code == "40P01"
			if oldDeadlocked == trace.deadlocked.Load() {
				t.Fatalf("preceding deadlock=%t successor deadlock=%t, want exactly one observed 40P01", oldDeadlocked, trace.deadlocked.Load())
			}
			t.Logf("observed 40P01: preceding=%t (%v), successor=%t; initial statuses=%d/%d", oldDeadlocked, oldAnswer.err, trace.deadlocked.Load(), oldAnswer.status, newAnswer.Code)
			if oldDeadlocked {
				if oldAnswer.status != http.StatusInternalServerError || newAnswer.Code != http.StatusCreated {
					t.Fatalf("preceding status=%d error=%v successor status=%d body=%s", oldAnswer.status, oldAnswer.err, newAnswer.Code, newAnswer.Body.String())
				}
				requireCreatedProjectState(t, database, "CREATE", "Successor project", "alice", "alice", baseline)
				repeated := createRollPrecedingProject(ctx, oldStore, func() {})
				if repeated.err != nil || repeated.status != http.StatusConflict {
					t.Fatalf("preceding repeat = %+v, want its normal taken-key refusal", repeated)
				}
				requireCreatedProjectState(t, database, "CREATE", "Successor project", "alice", "alice", baseline)
			} else {
				if oldAnswer.err != nil || oldAnswer.status != http.StatusCreated {
					t.Fatalf("preceding create = %+v", oldAnswer)
				}
				requireCreatedProjectState(t, database, "CREATE", "Preceding project", "bob", "bob", baseline)
				if newAnswer.Code == http.StatusServiceUnavailable {
					if responseCode(t, newAnswer) != apicode.WriteConflict.Name() || newAnswer.Header().Get("Retry-After") != "1" || newAnswer.Header().Get("Cache-Control") != "no-store" {
						t.Fatalf("successor refusal: status=%d headers=%v body=%s", newAnswer.Code, newAnswer.Header(), newAnswer.Body.String())
					}
					newAnswer = httptest.NewRecorder()
					handler.ServeHTTP(newAnswer, request())
				}
				if newAnswer.Code != http.StatusConflict || responseCode(t, newAnswer) != apicode.ProjectExists.Name() {
					t.Fatalf("successor duplicate create: status=%d body=%s", newAnswer.Code, newAnswer.Body.String())
				}
				requireCreatedProjectState(t, database, "CREATE", "Preceding project", "bob", "bob", baseline)
			}
		})
	}
}

func requireCreateRollOwner(t *testing.T, database *store.Store, pid uint32, owner store.Owner) {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (
			select 1 from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where l.pid = $1 and a.datname = current_database()
			  and l.database = (select oid from pg_database where datname = current_database())
			  and l.locktype = 'advisory' and l.granted and l.mode = 'ExclusiveLock'
			  and l.classid = $2::integer::oid and l.objid = hashtext($3)::oid and l.objsubid = 2
		)
	`, pid, store.OwnerLockNamespace, owner.LockKey()).Scan(&held); err != nil || !held {
		t.Fatalf("backend %d holds %s=%t: %v", pid, owner.LockKey(), held, err)
	}
}

func createRollPrecedingProject(ctx context.Context, database *store.Store, afterWrite func()) sourceRollOldResult {
	failed := func(err error) sourceRollOldResult {
		return sourceRollOldResult{status: http.StatusInternalServerError, err: err}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return failed(err)
	}
	defer tx.Rollback(ctx)
	var projectHeld, settingHeld bool
	if err := tx.QueryRow(ctx, `
		select exists(select 1 from projects where key = $1),
			exists(select 1 from project_rank_orders where project_key = $1)
	`, "CREATE").Scan(&projectHeld, &settingHeld); err != nil {
		return failed(err)
	}
	if projectHeld || settingHeld {
		return sourceRollOldResult{status: http.StatusConflict}
	}
	projectDefault, err := access.OwnerAllowed(ctx, tx, "bob")
	if err != nil {
		return failed(err)
	}
	var created createdProject
	var visibility string
	if err := tx.QueryRow(ctx, `
		insert into projects (key, name, default_assignee) values ($1, $2, $3)
		returning key, name, gated_steps, default_repo, proven_sessions, default_assignee, created_at, visibility
	`, "CREATE", "Preceding project", projectDefault).Scan(
		&created.Key, &created.Name, &created.GatedSteps, &created.DefaultRepo, &created.ProvenSessions, &created.DefaultAssignee, &created.CreatedAt, &visibility); err != nil {
		if isUniqueViolation(err) {
			return sourceRollOldResult{status: http.StatusConflict}
		}
		return failed(err)
	}
	if _, err := tx.Exec(ctx, `insert into project_rank_orders (project_key) values ($1)`, created.Key); err != nil {
		if isUniqueViolation(err) {
			return sourceRollOldResult{status: http.StatusConflict}
		}
		return failed(err)
	}
	afterWrite()
	if _, err := events.NewBroker().Append(ctx, tx, projectOwner(created.Key).event("project.created", model.Actor{Kind: "user", ID: "bob"},
		model.ProjectCreatedPayload{Project: created.Project, Visibility: visibility})); err != nil {
		return failed(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return failed(err)
	}
	return sourceRollOldResult{status: http.StatusCreated}
}

func TestCreateIssueWaitsForEveryEventOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2", "outage"} {
		for _, kind := range []string{"project", "issue"} {
			t.Run(version+"/"+kind, func(t *testing.T) {
				var database *store.Store
				var deps Deps
				var send func(http.Handler) *httptest.ResponseRecorder
				project, title, markdown, status := "CREATE", "Owner-first issue", "The new issue's specification.\n", http.StatusCreated
				if version == "outage" {
					rig := newOutageRig(t)
					database, deps, project, title, status = rig.database, rig.deps, brokerTestProject, "Legion outage 1", http.StatusOK
					markdown = fmt.Sprintf("Legion opened this outage for project %s. Its undelivered obligations are recorded in the comments until the outage ends.", project)
					request := rig.caller.presenting(t, http.MethodPost, rig.path, "daemon", outageJoin(1, 11, "A/x", "launch refused: no pod"))
					request.Header.Set(contracts.IdempotencyKeyHeader, "owner-first-outage")
					send = func(handler http.Handler) *httptest.ResponseRecorder {
						answer := httptest.NewRecorder()
						handler.ServeHTTP(answer, request)
						return answer
					}
				} else {
					var setup http.Handler
					setup, database, deps = newTestServer(t, testServerOptions{})
					createReferenceAPIProject(t, setup, project)
					send = func(handler http.Handler) *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues", map[string]any{
							"project": project, "title": title, "spec": markdown, "force": true,
						}, "alice")
					}
				}
				call, pid := oneConnectionHandler(t, deps)
				awaitSettledDocuments(t, database)
				var baseline int64
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&baseline); err != nil {
					t.Fatal(err)
				}
				key := project + "-1"
				held := store.IssueOwner(key)
				if kind == "project" {
					held = store.ProjectOwner(project)
				}
				var answer *httptest.ResponseRecorder
				holdWriterBehindOwnerLock(t, "createIssueFrom "+version+" held on "+kind, lockedItemWrite{
					database: database,
					owner:    held,
					pid:      pid,
					writes:   "the project counter, issue, primary document and creation events",
					call: func() string {
						answer = send(call)
						return fmt.Sprintf("status=%d body=%s", answer.Code, answer.Body.String())
					},
					meanwhile: func(t *testing.T, holder pgx.Tx) {
						requireCreateWindowWithoutXID(t, holder, pid, held)
						var next, issues, artifacts int
						if err := holder.QueryRow(t.Context(), `
							select next_number, (select count(*) from issues where project_key = $1),
								(select count(*) from artifacts where project_key = $1)
							from projects where key = $1
						`, project).Scan(&next, &issues, &artifacts); err != nil || next != 1 || issues != 0 || artifacts != 0 {
							t.Fatalf("before owner release next_number/issues/artifacts = %d/%d/%d: %v", next, issues, artifacts, err)
						}
					},
					wrote: func(t *testing.T) {
						if answer.Code != status {
							t.Fatalf("create after owner release: status=%d body=%s, want %d", answer.Code, answer.Body.String(), status)
						}
						requireCreatedIssueState(t, database, key, project, title, markdown, version == "outage", baseline)
					},
				})
			})
		}
	}
}

func TestIssueCreatesBesidePrecedingKeyedOwnersPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2", "outage"} {
		for _, precedingFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/preceding_first=%t", version, precedingFirst), func(t *testing.T) {
				var database *store.Store
				var deps Deps
				var send func(http.Handler, context.Context) *httptest.ResponseRecorder
				project, title, markdown, status := "CREATE", "Rolling issue", "The new issue's specification.\n", http.StatusCreated
				if version == "outage" {
					rig := newOutageRig(t)
					database, deps, project, title, status = rig.database, rig.deps, brokerTestProject, "Legion outage 1", http.StatusOK
					markdown = fmt.Sprintf("Legion opened this outage for project %s. Its undelivered obligations are recorded in the comments until the outage ends.", project)
					send = func(handler http.Handler, ctx context.Context) *httptest.ResponseRecorder {
						request := rig.caller.presenting(t, http.MethodPost, rig.path, "daemon", outageJoin(1, 11, "A/x", "launch refused: no pod"))
						request.Header.Set(contracts.IdempotencyKeyHeader, "rolling-owner-outage")
						answer := httptest.NewRecorder()
						handler.ServeHTTP(answer, request.WithContext(ctx))
						return answer
					}
				} else {
					var setup http.Handler
					setup, database, deps = newTestServer(t, testServerOptions{})
					createReferenceAPIProject(t, setup, project)
					send = func(handler http.Handler, ctx context.Context) *httptest.ResponseRecorder {
						answer := httptest.NewRecorder()
						handler.ServeHTTP(answer, newDispatchRequest(t, http.MethodPost, "/api/"+version+"/issues", map[string]any{
							"project": project, "title": title, "spec": markdown, "force": true,
						}, "alice").WithContext(ctx))
						return answer
					}
				}
				trace := storetest.NewStatementGate()
				config := database.Pool.Config()
				config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
				handler, newPID := oneConnectionHandlerOn(t, deps, config)
				oldStore, oldPID := oneConnectionStoreOn(t, database.Pool.Config())
				awaitSettledDocuments(t, database)
				var baseline int64
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&baseline); err != nil {
					t.Fatal(err)
				}
				key := project + "-1"
				ctx, cancel := context.WithCancel(testwait.Context(t))
				oldAtRead, newAtWrite := make(chan struct{}), make(chan struct{})
				oldResume, newResume := make(chan struct{}), make(chan struct{})
				releaseOld := sync.OnceFunc(func() { close(oldResume) })
				releaseNew := sync.OnceFunc(func() { close(newResume) })
				oldFinished, newFinished := make(chan struct{}), make(chan struct{})
				oldAnswered := make(chan sourceRollOldResult, 1)
				newAnswered := make(chan *httptest.ResponseRecorder, 1)
				oldStarted, newStarted := false, false
				t.Cleanup(func() {
					cancel()
					releaseOld()
					releaseNew()
					if oldStarted {
						testwait.Receive(t, "the preceding keyed owner to stop", oldFinished)
					}
					if newStarted {
						testwait.Receive(t, "the successor issue create to stop", newFinished)
					}
				})
				trace.Arm(func(data pgx.TraceQueryStartData) bool {
					return !precedingFirst && strings.Contains(data.SQL, "set next_number = next_number + 1")
				}, func(ctx context.Context, _ *pgx.Conn) {
					close(newAtWrite)
					select {
					case <-newResume:
					case <-ctx.Done():
					}
				})
				startOld := func() {
					oldStarted = true
					go func() {
						defer close(oldFinished)
						oldAnswered <- createRollPrecedingIssueGate(ctx, oldStore, key, func() {
							close(oldAtRead)
							if precedingFirst {
								select {
								case <-oldResume:
								case <-ctx.Done():
								}
							}
						})
					}()
				}
				startNew := func() {
					newStarted = true
					go func() {
						defer close(newFinished)
						newAnswered <- send(handler, ctx)
					}()
				}
				if precedingFirst {
					startOld()
					sourceRollAwaitMilestone(t, "preceding gate's owner acquisition and missing-issue read", oldAtRead, oldAnswered)
					startNew()
					if answer, early := storetest.WaitForQueuedBehindBackend(t, database, oldPID, newPID, newAnswered); early {
						t.Fatalf("issue create answered before waiting on preceding keyed owner: %d %s", answer.Code, answer.Body.String())
					}
					requireCreateRollBackendWithoutXID(t, database, newPID)
					releaseOld()
					releaseNew()
				} else {
					startNew()
					sourceRollAwaitMilestone(t, "successor create before its first counter write", newAtWrite, newAnswered)
					startOld()
					if answer, early := storetest.WaitForQueuedBehindBackend(t, database, newPID, oldPID, oldAnswered); early {
						t.Fatalf("preceding keyed owner answered before waiting on issue creation: %+v", answer)
					}
					requireCreateRollBackendWithoutXID(t, database, oldPID)
					releaseNew()
				}
				newAnswer := testwait.Receive(t, "the successor issue create beside a preceding keyed owner", newAnswered)
				if newAnswer.Code != status {
					t.Fatalf("issue create beside preceding keyed owner: %d %s, want %d", newAnswer.Code, newAnswer.Body.String(), status)
				}
				oldAnswer := testwait.Receive(t, "the preceding keyed owner result", oldAnswered)
				wantStatus := http.StatusOK
				if precedingFirst {
					wantStatus = http.StatusNotFound
				}
				if oldAnswer.err != nil || oldAnswer.status != wantStatus {
					t.Fatalf("preceding keyed owner: %+v, want status %d", oldAnswer, wantStatus)
				}
				requireCreatedIssueState(t, database, key, project, title, markdown, version == "outage", baseline)
				if repeated := createRollPrecedingIssueGate(ctx, oldStore, key, func() {}); repeated.err != nil || repeated.status != http.StatusOK {
					t.Fatalf("preceding keyed owner repeat: %+v, want success", repeated)
				}
				var publications, gates int
				if err := database.Pool.QueryRow(t.Context(), `select
					(select count(*) from design_gate_publications where issue = $1),
					(select count(*) from design_gates where issue = $1)`, key).Scan(&publications, &gates); err != nil || publications != 1 || gates != 0 {
					t.Fatalf("preceding gate publication rows=%d gates=%d error=%v, want one empty publication", publications, gates, err)
				}
				requireCreatedIssueState(t, database, key, project, title, markdown, version == "outage", baseline)
			})
		}
	}
}

func createRollPrecedingIssueGate(ctx context.Context, database *store.Store, key string, afterRead func()) sourceRollOldResult {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return sourceRollOldResult{status: http.StatusInternalServerError, err: err}
	}
	defer tx.Rollback(ctx)
	var issue string
	err = store.LockOwnerAndRead(ctx, tx, store.IssueOwner(key), `
		select key from issues where key = $1
	`, []any{key}, &issue)
	afterRead()
	if errors.Is(err, pgx.ErrNoRows) {
		return sourceRollOldResult{status: http.StatusNotFound}
	}
	if err != nil {
		return sourceRollOldResult{status: http.StatusInternalServerError, err: err}
	}
	if _, _, err := writeDesignGates(ctx, tx, issue, []issueDesignGate{}, designGatePublication{
		by: model.Actor{Kind: "user", ID: "alice"},
	}); err != nil {
		return sourceRollOldResult{status: http.StatusInternalServerError, err: err}
	}
	if err := tx.Commit(ctx); err != nil {
		return sourceRollOldResult{status: http.StatusInternalServerError, err: err}
	}
	return sourceRollOldResult{status: http.StatusOK}
}

func requireCreateRollBackendWithoutXID(t *testing.T, database *store.Store, pid uint32) {
	t.Helper()
	var xid *string
	var permanent bool
	if err := database.Pool.QueryRow(t.Context(), `select a.backend_xid::text,
		exists (select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'transactionid' and l.granted)
		from pg_stat_activity a where a.pid = $1 and a.datname = current_database()`, pid).Scan(&xid, &permanent); err != nil {
		t.Fatal(err)
	}
	if xid != nil || permanent {
		t.Fatalf("rolling backend %d waits with backend_xid=%v permanent transactionid=%t, want neither", pid, xid, permanent)
	}
}

func requireCreatedIssueState(t *testing.T, database *store.Store, key, project, title, markdown string, outage bool, baseline int64) {
	t.Helper()
	var storedTitle, storedProject, storedStatus, artifactID, spec, artifactRef string
	var next, number, lastSeq, issues, artifacts, versions, nodes int
	if err := database.Pool.QueryRow(t.Context(), `
		select i.title, i.project_key, i.status, i.number, i.last_seq, p.next_number,
			a.id::text, a.ref_key, v.markdown,
			(select count(*) from issues where project_key = $2),
			(select count(*) from artifacts where project_key = $2),
			(select count(*) from artifact_versions where artifact_id = a.id),
			(select count(*) from graph_nodes where (kind = 'issue' and id = i.key or kind = 'artifact' and id = a.ref_key) and state = 'live')
		from issues i join projects p on p.key = i.project_key
		join artifacts a on a.issue_key = i.key and a.is_primary and a.slug = 'spec' and a.name = 'spec.md' and a.kind = 'doc'
		join artifact_versions v on v.artifact_id = a.id and v.number = 1
		where i.key = $1
	`, key, project).Scan(&storedTitle, &storedProject, &storedStatus, &number, &lastSeq, &next,
		&artifactID, &artifactRef, &spec, &issues, &artifacts, &versions, &nodes); err != nil {
		t.Fatalf("read created issue and document: %v", err)
	}
	wantSeq := 1
	if outage {
		wantSeq = 2
	}
	if storedTitle != title || storedProject != project || storedStatus != "triage" || number != 1 || lastSeq != wantSeq || next != 2 ||
		artifactID == "" || artifactRef != key+"/spec" || strings.TrimSpace(spec) != strings.TrimSpace(markdown) || issues != 1 || artifacts != 1 || versions != 1 || nodes != 2 {
		t.Fatalf("issue title=%q project=%q status=%q number=%d seq=%d next=%d artifact=%q ref=%q spec=%q rows=%d/%d/%d nodes=%d",
			storedTitle, storedProject, storedStatus, number, lastSeq, next, artifactID, artifactRef, spec, issues, artifacts, versions, nodes)
	}
	rows, err := database.Pool.Query(t.Context(), `
		select type, issue_key, artifact_id::text, project_key, seq, payload from events where id > $1 order by id
	`, baseline)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var types []string
	for rows.Next() {
		var eventType string
		var issue, artifact, eventProject *string
		var seq int
		var payload []byte
		if err := rows.Scan(&eventType, &issue, &artifact, &eventProject, &seq, &payload); err != nil {
			t.Fatal(err)
		}
		types = append(types, eventType)
		if issue == nil || *issue != key || artifact != nil || eventProject != nil || seq != len(types) {
			t.Fatalf("creation event type=%q issue=%v artifact=%v project=%v seq=%d", eventType, issue, artifact, eventProject, seq)
		}
		if eventType == "issue.created" {
			var created model.IssueEventPayload
			if err := json.Unmarshal(payload, &created); err != nil || created.Key != key || created.Title != title || created.Project != project || created.PrimaryArtifactID != artifactID {
				t.Fatalf("issue.created payload=%s: %v", payload, err)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	wantTypes := []string{"issue.created"}
	if outage {
		wantTypes = append(wantTypes, "comment.created")
		var mappings, effects, comments int
		if err := database.Pool.QueryRow(t.Context(), `
			select (select count(*) from core_outage_items where project = $1 and item = 1 and dispatch_issue = $2 and not ended),
				(select count(*) from core_outage_effects where project = $1 and item = 1 and effect = 11),
				(select count(*) from comments where issue_key = $2 and body like '%launch refused: no pod%')
		`, project, key).Scan(&mappings, &effects, &comments); err != nil || mappings != 1 || effects != 1 || comments != 1 {
			t.Fatalf("outage mapping/effect/comment = %d/%d/%d: %v", mappings, effects, comments, err)
		}
	}
	if !reflect.DeepEqual(types, wantTypes) {
		t.Fatalf("complete creation event types=%v, want %v", types, wantTypes)
	}
}

type createArtifactOwnerTrace struct {
	once sync.Once
	hold func(context.Context, store.Owner) error
	held chan store.Owner
	err  chan error
}

func (trace *createArtifactOwnerTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	trace.capture(ctx, data.SQL, data.Args)
	return ctx
}

func (*createArtifactOwnerTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *createArtifactOwnerTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		trace.capture(ctx, query.SQL, query.Arguments)
	}
	return ctx
}

func (*createArtifactOwnerTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}
func (*createArtifactOwnerTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (trace *createArtifactOwnerTrace) capture(ctx context.Context, sql string, args []any) {
	if !strings.Contains(sql, "owner_lock") && !strings.Contains(sql, "pg_advisory_xact_lock") {
		return
	}
	for _, arg := range args {
		var keys []string
		switch value := arg.(type) {
		case string:
			keys = []string{value}
		case []string:
			keys = value
		}
		for _, key := range keys {
			if id, ok := strings.CutPrefix(key, "artifact:"); ok {
				trace.once.Do(func() {
					owner := store.ArtifactOwner(id)
					if err := trace.hold(ctx, owner); err != nil {
						trace.err <- err
						return
					}
					trace.held <- owner
				})
			}
		}
	}
}

func TestCreateProjectArtifactWaitsForArtifactOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		for _, kind := range []string{"doc", "file", "image"} {
			t.Run(version+"/"+kind, func(t *testing.T) {
				setup, database, deps := newTestServer(t, testServerOptions{})
				createReferenceAPIProject(t, setup, "CREATE")
				awaitSettledDocuments(t, database)
				var baseline int64
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&baseline); err != nil {
					t.Fatal(err)
				}
				holder, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(t.Context())
				trace := &createArtifactOwnerTrace{
					hold: func(ctx context.Context, owner store.Owner) error { return store.LockOwner(ctx, holder, owner) },
					held: make(chan store.Owner, 1),
					err:  make(chan error, 1),
				}
				config := database.Pool.Config()
				config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
				call, pid := oneConnectionHandlerOn(t, deps, config)
				path := "/api/" + version + "/projects/CREATE/artifacts"
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					switch kind {
					case "doc":
						answered <- dispatchRequest(t, call, http.MethodPost, path, map[string]string{"name": "notes.md", "content": "Owner-first notes.\n"}, "alice")
					case "file":
						answered <- multipartRequest(t, call, path, map[string]string{"name": "notes.bin"}, "notes.bin", "application/octet-stream", []byte{0, 1, 2}, "alice")
					default:
						answered <- multipartRequest(t, call, path, map[string]string{"name": "notes.png"}, "notes.png", "image/png", pngBytes("owner-first"), "alice")
					}
				}()
				var owner store.Owner
				testwait.UntilBeforeAnswer(t, "the real create's generated artifact owner to be held", "the artifact create", answered, func() (bool, bool) {
					select {
					case err := <-trace.err:
						t.Fatalf("hold generated artifact owner: %v", err)
					case owner = <-trace.held:
						return true, true
					default:
					}
					return false, false
				})
				if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
					t.Fatalf("artifact create answered before waiting on %s: status=%d body=%s", owner.LockKey(), answer.Code, answer.Body.String())
				}
				requireCreateWindowWithoutXID(t, holder, pid, owner)
				var artifacts int
				if err := holder.QueryRow(t.Context(), `select count(*) from artifacts where project_key = 'CREATE'`).Scan(&artifacts); err != nil || artifacts != 0 {
					t.Fatalf("artifacts visible before owner release=%d: %v", artifacts, err)
				}
				if err := holder.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				answer := testwait.Receive(t, "artifact create after generated owner release", answered)
				if answer.Code != http.StatusCreated {
					t.Fatalf("artifact create: status=%d body=%s", answer.Code, answer.Body.String())
				}
				uploaded := decodeBody[uploadedArtifact](t, answer)
				if uploaded.Artifact.ID != owner.Key || uploaded.Version.Number != 1 {
					t.Fatalf("uploaded artifact=%+v version=%+v, want held owner %s version 1", uploaded.Artifact, uploaded.Version, owner.LockKey())
				}
				requireCreatedProjectArtifactState(t, database, owner.Key, kind, baseline)
				if kind == "file" || kind == "image" {
					want := []byte{0, 1, 2}
					if kind == "image" {
						want = pngBytes("owner-first")
					}
					var content []byte
					if err := database.Pool.QueryRow(t.Context(), `select content from artifact_versions where artifact_id = $1 and number = 1`, owner.Key).Scan(&content); err != nil || !reflect.DeepEqual(content, want) {
						t.Fatalf("created %s content=%v, want %v: %v", kind, content, want, err)
					}
				}
			})
		}
	}
}

func requireCreatedProjectArtifactState(t *testing.T, database *store.Store, id, kind string, baseline int64) {
	t.Helper()
	var project, ref, storedKind, markdown string
	var issue, session *string
	var lastSeq, artifacts, versions, nodes int
	if err := database.Pool.QueryRow(t.Context(), `
		select a.project_key, a.ref_key, a.kind, a.issue_key, a.session_id, a.last_seq, coalesce(v.markdown, ''),
			(select count(*) from artifacts where project_key = 'CREATE'),
			(select count(*) from artifact_versions where artifact_id = a.id),
			(select count(*) from graph_nodes where kind = 'artifact' and id = a.ref_key and state = 'live')
		from artifacts a join artifact_versions v on v.artifact_id = a.id and v.number = 1 where a.id = $1
	`, id).Scan(&project, &ref, &storedKind, &issue, &session, &lastSeq, &markdown, &artifacts, &versions, &nodes); err != nil {
		t.Fatal(err)
	}
	if project != "CREATE" || !strings.HasPrefix(ref, "CREATE/notes-") || storedKind != kind || issue != nil || session != nil || lastSeq != 1 ||
		artifacts != 1 || versions != 1 || nodes != 1 || kind == "doc" && markdown != "Owner-first notes.\n" {
		t.Fatalf("artifact project=%q ref=%q kind=%q issue=%v session=%v seq=%d markdown=%q rows=%d/%d nodes=%d", project, ref, storedKind, issue, session, lastSeq, markdown, artifacts, versions, nodes)
	}
	var count, seq int
	var eventType string
	var eventIssue, eventProject, eventArtifact *string
	var payload []byte
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where id > $1`, baseline).Scan(&count); err != nil || count != 1 {
		t.Fatalf("new artifact event count=%d, want exactly one: %v", count, err)
	}
	if err := database.Pool.QueryRow(t.Context(), `
		select type, issue_key, project_key, artifact_id::text, seq, payload from events where id > $1
	`, baseline).Scan(&eventType, &eventIssue, &eventProject, &eventArtifact, &seq, &payload); err != nil {
		t.Fatal(err)
	}
	var created struct {
		Artifact model.Artifact `json:"artifact"`
	}
	if err := json.Unmarshal(payload, &created); err != nil {
		t.Fatal(err)
	}
	if eventType != "artifact.created" || eventIssue != nil || eventProject != nil || eventArtifact == nil || *eventArtifact != id || seq != 1 ||
		created.Artifact.ID != id || created.Artifact.RefKey != ref || created.Artifact.Project != project || created.Artifact.Kind != kind ||
		len(created.Artifact.Versions) != 1 || created.Artifact.Versions[0].Number != 1 {
		t.Fatalf("artifact event type=%q issue=%v project=%v artifact=%v seq=%d payload=%s", eventType, eventIssue, eventProject, eventArtifact, seq, payload)
	}
}

func TestProjectCreateAndPrecedingCutoverAcrossSupportedBuildsPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	t.Logf("preceding cutover source=%s (%s); successor pre-fix input=%s", sourceRollPrecedingCommit, sourceRollPrecedingRelease, sourceRollPreFixCommit)
	for _, precedingFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("preceding_first=%t", precedingFirst), func(t *testing.T) {
			setup, database, deps := newTestServer(t, testServerOptions{})
			createReferenceAPIProject(t, setup, "ALPHA")
			awaitSettledDocuments(t, database)
			var baseline int64
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&baseline); err != nil {
				t.Fatal(err)
			}
			gate := storetest.NewStatementGate()
			config := database.Pool.Config()
			config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, gate)
			handler, newPID := oneConnectionHandlerOn(t, deps, config)
			oldStore, oldPID := oneConnectionStoreOn(t, database.Pool.Config())
			resume := make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(resume) }) }
			testcleanup.Add(t, release)
			defer release()
			newRead, oldDDL := make(chan struct{}), make(chan struct{})
			if !precedingFirst {
				gate.Arm(func(data pgx.TraceQueryStartData) bool {
					return strings.Contains(data.SQL, "select member_kind from people") && strings.Contains(data.SQL, "for share")
				}, func(ctx context.Context, _ *pgx.Conn) {
					close(newRead)
					select {
					case <-resume:
					case <-ctx.Done():
					}
				})
			}
			ctx := testwait.Context(t)
			newAnswered := make(chan *httptest.ResponseRecorder, 1)
			oldAnswered := make(chan error, 1)
			startNew := func() {
				go func() {
					answer := httptest.NewRecorder()
					handler.ServeHTTP(answer, newDispatchRequest(t, http.MethodPost, "/api/v1/projects", map[string]string{
						"key": "CREATE", "name": "During the preceding cutover", "default_assignee": "alice",
					}, "alice").WithContext(ctx))
					newAnswered <- answer
				}()
			}
			startOld := func() {
				go func() {
					oldAnswered <- createRollPrecedingCutover(ctx, oldStore, func() {
						close(oldDDL)
						if precedingFirst {
							select {
							case <-resume:
							case <-ctx.Done():
							}
						}
					})
				}()
			}
			if precedingFirst {
				startOld()
				sourceRollAwaitMilestone(t, "the preceding cutover's AccessExclusive rank-table lock", oldDDL, oldAnswered)
				startNew()
				if answer, early := storetest.WaitForQueuedBehindBackend(t, database, oldPID, newPID, newAnswered); early {
					t.Fatalf("create answered before its initial rank read waited: status=%d body=%s", answer.Code, answer.Body.String())
				}
				requireCreateRollWaitState(t, database, newPID, false)
			} else {
				startNew()
				sourceRollAwaitMilestone(t, "create's completed rank existence read and owner take", newRead, newAnswered)
				requireCreateRollOwner(t, database, newPID, store.ProjectOwner("CREATE"))
				startOld()
				if err, early := storetest.WaitForQueuedBehindBackend(t, database, newPID, oldPID, oldAnswered); early {
					t.Fatalf("preceding cutover answered before waiting at DDL: %v", err)
				}
				requireCreateRollWaitState(t, database, oldPID, true)
			}
			release()
			answer := testwait.Receive(t, "create across the preceding cutover", newAnswered)
			if answer.Code != http.StatusCreated {
				t.Fatalf("create across cutover: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if err := testwait.Receive(t, "preceding cutover within its unchanged 500ms lock bound", oldAnswered); err != nil {
				t.Fatalf("preceding cutover: %v", err)
			}
			requireCreateRollCutoverState(t, database, baseline, precedingFirst)
		})
	}
}

func requireCreateRollWaitState(t *testing.T, database *store.Store, pid uint32, cutover bool) {
	t.Helper()
	var xid *string
	var permanent, owner, ddl bool
	if err := database.Pool.QueryRow(t.Context(), `
		select a.backend_xid::text,
			exists(select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'transactionid' and l.granted),
			exists(select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'advisory' and l.granted
				and l.database = (select oid from pg_database where datname = current_database()) and l.classid = $2::integer::oid),
			exists(select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'relation' and l.granted
				and l.database = (select oid from pg_database where datname = current_database())
				and l.relation = 'project_rank_orders'::regclass and l.mode = 'AccessExclusiveLock')
		from pg_stat_activity a where a.pid = $1 and a.datname = current_database()
	`, pid, store.OwnerLockNamespace).Scan(&xid, &permanent, &owner, &ddl); err != nil {
		t.Fatal(err)
	}
	if owner || ddl || !cutover && (xid != nil || permanent) {
		t.Fatalf("backend %d cutover=%t xid=%v permanent=%t owner=%t DDL=%t, want no owner/DDL and no create XID", pid, cutover, xid, permanent, owner, ddl)
	}
}

func createRollPrecedingCutover(ctx context.Context, database *store.Store, afterDDL func()) (err error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, int64(0x44414E4E4F554E43)); err != nil {
		return err
	}
	var made bool
	if err := tx.QueryRow(ctx, deliveryRankCutoverMade).Scan(&made); err != nil {
		return err
	}
	if made {
		return tx.Commit(ctx)
	}
	var previous string
	bound := &pgx.Batch{}
	bound.Queue(`select current_setting('lock_timeout')`).QueryRow(func(row pgx.Row) error { return row.Scan(&previous) })
	bound.Queue(`select set_config('lock_timeout', $1, true)`, deliveryRankCutoverLockWait)
	if err := tx.SendBatch(ctx, bound).Close(); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `alter table project_rank_orders alter column rank_order set default 'one_board_order'`); err != nil {
		return err
	}
	afterDDL()
	var admitted bool
	if err := tx.QueryRow(ctx, deliveryRankCutoverAdmitted).Scan(&admitted); err != nil {
		return err
	}
	s := &server{deps: Deps{Events: events.NewBroker()}}
	if !admitted {
		if err := widenAfterRollback(ctx, tx, ownerCutoverCommit); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return err
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	owners := make([]model.Event, len(projects))
	for index, key := range projects {
		owners[index] = projectOwner(key).event("project.updated", model.DeliveryRankCutoverActor, nil)
	}
	if err := s.deps.Events.LockOwners(ctx, tx, owners...); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update project_rank_orders set rank_order = 'one_board_order' where rank_order is distinct from 'one_board_order'`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into project_rank_orders (project_key, rank_order)
		select p.key, 'one_board_order' from projects p
		where not exists (select from project_rank_orders r where r.project_key = p.key)`); err != nil {
		return err
	}
	for index := range owners {
		project, err := s.loadProject(ctx, tx, projects[index])
		if err != nil {
			return err
		}
		owners[index].Payload = project
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for _, event := range owners {
			if err := s.deps.Events.QueueAppend(batch, event, func(model.Event) {}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, previous); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func requireCreateRollCutoverState(t *testing.T, database *store.Store, baseline int64, precedingFirst bool) {
	t.Helper()
	var rows, defaultValue, outcome string
	if err := database.Pool.QueryRow(t.Context(), `
		select (select string_agg(project_key || '=' || coalesce(rank_order, 'null'), ',' order by project_key) from project_rank_orders),
			(select pg_get_expr(d.adbin, d.adrelid) from pg_attrdef d join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
				where d.adrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order'),
			(select name || ':' || default_assignee || ':' || owner || ':' || next_number::text from projects where key = 'CREATE')
	`).Scan(&rows, &defaultValue, &outcome); err != nil {
		t.Fatal(err)
	}
	if rows != "ALPHA=one_board_order,CREATE=one_board_order" || defaultValue != "'one_board_order'::text" || outcome != "During the preceding cutover:alice:alice:1" {
		t.Fatalf("rank rows=%q default=%q created=%q", rows, defaultValue, outcome)
	}
	eventsRows, err := database.Pool.Query(t.Context(), `
		select project_key, type, seq, issue_key, artifact_id::text, payload->>'key', actor->>'id' from events where id > $1 order by id
	`, baseline)
	if err != nil {
		t.Fatal(err)
	}
	defer eventsRows.Close()
	var got []string
	for eventsRows.Next() {
		var project, eventType, payloadKey, actor string
		var seq int
		var issue, artifact *string
		if err := eventsRows.Scan(&project, &eventType, &seq, &issue, &artifact, &payloadKey, &actor); err != nil {
			t.Fatal(err)
		}
		if issue != nil || artifact != nil || payloadKey != project || eventType == "project.created" && actor != "alice" ||
			eventType == "project.updated" && actor != model.DeliveryRankCutoverActor.ID {
			t.Fatalf("cutover/create event project=%q type=%q issue=%v artifact=%v payload key=%q actor=%q", project, eventType, issue, artifact, payloadKey, actor)
		}
		got = append(got, fmt.Sprintf("%s:%s:%d", project, eventType, seq))
	}
	if err := eventsRows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"ALPHA:project.updated:2", "CREATE:project.created:1"}
	if !precedingFirst {
		want = []string{"CREATE:project.created:1", "ALPHA:project.updated:2", "CREATE:project.updated:2"}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("complete rolling event set=%v, want %v", got, want)
	}
}

func requireCreateWindowWithoutXID(t *testing.T, holder pgx.Tx, pid uint32, owner store.Owner) {
	t.Helper()
	var xid *string
	var permanent, target bool
	var held int
	if err := holder.QueryRow(t.Context(), `
		select a.backend_xid::text, exists (
			select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'transactionid' and l.granted
		), (select count(*) from pg_locks l where l.pid = pg_backend_pid() and l.locktype = 'advisory' and l.granted),
		exists (
			select 1 from pg_locks h join pg_locks w
			  on w.locktype = h.locktype and w.database = h.database
			 and w.classid = h.classid and w.objid = h.objid and w.objsubid = h.objsubid
			where h.pid = pg_backend_pid() and h.locktype = 'advisory' and h.granted
			  and h.mode = 'ExclusiveLock' and h.classid = ($2::bigint & 4294967295)::oid
			  and h.objid = (hashtext($3)::bigint & 4294967295)::oid and h.objsubid = 2
			  and h.database = (select oid from pg_database where datname = current_database())
			  and w.pid = a.pid and not w.granted
		)
		from pg_stat_activity a where a.pid = $1 and a.datname = current_database()
	`, pid, store.OwnerLockNamespace, owner.LockKey()).Scan(&xid, &permanent, &held, &target); err != nil {
		t.Fatalf("read create backend %d waiting on %s: %v", pid, owner.LockKey(), err)
	}
	if xid != nil || permanent {
		t.Fatalf("create backend %d waits with backend_xid=%v permanent transactionid=%t, want neither", pid, xid, permanent)
	}
	if held != 1 || !target {
		t.Fatalf("create backend %d target %s wait=%t, holder advisory locks=%d, want only that owner", pid, owner.LockKey(), target, held)
	}
}
