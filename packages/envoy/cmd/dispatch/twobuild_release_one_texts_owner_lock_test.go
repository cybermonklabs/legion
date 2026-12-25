//go:build twobuild_release_one

// Row (48), step 16f's owner-lock row: each writer of a moved issue post's block index that the
// base build runs, run by a base process, beside release 1's texts arm over that post. The arm runs
// from the test binary, built at the head (docs.Service.ReconcileMovedPosts, one moved posts' tick
// on a pool of its own, named textsArmApplication), so the test knows its backend and when its pass
// returns; no release-1 process runs, so nothing else drains the queue.
//
// The base's transaction is held after its block writes by a test transaction that holds the
// post's refs_forms_owed row `for key share`: every one of these writers takes the issue's owner
// lock first (lockIssue, readSourceUnderOwner) and, after its blocks and its record of the index,
// deletes that row in the settle of its own references (queueSettleSourceOwed with forms, at
// RELEASE_ONE_BASE_COMMIT), or deletes the twin's row, whose delete the mirror carries to it
// (mirror_owed_queue). The delete waits for the key share; the writes before it do not, since a
// trigger's upsert of the row changes no key column. refs_grammar_owed would not do: the reindex
// deletes its own queue row before its blocks (ReindexOwed's QueueSettleOwed).

package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	textsArmApplication = "release-one-texts-arm"
	textsArmOriginal    = "# First\n\nThe body at the migration.\n\n# Second\n\nThe second section."
	textsArmEdited      = "# First\n\nThe body at the migration.\n\n# Second\n\nThe second section, edited on the base."
)

// textsArmRoll is a row's roll with the base process that writes (writer, started while the test
// holds the block-index, moved-posts and forms leases, so no base tick runs until the row frees the
// block-index lease), two posts the writer wrote, one on each of two issues of one title, and the
// arm. post is the one the arm runs beside, twin the one that takes the base's writer and then the
// arm, each alone. twin's id sorts before post's, so the arm's pass, which drains its posts in id
// order for a budget of 2 s, drains twin before it waits on post.
type textsArmRoll struct {
	*releaseOneRoll
	writer       *dispatchProcess
	releaseIndex func()
	arm          *docs.Service
	post, twin   string
}

func openTextsArmRoll(t *testing.T, prefix string, processes int) *textsArmRoll {
	t.Helper()
	roll := newReleaseOneRoll(t, true)
	dispatchSlots.reserve(t, processes)
	r := &textsArmRoll{releaseOneRoll: roll}
	r.releaseIndex = holdWorkerLeases(t, "the writing base process", roll.database, []string{docs.BlockIndexLease})
	holdWorkerLeases(t, "the texts arm's row", roll.database, append([]string{docs.MovedPostsLease}, formsLeases...))
	r.writer = roll.startBase(t)
	project := uniqueProjectKey(t, prefix)
	r.writer.createProject(t, project, "Release one texts arm")
	var posts []string
	for range 2 {
		issue, _ := r.writer.createIssueIn(t, project, "Release one texts arm", "# Spec\n\nThe row's issue.\n")
		posts = append(posts, releaseOneIssueMessage(t, r.writer, issue, textsArmOriginal, "", nil))
	}
	slices.Sort(posts)
	r.twin, r.post = posts[0], posts[1]
	for _, id := range posts {
		if queued := textsArmQueued(t, roll.database, id); !slices.Equal(queued, []int{1}) {
			t.Fatalf("the base's write of %s queues the revisions %v, want the mirror's revision 1", id, queued)
		}
	}

	armStore, err := store.Open(testwait.Context(t), releaseDSN(t, roll.databaseURL(t), "application_name", textsArmApplication))
	if err != nil {
		t.Fatalf("open the texts arm's pool: %v", err)
	}
	t.Cleanup(armStore.Pool.Close)
	r.arm = docs.New(docs.Deps{Store: armStore, Events: events.NewBroker(), Origins: text.NewOrigins("https://dispatch.example"), Settle: time.Hour})
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), testwait.CleanupShare())
		defer cancel()
		_ = r.arm.Shutdown(stop)
	})
	return r
}

// textsArmQueued is the revisions comment_block_texts_owed holds of post, in order.
func textsArmQueued(t *testing.T, database *store.Store, post string) []int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select revision from comment_block_texts_owed where comment_id = $1::uuid order by revision`, post)
	if err != nil {
		t.Fatalf("read the queued revisions of %s: %v", post, err)
	}
	revisions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the queued revisions of %s: %v", post, err)
	}
	return revisions
}

// writeUnindexedEdit writes the edit of message id to body by SQL as the base writes it, the body
// it replaces kept in post_body_history, and indexes nothing, as a write no build indexed leaves
// it: the messages triggers owe its block index and its reference queues, and the mirror owes the
// twin the same.
func writeUnindexedEdit(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	releaseOneExec(t, database, "write an unindexed edit of "+id, `
		with kept as (
			insert into post_body_history (message_id, body, edited_by)
			select id, body, jsonb_build_object('kind', 'user', 'id', $3::text) from messages where id = $1::uuid
		)
		update messages set body = $2, edited_at = now() where id = $1::uuid`, id, body, dispatchTestLogin)
}

// writeUnmirrored runs sql in a transaction under the mirroring guard, so no mirror trigger carries
// it to the twin.
func writeUnmirrored(t *testing.T, database *store.Store, what, sql string, args ...any) {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
		t.Fatalf("%s: set the mirroring guard: %v", what, err)
	}
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// oweForms writes the forms queue's row of message id, which the mirror owes the twin too.
func oweForms(t *testing.T, database *store.Store, id string) {
	t.Helper()
	releaseOneExec(t, database, "owe "+id+" the forms queue", `insert into refs_forms_owed (kind, id) values ('message', $1::uuid)`, id)
}

// holdForms opens the transaction that holds post's refs_forms_owed row for key share, which the
// base's writer deletes after its block writes, so its transaction waits there holding the owner
// lock it took first.
func (r *textsArmRoll) holdForms(t *testing.T) pgx.Tx {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	var held int
	if err := holder.QueryRow(ctx, `
		select count(*) from (
			select from refs_forms_owed where kind = 'message' and id = $1::uuid for key share
		) held`, r.post).Scan(&held); err != nil || held != 1 {
		t.Fatalf("hold the forms queue's row of %s: %d rows held, %v", r.post, held, err)
	}
	return holder
}

// baseHeld is a backend that waits behind the hold: its process id, its transaction id, the
// statement pg_stat_activity last reported for it, whether it holds a granted advisory lock, the
// owner lock, and whether it deletes the held row.
type baseHeld struct {
	PID         int
	Xid         string
	Query       string
	OwnerLocked bool
	Deleting    bool
}

// awaitBaseEnded waits until base's transaction has ended, which a row's reads of the drain wait
// for: where the arm's pass did not wait for the owner lock, it returns before the base's write
// commits.
func (r *textsArmRoll) awaitBaseEnded(t *testing.T, base baseHeld) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the base's transaction %s on backend %d to end", base.Xid, base.PID), func() (int, bool) {
		open := releaseOneCount(t, r.database, "read whether the base's transaction stands",
			`select count(*) from pg_stat_activity where pid = $1 and backend_xid::text = $2`, base.PID, base.Xid)
		return open, open == 0
	})
}

// awaitBaseHeld waits until a backend waits behind holder in a delete of the held forms row and
// answers it, failing the test where it holds no owner lock or answered stands for an answer of the
// base's writer that came first. The holder locks that row alone, so a backend that waits on the
// holder's transaction id waits for that row, and only a delete waits there: a trigger's upsert of
// the row takes a no-key lock, which the key share does not hold back. A backend that waits for the
// holder's snapshot alone, as a process's `create index concurrently` of a new project's vectors
// does, waits on its virtual transaction id. The row's tuple lock does not tell the delete either:
// a delete of a row its own transaction upserted first, as the edit's is, waits on the holder with
// none, and the statement text pg_stat_activity reported for it was an earlier statement.
func (r *textsArmRoll) awaitBaseHeld(t *testing.T, holder pgx.Tx, answered <-chan httpAnswer) baseHeld {
	t.Helper()
	ctx := testwait.Context(t)
	type reading struct {
		Behind   []baseHeld
		Answered *httpAnswer
	}
	deleting := func(behind []baseHeld) []baseHeld {
		var held []baseHeld
		for _, backend := range behind {
			if backend.Deleting {
				held = append(held, backend)
			}
		}
		return held
	}
	read := testwait.Until(t, "the base's writer to wait behind the held forms row, holding the owner lock (the backends last read behind the hold)", func() (reading, bool) {
		select {
		case answer := <-answered:
			return reading{Answered: &answer}, true
		default:
		}
		rows, err := holder.Query(ctx, `
			select a.pid, coalesce(a.backend_xid::text, ''), a.query,
			       exists (select from pg_locks l where l.pid = a.pid and l.locktype = 'advisory' and l.granted),
			       exists (select from pg_locks l where l.pid = a.pid and not l.granted and l.locktype = 'transactionid'
			                 and l.transactionid = pg_current_xact_id()::xid)
			from pg_stat_activity a
			where a.datname = current_database() and pg_backend_pid() = any(pg_blocking_pids(a.pid))`)
		if err != nil {
			t.Fatalf("read the backends behind the held forms row: %v", err)
		}
		behind, err := pgx.CollectRows(rows, pgx.RowToStructByPos[baseHeld])
		if err != nil {
			t.Fatalf("read the backends behind the held forms row: %v", err)
		}
		return reading{Behind: behind}, len(deleting(behind)) > 0
	})
	if read.Answered != nil {
		t.Fatalf("the base's writer answered before it waited behind the held forms row: %s", *read.Answered)
	}
	held := deleting(read.Behind)
	if len(held) != 1 || !held[0].OwnerLocked {
		t.Fatalf("behind the held forms row wait %+v, want one backend deleting it while it holds the owner lock", read.Behind)
	}
	return held[0]
}

// armBeside runs one pass of the texts arm while the base's writer waits behind holder, post
// holding the committed revision 1 the base's write of it queued, and frees the hold once the arm's
// backend waits for an advisory lock the base's backend holds, or once the pass returned, where it
// did not wait. It answers whether the pass waited.
func (r *textsArmRoll) armBeside(t *testing.T, holder pgx.Tx, base baseHeld) bool {
	t.Helper()
	ctx := testwait.Context(t)
	if queued := textsArmQueued(t, r.database, r.post); !slices.Equal(queued, []int{1}) {
		t.Fatalf("before the texts arm's pass %s holds the committed revisions %v, want the base's revision 1, undrained", r.post, queued)
	}
	passed := make(chan error, 1)
	go func() {
		_, err := r.arm.ReconcileMovedPosts(ctx)
		passed <- err
	}()
	var returned bool
	var err error
	testwait.Until(t, "the texts arm's pass to wait on the owner lock the base's writer holds, or to return", func() (string, bool) {
		select {
		case err = <-passed:
			returned = true
			return "the pass returned", true
		default:
		}
		waiting := releaseOneCount(t, r.database, "read the texts arm's lock waits", `
			select count(*) from pg_stat_activity
			where datname = current_database() and application_name = $1 and $2::int = any(pg_blocking_pids(pid))
			  and `+lockwaittest.WaitingOn("advisory"), textsArmApplication, base.PID)
		return fmt.Sprintf("%d backends of the arm wait on an advisory lock of backend %d", waiting, base.PID), waiting > 0
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("free the held forms row: %v", err)
	}
	if !returned {
		err = testwait.Receive(t, "the texts arm's pass to return once the base's writer commits", passed)
	}
	if err != nil {
		t.Fatalf("the texts arm's pass: %v", err)
	}
	return !returned
}

// requireDrained fails the test unless each of posts holds no queued revision and records, of each
// of its current blocks at the revision that last changed it, the text of that block in the split
// of body.
func requireDrained(t *testing.T, database *store.Store, body string, posts ...string) {
	t.Helper()
	split := itemblocks.Split(body)
	for _, post := range posts {
		if queued := textsArmQueued(t, database, post); len(queued) != 0 {
			t.Errorf("once the texts arm's pass returned the revisions %v of %s stay queued, want none", queued, post)
		}
		rows, err := database.Pool.Query(context.Background(), `
			select b.block_id, t.text from comment_blocks b
			left join comment_block_texts t on t.comment_id = b.comment_id and t.block_id = b.block_id and t.revision = b.changed_revision
			where b.comment_id = $1::uuid and b.position is not null
			order by b.position`, post)
		if err != nil {
			t.Fatalf("read the recorded texts of %s: %v", post, err)
		}
		type recorded struct {
			Block string
			Text  *string
		}
		texts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[recorded])
		if err != nil {
			t.Fatalf("read the recorded texts of %s: %v", post, err)
		}
		if len(texts) != len(split) {
			t.Errorf("%s holds %d current blocks, want the %d of its body's split", post, len(texts), len(split))
			continue
		}
		for position, block := range texts {
			if block.Text == nil || *block.Text != split[position].Text {
				text := "no text"
				if block.Text != nil {
					text = fmt.Sprintf("%q", *block.Text)
				}
				t.Errorf("block %s of %s records %s at the revision that last changed it, want its body's split's %q",
					block.Block, post, text, split[position].Text)
			}
		}
	}
}

// movedPostIndex is what the block index of moved post post holds beside its texts, its own id and
// every time left out: both sides' block state, each owed mark read as set or clear, the comment's
// blocks, and both sides' windows.
func movedPostIndex(t *testing.T, database *store.Store, post string) []string {
	t.Helper()
	return releaseOneStrings(t, database, "read the index of "+post, `
		select 'comment state ' || s.revision || ' ' || s.next_block || ' ' || coalesce(s.body_sha256, '') ||
		       ' owed ' || (s.owed_at is not null) || ' windows owed ' || (s.windows_owed_at is not null)
		from comment_block_state s where s.comment_id = $1::uuid
		union all
		select 'message state ' || coalesce(s.body_sha256, '') ||
		       ' owed ' || (s.owed_at is not null) || ' windows owed ' || (s.windows_owed_at is not null)
		from message_block_state s where s.message_id = $1::uuid
		union all
		select 'block ' || b.block_id || ' ' || coalesce(b.position::text, 'removed') || ' ' || b.type || ' ' ||
		       b.text_sha256 || ' ' || b.changed_revision
		from comment_blocks b where b.comment_id = $1::uuid
		union all
		select 'window ' || e.kind || ' ' || split_part(e.id, '#', 2) || ' ' || e.content_hash || ' ' ||
		       (e.embedding is not null) || ' ' || e.text_snapshot
		from embeddings e
		where e.kind in ('message_block', 'comment_block') and split_part(e.id, '#', 1) in ('message/' || $1, 'comment/' || $1)
		order by 1`, post)
}

// requireBeside fails the test where the arm's pass did not wait on the owner lock, and where post
// or twin is not drained to the split of body; requireIndexAlike, where post's index is not twin's.
func (r *textsArmRoll) requireBeside(t *testing.T, waited bool, body string) {
	t.Helper()
	if !waited {
		t.Errorf("the texts arm's pass returned while the base's writer held the owner lock of %s, want it to wait for that lock", r.post)
	}
	requireDrained(t, r.database, body, r.post, r.twin)
}

func (r *textsArmRoll) requireIndexAlike(t *testing.T) {
	t.Helper()
	if got, want := movedPostIndex(t, r.database, r.post), movedPostIndex(t, r.database, r.twin); !slices.Equal(got, want) {
		t.Errorf("the base's writer and the arm at once leave %s with the index\n%s\nwhere each alone leaves %s with\n%s",
			r.post, strings.Join(got, "\n"), r.twin, strings.Join(want, "\n"))
	}
}

// requireTwinQueued fails the test unless twin, which the base's writer indexed alone, holds the
// queued revisions want before the arm runs.
func (r *textsArmRoll) requireTwinQueued(t *testing.T, want []int, what string) {
	t.Helper()
	if queued := textsArmQueued(t, r.database, r.twin); !slices.Equal(queued, want) {
		t.Fatalf("after %s of %s alone it queues the revisions %v, want %v", what, r.twin, queued, want)
	}
}

// routeBeside runs a route write of the writer over twin, then over post while the test holds
// post's forms row, beside the arm, and checks the row once the arm's pass and the write over post
// have returned, post's body being body. write answers the method, path and request body of the
// write over a post; want is its status.
func (r *textsArmRoll) routeBeside(t *testing.T, body string, want int, write func(post string) (method, path, request string)) {
	t.Helper()
	send := func(post string) (httpAnswer, error) {
		method, path, request := write(post)
		return r.writer.trySend(method, path, request, asReleaseOneKeyed(uuid.NewString()))
	}
	answer, err := send(r.twin)
	if err != nil || answer.status != want {
		t.Fatalf("the base's write over %s alone: %s, %v, want %d", r.twin, answer, err, want)
	}
	r.requireTwinQueued(t, []int{1, 2}, "the base's write")
	holder := r.holdForms(t)
	answered := make(chan httpAnswer, 1)
	go func() {
		answer, err := send(r.post)
		if err != nil {
			answer = httpAnswer{body: []byte(err.Error())}
		}
		answered <- answer
	}()
	base := r.awaitBaseHeld(t, holder, answered)
	waited := r.armBeside(t, holder, base)
	if answer := testwait.Receive(t, "the base's write over "+r.post+" to answer once the hold is freed", answered); answer.status != want {
		t.Errorf("the base's write over %s beside the arm: %s, want %d", r.post, answer, want)
	}
	r.requireBeside(t, waited, body)
	r.requireIndexAlike(t)
}

// passBeside frees the block-index lease and starts a second base process, whose first block-index
// pass, made at its start, takes the base's writer over twin and then over post, which waits behind
// the forms row the test holds; the arm runs beside it. It checks the drain once the arm's pass has
// returned and the base's transaction over post has ended, post's body being body, and the index
// once the base's pass has ended: its period recorded in duty_passes, where the writing process,
// started under the held lease, recorded none.
// twinQueued is what twin's writer queued alone.
func (r *textsArmRoll) passBeside(t *testing.T, body string, twinQueued []int, what string) {
	t.Helper()
	holder := r.holdForms(t)
	r.releaseIndex()
	r.startBase(t)
	base := r.awaitBaseHeld(t, holder, nil)
	r.requireTwinQueued(t, twinQueued, what)
	waited := r.armBeside(t, holder, base)
	r.awaitBaseEnded(t, base)
	r.requireBeside(t, waited, body)
	awaitReleaseOnePassRecorded(t, r.database, docs.BlockIndexLease, "the passing base process's first pass")
	r.requireIndexAlike(t)
}

// TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnItsEdit: the base's message route edits moved
// post P, indexing it in its own write, while the test holds P's forms row (each post owes one, as
// rebuild-refs leaves it, which the edit settles after its blocks), so the edit's transaction waits
// after its block writes, holding the issue's owner lock, with the revision its blocks made queued
// and uncommitted. The arm's pass starts beside it while P holds the committed revision 1 of the
// base's write of P, waits for the owner lock, and the hold is freed. When the pass returns, P's
// queued revisions are all drained, each block's text is its body's split, and P's index is that of
// twin Q, which took the edit and then the arm, each alone; Q's edit queued its revision 2.
//
// Production change that fails it: the arm without the post's owner lock (drainMovedPostTexts),
// whose pass does not wait, drains only revision 1, and leaves the edit's revision queued with no
// text of the block it changed.
func TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnItsEdit(t *testing.T) {
	t.Parallel()
	r := openTextsArmRoll(t, "TAE", 1)
	defer r.logActions(t)
	for _, post := range []string{r.twin, r.post} {
		oweForms(t, r.database, post)
	}
	request := jsonBody(t, map[string]string{"body": textsArmEdited})
	r.routeBeside(t, textsArmEdited, http.StatusOK, func(post string) (string, string, string) {
		return http.MethodPatch, "/api/v1/messages/" + post, request
	})
}

// TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnAReplyToItsBlock: moved post P holds an edit no
// build indexed, which owes its block index and its forms row; the base takes a reply that names
// P's first block, which writes P's index before its own writes (planReplyBlock, PlanItemIfOwed) and
// settles P's forms row after P's blocks, while the test holds that row. The arm's pass starts
// beside it, waits for the owner lock, and the hold is freed; when it returns, P is drained to its
// body's split and its index is that of twin Q, which took the reply and then the arm, each alone.
//
// Production change that fails it: the arm without the post's owner lock (drainMovedPostTexts),
// which leaves the revision the reply's index of P made queued, with no text of the block it
// changed.
func TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnAReplyToItsBlock(t *testing.T) {
	t.Parallel()
	r := openTextsArmRoll(t, "TAR", 1)
	defer r.logActions(t)
	replies := map[string][2]string{}
	for _, post := range []string{r.twin, r.post} {
		var issue, block string
		releaseOneScan(t, r.database, "read the issue and the first block of "+post, `
			select m.issue_key, b.block_id from messages m join message_blocks b on b.message_id = m.id and b.position = 0
			where m.id = $1::uuid`, []any{post}, &issue, &block)
		replies[post] = [2]string{"/api/v1/issues/" + issue + "/messages", jsonBody(t, map[string]string{
			"body": "A base reply naming the first block.", "in_reply_to": post, "in_reply_to_block": block,
		})}
		writeUnindexedEdit(t, r.database, post, textsArmEdited)
	}
	r.routeBeside(t, textsArmEdited, http.StatusCreated, func(post string) (string, string, string) {
		return http.MethodPost, replies[post][0], replies[post][1]
	})
}

// testTheTextsArmBesideTheBasesPass runs the base's block-index pass (IndexOwedItemBlocks, from its
// reconciliation) over moved posts Q and then P, each holding an edit no build indexed, which owes
// both sides their block index and their forms rows; the arm runs beside P's index, held after its
// blocks at P's forms row. The pin lists the owed items by owed_at, kind and id
// (refs.OwedItemBlocks), and the mirror gives the twin the message's owed_at, so the comment twin
// sorts first: the base indexes it, writing that revision's texts itself, and the mirror settles the
// message side, which it then leaves alone. With messageFirst the test sets each twin's owed_at 1 ms
// later, under the mirroring guard, so the base reaches the message side first, its index of the
// body change changes a block there and the mirror queues the revision.
func testTheTextsArmBesideTheBasesPass(t *testing.T, prefix string, messageFirst bool) {
	r := openTextsArmRoll(t, prefix, 2)
	defer r.logActions(t)
	for _, post := range []string{r.twin, r.post} {
		writeUnindexedEdit(t, r.database, post, textsArmEdited)
		if messageFirst {
			writeUnmirrored(t, r.database, "owe the twin of "+post+" its index after its message",
				`update comment_block_state set owed_at = owed_at + interval '1 millisecond' where comment_id = $1::uuid`, post)
		}
	}
	twinQueued := []int{1}
	if messageFirst {
		twinQueued = []int{1, 2}
	}
	r.passBeside(t, textsArmEdited, twinQueued, "the base's block-index pass")
}

// TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnItsMessagesPass is the pass leg over the message
// side (testTheTextsArmBesideTheBasesPass): the base's index of P's message changes a block and the
// mirror queues its revision, uncommitted while the arm's pass waits for the owner lock; when the
// pass returns P is drained to its body's split and its index is that of twin Q, whose own pass
// queued its revision 2.
//
// Production change that fails it: the arm without the post's owner lock (drainMovedPostTexts),
// which leaves the revision the base's index made queued, with no text of the block it changed.
func TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnItsMessagesPass(t *testing.T) {
	t.Parallel()
	testTheTextsArmBesideTheBasesPass(t, "TAM", true)
}

// TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnItsTwinsPass is the pass leg over the comment twin
// (testTheTextsArmBesideTheBasesPass), in the pin's own order: the base indexes the twin, writes that
// revision's texts itself and queues none, so this side is checked by its end state: the arm's pass
// waits for the owner lock, nothing stays queued when it returns, each block's text is its body's
// split, and P's index is that of twin Q.
func TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnItsTwinsPass(t *testing.T) {
	t.Parallel()
	testTheTextsArmBesideTheBasesPass(t, "TAT", false)
}

// testTheTextsArmBesideTheBasesReindex runs the base's reindex under the whole grammar
// (ReindexOwed, from its tick's whole-grammar arm) over moved posts Q and then P, each indexed at
// its write and then stored as an older grammar split it: the second section's paragraph under the
// hash of its text with the line feed that grammar kept, on both sides under the mirroring guard, as
// the copy carries a stored block. Each owes the grammar queue's row and the forms row, which the
// mirror owes its twin; the reindex writes the paragraph's block again (IndexItem writes the blocks
// that changed under a parser that reads the same body otherwise), and the arm runs beside P's,
// held after its blocks at P's forms row. The pin lists the queue by enqueued_at, kind and id
// (refs.ListOwed), and the mirror gives the twin the message's enqueued_at, so the comment twin sorts
// first, and its settle settles the message's row. With messageFirst the test sets each twin's
// enqueued_at 1 ms later, under the mirroring guard, so the base reaches the message side first and
// the mirror queues the revision its block makes.
func testTheTextsArmBesideTheBasesReindex(t *testing.T, prefix string, messageFirst bool) {
	r := openTextsArmRoll(t, prefix, 2)
	defer r.logActions(t)
	older := itemblocks.Hash(itemblocks.Split(textsArmOriginal)[3].Text + "\n")
	for _, post := range []string{r.twin, r.post} {
		writeUnmirrored(t, r.database, "store the paragraph of "+post+" as an older grammar split it", `
			with message as (update message_blocks set text_sha256 = $2 where message_id = $1::uuid and position = 3)
			update comment_blocks set text_sha256 = $2 where comment_id = $1::uuid and position = 3`, post, older)
		oweForms(t, r.database, post)
		releaseOneExec(t, r.database, "owe "+post+" an index under the whole grammar",
			`insert into refs_grammar_owed (kind, id) values ('message', $1::uuid)`, post)
		if messageFirst {
			writeUnmirrored(t, r.database, "owe the twin of "+post+" its reindex after its message",
				`update refs_grammar_owed set enqueued_at = enqueued_at + interval '1 millisecond' where kind = 'comment' and id = $1::uuid`, post)
		}
	}
	twinQueued := []int{1}
	if messageFirst {
		twinQueued = []int{1, 2}
	}
	r.passBeside(t, textsArmOriginal, twinQueued, "the base's reindex")
}

// TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnItsMessagesReindex is the reindex leg over the
// message side (testTheTextsArmBesideTheBasesReindex): the base's reindex of P's message writes the
// changed paragraph and the mirror queues its revision, uncommitted while the arm's pass waits for
// the owner lock; when the pass returns P is drained to its body's split and its index is that of
// twin Q, whose own reindex queued its revision 2.
//
// Production change that fails it: the arm without the post's owner lock (drainMovedPostTexts),
// which leaves the revision the base's reindex made queued, with no text of the block it changed.
func TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnItsMessagesReindex(t *testing.T) {
	t.Parallel()
	testTheTextsArmBesideTheBasesReindex(t, "TGM", true)
}

// TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnItsTwinsReindex is the reindex leg over the
// comment twin (testTheTextsArmBesideTheBasesReindex), in the pin's own order: the base reindexes the
// twin, writes that revision's texts itself and queues none, so this side is checked by its end
// state: the arm's pass waits for the owner lock, nothing stays queued when it returns, each block's
// text is its body's split, and P's index is that of twin Q.
func TestTheTextsArmBesideTheBasesIndexOfAMovedPostOnItsTwinsReindex(t *testing.T) {
	t.Parallel()
	testTheTextsArmBesideTheBasesReindex(t, "TGT", false)
}
