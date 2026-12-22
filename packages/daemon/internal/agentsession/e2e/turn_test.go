package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A client's prompt runs a turn through the real binary: the model calls bash, read and edit in
// the workspace, then starts a subagent, which runs a command of its own and ends; its end wakes
// the parent for a second turn.
func TestATurnWithBashReadEditAndASubagent(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		c := r.dial()
		sid := r.session(c)
		end := c.prompt(sid, "e2e-tools: write a file, read it, edit it, then hand a task to a subagent.", "").wait(t, 2*time.Minute)
		if end.Code != string(event.CodeDone) || end.Turn != 1 {
			t.Fatalf("the turn ended %+v, want turn 1 done", end)
		}

		evs := r.events(sid)
		results := map[string]event.ToolResult{}
		for _, ev := range ofKind(evs, event.KindToolPlanned) {
			plan := decode[event.ToolPlanned](t, ev)
			_, res, ok := resultOf(t, evs, plan.CallID)
			if !ok {
				t.Fatalf("the %s call %s has no result", plan.Name, plan.CallID)
			}
			if res.Status != event.StatusOK || res.Result.IsError {
				t.Fatalf("the %s call ended %s: %s", plan.Name, res.Status, resultText(res))
			}
			results[plan.Name] = res
		}
		for _, tool := range []string{"bash", "read", "edit", "task"} {
			if _, ok := results[tool]; !ok {
				t.Fatalf("the turn made no %s call; it made %v", tool, keys(results))
			}
		}
		if text := resultText(results["bash"]); !strings.Contains(text, "wrote-e2e-tools") {
			t.Errorf("bash's result is %q, want the command's output", text)
		}
		if text := resultText(results["read"]); !strings.Contains(text, "alpha") || !strings.Contains(text, "beta") {
			t.Errorf("read's result is %q, want the file bash wrote", text)
		}
		if data, err := os.ReadFile(filepath.Join(r.workDir, "e2e-tools.txt")); err != nil || string(data) != "alpha\ngamma\n" {
			t.Errorf("the workspace's file holds %q (%v), want edit's change", data, err)
		}
		testwait.Eventually(t, "the client to see each call complete and the turn's reply", func() bool {
			updates := c.toolUpdates(sid)
			for _, ev := range ofKind(evs, event.KindToolPlanned) {
				seen := updates[decode[event.ToolPlanned](t, ev).CallID]
				if len(seen) == 0 || seen[len(seen)-1] != "completed" {
					return false
				}
			}
			return strings.Contains(c.agentText(sid), "The parent's turn is done")
		})

		child := r.child(sid)
		if !strings.Contains(resultText(results["task"]), child.String()) {
			t.Errorf("the task call's result %q does not name the child %s", resultText(results["task"]), child)
		}
		r.waitEvent(child, "the child's end to be published", event.KindChildEndPublished, nil)
		childEvs := r.events(child)
		childEnd := decode[event.SessionEnded](t, ofKind(childEvs, event.KindSessionEnded)[0])
		if childEnd.Code != event.CodeDone {
			t.Errorf("the child ended %s, want done", childEnd.Code)
		}
		if plans := ofKind(childEvs, event.KindToolPlanned); len(plans) != 1 || decode[event.ToolPlanned](t, plans[0]).Name != "bash" {
			t.Fatalf("the child planned %d calls, want its one bash call", len(plans))
		}
		if data, err := os.ReadFile(filepath.Join(r.workDir, "e2e-child.txt")); err != nil || string(data) != "child-ran\n" {
			t.Errorf("the child's file holds %q (%v), want what its bash call wrote", data, err)
		}

		deliveryID := event.ChildEndDeliveryID(child)
		wake := r.waitEvent(sid, "the child's end in the parent's log", event.KindInput, func(ev event.Event) bool {
			return decode[event.Input](t, ev).DeliveryID == deliveryID
		})
		if in := decode[event.Input](t, wake); in.Source != event.SourceChildEnd || !in.Wake {
			t.Errorf("the child's end reached the parent as %+v, want a waking child_end input", in)
		}
		second := r.waitTurnEnd(sid, 2)
		if second.Code != event.CodeDone || !containsSeq(second.InputSeqs, wake.Seq) {
			t.Errorf("the parent's second turn %+v, want done and taking the child's end %d", second, wake.Seq)
		}
		testwait.Eventually(t, "the client to get the turn_ended notification of the turn no prompt waited for", func() bool {
			return c.gotTurnEnded(sid, 2)
		})
		if got := r.model.forRule(t, "child-end"); len(got) != 1 {
			t.Errorf("the model answered the child's end %d times, want once", len(got))
		}
	})
}

// The same input delivered twice while its turn runs, and once more through submit, is one log
// entry and one effect: one turn, one run of its tool, one model call per step.
func TestADuplicateDeliveryCommitsOnce(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		const text, id = "e2e-dup: one delivery, sent three times.", "e2e-dup-delivery"
		c := r.dial()
		sid := r.session(c)
		first := c.prompt(sid, text, id)
		r.waitEvent(sid, "the turn's tool to start", event.KindToolStarted, nil)
		second := r.dial().prompt(sid, text, id)
		again := c.submit(t, sid, text, id)
		if n := len(ofKind(r.events(sid), event.KindToolResult)); n != 0 {
			t.Fatalf("the turn's tool had ended (%d results) when the repeats were in: they must land while the turn runs", n)
		}
		one, two := first.wait(t, time.Minute), second.wait(t, time.Minute)

		evs := r.events(sid)
		inputs := ofKind(evs, event.KindInput)
		if len(inputs) != 1 {
			t.Fatalf("the log holds %d inputs, want one", len(inputs))
		}
		if !again.Dup || again.Seq != inputs[0].Seq {
			t.Errorf("the submit answered %+v, want dup of seq %d", again, inputs[0].Seq)
		}
		if one.InputSeq != inputs[0].Seq || two.InputSeq != inputs[0].Seq || one.Turn != 1 || two.Turn != 1 {
			t.Errorf("the prompts answered %+v and %+v, want turn 1 of input %d for both", one, two, inputs[0].Seq)
		}
		if n := len(ofKind(evs, event.KindTurnStarted)); n != 1 {
			t.Errorf("the log holds %d turns, want one", n)
		}
		if marks := readLines(t, filepath.Join(r.workDir, "e2e-dup.marks")); len(marks) != 1 {
			t.Errorf("the tool ran %d times, want once", len(marks))
		}
		if got := r.model.forRule(t, "dup"); len(got) != 2 {
			t.Errorf("the model was called %d times for the delivery, want 2 (the call, then the answer)", len(got))
		}
	})
}

func TestUnsupportedPromptContentLeavesSessionUsable(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		c := r.dial()
		uri := "https://example.invalid/image.png"
		// A 1×1 PNG.
		const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
		broken := base64.StdEncoding.EncodeToString(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 1024)...))
		large := pngFixture(t, 64, 64)
		long := base64.StdEncoding.EncodeToString(large)
		still := gifFixture(t, 1)
		attach := func(block acp.ContentBlock) []acp.ContentBlock {
			return []acp.ContentBlock{acp.TextBlock("Consider this attachment."), block}
		}
		for _, tc := range []struct {
			name   string
			prompt []acp.ContentBlock
		}{
			{"embedded blob", attach(acp.ResourceBlock(acp.EmbeddedResourceResource{
				BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///sample.bin", Blob: "AAE="},
			}))},
			{"URI image", attach(acp.ContentBlock{Image: &acp.ContentBlockImage{
				Type: "image", Uri: &uri, MimeType: "image/png",
			}})},
			{"file media type", attach(acp.ImageBlock(png, "application/zip"))},
			{"unsupported image media type", attach(acp.ImageBlock(png, "image/heic"))},
			{"incorrect image media type", attach(acp.ImageBlock(png, "image/jpeg"))},
			{"invalid base64", attach(acp.ImageBlock("not base64!", "image/png"))},
			{"incomplete base64 after image prefix", attach(acp.ImageBlock(png+"A", "image/png"))},
			{"incomplete base64 beyond sniffed header", attach(acp.ImageBlock(long+"A", "image/png"))},
			{"PNG signature without image data", attach(acp.ImageBlock(broken, "image/png"))},
			{"PNG cut short", attach(acp.ImageBlock(base64.StdEncoding.EncodeToString(large[:len(large)-20]), "image/png"))},
			{"image wider than the provider limit", attach(acp.ImageBlock(base64.StdEncoding.EncodeToString(pngFixture(t, 8001, 1)), "image/png"))},
			{"animated GIF", attach(acp.ImageBlock(gifFixture(t, 2), "image/gif"))},
			{"blank prompt", []acp.ContentBlock{acp.TextBlock(""), acp.TextBlock(" \n\t")}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sid := r.session(c)
				_, err := c.conn.Prompt(r.ctx, acp.PromptRequest{
					SessionId: acp.SessionId(sid.String()),
					Prompt:    tc.prompt,
				})
				var refusal *acp.RequestError
				if !errors.As(err, &refusal) || refusal.Code != -32602 {
					t.Errorf("prompt answered %v, want an invalid params refusal", err)
				}
				if n := len(ofKind(r.events(sid), event.KindInput)); n != 0 {
					t.Errorf("unsupported prompt committed %d inputs, want none", n)
				}

				end := c.prompt(sid, "An ordinary follow-up prompt.", "").wait(t, time.Minute)
				if end.Code != string(event.CodeDone) || end.Turn != 1 {
					t.Errorf("follow-up prompt ended %s on turn %d, want done on turn 1", end.Code, end.Turn)
				}
			})
		}

		t.Run("supported content", func(t *testing.T) {
			const prompt = "Look at this image and this note."
			sid := r.session(c)
			note := acp.ResourceBlock(acp.EmbeddedResourceResource{
				TextResourceContents: &acp.TextResourceContents{Uri: "file:///notes.txt", Text: "The note says plum."},
			})
			req := acp.PromptRequest{
				SessionId: acp.SessionId(sid.String()),
				Prompt:    []acp.ContentBlock{acp.TextBlock(prompt), acp.TextBlock(" "), note, acp.ImageBlock(png, "image/png"), acp.ImageBlock(still, "image/gif")},
			}
			resp, err := c.conn.Prompt(r.ctx, req)
			if err != nil {
				t.Fatalf("prompt with supported content answered %v", err)
			}
			var end legionacp.TurnEnded
			if err := resp.Meta.Get(legionacp.KeyTurnEnded, &end); err != nil || end.Code != string(event.CodeDone) {
				t.Fatalf("prompt with supported content ended %+v (%v), want done", end, err)
			}
			inputs := ofKind(r.events(sid), event.KindInput)
			if len(inputs) != 1 {
				t.Fatalf("the log has %d inputs, want one", len(inputs))
			}
			in := decode[event.Input](t, inputs[0])
			if len(in.Items) != 1 || len(in.Items[0].Content) != len(req.Prompt) ||
				in.Items[0].Content[1].Type != "input_text" || in.Items[0].Content[1].Text != " " {
				t.Errorf("the log did not preserve the original blank text block")
			}

			record := testwait.Until(t, "the mock model to record the image prompt", func() (modelRequest, bool) {
				for _, request := range r.model.requests(t) {
					if strings.HasPrefix(request.Prompt, prompt) {
						return request, true
					}
				}
				return modelRequest{}, false
			})
			var wire struct {
				Messages []struct {
					Role    string `json:"role"`
					Content []struct {
						Type   string `json:"type"`
						Text   string `json:"text"`
						Source struct {
							MediaType string `json:"media_type"`
							Data      string `json:"data"`
						} `json:"source"`
					} `json:"content"`
				} `json:"messages"`
			}
			if err := json.Unmarshal(record.Request, &wire); err != nil {
				t.Fatal(err)
			}
			pngSeen, gifSeen, noted := false, false, false
			for _, msg := range wire.Messages {
				for _, part := range msg.Content {
					switch {
					case part.Type == "text" && strings.TrimSpace(part.Text) == "":
						t.Errorf("the model request held a blank %s text block", msg.Role)
					case msg.Role == "user" && part.Type == "text" && part.Text == "file:///notes.txt:\nThe note says plum.":
						noted = true
					case msg.Role == "user" && part.Type == "image" && part.Source.MediaType == "image/png" && part.Source.Data == png:
						pngSeen = true
					case msg.Role == "user" && part.Type == "image" && part.Source.MediaType == "image/gif" && part.Source.Data == still:
						gifSeen = true
					}
				}
			}
			if !pngSeen {
				t.Error("the model request did not carry the prompt's PNG as a user image")
			}
			if !gifSeen {
				t.Error("the model request did not carry the prompt's GIF as a user image")
			}
			if !noted {
				t.Error("the model request did not carry the note with its URI")
			}
		})
	})
}

func TestAcceptedInputsStaySendable(t *testing.T) {
	forEachMode(t, func(t *testing.T, m mode) {
		r := newRig(t, m)
		r.startAll()
		c := r.dial()
		openSession := func(t *testing.T, model, frontmatter string) uuid.UUID {
			t.Helper()
			req := acp.NewSessionRequest{Cwd: r.workDir, McpServers: []acp.McpServer{}}
			definition := legionacp.AgentDefinition{Name: "replay", Body: "---\nname: replay\nmodel: " + model + "\n" + frontmatter + "---\nAnswer briefly.\n"}
			if err := req.Meta.Set(legionacp.KeyAgentDefinition, definition); err != nil {
				t.Fatal(err)
			}
			resp, err := c.conn.NewSession(r.ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			sid := uuid.MustParse(string(resp.SessionId))
			r.sessions = append(r.sessions, sid)
			return sid
		}
		session := func(t *testing.T, model string, order ...string) uuid.UUID {
			t.Helper()
			compaction := "compaction: [shake]\n"
			if len(order) != 0 {
				compaction = order[0]
			}
			return openSession(t, model, "tools: []\n"+compaction)
		}
		send := func(t *testing.T, sid uuid.UUID, content ...acp.ContentBlock) (legionacp.TurnEnded, error) {
			t.Helper()
			resp, err := c.conn.Prompt(r.ctx, acp.PromptRequest{SessionId: acp.SessionId(sid.String()), Prompt: content})
			var end legionacp.TurnEnded
			if err == nil {
				if err := resp.Meta.Get(legionacp.KeyTurnEnded, &end); err != nil || end.Turn == 0 {
					t.Fatalf("prompt has no turn end: %+v (%v)", resp, err)
				}
			}
			return end, err
		}
		follow := func(t *testing.T, sid uuid.UUID, wantTurn int) {
			t.Helper()
			for i := range 2 {
				got, err := send(t, sid, acp.TextBlock("An ordinary follow-up prompt."))
				if err != nil || got.Code != string(event.CodeDone) || got.Turn != wantTurn+i {
					t.Errorf("follow-up %d ended %+v (%v), want done on turn %d", i+1, got, err, wantTurn+i)
				}
			}
		}
		smallPNG := base64.StdEncoding.EncodeToString(pngFixture(t, 2, 1))
		t.Run("unshrinkable text", func(t *testing.T) {
			sid := session(t, "[mock/small-window, mock/large-window]")
			huge := strings.Repeat("oversized body ", 2400)
			end, err := send(t, sid, acp.TextBlock(huge))
			refused := func(where string, err error) {
				t.Helper()
				var refusal *acp.RequestError
				var data legionacp.ErrorData
				if !errors.As(err, &refusal) || refusal.Code != -32602 ||
					json.Unmarshal(refusal.Data, &data) != nil || data.Code != "prompt_too_large" {
					t.Errorf("%s answered %v, want prompt_too_large (prompt turn: %+v)", where, err, end)
				}
			}
			refused("over-window prompt", err)
			blocks := []acp.ContentBlock{acp.TextBlock(huge)}
			_, err = c.conn.CallExtension(r.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
				SessionID: sid.String(), DeliveryID: "fresh-oversized-input",
				Prompt: []acp.ContentBlock{acp.TextBlock(strings.Repeat("text", 8190))},
			})
			refused("over-window submit", err)
			_, err = c.conn.CallExtension(r.ctx, legionacp.MethodSteering, legionacp.SteeringParams{
				SessionID: sid.String(), Prompt: blocks,
			})
			refused("over-window steering", err)
			if n := len(ofKind(r.events(sid), event.KindInput)); n != 0 {
				t.Errorf("refused prompt committed %d inputs, want zero", n)
			}
			follow(t, sid, 1)
			first := c.submit(t, sid, "A sendable prompt.", "repeated-input")
			raw, duplicateErr := c.conn.CallExtension(r.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
				SessionID: sid.String(), DeliveryID: "repeated-input",
				Prompt: blocks,
			})
			var duplicate legionacp.SubmitResult
			if duplicateErr != nil || json.Unmarshal(raw, &duplicate) != nil || !duplicate.Dup || duplicate.Seq != first.Seq {
				t.Errorf("repeated delivery answered %s (%v), want duplicate seq %d", raw, duplicateErr, first.Seq)
			}
			if n := len(ofKind(r.events(sid), event.KindInput)); n != 3 {
				t.Errorf("the duplicate appended an input: got %d, want the two follow-ups and one submit", n)
			}
		})
		t.Run("text fits the larger fallback", func(t *testing.T) {
			sid := session(t, "[mock/small-window, mock/large-window]")
			end, err := send(t, sid, acp.TextBlock(strings.Repeat("fits the larger fallback ", 200)))
			if err != nil || end.Code != string(event.CodeDone) || end.Model != "large-window" {
				t.Errorf("prompt ended %+v (%v), want done by the larger fallback", end, err)
			}
		})
		for _, tc := range []struct {
			model string
			want  int
		}{{"plain", 0}, {"limited", 1}} {
			t.Run(tc.model, func(t *testing.T) {
				sid := session(t, "mock/"+tc.model)
				label := "Read pictures on " + tc.model
				end, err := send(t, sid, acp.TextBlock(label), acp.ImageBlock(smallPNG, "image/png"), acp.ImageBlock(smallPNG, "image/png"))
				if err != nil || end.Code != string(event.CodeDone) {
					t.Errorf("image prompt ended %+v (%v), want done", end, err)
				}
				follow(t, sid, 2)
				request := inputModelRequest(t, r, tc.model, label)
				if got := bytes.Count(request, []byte(`"type":"image"`)); got != tc.want {
					t.Errorf("model received %d images, want %d", got, tc.want)
				}
				if got := bytes.Count(request, []byte("[Image not sent:")); got != 2-tc.want {
					t.Errorf("model received %d omission markers, want %d", got, 2-tc.want)
				}
				input := decode[event.Input](t, ofKind(r.events(sid), event.KindInput)[0])
				if len(input.Items) != 1 || len(input.Items[0].Content) != 3 {
					t.Fatalf("the log did not keep the prompt and both images: %+v", input.Items)
				}
				for _, block := range input.Items[0].Content[1:] {
					if block.ImageURL != "data:image/png;base64,"+smallPNG {
						t.Error("the log did not retain the client image")
					}
				}
			})
		}
		t.Run("text-only window counts an image marker as text", func(t *testing.T) {
			sid := session(t, "mock/tight-plain")
			var b bytes.Buffer
			if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 768, 768))); err != nil {
				t.Fatal(err)
			}
			data := base64.StdEncoding.EncodeToString(b.Bytes())
			label := "The image itself exceeds this model's context window."
			end, err := send(t, sid, acp.TextBlock(label), acp.ImageBlock(data, "image/png"))
			if err != nil || end.Code != string(event.CodeDone) {
				t.Errorf("prompt with an image marker ended %+v (%v), want done", end, err)
			}
			follow(t, sid, 2)
			for _, ev := range r.events(sid) {
				if ev.Kind == event.KindCompactionFailed ||
					(ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method != event.MethodOpen) {
					t.Fatalf("a prompt with a text marker triggered unnecessary compaction at seq %d", ev.Seq)
				}
			}
		})
		for _, tc := range []struct {
			name, model, order, first, second string
		}{
			{"shake leaves the request too large", "mock/large-window", "", strings.Repeat("alpha part ", 1640), strings.Repeat("bravo part ", 1640)},
			{"summary fits the larger fallback", "[mock/small-window, mock/large-window]", "compaction: [soft]\n", strings.Repeat("fallback text ", 450), "Trigger soft compaction."},
			{"summary leaves room for output", "[mock/small-window, mock/large-window]", "compaction: [soft]\n", strings.Repeat("short text ", 75), strings.Repeat("fallback text ", 220)},
			{"summary bounds the covered transcript", "mock/large-window", "compaction: [soft]\n", strings.Repeat("long supplied context ", 1380), "Trigger soft compaction."},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sid := session(t, tc.model, tc.order)
				for i, text := range []string{tc.first, tc.second} {
					end, err := send(t, sid, acp.TextBlock(text))
					if err != nil || end.Code != string(event.CodeDone) {
						t.Errorf("prompt %d ended %s (%v), want done", i+1, end.Code, err)
					}
				}
				follow(t, sid, 3)
				var summarized bool
				for _, ev := range ofKind(r.events(sid), event.KindCheckpoint) {
					summarized = summarized || decode[event.Checkpoint](t, ev).Method == event.MethodSoft
				}
				if !summarized {
					t.Error("no soft checkpoint kept the session sendable")
				}
			})
		}
		t.Run("tools count toward the model window", func(t *testing.T) {
			for _, image := range []bool{false, true} {
				sid := openSession(t, "[mock/tool-narrow, mock/large-window]", "compaction: [shake]\n")
				label := fmt.Sprintf("A short request with the built-in tools (image=%t).", image)
				blocks := []acp.ContentBlock{acp.TextBlock(label)}
				if image {
					data := base64.StdEncoding.EncodeToString(pngFixture(t, 768, 768))
					blocks = append(blocks, acp.ImageBlock(data, "image/png"))
				}
				got, err := send(t, sid, blocks...)
				if err != nil || got.Code != string(event.CodeDone) || got.Model != "large-window" {
					t.Errorf("request with image=%t ended %s on %q (%v), want the larger fallback", image, got.Code, got.Model, err)
				}
				if image && got.Code == string(event.CodeDone) && got.Model == "large-window" {
					request := inputModelRequest(t, r, "large-window", label)
					if n := bytes.Count(request, []byte(`"type":"image"`)); n != 1 {
						t.Errorf("the vision fallback received %d images, want 1", n)
					}
				}
			}
		})
		t.Run("tools count toward compaction", func(t *testing.T) {
			sid := openSession(t, "mock/tool-compaction", "")
			for i, text := range []string{strings.Repeat("abcd", 1000), strings.Repeat("efgh", 970)} {
				got, err := send(t, sid, acp.TextBlock(text))
				if err != nil || got.Code != string(event.CodeDone) {
					t.Errorf("prompt %d ended %s (%v), want done", i+1, got.Code, err)
				}
			}
			follow(t, sid, 3)
			for _, ev := range ofKind(r.events(sid), event.KindCheckpoint) {
				if cp := decode[event.Checkpoint](t, ev); cp.Method == event.MethodSoft {
					return
				}
			}
			t.Error("the tools-sized margin stopped compaction before soft")
		})
		t.Run("no compaction fits the first route", func(t *testing.T) {
			sid := session(t, "[mock/small-window, mock/large-window]", "")
			for i, text := range []string{strings.Repeat("Ordinary prompt. ", 40), strings.Repeat("fallback text ", 450)} {
				got, err := send(t, sid, acp.TextBlock(text))
				if err != nil || got.Code != string(event.CodeDone) || (i == 1 && got.Model != "large-window") {
					t.Errorf("prompt %d ended %s on %q (%v), want done, with the second on the larger fallback", i+1, got.Code, got.Model, err)
				}
			}
			checkpoints := ofKind(r.events(sid), event.KindCheckpoint)
			if len(checkpoints) < 2 {
				t.Fatalf("found %d checkpoints, want the opening and a compacted window", len(checkpoints))
			}
			last := decode[event.Checkpoint](t, checkpoints[len(checkpoints)-1])
			if last.Method != event.MethodSoft {
				t.Fatalf("kept %s checkpoint, want the shorter soft checkpoint", last.Method)
			}
			var ineffectiveShake bool
			for _, attempt := range last.Attempts {
				ineffectiveShake = ineffectiveShake || (attempt.Method == event.MethodShake && strings.Contains(attempt.Reason, "left the request"))
				if attempt.Method == event.MethodSoft {
					t.Error("the chosen soft method also appears as a rejected attempt")
				}
			}
			if !ineffectiveShake {
				t.Error("the checkpoint does not explain why shake was skipped")
			}
			follow(t, sid, 3)
		})
		t.Run("fallback uses its own image token cost", func(t *testing.T) {
			sid := session(t, "[mock/plain, mock/image-window, mock/large-window]")
			const label = "Try the image fallback."
			data := base64.StdEncoding.EncodeToString(pngFixture(t, 768, 768))
			got, err := send(t, sid, acp.TextBlock(label), acp.ImageBlock(data, "image/png"))
			if err != nil || got.Code != string(event.CodeDone) || got.Model != "large-window" {
				t.Fatalf("image fallback ended %s on %q (%v), want done on large-window", got.Code, got.Model, err)
			}
			req := inputModelRequest(t, r, "large-window", label)
			if n := bytes.Count(req, []byte(`"type":"image"`)); n != 1 {
				t.Errorf("the larger fallback got %d images, want 1", n)
			}
		})
		t.Run("provider image count across turns", func(t *testing.T) {
			sid := session(t, "mock/provider-count")
			for i, count := range []int{50, 50, 1} {
				blocks := []acp.ContentBlock{acp.TextBlock(fmt.Sprintf("Count batch %d.", i+1))}
				for range count {
					blocks = append(blocks, acp.ImageBlock(smallPNG, "image/png"))
				}
				end, err := send(t, sid, blocks...)
				if err != nil || end.Code != string(event.CodeDone) {
					t.Errorf("batch %d ended %s (%v), want done", i+1, end.Code, err)
				}
			}
			follow(t, sid, 4)
			req := inputModelRequest(t, r, "provider-count", "Count batch 3.")
			if n := bytes.Count(req, []byte(`"type":"image"`)); n != 100 || !bytes.Contains(req, []byte("provider's image count")) {
				t.Errorf("third request had %d images; want 100 images and a provider count marker", n)
			}
		})
		t.Run("Anthropic many-image history", func(t *testing.T) {
			sid := session(t, "mock/mock-model")
			wide := base64.StdEncoding.EncodeToString(pngFixture(t, 3001, 1))
			for i := range 21 {
				data := smallPNG
				if i == 0 {
					data = wide
				}
				end, err := send(t, sid, acp.TextBlock(fmt.Sprintf("Read picture %02d.", i+1)), acp.ImageBlock(data, "image/png"))
				if err != nil || end.Code != string(event.CodeDone) {
					t.Errorf("image %d ended %+v (%v), want done", i+1, end, err)
				}
			}
			follow(t, sid, 22)
			req := inputModelRequest(t, r, "mock-model", "Read picture 21.")
			if count := bytes.Count(req, []byte(`"type":"image"`)); count != 20 || !bytes.Contains(req, []byte(wide)) ||
				!bytes.Contains(req, []byte("many-image")) {
				t.Errorf("the 21st request carried %d images; want the original wide image among 20 images, and an omission marker", count)
			}
			inputs := ofKind(r.events(sid), event.KindInput)
			if len(inputs) != 23 {
				t.Fatalf("the log has %d inputs, want 21 image prompts and two follow-ups", len(inputs))
			}
			input := decode[event.Input](t, inputs[0])
			if input.Items[0].Content[1].ImageURL != "data:image/png;base64,"+wide {
				t.Error("the log did not retain the original wide image")
			}
			lastImage := decode[event.Input](t, inputs[20])
			if lastImage.Items[0].Content[1].ImageURL != "data:image/png;base64,"+smallPNG {
				t.Error("the log did not retain the image that was replaced by a marker")
			}
		})
		t.Run("Anthropic small images past twenty", func(t *testing.T) {
			sid := session(t, "mock/mock-model")
			for i := range 21 {
				end, err := send(t, sid, acp.TextBlock(fmt.Sprintf("Small picture %02d.", i+1)), acp.ImageBlock(smallPNG, "image/png"))
				if err != nil || end.Code != string(event.CodeDone) {
					t.Errorf("small image %d ended %s (%v), want done", i+1, end.Code, err)
				}
			}
			req := inputModelRequest(t, r, "mock-model", "Small picture 21.")
			if n := bytes.Count(req, []byte(`"type":"image"`)); n != 21 || bytes.Contains(req, []byte("[Image not sent:")) {
				t.Errorf("the 21st small-image request carried %d images; want 21 images and no marker", n)
			}
		})
		t.Run("provider request bytes across turns", func(t *testing.T) {
			sid := session(t, "azure/claude-byte-budget")
			// Four accepted 8.3 MB images cross the Foundry request cap, but not its image count cap.
			data := base64.StdEncoding.EncodeToString(pngFixture(t, 2500, 2500))
			for i := range 4 {
				end, err := send(t, sid, acp.TextBlock(fmt.Sprintf("Read large picture %d.", i+1)), acp.ImageBlock(data, "image/png"))
				if err != nil || end.Code != string(event.CodeDone) {
					t.Errorf("large image %d ended %s (%v), want done", i+1, end.Code, err)
					if end.InputSeq > 0 {
						evs, readErr := r.log.Range(r.ctx, sid, end.InputSeq+1, end.Seq)
						if readErr == nil {
							for _, ev := range ofKind(evs, event.KindModelReply) {
								t.Logf("large image %d provider fault: %+v", i+1, decode[event.ModelReply](t, ev).Fault)
							}
						}
					}
				}
			}
			follow(t, sid, 5)
			marked := false
			for _, ev := range ofKind(r.events(sid), event.KindModelReply) {
				reply := decode[event.ModelReply](t, ev)
				for _, item := range reply.Items {
					for _, part := range item.Content {
						marked = marked || strings.Contains(part.Text, "provider's request size limit")
					}
				}
			}
			if !marked {
				t.Error("the provider did not read a request size marker")
			}
		})
	})
}

func inputModelRequest(t *testing.T, r *rig, model, prompt string) json.RawMessage {
	t.Helper()
	return testwait.Until(t, "the model to record the prompt", func() (json.RawMessage, bool) {
		for _, req := range r.model.requests(t) {
			if req.Model == model && strings.HasPrefix(req.Prompt, prompt) {
				return req.Request, true
			}
		}
		return nil, false
	})
}

func pngFixture(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&buf, image.NewGray(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gifFixture(t *testing.T, frames int) string {
	t.Helper()
	g := gif.GIF{Image: make([]*image.Paletted, frames), Delay: make([]int, frames)}
	for i := range g.Image {
		g.Image[i] = image.NewPaletted(image.Rect(0, 0, 1, 1), color.Palette{color.Black})
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &g); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// child is the one child session of parent.
func (r *rig) child(parent uuid.UUID) uuid.UUID {
	r.t.Helper()
	return testwait.Until(r.t, "the parent's child session", func() (uuid.UUID, bool) {
		conn, err := pgxConnect(r.ctx, r.dsn)
		if err != nil {
			r.t.Fatal(err)
		}
		defer conn.Close(r.ctx)
		var ids []uuid.UUID
		rows, err := conn.Query(r.ctx, `select id from sessions where parent_id = $1`, parent)
		if err != nil {
			r.t.Fatal(err)
		}
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				r.t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			r.t.Fatal(err)
		}
		if len(ids) > 1 {
			r.t.Fatalf("the parent has %d children, want one", len(ids))
		}
		if len(ids) == 0 {
			return uuid.Nil, false
		}
		return ids[0], true
	})
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func containsSeq(seqs []int64, seq int64) bool {
	for _, s := range seqs {
		if s == seq {
			return true
		}
	}
	return false
}

// readLines is a file's lines; a missing file has none.
func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}
