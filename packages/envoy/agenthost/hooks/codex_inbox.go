package hooks

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const inboxContextMax = 10_000
const inboxHeading = "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):"
const repeatLine = "This may be a repeat: you or another session may have handled this message already."
const legacyRepeatLine = "This may be a repeat: the session ended before it could tell whether you had this message."

type takenMessage struct {
	Session string `json:"sessionId"`
	Message string `json:"messageId"`
}

type statusLine struct {
	Of      string          `json:"of"`
	Session string          `json:"session"`
	Outage  json.RawMessage `json:"outage"`
	IsOver  bool            `json:"isOver"`
}

type inboxItem struct {
	Content     *string         `json:"content"`
	Message     string          `json:"dispatchMessageId"`
	Attempt     *int            `json:"dispatchAttempt"`
	Take        *takenMessage   `json:"take"`
	Status      bool            `json:"status"`
	MayBeRepeat bool            `json:"mayBeRepeat"`
	Gap         bool            `json:"retentionGap"`
	GapShown    bool            `json:"gapShown"`
	Line        *statusLine     `json:"line"`
	Raw         json.RawMessage `json:"-"`
}

func (i inboxItem) text() string {
	text := *i.Content
	if i.MayBeRepeat && !strings.HasSuffix(text, "\n"+repeatLine) && !strings.HasSuffix(text, "\n"+legacyRepeatLine) {
		text += "\n" + repeatLine
	}
	if i.Message != "" {
		label := "A person wrote to you from Dispatch (message " + i.Message
		if i.Attempt != nil {
			label += fmt.Sprintf(", attempt %d", *i.Attempt)
		}
		text = label + "):\n" + text
	}
	return text
}

func readInboxItem(path string) (inboxItem, error) {
	var item inboxItem
	raw, err := readLimited(path)
	if err != nil {
		return item, err
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return item, err
	}
	if item.Content == nil {
		return item, errors.New("Codex inbox item has no text")
	}
	item.Raw = raw
	return item, nil
}

type hookProcess struct {
	PID        int    `json:"pid"`
	Started    string `json:"started"`
	Generation string `json:"generation,omitempty"`
}

type hookTake struct {
	Hook  hookProcess `json:"hook"`
	Codex hookProcess `json:"codex"`
	Turn  *string     `json:"turnId"`
	Tool  *string     `json:"toolUseId"`
}

type namedInboxItem struct {
	Name string
	Item inboxItem
}

type inboxCompletionError struct{ error }

func inboxDir(base, session string) string {
	return filepath.Join(base, "codex-inbox", encodedSegment(session))
}

func listInbox(path string) []string {
	entries, _ := os.ReadDir(path)
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, entry.Name())
		}
	}
	return names
}

func (h hook) drainCodexInbox(ctx context.Context, base string, input codexTurn, statusOnly bool) error {
	inbox := inboxDir(base, input.Session)
	if len(listInbox(filepath.Join(inbox, "waiting"))) == 0 && len(listInbox(filepath.Join(inbox, "taken"))) == 0 {
		return nil
	}
	unlock, err := lockFile(ctx, filepath.Join(inbox, "hook.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	h.returnLostStatuses(ctx, inbox)
	waiting, taken := filepath.Join(inbox, "waiting"), filepath.Join(inbox, "taken")
	names := listInbox(waiting)
	if len(names) == 0 {
		return nil
	}
	if err := os.MkdirAll(taken, 0700); err != nil {
		return err
	}
	reservation := uuid.NewString()
	var batch []namedInboxItem
	var text strings.Builder
	text.WriteString(inboxHeading)
	var processNote *hookTake
	rollback := func() error {
		var err error
		for _, row := range batch {
			if moved := os.Rename(filepath.Join(taken, row.Name), filepath.Join(waiting, row.Name)); moved != nil {
				err = errors.Join(err, moved)
				continue
			}
			_ = removeFile(filepath.Join(inbox, "takes", row.Name, reservation+".json"))
		}
		return err
	}
	for _, name := range names {
		if ctx.Err() != nil {
			break
		}
		item, err := readInboxItem(filepath.Join(waiting, name))
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				h.warn("mail waits until it can be read — %v", err)
			}
			continue
		}
		if statusOnly && !item.Status {
			continue
		}
		line := item.text()
		if text.Len()+2+len(line) > inboxContextMax {
			break
		}
		if processNote == nil {
			pid := h.harnessPID(ctx)
			selfStart, codexStart := processStarted(ctx, os.Getpid()), processStarted(ctx, pid)
			if selfStart == "" || codexStart == "" {
				return errors.New("could not name the Codex hook processes; the message is still waiting")
			}
			record := readCodexRecord(sharedCodexRecord(base, pid, input.Session))
			codex := hookProcess{PID: pid, Started: codexStart}
			if record.Started != nil && *record.Started == codexStart {
				codex.Generation = record.Generation
			}
			processNote = &hookTake{Hook: hookProcess{PID: os.Getpid(), Started: selfStart}, Codex: codex, Turn: nullable(input.Turn), Tool: input.ToolUse}
		}
		note := filepath.Join(inbox, "takes", name, reservation+".json")
		if err := writeState(note, processNote); err != nil {
			h.warn("could not prepare the Codex hook take; the message is still waiting — %v", err)
			break
		}
		if err := os.Rename(filepath.Join(waiting, name), filepath.Join(taken, name)); err != nil {
			_ = removeFile(note)
			continue
		}
		batch = append(batch, namedInboxItem{name, item})
		text.WriteString("\n\n")
		text.WriteString(line)
	}
	if len(batch) == 0 {
		return nil
	}
	contextText := text.String()
	items := make([]json.RawMessage, 0, len(batch))
	for _, row := range batch {
		items = append(items, row.Item.Raw)
	}
	state := struct {
		Items []json.RawMessage `json:"items"`
	}{items}
	if err := writeState(filepath.Join(inbox, "contexts", digest(contextText)+".json"), state); err != nil {
		return errors.Join(err, rollback())
	}
	event := "PostToolUse"
	if statusOnly {
		event = "UserPromptSubmit"
	}
	if err := h.codexContext(event, contextText); err != nil {
		return errors.Join(err, rollback())
	}
	ordinary := false
	for _, row := range batch {
		if row.Item.Status {
			h.markStatusShown(inbox, row, reservation)
			continue
		}
		ordinary = true
		if statusOnly {
			continue
		}
		take := row.Item.Take
		if take == nil && row.Item.Message != "" {
			take = &takenMessage{Session: h.resolvedSession(input.Session), Message: row.Item.Message}
		}
		if take != nil {
			if err := recordCodexTake(base, *take); err != nil {
				h.warn("could not record a Codex hook take — %v", err)
			}
		}
	}
	if ordinary {
		finished := struct {
			At int64 `json:"at"`
		}{time.Now().UnixMilli()}
		if err := writeState(filepath.Join(inbox, "finished", reservation+".json"), finished); err != nil {
			return &inboxCompletionError{err}
		}
	}
	return nil
}

func digest(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }

func (h hook) markStatusShown(inbox string, row namedInboxItem, reservation string) {
	if row.Item.Gap {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(row.Item.Raw, &raw); err != nil {
			h.warn("could not read the shown status line — %v", err)
			return
		}
		raw["gapShown"] = json.RawMessage("true")
		if err := writeState(filepath.Join(inbox, "taken", row.Name), raw); err != nil {
			h.warn("a status line that was shown can show once more — %v", err)
			return
		}
	}
	_ = removeFile(filepath.Join(inbox, "takes", row.Name, reservation+".json"))
}

func (h hook) returnLostStatuses(ctx context.Context, inbox string) {
	for _, name := range listInbox(filepath.Join(inbox, "taken")) {
		if ctx.Err() != nil {
			return
		}
		path := filepath.Join(inbox, "taken", name)
		item, err := readInboxItem(path)
		if err != nil || !item.Status {
			continue
		}
		noteDir := filepath.Join(inbox, "takes", name)
		notes := listInbox(noteDir)
		if len(notes) == 0 {
			continue
		}
		ended := true
		for _, note := range notes {
			var take hookTake
			if readJSON(filepath.Join(noteDir, note), &take) != nil || !notedProcessEnded(ctx, take.Hook) {
				ended = false
				break
			}
		}
		if !ended {
			continue
		}
		if !item.GapShown {
			if h.dropClosedOutage(inbox, name, item) {
				_ = removeFile(path)
			} else if err := os.Rename(path, filepath.Join(inbox, "waiting", name)); err != nil {
				h.warn("could not put back a waiting status line — %v", err)
				continue
			}
		}
		for _, note := range notes {
			_ = removeFile(filepath.Join(noteDir, note))
		}
		_ = os.Remove(noteDir)
	}
}

func notedProcessEnded(ctx context.Context, p hookProcess) bool {
	if p.PID <= 0 || p.Started == "" {
		return false
	}
	if !processExists(p.PID) {
		return true
	}
	fields := procFields(p.PID)
	if len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X") {
		return true
	}
	return ctx.Err() == nil && processStarted(ctx, p.PID) != "" && p.Started != processStarted(ctx, p.PID)
}

func (h hook) dropClosedOutage(inbox, lost string, item inboxItem) bool {
	line := item.Line
	if line == nil || line.Of == "listener" || line.IsOver {
		return false
	}
	var ends []string
	shown, closed := false, false
	for _, lane := range []string{"waiting", "taken"} {
		dir := filepath.Join(inbox, lane)
		for _, name := range listInbox(dir) {
			if lane == "taken" && name == lost {
				continue
			}
			other, err := readInboxItem(filepath.Join(dir, name))
			if err != nil || other.Line == nil || other.Line.Of != line.Of || other.Line.Session != line.Session || string(other.Line.Outage) != string(line.Outage) {
				continue
			}
			if other.Line.IsOver {
				closed = true
				if lane == "waiting" {
					ends = append(ends, filepath.Join(dir, name))
				}
			} else if lane == "taken" {
				shown = true
			}
		}
	}
	if closed && !shown {
		for _, end := range ends {
			_ = removeFile(end)
		}
	}
	return closed
}

func recordCodexTake(data string, take takenMessage) error {
	if take.Session == "" || take.Message == "" {
		return errors.New("a take needs a session and message id")
	}
	if validSession(take.Session) {
		file := codexHostRecords(data, take.Session)
		if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if info, err := os.Lstat(file + ".lock"); err == nil && info.Size() > 0 {
			return nil
		}
	}
	path := filepath.Join(data, "turns", encodedSegment(take.Session)+".taken", encodedSegment(take.Message)+".taken")
	return createMarker(path)
}

func createMarker(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return file.Close()
}

func (h hook) discardOldStatuses(ctx context.Context, base, session string) error {
	inbox := inboxDir(base, session)
	waiting := filepath.Join(inbox, "waiting")
	h.returnLostStatuses(ctx, inbox)
	for _, name := range listInbox(waiting) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		path := filepath.Join(waiting, name)
		item, err := readInboxItem(path)
		if err != nil || !item.Status || item.Gap {
			continue
		}
		var flags struct {
			Shell    bool `json:"shell"`
			Withheld bool `json:"githubWithheld"`
		}
		_ = json.Unmarshal(item.Raw, &flags)
		if flags.Shell || flags.Withheld {
			continue
		}
		if item.Line != nil && item.Line.IsOver {
			for _, old := range listInbox(filepath.Join(inbox, "taken")) {
				if stamp, _ := strconv.ParseInt(strings.SplitN(old, "-", 2)[0], 10, 64); stamp < 1 {
					continue
				}
				other, err := readInboxItem(filepath.Join(inbox, "taken", old))
				if err == nil && other.Line != nil && !other.Line.IsOver && other.Line.Of == item.Line.Of && other.Line.Session == item.Line.Session && string(other.Line.Outage) == string(item.Line.Outage) {
					path = ""
					break
				}
			}
		}
		if path != "" {
			if err := removeFile(path); err != nil {
				return err
			}
		}
	}
	return nil
}
