package core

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

type eventTextVisit = func(path, text string, mode pmdoc.DisplayMode)

func eventPayloadTexts(event model.Event, visit eventTextVisit) {
	read := eventTextsReader(event)
	if read == nil {
		return
	}
	if payload := eventPayloadJSON(event); payload != nil {
		read(payload, visit)
	}
}

func eventTextsReader(event model.Event) func(raw json.RawMessage, visit eventTextVisit) {
	switch event.Type {
	case "artifact.approved", "artifact.changes_requested":
		return reviewEventPayloadTexts
	case "artifact.renamed":
		return renameEventPayloadTexts
	case "issue.created", "issue.updated", "issue.closed":
		return issueEventPayloadTexts
	case model.PlanRecordedEventType:
		return planEventPayloadTexts
	case model.NodeChangedEventType:
		return nodeEventPayloadTexts
	}
	switch family, _, _ := strings.Cut(event.Type, "."); family {
	case "ask":
		return func(raw json.RawMessage, visit eventTextVisit) { askEventPayloadTexts(event, raw, visit) }
	case "comment", "suggestion":
		return commentEventPayloadTexts
	case "message":
		return messageEventPayloadTexts
	}
	return nil
}

func reviewEventPayloadTexts(raw json.RawMessage, visit eventTextVisit) {
	var payload model.ArtifactReviewEventPayload
	_ = json.Unmarshal(raw, &payload)
	visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix, "reason", Deref(payload.Reason))
}

func renameEventPayloadTexts(raw json.RawMessage, visit eventTextVisit) {
	var payload model.ArtifactRenamedEventPayload
	_ = json.Unmarshal(raw, &payload)
	if approval := payload.Artifact.Approval; approval != nil {
		visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix+".artifact.approval", "reason", Deref(approval.Reason))
	}
}

func issueEventPayloadTexts(raw json.RawMessage, visit eventTextVisit) {
	var payload model.IssueEventPayload
	_ = json.Unmarshal(raw, &payload)
	visitText(visit, pmdoc.DisplayBody, eventPayloadPrefix, "reason", Deref(payload.Reason))
	visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix+".components", "reason", Deref(payload.Components.Reason))
}

func planEventPayloadTexts(raw json.RawMessage, visit eventTextVisit) {
	var payload model.PlanRecordedEventPayload
	_ = json.Unmarshal(raw, &payload)
	for index, task := range payload.Tasks {
		at := eventPayloadPrefix + ".tasks." + strconv.Itoa(index)
		visitText(visit, pmdoc.DisplayLatest, at, "text", task.Text)
		visitText(visit, pmdoc.DisplayLatest, at, "role_prompt", Deref(task.RolePrompt))
	}
}

func nodeEventPayloadTexts(raw json.RawMessage, visit eventTextVisit) {
	var payload model.NodeChangedEventPayload
	_ = json.Unmarshal(raw, &payload)
	for index, node := range payload.Nodes {
		visitText(visit, texttrees.ModeOfKind(node.Kind), eventPayloadPrefix+".nodes."+strconv.Itoa(index), "text", node.Text)
	}
}

func commentEventPayloadTexts(raw json.RawMessage, visit eventTextVisit) {
	texts := eventPostTextsOf(raw, true)
	visitText(visit, pmdoc.DisplayBody, eventPayloadPrefix, "body", texts.body)
	visitText(visit, pmdoc.DisplayLatest, eventPayloadPrefix, "ask_question", texts.askQuestion)
	visitText(visit, pmdoc.DisplayBody, eventPayloadPrefix+".suggestion", "replace_with", texts.suggestion.ReplaceWith)
	visitReplyBlockText(visit, texts.replyBlock)
}

func messageEventPayloadTexts(raw json.RawMessage, visit eventTextVisit) {
	texts := eventPostTextsOf(raw, false)
	visitText(visit, pmdoc.DisplayBody, eventPayloadPrefix, "body", texts.body)
	quoted := texts.replyBody
	if texts.replyBlock != nil {
		quoted = pmdoc.PieceMarkdown(quoted)
	}
	visitText(visit, pmdoc.DisplayBody, eventPayloadPrefix, "reply_body", quoted)
	visitReplyBlockText(visit, texts.replyBlock)
}

func visitReplyBlockText(visit eventTextVisit, block *model.ReplyBlock) {
	if block == nil {
		return
	}
	excerpt, mode := texttrees.ReplyBlockMarkdown(*block)
	visitText(visit, mode, eventPayloadPrefix+".reply_block", "text", excerpt)
}

func askEventPayloadTexts(event model.Event, raw json.RawMessage, visit eventTextVisit) {
	var err error
	if event.Payload, err = model.DecodeEventPayload(event.Type, raw); err != nil {
		slog.Warn("dispatch: read the texts of an event payload", "event_id", event.ID, "event_type", event.Type, "error", err)
		return
	}
	if ask, held := model.AskOf(event); held {
		visitAskContentTexts(visit, eventPayloadPrefix, texttrees.AskContentOf(ask))
		if ask.Answer != nil {
			visitSelectedLabels(visit, eventPayloadPrefix+".answer", ask.Answer.Selected)
		}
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
		visitRecordedAnswerTexts(visit, eventPayloadPrefix+".previous_answer", payload.PreviousAnswer)
	case model.AskOpenedEventPayload:
		visitRecordedAnswerTexts(visit, eventPayloadPrefix+".withdrawn_answer", payload.WithdrawnAnswer)
	}
}

func visitRecordedAnswerTexts(visit eventTextVisit, path string, answer *model.AskAnswer) {
	if answer == nil {
		return
	}
	if answer.Text != nil {
		visitText(visit, pmdoc.DisplayLatest, path, "text", *answer.Text)
	}
	visitSelectedLabels(visit, path, answer.Selected)
}

func visitSelectedLabels(visit eventTextVisit, path string, selected []string) {
	for index, label := range selected {
		visitText(visit, pmdoc.DisplayLatest, path+".selected", strconv.Itoa(index), label)
	}
}

func visitRewriteTexts(visit eventTextVisit, original model.TextWording) {
	const path = eventPayloadPrefix + ".rewrite.original"
	visitText(visit, pmdoc.DisplayLatest, path, "body", original.Body)
	visitAskContentTexts(visit, path, texttrees.AskContent{Options: original.Options})
}

func visitAskContentTexts(visit eventTextVisit, path string, content texttrees.AskContent) {
	texttrees.VisitAskTexts(content, func(text texttrees.AskText) { visit(text.Path(path), text.Text, pmdoc.DisplayLatest) })
}

func visitText(visit eventTextVisit, mode pmdoc.DisplayMode, path, name, text string) {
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
	quotedReplyBodyName   = `"reply_body"`
	quotedReplyBlockName  = `"reply_block"`
)

type eventPostTexts struct {
	body, askQuestion, replyBody string
	suggestion                   model.Suggestion
	replyBlock                   *model.ReplyBlock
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
	foundBody, foundReplyBlock, foundReplyBody := false, false, comment
	foundQuestion, foundSuggestion := !comment, !comment
	for scanner.decoder.PeekKind() == '"' &&
		(!foundBody || !foundReplyBlock || !foundReplyBody || !foundQuestion || !foundSuggestion) {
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
		case string(name) == quotedReplyBlockName:
			into, foundReplyBlock = &texts.replyBlock, true
		case !comment && string(name) == quotedReplyBodyName:
			into, foundReplyBody = &texts.replyBody, true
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
