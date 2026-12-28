package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

type noReaderSite struct {
	state string
	pcs   [64]uintptr
}

var noReaderSites, noReaderLines sync.Map

func recordNoReader(ctx context.Context, state string) {
	site := noReaderSite{state: state}
	n := runtime.Callers(3, site.pcs[:])
	if _, seen := noReaderSites.LoadOrStore(site, true); seen {
		return
	}
	const module = "github.com/sjawhar/envoy/"
	frames := runtime.CallersFrames(site.pcs[:n])
	var chain []string
	root, example := "", ""
	for root == "" {
		frame, more := frames.Next()
		name := strings.TrimPrefix(strings.TrimPrefix(frame.Function, module), "internal/dispatch/")
		switch {
		case strings.HasSuffix(frame.File, "_test.go"):
			root, example = "test", name
		case strings.HasPrefix(frame.Function, "net/http."):
			root = "request"
		case strings.HasPrefix(frame.Function, module):
			chain = append(chain, fmt.Sprintf("%s@%s:%d", name, filepath.Base(frame.File), frame.Line))
		}
		if root == "" && !more {
			root = "goroutine"
		}
	}
	line := fmt.Sprintf("NOREADER\t%s\t%s\t%s\t%s", state, root, routeName(ctx), strings.Join(chain, " < "))
	if _, seen := noReaderLines.LoadOrStore(line, true); !seen {
		fmt.Fprintf(os.Stderr, "\n%s\t%s\n", line, example)
	}
}
