package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type goingSourceWriterKey struct{}

type goingSourceWriterTrace struct {
	began    chan uint32
	inserts  chan struct{}
	released chan struct{}
	release  func()
}

func newGoingSourceWriterTrace() *goingSourceWriterTrace {
	released := make(chan struct{})
	return &goingSourceWriterTrace{
		began:    make(chan uint32, 1),
		inserts:  make(chan struct{}, 1),
		released: released,
		release:  sync.OnceFunc(func() { close(released) }),
	}
}

func (trace *goingSourceWriterTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(goingSourceWriterKey{}) == nil {
		return ctx
	}
	select {
	case trace.began <- conn.PgConn().PID():
	default:
	}
	if strings.Contains(data.SQL, "insert into going_request_posts") {
		trace.inserts <- struct{}{}
		select {
		case <-trace.released:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*goingSourceWriterTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestGoingSourceWriterOrdersBothCommentsBeforeItsRequest: the writer locks the comments it names in the order of their
// ids, as every writer of their keys does, whatever order its hits name them in, and its request after both. A change of a
// comment's keys holds the comment FOR UPDATE and then takes the requests that name it, so another order could deadlock
// with one. An edit of an issue's comment changes no key, so the test takes that lock itself.
func TestGoingSourceWriterOrdersBothCommentsBeforeItsRequest(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"source_writer", "change_of_the_later_comment", "change_of_the_earlier_comment"} {
		t.Run(first+"_commits_first", func(t *testing.T) {
			ctx := testwait.Context(t)
			trace := newGoingSourceWriterTrace()
			rig := newPrivateProjectRig(t, testServerOptions{tracer: trace})
			issue := rig.issue(t, brokerTestProject, "An issue with two comments", nil)
			comment := func(body string) string {
				t.Helper()
				return createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}))
			}
			comments := []string{comment("One comment."), comment("Another comment.")}
			slices.Sort(comments)
			earlier, later := comments[0], comments[1]

			writerCtx := store.WithViewer(ctx, store.Viewer{Person: brokerTestPerson, Open: true, Sees: []string{brokerTestProject}})
			question, err := rig.served.recordGoingRequest(writerCtx, model.BrowserActor(brokerTestPerson), brokerTestProject, "Read both comments")
			if err != nil {
				t.Fatal(err)
			}
			var role string
			if err := rig.served.deps.Store.Pool.QueryRow(writerCtx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
				t.Fatalf("the source writer runs as %q (%v), want %s", role, err, store.RequestRole)
			}
			hits := []going.Hit{{Kind: "comment", ID: later}, {Kind: "comment", ID: earlier}}
			texts := map[string]going.Body{
				hits[0].Key(): {Passage: "The later comment."},
				hits[1].Key(): {Passage: "The earlier comment."},
			}
			startWriter := func() <-chan error {
				return startRemovalLockBackground(t, context.WithValue(writerCtx, goingSourceWriterKey{}, true), "the source writer", func(ctx context.Context) error {
					return rig.served.recordGoingSources(ctx, question.ID, hits, texts, nil)
				})
			}

			var written <-chan error
			if first == "source_writer" {
				written = startWriter()
				select {
				case <-trace.inserts:
				case err := <-written:
					t.Fatalf("the source writer returned before its INSERT: %v", err)
				case <-ctx.Done():
					t.Fatalf("wait for the source writer's INSERT: %v", ctx.Err())
				}
				for name, id := range map[string]string{"earlier": earlier, "later": later} {
					if !goingLockRefused(t, rig, "comments", "update", id) {
						t.Errorf("the source writer reached its INSERT without the %s comment", name)
					}
				}
				if !goingLockRefused(t, rig, "going_requests", "no key update", question.ID) {
					t.Error("the source writer reached its INSERT without its request")
				}
				if goingLockRefused(t, rig, "going_requests", "key share", question.ID) {
					t.Error("the source writer's lock on its request keeps a row that names the request from being written")
				}
				trace.release()
			} else {
				trace.release()
				changed := later
				if first == "change_of_the_earlier_comment" {
					changed = earlier
				}
				change := beginRemovalLockTx(t, ctx, rig.database)
				if _, err := change.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, changed); err != nil {
					t.Fatalf("hold the comment that changes: %v", err)
				}
				written = startWriter()
				writer := testwait.Receive(t, "the source writer's first statement", trace.began)
				if err, early := storetest.WaitForQueuedBehind(t, change, writer, written); early {
					t.Fatalf("the source writer returned %v before the change of a comment it names committed", err)
				}
				if goingLockRefused(t, rig, "going_requests", "update", question.ID) {
					t.Error("the source writer locked its request before both comments")
				}
				if changed == later {
					if !goingLockRefused(t, rig, "comments", "update", earlier) {
						t.Error("the source writer waits on the later comment without the earlier one")
					}
				} else {
					testwait.Until(t, "the later comment to stand free while the source writer waits on the earlier one", func() (bool, bool) {
						refused := goingLockRefused(t, rig, "comments", "update", later)
						return refused, !refused
					})
				}
				if err := change.Commit(ctx); err != nil {
					t.Fatalf("commit the change of the comment: %v", err)
				}
			}
			if err := testwait.Receive(t, "the source writer to commit", written); err != nil {
				t.Fatalf("the source writer: %v", err)
			}
		})
	}
}

func goingLockRefused(t *testing.T, rig *privateProjectRig, table, strength, id string) bool {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), fmt.Sprintf(`select 1 from %s where id = $1::uuid for %s nowait`, table, strength), id)
		return err
	})
	if err != nil && !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("lock %s %s for %s: %v", table, id, strength, err)
	}
	return err != nil
}
