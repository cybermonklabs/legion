package core

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

const eventPayloadPrefix = "payload"

func AttachEventTrees(events []model.Event, reader *texttrees.Reader) {
	if reader == nil {
		return
	}
	for index := range events {
		event := &events[index]
		eventPayloadTexts(events[index], func(path, text string, mode pmdoc.DisplayMode) {
			reader.Into(mode, func(tree json.RawMessage) {
				if event.Trees == nil {
					event.Trees = make(map[string]json.RawMessage, 1)
				}
				event.Trees[path] = tree
			}, text)
		})
	}
}

func eventDisplayTrees(event model.Event) map[string]json.RawMessage {
	reader := texttrees.Built(true)
	events := []model.Event{event}
	AttachEventTrees(events, reader)
	reader.Resolve()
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
		askEventPayloadTexts(event, payload, visit)
		return
	}
	question := !strings.HasPrefix(event.Type, "message.")
	body, askQuestion := eventBodyTexts(payload, question)
	visitText(visit, pmdoc.DisplayBody, eventPayloadPrefix, "body", body)
	visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix, "ask_question", askQuestion)
}

func eventTypeHoldsBody(eventType string) bool {
	return strings.HasPrefix(eventType, "comment.") ||
		strings.HasPrefix(eventType, "message.") ||
		strings.HasPrefix(eventType, "suggestion.")
}

func askEventPayloadTexts(event model.Event, raw json.RawMessage, visit func(path, text string, mode pmdoc.DisplayMode)) {
	var err error
	if event.Payload, err = model.DecodeEventPayload(event.Type, raw); err != nil {
		slog.Warn("dispatch: read the texts of an event payload", "event_id", event.ID, "event_type", event.Type, "error", err)
		return
	}
	if ask, held := model.AskOf(event); held {
		visitAskContentTexts(visit, eventPayloadPrefix, texttrees.AskContentOf(ask))
	}
	switch payload := model.DecodedEventPayload(event).(type) {
	case model.AskRewriteEventPayload:
		visitRewriteTexts(visit, payload.Rewrite.Original)
	case model.AskEditEventPayload:
		if payload.Rewrite != nil && payload.Rewrite.Original != nil {
			visitRewriteTexts(visit, *payload.Rewrite.Original)
		}
		visitAskContentTexts(
			visit, eventPayloadPrefix+".previous", texttrees.AskEditPreviousContent(payload.Previous),
		)
	case model.AskAnsweredEventPayload:
		previous := payload.PreviousAnswer
		if previous == nil {
			return
		}
		if previous.Text != nil {
			visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix+".previous_answer", "text", *previous.Text)
		}
		for index, label := range previous.Selected {
			visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix+".previous_answer.selected", strconv.Itoa(index), label)
		}
	}
}

func visitRewriteTexts(visit func(path, text string, mode pmdoc.DisplayMode), original model.TextWording) {
	const path = eventPayloadPrefix + ".rewrite.original"
	visitText(visit, pmdoc.DisplayLatest, path, "body", original.Body)
	visitAskContentTexts(visit, path, texttrees.AskContent{Options: original.Options})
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
)

func eventBodyTexts(raw json.RawMessage, question bool) (body, askQuestion string) {
	scanner, held := eventPayloadScanners.Get().(*eventPayloadScanner)
	if !held {
		scanner = &eventPayloadScanner{}
		scanner.decoder = jsontext.NewDecoder(&scanner.reader)
	}
	defer eventPayloadScanners.Put(scanner)
	scanner.reader.Reset(raw)
	scanner.decoder.Reset(&scanner.reader)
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
		_ = json.Unmarshal(value, into)
	}
	return body, askQuestion
}

type eventPayloadScanner struct {
	reader  bytes.Reader
	decoder *jsontext.Decoder
}

var eventPayloadScanners sync.Pool
