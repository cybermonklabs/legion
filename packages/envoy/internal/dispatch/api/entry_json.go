// entry_json.go writes JSON without reflection for an answer whose rows are many and encoded on
// every read: the issue list's summaries (issue_queries.go's writeIssueSummariesJSON).
//
// Each method writes exactly the bytes encoding/json writes by reflection for the same value, so
// an answer encoded here and one encoded by WriteJSON stay one body: each time as its own location
// writes it in RFC 3339 with its nanoseconds (time.Time's MarshalJSON), null for a nil pointer, and
// each string as encoding/json escapes it. A value encoding/json refuses — a year outside
// [0,9999], an offset of a day or more — is refused here too, so no body holds what no reader
// could parse.
package api

import (
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"
)

// entryJSON is one encoding as it is appended, and the first value it met that encoding/json
// refuses, which the encoding then answers in place of its bytes.
type entryJSON struct {
	out []byte
	err error
}

// refuse keeps the first value the encoding refused.
func (w *entryJSON) refuse(err error) {
	if w.err == nil {
		w.err = err
	}
}

// time appends at as time.Time's MarshalJSON writes it: RFC 3339 with the nanoseconds it holds,
// in at's own location. It refuses what that method refuses: a year outside [0,9999], which RFC
// 3339's four digits cannot write, and an offset of a whole day or more.
func (w *entryJSON) time(at time.Time) {
	if year := at.Year(); year < 0 || year > 9999 {
		w.refuse(errors.New("Time.MarshalJSON: year outside of range [0,9999]"))
		return
	}
	if _, offset := at.Zone(); offset <= -24*3600 || offset >= 24*3600 {
		w.refuse(errors.New("Time.MarshalJSON: timezone hour outside of range [0,23]"))
		return
	}
	w.out = append(at.AppendFormat(append(w.out, '"'), time.RFC3339Nano), '"')
}

// moment appends at's time, or null where there is none.
func (w *entryJSON) moment(at *time.Time) {
	if at == nil {
		w.out = append(w.out, "null"...)
		return
	}
	w.time(*at)
}

// appendJSONString appends s to out as encoding/json writes a string, a map's keys among them. A
// string of ASCII that holds no control character and none of the five characters encoding/json
// escapes (the quote, the backslash and the three it escapes for HTML) is written between quotes
// as it stands, which is every issue key, status and rank Dispatch writes; any other is written by
// encoding/json itself, so its escapes and its handling of invalid UTF-8 are that package's own.
func appendJSONString(out []byte, s string) []byte {
	for index := range len(s) {
		if c := s[index]; c < ' ' || c >= utf8.RuneSelf || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			// A string always encodes: encoding/json writes invalid UTF-8 as the replacement
			// character rather than refusing it.
			quoted, _ := json.Marshal(s)
			return append(out, quoted...)
		}
	}
	return append(append(append(out, '"'), s...), '"')
}
