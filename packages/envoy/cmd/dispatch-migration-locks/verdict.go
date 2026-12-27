package main

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	accessShare          = "AccessShareLock"
	rowExclusive         = "RowExclusiveLock"
	shareUpdateExclusive = "ShareUpdateExclusiveLock"
	share                = "ShareLock"
	shareRowExclusive    = "ShareRowExclusiveLock"
	exclusive            = "ExclusiveLock"
	accessExclusive      = "AccessExclusiveLock"
)

const blockingBound = 500 * time.Millisecond

const statementBound = time.Second

const documentBlockPositionMigration = "20261223223505_document_block_position.up.sql"

const writeRemedy = "set local lock_timeout = '500ms'"

const (
	phaseQueued  = "queued"
	phaseRefused = "refused"
	phaseGranted = "granted"
)

const (
	killedMigration = "migration"
	killedSession   = "session"
)

const (
	statusPass       = "PASS"
	statusFail       = "FAIL"
	statusIncomplete = "INCOMPLETE"
)

const (
	ruleOneTable       = "one-table"
	ruleStatementBound = "statement-bound"
	ruleReaderWait     = "reader-wait"
	ruleWriterBound    = "writer-bound"
	ruleHold           = "hold"
)

type savedRelation struct {
	relationIdentity
	Table    relationIdentity
	RootOID  uint32
	RootName string
}

func (r savedRelation) name() string { return r.Schema + "." + r.Name }

func (r savedRelation) isTable() bool { return r.Kind == "r" || r.Kind == "p" }

func (r savedRelation) isIndex() bool { return r.Kind == "i" || r.Kind == "I" }

func (r savedRelation) identity() string {
	if r.isIndex() {
		return fmt.Sprintf("index=%s oid=%d table-oid=%d", r.name(), r.OID, r.TableOID)
	}
	return fmt.Sprintf("table=%s oid=%d", r.name(), r.OID)
}

func (r savedRelation) isSystem() bool {
	return r.Schema == "pg_catalog" || r.Schema == "information_schema" || r.Schema == "pg_toast"
}

func (r savedRelation) holdable() bool {
	return !r.isSystem() && (r.isTable() || r.Kind == "v" || r.Kind == "m")
}

type existingLock struct {
	Relation savedRelation
	Mode     string
}

func (l existingLock) strong() bool {
	switch l.Mode {
	case share, shareRowExclusive, exclusive, accessExclusive:
		return true
	}
	return false
}

func strongRank(mode string) int {
	switch mode {
	case share:
		return 1
	case shareRowExclusive:
		return 2
	case exclusive:
		return 3
	case accessExclusive:
		return 4
	}
	return 0
}

func (l existingLock) String() string {
	named := fmt.Sprintf("%s mode=%s", l.Relation.identity(), l.Mode)
	if l.Relation.RootOID != l.Relation.OID {
		named += fmt.Sprintf(" root=%s root-oid=%d", l.Relation.RootName, l.Relation.RootOID)
	}
	return named
}

type transactionFact struct {
	Label            string
	DroppedIndex     uint32
	Locks            []existingLock
	ForeignKeys      *foreignKeyChanges
	StatementTimeout *time.Duration
}

type probeFact struct {
	Phase     string
	Blocked   bool
	Unblocked bool
	Beside    bool
	TimedOut  bool
	Waited    time.Duration
	Request   lockRequest
	Cycle     *cycleFact
}

func (p probeFact) witnessed() bool { return p.Blocked || p.Unblocked || p.Beside }

type awaited struct {
	OID  uint32
	Kind string
	Name string
}

func (a awaited) kind() string {
	switch a.Kind {
	case "r":
		return "table"
	case "p":
		return "partitioned table"
	case "v":
		return "view"
	case "m":
		return "materialized view"
	case "i", "I":
		return "index"
	}
	return "lock"
}

func (a awaited) String() string { return fmt.Sprintf("%s %s oid=%d", a.kind(), a.Name, a.OID) }

type cycleFact struct {
	Migration awaited
	Session   awaited
	Killed    string
}

func (c *cycleFact) deadlocked() bool { return c != nil && c.Killed != "" }

func (c *cycleFact) describe(session string) string {
	if c.Migration == (awaited{}) {
		return "no reading of pg_locks shows what each side waited for"
	}
	return fmt.Sprintf("the new %s waited for %s behind the migration, and the migration for %s behind the %s", session, c.Session, c.Migration, session)
}

func (c *cycleFact) remedy() string {
	first, second := "table", "view"
	if c.Migration != (awaited{}) {
		first, second = c.Session.kind(), c.Migration.kind()
	}
	return fmt.Sprintf("change the %s and the %s in two migration files, so that no transaction holds both", first, second)
}

func (c *cycleFact) deadlock(session string) string {
	killed := "the migration"
	if c.Killed == killedSession {
		killed = "the new " + session
	}
	return fmt.Sprintf("deadlock with the migration (%s): %s; PostgreSQL killed %s; remedy: %s", deadlockDetected, c.describe(session), killed, c.remedy())
}

type holdFact struct {
	Upper time.Duration
}

type refusalFact struct {
	PID           uint32
	Took          time.Duration
	ShortestBound time.Duration
	Readings      int
}

type tableFact struct {
	Relation            savedRelation
	Completed           bool
	Refusal             *refusalFact
	WriterNotApplicable bool
	Readers             []probeFact
	Writers             []probeFact
	Holds               []holdFact
}

func (t tableFact) phases() []string {
	if t.Refusal != nil {
		return []string{phaseRefused, phaseGranted}
	}
	return []string{phaseQueued, phaseGranted}
}

func (t tableFact) String() string {
	return t.Relation.identity()
}

type indexChange struct {
	OID      uint32
	TableOID uint32
	Name     string
	Created  bool
}

type migrationFacts struct {
	Migration        string
	LockTimeout      time.Duration
	StatementTimeout *time.Duration
	Elapsed          time.Duration
	ElapsedFromBegin bool
	Transactions     []transactionFact
	Tables           []tableFact
	Indexes          []indexChange
	Missing          []string
}

func (f migrationFacts) table(oid uint32) (tableFact, bool) {
	i := slices.IndexFunc(f.Tables, func(t tableFact) bool { return t.Relation.OID == oid })
	if i < 0 {
		return tableFact{}, false
	}
	return f.Tables[i], true
}

func (f migrationFacts) strongLocks() []existingLock {
	strongest := map[uint32]existingLock{}
	for _, tx := range f.Transactions {
		for _, lock := range tx.Locks {
			if !lock.strong() || tx.covers(lock) {
				continue
			}
			if held, ok := strongest[lock.Relation.OID]; !ok || held.Mode != accessExclusive {
				strongest[lock.Relation.OID] = lock
			}
		}
	}
	return slices.SortedFunc(maps.Values(strongest), byRelation)
}

func (tx transactionFact) covers(lock existingLock) bool {
	if lock.Relation.TableOID == 0 {
		return false
	}
	if lock.Relation.isIndex() && lock.Relation.OID == tx.DroppedIndex {
		return true
	}
	return slices.ContainsFunc(tx.Locks, func(l existingLock) bool {
		return l.Relation.OID == lock.Relation.TableOID && l.Mode == accessExclusive
	})
}

func byRelation(a, b existingLock) int { return cmp.Compare(a.Relation.OID, b.Relation.OID) }

type verdict struct {
	Rule       string
	Failures   []string
	Incomplete []string
}

func (v *verdict) fail(format string, args ...any) {
	v.Failures = append(v.Failures, fmt.Sprintf(format, args...))
}

func (v *verdict) lacks(format string, args ...any) {
	v.Incomplete = append(v.Incomplete, fmt.Sprintf(format, args...))
}

func (v verdict) status() string {
	switch {
	case len(v.Failures) > 0:
		return statusFail
	case len(v.Incomplete) > 0:
		return statusIncomplete
	}
	return statusPass
}

type report struct {
	Facts    migrationFacts
	Verdicts []verdict
}

func judge(facts migrationFacts) report {
	r := report{Facts: facts}
	for _, rule := range []struct {
		name  string
		judge func(migrationFacts, *verdict)
	}{
		{ruleOneTable, judgeOneTable},
		{ruleStatementBound, judgeStatementBound},
		{ruleReaderWait, judgeReaderWait},
		{ruleWriterBound, judgeWriterBound},
		{ruleHold, judgeHold},
	} {
		v := verdict{Rule: rule.name}
		if len(facts.Transactions) == 0 {
			v.lacks("no record of the migration's locks")
		} else {
			rule.judge(facts, &v)
		}
		r.Verdicts = append(r.Verdicts, v)
	}
	return r
}

func (tx transactionFact) strongTableOIDs() map[uint32]existingLock {
	held := map[uint32]existingLock{}
	for _, lock := range tx.Locks {
		if lock.strong() && lock.Relation.isTable() {
			if current, ok := held[lock.Relation.OID]; !ok || strongRank(lock.Mode) > strongRank(current.Mode) {
				held[lock.Relation.OID] = lock
			}
		}
	}
	return held
}

func (tx transactionFact) exceptsForeignKeyPair(held map[uint32]existingLock) bool {
	first, second, changed := tx.ForeignKeys.pair()
	return changed && len(held) == 2 && held[first].Relation.OID == first && held[second].Relation.OID == second
}

func (f migrationFacts) usesForeignKeyPair() bool {
	for _, tx := range f.Transactions {
		if held := tx.strongTableOIDs(); len(held) == 2 && tx.exceptsForeignKeyPair(held) {
			return true
		}
	}
	return false
}

func judgeOneTable(f migrationFacts, v *verdict) {
	for _, tx := range f.Transactions {
		held := tx.strongTableOIDs()
		if len(held) < 2 {
			continue
		}
		if tx.ForeignKeys == nil {
			v.lacks("one %s holds SHARE or stronger on %d existing tables, but has no before-and-after foreign-key catalog comparison", tx.Label, len(held))
			continue
		}
		if tx.exceptsForeignKeyPair(held) {
			continue
		}
		var named []string
		for _, lock := range slices.SortedFunc(maps.Values(held), byRelation) {
			named = append(named, lock.String())
		}
		v.fail("one %s holds SHARE or stronger on %d existing tables: %s; remedy: one migration for each table",
			tx.Label, len(held), strings.Join(named, ", "))
	}
}

func judgeStatementBound(f migrationFacts, v *verdict) {
	if f.Migration == documentBlockPositionMigration {
		v.lacks("the runner's pre-SQL ACCESS EXCLUSIVE NOWAIT request on public.document_blocks has no request-time statement_timeout observation; the later file setting cannot qualify it")
	}
	for _, tx := range f.Transactions {
		seen := tx.strongTableOIDs()
		for _, lock := range slices.SortedFunc(maps.Values(seen), byRelation) {
			if tx.StatementTimeout == nil {
				v.lacks("%s in %s has no pre-reset effective statement_timeout observation", lock, tx.Label)
				continue
			}
			if bound := *tx.StatementTimeout; bound <= 0 || bound > statementBound {
				v.fail("%s in %s statement-bound=%s: a request that blocks writers of an existing table must have a statement_timeout of %s at most; remedy: set local statement_timeout = '1s' before the migration's work (both set local lock_timeout = '500ms' and set local statement_timeout = '1s' belong together with lock_timeout shorter, because the runner retries 55P03 lock_timeout and fails without retrying on 57014 statement_timeout)",
					lock, tx.Label, boundText(bound), milliseconds(statementBound))
			}
		}
	}
}

func judgeReaderWait(f migrationFacts, v *verdict) {
	f.requireSessions(v)
	for _, lock := range f.strongLocks() {
		table, _ := f.table(lock.Relation.OID)
		requirePhases(v, lock, "reader", table.phases(), table.Readers)
	}
	for _, table := range f.Tables {
		for _, probe := range table.Readers {
			if probe.Cycle.deadlocked() {
				v.fail("%s: %s", table, probe.Cycle.deadlock("reader"))
			}
			switch {
			case !probe.TimedOut && (f.LockTimeout == 0 || probe.Waited <= f.LockTimeout+blockingBound):
			case f.LockTimeout == 0:
				v.lacks("%s: a new reader gave up after %s in its %s phase, and the request has no bound to hold that to", table, milliseconds(probe.Waited), probe.Phase)
			default:
				v.fail("%s kept a new reader waiting %s in its %s phase, past the request's bound of %s plus %s; remedy: %s",
					table, milliseconds(probe.Waited), probe.Phase, milliseconds(f.LockTimeout), milliseconds(blockingBound), writeRemedy)
			}
		}
	}
}

func judgeWriterBound(f migrationFacts, v *verdict) {
	f.requireSessions(v)
	for _, lock := range f.strongLocks() {
		if f.LockTimeout == 0 || f.LockTimeout > blockingBound {
			v.fail("%s lock-bound=%s: a request that blocks writers may wait %s at most; remedy: %s",
				lock, boundText(f.LockTimeout), milliseconds(blockingBound), writeRemedy)
		}
		table, _ := f.table(lock.Relation.OID)
		if lock.Relation.Kind == "m" {
			if !table.WriterNotApplicable || len(table.Writers) != 0 {
				v.lacks("%s has no explicit inapplicable ordinary writer record", lock)
			}
			continue
		}
		requirePhases(v, lock, "writer", table.phases(), table.Writers)
	}
	for _, table := range f.Tables {
		if table.WriterNotApplicable && (table.Relation.Kind != "m" || len(table.Writers) != 0) {
			v.lacks("%s reports writer=not applicable, which applies only to a saved materialized view with no ordinary writer", table)
		}
		for _, probe := range table.Writers {
			if probe.Cycle.deadlocked() {
				v.fail("%s: %s", table, probe.Cycle.deadlock("writer"))
			}
			if probe.TimedOut || probe.Waited > blockingBound {
				v.fail("%s kept a new writer waiting past %s in its %s phase (%s); remedy: %s",
					table, milliseconds(blockingBound), probe.Phase, milliseconds(probe.Waited), writeRemedy)
			}
		}
	}
}

func judgeHold(f migrationFacts, v *verdict) {
	if f.Migration == documentBlockPositionMigration && !f.ElapsedFromBegin {
		v.lacks("the uncontended hold bound for %s started at SQL execution, not at or before the runner's pre-SQL ACCESS EXCLUSIVE NOWAIT request on public.document_blocks", f.Migration)
	}
	remedy := "less work after the lock, or a migration of its own for that work"
	if f.usesForeignKeyPair() {
		remedy = fmt.Sprintf("a shorter lock_timeout below %s so waiting for the second table and finishing both fit, or less work after the lock", milliseconds(blockingBound))
	}
	for _, table := range f.Tables {
		for _, hold := range table.Holds {
			if hold.Upper > blockingBound {
				v.fail("%s hold-upper=%s: a granted lock that blocks a release may last %s at most; remedy: %s",
					table, milliseconds(hold.Upper), milliseconds(blockingBound), remedy)
			}
		}
	}
	if f.Elapsed <= blockingBound {
		return
	}
	for _, lock := range f.strongLocks() {
		v.lacks("%s may have been held for the whole %s of the uncontended run: nothing in that run shows when it was granted, and another run's hold does not bound it",
			lock, milliseconds(f.Elapsed))
	}
}

func (f migrationFacts) requireSessions(v *verdict) {
	seen := map[uint32]bool{}
	for _, tx := range f.Transactions {
		for _, lock := range tx.Locks {
			if !lock.Relation.holdable() || seen[lock.Relation.OID] {
				continue
			}
			seen[lock.Relation.OID] = true
			if _, ran := f.table(lock.Relation.OID); !ran {
				v.lacks("%s was touched, and no run held it with a release's sessions", lock)
			}
		}
	}
}

func requirePhases(v *verdict, lock existingLock, session string, phases []string, probes []probeFact) {
	for _, phase := range phases {
		if !slices.ContainsFunc(probes, func(p probeFact) bool { return p.Phase == phase && probeMeets(lock, session, p) }) {
			v.lacks("%s has no witnessed %s probe of its %s phase", lock, session, phase)
		}
	}
}

func probeMeets(lock existingLock, session string, p probeFact) bool {
	if !p.witnessed() {
		return false
	}
	if !lock.Relation.isIndex() {
		return true
	}
	if session == "reader" {
		return p.Blocked && p.Request.Kind == "relation" && p.Request.OID == lock.Relation.OID && p.Request.Mode == accessShare
	}
	return p.Blocked
}

func (r report) passed() bool {
	return len(r.Verdicts) > 0 && len(r.Facts.Missing) == 0 &&
		!slices.ContainsFunc(r.Verdicts, func(v verdict) bool { return v.status() != statusPass })
}

func (r report) summary() string {
	statuses := make([]string, len(r.Verdicts))
	for i, v := range r.Verdicts {
		statuses[i] = v.status()
	}
	return strings.Join(statuses, " ")
}

func (r report) write(w io.Writer) {
	f := r.Facts
	if f.StatementTimeout != nil {
		fmt.Fprintf(w, "migration=%s effective-statement-bound=%s\n", f.Migration, boundText(*f.StatementTimeout))
	}
	for _, tx := range f.Transactions {
		if len(tx.Locks) == 0 {
			fmt.Fprintf(w, "migration=%s transaction=%q locks=none on an existing relation\n", f.Migration, tx.Label)
		}
		for _, lock := range tx.Locks {
			fmt.Fprintf(w, "migration=%s transaction=%q %s\n", f.Migration, tx.Label, lock)
		}
		if tx.ForeignKeys != nil && (len(tx.ForeignKeys.Before) > 0 || len(tx.ForeignKeys.After) > 0) {
			fmt.Fprintf(w, "migration=%s transaction=%q foreign-key-changes=before:%d,after:%d\n", f.Migration, tx.Label, len(tx.ForeignKeys.Before), len(tx.ForeignKeys.After))
		}
	}
	for _, index := range f.Indexes {
		change := "dropped"
		if index.Created {
			change = "created"
		}
		fmt.Fprintf(w, "migration=%s index=%s oid=%d table-oid=%d %s\n", f.Migration, index.Name, index.OID, index.TableOID, change)
	}
	for _, table := range f.Tables {
		writer := "writer-wait=" + waitsText(table.Writers)
		if table.WriterNotApplicable && table.Relation.Kind == "m" && len(table.Writers) == 0 {
			writer = "writer=not applicable (materialized view)"
		}
		if table.Completed {
			switch {
			case table.Relation.Kind == "m":
				fmt.Fprintf(w, "migration=%s %s sessions=completed while a SELECT reader held it %s\n", f.Migration, table, writer)
			case table.Relation.isIndex():
				fmt.Fprintf(w, "migration=%s %s sessions=completed while a SELECT reader held its table\n", f.Migration, table)
			default:
				fmt.Fprintf(w, "migration=%s %s sessions=completed while a reader and a writer held the table\n", f.Migration, table)
			}
			continue
		}
		fmt.Fprintf(w, "migration=%s %s lock-bound=%s reader-wait=%s %s hold-upper=%s\n",
			f.Migration, table, boundText(f.LockTimeout), waitsText(table.Readers), writer, holdsText(table.Holds))
		if r := table.Refusal; r != nil {
			fmt.Fprintf(w, "migration=%s %s refused=%s backend=%d after=%s shortest-lock-bound=%s readings-without-a-waiting-row=%d\n",
				f.Migration, table, lockNotAvailable, r.PID, milliseconds(r.Took), boundText(r.ShortestBound), r.Readings)
		}
		writeCycles(w, f.Migration, table, "reader", table.Readers)
		writeCycles(w, f.Migration, table, "writer", table.Writers)
	}
	statuses := make([]string, len(r.Verdicts))
	for i, v := range r.Verdicts {
		statuses[i] = v.Rule + "=" + v.status()
	}
	fmt.Fprintf(w, "migration=%s lock-bound=%s uncontended=%s %s\n",
		f.Migration, boundText(f.LockTimeout), milliseconds(f.Elapsed), strings.Join(statuses, " "))
	for _, v := range r.Verdicts {
		for _, failure := range v.Failures {
			fmt.Fprintf(w, "migration=%s rule=%s verdict=%s %s\n", f.Migration, v.Rule, statusFail, failure)
		}
		for _, missing := range v.Incomplete {
			fmt.Fprintf(w, "migration=%s rule=%s verdict=%s reason=incomplete lock observation: %s\n", f.Migration, v.Rule, statusIncomplete, missing)
		}
	}
	for _, missing := range f.Missing {
		fmt.Fprintf(w, "migration=%s verdict=%s reason=incomplete lock observation: %s\n", f.Migration, statusFail, missing)
	}
}

func writeCycles(w io.Writer, migration string, table tableFact, session string, probes []probeFact) {
	for _, p := range probes {
		if p.Cycle != nil && !p.Cycle.deadlocked() {
			fmt.Fprintf(w, "migration=%s %s cycle=%s in its %s phase: %s; a lock bound ended it; remedy: %s\n",
				migration, table, session, p.Phase, p.Cycle.describe(session), p.Cycle.remedy())
		}
	}
}

func milliseconds(d time.Duration) string {
	if whole := d.Milliseconds(); d == time.Duration(whole)*time.Millisecond {
		return fmt.Sprintf("%dms", whole)
	}
	return fmt.Sprintf("%.1fms", float64(d)/float64(time.Millisecond))
}

func boundText(d time.Duration) string {
	if d == 0 {
		return "none"
	}
	return milliseconds(d)
}

func waitsText(probes []probeFact) string {
	if len(probes) == 0 {
		return "unobserved"
	}
	texts := make([]string, len(probes))
	for i, p := range probes {
		texts[i] = p.Phase + ":" + milliseconds(p.Waited)
		if p.Blocked && p.Request.Kind == "relation" && p.Request.OID != 0 {
			texts[i] += fmt.Sprintf("[relation-oid=%d mode=%s]", p.Request.OID, p.Request.Mode)
		}
		if p.TimedOut {
			texts[i] += "(timed out)"
		}
		if p.Cycle.deadlocked() {
			texts[i] += "(deadlock)"
		}
		if !p.witnessed() {
			texts[i] += "(unwitnessed)"
		}
	}
	return strings.Join(texts, ",")
}

func holdsText(holds []holdFact) string {
	if len(holds) == 0 {
		return "unbracketed"
	}
	texts := make([]string, len(holds))
	for i, h := range holds {
		texts[i] = milliseconds(h.Upper)
	}
	return strings.Join(texts, ",")
}
