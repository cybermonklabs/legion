//go:build twobuild_release_one

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// requireNoOwnerlessCommentNamesAnOwnedItem is the subtest no_ownerless_comment_names_an_owned_item
// that each roll of c-rollout's rows ends with, on that roll's own database: no comment of no issue
// and no document, a direct post or a carried post to a role, whichever build wrote it, holds an
// ask_id or a reply_to naming a comment an issue or a document owns. The base's reply-chain reads
// follow those columns to an issue's, a document's or an ask's thread, so such a post would show
// there. It fails naming each such comment and what it names.
func requireNoOwnerlessCommentNamesAnOwnedItem(t *testing.T, database *store.Store) {
	t.Helper()
	t.Run("no_ownerless_comment_names_an_owned_item", func(t *testing.T) {
		for _, named := range releaseOneStrings(t, database, "read each comment of no owner that names an owned item", `
			select concat_ws(' ', 'comment ' || c.id::text,
			       case when c.ask_id is not null then 'holds ask_id ' || c.ask_id::text end,
			       case when parent.issue_key is not null or parent.artifact_id is not null
			            then 'replies to comment ' || parent.id::text || coalesce(' of issue ' || parent.issue_key, ' of document ' || parent.artifact_id::text) end)
			from comments c
			left join comments parent on parent.id = c.reply_to
			where c.issue_key is null and c.artifact_id is null
			  and (c.ask_id is not null or parent.issue_key is not null or parent.artifact_id is not null)
			order by c.id`) {
			t.Errorf("an ownerless comment names an owned item: %s", named)
		}
	})
}
