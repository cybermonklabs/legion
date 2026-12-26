package contracts

import (
	"bytes"
	"encoding/json"
	"errors"
)

const dispatchHiddenActorJSON = `{"kind":"system","id":"` + DispatchHiddenWorkflowActorID + `"}`

var errDispatchActorJSON = errors.New("redact session actors: the text is not JSON")

// MayNameDispatchSession reports whether JSON text needs to be read for a session actor. Escaped
// text needs a read because its key or value can spell the same words without their usual bytes.
func MayNameDispatchSession(encoded []byte) bool {
	return bytes.Contains(encoded, []byte(`"session"`)) || bytes.IndexByte(encoded, '\\') >= 0
}

// RedactDispatchActors replaces every session actor that HiddenFrom hides from the reader, at any
// depth of encoded, with the system actor that names nothing. An object that says it is a session
// but does not decode as an actor is replaced too, since nothing shows that the reader may see it.
// Every other byte stays, and text with nothing to hide is returned as it came, with false.
func RedactDispatchActors(encoded []byte, source string, sees func(project string) bool) ([]byte, bool, error) {
	if !MayNameDispatchSession(encoded) {
		return encoded, false, nil
	}
	if !json.Valid(encoded) {
		return nil, false, errDispatchActorJSON
	}
	type object struct {
		start, hiddenBefore int
		session             bool
	}
	type span struct{ start, end int }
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
			if !closed.session {
				continue
			}
			if concealed, err := dispatchArtifactActorHidden(encoded[closed.start:at], source, sees); err != nil || concealed {
				hidden = append(hidden[:closed.hiddenBefore], span{closed.start, at})
			}
		case '"':
			end := jsonStringEnd(encoded, at)
			if jsonStringIs(encoded[at:end], "kind") && namesSession(encoded[end:]) {
				open[len(open)-1].session = true
			}
			at = end
		default:
			at++
		}
	}
	if len(hidden) == 0 {
		return encoded, false, nil
	}
	redacted := make([]byte, 0, len(encoded))
	at := 0
	for _, actor := range hidden {
		redacted = append(redacted, encoded[at:actor.start]...)
		redacted = append(redacted, dispatchHiddenActorJSON...)
		at = actor.end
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

func namesSession(afterKey []byte) bool {
	value, key := bytes.CutPrefix(bytes.TrimLeft(afterKey, " \t\r\n"), []byte(":"))
	value = bytes.TrimLeft(value, " \t\r\n")
	return key && bytes.HasPrefix(value, []byte(`"`)) && jsonStringIs(value[:jsonStringEnd(value, 0)], "session")
}
