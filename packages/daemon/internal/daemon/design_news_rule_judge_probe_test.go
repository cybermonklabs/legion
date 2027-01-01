package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// restWithNotices runs the rows the walks run and the notice rows too. It logs each catch-up or other notice published
// to the architect, each message, and each task the architect takes.
func (j *newsJudge) restWithNotices(stage string, published *int) {
	j.t.Helper()
	for round := range judgeRestRounds {
		j.later(time.Hour)
		j.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage, record.OutboxKindNotice)
		bodies := j.publishedTo(j.token)
		for _, body := range bodies[*published:] {
			j.t.Logf("NOTICE %s round %d: %.2500q", stage, round, body)
		}
		*published = len(bodies)
		for _, msg := range j.sent[j.sentSeen:] {
			j.t.Logf("MESSAGE %s round %d: %.600q", stage, round, fmt.Sprint(msg))
		}
		j.sentSeen = len(j.sent)
		held := j.claimNow()
		if !held.StopHolds() && !supervise.IsGone(held.State) && untakenOf(held) {
			j.t.Logf("TAKES %s round %d (%s entry %d): %.400q", stage, round, held.Pending.ID, held.Pending.Entry, held.Pending.Task)
			j.take()
			continue
		}
		if len(j.observe()) == 0 {
			j.t.Logf("REST %s: no row waits after round %d", stage, round)
			return
		}
	}
	j.probeState("UNKNOWN: rows still wait after the rest of " + stage)
}

// TestNewsJudgeProbe replays the shortest walks that broke the promise with the notice rows run as well, and logs
// what the architect reads after a person's retry.
func TestNewsJudgeProbe(t *testing.T) {
	t.Parallel()
	for name, walk := range map[string][]string{
		"stop retry task version stop": {"stop", "retry", "task", "version", "stop"},
		"fail retry task version stop": {"fail", "retry", "task", "version", "stop"},
		"control task version stop":    {"task", "version", "stop"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			j := newJudge(t, judgeTypedArchitect)
			published := len(j.publishedTo(j.token))
			for _, step := range walk {
				j.do(step)
				j.probeState(step)
			}
			j.do("approve")
			j.restWithNotices("rest", &published)
			j.probeState("rest")
			j.do("retry")
			j.probeState("retry")
			j.restWithNotices("rest after the retry", &published)
			j.probeState("rest after the retry")
			t.Logf("OBSERVED: %s: told version %d of %d approved, given entry %d of %d", name, j.toldVersion(), j.approved,
				j.claimNow().GivenEntryOf(claim.RoleArchitect), j.entry)
		})
	}
}
