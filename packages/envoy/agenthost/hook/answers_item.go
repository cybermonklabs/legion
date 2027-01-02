package hook

import (
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func answersNotAFunction(expression, call string, value any) error {
	return &JSError{Class: "TypeError", Message: expression + " is not a function. (In '" + call + "', '" + expression + "' is " + summaryDescribe(value) + ")"}
}

func answersJoinValue(value any) (string, error) {
	if jsNullish(value) {
		return "", nil
	}
	return summaryText(value)
}

func answersJoinValues(values []any, separator string) (string, error) {
	parts := make([]string, len(values))
	for i, value := range values {
		part, err := answersJoinValue(value)
		if err != nil {
			return "", err
		}
		parts[i] = part
	}
	return strings.Join(parts, separator), nil
}

func answersFilled(value any) bool {
	return value != hookkit.Undefined && value != ""
}

func answersActorAct(person string, act any) (string, error) {
	if act == hookkit.Undefined {
		return person, nil
	}
	if act == nil {
		return "", summaryNotAnObject(nil, "act.agent")
	}
	if answerField(act, "agent") == "command-bar" {
		token := answerField(act, "token_name")
		if !answersFilled(token) {
			return person + ", through the command bar", nil
		}
		text, err := summaryText(token)
		if err != nil {
			return "", err
		}
		return person + ", through the command bar with token " + text, nil
	}
	if session := answerField(act, "session"); answersFilled(session) {
		text, err := summaryText(session)
		if err != nil {
			return "", err
		}
		return person + ", acting through session " + text, nil
	}
	if token := answerField(act, "token_name"); answersFilled(token) {
		text, err := summaryText(token)
		if err != nil {
			return "", err
		}
		return person + ", acting through token " + text, nil
	}
	return person, nil
}

func answersServiceLabel(subject any) (string, error) {
	text, ok := subject.(string)
	if !ok {
		if jsNullish(subject) {
			return "", summaryNotAnObject(subject, "subject.split")
		}
		return "", answersNotAFunction("subject.split", `subject.split(":")`, answerField(subject, "split"))
	}
	parts := strings.Split(text, ":")
	if len(parts) == 4 && parts[0] == "system" && parts[1] == "serviceaccount" && parts[2] != "" && parts[3] != "" {
		return parts[2] + "/" + parts[3], nil
	}
	return text, nil
}

func answersActor(actor any) (string, error) {
	kind := answerField(actor, "kind")
	if kind == "user" {
		id, err := summaryText(answerField(actor, "id"))
		if err != nil {
			return "", err
		}
		return answersActorAct("user "+id, answerField(actor, "act"))
	}
	service := any(hookkit.Undefined)
	if kind == "session" {
		service = answerField(actor, "service")
	}
	kindText, err := summaryText(kind)
	if err != nil {
		return "", err
	}
	id, err := summaryText(answerField(actor, "id"))
	if err != nil {
		return "", err
	}
	if service == hookkit.Undefined {
		return kindText + " " + id, nil
	}
	label, err := answersServiceLabel(service)
	if err != nil {
		return "", err
	}
	return kindText + " " + id + " (as " + label + ")", nil
}

func answersRelation(relation any) (string, error) {
	key, err := summaryText(relation)
	if err != nil {
		return "", err
	}
	if phrase, known := answersRelationPhrases[key]; known {
		return phrase, nil
	}
	return key, nil
}

func answersQuestionHead(question any) (string, error) {
	text, ok := question.(string)
	if !ok {
		if jsNullish(question) {
			return "", summaryNotAnObject(question, "text.replace")
		}
		return "", answersNotAFunction("text.replace", `text.replace(/\s+/g, " ")`, answerField(question, "replace"))
	}
	return answersTextHead(text, questionHead), nil
}

func answersSelected(selected any) (string, error) {
	var length any = hookkit.Undefined
	switch v := selected.(type) {
	case nil:
		return "none", nil
	case []any:
		length = float64(len(v))
	case string:
		length = float64(answersUTF16Len(v))
	case hookkit.Object:
		length = answerField(v, "length")
	default:
		if v == hookkit.Undefined {
			return "none", nil
		}
	}
	if length == 0.0 {
		return "none", nil
	}
	list, ok := selected.([]any)
	if !ok {
		return "", answersNotAFunction("selected.join", `selected.join(", ")`, answerField(selected, "join"))
	}
	return answersJoinValues(list, ", ")
}

func answersAuthor(item any) (any, error) {
	author := answerField(item, "author")
	if jsNullish(author) {
		return nil, summaryNotAnObject(author, "item.author.id")
	}
	return author, nil
}

func answersPerson(item any) (string, error) {
	author, err := answersAuthor(item)
	if err != nil {
		return "", err
	}
	id, err := summaryText(answerField(author, "id"))
	if err != nil {
		return "", err
	}
	return answersActorAct("user "+id, answerField(author, "act"))
}

func answersRenderCommand(item, outcome any) (string, error) {
	at, err := summaryText(answerField(item, "at"))
	if err != nil {
		return "", err
	}
	person, err := answersPerson(item)
	if err != nil {
		return "", err
	}
	id, err := summaryText(answerField(item, "id"))
	if err != nil {
		return "", err
	}
	var outcomeText string
	switch v := outcome.(type) {
	case string:
		outcomeText = strings.ReplaceAll(v, "_", " ")
		if v == "not_known" {
			outcomeText = "not known (the session recorded no outcome)"
		}
	case nil:
		return "", summaryNotAnObject(nil, "item.command_outcome.replaceAll")
	default:
		return "", answersNotAFunction("item.command_outcome.replaceAll", `item.command_outcome.replaceAll("_", " ")`, answerField(outcome, "replaceAll"))
	}
	text := answerField(item, "text")
	line, ok := text.(string)
	if !ok {
		if jsNullish(text) {
			return "", summaryNotAnObject(text, "item.text.replace")
		}
		return "", answersNotAFunction("item.text.replace", `item.text.replace(/^/gm, "    ")`, answerField(text, "replace"))
	}
	return strings.Join([]string{
		at + " · " + person + " · sent a command",
		"Command history " + id + ", on no issue · outcome: " + outcomeText,
		"Command line:",
		answersIndent(line),
	}, "\n"), nil
}

func answersRenderItem(item any, asOf *string) (string, error) {
	if outcome := answerField(item, "command_outcome"); outcome != hookkit.Undefined {
		return answersRenderCommand(item, outcome)
	}
	relation, err := answersRelation(answerField(item, "relation"))
	if err != nil {
		return "", err
	}
	if answerField(item, "replaced") == true {
		relation += " (replaces an earlier answer)"
	}
	person, err := answersPerson(item)
	if err != nil {
		return "", err
	}
	head := []any{answerField(item, "at"), person, relation}
	if edited := answerField(item, "edited_at"); edited != hookkit.Undefined {
		text, err := summaryText(edited)
		if err != nil {
			return "", err
		}
		head = append(head, "edited "+text)
	}
	if deleted := answerField(item, "deleted_at"); deleted != hookkit.Undefined {
		who := "its author"
		if by := answerField(item, "deleted_by"); !jsNullish(by) {
			if who, err = answersActor(by); err != nil {
				return "", err
			}
		}
		at, err := summaryText(deleted)
		if err != nil {
			return "", err
		}
		head = append(head, "Deleted by "+who+" at "+at)
	}
	owner := answerField(item, "owner")
	var title string
	if owner != nil {
		if title, err = OwnerTitle(owner); err != nil {
			return "", err
		}
	}
	var where any
	switch ref := answerField(item, "ref"); {
	case ref == nil:
		id, err := summaryText(answerField(item, "id"))
		if err != nil {
			return "", err
		}
		where = "Direct message " + id + ", on no issue"
	case owner == nil:
		where = ref
	default:
		text, err := summaryText(ref)
		if err != nil {
			return "", err
		}
		where = text + " · " + title
	}
	headText, err := answersJoinValues(head, " · ")
	if err != nil {
		return "", err
	}
	lines := []any{headText, where}
	if ask := answerField(item, "ask"); ask != hookkit.Undefined {
		if ask == nil {
			return "", summaryNotAnObject(nil, "item.ask.question")
		}
		text := answersLeftOutWords(asOf)
		if question := answerField(ask, "question"); question != hookkit.Undefined {
			if text, err = answersQuestionHead(question); err != nil {
				return "", err
			}
		}
		lines = append(lines, "Question: "+text)
	}
	if answerField(item, "kind") == "answer" {
		chosen, err := answersSelected(answerField(item, "selected"))
		if err != nil {
			return "", err
		}
		lines = append(lines, "Selected: "+chosen)
	}
	if words := answerField(item, "dispatch_words"); !jsNullish(words) && words != "" {
		text, err := summaryText(words)
		if err != nil {
			return "", err
		}
		lines = append(lines, "Dispatch's words: "+text)
	}
	if text := answerField(item, "text"); text != "" {
		lines = append(lines, text)
	}
	return answersJoinValues(lines, "\n")
}

func answersInWindow(items []any, now float64) ([]any, error) {
	start := now - answersWindowMs
	var kept []any
	for _, item := range items {
		if item == nil {
			return nil, summaryNotAnObject(nil, "item.at")
		}
		text, err := summaryText(answerField(item, "at"))
		if err != nil {
			return nil, err
		}
		if ms, parsed := answersDateParse(text); parsed && ms >= start {
			kept = append(kept, item)
		}
	}
	return kept, nil
}

func answersWordsCheck(items []any, now float64) error {
	inWindow, err := answersInWindow(items, now)
	if err != nil {
		return err
	}
	for _, item := range inWindow {
		author, err := answersAuthor(item)
		if err != nil {
			return err
		}
		if _, err := answersActorAct("", answerField(author, "act")); err != nil {
			return err
		}
	}
	return nil
}
