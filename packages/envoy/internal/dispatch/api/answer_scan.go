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

// scanAnswerCandidates is every name in body the hold could hide for some caller: the sessions,
// every canonical login, and every project a "project" member names. known is the session ids the
// store knows, and nil where the process cannot trust its set, which makes every session-shaped
// string a candidate (text.IsSessionID), as the hold read before the fast path. It reads nothing
// of the caller, so an answer naming none of these is written as it stands without that caller's
// viewer being read at all (answerCandidates); which of the names it found are hidden from one
// caller is narrowed once that caller's viewer is known (heldAnswerBytes). A body that is no JSON
// is an error, so the hold fails closed on it.
//
// A string value is a project candidate when the member key before it is "project". That is a
// superset of the hold's rule, which names the project of an actor-shaped object alone: a
// "project" elsewhere sends the answer down the slow path, where the mask leaves every object
// that is no actor as it is, and the answer goes out unchanged.
func scanAnswerCandidates(body []byte, known map[string]bool) (answerNames, error) {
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
			found.scanned(key, known)
			continue
		}
		value := ""
		read := func() string {
			if value == "" {
				value = answerString(body, start, end, escaped)
			}
			return value
		}
		// A token with no escape is tested as its own bytes, which allocates nothing where it
		// names nothing: a map lookup of string(token) reads the bytes where they stand, and
		// only a token that holds a separator is cut into segments.
		if escaped || known == nil || knownSessionSegment(token, known) || bytes.IndexByte(token, '@') >= 0 {
			found.scanned(read(), known)
		}
		if key == "project" && len(token) > 0 {
			found.projects[read()] = true
		}
		key = ""
	}
	return found, nil
}

// scanned puts into found what the one string value can name. A session's id stands in an answer
// on its own, as the "session:<id>" of a route target, and inside a composite a reader follows:
// a link "/agents/<id>/live", a conversation's ref_key "agent/<id>/<slug>", a page's id
// "session/<id>". So the value is read segment by segment, split on the separators those
// composites are written with, and a segment the store knows as a session makes the whole string
// one the hold hides - the id cannot be taken out of a path and leave the rest meaning anything.
// Where known is nil the process cannot trust its set, and every session-shaped segment is a
// candidate instead. A canonical login is read whole, whoever reads the answer: which logins a
// caller may not see is narrowed once its viewer is known (heldAnswerBytes).
func (found answerNames) scanned(value string, known map[string]bool) {
	for _, segment := range answerSegments(value) {
		if sessionCandidate(segment, known) {
			found.sessions[segment] = true
		}
	}
	if strings.Contains(value, "@") && model.CanonicalLogin(value) == value {
		found.persons[value] = true
	}
}

// answerSegments is value and each part of it a separator of the composites an answer writes
// cuts out: "/" for a path and a ref_key, ":" for a route target and a kinded id, "#" for a
// block's address. A value holding none of them is one segment, itself. A session id may hold a
// colon itself (text.IsSessionID refuses none), which the cut on ":" splits apart, so each part
// between slashes and hashes that holds one is a segment whole as well, and so is what follows
// its first colon. A session id may hold a slash too (exchange.ValidSession accepts one), so the
// id of a value that is a "session:<id>" route target whole is a segment as it stands, whatever
// the id holds.
func answerSegments(value string) []string {
	segments := []string{value}
	if !strings.ContainsAny(value, "/:#") {
		return segments
	}
	segments = append(segments, strings.FieldsFunc(value, func(r rune) bool {
		return r == '/' || r == ':' || r == '#'
	})...)
	if !strings.Contains(value, ":") {
		return segments
	}
	if id, target := strings.CutPrefix(value, "session:"); target && id != "" {
		segments = append(segments, id)
	}
	for _, part := range strings.FieldsFunc(value, func(r rune) bool { return r == '/' || r == '#' }) {
		if _, id, kinded := strings.Cut(part, ":"); kinded {
			segments = append(segments, part, id)
		}
	}
	return segments
}

// sessionCandidate reports whether value can be a session the hold hides: one the store knows,
// and, where the process cannot trust its known set, any session-shaped string.
func sessionCandidate(value string, known map[string]bool) bool {
	if known == nil {
		return text.IsSessionID(value)
	}
	return known[value]
}

// knownSessionSegment reports whether token holds, as one of its segments, a session known holds,
// read from the token's own bytes where it has no separator.
func knownSessionSegment(token []byte, known map[string]bool) bool {
	if known[string(token)] {
		return true
	}
	if bytes.IndexAny(token, "/:#") < 0 {
		return false
	}
	for _, segment := range answerSegments(string(token)) {
		if known[segment] {
			return true
		}
	}
	return false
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
