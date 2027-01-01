package daemon

import (
	"bytes"
	"fmt"
	"log/slog"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

type traceLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *traceLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *traceLog) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	text := l.buf.String()
	l.buf.Reset()
	return text
}

func TestTraceSeeds(t *testing.T) {
	for _, field := range strings.Split(os.Getenv("TRACE_SEEDS"), ",") {
		seed, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			edit := []rootEdit{renameOfAFreeRoot, linkUnderALiveTree, renameOfAFreeRoot, linkToATask}[seed%4]
			r := rand.New(rand.NewSource(int64(seed)))
			history := searchHistory(r)
			var out strings.Builder
			follow := func(h *historyRig, side string) func(string) {
				log := &traceLog{}
				h.w.log = slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
					if a.Key == slog.TimeKey {
						return slog.Attr{}
					}
					return a
				}}))
				return func(step string) {
					got := h.issue()
					fmt.Fprintf(&out, "TRACE|%d|%s|%s|%s/%s/%s cur=%d gen=%d by=%q stopseq=%d todo=%d re=%d checks=%v ling=%v slot=%v handed=%v parent=%v anc=%v owed=%d\n", seed, side, step,
						got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, got.Generation, got.StoppedBy, got.StopSeq, got.TodoMoveSeq, got.ReadmittedSeq,
						got.ClosedOnChecksAt != nil, got.Lingers(), h.slotted(), got.HandedOver, intake.ParentKey(got.Parent), got.Ancestry, len(h.owed))
					for line := range strings.Lines(log.take()) {
						fmt.Fprintf(&out, "TRACE|%d|%s|  log|%s", seed, side, line)
					}
				}
			}
			ordered := newHistoryRig(t, edit)
			say := follow(ordered, "order")
			say(edit.name)
			for at, event := range history {
				hint := ordered.searchStore(event, at)
				ordered.deliver(hint)
				ordered.admit()
				say(fmt.Sprintf("%d %s now [admit]", hint.Revision, event.name))
			}
			ordered.searchSettle()
			say("settled " + ordered.searchStart())

			h := newHistoryRig(t, edit)
			say = follow(h, "seed ")
			var late []intake.IssueHint
			flush := func() {
				r.Shuffle(len(late), func(i, j int) { late[i], late[j] = late[j], late[i] })
				h.deliver(late...)
				late = nil
			}
			for at, event := range history {
				hint := h.searchStore(event, at)
				how := "lost"
				switch n := r.Intn(10); {
				case n < 4:
					how = "now"
					h.deliver(hint)
				case n < 7:
					how = "late"
					late = append(late, hint)
				}
				say(fmt.Sprintf("%d %s %s", hint.Revision, event.name, how))
				switch r.Intn(8) {
				case 0:
					h.list(false)
					say("  [list]")
				case 1:
					h.list(false)
					say("  [list]")
					h.admit()
					say("  [admit]")
				case 2:
					h.restart()
					say("  [restart]")
				case 3, 4:
					h.admit()
					say("  [admit]")
				case 5:
					flush()
					say("  [flush]")
				}
			}
			flush()
			say("last flush")
			for range 3 {
				h.list(false)
				say("  settle [list]")
				h.admit()
				h.deliver()
				say("  settle [admit]")
			}
			say("settled " + h.searchStart())
			fmt.Print(out.String())
		})
	}
}
