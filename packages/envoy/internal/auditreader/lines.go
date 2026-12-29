package auditreader

import (
	"bytes"
	"encoding/json"
	"io"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/jsaudit"
)

// Schema names the form of every line the reader writes. The deployment's alert policies match this
// name and read the keys, so a form with other keys takes another name.
const Schema = "envoy.audit-reader.v1"

const (
	kindWrite     = "write"
	kindHeartbeat = "heartbeat"
	kindGap       = "gap"
)

type head struct {
	Schema  string `json:"schema"`
	Kind    string `json:"kind"`
	Replica string `json:"replica"`
}

type writeLine struct {
	head
	EventID          string       `json:"event_id"`
	EventTime        time.Time    `json:"event_time"`
	Subject          string       `json:"subject"`
	Server           string       `json:"server"`
	Verb             jsaudit.Verb `json:"verb"`
	StreamName       string       `json:"stream_name"`
	Answer           string       `json:"answer"`
	ErrorCode        int          `json:"error_code,omitempty"`
	ErrorDescription string       `json:"error_description,omitempty"`
	Client           clientLine   `json:"client"`
	Maker            bool         `json:"maker"`
}

type clientLine struct {
	User    string     `json:"user"`
	Host    string     `json:"host"`
	Name    string     `json:"name"`
	NameCut bool       `json:"name_cut,omitempty"`
	Start   *time.Time `json:"start,omitempty"`
}

type heartbeatLine struct {
	head
	Start         time.Time `json:"start"`
	End           time.Time `json:"end"`
	EventsRead    int       `json:"events_read"`
	EventsDropped int       `json:"events_dropped"`
	MakersDigest  string    `json:"makers_digest"`
}

const (
	causeDisconnect = "disconnect"
	causeDrop       = "drop"
	causeUndecoded  = "undecoded"
)

type gapLine struct {
	head
	Cause         string    `json:"cause"`
	Start         time.Time `json:"start"`
	End           time.Time `json:"end"`
	EventsDropped int       `json:"events_dropped,omitempty"`
}

const (
	nameBytes    = 8 << 10
	textBytes    = 1 << 10
	replicaBytes = 512
)

func newWriteLine(of head, event jsaudit.Event, write jsaudit.StreamWrite, maker bool) writeLine {
	line := writeLine{
		head: of, EventTime: event.Time.UTC(), Verb: write.Verb, Answer: "success",
		Client: clientLine{User: event.Client.User}, Maker: maker,
	}
	if event.Client.Start != nil {
		start := event.Client.Start.UTC()
		line.Client.Start = &start
	}
	line.Client.Name, line.Client.NameCut = cut(event.Client.Name, nameBytes)
	if write.Refusal != nil {
		line.Answer, line.ErrorCode = "error", write.Refusal.Code
		line.ErrorDescription, _ = cut(write.Refusal.Description, textBytes)
	}
	for into, text := range map[*string]string{
		&line.EventID: event.ID, &line.Subject: event.Subject, &line.Server: event.Server, &line.StreamName: write.Stream,
		&line.Client.Host: event.Client.Host,
	} {
		*into, _ = cut(text, textBytes)
	}
	return line
}

func cut(text string, longest int) (string, bool) {
	size := len(`""`)
	for index, r := range text {
		size += quotedSize(r)
		if size > longest {
			return text[:index], true
		}
	}
	return text, false
}

func quotedSize(r rune) int {
	switch {
	case r == '"', r == '\\', r == '\b', r == '\f', r == '\n', r == '\r', r == '\t':
		return 2
	case r < ' ', r == '\u2028', r == '\u2029':
		return len(`\u0000`)
	default:
		return utf8.RuneLen(r)
	}
}

func writeTo(out io.Writer, line any) error {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(line); err != nil {
		return err
	}
	_, err := out.Write(text.Bytes())
	return err
}
