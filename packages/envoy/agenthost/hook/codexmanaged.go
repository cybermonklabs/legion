package hook

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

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
	text := jsUTF8Text(raw)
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
	n := jsNumber(text)
	if !isSafeInteger(n) || n < 1 {
		return 0, false
	}
	return int64(n), true
}

func isSafeInteger(n float64) bool {
	return !math.IsInf(n, 0) && !math.IsNaN(n) && n == math.Trunc(n) && math.Abs(n) <= 1<<53-1
}

var jsDecimalLiteral = regexp.MustCompile(`^[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

func jsNumber(text string) float64 {
	text = strings.TrimFunc(text, isJSWhiteSpace)
	if text == "" {
		return 0
	}
	if len(text) > 2 && text[0] == '0' {
		base := 0
		switch text[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			return jsRadixNumber(text[2:], base)
		}
	}
	switch text {
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if !jsDecimalLiteral.MatchString(text) {
		return math.NaN()
	}
	n, err := strconv.ParseFloat(text, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return math.NaN()
	}
	return n
}

func jsRadixNumber(digits string, base int) float64 {
	n := 0.0
	for _, c := range digits {
		var d int
		switch {
		case c >= '0' && c <= '9':
			d = int(c - '0')
		case c >= 'a' && c <= 'f':
			d = int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = int(c-'A') + 10
		default:
			return math.NaN()
		}
		if d >= base {
			return math.NaN()
		}
		n = n*float64(base) + float64(d)
	}
	return n
}

func isJSWhiteSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func jsUTF8Text(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	var out strings.Builder
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRune(raw[i:])
		if r != utf8.RuneError || size > 1 {
			out.Write(raw[i : i+size])
			i += size
			continue
		}
		out.WriteRune(utf8.RuneError)
		i += utf8MaximalSubpart(raw[i:])
	}
	return out.String()
}

func utf8MaximalSubpart(raw []byte) int {
	lo, hi := byte(0x80), byte(0xbf)
	var need int
	switch c := raw[0]; {
	case c >= 0xc2 && c <= 0xdf:
		need = 1
	case c == 0xe0:
		need, lo = 2, 0xa0
	case c == 0xed:
		need, hi = 2, 0x9f
	case c >= 0xe1 && c <= 0xef:
		need = 2
	case c == 0xf0:
		need, lo = 3, 0x90
	case c == 0xf4:
		need, hi = 3, 0x8f
	case c >= 0xf1 && c <= 0xf3:
		need = 3
	default:
		return 1
	}
	n := 1
	for ; n <= need && n < len(raw); n++ {
		if raw[n] < lo || raw[n] > hi {
			break
		}
		lo, hi = 0x80, 0xbf
	}
	return n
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
	text := jsUTF8Text(raw)
	return &text, nil
}
