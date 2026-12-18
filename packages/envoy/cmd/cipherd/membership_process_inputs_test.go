//go:build hotreadsprocess

package main

//ci:builds packages/envoy ./cmd/cipherd membershipBuildInputs builds retained exact-source process inputs and disposable causal controls
//ci:reads packages/envoy/** membershipBuildInputs binds the actual migration runner, fixtures and process assertion driver to source digests

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testbaseline"
)

type membershipInputs struct {
	Label     string                   `json:"label"`
	Root      string                   `json:"source_root"`
	Parent    string                   `json:"source_parent_commit"`
	Candidate string                   `json:"candidate_sha256"`
	Effective string                   `json:"effective_sha256"`
	Source    string                   `json:"retained_source"`
	Files     map[string]string        `json:"source_files"`
	Baseline  string                   `json:"baseline"`
	Binaries  map[string]pendingBinary `json:"binaries"`
	MustFail  []string                 `json:"must_fail"`
}

type membershipMutation struct {
	label, path, before, after string
	rows                       []string
}

func membershipMutations() []membershipMutation {
	const runner = "internal/cipher/store/pending_membership.go"
	const page = "internal/cipher/requests/pending_page.go"
	return []membershipMutation{
		{"early-checkpoint", runner, "select id,approver,created_at from credential_requests where id=any($1::text[]) order by id", "select id,approver,created_at from credential_requests where false and id=any($1::text[]) order by id", []string{"checkpoint/seed"}},
		{"early-ready", runner, "if err = beginStage(\"reconciliation\"); err != nil {", "if _, err = conn.Exec(ctx, `update pending_membership_generations set ready=true where generation=$1`, report.Generation); err != nil { return report, err }; if err = beginStage(\"reconciliation\"); err != nil {", []string{"reconciliation/restarts-from-beginning", "reconciliation/refuses-corruption", "reconciliation/refuses-multiplicity"}},
		{"stale-backfill", runner, "rows, err := tx.Query(ctx, `select record_id from pending_memberships where not computed order by record_id limit $1 for update skip locked`, pendingMembershipBatchRows)", "if _, err := tx.Exec(ctx, `create temporary table membership_stale on commit drop as select * from pending_membership_derive(array(select record_id from pending_memberships where not computed order by record_id limit 1000))`); err != nil { return err }; rows, err := tx.Query(ctx, `select record_id from pending_memberships where not computed order by record_id limit $1`, pendingMembershipBatchRows)", []string{"race/read_committed/backfill-then-writer"}},
		{"missing-old-trigger", "internal/cipher/store/migrations/20261210223843_pending_membership.up.sql", "create or replace trigger pending_membership_request after insert or update or delete on requests\n    for each row execute function pending_membership_track_reference();", "", []string{"writers/old-during-backfill", "writers/head-during-backfill"}},
		{"second-pool-acquisition", "internal/cipher/store/migrate.go", "return initializePendingMembership(ctx, run, runner.Conn())", "second, secondErr := s.Pool.Acquire(ctx); if secondErr != nil { return report, secondErr }; defer second.Release(); return initializePendingMembership(ctx, run, second.Conn())", []string{"runner/size-one-owned-connection"}},
		{"boot-backfill", "internal/cipher/store/store.go", "return s.migrate(ctx, migrationFiles)", "_, err := s.MigrateAll(ctx); return err", []string{"serving/boot-no-backfill"}},
		{"ignored-cancellation", "cmd/cipherd/migrate.go", "ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)", "_, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM); ctx = context.Background()", []string{"cancellation/no-false-ready"}},
		{"early-seed-trigger", "internal/cipher/store/migrations/20261210223843_pending_membership.up.sql", "  create trigger pending_membership_seed after insert on credential_requests", "  create or replace trigger pending_membership_seed after insert on credential_requests", []string{"compatibility/insert-history", "compatibility/no-trigger-between-files-and-phase"}},
		{"long-source-lock", runner, "rows, err := tx.Query(ctx, `select record_id from pending_memberships where not computed order by record_id limit $1 for update skip locked`, pendingMembershipBatchRows)", "if report.BackfilledRows < 100000 { if _, err := tx.Exec(ctx, `lock table credential_requests,requests in share row exclusive mode; select pg_sleep(3)`); err != nil { return err } }; rows, err := tx.Query(ctx, `select record_id from pending_memberships where not computed order by record_id limit $1 for update skip locked`, pendingMembershipBatchRows)", []string{"source_write_latency_and_lock_waits_during_backfill"}},
		{"waiting-backfill", runner, "limit $1 for update skip locked", "limit $1 for update", []string{"race/read_committed/opposite-order-sweep-backfill"}},
		{"explicit-unready-page", "internal/cipher/requests/pending_page.go", "if !ready {", "if false && !ready {", []string{"serving/unready-refused", "serving/unready-observability", "serving/no-unready-anchor-read"}},
		{"silent-fallback", "internal/cipher/requests/pending_page.go", "m.logger().Warn(PendingGenerationUnreadyMessage, \"generation\", generation)", "_ = generation", []string{"serving/unready-observability"}},
		{"false-success", "cmd/cipherd/migrate.go", "fmt.Fprintf(stderr, \"%s: %v\\n\", migrateCommand, err)\n\t\treturn 1\n\t}\n\tfmt.Fprintln(stdout, \"migrate: all migrations applied\")", "fmt.Fprintf(stderr, \"%s: %v\\n\", migrateCommand, err)\n\t\treturn 0\n\t}\n\tfmt.Fprintln(stdout, \"migrate: all migrations applied\")", []string{"deadline/unfinished-seed"}},
		{"phase-local-deadline-reset", runner, "func initializePendingMembership(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn) (report PendingMembershipReport, resultErr error) {", "func initializePendingMembership(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn) (report PendingMembershipReport, resultErr error) { ctx, phaseCancel := context.WithTimeout(context.WithoutCancel(ctx), 1800000000000); defer phaseCancel()", []string{"deadline/unfinished-seed"}},
		{"historical-0026-omission", runner, "tx.Query(ctx, `select id from credential_requests where id>$1 order by id limit $2`", "tx.Query(ctx, `select id from credential_requests cr where id>$1 and not exists (select 1 from requests r where r.record_id=cr.id and r.state='cancelled') order by id limit $2`", []string{"history/migration_0026"}},
		{"fresh-boot-delayed-marker", membershipCreatingFile, membershipCurrentMarker, "", []string{"fresh-boot/schema-before-concurrent"}},
		{"fresh-boot-extra-probe", page, "candidates, ready, err := pendingCandidates(ctx, tx, identities, states, key, limit+1)", "var probed bool; if err := tx.QueryRow(ctx, `select exists(select 1 from pending_membership_generations where generation=pending_membership_version() and ready)`).Scan(&probed); err != nil { return nil, \"\", err }; candidates, ready, err := pendingCandidates(ctx, tx, identities, states, key, limit+1)", []string{"fresh-boot/unready-trace"}},
		{"fresh-boot-cached-fallback", page, "if !ready {", "if !ready || pendingFallbackCached.Load() { pendingFallbackCached.Store(true)", []string{"fresh-boot/same-process-activation"}},
		{"early-active-trigger", membershipCreatingFile, membershipCreatingFileTail, membershipCreatingFileTail + "\nselect pending_membership_install_entries();\n", []string{membershipAfterGrantsRow}},
		{"first-cutover-only", runner, membershipActiveInstallBlock, "", []string{membershipAlreadyTrackingRow}},
	}
}

// membershipCreatingFile is the first membership migration, which creates both relations
// and the current marker before the first concurrent-index file.
const membershipCreatingFile = "internal/cipher/store/migrations/20261210223843_pending_membership.up.sql"

// membershipCurrentMarker is the creating file's insert of the incomplete current marker.
const membershipCurrentMarker = "insert into pending_membership_generations(generation) values (2);"

const membershipCreatingFileTail = "    execute format('revoke all privileges on function %I.%s from public',tables_schema,signature);\n  end loop;\nend\n$$;"

// Move, rather than copy, the phase install into the first tracking cutover.
// The ready fast path and an inherited tracking generation then both skip it.
const membershipActiveInstallBlock = `	err = pendingMembershipTx(ctx, run, conn, stage, func(tx pgx.Tx) error {
		var installed bool
		if err := tx.QueryRow(ctx, ` + "`select exists(select 1 from pg_trigger\n   where tgrelid='pending_memberships'::regclass and tgname='pending_membership_entry' and not tgisinternal\n    and tgenabled in ('O','A'))`" + `).Scan(&installed); err != nil {
			return err
		}
		if installed {
			return nil
		}
		if _, err := tx.Exec(ctx, ` + "`lock table pending_memberships in share row exclusive mode nowait`" + `); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, ` + "`select pending_membership_install_entries()`" + `)
		return err
	})
	if err != nil {
		return report, err
	}
`

// Every edit, including the second half of a causal control, has its own unique
// checked source anchor. The smoke test and builder use this same list. An edit with
// no anchor creates its file, which the candidate must not hold.
func (m membershipMutation) edits() []membershipMutation {
	edits := []membershipMutation{m}
	switch m.label {
	case "early-seed-trigger":
		edits = append(edits, membershipMutation{label: m.label, path: m.path, before: membershipCreatingFileTail, after: membershipCreatingFileTail + "\nselect pending_membership_install_seed();\n"})
	case "stale-backfill":
		edits = append(edits, membershipMutation{label: m.label, path: m.path, before: "from pending_membership_derive($1::text[]) d where a.record_id=d.record_id", after: "from membership_stale d where a.record_id=d.record_id and a.record_id=any($1::text[])"})
	case "explicit-unready-page":
		// On the cap, both the SQL readiness guard and the Go !ready refusal stop an
		// unready explicit page from scanning pending_membership_entries. Bypass both in
		// the disposable mutant while keeping the generation binding intact.
		edits = append(edits, membershipMutation{label: m.label, path: m.path, before: "candidates where g.ready offset 0", after: "candidates where true offset 0"})
	case "fresh-boot-delayed-marker":
		// One transactional file that sorts after every concurrent-index file and before the
		// stand-in grant file: serving boot stops before it, explicit migrate applies it before
		// the phase. No concurrent-index file gains a statement.
		edits = append(edits, membershipMutation{label: m.label, path: "internal/cipher/store/migrations/20991230000000_membership_process_marker.up.sql", after: "-- membership-process delayed current marker\n" + membershipCurrentMarker + "\n"})
	case "fresh-boot-cached-fallback":
		edits = append(edits,
			membershipMutation{label: m.label, path: m.path, before: "\t\"strings\"\n", after: "\t\"strings\"\n\t\"sync/atomic\"\n"},
			membershipMutation{label: m.label, path: m.path, before: "type pendingScan struct {", after: "var pendingFallbackCached atomic.Bool\n\ntype pendingScan struct {"})
	case "first-cutover-only":
		const cutover = "if _, err := tx.Exec(ctx, `select pending_membership_install_tracking()`); err != nil {"
		edits = append(edits, membershipMutation{label: m.label, path: m.path, before: cutover,
			after: "if _, err := tx.Exec(ctx, `select pending_membership_install_entries()`); err != nil { return err }; " + cutover})
	}
	return edits
}

const membershipGrantFile = `-- membership-process later per-object grants
DO $grant$
DECLARE writer name;
BEGIN
 FOR writer IN SELECT role_name FROM membership_process_roles LOOP
  EXECUTE format('grant select,insert,update on pending_memberships to %I',writer);
  EXECUTE format('grant select,insert,update,delete on pending_membership_entries to %I',writer);
  EXECUTE format('grant select on pending_membership_generations to %I',writer);
  EXECUTE format('grant execute on function pending_membership_version(),pending_membership_require_tracking(),pending_membership_refresh(text),pending_membership_derive(text[]) to %I',writer);
 END LOOP;
END $grant$;
`

func membershipBuildInputs(t *testing.T, root, out string) {
	t.Helper()
	candidate, _ := pendingSource(t, root, "")
	baseline := testbaseline.Commit(t)
	oldSource := filepath.Join(out, "baseline-source")
	if err := os.MkdirAll(oldSource, 0700); err != nil {
		t.Fatal(err)
	}
	archiveRelease(t, root, baseline, oldSource)
	oldModule := filepath.Join(oldSource, "packages/envoy")
	old := cmdtest.BuildCommand(t, cmdtest.Command{Name: "membership-baseline", Dir: oldModule, Target: "./cmd/cipherd", Env: append(pendingEnv(t), "GOWORK=off"), Flags: []string{"-trimpath", "-ldflags", "-X main.buildCommit=" + baseline}})
	labels := append([]membershipMutation{{label: "head"}}, membershipMutations()...)
	for _, mutation := range labels {
		dir := filepath.Join(out, mutation.label)
		module := filepath.Join(dir, "source/packages/envoy")
		bin := filepath.Join(dir, "bin")
		if err := os.MkdirAll(module, 0700); err != nil {
			t.Fatal(err)
		}
		copyRuntimeModule(t, filepath.Join(root, "packages/envoy"), module)
		if err := os.MkdirAll(bin, 0700); err != nil {
			t.Fatal(err)
		}
		if mutation.path != "" {
			for _, edit := range mutation.edits() {
				path := filepath.Join(module, edit.path)
				if edit.before == "" {
					file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
					if err != nil {
						t.Fatalf("%s mutation must create a file the candidate does not hold", mutation.label)
					}
					_, writeErr := file.WriteString(edit.after)
					closeErr := file.Close()
					if writeErr != nil || closeErr != nil {
						t.Fatal("write the mutation's new file")
					}
					continue
				}
				raw, err := os.ReadFile(path)
				if err != nil || bytes.Count(raw, []byte(edit.before)) != 1 {
					t.Fatalf("%s mutation must match its exact candidate boundary once", mutation.label)
				}
				if err := os.WriteFile(path, bytes.Replace(raw, []byte(edit.before), []byte(edit.after), 1), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := os.WriteFile(filepath.Join(module, "internal/cipher/store/migrations/20991231000000_membership_process_grant.up.sql"), []byte(membershipGrantFile), 0600); err != nil {
			t.Fatal(err)
		}
		effective, files := membershipModuleDigest(t, module)
		manifest := membershipInputs{Label: mutation.label, Root: root, Parent: releaseGit(t, root, "rev-parse", "HEAD"), Candidate: candidate, Effective: effective, Source: module, Files: files, Baseline: baseline, Binaries: map[string]pendingBinary{}}
		if len(mutation.rows) != 0 {
			manifest.MustFail = slices.Clone(mutation.rows)
		}
		flags := []string{"-trimpath", "-ldflags", "-X main.buildCommit=source-sha256-" + effective}
		built := cmdtest.BuildCommand(t, cmdtest.Command{Name: "membership-" + mutation.label, Dir: module, Target: "./cmd/cipherd", Env: append(pendingEnv(t), "GOWORK=off"), Flags: flags})
		for name, path := range map[string]string{"broker": built, "baseline-broker": old} {
			pendingCopy(t, path, filepath.Join(bin, name))
			manifest.Binaries[name] = pendingBinaryInfo(t, filepath.Join(bin, name), module, pendingBuildArgv(path, "", "./cmd/cipherd", flags))
			if name == "baseline-broker" {
				manifest.Binaries[name] = pendingBinaryInfo(t, filepath.Join(bin, name), oldModule, pendingBuildArgv(old, "", "./cmd/cipherd", []string{"-trimpath", "-ldflags", "-X main.buildCommit=" + baseline}))
			}
		}
		args := []string{"test", "-tags=hotreadsprocess", "-c", "-o", filepath.Join(bin, "driver"), "./cmd/cipherd"}
		cmd := exec.Command("go", args...)
		cmd.Dir = module
		cmd.Env = append(pendingEnv(t), "GOWORK=off")
		if err := cmd.Run(); err != nil {
			t.Fatal("membership assertion driver compilation failed")
		}
		manifest.Binaries["driver"] = pendingBinaryInfo(t, filepath.Join(bin, "driver"), module, cmd.Args)
		pendingJSON(t, filepath.Join(dir, "manifest.json"), manifest)
	}
	if after, _ := pendingSource(t, root, ""); after != candidate {
		t.Fatal("candidate changed during membership build")
	}
}
func membershipModuleDigest(t *testing.T, module string) (string, map[string]string) {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(module, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(module, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".lake" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			files[rel] = pendingDigest(t, path)
		} else if d.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			files[rel] = membershipTextDigest(target)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return membershipMapDigest(files), files
}
func membershipLoadInputs(t *testing.T, root, dir string) membershipInputs {
	t.Helper()
	var m membershipInputs
	pendingReadJSON(t, filepath.Join(dir, "manifest.json"), &m)
	candidate, _ := pendingSource(t, root, "")
	effective, _ := membershipModuleDigest(t, m.Source)
	if m.Candidate != candidate || m.Effective != effective || m.Baseline != testbaseline.Commit(t) || m.Label != os.Getenv("MEMBERSHIP_LABEL") {
		t.Fatal("membership source or baseline identity mismatch")
	}
	for _, name := range []string{"broker", "baseline-broker", "driver"} {
		b, ok := m.Binaries[name]
		if !ok || pendingDigest(t, filepath.Join(dir, "bin", name)) != b.SHA256 {
			t.Fatal("membership executable identity mismatch: ", name)
		}
	}
	driver, err := os.Executable()
	if err != nil || pendingDigest(t, driver) != m.Binaries["driver"].SHA256 {
		t.Fatal("run the retained membership bin/driver")
	}
	return m
}
func membershipMapDigest(files map[string]string) string {
	var b strings.Builder
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Fprintf(&b, "%s\x00%s\x00", name, files[name])
	}
	return membershipTextDigest(b.String())
}
