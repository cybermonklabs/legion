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

type releaseOneIndexRoll struct {
	*releaseOneRoll
	fake *azureEmbeddingsFake
}

func newReleaseOneIndexRoll(t *testing.T, migrated bool) *releaseOneIndexRoll {
	t.Helper()
	roll := &releaseOneIndexRoll{releaseOneRoll: newReleaseOneRoll(t, migrated), fake: startAzureEmbeddingsFake(t)}
	installReleaseOneIndexCounter(t, roll.database)
	return roll
}

func (r *releaseOneIndexRoll) startIndexedBase(t *testing.T) *dispatchProcess {
	t.Helper()
	return r.startBase(t, releaseOneEmbedderEnv(r.fake, releaseOneBaseSender))
}

func (r *releaseOneIndexRoll) startIndexedHead(t *testing.T) *dispatchProcess {
	t.Helper()
	return r.startHead(t, releaseOneEmbedderEnv(r.fake, releaseOneHeadSender))
}

func (r *releaseOneIndexRoll) holdIndex(t *testing.T, label string, processes ...*dispatchProcess) func() {
	t.Helper()
	return holdWorkerLeases(t, label, r.database, append([]string{docs.BlockIndexLease, docs.MovedPostsLease}, formsLeases...), processes...)
}

func (r *releaseOneIndexRoll) writeThenStartIndexedBase(t *testing.T, write func(base *dispatchProcess)) (writer, indexer *dispatchProcess) {
	t.Helper()
	release := r.holdIndex(t, "the writing base process's start")
	writer = r.startIndexedBase(t)
	write(writer)
	release()
	return writer, r.startIndexedBase(t)
}

func installReleaseOneIndexCounter(t *testing.T, database *store.Store) {
	t.Helper()
	releaseOneExec(t, database, "install the index counter", `
		create table if not exists release_one_index_writes (post uuid not null, at timestamptz not null default clock_timestamp());
		create or replace function release_one_comment_index_write() returns trigger language plpgsql as $$
		begin
		  if coalesce(current_setting('dispatch.mirroring', true), '') <> 'on' and new.body_sha256 is not null
		     and (tg_op = 'INSERT' or old.body_sha256 is distinct from new.body_sha256) then
		    insert into release_one_index_writes (post) values (new.comment_id);
		  end if;
		  return new;
		end $$;
		drop trigger if exists release_one_comment_index_write on comment_block_state;
		create trigger release_one_comment_index_write after insert or update on comment_block_state
		  for each row execute function release_one_comment_index_write();`)
}

func releaseOneIndexWrites(t *testing.T, database *store.Store, post string) int {
	t.Helper()
	return releaseOneCount(t, database, "count the index writes of "+post,
		`select count(*) from release_one_index_writes where post = $1::uuid`, post)
}

type releaseOneWindow struct {
	ID, Text string
	Vector   bool
}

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

func releaseOneWindowTexts(windows []releaseOneWindow) []string {
	var texts []string
	for _, window := range windows {
		texts = append(texts, window.Text)
	}
	slices.Sort(texts)
	return texts
}

func releaseOneOwes(t *testing.T, database *store.Store, side string, posts ...string) int {
	t.Helper()
	return releaseOneCount(t, database, "count the posts that owe an index or windows on the "+side+" side", `
		select count(*) from unnest($1::uuid[]) p
		where not exists (select from `+side+`_block_state s where s.`+side+`_id = p and s.body_sha256 is not null and s.owed_at is null and s.windows_owed_at is null)`, posts)
}

func awaitReleaseOneIndexed(t *testing.T, database *store.Store, what, side string, posts ...string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		owes := releaseOneOwes(t, database, side, posts...)
		return fmt.Sprintf("%d owe", owes), owes == 0
	})
}

func awaitReleaseOneDrained(t *testing.T, database *store.Store, what, side string, posts ...string) {
	t.Helper()
	awaitReleaseOneIndexed(t, database, what, side, posts...)
	for _, post := range posts {
		releaseOneEmbeddedBefore(t, database, side, post)
	}
}

func requireReleaseOneIndexedOnce(t *testing.T, database *store.Store, what string, posts ...string) {
	t.Helper()
	for _, post := range posts {
		if writes := releaseOneIndexWrites(t, database, post); writes != 1 {
			t.Errorf("%s: %s was indexed %d times in effect, want once", what, post, writes)
		}
	}
}

func releaseOneParagraphs(stem string, count int) string {
	var paragraphs []string
	for index := range count {
		paragraphs = append(paragraphs, fmt.Sprintf("%s paragraph %d holds words %s%d and %s%dx of its own.", stem, index, stem, index, stem, index))
	}
	return strings.Join(paragraphs, "\n\n")
}

func releaseOneEmbeddedBefore(t *testing.T, database *store.Store, side, post string) {
	t.Helper()
	testwait.Until(t, "the windows of "+post+" to be embedded", func() ([]releaseOneWindow, bool) {
		windows := releaseOneWindows(t, database, side, post)
		return windows, len(windows) > 0 && !slices.ContainsFunc(windows, func(window releaseOneWindow) bool { return !window.Vector })
	})
}
