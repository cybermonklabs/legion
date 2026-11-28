package omp

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/conversation"
)

// fixturePNGHash is Bun.hash(attachmentFixturePNG) under the pinned Bun 1.4.5.
const fixturePNGHash = "1782307072058863398"

const fixturePNG = `{"type":"image","mimeType":"image/png","data":"` + attachmentFixturePNG + `"}`

var pngImage = conversation.Block{Type: conversation.Image, MediaType: "image/png", ImageData: attachmentFixturePNG}

func imageUserEntry(timestamp int, blocks ...string) string {
	return fmt.Sprintf(`{"type":"message","message":{"role":"user","content":[%s],"attribution":"user","timestamp":%d}}`,
		strings.Join(blocks, ","), timestamp)
}

func textBlock(s string) string { return `{"type":"text","text":` + quote(s) + `}` }

func imageDropEntry(turn string, budget int, dropped ...string) string {
	data, _ := json.Marshal(map[string]any{"version": 1, "turn": turn, "budget": budget, "dropped": dropped})
	return `{"type":"custom","customType":"provider-image-drop","data":` + string(data) + `}`
}

// readWithDrops reads content and returns the session and each drop handed to RecordImageDrop.
func readWithDrops(t *testing.T, content []byte, opts Options) (*Session, []RecordedImageDrop) {
	t.Helper()
	var drops []RecordedImageDrop
	opts.RecordImageDrop = func(drop RecordedImageDrop) { drops = append(drops, drop) }
	s, err := Read(content, opts)
	if err != nil {
		t.Fatal(err)
	}
	return s, drops
}

func TestWyhashMatchesBunHash(t *testing.T) {
	// String(Bun.hash(s)) under the pinned Bun 1.4.5, s a prefix of digits.
	const digits = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ+/0123456789abcdefghijklmnopqrstuvwxyz"
	for _, tc := range []struct {
		s    string
		want uint64
	}{
		{"", 290873116282709081}, {"abc", 190542993387777138}, {"é", 1783465187472633034},
		{strings.Repeat("a", 100), 7077612499900502782}, {attachmentFixturePNG, 1782307072058863398},
		{digits[:1], 13872636413016847844}, {digits[:2], 17720456039917904128}, {digits[:3], 14406636231978737687},
		{digits[:4], 623064787471405618}, {digits[:7], 13029284836721140315}, {digits[:8], 1624586787795282769},
		{digits[:15], 7196060742672976699}, {digits[:16], 14052610914415071785}, {digits[:17], 13012861896001323413},
		{digits[:32], 11022035379374643785}, {digits[:47], 4000826304924395374}, {digits[:48], 7255882056813557879},
		{digits[:49], 13258323858294350846}, {digits[:95], 2196177915588000059}, {digits[:96], 17033355064351497135},
		{digits[:97], 10488508748447019916},
	} {
		if got := wyhash(tc.s); got != tc.want {
			t.Errorf("wyhash(%q) = %d, want %d", tc.s, got, tc.want)
		}
	}
}

func TestStringifyJSONMatchesJavaScript(t *testing.T) {
	// JSON.stringify(JSON.parse(raw)) under the pinned Bun 1.4.5.
	for _, tc := range []struct{ raw, want string }{
		{`{"type":"computer_screenshot","image_url":"data:image/png;base64,AAAA"}`, `{"type":"computer_screenshot","image_url":"data:image/png;base64,AAAA"}`},
		{`{ "b" : 1.50, "2": "x", "a": [1e21, 1e-7, 0.000001, -0, 1E2, 123456789012345678901], "1": "\u0041\u2028<&>\u0007\"\\\/\b\f\n\r\t", "b": {"z":true,"y":null} }`,
			"{\"1\":\"A\u2028<&>\\u0007\\\"\\\\/\\b\\f\\n\\r\\t\",\"2\":\"x\",\"b\":{\"z\":true,\"y\":null},\"a\":[1e+21,1e-7,0.000001,0,100,123456789012345680000]}"},
		{`{"x":"\ud83d\ude00\u00E9", "10": 1, "4294967295": 2, "4294967294": 3, "01": 4, "0": 5, "-1": 6, "1.5": 7}`,
			`{"0":5,"10":1,"4294967294":3,"x":"😀é","4294967295":2,"01":4,"-1":6,"1.5":7}`},
		{`[1e400, -1e400, 5e-324, 0.1, 100, 1e20, 1.7976931348623157e308, {}, []]`,
			`[null,null,5e-324,0.1,100,100000000000000000000,1.7976931348623157e+308,{},[]]`},
	} {
		if got := stringifyJSON(json.RawMessage(tc.raw)); got != tc.want {
			t.Errorf("stringifyJSON(%s) = %s, want %s", tc.raw, got, tc.want)
		}
	}
}

func TestProviderImageBudget(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		opts            Options
		want            int
	}{
		{"openai", "gpt-5.5", Options{}, 200},
		{"openai", "gpt-5.5", Options{NonOfficialAnthropicEndpoint: true}, 200},
		{"openai", "gpt-5.5", Options{ImageCountBudget: 7}, 7},
		{"anthropic", "claude-opus-5-5", Options{}, 600},
		{"anthropic", "claude-opus-4-6", Options{}, 600},
		{"anthropic", "claude-opus-4-5-20251101", Options{}, 100},
		{"anthropic", "claude-3-5-sonnet-20241022", Options{}, 100},
		{"anthropic", "claude-opus-45", Options{}, 100},
		{"anthropic", "claude-opus-46", Options{}, 600},
		{"anthropic", "claude-test", Options{}, 600},
		{"anthropic", "claude-3b", Options{}, 600},
		{"anthropic", "claude-opus-4-5", Options{NonOfficialAnthropicEndpoint: true}, 90},
		{"anthropic", "claude-opus-4-5", Options{NonOfficialAnthropicEndpoint: true, ImageCountBudget: 3}, 3},
	} {
		if got := providerImageBudget(tc.provider, tc.model, tc.opts); got != tc.want {
			t.Errorf("providerImageBudget(%q, %q, %+v) = %d, want %d", tc.provider, tc.model, tc.opts, got, tc.want)
		}
	}
}

// A recorded drop goes even while the images fit the budget: the newest entry for the
// conversation and budget, on any branch; an entry for another budget, or not of version 1, is
// none. An entry that names an image twice is written again with each name once.
func TestReadAppliesRecordedImageDrops(t *testing.T) {
	first, second := "user:10:"+fixturePNGHash, "user:10:"+fixturePNGHash+"#1"
	for _, tc := range []struct {
		name      string
		entries   func(f *fixture)
		want      []conversation.Block
		wantDrops []RecordedImageDrop
	}{
		{"recorded", func(f *fixture) { f.add(imageDropEntry("user:10", 600, first)) }, []conversation.Block{text("Look."), pngImage}, nil},
		{"newest wins", func(f *fixture) {
			f.add(imageDropEntry("user:10", 600, first))
			f.add(imageDropEntry("user:10", 600, first, second))
		}, []conversation.Block{text("Look.")}, nil},
		{"other branch", func(f *fixture) {
			leaf := f.last
			f.add(imageDropEntry("user:10", 600, first, second))
			f.addAfter(leaf, userEntry("Back on the first branch."))
		}, []conversation.Block{text("Look.")}, nil},
		{"other budget", func(f *fixture) { f.add(imageDropEntry("user:10", 90, first)) }, []conversation.Block{text("Look."), pngImage, pngImage}, nil},
		{"other version", func(f *fixture) {
			f.add(strings.Replace(imageDropEntry("user:10", 600, first), `"version":1`, `"version":2`, 1))
		}, []conversation.Block{text("Look."), pngImage, pngImage}, nil},
		{"named twice", func(f *fixture) { f.add(imageDropEntry("user:10", 600, first, first)) }, []conversation.Block{text("Look."), pngImage},
			[]RecordedImageDrop{{Turn: "user:10", Budget: 600, Dropped: []string{first}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.add(imageUserEntry(10, textBlock("Look."), fixturePNG, fixturePNG))
			f.add(claudeEntry("stop", `[{"type":"text","text":"Seen."}]`))
			tc.entries(f)
			s, drops := readWithDrops(t, f.bytes(), Options{})
			if !reflect.DeepEqual(s.Messages[0].Content, tc.want) {
				t.Errorf("user content = %+v, want %+v", s.Messages[0].Content, tc.want)
			}
			if !reflect.DeepEqual(drops, tc.wantDrops) {
				t.Errorf("recorded drops = %+v, want %+v", drops, tc.wantDrops)
			}
		})
	}
}

// The clamp names a turn as the pin's turnOf does: the role convertToLlm gives it, developer
// included, its timestamp as JavaScript prints it ("undefined" for none), and a tool result's call
// id. A recorded drop finds its image only by that name.
func TestReadNamesImageTurnsAsThePinDoes(t *testing.T) {
	call := assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "toolUse", `[{"type":"toolCall","id":"call_1|fc_1","name":"read","arguments":{}}]`)
	for _, tc := range []struct {
		name, turn string
		entries    []string
		at         int
	}{
		{"developer", "developer:10", []string{
			`{"type":"message","message":{"role":"developer","content":[` + textBlock("Kept.") + `,` + fixturePNG + `],"attribution":"agent","timestamp":10}}`}, 0},
		{"tool result", "toolResult:3:call_1|fc_1", []string{call,
			`{"type":"message","message":{"role":"toolResult","toolCallId":"call_1|fc_1","toolName":"read","content":[` + textBlock("Kept.") + `,` + fixturePNG + `],"isError":false,"timestamp":3}}`}, 1},
		{"fractional timestamp", "user:10.5", []string{
			`{"type":"message","message":{"role":"user","content":[` + textBlock("Kept.") + `,` + fixturePNG + `],"timestamp":10.5}}`}, 0},
		{"no timestamp", "user:undefined", []string{
			`{"type":"message","message":{"role":"user","content":[` + textBlock("Kept.") + `,` + fixturePNG + `]}}`}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			for _, e := range tc.entries {
				f.add(e)
			}
			f.add(assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "stop", `[{"type":"text","text":"Seen."}]`))
			f.add(imageDropEntry(tc.turn, 200, tc.turn+":"+fixturePNGHash))
			s, drops := readWithDrops(t, f.bytes(), Options{})
			got := s.Messages[tc.at].Content
			if s.Messages[tc.at].Role == conversation.Tool {
				got = got[0].Content
			}
			if !reflect.DeepEqual(got, []conversation.Block{text("Kept.")}) || drops != nil {
				t.Errorf("content = %+v and drops %+v, want the image dropped by its recorded name", got, drops)
			}
		})
	}
}

// A session with no recorded drop, whose newest reply came from the target model, keeps the drops
// that reply's request made: the oldest images past the budget before it. The clamp records them.
// A reply from another model, or a drop recorded for any other conversation, leaves a forced drop
// down to half the budget.
func TestReadInfersUnrecordedImageDrops(t *testing.T) {
	keys := func(n int) []string {
		var out []string
		for i := range n {
			key := "user:10:" + fixturePNGHash
			if i > 0 {
				key += "#" + strconv.Itoa(i)
			}
			out = append(out, key)
		}
		return out
	}
	target := claudeEntry("stop", `[{"type":"text","text":"Both."}]`)
	for _, tc := range []struct {
		name, reply, record string
		want                []conversation.Block
		wantDrop            RecordedImageDrop
	}{
		{"target reply", target, "",
			[]conversation.Block{text("Three."), pngImage, pngImage}, RecordedImageDrop{Turn: "user:10", Budget: 4, Dropped: keys(1)}},
		{"fallback from the target", assistantEntry("anthropic", conversation.AnthropicMessages, "claude-sonnet-5-5", "stop",
			`[{"type":"fallback","from":{"model":"claude-opus-5-5"},"to":{"model":"claude-sonnet-5-5"}},{"type":"text","text":"Both."}]`), "",
			[]conversation.Block{text("Three."), pngImage, pngImage}, RecordedImageDrop{Turn: "user:10", Budget: 4, Dropped: keys(1)}},
		{"other model", assistantEntry("anthropic", conversation.AnthropicMessages, "claude-sonnet-5-5", "stop", `[{"type":"text","text":"Both."}]`), "",
			[]conversation.Block{text("Three.")}, RecordedImageDrop{Turn: "user:10", Budget: 4, Dropped: keys(3)}},
		{"recorded elsewhere", target, imageDropEntry("user:99", 90, "user:99:1"),
			[]conversation.Block{text("Three.")}, RecordedImageDrop{Turn: "user:10", Budget: 4, Dropped: keys(3)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.add(`{"type":"model_change","model":"anthropic/claude-opus-5-5"}`)
			f.add(imageUserEntry(10, textBlock("Three."), fixturePNG, fixturePNG, fixturePNG))
			f.add(claudeEntry("stop", `[{"type":"text","text":"Seen."}]`))
			f.add(imageUserEntry(20, textBlock("Two."), fixturePNG, fixturePNG))
			f.add(tc.reply)
			if tc.record != "" {
				f.add(tc.record)
			}
			s, drops := readWithDrops(t, f.bytes(), Options{ImageCountBudget: 4})
			if !reflect.DeepEqual(s.Messages[0].Content, tc.want) {
				t.Errorf("first user content = %+v, want %+v", s.Messages[0].Content, tc.want)
			}
			if want := []conversation.Block{text("Two."), pngImage, pngImage}; !reflect.DeepEqual(s.Messages[2].Content, want) {
				t.Errorf("second user content = %+v, want %+v", s.Messages[2].Content, want)
			}
			if !reflect.DeepEqual(drops, []RecordedImageDrop{tc.wantDrop}) {
				t.Errorf("recorded drops = %+v, want %+v", drops, []RecordedImageDrop{tc.wantDrop})
			}
		})
	}
}

// Images over the budget with no drop to keep go down to half the budget, or the newest message's
// images, oldest first. A message left empty gets the pin's note; a message that loses an image
// loses its provider payload, so a Responses user turn replays its blocks.
func TestReadForcesImageDrops(t *testing.T) {
	t.Run("anthropic", func(t *testing.T) {
		f := newFixture()
		f.add(imageUserEntry(10, fixturePNG))
		f.add(claudeEntry("stop", `[{"type":"text","text":"Seen."}]`))
		f.add(imageUserEntry(20, textBlock("More."), fixturePNG, fixturePNG))
		s, drops := readWithDrops(t, f.bytes(), Options{ImageCountBudget: 2})
		assertMessages(t, s.Messages, []conversation.Message{
			user(providerImageOmission),
			claude(text("Seen.")),
			{Role: conversation.User, Content: []conversation.Block{text("More."), pngImage, pngImage}},
		})
		want := []RecordedImageDrop{{Turn: "user:10", Budget: 2, Dropped: []string{"user:10:" + fixturePNGHash}}}
		if !reflect.DeepEqual(drops, want) {
			t.Errorf("recorded drops = %+v, want %+v", drops, want)
		}
	})
	t.Run("responses payload", func(t *testing.T) {
		const items = `[{"type":"message","role":"user","content":[{"type":"input_text","text":"Native."}]}]`
		f := newFixture()
		f.add(withMessageFields(imageUserEntry(10, textBlock("Look."), fixturePNG),
			`,"providerPayload":{"type":"openaiResponsesHistory","provider":"openai","items":`+items+`}`))
		f.add(withMessageFields(imageUserEntry(20, textBlock("Kept."), fixturePNG), `,"providerPayload":{"type":"openaiResponsesHistory","provider":"openai","items":`+items+`}`))
		f.add(assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "stop", `[{"type":"text","text":"Seen."}]`))
		s, _ := readWithDrops(t, f.bytes(), Options{ImageCountBudget: 1})
		if got := s.Messages[0]; got.Native != nil || !reflect.DeepEqual(got.Content, []conversation.Block{text("Look.")}) {
			t.Errorf("clamped user = %+v, want its text and no native replay", got)
		}
		if got := s.Messages[1]; got.Native == nil {
			t.Errorf("kept user = %+v, want its native replay", got)
		}
	})
}

// The clamp counts and names an unreadable image before Read replaces it with the decoder note,
// and drops nothing on a text-only model, whose images the SDK replaces first.
func TestReadClampsImagesBeforeUnreadableOnes(t *testing.T) {
	const broken = `{"type":"image","mimeType":"image/png","data":"cGx1bQ=="}`
	f := newFixture()
	f.add(imageUserEntry(10, fixturePNG))
	f.add(claudeEntry("stop", `[{"type":"text","text":"Seen."}]`))
	f.add(imageUserEntry(20, textBlock("More."), broken, fixturePNG))
	s, drops := readWithDrops(t, f.bytes(), Options{ImageCountBudget: 2})
	note := imageOmission("image/png", imageBytesFailure("image/png", []byte("plum")))
	assertMessages(t, s.Messages, []conversation.Message{
		user(providerImageOmission),
		claude(text("Seen.")),
		{Role: conversation.User, Content: []conversation.Block{text("More."), text(note), pngImage}},
	})
	if len(drops) != 1 || drops[0].Turn != "user:10" {
		t.Errorf("recorded drops = %+v, want the forced drop of user:10", drops)
	}
	s, drops = readWithDrops(t, f.bytes(), Options{ImageCountBudget: 1, TextOnly: true})
	if got := s.Messages[0].Content; !reflect.DeepEqual(got, []conversation.Block{text(historyImageOmission)}) || drops != nil {
		t.Errorf("text-only user = %+v and drops %+v, want the SDK's note and no clamp", got, drops)
	}
}

// On Responses a computer result counts as its metadata screenshot, named by the screenshot's
// JSON; dropping it leaves the result's text and no metadata. Anthropic counts its content.
func TestReadCountsResponsesComputerScreenshots(t *testing.T) {
	const png = "data:image/png;base64," + attachmentFixturePNG
	// Bun.hash of the screenshot's JSON.stringify under the pinned Bun 1.4.5.
	const key = "toolResult:3:call_screen|cu_screen:228227065082750201"
	f := newFixture()
	f.add(assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "toolUse",
		`[{"type":"toolCall","id":"call_screen|cu_screen","name":"computer","arguments":{}}]`))
	f.add(withMessageFields(toolResultEntry("call_screen|cu_screen", "computer", "Shot.", false),
		`,"providerMetadata":{"type":"computer","screenshot":{ "type" : "computer_screenshot", "image_url":"`+png+`" }}`))
	f.add(imageDropEntry("toolResult:3:call_screen|cu_screen", 200, key))
	f.add(assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "stop", `[{"type":"text","text":"Seen."}]`))
	s, drops := readWithDrops(t, f.bytes(), Options{})
	got := s.Messages[1].Content[0]
	if got.ProviderMetadata != nil || !reflect.DeepEqual(got.Content, []conversation.Block{text("Shot.")}) || drops != nil {
		t.Errorf("computer result = %+v and drops %+v, want its text without the dropped screenshot", got, drops)
	}

	f = newFixture()
	f.add(imageUserEntry(10, textBlock("Look."), fixturePNG))
	f.add(assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "toolUse",
		`[{"type":"toolCall","id":"call_screen|cu_screen","name":"computer","arguments":{}}]`))
	f.add(withMessageFields(toolResultEntry("call_screen|cu_screen", "computer", "Shot.", false),
		`,"providerMetadata":{"type":"computer","screenshot":{"type":"computer_screenshot","image_url":"data:image/png;base64,`+attachmentFixturePNG+`"}}`))
	s, drops = readWithDrops(t, f.bytes(), Options{ImageCountBudget: 1})
	if got := s.Messages[0].Content; !reflect.DeepEqual(got, []conversation.Block{text("Look.")}) || len(drops) != 1 {
		t.Errorf("user content = %+v and drops %+v, want the image dropped for the screenshot", got, drops)
	}

	f = newFixture()
	f.add(imageUserEntry(10, textBlock("Look."), fixturePNG))
	f.add(claudeEntry("toolUse", `[{"type":"toolCall","id":"toolu_screen","name":"computer","arguments":{}}]`))
	f.add(withMessageFields(toolResultEntry("toolu_screen", "computer", "Shot.", false),
		`,"providerMetadata":{"type":"computer","screenshot":{"type":"computer_screenshot","image_url":"`+png+`"}}`))
	s, drops = readWithDrops(t, f.bytes(), Options{ImageCountBudget: 1})
	if got := s.Messages[0].Content; !reflect.DeepEqual(got, []conversation.Block{text("Look."), pngImage}) || drops != nil {
		t.Errorf("anthropic user content = %+v and drops %+v, want the image kept", got, drops)
	}
}

// User, developer, custom and tool result content with an image block whose data is missing or
// null refuses the session: the pin's pre-prompt token count reads that data and throws. Empty
// data, an assistant image and an execution's images, which the count skips, still read.
func TestReadRefusesAnImageBlockWithNoData(t *testing.T) {
	const missing, null = `{"type":"image","mimeType":"image/png"}`, `{"type":"image","mimeType":"image/png","data":null}`
	content := func(image string) string { return `[` + textBlock("Look.") + `,` + image + `]` }
	for _, tc := range []struct {
		name, entry string
		refused     bool
	}{
		{"user", imageUserEntry(10, textBlock("Look."), missing), true},
		{"user null", imageUserEntry(10, textBlock("Look."), null), true},
		{"developer", `{"type":"message","message":{"role":"developer","content":` + content(missing) + `,"timestamp":10}}`, true},
		{"tool result", `{"type":"message","message":{"role":"toolResult","toolCallId":"toolu_1","toolName":"read","content":` + content(missing) + `,"timestamp":3}}`, true},
		{"custom message", `{"type":"custom_message","customType":"note","content":` + content(missing) + `}`, true},
		{"empty data", imageUserEntry(10, textBlock("Look."), `{"type":"image","mimeType":"image/png","data":""}`), false},
		{"assistant", claudeEntry("stop", content(missing)), false},
		{"execution", `{"type":"message","message":{"role":"bashExecution","command":"true","output":"","timestamp":10,"images":[` + missing + `]}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.add(tc.entry)
			f.add(claudeEntry("stop", `[{"type":"text","text":"Seen."}]`))
			_, err := Read(f.bytes(), Options{})
			if refused := errors.Is(err, conversation.ErrUnknownFormat); refused != tc.refused || (!tc.refused && err != nil) {
				t.Errorf("Read error = %v, want refused %t", err, tc.refused)
			}
		})
	}
}

// A newest reply whose fallback boundary has no from model, or a null one, refuses the session
// where the clamp asks which model that reply answered; under the budget, or with a drop
// recorded for any conversation, the clamp does not ask and the session reads.
func TestReadRefusesAnUnnamedFallbackTheClampReads(t *testing.T) {
	for _, tc := range []struct {
		name, from string
		budget     int
		record     bool
		refused    bool
	}{
		{"clamped", "", 1, false, true},
		{"clamped null", `"from":null,`, 1, false, true},
		{"clamped named", `"from":{"model":"claude-opus-5-5"},`, 1, false, false},
		{"under the budget", "", 0, false, false},
		{"recorded elsewhere", "", 1, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.add(imageUserEntry(10, textBlock("Two."), fixturePNG, fixturePNG))
			f.add(claudeEntry("stop", `[{"type":"fallback",`+tc.from+`"to":{"model":"claude-opus-5-5"}},{"type":"text","text":"Seen."}]`))
			if tc.record {
				f.add(imageDropEntry("user:99", 90, "user:99:1"))
			}
			_, err := Read(f.bytes(), Options{ImageCountBudget: tc.budget})
			if refused := errors.Is(err, conversation.ErrUnknownFormat); refused != tc.refused || (!tc.refused && err != nil) {
				t.Errorf("Read error = %v, want refused %t", err, tc.refused)
			}
		})
	}
}
