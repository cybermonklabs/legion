package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func frameBytes(t *testing.T, u acp.SessionUpdate) int {
	t.Helper()
	meta, err := updateMeta{seq: 1 << 40, turn: 9, step: 9, source: "envoy", sender: "session:" + uuid.NewString()}.meta()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(acp.SessionNotification{Meta: meta, SessionId: acp.SessionId(uuid.NewString()), Update: u})
	if err != nil {
		t.Fatal(err)
	}
	return len(raw) + 64
}

func TestALongTextSplitsIntoFramesOfOneMessage(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"ascii":   strings.Repeat("y", 200<<10),
		"runes":   strings.Repeat("é😀ह", 30<<10),
		"escapes": strings.Repeat("\"\\<&\x01\u2028", 30<<10),
		"invalid": strings.Repeat("a\xffb\xe2\x82", 50<<10),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pieces := chunkUpdate(acp.UpdateAgentMessageText(text), "7")
			if len(pieces) < 2 {
				t.Fatalf("%d bytes of text went out as %d update", len(text), len(pieces))
			}
			var joined strings.Builder
			for i, p := range pieces {
				if n := frameBytes(t, p); n > maxChunkBytes {
					t.Fatalf("piece %d makes a frame of %d bytes, over %d", i, n, maxChunkBytes)
				}
				c := p.AgentMessageChunk
				if c == nil || c.Content.Text == nil || c.MessageId == nil || *c.MessageId != "agent-7" {
					t.Fatalf("piece %d is %+v, want an agent_message_chunk of message agent-7", i, p)
				}
				if name != "invalid" && !utf8.ValidString(c.Content.Text.Text) {
					t.Fatalf("piece %d splits a rune", i)
				}
				joined.WriteString(c.Content.Text.Text)
			}
			if joined.String() != text {
				t.Fatalf("the pieces join to %d bytes that differ from the %d bytes of text", joined.Len(), len(text))
			}
		})
	}
}

func TestAToolResultFitsOneFrame(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("<é\x01ह", 40<<10)
	raw := json.RawMessage(`{"data":"` + strings.Repeat("&", 20<<10) + `"}`)
	for name, u := range map[string]acp.SessionUpdate{
		"update": acp.UpdateToolCall("c1", acp.WithUpdateStatus(acp.ToolCallStatusCompleted), acp.WithUpdateRawOutput(raw),
			acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(long)), acp.ToolContent(acp.TextBlock("short"))})),
		"start": acp.StartToolCall("c1", "write", acp.WithStartRawInput(raw)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pieces := chunkUpdate(u, "8")
			if len(pieces) != 1 {
				t.Fatalf("a tool call went out as %d updates, want one: its content replaces the last", len(pieces))
			}
			if n := frameBytes(t, pieces[0]); n > maxChunkBytes {
				t.Fatalf("the tool call makes a frame of %d bytes, over %d", n, maxChunkBytes)
			}
			encoded, err := json.Marshal(pieces[0])
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(encoded), `"bytesNotShown":`) != 1 {
				t.Fatalf("the tool call's raw payload of %d bytes was not replaced: %.300s", len(raw), encoded)
			}
			if name == "start" {
				return
			}
			content, _ := pieces[0].ToolCallUpdate.Content.Value()
			if len(content) != 2 || content[1].Content.Content.Text.Text != "short" {
				t.Fatalf("the tool call's content is %+v, want the long block then the short one", content)
			}
			shown := content[0].Content.Content.Text.Text
			head, tail, ok := strings.Cut(shown, " bytes not shown here; /history has the whole result]\n")
			if !ok || !utf8.ValidString(shown) || !strings.HasPrefix(long, head[:strings.LastIndex(head, "\n[")]) || !strings.HasSuffix(long, tail) {
				t.Fatalf("the long block shows %d bytes that are not a head and a tail of it with a note between", len(shown))
			}
		})
	}
}

func toolTexts(t *testing.T, u acp.SessionUpdate) []string {
	t.Helper()
	content, _ := u.ToolCallUpdate.Content.Value()
	texts := make([]string, len(content))
	for i, item := range content {
		if item.Content == nil || item.Content.Content.Text == nil {
			t.Fatalf("tool content %d is %+v, want text", i, item)
		}
		texts[i] = item.Content.Content.Text.Text
	}
	return texts
}

func TestAToolResultUnderTheCapKeepsEveryBlock(t *testing.T) {
	t.Parallel()
	output := strings.Repeat("x", 33<<10)
	notice := "Harness notice: this session's namespace is new."
	u := acp.UpdateToolCall("c1", acp.WithUpdateStatus(acp.ToolCallStatusCompleted),
		acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(output)), acp.ToolContent(acp.TextBlock(notice))}))
	pieces := chunkUpdate(u, "9")
	if len(pieces) != 1 {
		t.Fatalf("a tool call went out as %d updates, want one", len(pieces))
	}
	if n := frameBytes(t, pieces[0]); n > maxChunkBytes {
		t.Fatalf("the tool call makes a frame of %d bytes, over %d", n, maxChunkBytes)
	}
	if got := toolTexts(t, pieces[0]); len(got) != 2 || got[0] != output || got[1] != notice {
		t.Fatalf("the content shows blocks of %d bytes, want the %d-byte output and the notice unchanged", lens(got), len(output))
	}
}

func TestLongBlocksShareWhatShortOnesLeave(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("<a", 20<<10), strings.Repeat("b", 30<<10)
	u := acp.UpdateToolCall("c1", acp.WithUpdateContent([]acp.ToolCallContent{
		acp.ToolContent(acp.TextBlock(a)), acp.ToolContent(acp.TextBlock("short")), acp.ToolContent(acp.TextBlock(b)),
	}))
	pieces := chunkUpdate(u, "10")
	if len(pieces) != 1 {
		t.Fatalf("a tool call went out as %d updates, want one", len(pieces))
	}
	if n := frameBytes(t, pieces[0]); n > maxChunkBytes {
		t.Fatalf("the tool call makes a frame of %d bytes, over %d", n, maxChunkBytes)
	}
	got := toolTexts(t, pieces[0])
	if len(got) != 3 || got[1] != "short" {
		t.Fatalf("the content is %d blocks, want the short block whole between two shortened ones", len(got))
	}
	content, _ := pieces[0].ToolCallUpdate.Content.Value()
	costA, costB := itemCost(content[0]), itemCost(content[2])
	if costA > costB+64 || costB > costA+64 || costA+costB+itemCost(content[1]) > toolContentBytes || costA+costB < toolContentBytes-512 {
		t.Fatalf("the long blocks cost %d and %d bytes, want near-equal shares of the %d bytes the short one leaves", costA, costB, toolContentBytes)
	}
}

func TestAnImageOverTheCapBecomesANote(t *testing.T) {
	t.Parallel()
	big, small, text := strings.Repeat("QUJD", 30<<10), strings.Repeat("QUJD", 1<<10), strings.Repeat("y", 30<<10)
	u := acp.UpdateToolCall("c1", acp.WithUpdateContent([]acp.ToolCallContent{
		acp.ToolContent(acp.ImageBlock(big, "image/png")), acp.ToolContent(acp.ImageBlock(small, "image/png")),
		acp.ToolContent(acp.TextBlock(text)),
	}))
	pieces := chunkUpdate(u, "11")
	if n := frameBytes(t, pieces[0]); len(pieces) != 1 || n > maxChunkBytes {
		t.Fatalf("a tool call went out as %d updates with a first frame of %d bytes, want one of at most %d", len(pieces), n, maxChunkBytes)
	}
	content, _ := pieces[0].ToolCallUpdate.Content.Value()
	if len(content) != 3 || content[0].Content.Content.Text == nil || !strings.HasPrefix(content[0].Content.Content.Text.Text, "[an image of ") {
		t.Fatalf("the big image is %+v, want a note in its place", content[0])
	}
	if img := content[1].Content.Content.Image; img == nil || img.Data != small {
		t.Fatalf("the small image is %+v, want it whole", content[1])
	}
	if got := content[2].Content.Content.Text; got == nil || got.Text != text {
		t.Fatalf("the text block lost bytes although the note freed the big image's share")
	}
}

func lens(texts []string) []int {
	out := make([]int, len(texts))
	for i, s := range texts {
		out[i] = len(s)
	}
	return out
}

func TestOnlyStockClientsGetSplitText(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ext := r.dialStdio()
	ext.initialize()
	sid := ext.newSession()
	long := strings.Repeat("a long reply é ", 20<<10)
	p := ext.prompt(sid, "question", "d-1")
	seq := r.waitInput(sid, "d-1")
	r.startTurn(sid, 1, seq)
	r.reply(sid, 1, 1, long)
	r.endTurn(sid, 1, event.CodeDone, seq)
	p.wait(t)
	if got := ext.texts(sid, "agent"); len(got) != 1 || got[0] != long {
		t.Fatalf("a client that opted in got the reply in %d updates, want the one update it had before", len(got))
	}
	stock := r.dialStdio()
	stock.initializePlain()
	if _, err := stock.conn.LoadSession(stock.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work", McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	var pieces int
	var ids []acp.MessageId
	for _, n := range stock.notifications() {
		if c := n.Update.AgentMessageChunk; c != nil && c.MessageId != nil {
			pieces++
			ids = append(ids, *c.MessageId)
		}
	}
	if got := strings.Join(stock.texts(sid, "agent"), ""); pieces < 4 || got != long {
		t.Fatalf("a stock client got the reply in %d pieces joining to %d bytes, want at least 4 joining to %d", pieces, len(got), len(long))
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("the reply's pieces name the messages %q, want one", ids)
		}
	}
}
