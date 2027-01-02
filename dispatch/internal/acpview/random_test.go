//go:build testhooks

package acpview

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/agentstream"
	"github.com/cybermonklabs/legion/internal/contracts"
)

func anyConversation(seed uint64, turns, steps, output int) []string {
	random := rand.New(rand.NewPCG(seed, 0))
	var lines []string
	words := func(letters int) string {
		return fmt.Sprintf("%d %s. ", len(lines), strings.Repeat("x", random.IntN(letters)))
	}
	add := func(updates ...string) { lines = append(lines, updates...) }
	id := func(kind string) string { return fmt.Sprint(kind, len(lines)) }
	ends := func(call string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":%q}`, call, []string{"completed", "completed", "failed"}[random.IntN(3)])
	}
	compaction := func(name string) string {
		return fmt.Sprintf(`{"sessionUpdate":"compaction_update","compactionId":%q,"status":"completed"`, name)
	}
	for range turns {
		turn := id("t")
		add(turnStarted(turn))
		message, compacted := id("m"), ""
		var open, ended []string
		for range steps {
			switch random.IntN(12) {
			case 0, 1:
				add(person(id("p"), words(6000)))
			case 2:
				message = id("m")
				add(thought(message, words(3000)), said(message, words(3000)))
			case 3, 4:
				add(said(message, words(1000)))
			case 5, 6, 7:
				call := id("c")
				add(asked(call), printed(call, strings.Repeat("y", output)+words(8000-output)), ends(call))
				ended = append(ended, call)
			case 8:
				open = append(open, id("o"))
				add(asked(open[len(open)-1]))
			case 9:
				if len(open) > 0 {
					add(printed(open[0], words(500)), ends(open[0]))
					open = open[1:]
				}
			case 10:
				if len(ended) > 0 {
					call := ended[max(0, len(ended)-1-random.IntN(5))]
					add(printed(call, words(500)), ends(call))
				}
			case 11:
				if compacted == "" {
					compacted = id("k")
					add(compaction(compacted) + `,"summary":[{"type":"text","text":"` + words(3000) + `"}]}`)
				} else {
					add(compaction(compacted) + "}")
				}
			}
		}
		last := id("p")
		add(person(last, words(3000)), turnEnded(turn, []string{"end_turn", "cancelled"}[random.IntN(2)]))
		if random.IntN(2) == 0 && len(open) < 3 {
			add(turnStarted(id("t")), person(id("p"), words(100)), fmt.Sprintf(`{"sessionUpdate":"_message_state","messageId":%q,"state":"dropped"}`, last))
		}
	}
	return lines
}

func TestAnyConversationIsTheSameLiveAfterAReloadAndInParts(t *testing.T) {
	t.Parallel()
	for seed := range uint64(3) {
		t.Run(fmt.Sprint("conversation ", seed), func(t *testing.T) {
			t.Parallel()
			l := startLauncher(t)
			source := newSource(t, l, agentstream.NewMemory())
			source.rows = 3
			viewer := watch(t, source)
			live := newScreen(t).apply(viewer.replay().Frames)
			view, before := source.view(dispatchSession), []string(nil)
			lines := append(anyConversation(seed, 3, 30, 0), person("last", "Good."))
			if seed%2 == 1 {
				turn := 60 + slices.IndexFunc(lines[60:], func(line string) bool { return strings.Contains(line, `"_turn_started"`) })
				before, lines = saved(lines[:turn]), lines[turn:]
			}
			for i, line := range slices.Concat(before, lines) {
				if i < len(before) {
					l.load(line)
				} else {
					l.say(programSession, line)
				}
				if i%40 == 39 {
					viewer.waitFor("the lines so far", live, func() bool {
						view.mu.Lock()
						defer view.mu.Unlock()
						return view.sent == int64(len(l.lines))
					})
				}
			}
			viewer.waitFor("the last message", live, func() bool { return strings.Contains(live.text(), "(message last)") })
			all := newSource(t, l, agentstream.NewMemory())
			all.rows = 10_000
			live.want(newScreen(t).apply(watch(t, all).replay().Frames).text())
			partsOfSizesGiveTheWhole(t, l, partSize{6, 20_000}, partSize{50, 100_000})
		})
	}
}

func TestAReadingKeepsNoMoreThanItsPageNeeds(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.partBytes = 50_000
	lines := anyConversation(1, 2, 250, 6000)
	lines = lines[:len(lines)-1]
	l.say(programSession, lines...)
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 10
	c, err := source.join(t.Context(), dispatchSession, "", func(line) {})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.conn.Close() }()
	kept := func(at place) (records, size, beside int) {
		f, _, err := source.read(t.Context(), c, c.wanted(at), contracts.AgentStreamHistoryBytes)
		if err != nil {
			t.Fatalf("%+v: %v", at, err)
		}
		for _, r := range f.rows {
			size += record{row: r}.size()
		}
		for _, r := range f.events {
			size += r.size
		}
		onPage := map[*call]bool{}
		for _, r := range f.records() {
			onPage[r.call] = true
			if r.row != nil {
				for _, p := range r.row.parts {
					onPage[p.call] = true
				}
			}
		}
		for _, calls := range [][]*call{f.done, slices.Collect(maps.Values(f.calls))} {
			for _, c := range calls {
				size += len(c.output) + c.streamed.text.Len() + len(c.args) + len(c.title)
				if c.ended != 0 && !onPage[c] {
					beside += len(c.output) + c.streamed.text.Len()
				}
			}
		}
		return len(f.rows) + len(f.done), size, beside
	}
	places := []place{{line: 0, offset: 1}, {line: 1, to: c.newest()}, {line: 1, to: c.newest(), offset: 1_000_000}}
	for line := 100; line < len(lines); line += 300 {
		places = append(places, place{line: int64(line), to: c.newest()})
		if end := slices.IndexFunc(lines[line:], func(update string) bool { return strings.Contains(update, "turn_complete") }); end >= 0 {
			places = append(places, place{line: int64(line), to: int64(line + end)}, place{line: int64(line), to: int64(line+end) + 1})
		}
	}
	for _, at := range places {
		at.log, at.picture = l.log, noPicture
		records, size, beside := kept(at)
		if records > 2*source.rows+50 || size > 512<<10+records*(64<<10) || beside > 512<<10 {
			t.Errorf("a reading for the rows before line %d of a turn that ends at %d, with %d results of its last line left, keeps %d records and %d bytes, %d of them of calls beside the page", at.line, at.to, at.offset, records, size, beside)
		}
	}
}
