package claim

import (
	"testing"
	"time"
)

func TestSessionWorkReadsAReportOnlyAtOrAfterTheLastTurn(t *testing.T) {
	lastTurn := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	rows := []struct {
		name       string
		reportedAt time.Time
		lastTurn   time.Time
		counts     bool
	}{
		{name: "no report", reportedAt: time.Time{}, lastTurn: lastTurn, counts: false},
		{name: "a report one second before the last turn", reportedAt: lastTurn.Add(-time.Second), lastTurn: lastTurn, counts: false},
		{name: "a report at the instant of the last turn", reportedAt: lastTurn, lastTurn: lastTurn, counts: true},
		{name: "a report after the last turn", reportedAt: lastTurn.Add(time.Second), lastTurn: lastTurn, counts: true},
		{name: "a report with no last turn", reportedAt: lastTurn, lastTurn: time.Time{}, counts: true},
	}
	for _, row := range rows {
		for _, background := range []bool{false, true} {
			want := WorkUnreported
			switch {
			case row.counts && background:
				want = WorkRunning
			case row.counts:
				want = WorkSettled
			}
			if got := ReadSessionWork(row.reportedAt, row.lastTurn, background); got != want {
				t.Errorf("%s, background %t: ReadSessionWork = %d, want %d", row.name, background, got, want)
			}
		}
	}
}
