package dispatchlog

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// CloudSeverities are the severities logging.NewCloudHandler writes.
var CloudSeverities = []string{"DEBUG", "INFO", "WARNING", "ERROR"}

// CloudLine reads one Cloud JSON line without its newline. It requires one object with unique
// member names, an RFC 3339 UTC time string, a CloudSeverities severity, a message string, and no
// msg or level member. A refused but complete object still supplies its message and attributes,
// so a caller can identify the line that failed its checks.
func CloudLine(raw string) (Line, error) {
	return readJSON(raw, "severity", "message", cloudLineMembers)
}

// CloudPayload reads a Cloud Logging jsonPayload: CloudLine's object without severity, which
// Cloud Logging moves to the entry. Its Line has no Level.
func CloudPayload(raw string) (Line, error) {
	return readJSON(raw, "severity", "message", func(members map[string]jsontext.Value) error {
		if err := cloudMembers(members); err != nil {
			return err
		}
		if _, found := members["severity"]; found {
			return errors.New("it has severity, which Cloud Logging lifts out of a payload to its entry")
		}
		return nil
	})
}

// CloudLineOrPayload reads the stderr or stored form for tools that read both sources.
func CloudLineOrPayload(raw string) (Line, error) {
	return readJSON(raw, "severity", "message", func(members map[string]jsontext.Value) error {
		if _, found := members["severity"]; found {
			return cloudLineMembers(members)
		}
		return cloudMembers(members)
	})
}

// SlogJSONLine reads one slog JSON object with unique member names, an RFC 3339 time string,
// string level and msg members, and no severity or message member.
func SlogJSONLine(raw string) (Line, error) {
	return readJSON(raw, "level", "msg", slogMembers)
}

// CloudMembers checks CloudLine's form and preserves each member's JSON, including the envelope.
func CloudMembers(raw string) (map[string]jsontext.Value, error) {
	members, err := object(raw)
	if err != nil {
		return nil, err
	}
	if err := cloudLineMembers(members); err != nil {
		return nil, err
	}
	return members, nil
}

// JSONRecord reads a CloudLine or SlogJSONLine and returns its message and attributes as JSON,
// excluding the envelope's time. On an envelope refusal it returns the complete object's members
// unchanged, so a receipt reader can also accept bare records under its own strict field schema.
func JSONRecord(raw string) (string, map[string]jsontext.Value, error) {
	members, err := object(raw)
	if err != nil {
		return "", nil, err
	}
	levelKey, messageKey := "severity", "message"
	if _, cloud := members[messageKey]; cloud {
		err = cloudLineMembers(members)
	} else {
		levelKey, messageKey = "level", "msg"
		err = slogMembers(members)
	}
	if err != nil {
		return "", members, err
	}
	message := MemberText(members[messageKey])
	delete(members, levelKey)
	delete(members, messageKey)
	delete(members, "time")
	return message, members, nil
}

func cloudLineMembers(members map[string]jsontext.Value) error {
	if err := cloudMembers(members); err != nil {
		return err
	}
	if members["severity"].Kind() != '"' {
		return errors.New("no string severity")
	}
	severity := MemberText(members["severity"])
	if !slices.Contains(CloudSeverities, severity) {
		return fmt.Errorf("severity %q is none of %q", severity, CloudSeverities)
	}
	return nil
}

func cloudMembers(members map[string]jsontext.Value) error {
	if members["time"].Kind() != '"' {
		return errors.New("no string time")
	}
	stamp := MemberText(members["time"])
	if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil || !strings.HasSuffix(stamp, "Z") {
		return fmt.Errorf("time %q is not RFC 3339 in UTC", stamp)
	}
	if members["message"].Kind() != '"' {
		return errors.New("no string message")
	}
	for _, name := range []string{"msg", "level"} {
		if _, found := members[name]; found {
			return fmt.Errorf("it has %s beside severity and message", name)
		}
	}
	return nil
}

func slogMembers(members map[string]jsontext.Value) error {
	if members["time"].Kind() != '"' {
		return errors.New("no string time")
	}
	stamp := MemberText(members["time"])
	if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
		return fmt.Errorf("time %q is not RFC 3339", stamp)
	}
	for _, name := range []string{"level", "msg"} {
		if members[name].Kind() != '"' {
			return fmt.Errorf("no string %s", name)
		}
	}
	for _, name := range []string{"severity", "message"} {
		if _, found := members[name]; found {
			return fmt.Errorf("it has %s beside level and msg", name)
		}
	}
	return nil
}

func readJSON(raw, levelKey, messageKey string, check func(map[string]jsontext.Value) error) (Line, error) {
	members, err := object(raw)
	if err != nil {
		return Line{}, err
	}
	err = check(members)
	read := Line{Attrs: make(map[string]any, len(members)), Raw: raw}
	for key, value := range members {
		if value.Kind() == '"' {
			text := MemberText(value)
			switch key {
			case levelKey:
				read.Level = text
			case messageKey:
				read.Message = text
			default:
				read.Attrs[key] = text
			}
			continue
		}
		switch value.Kind() {
		case '0':
			read.Attrs[key] = json.Number(string(value))
		case 't':
			read.Attrs[key] = true
		case 'f':
			read.Attrs[key] = false
		case 'n':
			read.Attrs[key] = nil
		default:
			// logtest.Line callers need nested objects as map[string]any.
			var nested any
			decoder := json.NewDecoder(bytes.NewReader(value))
			decoder.UseNumber()
			if decodeErr := decoder.Decode(&nested); decodeErr != nil {
				return Line{}, decodeErr
			}
			read.Attrs[key] = nested
		}
	}
	return read, err
}

func object(raw string) (map[string]jsontext.Value, error) {
	if !strings.HasPrefix(raw, "{") {
		return nil, errors.New("no JSON object: it does not open with {")
	}
	decoder := jsontext.NewDecoder(strings.NewReader(raw))
	var members map[string]jsontext.Value
	if err := jsonv2.UnmarshalDecode(decoder, &members); err != nil {
		return nil, fmt.Errorf("not one JSON object that names each member once: %w", err)
	}
	if _, err := decoder.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, errors.New("text after its object")
	}
	return members, nil
}
