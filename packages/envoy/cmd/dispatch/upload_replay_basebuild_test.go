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

// replayBlock is one block of a document's text read with blocks=true: its id and its type, the
// markdown its range indexes, which is what it holds, and holder, the id of the innermost typed
// block that holds it, "" for one no typed block holds.
type replayBlock struct {
	id, kind, markdown, holder string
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
	// The typed blocks whose range holds the block read now, innermost last: the list names each
	// block in document order, and a block's range holds every block inside it.
	type typed struct {
		id string
		to int
	}
	var open []typed
	for _, block := range answer.Blocks {
		if block.From < 0 || block.To > len(answer.Markdown) || block.From > block.To {
			t.Fatalf("the block %s of %s ranges [%d, %d) over %d bytes", block.ID, artifactID, block.From, block.To, len(answer.Markdown))
		}
		for len(open) > 0 && open[len(open)-1].to <= block.From {
			open = open[:len(open)-1]
		}
		holder := ""
		if len(open) > 0 {
			holder = open[len(open)-1].id
		}
		markdown := answer.Markdown[block.From:block.To]
		blocks = append(blocks, replayBlock{id: block.ID, kind: block.Type, markdown: markdown, holder: holder})
		if strings.HasPrefix(markdown, ":::") {
			open = append(open, typed{id: block.ID, to: block.To})
		}
	}
	return blocks
}

// uniqueContents is the id of each block whose type, markdown and holder no other block of blocks
// shares. The holder is part of what a block is: a typed block whose markdown names another id is
// another block (pmdoc's carryKept), and a block the upload put inside it is one of its own, so
// a paragraph moved into a new typed block is no block both texts hold.
func uniqueContents(blocks []replayBlock) map[string]string {
	ids, seen := map[string]string{}, map[string]int{}
	for _, block := range blocks {
		key := block.holder + "\x00" + block.kind + "\x00" + block.markdown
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

// settledReplay is settledDocument with a bound a document of a megabyte settles within: its
// settlement reads, stamps and indexes every block of the text, which can take minutes in a slow
// pod where a small document takes a second.
func settledReplay(t *testing.T, ctx context.Context, p *dispatchProcess, database *pgx.Conn, artifactID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Minute)
	for {
		time.Sleep(2 * oneAnswerSettleDelay)
		p.call(t, http.MethodPost, "/api/v1/artifacts/_test/quiesce", "", http.StatusOK)
		var owed bool
		if err := database.QueryRow(ctx, `select exists (select 1 from doc_settlements_pending where artifact_id = $1::uuid)`, artifactID).Scan(&owed); err != nil {
			t.Fatalf("read whether %s owes a settlement: %v", artifactID, err)
		}
		if !owed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s still owes a settlement after 15m", artifactID)
		}
	}
}

// replayFindings is what a replay found against one build: each block both texts hold, once
// each, that the upload gave another id, and each comment whose anchor_block names no block, or
// another block than the paragraph that holds its quote.
type replayFindings struct {
	kept     int
	lost     []string
	misnamed []string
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
	defer database.Close(ctx)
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
	before := uniqueContents(readReplayBlocks(t, p, artifactID))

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
			parts := strings.SplitN(key, "\x00", 3)
			found.lost = append(found.lost, fmt.Sprintf("the %s %.60q took %s in place of %s", parts[1], parts[2], got, id))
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
// head each block both texts hold, once each, keeps its id, and each comment's anchor_block names
// the paragraph that holds its quote. Under the base release the same replay loses ids, which is
// the control that the replay reaches the defect.
func TestAReplayedUploadKeepsTheIDsOfTheBlocksItLeavesUnchanged(t *testing.T) {
	input := readReplayInput(t)
	base := baseRelease(t)
	head := cmdtest.BuildStamped(t, "envoy-dispatch", headBuildStamp)

	atHead := replayUpload(t, head, input)
	t.Logf("this head: %d blocks both texts hold, %d took another id, %d comments name another block",
		atHead.kept, len(atHead.lost), len(atHead.misnamed))
	if atHead.kept == 0 {
		t.Fatal("this head's replay found no block both texts hold, so it compared nothing")
	}
	for _, lost := range atHead.lost {
		t.Errorf("this head: %s", lost)
	}
	for _, misnamed := range atHead.misnamed {
		t.Errorf("this head: %s", misnamed)
	}

	atBase := replayUpload(t, base, input)
	t.Logf("the base release: %d blocks both texts hold, %d took another id, %d comments name another block",
		atBase.kept, len(atBase.lost), len(atBase.misnamed))
	for _, misnamed := range atBase.misnamed {
		t.Logf("the base release: %s", misnamed)
	}
	if len(atBase.lost) == 0 {
		t.Error("the base release's replay kept every id, so the replay does not reach the defect it is the control of")
	}
}
