package contracts

import (
	"bytes"
	"encoding/json"
	"slices"
)

// DispatchClaimHolder is a place in JSON text that names the session which holds an issue's claim.
type DispatchClaimHolder struct {
	Session    string
	start, end int
	unnamed    string
}

var (
	dispatchClaimMembers   = [...][]byte{[]byte(`"claim"`), []byte(`"previous_claim"`)}
	dispatchClaimantMember = []byte(`"claimant"`)
)

// MayNameDispatchClaimant reports whether JSON text can name a claim's holder without a session actor.
func MayNameDispatchClaimant(encoded []byte) bool {
	return bytes.Contains(encoded, dispatchClaimantMember)
}

// DispatchClaimHolders are the holders that encoded names, at any depth and in their order: the session actor of each
// claim, and each claimant, which an ask's thread names by its id alone. A quoted name inside a JSON string has its
// quotes escaped, so a search for the bytes of a member's name finds members only.
func DispatchClaimHolders(encoded []byte) []DispatchClaimHolder {
	var holders []DispatchClaimHolder
	read := false
	readable := func() bool {
		read = read || json.Valid(encoded)
		return read
	}
	for _, member := range dispatchClaimMembers {
		for at := range memberValues(encoded, member) {
			if encoded[at] != '{' {
				continue
			}
			if !readable() {
				return nil
			}
			start, end, found := objectMember(encoded, at, "actor")
			var actor struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			}
			if found && json.Unmarshal(encoded[start:end], &actor) == nil && actor.Kind == "session" && actor.ID != "" {
				holders = append(holders, DispatchClaimHolder{Session: actor.ID, start: start, end: end, unnamed: dispatchHiddenActorJSON})
			}
		}
	}
	for at := range memberValues(encoded, dispatchClaimantMember) {
		if encoded[at] != '"' {
			continue
		}
		if !readable() {
			return nil
		}
		var session string
		if end := jsonStringEnd(encoded, at); json.Unmarshal(encoded[at:end], &session) == nil && session != "" {
			holders = append(holders, DispatchClaimHolder{Session: session, start: at, end: end, unnamed: "null"})
		}
	}
	slices.SortFunc(holders, func(a, b DispatchClaimHolder) int { return a.start - b.start })
	return holders
}

// HideDispatchClaimHolders replaces each of encoded's holders that hidden passes: the actor with the system actor that
// names nothing, a claimant with null. Every other byte stays, and text with nothing to hide is returned as it came.
func HideDispatchClaimHolders(encoded []byte, holders []DispatchClaimHolder, hidden func(session string) bool) ([]byte, bool) {
	if !slices.ContainsFunc(holders, func(holder DispatchClaimHolder) bool { return hidden(holder.Session) }) {
		return encoded, false
	}
	shown := make([]byte, 0, len(encoded))
	at := 0
	for _, holder := range holders {
		if !hidden(holder.Session) {
			continue
		}
		shown = append(append(shown, encoded[at:holder.start]...), holder.unnamed...)
		at = holder.end
	}
	return append(shown, encoded[at:]...), true
}

// memberValues yields where the value of each member of that quoted name starts.
func memberValues(encoded, name []byte) func(yield func(int) bool) {
	return func(yield func(int) bool) {
		for from := 0; ; {
			found := bytes.Index(encoded[from:], name)
			if found < 0 {
				return
			}
			from += found + len(name)
			at := skipJSONSpace(encoded, from)
			if at == len(encoded) || encoded[at] != ':' {
				continue
			}
			if at = skipJSONSpace(encoded, at+1); at < len(encoded) && !yield(at) {
				return
			}
		}
	}
}

// objectMember is where the value of the named member of the object that starts at `at` stands in valid JSON.
func objectMember(encoded []byte, at int, name string) (start, end int, found bool) {
	at = skipJSONSpace(encoded, at+1)
	for encoded[at] != '}' {
		keyEnd := jsonStringEnd(encoded, at)
		start = skipJSONSpace(encoded, skipJSONSpace(encoded, keyEnd)+1)
		end = jsonValueEnd(encoded, start)
		if jsonStringIs(encoded[at:keyEnd], name) {
			return start, end, true
		}
		if at = skipJSONSpace(encoded, end); encoded[at] == ',' {
			at = skipJSONSpace(encoded, at+1)
		}
	}
	return 0, 0, false
}

func jsonValueEnd(encoded []byte, start int) int {
	depth := 0
	for at := start; ; {
		switch encoded[at] {
		case '"':
			at = jsonStringEnd(encoded, at)
		case '{', '[':
			depth++
			at++
			continue
		case '}', ']':
			depth--
			at++
		default:
			at++
			if depth == 0 && at < len(encoded) && !bytes.ContainsRune([]byte(",}] \t\r\n"), rune(encoded[at])) {
				continue
			}
		}
		if depth == 0 {
			return at
		}
	}
}

func skipJSONSpace(encoded []byte, at int) int {
	for at < len(encoded) && (encoded[at] == ' ' || encoded[at] == '\t' || encoded[at] == '\r' || encoded[at] == '\n') {
		at++
	}
	return at
}
