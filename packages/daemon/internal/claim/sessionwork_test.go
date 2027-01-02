package claim

import (
	"testing"
	"time"
)

func TestSessionWorkReadsTheReportAndItsBackground(t *testing.T) {
	reportedAt := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	rows := []struct {
		name       string
		reportedAt time.Time
		counts     bool
	}{
		{name: "no report", reportedAt: time.Time{}, counts: false},
		{name: "a report", reportedAt: reportedAt, counts: true},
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
			if got := ReadSessionWork(row.reportedAt, background); got != want {
				t.Errorf("%s, background %t: ReadSessionWork = %d, want %d", row.name, background, got, want)
			}
		}
	}
}
