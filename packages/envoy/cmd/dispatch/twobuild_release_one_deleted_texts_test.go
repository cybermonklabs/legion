//go:build twobuild_release_one

// The row of a moved post's block texts once the post is deleted (c-rollout step 19): the base
// reads a comment block's text from comment_block_texts alone, so a delete on either side must
// leave no revision's text there, and release 1's texts arm must record none for a revision that
// was still queued when the post was deleted.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseOneDeletedBlockRef is the comment address of block of post on issue, pinned to revision
// where revision is above 0.
func releaseOneDeletedBlockRef(issue, post, block string, revision int) string {
	ref := refs.ItemBlockRef(refs.ItemComment, &issue, "", "", post, block)
	if revision > 0 {
		ref += "@v" + strconv.Itoa(revision)
	}
	return ref
}

// releaseOneDeletedBlockRead is p's answer to GET /api/v1/references?to=ref under the person scope
// with Dispatch-Trees: 1, as the dashboard's block card reads a block reference, and the text it
// gives: its pin's for a 200 that carries a pin, else its node's.
func releaseOneDeletedBlockRead(t *testing.T, p *dispatchProcess, ref string) (httpAnswer, string) {
	t.Helper()
	header := asReleaseOnePerson()
	header.Set("Dispatch-Trees", "1")
	answer := releaseOneCall(t, p, http.MethodGet, "/api/v1/references?"+url.Values{"to": {ref}}.Encode(), nil, header)
	if answer.status != http.StatusOK {
		return answer, ""
	}
	var read struct {
		Node struct {
			Text string `json:"text"`
			Pin  *struct {
				Text string `json:"text"`
			} `json:"pin"`
		} `json:"node"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode the block read of %s: %v: %s", ref, err, answer)
	}
	if read.Node.Pin != nil {
		return answer, read.Node.Pin.Text
	}
	return answer, read.Node.Text
}

// requireReleaseOneDeletedBlockText fails the test unless p's read of ref answers 200 with want.
func requireReleaseOneDeletedBlockText(t *testing.T, p *dispatchProcess, ref, want, what string) {
	t.Helper()
	if answer, text := releaseOneDeletedBlockRead(t, p, ref); answer.status != http.StatusOK || text != want {
		t.Errorf("%s: the base's read of %s gives %q: %s, want 200 with %q", what, ref, text, answer, want)
	}
}

// requireReleaseOneNoDeletedText fails the test for each read by p of a block post ever held, at
// the present and pinned to each revision up to the post's own, that answers other than 200 or 404
// or holds stem, a word each of the post's texts holds and no other part of an answer does.
func requireReleaseOneNoDeletedText(t *testing.T, roll *releaseOneRoll, p *dispatchProcess, issue, post, stem, what string) {
	t.Helper()
	var revision int
	releaseOneScan(t, roll.database, "read the revision of "+post, `select revision from comment_block_state where comment_id = $1::uuid`, []any{post}, &revision)
	blocks := releaseOneStrings(t, roll.database, "list every block of "+post, `select block_id from comment_blocks where comment_id = $1::uuid order by block_id`, post)
	if len(blocks) == 0 {
		t.Fatalf("%s: %s holds no block to read", what, post)
	}
	for _, block := range blocks {
		for pin := 0; pin <= revision; pin++ {
			ref := releaseOneDeletedBlockRef(issue, post, block, pin)
			answer, _ := releaseOneDeletedBlockRead(t, p, ref)
			if answer.status != http.StatusOK && answer.status != http.StatusNotFound {
				t.Errorf("%s: the base's read of %s: %s, want 200 or 404", what, ref, answer)
			} else if strings.Contains(string(answer.body), stem) {
				t.Errorf("%s: the base's read of %s gives the deleted post's text: %s", what, ref, answer)
			}
		}
	}
}

// releaseOneDeletedRevision is the body of three paragraphs from stem with its second paragraph
// changed in place and a fourth added, so its revision lists a changed and an added block.
func releaseOneDeletedRevision(stem string) string {
	paragraphs := strings.Split(releaseOneParagraphs(stem, 3), "\n\n")
	paragraphs[1] = fmt.Sprintf("Revised %s paragraph 1 holds %srevised words.", stem, stem)
	paragraphs = append(paragraphs, fmt.Sprintf("Added %s paragraph 3 holds %sadded words.", stem, stem))
	return strings.Join(paragraphs, "\n\n")
}

// TestAMovedPostDeletedOnTheBaseGivesNoBlockText: the base writes issue posts P and P2 and indexes
// them before release 1's migrate step, which records revision 1's block texts of each. While the
// test holds release 1's moved-posts lease, a base message-route edit of each queues its revision 2
// and release 1's comment route deletes P2; a release-1 process started with the lease free then
// runs its texts arm, which records P's revision 2 and drops P2's. The base reads P's blocks by the
// comment's address with each revision's text, unpinned and pinned. Once a base message-route
// delete of P, no read by the base of a block of P or of P2 by the comment's address under the
// person scope, unpinned or pinned to any revision, gives any of its text.
//
// Production changes that fail it: a mirrored base delete that queues its revision for the texts
// arm in place of clearing the recorded texts (base_delete_queues_texts.patch): P's reads give
// revision 1's and revision 2's texts; and a texts arm that records the queued revision of a
// deleted post (texts_arm_records_deleted.patch): P2's reads pinned to revision 2 give its text.
func TestAMovedPostDeletedOnTheBaseGivesNoBlockText(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, false)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	const pStem, p2Stem = "limadel", "mikedel"
	pFirst, p2First := releaseOneParagraphs(pStem, 3), releaseOneParagraphs(p2Stem, 3)
	pSecond, p2Second := releaseOneDeletedRevision(pStem), releaseOneDeletedRevision(p2Stem)

	// The writing base process starts while the test holds the index leases, so it skips its block
	// index's first pass; the next base process's first pass, at its start, indexes both posts.
	release := holdWorkerLeases(t, "the writing base process's start", roll.database, append([]string{docs.BlockIndexLease}, formsLeases...))
	writer := roll.startBase(t)
	issue := roll.makeIssue(t, writer, "RDT")
	p := releaseOneIssueMessage(t, writer, issue, pFirst, "", nil)
	p2 := releaseOneIssueMessage(t, writer, issue, p2First, "", nil)
	stop(t, writer)
	release()
	base := roll.startBase(t)
	testwait.Until(t, "the base to index P and P2", func() (int, bool) {
		indexed := releaseOneCount(t, roll.database, "read the posts' block state", `
			select count(*) from message_block_state s join messages m on m.id = s.message_id
			where s.message_id = any($1::uuid[]) and s.owed_at is null
			  and s.body_sha256 = encode(sha256(convert_to(m.body, 'UTF8')), 'hex')`, []string{p, p2})
		return indexed, indexed == 2
	})

	head := roll.startHead(t)
	currentBlocks := func(post string) []string {
		return releaseOneStrings(t, roll.database, "list the current blocks of "+post,
			`select block_id from comment_blocks where comment_id = $1::uuid and position is not null order by position`, post)
	}
	pBlocks, p2Blocks := currentBlocks(p), currentBlocks(p2)
	if len(pBlocks) != 3 || len(p2Blocks) != 3 {
		t.Fatalf("after the migrate step P holds the blocks %v and P2 %v, want their three paragraphs each", pBlocks, p2Blocks)
	}
	for index, paragraph := range itemblocks.Split(p2First) {
		requireReleaseOneDeletedBlockText(t, base, releaseOneDeletedBlockRef(issue, p2, p2Blocks[index], 1), paragraph.Text, "P2 at revision 1")
	}

	holdArm := holdWorkerLeases(t, "release 1's texts arm", roll.database, []string{docs.MovedPostsLease}, head)
	for post, body := range map[string]string{p: pSecond, p2: p2Second} {
		requireReleaseOneStatus(t, "the base's edit of "+post, releaseOneCall(t, base, http.MethodPatch, "/api/v1/messages/"+post,
			map[string]any{"body": body}, asReleaseOnePerson()), http.StatusOK)
		if queued := releaseOneCount(t, roll.database, "count the queued revision 2 of "+post,
			`select count(*) from comment_block_texts_owed where comment_id = $1::uuid and revision = 2`, post); queued != 1 {
			t.Fatalf("the base's edit of %s queued %d rows of revision 2 for the texts arm, want one", post, queued)
		}
	}
	requireReleaseOneStatus(t, "release 1's delete of P2", releaseOneCall(t, head, http.MethodDelete, "/api/v1/comments/"+p2, nil, asReleaseOnePerson()), http.StatusOK)
	if queued := releaseOneCount(t, roll.database, "count P2's queued revisions",
		`select count(*) from comment_block_texts_owed where comment_id = $1::uuid`, p2); queued == 0 {
		t.Fatalf("release 1's delete of P2 took its queued revision, so no run of the texts arm meets it")
	}
	// The arm runs in a release-1 process's moved posts' tick, at the process's start and then a full
	// interval (30 s) after a tick whose lease the test held. A process started with the lease free
	// and the periods of that lease forgotten runs it at its start; no base process takes that lease.
	stop(t, head)
	holdArm()
	releaseOneExec(t, roll.database, "forget the periods the moved posts' tick served",
		`delete from duty_passes where lease = $1 or lease like $1 || '/%'`, docs.MovedPostsLease)
	roll.startHead(t)
	testwait.Until(t, "release 1's texts arm to drain P's and P2's queued revisions", func() (int, bool) {
		queued := releaseOneCount(t, roll.database, "count P's and P2's queued revisions",
			`select count(*) from comment_block_texts_owed where comment_id = any($1::uuid[])`, []string{p, p2})
		return queued, queued == 0
	})

	pSecondBlocks := currentBlocks(p)
	pSecondSplit := itemblocks.Split(pSecond)
	if len(pSecondBlocks) != len(pSecondSplit) {
		t.Fatalf("after the base's edit P holds the blocks %v, want one for each of its %d paragraphs", pSecondBlocks, len(pSecondSplit))
	}
	for index, paragraph := range itemblocks.Split(pFirst) {
		requireReleaseOneDeletedBlockText(t, base, releaseOneDeletedBlockRef(issue, p, pBlocks[index], 1), paragraph.Text, "P at revision 1")
	}
	for index, paragraph := range pSecondSplit {
		for _, pin := range []int{0, 2} {
			requireReleaseOneDeletedBlockText(t, base, releaseOneDeletedBlockRef(issue, p, pSecondBlocks[index], pin), paragraph.Text, "P at revision 2")
		}
	}

	requireReleaseOneStatus(t, "the base's delete of P", releaseOneCall(t, base, http.MethodDelete, "/api/v1/messages/"+p, nil, asReleaseOnePerson()), http.StatusOK)
	requireReleaseOneNoDeletedText(t, roll, base, issue, p, pStem, "P, deleted on the base")
	requireReleaseOneNoDeletedText(t, roll, base, issue, p2, p2Stem, "P2, deleted on release 1 with a base edit queued")
	requireNoOwnerlessCommentNamesAnOwnedItem(t, roll.database)
}
