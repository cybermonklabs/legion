package hooks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

type sourceRow struct {
	Session  string   `json:"session"`
	Complete bool     `json:"complete"`
	Sources  []string `json:"sources"`
}

func sourceFile(transcript string) string {
	return strings.TrimSuffix(transcript, ".jsonl") + ".envoy-sources.ndjson"
}

func keptSources(transcript string) (bool, []string) {
	data, err := readLimited(sourceFile(transcript))
	if err != nil || len(data) == 0 {
		return false, nil
	}
	last := bytes.LastIndexByte(data, '\n')
	if last < 0 {
		return false, nil
	}
	complete := last == len(data)-1
	var sessions []string
	rows := bytes.Split(data[:last], []byte{'\n'})
	for _, line := range slices.Backward(rows) {
		var row sourceRow
		if json.Unmarshal(line, &row) != nil || row.Session == "" {
			return false, nil
		}
		complete = complete && row.Complete
		for _, name := range append([]string{row.Session}, row.Sources...) {
			if validSession(name) && !slices.Contains(sessions, name) {
				sessions = append(sessions, name)
			}
		}
	}
	return complete, sessions
}

func keepSources(ctx context.Context, path, session string, complete bool, sources []string) error {
	if !strings.HasSuffix(path, ".jsonl") || !validSession(session) {
		return nil
	}
	file := sourceFile(path)
	unlock, err := lockFile(ctx, file+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	keptComplete, kept := keptSources(path)
	newSources := []string{}
	for _, source := range sources {
		if validSession(source) && source != session && !slices.Contains(kept, source) && !slices.Contains(newSources, source) {
			newSources = append(newSources, source)
		}
	}
	if len(kept) > 0 && kept[0] == session && len(newSources) == 0 && (!keptComplete || complete) {
		return nil
	}
	row, err := jsonBytes(sourceRow{session, complete, newSources})
	if err != nil {
		return err
	}
	record, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, err = record.Write(append(row, '\n'))
	return errors.Join(err, record.Close())
}

func scanTranscript(ctx context.Context, path string, read func([]byte) bool) error {
	file, err := openRegular(path)
	if err != nil {
		return err
	}
	defer file.Close()
	var reader io.Reader = file
	if strings.HasSuffix(path, ".zst") {
		decoder, err := zstd.NewReader(file, zstd.WithDecoderMaxMemory(32<<20), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return err
		}
		defer decoder.Close()
		reader = decoder
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 32<<10), fileLimit)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !read(scanner.Bytes()) {
			return nil
		}
	}
	return scanner.Err()
}

type claudeRow struct {
	UUID       string `json:"uuid"`
	Request    string `json:"requestSessionId"`
	Session    string `json:"sessionId"`
	ForkedFrom *struct {
		Session string `json:"sessionId"`
	} `json:"forkedFrom"`
	Remote bool `json:"remoteSourced"`
}

func claudeTranscriptNames(ctx context.Context, path string) (copyFrom string, rows, local bool, names []string) {
	local = true
	err := scanTranscript(ctx, path, func(line []byte) bool {
		var row claudeRow
		if json.Unmarshal(line, &row) != nil {
			local = false
			return true
		}
		if row.Remote {
			local = false
		}
		fork := ""
		if row.ForkedFrom != nil {
			fork = row.ForkedFrom.Session
		}
		for _, id := range []string{row.Request, fork} {
			if !validSession(id) {
				continue
			}
			if at := slices.Index(names, id); at >= 0 {
				names = slices.Delete(names, at, at+1)
			}
			names = append(names, id)
		}
		if row.UUID != "" {
			if !rows {
				copyFrom = fork
			} else if fork != copyFrom {
				copyFrom = ""
			}
			rows = true
		}
		return true
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		local = false
		copyFrom = ""
		rows = true
	}
	slices.Reverse(names)
	return
}

func (h hook) claudeSources(ctx context.Context, input claudeStartInput, prior string) error {
	ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	session := first(h.env("ENVOY_SESSION_ID"), input.Session)
	copyFrom, rows, local, names := claudeTranscriptNames(ctx, input.Transcript)
	complete := false
	args := processArguments(ctx, h.harnessPID(ctx))
	kept, _ := keptSources(input.Transcript)
	switch {
	case kept && (input.Source == "resume" || input.Source == "compact"):
		complete = local && claudeOwnConversation(args, true, h.env("LEGION_CLAUDE_BRIDGE_SESSION") == input.Session)
	case input.Source == "startup" && (prior == "" || prior == input.Session) && !rows:
		complete = local && h.pluginData() != "" && claudeOwnConversation(args, false, h.env("LEGION_CLAUDE_BRIDGE_SESSION") == input.Session)
	case input.Source == "fork" || input.Source == "clear":
		from, proven := copyFrom, copyFrom != ""
		if input.Source == "clear" {
			from, proven = prior, !rows
		}
		if from == "" && input.Source == "fork" {
			from = prior
		}
		if validSession(from) && from != input.Session {
			names = append([]string{from}, names...)
			projects := filepath.Dir(filepath.Dir(input.Transcript))
			if other := uniqueClaudeTranscript(projects, from); other != "" {
				verified, ancestry := keptSources(other)
				_, _, localOther, seen := claudeTranscriptNames(ctx, other)
				names = append(names, ancestry...)
				names = append(names, seen...)
				complete = proven && verified && localOther && local
			}
		}
	}
	return keepSources(ctx, input.Transcript, session, complete, names)
}

func uniqueClaudeTranscript(projects, session string) string {
	entries, _ := os.ReadDir(projects)
	var found []string
	var sidecars []string
	for _, entry := range entries {
		path := filepath.Join(projects, entry.Name(), session+".jsonl")
		if _, err := os.Stat(path); err == nil {
			found = append(found, path)
		} else if _, err := os.Stat(sourceFile(path)); err == nil {
			sidecars = append(sidecars, path)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	if len(found) == 0 && len(sidecars) == 1 {
		return sidecars[0]
	}
	return ""
}

func claudeOwnConversation(args []string, alsoResume, inPane bool) bool {
	if len(args) == 0 || !strings.Contains(filepath.Base(args[0]), "claude") {
		return false
	}
	for len(args) > 1 {
		args = args[1:]
		word := args[0]
		if word == "--" {
			break
		}
		if !strings.HasPrefix(word, "-") || word == "-" {
			continue
		}
		name, value, attached := strings.Cut(word, "=")
		kind, known := claudeHarmless[name]
		if inPane && !known {
			kind, known = claudePaneOptions[name]
		}
		if alsoResume && !known {
			kind, known = claudeResumeOptions[name]
		}
		if !known || kind == "flag" && attached {
			return false
		}
		if !attached && len(args) > 1 && (kind == "value" || kind == "optional" && !strings.HasPrefix(args[1], "-")) {
			value = args[1]
			args = args[1:]
		}
		if (name == "--resume" || name == "-r") && strings.HasSuffix(value, ".jsonl") {
			return false
		}
	}
	return true
}

type codexHistory struct {
	Thread  string `json:"id"`
	Version string `json:"cli_version"`
	Parent  string `json:"forked_from_id"`
	From    *struct {
		Thread string `json:"thread_id"`
	} `json:"history_base"`
	FirstTurn bool `json:"-"`
}

type rolloutLine struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

func codexRolloutStart(ctx context.Context, path string) (codexHistory, bool) {
	var history codexHistory
	var read bool
	_ = scanTranscript(ctx, path, func(line []byte) bool {
		var row rolloutLine
		if json.Unmarshal(line, &row) != nil {
			return false
		}
		if !read {
			if row.Type != "session_meta" || json.Unmarshal(row.Payload, &history) != nil || !threadUUID(history.Thread) {
				return false
			}
			read = true
			return true
		}
		var event struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(row.Payload, &event) != nil {
			return false
		}
		if row.Type == "event_msg" && event.Type == "thread_settings_applied" {
			return true
		}
		history.FirstTurn = row.Type == "event_msg" && event.Type == "task_started"
		return false
	})
	return history, read
}

func codexParents(ctx context.Context, home, rollout string) []string {
	var parents []string
	for len(parents) < 64 && ctx.Err() == nil {
		start, ok := codexRolloutStart(ctx, rollout)
		if !ok || !threadUUID(start.Parent) || slices.Contains(parents, start.Parent) {
			break
		}
		parents = append(parents, start.Parent)
		rollout = findCodexRollout(ctx, home, start.Parent)
		if rollout == "" {
			break
		}
	}
	return parents
}

func findCodexAncestor(ctx context.Context, home, rollout, target string) bool {
	return slices.Contains(codexParents(ctx, home, rollout), target)
}

func findCodexRollout(ctx context.Context, home, thread string) string {
	var found string
	for _, dir := range []string{"sessions", "archived_sessions"} {
		_ = filepath.WalkDir(filepath.Join(home, dir), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if !entry.IsDir() {
				parts := rolloutName.FindStringSubmatch(entry.Name())
				if len(parts) == 3 && strings.EqualFold(parts[2], thread) {
					found = path
					return filepath.SkipAll
				}
			}
			return nil
		})
		if found != "" {
			return found
		}
	}
	return ""
}

func (h hook) codexSources(ctx context.Context, record codexRecord) error {
	ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	session := h.resolvedSession(record.Session)
	kind := ""
	if record.Source != nil {
		kind = *record.Source
	}
	if kept, _ := keptSources(record.Transcript); kept && (kind == "resume" || kind == "compact") {
		return keepSources(ctx, record.Transcript, session, true, nil)
	}
	start, known := codexRolloutStart(ctx, record.Transcript)
	if !known {
		return keepSources(ctx, record.Transcript, session, false, nil)
	}
	base := ""
	if start.From != nil {
		base = start.From.Thread
	}
	proven := start.Thread == record.Session && codexProvenanceVersion(start.Version) && start.FirstTurn && base == start.Parent
	if start.Parent == "" {
		return keepSources(ctx, record.Transcript, session, proven && kind == "startup", nil)
	}
	ancestry := codexParents(ctx, record.Home, record.Transcript)
	if threadUUID(start.Parent) {
		if path := findCodexRollout(ctx, record.Home, start.Parent); path != "" {
			verified, parents := keptSources(path)
			if len(parents) > 0 {
				return keepSources(ctx, record.Transcript, session, proven && verified && kind == "fork", parents)
			}
		}
	}
	return keepSources(ctx, record.Transcript, session, false, ancestry)
}

func codexProvenanceVersion(version string) bool {
	var major, minor int
	if n, _ := fmt.Sscanf(version, "%d.%d.", &major, &minor); n < 2 {
		return false
	}
	return major > 0 || minor >= 155
}

func codexPersonTurn(ctx context.Context, path, turn string) bool {
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	for {
		kind, it, err := latestCodexTurn(path)
		if err != nil {
			return false
		}
		if it == turn {
			return kind == "user"
		}
		if !pause(ctx, 20*time.Millisecond) {
			return false
		}
	}
}

func latestCodexTurn(path string) (string, string, error) {
	file, err := openRegular(path)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", "", err
	}
	start := max(0, info.Size()-fileLimit)
	data, err := io.ReadAll(io.NewSectionReader(file, start, info.Size()-start))
	if err != nil {
		return "", "", err
	}
	lines := bytes.Split(data, []byte{'\n'})
	for _, line := range slices.Backward(lines) {
		if !bytes.Contains(line, []byte(`"task_started"`)) {
			continue
		}
		var row struct {
			Payload struct {
				Type        string `json:"type"`
				Turn        string `json:"turn_id"`
				Attribution struct {
					Trigger string `json:"turn_trigger"`
				} `json:"turn_attribution"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &row) != nil {
			return "", "", nil
		}
		if row.Payload.Type == "task_started" {
			return row.Payload.Attribution.Trigger, row.Payload.Turn, nil
		}
	}
	return "", "", nil
}

func readRecordTakes(file, session string, seen map[string]bool) {
	data, err := readLimited(file)
	if err != nil {
		return
	}
	last := bytes.LastIndexByte(data, '\n')
	if last < 0 {
		return
	}
	staged, confirmed := map[string]string{}, map[string]bool{}
	confirmedIDs := map[string]bool{}
	initialized := false
	for _, line := range bytes.Split(data[:last], []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var row struct {
			Format  int    `json:"format"`
			ID      string `json:"id"`
			Session string `json:"sessionId"`
			Journal string `json:"journalId"`
			Kind    string `json:"kind"`
			Payload struct {
				Confirmation string `json:"confirmation"`
				Completion   string `json:"completionId"`
				Identity     struct {
					Person struct {
						ID string `json:"id"`
					} `json:"person"`
				} `json:"identity"`
				Outcome struct {
					Kind     string          `json:"kind"`
					Shown    json.RawMessage `json:"shown"`
					Evidence struct {
						Kind string `json:"kind"`
					} `json:"evidence"`
				} `json:"outcome"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &row) != nil || row.Format != 1 || row.Session != session || row.Journal != session || row.ID == "" {
			return
		}
		switch row.Kind {
		case "initialization":
			initialized = true
		case "completion":
			if id := row.Payload.Identity.Person.ID; id != "" {
				out := row.Payload.Outcome
				if row.Payload.Confirmation == "confirmed" && (string(out.Shown) == "true" || out.Kind == "answered-command" || out.Kind == "legacy-unknown" && (out.Evidence.Kind == "conversation" || out.Evidence.Kind == "take")) {
					confirmed[id] = true
				}
				if row.Payload.Confirmation == "unconfirmed-host" {
					staged[row.ID] = id
				}
			}
		case "display-confirmed":
			if row.Payload.Completion != "" {
				confirmedIDs[row.Payload.Completion] = true
			}
		}
	}
	if !initialized {
		return
	}
	for id := range confirmed {
		seen[id] = true
	}
	for id, person := range staged {
		if confirmedIDs[id] {
			seen[person] = true
		}
	}
}
