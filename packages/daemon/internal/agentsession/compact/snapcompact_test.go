package compact

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

func TestSnapcompactWindow(t *testing.T) {
	t.Parallel()
	messages := []string{"Keep  the first\nrequest.", "second request", "newest request"}
	in := snapFixture(t, "first ¶ line\n"+strings.Repeat("a", 150000)+strings.Repeat("z", 150000), messages...)
	// The fixed head and uncovered tail cost 70,000 tokens together. After the
	// text edges and retained messages, half of the remaining room fits 4 frames.
	in.Estimate = snapEstimate(t, strings.Repeat("h", 40000), strings.Repeat("t", 240000))
	res := runSnap(t, in)
	parts := res.WindowItems[0].Content
	if len(res.Frames) != 4 || len(parts) != 10 {
		t.Fatalf("got %d frames and %d parts, want 4 frames and 10 parts", len(res.Frames), len(parts))
	}
	if !strings.Contains(parts[0].Text, "characters of the oldest middle were dropped") {
		t.Fatalf("oldest text was dropped without a count: %q", parts[0].Text)
	}
	if !strings.HasPrefix(parts[1].Text, "assistant: first ¶ line\naaaa") || utf8.RuneCountInString(parts[1].Text) != 13915 {
		t.Fatal("the first page is not the leading text edge")
	}
	if !strings.Contains(parts[6].Text, "zzzz") || !strings.Contains(parts[6].Text, "newest request") || utf8.RuneCountInString(parts[6].Text) >= 13916 {
		t.Fatal("the last page is not the trailing text edge")
	}
	for i, frame := range res.Frames {
		if p := parts[2+i]; p.Type != "input_image" || p.ImageURL != fmt.Sprintf("legion-frame:%d", i) {
			t.Errorf("frame %d has wrong reference: %+v", i, p)
		}
		decodeFrame(t, frame)
	}
	if want := renderOne(t, strings.Repeat("z", 13916), Wide); !bytes.Equal(decodeFrame(t, res.Frames[0]).Pix, want.Pix) {
		t.Fatal("the frames do not begin in the newest middle")
	}
	for i, msg := range messages {
		if got := parts[9-i].Text; got != msg {
			t.Errorf("retained message %d = %q, want %q", i, got, msg)
		}
	}
	if want, err := in.Estimate("snapcompact", res); err != nil || res.TokensAfter != want {
		t.Fatalf("tokens after = %d, rendered request estimates %d (%v)", res.TokensAfter, want, err)
	}
}

func TestSnapcompactFewPages(t *testing.T) {
	t.Parallel()
	in := snapFixture(t, strings.Repeat("a", 15000), "one request", "uncovered request")
	in.CoversTo--
	res := runSnap(t, in)
	if len(res.Frames) != 0 || len(res.WindowItems[0].Content) != 4 {
		t.Fatalf("a two-page transcript returned %d frames and %d parts", len(res.Frames), len(res.WindowItems[0].Content))
	}
	if lead := res.WindowItems[0].Content[0].Text; !strings.Contains(lead, "kept as text") || strings.Contains(lead, "images") {
		t.Errorf("text-only checkpoint announces %q", lead)
	}
	for _, p := range res.WindowItems[0].Content {
		if strings.Contains(p.Text, "uncovered request") {
			t.Fatal("the checkpoint includes input after CoversTo")
		}
	}
}

func TestSnapcompactImageLimit(t *testing.T) {
	t.Parallel()
	in := snapFixture(t, strings.Repeat("a", 125000))
	for _, tc := range []struct{ threshold, limit, want int }{{200000, 5, 2}, {200000, 1, 1}, {0, 50, 7}} {
		in.Threshold, in.Model.Entry.ImageLimit = tc.threshold, tc.limit
		if got := len(runSnap(t, in).Frames); got != tc.want {
			t.Errorf("threshold %d, image limit %d: got %d frames, want %d", tc.threshold, tc.limit, got, tc.want)
		}
	}
}

func TestSnapcompactRetainedBudget(t *testing.T) {
	t.Parallel()
	newest := strings.Repeat("é", 256001)
	in := snapFixture(t, "Earlier history", "older request", newest)
	in.Threshold = 1
	res := runSnap(t, in)
	parts := res.WindowItems[0].Content
	if len(res.Frames) != 1 || len(parts) != 5 || parts[4].Text != newest[:512000] {
		t.Fatalf("got %d frames and %d parts; want one frame and only 256,000 characters of the newest retained message", len(res.Frames), len(parts))
	}
}

func TestSnapcompactUncoveredFew(t *testing.T) {
	t.Parallel()
	in := snapFixture(t, strings.Repeat("a", 13905)+strings.Repeat(strings.Repeat("a", 99)+"界", 100)+strings.Repeat("z", 13914))
	res := runSnap(t, in)
	want := renderOne(t, strings.Repeat(strings.Repeat("a", 99)+"?", 100), Wide)
	if len(res.Frames) != 1 || !bytes.Equal(decodeFrame(t, res.Frames[0]).Pix, want.Pix) {
		t.Fatal("the middle page does not replace the 1% of missing glyphs with question marks")
	}
}

func TestSnapcompactUncoveredMany(t *testing.T) {
	t.Parallel()
	middle := strings.Repeat(strings.Repeat("b", 11)+"界", 1700)
	in := snapFixture(t, strings.Repeat("a", 13905)+middle+strings.Repeat("z", 13914))
	if ok, why := NewSnapcompact().Available(in); ok || !strings.Contains(why, "U+754C") || !strings.Contains(why, "offset 13927") {
		t.Fatalf("available = %t (%s); want rejection that identifies 界 at byte offset 13927", ok, why)
	}
}

func TestSnapcompactCoverageOnlyInFrames(t *testing.T) {
	t.Parallel()
	for _, history := range []string{strings.Repeat("界", 18000), strings.Repeat("a", 40000) + strings.Repeat("界", 3000)} {
		in := snapFixture(t, history)
		res := runSnap(t, in)
		if !strings.Contains(res.WindowItems[0].Content[len(res.WindowItems[0].Content)-1].Text, "界") {
			t.Fatal("the text edge lost characters the font cannot draw")
		}
	}
}

func TestSnapcompactChecksTrimmedCoverage(t *testing.T) {
	t.Parallel()
	middle := strings.Repeat("b", 20000) + strings.Repeat(strings.Repeat("b", 18)+"界", 720)
	in := snapFixture(t, strings.Repeat("a", 13905)+middle+strings.Repeat("z", 13914))
	in.Model.Entry.ImageLimit = 2
	m := NewSnapcompact()
	if ok, why := m.Available(in); !ok {
		t.Fatalf("before trimming, the middle is below the coverage limit: %s", why)
	}
	if _, err := m.Run(t.Context(), in); err == nil || !strings.Contains(err.Error(), "U+754C") {
		t.Fatalf("after trimming, the middle exceeds the coverage limit: %v", err)
	}
}

func TestSnapcompactKeepsEarlierFrames(t *testing.T) {
	t.Parallel()
	old := strings.Repeat("a", 14000) + strings.Repeat("OLDMIDDLE ", 3000) + strings.Repeat("z", 14000)
	first := runSnap(t, snapFixture(t, old))
	if len(first.Frames) != 3 {
		t.Fatalf("first checkpoint: got %d frames, want 3", len(first.Frames))
	}
	in := snapFixture(t, strings.Repeat("n", 10000))
	in.Source.Checkpoint = &event.Checkpoint{Method: event.MethodSnapcompact, WindowItems: first.WindowItems, Frames: len(first.Frames)}
	if err := in.Source.SetFrames(first.Frames); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ limit, drop, first, want int }{{50, 0, 1, 5}, {6, 1, 0, 3}} {
		in.Model.Entry.ImageLimit = tc.limit
		res := runSnap(t, in)
		if len(res.Frames) != tc.want {
			t.Fatalf("limit %d: got %d frames, want %d", tc.limit, len(res.Frames), tc.want)
		}
		for i, frame := range first.Frames[tc.drop:] {
			if !bytes.Equal(res.Frames[tc.first+i], frame) {
				t.Fatalf("limit %d: wrong earlier frame at index %d", tc.limit, i)
			}
		}
		reported := strings.Contains(res.WindowItems[0].Content[0].Text, "1 earlier frame")
		if reported != (tc.drop == 1) {
			t.Fatalf("limit %d: inaccurate drop count: %s", tc.limit, res.WindowItems[0].Content[0].Text)
		}
	}
}

func TestSnapcompactKeepsEarlierInputs(t *testing.T) {
	t.Parallel()
	oldest := "KEEPME-one " + strings.Repeat("k", 20000)
	old := snapFixture(t, strings.Repeat("a", 58000), oldest, "KEEPME-two", "KEEPME-three")
	first := runSnap(t, old)
	in := snapFixture(t, strings.Repeat("n", 10000), "latest request")
	in.Source.Checkpoint = &event.Checkpoint{Method: event.MethodSnapcompact, WindowItems: first.WindowItems, Frames: len(first.Frames)}
	if err := in.Source.SetFrames(first.Frames); err != nil {
		t.Fatal(err)
	}
	archive, err := snapArchiveOf(in.Source, Wide)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	text.WriteString(archive.head)
	for _, c := range archive.middle {
		text.WriteString(c.text)
	}
	text.WriteString(archive.tail)
	for _, want := range []struct {
		prompt string
		count  int
	}{{"KEEPME-one", 0}, {"KEEPME-two", 1}, {"KEEPME-three", 1}} {
		if got := strings.Count(text.String(), want.prompt); got != want.count {
			t.Errorf("%s appears %d times in the new archive, want %d", want.prompt, got, want.count)
		}
	}
	res := runSnap(t, in)
	parts := res.WindowItems[0].Content
	for i, want := range []string{"latest request", "KEEPME-three", "KEEPME-two", oldest} {
		if len(parts) < 4 || parts[len(parts)-4+i].Text != want {
			t.Fatalf("second compaction lost retained input %d or changed its order", i+1)
		}
	}

	id := first.WindowItems[0].ID
	for _, corrupt := range []string{id + "x", strings.TrimRight(id, "0123456789") + "99999"} {
		in.Source.Checkpoint.WindowItems[0].ID = corrupt
		if _, err := snapArchiveOf(in.Source, Wide); err == nil {
			t.Errorf("archived checkpoint with invalid retained-part ID %q", corrupt)
		}
	}
}

func TestSnapcompactNotVision(t *testing.T) {
	t.Parallel()
	in := snapFixture(t, "This route cannot read images.")
	in.Model.Entry.Vision = false
	if ok, why := NewSnapcompact().Available(in); ok || !strings.Contains(why, "vision") {
		t.Fatalf("available = %t (%s); want no vision", ok, why)
	}
}

func TestSnapcompactSerialization(t *testing.T) {
	t.Parallel()
	items := []event.Item{
		event.Text(event.RoleAssistant, "work"),
		{Type: event.ItemFunctionCall, Name: "lookup", Arguments: `{"long":"` + strings.Repeat("é", 500) + `CUT","small":[1,true],"shell":"make test && cat <a >b 2>&1"}`},
		{Type: event.ItemFunctionCall, Name: "edit", Arguments: `{"a":"` + strings.Repeat("a", 500) + `","b":"` + strings.Repeat("b", 500) + `","c":"` + strings.Repeat("c", 500) + `","d":"` + strings.Repeat("d", 500) + `"}`},
		{Type: event.ItemFunctionCallOutput, Output: event.Text(event.RoleUser, strings.Repeat("h", 1200)+"DROP_ME"+strings.Repeat("t", 800)).Content},
	}
	lines := strings.Split(strings.TrimSuffix(serializeSnapcompact(items, nil), "\n"), "\n")
	if len(lines) != 4 || lines[0] != "assistant: work" {
		t.Fatalf("wrong transcript roles or line count")
	}
	if lines[1] != `assistant: lookup({"long":"`+strings.Repeat("é", 500)+` [...3 characters cut...] ","small":[1,true],"shell":"make test && cat <a >b 2>&1"})` {
		t.Error("a truncated argument does not announce its cut")
	}
	const marker = " [...call cut...]"
	if len(lines[2]) != len("assistant: ")+2000+len(marker) || !strings.HasPrefix(lines[2], "assistant: edit(") || !strings.HasSuffix(lines[2], marker) {
		t.Error("the bounded tool call does not announce its cut")
	}
	if lines[3] != "tool: "+strings.Repeat("h", 1200)+" [...7 characters cut...] "+strings.Repeat("t", 800) {
		t.Error("the result does not mark the gap between the 1,200-character head and 800-character tail")
	}
	head := strings.Repeat("h", 1196)
	clipped := event.Item{Type: event.ItemFunctionCallOutput, Output: event.Parts{{Text: head + "\x1b[12;31m" + strings.Repeat("t", 800)}}}
	if got := normalizeRenderText(serializeSnapcompact([]event.Item{clipped}, nil)); got != "tool: "+head+"[12 [...4 characters cut...] "+strings.Repeat("t", 800)+"¶ " {
		t.Error("clipping a terminal escape did not preserve the two text edges")
	}
	if got := snapToolCall("bad", `{"a":"x","b":oops}`); got != `bad({"a":"x","b":oops})` {
		t.Errorf("malformed arguments disappeared: %q", got)
	}
}

func TestSnapcompactReadBackRequest(t *testing.T) {
	t.Parallel()
	const code = "SNAP-ARCHIVE-4268"
	history := strings.Repeat("ordinary shipping log. ", 850) + code + strings.Repeat("ordinary shipping log. ", 850)
	for _, api := range []agentloop.Kind{agentloop.AnthropicMessages, agentloop.OpenAIResponses} {
		t.Run(string(api), func(t *testing.T) {
			in := snapFixture(t, history)
			in.Model.Model.Endpoint.Kind = api
			res := runSnap(t, in)
			if len(res.Frames) != 1 {
				t.Fatalf("rendered %d frames; want one", len(res.Frames))
			}
			for _, vision := range []bool{false, true} {
				req, err := snapRequest("snapcompact", res, api, "", "What was the archive code?", vision)
				if err != nil {
					t.Fatal(err)
				}
				var images int
				for _, msg := range append(req.History, req.Input...) {
					for _, block := range msg.Blocks {
						if strings.Contains(block.Text, code) {
							t.Fatal("the archive code escaped into text")
						}
						if block.Kind != agentloop.ImageBlock {
							continue
						}
						images++
						got, err := base64.StdEncoding.DecodeString(block.Data)
						if err != nil || block.MediaType != "image/png" || !bytes.Equal(got, res.Frames[0]) {
							t.Fatal("the request did not carry the rendered frame intact")
						}
					}
				}
				if (vision && images != 1) || (!vision && images != 0) {
					t.Fatalf("vision=%t: request contains %d images", vision, images)
				}
			}
		})
	}
}

func snapFixture(t *testing.T, history string, messages ...string) Input {
	t.Helper()
	var source reqctx.Window
	appendEvent := func(kind event.Kind, author event.Author, body any) {
		t.Helper()
		ev, err := event.New(kind, author, body)
		if err != nil {
			t.Fatal(err)
		}
		ev.Seq = int64(len(source.Events) + 1)
		source.Append(ev)
	}
	appendEvent(event.KindModelReply, event.AuthorDriver, event.ModelReply{Items: []event.Item{event.Text(event.RoleAssistant, history)}})
	for _, msg := range messages {
		appendEvent(event.KindInput, event.AuthorGateway, event.Input{Items: []event.Item{event.Text(event.RoleUser, msg)}})
	}
	return Input{
		Source: source, CoversTo: int64(len(source.Events)), Threshold: 200000,
		Model:    modelcall.Route{Model: agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIResponses}}, Entry: agentdef.ModelEntry{Vision: true, ImageLimit: 50}},
		Estimate: snapEstimate(t, "", ""),
	}
}

func snapEstimate(t *testing.T, system, tail string) func(Name, Result) (int, error) {
	t.Helper()
	return func(name Name, res Result) (int, error) {
		req, err := snapRequest(name, res, agentloop.OpenAIResponses, system, tail, true)
		return reqctx.EstimateTokens(req, agentloop.OpenAIResponses), err
	}
}

func snapRequest(name Name, res Result, api agentloop.Kind, system, tail string, vision bool) (modelcall.Request, error) {
	w := reqctx.Window{Checkpoint: &event.Checkpoint{Method: event.Method(name), WindowItems: res.WindowItems, Frames: len(res.Frames)}}
	if err := w.SetFrames(res.Frames); err != nil {
		return modelcall.Request{}, err
	}
	if tail != "" {
		ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{Items: []event.Item{event.Text(event.RoleUser, tail)}})
		if err != nil {
			return modelcall.Request{}, err
		}
		w.Append(ev)
	}
	return reqctx.Build(event.WindowHead{SystemPrompt: system}, w, reqctx.Target{API: api, Vision: vision})
}

func runSnap(t *testing.T, in Input) Result {
	t.Helper()
	m := NewSnapcompact()
	if ok, why := m.Available(in); !ok {
		t.Fatalf("snapcompact unavailable: %s", why)
	}
	res, err := m.Run(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.WindowItems) != 1 || res.WindowItems[0].Role != event.RoleUser || res.WindowItems[0].Type != event.ItemMessage || res.Usage != nil {
		t.Fatalf("got %d items and usage %+v; want a single user message and no model call", len(res.WindowItems), res.Usage)
	}
	return res
}
