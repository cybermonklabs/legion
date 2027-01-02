package accesslog

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
)

var probed sync.Map
var probeSeen sync.Map

func probeID() string {
	var b [64]byte
	return string(bytes.Fields(b[:runtime.Stack(b[:], false)])[1])
}

type probeMark struct {
	kind   string
	status int
}

func ProbeAnswer(status int) { probed.Store(probeID(), probeMark{"SENT", status}) }

func ProbeHeld(status int) {
	if status == 429 || status == 503 {
		probed.Store(probeID(), probeMark{"HELD", status})
	}
}

func probeEnter() func() {
	id := probeID()
	before, had := probed.Load(id)
	probed.Delete(id)
	return func() {
		if had {
			probed.Store(id, before)
		} else {
			probed.Delete(id)
		}
	}
}

func ProbeWait(masked bool) {
	held, ok := probed.Load(probeID())
	if !ok {
		return
	}
	mark := held.(probeMark)
	pcs := make([]uintptr, 120)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	var line []string
	served := false
	for {
		f, more := frames.Next()
		name := f.Function[strings.LastIndex(f.Function, "/")+1:]
		if strings.Contains(f.Function, "serveLogged") {
			served = true
			break
		}
		if strings.Contains(f.Function, "sjawhar/envoy/") && !strings.HasPrefix(name, "store.") && !strings.HasPrefix(name, "asof.") && !strings.HasPrefix(name, "accesslog.") && len(line) < 6 {
			line = append(line, fmt.Sprintf("%s:%d", name, f.Line))
		}
		if !more {
			break
		}
	}
	if !served {
		return
	}
	kind := "ERROR"
	if mark.status < 400 {
		kind = "OK"
	}
	out := fmt.Sprintf("PROBE %s %s masked=%t %s", mark.kind, kind, masked, strings.Join(line, " < "))
	if _, seen := probeSeen.LoadOrStore(out, true); !seen {
		if file, err := os.OpenFile("/work/tmp/probe.txt", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666); err == nil {
			fmt.Fprintf(file, "%s\n", out)
			file.Close()
		}
	}
}
