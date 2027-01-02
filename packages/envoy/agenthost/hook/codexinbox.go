package hook

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const hookContextMaxBytes = 10000

const inboxContextHeader = "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):"

const mayBeARepeat = "This may be a repeat: the session ended before it could tell whether you had this message."

func codexInboxDirectory(pd, session string) string {
	return filepath.Join(pd, "codex-inbox", hookkit.EncodeURIComponent(session))
}

type inboxItem struct {
	object  hookkit.Object
	content string
}

func (item inboxItem) field(key string) any {
	if value, ok := item.object.Get(key); ok {
		return value
	}
	return hookkit.Undefined
}

func (item inboxItem) isStatus() bool { return item.field("status") == true }

func keptItem(value any) (inboxItem, error) {
	object, ok := value.(hookkit.Object)
	if !ok {
		return inboxItem{}, &hookkit.ZodError{Issues: []hookkit.Object{hookkit.ZodInvalidType(nil, "object", hookkit.ZodTypeOf(value))}}
	}
	got, present := object.Get("content")
	if !present {
		got = hookkit.Undefined
	}
	content, ok := got.(string)
	if !ok {
		return inboxItem{}, &hookkit.ZodError{Issues: []hookkit.Object{hookkit.ZodInvalidType(hookkit.Path{"content"}, "string", hookkit.ZodTypeOf(got))}}
	}
	var indexes, names hookkit.Object
	for _, field := range object {
		switch {
		case field.Key == "content", field.Key == "__proto__":
		case isIndexKey(field.Key):
			indexes = append(indexes, field)
		default:
			names = append(names, field)
		}
	}
	out := append(append(indexes, hookkit.Field{Key: "content", Value: content}), names...)
	return inboxItem{object: out, content: content}, nil
}

func isIndexKey(key string) bool {
	if key == "" || (len(key) > 1 && key[0] == '0') || strings.TrimLeft(key, "0123456789") != "" {
		return false
	}
	n, err := strconv.ParseUint(key, 10, 64)
	return err == nil && n < 1<<32-1
}

func shownContent(item inboxItem) string {
	if item.field("mayBeRepeat") != true || strings.HasSuffix(item.content, "\n"+mayBeARepeat) {
		return item.content
	}
	return item.content + "\n" + mayBeARepeat
}

func inboxContext(items []inboxItem) string {
	blocks := []string{inboxContextHeader}
	for _, item := range items {
		id := item.field("dispatchMessageId")
		if id == hookkit.Undefined {
			blocks = append(blocks, shownContent(item))
			continue
		}
		attempt := ""
		if value := item.field("dispatchAttempt"); value != hookkit.Undefined {
			attempt = ", attempt " + jsString(value)
		}
		blocks = append(blocks, "A person wrote to you from Dispatch (message "+jsString(id)+attempt+"):\n"+shownContent(item))
	}
	return strings.Join(blocks, "\n\n")
}

type namedItem struct {
	name string
	item inboxItem
}

func inboxNames(dir string) ([]string, error) {
	handle, err := os.Open(dir)
	if err != nil {
		if hookkit.HasErrnoCode(hookkit.NodeError(err, "scandir", dir, ""), "ENOENT") {
			return nil, nil
		}
		return nil, hookkit.NodeError(err, "scandir", dir, "")
	}
	defer handle.Close()
	names, err := handle.Readdirnames(-1)
	if err != nil {
		return nil, hookkit.NodeError(err, "scandir", dir, "")
	}
	return names, nil
}

func inboxRename(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return hookkit.NodeError(err, "rename", from, to)
	}
	return nil
}

func inboxRemoveFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return hookkit.NodeError(err, "rm", path, "")
	}
	if info.IsDir() {
		return errors.New("Path is a directory: rm returned EISDIR (is a directory) " + path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return hookkit.NodeError(err, "rm", path, "")
	}
	return nil
}

func inboxRemoveTree(path string) error {
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return hookkit.NodeError(err, "rm", path, "")
	}
	if err := os.RemoveAll(path); err != nil {
		return hookkit.NodeError(err, "rm", path, "")
	}
	return nil
}

func (r *Run) readInboxItem(file string) (inboxItem, bool, error) {
	return readKeptJSON(r, file, keptItem)
}

func (r *Run) itemsNamed(dir string, names []string) ([]namedItem, error) {
	var items []namedItem
	for _, name := range names {
		item, ok, err := r.readInboxItem(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if ok {
			items = append(items, namedItem{name: name, item: item})
		}
	}
	return items, nil
}

func (r *Run) linesWithHooks(inbox string) ([]namedItem, error) {
	names, err := inboxNames(filepath.Join(inbox, "takes"))
	if err != nil {
		return nil, err
	}
	items, err := r.itemsNamed(filepath.Join(inbox, "taken"), names)
	if err != nil {
		return nil, err
	}
	var lines []namedItem
	for _, each := range items {
		if each.item.isStatus() {
			lines = append(lines, each)
		}
	}
	return lines, nil
}

type hookTakeNote struct {
	Hook processIdentity
}

func (r *Run) hookTakes(inbox, name string) ([]hookTakeNote, error) {
	notes := filepath.Join(inbox, "takes", name)
	files, err := inboxNames(notes)
	if err != nil {
		return nil, err
	}
	var takes []hookTakeNote
	for _, file := range files {
		if !strings.HasSuffix(file, ".json") {
			continue
		}
		note, ok, err := readKeptJSON(r, filepath.Join(notes, file), parseHookTakeNote)
		if err != nil {
			return nil, err
		}
		if ok {
			takes = append(takes, note)
		}
	}
	return takes, nil
}

func forgetHookTakes(inbox, name string) error {
	takes := filepath.Join(inbox, "takes")
	notes, err := inboxNames(filepath.Join(takes, name))
	if err != nil {
		return err
	}
	others, err := inboxNames(takes)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, other := range others {
		if other == name {
			continue
		}
		listed, err := inboxNames(filepath.Join(takes, other))
		if err != nil {
			return err
		}
		for _, note := range listed {
			used[note] = true
		}
	}
	if err := inboxRemoveTree(filepath.Join(takes, name)); err != nil {
		return err
	}
	for _, note := range notes {
		if used[note] {
			continue
		}
		if err := inboxRemoveFile(filepath.Join(inbox, "finished", note)); err != nil {
			return err
		}
	}
	return nil
}

func retryHookTake(inbox, name string) error {
	if err := forgetHookTakes(inbox, name); err != nil {
		return err
	}
	return inboxRename(filepath.Join(inbox, "taken", name), filepath.Join(inbox, "waiting", name))
}

type statusLine struct {
	name string
	line any
}

func (r *Run) outageLines(inbox, lane string, about any, since float64) ([]statusLine, error) {
	place := filepath.Join(inbox, lane)
	names, err := inboxNames(place)
	if err != nil {
		return nil, err
	}
	of, session := jsGet(about, "of"), jsGet(about, "session")
	var lines []statusLine
	for _, name := range names {
		if !(jsParseInt(name) >= since) {
			continue
		}
		item, ok, err := r.readInboxItem(filepath.Join(place, name))
		if err != nil || !ok {
			continue
		}
		line := item.field("line")
		if line == nil || line == hookkit.Undefined {
			continue
		}
		if jsStrictEqual(jsGet(line, "of"), of) && jsStrictEqual(jsGet(line, "session"), session) {
			lines = append(lines, statusLine{name: name, line: line})
		}
	}
	return lines, nil
}

func (r *Run) hasReadOutage(inbox string, about any) (bool, error) {
	outage := jsGet(about, "outage")
	lines, err := r.outageLines(inbox, "taken", about, jsNumber(outage))
	if err != nil {
		return false, err
	}
	for _, each := range lines {
		if jsStrictEqual(jsGet(each.line, "outage"), outage) && !jsTruthy(jsGet(each.line, "isOver")) {
			return true, nil
		}
	}
	return false, nil
}

func (r *Run) dropWhereOver(inbox string, lost namedItem) (bool, error) {
	line := lost.item.field("line")
	if line == hookkit.Undefined || line == nil || jsGet(line, "of") == "listener" || jsTruthy(jsGet(line, "isOver")) {
		return false, nil
	}
	outage := jsGet(line, "outage")
	isEnd := func(other statusLine) bool {
		return jsTruthy(jsGet(other.line, "isOver")) && jsStrictEqual(jsGet(other.line, "outage"), outage)
	}
	waiting, err := r.outageLines(inbox, "waiting", line, 0)
	if err != nil {
		return false, err
	}
	var ends []statusLine
	for _, each := range waiting {
		if isEnd(each) {
			ends = append(ends, each)
		}
	}
	taken, err := r.outageLines(inbox, "taken", line, jsNumber(outage))
	if err != nil {
		return false, err
	}
	takenEnd := false
	for _, each := range taken {
		if isEnd(each) {
			takenEnd = true
			break
		}
	}
	if len(ends) == 0 && !takenEnd {
		return false, nil
	}
	if err := forgetHookTakes(inbox, lost.name); err != nil {
		return false, err
	}
	if err := inboxRemoveFile(filepath.Join(inbox, "taken", lost.name)); err != nil {
		return false, err
	}
	read, err := r.hasReadOutage(inbox, line)
	if err != nil {
		return false, err
	}
	if !read {
		for _, end := range ends {
			_ = inboxRemoveFile(filepath.Join(inbox, "waiting", end.name))
		}
	}
	return true, nil
}

func (r *Run) returnLostLines(ctx context.Context, inbox string) {
	if err := r.returnLostLinesOnce(ctx, inbox); err != nil {
		r.sayUnread(filepath.Join(inbox, "takes"), err)
	}
}

func (r *Run) returnLostLinesOnce(ctx context.Context, inbox string) error {
	lines, err := r.linesWithHooks(inbox)
	if err != nil {
		return err
	}
	for _, lost := range lines {
		takes, err := r.hookTakes(inbox, lost.name)
		if err != nil {
			return err
		}
		if len(takes) == 0 {
			continue
		}
		ended := true
		for _, take := range takes {
			if !r.hasProcessEnded(ctx, take.Hook) {
				ended = false
			}
		}
		if !ended {
			continue
		}
		dropped, err := r.dropWhereOver(inbox, lost)
		if err != nil {
			return err
		}
		if !dropped {
			if err := retryHookTake(inbox, lost.name); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Run) discardWaiting(inbox string, keep func(name string) (bool, error)) error {
	lines, err := r.linesWithHooks(inbox)
	if err != nil {
		r.sayUnread(filepath.Join(inbox, "takes"), err)
		lines = nil
	}
	for _, each := range lines {
		if err := forgetHookTakes(inbox, each.name); err != nil {
			return err
		}
	}
	waiting := filepath.Join(inbox, "waiting")
	handle, err := os.Open(waiting)
	if err != nil {
		return nil
	}
	names, err := handle.Readdirnames(-1)
	_ = handle.Close()
	if err != nil {
		return nil
	}
	for _, name := range names {
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		kept, err := keep(name)
		if err != nil {
			return err
		}
		if !kept {
			_ = inboxRemoveFile(filepath.Join(waiting, name))
		}
	}
	return nil
}

func (r *Run) discardStatusLines(ctx context.Context, inbox string) error {
	r.returnLostLines(ctx, inbox)
	return r.discardWaiting(inbox, func(name string) (bool, error) {
		item, ok, err := r.readInboxItem(filepath.Join(inbox, "waiting", name))
		if err != nil || !ok || !item.isStatus() {
			return true, nil
		}
		line := item.field("line")
		if jsGet(line, "isOver") != true {
			return false, nil
		}
		return r.hasReadOutage(inbox, line)
	})
}

type takeRelease func() error

type takePrepare func(name string, item inboxItem) (takeRelease, bool, error)

type takeReturn func(name string, item inboxItem) error

func (r *Run) takeInbox(ctx context.Context, inbox string, statusOnly bool, maxBytes int, prepare takePrepare, returnTake takeReturn) ([]namedItem, error) {
	if returnTake == nil {
		returnTake = func(name string, _ inboxItem) error { return retryHookTake(inbox, name) }
	}
	r.returnLostLines(ctx, inbox)
	waiting := filepath.Join(inbox, "waiting")
	all, err := inboxNames(waiting)
	if err != nil {
		r.sayUnread(waiting, err)
		return nil, nil
	}
	var names []string
	for _, name := range all {
		if strings.HasSuffix(name, ".json") {
			names = append(names, name)
		}
	}
	sortJSStrings(names)
	if len(names) == 0 {
		return nil, nil
	}
	destination := filepath.Join(inbox, "taken")
	if err := hookkit.MkdirAllMode(destination, 0o700); err != nil {
		return nil, err
	}
	var taken []namedItem
	for _, name := range names {
		item, ok, err := r.readInboxItem(filepath.Join(waiting, name))
		if err != nil {
			r.sayUnread(filepath.Join(waiting, name), err)
			continue
		}
		if !ok || (statusOnly && !item.isStatus()) {
			continue
		}
		items := make([]inboxItem, 0, len(taken)+1)
		for _, each := range taken {
			items = append(items, each.item)
		}
		items = append(items, item)
		if len(inboxContext(items)) > maxBytes {
			break
		}
		var release takeRelease
		if prepare != nil {
			prepared, skip, err := prepare(name, item)
			if err != nil {
				r.Err("envoy: could not prepare the Codex hook take; the message is still waiting\n")
				break
			}
			if skip {
				continue
			}
			release = prepared
		}
		if err := os.Rename(filepath.Join(waiting, name), filepath.Join(destination, name)); err != nil {
			if release != nil {
				if err := release(); err != nil {
					r.Err("envoy: could not release a Codex hook take after its move failed: " + err.Error() + "\n")
				}
			}
			continue
		}
		taken = append(taken, namedItem{name: name, item: item})
	}
	if len(taken) == 0 {
		return taken, nil
	}
	if err := recordContext(inbox, taken); err != nil {
		r.Err("envoy: codex inbox: a hook context's record was not kept: " + err.Error() + "\n")
		failed := false
		for _, each := range taken {
			if returnTake(each.name, each.item) != nil {
				failed = true
			}
		}
		if failed {
			r.Err("envoy: could not requeue or release the full Codex hook batch\n")
		}
		return nil, err
	}
	return taken, nil
}

func takenItems(taken []namedItem) []inboxItem {
	items := make([]inboxItem, len(taken))
	for i, each := range taken {
		items[i] = each.item
	}
	return items
}

func recordContext(inbox string, taken []namedItem) error {
	items := takenItems(taken)
	digest := sha256.Sum256([]byte(inboxContext(items)))
	values := make([]any, len(items))
	for i, item := range items {
		values[i] = item.object
	}
	file := filepath.Join(inbox, "contexts", hex.EncodeToString(digest[:])+".json")
	return hookkit.WriteAtomicStateFile(file, []byte(hookkit.StringifyValue(hookkit.Object{{Key: "items", Value: values}})))
}

type hookProcessIdentities struct {
	hook       processIdentity
	codex      processIdentity
	generation *string
}

func (r *Run) hookProcesses(ctx context.Context, pd, session string) (hookProcessIdentities, error) {
	codex, err := r.processIdentity(ctx, r.CodexProcessID())
	if err != nil {
		return hookProcessIdentities{}, err
	}
	generation, ok, err := r.sharedCodexGeneration(pd, codex, session)
	if err != nil {
		return hookProcessIdentities{}, err
	}
	hook, err := r.processIdentity(ctx, os.Getpid())
	if err != nil {
		return hookProcessIdentities{}, err
	}
	out := hookProcessIdentities{hook: hook, codex: codex}
	if ok {
		out.generation = &generation
	}
	return out, nil
}

func noteHookTake(inbox, name, id string, processes hookProcessIdentities, turnID, toolUseID *string) (takeRelease, error) {
	file := filepath.Join(inbox, "takes", name, id+".json")
	codex := hookkit.Object{{Key: "pid", Value: processes.codex.PID}, {Key: "started", Value: processes.codex.Started}}
	if processes.generation != nil {
		codex = append(codex, hookkit.Field{Key: "generation", Value: *processes.generation})
	}
	note := hookkit.Object{
		{Key: "hook", Value: hookkit.Object{{Key: "pid", Value: processes.hook.PID}, {Key: "started", Value: processes.hook.Started}}},
		{Key: "codex", Value: codex},
		{Key: "turnId", Value: nullableString(turnID)},
		{Key: "toolUseId", Value: nullableString(toolUseID)},
	}
	if err := hookkit.WriteAtomicStateFile(file, []byte(hookkit.StringifyValue(note))); err != nil {
		return nil, err
	}
	return func() error { return inboxRemoveFile(file) }, nil
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func noteHookFinished(inbox, id string, atMs int64) error {
	file := filepath.Join(inbox, "finished", id+".json")
	return hookkit.WriteAtomicStateFile(file, []byte(hookkit.StringifyValue(hookkit.Object{{Key: "at", Value: atMs}})))
}

func forgetShownLines(r *Run, inbox string, taken []namedItem) {
	for _, each := range taken {
		if !each.item.isStatus() {
			continue
		}
		if err := forgetHookTakes(inbox, each.name); err != nil {
			r.Err("envoy: a status line that was shown can show once more — " + r.Held.MessageFor(err) + "\n")
		}
	}
}

func (r *Run) writeHookContext(event, additionalContext string) error {
	output := hookkit.StringifyValue(hookkit.Object{{Key: "hookSpecificOutput", Value: hookkit.Object{
		{Key: "additionalContext", Value: additionalContext},
		{Key: "hookEventName", Value: event},
	}}})
	written, err := r.Stdout.Write([]byte(output))
	if err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) {
			return hookkit.NodeError(errno, "write", "", "")
		}
		return err
	}
	if written != len(output) {
		return errors.New("The Codex hook context was not written in full")
	}
	return nil
}
