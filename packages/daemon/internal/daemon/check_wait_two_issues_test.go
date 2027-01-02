package daemon

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type cpwCloseBasis struct {
	State    string            `json:"state"`
	Blockers []cpwCloseBlocker `json:"blockers"`
}

type cpwCloseBlocker struct {
	Rule string   `json:"rule"`
	Keys []string `json:"keys"`
}

func (r *cpwRig) keptOpenForItsCheck(t *testing.T, a *cpwArchitect, when string) {
	t.Helper()
	r.stillOpenForItsCheck(t, a, when)
	closed, err := r.verifiedClose(t, a.issue)
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Code != "CLOSE_CHECK_PENDING" {
		t.Fatalf("%s Dispatch answered the close of %s with %+v, %v; want CLOSE_CHECK_PENDING while its after-merge check %s has no pass",
			when, a.issue, closed, err, a.check)
	}
	var basis cpwCloseBasis
	dispatchCall(t, r.board.base, http.MethodGet, "/api/v2/issues/"+a.issue+"/close", nil, &basis)
	if basis.State != "open" || !slices.ContainsFunc(basis.Blockers, func(blocker cpwCloseBlocker) bool {
		return blocker.Rule == "CLOSE_CHECK_PENDING" && slices.Contains(blocker.Keys, a.check)
	}) {
		t.Fatalf("%s the close basis of %s reads %+v, want it open with CLOSE_CHECK_PENDING naming the check %s", when, a.issue, basis, a.check)
	}
}

func (r *cpwRig) messagesTo(session string) []notify.Message {
	var found []notify.Message
	for _, msg := range r.messages() {
		if msg.Target == session {
			found = append(found, msg)
		}
	}
	return found
}

func (r *cpwRig) wokenByItsPass(t *testing.T, a *cpwArchitect, wait report.TaskWait, when string) {
	t.Helper()
	var woken []notify.Message
	for _, msg := range r.messages() {
		if strings.Contains(msg.Text, wait.ID) {
			woken = append(woken, msg)
		}
	}
	if len(woken) != 1 || woken[0].Target != a.session || woken[0].IdempotencyKey != "legion-task-wait-matched/"+wait.ID ||
		!strings.Contains(woken[0].Text, a.check) || !strings.Contains(woken[0].Text, a.merge) {
		t.Fatalf("%s the daemon sent %+v about the wait %s of %s, want one wake to its architect %s that the check %s passed at %s",
			when, woken, wait.ID, a.issue, a.session, a.check, a.merge)
	}
	if ended := r.waitOf(t, a, wait.ID); ended.Current || ended.EndedAt == nil || ended.EndReason != report.WaitEndMatched {
		t.Fatalf("%s Dispatch reads the wait %s of %s's architect as %+v, want it ended because what it waited for came", when, wait.ID, a.issue, ended)
	}
}

// v-check-wait: M and N merged into the protected base, no tester was assigned after the merge, and the after-merge
// check of each has no pass. Each architect waits for its check with the deadline T that it picked. Before T the
// daemon wakes no one. At T each deadline reaches its own architect alone, once, the controller gets no copy, Dispatch
// keeps both issues open and names the missing check in each close basis, and M's pod stays up. N's architect waits
// again; ten minutes after T a valid pass of N's check is recorded, and the daemon wakes N's architect once for it,
// long before that wait's deadline, after which Dispatch lets N close. At 2T and 3T after the declarations the daemon
// reads and sweeps again: M is still open for its check with its one deadline message, its one ended wait, no row and
// no reminder, one start of its session and its pod still up, and the controller was told nothing.
func TestAfterMergeWaitsOfTwoMergedIssuesWakeOnlyTheirOwnArchitects(t *testing.T) {
	t.Parallel()
	declared := time.Now().UTC().Truncate(time.Microsecond)
	period := time.Hour
	deadline := declared.Add(period)
	r := newCpwRig(t, declared)
	m := &cpwArchitect{name: "ledger", check: "ledger-smoke", pull: 41, merge: fmt.Sprintf("%040x", 999)}
	n := &cpwArchitect{name: "invoice", check: "invoice-smoke", pull: 42, merge: fmt.Sprintf("%040x", 1000)}
	r.openIssues(m, n)
	r.startDaemonSide(m, n)
	for _, a := range []*cpwArchitect{m, n} {
		r.startArchitect(t, a)
		r.declare(t, a, deadline)
		r.handle(t, a.token, supervise.StreamTurnEnd{Claim: a.token, Generation: a.generation})
		r.reconcile(t, a)
		if rows, due := r.deadlineRows(t, a); rows != 1 || due == nil || !due.Equal(deadline) {
			t.Fatalf("the wait of %s's architect has %d deadline rows due %v, want one at the deadline %s it picked", a.issue, rows, due, deadline)
		}
	}

	r.at(deadline.Add(-time.Minute))
	r.sweep(t)
	if sent := r.messages(); len(sent) != 0 {
		t.Fatalf("a minute before T the daemon sent %+v, want nothing", sent)
	}

	r.at(deadline)
	r.sweep(t)
	for _, a := range []*cpwArchitect{m, n} {
		r.wokenAtItsDeadline(t, a, "at T")
		r.keptOpenForItsCheck(t, a, "at T")
	}
	r.controllerToldNothing(t, "at T")
	r.podStaysUp(t, m, "at T")
	ledger := m.wait

	r.declare(t, n, declared.Add(2*period))
	again := n.wait
	r.reconcile(t, n)
	r.at(deadline.Add(10 * time.Minute))
	status, answer := dispatchAnswerWith(t, r.board.base, http.MethodPost, "/api/v1/issues/"+n.issue+"/results", map[string]any{
		"actor": map[string]string{"kind": "session", "id": n.session}, "check": n.check, "verdict": "pass", "commit": n.merge,
		"surface": "cli", "run": "go test ./internal/invoice/", "observed": "the invoice smoke run passed on the merged build",
		"negative_control": "an invoice build with the rounding change reverted fails the smoke run",
	}, bearing(r.board.token))
	if status != http.StatusCreated {
		t.Fatalf("record the pass of %s on %s at %s = %d %s, want 201", n.check, n.issue, n.merge, status, answer)
	}
	testwait.Eventually(t, "the pass of "+n.check+" to stand on "+n.merge, func() bool {
		return r.checkStands(t, n).PassStands.Answer == "yes"
	})
	for _, a := range []*cpwArchitect{m, n} {
		r.reconcile(t, a)
	}
	r.sweep(t)
	r.wokenByItsPass(t, n, again, "ten minutes after T")
	if closed, err := r.verifiedClose(t, n.issue); err != nil || closed.Outcome != "closed" {
		t.Fatalf("after its pass woke its architect, the close of %s answered %+v, %v; want it closed", n.issue, closed, err)
	}

	for _, later := range []time.Duration{2 * period, 3 * period} {
		r.at(declared.Add(later))
		when := fmt.Sprintf("at %s after the declarations", later)
		r.reconcile(t, m)
		r.sweep(t)
		r.wokenAtItsDeadline(t, m, when)
		if sent := r.messagesTo(m.session); len(sent) != 1 {
			t.Fatalf("%s M's architect has been sent %+v, want only its one deadline: no reminder", when, sent)
		}
		if sent := r.messagesTo(n.session); len(sent) != 2 {
			t.Fatalf("%s N's architect has been sent %+v, want its deadline at T and its one pass wake", when, sent)
		}
		if waits := r.snapshot(t, m.issue).TaskWaits(); len(waits) != 1 || waits[0].ID != ledger.ID {
			t.Fatalf("%s the waits of M read %+v, want only the one its architect declared", when, waits)
		}
		if rows := r.waitRows(t, m.issue); rows != 0 {
			t.Fatalf("%s M has %d deadline rows, want none: its wait ended at T and nothing reschedules it", when, rows)
		}
		if rows := r.otherRows(t, m.issue); len(rows) != 0 {
			t.Fatalf("%s the outbox holds %v for M, want no notice, start, stop or status write", when, rows)
		}
		r.keptOpenForItsCheck(t, m, when)
		r.podStaysUp(t, m, when)
		r.controllerToldNothing(t, when)
	}
}
