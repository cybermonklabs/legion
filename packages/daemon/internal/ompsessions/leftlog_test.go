package ompsessions

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const clientName = "legion-session-client"

type logRecord struct {
	PID             *uint32 `json:"pid"`
	ApplicationName *string `json:"application_name"`
	Severity        string  `json:"error_severity"`
	Message         string  `json:"message"`
	Database        string  `json:"dbname"`
	Statement       *string `json:"statement"`
}

var statementMessage = regexp.MustCompile(`(?s)\Aduration: [0-9]+\.[0-9]+ ms  (?:statement|(parse|bind|execute) (\S+?)): (.*)\z`)

var pidField = regexp.MustCompile(`"pid":([0-9]+)[,}]`)

func logStatement(record logRecord) (step, text string, ok bool) {
	if match := statementMessage.FindStringSubmatch(record.Message); match != nil {
		return cmp.Or(match[1], "statement"), match[3], true
	}
	if record.Severity == "ERROR" && record.Statement != nil {
		return "ERROR", *record.Statement, true
	}
	return "", "", false
}

var statementRecord = regexp.MustCompile(`\A(?:duration: |statement: |(?:parse|bind|execute) \S+: )`)

func serverNote(record logRecord) bool {
	return record.Severity == "LOG" && !statementRecord.MatchString(record.Message)
}

func endsTransaction(text string) bool {
	text = strings.TrimSpace(text)
	return strings.EqualFold(text, "commit") || strings.EqualFold(text, "rollback")
}

func shownName(record logRecord) string {
	if record.ApplicationName == nil {
		return "no application_name"
	}
	return fmt.Sprintf("application_name %q", *record.ApplicationName)
}

func excerpt(line []byte) string {
	if len(line) > 160 {
		return fmt.Sprintf("%q…", line[:160])
	}
	return fmt.Sprintf("%q", line)
}

func clientStatementsInLog(jsonlog []byte, pids map[uint32]bool) (statements int, recognized map[uint32]int, other, problems []string) {
	inWindow := map[uint32]bool{}
	recognized = map[uint32]int{}
	number := 0
	for line := range bytes.Lines(jsonlog) {
		number++
		line = bytes.TrimSuffix(line, []byte("\n"))
		var record logRecord
		err := json.Unmarshal(line, &record)
		if err == nil && record.PID == nil {
			err = errors.New("it names no pid")
		}
		if err != nil {
			if match := pidField.FindSubmatch(line); match == nil {
				problems = append(problems, fmt.Sprintf("line %d is not one JSON object with a pid, so the rule cannot tell whose it is (%v): %s",
					number, err, excerpt(line)))
			} else if pid, perr := strconv.ParseUint(string(match[1]), 10, 32); perr != nil || pids[uint32(pid)] {
				problems = append(problems, fmt.Sprintf("line %d (pid %s) is not one JSON object (%v): %s", number, match[1], err, excerpt(line)))
			}
			continue
		}
		pid := *record.PID
		if !pids[pid] {
			continue
		}
		step, text, ok := logStatement(record)
		counted := ok && step != "parse" && step != "bind"
		opening := counted && isOpening(text)
		switch {
		case counted && isOpening(text):
			recognized[pid]++
			inWindow[pid] = true
		case counted && endsTransaction(text):
			inWindow[pid] = false
			continue
		}
		if !inWindow[pid] {
			continue
		}
		named := record.ApplicationName != nil && *record.ApplicationName == clientName
		where := fmt.Sprintf("line %d (pid %d)", number, pid)
		switch {
		case !ok && serverNote(record):
			if !named {
				problems = append(problems, fmt.Sprintf("%s: the server's %s line %s shows %s, want %q", where, record.Severity,
					shown(record.Message), shownName(record), clientName))
			}
		case !ok:
			problems = append(problems, fmt.Sprintf("%s is in a transaction of the client and has no shape the rule reads: error_severity %q, message %s",
				where, record.Severity, shown(record.Message)))
		case strings.HasPrefix(text, testMark):
		case !counted:
			if !named {
				problems = append(problems, fmt.Sprintf("%s: the %s line of %s shows %s, want %q", where, step, shown(text), shownName(record), clientName))
			}
		default:
			statements++
			if !named && !(opening && step == "ERROR") {
				other = append(other, fmt.Sprintf("%s: the %s line of %s shows %s", where, step, shown(text), shownName(record)))
			}
		}
	}
	return statements, recognized, other, problems
}

func holdOpenings(recognized map[uint32]int, sent int) string {
	count := 0
	for _, n := range recognized {
		count += n
	}
	if count != sent {
		return fmt.Sprintf("the server's log recognized %d openings, want %d sent by the client; per backend %v", count, sent, recognized)
	}
	return ""
}
