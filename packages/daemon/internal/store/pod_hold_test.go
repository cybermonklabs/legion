package store

import (
	"context"
	"testing"
	"time"
)

// holdRows is every hold of the pod, oldest first, with whether its streak is still running.
func holdRows(t *testing.T, st *Store, issue string) []struct {
	PodHold
	Ended bool
} {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), `select id, project, issue, reason, detail, first_at, at, passes, ended
		from pod_holds where issue = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the holds of %s: %v", issue, err)
	}
	defer rows.Close()
	var out []struct {
		PodHold
		Ended bool
	}
	for rows.Next() {
		var row struct {
			PodHold
			Ended bool
		}
		if err := rows.Scan(&row.ID, &row.Project, &row.Issue, &row.Reason, &row.Detail,
			&row.FirstAt, &row.At, &row.Passes, &row.Ended); err != nil {
			t.Fatalf("read the holds of %s: %v", issue, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the holds of %s: %v", issue, err)
	}
	return out
}

// A hold row is a streak and not a tally of a pod's whole life: every pass of the same reason
// counts into the running streak, and the streak ends when the pod is released, when the rule
// reads another reason for the pod, or when a pass reads no reason worth a row. A pod held for
// the same reason after any of those opens a streak of its own, with its own first pass.
func TestAPodsHoldStreakEndsWhenItIsReleasedOrItsReasonChanges(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	hold := func(reason string, pass int) {
		t.Helper()
		if err := st.RecordPodHold(ctx, PodHold{Project: "legion", Issue: rootIssue, Reason: reason,
			At: at.Add(time.Duration(pass) * time.Minute)}); err != nil {
			t.Fatalf("record the %s hold: %v", reason, err)
		}
	}

	hold("image", 0)
	hold("image", 1)
	if rows := holdRows(t, st, rootIssue); len(rows) != 1 || rows[0].Passes != 2 || rows[0].Ended ||
		!rows[0].FirstAt.Equal(at) || !rows[0].At.Equal(at.Add(time.Minute)) {
		t.Fatalf("after two passes of one reason the holds are %+v, want one running streak of two passes", rows)
	}

	// The streak ends when the pod is released; a later hold for the same reason is its own
	// streak, with its own first pass and its own count.
	if _, _, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue, Generation: 1,
		At: at.Add(2 * time.Minute)}); err != nil {
		t.Fatalf("record the release: %v", err)
	}
	hold("image", 3)
	rows := holdRows(t, st, rootIssue)
	if len(rows) != 2 {
		t.Fatalf("after the release and a later hold the holds are %+v, want two streaks", rows)
	}
	if !rows[0].Ended || rows[0].Passes != 2 || !rows[0].FirstAt.Equal(at) {
		t.Fatalf("the first streak is %+v, want it ended at two passes from %s", rows[0], at)
	}
	if rows[1].Ended || rows[1].Passes != 1 || !rows[1].FirstAt.Equal(at.Add(3*time.Minute)) {
		t.Fatalf("the second streak is %+v, want a running streak of one pass from %s", rows[1], at.Add(3*time.Minute))
	}

	// A pass that reads another reason ends the running streak and opens that reason's own.
	hold("unreported", 4)
	rows = holdRows(t, st, rootIssue)
	if len(rows) != 3 || !rows[1].Ended || rows[2].Reason != "unreported" || rows[2].Ended {
		t.Fatalf("after a pass under another reason the holds are %+v, want the image streak ended and an unreported one running", rows)
	}

	// A pass that holds the pod for nothing worth a row ends what is running, so the next hold
	// of that reason is a streak of its own rather than a continuation days later.
	if err := st.EndPodHoldStreaks(ctx, "legion", rootIssue); err != nil {
		t.Fatalf("end the streaks: %v", err)
	}
	hold("unreported", 5)
	rows = holdRows(t, st, rootIssue)
	if len(rows) != 4 || !rows[2].Ended || rows[3].Passes != 1 || !rows[3].FirstAt.Equal(at.Add(5*time.Minute)) {
		t.Fatalf("after a pass that held nothing the holds are %+v, want a fourth streak of one pass", rows)
	}
}
