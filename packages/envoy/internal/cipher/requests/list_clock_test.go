package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
)

// stalledProject is the project the stand-in below does not answer for.
const stalledProject = "SLOW"

// stallFor is a projectaccess.Access that holds every access question about project until its
// caller's context ends, and answers that context's error; where hold is set, it holds the
// question for hold at most, and then answers the deadline error the client answers when Dispatch
// says nothing within its own bound. A zero hold reads no clock, so on a list whose clock runs on
// a clocktest.Fake the question ends only where the test moves the fake past that clock. Every
// other question goes to inner. stalled counts the questions it held, and arrived, where set, is
// sent to (without blocking, so give it room) once each is counted, so a test can wait for a
// question to reach Dispatch rather than for the rows that asked it. A question on a context that
// has already ended is answered its error at once and not counted, as the client answers one
// without asking Dispatch.
type stallFor struct {
	inner   projectaccess.Access
	project string
	hold    time.Duration
	stalled atomic.Int32
	arrived chan struct{}
}

func (s *stallFor) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	if project != s.project {
		return s.inner.Access(ctx, project, person)
	}
	if err := ctx.Err(); err != nil {
		return projectaccess.Answer{}, err
	}
	s.stalled.Add(1)
	select {
	case s.arrived <- struct{}{}:
	default:
	}
	if s.hold == 0 {
		<-ctx.Done()
		return projectaccess.Answer{}, ctx.Err()
	}
	select {
	case <-time.After(s.hold):
		return projectaccess.Answer{}, fmt.Errorf("dispatchread: ask dispatch: %w", context.DeadlineExceeded)
	case <-ctx.Done():
		return projectaccess.Answer{}, ctx.Err()
	}
}

func (s *stallFor) MemberKind(ctx context.Context, person string) (string, error) {
	return s.inner.MemberKind(ctx, person)
}

func (s *stallFor) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return s.inner.States(ctx, projects)
}

// TestAStalledProjectLeavesOffOnlyTheRowsNamingIt: three rows on an outsider's list, one whose
// reason names TEAM-1 (public), one whose reason names no issue, and, newest and so read first,
// one whose reason names SLOW-1. Dispatch holds the question about SLOW until the list's clock for
// its reader's own rows (listOwnRowsBound) ends it, and the client holds no answer yet. That clock
// ends inside the 5 s Dispatch waits for a list, as the constants say, and it runs on a
// clocktest.Fake, which the test moves past it once the two other rows have been read (the rows'
// seam, testRowRead): the list then answers, the two other rows listed, the TEAM row's question
// asked beside the stalled one, and the SLOW row left off and logged. The pending list and the
// grant list each do so.
// If this test fails because it is brittle, delete it.
func TestAStalledProjectLeavesOffOnlyTheRowsNamingIt(t *testing.T) {
	t.Parallel()
	requireOwnRowsClockInsideListWindow(t)
	reasons := []string{"TEAM-1: rotate the deploy key", "rotate the wiki key", stalledProject + "-1: rotate the slow key"}
	for _, c := range listsUnderTest {
		t.Run(c.name, func(t *testing.T) {
			m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			var ids []string
			for i, reason := range reasons {
				ids = append(ids, c.row(t, m, fmt.Sprintf("pod-stall-%d", i), reason))
			}
			team, plain, slow := ids[0], ids[1], ids[2]
			answerFrom(t, m, dispatchRows(publicTeam))
			stall := &stallFor{inner: m.Projects, project: stalledProject, hold: 0, arrived: make(chan struct{}, 1)}
			m.Projects = stall
			capture := captureRecords(m)
			listed := readPastOwnRowsClock(t, m, c, stall, func(events *testwait.Stream[rowEvent]) { awaitReads(t, events, team, plain) })
			t.Logf("the list answered %v", listed)

			if stall.stalled.Load() == 0 {
				t.Fatal("the list asked Dispatch nothing about SLOW, so nothing stalled: the test is blind")
			}
			for what, id := range map[string]string{"names TEAM-1": team, "names no issue": plain} {
				if !slices.Contains(listed, id) {
					t.Errorf("the list leaves off the row that %s, %s; want it listed, since Dispatch answers for it", what, id)
				}
			}
			if slices.Contains(listed, slow) {
				t.Errorf("the list holds the row naming SLOW-1, %s; want it left off, since Dispatch never answered for it", slow)
			}
			var logged bool
			for _, line := range linesOf(capture, rowUnansweredMessage) {
				logged = logged || line[c.key] == slow && line["level"] == "WARN"
			}
			if !logged {
				t.Errorf("the log holds %v; want a WARN line of %q naming %s %s", linesOf(capture, rowUnansweredMessage), rowUnansweredMessage, c.key, slow)
			}
		})
	}
}

// TestAListsQuestionEndsAsItsClockDoes: where Dispatch's time has run out the client reads the kept answer, and
// where the caller went away it reads none (projectaccess.Unanswered), so a question's end has to say which it is.
func TestAListsQuestionEndsAsItsClockDoes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		end  func(fake *clocktest.Fake, leave context.CancelFunc)
		want error
	}{
		"its time ran out": {func(fake *clocktest.Fake, _ context.CancelFunc) { fake.Advance(listOwnRowsBound) }, context.DeadlineExceeded},
		"its caller left":  {func(_ *clocktest.Fake, leave context.CancelFunc) { leave() }, context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			caller, leave := context.WithCancel(t.Context())
			defer leave()
			list, cancel := fake.WithTimeout(caller, listOwnRowsBound)
			defer cancel()
			hidden, hide := context.WithCancel(list)
			hide()
			question := listMemo(t, withAccessMemo(list)).onList(hidden)
			if err := question.Err(); err != nil {
				t.Fatalf("the question of a row that is hidden now ended with %v; want it to go on for the list", err)
			}
			c.end(fake, leave)
			if err := question.Err(); !errors.Is(err, c.want) {
				t.Errorf("the question ended with %v; want %v", err, c.want)
			}
		})
	}
}
