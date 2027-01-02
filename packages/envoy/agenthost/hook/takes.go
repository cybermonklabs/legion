package hook

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

var takesDamaged = struct {
	sync.Mutex
	files map[string]bool
}{files: map[string]bool{}}

var (
	takesAttemptKeyShape = regexp.MustCompile(`^[^\n\r\x{2028}\x{2029}]+#[1-9][0-9]{0,14}$`)
	takesClaudeSession   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

const takesAttemptKeyPattern = "/^.+#[1-9][0-9]{0,14}$/"

var takesTurnKeys = []string{"handled", "commands", "rows", "host_records", "waiting"}

type takesStep struct {
	round  int
	source int
}

func (s takesStep) before(other takesStep) bool {
	return s.round < other.round || (s.round == other.round && s.source < other.source)
}

type takesLine struct {
	at   takesStep
	text string
}

type takesLog struct {
	run   *Run
	at    takesStep
	lines *[]takesLine
}

type takesRead struct {
	ids    map[string]bool
	marked []int
	lines  []takesLine
	err    error
	failed takesStep
}

func (r *takesRead) fail(at takesStep, err error) {
	if err != nil && (r.err == nil || at.before(r.failed)) {
		r.err, r.failed = err, at
	}
}

func (r *takesRead) print(run *Run, keep func(takesStep) bool) {
	for _, line := range r.lines {
		if keep(line.at) {
			run.Err(line.text)
		}
	}
}

func takenMessages(run *Run, session string, candidates []any) *takesRead {
	read := &takesRead{ids: map[string]bool{}}
	directory, ok := run.PluginDataDirectory(run.Host)
	if !ok {
		read.err = errors.New("the plugin's state directory is unset")
		return read
	}
	markers, markersAt, markersErr := takesMarked(&takesLog{run: run, lines: &read.lines}, directory, session, candidates)
	read.fail(markersAt, markersErr)
	legacy, legacyErr := takesLegacyRows(&takesLog{run: run, at: takesStep{1, 1}, lines: &read.lines}, takesTurnsFile(directory, session))
	read.fail(takesStep{1, 1}, legacyErr)
	var recorded map[string]bool
	if run.Host == Codex {
		file, err := recordsCodexFile(directory, session)
		if err != nil {
			read.fail(takesStep{0, -1}, err)
		} else {
			var rounds int
			recorded, rounds, err = recordsTakenFile(file, session)
			read.fail(takesStep{rounds, 2}, err)
		}
	} else {
		var rounds int
		var err error
		recorded, rounds, err = recordsClaudeTakes(run, takesClaudeConfigDir(run), session)
		read.fail(takesStep{rounds, 2}, err)
	}
	sort.SliceStable(read.lines, func(i, j int) bool { return read.lines[i].at.before(read.lines[j].at) })
	if read.err != nil {
		return read
	}
	for _, index := range markers {
		if id, ok := candidates[index].(string); ok {
			read.ids[id] = true
		}
	}
	read.marked = markers
	for id := range recorded {
		read.ids[id] = true
	}
	for _, id := range legacy {
		read.ids[id] = true
	}
	return read
}

func takesMarkersDirectory(directory, session string) string {
	return filepath.Join(directory, "turns", hookkit.EncodeURIComponent(session)+".taken")
}

func takesTurnsFile(directory, session string) string {
	return filepath.Join(directory, "turns", hookkit.EncodeURIComponent(session)+".json")
}

func takesClaudeConfigDir(run *Run) string {
	if dir, ok := run.ConfiguredEnv("CLAUDE_CONFIG_DIR"); ok {
		return dir
	}
	home, ok := run.Lookup("HOME")
	if !ok {
		if current, err := user.Current(); err == nil {
			home = current.HomeDir
		}
	}
	return filepath.Join(home, ".claude")
}

func takesMarked(log *takesLog, directory, session string, candidates []any) ([]int, takesStep, error) {
	markers := takesMarkersDirectory(directory, session)
	var taken []int
	round := 0
	for index, id := range candidates {
		if id == "" {
			continue
		}
		name, err := summaryText(id)
		if err != nil {
			return nil, takesStep{round, 0}, err
		}
		marked, err := takesIsMarked(log, filepath.Join(markers, hookkit.EncodeURIComponent(name)+".taken"), &round)
		if err != nil {
			return nil, takesStep{round, 0}, err
		}
		if marked {
			taken = append(taken, index)
		}
	}
	return taken, takesStep{}, nil
}

func takesIsMarked(log *takesLog, file string, round *int) (bool, error) {
	*round++
	log.at = takesStep{*round, 0}
	info, err := os.Lstat(file)
	if err != nil {
		failure := hookkit.NodeError(err, "lstat", file, "")
		if hookkit.HasErrnoCode(failure, "ENOENT") {
			return false, nil
		}
		return false, failure
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o400 == 0 {
		return false, errors.New("the take marker " + file + " cannot be read")
	}
	*round++
	log.at = takesStep{*round, 0}
	text, found, err := takesKeptText(file)
	if err != nil || !found {
		return false, err
	}
	if text != "" {
		log.damaged(file, file+" is damaged", errors.New("a take marker is an empty file"))
		return false, nil
	}
	return true, nil
}

func takesReadFile(file string) (string, error) {
	raw, err := os.ReadFile(file)
	if err == nil {
		return hookkit.TakesUTF8Text(raw), nil
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) && pathErr.Op == "read" {
		return "", hookkit.NodeError(pathErr.Err, "read", "", "")
	}
	return "", hookkit.NodeError(err, "open", file, "")
}

func takesKeptText(file string) (string, bool, error) {
	text, err := takesReadFile(file)
	if err == nil {
		return text, true, nil
	}
	if hookkit.HasErrnoCode(err, "ENOENT") {
		return "", false, nil
	}
	return "", false, errors.New(file + " cannot be read: " + hookkit.MessageFor(err))
}

func (l *takesLog) damaged(file, what string, err error) {
	takesDamaged.Lock()
	told := takesDamaged.files[file]
	takesDamaged.files[file] = true
	takesDamaged.Unlock()
	if told {
		return
	}
	text := "envoy: " + what + ", so it counts as missing — " + takesCollapseSpace(l.run.Held.MessageFor(err)) + "\n"
	if l.lines == nil {
		l.run.Err(text)
		return
	}
	*l.lines = append(*l.lines, takesLine{at: l.at, text: text})
}

func takesCollapseSpace(text string) string {
	var out strings.Builder
	inSpace := false
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if takesJSSpace(r) {
			if !inSpace {
				out.WriteByte(' ')
			}
			inSpace = true
		} else {
			inSpace = false
			out.WriteString(text[i : i+size])
		}
		i += size
	}
	return out.String()
}

func takesJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func takesLegacyRows(log *takesLog, file string) ([]string, error) {
	text, found, err := takesKeptText(file)
	if err != nil || !found {
		return nil, err
	}
	value, err := hookkit.TakesJSONParse(text)
	if err != nil {
		log.damaged(file, file+" is damaged", err)
		return nil, nil
	}
	ids, err := takesTurnRows(log, file, value)
	if err != nil {
		log.damaged(file, file+" is damaged", err)
		return nil, nil
	}
	return ids, nil
}

func takesTurnRows(log *takesLog, file string, value any) ([]string, error) {
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil, &hookkit.ZodError{Issues: []hookkit.Object{hookkit.ZodInvalidType(nil, "object", hookkit.ZodTypeOf(value))}}
	}
	var issues []hookkit.Object
	var ids []string
	for _, key := range takesTurnKeys {
		got, present := object.Get(key)
		if !present {
			continue
		}
		rows, isArray := got.([]any)
		if !isArray {
			issues = append(issues, hookkit.ZodInvalidType(hookkit.Path{key}, "array", hookkit.ZodTypeOf(got)))
			continue
		}
		for _, row := range rows {
			id, rowIssues := takesTurnRow(key, row)
			if len(rowIssues) > 0 {
				log.damaged(file, "a row of "+file+" cannot be read", &hookkit.ZodError{Issues: rowIssues})
				continue
			}
			if key == "rows" {
				ids = append(ids, id)
			}
		}
	}
	if len(issues) > 0 {
		return nil, &hookkit.ZodError{Issues: issues}
	}
	return ids, nil
}

func takesTurnRow(key string, row any) (string, []hookkit.Object) {
	switch key {
	case "commands":
		return "", takesCommandIssues(row)
	case "rows":
		object, ok := row.(hookkit.Object)
		if !ok {
			return "", []hookkit.Object{hookkit.ZodInvalidType(nil, "object", hookkit.ZodTypeOf(row))}
		}
		issues := takesStringIssues(object, "row")
		issues = append(issues, takesStringIssues(object, "message_id")...)
		id, _ := optionalString(object, "message_id")
		return id, issues
	case "waiting":
		object, ok := row.(hookkit.Object)
		if !ok {
			return "", []hookkit.Object{hookkit.ZodInvalidType(nil, "object", hookkit.ZodTypeOf(row))}
		}
		issues := takesAttemptKeyIssues(takesField(object, "attempt"), hookkit.Path{"attempt"})
		issues = append(issues, takesStringIssues(object, "message_id")...)
		issues = append(issues, takesStringIssues(object, "body")...)
		if mode, ok := takesField(object, "mode").(string); !ok || (mode != "aside" && mode != "steer") {
			issues = append(issues, hookkit.ZodInvalidValue(hookkit.Path{"mode"}, []string{"aside", "steer"}))
		}
		return "", issues
	default:
		return "", takesAttemptKeyIssues(row, nil)
	}
}

func takesCommandIssues(row any) []hookkit.Object {
	tuple, ok := row.([]any)
	if !ok {
		return []hookkit.Object{hookkit.ZodInvalidType(nil, "tuple", hookkit.ZodTypeOf(row))}
	}
	if len(tuple) > 2 {
		return []hookkit.Object{{
			{Key: "code", Value: "too_big"},
			{Key: "maximum", Value: 2},
			{Key: "inclusive", Value: true},
			{Key: "origin", Value: "array"},
			{Key: "path", Value: []any{}},
			{Key: "message", Value: "Too big: expected array to have <=2 items"},
		}}
	}
	if len(tuple) < 1 {
		return []hookkit.Object{{
			{Key: "code", Value: "too_small"},
			{Key: "minimum", Value: 2},
			{Key: "origin", Value: "array"},
			{Key: "path", Value: []any{}},
			{Key: "message", Value: "Too small: expected array to have >2 items"},
		}}
	}
	issues := takesAttemptKeyIssues(tuple[0], hookkit.Path{0})
	receipt := hookkit.Undefined
	if len(tuple) == 2 {
		receipt = tuple[1]
	}
	if text, ok := receipt.(string); !ok || (text != "queued" && text != "started" && text != "answered") {
		issues = append(issues, hookkit.ZodInvalidValue(hookkit.Path{1}, []string{"queued", "started", "answered"}))
	}
	return issues
}

func takesAttemptKeyIssues(value any, path hookkit.Path) []hookkit.Object {
	text, ok := value.(string)
	if !ok {
		return []hookkit.Object{hookkit.ZodInvalidType(path, "string", hookkit.ZodTypeOf(value))}
	}
	if takesAttemptKeyShape.MatchString(text) {
		return nil
	}
	at := []any{}
	at = append(at, path...)
	return []hookkit.Object{{
		{Key: "origin", Value: "string"},
		{Key: "code", Value: "invalid_format"},
		{Key: "format", Value: "regex"},
		{Key: "pattern", Value: takesAttemptKeyPattern},
		{Key: "path", Value: at},
		{Key: "message", Value: "Invalid string: must match pattern " + takesAttemptKeyPattern},
	}}
}

func takesStringIssues(object hookkit.Object, key string) []hookkit.Object {
	value := takesField(object, key)
	if _, ok := value.(string); ok {
		return nil
	}
	return []hookkit.Object{hookkit.ZodInvalidType(hookkit.Path{key}, "string", hookkit.ZodTypeOf(value))}
}

func takesField(object hookkit.Object, key string) any {
	value, ok := object.Get(key)
	if !ok {
		return hookkit.Undefined
	}
	return value
}

func takesResolve(run *Run, directory, name string) string {
	if filepath.IsAbs(directory) {
		return filepath.Join(directory, name)
	}
	if cwd, err := run.Getwd(); err == nil {
		return filepath.Join(cwd, directory, name)
	}
	return filepath.Join(directory, name)
}
