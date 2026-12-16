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
	var stack [untaggedDepth]uintptr
	depth := runtime.Callers(2, stack[:])
	u := &c.untagged
	u.mu.Lock()
	if _, logged := u.seen[stack]; logged || u.limited {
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
	u.seen[stack] = struct{}{}
	u.mu.Unlock()
	logOf(log).Warn(UntaggedMsg, "method", request.Method, "path", request.URL.Path, "installation", installation,
		"stack", callerFrames(stack[:depth]))
}

func logOf(log *slog.Logger) *slog.Logger {
	if log == nil {
		return slog.Default()
	}
	return log
}

// callerFrames is the frames of stack that run no transport, at most untaggedShown of them from
// the innermost out, each as "function file:line". Every frame inside the outermost RoundTrip
// runs the call: a program may wrap the Counter's transport in its own, as a type or as a closure
// a function type's RoundTrip runs, so those frames are left out whatever their names, and so is
// each transportFrame (net/http's and the runtime's) above them.
func callerFrames(stack []uintptr) []string {
	all := make([]runtime.Frame, 0, len(stack))
	frames := runtime.CallersFrames(stack)
	for more := true; more; {
		var frame runtime.Frame
		frame, more = frames.Next()
		all = append(all, frame)
	}
	start := 0
	for at, frame := range all {
		if strings.HasSuffix(frame.Function, ".RoundTrip") {
			start = at + 1
		}
	}
	var shown []string
	for _, frame := range all[start:] {
		if transportFrame(frame.Function) {
			continue
		}
		shown = append(shown, fmt.Sprintf("%s %s:%d", frame.Function, filepath.Base(frame.File), frame.Line))
		if len(shown) == untaggedShown {
			break
		}
	}
	return shown
}

// transportFrame says whether function runs a call rather than makes it, above the outermost
// RoundTrip: net/http's client and the runtime's.
func transportFrame(function string) bool {
	return strings.HasPrefix(function, "runtime.") || strings.HasPrefix(function, "net/http.")
}
