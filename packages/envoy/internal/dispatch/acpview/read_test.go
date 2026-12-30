package acpview

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (l *launcher) onRead(then func(read int)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reading = func() {
		l.mu.Lock()
		read := l.reads
		l.mu.Unlock()
		l.onRead(then)
		then(read)
	}
}

func (l *launcher) counted() (reads, dials int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads, l.dials
}

func longTurn(t *testing.T) *launcher {
	t.Helper()
	l := startLauncher(t)
	l.partBytes = 1000
	l.say(programSession, turnStarted("t1"), person("d1", "Before."), turnEnded("t1", "end_turn"),
		turnStarted("t2"), said("m1", "I run it."), asked("make"))
	for i := range 30 {
		l.say(programSession, printed("make", fmt.Sprintf("%d %s\n", i, strings.Repeat("x", 300))))
	}
	l.say(programSession, `{"sessionUpdate":"tool_call_update","toolCallId":"make","status":"completed"}`, said("m2", "Done."), turnEnded("t2", "end_turn"))
	return l
}

func shortSource(t *testing.T, l *launcher) *Source {
	t.Helper()
	source := newSource(t, l, agentstream.NewMemory())
	source.longRead = 2000
	return source
}

func TestALongTurnIsReadFromItsStart(t *testing.T) {
	t.Parallel()
	l := longTurn(t)
	size := 0
	for _, line := range l.lines {
		size += len(line)
	}
	source := shortSource(t, l)
	replay := watch(t, source).replay()
	shown := newScreen(t).apply(replay.Frames)
	text := shown.text()
	for _, words := range []string{"I run it.", "  bash ", "result make ok: 0 xxx", "Done."} {
		if !strings.Contains(text, words) {
			t.Errorf("the page of the long turn does not show %q:\n%.600s", words, text)
		}
	}
	if strings.Contains(text, "not shown") || strings.Contains(text, "Before.") {
		t.Errorf("the page of the long turn shows\n%.600s", text)
	}
	if most := 2 * (2*size/l.partBytes + 1); l.reads > most {
		t.Errorf("one page took %d parts of a log of %d bytes", l.reads, size)
	}
	if replay.Earlier == nil {
		t.Fatal("the page does not say that an earlier turn is there")
	}
	earlier, before := page(t, source, *replay.Earlier)
	newScreen(t).apply(earlier).want("user (message d1)\n  text: Before.")
	if before != "" {
		t.Errorf("before the first turn the page names the place %q", before)
	}
}

func TestAPageDoesNotDependOnWhereItsReadingBegan(t *testing.T) {
	t.Parallel()
	answers := func(partBytes, rows int) (all []string) {
		l := startLauncher(t)
		l.partBytes = partBytes
		l.say(programSession, longConversation(6)...)
		l.say(programSession, turnStarted("many"))
		for i := range 9 {
			l.say(programSession, asked(fmt.Sprint("many", i)))
		}
		l.say(programSession, said("last", "First "), `{"sessionUpdate":"compaction_update","compactionId":"last","status":"in_progress"}`,
			turnEnded("many", "cancelled"), turnStarted("goes on"), said("last", "Now "),
			`{"sessionUpdate":"compaction_update","compactionId":"last","status":"completed","summary":[{"type":"text","text":"Short."}]}`)
		source := newSource(t, l, agentstream.NewMemory())
		source.rows = rows
		viewer := watch(t, source)
		viewer.replay()
		cursor := place{log: "log-1", line: int64(len(l.lines) + 1), to: int64(len(l.lines)), picture: noPicture}.cursor()
		for cursor != "" {
			frames, earlier := page(t, source, cursor)
			all = append(all, fmt.Sprintf("%s\nthen %s", frames, earlier))
			cursor = earlier
		}
		return all
	}
	for _, rows := range []int{1, 7} {
		near, far := answers(1, rows), answers(1<<20, rows)
		if len(near) < 10 {
			t.Errorf("only %d pages of %d rows, so this run compared nothing", len(near), rows)
		}
		for i := range max(len(near), len(far)) {
			if i >= len(near) || i >= len(far) || near[i] != far[i] {
				t.Errorf("page %d of %d rows is, read from the start of its turn,\n%.900s\nand read from far before it\n%.900s", i, rows,
					strings.Join(near[min(i, len(near)):min(i+1, len(near))], ""), strings.Join(far[min(i, len(far)):min(i+1, len(far))], ""))
				break
			}
		}
	}
}

func TestLinesThatComeWhileALongTurnIsRead(t *testing.T) {
	t.Parallel()
	for name, more := range map[string]int{"a few": 3, "more than a view keeps meanwhile": 40} {
		t.Run(name, func(t *testing.T) {
			alone := longTurn(t)
			watch(t, shortSource(t, alone)).replay()
			l := longTurn(t)
			var once sync.Once
			l.onRead(func(int) {
				once.Do(func() {
					l.say(programSession, turnStarted("t3"))
					for i := range more {
						l.say(programSession, said(fmt.Sprint("n", i), fmt.Sprintf("Meanwhile %d. %s", i, strings.Repeat("y", 100))))
					}
				})
			})
			source := shortSource(t, l)
			viewer := watch(t, source)
			shown := newScreen(t).apply(viewer.replay().Frames)
			readsAlone, _ := alone.counted()
			if reads, _ := l.counted(); reads > readsAlone != (more == 40) {
				t.Errorf("with %d lines meanwhile the page took %d reads, and %d with none", more, reads, readsAlone)
			}
			l.say(programSession, said("z", "The last words."))
			viewer.waitFor("the last words", shown, func() bool { return strings.Contains(shown.text(), "The last words.") })
			for i := range more {
				if got := strings.Count(shown.text(), fmt.Sprintf("Meanwhile %d. ", i)); got != 1 {
					t.Errorf("line %d of those that came meanwhile is on the page %d times", i, got)
				}
			}
			if !strings.Contains(shown.text(), "I run it.") {
				t.Errorf("the page lost the turn that it read:\n%.600s", shown.text())
			}
		})
	}
}

func TestTheLauncherDropsLinesWhileALongTurnIsRead(t *testing.T) {
	t.Parallel()
	control := longTurn(t)
	watch(t, shortSource(t, control)).replay()
	reads, _ := control.counted()
	ended := 0
	for at := 1; at <= reads; at++ {
		l := longTurn(t)
		l.onRead(func(read int) {
			if read == at {
				l.drop(9)
			}
		})
		replay := watch(t, shortSource(t, l)).replay()
		text := newScreen(t).apply(replay.Frames).text()
		if !strings.Contains(text, "Done.") {
			t.Errorf("with lines dropped at read %d the page shows\n%.400s", at, text)
		}
		if !strings.Contains(text, "I run it.") {
			ended++
			if replay.Earlier != nil {
				t.Errorf("with lines dropped at read %d the page says that more is there", at)
			}
		}
	}
	if ended == 0 {
		t.Error("no reading met a dropped line, so this run showed nothing")
	}
}

func TestViewersOfOneAgentShareAReading(t *testing.T) {
	t.Parallel()
	const viewers = 5
	l := longTurn(t)
	source := shortSource(t, l)
	source.rows = 1
	first := watch(t, source)
	cursor := *first.replay().Earlier
	first.stop()
	readsOfOne := func() int {
		before, _ := l.counted()
		page(t, source, cursor)
		after, _ := l.counted()
		return after - before
	}()

	readsBefore, dialsBefore := l.counted()
	waiting := make(chan struct{})
	l.onRead(func(int) { <-waiting })
	answers := make(chan string, viewers)
	for range viewers {
		go func() {
			frame, err := source.History(context.Background(), dispatchSession, cursor)
			answers <- fmt.Sprint(string(frame), err)
		}()
	}
	testwait.Eventually(t, "every viewer waits for the one reading", func() bool {
		source.mu.Lock()
		defer source.mu.Unlock()
		return source.reads[dispatchSession] != nil && source.reads[dispatchSession].users == viewers
	})
	close(waiting)
	want := testwait.Receive(t, "the first answer", answers)
	if !strings.Contains(want, `"kind":"history"`) {
		t.Fatalf("the answer is %.300s", want)
	}
	for range viewers - 1 {
		if got := testwait.Receive(t, "the answer of each viewer", answers); got != want {
			t.Errorf("a viewer got %.300s, another %.300s", got, want)
		}
	}
	reads, dials := l.counted()
	if reads-readsBefore != readsOfOne || dials-dialsBefore != 1 {
		t.Errorf("%d viewers of one place cost %d reads and %d connections, one alone %d reads", viewers, reads-readsBefore, dials-dialsBefore, readsOfOne)
	}
	source.mu.Lock()
	defer source.mu.Unlock()
	if len(source.reads) != 0 {
		t.Errorf("%d agents have a reading after the last one ended", len(source.reads))
	}
}

func TestEarlierRowsMayTakeLongerThanTheRequestAllows(t *testing.T) {
	t.Parallel()
	l := longTurn(t)
	source := shortSource(t, l)
	source.rows = 1
	cursor := *watch(t, source).replay().Earlier
	late, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()
	if frame, err := source.History(late, dispatchSession, cursor); err != nil || !strings.Contains(string(frame), "result") {
		t.Errorf("History after the request's limit = %.300s, %v", frame, err)
	}
}

func TestAtMostTwoLongTurnsAreReadAtOnce(t *testing.T) {
	t.Parallel()
	const agents = 4
	launchers := map[string]*launcher{"short": startLauncher(t)}
	launchers["short"].say(programSession, person("d1", "A short conversation."))
	var mu sync.Mutex
	inside, most := 0, 0
	release := make(chan struct{})
	for i := range agents {
		l := longTurn(t)
		l.onRead(func(read int) {
			if read != 8 {
				return
			}
			mu.Lock()
			inside++
			most = max(most, inside)
			mu.Unlock()
			<-release
			mu.Lock()
			inside--
			mu.Unlock()
		})
		launchers[fmt.Sprint("long", i)] = l
	}
	source := New(func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
		return launchers[sessionID].dial(ctx, dispatchSession)
	}, agentstream.NewMemory(), clocktest.Held())
	t.Cleanup(source.Close)
	source.longRead = 2000
	open := func(sessionID string) string {
		stop, err := source.Subscribe(sessionID, func(agentstream.Frame) {})
		if err != nil {
			return err.Error()
		}
		defer stop()
		frame, err := source.Replay(context.Background(), sessionID)
		return fmt.Sprint(string(frame), err)
	}
	answers := make(chan string, agents)
	for i := range agents {
		go func() { answers <- open(fmt.Sprint("long", i)) }()
	}
	testwait.Eventually(t, "two agents are read, and the others have come to the limit", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for i := range agents {
			if reads, _ := launchers[fmt.Sprint("long", i)].counted(); reads < 4 {
				return false
			}
		}
		return inside >= 2
	})
	if answer := open("short"); !strings.Contains(answer, "A short conversation.") {
		t.Errorf("beside the long readings a short conversation gives %.300s", answer)
	}
	close(release)
	for range agents {
		if answer := testwait.Receive(t, "each long turn", answers); !strings.Contains(answer, "I run it.") {
			t.Errorf("a long turn gives %.300s", answer)
		}
	}
	if most != 2 {
		t.Errorf("%d long turns were read at once, want 2", most)
	}
}

func TestAViewKeepsNoMoreThanItsPagesNeed(t *testing.T) {
	t.Parallel()
	kept := func(f *fold) (records, size int) {
		all := f.records()
		for _, r := range all {
			size += r.size()
		}
		return len(all), size
	}
	for name, row := range map[string]struct{ calls, bytes, rows, later int }{
		"many small outputs": {150, 10, 20, 150}, "large outputs": {200, 7000, 2000, 60}, "a page of one row": {60, 10, 1, 120},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFold(logID{name: "log-1", root: programSession, start: logStart}, programSession, 1, true)
			var number int64
			most, mostBytes := 0, 0
			add := func(update string) {
				number++
				l, ok := readLine(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":%s,"_meta":{"dev.theorem.legion/line":%d,"dev.theorem.legion/at":1}}`, programSession, update, number)))
				if !ok {
					t.Fatalf("a line that does not read: %s", update)
				}
				f.add(l)
				f.forget(row.rows)
			}
			count := func() {
				records, size := kept(f)
				most, mostBytes = max(most, records), max(mostBytes, size)
			}
			add(turnStarted("t1"))
			add(asked("open"))
			for i := range row.calls {
				call := fmt.Sprint("c", i)
				add(asked(call))
				add(printed(call, strings.Repeat("x", row.bytes)))
				add(fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed"}`, call))
				count()
			}
			outputs := 0
			for _, c := range f.calls {
				if c.output != "" || c.streamed.units != 0 || c.row != nil {
					outputs++
				}
			}
			if outputs > most+1 {
				t.Errorf("the view kept the output or the row of %d calls for %d records", outputs, most)
			}
			if page := f.page(row.rows, 1<<19); !page.full || page.start {
				t.Error("the newest page is not full")
			}
			add(turnEnded("t1", "cancelled"))
			if !slices.ContainsFunc(f.done, func(c *call) bool { return c.id == "open" && c.failed }) {
				t.Error("the stop did not end the call that began before all that the view keeps")
			}
			ended := func(when string) {
				results := 0
				for _, r := range f.records() {
					if r.call != nil {
						results++
					}
				}
				if len(f.calls) != 0 || len(f.done) != results {
					t.Errorf("%s the view kept %d calls that run and %d that ended, for %d results", when, len(f.calls), len(f.done), results)
				}
			}
			ended("after the end of the turn")
			for i := range row.later {
				turn := fmt.Sprint("later", i)
				add(turnStarted(turn))
				add(asked(turn))
				add(fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed","rawOutput":%q}`, turn, strings.Repeat("x", row.bytes)))
				add(turnEnded(turn, "end_turn"))
				count()
			}
			ended("after the later turns")
			if limit := 2*row.rows + 2*rowsInAReply; most > limit {
				t.Errorf("the view kept %d records, want at most %d", most, limit)
			}
			if limit := 3 << 19; mostBytes > limit {
				t.Errorf("the view kept %d bytes, want at most %d", mostBytes, limit)
			}
		})
	}
}

func TestEveryPageOfACutTurnHasRows(t *testing.T) {
	t.Parallel()
	l := longTurn(t)
	source := shortSource(t, l)
	source.rows = 1
	shown := newScreen(t)
	replay := watch(t, source).replay()
	shown.apply(replay.Frames)
	var places []string
	for cursor := *replay.Earlier; cursor != ""; {
		if slices.Contains(places, cursor) {
			t.Fatalf("the place %q comes twice", cursor)
		}
		places = append(places, cursor)
		frames, earlier := page(t, source, cursor)
		if len(frames) != 1 {
			t.Errorf("a page of one row has %d frames", len(frames))
		}
		shown.apply(frames)
		cursor = earlier
	}
	if got := len(shown.rows) + len(shown.results); got != 4 || len(places) != 3 {
		t.Errorf("%d rows from %d places:\n%.600s", got, len(places), shown.text())
	}
}

func TestAnOpenViewForgetsOldRows(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 1
	hundredMore := func(from int) {
		for i := range 100 {
			l.say(programSession, person(fmt.Sprint("d", from+i), fmt.Sprintf("Message %d.", from+i)))
		}
	}
	hundredMore(0)
	viewer := watch(t, source)
	shown := newScreen(t).apply(viewer.replay().Frames)
	view := source.view(dispatchSession)
	kept := func() int {
		view.mu.Lock()
		defer view.mu.Unlock()
		return len(view.fold.rows)
	}
	if rows := kept(); rows > 2 {
		t.Errorf("after its reading the view keeps %d rows for pages of one", rows)
	}
	hundredMore(100)
	viewer.waitFor("the last message", shown, func() bool { return strings.Contains(shown.text(), "Message 199.") })
	if rows := kept(); rows > 2 {
		t.Errorf("after the new messages the view keeps %d rows for pages of one", rows)
	}
}

func TestARowThatIsStillWrittenStaysInTheView(t *testing.T) {
	t.Parallel()
	f := newFold(logID{name: "log-1", root: programSession, start: logStart}, programSession, 1, true)
	var number int64
	add := func(update string) string {
		number++
		l, ok := readLine(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":%s,"_meta":{"dev.theorem.legion/line":%d,"dev.theorem.legion/at":1}}`, programSession, update, number)))
		if !ok {
			t.Fatalf("a line that does not read: %s", update)
		}
		f.add(l)
		defer f.forget(1)
		return fmt.Sprintf("%s", f.since(number-1))
	}
	add(turnStarted("t1"))
	add(said("m1", "One, "))
	for i := range 20 {
		add(person(fmt.Sprint("d", i), "And this."))
	}
	if frames := add(said("m1", "two.")); !strings.Contains(frames, "One, two.") {
		t.Errorf("a message that goes on after 20 others is sent as %s", frames)
	}
	for i := range rowsInAReply {
		add(person(fmt.Sprint("e", i), "And that."))
	}
	for i := range 9 {
		add(asked(fmt.Sprint("c", i)))
	}
	for i := range 8 {
		add(fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"c%d","status":"completed"}`, i))
	}
	if frames := add(person("d20", "Next.")); !strings.Contains(frames, `"toolCallId":"c0"`) || strings.Contains(frames, `"streaming":true`) {
		t.Errorf("the reply with the calls ends as %s", frames)
	}
}

func TestAPageThatLeavesEndsItsReading(t *testing.T) {
	t.Parallel()
	l := longTurn(t)
	source := shortSource(t, l)
	for range longReads {
		source.long <- struct{}{}
	}
	viewer := watch(t, source)
	answer := make(chan error, 1)
	go func() {
		_, err := source.Replay(context.Background(), dispatchSession)
		answer <- err
	}()
	testwait.Eventually(t, "the opening waits for a place", func() bool { reads, _ := l.counted(); return reads == 4 })
	viewer.stop()
	if err := testwait.Receive(t, "the end of the opening", answer); err == nil {
		t.Error("an opening whose page left succeeded")
	}
	testwait.Eventually(t, "the agent is free for the next reading", func() bool {
		source.mu.Lock()
		defer source.mu.Unlock()
		return len(source.reads) == 0
	})
	<-source.long
	newScreen(t).apply(watch(t, source).replay().Frames)
}

func TestEarlierRowsOfAnAgentThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	held := clocktest.Held()
	source := New(func(context.Context, string) (io.ReadWriteCloser, error) {
		near, far := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, far) }()
		return near, nil
	}, agentstream.NewMemory(), held)
	t.Cleanup(source.Close)
	answer := make(chan error, 1)
	go func() {
		_, err := source.History(context.Background(), dispatchSession, place{log: "log-1", line: 5, picture: noPicture}.cursor())
		answer <- err
	}()
	held.AwaitArmed(t, "the limits of the reading and of its join", 2)
	held.Advance(joinTimeout)
	if err := testwait.Receive(t, "the end of the request", answer); err == nil {
		t.Error("an agent that does not answer gave earlier rows")
	}
}

func TestACommandThatEndsAgainInTheBackground(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	ends := func(output string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"make","status":"completed","rawOutput":%q}`, output)
	}
	l.say(programSession, turnStarted("t1"), asked("make"), ends("It goes on in the background."))
	for i := range rowsInAReply + 10 {
		l.say(programSession, person(fmt.Sprint("d", i), "And this."))
	}
	l.say(programSession, ends("Made."), person("last", "Thanks."), turnEnded("t1", "end_turn"))
	partsOfSizesGiveTheWhole(t, l, partSize{7, 3000})
}

func TestACommandThatEndsAgainInALaterTurn(t *testing.T) {
	t.Parallel()
	ends := func(output string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"make","status":"completed","rawOutput":%q}`, output)
	}
	for name, first := range map[string][]string{
		"after it went to the background": {asked("make"), ends("It goes on in the background."), turnEnded("t1", "end_turn")},
		"after a stop":                    {asked("make"), turnEnded("t1", "cancelled")},
	} {
		for _, between := range []int{0, 10} {
			t.Run(fmt.Sprintf("%s and %d turns", name, between), func(t *testing.T) {
				l := startLauncher(t)
				l.say(programSession, turnStarted("t0"), person("first", "Go."), turnEnded("t0", "end_turn"), turnStarted("t1"))
				l.say(programSession, first...)
				for i := range between {
					turn := fmt.Sprint("b", i)
					l.say(programSession, turnStarted(turn), person("d"+turn, "And this."), turnEnded(turn, "end_turn"))
				}
				l.say(programSession, turnStarted("t2"), ends("Made."), person("last", "Thanks."), turnEnded("t2", "end_turn"))
				partsGiveTheWhole(t, l, 300)
			})
		}
	}
}
