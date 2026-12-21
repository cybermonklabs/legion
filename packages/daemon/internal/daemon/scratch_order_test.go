package daemon

// Scratch only, never merged (INFRA-6469's proof): the walk is handed an issue's prompt holding
// scratchSecond only once a prompt holding scratchFirst of that issue was handed to the walk, and
// 2 s later, so the walk sees the second after the first, whichever order the daemon sent them.
// The pane still acknowledges each prompt and begins its turn at arrival, as serve does.

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	scratchFirst  = "scratch: no prompt holds this"
	scratchSecond = "Phase: retro."
)

var (
	scratchOrderMu sync.Mutex
	scratchFirstIn = map[string]chan struct{}{}
)

func scratchFirstOf(issue string) chan struct{} {
	scratchOrderMu.Lock()
	defer scratchOrderMu.Unlock()
	ch, ok := scratchFirstIn[issue]
	if !ok {
		ch = make(chan struct{})
		scratchFirstIn[issue] = ch
	}
	return ch
}

func scratchNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func scratchHoldsBack(c *stepClaimant, sh *shim, f shimwire.Prompt) bool {
	if !strings.Contains(f.Message, scratchSecond) {
		return false
	}
	first := scratchFirstOf(c.issue)
	fmt.Fprintf(os.Stderr, "scratch-order: %s %s acknowledged a prompt with %q; the walk gets it only after one with %q\n", scratchNow(), c.token, scratchSecond, scratchFirst)
	go func() {
		select {
		case <-first:
			time.Sleep(2 * time.Second)
		case <-time.After(3 * time.Minute):
			fmt.Fprintf(os.Stderr, "scratch-order: %s no prompt with %q of %s reached the walk within 3m\n", scratchNow(), scratchFirst, c.issue)
		case <-sh.stopping:
			return
		}
		fmt.Fprintf(os.Stderr, "scratch-order: %s handing the walk %s's prompt with %q\n", scratchNow(), c.token, scratchSecond)
		select {
		case c.prompts <- f:
		case <-sh.stopping:
		}
	}()
	return true
}

func scratchReached(c *stepClaimant, f shimwire.Prompt) {
	if !strings.Contains(f.Message, scratchFirst) {
		return
	}
	ch := scratchFirstOf(c.issue)
	scratchOrderMu.Lock()
	defer scratchOrderMu.Unlock()
	select {
	case <-ch:
	default:
		fmt.Fprintf(os.Stderr, "scratch-order: %s handed the walk %s's prompt with %q\n", scratchNow(), c.token, scratchFirst)
		close(ch)
	}
}
