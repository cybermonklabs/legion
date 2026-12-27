package catchup

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

func sendTrace(event, connection, detail string) {
	fmt.Fprintf(os.Stderr, "\nSENDTRACE %s %d %s %s\n", event, time.Now().UnixMilli(), connection, detail)
}

func sendCallers() string {
	pcs := make([]uintptr, 8)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var names []string
	for {
		frame, more := frames.Next()
		names = append(names, fmt.Sprintf("%s:%d", frame.Function[strings.LastIndex(frame.Function, "/")+1:], frame.Line))
		if !more {
			return "by=" + strings.Join(names, "<")
		}
	}
}
