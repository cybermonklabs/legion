package omp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/conversation"
)

// resume runs `omp -p` on the session at path with prompt, as ompRig.run does, and returns its
// error and output instead of failing the test.
func (r *ompRig) resume(path, prompt string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.omp, "-p", "--session-dir", r.sessions, "--no-title", "--no-extensions", "--no-skills",
		"--no-rules", "--tools", "read", "--resume", path, prompt)
	cmd.Dir, cmd.Env = r.work, r.env
	return cmd.CombinedOutput()
}

// The pinned Oh My Pi sends no request where it cannot read a record it needs, and the reader
// refuses those sessions. An image block with no data in user content stops the pin's
// pre-prompt token count, under the budget too ("undefined is not an object (evaluating
// 'e.length')"). A Bash execution's or file mention's image with no data, which that count skips,
// stops the unreadable-image step where it is sent inline ("… evaluating 'e.data.length'"); one
// sent by URL, under the budget, does not. A computer result with no screenshot stops it on
// either target (the pin's error names its read of the screenshot's image_url and, on Responses, the count clamp's
// "… 'e.providerMetadata.screenshot.image_url'"). A newest reply whose fallback boundary has no
// from model stops the count clamp when it needs that reply's model ("… evaluating
// 't.from.model'"); under the budget, with no record, the clamp does not ask. Where the pin
// sends, it sends what the reader rebuilds.
func TestThePinnedOhMyPiSendsNothingForWhatItCannotRead(t *testing.T) {
	const followUp = "Follow-up."
	reply := assistantEntry(standInAnthropic, conversation.AnthropicMessages, standInModel, "stop", `[{"type":"text","text":"Seen."}]`)
	unnamed := assistantEntry(standInAnthropic, conversation.AnthropicMessages, standInModel, "stop",
		`[{"type":"fallback","to":{"model":"`+standInModel+`"}},{"type":"text","text":"Seen."}]`)
	const noData = `{"type":"image","mimeType":"image/png"}`
	const urlNoData = `{"type":"image","mimeType":"image/png","url":"https://example.invalid/image.png"}`
	execution := func(image string) string {
		return `{"type":"message","message":{"role":"bashExecution","command":"true","output":"","exitCode":0,"timestamp":13,"images":[` + image + `]}}`
	}
	mention := `{"type":"message","message":{"role":"fileMention","files":[{"path":"a.png","content":"","image":` + noData + `}],"timestamp":13}}`
	computer := func(provider, api, model, metadata string) []string {
		return []string{
			assistantEntry(provider, api, model, "toolUse", `[{"type":"toolCall","id":"call_screen","name":"read","arguments":{}}]`),
			withMessageFields(toolResultEntry("call_screen", "read", "Shot.", false), `,"providerMetadata":`+metadata),
			assistantEntry(provider, api, model, "stop", `[{"type":"text","text":"Seen."}]`),
		}
	}
	look := imageUserEntry(11, textBlock("One."), fixturePNG)
	responsesComputer := func(screenshot string) []string {
		return append([]string{look}, computer(standInOpenAI, conversation.OpenAIResponses, standInGPT, `{"type":"computer","screenshot":`+screenshot+`}`)...)
	}
	// stops is what the pin's error says it read, where it sends nothing.
	for _, tc := range []struct {
		name, api string
		budget    int
		entries   []string
		stops     string
	}{
		{"image without data", conversation.AnthropicMessages, 0, []string{imageUserEntry(11, textBlock("One."), fixturePNG), reply, imageUserEntry(13, textBlock("Two."), noData)}, "'e.length'"},
		{"image without data clamped", conversation.AnthropicMessages, 1, []string{imageUserEntry(11, textBlock("One."), fixturePNG), reply, imageUserEntry(13, textBlock("Two."), noData)}, "'e.length'"},
		{"execution image without data", conversation.AnthropicMessages, 0, []string{imageUserEntry(11, textBlock("One."), fixturePNG), reply, execution(noData), reply}, "data.length"},
		{"file mention image without data", conversation.AnthropicMessages, 0, []string{imageUserEntry(11, textBlock("One."), fixturePNG), reply, mention, reply}, "data.length"},
		{"execution image by URL without data under the budget", conversation.AnthropicMessages, 0, []string{imageUserEntry(11, textBlock("One."), fixturePNG), reply, execution(urlNoData), reply}, ""},
		{"execution image by URL without data clamped", conversation.AnthropicMessages, 1, []string{imageUserEntry(11, textBlock("One."), fixturePNG), reply, execution(urlNoData), reply}, "data must be a string"},
		{"computer result without screenshot", conversation.AnthropicMessages, 0, computer(standInAnthropic, conversation.AnthropicMessages, standInModel, `{"type":"computer"}`), "screenshot.image_url"},
		{"Responses computer result without screenshot", conversation.OpenAIResponses, 0, computer(standInOpenAI, conversation.OpenAIResponses, standInGPT, `{"type":"computer"}`), "screenshot.image_url"},
		{"execution images holding null", conversation.AnthropicMessages, 0, []string{look, reply, execution(fixturePNG + `,null`), reply}, "null is not an object"},
		{"file mention holding a null file", conversation.AnthropicMessages, 0, []string{look, reply, `{"type":"message","message":{"role":"fileMention","files":[{"path":"a.txt","content":"plum"},null],"timestamp":13}}`, reply}, "null is not an object"},
		{"Responses string screenshot clamped", conversation.OpenAIResponses, 1, responsesComputer(`"x"`), "WeakMap keys must be objects"},
		{"Responses string screenshot under the budget", conversation.OpenAIResponses, 0, responsesComputer(`"x"`), ""},
		{"Responses screenshot image_url a number", conversation.OpenAIResponses, 0, responsesComputer(`{"type":"computer_screenshot","image_url":5}`), "is not a function"},
		{"fallback without from clamped", conversation.AnthropicMessages, 1, []string{imageUserEntry(11, textBlock("Two."), fixturePNG, fixturePNG), unnamed}, "from.model"},
		{"fallback without from under the budget", conversation.AnthropicMessages, 0, []string{imageUserEntry(11, textBlock("Two."), fixturePNG, fixturePNG), unnamed}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := newAnthropicStandIn(t)
			opts := standInEndpoint
			if tc.api == conversation.OpenAIResponses {
				endpoint, opts = newOpenAIStandIn(t), Options{}
			}
			rig := newOMPRig(t, tc.api, endpoint)
			setStandInModalities(t, rig, false)
			if tc.budget > 0 {
				appendRaw(t, filepath.Join(rig.home, ".omp", "agent", "models.yml"), "        imageCountBudget: "+strconv.Itoa(tc.budget)+"\n")
				opts.ImageCountBudget = tc.budget
			}
			rig.run(t, "", "Initial request.")
			path := rig.sessionFile(t)
			initial, err := ReadFile(path, opts)
			if err != nil {
				t.Fatal(err)
			}
			f := &fixture{last: initial.Leaf}
			for _, e := range tc.entries {
				f.add(e)
			}
			appendRaw(t, path, string(f.bytes()))
			found := sessionContent(t, path)
			before, readErr := Read(found, opts)
			sent := len(endpoint.requests)
			out, runErr := rig.resume(path, followUp)
			if tc.stops == "" {
				if runErr != nil || readErr != nil || len(endpoint.requests) == sent {
					t.Fatalf("pinned run error %v, reader error %v; want both to send\n%s", runErr, readErr, out)
				}
				if tc.api == conversation.OpenAIResponses {
					return // The pin sends; TestThePinnedOhMyPiDropsARecordedResponsesScreenshot compares a computer result's request.
				}
				got := endpoint.lastAnthropic(t).turns(t, sessionContent(t, path))
				want := append(readerTurns(t, before.Messages), wireTurn{Role: "user", Blocks: []wireBlock{{Type: "text", Text: followUp}}})
				if !reflect.DeepEqual(got, want) {
					t.Errorf("pinned request = %+v\nreader and follow-up = %+v", got, want)
				}
				return
			}
			if runErr == nil || len(endpoint.requests) != sent || !bytes.Contains(out, []byte(tc.stops)) {
				t.Errorf("pinned run error %v and %d new requests; want a failed run that reads %q and sends nothing\n%s", runErr, len(endpoint.requests)-sent, tc.stops, out)
			}
			if !errors.Is(readErr, conversation.ErrUnknownFormat) {
				t.Errorf("reader error = %v, want a refusal (conversation.ErrUnknownFormat)", readErr)
			}
		})
	}
}

// sessionEntries is each entry record in content, in order.
func sessionEntries(content []byte) []entry {
	var entries []entry
	for line := range bytes.Lines(content) {
		var e entry
		if json.Unmarshal(line, &e) == nil && e.Type != "" && e.Type != "session" && e.Type != "title" {
			entries = append(entries, e)
		}
	}
	return entries
}

// imageDrops is the data of each ImageDropEntryType entry among entries.
func imageDrops(t *testing.T, entries []entry) []RecordedImageDrop {
	t.Helper()
	var drops []RecordedImageDrop
	for _, e := range entries {
		if e.Type != "custom" || e.CustomType != ImageDropEntryType {
			continue
		}
		var data struct {
			Version int `json:"version"`
			RecordedImageDrop
		}
		if err := json.Unmarshal(e.Data, &data); err != nil || data.Version != 1 {
			t.Fatalf("an image drop entry the pin does not read: %s", e.Data)
		}
		drops = append(drops, data.RecordedImageDrop)
	}
	return drops
}

// The pinned Oh My Pi drops images past the model's image budget before it sends the request,
// and the reader drops the same ones from the session as the resume found it: a forced drop down
// to half the budget, with the pin's note in a message left empty, and never more images than the
// budget where the newest message holds more; the drops that a session with no record inferred
// from the newest reply; and the drops that a provider-image-drop entry records, under the budget,
// for the stand-in's nonofficial Anthropic budget of 90, by image names that carry a developer
// turn, a turn with no timestamp, a turn whose timestamp is null and a custom message whose entry
// time Date cannot read. The record the pin writes, on the leaf just before the prompt, is the one
// the reader hands to RecordImageDrop.
func TestThePinnedOhMyPiClampsTheImageCount(t *testing.T) {
	const followUp = "Follow-up."
	key := func(stamp, copy int) string {
		name := "user:" + strconv.Itoa(stamp) + ":" + fixturePNGHash
		if copy > 0 {
			name += "#" + strconv.Itoa(copy)
		}
		return name
	}
	reply := assistantEntry(standInAnthropic, conversation.AnthropicMessages, standInModel, "stop", `[{"type":"text","text":"Seen."}]`)
	for _, tc := range []struct {
		name     string
		budget   int
		entries  []string
		recorded []RecordedImageDrop
		want     []RecordedImageDrop
	}{
		{name: "forced", budget: 2, entries: []string{
			imageUserEntry(11, fixturePNG), reply, imageUserEntry(13, textBlock("More."), fixturePNG, fixturePNG),
		}, want: []RecordedImageDrop{{Turn: "user:11", Budget: 2, Dropped: []string{key(11, 0)}}}},
		{name: "forced past the newest message", budget: 2, entries: []string{
			imageUserEntry(11, fixturePNG), reply, imageUserEntry(13, textBlock("Three."), fixturePNG, fixturePNG, fixturePNG),
		}, want: []RecordedImageDrop{{Turn: "user:11", Budget: 2, Dropped: []string{key(11, 0), key(13, 0)}}}},
		{name: "inferred", budget: 4, entries: []string{
			imageUserEntry(11, textBlock("Three."), fixturePNG, fixturePNG, fixturePNG), reply,
			imageUserEntry(13, textBlock("Two."), fixturePNG, fixturePNG), reply,
		}, want: []RecordedImageDrop{{Turn: "user:11", Budget: 4, Dropped: []string{key(11, 0)}}}},
		{name: "recorded", entries: []string{
			imageUserEntry(11, textBlock("Look."), fixturePNG, fixturePNG), reply, imageDropEntry("user:11", 90, key(11, 1)),
		}, recorded: []RecordedImageDrop{{Turn: "user:11", Budget: 90, Dropped: []string{key(11, 1)}}}},
		{name: "recorded developer and untimed turns", entries: []string{
			`{"type":"message","message":{"role":"developer","content":[` + textBlock("Note.") + `,` + fixturePNG + `],"attribution":"agent","timestamp":10}}`,
			reply,
			`{"type":"message","message":{"role":"user","content":[` + textBlock("Look.") + `,` + fixturePNG + `],"attribution":"user"}}`,
			imageDropEntry("developer:10", 90, "developer:10:"+fixturePNGHash, "user:undefined:"+fixturePNGHash),
		}, recorded: []RecordedImageDrop{{Turn: "developer:10", Budget: 90, Dropped: []string{"developer:10:" + fixturePNGHash, "user:undefined:" + fixturePNGHash}}}},
		{name: "recorded null-timestamp turn", entries: []string{
			`{"type":"message","message":{"role":"user","content":[` + textBlock("Look.") + `,` + fixturePNG + `],"attribution":"user","timestamp":null}}`,
			reply,
			imageDropEntry("user:null", 90, "user:null:"+fixturePNGHash),
		}, recorded: []RecordedImageDrop{{Turn: "user:null", Budget: 90, Dropped: []string{"user:null:" + fixturePNGHash}}}},
		{name: "recorded custom message with an entry time Date cannot read", entries: []string{
			`{"type":"custom_message","customType":"note","content":[` + textBlock("Note.") + `,` + fixturePNG + `],"display":true,"timestamp":"not a date"}`,
			reply,
			imageDropEntry("developer:NaN", 90, "user:NaN:"+fixturePNGHash),
		}, recorded: []RecordedImageDrop{{Turn: "developer:NaN", Budget: 90, Dropped: []string{"user:NaN:" + fixturePNGHash}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := newAnthropicStandIn(t)
			rig := newOMPRig(t, conversation.AnthropicMessages, endpoint)
			setStandInModalities(t, rig, false)
			opts := standInEndpoint
			if tc.budget > 0 {
				appendRaw(t, filepath.Join(rig.home, ".omp", "agent", "models.yml"), "        imageCountBudget: "+strconv.Itoa(tc.budget)+"\n")
				opts.ImageCountBudget = tc.budget
			}
			rig.run(t, "", "Initial request.")
			path := rig.sessionFile(t)
			initial, err := ReadFile(path, opts)
			if err != nil {
				t.Fatal(err)
			}
			f := &fixture{last: initial.Leaf}
			for _, e := range tc.entries {
				f.add(e)
			}
			appendRaw(t, path, string(f.bytes()))
			found := sessionContent(t, path)
			var drops []RecordedImageDrop
			opts.RecordImageDrop = func(drop RecordedImageDrop) { drops = append(drops, drop) }
			before, err := Read(found, opts)
			if err != nil {
				t.Fatal(err)
			}
			rig.run(t, path, followUp)
			content := sessionContent(t, path)
			if !bytes.HasPrefix(content, found) {
				t.Fatal("the resume rewrote the session it found")
			}
			got := endpoint.lastAnthropic(t).turns(t, content)
			want := append(readerTurns(t, before.Messages), wireTurn{Role: "user", Blocks: []wireBlock{{Type: "text", Text: followUp}}})
			if !reflect.DeepEqual(got, want) {
				t.Errorf("pinned request = %+v\nreader and follow-up = %+v", got, want)
			}
			added := sessionEntries(content[len(found):])
			recorded, written := imageDrops(t, sessionEntries(found)), imageDrops(t, added)
			if !reflect.DeepEqual(recorded, tc.recorded) || !reflect.DeepEqual(written, tc.want) || !reflect.DeepEqual(drops, tc.want) {
				t.Errorf("image drops the session held %+v, the resume wrote %+v, the reader recorded %+v; want %+v, then %+v from both",
					recorded, written, drops, tc.recorded, tc.want)
			}
			if tc.want != nil && (len(added) < 2 || added[0].CustomType != ImageDropEntryType || added[0].ParentID == nil ||
				*added[0].ParentID != before.Leaf || added[1].Message == nil || added[1].ParentID == nil || *added[1].ParentID != added[0].ID) {
				t.Errorf("the resume's first entries = %+v, want the image drop on the leaf, then the prompt", added)
			}
		})
	}
}

// On OpenAI Responses the pinned Oh My Pi counts a computer result as its metadata screenshot
// and names it by the screenshot's JSON. A provider-image-drop entry naming it drops the
// screenshot, under the stand-in's budget of 200, and the result goes out as its text, as the
// reader rebuilds it. Without the entry both keep the screenshot.
func TestThePinnedOhMyPiDropsARecordedResponsesScreenshot(t *testing.T) {
	const provider, model = "openai", "gpt-test"
	const note = "Screenshot taken."
	const screenshot = `{ "type" : "computer_screenshot", "image_url":"data:image/png;base64,` + attachmentFixturePNG + `" }`
	// Bun.hash of the screenshot's JSON.stringify under the pinned Bun 1.4.5.
	const key = "toolResult:3:call_screen|cu_screen:228227065082750201"
	for _, recorded := range []bool{true, false} {
		t.Run("recorded "+strconv.FormatBool(recorded), func(t *testing.T) {
			endpoint := newOpenAIStandIn(t)
			rig := newOMPRigForProviderModel(t, conversation.OpenAIResponses, provider, model, endpoint)
			setStandInModalities(t, rig, false)
			rig.run(t, "", "Initial request.")
			path := rig.sessionFile(t)
			initial, err := ReadFile(path, Options{})
			if err != nil {
				t.Fatal(err)
			}
			f := &fixture{last: initial.Leaf}
			f.add(withMessageFields(assistantEntry(provider, conversation.OpenAIResponses, model, "toolUse",
				`[{"type":"toolCall","id":"call_screen|cu_screen","name":"computer","arguments":{}}]`),
				`,"providerPayload":{"type":"openaiResponsesHistory","provider":"openai","dt":true,"items":[{"type":"computer_call","id":"cu_screen","call_id":"call_screen","actions":[{"type":"screenshot"}],"status":"completed","pending_safety_checks":[]}]}`))
			f.add(withMessageFields(toolResultEntry("call_screen|cu_screen", "computer", note, false),
				`,"providerMetadata":{"type":"computer","screenshot":`+screenshot+`,"acknowledgedSafetyChecks":[]}`))
			if recorded {
				f.add(imageDropEntry("toolResult:3:call_screen|cu_screen", 200, key))
			}
			appendRaw(t, path, string(f.bytes()))
			before, err := ReadFile(path, Options{})
			if err != nil {
				t.Fatal(err)
			}
			result := before.Messages[len(before.Messages)-1].Content[0]
			if (result.ProviderMetadata == nil) != recorded || !reflect.DeepEqual(result.Content, []conversation.Block{text(note)}) {
				t.Errorf("reader result = %+v, want its text, and its screenshot metadata unless recorded", result)
			}
			rig.run(t, path, "Follow-up.")
			input := requestInput(t, endpoint.last(t), sessionContent(t, path))
			orphans := 0
			for _, item := range input {
				if item["type"] == "message" && item["role"] == "assistant" && item["content"] == "[Orphan tool result; call_id=call_screen]: "+note {
					orphans++
				}
			}
			if want := map[bool]int{true: 1, false: 0}[recorded]; orphans != want {
				wire, _ := json.Marshal(input)
				t.Errorf("pinned request carries the text-only result fallback %d times, want %d: %s", orphans, want, wire)
			}
		})
	}
}
