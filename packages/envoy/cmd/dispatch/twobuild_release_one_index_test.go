// The fixtures of the index rows (rows 28 to 34, in twobuild_release_one_test.go and
// twobuild_release_one_moved_test.go): both builds run with one embedder fixture
// (startAzureEmbeddingsFake), each under a key of its own so each call names its build; the test
// holds the block-index and forms leases (holdWorkerLeases) and frees them with only the build it
// lets drain running; and a trigger only the test installs counts, per post, the writes that set
// body_sha256 on a kind's block state with the mirroring guard off, which leaves out the window
// arm's marker clear and the pair's carried writes. It carries no build tag, so both inners hold it.

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseOneIndexRoll is a roll whose builds embed through one fixture.
type releaseOneIndexRoll struct {
	*releaseOneRoll
	fake *azureEmbeddingsFake
}

// newReleaseOneIndexRoll is newReleaseOneRoll with the embedder fixture and the index counter
// installed on the row's database.
func newReleaseOneIndexRoll(t *testing.T, migrated bool) *releaseOneIndexRoll {
	t.Helper()
	roll := &releaseOneIndexRoll{releaseOneRoll: newReleaseOneRoll(t, migrated), fake: startAzureEmbeddingsFake(t)}
	installReleaseOneIndexCounter(t, roll.database)
	return roll
}

// startIndexedBase and startIndexedHead start a process of each build with the fixture embedder
// under its own key.
func (r *releaseOneIndexRoll) startIndexedBase(t *testing.T) *dispatchProcess {
	t.Helper()
	return r.startBase(t, releaseOneEmbedderEnv(r.fake, releaseOneBaseSender))
}

func (r *releaseOneIndexRoll) startIndexedHead(t *testing.T) *dispatchProcess {
	t.Helper()
	return r.startHead(t, releaseOneEmbedderEnv(r.fake, releaseOneHeadSender))
}

// holdIndex holds the block-index lease, release 1's moved-posts lease and each name of the forms
// drain's lease from the test, so no build indexes or windows a post, records a carried text or
// drains a forms queue until the returned release.
func (r *releaseOneIndexRoll) holdIndex(t *testing.T, label string, processes ...*dispatchProcess) func() {
	t.Helper()
	return holdWorkerLeases(t, label, r.database, append([]string{docs.BlockIndexLease, docs.MovedPostsLease}, formsLeases...), processes...)
}

// writeThenStartIndexedBase starts a base process while the test holds the index leases (holdIndex),
// so that it skips its block index's first pass and makes its next a full interval (30 s) later,
// has write write through it, then frees the leases and starts a second base process, whose first
// pass, made at its start, indexes and windows what write wrote. It answers both processes. A pass
// of either build that already served the period would have the second skip its first pass too:
// the caller starts it on a database no process has served in that period (forgetReleaseOnePasses).
func (r *releaseOneIndexRoll) writeThenStartIndexedBase(t *testing.T, write func(base *dispatchProcess)) (writer, indexer *dispatchProcess) {
	t.Helper()
	release := r.holdIndex(t, "the writing base process's start")
	writer = r.startIndexedBase(t)
	write(writer)
	release()
	return writer, r.startIndexedBase(t)
}

// installReleaseOneIndexCounter installs the trigger that counts each write of body_sha256 on a
// comment's or a message's block state made with the mirroring guard off.
func installReleaseOneIndexCounter(t *testing.T, database *store.Store) {
	t.Helper()
	releaseOneExec(t, database, "install the index counter", `
		create table if not exists release_one_index_writes (post uuid not null, side text not null, at timestamptz not null default clock_timestamp());
		create or replace function release_one_comment_index_write() returns trigger language plpgsql as $$
		begin
		  if coalesce(current_setting('dispatch.mirroring', true), '') <> 'on' and new.body_sha256 is not null
		     and (tg_op = 'INSERT' or old.body_sha256 is distinct from new.body_sha256) then
		    insert into release_one_index_writes (post, side) values (new.comment_id, 'comment');
		  end if;
		  return new;
		end $$;
		create or replace function release_one_message_index_write() returns trigger language plpgsql as $$
		begin
		  if coalesce(current_setting('dispatch.mirroring', true), '') <> 'on' and new.body_sha256 is not null
		     and (tg_op = 'INSERT' or old.body_sha256 is distinct from new.body_sha256) then
		    insert into release_one_index_writes (post, side) values (new.message_id, 'message');
		  end if;
		  return new;
		end $$;
		drop trigger if exists release_one_comment_index_write on comment_block_state;
		create trigger release_one_comment_index_write after insert or update on comment_block_state
		  for each row execute function release_one_comment_index_write();
		drop trigger if exists release_one_message_index_write on message_block_state;
		create trigger release_one_message_index_write after insert or update on message_block_state
		  for each row execute function release_one_message_index_write();`)
}

// releaseOneIndexWrites is how many times post was indexed in effect: the counted writes of its
// body_sha256 on either side.
func releaseOneIndexWrites(t *testing.T, database *store.Store, post string) int {
	t.Helper()
	return releaseOneCount(t, database, "count the index writes of "+post,
		`select count(*) from release_one_index_writes where post = $1::uuid`, post)
}

// releaseOneWindow is one window row of a post on one side.
type releaseOneWindow struct {
	ID, Text string
	Vector   bool
}

// releaseOneWindows is every window row of post on side ("comment" or "message"), in id order.
func releaseOneWindows(t *testing.T, database *store.Store, side, post string) []releaseOneWindow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, text_snapshot, embedding is not null
		from embeddings where kind = $1 and id like $2 order by id`, side+"_block", side+"/"+post+"#%")
	if err != nil {
		t.Fatalf("read the windows of %s: %v", post, err)
	}
	defer rows.Close()
	var windows []releaseOneWindow
	for rows.Next() {
		var window releaseOneWindow
		if err := rows.Scan(&window.ID, &window.Text, &window.Vector); err != nil {
			t.Fatalf("read a window of %s: %v", post, err)
		}
		windows = append(windows, window)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the windows of %s: %v", post, err)
	}
	return windows
}

// releaseOneWindowTexts is the texts of windows, sorted.
func releaseOneWindowTexts(windows []releaseOneWindow) []string {
	var texts []string
	for _, window := range windows {
		texts = append(texts, window.Text)
	}
	slices.Sort(texts)
	return texts
}

// releaseOneOwes is how many of posts, on side ("comment" or "message"), owe a block index or
// windows, or hold no block state there.
func releaseOneOwes(t *testing.T, database *store.Store, side string, posts ...string) int {
	t.Helper()
	return releaseOneCount(t, database, "count the posts that owe an index or windows on the "+side+" side", `
		select count(*) from unnest($1::uuid[]) p
		where not exists (select from `+side+`_block_state s where s.`+side+`_id = p and s.body_sha256 is not null and s.owed_at is null and s.windows_owed_at is null)`, posts)
}

// awaitReleaseOneIndexed waits until each of posts owes no block index and no windows on side.
func awaitReleaseOneIndexed(t *testing.T, database *store.Store, what, side string, posts ...string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		owes := releaseOneOwes(t, database, side, posts...)
		return fmt.Sprintf("%d owe", owes), owes == 0
	})
}

// awaitReleaseOneDrained waits until each of posts owes no block index and no windows on side and
// each of its windows there, of which it has one or more, holds a vector.
func awaitReleaseOneDrained(t *testing.T, database *store.Store, what, side string, posts ...string) {
	t.Helper()
	awaitReleaseOneIndexed(t, database, what, side, posts...)
	for _, post := range posts {
		releaseOneEmbeddedBefore(t, database, side, post)
	}
}

// requireReleaseOneEmbeddedOnce fails the test naming each window text of posts the fixture
// embedded, across both builds' keys, other than once for each window that holds it: each side of a
// moved post has windows of its own.
func requireReleaseOneEmbeddedOnce(t *testing.T, roll *releaseOneIndexRoll, what string, posts ...string) {
	t.Helper()
	calls := roll.fake.textCalls("")
	for _, post := range posts {
		windows := map[string]int{}
		for _, side := range []string{"comment", "message"} {
			for _, window := range releaseOneWindows(t, roll.database, side, post) {
				windows[window.Text]++
			}
		}
		for text, held := range windows {
			if calls[text] != held {
				t.Errorf("%s: a text of %d windows of %s was embedded %d times, want once for each: %q", what, held, post, calls[text], text)
			}
		}
	}
}

// requireReleaseOneIndexedOnce fails the test naming each of posts not indexed exactly once in
// effect.
func requireReleaseOneIndexedOnce(t *testing.T, database *store.Store, what string, posts ...string) {
	t.Helper()
	for _, post := range posts {
		if writes := releaseOneIndexWrites(t, database, post); writes != 1 {
			t.Errorf("%s: %s was indexed %d times in effect, want once", what, post, writes)
		}
	}
}

// releaseOneParagraphs is a body of count paragraphs, each holding words of its own built from
// stem, so each paragraph's window text is the post's own.
func releaseOneParagraphs(stem string, count int) string {
	var paragraphs []string
	for index := range count {
		paragraphs = append(paragraphs, fmt.Sprintf("%s paragraph %d holds words %s%d and %s%dx of its own.", stem, index, stem, index, stem, index))
	}
	return strings.Join(paragraphs, "\n\n")
}

// releaseOneEmbeddedBefore waits until each window of post on side holds a vector.
func releaseOneEmbeddedBefore(t *testing.T, database *store.Store, side, post string) {
	t.Helper()
	testwait.Until(t, "the windows of "+post+" to be embedded", func() ([]releaseOneWindow, bool) {
		windows := releaseOneWindows(t, database, side, post)
		return windows, len(windows) > 0 && !slices.ContainsFunc(windows, func(window releaseOneWindow) bool { return !window.Vector })
	})
}

// releaseOneMovedOwedNotOf counts the owed records of moved posts other than posts on the comment
// side: block states that owe an index or windows.
func releaseOneMovedOwedNotOf(t *testing.T, database *store.Store, posts ...string) int {
	t.Helper()
	return releaseOneCount(t, database, "count the other moved posts' owed records", `
		select count(*) from comment_block_state s join comments c on c.id = s.comment_id
		where c.moved and not (s.comment_id = any($1::uuid[])) and (s.owed_at is not null or s.windows_owed_at is not null)`, posts)
}
