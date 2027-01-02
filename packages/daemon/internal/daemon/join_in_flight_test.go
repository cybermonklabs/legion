package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *stepRecordsRig) testerBeforeReviewer() error {
	r.t.Helper()
	if got := string(r.d.state().Issues[r.key].Phase); got != string(phase.Testing) {
		return fmt.Errorf("%s stands in %s, want testing, where its tester works", r.key, got)
	}
	var entry int64
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(entry), 0) from phases where issue = $1 and role = 'reviewer'`,
		r.key).Scan(&entry); err != nil {
		return fmt.Errorf("read the entry of %s's reviewer: %w", r.key, err)
	}
	var reviewerStarts int64
	var tester string
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(starts) filter (where place = 4), 0),
		coalesce(max(starts || ' ' || run) filter (where place = 3), '')
		from retained_runs where issue = $1 and task = 'default' and kind = 'step' and place in (3, 4)`,
		r.key).Scan(&reviewerStarts, &tester); err != nil {
		return fmt.Errorf("read the starts of %s's tester and reviewer: %w", r.key, err)
	}
	wantTester := "1 " + string(record.RunOpen)
	if entry != 0 || reviewerStarts != 0 || tester != wantTester {
		return fmt.Errorf("%s's reviewer started at the implementer's pass, while its tester works: its phases row stands at entry %d, its step at place 4 counts %d starts, and the tester's step at place 3 reads %q; want no entry, no start at place 4, and an open run at place 3, %q",
			r.key, entry, reviewerStarts, tester, wantTester)
	}
	return nil
}
