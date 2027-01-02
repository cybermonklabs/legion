package reqctx

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReadableRendering(t *testing.T) {
	t.Parallel()
	d := newReadableLog(t)
	const fallback = "the neutral checkpoint"
	const incoming = "new input"
	const anthropicBlock = `{"type":"compaction","content":"a signed summary","signature":"opaque-signature"}`
	const openAIItem = `{"type":"compaction","id":"cmp_1","encrypted_content":"opaque-content"}`
	models := []struct {
		name string
		Target
	}{
		{"m1", Target{Provider: "openai", API: agentloop.OpenAIResponses, Model: "m1", Vision: true, ReplayScope: "openai-account"}},
		{"m2", Target{Provider: "anthropic", API: agentloop.AnthropicMessages, Model: "m2", Vision: true, ReplayScope: "anthropic-account"}},
		{"m3", Target{Provider: "openai", API: agentloop.OpenAIResponses, Model: "m3"}},
		{"m1-other-provider", Target{Provider: "other-openai", API: agentloop.OpenAIResponses, Model: "m1", Vision: true}},
		{"m1-other-api", Target{Provider: "openai", API: agentloop.OpenAIChat, Model: "m1", Vision: true}},
		{"m1-other-scope", Target{Provider: "openai", API: agentloop.OpenAIResponses, Model: "m1", Vision: true, ReplayScope: "other-account"}},
	}
	methods := []struct {
		name      string
		method    event.Method
		provider  *event.ProviderRef
		raw       string
		nativeFor string
	}{
		{name: "open", method: event.MethodOpen},
		{name: "shake", method: event.MethodShake},
		{name: "soft", method: event.MethodSoft},
		{name: "handoff", method: "handoff"},
		{name: "new_window", method: "new_window"},
		{name: "snapcompact", method: "snapcompact"},
		{"remote-openai", "remote", &event.ProviderRef{Provider: "openai", API: "openai-responses", ModelID: "m1", ServedModel: "m1-2026-12-01", ReplayScope: "openai-account"}, openAIItem, "m1"},
		{"remote-anthropic", "remote", &event.ProviderRef{Provider: "anthropic", API: "anthropic-messages", ModelID: "m2", ServedModel: "m2-latest", ReplayScope: "anthropic-account"}, anthropicBlock, "m2"},
		{"copied-remote", "fork", &event.ProviderRef{Provider: "openai", API: "openai-responses", ModelID: "m1", ServedModel: "m1-2026-12-01", ReplayScope: "openai-account"}, openAIItem, "m1"},
	}
	for _, method := range methods {
		t.Run(method.name, func(t *testing.T) {
			cp := event.Checkpoint{Method: method.method, WindowItems: []event.Item{event.Text(event.RoleUser, fallback)}, Provider: method.provider}
			if method.name == "copied-remote" {
				cp.OpensWith = event.MethodRemote
				cp.AfterItems = []event.Item{event.Text(event.RoleUser, "copied tail")}
			}
			var frames [][]byte
			if method.name == "snapcompact" {
				frames = [][]byte{{1, 0, 2}}
				cp.WindowItems[0].Content = append(cp.WindowItems[0].Content, event.Part{Type: "input_image", ImageURL: "legion-frame:0"})
			}
			cp.CoversToSeq = quietInput(t, d, "old input must not be in the request")
			seq := writeCheckpoint(t, d, cp, method.raw, frames)
			d.input(incoming)
			w := resumeCheckpoint(t, d, seq)
			for _, m := range models {
				t.Run(m.name, func(t *testing.T) {
					msgs := readableMessages(t, w, m.Target)
					wantNative := m.name == method.nativeFor
					wantImage := method.name == "snapcompact" && m.Vision
					var texts []string
					var providerBlocks, images int
					for i, msg := range msgs {
						for _, b := range msg.Blocks {
							switch b.Kind {
							case agentloop.CompactionBlock:
								providerBlocks++
								if i != 0 || msg.Role != agentloop.Assistant || len(msg.Blocks) != 1 {
									t.Errorf("provider block is not alone in the first assistant message: %+v", msg)
								}
								if (m.name == "m1" && (b.ItemID != "cmp_1" || b.Encrypted != "opaque-content")) ||
									(m.name == "m2" && (b.Text != "a signed summary" || string(b.Raw) != anthropicBlock)) {
									t.Errorf("wrong provider block: %+v", b)
								}
							case agentloop.ImageBlock:
								images++
							case agentloop.TextBlock:
								texts = append(texts, b.Text)
							}
						}
					}
					wantTexts := []string{fallback, incoming}
					if wantNative {
						wantTexts = []string{incoming}
					} else if method.name == "snapcompact" && !m.Vision {
						wantTexts = []string{fallback, fmt.Sprintf("1 frames of earlier history are left out; read events 1-%d with the history tool.", cp.CoversToSeq), incoming}
					}
					if method.name == "copied-remote" {
						wantTexts = slices.Insert(wantTexts, len(wantTexts)-1, "copied tail")
					}
					if providerBlocks > 1 || (providerBlocks == 1) != wantNative || images > 1 || (images == 1) != wantImage || !slices.Equal(texts, wantTexts) {
						t.Errorf("provider blocks %d (want present %v), images %d (want present %v), text %q (want %q)", providerBlocks, wantNative, images, wantImage, texts, wantTexts)
					}
				})
			}
		})
	}
}

func TestBuildResolvesFrames(t *testing.T) {
	t.Parallel()
	d := newReadableLog(t)
	older := event.Checkpoint{Method: "snapcompact", WindowItems: []event.Item{event.Text(event.RoleUser, "not the newest checkpoint")}}
	writeCheckpoint(t, d, older, "", [][]byte{{0xde, 0xad}, {0xbe, 0xef}})
	for i := 2; i < 40; i++ {
		quietInput(t, d, "not in this window")
	}
	item := event.Text(event.RoleUser, "history begins")
	item.Content = append(item.Content, event.Part{Type: "input_image", ImageURL: "legion-frame:0"}, event.Part{Type: "input_image", ImageURL: "legion-frame:1"}, event.Part{Type: "input_text", Text: "history ends"})
	frames := [][]byte{{0, 0x81, 0x82}, {0xff, 0x12, 0x34}}
	if seq := writeCheckpoint(t, d, event.Checkpoint{Method: "snapcompact", CoversToSeq: 39, WindowItems: []event.Item{item}}, "", frames); seq != 40 {
		t.Fatalf("checkpoint seq = %d, want 40", seq)
	}
	w := resumeCheckpoint(t, d, 40)
	if copied, err := w.Through(39).Frames(); err != nil || !reflect.DeepEqual(copied, frames) {
		t.Fatalf("frames available to the next checkpoint: %v, %v; want %v", copied, err, frames)
	}
	want := []agentloop.Block{{Kind: agentloop.TextBlock, Text: "history begins"},
		{Kind: agentloop.ImageBlock, MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(frames[0])},
		{Kind: agentloop.ImageBlock, MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(frames[1])},
		{Kind: agentloop.TextBlock, Text: "history ends"}}
	if msgs := readableMessages(t, w, Target{Vision: true}); len(msgs) != 1 || !reflect.DeepEqual(msgs[0].Blocks, want) {
		t.Fatalf("vision target got %+v; want %v", msgs, want)
	}
	msgs := readableMessages(t, w, Target{})
	var texts []string
	for _, msg := range msgs {
		for _, b := range msg.Blocks {
			if b.Kind != agentloop.TextBlock {
				t.Fatalf("non-vision target got %+v", b)
			}
			texts = append(texts, b.Text)
		}
	}
	if !slices.Equal(texts, []string{"history begins", "history ends", "2 frames of earlier history are left out; read events 1-39 with the history tool."}) {
		t.Fatalf("non-vision target got %q", texts)
	}
	if msgs := readableMessages(t, w, Target{Vision: true}); len(msgs) != 1 || !reflect.DeepEqual(msgs[0].Blocks, want) {
		t.Fatalf("building for the non-vision target modified the stored window: %+v", msgs)
	}
}

func TestEstimateTokensCountsImageInsteadOfBase64(t *testing.T) {
	t.Parallel()
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewGray(image.Rect(0, 0, 768, 1024))); err != nil {
		t.Fatal(err)
	}
	data := base64.StdEncoding.EncodeToString(picture.Bytes())
	req := modelcall.Request{System: "一二三四", Input: []agentloop.Message{{Blocks: []agentloop.Block{
		{Kind: agentloop.TextBlock, Text: "abcd"},
		{Kind: agentloop.ToolCallBlock, Name: "echo", Input: []byte(`{"x":1}`)},
		{Kind: agentloop.ToolResultBlock, Content: []agentloop.Block{{Kind: agentloop.ImageBlock, Data: data}}},
	}}}}
	for _, c := range []struct {
		api  agentloop.Kind
		want int
	}{{agentloop.AnthropicMessages, 1054}, {agentloop.AzureAnthropic, 1054}, {agentloop.OpenAIResponses, 770}} {
		if got := EstimateTokens(req, c.api); got != c.want {
			t.Errorf("%s: estimated %d tokens; want %d (5 for text and arguments, the rest for a 768×1024 image)", c.api, got, c.want)
		}
	}
	if got := ImageTokens(data, agentloop.AzureAnthropic); got != 1049 {
		t.Errorf("Azure estimated %d image tokens; want 1049 from the image dimensions", got)
	}
}

func TestImageTokensOnlyReadsTheBase64Header(t *testing.T) {
	t.Parallel()
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewGray(image.Rect(0, 0, 768, 1024))); err != nil {
		t.Fatal(err)
	}
	img.Write(make([]byte, 4096))
	data := base64.StdEncoding.EncodeToString(img.Bytes()) + ";base64,!"
	for _, c := range []struct{ name, payload string }{{"raw base64", data}, {"data URL", "data:image/png;base64," + data}} {
		t.Run(c.name, func(t *testing.T) {
			if got := ImageTokens(c.payload, agentloop.OpenAIResponses); got != 765 {
				t.Errorf("image with a valid header and corrupt trailer estimates %d tokens; want 765", got)
			}
		})
	}
}

func newReadableLog(t *testing.T) driverLog {
	t.Helper()
	ctx := testwait.Context(t)
	log, err := sessionlog.Open(ctx, testdb.Database(t, "legion_reqctx_frames"), sessionlog.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	if _, err := log.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	sid, err := log.Create(ctx, testOwner, sessionlog.SessionSpec{Agent: "worker", AgentDigest: "sha256:test"})
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := log.Acquire(ctx, sid, "driver-test")
	if err != nil {
		t.Fatal(err)
	}
	return driverLog{t: t, ctx: ctx, log: log, sid: sid, epoch: epoch}
}

func writeCheckpoint(t *testing.T, d driverLog, cp event.Checkpoint, raw string, frames [][]byte) int64 {
	t.Helper()
	cp.Frames = len(frames)
	ev, err := event.New(event.KindCheckpoint, event.AuthorDriver, cp)
	if err != nil {
		t.Fatal(err)
	}
	if raw != "" {
		ev.Raw = []byte(raw)
	}
	seq, err := d.log.WriteFramed(d.ctx, d.sid, d.epoch, ev, frames)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func quietInput(t *testing.T, d driverLog, text string) int64 {
	t.Helper()
	ev, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: uuid.NewString(), Source: event.SourceACP,
		Items: []event.Item{event.Text(event.RoleUser, text)},
	})
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := d.log.AppendInput(d.ctx, d.sid, testOwner, ev, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func resumeCheckpoint(t *testing.T, d driverLog, seq int64) Window {
	t.Helper()
	snap, err := d.log.Load(d.ctx, d.sid)
	if err != nil || snap.Checkpoint == nil || snap.Checkpoint.Seq != seq {
		t.Fatalf("load checkpoint %d: %+v, %v", seq, snap.Checkpoint, err)
	}
	cp, err := event.Decode[event.Checkpoint](snap.Checkpoint.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range snap.Tail {
		if ev.Seq <= cp.CoversToSeq {
			t.Fatalf("load read covered event at seq %d", ev.Seq)
		}
	}
	w, err := Resume(snap.Checkpoint, snap.Tail)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.LoadCheckpointRaw(d.ctx, d.log); err != nil {
		t.Fatal(err)
	}
	if err := w.LoadFrames(d.ctx, d.log); err != nil {
		t.Fatal(err)
	}
	return w
}

func readableMessages(t *testing.T, w Window, target Target) []agentloop.Message {
	t.Helper()
	req, err := w.Build(event.WindowHead{}, target)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Concat(req.History, req.Input)
}
