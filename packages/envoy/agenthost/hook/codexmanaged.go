package hook

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type managedParent struct {
	Home            string
	SessionID       string
	ClaimToken      string
	Generation      int64
	UpdateDirectory string
}

var roleThreadShape = regexp.MustCompile(`^[0-9A-Za-z-]+$`)

var errNoParentReceipt = errors.New("The Codex hook has no current parent role receipt")

var errBadThreadMarker = errors.New("The bridge has not written a valid private Codex thread marker")

func (r *Run) managedParent(session string) (*managedParent, error) {
	home, homeSet := r.Lookup("CODEX_HOME")
	markerFile, markerSet := r.Lookup("LEGION_CODEX_THREAD_FILE")
	if !homeSet || !markerSet {
		return nil, nil
	}
	thread, err := readCodexThreadMarker(markerFile)
	if err != nil {
		return nil, err
	}
	if thread != session {
		return nil, nil
	}
	receipt, err := readPrivateRoleState(markerFile+".role", "Codex role receipt")
	if err != nil {
		return nil, err
	}
	binding, err := parseCodexRoleBinding(receipt)
	if err != nil {
		return nil, err
	}
	generation, ok := safeGeneration(r.Env("LEGION_GENERATION"))
	if binding.threadID != session || !ok {
		return nil, errNoParentReceipt
	}
	return &managedParent{
		Home:            home,
		SessionID:       session,
		ClaimToken:      binding.claimToken,
		Generation:      generation,
		UpdateDirectory: markerFile + ".update",
	}, nil
}

func readCodexThreadMarker(path string) (string, error) {
	value, err := readPrivateRoleState(path, "Codex thread marker")
	if err != nil {
		return "", errBadThreadMarker
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return "", errBadThreadMarker
	}
	thread, _ := object.Get("threadId")
	transcript, _ := object.Get("transcriptPath")
	threadText, threadOK := thread.(string)
	transcriptText, transcriptOK := transcript.(string)
	if !threadOK || !roleThreadShape.MatchString(threadText) || !transcriptOK || transcriptText == "" {
		return "", errBadThreadMarker
	}
	for _, field := range object {
		if field.Key != "threadId" && field.Key != "transcriptPath" {
			return "", errBadThreadMarker
		}
	}
	return threadText, nil
}

func readPrivateRoleState(path, what string) (any, error) {
	if !strings.HasPrefix(path, "/") {
		return nil, errors.New(what + " must have an absolute path")
	}
	file, info, err := openPrivateFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || !ownedByWorker(info) {
		return nil, errors.New(what + " must be a private mode-0600 file owned by the worker")
	}
	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, hookkit.NodeError(err, "read", "", "")
	}
	text := hookkit.DecodeUTF8(raw)
	if !json.Valid([]byte(text)) {
		return nil, errors.New(what + " is not JSON")
	}
	return hookkit.DecodeJS([]byte(text))
}

func openPrivateFile(path string) (*os.File, os.FileInfo, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, hookkit.NodeError(err, "open", path, "")
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, hookkit.NodeError(err, "fstat", "", "")
	}
	return file, info, nil
}

func ownedByWorker(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}

type codexRoleBinding struct {
	threadID   string
	claimToken string
}

func parseCodexRoleBinding(value any) (codexRoleBinding, error) {
	object, ok := value.(hookkit.Object)
	if !ok {
		return codexRoleBinding{}, &hookkit.ZodError{Issues: []hookkit.Object{hookkit.ZodInvalidType(nil, "object", hookkit.ZodTypeOf(value))}}
	}
	var issues []hookkit.Object
	field := func(key string) any {
		got, present := object.Get(key)
		if !present {
			return hookkit.Undefined
		}
		return got
	}
	thread, threadOK := field("threadId").(string)
	switch {
	case !threadOK:
		issues = append(issues, hookkit.ZodInvalidType(hookkit.Path{"threadId"}, "string", hookkit.ZodTypeOf(field("threadId"))))
	case !roleThreadShape.MatchString(thread):
		issues = append(issues, zodCustomIssue(hookkit.Path{"threadId"}))
	}
	claim, claimOK := field("claimToken").(string)
	switch {
	case !claimOK:
		issues = append(issues, hookkit.ZodInvalidType(hookkit.Path{"claimToken"}, "string", hookkit.ZodTypeOf(field("claimToken"))))
	case claim == "":
		issues = append(issues, hookkit.ZodTooSmallString(hookkit.Path{"claimToken"}, 1))
	}
	if replaces := field("replaces"); replaces != hookkit.Undefined {
		text, isString := replaces.(string)
		switch {
		case !isString:
			issues = append(issues, hookkit.ZodInvalidType(hookkit.Path{"replaces"}, "string", hookkit.ZodTypeOf(replaces)))
		case !roleThreadShape.MatchString(text):
			issues = append(issues, zodCustomIssue(hookkit.Path{"replaces"}))
		}
	}
	var unrecognized []string
	for _, f := range object {
		if f.Key != "threadId" && f.Key != "claimToken" && f.Key != "replaces" {
			unrecognized = append(unrecognized, f.Key)
		}
	}
	if len(unrecognized) > 0 {
		issues = append(issues, zodUnrecognizedKeys(unrecognized))
	}
	if len(issues) > 0 {
		return codexRoleBinding{}, &hookkit.ZodError{Issues: issues}
	}
	return codexRoleBinding{threadID: thread, claimToken: claim}, nil
}

func zodCustomIssue(path hookkit.Path) hookkit.Object {
	return hookkit.Object{
		{Key: "code", Value: "custom"},
		{Key: "path", Value: []any(path)},
		{Key: "message", Value: "Invalid input"},
	}
}

func zodUnrecognizedKeys(keys []string) hookkit.Object {
	quoted := make([]string, len(keys))
	for i, key := range keys {
		quoted[i] = `"` + key + `"`
	}
	noun := "key"
	if len(keys) > 1 {
		noun = "keys"
	}
	return hookkit.Object{
		{Key: "code", Value: "unrecognized_keys"},
		{Key: "keys", Value: keys},
		{Key: "path", Value: []any{}},
		{Key: "message", Value: "Unrecognized " + noun + ": " + strings.Join(quoted, ", ")},
	}
}

func safeGeneration(text string) (int64, bool) {
	n := hookkit.StringToNumber(text)
	if !isSafeInteger(n) || n < 1 {
		return 0, false
	}
	return int64(n), true
}

func isSafeInteger(n float64) bool {
	return !math.IsInf(n, 0) && !math.IsNaN(n) && n == math.Trunc(n) && math.Abs(n) <= 1<<53-1
}

func readUpdateAnsweredMark(directory string) (*string, error) {
	path := filepath.Join(directory, "update-answered")
	file, err := os.Open(path)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return nil, nil
		}
		return nil, hookkit.NodeError(err, "open", path, "")
	}
	defer file.Close()
	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, hookkit.NodeError(err, "read", "", "")
	}
	text := hookkit.DecodeUTF8(raw)
	return &text, nil
}
