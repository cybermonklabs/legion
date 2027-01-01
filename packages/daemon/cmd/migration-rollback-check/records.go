//go:build cgo

package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	replayStoreLog   = regexp.MustCompile(`^([0-9]{4}/[0-9]{2}/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}) (?:` + strings.Join(replayQuoted(replayStoreRecords), "|") + `)((?:` + replayStoreField.String() + `)*)$`)
	replayStoreField = regexp.MustCompile(` [A-Za-z_][A-Za-z0-9_]*=(` + replayFieldValue + `)`)
	replayRetry      = regexp.MustCompile("^" + regexp.QuoteMeta(replayRetryMessage) + " operation=" + replayFieldValue + " reason=" + replayFieldValue + "(?: cause=" + replayFieldValue + ")?$")
)

const replayRetryMessage = "WARN tree lock: retrying transaction"

var replayStoreRecords = slices.Concat([]string{
	"INFO outbox notice queued",
	"ERROR outbox notice queued outside a commit scope: its line was written at once, before its transaction committed or rolled back",
	"ERROR store: a commit hook the watcher ran panicked",
	"WARN store: the server sets no idle bound on the project's hold, so a silent holder keeps the hold until TCP ends its session",
	"ERROR legion: second pooled connection requested while one is held",
	"WARN legion: a session's connection could not be given back clean, so it is closed and not returned to the pool",
	"WARN legion: a write transaction committed with no write statement; open it read-only",
	replayRetryMessage,
}, replayOutcomeMessages())

func replayOutcomeMessages() []string {
	messages := make([]string, 0, len(replayOutcomes))
	for _, outcome := range replayOutcomes {
		messages = append(messages, outcome.message)
	}
	return messages
}

func replayQuoted(texts []string) []string {
	quoted := make([]string, len(texts))
	for i, text := range texts {
		quoted[i] = regexp.QuoteMeta(text)
	}
	return quoted
}

type replayStoreEntry struct {
	line, message string
	fields        []replayEntryField
}

type replayEntryField struct {
	key, value string
}

func replayStoreRecord(line string) (replayStoreEntry, bool) {
	record := replayStoreLog.FindStringSubmatch(line)
	if record == nil {
		return replayStoreEntry{}, false
	}
	if _, err := time.Parse("2006/01/02 15:04:05", record[1]); err != nil {
		return replayStoreEntry{}, false
	}
	entry := replayStoreEntry{line: line, message: line[len(record[1])+1 : len(line)-len(record[2])]}
	for _, field := range replayStoreField.FindAllStringSubmatch(record[2], -1) {
		value := field[1]
		if strings.HasPrefix(value, `"`) {
			text, err := strconv.Unquote(value)
			if err != nil || strconv.Quote(text) != value {
				return replayStoreEntry{}, false
			}
			value = text
		}
		entry.fields = append(entry.fields, replayEntryField{key: field[0][1 : len(field[0])-len(field[1])-1], value: value})
	}
	return entry, true
}

const replayFieldValue = `(?:"(?:[^"\\]|\\.)*"|[^\s"=]+)`

var replayFieldShapes = map[string]string{"transaction": `[1-9][0-9]*`, "hooks": `(?:0|[1-9][0-9]*)`}

func replayKeyed(message string, keys ...string) *regexp.Regexp {
	pattern := "^" + regexp.QuoteMeta(message)
	for _, key := range keys {
		pattern += " " + key + "=" + cmp.Or(replayFieldShapes[key], replayFieldValue)
	}
	return regexp.MustCompile(pattern + "$")
}

type replayOutcomeKind int

const (
	replayReadCommitted replayOutcomeKind = iota
	replayUnread
	replayWatchedCommitted
	replayWatchedAborted
	replayWatchedClosed
	replayOutcomeKinds
)

type replayOutcome struct {
	name    string
	message string
	pattern *regexp.Regexp
}

func replayOutcomeRecord(name, message string, keys ...string) replayOutcome {
	return replayOutcome{name: name, message: message, pattern: replayKeyed(message, keys...)}
}

var replayOutcomes = [replayOutcomeKinds]replayOutcome{
	replayReadCommitted: replayOutcomeRecord("read-committed", "WARN store: a commit's reply was lost; the store says the transaction committed", "transaction", "error"),
	replayUnread: replayOutcomeRecord("unread", "WARN store: a commit's reply was lost and the store cannot say whether it landed; its commit hooks wait until it can",
		"transaction", "hooks", "error", "status_error"),
	replayWatchedCommitted: replayOutcomeRecord("watched-committed", "WARN store: a transaction whose outcome was unknown committed; its commit hooks run now", "transaction", "hooks"),
	replayWatchedAborted:   replayOutcomeRecord("watched-aborted", "INFO store: a transaction whose outcome was unknown did not commit; its commit hooks are dropped", "transaction", "hooks"),
	replayWatchedClosed:    replayOutcomeRecord("watched-closed", "ERROR store: the pool closed before the store said whether a transaction committed; its commit hooks did not run", "transaction", "hooks"),
}

func (kind replayOutcomeKind) String() string {
	return replayOutcomes[kind].name
}

func replayOutcomeOf(text string) (replayOutcomeKind, bool) {
	for kind, outcome := range replayOutcomes {
		if outcome.pattern.MatchString(text) {
			return replayOutcomeKind(kind), true
		}
	}
	return 0, false
}

func replayLostReplies(outcomes [replayOutcomeKinds][]string) (committed, unresolved int) {
	committed = len(outcomes[replayReadCommitted]) + len(outcomes[replayWatchedCommitted])
	unresolved = len(outcomes[replayUnread]) - len(outcomes[replayWatchedCommitted]) - len(outcomes[replayWatchedAborted])
	return committed, unresolved
}

const replayStamp = "2006/01/02 15:04:05 "

type replayRecords struct {
	compared, retried map[string][]string
	outcomes          [replayOutcomeKinds][]string
}

func (suite replaySuite) storeRecords(pkg string) replayRecords {
	records := replayRecords{compared: map[string][]string{}, retried: map[string][]string{}}
	tests := slices.Collect(maps.Values(suite.cases))
	if state := suite.packages[pkg]; state != nil {
		tests = append(tests, state)
	}
	for _, test := range tests {
		if test.pkg != pkg {
			continue
		}
		for _, entry := range test.records {
			line := entry.line
			text := line[len(replayStamp):]
			key := suite.recordKey(entry)
			outcome, isOutcome := replayOutcomeOf(text)
			switch {
			case replayRetry.MatchString(text):
				records.retried[key] = append(records.retried[key], line)
			case isOutcome:
				records.outcomes[outcome] = append(records.outcomes[outcome], line)
			default:
				records.compared[key] = append(records.compared[key], line)
			}
		}
	}
	for _, lines := range records.compared {
		slices.Sort(lines)
	}
	for _, lines := range records.retried {
		slices.Sort(lines)
	}
	for _, lines := range records.outcomes {
		slices.Sort(lines)
	}
	return records
}

func (suite replaySuite) recordKey(entry replayStoreEntry) string {
	var key strings.Builder
	key.WriteString(strconv.Quote(entry.message))
	for _, field := range entry.fields {
		fmt.Fprintf(&key, " %s=", field.key)
		_, pieces := suite.render(strings.Split(field.value, "\n"))
		for _, piece := range pieces {
			fmt.Fprintf(&key, "%t%q", piece.database, piece.text)
		}
	}
	return key.String()
}

func (records replayRecords) count() int {
	return replayRecordCount(records.compared) + replayRecordCount(records.retried) + len(slices.Concat(records.outcomes[:]...))
}

func replayRecordCount(records map[string][]string) int {
	count := 0
	for _, lines := range records {
		count += len(lines)
	}
	return count
}

func compareReplayRecords(out io.Writer, pkg string, old, next replayRecords) error {
	fmt.Fprintf(out, "%s store logger records, compared in any order whatever test go test names: %d on the untouched schema, %d on the candidate-migrated schema\n",
		pkg, replayRecordCount(old.compared), replayRecordCount(next.compared))
	untouchedOnly, migratedOnly := compareReplayRetries(out, pkg, old.retried, next.retried)
	outcomes := compareReplayOutcomes(out, pkg, old.outcomes, next.outcomes)
	untouchedCompared, migratedCompared := replayUnmatched(old.compared, next.compared)
	untouchedOnly, migratedOnly = append(untouchedOnly, untouchedCompared...), append(migratedOnly, migratedCompared...)
	if len(untouchedOnly)+len(migratedOnly) == 0 {
		return errors.Join(outcomes...)
	}
	differ := replayRefusal(pkg+" store logger records differ after the candidate migrations",
		replaySide{"untouched schema only", untouchedOnly}, replaySide{"candidate-migrated schema only", migratedOnly})
	return errors.Join(append([]error{differ}, outcomes...)...)
}

func compareReplayRetries(out io.Writer, pkg string, old, next map[string][]string) (untouchedOnly, migratedOnly []string) {
	fmt.Fprintf(out, "%s tree lock retry records, whose number depends on timing, compared by text alone: %d on the untouched schema, %d on the candidate-migrated schema\n",
		pkg, replayRecordCount(old), replayRecordCount(next))
	retries := slices.Sorted(maps.Keys(old))
	for _, key := range slices.Sorted(maps.Keys(next)) {
		if old[key] == nil {
			retries = append(retries, key)
		}
	}
	for _, key := range retries {
		before, after := old[key], next[key]
		text := slices.Concat(before, after)[0][len(replayStamp):]
		fmt.Fprintf(out, "%s tree lock retry record %s: %d on the untouched schema, %d on the candidate-migrated schema\n", pkg, text, len(before), len(after))
		switch {
		case len(after) == 0:
			untouchedOnly = append(untouchedOnly, before...)
		case len(before) == 0:
			migratedOnly = append(migratedOnly, after...)
		}
	}
	return untouchedOnly, migratedOnly
}

func compareReplayOutcomes(out io.Writer, pkg string, old, next [replayOutcomeKinds][]string) []error {
	fmt.Fprintf(out, "%s store commit outcome records, whose text holds the transaction id and depends on timing: %d on the untouched schema, %d on the candidate-migrated schema\n",
		pkg, len(slices.Concat(old[:]...)), len(slices.Concat(next[:]...)))
	for kind, outcome := range replayOutcomes {
		fmt.Fprintf(out, "%s store commit outcome records of kind %s, %s: %d on the untouched schema, %d on the candidate-migrated schema\n",
			pkg, outcome.name, outcome.message, len(old[kind]), len(next[kind]))
	}
	committed, unresolved := replayLostReplies(old)
	nextCommitted, nextUnresolved := replayLostReplies(next)
	fmt.Fprintf(out, "%s lost commit replies, C proved committed (%s and %s) and U unresolved (%s less %s and %s): C %d and U %d on the untouched schema, C %d and U %d on the candidate-migrated schema\n",
		pkg, replayReadCommitted, replayWatchedCommitted, replayUnread, replayWatchedCommitted, replayWatchedAborted, committed, unresolved, nextCommitted, nextUnresolved)
	var problems []error
	for _, side := range []struct {
		schema   string
		outcomes [replayOutcomeKinds][]string
		left     int
	}{{"untouched", old, unresolved}, {"candidate-migrated", next, nextUnresolved}} {
		if side.left >= 0 && len(side.outcomes[replayWatchedClosed]) <= side.left {
			continue
		}
		problems = append(problems, replayRefusal(fmt.Sprintf("%s lost commit reply records are inconsistent on the %s schema: %d %s but %d %s, %d %s and %d %s",
			pkg, side.schema, len(side.outcomes[replayUnread]), replayUnread, len(side.outcomes[replayWatchedCommitted]), replayWatchedCommitted,
			len(side.outcomes[replayWatchedAborted]), replayWatchedAborted, len(side.outcomes[replayWatchedClosed]), replayWatchedClosed),
			replaySide{side.schema + " schema", slices.Concat(side.outcomes[:]...)}))
	}
	if len(problems) == 0 && (committed > nextCommitted+nextUnresolved || nextCommitted > committed+unresolved) {
		problems = append(problems, replayRefusal(fmt.Sprintf("%s lost commit replies differ after the candidate migrations: C %d and U %d on the untouched schema allow %d to %d committed, C %d and U %d on the candidate-migrated schema allow %d to %d committed",
			pkg, committed, unresolved, committed, committed+unresolved, nextCommitted, nextUnresolved, nextCommitted, nextCommitted+nextUnresolved),
			replaySide{"untouched schema", slices.Concat(old[:]...)}, replaySide{"candidate-migrated schema", slices.Concat(next[:]...)}))
	}
	return problems
}

func replayUnmatched(old, next map[string][]string) (untouchedOnly, migratedOnly []string) {
	for key, before := range old {
		if after := next[key]; len(before) > len(after) {
			untouchedOnly = append(untouchedOnly, before[len(after):]...)
		}
	}
	for key, after := range next {
		if before := old[key]; len(after) > len(before) {
			migratedOnly = append(migratedOnly, after[len(before):]...)
		}
	}
	return untouchedOnly, migratedOnly
}

type replaySide struct {
	label string
	lines []string
}

func replayRefusal(head string, sides ...replaySide) error {
	var refusal strings.Builder
	refusal.WriteString(head)
	for _, side := range sides {
		for _, line := range slices.Sorted(slices.Values(side.lines)) {
			fmt.Fprintf(&refusal, "\non the %s: %s", side.label, line)
		}
	}
	return errors.New(refusal.String())
}
