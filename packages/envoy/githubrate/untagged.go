package githubrate

import (
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// UntaggedMsg is the message of the line a Counter logs for the first call of each code path that
// called GitHub with no caller kind (Counter.SetUntaggedLog). Such a call counts under Other, which
// no caller is meant to make, so the line names the path that needs a kind of its own.
const UntaggedMsg = "github_call_untagged"

// UntaggedLimitMsg is the message of the line a Counter logs once, when it holds UntaggedPathLimit
// untagged paths and meets another: it logs no path from then on.
const UntaggedLimitMsg = "github_call_untagged_limit"

// UntaggedPathLimit is how many untagged paths a Counter logs, which bounds what it holds of them.
const UntaggedPathLimit = 64

// untaggedDepth is how many frames of a call's stack identify its path, and untaggedShown how many
// of the caller's frames its line names.
const (
	untaggedDepth = 48
	untaggedShown = 16
)

// untaggedPaths is a Counter's record of the untagged paths it logged, by their stacks.
type untaggedPaths struct {
	mu      sync.Mutex
	log     *slog.Logger
	seen    map[[untaggedDepth]uintptr]struct{}
	limited bool
}

// SetUntaggedLog makes log the logger of the Counter's untagged-path lines; nil is slog.Default().
func (c *Counter) SetUntaggedLog(log *slog.Logger) {
	c.untagged.mu.Lock()
	defer c.untagged.mu.Unlock()
	c.untagged.log = log
}

// reportUntagged logs request, a call whose context carries no caller kind, counted under
// installation (Counter.count), when its stack is a path the Counter has not logged: one WARN line
// of UntaggedMsg with the request's method and URL path, the installation and the caller's frames
// below the transport, from the innermost out. The first UntaggedPathLimit paths are logged, then
// one UntaggedLimitMsg line, then nothing. The transport runs on its caller's goroutine
// (http.Client.Do), so the stack holds the code that made the call.
func (c *Counter) reportUntagged(request *http.Request, installation string) {
	u := &c.untagged
	u.mu.Lock()
	if u.limited {
		u.mu.Unlock()
		return
	}
	var stack [untaggedDepth]uintptr
	depth := runtime.Callers(2, stack[:])
	var key [untaggedDepth]uintptr
	var shown [untaggedShown]runtime.Frame
	n := callerPath(stack[:depth], &key, &shown)
	if _, logged := u.seen[key]; logged {
		u.mu.Unlock()
		return
	}
	log := u.log
	if len(u.seen) == UntaggedPathLimit {
		u.limited = true
		u.mu.Unlock()
		logOf(log).Warn(UntaggedLimitMsg, "limit", UntaggedPathLimit)
		return
	}
	if u.seen == nil {
		u.seen = map[[untaggedDepth]uintptr]struct{}{}
	}
	u.seen[key] = struct{}{}
	u.mu.Unlock()
	logOf(log).Warn(UntaggedMsg, "method", request.Method, "path", request.URL.Path, "installation", installation,
		"stack", formatCallerFrames(shown[:n]))
}

func logOf(log *slog.Logger) *slog.Logger {
	if log == nil {
		return slog.Default()
	}
	return log
}

// callerPath uses the same non-transport frames for the key and the warning. A transport can
// report an error and an answer from different instructions without creating a second caller.
func callerPath(stack []uintptr, key *[untaggedDepth]uintptr, shown *[untaggedShown]runtime.Frame) int {
	n := 0
	frames := runtime.CallersFrames(stack)
	for more := len(stack) != 0; more; {
		var frame runtime.Frame
		frame, more = frames.Next()
		if strings.HasSuffix(frame.Function, ".RoundTrip") {
			// Even frames from a caller-defined wrapper belong to the transport.
			n = 0
			continue
		}
		if frame.PC == 0 || transportFrame(frame.Function) || n == len(key) {
			continue
		}
		key[n] = frame.PC
		if n < len(shown) {
			shown[n] = frame
		}
		n++
	}
	clear(key[n:])
	return min(n, len(shown))
}

func formatCallerFrames(frames []runtime.Frame) []string {
	if len(frames) == 0 {
		return nil
	}
	shown := make([]string, len(frames))
	for i, frame := range frames {
		shown[i] = fmt.Sprintf("%s %s:%d", frame.Function, filepath.Base(frame.File), frame.Line)
	}
	return shown
}

// transportFrame says whether function runs a call rather than makes it, above the outermost
// RoundTrip: net/http's client and the runtime's.
func transportFrame(function string) bool {
	return strings.HasPrefix(function, "runtime.") || strings.HasPrefix(function, "net/http.")
}
