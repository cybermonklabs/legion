package codex

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Thread is one Codex thread as the Codex session-start hook recorded it.
type Thread struct {
	ID         string
	Home       string
	Cwd        string
	Transcript string
	Executable string
	Source     string
	Generation string
	Shared     bool
}

type threadRecord struct {
	Executable *string `json:"codex_executable"`
	Home       string  `json:"codex_home"`
	Started    *string `json:"codex_started"`
	Cwd        string  `json:"cwd"`
	Session    string  `json:"session_id"`
	Source     *string `json:"source"`
	Transcript string  `json:"transcript_path"`
	Generation string  `json:"generation,omitempty"`
}

const recordLimit = 1 << 20

var threadShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Threads returns the threads of the incarnation that register with Envoy, in id order: each
// thread whose record names this incarnation, has not ended, and whose rollout exists. A side
// fork or an ephemeral thread keeps no rollout, so it never registers.
func Threads(base string, in Incarnation) ([]Thread, error) {
	sessions := filepath.Join(base, "codex-sessions")
	prefix := strconv.Itoa(in.PID)
	var threads []Thread
	if record, ok := readThreadRecord(filepath.Join(sessions, prefix+".json")); ok && record.of(in) &&
		!exists(filepath.Join(sessions, prefix+"."+encodedSegment(record.Session)+".ended")) {
		threads = append(threads, record.thread(false))
	}
	entries, err := os.ReadDir(filepath.Join(sessions, prefix))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !threadShape.MatchString(id) || !entry.Type().IsRegular() {
			continue
		}
		file := filepath.Join(sessions, prefix, entry.Name())
		record, ok := readThreadRecord(file)
		if !ok || record.Session != id || record.Generation == "" || !record.of(in) ||
			exists(file+"."+hex.EncodeToString([]byte(record.Generation))+".ended") {
			continue
		}
		if i := slices.IndexFunc(threads, func(th Thread) bool { return th.ID == id }); i >= 0 {
			threads = slices.Delete(threads, i, i+1)
		}
		threads = append(threads, record.thread(true))
	}
	slices.SortFunc(threads, func(a, b Thread) int { return strings.Compare(a.ID, b.ID) })
	return threads, nil
}

func (r threadRecord) of(in Incarnation) bool {
	return r.Started != nil && *r.Started == in.Started && r.Transcript != "" && regular(r.Transcript)
}

func (r threadRecord) thread(shared bool) Thread {
	th := Thread{ID: r.Session, Home: r.Home, Cwd: r.Cwd, Transcript: r.Transcript, Generation: r.Generation, Shared: shared}
	if r.Executable != nil {
		th.Executable = *r.Executable
	}
	if r.Source != nil {
		th.Source = *r.Source
	}
	return th
}

func readThreadRecord(path string) (threadRecord, bool) {
	file, err := os.Open(path)
	if err != nil {
		return threadRecord{}, false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, recordLimit+1))
	if err != nil || len(data) > recordLimit {
		return threadRecord{}, false
	}
	var record threadRecord
	if json.Unmarshal(data, &record) != nil || record.Session == "" || record.Home == "" || record.Cwd == "" {
		return threadRecord{}, false
	}
	return record, true
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func regular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func encodedSegment(value string) string {
	const digits = "0123456789ABCDEF"
	if value == "." || value == ".." {
		return strings.Repeat("%2E", len(value))
	}
	var out strings.Builder
	for i := range len(value) {
		b := value[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("-_.!~*'()", b) >= 0 {
			out.WriteByte(b)
			continue
		}
		out.WriteByte('%')
		out.WriteByte(digits[b>>4])
		out.WriteByte(digits[b&15])
	}
	return out.String()
}

// IncarnationOf reads the start of process pid the way the Codex hooks record it.
func IncarnationOf(pid int) (Incarnation, error) {
	if started := processStarted(pid); started != "" {
		return Incarnation{PID: pid, Started: started}, nil
	}
	return Incarnation{}, fmt.Errorf("the start of codex process %d cannot be read", pid)
}

func processStarted(pid int) string {
	if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		text := string(data)
		if _, after, ok := strings.Cut(text[strings.LastIndexByte(text, ')')+1:], " "); ok {
			if fields := strings.Fields(after); len(fields) > 19 {
				return fields[19]
			}
		}
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "lstart=").Output()
	if err != nil {
		return ""
	}
	if start := strings.TrimSpace(string(out)); start != "" {
		return "ps:" + start
	}
	return ""
}
