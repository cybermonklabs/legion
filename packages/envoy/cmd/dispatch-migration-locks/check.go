package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// proofIndexBuildTimeout is the per-invocation bound of a concurrent build or drop's retry proof
// alone: one second per lock wait, so the unchanged production retry budget can hold at least three
// distinct attempts. The proof uses the real clock and does not measure production's five-minute
// lock wait, which every safety run keeps.
const proofIndexBuildTimeout = time.Second

// maxConcurrentRuns bounds the independent holder and unheld runs on their own database copies.
const maxConcurrentRuns = 6

// checker is one check of a change: its inputs, the server its databases live on and its output.
type checker struct {
	repository  string
	databaseURL string
	applyBinary string
	// runnerTimeout is the runner's Timeout the write bound reads for a statement that sets no
	// lock_timeout of its own: pgmigrate.LockTimeout, as every Store Open returns runs.
	runnerTimeout time.Duration
	out           io.Writer
	list          everyPageList
	server        *server
	release       releaseSource
	scratch       string
}

// migrationResult is one added migration's judgement, with what its verdicts read.
type migrationResult struct {
	Report    report
	Selection selection
	Runs      []runResult
	Applied   bool
}

func (c *checker) say(format string, args ...any) {
	fmt.Fprintf(c.out, format+"\n", args...)
}

// check takes the check of the change in c.repository. It answers whether every added migration
// passed, and an error where the check could not be taken.
func (c *checker) check(ctx context.Context) (bool, error) {
	ch, err := readChange(ctx, c.repository)
	if err != nil {
		return false, err
	}
	c.say("dispatch-migration-locks: head %s", ch.Head)
	c.say("dispatch-migration-locks: origin/main %s", ch.Main)
	c.say("dispatch-migration-locks: base %s (git merge-base HEAD origin/main)", ch.Base)
	if len(ch.Added) == 0 {
		c.say("dispatch-migration-locks: no forward migration added under %s between %s and %s", migrationsDir, ch.Base, ch.Head)
		c.say("dispatch-migration-locks: ok")
		return true, nil
	}
	for _, m := range ch.Added {
		c.say("dispatch-migration-locks: added %s (version %d)", m.Name, m.Version)
	}
	release, note, err := resolveRelease(ctx, ch.Root)
	if err != nil {
		return false, err
	}
	c.say("dispatch-migration-locks: newest release %s (%s --previous-release --resolve: %s)", release, releaseScript, note)
	if c.release, err = readReleaseSource(ctx, ch.Root, release); err != nil {
		return false, err
	}
	c.say("dispatch-migration-locks: the release's code: %d non-test Go files and %d SQL files under %s, %d places that build a relation's name at run time, and %d function definitions its %d migrations leave in place, read at %s",
		c.release.GoFiles, c.release.SQLFiles, strings.Join(releaseTrees, " and "), len(c.release.Dynamic), len(c.release.Functions), c.release.Migrations, release)
	baseSet, baseMigrations, err := readBaseSet(ctx, ch.Root, ch.Base)
	if err != nil {
		return false, err
	}
	if c.databaseURL == "" {
		return false, errors.New("the change adds a forward migration, and --database-url names no PostgreSQL server to build its base on")
	}
	if c.server, err = openServer(ctx, c.databaseURL); err != nil {
		return false, err
	}
	defer func() {
		if err := c.server.close(); err != nil {
			c.say("dispatch-migration-locks: drop this check's databases: %v", err)
		}
	}()
	c.say("dispatch-migration-locks: PostgreSQL %s, databases %s_*", c.server.version, c.server.prefix)
	if c.scratch, err = os.MkdirTemp("", "dispatch-migration-locks-"); err != nil {
		return false, err
	}
	defer os.RemoveAll(c.scratch)
	template, err := c.buildBase(ctx, ch.Base, baseSet, baseMigrations)
	if err != nil {
		return false, err
	}
	passed := true
	applied := true
	set := maps.Clone(baseSet)
	for i, m := range ch.Added {
		set["migrations/"+m.Name] = &fstest.MapFile{Data: []byte(m.SQL)}
		dir, err := writeSet(c.scratch, fmt.Sprintf("set-%d", i+1), set)
		if err != nil {
			return false, err
		}
		c.say("judge %s (%d of %d added, version %d, on the base and the added migrations before it)", m.Name, i+1, len(ch.Added), m.Version)
		var result migrationResult
		if !applied {
			j := judgement{Migration: m.Name, List: c.list, Failures: []string{"not judged: an added migration before it did not apply to the progressing schema"}}
			result.Report = judge(j)
		} else {
			result = c.judgeMigration(ctx, &target{Migration: m, Set: dir, Template: template})
			applied = result.Applied
		}
		result.Report.write(c.out)
		passed = passed && result.Report.passed()
	}
	if passed {
		c.say("dispatch-migration-locks: ok")
	} else {
		c.say("dispatch-migration-locks: NOT OK")
	}
	return passed, nil
}

// writeSet writes set, laid out as the runner reads one (its files under migrations/), into a
// directory of its own under scratch.
func writeSet(scratch, name string, set fstest.MapFS) (string, error) {
	dir := filepath.Join(scratch, name)
	if err := os.MkdirAll(filepath.Join(dir, "migrations"), 0o755); err != nil {
		return "", err
	}
	for file, data := range set {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(file)), data.Data, 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// buildBase applies every migration of the base, read from its commit, to an empty database through
// the runner (store.MigrateSet in a fresh apply child), as setup: no lock of theirs is judged. That
// database is the progressing schema each added migration's runs copy.
func (c *checker) buildBase(ctx context.Context, base string, set fstest.MapFS, migrations []pgmigrate.Migration) (string, error) {
	template := c.server.name("base")
	if err := c.server.create(ctx, template, ""); err != nil {
		return "", err
	}
	dir, err := writeSet(c.scratch, "base", set)
	if err != nil {
		return "", err
	}
	for _, m := range migrations {
		c.say("setup %s (version %d, from the base %s)", m.Name, m.Version, base)
	}
	started := time.Now()
	run, err := c.applyOnce(ctx, template, dir, "setup")
	if err != nil {
		return "", err
	}
	if run.Exit != 0 {
		return "", fmt.Errorf("the base's %d migrations did not apply to an empty database: %s", len(migrations), run.Error)
	}
	conn, err := c.server.connect(ctx, template)
	if err != nil {
		return "", err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var recorded int
	if err := conn.QueryRow(ctx, "select count(*) from "+versionTable).Scan(&recorded); err != nil {
		return "", fmt.Errorf("read the base's version table: %w", err)
	}
	if recorded != len(migrations) {
		return "", fmt.Errorf("the base's setup recorded %d versions, want its %d migrations", recorded, len(migrations))
	}
	c.say("setup applied the base's %d migrations from empty in %s; none of their locks is judged", len(migrations), time.Since(started).Round(time.Millisecond))
	return template, nil
}

// applyOnce runs one fresh apply child of set on database, with no observer, to its exit.
func (c *checker) applyOnce(ctx context.Context, database, set, label string) (childRun, error) {
	ch, err := c.startChild(ctx, label, database, c.server.nextName("a"), set, 0)
	if err != nil {
		return childRun{}, err
	}
	select {
	case <-ch.done:
	case <-ctx.Done():
		<-ch.done
		return ch.run, ctx.Err()
	}
	return ch.run, nil
}

// staticTimeout is the runner bound the typed reader gives a statement that sets none: the
// runner's Timeout, or for a concurrent build or drop, its index build bound, which no SET replaces.
func staticTimeout(m pgmigrate.Migration, runner time.Duration) time.Duration {
	if m.NonTransactional {
		return pgmigrate.IndexBuildLockTimeout
	}
	return runner
}

// judgeMigration judges one added migration: it reads the migration's statements on the
// progressing schema, makes a discovery run, selects the relations it touches that the release
// uses, makes a holder run and an unheld run for each, proves the runner's bounded retry, computes
// the five verdicts and applies the migration to the progressing schema.
func (c *checker) judgeMigration(ctx context.Context, t *target) migrationResult {
	var result migrationResult
	j := judgement{Migration: t.Migration.Name, RunnerTimeout: c.runnerTimeout, List: c.list, Kept: map[string]bool{}}
	finish := func() migrationResult {
		result.Report = judge(j)
		return result
	}
	conn, err := c.server.connect(ctx, t.Template, "application_name="+c.server.prefix+"_reader")
	if err != nil {
		j.Failures = append(j.Failures, err.Error())
		return finish()
	}
	statements, err := pgmigrate.StatementLocks(ctx, conn, t.Migration.SQL, staticTimeout(t.Migration, c.runnerTimeout))
	if err != nil {
		conn.Close(ctx)
		j.Failures = append(j.Failures, "the typed reader cannot read the migration's statements: "+err.Error())
		return finish()
	}
	census, err := pgmigrate.CensusTables(ctx, conn, t.Migration.SQL)
	if err != nil {
		conn.Close(ctx)
		j.Failures = append(j.Failures, "the census cannot read the migration's tables: "+err.Error())
		return finish()
	}
	cat, err := readCatalog(ctx, conn)
	if err == nil {
		var use releaseUse
		use, err = readReleaseUse(ctx, conn, cat, c.release)
		if err == nil {
			j.Evidence = append(j.Evidence, releaseUseLines(use)...)
			conn.Close(ctx)
			conn = nil
			result = c.runAll(ctx, t, statements, census, cat, use, &j)
		}
	}
	if conn != nil {
		conn.Close(ctx)
	}
	if err != nil {
		j.Failures = append(j.Failures, err.Error())
	}
	return finish()
}

// releaseUseLines are the selector's inputs as the log names them.
func releaseUseLines(use releaseUse) []string {
	lines := []string{fmt.Sprintf("selector: the release's code names %d relations: %s", len(use.Named), strings.Join(use.Named, ", "))}
	if len(use.Functions) > 0 {
		lines = append(lines, fmt.Sprintf("selector: it calls %d functions, its relations' triggers among them: %s", len(use.Functions), strings.Join(use.Functions, ", ")))
	}
	named := map[string]bool{}
	for _, name := range use.Named {
		named[name] = true
	}
	var expanded []string
	for _, name := range slices.Sorted(maps.Keys(use.Reached)) {
		if !named[name] {
			expanded = append(expanded, name)
		}
	}
	lines = append(lines, fmt.Sprintf("selector: through views, functions, triggers and foreign keys they reach %d relations more: %s", len(expanded), strings.Join(expanded, ", ")))
	for _, reason := range use.Reasons {
		lines = append(lines, "selector: unresolved, so every existing table is kept: "+reason)
	}
	return lines
}

// runAll makes the migration's runs and fills j from them.
func (c *checker) runAll(ctx context.Context, t *target, statements []pgmigrate.StatementLock, census []pgmigrate.TouchedTable, cat catalog, use releaseUse, j *judgement) migrationResult {
	var result migrationResult
	t.Statements, t.Catalog = statements, cat
	j.Statements = statements
	t.Dropped = relationInfo{}
	if drop := t.concurrentDrop(); drop.Name != "" && !drop.Absent {
		index, ok := cat.byName[drop.Name]
		if !ok || index.Kind != "i" {
			j.Failures = append(j.Failures, fmt.Sprintf("the concurrent-drop target %s is not an existing ordinary index in the template catalog", drop.Name))
			return result
		}
		t.Dropped = index
	}
	t.VersionModes = map[string]bool{}
	for _, s := range statements {
		for _, r := range s.Requests {
			if r.Relation == versionTable {
				t.VersionModes[r.Mode] = true
			}
		}
	}
	record := func(r runResult) {
		result.Runs = append(result.Runs, r)
		j.Transactions = append(j.Transactions, r.Transactions...)
		j.Probes = append(j.Probes, r.Probes...)
		j.Failures = append(j.Failures, r.Failures...)
		j.Evidence = append(j.Evidence, runLines(r)...)
	}
	discovery := c.run(ctx, t, runOptions{Kind: "discovery"})
	record(discovery)
	if len(discovery.Failures) > 0 {
		return result
	}
	observed := map[string]bool{}
	for _, tx := range discovery.Transactions {
		for _, lock := range tx.Locks {
			if lock.Relation != "" {
				observed[lock.Relation] = true
			}
		}
	}
	for _, row := range discovery.Audit {
		if row.LockType == "index target" {
			if owner, ok := cat.owner(row.Relation); ok {
				observed[owner.Name] = true
			}
		}
	}
	result.Selection = selectRelations(statements, census, observed, cat, use)
	j.Kept = result.Selection.keptNames()
	j.Evidence = append(j.Evidence, result.Selection.Lines...)
	policy := releaseAtExit
	if t.Migration.NonTransactional {
		policy = releaseAfterObserved
	}
	keptRuns := make([]runResult, 2*len(result.Selection.Kept))
	semaphore := make(chan struct{}, maxConcurrentRuns)
	var wg sync.WaitGroup
	for i, kept := range result.Selection.Kept {
		for k, options := range [2]runOptions{
			{Kind: "holder", Relation: kept.Info, Holders: []string{holdRead, holdWrite}, Probes: true, Policy: policy},
			{Kind: "unheld", Relation: kept.Info, Probes: true},
		} {
			semaphore <- struct{}{}
			wg.Add(1)
			go func(idx int, options runOptions) {
				defer wg.Done()
				defer func() { <-semaphore }()
				keptRuns[idx] = c.run(ctx, t, options)
			}(2*i+k, options)
		}
	}
	wg.Wait()
	for _, r := range keptRuns {
		record(r)
	}
	if proven := slices.IndexFunc(keptRuns, func(r runResult) bool { return r.Retried }); proven >= 0 {
		j.Evidence = append(j.Evidence, fmt.Sprintf("retry proof: %s (the holders kept through every attempt; a fresh child on the same database ran the migration's SQL and committed once they were released)", keptRuns[proven].Options.label()))
	} else if proof, note := c.retryProof(ctx, t, result); proof != nil {
		record(*proof)
	} else {
		j.Evidence = append(j.Evidence, note)
	}
	if len(j.Failures) > 0 {
		return result
	}
	applied, err := c.applyOnce(ctx, t.Template, t.Set, "progress "+t.Migration.Name)
	switch {
	case err != nil:
		j.Failures = append(j.Failures, err.Error())
	case applied.Exit != 0:
		j.Failures = append(j.Failures, "the migration did not apply to the progressing schema: "+applied.Error)
	default:
		result.Applied = true
		j.Evidence = append(j.Evidence, "applied to the progressing schema, which the next added migration runs on")
	}
	return result
}

// retryProof proves the runner's bounded retry once for the migration, with a session still holding
// a lock: at least three distinct target attempts through the production budget's terminal refusal,
// a failed exit, no partial row, and a fresh process on the same database running the migration's
// SQL and committing its version once the lock is released. A concurrent
// build or existing concurrent drop always has its own proof, under a one-second index build
// bound, holding a writer on its table. An absent index keeps the statement's other effects: a
// holder blocks their SQL on an existing touched relation instead (retryBlocker). A transactional
// migration has its proof from a holder run that already exhausted its attempts.
// Where release traffic blocks none of its statements, a session blocks the statement itself
// where the migration's shape allows one (renamedIndex), and otherwise holds ACCESS EXCLUSIVE on
// an existing relation it touches (retryBlocker), which may block the runner's first lock on a
// table: the attempts then time out in the first-lock phase, before the runner sends the
// migration's SQL, and the log says so. Where the migration touches no existing relation, the
// proof does not apply, and the discovery run applied it. Version-table preparation and the
// advisory key, which come before the migration's attempt, never stand in for it (run fails a run
// whose holders blocked them), so a migration whose only existing relation is the version table
// fails its proof. A holder statement PostgreSQL refuses fails its run (startHolders).
func (c *checker) retryProof(ctx context.Context, t *target, result migrationResult) (*runResult, string) {
	if t.Migration.NonTransactional {
		var table relationInfo
		phase, shape := phaseIndexBuild, "concurrent build"
		holder := holdWrite
		if drop := t.concurrentDrop(); drop.Name != "" {
			if drop.Absent {
				holder = holdAccessExclusive
				table = retryBlocker(t, result.Selection.Touched)
				if table.OID == 0 {
					if len(result.Selection.Touched) > 0 {
						failed := runResult{Options: runOptions{Kind: "retry proof"}, Failures: []string{"retry proof: the absent-target drop has existing effects, but no SQL blocker distinct from the runner's version-table preparation"}}
						return &failed, ""
					}
					note := fmt.Sprintf("retry proof: IF EXISTS target %s was absent, and discovery found no existing touched relation a session can hold; the complete statement, including any called effects, applied and recorded its complete version", drop.Name)
					if t.absentDropWithoutEffects() {
						note += "; no other effects were discovered and the schema stayed unchanged"
					}
					return nil, note
				}
			} else {
				table, _ = t.Catalog.owner(t.Dropped.OID)
			}
			phase, shape = phaseConcurrentDrop, "concurrent drop"
		} else {
			for _, s := range t.Statements {
				for _, r := range s.Requests {
					if table.OID == 0 && !r.Created && r.Mode == "ShareUpdateExclusiveLock" {
						table, _ = t.Catalog.ownerByName(r.Relation)
					}
				}
			}
		}
		if table.OID == 0 {
			failed := runResult{Options: runOptions{Kind: "retry proof"}, Failures: []string{fmt.Sprintf("retry proof: the %s's statement names no existing table to hold a writer on", shape)}}
			return &failed, ""
		}
		proof := c.run(ctx, t, runOptions{Kind: "retry proof", Relation: table, Holders: []string{holder},
			IndexBuildTimeout: proofIndexBuildTimeout, ExpectRetries: true, ExpectPhase: phase})
		proof.Notes = append(proof.Notes, fmt.Sprintf("retry proof %s: safety_index_timeout=%s proof_index_timeout=%s (the proof's alone; every safety run keeps production's bound, and this does not measure it)",
			table.Name, pgmigrate.IndexBuildLockTimeout, proofIndexBuildTimeout))
		return &proof, ""
	}
	if index, ok := renamedIndex(t, result.Runs); ok {
		proof := c.run(ctx, t, runOptions{Kind: "lock proof", Relation: index, Holders: []string{holdCatalogRow}, ExpectRetries: true, ExpectPhase: phaseSQL})
		return &proof, ""
	}
	if relation := retryBlocker(t, result.Selection.Touched); relation.OID != 0 {
		proof := c.run(ctx, t, runOptions{Kind: "lock proof", Relation: relation, Holders: []string{holdAccessExclusive}, ExpectRetries: true})
		return &proof, ""
	}
	if len(result.Selection.Touched) > 0 {
		failed := runResult{Options: runOptions{Kind: "lock proof"}, Failures: []string{"retry proof: the migration has existing effects, but no SQL blocker distinct from the runner's version-table preparation"}}
		return &failed, ""
	}
	return nil, "retry proof: the migration touches no existing relation a session can hold, so no lock can block it and the proof does not apply; the discovery run applied it"
}

// retryBlocker chooses a physical blocker without changing the table identities used by the
// safety rules. An owned sequence alone does not take a lock on its table, so hold the sequence
// itself when no statement requests its table. Otherwise prefer relations named by top-level SQL
// over inventory-only dependencies, with a table or view before a materialized view or unowned
// sequence. Called-code-only migrations retain the conservative inventory fallback. The version
// table is runner preparation, never the proof's blocker.
func retryBlocker(t *target, touched []relationInfo) relationInfo {
	for _, statement := range t.Statements {
		for _, request := range statement.Requests {
			sequence, ok := t.Catalog.byName[request.Relation]
			if !ok || request.Created || sequence.Kind != "S" || sequence.Parent == 0 {
				continue
			}
			owner, ok := t.Catalog.owner(sequence.OID)
			if !ok || owner.Name == versionTable {
				continue
			}
			tableRequested := slices.ContainsFunc(t.Statements, func(s pgmigrate.StatementLock) bool {
				return slices.ContainsFunc(s.Requests, func(r pgmigrate.RelationLockRequest) bool {
					return !r.Created && r.Relation == owner.Name
				})
			})
			if !tableRequested {
				return sequence
			}
		}
	}
	direct := map[string]bool{}
	for _, statement := range t.Statements {
		for _, request := range statement.Requests {
			if request.Direct && !request.Created {
				if relation, ok := t.Catalog.ownerByName(request.Relation); ok {
					direct[relation.Name] = true
				}
			}
		}
	}
	for _, directOnly := range []bool{true, false} {
		for _, kinds := range []string{"rpfv", "m", "S"} {
			for _, relation := range touched {
				if relation.Name != versionTable && (!directOnly || direct[relation.Name]) && strings.Contains(kinds, relation.Kind) {
					return relation
				}
			}
		}
	}
	return relationInfo{}
}

// renamedIndex is an existing index the migration renames (ALTER INDEX ... RENAME), as the
// discovery run read the rename's SHARE UPDATE EXCLUSIVE on it. Release traffic blocks no part of
// such a rename, and an ACCESS EXCLUSIVE holder on its table blocks only the runner's first lock;
// but the rename updates the index's pg_class row, so a session holding that row FOR UPDATE
// (holdCatalogRow) blocks the statement itself, once the runner's first lock on the table is
// granted.
func renamedIndex(t *target, runs []runResult) (relationInfo, bool) {
	tables := map[string]bool{}
	for _, s := range t.Statements {
		if s.Kind != "RenameStmt" {
			continue
		}
		for _, r := range s.Requests {
			if !r.Created && r.Mode == "ShareUpdateExclusiveLock" {
				tables[r.Relation] = true
			}
		}
	}
	for _, run := range runs {
		if run.Options.Kind != "discovery" {
			continue
		}
		for _, tx := range run.Transactions {
			for _, lock := range tx.Locks {
				if !lock.Granted || lock.Mode != "ShareUpdateExclusiveLock" || !tables[lock.Relation] {
					continue
				}
				if index, ok := t.Catalog.byName[lock.Object]; ok {
					if _, holdable := holderStatement(holdCatalogRow, index); holdable {
						return index, true
					}
				}
			}
		}
	}
	return relationInfo{}, false
}

// runLines are what the log names of a run: its children, their attempts and exits, and its notes.
// An attempt's lock_timeout is the one the runner's log names, its own setting for the phase,
// which a migration's SET LOCAL replaces for its SQL (retryEvidence holds the effective bound).
func runLines(r runResult) []string {
	var lines []string
	for _, child := range r.Children {
		line := fmt.Sprintf("run %s: child %s (application %s", r.Options.label(), child.Label, child.Application)
		if child.IndexBuildTimeout != 0 {
			line += fmt.Sprintf(", index build timeout %s", child.IndexBuildTimeout)
		}
		line += fmt.Sprintf(") exited %d; elapsed wall time %s", child.Exit, child.Elapsed.Round(time.Millisecond))
		if child.Interrupted != "" {
			line += "; interrupted: " + child.Interrupted
		}
		lines = append(lines, line)
		for _, a := range child.Attempts {
			phase := ""
			if a.Key == "migration" {
				phase = " in its " + a.Phase + " phase"
			}
			if a.Message == retryOvershootMessage {
				lines = append(lines, fmt.Sprintf("run %s: pause after attempt %d of %s %s exceeded retry budget (not a new attempt; the runner's log names lock_timeout %s); spent %s, remaining %s of retry budget %s; runner reason: %s",
					r.Options.label(), a.Attempt, a.Key, a.Name, a.LockTimeout, a.Spent, max(time.Duration(0), a.Budget-a.Spent), a.Budget, a.Message))
			} else {
				lines = append(lines, fmt.Sprintf("run %s: attempt %d of %s %s timed out%s (the runner's log names lock_timeout %s); spent %s, remaining %s of retry budget %s; runner reason: %s",
					r.Options.label(), a.Attempt, a.Key, a.Name, phase, a.LockTimeout, a.Spent, max(time.Duration(0), a.Budget-a.Spent), a.Budget, a.Message))
			}
		}
		if child.Error != "" {
			lines = append(lines, fmt.Sprintf("run %s: child %s final error: %s", r.Options.label(), child.Label, child.Error))
		}
	}
	lines = append(lines, fmt.Sprintf("run %s: %d observations, %d transactions, %d probes", r.Options.label(), r.Polls, len(r.Transactions), len(r.Probes)))
	return append(lines, r.Notes...)
}
