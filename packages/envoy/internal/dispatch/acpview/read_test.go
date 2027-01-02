//go:build testhooks

package acpview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/goroutinetest"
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

func longTurn(t *testing.T, held ...string) *launcher {
	t.Helper()
	l := startLauncher(t)
	l.partBytes = 1000
	l.say(programSession, turnStarted("t1"), person("d1", "Before."), turnEnded("t1", "end_turn"),
		turnStarted("t2"), said("m1", "I run it."), asked("make"))
	l.say(programSession, held...)
	l.state = slices.Clone(l.lines[len(l.lines)-len(held):])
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
	newScreen(t).apply(earlier).want("user (message d1) (user ana@example.com)\n  text: Before.")
	if before != "" {
		t.Errorf("before the first turn the page names the place %q", before)
	}
}

func TestALoadedConversationIsReadFromItsNewestMessages(t *testing.T) {
	t.Parallel()
	wrote := func(l *launcher) {
		l.say(programSession, turnStarted("t1"), person("now", "Go on."), said("now", "I go on."), turnEnded("t1", "end_turn"))
	}
	for name, tc := range map[string]struct {
		live  func(l *launcher)
		times bool
	}{
		"and nobody wrote since":                       {func(*launcher) {}, false},
		"and a turn ran since":                         {wrote, false},
		"and a turn runs":                              {func(l *launcher) { l.say(programSession, turnStarted("t1"), said("now", "I go on.")) }, false},
		"each line has its time":                       {func(*launcher) {}, true},
		"each line has its time, and a turn ran since": {wrote, true},
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.partBytes = 1500
			load := l.load
			if tc.times {
				load = l.loadTimed
			}
			for i := range 50 {
				message, call := fmt.Sprint("m", i), fmt.Sprint("c", i)
				load(text("user_message_chunk", fmt.Sprint("u", i), fmt.Sprintf("Question %d, ", i)), text("user_message_chunk", fmt.Sprint("u", i), "please."),
					said(message, "I look."), asked(call), fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed","rawOutput":"ok"}`, call),
					said(message+"b", fmt.Sprintf("Answer %d.", i)))
			}
			tc.live(l)
			source := newSource(t, l, agentstream.NewMemory())
			source.rows = 8
			replay := watch(t, source).replay()
			opening, _ := l.counted()
			if text := newScreen(t).apply(replay.Frames).text(); !strings.Contains(text, "Answer 49.") || strings.Contains(text, "Answer 40.") {
				t.Errorf("the page shows\n%s", text)
			}
			if replay.Earlier == nil {
				t.Fatal("the page does not say that earlier messages are there")
			}
			if _, before := page(t, source, *replay.Earlier); before == "" {
				t.Error("the first page of earlier rows is the last one")
			}
			all, _ := l.counted()
			if opening > 6 || all-opening > 6 {
				t.Errorf("the page took %d parts of 80, and the rows before it %d", opening, all-opening)
			}
			source.rows = 7
			partsOfSizesGiveTheWhole(t, l, partSize{7, 900}, partSize{40, 3000})
		})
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
			source := shortSource(t, l)
			var once sync.Once
			l.onRead(func(read int) {
				source.mu.Lock()
				if reads := source.reads[dispatchSession]; reads == nil || len(reads.slot) == 0 {
					t.Errorf("read %d is not part of the one reading of its agent", read)
				}
				source.mu.Unlock()
				once.Do(func() {
					l.say(programSession, turnStarted("t3"))
					for i := range more {
						l.say(programSession, said(fmt.Sprint("n", i), fmt.Sprintf("Meanwhile %d. %s", i, strings.Repeat("y", 100))))
					}
				})
			})
			viewer := watch(t, source)
			shown := newScreen(t).apply(viewer.replay().Frames)
			readsAlone, _ := alone.counted()
			if reads, _ := l.counted(); reads > readsAlone != (more == 40) {
				t.Errorf("with %d lines meanwhile the page took %d reads, and %d with none", more, reads, readsAlone)
			}
			if !strings.Contains(shown.text(), "assistant (streaming)") {
				t.Errorf("the reply that is being written looks finished:\n%.600s", shown.text())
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
	held := []string{
		`{"sessionUpdate":"plan","entries":[{"content":"Make it","priority":"high","status":"in_progress"}]}`,
		`{"sessionUpdate":"subagent_update","sessionId":"counter","title":"Counter","state":{"state":"running"}}`,
		`{"sessionUpdate":"usage_update","used":50000,"size":200000}`,
	}
	control := longTurn(t, held...)
	watch(t, shortSource(t, control)).replay()
	reads, _ := control.counted()
	ended := 0
	for at := 1; at <= reads; at++ {
		l := longTurn(t, held...)
		l.onRead(func(read int) {
			if read == at {
				l.drop(9)
			}
		})
		replay := watch(t, shortSource(t, l)).replay()
		page := newScreen(t).apply(replay.Frames)
		text := page.text()
		if state, _ := json.Marshal(page.state); !strings.Contains(string(state), "Make it") || !strings.Contains(string(state), "Counter") || !strings.Contains(string(state), "50000") {
			t.Errorf("with lines dropped at read %d the page lost what the answer to the join says: %s", at, state)
		}
		if !strings.Contains(text, "Done.") {
			t.Errorf("with lines dropped at read %d the page shows\n%.400s", at, text)
		}
		if !strings.Contains(text, "I run it.") {
			ended++
			if replay.Earlier != nil || replay.fromTheStart {
				t.Errorf("with lines dropped at read %d the page says that more is there, or that this is all: %v", at, replay.fromTheStart)
			}
		}
	}
	if ended == 0 {
		t.Error("no reading met a dropped line, so this run showed nothing")
	}
}

func TestViewersOfOneAgentShareAReading(t *testing.T) {
	t.Parallel()
	l := longTurn(t)
	l.say(programSession, `{"sessionUpdate":"subagent_update","sessionId":"kid","title":"Kid","state":{"state":"running"}}`)
	l.say("kid", said("k1", "I count."))
	source := shortSource(t, l)
	source.rows = 1
	first := watch(t, source)
	earlier := *first.replay().Earlier
	first.stop()
	viewersShareAReading(t, l, source, earlier)
	viewersShareAReading(t, l, source, place{log: l.log, session: "kid", picture: noPicture}.cursor())
}

func viewersShareAReading(t *testing.T, l *launcher, source *Source, cursor string) {
	t.Helper()
	const viewers = 5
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
	l.onRead(func(int) {})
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
	held := source.clock.(*clocktest.Fake)
	before, _ := l.counted()
	l.onRead(func(int) { held.Advance(readTimeout * 2 / 3) })
	frame, err := source.History(late, dispatchSession, cursor)
	if reads, _ := l.counted(); err != nil || !strings.Contains(string(frame), "result") || reads-before < 3 {
		t.Errorf("History after the request's limit, with %d slow answers = %.300s, %v", reads-before, frame, err)
	}

	silent, asked := make(chan struct{}), make(chan struct{}, 1)
	defer close(silent)
	l.onRead(func(int) { asked <- struct{}{}; <-silent })
	ended := make(chan error, 1)
	go func() {
		_, err := source.History(late, dispatchSession, cursor)
		ended <- err
	}()
	testwait.Receive(t, "a request that gets no answer", asked)
	held.Advance(readTimeout)
	if err := testwait.Receive(t, "the end of the reading", ended); err == nil {
		t.Error("an agent that stopped to answer gave earlier rows")
	}
}

func TestViewersWhoComeDuringAJoinShareIt(t *testing.T) {
	t.Parallel()
	const stay = 5
	l := startLauncher(t)
	l.say(programSession, claudeTurn...)
	var held chan struct{}
	var refusal error
	var dials atomic.Int32
	source := New(func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
		dials.Add(1)
		select {
		case <-held:
			if refusal != nil {
				return nil, refusal
			}
			return l.dial(ctx, sessionID)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, agentstream.NewMemory(), clocktest.Held())
	t.Cleanup(source.Close)
	watch(t, source)

	type answer struct {
		frame string
		err   error
	}
	waits := make(chan struct{}, 1+stay)
	open := func(ctx context.Context) <-chan answer {
		answers := make(chan answer, 1)
		go func() {
			frame, err := source.Replay(testwait.WaitedOn(ctx, func() { waits <- struct{}{} }), dispatchSession)
			answers <- answer{string(frame), err}
		}()
		testwait.Receive(t, "a viewer to wait for the join", waits)
		return answers
	}
	join := func(leftWith error) (stayed []answer) {
		t.Helper()
		held = make(chan struct{})
		dials.Store(0)
		leaving, leave := context.WithCancel(t.Context())
		defer leave()
		left := open(leaving)
		var staying []<-chan answer
		for range stay {
			staying = append(staying, open(t.Context()))
		}
		leave()
		if got := testwait.Receive(t, "the end of the viewer that left", left); !errors.Is(got.err, leftWith) {
			t.Errorf("the viewer that left got %.300s, %v, want %v", got.frame, got.err, leftWith)
		}
		close(held)
		for _, answers := range staying {
			stayed = append(stayed, testwait.Receive(t, "the answer of a viewer that stayed", answers))
		}
		if n := dials.Load(); n != 1 {
			t.Errorf("%d viewers at once cost %d connections, want 1", 1+stay, n)
		}
		return stayed
	}

	refusal = errors.New("the agent's machine refused the connection")
	for _, got := range join(agentstream.ErrConnecting) {
		if !errors.Is(got.err, refusal) {
			t.Errorf("a viewer that stayed for a join that failed got %.300s, %v, want the join's error", got.frame, got.err)
		}
	}
	failed := refusal
	refusal = nil
	for _, got := range join(failed) {
		if got.err != nil || !strings.Contains(got.frame, "Two files.") {
			t.Errorf("a viewer that came after the failed join got %.300s, %v, want the conversation", got.frame, got.err)
		}
	}
	if err := source.view(dispatchSession).join(t.Context()); err != nil {
		t.Errorf("a join beside a standing connection: %v", err)
	}
	if n := dials.Load(); n != 1 {
		t.Errorf("a join beside a standing connection cost %d connections more, want none", n-1)
	}
}

func TestTheLastPageThatLeavesEndsTheJoin(t *testing.T) {
	t.Parallel()
	dialed, ended := make(chan struct{}), make(chan struct{})
	source := New(func(ctx context.Context, _ string) (io.ReadWriteCloser, error) {
		close(dialed)
		<-ctx.Done()
		close(ended)
		return nil, ctx.Err()
	}, agentstream.NewMemory(), clocktest.Held())
	t.Cleanup(source.Close)
	viewer := watch(t, source)
	go func() { _, _ = source.Replay(context.Background(), dispatchSession) }()
	testwait.Receive(t, "the dial", dialed)
	viewer.stop()
	testwait.Receive(t, "the end of the dial after the page left", ended)
}

func TestAgentsThatDoNotAnswerHoldUpNoOther(t *testing.T) {
	t.Parallel()
	const silent = 4
	launchers := map[string]*launcher{"answers": longTurn(t)}
	release := make(chan struct{})
	for i := range silent {
		l := longTurn(t)
		l.onRead(func(read int) {
			if read == 8 {
				<-release
			}
		})
		launchers[fmt.Sprint("silent", i)] = l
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
	answers := make(chan string, silent)
	for i := range silent {
		go func() { answers <- open(fmt.Sprint("silent", i)) }()
	}
	testwait.Eventually(t, "each silent agent is asked for a part of its long turn", func() bool {
		for i := range silent {
			if reads, _ := launchers[fmt.Sprint("silent", i)].counted(); reads < 8 {
				return false
			}
		}
		return true
	})
	if answer := open("answers"); !strings.Contains(answer, "I run it.") {
		t.Errorf("beside the silent agents a long turn gives %.300s", answer)
	}
	close(release)
	for range silent {
		if answer := testwait.Receive(t, "each long turn", answers); !strings.Contains(answer, "I run it.") {
			t.Errorf("a long turn gives %.300s", answer)
		}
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
	for name, row := range map[string]struct {
		letter                      string
		calls, letters, rows, later int
	}{
		"many small outputs": {"x", 150, 10, 20, 150}, "large outputs": {"x", 400, 7000, 2000, 60}, "a page of one row": {"x", 60, 10, 1, 120},
		"letters of three bytes": {"界", 100, 7000, 1, 60},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFold(logID{name: "log-1", root: programSession, start: logStart}, programSession, 1, true)
			var number int64
			most, mostBytes := 0, 0
			add := func(update string) {
				number++
				l, ok := readLine(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":%s,"_meta":{"dev.theorem.legion/line":%d,"dev.theorem.legion/at":%d}}`, programSession, update, number, logStart)))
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
				add(said("m"+call, strings.Repeat(row.letter, row.letters)))
				add(asked(call))
				add(printed(call, strings.Repeat(row.letter, row.letters)))
				add(fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed"}`, call))
				count()
			}
			withRow, text, forgotten := 0, 0, 0
			for _, c := range f.calls {
				said := len(c.output) + len(c.args) + c.streamed.text.Len()
				text += said
				if c.row != nil {
					withRow++
				} else {
					forgotten += said
				}
			}
			if withRow > most+1 || text > 2<<20 || forgotten > 512<<10 {
				t.Errorf("the view kept the rows of %d calls for %d records, and %d bytes of what the calls said, %d of them of forgotten ones", withRow, most, text, forgotten)
			}
			if messages := len(f.replies); messages > 50 {
				t.Errorf("the view kept %d messages that could go on", messages)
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
				add(fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed","rawOutput":%q}`, turn, strings.Repeat(row.letter, row.letters)))
				add(turnEnded(turn, "end_turn"))
				count()
			}
			ended("after the later turns")
			if limit := 2*row.rows + 100; most > limit {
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

func TestCallsThatPrintAgainAfterTheViewForgotThemStayWithinTheirLimit(t *testing.T) {
	t.Parallel()
	f := newFold(logID{name: "log-1", root: programSession, start: logStart}, programSession, 1, true)
	number := 0
	add := func(update string) {
		number++
		l, ok := readLine(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":%s,"_meta":{"dev.theorem.legion/line":%d,"dev.theorem.legion/at":%d}}`, programSession, update, number, logStart)))
		if !ok {
			t.Fatalf("a line that does not read: %s", update)
		}
		f.add(l)
		f.forget(5)
	}
	add(turnStarted("t1"))
	for i := range 200 {
		add(asked(fmt.Sprint("c", i)))
		add(fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"c%d","status":"completed"}`, i))
	}
	for i := range 60 {
		add(person(fmt.Sprint("d", i), "And this."))
	}
	for i := range 200 {
		add(printed(fmt.Sprint("c", i), strings.Repeat("x", 7000)))
	}
	kept := 0
	for _, c := range f.calls {
		kept += len(c.output) + c.streamed.text.Len()
	}
	if len(f.calls) != 200 || kept == 0 || kept > 512<<10 {
		t.Errorf("the view keeps %d bytes of %d calls that no page shows", kept, len(f.calls))
	}
}

func TestForgottenCallsThatPrintAgainBringNoOthersBack(t *testing.T) {
	t.Parallel()
	f := newFold(logID{name: "log-1", root: programSession, start: logStart}, programSession, 1, true)
	number := 0
	add := func(update string) {
		number++
		l, ok := readLine(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":%s,"_meta":{"dev.theorem.legion/line":%d,"dev.theorem.legion/at":%d}}`, programSession, update, number, logStart)))
		if !ok {
			t.Fatalf("a line that does not read: %s", update)
		}
		f.add(l)
	}
	ends := func(call int, output string) {
		add(fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"c%d","status":"completed","rawOutput":%q}`, call, output))
	}
	add(turnStarted("t1"))
	for i := range 800 {
		add(asked(fmt.Sprint("c", i)))
		ends(i, strings.Repeat("x", 7900))
		f.forget(200)
	}
	for i := 650; i < 800; i++ {
		ends(i, "x")
	}
	for i := range 400 {
		ends(i, "y")
	}
	f.forget(200)
	add(turnEnded("t1", "end_turn"))
	f.forget(200)
	f.forget(200)
	hidden := 0
	for _, c := range f.done {
		if c.shown == 0 {
			hidden++
		}
	}
	if hidden != 0 || len(f.done) == 0 || len(f.done) > 400 {
		t.Errorf("after the turn the view keeps %d calls, %d of them hidden, want at most 400 and none hidden", len(f.done), hidden)
	}
}

func TestCallsBeforeOnesThatGotShorterAreNotMissing(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.partBytes = 50_000
	ends := func(call int, output string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"c%d","status":"completed","rawOutput":%q}`, call, output)
	}
	l.load(person("d0", "Before."), person("d1", "Run them."))
	for i := range 60 {
		l.load(asked(fmt.Sprint("c", i)), ends(i, strings.Repeat("界", 7900)))
	}
	for i := 15; i < 60; i++ {
		l.load(ends(i, "short"))
	}
	source := newSource(t, l, agentstream.NewMemory())
	replay := watch(t, source).replay()
	open := newScreen(t).apply(replay.Frames)
	for cursor := *replay.Earlier; cursor != ""; {
		var frames []json.RawMessage
		frames, cursor = page(t, source, cursor)
		open.apply(frames)
	}
	if len(open.results) != 60 || !strings.Contains(open.text(), "Before.") {
		t.Errorf("the page shows %d of 60 calls:\n%.300s", len(open.results), open.text())
	}
}

func TestARowThatIsStillWrittenStaysInTheView(t *testing.T) {
	t.Parallel()
	f := newFold(logID{name: "log-1", root: programSession, start: logStart}, programSession, 1, true)
	var number int64
	add := func(update string) string {
		number++
		l, ok := readLine(json.RawMessage(fmt.Sprintf(`{"sessionId":%q,"update":%s,"_meta":{"dev.theorem.legion/line":%d,"dev.theorem.legion/at":%d}}`, programSession, update, number, logStart)))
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
	for i := range 50 {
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
	release := make(chan struct{})
	l.onRead(func(read int) {
		if read == 4 {
			<-release
		}
	})
	viewer := watch(t, source)
	answer := make(chan error, 1)
	go func() {
		_, err := source.Replay(context.Background(), dispatchSession)
		answer <- err
	}()
	testwait.Eventually(t, "the opening waits for the agent", func() bool { reads, _ := l.counted(); return reads == 4 })
	viewer.stop()
	if err := testwait.Receive(t, "the end of the opening", answer); err == nil {
		t.Error("an opening whose page left succeeded")
	}
	testwait.Eventually(t, "the agent is free for the next reading", func() bool {
		source.mu.Lock()
		defer source.mu.Unlock()
		return len(source.reads) == 0
	})
	close(release)
	newScreen(t).apply(watch(t, source).replay().Frames)
}

func TestEarlierRowsOfAnAgentThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	still := clocktest.New(time.Now())
	source := New(func(context.Context, string) (io.ReadWriteCloser, error) {
		near, far := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, far) }()
		return near, nil
	}, agentstream.NewMemory(), still)
	t.Cleanup(source.Close)
	answer := make(chan error, 1)
	go func() {
		_, err := source.History(context.Background(), dispatchSession, place{log: "log-1", line: 5, picture: noPicture}.cursor())
		answer <- err
	}()
	still.AwaitArmedAt(t, "the limit of the join", still.Now().Add(joinTimeout))
	still.Advance(joinTimeout)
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
	for i := range 60 {
		l.say(programSession, person(fmt.Sprint("d", i), "And this."))
	}
	l.say(programSession, ends("Made."), person("last", "Thanks."), turnEnded("t1", "end_turn"))
	partsOfSizesGiveTheWhole(t, l, partSize{7, 3000})
}

func TestACommandThatPrintsAndEndsAgainWhileThePageIsOpen(t *testing.T) {
	t.Parallel()
	ends := `{"sessionUpdate":"tool_call_update","toolCallId":"make","status":"completed"}`
	for name, row := range map[string]struct {
		first, more string
		others      int
		want        string
	}{
		"it printed":              {printed("make", "One. "), printed("make", "Two."), 0, "One. Two."},
		"it answered":             {printedAsAnswer("make", "One."), printedAsAnswer("make", "Two."), 0, "Two."},
		"it says no more":         {printed("make", "One."), said("m", "Nothing."), 0, "One."},
		"others printed too much": {printed("make", "One. "), printed("make", "Two."), 100, "… (the start of this output is not shown)\nTwo."},
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.say(programSession, turnStarted("t1"), asked("make"), row.first, ends)
			source := newSource(t, l, agentstream.NewMemory())
			source.rows = 2
			viewer := watch(t, source)
			shown := newScreen(t).apply(viewer.replay().Frames)
			for i := range row.others {
				call := fmt.Sprint("other", i)
				l.say(programSession, asked(call), printed(call, strings.Repeat("x", 7000)), strings.Replace(ends, "make", call, 1))
			}
			for i := range 60 {
				l.say(programSession, person(fmt.Sprint("d", i), "And this."))
			}
			viewer.waitFor("the rows after the first end", shown, func() bool { return strings.Contains(shown.text(), "(message d59)") })
			l.say(programSession, row.more, person("between", "Is it done?"))
			viewer.waitFor("what it says after its first end", shown, func() bool { return strings.Contains(shown.text(), "(message between)") })
			l.say(programSession, ends, person("last", "Thanks."))
			viewer.waitFor("the second end", shown, func() bool { return strings.Contains(shown.text(), "(message last)") })
			if got := shown.results["make"].Result.Output; got != row.want {
				t.Errorf("after its second end the page shows %q, want %q", got, row.want)
			}
		})
	}
}

func TestAnOutputWhoseStartWasNotReadSaysSo(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), asked("make"), printed("make", "One. "), turnEnded("t1", "end_turn"),
		turnStarted("t2"), person("d2", "Go on."), printed("make", "Two."), `{"sessionUpdate":"tool_call_update","toolCallId":"make","status":"completed"}`)
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 1
	shown := newScreen(t).apply(watch(t, source).replay().Frames)
	if got, want := shown.results["make"].Result.Output, "… (the start of this output is not shown)\nTwo."; got != want {
		t.Errorf("the page shows %q, want %q", got, want)
	}
}

func printedAsAnswer(call, output string) string {
	return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"in_progress","rawOutput":%q}`, call, output)
}

func TestAMessageNamesItsSubagentAfterAReload(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.partBytes = 300
	l.say(programSession, turnStarted("t1"), `{"sessionUpdate":"subagent_update","sessionId":"kid","title":"Count","state":{"state":"running"}}`, turnEnded("t1", "end_turn"), turnStarted("t2"))
	for i := range 6 {
		l.say(programSession, person(fmt.Sprint("p", i), strings.Repeat("x", 100)))
	}
	l.say(programSession, `{"sessionUpdate":"subagent_update","sessionId":"kid","state":{"state":"running"}}`,
		`{"sessionUpdate":"session_message","messageId":"s1","senderSessionId":"kid","recipientSessionId":"`+programSession+`","content":[{"type":"text","text":"Two."}]}`)
	l.mu.Lock()
	l.state = []json.RawMessage{json.RawMessage(`{"sessionId":"` + programSession + `","update":{"sessionUpdate":"subagent_update","sessionId":"kid","title":"Count","state":{"state":"running"}},"_meta":{"dev.theorem.legion/line":11}}`)}
	l.mu.Unlock()
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 3
	shown := newScreen(t).apply(watch(t, source).replay().Frames)
	if text := shown.text(); !strings.Contains(text, "Message from Count:\n  text: Two.") {
		t.Errorf("the message does not name the subagent:\n%s", text)
	}
}

func TestAReadingKeepsNoOutputFromAfterItsCut(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), person("d1", "Read them all."))
	for i := range 100 {
		l.say(programSession, asked(fmt.Sprint("c", i)))
	}
	for i := range 100 {
		l.say(programSession, printed(fmt.Sprint("c", i), strings.Repeat("y", 8000)), fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"c%d","status":"completed"}`, i))
	}
	source := newSource(t, l, agentstream.NewMemory())
	c, err := source.join(t.Context(), dispatchSession, "", func(line) {})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.conn.Close() }()
	f, read, err := source.read(t.Context(), c, c.wanted(place{log: l.log, picture: noPicture, line: 103, to: c.newest()}), 512<<10)
	if err != nil {
		t.Fatal(err)
	}
	kept := 0
	for _, call := range slices.AppendSeq(slices.Clone(f.done), maps.Values(f.calls)) {
		kept += len(call.output) + call.streamed.text.Len()
	}
	if kept != 0 {
		t.Errorf("the reading keeps %d bytes that this page never shows", kept)
	}
	calls := 0
	for _, r := range f.rows {
		for _, p := range r.parts {
			if p.call != nil && p.call.args != "" {
				calls++
			}
		}
	}
	if calls != 100 || len(read.frames) != 2 {
		t.Errorf("%d calls with what they run in %d frames, want 100 in 2", calls, len(read.frames))
	}
}

func TestWhatIsNoRowStaysSmall(t *testing.T) {
	t.Parallel()
	const many = 200
	l := startLauncher(t)
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 2
	viewer := watch(t, source)
	shown := newScreen(t).apply(viewer.replay().Frames)
	child := func(id, title, state string) string {
		return fmt.Sprintf(`{"sessionUpdate":"subagent_update","sessionId":%q,"title":%q,"description":%q,"state":%s}`, id, title, title, state)
	}
	done := `{"state":"idle","stopReason":"end_turn"}`
	l.say(programSession, turnStarted("t1"))
	for i := range many {
		l.say(programSession, child(fmt.Sprint("kid", i), fmt.Sprintf("Kid %d %s", i, strings.Repeat("y", 2000)), done),
			fmt.Sprintf(`{"sessionUpdate":"session_message","messageId":"to%d","senderSessionId":%q,"recipientSessionId":"kid%d","content":[{"type":"text","text":%q}]}`, i, programSession, i, strings.Repeat("w", 2000)),
			fmt.Sprintf(`{"sessionUpdate":"_message_state","messageId":"r%d","state":"refused","reason":"plan_mode","prompt":[{"type":"text","text":%q}]}`, i, strings.Repeat("z", 2000)))
		if i%100 == 99 {
			viewer.waitFor("the refusals", shown, func() bool {
				return strings.Contains(shown.text(), fmt.Sprintf("(message r%d)", i)) || shown.rows[fmt.Sprintf("e:r%d", i)].Seq != 0
			})
		}
	}
	view := source.view(dispatchSession)
	view.mu.Lock()
	kept, events := 0, len(view.fold.events)
	for _, kid := range view.fold.kids {
		kept += len(kid.title) + len(kid.agent) + len(kid.activity)
	}
	for _, r := range view.fold.events {
		kept += r.size
	}
	view.mu.Unlock()
	if kept > 1<<18 || events != many {
		t.Errorf("the view keeps %d bytes of %d subagents and %d events, want %d events", kept, many, events, many)
	}
	l.say(programSession, `{"sessionUpdate":"session_message","messageId":"s1","senderSessionId":"kid0","recipientSessionId":"`+programSession+`","content":[{"type":"text","text":"I am back."}]}`,
		child("kid0", "", `{"state":"running"}`), person("last", "Good."))
	viewer.waitFor("the message of the first subagent", shown, func() bool { return strings.Contains(shown.text(), "(message last)") })
	if !strings.Contains(shown.text(), "Message from Kid 0 y") {
		t.Errorf("a message of the first of many subagents does not name it:\n%.300s", shown.text())
	}
	if list := string(encode(shown.state["subagents"])); !strings.Contains(list, `"title":"Kid 0 y`) || !strings.Contains(list, `"omitted":136`) {
		t.Errorf("the first subagent runs again and is not in the list, or the list is wrong: %.300s", list)
	}
}

func TestNoResultIsLostWhenTheLauncherDropsTheCallBesideIt(t *testing.T) {
	t.Parallel()
	for _, calls := range [][]string{{"z", "a", "b"}, {"a", "b", "z"}} {
		l := startLauncher(t)
		l.say(programSession, turnStarted("t1"), asked(calls[0]), asked(calls[1]), asked(calls[2]), person("d1", "Stop."), turnEnded("t1", "cancelled"))
		source := newSource(t, l, agentstream.NewMemory())
		source.rows = 1
		replay := watch(t, source).replay()
		open := newScreen(t).apply(replay.Frames)
		l.drop(2)
		for cursor := *replay.Earlier; cursor != ""; {
			var frames []json.RawMessage
			frames, cursor = page(t, source, cursor)
			open.apply(frames)
		}
		for _, call := range append(calls[1:], "z") {
			if _, shown := open.results[call]; !shown {
				t.Errorf("with the call %s dropped after the first page, the page lacks the result of %s:\n%s", calls[0], call, open.text())
			}
		}
	}
}

func TestAPlaceThatAPersonWroteIsReadLikeAnother(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	for i := range 300 {
		l.say(programSession, person(fmt.Sprint("d", i), fmt.Sprintf("Message %d.", i)))
	}
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 2
	c, err := source.join(t.Context(), dispatchSession, "", func(line) {})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.conn.Close() }()
	f, _, err := source.read(t.Context(), c, span{session: programSession, to: 300, before: 301, rest: 1_000_000}, 1<<19)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.rows) > 5 {
		t.Errorf("a place that says that 1,000,000 rows are left made the reading keep %d rows", len(f.rows))
	}
	newest, _ := page(t, source, place{log: l.log, picture: noPicture}.cursor())
	forged, _ := page(t, source, place{log: l.log, picture: noPicture, offset: 1}.cursor())
	if len(newest) != 2 || len(forged) != 2 {
		t.Errorf("the newest page has %d rows, and %d when its place says that one is left, want 2 and 2", len(newest), len(forged))
	}
	reads, _ := l.counted()
	_, err = source.History(t.Context(), dispatchSession, place{log: l.log, line: 301, to: 1 << 40, picture: noPicture}.cursor())
	if after, _ := l.counted(); err == nil || after != reads+1 {
		t.Errorf("a place after the newest line gave the error %v after %d reads, want one and one", err, after-reads)
	}
}

func TestOfTheForgottenCallsThoseThatSpokeLastKeepTheirWords(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	ends := func(call string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed"}`, call)
	}
	l.say(programSession, turnStarted("t1"), asked("early"), printed("early", "one "), ends("early"))
	for i := range 90 {
		call := fmt.Sprint("c", i)
		l.say(programSession, asked(call), printed(call, strings.Repeat("x", 7000)), ends(call))
	}
	l.say(programSession, printed("early", "two "), ends("early"))
	for i := range 40 {
		l.say(programSession, person(fmt.Sprint("d", i), "And?"))
	}
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 5
	viewer := watch(t, source)
	page := newScreen(t).apply(viewer.replay().Frames)
	l.say(programSession, printed("early", "three"), ends("early"))
	viewer.waitFor("the last end", page, func() bool { return page.results["early"].Result.ID != "" })
	if output := page.results["early"].Result.Output; output != "one two three" {
		t.Errorf("the page shows %q of the call that spoke last", output)
	}
}

func TestAnEventThatComesAgainAfterTheViewForgotItMakesNoSecondRow(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	compaction := func(more string) string {
		return `{"sessionUpdate":"compaction_update","compactionId":"c1","status":"completed"` + more + `}`
	}
	l.say(programSession, turnStarted("t1"), compaction(`,"summary":[{"type":"text","text":"They spoke of birds."}]`))
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 2
	viewer := watch(t, source)
	page := newScreen(t).apply(viewer.replay().Frames)
	for i := range 20 {
		l.say(programSession, person(fmt.Sprint("d", i), "And?"))
	}
	viewer.waitFor("the messages after it", page, func() bool { return strings.Contains(page.text(), "(message d19)") })
	l.say(programSession, compaction(""), person("last", "Good."))
	viewer.waitFor("the message after the second one", page, func() bool { return strings.Contains(page.text(), "(message last)") })
	if text := page.text(); strings.Count(text, "Compaction:") != 1 || !strings.Contains(text, "They spoke of birds.") {
		t.Errorf("one compaction that was said twice shows as:\n%s", text)
	}
}

func TestLinesWithoutATimeStandWhereTheyCame(t *testing.T) {
	t.Parallel()
	for name, known := range map[string]int{"no loaded line has a time": 0, "some loaded messages have a time": 6} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := startLauncher(t)
			if known > 0 {
				l.load(said("first", "The next line has a time."))
				l.loadAt(l.start-2000, `{"sessionUpdate":"usage_update","used":1,"size":2}`)
			}
			for i := range 12 {
				l.load(person(fmt.Sprint("a", i), "Before the restart."))
			}
			for i := range known {
				l.loadAt(l.start-1000+int64(i), person(fmt.Sprint("b", i), "Its time is known."))
				l.load(person(fmt.Sprint("c", i), "And this one's is not."))
			}
			l.say(programSession, turnStarted("t1"))
			for i := range 12 {
				l.say(programSession, person(fmt.Sprint("d", i), "After it."))
			}
			partsGiveTheWhole(t, l, 1)
		})
	}
}

func endWaits(v *view, reason string) bool {
	return len(goroutinetest.ParkedIn(reason, fmt.Sprintf("acpview.(*view).waitForLoss(%p", v))) > 0
}

func TestTheEndDoesNotOvertakeTheLastWords(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"))
	source := newSource(t, l, agentstream.NewMemory())
	came, arrived, taken := make(chan string, 8), make(chan struct{}), make(chan struct{})
	hold := sync.OnceFunc(func() { close(arrived); <-taken })
	stop, err := source.Subscribe(dispatchSession, func(frame agentstream.Frame) {
		switch {
		case frame == nil:
			came <- "the end"
		case strings.Contains(string(frame), "Goodbye."):
			hold()
			came <- "the words"
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := source.Replay(t.Context(), dispatchSession); err != nil {
		t.Fatal(err)
	}
	source.clock.(*clocktest.Fake).Advance(joinTimeout)
	l.leave(true)
	view := source.view(dispatchSession)
	conn := view.joined().conn
	l.say(programSession, said("m1", "Goodbye."))
	testwait.Eventually(t, "the last words are read", func() bool {
		view.mu.Lock()
		defer view.mu.Unlock()
		return view.fold.last == 2
	})
	go view.send()
	testwait.Receive(t, "the last words are on their way", arrived)
	l.dropClients()
	testwait.Receive(t, "the end of the connection", conn.Drained())
	testwait.Eventually(t, "the end to wait for the last words, or to overtake them", func() bool {
		return len(came) > 0 || endWaits(view, "sync.Mutex.Lock")
	})
	close(taken)
	if first := testwait.Receive(t, "a frame", came); first != "the words" {
		t.Errorf("%s came before the last words", first)
	}
	testwait.Receive(t, "the end", came)
}

func TestTheLastWordsBeforeTheConnectionEndsAreShown(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), asked("make"))
	source := newSource(t, l, agentstream.NewMemory())
	viewer := watch(t, source)
	shown := newScreen(t).apply(viewer.replay().Frames)
	source.clock.(*clocktest.Fake).Advance(joinTimeout)
	l.leave(true)
	view := source.view(dispatchSession)
	view.mu.Lock()
	view.sentAt = source.clock.Now().Add(time.Hour)
	view.mu.Unlock()
	agent := view.joined()
	agent.mu.Lock()
	for i := range 200 {
		l.say(programSession, said("m1", fmt.Sprintf("%d ", i)))
	}
	l.say(programSession, printed("make", "Made."), `{"sessionUpdate":"tool_call_update","toolCallId":"make","status":"completed"}`,
		said("m2", "Goodbye."), turnEnded("t1", "end_turn"))
	l.dropClients()
	testwait.Receive(t, "the end of the connection", agent.conn.Done())
	testwait.Eventually(t, "the view to wait for the lines that came, or to end without them", func() bool {
		viewer.mu.Lock()
		defer viewer.mu.Unlock()
		return viewer.ended > 0 || endWaits(view, "chan receive")
	})
	agent.mu.Unlock()
	testwait.Eventually(t, "the view ends", func() bool {
		viewer.mu.Lock()
		defer viewer.mu.Unlock()
		return viewer.ended == 1
	})
	shown.apply(viewer.live())
	if !strings.Contains(shown.text(), "Goodbye.") || !strings.Contains(shown.text(), "198 199 ") || shown.results["make"].Result.Output != "Made." {
		t.Errorf("the page does not show the last words of the agent:\n%.300s", shown.text())
	}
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
