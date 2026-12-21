package store

import (
	"slices"
	"testing"
)

func TestTheUnheardPodAlertWayBackOnlyClearsTheProjectsQueuedAlerts(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token) values
		('controller_notice', 'LEGION-1', '{"kind":"unheard-pod-alert","reason":"pod held"}', 0, now(), '', ''),
		('controller_notice', 'LEGION-2', '{"kind":"workspace-kept"}', 0, now(), '', ''),
		('dispatch_message', 'LEGION-1', '{"body":"pod held"}', 0, now(), '', ''),
		('controller_notice', 'OTHER-1', '{"kind":"unheard-pod-alert","reason":"other pod held"}', 0, now(), '', '')`); err != nil {
		t.Fatalf("queue the alerts, legacy notice and issue message: %v", err)
	}
	const queued = `select issue || ' ' || kind || ' ' || coalesce(payload->>'kind', payload->>'body') from outbox order by id`
	want := []string{"LEGION-1 controller_notice unheard-pod-alert", "LEGION-2 controller_notice workspace-kept",
		"LEGION-1 dispatch_message pod held", "OTHER-1 controller_notice unheard-pod-alert"}
	if got := rowsAsText(t, st, queued); !slices.Equal(got, want) {
		t.Fatalf("queued rows before the way back = %q, want %q", got, want)
	}
	statement := procedureSQL(t, "unheard_pod_alert_way_back.sql", "LEGION")
	for i, removed := range []int64{1, 0} {
		tag, err := st.Pool().Exec(ctx, statement)
		if err != nil || tag.RowsAffected() != removed {
			t.Fatalf("way back run %d removed %d rows, want %d: %v", i+1, tag.RowsAffected(), removed, err)
		}
		if got := rowsAsText(t, st, queued); !slices.Equal(got, want[1:]) {
			t.Errorf("queued rows after way back run %d = %q, want %q", i+1, got, want[1:])
		}
	}
}
