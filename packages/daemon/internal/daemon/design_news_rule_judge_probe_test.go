package daemon

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (j *newsJudge) probeState(label string) {
	j.t.Helper()
	held := j.claimNow()
	pending := "nil"
	if d := held.Pending; d != nil {
		pending = fmt.Sprintf("{id %s entry %d delivered %t confirmed %t newsOnly %t task %.70q}", d.ID, d.Entry, !d.DeliveredAt.IsZero(),
			!d.ConfirmedAt.IsZero(), d.NewsOnly, d.Task)
	}
	var rows []string
	for _, row := range j.observe() {
		if request, ok := row.payload.(record.SuperviseRequest); ok {
			rows = append(rows, fmt.Sprintf("%d:%s/%s/%s news=%t entry=%d", row.id, row.kind, request.Op, request.Role, request.News, request.Entry))
			continue
		}
		rows = append(rows, fmt.Sprintf("%d:%s", row.id, row.kind))
	}
	j.t.Logf("PROBE %s: %s launch %d, stop holds %t (stopped row %d, last start row %d), given entry %d; pending %s; told %d; rows [%s]",
		label, held.State, held.Generation, held.StopHolds(), held.StoppedStartRow, held.LastStartRow, held.GivenEntryOf(claim.RoleArchitect),
		pending, j.toldVersion(), strings.Join(rows, ", "))
}

// TestNewsJudgeProbe replays the shortest walks that broke the promise, with the state after each step.
func TestNewsJudgeProbe(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		walk  []string
		start string
		tick  bool
	}{
		"stop retry task version stop":         {walk: []string{"stop", "retry", "task", "version", "stop"}, start: "retry"},
		"stop retry task version stop, a tick": {walk: []string{"stop", "retry", "task", "version", "stop"}, start: "retry", tick: true},
		"fail retry task version stop":         {walk: []string{"fail", "retry", "task", "version", "stop"}, start: "retry"},
		"task version stop":                    {walk: []string{"task", "version", "stop"}, start: "retry"},
		"task version stop, fresh":             {walk: []string{"task", "version", "stop"}, start: "fresh"},
		"task version stop, a tick":            {walk: []string{"task", "version", "stop"}, start: "retry", tick: true},
		"task stop":                            {walk: []string{"task", "stop"}, start: "retry"},
		"task take version stop":               {walk: []string{"task", "take", "version", "stop"}, start: "retry"},
		"task version-approved stop":           {walk: []string{"task", "version-approved", "stop"}, start: "retry"},
		"task stop, no news":                   {walk: []string{"task", "stop"}, start: "retry"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			j := newJudge(t, judgeTypedArchitect)
			j.probeState("start")
			for _, step := range c.walk {
				j.do(step)
				j.probeState(step)
			}
			if name != "task stop, no news" && j.latest == j.approved {
				j.do("version")
				j.probeState("version")
			}
			if j.latest > j.approved {
				j.do("approve")
				j.probeState("approve")
			}
			j.rest("rest")
			j.probeState("rest")
			j.do(c.start)
			j.probeState(c.start)
			j.rest("rest after the start")
			j.probeState("rest after the start")
			if c.tick {
				applyFact(t, j.pool, "controller", "judge-tick-1", intake.ControllerTick{}, j.engine, j.admission)
				j.rest("rest after a tick")
				j.probeState("rest after a tick")
			}
			t.Logf("OBSERVED: %s: told version %d of %d; violation %q", name, j.toldVersion(), j.approved, j.violation)
			if took := j.toldVersion(); took != j.approved {
				t.Fatalf("%s: the architect was told version %d, not the newest approved version %d", name, took, j.approved)
			}
		})
	}
}
