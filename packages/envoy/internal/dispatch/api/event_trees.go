package api

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const eventPayloadPrefix = "payload"

func attachEventTrees(events []model.Event, reader *displayTreeReader) {
	if reader == nil {
		return
	}
	for index := range events {
		event := &events[index]
		eventPayloadTexts(events[index], func(path, text string, mode pmdoc.DisplayMode) {
			reader.into(mode, func(tree json.RawMessage) {
				if event.Trees == nil {
					event.Trees = make(map[string]json.RawMessage, 1)
				}
				event.Trees[path] = tree
			}, text)
		})
	}
}

func eventDisplayTrees(event model.Event) map[string]json.RawMessage {
	reader := builtDisplayTrees(true)
	events := []model.Event{event}
	attachEventTrees(events, reader)
	reader.resolve()
	return events[0].Trees
}

func eventPayloadTexts(event model.Event, visit func(path, text string, mode pmdoc.DisplayMode)) {
	ask := strings.HasPrefix(event.Type, "ask.")
	if !ask && !eventTypeHoldsBody(event.Type) {
		return
	}
	payload := eventPayloadJSON(event)
	if payload == nil {
		return
	}
	if ask {
		askEventPayloadTexts(payload, visit)
		return
	}
	texts := eventPostTextsOf(payload, !strings.HasPrefix(event.Type, "message."))
	visitText(visit, pmdoc.DisplayBody, eventPayloadPrefix, "body", texts.body)
	visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix, "ask_question", texts.askQuestion)
	visitText(visit, pmdoc.DisplayBody, eventPayloadPrefix+".suggestion", "replace_with", texts.suggestion.ReplaceWith)
}

func eventTypeHoldsBody(eventType string) bool {
	return strings.HasPrefix(eventType, "comment.") ||
		strings.HasPrefix(eventType, "message.") ||
		strings.HasPrefix(eventType, "suggestion.")
}

type askEventTexts struct {
	model.Ask
	Body           string                 `json:"body"`
	Previous       *model.AskEditPrevious `json:"previous"`
	PreviousAnswer *model.AskAnswer       `json:"previous_answer"`
}

func askEventPayloadTexts(raw json.RawMessage, visit func(path, text string, mode pmdoc.DisplayMode)) {
	var payload askEventTexts
	_ = json.Unmarshal(raw, &payload)
	visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix, "body", payload.Body)
	visitAskContentTexts(visit, eventPayloadPrefix, texttrees.AskContentOf(payload.Ask))
	if rewrite := payload.Rewrite; rewrite != nil {
		const original = eventPayloadPrefix + ".rewrite.original"
		visitText(visit, pmdoc.DisplayLatest, original, "body", rewrite.Original.Body)
		visitAskContentTexts(visit, original, texttrees.AskContent{Options: rewrite.Original.Options})
	}
	if payload.Previous != nil {
		visitAskContentTexts(
			visit, eventPayloadPrefix+".previous", texttrees.AskEditPreviousContent(*payload.Previous),
		)
	}
	if previous := payload.PreviousAnswer; previous != nil {
		if previous.Text != nil {
			visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix+".previous_answer", "text", *previous.Text)
		}
		for index, label := range previous.Selected {
			visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix+".previous_answer.selected", strconv.Itoa(index), label)
		}
	}
}

func visitAskContentTexts(visit func(path, text string, mode pmdoc.DisplayMode), path string, content texttrees.AskContent) {
	texttrees.VisitAskTexts(content, func(text texttrees.AskText) { visit(text.Path(path), text.Text, pmdoc.DisplayLatest) })
}

func visitText(visit func(path, text string, mode pmdoc.DisplayMode), mode pmdoc.DisplayMode, path, name, text string) {
	if text == "" {
		return
	}
	visit(path+"."+name, text, mode)
}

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

const (
	quotedBodyName        = `"body"`
	quotedAskQuestionName = `"ask_question"`
	quotedSuggestionName  = `"suggestion"`
)

type eventPostTexts struct {
	body, askQuestion string
	suggestion        model.Suggestion
}

func eventPostTextsOf(raw json.RawMessage, comment bool) eventPostTexts {
	var texts eventPostTexts
	scanner, held := eventPayloadScanners.Get().(*eventPayloadScanner)
	if !held {
		scanner = &eventPayloadScanner{}
		scanner.decoder = jsontext.NewDecoder(&scanner.reader)
	}
	defer eventPayloadScanners.Put(scanner)
	scanner.reader.Reset(raw)
	scanner.decoder.Reset(&scanner.reader)
	if scanner.decoder.PeekKind() != '{' {
		return texts
	}
	if _, err := scanner.decoder.ReadToken(); err != nil {
		return texts
	}
	foundBody, foundQuestion, foundSuggestion := false, !comment, !comment
	for scanner.decoder.PeekKind() == '"' && (!foundBody || !foundQuestion || !foundSuggestion) {
		name, err := scanner.decoder.ReadValue()
		if err != nil {
			return texts
		}
		var into any
		switch {
		case string(name) == quotedBodyName:
			into, foundBody = &texts.body, true
		case comment && string(name) == quotedAskQuestionName:
			into, foundQuestion = &texts.askQuestion, true
		case comment && string(name) == quotedSuggestionName:
			into, foundSuggestion = &texts.suggestion, true
		default:
			if err := scanner.decoder.SkipValue(); err != nil {
				return texts
			}
			continue
		}
		value, err := scanner.decoder.ReadValue()
		if err != nil {
			return texts
		}
		_ = json.Unmarshal(value, into)
	}
	return texts
}

type eventPayloadScanner struct {
	reader  bytes.Reader
	decoder *jsontext.Decoder
}

var eventPayloadScanners sync.Pool
