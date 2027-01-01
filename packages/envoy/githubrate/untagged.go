package githubrate

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const UntaggedMsg = "github_call_untagged"

const UntaggedLimitMsg = "github_call_untagged_limit"

const UntaggedPathLimit = 64

const (
	untaggedDepth = 48
	untaggedShown = 16
)

type untaggedPaths struct {
	mu      sync.Mutex
	log     *slog.Logger
	seen    map[[untaggedDepth]uintptr]struct{}
	limited bool
}

func (c *Counter) SetUntaggedLog(log *slog.Logger) {
	c.untagged.mu.Lock()
	defer c.untagged.mu.Unlock()
	c.untagged.log = log
}

const sourceCallerPrefix = "source:"

type callerSourceKey struct{}

// WithCallerSource preserves the initiating code location for a request sent by another goroutine.
func WithCallerSource(ctx context.Context) context.Context {
	if CallerOf(ctx) != Other || ctx.Value(callerSourceKey{}) != nil {
		return ctx
	}
	if source := callerSource(); source != "" {
		return context.WithValue(ctx, callerSourceKey{}, source)
	}
	return ctx
}

func requestCaller(ctx context.Context) string {
	if caller := CallerOf(ctx); caller != Other {
		return caller
	}
	if caller, _ := ctx.Value(callerSourceKey{}).(string); caller != "" {
		return caller
	}
	if caller := callerSource(); caller != "" {
		return caller
	}
	return "UNKNOWN"
}

func callerSource() string {
	var pcs [untaggedDepth]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for more := n != 0; more; {
		var frame runtime.Frame
		frame, more = frames.Next()
		name := frame.Function
		if strings.HasSuffix(frame.File, "_test.go") ||
			strings.HasPrefix(name, "github.com/cybermonklabs/legion/packages/envoy/githubrate.") ||
			strings.HasPrefix(name, "github.com/cybermonklabs/legion/packages/envoy/roundtrip.") ||
			strings.HasPrefix(name, "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp.") ||
			strings.HasPrefix(name, "github.com/cybermonklabs/legion/packages/daemon/internal/githubrest.") {
			continue
		}
		// A caller is a metric's label, so each program's functions keep the prefix that its series carry.
		if function, found := strings.CutPrefix(name, "github.com/cybermonklabs/legion/packages/daemon/"); found {
			return sourceCallerPrefix + "legion/daemon/" + function
		}
		if function, found := strings.CutPrefix(name, "github.com/cybermonklabs/legion/packages/envoy/"); found {
			return sourceCallerPrefix + "envoy/" + function
		}
	}
	return ""
}

func requestMethod(request *http.Request) string {
	if request.Method == "" {
		return http.MethodGet
	}
	return request.Method
}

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

func callerPath(stack []uintptr, key *[untaggedDepth]uintptr, shown *[untaggedShown]runtime.Frame) int {
	n := 0
	frames := runtime.CallersFrames(stack)
	for more := len(stack) != 0; more; {
		var frame runtime.Frame
		frame, more = frames.Next()
		if strings.HasSuffix(frame.Function, ".RoundTrip") {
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

func transportFrame(function string) bool {
	return strings.HasPrefix(function, "runtime.") || strings.HasPrefix(function, "net/http.")
}
