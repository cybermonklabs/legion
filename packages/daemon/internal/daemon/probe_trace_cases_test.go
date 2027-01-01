package daemon

import (
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
)

func traceInto(out *strings.Builder, w *workflowRuntime, name string, end func() string) func(string) {
	log := &traceLog{}
	w.log = slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	return func(step string) {
		for line := range strings.Lines(log.take()) {
			fmt.Fprintf(out, "TRACE|%s|  log|%s", name, line)
		}
		fmt.Fprintf(out, "TRACE|%s|%s|%s\n", name, step, end())
	}
}

func dumpSlots(t *testing.T, out *strings.Builder, name string, pool *store.Pool) {
	rows, err := pool.Query(t.Context(), `select 'slot ' || to_jsonb(s)::text from slots s
		union all select 'reservation ' || to_jsonb(r)::text from admission_slot_reservations r
		union all select 'claim ' || token || ' ' || state || ' gen ' || generation from claims
		union all select 'tree ' || to_jsonb(l)::text from tree_lifecycles l
		union all select 'issue ' || key || ' ' || phase || '/' || status || ' gen ' || generation from issues`)
	if err != nil {
		fmt.Fprintf(out, "TRACE|%s|dump|%v\n", name, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Error(err)
		}
		fmt.Fprintf(out, "TRACE|%s|dump|%s\n", name, line)
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintf(out, "TRACE|%s|dump|%v\n", name, err)
	}
}

func TestTraceCases(t *testing.T) {
	for _, name := range strings.Split(os.Getenv("TRACE_CASES"), "|") {
		fields := strings.Fields(name)
		if len(fields) != 3 {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start, codes, order := genBegins(fields[0]), strings.Split(fields[1], "."), fields[2]
			steps, ok := genRuns(start, codes)
			if !ok {
				t.Fatal("the history cannot happen")
			}
			var out strings.Builder
			g := newGenRig(t, start)
			say := traceInto(&out, g.w, name, func() string { return fmt.Sprintf("%+v", g.end()) })
			kind, which, _ := strings.Cut(order, ":")
			switch kind {
			case "order":
				which = strings.Repeat("d", len(steps))
			case "admits":
				which = strings.Repeat("D", len(steps))
			case "mode":
			default:
				which = ""
			}
			if which == "" || strings.Contains(which, "q") {
				g.read(order, steps)
				say("read " + order)
			} else {
				for i := range steps {
					g.read("mode:"+which[i:i+1], steps[i:i+1])
					say(codes[i] + " " + which[i:i+1])
				}
			}
			for range 3 {
				genFinish(g)
				say("finish")
			}
			dumpSlots(t, &out, name, g.pool)
			fmt.Print(out.String())
		})
	}
}

func TestTraceHistories(t *testing.T) {
	for _, name := range strings.Split(os.Getenv("TRACE_HISTORIES"), "|") {
		fields := strings.Split(name, "#")
		if len(fields) != 3 {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			edits := append([]rootEdit{renameOfAFreeRoot, {name: "a link from a task to no parent", field: "parent", before: liveParent, bound: true, unbinds: true}}, taskEdits...)
			edits = append(edits, linkEdits...)
			at := slices.IndexFunc(rootHistories, func(h rootHistory) bool { return h.name == fields[0] })
			by := slices.IndexFunc(edits, func(e rootEdit) bool { return e.name == fields[1] })
			if at < 0 || by < 0 {
				t.Fatalf("no history or edit in %q", name)
			}
			history := rootHistories[at]
			var out strings.Builder
			h := newHistoryRig(t, edits[by])
			say := traceInto(&out, h.w, name, func() string { return fmt.Sprintf("%+v", h.end()) })
			for i, step := range history.steps[:history.known] {
				h.deliver(h.store(step))
				if !history.waits {
					h.admit()
				}
				say(fmt.Sprintf("known %d %+v", i, step))
			}
			rest := history.steps[history.known:]
			switch fields[2] {
			case "in order", "in order, each todo lost":
				for i, step := range rest {
					hint := h.store(step)
					if fields[2] == "in order" {
						h.deliver(hint)
					} else if step.status != "todo" {
						h.deliver(hint)
						h.admit()
					}
					say(fmt.Sprintf("step %d %+v", i, step))
				}
			default:
				readOrders[fields[2]](h, rest)
				say("read " + fields[2])
			}
			for range 2 {
				h.list(false)
				h.admit()
				h.deliver()
				h.admit()
				say("finish")
			}
			dumpSlots(t, &out, name, h.pool)
			fmt.Print(out.String())
		})
	}
}
