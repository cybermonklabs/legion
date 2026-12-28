package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestRollbackPreflight(t *testing.T) {
	for _, tc := range []struct {
		name, env, task, head string
		code, passes          int
	}{
		{"verifying", "LEGION_TEST_ROLLBACK_PREFLIGHT_DEBT_DSN", "default", "1111111111111111111111111111111111111111", 1, 0},
		{"reporter running", "LEGION_TEST_ROLLBACK_PREFLIGHT_REPORTER_DSN", "c", "0123456789abcdef0123456789abcdef01234567", 1, 0},
		{"independent report taken", "LEGION_TEST_ROLLBACK_PREFLIGHT_REPORTED_DSN", "c", "0123456789abcdef0123456789abcdef01234567", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if dsn == "" {
				t.Skipf("set %s to the observed-merge fixture for %s", tc.env, tc.name)
			}
			conn, err := pgx.Connect(t.Context(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(t.Context())
			const issue = "LEGION-208"
			var deliveries, passes, outbox int
			err = conn.QueryRow(t.Context(), `select
				(select count(*) from flow_runs where issue = $1 and delivered_at is not null),
				(select count(*) from task_attestations where issue = $1 and task = $2 and source_head = $3 and verdict = 'pass'),
				(select count(*) from outbox)`, issue, tc.task, tc.head).Scan(&deliveries, &passes, &outbox)
			if err != nil || deliveries != 1 || passes != tc.passes || outbox == 0 {
				t.Fatalf("fixture deliveries=%d passes=%d outbox=%d, read error %v", deliveries, passes, outbox, err)
			}
			before := rollbackPreflightSnapshot(t, conn)
			config := rollbackPreflightConfig(t, "LEGION", dsn)
			for _, flags := range [][]string{nil, {"--after-stop"}} {
				code, stdout, stderr := legionRun(t, append([]string{"rollback-preflight", "--config", config}, flags...)...)
				result := stdout + stderr
				if code != tc.code {
					t.Errorf("rollback-preflight %v = %d, %q, want exit %d", flags, code, result, tc.code)
				}
				if tc.code == 1 && (!strings.Contains(result, issue) || !strings.Contains(result, tc.task) || !strings.Contains(result, tc.head)) {
					t.Errorf("rollback-preflight %v = %q, want refusal naming %s/%s at %s", flags, result, issue, tc.task, tc.head)
				}
				if after := rollbackPreflightSnapshot(t, conn); after != before {
					t.Error("the preflight changed retained state or outbox records")
				}
			}
			if tc.code == 0 {
				otherProject := rollbackPreflightConfig(t, "OTHER", dsn)
				aliasConfig := rollbackPreflightConfig(t, "LEGION", "postgres://127.0.0.1:1/no_database?connect_timeout=1")
				code, stdout, stderr := legionRun(t, "rollback-preflight", "--after-stop", "--config", otherProject)
				if code != 1 || !strings.Contains(stdout+stderr, issue) || !strings.Contains(stdout+stderr, "configuration") {
					t.Errorf("rollback-preflight without the delivered project's configuration = %d, stdout %q, stderr %q", code, stdout, stderr)
				}
				code, stdout, stderr = legionRun(t, "rollback-preflight", "--after-stop", "--config", otherProject, "--config", aliasConfig)
				if code != 0 {
					t.Errorf("rollback-preflight with both project configurations = %d, stdout %q, stderr %q", code, stdout, stderr)
				}
			}
		})
	}

	t.Run("unreadable store", func(t *testing.T) {
		const endpoint = "127.0.0.1:1"
		config := rollbackPreflightConfig(t, "LEGION", "postgres://"+endpoint+"/no_database?connect_timeout=1")
		for _, flags := range [][]string{nil, {"--after-stop"}} {
			code, stdout, stderr := legionRun(t, append([]string{"rollback-preflight", "--config", config}, flags...)...)
			if code != 1 || !strings.Contains(stderr, endpoint) || !strings.Contains(stderr, "connection refused") {
				t.Errorf("rollback-preflight %v = %d, stdout %q, stderr %q, want connection refused at %s", flags, code, stdout, stderr, endpoint)
			}
		}
	})

	t.Run("lease of another project with no issue rows", func(t *testing.T) {
		dsn := testpg.Clone(t, "rollback_preflight_lease")
		config := rollbackPreflightConfig(t, "LEGION", dsn)
		st, err := store.Open(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		lease, err := st.TakeProject(t.Context(), "OTHER", store.ProjectLockOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release(t.Context())
		code, stdout, stderr := legionRun(t, "rollback-preflight", "--config", config, "--after-stop")
		if code != 1 || !strings.Contains(stdout+stderr, fmt.Sprint(lease.ServerPID())) {
			t.Errorf("rollback-preflight --after-stop while %d holds OTHER = %d, stdout %q, stderr %q", lease.ServerPID(), code, stdout, stderr)
		}
		if err := lease.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
		slot, took, err := st.Pool().TakeMergeReadSlot(t.Context())
		if err != nil || !took {
			t.Fatalf("establish a real unrelated advisory lock, took=%t error=%v", took, err)
		}
		defer slot.Release(t.Context())
		code, stdout, stderr = legionRun(t, "rollback-preflight", "--config", config, "--after-stop")
		if code != 0 {
			t.Errorf("rollback-preflight --after-stop with only the merge-read slot held = %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})
}

func rollbackPreflightConfig(t *testing.T, project, dsn string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "legion.yaml")
	body := fmt.Sprintf("project: %s\nport: 13370\npostgres_dsn: %q\nstate_dir: %q\n", project, dsn, filepath.Join(dir, "state"))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func rollbackPreflightSnapshot(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var snapshot string
	err := conn.QueryRow(t.Context(), `select jsonb_build_object(
		'issues', (select jsonb_agg(to_jsonb(i) order by key) from issues i),
		'plan_tasks', (select jsonb_agg(to_jsonb(t) order by issue, generation, task) from plan_tasks t),
		'run_retros', (select jsonb_agg(to_jsonb(r) order by issue, generation) from run_retros r),
		'pull_requests', (select jsonb_agg(to_jsonb(p) order by repo, number) from pull_requests p),
		'flow_runs', (select jsonb_agg(to_jsonb(f) order by project, issue, began_at) from flow_runs f),
		'attestations', (select jsonb_agg(to_jsonb(a) order by issue, generation, task, attester, position) from task_attestations a),
		'outbox', (select jsonb_agg(to_jsonb(o) order by id) from outbox o)
	)::text`).Scan(&snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}
