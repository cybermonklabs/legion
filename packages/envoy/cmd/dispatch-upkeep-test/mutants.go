package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// substitution replaces old, which must occur exactly once in file, with replacement. file is
// relative to packages/envoy/internal.
type substitution struct{ file, old, replacement string }

// wrongBuild is one compiled wrong build: the server built with every substitution applied, as a go
// build -overlay of the files they change.
type wrongBuild struct {
	name    string
	changes []substitution
}

// The files the wrong builds change, relative to packages/envoy/internal.
const (
	upkeepWorker    = "dispatch/indexupkeep/worker.go"
	upkeepStatement = "dispatch/indexupkeep/statement.go"
	upkeepCatalog   = "dispatch/indexupkeep/catalog.go"
	upkeepCycle     = "dispatch/indexupkeep/cycle.go"
	upkeepGuards    = "dispatch/indexupkeep/guards.go"
	upkeepLeftover  = "dispatch/indexupkeep/leftover.go"
	upkeepKey       = "dispatch/indexupkeep/upkeep.go"
	upkeepConfig    = "dispatch/indexupkeep/config.go"
	upkeepNaming    = "dispatch/indexupkeep/naming.go"
	upkeepWants     = "dispatch/indexupkeep/wants.go"
	upkeepWarnings  = "dispatch/indexupkeep/warnings.go"
	fixedGauge      = "dispatch/dbgauge/fixed.go"
	lockWatch       = "pgmigrate/lock.go"
	lockDeadlock    = "pgmigrate/deadlock.go"
)

// rebuildWrongBuilds are cf-rebuild's wrong builds: the twenty-six wrong builds Verification's
// negative control names, each named as it names them. scripts/e2e/lib/index-upkeep.sh builds each
// and requires its case to fail on its named predicate.
var rebuildWrongBuilds = []wrongBuild{
	// The option goes off once the cycle is due, before its rebuilds.
	{"option-before-rebuilds", []substitution{{upkeepWorker,
		"\t\tif !row.optionOwned && !rebuiltEach {\n",
		"\t\tif !row.optionOwned && !rebuiltEach && row.cycleDueAt == nil {\n"}}},
	// Every table is named.
	{"touches-unnamed", []substitution{{upkeepCatalog,
		"\treturn slices.ContainsFunc(u.config.Tables, func(m namedtables.Match) bool { return m.Matches(schema, table) })\n",
		"\treturn true || slices.ContainsFunc(u.config.Tables, func(m namedtables.Match) bool { return m.Matches(schema, table) })\n"}}},
	// A population is the table's rows, whatever the index's predicate.
	{"table-rows-scale", []substitution{{upkeepCatalog,
		"\tif index.predicate != \"\" {\n",
		"\tif false && index.predicate != \"\" {\n"}}},
	// A partition's inserts count as its updates.
	{"counts-inserts", []substitution{{upkeepCatalog,
		"coalesce(s.n_tup_upd, 0), coalesce(s.n_tup_del, 0),",
		"coalesce(s.n_tup_upd + s.n_tup_ins, 0), coalesce(s.n_tup_del, 0),"}}},
	// Every graph is due at first sight.
	{"rebuild-new-graph", []substitution{{upkeepWorker,
		"upd: t.upd, del: t.del, dueNow: row.firstSeenOff && !row.optionOwned}",
		"upd: t.upd, del: t.del, dueNow: true}"}}},
	// The disk guard counts the room automatic storage increase could add.
	{"counts-growable", []substitution{{upkeepGuards,
		"\tif r.FreeBytes-r.ReserveBytes < need {\n",
		"\tif r.FreeBytes+r.GrowableBytes-r.ReserveBytes < need {\n"}}},
	// Busy cores are each sample's utilization times the instance's current cores. The server reads
	// its samples from the fixed gauge's file under the test hooks, so the substitution is there.
	{"busy-from-current-cores", []substitution{{fixedGauge,
		"Utilization: s.Utilization, ReservedCores: s.ReservedCores})",
		"Utilization: s.Utilization, ReservedCores: file.CurrentCores})"}}},
	// The cycle's cleanup is judged as a rebuild: the freezing, gauge and load guards refuse it too.
	{"cleanup-takes-rebuild-guards", []substitution{{upkeepWorker,
		"\tinput := GuardInput{Statement: step.Statement, Paused: r.state.paused}\n",
		"\tinput := GuardInput{Statement: StatementRebuild, Paused: r.state.paused, OldestAge: r.oldest.Age, OldestName: r.oldest.Name,\n" +
			"\t\tFreezeThreshold: r.threshold, Reading: r.reading, GaugeErr: r.gaugeErr, Now: u.now(), CPUBar: u.config.CPUBar, StatementCores: 1}\n"}}},
	// The cycle's cleanup vacuum may take parallel workers.
	{"cleanup-parallel", []substitution{{upkeepStatement,
		"`VACUUM (INDEX_CLEANUP ON, PARALLEL 0) `",
		"`VACUUM (INDEX_CLEANUP ON) `"}}},
	// The cycle's cleanup vacuum names no INDEX_CLEANUP, so the table's vacuum_index_cleanup, which
	// the upkeep set off, skips every index: the heap's dead tuples stay as LP_DEAD line pointers
	// whose index entries remain, and n_dead_tup, which counts no LP_DEAD item, still reads near 0.
	{"cleanup-without-index-cleanup", []substitution{{upkeepStatement,
		"`VACUUM (INDEX_CLEANUP ON, PARALLEL 0) `",
		"`VACUUM (PARALLEL 0) `"}}},
	// A rebuild line names no OID it produced.
	{"line-omits-produced-oid", []substitution{{upkeepStatement,
		"\t\tproduced = oidAfter\n",
		"\t\tproduced = \"\"\n"}}},
	// The leftover check drops a leftover while another build runs on its table.
	{"drops-during-build", []substitution{{upkeepLeftover,
		"\t\tbuilding := unknown || slices.Contains(built, l.tableOID)\n",
		"\t\tbuilding := unknown || false && slices.Contains(built, l.tableOID)\n"}}},
	// A maintenance statement takes no key: the try answers held without taking it.
	{"no-maintenance-key", []substitution{{upkeepKey,
		"`select pg_try_advisory_lock($1, 0)`",
		"`select $1::int4 is not null`"}}},
	// The lock watch cancels no maintenance backend.
	{"watch-no-giveway", []substitution{{lockWatch,
		"\t\tif giveWay != nil && !(cancels && backendSignalled) {\n\t\t\tgiveCtx := queryCtx\n",
		"\t\tif false && giveWay != nil && !(cancels && backendSignalled) {\n\t\t\tgiveCtx := queryCtx\n"}}},
	// No pass checks for leftovers.
	{"no-leftover-check", []substitution{{upkeepWorker,
		"\tproceed, remaining, err := u.dropLeftovers(ctx, indexes, recorded)\n",
		"\tproceed, remaining, err := true, map[string]bool(nil), error(nil)\n"}}},
	// Once one graph is rebuilt, the cycle counts every graph rebuilt and goes to its cleanup.
	{"cleanup-after-due-only", []substitution{{upkeepWorker,
		"Rebuilt: slices.Contains(row.rebuilt, graph.qualified())}",
		"Rebuilt: len(row.rebuilt) > 0}"}}},
	// No cycle starts again, however long its cleanup waits.
	{"never-restart-stale", []substitution{{upkeepCycle,
		"\treturn !cleanupStarted && !lastRebuild.IsZero() && now.Sub(lastRebuild) > window\n",
		"\treturn false\n"}}},
	// The cycle takes every valid index of the table, its btree indexes too.
	{"rebuilds-btree", []substitution{{upkeepCatalog,
		" and am.amname = '` + MethodHNSW + `' and i.indisvalid",
		" and i.indisvalid"}}},
	// Both warnings measure from this process's start, not from the record.
	{"warning-age-from-process-start", []substitution{
		{upkeepWorker,
			"const LinePass = \"dispatch: index upkeep pass\"\n",
			"const LinePass = \"dispatch: index upkeep pass\"\n\nvar processStart = time.Now()\n"},
		{upkeepWarnings,
			"!Overdue(*row.cycleDueAt, now, deadline) {",
			"!Overdue(processStart, now, deadline) {"},
		{upkeepWarnings,
			"\"due_at\", row.cycleDueAt.UTC().Format(time.RFC3339Nano), \"deadline\", deadline,",
			"\"due_at\", processStart.UTC().Format(time.RFC3339Nano), \"deadline\", deadline,"},
		{upkeepWarnings,
			"\tif state.firstPassAt != nil {\n\t\tfirst = *state.firstPassAt\n\t}\n",
			"\tfirst = processStart\n"},
	}},
	// A process forgets what held each cycle when it starts.
	{"forgets-hold-reason", []substitution{{upkeepWorker,
		"\tduty.RunLeasedTo(ctx, u.log(), leases, Lease, u.config.Interval, duty.TickAtStart, u.Pass)\n",
		"\t_ = u.exec(ctx, \"forget what held each cycle\", `update public.index_upkeep_tables set held = null`)\n" +
			"\tduty.RunLeasedTo(ctx, u.log(), leases, Lease, u.config.Interval, duty.TickAtStart, u.Pass)\n"}}},
	// The overdue warning cancels the cycle's running statement.
	{"cancels-past-deadline", []substitution{{upkeepWarnings,
		"\t\theld, heldAt, heldReading := heldFields(row.held)\n",
		"\t\t_, _ = u.store.Pool.Exec(ctx, `select pg_catalog.pg_cancel_backend(pid) from pg_catalog.pg_locks\n" +
			"\t\t\twhere locktype = 'advisory' and granted and classid = $1 and objid = 0 and objsubid = 2`, uint32(KeyNamespace))\n" +
			"\t\theld, heldAt, heldReading := heldFields(row.held)\n"}}},
	// A deadlock with a maintenance backend is never tried again: only lock timeouts are. Case g's
	// retired drop runs in the driver, so its control builds the driver from this build too.
	{"retries-lock-timeouts-only", []substitution{{lockDeadlock,
		"\treturn errors.As(err, &deadlock)\n",
		"\treturn false && errors.As(err, &deadlock)\n"}}},
	// A recorded table this server's setting does not name is named by no server at once, whatever
	// another server's stamp says.
	{"resets-named-elsewhere", []substitution{{upkeepNaming,
		"\treturn !u.namedQualified(row.name) && now.Sub(row.namedAt) >= NamedSettle\n",
		"\treturn !u.namedQualified(row.name)\n"}}},
	// No recorded table is ever named by no server, however long no server has stamped it.
	{"never-settles", []substitution{{upkeepNaming,
		"\treturn !u.namedQualified(row.name) && now.Sub(row.namedAt) >= NamedSettle\n",
		"\treturn false\n"}}},
	// The settle is the production stamp's own interval, so a table whose last stamp is a few
	// minutes old is already named by no server.
	{"settle-too-short", []substitution{{upkeepConfig,
		"\tNamedSettle = 10 * time.Minute\n",
		"\tNamedSettle = Interval\n"}}},
	// A process stamps the tables its setting names only at the start of each of its own passes,
	// so a server whose ticks never come first in a pass's period never stamps them.
	{"stamps-only-when-passing", []substitution{
		{upkeepWorker, "\tgo u.stampEvery(ctx, u.config.Interval)\n", ""},
		{upkeepWorker, "func (u *Upkeep) Pass(ctx context.Context) {\n", "func (u *Upkeep) Pass(ctx context.Context) {\n\t_ = u.stamp(ctx)\n"}}},
}

// cycleCopyWrongBuilds are cf-cycle-copy's wrong builds. cycle-skips-smallest is its negative
// control (scripts/e2e/lib/index-upkeep.sh): its cycle leaves out its smallest HNSW index that the
// retired-index list does not name. Each pass skips the smallest graph the cycle has not rebuilt,
// so the cycle rebuilds the others from the second smallest up and, with that graph alone left,
// starts the cleanup, whose completion ends the cycle with it never rebuilt: cycle_within_limit
// fails naming it. cleanup-first runs the cleanup before the rebuilds. With nothing rebuilt it
// starts the cleanup, whose completion ends the cycle, so no graph is rebuilt; the run records its
// cycle as a measurement of the cleanup on graphs not yet rebuilt, not as a control.
var cycleCopyWrongBuilds = []wrongBuild{
	{"cycle-skips-smallest", []substitution{
		{upkeepCycle,
			"\tvar next *IndexState\n",
			"\tvar smallest *IndexState\n" +
				"\tfor i := range indexes {\n" +
				"\t\tindex := &indexes[i]\n" +
				"\t\tif index.Method == MethodHNSW && !index.Rebuilt && (smallest == nil || index.Size < smallest.Size ||\n" +
				"\t\t\tindex.Size == smallest.Size && index.Name < smallest.Name) {\n" +
				"\t\t\tsmallest = index\n" +
				"\t\t}\n" +
				"\t}\n" +
				"\tvar next *IndexState\n"},
		{upkeepCycle,
			"\t\tif index.Method != MethodHNSW || index.Rebuilt {\n",
			"\t\tif index.Method != MethodHNSW || index.Rebuilt || index == smallest {\n"}}},
	{"cleanup-first", []substitution{{upkeepCycle,
		"\tvar next *IndexState\n",
		"\trebuiltAny := false\n" +
			"\tfor _, index := range indexes {\n" +
			"\t\trebuiltAny = rebuiltAny || index.Rebuilt\n" +
			"\t}\n" +
			"\tif !rebuiltAny {\n" +
			"\t\tstep.Statement, step.Target = StatementCleanup, table.Name\n" +
			"\t\treturn step\n" +
			"\t}\n" +
			"\tvar next *IndexState\n"}}},
}

// checks names the check each wrong build belongs to.
var checks = []struct {
	check  string
	builds []wrongBuild
}{{"cf-rebuild", rebuildWrongBuilds}, {"cf-cycle-copy", cycleCopyWrongBuilds}, {"cf-want", wantBuilds()}}

type mutantFile struct {
	SourceSHA256 string `json:"source_sha256"`
	MutantSHA256 string `json:"mutant_sha256"`
	Path         string `json:"path"`
}

type mutantIdentity struct {
	Check   string                `json:"check"`
	Files   map[string]mutantFile `json:"files"`
	Overlay string                `json:"overlay"`
}

// writeMutants writes each wrong build's changed files and its overlay under output/<name>/, and
// identities.json with its check and each file's SHA-256 before and after. Every substitution is
// checked before the first directory is created, and an existing directory of a wrong build is
// refused rather than overwritten.
func writeMutants(root, output string) error {
	root, err := resolved(root)
	if err != nil {
		return err
	}
	sources := map[string]string{}
	type built struct {
		name, check string
		files       map[string]string // file -> its text with every substitution of the build applied
	}
	var builds []built
	for _, c := range checks {
		for _, w := range c.builds {
			b := built{name: w.name, check: c.check, files: map[string]string{}}
			for _, s := range w.changes {
				text, ok := b.files[s.file]
				if !ok {
					if text, ok = sources[s.file]; !ok {
						data, err := os.ReadFile(filepath.Join(root, "packages/envoy/internal", s.file))
						if err != nil {
							return err
						}
						text = string(data)
						sources[s.file] = text
					}
				}
				if n := strings.Count(text, s.old); n != 1 {
					return fmt.Errorf("%s: %d substitution sites for %q in %s, not one", w.name, n, s.old, s.file)
				}
				b.files[s.file] = strings.Replace(text, s.old, s.replacement, 1)
			}
			builds = append(builds, b)
		}
	}
	if err := os.MkdirAll(output, 0700); err != nil {
		return err
	}
	if output, err = resolved(output); err != nil {
		return err
	}
	identities := make(map[string]mutantIdentity, len(builds))
	for _, b := range builds {
		directory := filepath.Join(output, b.name)
		if err := os.Mkdir(directory, 0700); err != nil {
			return fmt.Errorf("create wrong build %s: %w", b.name, err)
		}
		replace := map[string]string{}
		identity := mutantIdentity{Check: b.check, Files: map[string]mutantFile{}}
		for file, text := range b.files {
			changed := filepath.Join(directory, filepath.Base(file))
			if err := os.WriteFile(changed, []byte(text), 0600); err != nil {
				return err
			}
			replace[filepath.Join(root, "packages/envoy/internal", file)] = changed
			identity.Files[file] = mutantFile{SourceSHA256: digest(sources[file]), MutantSHA256: digest(text), Path: changed}
		}
		identity.Overlay = filepath.Join(directory, "overlay.json")
		if _, err := writeJSON(identity.Overlay, map[string]map[string]string{"Replace": replace}); err != nil {
			return err
		}
		identities[b.name] = identity
	}
	_, err = writeJSON(filepath.Join(output, "identities.json"), identities)
	return err
}

// resolved is path made absolute with its symbolic links followed, as go build -overlay matches
// the files it replaces.
func resolved(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

func digest(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}
