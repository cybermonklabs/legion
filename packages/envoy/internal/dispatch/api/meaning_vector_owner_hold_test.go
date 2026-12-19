package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// meaningSourceWrite is a route whose write runs a meaning vector trigger: what it writes, set up
// on issue, as the owner's kind and id (store.MeaningVectorOwnerKey), the embeddings row the write
// changes, and the request.
type meaningSourceWrite struct {
	name    string
	prepare func(t *testing.T, handler http.Handler, database *store.Store, issue string) (kind, owner, row string, request *http.Request)
}

// meaningSourceWrites are the three request writes that hold a meaning vector owner before their
// transaction: an issue's title, a comment's delete and a message's delete, each of whose source
// rows is given a vector.
var meaningSourceWrites = []meaningSourceWrite{
	{name: "issue title", prepare: func(t *testing.T, _ http.Handler, database *store.Store, issue string) (string, string, string, *http.Request) {
		seedUnlabelledIssueVector(t, database, issue)
		return "issue", issue, issue, newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"title": "After the hold"}, "alice")
	}},
	{name: "comment delete", prepare: func(t *testing.T, handler http.Handler, database *store.Store, issue string) (string, string, string, *http.Request) {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment to delete."}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("post the comment: %d %s", created.Code, created.Body.String())
		}
		id := decodeBody[struct {
			ID string `json:"id"`
		}](t, created).ID
		row := seedMeaningWindow(t, database, "comment_block", "comment/"+id)
		return "comment_block", "comment/" + id, row, newDispatchRequest(t, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice")
	}},
	{name: "message delete", prepare: func(t *testing.T, handler http.Handler, database *store.Store, issue string) (string, string, string, *http.Request) {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A message to delete."}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("post the message: %d %s", created.Code, created.Body.String())
		}
		id := decodeBody[struct {
			ID string `json:"id"`
		}](t, created).ID
		row := seedMeaningWindow(t, database, "message_block", "message/"+id)
		return "message_block", "message/" + id, row, newDispatchRequest(t, http.MethodDelete, "/api/v1/messages/"+id, nil, "alice")
	}},
}

// seedMeaningWindow writes a window of owner holding a vector, as the block index and the queue
// leave one, and answers its id.
func seedMeaningWindow(t *testing.T, database *store.Store, kind, owner string) string {
	t.Helper()
	id := owner + "#w1"
	if _, err := database.Pool.Exec(context.Background(), `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ($1, $2, 'A window', 'h1', 'h1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'first', now())
		on conflict (kind, id) do nothing`, kind, id); err != nil {
		t.Fatalf("seed the window %s: %v", id, err)
	}
	return id
}

// seedUnlabelledIssueVector gives issue's embeddings row a vector and no project, as a row stored
// before 20261109120000 that the project-key fill has not reached holds, and empties
// meaning_vectors, as store's seedMeaningSource does: the title write's upsert labels the row
// (project_key = excluded.project_key), which runs the vector trigger, its owner key and its copy
// into the project's partition, or, for a project with none of its own attached, an owner repair
// queued in its place (migration 20261216010614).
func seedUnlabelledIssueVector(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	for _, sql := range []string{
		`update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
			embedded_hash = content_hash, model = 'first', embedded_at = now() where kind = 'issue' and id = $1`,
		`update embeddings set project_key = null where kind = 'issue' and id = $1`,
	} {
		if _, err := database.Pool.Exec(context.Background(), sql, issue); err != nil {
			t.Fatalf("seed the issue's vector: %v", err)
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `truncate meaning_vectors`); err != nil {
		t.Fatal(err)
	}
}

// recordWriteTransactions makes every statement that writes embeddings in database record its
// backend and its virtual transaction, which writeTransactionsOf reads.
func recordWriteTransactions(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create table meaning_write_transactions (pid int, vxid text);
		create function record_meaning_write_transaction() returns trigger language plpgsql as $$
		begin
			insert into meaning_write_transactions
			select pg_backend_pid(), virtualtransaction from pg_locks
			 where pid = pg_backend_pid() and locktype = 'virtualxid' and granted limit 1;
			return null;
		end $$;
		create trigger record_meaning_write_transaction after insert or update or delete on embeddings
		for each statement execute function record_meaning_write_transaction();`); err != nil {
		t.Fatalf("record the writes' transactions: %v", err)
	}
}

func writeTransactionsOf(t *testing.T, database *store.Store, pid uint32) []string {
	t.Helper()
	var vxids []string
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(array_agg(distinct vxid), '{}') from meaning_write_transactions where pid = $1`,
		int32(pid)).Scan(&vxids); err != nil {
		t.Fatal(err)
	}
	return vxids
}

// Each request write that runs a meaning vector trigger holds the owner's key and the source rows it
// writes before its transaction begins. Beside a holder of the key (the fill, or an owner repair) or
// of the rows FOR SHARE (an owner repair of a build before 20261215120225), held 6 s: the request
// waits on its own backend with no transaction open five seconds or more, its wait and its write
// carry different virtual transactions, and it writes once the holder lets go. A request whose
// context ends during the wait answers, and leaves no lock and no open transaction.
func TestAMeaningVectorSourceWriteWaitsForItsOwnerBeforeItsTransaction(t *testing.T) {
	t.Parallel()
	for _, write := range meaningSourceWrites {
		for _, holding := range []string{"owner key", "row for share"} {
			for _, end := range []string{"release", "cancel"} {
				t.Run(write.name+", "+holding+", "+end, func(t *testing.T) {
					t.Parallel()
					handler, database, deps := newTestServer(t, testServerOptions{})
					issue := createInteractionIssue(t, handler, "MVOH", "Before the hold", "A spec.\n")
					kind, owner, row, request := write.prepare(t, handler, database, issue.Key)
					recordWriteTransactions(t, database)
					callStore, pid := oneConnectionStore(t, deps)
					callDeps := deps
					callDeps.Store = callStore
					callHandler := http.NewServeMux()
					testcleanup.Add(t, Register(callHandler, t.Context(), callDeps).Wait)
					ctx := context.Background()
					holder, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer holder.Rollback(ctx)
					holderPID := holder.Conn().PgConn().PID()
					const key = `hashtextextended('meaning_vectors:' || $1::text || '/' || $2::text, 0)`
					if holding == "owner key" {
						_, err = holder.Exec(ctx, `select pg_advisory_xact_lock(`+key+`)`, kind, owner)
					} else {
						_, err = holder.Exec(ctx, `select 1 from embeddings where kind = $1 and id = $2 for share`, kind, row)
					}
					if err != nil {
						t.Fatalf("hold the %s: %v", holding, err)
					}
					stop := sampleTransactionAge(t, database, pid)
					requestCtx, cancel := context.WithCancel(ctx)
					defer cancel()
					request = request.WithContext(requestCtx)
					answered := make(chan *httptest.ResponseRecorder, 1)
					go func() {
						response := httptest.NewRecorder()
						callHandler.ServeHTTP(response, request)
						answered <- response
					}()
					if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
						t.Fatalf("the request answered %d before it queued behind the %s: %s", response.Code, holding, response.Body.String())
					}
					var waiting string
					testwait.Eventually(t, "the waiting request's virtual transaction", func() bool {
						return database.Pool.QueryRow(ctx, `select virtualtransaction from pg_locks where pid = $1 and not granted limit 1`,
							int32(pid)).Scan(&waiting) == nil
					})
					if end == "cancel" {
						cancel()
						testwait.Receive(t, "the request whose context ended", answered)
						stop()
						testwait.Eventually(t, "no lock and no open transaction of the request's backend", func() bool {
							var locks, open int
							if err := database.Pool.QueryRow(ctx, `select (select count(*) from pg_locks where pid = $1 and locktype <> 'virtualxid'),
								(select count(*) from pg_stat_activity where pid = $1 and xact_start is not null)`, int32(pid)).Scan(&locks, &open); err != nil {
								t.Fatal(err)
							}
							return locks == 0 && open == 0
						})
						var held int
						if err := database.Pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and pid <> $3
							and database = (select oid from pg_database where datname = current_database())
							and objsubid = 1 and classid = ((`+key+` >> 32) & 4294967295)::oid and objid = (`+key+` & 4294967295)::oid`,
							kind, owner, int32(holderPID)).Scan(&held); err != nil {
							t.Fatal(err)
						}
						if held != 0 {
							t.Fatalf("%d holds of the owner key outlived the cancelled request", held)
						}
						if written := writeTransactionsOf(t, database, pid); len(written) != 0 {
							t.Fatalf("the cancelled request wrote embeddings in %v", written)
						}
						return
					}
					testwait.Span(t, meaningHoldPast, "the holder keeps what the request waits for this long, past a transaction's bound, the stimulus the request's transactions are measured against; nothing of the request shows the hold has lasted it")
					if err := holder.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					response := testwait.Receive(t, "the request once the holder let go", answered)
					if response.Code != http.StatusOK {
						t.Fatalf("the request answered %d: %s", response.Code, response.Body.String())
					}
					if oldest := stop(); oldest >= 5*time.Second {
						t.Fatalf("the request's transaction stayed open %s while the %s was held %s, want under 5 s", oldest, holding, meaningHoldPast)
					}
					written := writeTransactionsOf(t, database, pid)
					if len(written) == 0 {
						t.Fatal("the request wrote no embeddings row")
					}
					for _, vxid := range written {
						if vxid == waiting {
							t.Fatalf("the request's write and its wait share the virtual transaction %s, want the wait outside the transaction", vxid)
						}
					}
				})
			}
		}
	}
}

// A request write copies nothing into the default partition, so it takes no lock of it, whether its
// owner's project has a partition of its own attached or not (migration 20261216010614): while an
// attach holds the default partition ACCESS EXCLUSIVE, the request writes and answers before the
// attach lets go, and the default partition holds no row of the project.
func TestAMeaningVectorSourceWriteTakesNoDefaultPartition(t *testing.T) {
	t.Parallel()
	for _, write := range meaningSourceWrites {
		for _, partitioned := range []bool{true, false} {
			name := write.name + ", project with a partition"
			if !partitioned {
				name = write.name + ", project with none"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				handler, database, _ := newTestServer(t, testServerOptions{})
				issue := createInteractionIssue(t, handler, "MVOP", "Before the attach", "A spec.\n")
				ctx := context.Background()
				if partitioned {
					if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
						t.Fatalf("attach the project's partition: %v", err)
					}
				}
				var attached bool
				if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_inherits where inhrelid = to_regclass('public.meaning_vectors_p_mvop'))`).Scan(&attached); err != nil || attached != partitioned {
					t.Fatalf("the project's partition is attached %t, %v; want %t", attached, err, partitioned)
				}
				_, _, _, request := write.prepare(t, handler, database, issue.Key)
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(ctx)
				if _, err := holder.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
					t.Fatal(err)
				}
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					answered <- response
				}()
				response := testwait.Receive(t, "the request while the attach holds the default partition", answered)
				if response.Code != http.StatusOK {
					t.Fatalf("the request answered %d: %s", response.Code, response.Body.String())
				}
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				var inDefault int
				if err := database.Pool.QueryRow(ctx, `select count(*) from only public.meaning_vectors_default where project_key = 'MVOP'`).Scan(&inDefault); err != nil || inDefault != 0 {
					t.Fatalf("the default partition holds %d rows of the project (%v), want none", inDefault, err)
				}
			})
		}
	}
}

// meaningRewriteWriters is the writer each request write's rewrite line names (rowsHeldRewrite).
var meaningRewriteWriters = map[string]string{"issue title": "issue-title-patch", "comment delete": "comment-delete", "message delete": "message-delete"}

// A request write whose source row another transaction takes between the request's wait for it
// and its write, as an owner repair of a build before 20261215120225 can, rolls back and writes
// again, its hold waiting for the row first, and logs that rewrite once, at INFO (rowsHeldRewrite),
// with its writer and its owner. No transaction of the request stays open five seconds or more.
// The second holder queues for the row behind the request's wait, so it takes the row the moment
// the wait lets it go, before the request's write.
func TestAMeaningVectorSourceWriteWhoseRowIsTakenBeforeItsWriteWritesAgainAndLogsIt(t *testing.T) {
	t.Parallel()
	for _, write := range meaningSourceWrites {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, handler, "MVOR", "Before the hold", "A spec.\n")
			kind, owner, row, request := write.prepare(t, handler, database, issue.Key)
			callStore, pid := oneConnectionStore(t, deps)
			records := &logtest.Recorder{}
			callDeps := deps
			callDeps.Store = callStore
			callDeps.Logger = slog.New(records)
			callHandler := http.NewServeMux()
			testcleanup.Add(t, Register(callHandler, t.Context(), callDeps).Wait)
			ctx := context.Background()
			first, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer first.Rollback(ctx)
			if _, err := first.Exec(ctx, `select 1 from embeddings where kind = $1 and id = $2 for update`, kind, row); err != nil {
				t.Fatalf("hold the row: %v", err)
			}
			stop := sampleTransactionAge(t, database, pid)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				callHandler.ServeHTTP(response, request)
				answered <- response
			}()
			if response, early := storetest.WaitForQueuedBehind(t, first, pid, answered); early {
				t.Fatalf("the request answered %d before it queued behind the row: %s", response.Code, response.Body.String())
			}
			second, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer second.Rollback(ctx)
			secondPID := second.Conn().PgConn().PID()
			taken := make(chan error, 1)
			go func() {
				_, err := second.Exec(ctx, `select 1 from embeddings where kind = $1 and id = $2 for share`, kind, row)
				taken <- err
			}()
			testwait.Eventually(t, "the second holder to queue for the row behind the request", func() bool {
				var queued bool
				return database.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, int32(secondPID)).Scan(&queued) == nil && queued
			})
			if err := first.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the second holder's take of the row", taken); err != nil {
				t.Fatalf("the second holder: %v", err)
			}
			rewrites := func() []string {
				var found []string
				for _, record := range records.Records() {
					if record.Message != rowsHeldRewrite {
						continue
					}
					var writer, of string
					record.Attrs(func(attr slog.Attr) bool {
						switch attr.Key {
						case "writer":
							writer = attr.Value.String()
						case "owner":
							of = attr.Value.String()
						}
						return true
					})
					if writer == meaningRewriteWriters[write.name] {
						found = append(found, writer+" "+of)
					}
				}
				return found
			}
			testwait.Eventually(t, "the request's rewrite line", func() bool { return len(rewrites()) > 0 })
			if err := second.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "the request once the second holder let go", answered)
			if response.Code != http.StatusOK {
				t.Fatalf("the request answered %d: %s", response.Code, response.Body.String())
			}
			if oldest := stop(); oldest >= 5*time.Second {
				t.Fatalf("the request's transaction stayed open %s, want under 5 s", oldest)
			}
			want := meaningRewriteWriters[write.name] + " " + owner[strings.LastIndex(owner, "/")+1:]
			if got := rewrites(); len(got) != 1 || got[0] != want {
				t.Fatalf("the request logged the rewrites %q, want the one %q", got, want)
			}
		})
	}
}
