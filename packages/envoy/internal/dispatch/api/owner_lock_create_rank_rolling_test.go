package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type createRankFirstLockTrace struct {
	key        string
	enabled    bool
	once       sync.Once
	paused     chan struct{}
	resume     chan struct{}
	deadlocked atomic.Bool
}

type createRankLockBatch struct{}

func (trace *createRankFirstLockTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (trace *createRankFirstLockTrace) note(err error) {
	if state := store.ReadSQLState(err); state.Is("40P01") {
		trace.deadlocked.Store(true)
	}
}

func (trace *createRankFirstLockTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	trace.note(data.Err)
}

func (trace *createRankFirstLockTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if !trace.enabled {
		return ctx
	}
	for _, query := range data.Batch.QueuedQueries {
		if strings.Contains(query.SQL, "pg_advisory_xact_lock(hashtext('issue-rank:'") {
			return context.WithValue(ctx, createRankLockBatch{}, true)
		}
		if !strings.Contains(query.SQL, "owner_lock") {
			continue
		}
		for _, arg := range query.Arguments {
			switch value := arg.(type) {
			case string:
				if value == "issue:"+trace.key {
					return context.WithValue(ctx, createRankLockBatch{}, true)
				}
			case []string:
				if slices.Contains(value, "issue:"+trace.key) {
					return context.WithValue(ctx, createRankLockBatch{}, true)
				}
			}
		}
	}
	return ctx
}

func (trace *createRankFirstLockTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	trace.note(data.Err)
}

func (trace *createRankFirstLockTrace) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	trace.note(data.Err)
	if ctx.Value(createRankLockBatch{}) == nil || data.Err != nil {
		return
	}
	trace.once.Do(func() {
		close(trace.paused)
		select {
		case <-trace.resume:
		case <-ctx.Done():
		}
	})
}

type createRankPatchAnswer struct {
	status int
	code   apicode.Code
	err    error
}

func createRankPrecedingPatch(ctx context.Context, s *server, request *http.Request, key string, input updateIssueInput) createRankPatchAnswer {
	writer, err := s.requestWriter(request.WithContext(ctx), nil)
	if err != nil {
		return createRankPatchAnswer{status: http.StatusUnauthorized, err: err}
	}
	if writer.callerProject != "" {
		return createRankPatchAnswer{err: fmt.Errorf("the preceding PATCH caller is restricted to %s", writer.callerProject)}
	}
	call := issueWriteCall{writer: writer, key: key, fields: input, outliving: ctx, adviceRoute: "PATCH /api/v1/issues/{key}"}
	viewer, err := s.viewerAt(ctx, writer.caller)
	if err != nil {
		return createRankPatchAnswer{err: err}
	}
	call.rankVisibility = access.VisibilityArgument(viewer)
	changed := 0
	for {
		_, err := createRankPrecedingWriteIssueAttempt(ctx, s, call)
		var contended *boardrank.Contended
		switch {
		case errors.As(err, &contended):
			if err := boardrank.WaitKey(ctx, s.deps.Store.Pool, contended); err != nil {
				return createRankPatchAnswer{status: http.StatusInternalServerError, err: err}
			}
		case errors.Is(err, boardrank.ErrPlanChanged):
			if changed++; changed == rankMoveAttempts {
				return createRankPatchAnswer{status: http.StatusConflict, err: rankPlacementChanged()}
			}
		default:
			if err == nil {
				return createRankPatchAnswer{status: http.StatusOK}
			}
			var refusal *apiError
			if errors.As(err, &refusal) && refusal.code == apicode.ParentInput {
				return createRankPatchAnswer{status: http.StatusBadRequest, code: refusal.code, err: err}
			}
			return createRankPatchAnswer{status: http.StatusInternalServerError, err: err}
		}
	}
}

func TestIssueCreatesBesidePrecedingParentRankPatchesPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2", "outage"} {
		for _, precedingFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/preceding_first=%t", version, precedingFirst), func(t *testing.T) {
				var database *store.Store
				var deps Deps
				var seed func(string) model.Issue
				var send func(http.Handler, context.Context) *httptest.ResponseRecorder
				project, title, markdown, status := "CREATE", "Rank-ordered issue", "The rank-ordered issue's specification.\n", http.StatusCreated
				if version == "outage" {
					rig := newOutageRig(t)
					database, deps, project, title, status = rig.database, rig.deps, brokerTestProject, "Legion outage 1", http.StatusOK
					markdown = fmt.Sprintf("Legion opened this outage for project %s. Its undelivered obligations are recorded in the comments until the outage ends.", project)
					seed = func(title string) model.Issue {
						return createdIssue(t, title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
							"project": project, "title": title, "spec": "Existing work.\n", "force": true,
						}))
					}
					send = func(handler http.Handler, ctx context.Context) *httptest.ResponseRecorder {
						request := rig.caller.presenting(t, http.MethodPost, rig.path, "daemon", outageJoin(1, 11, "A/x", "launch refused: no pod"))
						request.Header.Set(contracts.IdempotencyKeyHeader, "rolling-parent-rank-outage")
						answer := httptest.NewRecorder()
						handler.ServeHTTP(answer, request.WithContext(ctx))
						return answer
					}
				} else {
					var setup http.Handler
					setup, database, deps = newTestServer(t, testServerOptions{})
					createReferenceAPIProject(t, setup, project)
					seed = func(title string) model.Issue {
						return createdIssue(t, title, dispatchRequest(t, setup, http.MethodPost, "/api/v1/issues", map[string]any{
							"project": project, "title": title, "spec": "Existing work.\n", "force": true,
						}, "alice"))
					}
					send = func(handler http.Handler, ctx context.Context) *httptest.ResponseRecorder {
						answer := httptest.NewRecorder()
						handler.ServeHTTP(answer, newDispatchRequest(t, http.MethodPost, "/api/"+version+"/issues", map[string]any{
							"project": project, "title": title, "spec": markdown, "force": true,
						}, "alice").WithContext(ctx))
						return answer
					}
				}
				first, second, moved := seed("First rank anchor"), seed("Second rank anchor"), seed("Moved by preceding PATCH")
				if !(first.Rank < second.Rank && second.Rank < moved.Rank) {
					t.Fatalf("seeded ranks are not distinct: %s %s %s", first.Rank, second.Rank, moved.Rank)
				}
				key := project + "-4"
				parent, err := json.Marshal(key)
				if err != nil {
					t.Fatal(err)
				}
				input := updateIssueInput{Parent: parent, Rank: &rankInput{After: &first.Key, Before: &second.Key}}
				trace := &createRankFirstLockTrace{key: key, enabled: !precedingFirst, paused: make(chan struct{}), resume: make(chan struct{})}
				newConfig := database.Pool.Config()
				if newConfig.ConnConfig.Tracer == nil {
					newConfig.ConnConfig.Tracer = trace
				} else {
					newConfig.ConnConfig.Tracer = multitracer.New(newConfig.ConnConfig.Tracer, trace)
				}
				handler, newPID := oneConnectionHandlerOn(t, deps, newConfig)
				oldTrace := &sourceRollTrace{StatementGate: storetest.NewStatementGate()}
				oldConfig := database.Pool.Config()
				if oldConfig.ConnConfig.Tracer == nil {
					oldConfig.ConnConfig.Tracer = oldTrace
				} else {
					oldConfig.ConnConfig.Tracer = multitracer.New(oldConfig.ConnConfig.Tracer, oldTrace)
				}
				oldStore, oldPID := oneConnectionStoreOn(t, oldConfig)
				oldDeps := deps
				oldDeps.Store, oldDeps.Notices = oldStore, nil
				oldServer := register(http.NewServeMux(), t.Context(), oldDeps)
				testcleanup.Add(t, oldServer.waitBackground)
				ctx, cancel := context.WithCancel(testwait.Context(t))
				request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+moved.Key, input, "alice").WithContext(ctx)
				planned, err := boardrank.PlanMove(ctx, database.Pool, nil, moved.Key, input.Rank.After, input.Rank.Before)
				if err != nil || planned.Equal || planned.After == nil || planned.Before == nil || planned.After.Rank == planned.Before.Rank {
					t.Fatalf("preceding PATCH must plan a genuinely non-equal move: %+v, %v", planned, err)
				}
				awaitSettledDocuments(t, database)
				if err := database.Pool.QueryRow(ctx, `select last_seq from issues where key = $1`, moved.Key).Scan(&moved.LastSeq); err != nil {
					t.Fatal(err)
				}
				var baseline int64
				if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&baseline); err != nil {
					t.Fatal(err)
				}
				oldAtRank, oldResume := make(chan struct{}), make(chan struct{})
				releaseOld := sync.OnceFunc(func() { close(oldResume) })
				releaseNew := sync.OnceFunc(func() { close(trace.resume) })
				oldAnswered, newAnswered := make(chan createRankPatchAnswer, 1), make(chan *httptest.ResponseRecorder, 1)
				oldFinished, newFinished := make(chan struct{}), make(chan struct{})
				oldStarted, newStarted := false, false
				t.Cleanup(func() {
					cancel()
					releaseOld()
					releaseNew()
					if oldStarted {
						testwait.Receive(t, "the preceding parent/rank PATCH to stop", oldFinished)
					}
					if newStarted {
						testwait.Receive(t, "the rank-ordered create to stop", newFinished)
					}
				})
				oldTrace.Arm(func(data pgx.TraceQueryStartData) bool {
					return precedingFirst && data.SQL == issuePriorityStandingQuery
				}, func(ctx context.Context, _ *pgx.Conn) {
					close(oldAtRank)
					select {
					case <-oldResume:
					case <-ctx.Done():
					}
				})
				startOld := func() {
					oldStarted = true
					go func() {
						defer close(oldFinished)
						oldAnswered <- createRankPrecedingPatch(ctx, oldServer, request, moved.Key, input)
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
					sourceRollAwaitMilestone(t, "preceding PATCH after rank and before parent-owner validation", oldAtRank, oldAnswered)
					startNew()
					if answer, early := storetest.WaitForQueuedBehindBackend(t, database, oldPID, newPID, newAnswered); early {
						t.Fatalf("create answered before the preceding PATCH's rank lock: %d %s", answer.Code, answer.Body.String())
					}
					requireCreateRankWait(t, database, newPID, project, key)
					releaseOld()
				} else {
					startNew()
					sourceRollAwaitMilestone(t, "create between its rank and predicted-owner acquisitions", trace.paused, newAnswered)
					startOld()
					if answer, early := storetest.WaitForQueuedBehindBackend(t, database, newPID, oldPID, oldAnswered); early {
						t.Fatalf("preceding parent/rank PATCH answered before queuing: %+v", answer)
					}
					requireCreateRankWait(t, database, oldPID, project, key)
					releaseNew()
				}
				oldAnswer := testwait.Receive(t, "the preceding parent/rank PATCH result", oldAnswered)
				if precedingFirst {
					if oldAnswer.status != http.StatusBadRequest || oldAnswer.code != apicode.ParentInput || oldAnswer.err == nil || oldAnswer.err.Error() != parentNotFound(key).Error() {
						t.Fatalf("preceding PATCH before parent exists: %+v, want its unchanged 400 PARENT_INPUT", oldAnswer)
					}
				} else if oldAnswer.status != http.StatusOK || oldAnswer.err != nil {
					t.Fatalf("preceding PATCH after create: %+v, want success without a deadlock retry", oldAnswer)
				}
				newAnswer := testwait.Receive(t, "the rank-ordered issue create", newAnswered)
				if newAnswer.Code != status {
					t.Fatalf("rank-ordered create: %d %s, want %d", newAnswer.Code, newAnswer.Body.String(), status)
				}
				if trace.deadlocked.Load() || oldTrace.deadlocked.Load() {
					t.Fatalf("rank-order repair observed a deadlock: create=%t preceding PATCH=%t", trace.deadlocked.Load(), oldTrace.deadlocked.Load())
				}
				if precedingFirst {
					requireCreateRankState(t, database, baseline, project, title, markdown, key, first, second, moved, version == "outage", false)
					if repeated := createRankPrecedingPatch(ctx, oldServer, request, moved.Key, input); repeated.status != http.StatusOK || repeated.err != nil {
						t.Fatalf("preceding parent/rank PATCH after create repeat: %+v", repeated)
					}
				}
				requireCreateRankState(t, database, baseline, project, title, markdown, key, first, second, moved, version == "outage", true)
			})
		}
	}
}

func requireCreateRankWait(t *testing.T, database *store.Store, pid uint32, project, key string) {
	t.Helper()
	var xid *string
	var permanent, rankWait, ownerHeld bool
	if err := database.Pool.QueryRow(t.Context(), `
		select a.backend_xid::text,
			exists (select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'transactionid' and l.granted),
			exists (select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'advisory' and not l.granted
				and l.mode = 'ExclusiveLock' and l.objsubid = 1
				and l.database = (select oid from pg_database where datname = current_database())
				and l.classid = ((hashtext('issue-rank:' || $2)::bigint >> 32) & 4294967295)::oid
				and l.objid = (hashtext('issue-rank:' || $2)::bigint & 4294967295)::oid),
			exists (select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'advisory' and l.granted
				and l.objsubid = 2 and l.classid = $4::integer::oid
				and l.database = (select oid from pg_database where datname = current_database())
				and l.objid = (hashtext('issue:' || $3)::bigint & 4294967295)::oid)
		from pg_stat_activity a where a.pid = $1 and a.datname = current_database()
	`, pid, project, key, store.OwnerLockNamespace).Scan(&xid, &permanent, &rankWait, &ownerHeld); err != nil {
		t.Fatal(err)
	}
	if xid != nil || permanent || !rankWait || ownerHeld {
		t.Errorf("backend %d must wait on rank before predicted issue owner: xid=%v permanent=%t rank wait=%t predicted owner held=%t", pid, xid, permanent, rankWait, ownerHeld)
	}
}

func requireCreateRankState(t *testing.T, database *store.Store, baseline int64, project, title, markdown, key string, first, second, moved model.Issue, outage, patched bool) {
	t.Helper()
	wantRank := rank.Between(moved.Rank, "")
	var createdTitle, createdProject, createdStatus, createdRank, spec, artifact, ref string
	var number, next, issues, artifacts, versions, nodes int
	if err := database.Pool.QueryRow(t.Context(), `select i.title, i.project_key, i.status, i.rank, i.number, p.next_number,
		a.id::text, a.ref_key, v.markdown,
		(select count(*) from issues where project_key = $2),
		(select count(*) from artifacts where project_key = $2),
		(select count(*) from artifact_versions where artifact_id = a.id),
		(select count(*) from graph_nodes where (kind = 'issue' and id = i.key or kind = 'artifact' and id = a.ref_key) and state = 'live')
		from issues i join projects p on p.key = i.project_key
		join artifacts a on a.issue_key = i.key and a.is_primary
		join artifact_versions v on v.artifact_id = a.id and v.number = 1 where i.key = $1`, key, project).Scan(
		&createdTitle, &createdProject, &createdStatus, &createdRank, &number, &next, &artifact, &ref, &spec, &issues, &artifacts, &versions, &nodes); err != nil {
		t.Fatal(err)
	}
	if createdTitle != title || createdProject != project || createdStatus != "triage" || createdRank != wantRank || number != 4 || next != 5 ||
		artifact == "" || ref != key+"/spec" || strings.TrimSpace(spec) != strings.TrimSpace(markdown) || issues != 4 || artifacts != 4 || versions != 1 || nodes != 2 {
		t.Fatalf("rank-ordered create state: title=%q project=%q status=%q rank=%q want=%q number=%d next=%d artifact=%s ref=%s spec=%q rows=%d/%d versions=%d nodes=%d",
			createdTitle, createdProject, createdStatus, createdRank, wantRank, number, next, artifact, ref, spec, issues, artifacts, versions, nodes)
	}
	var movedRank string
	var parent *string
	if err := database.Pool.QueryRow(t.Context(), `select rank, parent_key from issues where key = $1`, moved.Key).Scan(&movedRank, &parent); err != nil {
		t.Fatal(err)
	}
	if patched {
		if movedRank != rank.Between(first.Rank, second.Rank) || parent == nil || *parent != key {
			t.Fatalf("preceding PATCH stored rank=%s parent=%v, want rank=%s parent=%s", movedRank, parent, rank.Between(first.Rank, second.Rank), key)
		}
	} else if movedRank != moved.Rank || parent != nil {
		t.Fatalf("refused preceding PATCH changed rank=%s parent=%v", movedRank, parent)
	}
	rows, err := database.Pool.Query(t.Context(), `select issue_key, artifact_id::text, project_key, type, seq, actor, payload from events where id > $1 order by id`, baseline)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	types := []string{}
	createdSeq, movedSeq := 0, moved.LastSeq
	for rows.Next() {
		var issue string
		var artifactOwner, projectOwner *string
		var kind string
		var seq int
		var actor model.Actor
		var actorJSON, payload []byte
		if err := rows.Scan(&issue, &artifactOwner, &projectOwner, &kind, &seq, &actorJSON, &payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(actorJSON, &actor); err != nil {
			t.Fatal(err)
		}
		if artifactOwner != nil || projectOwner != nil {
			t.Fatalf("rolling event has unexpected artifact/project owner: %v/%v", artifactOwner, projectOwner)
		}
		types = append(types, kind)
		if issue == key {
			createdSeq++
			if seq != createdSeq {
				t.Fatalf("created issue event sequence=%d, want %d", seq, createdSeq)
			}
		} else if issue == moved.Key {
			movedSeq++
			if seq != movedSeq {
				t.Fatalf("moved issue event sequence=%d, want %d", seq, movedSeq)
			}
		} else {
			t.Fatalf("unexpected rolling event owner %s", issue)
		}
		switch kind {
		case "issue.created":
			var body model.IssueEventPayload
			if err := json.Unmarshal(payload, &body); err != nil || issue != key || body.Key != key || body.Title != title || body.Project != project || body.Rank != wantRank || body.PrimaryArtifactID != artifact {
				t.Fatalf("rank-ordered issue.created payload=%s error=%v", payload, err)
			}
			wantActor := model.Actor{Kind: "user", ID: "alice"}
			if outage {
				wantActor = model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + project}
			}
			if actor.Kind != wantActor.Kind || actor.ID != wantActor.ID {
				t.Fatalf("create event actor=%+v want=%+v", actor, wantActor)
			}
		case "comment.created":
			var body map[string]any
			if err := json.Unmarshal(payload, &body); err != nil || issue != key || !outage || !strings.Contains(string(payload), "launch refused: no pod") {
				t.Fatalf("outage comment event=%s error=%v", payload, err)
			}
		case "issue.updated":
			var body model.IssueEventPayload
			if err := json.Unmarshal(payload, &body); err != nil || issue != moved.Key || body.Key != moved.Key || body.Rank != movedRank || body.Parent == nil || *body.Parent != key ||
				!reflect.DeepEqual(body.Changed, []string{"rank", "parent"}) || !reflect.DeepEqual(body.Ancestors, []string{key}) || actor.Kind != "user" || actor.ID != "alice" {
				t.Fatalf("preceding PATCH issue.updated payload=%s actor=%s error=%v", payload, actorJSON, err)
			}
		case contracts.DispatchChildAdded:
			var body map[string]string
			if err := json.Unmarshal(payload, &body); err != nil || issue != key || len(body) != 1 || body[contracts.DispatchChildKeyField] != moved.Key || actor.Kind != "user" || actor.ID != "alice" {
				t.Fatalf("preceding PATCH child event payload=%s actor=%s error=%v", payload, actorJSON, err)
			}
		default:
			t.Fatalf("unexpected rolling event type %s", kind)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	wantTypes := []string{"issue.created"}
	if outage {
		wantTypes = append(wantTypes, "comment.created")
		var mappings, effects, comments int
		if err := database.Pool.QueryRow(t.Context(), `select
			(select count(*) from core_outage_items where project = $1 and item = 1 and dispatch_issue = $2 and not ended),
			(select count(*) from core_outage_effects where project = $1 and item = 1 and effect = 11),
			(select count(*) from comments where issue_key = $2 and body like '%launch refused: no pod%')`, project, key).Scan(&mappings, &effects, &comments); err != nil || mappings != 1 || effects != 1 || comments != 1 {
			t.Fatalf("rank-ordered outage mapping/effect/comment=%d/%d/%d error=%v", mappings, effects, comments, err)
		}
	}
	if patched {
		wantTypes = append(wantTypes, "issue.updated", contracts.DispatchChildAdded)
	}
	if !slices.Equal(types, wantTypes) {
		t.Fatalf("complete rank/PATCH rolling events=%v, want %v", types, wantTypes)
	}
}
