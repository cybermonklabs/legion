package raw

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ProviderMinute is one minute of the deployment's record of the model provider (one line a
// minute): the project's uncached input tokens in the minute [Minute, Minute + 1m), the limit in
// force and its source and scope where an observation of it was made at or before the minute
// (none before the first), and the refusals the project's own limit gave (Own) and the provider
// gave (Provider). Uncached is kept as written, below zero too: a minute whose cached tokens the
// provider's series counted a minute after their input reads below zero.
type ProviderMinute struct {
	Minute   time.Time `json:"minute"`
	Uncached int64     `json:"uncached"`
	// Limit is the uncached input tokens a minute the limit in force allows; LimitSource names
	// where its value was observed, and LimitScope what it limits: "Claude" for the project's limit
	// over all its Claude models, a model's id for that model's own, none where the observation
	// names no one scope.
	Limit       *int64  `json:"limit"`
	LimitSource *string `json:"limit_source"`
	LimitScope  *string `json:"limit_scope"`
	Own         int64   `json:"own"`
	Provider    int64   `json:"provider"`
}

// providerMembers is every member of a provider minute's line, each of which it must hold.
var providerMembers = []string{"limit", "limit_scope", "limit_source", "minute", "own", "provider", "uncached"}

// ParseProviderMinute reads one line of the provider's record. It refuses a line that is not one
// JSON object of exactly providerMembers, a minute that is not a whole minute, a limit with no
// source or a source with no limit, and a count of refusals below zero.
func ParseProviderMinute(line []byte) (ProviderMinute, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(line, &members); err != nil {
		return ProviderMinute{}, fmt.Errorf("a provider minute is no JSON object: %w", err)
	}
	if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, providerMembers) {
		return ProviderMinute{}, fmt.Errorf("a provider minute holds the members %v, want %v", got, providerMembers)
	}
	var m ProviderMinute
	if err := json.Unmarshal(line, &m); err != nil {
		return ProviderMinute{}, fmt.Errorf("a provider minute does not read: %w", err)
	}
	switch at := m.Minute.UTC().Format(time.RFC3339); {
	case m.Minute.IsZero() || !m.Minute.Equal(m.Minute.Truncate(time.Minute)):
		return ProviderMinute{}, fmt.Errorf("a provider minute's minute %s is no whole minute", at)
	case (m.Limit == nil) != (m.LimitSource == nil):
		return ProviderMinute{}, fmt.Errorf("the provider minute %s names a limit or its source without the other", at)
	case m.Own < 0 || m.Provider < 0:
		return ProviderMinute{}, fmt.Errorf("the provider minute %s counts refusals below zero", at)
	}
	return m, nil
}

// LauncherLine is one line the launcher of one of the project's issue pods wrote: when, in which
// pod, and its text verbatim, as the raw directory holds one. The memory guard's lines among
// them are the record of its kills (ParseMemoryGuard).
type LauncherLine struct {
	Time time.Time `json:"time"`
	Pod  string    `json:"pod"`
	Text string    `json:"text"`
}

// ParseLauncherEntry reads one launcher line in any of the forms the collector reads one from: a
// Cloud Logging entry (timestamp, resource.labels.pod_name and textPayload, as `gcloud logging
// read --format=json` writes it), a row of an export of the launcher's lines ({timestamp, pod,
// text}), or a window's own line ({time, pod, text}). It refuses an element of none of them, and
// one that lacks its time, its pod or its text.
func ParseLauncherEntry(element []byte) (LauncherLine, error) {
	var entry struct {
		Timestamp   *time.Time `json:"timestamp"`
		Time        *time.Time `json:"time"`
		Pod         *string    `json:"pod"`
		Text        *string    `json:"text"`
		TextPayload *string    `json:"textPayload"`
		Resource    *struct {
			Labels struct {
				PodName *string `json:"pod_name"`
			} `json:"labels"`
		} `json:"resource"`
	}
	if err := json.Unmarshal(element, &entry); err != nil {
		return LauncherLine{}, fmt.Errorf("a launcher line is no JSON object of a launcher line's members: %w", err)
	}
	var line LauncherLine
	switch {
	case entry.TextPayload != nil && entry.Timestamp != nil && entry.Resource != nil && entry.Resource.Labels.PodName != nil:
		line = LauncherLine{Time: *entry.Timestamp, Pod: *entry.Resource.Labels.PodName, Text: *entry.TextPayload}
	case entry.Text != nil && entry.Pod != nil && (entry.Timestamp == nil) != (entry.Time == nil):
		at := entry.Timestamp
		if at == nil {
			at = entry.Time
		}
		line = LauncherLine{Time: *at, Pod: *entry.Pod, Text: *entry.Text}
	default:
		return LauncherLine{}, fmt.Errorf("%s is no launcher line: neither a log entry with its timestamp, pod and textPayload nor a row with "+
			"its time or timestamp, pod and text", bytes.TrimSpace(element))
	}
	line.Time = line.Time.UTC()
	if line.Time.IsZero() || line.Pod == "" || line.Text == "" {
		return LauncherLine{}, errors.New("a launcher line lacks its time, its pod or its text")
	}
	return line, nil
}

// memoryGuardPrefix is what every line of the launcher's memory guard starts with, the log line
// kind of the launcher the reader keeps.
const memoryGuardPrefix = "launcher: memory guard: "

// guardField is where a `key=value` field of a memory guard line starts.
var guardField = regexp.MustCompile(`(?:^| )([a-z_]+)=`)

// MemoryGuardLine is a line of the launcher's memory guard, read: its kind, the words before its
// first field ("ended", "stopped for this rise", "started", …), its `key=value` fields, and, for a
// line whose kind is followed by a colon ("off: …", "settings refused: …"), the text after it in
// Detail and no fields. A quoted value, the executable's name the guard writes last, is the text
// between its quotes.
type MemoryGuardLine struct {
	Kind   string
	Detail string
	Fields map[string]string
}

// ParseMemoryGuard reads text, a launcher line's text, as a line of the memory guard's. It answers
// false for a text that is no such line, and refuses one that names no kind, one that names a
// field twice, and an ended line, the record of a kill, without its pid as a number or its role.
func ParseMemoryGuard(text string) (MemoryGuardLine, bool, error) {
	rest, ok := strings.CutPrefix(text, memoryGuardPrefix)
	if !ok {
		return MemoryGuardLine{}, false, nil
	}
	rest = strings.TrimRight(rest, "\r\n")
	matches := guardField.FindAllStringSubmatchIndex(rest, -1)
	head := rest
	if len(matches) > 0 {
		head = rest[:matches[0][0]]
	}
	var line MemoryGuardLine
	if kind, detail, colon := strings.Cut(head, ":"); colon {
		line = MemoryGuardLine{Kind: strings.TrimSpace(kind), Detail: strings.TrimSpace(detail + rest[len(head):])}
	} else {
		line = MemoryGuardLine{Kind: strings.TrimSpace(head), Fields: make(map[string]string, len(matches))}
		for i, match := range matches {
			key, start, end := rest[match[2]:match[3]], match[1], len(rest)
			if i+1 < len(matches) {
				end = matches[i+1][0]
			}
			if _, twice := line.Fields[key]; twice {
				return MemoryGuardLine{}, true, fmt.Errorf("the memory guard line %q names %s twice", text, key)
			}
			if last := strings.LastIndex(rest, `"`); strings.HasPrefix(rest[start:], `"`) && last > start {
				line.Fields[key] = rest[start+1 : last]
				break
			}
			line.Fields[key] = rest[start:end]
		}
	}
	if line.Kind == "" {
		return MemoryGuardLine{}, true, fmt.Errorf("the memory guard line %q names no kind", text)
	}
	if _, numbered := line.PID(); line.Kill() && (!numbered || line.Role() == "") {
		return MemoryGuardLine{}, true, fmt.Errorf("the memory guard's kill line %q names no pid or no role", text)
	}
	return line, true, nil
}

// Kill says whether l is the record of a kill: the guard's line `ended`, which it writes for each
// process it ended.
func (l MemoryGuardLine) Kill() bool { return l.Kind == "ended" }

// PID is the pid l names, and whether it names one as a number.
func (l MemoryGuardLine) PID() (int, bool) {
	pid, err := strconv.Atoi(l.Fields["pid"])
	return pid, err == nil
}

// Role is the role l names ("none" for a process outside every role), "" where it names none.
func (l MemoryGuardLine) Role() string { return l.Fields["role"] }
