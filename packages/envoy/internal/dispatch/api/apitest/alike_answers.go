//go:build testhooks

package apitest

import (
	"fmt"
	"maps"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
)

var (
	idOrTime = regexp.MustCompile(`[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|\d{4}-\d{2}-\d{2}T[0-9:.]+(Z|[+-]\d{2}:\d{2})`)
	eventIDs = regexp.MustCompile(`"event_ids?":\[?[0-9, ]+`)
	number   = regexp.MustCompile(`[0-9]+`)
)

// AnswerText is an answer as one text: its status, its headers and its body. Two requests that differ
// only in the thing that they name have the same text, when names gives each of the two things one word:
// every other id, every number of an event and every time is written as one word too.
func AnswerText(answer *httptest.ResponseRecorder, names *strings.Replacer) string {
	lines := []string{fmt.Sprint(answer.Code)}
	headers := answer.Result().Header
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		lines = append(lines, name+": "+strings.Join(headers[name], ", "))
	}
	return WithoutIDsAndTimes(strings.Join(append(lines, answer.Body.String()), "\n"), names)
}

// WithoutIDsAndTimes is text with the words of names, and with one word for every id, every number of an
// event and every time that names does not hold.
func WithoutIDsAndTimes(text string, names *strings.Replacer) string {
	const word = "an-id-or-time"
	return eventIDs.ReplaceAllStringFunc(idOrTime.ReplaceAllString(names.Replace(text), word), func(list string) string {
		return number.ReplaceAllString(list, word)
	})
}
