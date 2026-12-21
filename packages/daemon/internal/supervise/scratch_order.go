package supervise

// Scratch only, never merged (INFRA-6469's proof): the send of a prompt holding second waits until
// a prompt holding first was acknowledged, and 2 s more, so its agent sees it after first's.

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	scratchFirst  = "scratch: no prompt holds this"
	scratchSecond = "Phase: retro."
)

var (
	scratchFirstSent = make(chan struct{})
	scratchFirstOnce sync.Once
)

func scratchOrderWait(prompt string) {
	if !strings.Contains(prompt, scratchSecond) {
		return
	}
	fmt.Fprintf(os.Stderr, "scratch-order: %s holding the prompt with %q until one with %q is acknowledged\n", time.Now().UTC().Format(time.RFC3339Nano), scratchSecond, scratchFirst)
	select {
	case <-scratchFirstSent:
		time.Sleep(2 * time.Second)
	case <-time.After(3 * time.Minute):
		fmt.Fprintf(os.Stderr, "scratch-order: no prompt with %q was acknowledged within 3m\n", scratchFirst)
	}
	fmt.Fprintf(os.Stderr, "scratch-order: %s sending the prompt with %q\n", time.Now().UTC().Format(time.RFC3339Nano), scratchSecond)
}

func scratchOrderSent(prompt string, err error) {
	if err == nil && strings.Contains(prompt, scratchFirst) {
		fmt.Fprintf(os.Stderr, "scratch-order: %s the prompt with %q was acknowledged\n", time.Now().UTC().Format(time.RFC3339Nano), scratchFirst)
		scratchFirstOnce.Do(func() { close(scratchFirstSent) })
	}
}
