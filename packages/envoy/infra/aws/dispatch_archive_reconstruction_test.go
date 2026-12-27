//go:build natslive

package aws_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

type archiveRun struct {
	*dataRig
	inputs    []archiveSource
	completed map[string]archivePrepared
	candidate archivePrepared
}

func newArchiveRun(t *testing.T) *archiveRun {
	t.Helper()
	settings := []string{"synchronous_commit=off", "full_page_writes=off", "autovacuum=off", "wal_level=minimal", "max_wal_senders=0", "max_wal_size=4GB"}
	run := &archiveRun{inputs: archiveRevisionInputs(t), dataRig: newDataRig(t, append(settings, loadsPgTextsearch...)...), completed: map[string]archivePrepared{}}
	archiveLogRuntime(t, run.dataRig)
	run.candidate = archivePrepare(t, run.dataRig, run.input(t, "candidate"))
	return run
}

func (run *archiveRun) input(t *testing.T, role string) archiveSource {
	t.Helper()
	index := slices.IndexFunc(run.inputs, func(input archiveSource) bool { return input.role == role })
	require.GreaterOrEqual(t, index, 0, "declared archive inputs have no comparison role %s", role)
	return run.inputs[index]
}

func (run *archiveRun) source(t *testing.T, role string) archivePrepared {
	t.Helper()
	source, held := run.completed[role]
	if !held {
		if source = run.candidate; role != "candidate" {
			source = archivePrepare(t, run.dataRig, run.input(t, role))
		}
		source = archiveComplete(t, run.dataRig, source)
		run.completed[role] = source
	}
	return source
}

func (run *archiveRun) reset(t *testing.T) {
	t.Helper()
	archiveResetTarget(t, run.dataRig, run.candidate)
	archiveNoClients(t, run.dataRig)
	archiveRequireOwners(t, run.dataRig, "dispatch")
}

func TestDispatchArchiveReconstruction(t *testing.T) {
	archiveReconstructs(t, "previous_release", "candidate")
}

func TestDispatchArchiveBaseReconstruction(t *testing.T) {
	archiveReconstructs(t, "comparison_base")
}

func archiveReconstructs(t *testing.T, roles ...string) {
	t.Helper()
	run := newArchiveRun(t)
	d := run.dataRig
	for _, role := range roles {
		t.Run(role, func(t *testing.T) {
			source := run.source(t, role)
			run.reset(t)
			code, out := d.restoreFrom(t, source.archive)
			require.Zero(t, code, out)
			require.NoError(t, archiveWarningMissing(out))
			require.Contains(t, out, fmt.Sprintf("restored the dump's %d tables", source.tables))
			archiveRequireComplete(t, d, source)
			require.Equal(t, source.restored, archiveReadState(t, d, "dispatch"))
			require.Equal(t, source.source.role != "candidate", archiveHasScratch(t, d, "dispatch"))
			archiveRequireOwners(t, d, "dispatch")
			archiveRequireFilter(t, d, source)
			t.Logf("outcome=%s exit=%d scratch=%t migration_version=%d TABLE_DATA=%d issues_sentinel=true schema_ledger_rows=equal\n%s", source.source.role, code, source.source.role != "candidate", source.version, source.tables, out)
		})
	}
}

func TestDispatchArchiveRefusals(t *testing.T) {
	run := newArchiveRun(t)
	d := run.dataRig
	valid := run.source(t, "previous_release")
	run.reset(t)
	prior := archiveReadState(t, d, "dispatch")
	refusal := func(t *testing.T, name, reason string, before archiveDatabaseState) {
		t.Helper()
		code, out := d.restoreFrom(t, name)
		require.NotZero(t, code, out)
		require.Contains(t, out, reason)
		require.Equal(t, before, archiveReadState(t, d, "dispatch"))
		archiveRequireOwners(t, d, "dispatch")
		t.Logf("outcome=refused archive=%s exit=%d prior_target=unchanged\n%s", name, code, out)
	}
	t.Run("unreadable_archive", func(t *testing.T) {
		name := "unreadable.dump"
		require.NoError(t, os.WriteFile(filepath.Join(d.root, "work/s3", name), []byte("not a PostgreSQL archive\n"), 0o600))
		refusal(t, name, "pg_restore:", prior)
	})
	t.Run("truncated_archive", func(t *testing.T) {
		data := archiveRead(t, filepath.Join(d.root, "work/s3", valid.archive))
		require.Greater(t, len(data), 1)
		name := "truncated.dump"
		require.NoError(t, os.WriteFile(filepath.Join(d.root, "work/s3", name), data[:len(data)-1], 0o600))
		refusal(t, name, "end of file", prior)
	})
	t.Run("missing_required_extension", func(t *testing.T) {
		d.sql(t, "dispatch", "drop extension vector cascade")
		before := archiveReadState(t, d, "dispatch")
		code, out := d.restoreFrom(t, valid.archive)
		require.NotZero(t, code, out)
		require.Regexp(t, `type "(public\.)?(vector|halfvec)" does not exist`, out)
		require.Equal(t, before, archiveReadState(t, d, "dispatch"))
		t.Logf("outcome=missing_extension exit=%d prior_target=unchanged trusted_fixture_creation_privilege_not_tested=true\n%s", code, out)
		run.reset(t)
	})
	t.Run("live_application_client", func(t *testing.T) {
		archiveNoClients(t, d)
		conn, err := pgx.Connect(t.Context(), archiveDatabaseURL(t, d, "dispatch"))
		require.NoError(t, err)
		defer conn.Close(context.WithoutCancel(t.Context()))
		refusal(t, valid.archive, "has 1 live client connection(s)", prior)
	})
	t.Run("pg_textsearch_entries_restored", func(t *testing.T) {
		archiveNoClients(t, d)
		saved := d.restore
		d.restore.Command = append([]string(nil), saved.Command...)
		require.Contains(t, d.restore.Command[0], "(vector|pg_textsearch)")
		d.restore.Command[0] = strings.ReplaceAll(d.restore.Command[0], "(vector|pg_textsearch)", "vector")
		defer func() { d.restore = saved }()
		refusal(t, valid.archive, "must be owner of extension pg_textsearch", prior)
	})
	t.Run("missing_issues_table_data", func(t *testing.T) {
		name := "without-issues-data.dump"
		code, out := d.run(t, []string{"pg_dump", "--format=custom", "--exclude-table-data=public.issues", "--file=/work/s3/" + name, d.login.url}, nil)
		require.Zero(t, code, out)
		refusal(t, name, "the dump has no issues table", prior)
	})
	t.Run("failure_after_destructive_work", func(t *testing.T) {
		index := valid.deferred[0]
		d.sql(t, "dispatch", "drop index if exists public."+pgx.Identifier{index}.Sanitize()+"; create table public.dispatch_archive_blocker (id integer); create index "+pgx.Identifier{index}.Sanitize()+" on public.dispatch_archive_blocker (id); alter table public.dispatch_archive_blocker owner to "+pgx.Identifier{masterRole}.Sanitize()+"; grant select on table public.dispatch_archive_blocker to "+pgx.Identifier{d.login.username}.Sanitize())
		refusal(t, valid.archive, `relation "`+index+`" already exists`, archiveReadState(t, d, "dispatch"))
		input := archiveRead(t, filepath.Join(d.root, "work/psql-stdin"))
		require.Contains(t, string(input), "CREATE TABLE")
		arguments := archiveRead(t, filepath.Join(d.root, "work/psql-args"))
		require.Contains(t, string(arguments), "DROP OWNED BY CURRENT_USER")
		t.Logf("destructive_transaction_input_sha256=%s rollback=true", archiveDigest(input))
		run.reset(t)
	})
	t.Run("always_refusing_client", func(t *testing.T) {
		d.stub(t, "psql", "printf '%s\\n' 'archive control: client refuses' >&2\nexit 73\n")
		defer d.stub(t, "psql", verifiedThroughTestCA("psql"))
		refusal(t, valid.archive, "archive control: client refuses", prior)
	})
}

func TestDispatchArchiveCompleteness(t *testing.T) {
	run := newArchiveRun(t)
	d := run.dataRig
	valid := run.source(t, "previous_release")
	for _, omission := range []struct {
		name  string
		index string
	}{
		{"required_deferred_index", valid.deferred[0]},
		{"required_bm25_startup_index", valid.bm25[0]},
	} {
		t.Run(omission.name, func(t *testing.T) {
			omittedDatabase := "archive_" + omission.name
			d.sql(t, "postgres", "create database "+pgx.Identifier{omittedDatabase}.Sanitize()+" with template "+pgx.Identifier{valid.database}.Sanitize()+" owner "+pgx.Identifier{d.login.username}.Sanitize()+" strategy file_copy")
			run.reset(t)
			archiveExec(t, d, omittedDatabase, "drop index public."+pgx.Identifier{omission.index}.Sanitize())
			name := omission.name + ".dump"
			archiveBackup(t, d, omittedDatabase, name)
			omittedInventory := archiveInventory(t, d, name)
			require.ErrorContains(t, archiveInventoryComplete(valid.required, omittedInventory), omission.index)
			code, out := d.restoreFrom(t, name)
			require.Zero(t, code, out)
			missing := archiveCompleteness(t, d, valid)
			require.ErrorContains(t, missing, omission.index)
			archiveRequireOwners(t, d, "dispatch")
			t.Logf("outcome=script_committed_but_incomplete exit=%d missing_definition=%s completeness_error=%s\n%s", code, omission.index, missing, out)
		})
	}
	t.Run("warning_observers", func(t *testing.T) {
		candidate := run.source(t, "candidate")
		run.reset(t)
		savedDump := d.dump
		d.dump.Command = append([]string(nil), savedDump.Command...)
		d.dump.Command[0] = strings.ReplaceAll(d.dump.Command[0], "echo \""+archiveWarning+"\" >&2\n", "")
		code, out := d.backupDump(t, "warning-omitted.dump")
		d.dump = savedDump
		require.Zero(t, code, out)
		require.ErrorContains(t, archiveWarningMissing(out), "archive warning")
		require.NotContains(t, string(archiveRead(t, filepath.Join(d.root, "work/s3/warning-omitted.dump"))), archiveWarning)
		savedRestore := d.restore
		d.restore.Command = append([]string(nil), savedRestore.Command...)
		d.restore.Command[0] = strings.ReplaceAll(d.restore.Command[0], "echo \""+archiveWarning+"\" >&2\n", "")
		code, out = d.restoreFrom(t, candidate.archive)
		d.restore = savedRestore
		require.Zero(t, code, out)
		require.ErrorContains(t, archiveWarningMissing(out), "archive warning")
		archiveRequireComplete(t, d, candidate)
		t.Log("warning_omissions=backup,restore scripts_exit=0 output_observers=refused archive_bytes=clean")
	})
}

func archiveNoClients(t *testing.T, d *dataRig) {
	t.Helper()
	testwait.Until(t, "all previous archive-fixture clients to close", func() (string, bool) {
		count := d.sql(t, "dispatch", "select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and backend_type = 'client backend'")
		return count, count == "0"
	})
}
