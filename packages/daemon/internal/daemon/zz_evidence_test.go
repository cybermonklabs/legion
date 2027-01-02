package daemon

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

type evidenceLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (e *evidenceLog) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.b.Write(p)
}

func TestEvidenceOfTheChildBelow(t *testing.T) {
	type step struct {
		name string
		do   func(*historyRig)
	}
	older := step{"older session todo", func(h *historyRig) { h.store(sessionTodo) }}
	closed := step{"close above and notice", func(h *historyRig) { liveParentLeaves["is closed"](h); h.storeStopNotice() }}
	begun := step{"person in_progress", func(h *historyRig) { h.store(begunByPerson) }}
	control := step{"controller todo", func(h *historyRig) { h.store(controlTodo) }}
	park := step{"person park", func(h *historyRig) { h.store(parkRoot) }}
	todo := step{"person todo", func(h *historyRig) { h.store(todoRoot) }}
	for _, bound := range []bool{true, false} {
		for _, implementing := range []bool{true, false} {
			for name, steps := range map[string][]step{"kindA": {older, closed, begun, control}, "existing": {closed, park, todo}} {
				for _, each := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s/bound=%t/implementing=%t/each=%t", name, bound, implementing, each), func(t *testing.T) {
						h := firstSeenUnder(t, liveParent)
						h.board.mu.Lock()
						h.board.issues[xpRoot].taskParent = bound
						h.board.mu.Unlock()
						h.deliver(h.store(todoRoot))
						h.listTwice()
						if implementing {
							h.deliver(h.store(begunByPerson))
							recordtest.Seed(t, h.pool, h.issue(), phase.Implementing)
						}
						out := &evidenceLog{}
						h.w.log = slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug}))
						say := func(what string) {
							out.mu.Lock()
							for _, line := range strings.Split(strings.TrimSpace(out.b.String()), "\n") {
								if line != "" {
									fmt.Fprintf(os.Stdout, "EV %s |    log %s\n", t.Name(), line)
								}
							}
							out.b.Reset()
							out.mu.Unlock()
							fmt.Fprintf(os.Stdout, "EV %s | %s: %+v above %+v\n", t.Name(), what, h.end(), readIssue(t, h.pool, liveParent).Status)
						}
						say("start")
						for _, s := range steps {
							s.do(h)
							if each {
								h.restart()
								say("restart after " + s.name)
							}
						}
						if !each {
							h.restart()
							say("one restart")
						}
						h.listTwice()
						say("END runsAlone=" + fmt.Sprint(h.runsAlone()))
					})
				}
			}
		}
	}
}
