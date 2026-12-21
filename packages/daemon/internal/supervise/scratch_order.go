package supervise

// Scratch only, never merged (INFRA-6469's proof): ScratchMergerAcked(issue) closes once the
// merger's prompt of issue ("Phase: merging.") was acknowledged by its pane, so the daemon's
// outbox can run the retro's start only after it (outbox.supervise in package daemon).

import (
	"fmt"
	"os"
	"regexp"
	"sync"
	"time"
)

var (
	scratchMergingLine = regexp.MustCompile(`Issue: (\S+)\. Phase: merging\.`)
	scratchAckedMu     sync.Mutex
	scratchAcked       = map[string]chan struct{}{}
)

// ScratchMergerAcked is the channel that closes once issue's merger acknowledged its prompt.
func ScratchMergerAcked(issue string) chan struct{} {
	scratchAckedMu.Lock()
	defer scratchAckedMu.Unlock()
	ch, ok := scratchAcked[issue]
	if !ok {
		ch = make(chan struct{})
		scratchAcked[issue] = ch
	}
	return ch
}

func scratchOrderWait(string) {}

func scratchOrderSent(prompt string, err error) {
	m := scratchMergingLine.FindStringSubmatch(prompt)
	if err != nil || m == nil {
		return
	}
	ch := ScratchMergerAcked(m[1])
	scratchAckedMu.Lock()
	defer scratchAckedMu.Unlock()
	select {
	case <-ch:
	default:
		fmt.Fprintf(os.Stderr, "scratch-order: %s the merger of %s acknowledged its prompt\n", time.Now().UTC().Format(time.RFC3339Nano), m[1])
		close(ch)
	}
}
