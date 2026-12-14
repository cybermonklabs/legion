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
// other text in the latest mode.
func attachEventTrees(events []model.Event, reader *displayTreeReader) {
	if reader == nil {
		return
	}
	for index := range events {
		event := &events[index]
		assign := func(path string, tree json.RawMessage) {
			if event.Trees == nil {
				event.Trees = make(map[string]json.RawMessage, 1)
			}
			event.Trees[path] = tree
		}
		eventPayloadTexts(events[index], func(path, text string, mode pmdoc.DisplayMode) {
			reader.into(mode, func(tree json.RawMessage) { assign(path, tree) }, text)
		}, func(askID string, answer model.AskAnswer, paths []string) {
			reader.chosenLabels(pmdoc.DisplayLatest, askID, answer, func(index int, tree json.RawMessage) {
				if paths[index] != "" {
					assign(paths[index], tree)
				}
			})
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

// eventPayloadTexts calls visit for every stored text the event's payload carries, under that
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
// visited. chosen takes each answer whose labels the payload carries in place of visit, with the
// path of each selected slot's tree: an option's label for the current answer, empty where no
// option of the payload carries it, and the slot itself for the answer a change replaced.
func eventPayloadTexts(event model.Event, visit func(path, text string, mode pmdoc.DisplayMode), chosen func(string, model.AskAnswer, []string)) {
	ask := strings.HasPrefix(event.Type, "ask.")
	if !ask && !eventTypeHoldsBody(event.Type) {
		return
	}
	payload := eventPayloadJSON(event)
	if payload == nil {
		return
	}
	if ask {
		askEventPayloadTexts(payload, visit, chosen)
		return
	}
	question := !strings.HasPrefix(event.Type, "message.")
	body, askQuestion := eventBodyTexts(payload, question)
	visitText(visit, pmdoc.DisplayBody, eventPayloadPrefix, "body", body)
	visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix, "ask_question", askQuestion)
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
	Body           string                 `json:"body"`
	Previous       *model.AskEditPrevious `json:"previous"`
	PreviousAnswer *model.AskAnswer       `json:"previous_answer"`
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
// A payload no text can be read from - one that is not a JSON object, which no payload Dispatch
// appends is - decodes to no texts, and a field of an unexpected type is left as it stood, which
// for a text is the empty string and is visited for nothing: a malformed field costs its own
// tree and no other's. That is what the decode's error says, and why it is not read.
//
// Every text here is an ask's and is visited in the latest mode an ask's texts are read in
// everywhere, the `body` member included: no ask payload carries one, and the body mode is for the
// posts that do (eventPayloadTexts).
func askEventPayloadTexts(raw json.RawMessage, visit func(path, text string, mode pmdoc.DisplayMode), chosen func(string, model.AskAnswer, []string)) {
	var payload askEventTexts
	_ = json.Unmarshal(raw, &payload)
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
		chosen(payload.ID, *payload.Answer, paths)
	}
	visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix, "body", payload.Body)
	visitAskContentTexts(func(path, text string, mode pmdoc.DisplayMode) {
		if !slices.Contains(paths, path) {
			visit(path, text, mode)
		}
	}, eventPayloadPrefix, texttrees.AskContentOf(payload.Ask))
	if payload.Previous != nil {
		visitAskContentTexts(
			visit, eventPayloadPrefix+".previous", texttrees.AskEditPreviousContent(*payload.Previous),
		)
	}
	if previous := payload.PreviousAnswer; previous != nil {
		if previous.Text != nil {
			visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix+".previous_answer", "text", *previous.Text)
		}
		if len(previous.Selected) > 0 {
			paths := make([]string, len(previous.Selected))
			for index := range paths {
				paths[index] = eventPayloadPrefix + ".previous_answer.selected." + strconv.Itoa(index)
			}
			chosen(payload.ID, *previous, paths)
		}
	}
}

// visitAskContentTexts visits the texts of one ask-shaped object standing at path, each under
// the path its field answers by (texttrees.AskText.Path) and in the latest mode.
func visitAskContentTexts(visit func(path, text string, mode pmdoc.DisplayMode), path string, content texttrees.AskContent) {
	texttrees.VisitAskTexts(content, func(text texttrees.AskText) { visit(text.Path(path), text.Text, pmdoc.DisplayLatest) })
}

// visitText visits text under "<path>.<name>" in mode, where there is something in it. A field
// the payload does not hold, or holds as null or as anything but a string, decoded to the empty
// string, which has no tree to read or store.
func visitText(visit func(path, text string, mode pmdoc.DisplayMode), mode pmdoc.DisplayMode, path, name, text string) {
	if text == "" {
		return
	}
	visit(path+"."+name, text, mode)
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

// quotedBodyName and quotedAskQuestionName are the members a comment's or a message's text and
// the question of the ask a comment replies to stand in, as the payload writes them: the scan
// below compares a member's name against these bytes, which costs it no string of its own.
// Neither Postgres's jsonb nor Go's encoder writes an escape in a name of ASCII letters and
// underscores, so the two are the same bytes wherever the member is there at all.
const (
	quotedBodyName        = `"body"`
	quotedAskQuestionName = `"ask_question"`
)

// eventBodyTexts is the text the payload's body member holds and, when question is set, the
// text its ask_question member holds, each the empty string where the payload holds none. It
// reads the payload only as far as it must: a message's, which holds no question, as far as its
// body, and a comment's as far as both, so a comment that replies to no ask is read to its end.
// Every member read past is skipped as bytes, never decoded, so even that read allocates nothing
// but the two texts. The order the members stand in is not relied on: Postgres's jsonb puts them
// by the length of their names, a write's type by its fields, and a map's encoding by name.
func eventBodyTexts(raw json.RawMessage, question bool) (body, askQuestion string) {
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
		return "", ""
	}
	if _, err := scanner.decoder.ReadToken(); err != nil {
		return "", ""
	}
	foundBody, foundQuestion := false, !question
	for scanner.decoder.PeekKind() == '"' && !(foundBody && foundQuestion) {
		name, err := scanner.decoder.ReadValue()
		if err != nil {
			return body, askQuestion
		}
		var into *string
		switch {
		case string(name) == quotedBodyName:
			into, foundBody = &body, true
		case question && string(name) == quotedAskQuestionName:
			into, foundQuestion = &askQuestion, true
		default:
			if err := scanner.decoder.SkipValue(); err != nil {
				return body, askQuestion
			}
			continue
		}
		value, err := scanner.decoder.ReadValue()
		if err != nil {
			return body, askQuestion
		}
		// A member of an unexpected type is read as no text, and the scan goes on to the other.
		_ = json.Unmarshal(value, into)
	}
	return body, askQuestion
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
