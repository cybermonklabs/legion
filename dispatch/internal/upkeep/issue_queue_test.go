package upkeep_test

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/upkeep"
)

func TestPlanIssueQueueIsTheWorkersApplication(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	exec(t, f.Pool, `create table queue_writes (n bigint generated always as identity, id text, content_hash text, text_snapshot text, pending_since timestamptz);
		create function record_queue_write() returns trigger language plpgsql as $$begin
			insert into queue_writes (id, content_hash, text_snapshot, pending_since) values (new.id, new.content_hash, new.text_snapshot, new.pending_since);
			return null;
		end$$;
		create trigger record_queue_write after insert or update on embedding_queue
			for each row execute function record_queue_write()`)
	for qi, queue := range []string{"none", "pending", "dead"} {
		for vi, stored := range []string{"no vector", "stored A"} {
			for _, sequence := range []string{"no marks", "A to B", "A to B to A", "unchanged", "B to C to B", "deleted", "kept markdown", "repair"} {
				t.Run(queue+"/"+stored+"/"+sequence, func(t *testing.T) {
					checkIssueQueuePlan(t, f, queue, stored == "stored A", sequence, 10000+2*qi+vi)
				})
			}
		}
	}
}

func checkIssueQueuePlan(t *testing.T, f *fixture, queue string, stored bool, sequence string, bareNumber int) {
	t.Helper()
	ctx := t.Context()
	const aTitle, bTitle, cTitle = "A — é", "B — 日本語", "C"
	var spec string
	if sequence == "kept markdown" {
		spec = "Original markdown."
	}
	var key, artifactID string
	if sequence == "deleted" {
		key = fmt.Sprintf("UP-%d", bareNumber)
		exec(t, f.Pool, `insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'UP', $2, $3, '{"kind":"user","id":"alice"}', 'A')`, key, bareNumber, aTitle)
	} else {
		issue := f.create(t, aTitle, spec)
		key, artifactID = issue.Key, issue.PrimaryArtifactID
	}
	a := currentText(t, f, key)
	if stored {
		saveVector(t, f, key, a)
	}
	if sequence == "B to C to B" {
		f.title(t, key, bTitle)
	}
	b := bTitle + a[len(aTitle):]
	if queue != "none" {
		exec(t, f.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key, dead)
			values ('issue', $1, $2, $3, 'UP', $4)`, key, b, hash(b), queue == "dead")
	}
	exec(t, f.Pool, `delete from search_upkeep_marks where source = any($1) and source = 'issue_text' and key = $2`, upkeep.OwnSources, key)

	var bodies []*string
	edit := func(title string) {
		f.title(t, key, title)
		body := currentText(t, f, key)
		bodies = append(bodies, &body)
	}
	switch sequence {
	case "A to B":
		edit(bTitle)
	case "A to B to A":
		edit(bTitle)
		edit(aTitle)
	case "unchanged":
		exec(t, f.Pool, `update issues set created_at = created_at - interval '1 second' where key = $1`, key)
		bodies = append(bodies, &a)
	case "B to C to B":
		edit(cTitle)
		edit(bTitle)
	case "deleted":
		exec(t, f.Pool, `delete from issues where key = $1`, key)
		bodies = append(bodies, nil)
	case "kept markdown":
		edit(bTitle)
		exec(t, f.Pool, `update artifact_versions set markdown = 'Replaced markdown.'
			where artifact_id = $1 and number = 1`, artifactID)
		body := currentText(t, f, key)
		bodies = append(bodies, &body)
	case "repair":
		edit(bTitle)
		exec(t, f.Pool, `update search_upkeep_state set marking = false where id`)
		f.title(t, key, cTitle)
		exec(t, f.Pool, `update search_upkeep_state set marking = true where id`)
	}

	tx := begin(t, f, pgx.ReadCommitted)
	must(t, store.LockOwners(ctx, tx, store.IssueOwner(key)))
	storetest.HoldUpkeepSlot(t, tx, "issue", key)
	var worker upkeep.TestWorker
	worker.OnEnqueue(recordEnqueue)
	state, err := worker.ReadIssueText(ctx, tx, key)
	must(t, err)
	if len(state.Marks) != len(bodies) {
		t.Fatalf("read %d text marks, want %d", len(state.Marks), len(bodies))
	}
	for i, body := range bodies {
		got := state.Marks[i]
		if body == nil {
			if got.Hash != nil {
				t.Fatalf("deleted issue mark %d has a hash", got.ID)
			}
		} else if got.Hash == nil || *got.Hash != hash(*body) {
			t.Fatalf("mark %d has hash %v, want %s, the hash of %q", got.ID, got.Hash, hash(*body), *body)
		}
	}
	actions := upkeep.PlanIssueQueue(state.Start, state.Marks, state.CurrentHash)
	var endHash *string
	dead := false
	switch last := len(actions) - 1; {
	case last < 0 && queue != "none":
		endHash, dead = new(hash(b)), queue == "dead"
	case last >= 0 && !actions[last].Satisfied:
		endHash = actions[last].Hash
	}
	switch {
	case queue == "none" && stored && sequence == "no marks":
		if len(actions) != 0 || endHash != nil {
			t.Fatalf("stored A with no marks planned %+v; want no action and no row", actions)
		}
	case queue == "none" && stored && sequence == "A to B to A":
		if len(actions) != 2 || actions[0].Outcome != "queued" || actions[1].Outcome != "satisfied" ||
			actions[0].Mark == nil || actions[1].Mark == nil ||
			actions[0].Mark.ID != state.Marks[0].ID || actions[1].Mark.ID != state.Marks[1].ID || endHash != nil {
			t.Fatalf("stored A with A to B to A planned %+v; want B queued, A satisfied, no row", actions)
		}
	case queue == "pending" && sequence == "deleted":
		if len(actions) == 0 || actions[0].Outcome != "clear" || endHash != nil {
			t.Fatalf("deleted issue with a queue row planned %+v; want clear and no row", actions)
		}
	}
	exec(t, tx, `delete from queue_writes where id = $1`, key)
	var now time.Time
	must(t, tx.QueryRow(ctx, `select now()`).Scan(&now))
	must(t, worker.ApplyIssue(ctx, tx, key))
	must(t, tx.Commit(ctx))

	type queueWrite struct {
		hash string
		at   time.Time
	}
	var wantWrites []queueWrite
	for _, action := range actions {
		if action.Outcome == "clear" || action.Satisfied {
			continue
		}
		want := queueWrite{*action.Hash, now}
		if action.Mark != nil {
			want.at = action.Mark.WrittenAt
		}
		wantWrites = append(wantWrites, want)
	}
	written, err := f.Pool.Query(ctx, `select text_snapshot, content_hash, pending_since from queue_writes where id = $1 order by n`, key)
	must(t, err)
	writes, err := pgx.CollectRows(written, func(row pgx.CollectableRow) (queueWrite, error) {
		var text string
		var write queueWrite
		err := row.Scan(&text, &write.hash, &write.at)
		if hash(text) != write.hash {
			t.Errorf("the worker queued %q with the hash %s, which is not its own", text, write.hash)
		}
		return write, err
	})
	must(t, err)
	if !slices.EqualFunc(writes, wantWrites, func(a, b queueWrite) bool { return a.hash == b.hash && a.at.Equal(b.at) }) {
		t.Fatalf("the worker's writes of the queue are %v, want %v", writes, wantWrites)
	}
	var gotHash, body string
	var gotDead bool
	err = f.Pool.QueryRow(ctx, `select content_hash, text_snapshot, dead from embedding_queue
		where kind = 'issue' and id = $1`, key).Scan(&gotHash, &body, &gotDead)
	if endHash == nil {
		if err != pgx.ErrNoRows {
			t.Fatalf("queue read = (%q, dead=%v, %v), want no row", gotHash, gotDead, err)
		}
	} else if err != nil || gotHash != *endHash || gotDead != dead {
		t.Fatalf("queue read = (%q, dead=%v, %v), want (%q, dead=%v)", gotHash, gotDead, err, *endHash, dead)
	} else if hash(body) != gotHash {
		t.Fatalf("queue text %q does not match its hash %s", body, gotHash)
	}
}

type countedConn struct {
	net.Conn
	moved *atomic.Int64
}

func (c countedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.moved.Add(int64(n))
	return n, err
}

func (c countedConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.moved.Add(int64(n))
	return n, err
}

// A batch takes up to 500 issues with every mark that waits for them, so after a pause of the upkeep their texts together
// can pass the memory of the process, which would then end at the same batch at each start.
func TestABatchKeepsTheIssueTextsInTheDatabase(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	config := f.Pool.Config()
	var moved atomic.Int64
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		return countedConn{conn, &moved}, err
	}
	leases, _ := oneConnection(t, config)
	w := upkeep.NewTestWorker(leases, holdUpkeep(t, f))
	must(t, w.Activate(t.Context()))
	version, kept, repair, settled := f.create(t, "Version", "Small."), f.create(t, "Kept", "Small."), f.create(t, "Repair", "Small."), f.create(t, "Settled", "Small.")
	drain(t, w, f)

	const size = 1 << 20
	replace := func(issue model.Issue, letter string) {
		exec(t, f.Pool, `update artifact_versions set markdown = $2 where artifact_id = $1`, issue.PrimaryArtifactID, strings.Repeat(letter, size))
	}
	for _, issue := range []model.Issue{version, kept, settled} {
		replace(issue, "a")
	}
	replace(kept, "b")
	f.title(t, repair.Key, "Repair edited")
	exec(t, f.Pool, `update search_upkeep_state set marking = false where id`)
	replace(repair, "c")
	exec(t, f.Pool, `update search_upkeep_state set marking = true where id`)
	saveVector(t, f, settled.Key, currentText(t, f, settled.Key))
	exec(t, f.Pool, `update embeddings set text_snapshot = 'An older text.' where kind = 'issue' and id = $1`, settled.Key)
	replace(settled, "b")
	replace(settled, "a")

	before := moved.Load()
	if more, err := w.Batch(t.Context()); err != nil || !more {
		t.Fatalf("batch = (%t, %v), want one batch applied", more, err)
	}
	if got := moved.Load() - before; got > size/4 {
		t.Errorf("one batch over texts of %d bytes each moved %d bytes between the worker and the database, want at most %d", size, got, size/4)
	}
	requireNoMarkLeft(t, f)
	for _, issue := range []model.Issue{version, kept, repair} {
		want := currentText(t, f, issue.Key)
		if len(want) < size {
			t.Fatalf("the text of %s holds %d bytes, want at least %d", issue.Key, len(want), size)
		}
		requireQueue(t, f, issue.Key, want)
	}
	if got, want := textAt(t, f, `select text_snapshot from embeddings where kind = 'issue' and id = $1`, settled.Key), currentText(t, f, settled.Key); got != want {
		t.Errorf("the settled issue's row holds a text of %d bytes, want its current text of %d", len(got), len(want))
	}
}
