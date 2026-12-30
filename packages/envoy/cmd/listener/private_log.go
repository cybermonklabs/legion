package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

const privateSubjectEnds = `\s"'\x60\\,;:()\[\]{}`

var (
	privateSubjectText = regexp.MustCompile(`\bprivate\.[^` + privateSubjectEnds + `]*[^.` + privateSubjectEnds + `]`)
	loggedProjectKey   = regexp.MustCompile(contracts.ProjectKeyPattern)
	loggedEventToken   = regexp.MustCompile(`^(?:[a-z_]+|\*|>)$`)
)

func newListenerLogger(machineID, instance string, w io.Writer) *logging.Logger {
	return logging.NewWithWriter(machineID, w, logging.WithInstance(instance), logging.WithReplaceAttr(shortenPrivateSubjects))
}

func shortenPrivateSubjects(_ []string, attr slog.Attr) slog.Attr {
	switch attr.Value.Kind() {
	case slog.KindString:
		attr.Value = slog.StringValue(shortPrivateText(attr.Value.String()))
	case slog.KindAny:
		attr.Value = shortPrivateValue(attr.Value)
	}
	return attr
}

func shortPrivateValue(value slog.Value) slog.Value {
	held := value.Any()
	if _, marshals := held.(json.Marshaler); !marshals {
		if err, failed := held.(error); failed {
			return slog.AnyValue(shortPrivateError{err})
		}
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(held); err != nil || !bytes.Contains(text.Bytes(), []byte(contracts.PrivatePrefix)) {
		return value
	}
	return slog.AnyValue(json.RawMessage(shortPrivateText(text.String())))
}

type shortPrivateError struct{ error }

func (e shortPrivateError) Error() string { return shortPrivateText(e.error.Error()) }

func shortPrivateText(text string) string {
	if !strings.Contains(text, contracts.PrivatePrefix) {
		return text
	}
	var short strings.Builder
	written := 0
	for _, at := range privateSubjectText.FindAllStringIndex(text, -1) {
		tokens := strings.Split(text[at[0]:at[1]], ".")
		if whole := at[0] == 0 || text[at[0]-1] == '"'; !whole && (len(tokens) < 3 || tokens[2] != "notifications") {
			continue
		}
		short.WriteString(text[written:at[0]])
		short.WriteString(shortPrivateSubject(tokens))
		written = at[1]
	}
	short.WriteString(text[written:])
	return short.String()
}

func shortPrivateSubject(tokens []string) string {
	project := tokens[1]
	if project != "*" && !loggedProjectKey.MatchString(project) {
		return contracts.PrivatePrefix + ">"
	}
	const familyEnd = 5
	family := strings.Join(tokens[2:min(familyEnd, len(tokens))], ".")
	at := familyEnd
	switch family {
	case "notifications.legion.wake":
	case "notifications.dispatch.issue", "notifications.dispatch.project", "notifications.dispatch.document", "notifications.dispatch.record":
		if len(tokens) > at && (tokens[at] == "*" || tokens[at] == project) {
			at++
		}
	default:
		return contracts.PrivatePrefix + project + ".>"
	}
	item := at
	if family == "notifications.dispatch.project" {
		item = len(tokens)
	}
	for ; at < len(tokens); at++ {
		if at == item && tokens[at] != ">" || !loggedEventToken.MatchString(tokens[at]) {
			tokens[at] = "*"
		}
	}
	return strings.Join(tokens, ".")
}
