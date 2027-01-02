package hook

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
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

func takenMessages(run *Run, session string, candidates []string) (map[string]bool, error) {
	directory, ok := run.PluginDataDirectory(run.Host)
	if !ok {
		return nil, errors.New("the plugin's state directory is unset")
	}
	var codexFile string
	var codexErr error
	if run.Host == Codex {
		codexFile, codexErr = recordsCodexFile(directory, session)
	}
	markers, markersErr := takesMarked(run, directory, session, candidates)
	legacy, legacyErr := takesLegacyRows(run, takesTurnsFile(directory, session))
	if codexErr != nil {
		return nil, codexErr
	}
	var recorded map[string]bool
	var recordedErr error
	if run.Host == Codex {
		recorded, recordedErr = recordsTakenFile(codexFile, session)
	} else {
		recorded, recordedErr = recordsClaudeTakes(run, takesClaudeConfigDir(run), session)
	}
	for _, err := range []error{markersErr, legacyErr, recordedErr} {
		if err != nil {
			return nil, err
		}
	}
	taken := map[string]bool{}
	for _, id := range markers {
		taken[id] = true
	}
	for id := range recorded {
		taken[id] = true
	}
	for _, id := range legacy {
		taken[id] = true
	}
	return taken, nil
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

func takesMarked(run *Run, directory, session string, candidates []string) ([]string, error) {
	markers := takesMarkersDirectory(directory, session)
	var taken []string
	for _, id := range candidates {
		if id == "" {
			continue
		}
		name, err := hookkit.EncodeURIComponentJS(id)
		if err != nil {
			return nil, err
		}
		marked, err := takesIsMarked(run, filepath.Join(markers, name+".taken"))
		if err != nil {
			return nil, err
		}
		if marked {
			taken = append(taken, id)
		}
	}
	return taken, nil
}

func takesIsMarked(run *Run, file string) (bool, error) {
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
	text, found, err := takesKeptText(file)
	if err != nil || !found {
		return false, err
	}
	if text != "" {
		takesTellDamaged(run, file, file+" is damaged", errors.New("a take marker is an empty file"))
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

func takesTellDamaged(run *Run, file, what string, err error) {
	takesDamaged.Lock()
	told := takesDamaged.files[file]
	takesDamaged.files[file] = true
	takesDamaged.Unlock()
	if told {
		return
	}
	run.Err("envoy: " + what + ", so it counts as missing — " + takesCollapseSpace(run.Held.MessageFor(err)) + "\n")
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

func takesLegacyRows(run *Run, file string) ([]string, error) {
	text, found, err := takesKeptText(file)
	if err != nil || !found {
		return nil, err
	}
	value, err := hookkit.TakesJSONParse(text)
	if err != nil {
		takesTellDamaged(run, file, file+" is damaged", err)
		return nil, nil
	}
	ids, err := takesTurnRows(run, file, value)
	if err != nil {
		takesTellDamaged(run, file, file+" is damaged", err)
		return nil, nil
	}
	return ids, nil
}

func takesTurnRows(run *Run, file string, value any) ([]string, error) {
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
				takesTellDamaged(run, file, "a row of "+file+" cannot be read", &hookkit.ZodError{Issues: rowIssues})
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
