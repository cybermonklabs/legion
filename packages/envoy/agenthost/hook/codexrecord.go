package hook

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type codexSessionRecord struct {
	SessionID       string
	TranscriptPath  string
	CodexHome       string
	Cwd             string
	Source          *string
	Generation      *string
	CodexExecutable *string
	CodexStarted    *string
	zodOrder        bool
}

func nullable(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func (c *codexSessionRecord) object() hookkit.Object {
	if c.zodOrder {
		object := hookkit.Object{
			{Key: "session_id", Value: c.SessionID},
			{Key: "transcript_path", Value: c.TranscriptPath},
			{Key: "codex_home", Value: c.CodexHome},
			{Key: "cwd", Value: c.Cwd},
			{Key: "source", Value: nullable(c.Source)},
		}
		if c.Generation != nil {
			object = append(object, hookkit.Field{Key: "generation", Value: *c.Generation})
		}
		return append(object,
			hookkit.Field{Key: "codex_executable", Value: nullable(c.CodexExecutable)},
			hookkit.Field{Key: "codex_started", Value: nullable(c.CodexStarted)},
		)
	}
	object := hookkit.Object{
		{Key: "codex_executable", Value: nullable(c.CodexExecutable)},
		{Key: "codex_home", Value: c.CodexHome},
		{Key: "codex_started", Value: nullable(c.CodexStarted)},
		{Key: "cwd", Value: c.Cwd},
		{Key: "session_id", Value: c.SessionID},
		{Key: "source", Value: nullable(c.Source)},
		{Key: "transcript_path", Value: c.TranscriptPath},
	}
	if c.Generation != nil {
		object = append(object, hookkit.Field{Key: "generation", Value: *c.Generation})
	}
	return object
}

func parseCodexSessionRecord(text []byte) *codexSessionRecord {
	value, err := hookkit.DecodeJS(text)
	if err != nil {
		return nil
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil
	}
	record := &codexSessionRecord{zodOrder: true}
	valid := true
	required := func(key string, min bool, into *string) {
		got, _ := object.Get(key)
		text, isString := got.(string)
		if !isString || (min && text == "") {
			valid = false
			return
		}
		*into = text
	}
	nullableString := func(key string, optional, defaultNull bool, into **string) {
		got, present := object.Get(key)
		switch text := got.(type) {
		case string:
			*into = &text
		case nil:
			if !present && !optional && !defaultNull {
				valid = false
			}
			if present && optional {
				valid = false
			}
		default:
			valid = false
		}
	}
	required("session_id", true, &record.SessionID)
	required("transcript_path", false, &record.TranscriptPath)
	required("codex_home", true, &record.CodexHome)
	required("cwd", true, &record.Cwd)
	nullableString("source", false, false, &record.Source)
	nullableString("generation", true, false, &record.Generation)
	nullableString("codex_executable", false, false, &record.CodexExecutable)
	nullableString("codex_started", false, true, &record.CodexStarted)
	if !valid {
		return nil
	}
	return record
}

func readCodexSessionRecord(file string) (*codexSessionRecord, error) {
	text, err := nodeReadFile(file)
	if err != nil {
		if isNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return parseCodexSessionRecord(text), nil
}

func writeCodexSessionRecord(file string, record *codexSessionRecord) error {
	if err := hookkit.MkdirAllMode(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	temporary := file + "." + strconv.Itoa(os.Getpid()) + ".tmp"
	if err := nodeWriteFile(temporary, []byte(hookkit.StringifyValue(record.object())), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600); err != nil {
		return err
	}
	return nodeRename(temporary, file)
}

func codexSessionRecordFile(pd string, pid int) string {
	return filepath.Join(pd, "codex-sessions", strconv.Itoa(pid)+".json")
}

var threadIDPattern = regexp.MustCompile(`^[0-9A-Za-z-]+$`)

func threadIDShape(id string) bool { return threadIDPattern.MatchString(id) }

func sharedCodexRecordFile(pd string, pid int, thread string) (string, error) {
	if !threadIDShape(thread) {
		return "", errors.New("Codex supplied an invalid thread id")
	}
	return filepath.Join(pd, "codex-sessions", strconv.Itoa(pid), thread+".json"), nil
}

func codexServersDirectory(pd string, pid int) string {
	return filepath.Join(pd, "codex-servers", strconv.Itoa(pid))
}

func sharedCodexMutationDirectory(pd string, pid int, started string) string {
	return filepath.Join(codexServersDirectory(pd, pid), "mutations-"+hookkit.EncodeURIComponent(started))
}

func sharedCodexEndedFile(file, generation string) string {
	return file + "." + hex.EncodeToString([]byte(generation)) + ".ended"
}

func codexEndedFile(pd string, pid int, session string) string {
	return filepath.Join(pd, "codex-sessions", strconv.Itoa(pid)+"."+hookkit.EncodeURIComponent(session)+".ended")
}

func sharedCodexThreadEnded(file, generation string) (bool, error) {
	if err := nodeAccess(sharedCodexEndedFile(file, generation)); err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func markSharedCodexThreadEnded(file, generation string) error {
	err := nodeWriteFile(sharedCodexEndedFile(file, generation), nil, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil && !hookkit.HasErrnoCode(err, "EEXIST") && !hookkit.HasErrnoCode(err, "ENOENT") {
		return err
	}
	return nil
}

func loadedSharedCodexGeneration(file, started string) (string, bool, error) {
	record, err := readCodexSessionRecord(file)
	if err != nil {
		return "", false, err
	}
	if record == nil || record.CodexStarted == nil || *record.CodexStarted != started || record.Generation == nil {
		return "", false, nil
	}
	ended, err := sharedCodexThreadEnded(file, *record.Generation)
	if err != nil || ended {
		return "", false, err
	}
	return *record.Generation, true, nil
}

func (r *Run) sharedCodexGeneration(pd string, codex processIdentity, thread string) (string, bool, error) {
	file, err := sharedCodexRecordFile(pd, codex.PID, thread)
	if err != nil {
		return "", false, err
	}
	record, err := readCodexSessionRecord(file)
	if err != nil || record == nil || record.CodexStarted == nil || *record.CodexStarted != codex.Started || record.Generation == nil {
		return "", false, err
	}
	return *record.Generation, true, nil
}

func recordOfProcess(record *codexSessionRecord, started string) bool {
	return record.CodexStarted != nil && started != "" && *record.CodexStarted == started
}

func markSessionEnded(pd string, pid int, session string, now time.Time) error {
	marker := codexEndedFile(pd, pid, session)
	if err := hookkit.MkdirAllMode(filepath.Dir(marker), 0o700); err != nil {
		return err
	}
	if err := nodeWriteFile(marker, nil, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600); err != nil {
		return err
	}
	file := codexSessionRecordFile(pd, pid)
	if err := os.Chtimes(file, now, now); err != nil {
		return hookkit.NodeError(err, "utime", file, "")
	}
	return nil
}

func (r *Run) codexHome() string {
	if home, ok := r.Lookup("CODEX_HOME"); ok && home != "" {
		return home
	}
	return filepath.Join(dispatchsettings.HomeDirectory(r.SettingsEnv()), ".codex")
}

func codexExecutable(pid int) *string {
	target, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
	if err != nil {
		return nil
	}
	return &target
}

var prunedRecordName = regexp.MustCompile(`^(\d+)(?:\.(?:json|.+\.ended))?$`)

var prunedServerName = regexp.MustCompile(`^\d+$`)

func pruneStateDirectory(directory string, isStale func(name string) bool) error {
	names, err := nodeReadDir(directory)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return nil
		}
		return err
	}
	for _, name := range names {
		if !isStale(name) {
			continue
		}
		if err := hookkit.RemoveForce(filepath.Join(directory, name)); err != nil {
			return err
		}
	}
	return nil
}

func digitsExist(digits string) bool {
	pid, err := strconv.Atoi(digits)
	return err == nil && ProcessExists(pid)
}

func pruneCodexSessionRecords(pd string) error {
	err := pruneStateDirectory(filepath.Join(pd, "codex-sessions"), func(name string) bool {
		match := prunedRecordName.FindStringSubmatch(name)
		return match != nil && !digitsExist(match[1])
	})
	if err != nil {
		return err
	}
	return pruneStateDirectory(filepath.Join(pd, "codex-servers"), func(name string) bool {
		return prunedServerName.MatchString(name) && !digitsExist(name)
	})
}

var valueOptions = map[string]bool{
	"-c": true, "--config": true, "--enable": true, "--disable": true, "--remote": true,
	"--remote-auth-token-env": true, "-i": true, "--image": true, "-m": true, "--model": true,
	"--local-provider": true, "-p": true, "--profile": true, "-s": true, "--sandbox": true, "-a": true,
	"--ask-for-approval": true, "-C": true, "--cd": true, "--add-dir": true,
}

var sharedSubcommands = map[string]bool{"agents": true, "app-server": true}

func codexSubcommand(args []string) (string, bool) {
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			if index+1 < len(args) {
				return args[index+1], true
			}
			return "", false
		}
		if !strings.HasPrefix(arg, "-") {
			return arg, true
		}
		if valueOptions[arg] {
			index++
		}
	}
	return "", false
}

func lineNamesSharedAppServer(line string) bool {
	words := strings.Split(line, " ")
	word := func(index int) string {
		if index < len(words) {
			return words[index]
		}
		return ""
	}
	for index := 1; index < len(words); index++ {
		current := words[index]
		if current == "--" {
			return sharedSubcommands[word(index+1)]
		}
		if !strings.HasPrefix(current, "-") {
			return sharedSubcommands[current]
		}
		if valueOptions[current] {
			for at := index + 2; at < len(words); at++ {
				if sharedSubcommands[words[at]] && onlyOptionsAfter(words, at) {
					return true
				}
			}
			return false
		}
	}
	return false
}

func onlyOptionsAfter(words []string, at int) bool {
	for later := at + 1; later < len(words); later++ {
		if !strings.HasPrefix(words[later], "-") && !strings.HasPrefix(words[later-1], "-") {
			return false
		}
	}
	return true
}

func (r *Run) sharedAppServer(ctx context.Context, pid int, timeout time.Duration) (bool, string) {
	raw, err := os.ReadFile(filepath.Join(r.ProcRoot, strconv.Itoa(pid), "cmdline"))
	if err == nil {
		argv := strings.Split(string(raw), "\x00")
		subcommand, ok := codexSubcommand(argv[1:])
		return ok && sharedSubcommands[subcommand], ""
	}
	line, failure := r.PsNow(ctx, "args", pid, timeout)
	if failure != "" {
		return false, failure
	}
	return lineNamesSharedAppServer(line), ""
}
