package store

import (
	"fmt"
	"testing"
)

func TestTheFaultCopyUpgradeKeepsBothProjectsNotices(t *testing.T) {
	t.Parallel()
	const version = 20261225065604
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)

	cases := []struct{ lane, kind string }{
		{"controller_notice", "provider-errors"},
		{"controller_notice", "production-check-held"},
		{"controller_notice", "workspace-no-reader"},
		{"controller_notice", "merge-unread"},
		{"notice", "provider-errors"},
		{"notice", "event-given-up"},
		{"notice", "claim-write-refused"},
		{"notice", "closed-check-failed"},
		{"notice", "merge-unread"},
		{"notice", "production-check-held"},
		{"notice", "workspace-no-reader"},
		{"controller_notice", "held"},
	}
	type queued struct {
		id      int64
		project string
		kind    string
	}
	var rows []queued
	for _, project := range []string{"ACME", "OTHER"} {
		for i, c := range cases {
			var id int64
			var storedProject string
			if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ($1, $2, jsonb_build_object('kind', $3::text), 1, now() + interval '1 day', 'test pending notice')
				returning id, project`, c.lane, fmt.Sprintf("%s-%d", project, i+1), c.kind).Scan(&id, &storedProject); err != nil {
				t.Fatalf("seed %s %s/%s: %v", project, c.lane, c.kind, err)
			}
			if storedProject != project {
				t.Fatalf("notice %d is in project %q, want %q", id, storedProject, project)
			}
			rows = append(rows, queued{id, project, c.lane + "/" + c.kind})
		}
	}
	if _, err := st.Pool().Exec(ctx, `insert into workspace_no_reader_observations
		(project, issue, pod_uid, operation, observed_at, architect_outbox_id, controller_outbox_id)
		values ('OTHER', 'OTHER-1', 'pod-other', 'idle_release', now(), 101, 102)`); err != nil {
		t.Fatalf("seed the other project's observation before upgrading: %v", err)
	}
	applyVersion(t, st, version)
	for _, row := range rows {
		var present bool
		if err := st.Pool().QueryRow(ctx, `select exists(select 1 from outbox where id = $1 and project = $2)`, row.id, row.project).Scan(&present); err != nil {
			t.Fatal(err)
		}
		if !present {
			t.Errorf("the schema upgrade deleted %s's pending %s row %d", row.project, row.kind, row.id)
		}
	}
	var controllerMissing bool
	if err := st.Pool().QueryRow(ctx, `insert into workspace_no_reader_observations
		(project, issue, pod_uid, operation, observed_at, architect_outbox_id)
		values ('ACME', 'ACME-1', 'pod-acme', 'idle_release', now(), 100)
		returning controller_outbox_id is null`).Scan(&controllerMissing); err != nil || !controllerMissing {
		t.Fatalf("write an architect-only workspace observation: controller missing=%t, error %v", controllerMissing, err)
	}
	for _, tc := range []struct {
		project, pod          string
		architect, controller int64
	}{
		{"ACME", "pod-acme", 100, 0},
		{"OTHER", "pod-other", 101, 102},
	} {
		history, err := st.WorkspaceReleaseRecords(ctx, tc.project, tc.project+"-1")
		if err != nil {
			t.Errorf("read %s's workspace observation: %v", tc.project, err)
			continue
		}
		if got := history.Observations; len(got) != 1 || got[0].PodUID != tc.pod ||
			got[0].Architect.OutboxID != tc.architect || got[0].Controller.OutboxID != tc.controller {
			t.Errorf("%s's observations = %+v; want %s with architect row %d and controller row %d", tc.project, got, tc.pod, tc.architect, tc.controller)
		}
	}
}
