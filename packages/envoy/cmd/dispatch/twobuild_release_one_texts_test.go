//go:build twobuild_release_one

// The row of release 1's migrate step that records the block texts the copy queued
// (drainCopiedBlockTexts in migrate.go): the base reads a copied post's block by the comment's
// address with its text, and takes a quote of it, before any process of release 1 serves.

package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseOneBlockCardText is the text of the node that p answers for ref to GET
// /api/v1/references?to=ref with Dispatch-Trees: 1, as the dashboard's block card reads a block
// reference (readBlockCard, of the twobuild rows).
func releaseOneBlockCardText(t *testing.T, p *dispatchProcess, ref string) string {
	t.Helper()
	header := asReleaseOnePerson()
	header.Set("Dispatch-Trees", "1")
	path := "/api/v1/references?" + url.Values{"to": {ref}}.Encode()
	answer := requireReleaseOneStatus(t, "the block card of "+ref, releaseOneCall(t, p, http.MethodGet, path, nil, header), http.StatusOK)
	var read struct {
		Node struct {
			Text string `json:"text"`
		} `json:"node"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode GET %s: %v: %s", path, err, answer)
	}
	return read.Node.Text
}

// TestTheBaseReadsACopiedPostsBlocksAfterTheMigrateStep: the base writes an issue post and indexes
// it, then this tree's migrate step runs beside the base with no process of release 1 started, so
// no texts arm runs. The step's copy queues revision 1 of the post, and its drain records that
// revision's block texts: no row of the post is left in comment_block_texts_owed, the base's block
// card of the post's paragraph, read by the comment's address as the dashboard reads it, holds the
// paragraph's text, and the base takes a reply on that block quoting words of it.
//
// Production change that fails it: a migrate step that does not drain the copy's queue
// (copied_texts_drain_not_called.patch): the post's row stays queued, and the base, which reads a
// comment block's text from comment_block_texts alone, draws an empty card and refuses the quote.
func TestTheBaseReadsACopiedPostsBlocksAfterTheMigrateStep(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	const body = "# Copied\n\nThe copied post's paragraph holds limarelease words."
	const quote = "limarelease words"
	// The first base process starts while the test holds the index leases, so it skips its block
	// index's first pass; the second one's first pass, at its start, indexes the post.
	release := holdWorkerLeases(t, "the writing base process's start", roll.database, append([]string{docs.BlockIndexLease}, formsLeases...))
	writer := roll.startBase(t)
	issue := roll.makeIssue(t, writer, "RTD")
	post := releaseOneIssueMessage(t, writer, issue, body, "", nil)
	release()
	base := roll.startBase(t)
	testwait.Until(t, "the base to index the post", func() (int, bool) {
		indexed := releaseOneCount(t, roll.database, "read the post's block state", `
			select count(*) from message_block_state s join messages m on m.id = s.message_id
			where s.message_id = $1::uuid and s.owed_at is null
			  and s.body_sha256 = encode(sha256(convert_to(m.body, 'UTF8')), 'hex')`, post)
		return indexed, indexed == 1
	})

	roll.logActions(t)
	started := time.Now()
	roll.migrateLane(t, roll.executable)
	t.Logf("phase=head migration elapsed=%s", time.Since(started))
	roll.actionsAt = time.Now()

	if queued := releaseOneCount(t, roll.database, "count the post's queued block texts",
		`select count(*) from comment_block_texts_owed where comment_id = $1::uuid`, post); queued != 0 {
		t.Errorf("after the migrate step comment_block_texts_owed holds %d rows of the copied post, want none", queued)
	}
	var block string
	releaseOneScan(t, roll.database, "read the block of the post's paragraph",
		`select block_id from comment_blocks where comment_id = $1::uuid and position = 1`, []any{post}, &block)
	want := itemblocks.Split(body)[1].Text
	ref := refs.ItemBlockRef(refs.ItemComment, &issue, "", "", post, block)
	if text := releaseOneBlockCardText(t, base, ref); text != want {
		t.Errorf("the base's block card of %s holds the text %q, want the paragraph's text %q", ref, text, want)
	}
	reply := releaseOneCall(t, base, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "A base reply quoting the copied post.", "reply_to": post, "reply_to_block": block, "quote": quote,
	}, asReleaseOnePerson())
	if reply.status != http.StatusCreated {
		t.Errorf("the base's reply on %s quoting %q: %s, want %d", ref, quote, reply, http.StatusCreated)
	}
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}
