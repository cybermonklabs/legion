package sink

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const (
	repeatLine       = "This may be a repeat: you or another session may have handled this message already."
	legacyRepeatLine = "This may be a repeat: the session ended before it could tell whether you had this message."
)

type item struct {
	Content     *string `json:"content"`
	ID          string  `json:"envoyMessageId"`
	Status      bool    `json:"status"`
	MayBeRepeat bool    `json:"mayBeRepeat"`
}

func (i item) shown() string {
	text := *i.Content
	if i.MayBeRepeat && !strings.HasSuffix(text, "\n"+repeatLine) && !strings.HasSuffix(text, "\n"+legacyRepeatLine) {
		text += "\n" + repeatLine
	}
	return text
}

type held struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Runs  []run  `json:"runs"`
	Shown string `json:"shown,omitempty"`
	At    int64  `json:"at"`
}

type run struct {
	Text    string `json:"text"`
	At      int64  `json:"at"`
	Outcome string `json:"outcome"`
	Ended   int64  `json:"ended,omitempty"`
	Said    string `json:"said,omitempty"`
}

func (h *held) last() *run {
	if len(h.Runs) == 0 {
		return nil
	}
	return &h.Runs[len(h.Runs)-1]
}

func (h *held) final() bool {
	if h.Shown != "" {
		return true
	}
	last := h.last()
	return last != nil && (last.Outcome == "queued" || last.Outcome == "landed")
}

func unclear(outcome string) bool { return outcome == "" || outcome == "unclear" }

type hookTake struct {
	Hook struct {
		PID     int    `json:"pid"`
		Started string `json:"started"`
	} `json:"hook"`
}

func encodedSegment(value string) string {
	const digits = "0123456789ABCDEF"
	var result strings.Builder
	for i := range len(value) {
		b := value[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.ContainsRune("-_.!~*'()", rune(b)) {
			result.WriteByte(b)
		} else {
			result.WriteByte('%')
			result.WriteByte(digits[b>>4])
			result.WriteByte(digits[b&15])
		}
	}
	if value == "." || value == ".." {
		return strings.Repeat("%2E", len(value))
	}
	return result.String()
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func randomHex(bytes int) string {
	buffer := make([]byte, bytes)
	_, _ = rand.Read(buffer)
	return hex.EncodeToString(buffer)
}

func listJSON(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") && !strings.HasPrefix(entry.Name(), ".") {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)
	return names
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func syncDir(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(handle.Sync(), handle.Close())
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := os.Chmod(file.Name(), 0o600); err != nil {
		_ = file.Close()
		return err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func readItem(path string) (item, []byte, error) {
	var it item
	data, err := os.ReadFile(path)
	if err != nil {
		return it, nil, err
	}
	if err := json.Unmarshal(data, &it); err != nil {
		return it, nil, err
	}
	if it.Content == nil {
		return it, nil, errors.New("the Codex inbox item has no text")
	}
	return it, data, nil
}

func markRepeat(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	fields["mayBeRepeat"] = json.RawMessage("true")
	marked, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return writeAtomic(path, marked)
}

func readHeld(path string) (held, error) {
	var record held
	data, err := os.ReadFile(path)
	if err != nil {
		return record, err
	}
	return record, json.Unmarshal(data, &record)
}

func forgetTakes(inbox, name string) {
	takes := filepath.Join(inbox, "takes")
	notes := listJSON(filepath.Join(takes, name))
	others, _ := os.ReadDir(takes)
	for _, note := range notes {
		used := false
		for _, other := range others {
			if other.Name() != name && exists(filepath.Join(takes, other.Name(), note)) {
				used = true
				break
			}
		}
		if !used {
			_ = os.Remove(filepath.Join(inbox, "finished", note))
		}
	}
	for _, note := range notes {
		_ = os.Remove(filepath.Join(takes, name, note))
	}
	_ = os.Remove(filepath.Join(takes, name))
}

func takeLost(inbox, name string) bool {
	notes := listJSON(filepath.Join(inbox, "takes", name))
	if len(notes) == 0 {
		return false
	}
	for _, note := range notes {
		var take hookTake
		data, err := os.ReadFile(filepath.Join(inbox, "takes", name, note))
		if err != nil || json.Unmarshal(data, &take) != nil || exists(filepath.Join(inbox, "finished", note)) {
			return false
		}
		if !processEnded(take.Hook.PID, take.Hook.Started) {
			return false
		}
	}
	return true
}

func processEnded(pid int, started string) bool {
	if pid <= 0 || started == "" {
		return false
	}
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	fields := procFields(pid)
	if len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X") {
		return true
	}
	return len(fields) > 19 && fields[19] != started
}

func procFields(pid int) []string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return nil
	}
	_, after, ok := strings.Cut(string(data[end+1:]), " ")
	if !ok {
		return nil
	}
	return strings.Fields(after)
}
