package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type goingSourceLockOperation int

const (
	goingSourceLockWriter goingSourceLockOperation = iota + 1
	goingSourceLockEditor
)

type goingSourceLockTrace struct {
	mu            sync.Mutex
	insertArmed   bool
	commitArmed   bool
	writerPID     uint32
	editorPID     uint32
	editorChanged bool
	insertReached chan uint32
	commitReached chan uint32
	insertRelease chan struct{}
	commitRelease chan struct{}
	insertOnce    sync.Once
	commitOnce    sync.Once
}

func newGoingSourceLockTrace() *goingSourceLockTrace {
	return &goingSourceLockTrace{
		insertReached: make(chan uint32, 1), commitReached: make(chan uint32, 1),
		insertRelease: make(chan struct{}), commitRelease: make(chan struct{}),
	}
}

func (trace *goingSourceLockTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	op, _ := ctx.Value(goingSourceLockOperation(0)).(goingSourceLockOperation)
	trace.mu.Lock()
	if op == goingSourceLockWriter {
		trace.writerPID = conn.PgConn().PID()
	} else if op == goingSourceLockEditor {
		trace.editorPID = conn.PgConn().PID()
	}
	if op == goingSourceLockEditor && strings.Contains(data.SQL, "update comments set body") {
		trace.editorChanged = true
	}
	insert := op == goingSourceLockWriter && trace.insertArmed && strings.Contains(data.SQL, "insert into going_request_posts")
	commit := op == goingSourceLockEditor && trace.editorChanged && trace.commitArmed && strings.EqualFold(strings.TrimSpace(data.SQL), "commit")
	if insert {
		trace.insertArmed = false
	}
	if commit {
		trace.commitArmed = false
	}
	trace.mu.Unlock()
	if insert {
		trace.insertReached <- conn.PgConn().PID()
		select {
		case <-trace.insertRelease:
		case <-ctx.Done():
		}
	}
	if commit {
		trace.commitReached <- conn.PgConn().PID()
		select {
		case <-trace.commitRelease:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*goingSourceLockTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *goingSourceLockTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements, _ := store.CallersStatements(data.Batch)
	for _, statement := range statements {
		ctx = trace.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: statement.SQL, Args: statement.Arguments})
	}
	return ctx
}

func (*goingSourceLockTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*goingSourceLockTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (trace *goingSourceLockTrace) releaseInsert() {
	trace.insertOnce.Do(func() { close(trace.insertRelease) })
}

func (trace *goingSourceLockTrace) releaseCommit() {
	trace.commitOnce.Do(func() { close(trace.commitRelease) })
}

func (trace *goingSourceLockTrace) pids() (uint32, uint32) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.writerPID, trace.editorPID
}

func TestGoingSourceWriterOrdersBothCommentsBeforeItsRequest(t *testing.T) {
	t.Parallel()
	for _, editFirst := range []bool{false, true} {
		name := "source_writer_commits_first"
		if editFirst {
			name = "comment_edit_commits_first"
		}
		t.Run(name, func(t *testing.T) {
			trace := newGoingSourceLockTrace()
			rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory(), tracer: trace})
			const person = "going-lock-writer@example.com"
			seedMember(t, rig.database, rig.deps, person, "full", "")
			file := uploadConversationFile(t, rig, person, "going-lock-order.txt", "Two comments on one conversation file.")
			first := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/comments", map[string]any{"body": "The earlier public comment."}, person))
			second := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/comments", map[string]any{"body": "The later public comment."}, person))
			seedExec(t, rig.database, "order the two comment sources", `update comments set created_at = case id
				when $1::uuid then '2026-01-01 00:00:00+00'::timestamptz
				else '2026-01-01 00:00:01+00'::timestamptz end where id = any($2::uuid[])`, first, []string{first, second})
			seedMember(t, rig.database, rig.deps, person, "restricted", privateTestProject)
			minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
				"name": "Going lock order editor", "scopes": []string{model.ScopePerson}, "projects": []string{privateTestProject},
			}, person)
			requireTaken(t, "mint the private comment editor", minted, http.StatusCreated)
			token := decodeBody[agentTokenResponse](t, minted).Token
			seedMember(t, rig.database, rig.deps, person, "full", "")
			rig.makePrivate(t)

			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			defer trace.releaseInsert()
			defer trace.releaseCommit()
			writerCtx := store.WithViewer(ctx, store.Viewer{Person: person, Open: true, Sees: []string{brokerTestProject, privateTestProject}})
			question, err := rig.served.recordGoingRequest(writerCtx, model.BrowserActor(person), brokerTestProject, "Read both comments")
			if err != nil {
				t.Fatal(err)
			}
			hits := []going.Hit{{Kind: "comment", ID: second}, {Kind: "comment", ID: first}}
			texts := map[string]going.Body{
				hits[0].Key(): {Passage: "The later public comment."},
				hits[1].Key(): {Passage: "The earlier public comment."},
			}
			if err := rig.served.recordGoingSources(writerCtx, question.ID, hits, texts); err != nil {
				t.Fatalf("seed the existing source and post rows: %v", err)
			}
			var role string
			var canLock bool
			if err := rig.served.deps.Store.Pool.QueryRow(writerCtx, `select current_user::text,
				has_table_privilege(current_user, 'public.going_requests', 'UPDATE')`).Scan(&role, &canLock); err != nil || role != store.RequestRole || !canLock {
				t.Fatalf("request-row lock privilege: role=%q update=%t error=%v", role, canLock, err)
			}
			writerCtx = context.WithValue(writerCtx, goingSourceLockOperation(0), goingSourceLockWriter)
			editCtx := context.WithValue(ctx, goingSourceLockOperation(0), goingSourceLockEditor)
			request := httptest.NewRequest(http.MethodPatch, "/api/v1/comments/"+second,
				bytes.NewBufferString(`{"body":"The private replacement comment."}`)).WithContext(editCtx)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+token)
			written := make(chan error, 1)
			edited := make(chan *httptest.ResponseRecorder, 1)
			write := func() {
				go func() { written <- rig.served.recordGoingSources(writerCtx, question.ID, hits, texts) }()
			}
			edit := func() {
				go func() {
					response := httptest.NewRecorder()
					rig.handler.ServeHTTP(response, request)
					edited <- response
				}()
			}
			trace.mu.Lock()
			trace.insertArmed, trace.commitArmed = true, editFirst
			trace.mu.Unlock()
			if editFirst {
				edit()
				testwait.Until(t, "the real comment edit to stand before commit", func() (string, bool) {
					select {
					case pid := <-trace.commitReached:
						return "edit commit", pid != 0
					case response := <-edited:
						t.Fatalf("comment edit answered before its commit barrier: %d %s", response.Code, response.Body)
					default:
					}
					return "edit is running", false
				})
				write()
				testwait.Until(t, "the source writer to wait on the edited comment before INSERT", func() (string, bool) {
					select {
					case <-trace.insertReached:
						t.Fatal("source writer reached INSERT before locking both comment sources; the edit has not committed")
					case err := <-written:
						t.Fatalf("source writer returned before the edited source committed: %v", err)
					default:
					}
					writer, editor := trace.pids()
					return "source lock wait", goingSourceBlockedBy(t, rig, writer, editor)
				})
				requireGoingSourceHeld(t, rig, first)
				trace.releaseCommit()
				requireTaken(t, "commit the private comment edit", testwait.Receive(t, "the comment edit's HTTP answer", edited), http.StatusOK)
				testwait.Receive(t, "the source writer's INSERT after the comment edit", trace.insertReached)
				requireGoingRequestHeld(t, rig, question.ID)
				trace.releaseInsert()
				if err := testwait.Receive(t, "the source writer to commit after the comment edit", written); err != nil {
					t.Fatalf("source writer after the edit: %v", err)
				}
			} else {
				write()
				testwait.Until(t, "the source writer to reach INSERT", func() (string, bool) {
					select {
					case pid := <-trace.insertReached:
						return "source INSERT", pid != 0
					case err := <-written:
						t.Fatalf("source writer returned before INSERT: %v", err)
					default:
					}
					return "source writer is running", false
				})
				requireGoingSourceHeld(t, rig, first)
				requireGoingSourceHeld(t, rig, second)
				requireGoingRequestHeld(t, rig, question.ID)
				edit()
				testwait.Until(t, "the comment edit to wait on the source writer", func() (string, bool) {
					select {
					case response := <-edited:
						t.Fatalf("comment edit passed the source writer before its commit: %d %s", response.Code, response.Body)
					default:
					}
					writer, editor := trace.pids()
					return "comment source wait", goingSourceBlockedBy(t, rig, editor, writer)
				})
				trace.releaseInsert()
				if err := testwait.Receive(t, "the source writer to commit before the comment edit", written); err != nil {
					t.Fatalf("source writer before the edit: %v", err)
				}
				requireTaken(t, "commit the comment edit after the source writer", testwait.Receive(t, "the comment edit's HTTP answer", edited), http.StatusOK)
			}
			requireGoingSourceSnapshots(t, rig, question.ID, first, second, editFirst)
		})
	}
}

func goingSourceBlockedBy(t *testing.T, rig *privateProjectRig, waiter, holder uint32) bool {
	t.Helper()
	if waiter == 0 || holder == 0 {
		return false
	}
	var blocked bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select $1::integer = any(pg_blocking_pids($2::integer))`, int64(holder), int64(waiter)).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	return blocked
}

func requireGoingSourceHeld(t *testing.T, rig *privateProjectRig, comment string) {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	_, err = tx.Exec(t.Context(), `select 1 from comments where id=$1::uuid for update nowait`, comment)
	var postgres *pgconn.PgError
	if !errors.As(err, &postgres) || postgres.Code != "55P03" {
		t.Fatalf("comment %s was not locked before the request/INSERT boundary: %v", comment, err)
	}
}

func requireGoingRequestHeld(t *testing.T, rig *privateProjectRig, request string) {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `select 1 from going_requests where id=$1::uuid for key share nowait`, request); err != nil {
		t.Fatalf("request %s blocks KEY SHARE; its prelock is stronger than FOR NO KEY UPDATE: %v", request, err)
	}
	_, err = tx.Exec(t.Context(), `select 1 from going_requests where id=$1::uuid for no key update nowait`, request)
	var postgres *pgconn.PgError
	if !errors.As(err, &postgres) || postgres.Code != "55P03" {
		t.Fatalf("request %s was not locked FOR NO KEY UPDATE before INSERT: %v", request, err)
	}
}

func requireGoingSourceSnapshots(t *testing.T, rig *privateProjectRig, request, first, second string, editFirst bool) {
	t.Helper()
	for _, table := range []string{"going_request_sources", "going_request_posts", "going_requests"} {
		metadata, err := store.RowSecurityMetadataFor(store.RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		stored, expected := make([]string, len(metadata.Columns)), make([]string, len(metadata.Columns))
		for index, column := range metadata.Columns {
			stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
			expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
		}
		id := "request_id"
		want := 2
		if table == "going_request_posts" {
			want = 4
		} else if table == "going_requests" {
			id, want = "id", 1
		}
		var total, wrong, incomplete int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*),
			count(*) filter (where row(`+strings.Join(stored, ", ")+`) is distinct from
				(select row(`+strings.Join(expected, ", ")+`) from (`+metadata.ExpectedKeys+`) k)),
			count(*) filter (where (`+metadata.Complete+`) is not true)
			from public.`+table+` t where `+id+`=$1::uuid`, request).Scan(&total, &wrong, &incomplete); err != nil || total != want || wrong != 0 || incomplete != 0 {
			t.Errorf("%s final keys: rows=%d mismatches=%d incomplete=%d error=%v; want %d complete canonical rows", table, total, wrong, incomplete, err, want)
		}
	}
	for _, table := range []string{"going_request_sources", "going_request_posts"} {
		identity := "item_id"
		if table == "going_request_posts" {
			identity = "comment_id::text"
		}
		for _, comment := range []string{first, second} {
			var copies, live int
			if err := rig.database.Pool.QueryRow(t.Context(), `select
				count(*) filter (where $3::text=any(copied_project_keys)),
				count(*) filter (where $3::text=any(target_project_keys))
				from public.`+table+` where request_id=$1::uuid and `+identity+`=$2`, request, comment, privateTestProject).Scan(&copies, &live); err != nil {
				t.Fatal(err)
			}
			wantCopies, wantLive := 0, 0
			if comment == second {
				wantLive = 1
				if table == "going_request_posts" {
					wantLive = 2
					if editFirst {
						wantCopies = 1
					}
				}
			}
			if copies != wantCopies || live != wantLive {
				t.Errorf("%s comment %s: private copies=%d live=%d; want copies=%d live=%d", table, comment, copies, live, wantCopies, wantLive)
			}
		}
	}
	var project string
	var copied []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select project_key, copied_project_keys from going_requests where id=$1::uuid`, request).Scan(&project, &copied); err != nil || project != brokerTestProject || !slices.Contains(copied, privateTestProject) {
		t.Errorf("request retains current source restriction: project=%q copied=%v error=%v", project, copied, err)
	}
}
