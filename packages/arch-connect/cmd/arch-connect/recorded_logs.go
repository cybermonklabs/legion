package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type recordedEntry struct {
	File      string
	Line      int
	Time      time.Time
	Precision time.Duration
	Msg       string
	Fields    map[string]any
	Stdlog    bool
}

func recordedValue(v any) (string, bool) {
	switch v := v.(type) {
	case nil:
		return "", false
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case bool:
		return strconv.FormatBool(v), true
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprint(v), true
		}
		return string(data), true
	}
}

func (e recordedEntry) field(name string) (string, bool) {
	return recordedValue(e.Fields[name])
}

func recordedReadLog(path, name string) ([]recordedEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []recordedEntry
	var lastExact time.Time
	for i, text := range recordedLines(data) {
		e, err := recordedParseLine(text)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", name, i+1, err)
		}
		e.File, e.Line = name, i+1
		if e.Precision == 0 {
			lastExact = e.Time
		} else if !lastExact.IsZero() && e.Time.Add(e.Precision).Before(lastExact) {
			return nil, fmt.Errorf("%s:%d: whole-second time %s is before the earlier line's %s: the logger's zone is not UTC", name, i+1, e.Time.Format(time.DateTime), lastExact.Format(time.RFC3339Nano))
		}
		out = append(out, e)
	}
	return out, nil
}

func recordedLines(data []byte) []string {
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}

func recordedParseLine(text string) (recordedEntry, error) {
	switch {
	case strings.HasPrefix(text, "{"):
		return recordedParseJSON(text)
	case strings.HasPrefix(text, "time="):
		fields, err := recordedParseKeyValues(text)
		if err != nil {
			return recordedEntry{}, err
		}
		return recordedEntryOf(fields, "time", "msg")
	}
	return recordedParseStdlog(text)
}

func recordedParseJSON(text string) (recordedEntry, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var fields map[string]any
	if err := dec.Decode(&fields); err != nil {
		return recordedEntry{}, err
	}
	msgKey := "msg"
	if _, ok := fields[msgKey]; !ok {
		msgKey = "message"
	}
	return recordedEntryOf(fields, "time", msgKey)
}

func recordedEntryOf(fields map[string]any, timeKey, msgKey string) (recordedEntry, error) {
	at, _ := fields[timeKey].(string)
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return recordedEntry{}, fmt.Errorf("the line's %s is not an RFC 3339 time: %q", timeKey, at)
	}
	msg, ok := fields[msgKey].(string)
	if !ok {
		return recordedEntry{}, fmt.Errorf("the line has no %s", msgKey)
	}
	return recordedEntry{Time: t.UTC(), Msg: msg, Fields: fields}, nil
}

func recordedParseKeyValues(text string) (map[string]any, error) {
	fields := map[string]any{}
	for i := 0; i < len(text); {
		if text[i] == ' ' {
			i++
			continue
		}
		eq := strings.IndexByte(text[i:], '=')
		if eq <= 0 || strings.ContainsAny(text[i:i+eq], " \"") {
			return nil, fmt.Errorf("no key=value at byte %d", i)
		}
		key := text[i : i+eq]
		i += eq + 1
		var value string
		if i < len(text) && text[i] == '"' {
			quoted, err := strconv.QuotedPrefix(text[i:])
			if err != nil {
				return nil, fmt.Errorf("value of %s: %w", key, err)
			}
			value, _ = strconv.Unquote(quoted)
			i += len(quoted)
		} else {
			end := strings.IndexByte(text[i:], ' ')
			if end < 0 {
				end = len(text) - i
			}
			value = text[i : i+end]
			i += end
		}
		fields[key] = value
	}
	return fields, nil
}

var recordedLevels = []string{"DEBUG", "INFO", "WARN", "ERROR"}

func recordedParseStdlog(text string) (recordedEntry, error) {
	const layout = "2006/01/02 15:04:05"
	if len(text) < len(layout)+1 || text[len(layout)] != ' ' {
		return recordedEntry{}, fmt.Errorf("no grammar reads the line: %.60q", text)
	}
	t, err := time.ParseInLocation(layout, text[:len(layout)], time.UTC)
	if err != nil {
		return recordedEntry{}, fmt.Errorf("standard library time: %w", err)
	}
	rest := text[len(layout)+1:]
	fields := map[string]any{}
	for _, level := range recordedLevels {
		if strings.HasPrefix(rest, level+" ") {
			fields["level"] = level
			rest = rest[len(level)+1:]
			break
		}
	}
	msg := rest
	for i := range len(rest) {
		if i > 0 && rest[i-1] != ' ' {
			continue
		}
		if !recordedKeyStart(rest[i:]) {
			continue
		}
		kv, err := recordedParseKeyValues(rest[i:])
		if err != nil {
			continue
		}
		msg = strings.TrimSuffix(rest[:i], " ")
		for k, v := range kv {
			fields[k] = v
		}
		break
	}
	fields["msg"] = msg
	return recordedEntry{Time: t, Precision: time.Second, Msg: msg, Fields: fields, Stdlog: true}, nil
}

func recordedKeyStart(s string) bool {
	for i := range len(s) {
		c := s[i]
		switch {
		case c == '=':
			return i > 0
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		case i > 0 && (c == '.' || c >= '0' && c <= '9'):
		default:
			return false
		}
	}
	return false
}

type recordedNATSLine struct {
	Line  int
	PID   string
	Time  time.Time
	Level string
	Text  string
}

func recordedReadNATSLog(path string) ([]recordedNATSLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []recordedNATSLine
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for n := 1; sc.Scan(); n++ {
		l, ok, err := recordedParseNATSLine(sc.Text())
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if ok && l.Level != "TRC" {
			l.Line = n
			out = append(out, l)
		}
	}
	return out, sc.Err()
}

func recordedParseNATSLine(text string) (recordedNATSLine, bool, error) {
	const layout = "2006/01/02 15:04:05.000000"
	if !strings.HasPrefix(text, "[") {
		return recordedNATSLine{}, false, nil
	}
	end := strings.IndexByte(text, ']')
	if end < 0 || len(text) < end+2+len(layout)+1 {
		return recordedNATSLine{}, false, fmt.Errorf("short nats-server line: %.60q", text)
	}
	pid := text[1:end]
	rest := text[end+2:]
	t, err := time.ParseInLocation(layout, rest[:len(layout)], time.UTC)
	if err != nil {
		return recordedNATSLine{}, false, fmt.Errorf("nats-server time: %w", err)
	}
	rest = rest[len(layout)+1:]
	if !strings.HasPrefix(rest, "[") || len(rest) < 5 || rest[4] != ']' {
		return recordedNATSLine{}, false, fmt.Errorf("nats-server level: %.60q", text)
	}
	return recordedNATSLine{PID: pid, Time: t, Level: rest[1:4], Text: strings.TrimPrefix(rest[5:], " ")}, true, nil
}

func recordedReadDriver(path, name string) ([]recordedEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []recordedEntry
	for i, text := range recordedLines(data) {
		dec := json.NewDecoder(strings.NewReader(text))
		dec.UseNumber()
		var fields map[string]any
		if err := dec.Decode(&fields); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", name, i+1, err)
		}
		at, _ := fields["t"].(string)
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: t is not an RFC 3339 time: %q", name, i+1, at)
		}
		if body, ok := fields["body"].(string); ok && strings.HasPrefix(strings.TrimSpace(body), "{") {
			inner, whole := recordedJSONPrefix(body)
			for k, v := range inner {
				fields["body."+k] = v
			}
			if !whole {
				fields["body.cut"] = true
			}
		}
		out = append(out, recordedEntry{File: name, Line: i + 1, Time: t.UTC(), Fields: fields})
	}
	return out, nil
}

func recordedJSONPrefix(text string) (members map[string]any, whole bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	members = map[string]any{}
	for {
		tok, err := dec.Token()
		if err != nil {
			return members, false
		}
		if tok == json.Delim('}') {
			return members, true
		}
		key, ok := tok.(string)
		if !ok {
			return members, false
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return members, false
		}
		members[key] = v
	}
}

type recordedStart struct {
	Line    int
	PID     string
	Time    time.Time
	Command []string
}

func recordedReadStarts(path string) ([]recordedStart, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []recordedStart
	for i, text := range recordedLines(data) {
		words := strings.Fields(text)
		if len(words) < 3 {
			return nil, fmt.Errorf("started list line %d: want pid, time and command", i+1)
		}
		t, err := time.Parse(time.RFC3339, words[1])
		if err != nil {
			return nil, fmt.Errorf("started list line %d: %w", i+1, err)
		}
		out = append(out, recordedStart{Line: i + 1, PID: words[0], Time: t.UTC(), Command: words[2:]})
	}
	return out, nil
}
