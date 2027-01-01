package store

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

func TestIssueStopMigrationsKeepOneMarkerAcrossEitherUpgradeAndRollback(t *testing.T) {
	const native, legacy = 20261228153503, 20261228153509
	const issue = "LEGION-903"
	const source = "LEGION-902"
	known := func(version int) bool { return version == native || version == legacy }
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	base := slices.DeleteFunc(slices.Clone(all), func(m migrations.Migration) bool { return known(m.Version) })
	stops := slices.DeleteFunc(slices.Clone(all), func(m migrations.Migration) bool { return !known(m.Version) })
	if len(stops) != 2 || stops[0].Version != native || stops[1].Version != legacy {
		t.Fatalf("stop migration inventory = %v; want both original version IDs", stops)
	}
	for _, tc := range []struct {
		name  string
		first int
	}{
		{name: "one clean install"},
		{name: "native version already applied", first: native},
		{name: "legacy version already applied", first: legacy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := emptyStore(t)
			apply := func(set []migrations.Migration, want int) {
				t.Helper()
				if n, err := st.migrate(ctx, set); err != nil || n != want {
					t.Fatalf("apply migration set of size %d: count=%d err=%v, want count=%d", len(set), n, err, want)
				}
			}
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := st.pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			// Dispatch shows the stopped issue done and the claim has started again after the stop, so
			// no stop refusal of a way back below both holds (migration_rollback_stop_target_test.go
			// holds those refusals); the marker and the fence stay for the columns to keep.
			seed := func() {
				t.Helper()
				exec(`insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
					values ($1,'LEGION-901','LEGION','Stopped branch','testing',1,'in_progress','done','A',7)`, issue)
				exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
					launch_failures, prompt_failures, prompt_retires, uncertain_streak, last_start_row)
					values ('legion-LEGION-903-architect','LEGION','LEGION-901',$1,'architect',2,'older','', 'queued',0,0,0,0,902)`, issue)
				exec(`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
					(901, 'supervise', $1, '{"kind":"end_session","release":true}'::jsonb, 0, now(), ''),
					(902, 'notice', $1, '{"release":true}'::jsonb, 0, now(), '')`, issue)
			}
			keepFence := func() {
				t.Helper()
				exec(`update claims set start_kind='retro', stopped_start_row=901 where issue=$1`, issue)
			}
			checkFence := func() {
				t.Helper()
				var kind string
				var stopped int64
				err := st.pool.QueryRow(ctx, `select start_kind, stopped_start_row from claims where issue=$1`, issue).Scan(&kind, &stopped)
				if err != nil || kind != "retro" || stopped != 901 {
					t.Fatalf("original claim fence = %q at row %d: %v", kind, stopped, err)
				}
			}
			check := func(wantMarker string, wantRelease bool, wantVersions int) {
				t.Helper()
				var rows, versions, fences int
				var marker, status string
				var release, other bool
				err := st.pool.QueryRow(ctx, `select stopped_by, status,
					(select count(*) from information_schema.columns where table_schema='public' and table_name='issues' and column_name='stopped_by'
						and data_type='text' and is_nullable='NO'),
					(select count(*) from schema_version where version in ($2,$3)),
					(select count(*) from information_schema.columns where table_schema='public' and table_name='claims'
						and column_name in ('stopped_start_row', 'start_kind') and is_nullable='NO'),
					(select payload ? 'release' from outbox where id=901), (select payload ? 'release' from outbox where id=902)
					from issues where key=$1`, issue, native, legacy).Scan(&marker, &status, &rows, &versions, &fences, &release, &other)
				if err != nil || marker != wantMarker || status != "in_progress" || rows != 1 || versions != wantVersions || fences != 2 || release != wantRelease || !other {
					t.Fatalf("marker %q, status %q, compatible columns %d, versions %d, separate fences %d, release %t, other field %t: %v", marker, status, rows, versions, fences, release, other, err)
				}
			}
			if tc.first == 0 {
				apply(all, len(all))
				seed()
				check("", true, 2)
				exec(`update issues set stopped_by=$2 where key=$1`, issue, source)
			} else {
				apply(base, len(base))
				seed()
				first := slices.DeleteFunc(slices.Clone(stops), func(m migrations.Migration) bool { return m.Version != tc.first })
				apply(first, 1)
				exec(`update issues set stopped_by=$2 where key=$1`, issue, source)
				if tc.first == legacy {
					keepFence()
				}
				apply(all, 1)
			}
			if tc.first != legacy {
				keepFence()
			}
			checkFence()
			check(source, true, 2)
			firstBack, lastBack := legacy, native
			if tc.first == legacy {
				firstBack, lastBack = native, legacy
			}
			back := func(version int) {
				t.Helper()
				sql, err := migrations.WayBack(version)
				if err != nil {
					t.Fatal(err)
				}
				exec(sql)
				exec(sql)
				if timesRecorded(t, st, version) != 0 {
					t.Fatalf("rollback left version %d applied", version)
				}
			}
			back(firstBack)
			check(source, true, 1)
			checkFence()
			back(lastBack)
			check(source, false, 0)
			checkFence()
			apply(all, 2)
			check(source, false, 2)
			checkFence()
		})
	}
}
