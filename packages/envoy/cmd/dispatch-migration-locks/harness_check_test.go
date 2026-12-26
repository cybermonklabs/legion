package main

import (
	"bytes"
	"cmp"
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

const (
	proofMinBudget         = 25 * time.Second
	proofIndexBuildTimeout = time.Second
	proofMaxBound          = 10 * time.Second
	maxConcurrentProofs    = 6
)

var timedRuns sync.Mutex

type checker struct {
	applyBinary      string
	runnerTimeout    time.Duration
	productionBudget bool
	list             everyPageList
	server           *server
	scratch          string
	share, shares    int

	mu  sync.Mutex
	out io.Writer
}

func (c *checker) on(s *server) *checker {
	return &checker{applyBinary: c.applyBinary, runnerTimeout: c.runnerTimeout, productionBudget: c.productionBudget, list: c.list,
		server: s, scratch: c.scratch, share: c.share, shares: c.shares, out: c}
}

func (c *checker) Write(text []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.out.Write(text)
}

func (c *checker) say(format string, args ...any) {
	fmt.Fprintf(c, format+"\n", args...)
}

func (c *checker) sayReport(r report) {
	var text bytes.Buffer
	r.write(&text)
	_, _ = text.WriteTo(c)
}

func (c *checker) timedRun(ctx context.Context, t *target, o runOptions) runResult {
	if c.runnerTimeout != pgmigrate.LockTimeout {
		o.LockingTimeoutForTest = c.runnerTimeout
	}
	prefix, err := c.prefixOf(ctx, t)
	if err != nil {
		return unstartedRun(o, err)
	}
	waiting := time.Now()
	timedRuns.Lock()
	defer timedRuns.Unlock()
	waited := time.Since(waiting)
	result := c.runFrom(ctx, t, prefix, o)
	result.Stages = append(result.Stages, "timed-run queue "+waited.Round(time.Millisecond).String())
	return result
}

const splitRemedy = "remedy: split the change, so that fewer migrations share this target's time"

func (c *checker) judgeChange(ctx context.Context, ch change) (passed bool, err error) {
	if len(ch.Added) == 0 {
		c.say("no forward migration added to the base's %d", len(ch.BaseMigrations))
		return true, nil
	}
	shares, last := max(c.shares, 1), -1
	unjudged := map[string]bool{}
	for i, m := range ch.Added {
		c.say("added %s (version %d), for target %d of %d", m.Name, m.Version, i%shares+1, shares)
		if i%shares == c.share {
			last = i
			unjudged[m.Name] = true
		}
	}
	if last < 0 {
		c.say("no added migration is for this target, %d of %d", c.share+1, shares)
		return true, nil
	}
	var mu sync.Mutex
	unapplied := ""
	defer func() {
		why := cmp.Or(err, context.Cause(ctx), fmt.Errorf("%s, an added migration before it, did not apply", unapplied))
		for _, m := range ch.Added {
			switch {
			case !unjudged[m.Name]:
				continue
			case ctx.Err() != nil:
				c.say("NOT JUDGED %s: %v; %s", m.Name, why, splitRemedy)
			default:
				c.say("NOT JUDGED %s: %v", m.Name, why)
			}
			passed = false
		}
	}()
	base, err := c.buildBase(ctx, ch.Base, ch.BaseMigrations)
	if err != nil {
		return false, err
	}
	targets, unapplied, err := c.startingSchemas(ctx, base, ch, last)
	if err != nil && unapplied == "" {
		return false, err
	}
	passed = err == nil
	if err != nil {
		c.say("starting-schema setup failed: %v", err)
		c.say("first unrecorded migration in the setup batch: %s; this does not identify the failing SQL", unapplied)
		err = nil
	}
	for _, t := range targets {
		if t.Migration.Baseline != nil {
			unjudged[t.Migration.Name] = false
		}
	}
	if _, err := c.server.freeze(ctx); err != nil {
		return false, fmt.Errorf("stop the setup's cluster before judging: %w", err)
	}
	var finishing sync.WaitGroup
	for _, t := range targets {
		if t.Migration.Baseline != nil {
			continue
		}
		g := c.startJudging(ctx, t)
		finishing.Go(func() {
			c.runTables(ctx, g)
			result := g.finish()
			if ctx.Err() != nil {
				return
			}
			c.sayReport(result.Report)
			mu.Lock()
			defer mu.Unlock()
			unjudged[g.target.Migration.Name] = false
			passed = passed && result.Report.passed()
		})
	}
	finishing.Wait()
	return passed, nil
}

func (c *checker) startingSchemas(ctx context.Context, database string, ch change, last int) (targets []*target, unapplied string, err error) {
	started := time.Now()
	var stops, prefixes, batches time.Duration
	defer func() {
		c.say("starting-schema stages: clean cluster stops %s; prefix files %s; cluster starts and setup children %s",
			stops.Round(time.Millisecond), prefixes.Round(time.Millisecond), batches.Round(time.Millisecond))
	}()
	stageAt := time.Now()
	set := maps.Clone(ch.Base)
	progressSet, err := writeSet(c.scratch, "progress", set)
	if err != nil {
		return nil, "", err
	}
	prefixes += time.Since(stageAt)
	pending := 0
	for i, m := range ch.Added[:last+1] {
		if ctx.Err() != nil {
			return targets, "", context.Cause(ctx)
		}
		assigned := i%max(c.shares, 1) == c.share
		if assigned || m.Baseline != nil {
			stageAt = time.Now()
			first, err := c.applySetupBatch(ctx, database, progressSet, ch, pending, i)
			batches += time.Since(stageAt)
			if err != nil {
				return targets, first, err
			}
			pending = i
		}
		file := "migrations/" + m.Name
		stageAt = time.Now()
		data := []byte(m.SQL)
		set[file] = &fstest.MapFile{Data: data}
		if err := os.WriteFile(filepath.Join(progressSet, filepath.FromSlash(file)), data, 0o644); err != nil {
			return targets, "", err
		}
		prefixes += time.Since(stageAt)
		if assigned && m.Baseline == nil {
			stageAt = time.Now()
			dir, err := writeSet(c.scratch, fmt.Sprintf("set-%d", i+1), set)
			if err != nil {
				return targets, "", err
			}
			prefixes += time.Since(stageAt)
			t := &target{Migration: m, Set: dir, Template: database}
			t.Unreadable = c.readTarget(ctx, t)
			stageAt = time.Now()
			if t.Prefix, err = c.server.freeze(ctx); err != nil {
				return targets, "", err
			}
			stops += time.Since(stageAt)
			targets = append(targets, t)
			if i == last {
				break
			}
		}
		if m.Baseline != nil {
			stageAt = time.Now()
			if _, err := c.applySetupBatch(ctx, database, progressSet, ch, i, i+1); err != nil {
				return nil, "", fmt.Errorf("the added baseline %s was not recorded: %w", m.Name, err)
			}
			batches += time.Since(stageAt)
			pending = i + 1
			c.say("recorded %s, not judged: it is a baseline, and a database that records a version only records it", m.Name)
			if assigned {
				targets = append(targets, &target{Migration: m})
			}
		}
	}
	c.say("built the schemas that %d of the %d added migrations start from in %s", len(targets), len(ch.Added), time.Since(started).Round(time.Millisecond))
	return targets, "", nil
}

func (c *checker) applySetupBatch(ctx context.Context, database, set string, ch change, from, to int) (string, error) {
	if from == to {
		return "", nil
	}
	run, err := c.applyOnce(ctx, database, set, "progress "+ch.Added[from].Name+" through "+ch.Added[to-1].Name)
	if err != nil {
		if run.Error != "" {
			err = errors.Join(err, errors.New(run.Error))
		}
		return "", err
	}
	if run.Exit == 0 {
		return "", nil
	}
	failure := errors.New(run.Error)
	if !strings.HasPrefix(run.Error, "apply migration ") {
		return "", failure
	}
	conn, err := c.server.connect(ctx, database)
	if err != nil {
		return "", failure
	}
	defer conn.Close(context.WithoutCancel(ctx))
	recorded, err := pgmigrate.ReadRecorded(ctx, conn, versionTable)
	if err != nil || ctx.Err() != nil {
		return "", failure
	}
	check := pgmigrate.CheckRecorded(slices.Concat(ch.BaseMigrations, ch.Added[:to]), recorded)
	if !check.OK() || len(check.Backfills) != 0 || slices.ContainsFunc(recorded, func(row pgmigrate.Recorded) bool { return row.Applied == "" }) {
		return "", failure
	}
	for _, name := range check.Pending {
		if !slices.ContainsFunc(ch.Added[from:to], func(m pgmigrate.Migration) bool { return m.Name == name }) {
			return "", failure
		}
	}
	first := ""
	for _, m := range ch.Added[from:to] {
		committed := slices.ContainsFunc(recorded, func(row pgmigrate.Recorded) bool { return row.Version == m.Version })
		if !committed && first == "" {
			first = m.Name
		} else if committed && first != "" {
			return "", failure
		}
	}
	return first, failure
}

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

func (c *checker) buildBase(ctx context.Context, set fstest.MapFS, migrations []pgmigrate.Migration) (string, error) {
	started := time.Now()
	template := c.server.nextName("base")
	if err := c.server.create(ctx, template, ""); err != nil {
		return "", err
	}
	dir, err := writeSet(c.scratch, "base", set)
	if err != nil {
		return "", err
	}
	plan := pgmigrate.PlanRun(migrations, nil, func(int) bool { return true })
	ran := map[int]bool{}
	if plan.Baseline != nil {
		ran[plan.Baseline.Version] = true
		c.say("setup %s: applied, the base's baseline", plan.Baseline.Name)
	}
	for _, m := range plan.Steps {
		ran[m.Version] = true
	}
	for _, m := range migrations {
		switch {
		case plan.Baseline != nil && m.Version == plan.Baseline.Version:
		case ran[m.Version]:
			c.say("setup %s: applied", m.Name)
		default:
			c.say("setup %s: covered by the base's baseline", m.Name)
		}
	}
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
	if err := conn.QueryRow(ctx, "select pg_catalog.count(*) from "+versionTable).Scan(&recorded); err != nil {
		return "", fmt.Errorf("read the base's version table: %w", err)
	}
	if recorded != len(migrations) {
		return "", fmt.Errorf("the base's setup recorded %d versions, want its %d migrations", recorded, len(migrations))
	}
	c.say("setup brought an empty database to the base's %d migrations in %s; none of their locks is judged", len(migrations), time.Since(started).Round(time.Millisecond))
	return template, nil
}

func (c *checker) applyOnce(ctx context.Context, database, set, label string) (childRun, error) {
	ch, err := c.startChild(ctx, label, database, c.server.nextName("a"), set, runOptions{})
	if err != nil {
		return childRun{}, err
	}
	<-ch.done
	return ch.run, ctx.Err()
}

func staticTimeout(m pgmigrate.Migration, runner time.Duration) time.Duration {
	if m.NonTransactional {
		return pgmigrate.IndexBuildLockTimeout
	}
	return runner
}

type migrationResult struct {
	Report    report
	Selection selection
	Runs      []runResult
}

type judging struct {
	target  *target
	mu      sync.Mutex
	result  migrationResult
	facts   judgement
	proving sync.WaitGroup
}

func (g *judging) record(r runResult) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.result.Runs = append(g.result.Runs, r)
	if !r.Options.ExpectRetries {
		g.facts.Transactions = append(g.facts.Transactions, r.Transactions...)
		g.facts.Probes = append(g.facts.Probes, r.Probes...)
	}
	g.facts.Failures = append(g.facts.Failures, r.Failures...)
	g.facts.Evidence = append(g.facts.Evidence, runLines(r)...)
}

func (g *judging) fail(err error) *judging {
	g.facts.Failures = append(g.facts.Failures, err.Error())
	return g
}

func (g *judging) finish() migrationResult {
	g.proving.Wait()
	g.result.Report = judge(g.facts)
	return g.result
}

func (c *checker) startJudging(ctx context.Context, t *target) *judging {
	g := &judging{target: t, facts: judgement{Migration: t.Migration.Name, RunnerTimeout: c.runnerTimeout, List: c.list}}
	if t.Prefix == nil {
		t.Unreadable = c.readTarget(ctx, t)
	}
	if t.Unreadable != nil {
		return g.fail(t.Unreadable)
	}
	g.facts.Statements = t.Statements
	g.facts.Catalog = t.Catalog
	if refusal := refusedBound(t); refusal != "" {
		g.facts.Refusals = append(g.facts.Refusals, refusal)
		g.result.Selection = selectRelations(t.Statements, nil, t.Catalog)
		g.facts.Kept = g.result.Selection.names()
		g.facts.Evidence = append(g.facts.Evidence, g.result.Selection.Lines...)
		return g
	}
	var err error
	if t.Prefix, err = c.prefixOf(ctx, t); err != nil {
		return g.fail(err)
	}
	g.record(c.timedRun(ctx, t, runOptions{Kind: "discovery"}))
	if len(g.facts.Failures) > 0 {
		return g
	}
	g.result.Selection = selectRelations(t.Statements, observedRelations(g.result.Runs[0], t.Catalog), t.Catalog)
	g.facts.Kept = g.result.Selection.names()
	g.facts.Evidence = append(g.facts.Evidence, g.result.Selection.Lines...)
	soFar := judge(g.facts)
	for _, v := range soFar.verdicts() {
		for _, d := range v.Verdict.Failures {
			c.say("already failed %s %s: %s %s: %s", t.Migration.Name, v.Rule, d.Relation, d.Mode, d.Detail)
		}
	}
	proof, note, err := c.proofOptions(t, g.result)
	switch {
	case err != nil:
		return g.fail(err)
	case note != "":
		g.facts.Evidence = append(g.facts.Evidence, note)
	}
	if proof == nil {
		return g
	}
	g.proving.Go(func() {
		g.record(c.run(ctx, t, *proof))
	})
	return g
}

func (c *checker) runTables(ctx context.Context, g *judging) {
	if len(g.facts.Refusals) != 0 {
		return
	}
	for _, table := range g.result.Selection.Kept {
		g.record(c.timedRun(ctx, g.target, runOptions{Kind: "holder", Relation: table, Holders: []string{holdRead, holdWrite}, Probes: true, Policy: releaseAfterAttempt}))
		g.record(c.timedRun(ctx, g.target, runOptions{Kind: "unheld", Relation: table, Probes: true}))
	}
}

func (c *checker) readTarget(ctx context.Context, t *target) (err error) {
	reading := time.Now()
	defer func() {
		c.say("read target %s: statements and catalog in %s; error %v", t.Migration.Name, time.Since(reading).Round(time.Millisecond), err)
	}()
	release, err := c.server.hold(ctx)
	if err != nil {
		return err
	}
	defer release()
	conn, err := c.server.dial(ctx, t.Template, "application_name="+c.server.prefix+"_reader")
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if t.Statements, err = pgmigrate.StatementLocks(ctx, conn, t.Migration.SQL, staticTimeout(t.Migration, c.runnerTimeout)); err != nil {
		return fmt.Errorf("the typed reader cannot read the migration's statements: %w", err)
	}
	if t.Catalog, err = readCatalog(ctx, conn); err != nil {
		return err
	}
	if drop := t.concurrentDrop(); drop.Name != "" && !drop.Absent {
		index, ok := t.Catalog.byName[drop.Name]
		if !ok || index.Kind != "i" {
			return fmt.Errorf("the concurrent-drop target %s is not an existing ordinary index in the template catalog", drop.Name)
		}
		t.Dropped = index
	}
	if t.Migration.NonTransactional && t.concurrentDrop().Name == "" {
		if t.PreservedBuild, err = readPreservedBuild(ctx, conn, t.Migration.SQL); err != nil {
			return err
		}
	}
	t.VersionModes = map[string]bool{}
	for _, s := range t.Statements {
		for _, r := range s.Requests {
			if relation, ok := t.Catalog.relation(r.Relation); ok && relation.isVersionTable() && !r.Inactive {
				t.VersionModes[r.Mode] = true
			}
		}
	}
	return nil
}

func proofBudget(t *target) time.Duration {
	var longest time.Duration
	if !t.Migration.NonTransactional {
		for _, s := range t.Statements {
			for _, r := range s.Requests {
				if !r.Inactive && r.Timeout.Known {
					longest = max(longest, r.Timeout.Duration)
				}
			}
		}
	}
	return max(proofMinBudget, 3*longest+10*time.Second)
}

func refusedBound(t *target) string {
	if t.Migration.NonTransactional {
		return ""
	}
	for _, s := range t.Statements {
		for _, r := range s.Requests {
			if r.Inactive {
				continue
			}
			bound := fmt.Sprintf("a lock_timeout of %s", r.Timeout.Duration)
			switch {
			case !r.Timeout.Known:
				bound = fmt.Sprintf("an unknown lock_timeout (%s)", r.Timeout.Reason)
			case r.Timeout.Duration == 0:
				bound += ", which is no bound,"
			case r.Timeout.Duration <= proofMaxBound:
				continue
			}
			return fmt.Sprintf("the statement %q requests %s on %s under %s, and the retry proof fits CI's limit for one test only under a known bound of %s or less; remedy: a lock_timeout of %[5]s or less, set in the migration before the statement",
				firstLineOf(s.Text), modeName(r.Mode), r.Relation, bound, proofMaxBound)
		}
	}
	for _, s := range t.Statements {
		for _, timeout := range s.TimeoutChanges {
			if !timeout.Known && timeout.Explicit {
				return fmt.Sprintf("the statement %q explicitly sets an unknown lock_timeout (%s), so the proof cannot establish its limit of %s; remedy: a lock_timeout of %[3]s or less, set explicitly in the migration",
					firstLineOf(s.Text), timeout.Reason, proofMaxBound)
			}
			if timeout.Known && (timeout.Duration == 0 || timeout.Duration > proofMaxBound) {
				return fmt.Sprintf("the statement %q sets a lock_timeout of %s, above the proof's limit of %s; remedy: a lock_timeout of %[3]s or less",
					firstLineOf(s.Text), timeout.Duration, proofMaxBound)
			}
		}
	}
	return ""
}

func observedRelations(discovery runResult, cat catalog) map[string]bool {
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
	return observed
}

func (c *checker) proofOptions(t *target, result migrationResult) (*runOptions, string, error) {
	proof := runOptions{Kind: "retry proof", ExpectRetries: true}
	if !c.productionBudget {
		proof.RetryBudget = proofBudget(t)
	}
	kept := result.Selection.Kept
	if t.Migration.NonTransactional {
		proof.IndexBuildTimeout, proof.ExpectPhase = proofIndexBuildTimeout, phaseIndexBuild
		drop := t.concurrentDrop()
		if drop.Name != "" {
			proof.ExpectPhase = phaseConcurrentDrop
		}
		if t.PreservedBuild != nil {
			proof.Relation, proof.Holders = t.Catalog.byOID[t.PreservedBuild.Table.OID], []string{holdAccessExclusive}
			return &proof, "", nil
		}
		if !drop.Absent {
			proof.Holders = []string{holdRead, holdWrite}
			if drop.Name != "" {
				proof.Relation, _ = t.Catalog.owner(t.Dropped.OID)
			} else {
				proof.Relation = concurrentBuildTable(t)
			}
			if proof.Relation.OID == 0 {
				return nil, "", fmt.Errorf("retry proof: the concurrent statement names no existing table to hold")
			}
			if proof.Relation.Kind == "m" && drop.Name == "" {
				proof.Holders = []string{holdAccessExclusive}
			}
			return &proof, "", nil
		}
	} else {
		if relation := pairBlocked(t, result); relation.OID != 0 {
			proof.Relation, proof.Holders = relation, []string{holdRead, holdWrite}
			return &proof, "", nil
		}
		if index, ok := renamedIndex(t, result.Runs); ok {
			proof.Relation, proof.Holders, proof.ExpectPhase = index, []string{holdCatalogRow}, phaseSQL
			return &proof, "", nil
		}
	}
	if len(kept) == 0 {
		return nil, "no retry proof: the migration touches no existing relation, so no lock can block it", nil
	}
	proof.Holders = []string{holdAccessExclusive}
	for _, run := range result.Runs {
		if run.Options.Kind != "discovery" {
			continue
		}
		var actual []relationInfo
		for _, relation := range kept {
			if slices.ContainsFunc(run.Transactions, func(tx observedTransaction) bool {
				return slices.ContainsFunc(tx.Locks, func(lock observedLock) bool {
					return lock.Granted && lock.Relation == relation.Name
				})
			}) {
				actual = append(actual, relation)
			}
		}
		if proof.Relation = retryBlocker(t, actual, observedRequests(run.Transactions)); proof.Relation.OID != 0 {
			return &proof, "", nil
		}
	}
	if proof.Relation = retryBlocker(t, kept, requestedRelations(t)); proof.Relation.OID == 0 {
		return nil, "", fmt.Errorf("retry proof: the migration touches existing relations, but none that a session can hold without blocking the runner's own work on %s", versionTable)
	}
	return &proof, "", nil
}

func concurrentBuildTable(t *target) relationInfo {
	for _, s := range t.Statements {
		for _, r := range s.Requests {
			if !r.Created && !r.Inactive && r.Mode == "ShareUpdateExclusiveLock" {
				if table, ok := t.Catalog.ownerByName(r.Relation); ok {
					return table
				}
			}
		}
	}
	return relationInfo{}
}

func pairBlocked(t *target, result migrationResult) relationInfo {
	if len(result.Runs) == 0 {
		return relationInfo{}
	}
	for _, kept := range result.Selection.Kept {
		if _, ok := holderStatement(holdWrite, kept); !ok || kept.isVersionTable() {
			continue
		}
		for _, tx := range result.Runs[0].Transactions {
			if slices.ContainsFunc(tx.Locks, func(l observedLock) bool {
				return l.Relation == kept.Name && l.Object == "" && l.Granted && shareOrStronger(l.Mode)
			}) {
				return kept
			}
		}
	}
	return relationInfo{}
}

func observedRequests(transactions []observedTransaction) map[string]bool {
	requested := map[string]bool{}
	for _, tx := range transactions {
		for _, lock := range tx.Locks {
			if lock.Granted {
				requested[cmp.Or(lock.Object, lock.Relation)] = true
			}
		}
	}
	return requested
}

func requestedRelations(t *target) map[string]bool {
	requested := map[string]bool{}
	for _, statement := range t.Statements {
		for _, request := range statement.Requests {
			if !request.Created {
				requested[request.Relation] = true
			}
		}
	}
	return requested
}

func retryBlocker(t *target, touched []relationInfo, requested map[string]bool) relationInfo {
	for _, statement := range t.Statements {
		for _, request := range statement.Requests {
			sequence, ok := t.Catalog.byName[request.Relation]
			if !ok || request.Created || request.Inactive || !requested[request.Relation] || sequence.Kind != "S" || sequence.Parent == 0 {
				continue
			}
			if !slices.ContainsFunc(touched, func(relation relationInfo) bool {
				return relation.OID == sequence.OID || relation.OID == sequence.Parent
			}) {
				continue
			}
			owner, ok := t.Catalog.owner(sequence.OID)
			if !ok || owner.isVersionTable() {
				continue
			}
			if !requested[owner.Name] {
				return sequence
			}
		}
	}
	direct := map[string]bool{}
	for _, statement := range t.Statements {
		for _, request := range statement.Requests {
			if request.Direct && !request.Created && !request.Inactive {
				if relation, ok := t.Catalog.ownerByName(request.Relation); ok {
					direct[relation.Name] = true
				}
			}
		}
	}
	for _, directOnly := range []bool{true, false} {
		for _, kinds := range []string{"rpfv", "m", "S"} {
			for _, relation := range touched {
				if !relation.isVersionTable() && (!directOnly || direct[relation.Name]) && strings.Contains(kinds, relation.Kind) {
					return relation
				}
			}
		}
	}
	return relationInfo{}
}

func renamedIndex(t *target, runs []runResult) (relationInfo, bool) {
	tables := map[string]bool{}
	for _, s := range t.Statements {
		if s.Kind != "RenameStmt" {
			continue
		}
		for _, r := range s.Requests {
			if !r.Created && !r.Inactive && r.Mode == "ShareUpdateExclusiveLock" {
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

const runTime = "2006-01-02T15:04:05.000000Z"

func runLines(r runResult) []string {
	timed := "timed run"
	if r.Options.ExpectRetries {
		timed = "untimed run"
	}
	lines := []string{fmt.Sprintf("%s %s: from %s to %s", timed, r.Options.label(), r.Started.UTC().Format(runTime), r.Ended.UTC().Format(runTime))}
	for _, child := range r.Children {
		line := fmt.Sprintf("run %s: child %s (application %s) under %s exited %d; elapsed wall time %s",
			r.Options.label(), child.Label, child.Application, child.settings(), child.Exit, child.Elapsed.Round(time.Millisecond))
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
		if child.ObservationError != "" {
			lines = append(lines, fmt.Sprintf("run %s: child %s ownership observation error: %s", r.Options.label(), child.Label, child.ObservationError))
		}
	}
	lines = append(lines, fmt.Sprintf("run %s: %d observations, %d transactions, %d probes", r.Options.label(), r.Polls, len(r.Transactions), len(r.Probes)))
	if len(r.Stages) > 0 {
		lines = append(lines, fmt.Sprintf("run %s: stages %s", r.Options.label(), strings.Join(r.Stages, "; ")))
	}
	return append(lines, r.Notes...)
}
