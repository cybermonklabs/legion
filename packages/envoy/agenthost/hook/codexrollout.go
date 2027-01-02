package hook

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
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	turnStartWait   = 2000 * time.Millisecond
	turnStartLook   = 100 * time.Millisecond
	endChunkBytes   = 256 * 1024
	endLineMaxBytes = 1024 * 1024
	headChunkBytes  = 64 * 1024
)

var rolloutFileName = regexp.MustCompile(`^rollout-(\d{4})-(\d{2})-(\d{2})T(\d{2})-(\d{2})-(\d{2})-([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:_[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})?\.jsonl(?:\.zst)?$`)

func jsBasename(path string) string {
	path = strings.TrimRight(path, "/")
	if path == "" {
		return ""
	}
	if slash := strings.LastIndexByte(path, '/'); slash >= 0 {
		return path[slash+1:]
	}
	return path
}

func rolloutThreadID(rollout string) (string, bool) {
	match := rolloutFileName.FindStringSubmatch(jsBasename(rollout))
	if match == nil {
		return "", false
	}
	number := func(i int) int {
		n, _ := strconv.Atoi(match[i])
		return n
	}
	year, month, day := number(1), number(2), number(3)
	date := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	valid := int(date.Month()) == month && date.Day() == day && number(4) < 24 && number(5) < 60 && number(6) < 60
	if !valid {
		return "", false
	}
	return strings.ToLower(match[7]), true
}

func isRootsHook(session, rollout string, agentID any) bool {
	if text, ok := agentID.(string); ok && text != "" {
		return false
	}
	thread, ok := rolloutThreadID(rollout)
	return ok && thread == strings.ToLower(session)
}

func jsonObjectOf(value any) (hookkit.Object, bool) {
	object, ok := value.(hookkit.Object)
	return object, ok
}

type turnStart struct {
	turnID  any
	trigger any
}

func readTurnStart(line string) (*turnStart, bool) {
	if !strings.Contains(line, `"task_started"`) {
		return nil, false
	}
	value, err := hookkit.DecodeJS([]byte(line))
	if err != nil {
		return &turnStart{turnID: hookkit.Undefined, trigger: hookkit.Undefined}, true
	}
	row, _ := jsonObjectOf(value)
	payloadValue, _ := row.Get("payload")
	payload, ok := jsonObjectOf(payloadValue)
	if !ok {
		return nil, false
	}
	kind, _ := payload.Get("type")
	if kind != "task_started" {
		return nil, false
	}
	start := &turnStart{turnID: hookkit.Undefined, trigger: hookkit.Undefined}
	if id, present := payload.Get("turn_id"); present {
		start.turnID = id
	}
	attributionValue, _ := payload.Get("turn_attribution")
	if attribution, ok := jsonObjectOf(attributionValue); ok {
		if trigger, present := attribution.Get("turn_trigger"); present {
			start.trigger = trigger
		}
	}
	return start, true
}

func lastInRollout[T any](path string, read func(line string) (T, bool)) (T, bool, error) {
	var zero T
	file, err := os.Open(path)
	if err != nil {
		return zero, false, hookkit.NodeError(err, "open", path, "")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return zero, false, hookkit.NodeError(err, "fstat", "", "")
	}
	end := info.Size()
	carry := []byte{}
	dropping := false
	for end > 0 {
		length := min(end, endChunkBytes)
		chunk := make([]byte, length)
		if _, err := file.ReadAt(chunk, end-length); err != nil && !errors.Is(err, io.EOF) {
			return zero, false, hookkit.NodeError(err, "read", "", "")
		}
		end -= length
		joined := chunk
		if !dropping {
			joined = append(append([]byte{}, chunk...), carry...)
		}
		firstNewline := -1
		if end != 0 {
			firstNewline = bytes.IndexByte(joined, '\n')
		}
		if firstNewline < 0 && end > 0 {
			if !dropping && len(joined) > endLineMaxBytes {
				dropping = true
			}
			if dropping {
				carry = []byte{}
			} else {
				carry = joined
			}
			continue
		}
		stop := len(joined)
		if dropping {
			stop = max(bytes.LastIndexByte(joined, '\n'), 0)
		}
		dropping = false
		whole := strings.Split(string(bytes.ToValidUTF8(joined[firstNewline+1:max(stop, firstNewline+1)], []byte("\uFFFD"))), "\n")
		if firstNewline < 0 {
			carry = []byte{}
		} else {
			carry = joined[:firstNewline]
		}
		for index := len(whole) - 1; index >= 0; index-- {
			if found, ok := read(whole[index]); ok {
				return found, true, nil
			}
		}
	}
	return zero, false, nil
}

func (r *Run) isPersonsTurn(ctx context.Context, rollout, turnID string) (bool, error) {
	deadline := r.SinceStart() + turnStartWait
	for {
		newest, found, err := lastInRollout(rollout, readTurnStart)
		if err != nil {
			return false, err
		}
		if found && newest.turnID == any(turnID) {
			return newest.trigger == any("user"), nil
		}
		if r.SinceStart() >= deadline {
			return false, errors.New("Codex wrote no start of turn " + turnID + " to " + rollout + " within 2000 ms")
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(turnStartLook):
		}
	}
}

type rolloutStart struct {
	thread      string
	release     *string
	parent      *string
	goesOnFrom  *string
	turnIsFirst bool
}

func eachRolloutLine(path string, visit func(line string) bool) error {
	file, err := os.Open(path)
	if err != nil {
		return hookkit.NodeError(err, "open", path, "")
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, headChunkBytes)
	line := []byte{}
	afterCR := false
	emit := func() bool {
		return visit(string(bytes.ToValidUTF8(line, []byte("\uFFFD"))))
	}
	for {
		b, err := reader.ReadByte()
		if errors.Is(err, io.EOF) {
			if len(line) > 0 {
				emit()
			}
			return nil
		}
		if err != nil {
			return hookkit.NodeError(err, "read", "", "")
		}
		if afterCR {
			afterCR = false
			if b == '\n' {
				continue
			}
		}
		if b == '\n' || b == '\r' {
			if !emit() {
				return nil
			}
			line = line[:0]
			afterCR = b == '\r'
			continue
		}
		line = append(line, b)
	}
}

func optionalJSString(object hookkit.Object, key string) (*string, bool) {
	value, present := object.Get(key)
	if !present {
		return nil, true
	}
	text, ok := value.(string)
	if !ok {
		return nil, false
	}
	return &text, true
}

func headerOf(line string) (*rolloutStart, bool) {
	value, err := hookkit.DecodeJS([]byte(line))
	if err != nil {
		return nil, false
	}
	row, ok := jsonObjectOf(value)
	if !ok {
		return nil, false
	}
	if kind, _ := row.Get("type"); kind != "session_meta" {
		return nil, false
	}
	payloadValue, _ := row.Get("payload")
	payload, ok := jsonObjectOf(payloadValue)
	if !ok {
		return nil, false
	}
	start := &rolloutStart{}
	if release, present := payload.Get("cli_version"); present {
		if text, ok := release.(string); ok {
			start.release = &text
		}
	}
	if start.parent, ok = optionalJSString(payload, "forked_from_id"); !ok {
		return nil, false
	}
	if base, present := payload.Get("history_base"); present {
		object, ok := jsonObjectOf(base)
		if !ok {
			return nil, false
		}
		thread, _ := object.Get("thread_id")
		text, ok := thread.(string)
		if !ok {
			return nil, false
		}
		start.goesOnFrom = &text
	}
	id, _ := payload.Get("id")
	thread, ok := id.(string)
	if !ok {
		return nil, false
	}
	start.thread = thread
	return start, true
}

func rowKind(line string) (string, any, bool) {
	value, err := hookkit.DecodeJS([]byte(line))
	if err != nil {
		return "", nil, false
	}
	row, ok := jsonObjectOf(value)
	if !ok {
		return "", nil, false
	}
	kindValue, _ := row.Get("type")
	kind, ok := kindValue.(string)
	if !ok {
		return "", nil, false
	}
	payloadValue, _ := row.Get("payload")
	payload, ok := jsonObjectOf(payloadValue)
	if !ok {
		return "", nil, false
	}
	payloadKind, present := payload.Get("type")
	if !present {
		return kind, hookkit.Undefined, true
	}
	if _, ok := payloadKind.(string); !ok {
		return "", nil, false
	}
	return kind, payloadKind, true
}

func startOf(rollout string) (*rolloutStart, error) {
	var start *rolloutStart
	unreadable := false
	err := eachRolloutLine(rollout, func(line string) bool {
		if start == nil {
			header, ok := headerOf(line)
			if !ok {
				unreadable = true
				return false
			}
			start = header
			return true
		}
		kind, payloadKind, ok := rowKind(line)
		if !ok {
			return false
		}
		if kind == "event_msg" && payloadKind == any("thread_settings_applied") {
			return true
		}
		start.turnIsFirst = kind == "event_msg" && payloadKind == any("task_started")
		return false
	})
	if err != nil {
		return nil, err
	}
	if unreadable {
		return nil, nil
	}
	return start, nil
}

func readStart(rollout string) *rolloutStart {
	start, err := startOf(rollout)
	if err != nil {
		return nil
	}
	return start
}

func knownStart(rollout string) (*rolloutStart, error) {
	start, err := startOf(rollout)
	if err != nil {
		return nil, err
	}
	if start == nil {
		return nil, errors.New("the start of the Codex rollout " + rollout + " is unreadable")
	}
	return start, nil
}

func realpathNode(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", hookkit.NodeError(err, "realpath", path, "")
	}
	return resolved, nil
}

func globRollouts(cwd, thread string, visit func(path string) error) error {
	return filepath.WalkDir(cwd+"/", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == cwd+"/" {
				return err
			}
			return nil
		}
		relative := strings.TrimPrefix(path, cwd+"/")
		if relative == "" {
			return nil
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, "rollout-") && (strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".jsonl.zst")) {
			middle := strings.TrimPrefix(name, "rollout-")
			if at := strings.Index(middle, "-"+thread); at >= 0 {
				tail := middle[at+1+len(thread):]
				if strings.HasSuffix(tail, ".jsonl") || strings.HasSuffix(tail, ".jsonl.zst") {
					if err := visit(filepath.Join(cwd, relative)); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

func threadRollouts(home, thread string) ([]string, error) {
	if !threadIDShape(thread) {
		return nil, nil
	}
	var found []string
	for _, directory := range []string{"sessions", "archived_sessions"} {
		cwd := filepath.Join(home, directory)
		root, err := realpathNode(cwd)
		if err != nil {
			if hookkit.HasErrnoCode(err, "ENOENT") {
				continue
			}
			return nil, err
		}
		err = globRollouts(cwd, thread, func(path string) error {
			named, ok := rolloutThreadID(path)
			if !ok || named != strings.ToLower(thread) {
				return nil
			}
			resolved, err := realpathNode(path)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(resolved, root+"/") {
				return errors.New("the Codex rollout " + path + " is a link out of " + root)
			}
			found = append(found, path)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return jsBasename(found[i]) < jsBasename(found[j]) })
	var own []string
	for _, path := range found {
		if strings.HasSuffix(path, ".zst") {
			continue
		}
		head, err := readRolloutHead(path)
		if err != nil {
			return nil, err
		}
		if head == nil || *head == thread {
			own = append(own, path)
		}
	}
	return own, nil
}

func readRolloutHead(path string) (*string, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, hookkit.NodeError(err, "open", path, "")
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, hookkit.NodeError(err, "fstat", "", "")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("the Codex rollout " + path + " is not a regular file")
	}
	var pieces []byte
	for at := int64(0); at < info.Size(); {
		piece := make([]byte, min(headChunkBytes, info.Size()-at))
		if _, err := io.ReadFull(io.NewSectionReader(file, at, int64(len(piece))), piece); err != nil {
			return nil, errors.New("the Codex rollout ended before the bytes it should hold")
		}
		if end := bytes.IndexByte(piece, '\n'); end >= 0 {
			pieces = append(pieces, piece[:end]...)
			return rolloutHeadThread(pieces), nil
		}
		pieces = append(pieces, piece...)
		at += int64(len(piece))
	}
	return nil, nil
}

func rolloutHeadThread(line []byte) *string {
	value, err := hookkit.DecodeJS(bytes.ToValidUTF8(line, []byte("\uFFFD")))
	if err != nil {
		return nil
	}
	row, ok := jsonObjectOf(value)
	if !ok {
		return nil
	}
	if kind, _ := row.Get("type"); kind != "session_meta" {
		return nil
	}
	payloadValue, _ := row.Get("payload")
	payload, _ := jsonObjectOf(payloadValue)
	id, _ := payload.Get("id")
	thread, ok := id.(string)
	if !ok {
		return nil
	}
	return &thread
}

func firstRollout(home, thread string) (string, bool, error) {
	paths, err := threadRollouts(home, thread)
	if err != nil || len(paths) == 0 {
		return "", false, err
	}
	return paths[0], true, nil
}

func isForkOf(home, rollout, source string) (bool, error) {
	start, err := knownStart(rollout)
	if err != nil {
		return false, err
	}
	seen := map[string]bool{}
	parent := start.parent
	for parent != nil && !seen[*parent] {
		seen[*parent] = true
		if *parent == source {
			return true, nil
		}
		at, ok, err := firstRollout(home, *parent)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
		next, err := knownStart(at)
		if err != nil {
			return false, err
		}
		parent = next.parent
	}
	return false, nil
}
