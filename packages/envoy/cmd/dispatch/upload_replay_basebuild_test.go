//go:build basebuild

// The basebuild tag, and how a test of it is run: store_census_test.go. This file's test reads the
// base release the Verification document's preamble builds once per head (baseRelease), and a
// replay: two versions of one document and the quotes of the comments on it, which a caller reads
// from the Dispatch that holds them into the directory UPLOAD_REPLAY_DIR names when the run starts
// (first.md, second.md and quotes.txt, one quote a line), since this repository is public and holds
// none of them. It is run as
//
//	UPLOAD_REPLAY_DIR=<dir> go test -tags basebuild -timeout 30m ./cmd/dispatch -run '^TestAReplayedUploadKeepsTheIDsOfTheBlocksItLeavesUnchanged$' -count=1 -v

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// replayInput is the replay a caller read from Dispatch: a document's text before and after one
// whole-document upload, and the quotes of the comments anchored on it before that upload.
type replayInput struct {
	first, second string
	quotes        []string
}

// blockPointerAttribute is a typed block's attribute that names blocks of documents by their
// dispatch:// address (serves, needs, parent), as a directive's opening line writes it.
var blockPointerAttribute = regexp.MustCompile(` (serves|needs|parent)="[^"]*"`)

// withoutBlockPointers is text with every block pointer attribute taken off its typed blocks: they
// name blocks of documents the replay's database does not hold, which an upload refuses, and the
// replay is of the blocks and their text, which keep their places and their words.
func withoutBlockPointers(text string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		if strings.HasPrefix(line, ":::") {
			lines[index] = blockPointerAttribute.ReplaceAllString(line, "")
		}
	}
	return strings.Join(lines, "\n")
}

func readReplayInput(t *testing.T) replayInput {
	t.Helper()
	dir := os.Getenv("UPLOAD_REPLAY_DIR")
	if dir == "" {
		t.Fatal("UPLOAD_REPLAY_DIR is unset: read the two versions and the quotes into a directory and name it")
	}
	read := func(name string) string {
		bytes, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read the replay's %s: %v", name, err)
		}
		return string(bytes)
	}
	input := replayInput{first: withoutBlockPointers(read("first.md")), second: withoutBlockPointers(read("second.md"))}
	for line := range strings.SplitSeq(read("quotes.txt"), "\n") {
		if line != "" {
			input.quotes = append(input.quotes, line)
		}
	}
	if len(input.quotes) == 0 {
		t.Fatal("the replay's quotes.txt holds no quote")
	}
	for _, quote := range input.quotes {
		if strings.Count(input.first, quote) != 1 || strings.Count(input.second, quote) != 1 {
			t.Fatalf("the quote %q stands %d times in first.md and %d times in second.md, want once in each",
				quote, strings.Count(input.first, quote), strings.Count(input.second, quote))
		}
	}
	return input
}

// replayBlock is one block of a document's text read with blocks=true: its id and its type, and
// the markdown its range indexes, which is what it holds.
type replayBlock struct {
	id, kind, markdown string
}

// readReplayBlocks is every block of the document as the text route answers it with blocks=true.
func readReplayBlocks(t *testing.T, p *dispatchProcess, artifactID string) []replayBlock {
	t.Helper()
	body := p.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text?blocks=true", "", http.StatusOK)
	var answer struct {
		Markdown string `json:"markdown"`
		Blocks   []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			From int    `json:"from"`
			To   int    `json:"to"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the blocks of %s: %v", artifactID, err)
	}
	if len(answer.Blocks) == 0 {
		t.Fatalf("the text of %s lists no block", artifactID)
	}
	blocks := make([]replayBlock, 0, len(answer.Blocks))
	for _, block := range answer.Blocks {
		if block.From < 0 || block.To > len(answer.Markdown) || block.From > block.To {
			t.Fatalf("the block %s of %s ranges [%d, %d) over %d bytes", block.ID, artifactID, block.From, block.To, len(answer.Markdown))
		}
		blocks = append(blocks, replayBlock{id: block.ID, kind: block.Type, markdown: answer.Markdown[block.From:block.To]})
	}
	return blocks
}

// uniqueContents is the id of each block whose type and markdown no other block of the whole
// document shares, under any parent: an upload keeps the id of such a block wherever it moved it.
func uniqueContents(blocks []replayBlock) map[string]string {
	ids, seen := map[string]string{}, map[string]int{}
	for _, block := range blocks {
		key := block.kind + "\x00" + block.markdown
		seen[key]++
		ids[key] = block.id
	}
	for key, count := range seen {
		if count > 1 {
			delete(ids, key)
		}
	}
	return ids
}

// heldInPlace pairs each block of before that is not unique in both texts with the block of after
// that R5 says keeps its id: a block in a gap between two blocks unique in both texts that keep
// their places, where the gap reads the same in both. An anchor keeps its place where no other
// block unique in both texts crosses it, so every longest common subsequence of those blocks holds
// it. The gap is read in document order, parents and children alike, so a gap that reads the same
// holds the same blocks under the same parents.
func heldInPlace(before, after []replayBlock) [][2]replayBlock {
	key := func(block replayBlock) string { return block.kind + "\x00" + block.markdown }
	count := func(blocks []replayBlock) map[string]int {
		counts := map[string]int{}
		for _, block := range blocks {
			counts[key(block)]++
		}
		return counts
	}
	inBefore, inAfter := count(before), count(after)
	at := map[string]int{}
	for index, block := range after {
		at[key(block)] = index
	}
	type anchor struct{ before, after int }
	var anchors []anchor
	for index, block := range before {
		if k := key(block); inBefore[k] == 1 && inAfter[k] == 1 {
			anchors = append(anchors, anchor{before: index, after: at[k]})
		}
	}
	inPlace := make([]bool, len(anchors))
	for i, a := range anchors {
		inPlace[i] = true
		for j, b := range anchors {
			if i != j && (a.before < b.before) != (a.after < b.after) {
				inPlace[i] = false
				break
			}
		}
	}
	var pairs [][2]replayBlock
	for i := 0; i+1 < len(anchors); i++ {
		p, q := anchors[i], anchors[i+1]
		if !inPlace[i] || !inPlace[i+1] || q.before-p.before != q.after-p.after {
			continue
		}
		same := true
		for offset := 1; offset < q.before-p.before; offset++ {
			if key(before[p.before+offset]) != key(after[p.after+offset]) {
				same = false
				break
			}
		}
		if !same {
			continue
		}
		// A block unique in both texts is an anchor, so every block between two consecutive
		// anchors is repeated in one text or the other: one repeated before, and one unique
		// before that the upload repeated, which uniqueContents leaves out of the texts' unique
		// blocks.
		for offset := 1; offset < q.before-p.before; offset++ {
			pairs = append(pairs, [2]replayBlock{before[p.before+offset], after[p.after+offset]})
		}
	}
	return pairs
}

// settledReplay is settledDocument with a bound a document of a megabyte settles within: its
// settlement reads, stamps and indexes every block of the text, which can take minutes in a slow
// pod where a small document takes a second. It reads the pending-settlement row until the
// server's own timer has settled the document, and only then closes the rooms with the quiesce
// hook, so each later upload loads its room from the store: the hook stops every settle timer and
// ends a settlement that has not opened its transaction (docs.Service.Quiesce), so asking it while
// the document still owes one would cancel the settlement the wait is for.
func settledReplay(t *testing.T, ctx context.Context, p *dispatchProcess, database *pgx.Conn, artifactID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Minute)
	owes := func() bool {
		var owed bool
		if err := database.QueryRow(ctx, `select exists (select 1 from doc_settlements_pending where artifact_id = $1::uuid)`, artifactID).Scan(&owed); err != nil {
			t.Fatalf("read whether %s owes a settlement: %v", artifactID, err)
		}
		if owed && time.Now().After(deadline) {
			t.Fatalf("%s still owes a settlement after 15m", artifactID)
		}
		return owed
	}
	for {
		testwait.UntilPolling(t, 2*oneAnswerSettleDelay, fmt.Sprintf("%s to owe no settlement", artifactID), func() (string, bool) {
			return "owed", !owes()
		})
		// A server still settling another document answers the quiesce hook after the hook's own
		// wait, which then times out; the wait asks again until its deadline.
		answer := quiesceWithin(t, ctx, p, 2*time.Minute)
		if answer.status == http.StatusGatewayTimeout && answer.code() == "TEST_HOOK_TIMEOUT" && time.Now().Before(deadline) {
			continue
		}
		if answer.status != http.StatusOK {
			t.Fatalf("POST /api/v1/artifacts/_test/quiesce: %s, want 200", answer)
		}
		if !owes() {
			return
		}
	}
}

// quiesceWithin asks p's quiesce hook and fails the test if no answer comes within bound: the hook
// answers within its own wait, so a process that answers nothing is stuck, and the package's
// client, which sets no timeout, would leave the wait blocked until the binary's deadline.
func quiesceWithin(t *testing.T, ctx context.Context, p *dispatchProcess, bound time.Duration) httpAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url("/api/v1/artifacts/_test/quiesce"), nil)
	if err != nil {
		t.Fatalf("build the quiesce request: %v", err)
	}
	for name, values := range asUser(dispatchTestLogin) {
		request.Header[name] = values
	}
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("POST /api/v1/artifacts/_test/quiesce: no answer within %s: %v", bound, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the quiesce hook's answer: %v", err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: body}
}

// replayFindings is what a replay found against one build: the blocks both texts hold that R5
// says keep their ids (each block unique in both texts, and each repeated block heldInPlace
// pairs), each of them the upload gave another id, and each comment whose anchor_block names no
// block, or another block than the paragraph that holds its quote.
type replayFindings struct {
	kept, keptRepeated int
	lost               []string
	misnamed           []string
}

// replayUpload writes the replay's first text as a document under binary on a database of its
// own, anchors a comment on each quote, uploads the second text over it and reads what the
// upload left.
func replayUpload(t *testing.T, binary string, input replayInput) replayFindings {
	t.Helper()
	ctx := context.Background()
	databaseURL := storetest.Empty(t)
	database, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	defer func() { _ = database.Close(ctx) }()
	p := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: binary, SigningKey: previousBuildSigningKey, SettleDelay: oneAnswerSettleDelay})
	defer stopProcess(t, p)
	p.waitHealthy(t)
	p.call(t, http.MethodPost, "/api/v1/projects", `{"key":"RPLY","name":"Upload replay"}`, http.StatusCreated)
	issue, _ := createCensusIssue(t, p, "RPLY", "An upload replayed", "The issue of the replayed document.\n")
	upload := func(text string) string {
		answer := p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
			encodeJSON(t, map[string]any{"name": "replayed.md", "content": text}), asUser(dispatchTestLogin))
		if answer.status != http.StatusCreated && answer.status != http.StatusOK {
			t.Fatalf("upload replayed.md: %s", answer)
		}
		var stored struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if err := json.Unmarshal(answer.body, &stored); err != nil {
			t.Fatalf("decode the upload: %v: %s", err, answer.body)
		}
		return stored.Artifact.ID
	}
	artifactID := upload(input.first)
	if artifactID == "" {
		t.Fatal("the first upload answers no artifact id")
	}
	settledReplay(t, ctx, p, database, artifactID)
	comments := make([]string, 0, len(input.quotes))
	for index, quote := range input.quotes {
		body := p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", encodeJSON(t, map[string]any{
			"body":   fmt.Sprintf("Replayed thread %d.", index+1),
			"anchor": map[string]any{"artifact": artifactID, "quote": quote},
		}), http.StatusCreated)
		var comment struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &comment); err != nil || comment.ID == "" {
			t.Fatalf("anchor a comment on %q: %v: %s", quote, err, body)
		}
		comments = append(comments, comment.ID)
	}
	settledReplay(t, ctx, p, database, artifactID)
	beforeBlocks := readReplayBlocks(t, p, artifactID)
	before := uniqueContents(beforeBlocks)

	if again := upload(input.second); again != artifactID {
		t.Fatalf("the second upload wrote the artifact %s, want %s", again, artifactID)
	}
	settledReplay(t, ctx, p, database, artifactID)
	blocks := readReplayBlocks(t, p, artifactID)
	after := uniqueContents(blocks)

	var found replayFindings
	for key, id := range before {
		got, held := after[key]
		if !held {
			continue
		}
		found.kept++
		if got != id {
			kind, markdown, _ := strings.Cut(key, "\x00")
			found.lost = append(found.lost, fmt.Sprintf("the %s %.60q took %s in place of %s", kind, markdown, got, id))
		}
	}
	for _, pair := range heldInPlace(beforeBlocks, blocks) {
		found.keptRepeated++
		if pair[1].id != pair[0].id {
			found.lost = append(found.lost, fmt.Sprintf("the repeated %s %.60q, in a gap whose anchors kept their places, took %s in place of %s",
				pair[0].kind, pair[0].markdown, pair[1].id, pair[0].id))
		}
	}
	for index, quote := range input.quotes {
		var holder string
		for _, block := range blocks {
			if block.kind == "paragraph" && strings.Contains(block.markdown, quote) {
				holder = block.id
			}
		}
		body := p.call(t, http.MethodGet, "/api/v1/comments/"+comments[index], "", http.StatusOK)
		var read struct {
			Comment struct {
				AnchorBlock *struct {
					ID string `json:"id"`
				} `json:"anchor_block"`
				Anchor struct {
					Quote    string `json:"quote"`
					Orphaned bool   `json:"orphaned"`
				} `json:"anchor"`
			} `json:"comment"`
		}
		if err := json.Unmarshal(body, &read); err != nil {
			t.Fatalf("decode the comment on %q: %v: %s", quote, err, body)
		}
		named := ""
		if read.Comment.AnchorBlock != nil {
			named = read.Comment.AnchorBlock.ID
		}
		if holder == "" || named != holder || read.Comment.Anchor.Quote != quote || read.Comment.Anchor.Orphaned {
			found.misnamed = append(found.misnamed, fmt.Sprintf("the comment on %q names the block %q (quote %q, orphaned %t), and the paragraph holding its quote is %q",
				quote, named, read.Comment.Anchor.Quote, read.Comment.Anchor.Orphaned, holder))
		}
	}
	return found
}

// An upload that inserts blocks before typed blocks and moves others out, replayed from a
// document that lost the ids of its unchanged blocks to one (c-upload-ids, part 2): under this
// head each block both texts hold once each keeps its id, so does each repeated block in a gap
// whose two anchors kept their places, and each comment's anchor_block names the paragraph that
// holds its quote. Under the base release the same replay loses ids, which is the control that
// the replay reaches the defect.
func TestAReplayedUploadKeepsTheIDsOfTheBlocksItLeavesUnchanged(t *testing.T) {
	input := readReplayInput(t)
	base := baseRelease(t)
	head := cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp)

	atHead := replayUpload(t, head, input)
	t.Logf("this head: %d blocks both texts hold, %d repeated blocks held in place, %d took another id, %d comments name another block",
		atHead.kept, atHead.keptRepeated, len(atHead.lost), len(atHead.misnamed))
	if atHead.kept == 0 || atHead.keptRepeated == 0 {
		t.Fatal("this head's replay found no unique or no repeated block both texts hold, so it compared too little")
	}
	for _, lost := range atHead.lost {
		t.Errorf("this head: %s", lost)
	}
	for _, misnamed := range atHead.misnamed {
		t.Errorf("this head: %s", misnamed)
	}

	atBase := replayUpload(t, base, input)
	t.Logf("the base release: %d blocks both texts hold, %d repeated blocks held in place, %d took another id, %d comments name another block",
		atBase.kept, atBase.keptRepeated, len(atBase.lost), len(atBase.misnamed))
	for _, misnamed := range atBase.misnamed {
		t.Logf("the base release: %s", misnamed)
	}
	if len(atBase.lost) == 0 {
		t.Error("the base release's replay kept every id, so the replay does not reach the defect it is the control of")
	}
}
