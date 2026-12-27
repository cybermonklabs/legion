package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const splitRemedy = "split the change into pull requests that add fewer migrations"

var timedRuns sync.Mutex

type interval struct {
	Name       string
	Began, End time.Time
}

type checker struct {
	postgres       *postgres
	out            io.Writer
	share          int
	shares         int
	runs           []interval
	holdStatements func(savedRelation) []string
}

func (k *checker) holdersFor(r savedRelation) []string {
	if k.holdStatements != nil {
		return k.holdStatements(r)
	}
	return holdStatements(r)
}

func (k *checker) logf(format string, args ...any) { fmt.Fprintf(k.out, format+"\n", args...) }

func (k *checker) timed(name string, run func() error) error {
	timedRuns.Lock()
	defer timedRuns.Unlock()
	began := time.Now()
	err := run()
	ended := time.Now()
	k.runs = append(k.runs, interval{Name: name, Began: began, End: ended})
	k.logf("timed run=%q from=%s to=%s", name, began.UTC().Format(time.RFC3339Nano), ended.UTC().Format(time.RFC3339Nano))
	return err
}

func assigned(added, share, shares int) []int {
	var positions []int
	for i := share; i < added; i += shares {
		positions = append(positions, i)
	}
	return positions
}

func (k *checker) check(ctx context.Context, ch change) (bool, error) {
	if len(ch.added) == 0 {
		k.logf("no added migrations: the change adds none to the base's %d", len(ch.baseMigrations))
		return true, nil
	}
	positions := assigned(len(ch.added), k.share, k.shares)
	k.logf("the change adds %d migrations; share %d of %d judges %d of them", len(ch.added), k.share+1, k.shares, len(positions))
	if len(positions) == 0 {
		return true, nil
	}
	prefixes, stopped := k.buildPrefixes(ctx, ch, positions)
	defer func() {
		for _, snapshot := range prefixes {
			_ = os.RemoveAll(snapshot)
		}
	}()
	passed := true
	for _, i := range positions {
		m := ch.added[i]
		if cause := context.Cause(ctx); cause != nil {
			k.logf("NOT JUDGED %s: this target's time ended (%v); %s", m.Name, cause, splitRemedy)
			passed = false
			continue
		}
		snapshot, built := prefixes[i]
		switch {
		case !built && (m.Baseline == nil || stopped != nil):
			k.logf("NOT JUDGED %s: %v", m.Name, stopped)
			passed = false
		case m.Baseline != nil:
			k.logf("recorded %s, not judged: a baseline's statements run on no database that records a version", m.Name)
		default:
			judged, err := k.judgeAdded(ctx, ch, i, snapshot)
			if err != nil {
				k.logf("NOT JUDGED %s: this target's time ended (%v); %s", m.Name, err, splitRemedy)
			}
			passed = passed && judged && err == nil
			_ = os.RemoveAll(snapshot)
		}
	}
	return passed, nil
}

func (k *checker) logUnjudged(ch change, cause error) {
	positions := assigned(len(ch.added), k.share, k.shares)
	k.logf("the change adds %d migrations; share %d of %d judges %d of them", len(ch.added), k.share+1, k.shares, len(positions))
	for _, i := range positions {
		k.logf("NOT JUDGED %s: this target's time ended (%v); %s", ch.added[i].Name, cause, splitRemedy)
	}
}

func changesSessionDefaults(sql string) bool {
	lower := strings.ToLower(sql)
	return strings.Contains(lower, "alter") &&
		(strings.Contains(lower, "role") || strings.Contains(lower, "user") ||
			strings.Contains(lower, "database") || strings.Contains(lower, "system"))
}

func (k *checker) buildPrefixes(ctx context.Context, ch change, assigned []int) (prefixes map[int]string, stopped error) {
	prefixes = map[int]string{}
	c, err := k.postgres.copyOf(ctx, k.postgres.seed)
	if err != nil {
		return prefixes, err
	}
	defer func() {
		if c != nil {
			stopped = errors.Join(stopped, c.discard())
		}
	}()
	if err := k.applyBase(ctx, c, ch); err != nil {
		return prefixes, err
	}
	last := assigned[len(assigned)-1]
	for i := 0; i <= last; {
		m := ch.added[i]
		if m.Baseline == nil && slices.Contains(assigned, i) {
			if err := c.stop(); err != nil {
				return prefixes, err
			}
			prefixes[i], c = c.data, nil
			if i == last {
				break
			}
			if c, err = k.postgres.copyOf(ctx, prefixes[i]); err != nil {
				return prefixes, err
			}
		}
		end := i
		for end < last && !changesSessionDefaults(ch.added[end].SQL) {
			next := end + 1
			if ch.added[next].Baseline == nil && slices.Contains(assigned, next) {
				break
			}
			end = next
		}
		set, migrations, err := ch.prefix(end + 1)
		if err != nil {
			return prefixes, fmt.Errorf("load the prefix through %s: %w", ch.added[end].Name, err)
		}
		if err := applySetup(ctx, c, set, migrations); err != nil {
			failed := ch.added[end]
			if recorded, readErr := pgmigrate.ReadRecorded(ctx, c.admin, versionTable); readErr == nil {
				seen := make(map[int]bool, len(recorded))
				for _, row := range recorded {
					seen[row.Version] = true
				}
				for j := i; j <= end; j++ {
					if !seen[ch.added[j].Version] {
						failed = ch.added[j]
						break
					}
				}
			}
			return prefixes, fmt.Errorf("%s did not apply as the setup of the migrations after it: %w", failed.Name, err)
		}
		for j := i; j <= end; j++ {
			k.logf("setup %s: applied before the migrations after it, which is no verdict of it", ch.added[j].Name)
		}
		i = end + 1
	}
	return prefixes, nil
}

func (k *checker) applyBase(ctx context.Context, c *cluster, ch change) error {
	if err := applySetup(ctx, c, ch.base, ch.baseMigrations); err != nil {
		return fmt.Errorf("apply the base's migrations: %w", err)
	}
	plan := pgmigrate.PlanRun(ch.baseMigrations, nil, pgmigrate.Through(math.MaxInt))
	covered := map[int]bool{}
	if plan.Baseline != nil {
		k.logf("setup base %s: applied, the base's baseline", plan.Baseline.Name)
		for _, c := range plan.Baseline.Baseline.Covers {
			covered[c.Version] = true
		}
	}
	for _, m := range ch.baseMigrations {
		switch {
		case plan.Baseline != nil && m.Version == plan.Baseline.Version:
		case covered[m.Version] || m.Baseline != nil:
			k.logf("setup base %s: covered by the base's baseline", m.Name)
		default:
			k.logf("setup base %s: applied", m.Name)
		}
	}
	return nil
}

func (k *checker) judgeAdded(ctx context.Context, ch change, i int, snapshot string) (bool, error) {
	m := ch.added[i]
	set, through, err := ch.prefix(i + 1)
	if err != nil {
		k.logf("migration=%s verdict=%s reason=incomplete lock observation: load its prefix: %v", m.Name, statusFail, err)
		return false, nil
	}
	t := target{migration: m, set: set, through: through}
	t.before = slices.DeleteFunc(slices.Clone(through), func(p pgmigrate.Migration) bool { return p.Version == m.Version })
	r, err := k.judge(ctx, snapshot, t)
	if cause := context.Cause(ctx); cause != nil {
		return false, cause
	}
	if err != nil {
		k.logf("migration=%s rule=supported-form verdict=%s\nreason: %v", m.Name, statusFail, err)
		return false, nil
	}
	r.write(k.out)
	return r.passed(), nil
}

func (k *checker) judge(ctx context.Context, snapshot string, t target) (report, error) {
	if err := checkMigrationForm(t.migration); err != nil {
		return report{}, err
	}
	var facts migrationFacts
	var catalog savedCatalog
	var refused *guardRefusal
	err := k.onCopy(ctx, snapshot, func(c *cluster) error {
		return k.timed(t.migration.Name+" uncontended", func() (err error) {
			facts, catalog, err = capture(ctx, c, t)
			return err
		})
	})
	if errors.As(err, &refused) {
		return report{}, err
	}
	if err != nil {
		facts.Migration, facts.Transactions = t.migration.Name, nil
		facts.Missing = append(facts.Missing, err.Error())
		return judge(facts), nil
	}
	if !t.migration.NonTransactional {
		err := k.onCopy(ctx, snapshot, func(c *cluster) error {
			return k.timed(t.migration.Name+" inspected", func() error {
				elapsed, reading, err := inspectTransaction(ctx, c, t)
				k.logf("inspected %s: elapsed=%s of-which-reading-the-schema=%s; no verdict uses either", t.migration.Name, milliseconds(elapsed), milliseconds(reading))
				return err
			})
		})
		if errors.As(err, &refused) {
			return report{}, err
		}
		if err != nil {
			facts.Missing = append(facts.Missing, fmt.Sprintf("the schema that it leaves: %v", err))
		}
	}
	strongOIDs := map[uint32]bool{}
	for _, lock := range facts.strongLocks() {
		strongOIDs[lock.Relation.OID] = true
	}
	var allPrior []priorHold
	for _, scenario := range scenarios(facts, catalog, !t.migration.NonTransactional) {
		table := scenario.relation
		after := foreignKeyReleaseAfter(facts, table)
		fact, outcome, err := k.underSessions(ctx, snapshot, t, table, facts.LockTimeout, after, strongOIDs[table.OID])
		fact.Covers = scenario.covers
		facts.Tables = append(facts.Tables, fact)
		allPrior = append(allPrior, outcome.prior...)
		if outcome.statementTimeout != nil && facts.StatementTimeout != nil && *outcome.statementTimeout != *facts.StatementTimeout {
			err = errors.Join(err, fmt.Errorf("the migration's requests ran under a statement_timeout of %s in one run and %s in another", *facts.StatementTimeout, *outcome.statementTimeout))
		}
		locks := catalog.existing(outcome.locks)
		known := slices.ContainsFunc(facts.Transactions, func(tx transactionFact) bool { return slices.Equal(tx.Locks, locks) })
		if len(locks) > 0 && !known {
			tx := transactionFact{
				Label:            "transaction under sessions on " + table.name(),
				Locks:            locks,
				StatementTimeout: outcome.statementTimeout,
			}
			if outcome.foreignKeys != nil {
				tx.ForeignKeys = changedForeignKeys(catalog.foreignKeys, outcome.foreignKeys)
			}
			facts.Transactions = append(facts.Transactions, tx)
		}
		if err != nil {
			facts.Missing = append(facts.Missing, fmt.Sprintf("under a release's sessions on %s: %v", table.name(), err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	byOID := make(map[uint32]int, len(facts.Tables))
	for i, tbl := range facts.Tables {
		byOID[tbl.Relation.OID] = i
	}
	for _, p := range allPrior {
		rel, saved := catalog.relations[p.lock.OID]
		if !saved || catalog.bookkeeping[rel.OID] || !(existingLock{Relation: rel, Mode: p.lock.Mode}).strong() {
			continue
		}
		if !p.complete {
			facts.Missing = append(facts.Missing, fmt.Sprintf("%s mode=%s was already held while waiting on another relation, but its transaction's start and end were not both observed", rel.identity(), p.lock.Mode))
			continue
		}
		if idx, ok := byOID[rel.OID]; ok {
			facts.Tables[idx].Holds = append(facts.Tables[idx].Holds, p.hold)
		} else {
			facts.PriorHolds = append(facts.PriorHolds, relationHold{Lock: existingLock{Relation: rel, Mode: p.lock.Mode}, Hold: p.hold})
		}
	}
	return judge(facts), nil
}

const fkReleaseHeadroom = 100 * time.Millisecond

func foreignKeyReleaseAfter(facts migrationFacts, table savedRelation) time.Duration {
	if facts.LockTimeout <= fkReleaseHeadroom || facts.LockTimeout > blockingBound {
		return 0
	}
	for _, tx := range facts.Transactions {
		first, second, ok := tx.ForeignKeys.pair()
		if ok && (table.OID == first || table.OID == second) {
			return facts.LockTimeout - fkReleaseHeadroom
		}
	}
	return 0
}

type sessionOutcome struct {
	locks            []relationLock
	prior            []priorHold
	statementTimeout *time.Duration
	foreignKeys      map[uint32]foreignKey
}

func (k *checker) underSessions(ctx context.Context, snapshot string, t target, table savedRelation, bound, after time.Duration, strong bool) (fact tableFact, outcome sessionOutcome, err error) {
	statements := k.holdersFor(table)
	name := t.migration.Name + " sessions on " + table.name()
	err = k.onCopy(ctx, snapshot, func(c *cluster) error {
		return k.timed(name+" until its first attempt ended", func() (err error) {
			if t.migration.NonTransactional {
				fact, outcome.locks, err = concurrentRun(ctx, c, t, table, statements)
			} else {
				var prior []priorHold
				fact, prior, err = queuedRun(ctx, c, t, table, bound, statements)
				outcome.prior = append(outcome.prior, prior...)
			}
			return err
		})
	})
	fact.Relation = table
	fact.WriterNotApplicable = sessionTarget(table).Kind == "m"
	if err != nil || t.migration.NonTransactional {
		return fact, outcome, err
	}
	if fact.Completed {
		if table.Kind != "m" || !strong {
			return fact, outcome, nil
		}
		err = k.onCopy(ctx, snapshot, func(c *cluster) error {
			return k.timed(name+" with a compatible new reader", func() error {
				facts, err := grantedRun(ctx, c, t, table, bound)
				fact.Readers = append(fact.Readers, facts.readers...)
				fact.Writers = append(fact.Writers, facts.writers...)
				if facts.hold != nil {
					fact.Holds = append(fact.Holds, *facts.hold)
				} else if err != nil {
					fact.HoldMissing = err.Error()
				}
				outcome.locks = facts.locks
				outcome.prior = append(outcome.prior, facts.prior...)
				outcome.statementTimeout = facts.statementTimeout
				outcome.foreignKeys = facts.foreignKeys
				return err
			})
		})
		return fact, outcome, err
	}
	last, granted := " until they let it through", func(c *cluster) (releasedFacts, error) {
		return releasedRun(ctx, c, t, table, bound, after, statements)
	}
	if fact.Refusal != nil {
		err = k.onCopy(ctx, snapshot, func(c *cluster) error {
			return k.timed(name+" beside its refused first attempt", func() (err error) {
				fact, err = refusedRun(ctx, c, t, table, bound, statements)
				return err
			})
		})
		if err != nil {
			return fact, outcome, err
		}
		last, granted = " with none in its way", func(c *cluster) (releasedFacts, error) { return grantedRun(ctx, c, t, table, bound) }
	}
	err = k.onCopy(ctx, snapshot, func(c *cluster) error {
		return k.timed(name+last, func() error {
			facts, err := granted(c)
			fact.Readers = append(fact.Readers, facts.readers...)
			fact.Writers = append(fact.Writers, facts.writers...)
			if facts.hold != nil {
				fact.Holds = append(fact.Holds, *facts.hold)
			} else if err != nil && len(fact.Holds) == 0 {
				fact.HoldMissing = err.Error()
			}
			outcome.locks = facts.locks
			outcome.prior = append(outcome.prior, facts.prior...)
			outcome.statementTimeout = facts.statementTimeout
			outcome.foreignKeys = facts.foreignKeys
			return err
		})
	})
	return fact, outcome, err
}

func (k *checker) onCopy(ctx context.Context, snapshot string, run func(*cluster) error) error {
	beganCopy := time.Now()
	c, err := k.postgres.copyOf(ctx, snapshot)
	copied := time.Since(beganCopy)
	if err != nil {
		return err
	}
	beganRun := time.Now()
	runErr := run(c)
	ran := time.Since(beganRun)
	beganDiscard := time.Now()
	discardErr := c.discard()
	if k.out != nil {
		k.logf("stage=onCopy copy=%s run=%s discard=%s", milliseconds(copied), milliseconds(ran), milliseconds(time.Since(beganDiscard)))
	}
	return errors.Join(runErr, discardErr)
}

func parseShare(text string) (share, shares int, err error) {
	one, of, _ := strings.Cut(text, "/")
	share, shareErr := strconv.Atoi(one)
	shares, sharesErr := strconv.Atoi(of)
	if shareErr != nil || sharesErr != nil || share < 1 || share > shares {
		return 0, 0, fmt.Errorf("the share %q is not written as 1/4, one of so many", text)
	}
	return share - 1, shares, nil
}
