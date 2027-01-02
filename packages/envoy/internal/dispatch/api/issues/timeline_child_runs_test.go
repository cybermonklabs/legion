package issues

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestFoldedAgentSpansJoinOneSessionsRunsInOneRole(t *testing.T) {
	t.Parallel()
	at := func(minutes int) *time.Time {
		return new(time.Unix(int64(minutes)*60, 0).UTC())
	}
	run := func(session, agent, role string, from, to int) timelineRun {
		r := timelineRun{Role: role, SessionID: session, Agent: agent, StartedAt: at(from)}
		if to >= 0 {
			r.EndedAt = at(to)
		}
		return r
	}
	finished := func(r timelineRun, result string) timelineRun {
		r.Result = &result
		return r
	}
	words := func(spans []timelineAgentSpan) string {
		var parts []string
		for _, span := range spans {
			to := "open"
			if span.To != nil {
				to = fmt.Sprint(span.To.Unix() / 60)
			}
			parts = append(parts, fmt.Sprintf("%s %d-%s", span.Role, span.From.Unix()/60, to))
		}
		return strings.Join(parts, ", ")
	}
	for _, tc := range []struct {
		name    string
		runs    []timelineRun
		limit   int
		want    string
		omitted int
	}{
		{"overlapping and touching runs of one session and role join", []timelineRun{
			run("s", "", "implement", 0, 10), run("s", "", "implement", 5, 20), run("s", "", "implement", 20, 30),
		}, 10, "implement 0-30", 0},
		{"a gap keeps two spans", []timelineRun{run("s", "", "implement", 0, 10), run("s", "", "implement", 11, 20)}, 10, "implement 0-10, implement 11-20", 0},
		{"another role or session keeps its own span", []timelineRun{
			run("s", "", "implement", 0, 10), run("s", "", "test", 5, 15), run("t", "", "implement", 5, 15),
		}, 10, "implement 0-10, implement 5-15, test 5-15", 0},
		{"an open run keeps the span open", []timelineRun{run("s", "", "review", 0, -1), run("s", "", "review", 5, 8)}, 10, "review 0-open", 0},
		{"the agent names a run without a session", []timelineRun{run("", "a", "plan", 0, 10), run("", "a", "plan", 5, 12)}, 10, "plan 0-12", 0},
		{"a run of no session and no agent stands alone", []timelineRun{run("", "", "plan", 0, 10), run("", "", "plan", 5, 12)}, 10, "plan 0-10, plan 5-12", 0},
		{"a run without a start gives no span", []timelineRun{{Role: "test", SessionID: "s"}}, 10, "", 0},
		{"a finished run whose end is not known gives no span and counts as omitted", []timelineRun{
			run("s", "", "implement", 0, 10), finished(run("s", "", "implement", 20, -1), "passed"),
			finished(run("t", "", "test", 30, -1), "stopped"), run("u", "", "review", 40, -1),
		}, 10, "implement 0-10, review 40-open", 2},
		{"the limit keeps the newest", []timelineRun{
			run("a", "", "implement", 0, 1), run("b", "", "implement", 2, 3), run("c", "", "implement", 4, 5),
		}, 2, "implement 2-3, implement 4-5", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spans, omitted := timelineFoldedSpans(tc.runs, tc.limit)
			if got := words(spans); got != tc.want || omitted != tc.omitted || spans == nil {
				t.Errorf("spans %q with %d omitted, want %q with %d omitted and a list that is not null", got, omitted, tc.want, tc.omitted)
			}
		})
	}
}
