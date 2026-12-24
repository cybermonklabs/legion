package driver

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

type sessionPanic struct {
	site  string
	stack []byte
}

func (p *sessionPanic) Error() string { return "panic in " + p.site }

func sharedStorePanic(site string) bool {
	return strings.HasPrefix(site, "github.com/jackc/pgx/") ||
		strings.HasPrefix(site, "github.com/jackc/puddle/") ||
		strings.HasPrefix(site, "github.com/sjawhar/legion/daemon/internal/platform/pg.")
}

type sharedPanic struct{ cause any }

func (p sharedPanic) Error() string { return fmt.Sprint(p.cause) }

// Each goroutine that runs session code must catch its own panic. The model
// worker hands its result to the session supervisor; only that supervisor may
// count the failure. Do not persist arbitrary panic values as client text.
func catchSessionPanic(err *error) {
	value := recover()
	if value == nil {
		return
	}
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	site := "session worker"
	for {
		frame, more := frames.Next()
		if frame.Function != "" && !strings.HasPrefix(frame.Function, "runtime.") {
			site = frame.Function
			break
		}
		if !more {
			break
		}
	}
	if _, fatal := value.(sharedPanic); fatal {
		panic(value)
	}
	if sharedStorePanic(site) {
		panic(sharedPanic{cause: value})
	}
	*err = &sessionPanic{site: site, stack: debug.Stack()}
}
