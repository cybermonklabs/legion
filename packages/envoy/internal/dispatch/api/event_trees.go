package api

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// eventPayloadPrefix opens every key of an event's trees map: the path of the text the tree was
// read from, rooted at the envelope, so a reader finds a tree by the field it belongs to
// ("payload.body", "payload.options.0.label").
const eventPayloadPrefix = "payload"

// attachEventTrees registers the trees of every listed event with the request's reader, which
// fills them when it resolves. The REST event lists carry them only under the header, so a
// caller that asked for none has no reader and nothing is read; a /ws/live frame always carries
// them, since a browser can set no header on a socket (liveEventFrame).
//
// Each payload is read for its texts once. The texts, their sums, the one query of their stored
// trees and the reading of what that query did not answer all belong to the reader, so nothing
// here walks a payload a second time and no text is hashed twice. Each text is registered in the
// mode eventPayloadTexts names for it, the one the publish path stores it in
// (storeEventDisplayTrees), rather than in the reader's: a comment's, a suggestion's or a
// message's body in the body mode its own row's tree is read in (shapedComment.shape), and every
// other text in the latest mode. A block ask's question and options draw from its document's
// block as an ask read draws them (displayTreeReader.blockAsk), and the question a reply's event
// carries in its ask's grammar (displayTreeReader.askText).
func attachEventTrees(events []model.Event, reader *displayTreeReader) {
	if reader == nil {
		return
	}
	for index := range events {
		event := &events[index]
		assign := func(path string) func(json.RawMessage) {
			return func(tree json.RawMessage) {
				if event.Trees == nil {
					event.Trees = make(map[string]json.RawMessage, 1)
				}
				event.Trees[path] = tree
			}
		}
		shown := func(text eventText) blockAskText {
			if !text.shown {
				return blockAskText{text: text.text}
			}
			return blockAskText{text: text.text, assign: assign(text.path)}
		}
		eventPayloadTexts(events[index], eventTextSink{
			text: func(path, text string, mode pmdoc.DisplayMode, grammar pmdoc.DisplayGrammar) {
				reader.intoGrammar(mode, assign(path), text, grammar)
			},
			askText: func(path, askID, text string) {
				reader.askText(pmdoc.DisplayLatest, askID, text, assign(path))
			},
			blockAsk: func(artifactID *string, blockID string, question eventText, options []eventOption) {
				shownOptions := make([]blockAskOption, len(options))
				for index, option := range options {
					shownOptions[index] = blockAskOption{label: shown(option.label), description: shown(option.description)}
				}
				reader.blockAsk(pmdoc.DisplayLatest, artifactID, blockID, shown(question), shownOptions)
			},
			chosen: func(askID string, block bool, answer model.AskAnswer, paths []string) {
				reader.chosenLabels(pmdoc.DisplayLatest, askID, block, answer, func(index int, tree json.RawMessage) {
					if paths[index] != "" {
						assign(paths[index])(tree)
					}
				})
			},
		})
	}
}

// eventDisplayTrees is the display tree of every stored text one event's payload carries, keyed
// by that text's path: the body a comment or a message event carries, the question of the ask a
// comment event replies to, and an ask event's question, options, answer text and resolution
// reason, the question and options an edit replaced and the text and chosen labels of the answer
// a change replaced among them. Chosen labels come from immutable answer sources; the other
// texts come from the payload fields visited by eventPayloadTexts.
//
// The live encoder supplies a source-backed reader only after the event's transaction committed.
//
// The map is made on the first text there is a tree for, so an event with no text, and one whose
// every text failed to encode, answers nil and costs no map.
func eventDisplayTrees(event model.Event, reader *displayTreeReader) (map[string]json.RawMessage, error) {
	events := []model.Event{event}
	attachEventTrees(events, reader)
	if err := reader.resolve(); err != nil {
		return nil, err
	}
	return events[0].Trees, nil
}

// eventTextSink is what a walk of one event's payload texts calls (eventPayloadTexts): text for
// each stored text with the mode and the grammar it is read in, askText for the question of the
// ask a reply's event carries, whose grammar turns on whether that ask is a block ask, blockAsk
// for a block ask's question and options, whose trees its document's block can give
// (displayTreeReader.blockAsk), and chosen for each answer whose labels the payload carries, with
// the path of each selected slot's tree and whether its ask is a block ask.
type eventTextSink struct {
	text     func(path, text string, mode pmdoc.DisplayMode, grammar pmdoc.DisplayGrammar)
	askText  func(path, askID, text string)
	blockAsk func(artifactID *string, blockID string, question eventText, options []eventOption)
	chosen   func(askID string, block bool, answer model.AskAnswer, paths []string)
}

// eventText is one text of a block ask's event at path, the latest mode's; shown is false for one
// whose tree another text gives (a chosen label's option, whose tree is the answer's), which
// blockAsk still compares with its document.
type eventText struct {
	path, text string
	shown      bool
}

// eventOption is one option of a block ask's event: its label and description.
type eventOption struct {
	label, description eventText
}

// eventPayloadTexts walks every stored text the event's payload carries into sink, under that
// text's path rooted at the envelope: the body a comment or a message event carries, the
// question of the ask a comment event replies to (`ask_question`, model.CommentEventPayload),
// and an ask event's question, options, answer text and resolution reason, the question and
// options an edit replaced and the text and chosen labels of the answer a change replaced among
// them. A payload is read as the JSON it is rather than as its Go type, because a read serves it
// as the database stored it (readEvents) and a publish as the type the write built, and both have
// to answer the same keys.
//
// mode is the display mode the text is read and stored in: the body of a comment, a suggestion or
// a message in the body mode (pmdoc.DisplayBody) as that post's own row is, so its HTML comments
// draw as nothing, and every other text - an ask's, the question a comment replies to - in the
// latest mode.
//
// The event's type says which fields can hold a text, and only those are read: the whole payload
// of a feed's event is several times the size of its body, and a decode of all of it -
// generically, as a map of raw members - was the warm read's largest cost. An event of a type
// that can hold no stored text is not read at all. A field the payload does not hold, or holds as
// null or as anything but a string, is read as the empty string, which is no text: it is never
// visited. sink.chosen takes each answer whose labels the payload carries in place of text, with
// the path of each selected slot's tree: an option's label for the current answer, empty where no
// option of the payload carries it, and the slot itself for the answer a change replaced.
func eventPayloadTexts(event model.Event, sink eventTextSink) {
	ask := strings.HasPrefix(event.Type, "ask.")
	if !ask && !eventTypeHoldsBody(event.Type) {
		return
	}
	payload := eventPayloadJSON(event)
	if payload == nil {
		return
	}
	if ask {
		askEventPayloadTexts(payload, sink)
		return
	}
	question := !strings.HasPrefix(event.Type, "message.")
	body, askID, askQuestion := eventBodyTexts(payload, question)
	if body != "" {
		sink.text(eventPayloadPrefix+".body", body, pmdoc.DisplayBody, pmdoc.DisplayGrammarNow())
	}
	switch {
	case askQuestion == "":
	case askID == "":
		// A question no ask id stands beside names no ask to read the grammar of.
		sink.text(eventPayloadPrefix+".ask_question", askQuestion, pmdoc.DisplayLatest, pmdoc.DisplayGrammarNow())
	default:
		sink.askText(eventPayloadPrefix+".ask_question", askID, askQuestion)
	}
}

// eventTypeHoldsBody reports whether an event of this type can carry a stored body. The comment
// and suggestion events carry the comment itself (model.CommentEventPayload), with the question
// of the ask it replies to, and the message events the message (model.MessageEventPayload);
// those are the only payloads Dispatch appends that hold markdown outside an ask's, so an event
// of any other type - an issue update, a child's status, a document version - carries no stored
// text and no tree.
func eventTypeHoldsBody(eventType string) bool {
	return strings.HasPrefix(eventType, "comment.") ||
		strings.HasPrefix(eventType, "message.") ||
		strings.HasPrefix(eventType, "suggestion.")
}

// askEventTexts is every stored text an ask event's payload can hold: the ask's own
// (model.Ask), the content an edit replaced (`previous`), the answer an edit or a second answer
// superseded (`previous_answer`), and a body, which no ask payload carries today and which is
// read here so that one that gains it answers the same key every other event's body answers.
//
// The payload is decoded into the model types a write publishes rather than into mirrors of
// them, so that the one walk of an ask's texts (texttrees.VisitAskTexts) answers here exactly
// what it answers a read shape and the background fill: a text a mirror had not been given
// would be a key this path never answered and a tree no reader of the feed takes.
type askEventTexts struct {
	model.Ask
	Body            string                 `json:"body"`
	Previous        *model.AskEditPrevious `json:"previous"`
	PreviousSources *model.AskEditSources  `json:"previous_sources"`
	PreviousAnswer  *model.AskAnswer       `json:"previous_answer"`
}

// askEventPayloadTexts visits the stored texts of an ask event: the ask's own, the ones an edit
// replaced, and the superseded answer's. An ask event is a handful of a feed's events where a
// comment is hundreds of them, and its texts stand in five places, so its payload is decoded in
// one pass into the fields that can hold one rather than scanned for each.
//
// The superseded answer's labels stand under `payload.previous_answer.selected.<n>`, which the
// Activity tab's `was:` line draws: such a label can name an option the ask no longer holds, so
// no option's tree in the same payload stands for it. The current answer's labels take the path
// of the option each one names, the tab's drawing of the chosen option. Both read the rendering
// their own answer stored, else the label's own text (chosen).
//
// A block ask's question and options are its block's flat text, which sink.blockAsk takes, and
// the question and options an edit of it replaced draw from the sources the edit kept, else as
// flat text (editPreviousText). Its answer's text and its resolution's reason are a request's own.
//
// A payload no text can be read from - one that is not a JSON object, which no payload Dispatch
// appends is - decodes to no texts, and a field of an unexpected type is left as it stood, which
// for a text is the empty string and is visited for nothing: a malformed field costs its own
// tree and no other's. That is what the decode's error says, and why it is not read.
//
// Every text here is an ask's and is visited in the latest mode an ask's texts are read in
// everywhere, the `body` member included: no ask payload carries one, and the body mode is for the
// posts that do (eventPayloadTexts).
func askEventPayloadTexts(raw json.RawMessage, sink eventTextSink) {
	var payload askEventTexts
	_ = json.Unmarshal(raw, &payload)
	block := payload.InBlock()
	var paths []string
	if payload.Answer != nil && len(payload.Answer.Selected) > 0 {
		paths = make([]string, len(payload.Answer.Selected))
		for index, label := range payload.Answer.Selected {
			for optionIndex, option := range payload.Options {
				if option.Label == label {
					paths[index] = eventPayloadPrefix + ".options." + strconv.Itoa(optionIndex) + ".label"
					break
				}
			}
		}
		sink.chosen(payload.ID, block, *payload.Answer, paths)
	}
	if payload.Body != "" {
		sink.text(eventPayloadPrefix+".body", payload.Body, pmdoc.DisplayLatest, pmdoc.DisplayGrammarNow())
	}
	var question eventText
	var options []eventOption
	if block {
		options = make([]eventOption, len(payload.Options))
	}
	texttrees.VisitAskTexts(texttrees.AskContentOf(payload.Ask), func(text texttrees.AskText) {
		path := text.Path(eventPayloadPrefix)
		shown := !slices.Contains(paths, path)
		switch {
		case !block || text.Field == texttrees.AskAnswerText || text.Field == texttrees.AskResolutionReasonText:
			if shown {
				sink.text(path, text.Text, pmdoc.DisplayLatest, pmdoc.DisplayGrammarNow())
			}
		case text.Field == texttrees.AskQuestionText:
			question = eventText{path: path, text: text.Text, shown: shown}
		case text.Field == texttrees.AskOptionLabelText:
			options[text.Option].label = eventText{path: path, text: text.Text, shown: shown}
		case text.Field == texttrees.AskOptionDescriptionText:
			options[text.Option].description = eventText{path: path, text: text.Text, shown: shown}
		}
	})
	if block {
		var artifactID *string
		if payload.BlockArtifact != nil {
			artifactID = &payload.BlockArtifact.ID
		}
		sink.blockAsk(artifactID, *payload.BlockID, question, options)
	}
	if payload.Previous != nil {
		texttrees.VisitAskTexts(texttrees.AskEditPreviousContent(*payload.Previous), func(text texttrees.AskText) {
			markdown, grammar := editPreviousText(text, payload.PreviousSources, block)
			sink.text(text.Path(eventPayloadPrefix+".previous"), markdown, pmdoc.DisplayLatest, grammar)
		})
	}
	if previous := payload.PreviousAnswer; previous != nil {
		if previous.Text != nil && *previous.Text != "" {
			sink.text(eventPayloadPrefix+".previous_answer.text", *previous.Text, pmdoc.DisplayLatest, pmdoc.DisplayGrammarNow())
		}
		if len(previous.Selected) > 0 {
			paths := make([]string, len(previous.Selected))
			for index := range paths {
				paths[index] = eventPayloadPrefix + ".previous_answer.selected." + strconv.Itoa(index)
			}
			sink.chosen(payload.ID, block, *previous, paths)
		}
	}
}

// eventPayloadJSON is the event's payload as JSON, whatever it is held as: the JSON the database
// returned, or the typed value a write published, which is encoded here. It answers nil where
// that encoding failed, which leaves the event without trees.
func eventPayloadJSON(event model.Event) json.RawMessage {
	if raw, held := event.Payload.(json.RawMessage); held {
		return raw
	}
	encoded, err := json.Marshal(event.Payload)
	if err != nil {
		slog.Warn("dispatch: event payload encoding failed", "type", event.Type, "error", err)
		return nil
	}
	return encoded
}

// quotedBodyName, quotedAskIDName and quotedAskQuestionName are the members a comment's or a
// message's text, the id of the ask a comment replies to and that ask's question stand in, as the
// payload writes them: the scan below compares a member's name against these bytes, which costs
// it no string of its own. Neither Postgres's jsonb nor Go's encoder writes an escape in a name of
// ASCII letters and underscores, so they are the same bytes wherever the member is there at all.
const (
	quotedBodyName        = `"body"`
	quotedAskIDName       = `"ask_id"`
	quotedAskQuestionName = `"ask_question"`
)

// eventBodyTexts is the text the payload's body member holds and, when question is set, the
// id and the question its ask_id and ask_question members hold, each the empty string where the
// payload holds none. It reads the payload only as far as it must: a message's, which holds no
// question, as far as its body, and a comment's as far as all three, so a comment that replies to
// no ask is read to its end. Every member read past is skipped as bytes, never decoded, so even
// that read allocates nothing but the texts. The order the members stand in is not relied on:
// Postgres's jsonb puts them by the length of their names, a write's type by its fields, and a
// map's encoding by name.
func eventBodyTexts(raw json.RawMessage, question bool) (body, askID, askQuestion string) {
	scanner, held := eventPayloadScanners.Get().(*eventPayloadScanner)
	if !held {
		scanner = &eventPayloadScanner{}
		scanner.decoder = jsontext.NewDecoder(&scanner.reader)
	}
	defer eventPayloadScanners.Put(scanner)
	scanner.reader.Reset(raw)
	scanner.decoder.Reset(&scanner.reader)
	// A payload that is not a JSON object - no payload Dispatch appends is anything else - holds
	// no member at all, and the opening brace is read past so the members follow.
	if scanner.decoder.PeekKind() != '{' {
		return "", "", ""
	}
	if _, err := scanner.decoder.ReadToken(); err != nil {
		return "", "", ""
	}
	foundBody, foundAsk, foundQuestion := false, !question, !question
	for scanner.decoder.PeekKind() == '"' && !(foundBody && foundAsk && foundQuestion) {
		name, err := scanner.decoder.ReadValue()
		if err != nil {
			return body, askID, askQuestion
		}
		var into *string
		switch {
		case string(name) == quotedBodyName:
			into, foundBody = &body, true
		case question && string(name) == quotedAskIDName:
			into, foundAsk = &askID, true
		case question && string(name) == quotedAskQuestionName:
			into, foundQuestion = &askQuestion, true
		default:
			if err := scanner.decoder.SkipValue(); err != nil {
				return body, askID, askQuestion
			}
			continue
		}
		value, err := scanner.decoder.ReadValue()
		if err != nil {
			return body, askID, askQuestion
		}
		// A member of an unexpected type is read as no text, and the scan goes on to the others.
		_ = json.Unmarshal(value, into)
	}
	return body, askID, askQuestion
}

// eventPayloadScanner reads one payload's members in the order they stand, far enough to answer
// for the one wanted. The decoder and the reader under it are kept between events because a feed
// reads one for every event it answers, and each would otherwise allocate a buffer the size of
// the payload it read.
type eventPayloadScanner struct {
	reader  bytes.Reader
	decoder *jsontext.Decoder
}

// eventPayloadScanners holds those scanners between reads.
var eventPayloadScanners sync.Pool
