package hook

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type recordsCompletion struct {
	person  string
	named   bool
	outcome hookkit.Object
	shown   any
}

func recordsCodexFile(directory, session string) (string, error) {
	if !sessionIDShape.MatchString(session) {
		return "", errors.New("Codex host records require a valid session id")
	}
	return filepath.Join(directory, "codex-host-records", session+".jsonl"), nil
}

func recordsClaudeTakes(run *Run, configDir, session string) (map[string]bool, int, error) {
	if !takesClaudeSession.MatchString(session) {
		return map[string]bool{}, 0, nil
	}
	return recordsTakenFile(takesResolve(run, configDir, "envoy-host-records-"+session+".ndjson"), session)
}

func recordsTakenFile(file, session string) (map[string]bool, int, error) {
	text, err := takesReadFile(file)
	if err != nil {
		if !hookkit.HasErrnoCode(err, "ENOENT") {
			return nil, 1, err
		}
		text = ""
	}
	lines := recordsLines(text)
	if len(lines) == 0 {
		lock := file + ".lock"
		info, err := os.Lstat(lock)
		if err != nil {
			failure := hookkit.NodeError(err, "lstat", lock, "")
			if hookkit.HasErrnoCode(failure, "ENOENT") {
				return map[string]bool{}, 2, nil
			}
			return nil, 2, failure
		}
		if info.Size() > 0 {
			return nil, 2, errors.New("the host records are missing")
		}
		return map[string]bool{}, 2, nil
	}
	completions, err := recordsProject(session, lines)
	if err != nil {
		return nil, 1, err
	}
	taken := map[string]bool{}
	for _, completion := range completions {
		if completion.named && (completion.shown == true || recordsReachedAgent(completion.outcome)) {
			taken[completion.person] = true
		}
	}
	return taken, 1, nil
}

func recordsLines(text string) []string {
	var lines []string
	rest := text[:strings.LastIndexByte(text, '\n')+1]
	for rest != "" {
		end := strings.IndexByte(rest, '\n') + 1
		if end > 1 {
			lines = append(lines, rest[:end])
		}
		rest = rest[end:]
	}
	return lines
}

func recordsReachedAgent(outcome hookkit.Object) bool {
	kind := takesField(outcome, "kind")
	if kind == "legacy-unknown" {
		evidence, _ := takesField(outcome, "evidence").(hookkit.Object)
		return takesField(evidence, "kind") != "command"
	}
	return kind == "answered-command"
}

func recordsBroken(reason string) error { return errors.New(reason) }

func recordsProject(session string, lines []string) ([]*recordsCompletion, error) {
	type decoded struct {
		kind    string
		id      string
		payload hookkit.Object
	}
	var batch []decoded
	canonicals := map[string]string{}
	completionIDs := map[string]bool{}
	boundary, bounded := 0.0, false
	for _, line := range lines {
		value, err := hookkit.TakesJSONParse(line)
		if err != nil {
			return nil, recordsBroken("Invalid complete host record JSON")
		}
		canonical := hookkit.Stringify(recordsFinite(value), "")
		if !recordsEnvelope(value) {
			return nil, recordsBroken("Invalid host record envelope")
		}
		head := value.(hookkit.Object)
		kind := takesField(head, "kind").(string)
		id := takesField(head, "id").(string)
		payloadCheck, known := recordsPayloads[kind]
		known = known && takesField(head, "format") == 1.0
		if !known && takesField(head, "required") == true {
			return nil, recordsBroken("Unsupported required host record semantics")
		}
		if known && (!payloadCheck(takesField(head, "payload")) || (recordsOptionalKinds[kind] && takesField(head, "required") != false)) {
			return nil, recordsBroken("Invalid " + kind + " host record")
		}
		if takesField(head, "sessionId") != session || takesField(head, "journalId") != session {
			return nil, recordsBroken("Host record belongs to another binding")
		}
		previous, repeated := canonicals[id]
		if repeated && previous != canonical {
			return nil, recordsBroken("Host record id was reused with different content")
		}
		canonicals[id] = canonical
		if repeated || !known {
			continue
		}
		payload := takesField(head, "payload").(hookkit.Object)
		if identity, has := payload.Get("identity"); has {
			sessionID, err := recordsMember(identity, "sessionId", "payload.identity.sessionId")
			if err != nil {
				return nil, err
			}
			if sessionID != session {
				return nil, recordsBroken("Host record identity belongs to another recipient")
			}
		}
		if kind == "initialization" {
			upgraded := takesField(payload, "firstUpgradedAt").(float64)
			if bounded && upgraded < boundary {
				return nil, recordsBroken("Host takeover boundary moved backwards")
			}
			boundary, bounded = upgraded, true
		}
		if kind == "command-state" && !recordsHasNames(takesField(payload, "identity").(hookkit.Object)) {
			return nil, recordsBroken("Command record has no message identity")
		}
		if kind == "completion" {
			completionIDs[id] = true
		}
		if kind == "display-confirmed" && !completionIDs[takesField(payload, "completionId").(string)] {
			return nil, recordsBroken("Display confirmation has no matching completion")
		}
		row, err := recordsRowOf(kind, payload)
		if err != nil {
			return nil, err
		}
		if _, hasRow := payload.Get("row"); kind == "person-row" && !hasRow {
			attribution := takesField(payload, "attribution").(hookkit.Object)
			if takesField(attribution, "recipient") != session {
				return nil, recordsBroken("Person attribution belongs to another recipient")
			}
		}
		if row != hookkit.Undefined {
			same, err := recordsSameBinding(session, row)
			if err != nil {
				return nil, err
			}
			if !same {
				return nil, recordsBroken("Record row belongs to another binding")
			}
		}
		batch = append(batch, decoded{kind: kind, id: id, payload: payload})
	}
	var completions []*recordsCompletion
	byID := map[string]*recordsCompletion{}
	for _, record := range batch {
		switch record.kind {
		case "completion":
			outcome := takesField(record.payload, "outcome").(hookkit.Object)
			completion := &recordsCompletion{outcome: outcome, shown: takesField(outcome, "shown")}
			identity := takesField(record.payload, "identity").(hookkit.Object)
			if person, ok := takesField(identity, "person").(hookkit.Object); ok {
				completion.person, completion.named = takesField(person, "id").(string), true
			}
			completions = append(completions, completion)
			byID[record.id] = completion
		case "display-confirmed":
			if completion := byID[takesField(record.payload, "completionId").(string)]; completion != nil {
				completion.shown = true
			}
		}
	}
	return completions, nil
}

func recordsRowOf(kind string, payload hookkit.Object) (any, error) {
	switch kind {
	case "completion":
		outcome := takesField(payload, "outcome").(hookkit.Object)
		switch takesField(outcome, "kind") {
		case "conversation":
			if effect, has := outcome.Get("effect"); has {
				return recordsMember(effect, "row", "outcome.effect.row")
			}
			return takesField(outcome, "row"), nil
		case "legacy-unknown":
			evidence := takesField(outcome, "evidence").(hookkit.Object)
			if takesField(evidence, "kind") == "conversation" {
				return takesField(takesField(evidence, "effect").(hookkit.Object), "row"), nil
			}
		}
		return hookkit.Undefined, nil
	case "display-confirmed", "gap", "notice-shown", "operator-replay":
		return takesField(takesField(payload, "effect").(hookkit.Object), "row"), nil
	case "person-row":
		if row, has := payload.Get("row"); has {
			return row, nil
		}
	}
	return hookkit.Undefined, nil
}

func recordsSameBinding(session string, row any) (bool, error) {
	binding, err := recordsMember(row, "binding", "row.binding")
	if err != nil {
		return false, err
	}
	sessionID, err := recordsMember(binding, "sessionId", "right.sessionId")
	if err != nil {
		return false, err
	}
	if sessionID != session {
		return false, nil
	}
	journalID, _ := recordsMember(binding, "journalId", "right.journalId")
	return journalID == session, nil
}

func recordsMember(value any, key, expression string) (any, error) {
	switch v := value.(type) {
	case nil:
		return nil, &JSError{Class: "TypeError", Message: "null is not an object (evaluating '" + expression + "')"}
	case hookkit.Object:
		return takesField(v, key), nil
	default:
		if value == hookkit.Undefined {
			return nil, &JSError{Class: "TypeError", Message: "undefined is not an object (evaluating '" + expression + "')"}
		}
		return hookkit.Undefined, nil
	}
}

func recordsFinite(value any) any {
	switch v := value.(type) {
	case float64:
		if math.IsInf(v, 0) {
			return nil
		}
	case []any:
		out := make([]any, len(v))
		for i, element := range v {
			out[i] = recordsFinite(element)
		}
		return out
	case hookkit.Object:
		out := make(hookkit.Object, len(v))
		for i, field := range v {
			out[i] = hookkit.Field{Key: field.Key, Value: recordsFinite(field.Value)}
		}
		return out
	}
	return value
}

func recordsHasNames(identity hookkit.Object) bool {
	source, _ := takesField(identity, "source").(string)
	sessionMail := takesField(identity, "sessionMail") == true || source == "agent" || source == "envoy"
	_, sender := identity.Get("sender")
	_, words := identity.Get("wordsDigest")
	if sessionMail && (!sender || !words) {
		return false
	}
	for _, key := range []string{"publicationDigest", "eventId", "person"} {
		if _, has := identity.Get(key); has {
			return true
		}
	}
	if more, ok := takesField(identity, "moreEventIds").([]any); ok && len(more) > 0 {
		return true
	}
	return recordsKeyNamesEvent(identity, source)
}

func recordsKeyNamesEvent(identity hookkit.Object, source string) bool {
	key, ok := takesField(identity, "dedupeKey").(string)
	if !ok || source == "program" {
		return false
	}
	if source == "dispatch" || recordsMintedKey.MatchString(key) {
		return true
	}
	event, _ := takesField(identity, "sourceEventId").(string)
	switch source {
	case "github":
		return event != "" && (key == "github."+event || key == "github-ci."+event)
	case "slack":
		return event != "" && key == "slack."+event
	}
	return false
}
