package hook

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	sourcesReadTimeout = 4000 * time.Millisecond
	sourcesLimit       = 100
	keptSourcesSuffix  = ".envoy-sources.ndjson"
)

type codexKept struct {
	complete bool
	sessions []string
}

func codexKeptFile(transcript string) string {
	return strings.TrimSuffix(transcript, ".jsonl") + keptSourcesSuffix
}

func parseCodexKept(text string) *codexKept {
	lines := strings.Split(text, "\n")
	cutOff := lines[len(lines)-1] != ""
	lines = lines[:len(lines)-1]
	if len(lines) == 0 {
		return nil
	}
	type start struct {
		session  string
		complete bool
		sources  []string
	}
	starts := make([]start, 0, len(lines))
	for index := len(lines) - 1; index >= 0; index-- {
		value, err := hookkit.DecodeJS([]byte(lines[index]))
		if err != nil {
			return nil
		}
		object, ok := value.(hookkit.Object)
		if !ok {
			return nil
		}
		sessionValue, _ := object.Get("session")
		completeValue, _ := object.Get("complete")
		sourcesValue, _ := object.Get("sources")
		session, okSession := sessionValue.(string)
		complete, okComplete := completeValue.(bool)
		list, okList := sourcesValue.([]any)
		if !okSession || !okComplete || !okList {
			return nil
		}
		each := start{session: session, complete: complete}
		for _, item := range list {
			text, ok := item.(string)
			if !ok {
				return nil
			}
			each.sources = append(each.sources, text)
		}
		starts = append(starts, each)
	}
	kept := &codexKept{complete: !cutOff}
	seen := map[string]bool{}
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			kept.sessions = append(kept.sessions, id)
		}
	}
	for _, each := range starts {
		kept.complete = kept.complete && each.complete
		add(each.session)
	}
	for _, each := range starts {
		for _, source := range each.sources {
			add(source)
		}
	}
	return kept
}

func readCodexKept(transcript string) *codexKept {
	content, err := nodeReadFile(codexKeptFile(transcript))
	if err != nil {
		return nil
	}
	return parseCodexKept(string(bytesToJSString(content)))
}

func bytesToJSString(content []byte) string {
	return strings.ToValidUTF8(string(content), "\uFFFD")
}

func hasString(values []string, value string) bool {
	for _, each := range values {
		if each == value {
			return true
		}
	}
	return false
}

func keepCodexTranscriptSources(session, transcript string, sources func(kept *codexKept) (codexKept, error)) error {
	if !strings.HasSuffix(transcript, ".jsonl") {
		return nil
	}
	kept := readCodexKept(transcript)
	found, failure := sources(kept)
	if failure != nil {
		found = codexKept{sessions: []string{}}
	}
	fresh := []string{}
	for _, id := range found.sessions {
		if id != session && (kept == nil || !hasString(kept.sessions, id)) {
			fresh = append(fresh, id)
		}
	}
	told := kept != nil && len(kept.sessions) > 0 && kept.sessions[0] == session && len(fresh) == 0 && (!kept.complete || found.complete)
	file := codexKeptFile(transcript)
	if !told {
		if err := hookkit.MkdirAllMode(filepath.Dir(file), 0o700); err != nil {
			return err
		}
	}
	flags := os.O_RDWR
	if !told {
		flags = os.O_WRONLY | os.O_APPEND | os.O_CREATE
	}
	handle, err := os.OpenFile(file, flags, 0o600)
	if err != nil {
		return hookkit.NodeError(err, "open", file, "")
	}
	if !told {
		line := hookkit.StringifyValue(hookkit.Object{
			{Key: "session", Value: session},
			{Key: "complete", Value: found.complete},
			{Key: "sources", Value: fresh},
		}) + "\n"
		if _, err := handle.WriteString(line); err != nil {
			_ = handle.Close()
			return hookkit.NodeError(err, "write", "", "")
		}
	}
	if err := handle.Sync(); err != nil {
		_ = handle.Close()
		return hookkit.NodeError(err, "fdatasync", "", "")
	}
	if err := handle.Close(); err != nil {
		return hookkit.NodeError(err, "close", "", "")
	}
	return failure
}

func semverSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func releaseTellsStartsApart(version string) bool {
	at := 0
	for at < len(version) && (semverSpace(version[at]) || version[at] == '=' || version[at] == 'v') {
		at++
	}
	var parts [3]uint64
	for index := range parts {
		begin := at
		for at < len(version) && version[at] >= '0' && version[at] <= '9' {
			at++
		}
		if at == begin {
			return false
		}
		number, err := strconv.ParseUint(version[begin:at], 10, 64)
		if err != nil {
			return false
		}
		parts[index] = number
		if index < 2 {
			if at >= len(version) || version[at] != '.' {
				return false
			}
			at++
		}
	}
	if at < len(version) && version[at] == '-' {
		at++
		begin := at
		for at < len(version) && version[at] != '+' && !semverSpace(version[at]) {
			at++
		}
		if at > begin {
			return false
		}
	}
	if at < len(version) && version[at] == '+' {
		for at < len(version) && !semverSpace(version[at]) {
			at++
		}
	}
	for ; at < len(version); at++ {
		if !semverSpace(version[at]) {
			return false
		}
	}
	switch {
	case parts[0] != 0:
		return true
	case parts[1] != 155:
		return parts[1] > 155
	default:
		return true
	}
}

func equalOptional(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (r *Run) codexSources(home string, kept *codexKept, readUntil time.Duration, rollout string, source *string, thread string) (codexKept, error) {
	sourceIs := func(name string) bool { return source != nil && *source == name }
	if kept != nil && kept.complete && (sourceIs("resume") || sourceIs("compact")) {
		return codexKept{complete: true, sessions: []string{}}, nil
	}
	own := readStart(rollout)
	if own == nil {
		return codexKept{sessions: []string{}}, nil
	}
	proven := own.thread == thread && own.release != nil && releaseTellsStartsApart(*own.release) && own.turnIsFirst && equalOptional(own.goesOnFrom, own.parent)
	if own.parent == nil {
		return codexKept{complete: proven && sourceIs("startup"), sessions: []string{}}, nil
	}
	sessions := []string{}
	parent := own.parent
	for parent != nil && !hasString(sessions, *parent) && len(sessions) <= sourcesLimit {
		if r.SinceStart() >= readUntil {
			return codexKept{sessions: append(sessions, *parent)}, nil
		}
		at, ok, err := firstRollout(home, *parent)
		if err != nil {
			return codexKept{}, err
		}
		var link *rolloutStart
		if ok {
			link = readStart(at)
		}
		var ofParent *codexKept
		if ok && link != nil {
			ofParent = readCodexKept(at)
		}
		if ofParent != nil {
			complete := proven && sourceIs("fork") && len(sessions) == 0 && ofParent.complete
			return codexKept{complete: complete, sessions: append(sessions, ofParent.sessions...)}, nil
		}
		sessions = append(sessions, *parent)
		parent = nil
		if link != nil {
			parent = link.parent
		}
	}
	return codexKept{sessions: sessions}, nil
}

func (r *Run) keepCodexSources(transcript string, input *codexStartInput, home string, readMs time.Duration) {
	session := input.SessionID
	if pod, ok := r.podSession(); ok {
		session = pod
	}
	err := keepCodexTranscriptSources(session, transcript, func(kept *codexKept) (codexKept, error) {
		return r.codexSources(home, kept, r.SinceStart()+min(readMs, sourcesReadTimeout), transcript, input.Source, input.SessionID)
	})
	if err != nil {
		r.ErrRaw("envoy: could not record from which sessions this transcript comes — " + hookkit.MessageFor(err) + "\n")
	}
}
