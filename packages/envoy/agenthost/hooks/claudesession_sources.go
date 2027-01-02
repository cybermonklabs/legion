package hooks

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

const (
	transcriptSuffix  = ".jsonl"
	keptSourcesSuffix = ".envoy-sources.ndjson"
	sourcesReadTime   = 4 * time.Second
	stateFileMaxAge   = 30 * 24 * time.Hour
	cloudSearchChunk  = 1024 * 1024
)

var (
	namesASession     = regexp.MustCompile(`"(?:requestSessionId|forkedFrom)"`)
	nativeSessionID   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	claudeSessionUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	cloudRow          = []byte(`"remoteSourced":true`)
)

type keptSources struct {
	complete bool
	sessions []string
}

type transcriptRow struct {
	uuid             *string
	sessionID        *string
	requestSessionID *string
	forkedFrom       *string
}

type claudeStart struct {
	run           *Invocation
	configDir     string
	kept          *keptSources
	claudeSession string
	transcript    string
	source        *string
	inPane        bool
	previous      servedBefore
	readUntil     time.Duration
}

func keepClaudeSources(ctx context.Context, run *Invocation, input openAsksInput, previous servedBefore) {
	if input.TranscriptPath == nil {
		return
	}
	transcript := *input.TranscriptPath
	session := input.SessionID
	if configured, ok := run.ConfiguredEnv("ENVOY_SESSION_ID"); ok {
		session = configured
	}
	bridge, bridged := run.Lookup("LEGION_CLAUDE_BRIDGE_SESSION")
	err := keepTranscriptSources(session, transcript, func(kept *keptSources) (keptSources, error) {
		return claudeSources(ctx, claudeStart{
			run:           run,
			configDir:     filepath.Dir(filepath.Dir(filepath.Dir(transcript))),
			kept:          kept,
			claudeSession: input.SessionID,
			transcript:    transcript,
			source:        input.Source,
			inPane:        bridged && bridge == input.SessionID,
			previous:      previous,
			readUntil:     run.SinceStart() + sourcesReadTime,
		})
	})
	if err == nil {
		err = pruneKeptSources(run, filepath.Dir(transcript))
	}
	if err != nil {
		run.Warnf("could not record from which sessions this transcript comes — %s", kit.MessageFor(err))
	}
}

func keptFileOf(transcript string) string {
	return transcript[:len(transcript)-len(transcriptSuffix)] + keptSourcesSuffix
}

func parseKept(text string) *keptSources {
	lines := strings.Split(text, "\n")
	cutOff := lines[len(lines)-1] != ""
	lines = lines[:len(lines)-1]
	type start struct {
		session  string
		complete bool
		sources  []string
	}
	starts := make([]start, 0, len(lines))
	for _, line := range lines {
		value, err := kit.DecodeJS([]byte(line))
		if err != nil {
			return nil
		}
		object, ok := value.(kit.Object)
		if !ok {
			return nil
		}
		session, _ := object.Get("session")
		complete, _ := object.Get("complete")
		sources, _ := object.Get("sources")
		sessionText, okSession := session.(string)
		completeFlag, okComplete := complete.(bool)
		list, okSources := sources.([]any)
		if !okSession || !okComplete || !okSources {
			return nil
		}
		texts := make([]string, 0, len(list))
		for _, item := range list {
			text, ok := item.(string)
			if !ok {
				return nil
			}
			texts = append(texts, text)
		}
		starts = append([]start{{sessionText, completeFlag, texts}}, starts...)
	}
	if len(starts) == 0 {
		return nil
	}
	kept := &keptSources{complete: !cutOff}
	seen := map[string]bool{}
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			kept.sessions = append(kept.sessions, id)
		}
	}
	for _, s := range starts {
		kept.complete = kept.complete && s.complete
		add(s.session)
	}
	for _, s := range starts {
		for _, id := range s.sources {
			add(id)
		}
	}
	return kept
}

func readKeptSources(transcript string) *keptSources {
	raw, err := os.ReadFile(keptFileOf(transcript))
	if err != nil {
		return nil
	}
	return parseKept(string(raw))
}

func keepTranscriptSources(session, transcript string, sources func(kept *keptSources) (keptSources, error)) error {
	if !strings.HasSuffix(transcript, transcriptSuffix) {
		return nil
	}
	kept := readKeptSources(transcript)
	found, failure := sources(kept)
	if failure != nil {
		found = keptSources{}
	}
	fresh := []string{}
	for _, id := range found.sessions {
		if id != session && (kept == nil || !containsString(kept.sessions, id)) {
			fresh = append(fresh, id)
		}
	}
	told := kept != nil && len(kept.sessions) > 0 && kept.sessions[0] == session && len(fresh) == 0 && (!kept.complete || found.complete)
	file := keptFileOf(transcript)
	if !told {
		if err := kit.MkdirAllMode(filepath.Dir(file), 0o700); err != nil {
			return err
		}
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
	if told {
		flags = os.O_RDWR
	}
	handle, err := os.OpenFile(file, flags, 0o600)
	if err != nil {
		return kit.NodeError(err, "open", file, "")
	}
	if !told {
		listed := make([]any, len(fresh))
		for i, id := range fresh {
			listed[i] = id
		}
		line := kit.StringifyValue(kit.Object{{Key: "session", Value: session}, {Key: "complete", Value: found.complete}, {Key: "sources", Value: listed}})
		if _, err := handle.WriteString(line + "\n"); err != nil {
			_ = handle.Close()
			return kit.NodeError(err, "write", "", "")
		}
	}
	if err := syscall.Fdatasync(int(handle.Fd())); err != nil {
		_ = handle.Close()
		return kit.NodeError(err, "fdatasync", "", "")
	}
	if err := handle.Close(); err != nil {
		return kit.NodeError(err, "close", "", "")
	}
	return failure
}

func pruneKeptSources(run *Invocation, directory string) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return kit.NodeError(err, "scandir", directory, "")
	}
	for _, entry := range entries {
		file := filepath.Join(directory, entry.Name())
		if !strings.HasSuffix(file, keptSourcesSuffix) {
			continue
		}
		if fileExists(file[:len(file)-len(keptSourcesSuffix)] + transcriptSuffix) {
			continue
		}
		if !writtenLongAgo(run, file) {
			continue
		}
		if err := kit.RemoveForce(file); err != nil {
			return err
		}
	}
	return nil
}

func writtenLongAgo(run *Invocation, file string) bool {
	info, err := os.Stat(file)
	if err != nil {
		return false
	}
	modified := float64(info.ModTime().UnixNano()) / 1e6
	return float64(run.Now().UnixMilli())-modified > float64(stateFileMaxAge.Milliseconds())
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func containsString(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

func readTranscriptRow(line string) transcriptRow {
	value, err := kit.DecodeJS([]byte(line))
	if err != nil {
		return transcriptRow{}
	}
	object, ok := value.(kit.Object)
	if !ok {
		return transcriptRow{}
	}
	text := func(key string) *string {
		got, _ := object.Get(key)
		if s, ok := got.(string); ok {
			return &s
		}
		return nil
	}
	row := transcriptRow{uuid: text("uuid"), sessionID: text("sessionId"), requestSessionID: text("requestSessionId")}
	if forked, ok := object.Get("forkedFrom"); ok {
		if forkedObject, ok := forked.(kit.Object); ok {
			if id, ok := forkedObject.Get("sessionId"); ok {
				if s, ok := id.(string); ok {
					row.forkedFrom = &s
				}
			}
		}
	}
	return row
}

func readLinesUntil(run *Invocation, path string, until time.Duration, take func(line string) bool) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
		return false, kit.NodeError(err, "open", path, "")
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 64*1024)
	var pending []byte
	emit := func(line []byte) (bool, bool) {
		if run.SinceStart() >= until {
			return false, false
		}
		return take(string(line)), true
	}
	for {
		chunk, readErr := reader.ReadSlice('\n')
		pending = append(pending, chunk...)
		if readErr == bufio.ErrBufferFull {
			continue
		}
		if readErr != nil && readErr != io.EOF {
			return false, kit.NodeError(readErr, "read", "", "")
		}
		atEnd := readErr == io.EOF
		for {
			at := bytes.IndexAny(pending, "\r\n")
			if at < 0 {
				break
			}
			end := at + 1
			if pending[at] == '\r' {
				if at+1 < len(pending) && pending[at+1] == '\n' {
					end = at + 2
				} else if at+1 == len(pending) && !atEnd {
					break
				}
			}
			line := pending[:at]
			keepOn, inTime := emit(line)
			if !inTime {
				return false, nil
			}
			if !keepOn {
				return true, nil
			}
			pending = pending[end:]
		}
		if atEnd {
			if len(pending) > 0 {
				keepOn, inTime := emit(bytes.TrimSuffix(pending, []byte("\r")))
				if !inTime {
					return false, nil
				}
				_ = keepOn
			}
			return true, nil
		}
		pending = append([]byte(nil), pending...)
	}
}

func namedSessions(run *Invocation, transcript string, until time.Duration) ([]string, error) {
	var named []string
	_, err := readLinesUntil(run, transcript, until, func(line string) bool {
		if !namesASession.MatchString(line) {
			return true
		}
		row := readTranscriptRow(line)
		for _, id := range []*string{row.requestSessionID, row.forkedFrom} {
			if id == nil {
				continue
			}
			for i, existing := range named {
				if existing == *id {
					named = append(named[:i], named[i+1:]...)
					break
				}
			}
			named = append(named, *id)
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(named))
	for i := len(named) - 1; i >= 0; i-- {
		out = append(out, named[i])
	}
	return out, nil
}

type transcriptCopy struct {
	rows bool
	from *string
}

func readCopy(run *Invocation, transcript string, until time.Duration) (transcriptCopy, error) {
	copied := transcriptCopy{}
	read, err := readLinesUntil(run, transcript, until, func(line string) bool {
		row := readTranscriptRow(line)
		if row.uuid == nil {
			return true
		}
		same := row.forkedFrom != nil && (!copied.rows || (copied.from != nil && *copied.from == *row.forkedFrom))
		if same {
			copied = transcriptCopy{rows: true, from: row.forkedFrom}
		} else {
			copied = transcriptCopy{rows: true}
		}
		return same
	})
	if err != nil {
		return transcriptCopy{}, err
	}
	if !read {
		return transcriptCopy{rows: true}, nil
	}
	return copied, nil
}

func launchedFrom(run *Invocation, args *processArguments, until time.Duration) (*string, error) {
	resumed := forkedConversation(args)
	if resumed == nil || claudeSessionUUID.MatchString(*resumed) {
		return resumed, nil
	}
	if !filepath.IsAbs(*resumed) || !strings.HasSuffix(*resumed, transcriptSuffix) {
		return nil, nil
	}
	var last *string
	read, err := readLinesUntil(run, *resumed, until, func(line string) bool {
		if strings.Contains(line, `"uuid":`) {
			kept := line
			last = &kept
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if last == nil || !read {
		return nil, nil
	}
	return readTranscriptRow(*last).sessionID, nil
}

func placeOf(configDir, session string) (string, bool) {
	if !nativeSessionID.MatchString(session) {
		return "", false
	}
	projects := filepath.Join(configDir, "projects")
	entries, err := os.ReadDir(projects)
	if err != nil {
		return "", false
	}
	var transcripts []string
	for _, entry := range entries {
		transcripts = append(transcripts, filepath.Join(projects, entry.Name(), session+transcriptSuffix))
	}
	var places []string
	for _, transcript := range transcripts {
		if fileExists(transcript) {
			places = append(places, transcript)
		}
	}
	if len(places) == 0 {
		for _, transcript := range transcripts {
			if fileExists(keptFileOf(transcript)) {
				places = append(places, transcript)
			}
		}
	}
	if len(places) != 1 {
		return "", false
	}
	return places[0], true
}

func holdsNoCloudRow(run *Invocation, transcript string, until time.Duration) bool {
	file, err := os.Open(transcript)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false
	}
	size := info.Size()
	var read int64
	for read < size {
		if run.SinceStart() >= until {
			return false
		}
		from := read - int64(len(cloudRow)) + 1
		if from < 0 {
			from = 0
		}
		length := size - from
		if length > cloudSearchChunk {
			length = cloudSearchChunk
		}
		chunk := make([]byte, length)
		n, err := file.ReadAt(chunk, from)
		if err != nil && err != io.EOF {
			return false
		}
		end := from + int64(n)
		if end <= read {
			return false
		}
		if bytes.Contains(chunk[:n], cloudRow) {
			return false
		}
		read = end
	}
	return true
}

func claudeSources(ctx context.Context, start claudeStart) (keptSources, error) {
	run := start.run
	launch := func() *processArguments { return run.commandLine(ctx, run.Getppid()) }
	resuming := start.source != nil && (*start.source == "resume" || *start.source == "compact")
	if start.kept != nil && start.kept.complete && resuming {
		return keptSources{complete: addsOnlyItsOwnWords(launch(), start.inPane)}, nil
	}
	copied, err := readCopy(run, start.transcript, start.readUntil)
	if err != nil {
		return keptSources{}, err
	}
	firstOfProcess := start.previous.kind == servedNothing || (start.previous.kind == servedSession && start.previous.id == start.claudeSession)
	began := start.source != nil && *start.source == "startup" && firstOfProcess && !copied.rows
	if began && opensNoConversation(launch(), start.inPane) {
		return keptSources{complete: true}, nil
	}
	left, proven, err := sessionLeft(run, start, copied, firstOfProcess, launch)
	if err != nil {
		return keptSources{}, err
	}
	if left == nil {
		named, err := namedSessions(run, start.transcript, start.readUntil)
		if err != nil {
			return keptSources{}, err
		}
		return keptSources{sessions: named}, nil
	}
	from, ok := placeOf(start.configDir, *left)
	if !ok {
		return keptSources{sessions: []string{*left}}, nil
	}
	ofLeft := readKeptSources(from)
	if ofLeft == nil {
		named, err := namedSessions(run, from, start.readUntil)
		if err != nil {
			return keptSources{}, err
		}
		return keptSources{sessions: append([]string{*left}, named...)}, nil
	}
	complete := proven && ofLeft.complete && holdsNoCloudRow(run, from, start.readUntil)
	return keptSources{complete: complete, sessions: ofLeft.sessions}, nil
}

func sessionLeft(run *Invocation, start claudeStart, copied transcriptCopy, firstOfProcess bool, launch func() *processArguments) (*string, bool, error) {
	var served *string
	if start.previous.kind == servedSession {
		id := start.previous.id
		served = &id
	}
	source := ""
	if start.source != nil {
		source = *start.source
	}
	if start.source != nil && source == "clear" {
		return served, !copied.rows, nil
	}
	if start.source == nil || source != "fork" {
		return nil, false, nil
	}
	if copied.rows {
		return copied.from, true, nil
	}
	if firstOfProcess {
		id, err := launchedFrom(run, launch(), start.readUntil)
		return id, true, err
	}
	return served, false, nil
}
