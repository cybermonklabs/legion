//go:build twobuild

package main

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The previous build's owner repair (meaning_vectors_repair_owner, migration 20261212052520)
// holds its owner's source rows FOR SHARE for its whole transaction. With the previous build
// serving and this tree's process booted beside it, the database migrated forward, a repair of the
// previous build holds an issue's, a comment's and a message's rows. This tree's issue title PATCH,
// comment delete and message delete each take those rows before their transaction begins and wait
// for them outside it, so while the repair holds them 6 s no transaction but the repair's stays
// open five seconds or more, and each write lands once the repair has ended.
func TestAnEarlierBuildsRepairKeepsNoWriteOfThisBuildWaitingInItsTransaction(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	database := storetest.OpenFrom(t, "the previous build alone, "+build.dir, func(url string) error {
		migrateInOrder(t, url, build.executable())
		return nil
	})
	builds := &twoBuilds{dispatchPair: newPairOn(t, database), build: build, executable: currentTwoBuildExecutable(t)}
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	project := uniqueProjectKey(t, "MVRF")
	previous.createProject(t, project, "Meaning repair across the migration")
	issue, _ := previous.createIssueIn(t, project, "Before the repair", "A spec.")
	comment := blockItemKinds[0].write(t, previous, issue, "A comment an earlier repair holds.")
	message := blockItemKinds[1].write(t, previous, issue, "A message an earlier repair holds.")
	ctx := testwait.Context(t)
	owners := [][2]string{{"issue", issue}, {"comment_block", "comment/" + comment}, {"message_block", "message/" + message}}
	for _, owner := range owners[1:] {
		if _, err := database.Pool.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			values ($1, $2 || '#w1', 'A window', 'h1', 'h1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'first', now())
			on conflict (kind, id) do nothing`, owner[0], owner[1]); err != nil {
			t.Fatalf("seed a window of %s: %v", owner[1], err)
		}
	}
	current := builds.startCurrent(t, nil)
	var replaced bool
	if err := database.Pool.QueryRow(ctx, `select prosrc like '%pg_try_advisory_xact_lock%' from pg_proc where proname = 'meaning_vectors_repair_owner'`).Scan(&replaced); err != nil || !replaced {
		t.Fatalf("this tree's boot replaced the repair's body %t, %v; want 20261215120225's", replaced, err)
	}
	// The boot replaced the previous build's repair body, so its lock of the owner's source rows
	// is sent as that body sent it, from a transaction of the previous build's repair.
	repair, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer repair.Rollback(context.Background())
	for _, owner := range owners {
		if _, err := repair.Exec(ctx, `select e.kind, e.id from public.embeddings e
			where e.kind = $1 and ($1 = 'issue' and e.id = $2 or $1 <> 'issue' and split_part(e.id, '#', 1) = $2)
			order by e.kind, e.id for share nowait`, owner[0], owner[1]); err != nil {
			t.Fatalf("the previous build's repair's lock of %s/%s: %v", owner[0], owner[1], err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `select 1 from embeddings where kind = 'issue' and id = $1 for update nowait`, issue); !store.IsLockNotAvailable(err) {
		t.Fatalf("the previous build's repair holds the issue's row: a try of it answered %v, want 55P03", err)
	}
	repairPID := int32(repair.Conn().PgConn().PID())
	done := make(chan struct{})
	var mu sync.Mutex
	var oldest time.Duration
	var sampled sync.WaitGroup
	sampled.Add(1)
	go func() {
		defer sampled.Done()
		for {
			var seconds float64
			if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(extract(epoch from clock_timestamp() - xact_start)), 0)::float8
				from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and pid <> $1
				  and xact_start is not null and state <> 'idle'`, repairPID).Scan(&seconds); err == nil {
				mu.Lock()
				oldest = max(oldest, time.Duration(seconds*float64(time.Second)))
				mu.Unlock()
			}
			select {
			case <-done:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	writes := []struct{ method, path, body string }{
		{http.MethodPatch, "/api/v1/issues/" + issue, `{"title":"After the repair"}`},
		{http.MethodDelete, "/api/v1/comments/" + comment, ""},
		{http.MethodDelete, "/api/v1/messages/" + message, ""},
	}
	answered := make(chan error, len(writes))
	for _, write := range writes {
		go func() {
			_, err := current.tryCall(write.method, write.path, write.body, http.StatusOK)
			answered <- err
		}()
	}
	time.Sleep(6 * time.Second)
	if err := repair.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var failed []string
	for range writes {
		if err := testwait.Receive(t, "a write of this build once the repair ended", answered); err != nil {
			failed = append(failed, err.Error())
		}
	}
	close(done)
	sampled.Wait()
	if len(failed) > 0 {
		t.Fatalf("writes of this build failed: %s", strings.Join(failed, "; "))
	}
	if oldest >= 5*time.Second {
		t.Fatalf("a transaction other than the earlier repair's stayed open %s while it held its rows 6s, want under 5 s", oldest)
	}
	t.Logf("the oldest transaction beside the earlier repair was open %s", oldest)
}
