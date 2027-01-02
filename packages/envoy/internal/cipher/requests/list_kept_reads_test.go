package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

// slowKept is a store whose reads of the kept project answers end only with their time. began gets each
// read as it begins.
type slowKept struct {
	*store.Store
	began chan keptRead
}

// keptRead is a read of the answer kept for project, on ctx.
type keptRead struct {
	ctx     context.Context
	project string
}

func (s *slowKept) KeptProjectStanding(ctx context.Context, _, project string) (store.ProjectStanding, bool, error) {
	s.began <- keptRead{ctx: ctx, project: project}
	<-ctx.Done()
	return store.ProjectStanding{}, false, ctx.Err()
}

// TestASlowDatabaseHoldsAListForOneBoundInAll is a list of more rows than it reads at once while
// Dispatch answers for no project and the database is slow to give the answers that the broker kept.
// The rows the list reads first name MaySeeAtOnce projects between them, as many as the list asks at
// once, and the row it reads last, LAST-1, a project of its own. Each project's kept answer is read once
// for the list, and each read takes a second of the list's clock at most (projectaccess's
// keptReadTimeout): while that clock stands still every read waits, so as many rows wait as the list
// reads at once and the last cannot begin; once the clock has moved a second the reads have ended, and
// LAST's answer is read in the rest of the list's time. Once the list's clocks have ended no row waits
// for the database any more, and the list leaves each row off as one without an answer. Only the fake
// clock ends the reads: each arms its timer there, a read that ended on real time would end while the
// fake stands still, and one that did not end when the fake moved would wait on real time.
func TestASlowDatabaseHoldsAListForOneBoundInAll(t *testing.T) {
	t.Parallel()
	for _, c := range listsUnderTest {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			// A list reads the newest row first, and seedRows makes each reason's row later than the one
			// before it.
			reasons := make([]string, listRowsAtOnce+1)
			reasons[0] = "LAST-1: rotate the last key"
			for i := 1; i < len(reasons); i++ {
				reasons[i] = fmt.Sprintf("SLOW%d-1: rotate the slow key", i%MaySeeAtOnce)
			}
			c.seedRows(t, m, reasons)
			slow := &slowKept{Store: m.Store, began: make(chan keptRead, len(reasons))}
			m.Projects = newKeptProcess(dispatch, slow).client
			dispatch.SetProjectsDown(true)
			capture, fake := captureRecords(m), clocktest.New(time.Now())
			m.Clock = fake
			ctx, start, events := t.Context(), fake.Now(), rowEvents(m)
			answered := onItsOwn(func() ([]string, error) { return c.read(ctx, m) })
			first := make([]keptRead, MaySeeAtOnce)
			for i := range first {
				first[i] = testwait.Receive(t, "a question to read the answer that the broker kept", slow.began)
				if first[i].project == "LAST" {
					t.Errorf("LAST's answer that the broker kept is read while %d rows naming other projects wait; want it read only once one of their reads has ended", listRowsAtOnce)
				}
			}
			if ended := len(first) - runningReads(first); ended != 0 {
				t.Errorf("%d reads of the answers that the broker kept ended while the list's clock stood still; want none: a read ends by that clock alone", ended)
			}
			second := start.Add(time.Second)
			if armed := len(slices.DeleteFunc(fake.Armed(), func(at time.Time) bool { return !at.Equal(second) })); armed < len(first) {
				t.Errorf("%d timers are armed a second into the list's clock for the %d reads of the answers that the broker kept; want one for each: each read ends on that clock", armed, len(first))
			}
			fake.Set(second)
			for _, read := range first {
				if err := read.ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the read of %s's answer that the broker kept ends with %v after a second of the list's clock; want context.DeadlineExceeded: one slow read is not to take the time of the list's other rows", read.project, err)
				}
			}
			last := testwait.Receive(t, "LAST's answer that the broker kept to be read", slow.began)
			if err := last.ctx.Err(); last.project != "LAST" || err != nil {
				t.Errorf("the read once the first reads ended is of %s's answer that the broker kept, ended with %v; want LAST's, with the rest of the list's time", last.project, err)
			}
			// Each row read first ends at this second, on the failure its project's read gave. The clock
			// moves on only once they all have: a failure that settles after the list's clock has ended is
			// cut short (accessMemoEntry.cut), and the rows that wait on it ask again, so a goroutine the
			// machine runs late would have a project read twice.
			for range listRowsAtOnce {
				testwait.Next(t, "each row read first to end at a second of the list's clock", events, func(e rowEvent) bool { return e.read })
			}
			fake.Set(start.Add(listOwnRowsBound + listStoredBound))
			if last.ctx.Err() == nil {
				t.Error("LAST's answer that the broker kept is still read once the list's clocks have ended; want the read to stop with them")
			}
			got := testwait.Receive(t, "the list to answer once its clocks have ended", answered)
			if got.err != nil || len(got.value) != 0 {
				t.Errorf("the list = %v, %v; want no row, since nobody can say whether its reader may see one", got.value, got.err)
			}
			if lines := linesOf(capture, rowUnansweredMessage); len(lines) != len(reasons) {
				t.Errorf("the log names %d rows without an answer; want all %d", len(lines), len(reasons))
			}
			for len(slow.began) > 0 {
				extra := <-slow.began
				t.Errorf("%s's answer that the broker kept was read again, ended with %v; want each project's read once for the list", extra.project, extra.ctx.Err())
			}
		})
	}
}

// TestAListsReadsOfKeptAnswersEndWhenItsCallerGoes is a list whose caller goes away while Dispatch
// answers for no project and the database is slow to give the answers that the broker kept. Each
// read of those answers has no more time than the list, whose time ends with its caller's, so the
// reads end as the caller goes. The list's clock stands still, so a read whose time the list did not
// give would wait for a second of it that never comes.
func TestAListsReadsOfKeptAnswersEndWhenItsCallerGoes(t *testing.T) {
	t.Parallel()
	for _, c := range listsUnderTest {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			reasons := make([]string, MaySeeAtOnce)
			for i := range reasons {
				reasons[i] = fmt.Sprintf("SLOW%d-1: rotate the slow key", i)
			}
			c.seedRows(t, m, reasons)
			slow := &slowKept{Store: m.Store, began: make(chan keptRead, len(reasons))}
			m.Projects = newKeptProcess(dispatch, slow).client
			dispatch.SetProjectsDown(true)
			m.Clock = clocktest.New(time.Now())
			ctx, goes := context.WithCancel(t.Context())
			defer goes()
			answered := onItsOwn(func() ([]string, error) { return c.read(ctx, m) })
			reads := make([]keptRead, len(reasons))
			for i := range reads {
				reads[i] = testwait.Receive(t, "a question to read the answer that the broker kept", slow.began)
			}
			goes()
			for _, read := range reads {
				if err := read.ctx.Err(); !errors.Is(err, context.Canceled) {
					t.Errorf("the read of %s's answer that the broker kept ends with %v once the list's caller has gone; want context.Canceled: a read has no more time than the list", read.project, err)
				}
			}
			if t.Failed() {
				t.FailNow() // a read still running holds the list's answer while the fake clock stands still
			}
			testwait.Receive(t, "the list to answer once its caller has gone", answered)
		})
	}
}

// TestAKeptAnswerReadInAListsLastSecondEndsWithTheList: a list asks Dispatch while the clock of its
// own rows runs, and reads the answers that the broker kept until its whole time ends, listStoredBound
// later (ownRowsClock). A read that begins once the questions' clock has ended has less than its
// second left, and it ends with the list's whole time while the caller is still there.
func TestAKeptAnswerReadInAListsLastSecondEndsWithTheList(t *testing.T) {
	t.Parallel()
	m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	slow := &slowKept{Store: m.Store, began: make(chan keptRead, 1)}
	m.Projects = newKeptProcess(dispatch, slow).client
	dispatch.SetProjectsDown(true)
	fake := clocktest.New(time.Now())
	m.Clock = fake
	start := fake.Now()
	rows, cancel := m.ownRowsClock(t.Context())
	defer cancel()
	fake.Set(start.Add(listOwnRowsBound + listStoredBound/2))
	answered := onItsOwn(func() (projectaccess.Answer, error) {
		return m.Projects.Access(projectaccess.OrKept(rows), "SLOW", fixtureOperator)
	})
	read := testwait.Receive(t, "SLOW's answer that the broker kept to be read", slow.began)
	if err := read.ctx.Err(); err != nil {
		t.Fatalf("the read of SLOW's answer that the broker kept began ended, with %v; want it to have the rest of the list's time", err)
	}
	fake.Set(start.Add(listOwnRowsBound + listStoredBound))
	if err := read.ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the read of SLOW's answer that the broker kept ends with %v at the end of the list's time; want context.DeadlineExceeded: a read has no more time than the list, though its caller is still there", err)
	}
	testwait.Receive(t, "SLOW's answer once the list's time has ended", answered)
}

// runningReads counts the reads in reads whose context has not ended.
func runningReads(reads []keptRead) int {
	running := 0
	for _, read := range reads {
		if read.ctx.Err() == nil {
			running++
		}
	}
	return running
}
