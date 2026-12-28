package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
)

const dispatchHiddenActorJSON = `{"kind":"system","id":"` + DispatchHiddenWorkflowActorID + `"}`

var errDispatchActorJSON = errors.New("redact session actors: the text is not JSON")

var sessionMember = []byte(`"session"`)

// MayNameDispatchSession reports whether JSON text needs to be read for a session actor. Escaped
// text needs a read because its key or value can spell the same words without their usual bytes.
func MayNameDispatchSession(encoded []byte) bool {
	return bytes.Contains(encoded, sessionMember) || bytes.IndexByte(encoded, '\\') >= 0
}

// RedactDispatchActors replaces every session actor that HiddenFrom hides from the reader, at any
// depth of encoded, with the system actor that names nothing. An object that says it is a session
// but does not decode as an actor is replaced too, since nothing shows that the reader may see it.
// The object that holds a hidden actor can repeat its id as text in a member named session, as a
// check result does: that text becomes empty, the form for a person's result.
// Every other byte stays, and text with nothing to hide is returned as it came, with false.
func RedactDispatchActors(encoded []byte, source string, sees func(project string) bool) ([]byte, bool, error) {
	if !MayNameDispatchSession(encoded) {
		return encoded, false, nil
	}
	if !json.Valid(encoded) {
		return nil, false, errDispatchActorJSON
	}
	type span struct {
		start, end int
		text       string
	}
	type object struct {
		start, hiddenBefore int
		session             bool
		repeated            span
		hiddenActors        []string
	}
	var open []object
	var hidden []span
	for at := 0; at < len(encoded); {
		switch encoded[at] {
		case '{':
			open = append(open, object{start: at, hiddenBefore: len(hidden)})
			at++
		case '}':
			at++
			closed := open[len(open)-1]
			open = open[:len(open)-1]
			if closed.session {
				actor, err := decodeDispatchActor(encoded[closed.start:at])
				if err != nil || actor.HiddenFrom(source, sees) {
					hidden = append(hidden[:closed.hiddenBefore], span{closed.start, at, dispatchHiddenActorJSON})
					if len(open) > 0 {
						parent := &open[len(open)-1]
						parent.hiddenActors = append(parent.hiddenActors, actor.ID)
					}
					continue
				}
			}
			if closed.repeated.end == 0 || len(closed.hiddenActors) == 0 {
				continue
			}
			// An actor that gives no id cannot show that the text names another session.
			var named string
			if err := json.Unmarshal(encoded[closed.repeated.start:closed.repeated.end], &named); err != nil ||
				slices.Contains(closed.hiddenActors, named) || slices.Contains(closed.hiddenActors, "") {
				hidden = append(hidden, closed.repeated)
			}
		case '"':
			end := jsonStringEnd(encoded, at)
			if member := encoded[at:end]; jsonStringIs(member, "kind") {
				if start, stop, text := jsonTextAfter(encoded, end); text && jsonStringIs(encoded[start:stop], "session") {
					open[len(open)-1].session = true
				}
			} else if bytes.Equal(member, sessionMember) {
				if start, stop, text := jsonTextAfter(encoded, end); text {
					open[len(open)-1].repeated = span{start, stop, `""`}
				}
			}
			at = end
		default:
			at++
		}
	}
	if len(hidden) == 0 {
		return encoded, false, nil
	}
	slices.SortFunc(hidden, func(a, b span) int { return a.start - b.start })
	redacted := make([]byte, 0, len(encoded))
	at := 0
	for _, replaced := range hidden {
		redacted = append(redacted, encoded[at:replaced.start]...)
		redacted = append(redacted, replaced.text...)
		at = replaced.end
	}
	return append(redacted, encoded[at:]...), true, nil
}

func jsonStringEnd(encoded []byte, start int) int {
	for at := start + 1; ; at++ {
		switch encoded[at] {
		case '\\':
			at++
		case '"':
			return at + 1
		}
	}
}

func jsonStringIs(encoded []byte, want string) bool {
	if bytes.IndexByte(encoded, '\\') < 0 {
		return string(encoded[1:len(encoded)-1]) == want
	}
	var text string
	return json.Unmarshal(encoded, &text) == nil && text == want
}

// jsonTextAfter finds the text that is the value of the member whose name ends at end. It finds none
// where the string that ends there is no name, or where its value is no text.
func jsonTextAfter(encoded []byte, end int) (start, stop int, found bool) {
	value, member := bytes.CutPrefix(bytes.TrimLeft(encoded[end:], " \t\r\n"), []byte(":"))
	value = bytes.TrimLeft(value, " \t\r\n")
	if !member || !bytes.HasPrefix(value, []byte(`"`)) {
		return 0, 0, false
	}
	start = len(encoded) - len(value)
	return start, jsonStringEnd(encoded, start), true
}
