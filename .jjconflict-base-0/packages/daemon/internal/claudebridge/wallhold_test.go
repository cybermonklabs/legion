package claudebridge

import (
	"regexp"
	"runtime"
	"strings"
)

const heldSamples = 5

var bridgeFrame = regexp.MustCompile(`/internal/claudebridge/[^/\s]+\.go:\d+`)

func allStacks() string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return string(buf[:n])
		}
		buf = make([]byte, 2*len(buf))
	}
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func heldOnTheWallClock(stacks string) (string, bool) {
	var bridge []string
	closing := false
	for _, g := range strings.Split(stacks, "\n\n") {
		if !hasBridgeFrame(g) {
			continue
		}
		bridge = append(bridge, g)
		if strings.Contains(g, ".(*inbox).close(") {
			closing = true
		}
	}
	held := ""
	for _, g := range bridge {
		state := goroutineState(g)
		switch {
		case state == "runnable" || state == "running":
			return "", false
		case held != "":
		case state == "sleep" && strings.Contains(g, "time.Sleep("):
			held = g
		case state == "syscall" && syscallSleep.MatchString(g):
			held = g
		case state == "IO wait" && closing && networkReadOrWrite.MatchString(g):
			held = g
		}
	}
	return held, held != ""
}

var (
	syscallSleep       = regexp.MustCompile(`\b(syscall|unix)\.(Nanosleep|ClockNanosleep|Select|Pselect|Poll|Ppoll|EpollWait|Pause)\(`)
	networkReadOrWrite = regexp.MustCompile(`net\.\(\*(conn|netFD)\)\.(Read|Write)\(`)
)

func hasBridgeFrame(g string) bool {
	for _, frame := range bridgeFrame.FindAllString(g, -1) {
		if !strings.Contains(frame, "_test.go:") {
			return true
		}
	}
	return false
}

func goroutineState(g string) string {
	header := firstLine(strings.TrimLeft(g, "\n"))
	_, state, ok := strings.Cut(header, "[")
	if !ok {
		return ""
	}
	state, _, _ = strings.Cut(state, "]")
	state, _, _ = strings.Cut(state, ",")
	return state
}
