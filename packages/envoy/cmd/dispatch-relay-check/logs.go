package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const maxLogLine = 16 << 20

func readLogs(read *logRead, source io.Reader) error {
	if read.accepted == nil {
		read.accepted = map[runKey][]time.Time{}
	}
	buffered := bufio.NewReaderSize(source, 64<<10)
	first, err := firstNonSpace(buffered)
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return err
	}
	if first == '[' {
		decoder := json.NewDecoder(buffered)
		decoder.UseNumber()
		if _, err := decoder.Token(); err != nil {
			return fmt.Errorf("read the log export's array: %w", err)
		}
		for decoder.More() {
			var entry map[string]any
			if err := decoder.Decode(&entry); err != nil {
				return fmt.Errorf("read an entry of the log export: %w", err)
			}
			read.add(recordOfEntry(entry))
		}
		return nil
	}
	scanner := bufio.NewScanner(buffered)
	scanner.Buffer(make([]byte, 0, 64<<10), maxLogLine)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "{") {
			decoder := json.NewDecoder(strings.NewReader(line))
			decoder.UseNumber()
			var entry map[string]any
			if decoder.Decode(&entry) == nil {
				read.add(recordOfEntry(entry))
				continue
			}
		}
		read.add(textRecord(line))
	}
	return scanner.Err()
}

func firstNonSpace(reader *bufio.Reader) (byte, error) {
	for {
		peeked, err := reader.Peek(1)
		if err != nil {
			return 0, err
		}
		if !bytes.ContainsAny(peeked, " \t\r\n") {
			return peeked[0], nil
		}
		if _, err := reader.ReadByte(); err != nil {
			return 0, err
		}
	}
}

func recordOfEntry(entry map[string]any) map[string]string {
	switch {
	case isString(entry["textPayload"]):
		record := textRecord(entry["textPayload"].(string))
		if record["time"] == "" {
			record["time"] = stringOf(entry["timestamp"])
		}
		return record
	case isObject(entry["jsonPayload"]):
		record := flatRecord(entry["jsonPayload"].(map[string]any))
		if record["time"] == "" {
			record["time"] = stringOf(entry["timestamp"])
		}
		return record
	default:
		return flatRecord(entry)
	}
}

func isString(value any) bool {
	_, ok := value.(string)
	return ok
}

func isObject(value any) bool {
	_, ok := value.(map[string]any)
	return ok
}

func flatRecord(object map[string]any) map[string]string {
	record := make(map[string]string, len(object))
	for key, value := range object {
		record[key] = stringOf(value)
	}
	return record
}

func stringOf(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case json.Number:
		return typed.String()
	case nil:
		return ""
	default:
		return fmt.Sprint(typed)
	}
}

var slogTextHead = [...]string{"time", "level", "msg"}

func textRecord(line string) map[string]string {
	line = strings.TrimSpace(line)
	if prefix, rest, found := strings.Cut(line, " "); found {
		if _, err := time.Parse(time.RFC3339Nano, prefix); err == nil {
			line = rest
		}
	}
	record := map[string]string{}
	fields := 0
	for ; ; fields++ {
		key, value, rest, ok := textField(strings.TrimLeft(line, " "))
		if !ok || (fields < len(slogTextHead) && key != slogTextHead[fields]) {
			break
		}
		if _, seen := record[key]; !seen {
			record[key] = value
		}
		line = rest
	}
	if fields < len(slogTextHead) {
		return map[string]string{}
	}
	return record
}

func textField(line string) (key, value, rest string, ok bool) {
	end := strings.IndexAny(line, "= ")
	if end <= 0 || line[end] != '=' {
		return "", "", "", false
	}
	key, rest = line[:end], line[end+1:]
	if !strings.HasPrefix(rest, `"`) {
		if end = strings.IndexByte(rest, ' '); end < 0 {
			return key, rest, "", true
		}
		return key, rest[:end], rest[end:], true
	}
	quoted, err := strconv.QuotedPrefix(rest)
	if err != nil {
		return "", "", "", false
	}
	if value, err = strconv.Unquote(quoted); err != nil {
		return "", "", "", false
	}
	rest = rest[len(quoted):]
	if rest != "" && rest[0] != ' ' {
		return "", "", "", false
	}
	return key, value, rest, true
}

func (read *logRead) add(record map[string]string) {
	at, err := time.Parse(time.RFC3339Nano, record["time"])
	if err == nil {
		read.times = append(read.times, at)
	}
	read.records++
	if err != nil || record["msg"] != acceptedMessage {
		return
	}
	runID, idErr := strconv.ParseInt(record["run_id"], 10, 64)
	attempt, attemptErr := strconv.ParseInt(record["run_attempt"], 10, 64)
	if record["repo"] == "" || idErr != nil || attemptErr != nil {
		return
	}
	key := keyOf(record["repo"], runID, attempt)
	read.accepted[key] = append(read.accepted[key], at)
}
