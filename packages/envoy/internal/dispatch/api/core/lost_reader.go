package core

import (
	"context"
	"log/slog"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

var lostReaderObserver func(ctx context.Context, asked, reason string)

var loggedLostReaders sync.Map

func reportLostReader(ctx context.Context) {
	reason := "the context carries no reader"
	if _, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer); carried {
		reason = "nobody has resolved the reader that the context carries"
	}
	asked := readerAskedBy()
	if lostReaderObserver != nil {
		lostReaderObserver(ctx, asked, reason)
	}
	if _, logged := loggedLostReaders.LoadOrStore(asked, true); !logged {
		slog.ErrorContext(ctx, "dispatch: an answer has no reader, so it is built for one who sees nothing",
			"asked", asked, "reason", reason, "route", RouteName(ctx))
	}
}

func readerAskedBy() string {
	const callers = 4
	var counters [16]uintptr
	frames := runtime.CallersFrames(counters[:runtime.Callers(3, counters[:])])
	var asked []string
	for len(asked) < callers {
		frame, more := frames.Next()
		name := strings.TrimPrefix(path.Base(frame.Function), "api.")
		if name != "." && !slices.Contains([]string{"sight.go", "project_named_people.go"}, filepath.Base(frame.File)) {
			asked = append(asked, name)
		}
		if !more {
			break
		}
	}
	return strings.Join(asked, " < ")
}
