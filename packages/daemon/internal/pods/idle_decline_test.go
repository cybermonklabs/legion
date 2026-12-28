package pods

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var (
	declineNow     = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	declineChecked = declineNow.Add(-2 * DeclineUnreadRetry)
)

func noReaderView() IdleView {
	return IdleView{
		Issue: "LEGION-208", PodUID: "pod-a",
		Claims: []IdleClaim{{Token: "legion-legion-legion-208-architect", Role: claim.RoleArchitect, State: supervise.StateIdle,
			LastStartRow: 4, LastTurnStart: declineChecked.Add(-time.Hour)}},
		Declined: IdleDecline{At: declineChecked, CheckedAt: declineChecked, Reason: DeclineWorkspaceNoReader, StartedRow: 4, PodUID: "pod-a"},
	}
}

func confirmedAtTheRead() ReleaseConfirmation {
	return ReleaseConfirmation{ID: 7, PodUID: "pod-a", StartedRow: 4, TurnStart: declineChecked.Add(-time.Hour)}
}

func TestADeclineOfAPodNoPathCanReadEndsByNoTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		view   func() IdleView
		stands bool
	}{
		{name: "it stands past the retry of a failed read, with no turn and no start", view: noReaderView, stands: true},
		{name: "control: an ordinary failed read ends at its retry", stands: false, view: func() IdleView {
			v := noReaderView()
			v.Declined.Reason = DeclineWorkspaceUnread
			return v
		}},
		{name: "a start since the read ends it", view: func() IdleView {
			v := noReaderView()
			v.Claims[0].LastStartRow = 5
			return v
		}},
		{name: "a live turn since the read ends it", view: func() IdleView {
			v := noReaderView()
			v.Claims[0].LastTurnStart = declineChecked.Add(time.Minute)
			return v
		}},
		{name: "another pod ends it", view: func() IdleView {
			v := noReaderView()
			v.PodUID = "pod-b"
			return v
		}},
		{name: "a confirmation that holds ends it", view: func() IdleView {
			v := noReaderView()
			v.Declined.Confirmation = confirmedAtTheRead()
			return v
		}},
		{name: "a confirmation of another pod ends nothing", stands: true, view: func() IdleView {
			v := noReaderView()
			v.Declined.Confirmation = confirmedAtTheRead()
			v.Declined.Confirmation.PodUID = "pod-b"
			return v
		}},
		{name: "a confirmation a start has passed ends nothing", stands: true, view: func() IdleView {
			v := noReaderView()
			v.Declined.Confirmation = confirmedAtTheRead()
			v.Declined.Confirmation.StartedRow = 3
			return v
		}},
		{name: "a confirmation a turn has passed ends nothing", stands: true, view: func() IdleView {
			v := noReaderView()
			v.Declined.Confirmation = confirmedAtTheRead()
			v.Declined.Confirmation.TurnStart = declineChecked.Add(-2 * time.Hour)
			return v
		}},
		{name: "a confirmation over a pod the runtime cannot name ends nothing", stands: true, view: func() IdleView {
			v := noReaderView()
			v.PodUID = ""
			v.Declined.Confirmation = confirmedAtTheRead()
			return v
		}},
		{name: "a confirmation of a decline that keeps an earlier read's work ends nothing", stands: true, view: func() IdleView {
			v := noReaderView()
			v.Declined.Work = true
			v.Declined.Confirmation = confirmedAtTheRead()
			return v
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := tc.view()
			if got := v.Declined.Stands(v, declineNow); got != tc.stands {
				t.Fatalf("the decline %+v stands = %t over the view of pod %q, want %t", v.Declined, got, v.PodUID, tc.stands)
			}
		})
	}

	v := noReaderView()
	v.Declined.Work = true
	if !v.Declined.HoldsUnpushedWork(v) {
		t.Fatal("a decline of a pod no path can read that keeps an earlier read's work holds no unpushed work, want it held: no read since showed the work gone")
	}
	turned := noReaderView()
	turned.Declined.Work = true
	turned.Claims[0].LastTurnStart = declineChecked.Add(time.Minute)
	if turned.Declined.HoldsUnpushedWork(turned) {
		t.Fatal("control: a decline that keeps an earlier read's work holds it past a turn since its read, want the turn to end the hold")
	}
	v.Declined.Work = false
	if v.Declined.RetryDue(declineNow.Add(24 * time.Hour)) {
		t.Fatal("a decline of a pod no path can read has its retry due, want none: the same read gets the same answer")
	}
	v.Declined.Confirmation = confirmedAtTheRead()
	v.Declined.Reason = DeclineUnpushedWork
	if v.Declined.Confirmed(v) {
		t.Fatal("a confirmation ends a decline for unpushed work, want it to end only a decline of a pod no path can read")
	}
}
