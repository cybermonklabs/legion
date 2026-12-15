package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The answer hold's fast path: before anything is decoded, one pass over the answer's bytes says
// whether it names anything the caller may not see. Almost no answer does - the names of one
// deployment's private projects and of the sessions that worked in them are few, and most answers
// name none of them - and such an answer is written out as it was written in, with no tree built,
// no name decided and nothing asked of the database. Only an answer that names a candidate is
// decoded and masked (answer_hold.go).
//
// The pass walks the answer's JSON string tokens, values and object keys alike, since a name can
// stand as either (a map keyed by session id). It is exact rather than a search for the bytes of
// each hidden name: a name can be written with JSON escapes, and one spelling of it would be
// missed by a byte search that enumerates the others, while an exact match on the token's own
// string catches every spelling. It is also the reason this holds nothing per sight: a restricted
// reader sees almost no session, so a set of the names hidden from it would be nearly every
// session of the deployment, while the set of the sessions the store knows is one set for the
// whole process (AnswerNames.knownSessions).

// scanAnswerCandidates is every name in body the hold must decide for viewer: the sessions, the
// logins where persons says the hold reads them, and the projects the viewer does not see. known
// is the session ids the store knows, and nil where the process cannot trust its set, which makes
// every session-shaped string a candidate (text.IsSessionID), as the hold read before the fast
// path. A body that is no JSON is an error, so the hold fails closed on it.
//
// A string value is a project candidate when the member key before it is "project" and the viewer
// does not see what it names. That is a superset of the hold's rule, which names the project of an
// actor-shaped object alone: a "project" elsewhere sends the answer down the slow path, where the
// mask leaves every object that is no actor as it is, and the answer goes out unchanged.
func scanAnswerCandidates(body []byte, known map[string]bool, persons bool, viewer model.Viewer) (answerNames, error) {
	if !json.Valid(body) {
		return answerNames{}, errors.New("the answer is no JSON")
	}
	found := answerNames{sessions: map[string]bool{}, persons: map[string]bool{}, projects: map[string]bool{}}
	key := ""
	for index := 0; index < len(body); {
		quote := bytes.IndexByte(body[index:], '"')
		if quote < 0 {
			break
		}
		start := index + quote + 1
		end, escaped := answerStringEnd(body, start)
		if end < 0 {
			break
		}
		token := body[start:end]
		index = end + 1
		if answerStringIsKey(body, index) {
			key = answerString(body, start, end, escaped)
			found.scanned(key, known, persons)
			continue
		}
		value := ""
		read := func() string {
			if value == "" {
				value = answerString(body, start, end, escaped)
			}
			return value
		}
		// A token with no escape is tested as its own bytes, which allocates nothing: a map
		// lookup of string(token) and a prefix test read the bytes where they stand, so only a
		// token that can name something is made a string.
		if escaped || known == nil || known[string(token)] || knownSessionTarget(token, known) ||
			persons && bytes.IndexByte(token, '@') >= 0 {
			found.scanned(read(), known, persons)
		}
		if key == "project" && len(token) > 0 {
			if named := read(); !viewerSeesProject(viewer, named) {
				found.projects[named] = true
			}
		}
		key = ""
	}
	return found, nil
}

// scanned puts into found what the one string value can name: a session the store knows, by its
// own id or as the "session:<id>" of a route target, or, where known is nil, every session-shaped
// string; and a canonical login where persons says the hold reads them.
func (found answerNames) scanned(value string, known map[string]bool, persons bool) {
	if id, routed := strings.CutPrefix(value, sessionTargetPrefix); routed && id != "" && sessionCandidate(id, known) {
		found.sessions[id] = true
	}
	if sessionCandidate(value, known) {
		found.sessions[value] = true
	}
	if persons && strings.Contains(value, "@") && model.CanonicalLogin(value) == value {
		found.persons[value] = true
	}
}

// sessionCandidate reports whether value can be a session the hold hides: one the store knows,
// and, where the process cannot trust its known set, any session-shaped string.
func sessionCandidate(value string, known map[string]bool) bool {
	if known == nil {
		return text.IsSessionID(value)
	}
	return known[value]
}

// knownSessionTarget reports whether token is the "session:<id>" of a session known holds, read
// from the token's own bytes.
func knownSessionTarget(token []byte, known map[string]bool) bool {
	id, routed := bytes.CutPrefix(token, []byte(sessionTargetPrefix))
	return routed && known[string(id)]
}

// answerStringEnd is where the JSON string that starts at start ends - the index of its closing
// quote - and whether it holds a backslash, which decides how the scan reads it. It is -1 for
// bytes that hold no closing quote, which valid JSON does not.
func answerStringEnd(body []byte, start int) (int, bool) {
	escaped := false
	for index := start; index < len(body); index++ {
		switch body[index] {
		case '\\':
			escaped = true
			index++
		case '"':
			return index, escaped
		}
	}
	return -1, escaped
}

// answerStringIsKey reports whether the string that ended at index is an object's member key: the
// next byte that is no white space is a colon.
func answerStringIsKey(body []byte, index int) bool {
	for ; index < len(body); index++ {
		switch body[index] {
		case ' ', '\t', '\n', '\r':
		case ':':
			return true
		default:
			return false
		}
	}
	return false
}

// answerString is the Go string of the JSON string token between start and end: its bytes where it
// holds no backslash, and the string JSON writes with those escapes where it does. A token that
// does not decode, which valid JSON does not hold, reads as its own bytes.
func answerString(body []byte, start, end int, escaped bool) string {
	if !escaped {
		return string(body[start:end])
	}
	var decoded string
	if err := json.Unmarshal(body[start-1:end+1], &decoded); err != nil {
		return string(body[start:end])
	}
	return decoded
}
