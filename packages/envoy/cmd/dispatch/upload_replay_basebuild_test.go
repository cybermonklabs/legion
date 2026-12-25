//go:build basebuild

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

type replayInput struct {
	first, second string
	quotes        []string
}

var blockPointerAttribute = regexp.MustCompile(` (serves|needs|parent)="[^"]*"`)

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

type replayBlock struct {
	id, kind, markdown string
}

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
		for offset := 1; offset < q.before-p.before; offset++ {
			pairs = append(pairs, [2]replayBlock{before[p.before+offset], after[p.after+offset]})
		}
	}
	return pairs
}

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

type replayFindings struct {
	kept, keptRepeated int
	lost               []string
	misnamed           []string
}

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

func TestAReplayedUploadKeepsTheIDsOfTheBlocksItLeavesUnchanged(t *testing.T) {
	t.Parallel()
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
