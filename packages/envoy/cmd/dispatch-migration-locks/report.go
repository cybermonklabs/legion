package main

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The rules a migration's report judges, as its lines name them. The read bound is one rule with
// two verdicts, the reader probe's and the hold timer's, so five verdicts stand for four rules.
const (
	ruleOneTable      = "one-table"
	ruleEveryPageList = "every-page-list"
	ruleReadProbe     = "read-probe"
	ruleHoldTimer     = "hold-timer"
	ruleWriteBound    = "write-bound"
)

// The bounds the rules hold a migration to: a writer waits at most writeBound, a reader at most
// its request's bound plus readMargin, and a lock that blocks a release's reads or writes is held at
// most holdBound from its grant to its transaction's end. The reader probe's own lock_timeout is its
// request's largest known bound plus readerProbeHeadroom, so a wait past the read bound is seen
// before the probe gives up. No allowance is added to any of them.
const (
	writeBound          = 500 * time.Millisecond
	readMargin          = 500 * time.Millisecond
	holdBound           = 500 * time.Millisecond
	readerProbeHeadroom = 1500 * time.Millisecond
)

// lockModeRank orders pg_locks' modes from weakest to strongest.
var lockModeRank = map[string]int{
	"AccessShareLock": 1, "RowShareLock": 2, "RowExclusiveLock": 3, "ShareUpdateExclusiveLock": 4,
	"ShareLock": 5, "ShareRowExclusiveLock": 6, "ExclusiveLock": 7, "AccessExclusiveLock": 8,
}

// shareOrStronger is a mode of SHARE or stronger: each conflicts with ROW EXCLUSIVE, a release's
// writes, and so blocks writers, and ACCESS EXCLUSIVE also blocks readers.
func shareOrStronger(mode string) bool { return lockModeRank[mode] >= lockModeRank["ShareLock"] }

// locksRows is a relation lock taken where a transaction writes rows (ROW EXCLUSIVE) or locks
// them (ROW SHARE: SELECT FOR UPDATE or SHARE, and a foreign key's check).
func locksRows(mode string) bool { return mode == "RowExclusiveLock" || mode == "RowShareLock" }

// modeName is mode as PostgreSQL's documentation and the rules name it: ACCESS EXCLUSIVE for
// AccessExclusiveLock.
func modeName(mode string) string {
	name, ok := strings.CutSuffix(mode, "Lock")
	if !ok {
		return mode
	}
	var words []string
	start := 0
	for i := 1; i < len(name); i++ {
		if name[i] >= 'A' && name[i] <= 'Z' {
			words = append(words, name[start:i])
			start = i
		}
	}
	words = append(words, name[start:])
	return strings.ToUpper(strings.Join(words, " "))
}

// diagnostic is one failure of a rule: the relation and lock mode it names and what was seen.
// key folds the same failure seen in several runs into one line, which lists the runs.
type diagnostic struct {
	Relation string
	Mode     string
	Detail   string
	Runs     []string
	key      string
}

// verdict is one rule's answer for one migration. Judged is false where a failure of the job left
// the rule's evidence incomplete, Note saying why; such a verdict does not pass.
type verdict struct {
	Judged   bool
	Failures []diagnostic
	Note     string
}

func (v verdict) passed() bool { return v.Judged && len(v.Failures) == 0 }

// fail adds d, or adds run to the failure already reported under d's key.
func (v *verdict) fail(d diagnostic, run string) {
	if d.key == "" {
		d.key = d.Relation + "\x00" + d.Mode + "\x00" + d.Detail
	}
	for i := range v.Failures {
		if v.Failures[i].key == d.key {
			if run != "" && !slices.Contains(v.Failures[i].Runs, run) {
				v.Failures[i].Runs = append(v.Failures[i].Runs, run)
			}
			return
		}
	}
	if run != "" {
		d.Runs = []string{run}
	}
	v.Failures = append(v.Failures, d)
}

// report is one added migration's five verdicts, the evidence they read and every failure of the
// job that left a verdict without its evidence. Every report holds all five verdicts, whatever
// failed (TestEveryRuleHasAVerdictInEveryReport).
type report struct {
	Migration     string
	OneTable      verdict
	EveryPageList verdict
	ReadProbe     verdict
	HoldTimer     verdict
	WriteBound    verdict
	Evidence      []string
	Failures      []string
}

// ruleVerdict is one of a report's verdicts with the rule it answers.
type ruleVerdict struct {
	Rule    string
	Verdict *verdict
}

// verdicts lists the report's five verdicts in the order the summary prints them.
func (r *report) verdicts() []ruleVerdict {
	return []ruleVerdict{
		{ruleOneTable, &r.OneTable},
		{ruleEveryPageList, &r.EveryPageList},
		{ruleReadProbe, &r.ReadProbe},
		{ruleHoldTimer, &r.HoldTimer},
		{ruleWriteBound, &r.WriteBound},
	}
}

// passed says every verdict passed and nothing failed.
func (r report) passed() bool {
	if len(r.Failures) > 0 {
		return false
	}
	for _, v := range r.verdicts() {
		if !v.Verdict.passed() {
			return false
		}
	}
	return true
}

// remedy is what the rules' failure lines tell the author to do.
func remedy(rule string) string {
	if rule == ruleWriteBound {
		return "set local lock_timeout = '500ms' in the migration, before the statement"
	}
	return "one transaction per table, or a table of its own"
}

// write prints the report: its evidence, each verdict, and each failure with the migration, the
// relation, the lock mode, the rule and its remedy.
func (r report) write(w io.Writer) {
	for _, line := range r.Evidence {
		fmt.Fprintf(w, "  %s\n", line)
	}
	for _, failure := range r.Failures {
		fmt.Fprintf(w, "failure %s: %s\n", r.Migration, failure)
	}
	for _, v := range r.verdicts() {
		switch {
		case !v.Verdict.Judged:
			fmt.Fprintf(w, "verdict %s %s: NOT JUDGED: %s\n", r.Migration, v.Rule, v.Verdict.Note)
		case len(v.Verdict.Failures) == 0:
			fmt.Fprintf(w, "verdict %s %s: pass\n", r.Migration, v.Rule)
		default:
			fmt.Fprintf(w, "verdict %s %s: FAIL\n", r.Migration, v.Rule)
		}
		for _, d := range v.Verdict.Failures {
			runs := ""
			if len(d.Runs) > 0 {
				runs = " (runs: " + strings.Join(d.Runs, "; ") + ")"
			}
			fmt.Fprintf(w, "failure %s %s: %s %s: %s%s; remedy: %s\n", r.Migration, v.Rule, d.Relation, d.Mode, d.Detail, runs, remedy(v.Rule))
		}
	}
}

// observedLock is one relation lock a migration's transaction waited for or held, by the table it
// stands for (an index's or an owned sequence's table, a view or an unowned sequence itself), with
// the grant bracket and hold the reducer read (reduceTimeline).
type observedLock struct {
	Relation string
	// Object is the locked relation where it is not Relation itself: an index, a toast table or an
	// owned sequence.
	Object    string
	Mode      string
	Granted   bool
	WaitStart *time.Time
	// WaitSeenEnd is the end of the first observation that no longer saw the request waiting.
	WaitSeenEnd *time.Time
	// GrantAfter and GrantBy bracket the grant: the last observation that did not see it granted
	// (or the file's send), and the first that did (or the commit audit's read).
	GrantAfter time.Time
	GrantBy    time.Time
	// Hold is the upper bound of the time the lock was held: from GrantAfter to the transaction's
	// observed end.
	Hold   time.Duration
	Source string
}

// observedTransaction is one transaction of the runner's backend in one run.
type observedTransaction struct {
	Run         string
	PID         int32
	Transaction string
	// End is the end of the first observation that no longer saw the transaction. Committed says
	// the commit audit recorded it, so it committed a migration's version row; a transaction
	// without one rolled back, or was a step of the runner's own that records no version.
	End       time.Time
	Committed bool
	Locks     []observedLock
}

func (tx observedTransaction) ending() string {
	if tx.Committed {
		return "committed its version row"
	}
	return "ended without a version row"
}

// probeResult is one reader or writer probe: a short transaction of its own that took the lock a
// release's read (ACCESS SHARE) or write (ROW EXCLUSIVE) takes, timed from its send to its return.
type probeResult struct {
	Run         string
	Relation    string
	Kind        string // reader or writer
	Trigger     string // queued: started once a wait was observed; granted: while a lock was held
	Transaction string
	LockTimeout time.Duration
	Took        time.Duration
	TimedOut    bool
	// ObservedWaiting says an observation saw the probe's backend wait on an ungranted lock.
	ObservedWaiting bool
	Err             string
}

// judgement is everything one added migration's verdicts are read from.
type judgement struct {
	Migration     string
	Statements    []pgmigrate.StatementLock
	RunnerTimeout time.Duration
	// Kept is the existing relations the migration touches and the newest release uses.
	Kept         map[string]bool
	List         everyPageList
	Transactions []observedTransaction
	Probes       []probeResult
	Evidence     []string
	// Failures are failures of the job's runs for this migration: an error that is no lock wait,
	// a proof that did not hold. Each fails the job, and leaves each verdict that would pass not
	// judged, since its evidence may be incomplete.
	Failures []string
}

// judge computes the migration's five verdicts.
func judge(j judgement) report {
	r := report{Migration: j.Migration, Evidence: slices.Clone(j.Evidence), Failures: slices.Clone(j.Failures)}
	r.OneTable = j.oneTable()
	r.EveryPageList = j.everyPageList()
	r.ReadProbe = j.readProbe()
	r.HoldTimer = j.holdTimer()
	r.WriteBound = j.writeBound()
	r.Evidence = append(r.Evidence, j.evidence()...)
	if len(j.Failures) > 0 {
		for _, v := range r.verdicts() {
			if v.Verdict.passed() {
				v.Verdict.Judged = false
				v.Verdict.Note = "a run of this migration failed (" + j.Failures[0] + "), so its evidence may be incomplete"
			}
		}
	}
	return r
}

// staticRowTables is the kept relations whose rows the migration's statements can write or lock,
// excluding automatic foreign-key paths ruled out by a plain UPDATE's columns. Inventory alone
// is not row evidence; unknown paths and trigger effects still count, even on empty tables.
func (j judgement) staticRowTables() []string {
	created := map[string]bool{}
	for _, s := range j.Statements {
		for _, name := range s.CreatedRelations {
			created[name] = true
		}
	}
	rows := map[string]bool{}
	for _, s := range j.Statements {
		for _, name := range slices.Concat(s.RowEffects.Writes, s.RowEffects.RowLocks) {
			if j.Kept[name] && !created[name] {
				rows[name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(rows))
}

// oneTable fails a transaction that holds or waits for SHARE or stronger on more than one kept
// table, or writes or locks rows of more than one.
func (j judgement) oneTable() verdict {
	v := verdict{Judged: true}
	staticRows := j.staticRowTables()
	if len(staticRows) > 1 {
		v.fail(diagnostic{
			Relation: strings.Join(staticRows, ", "),
			Mode:     "ROW EXCLUSIVE or ROW SHARE",
			Detail:   fmt.Sprintf("the migration's statements, their triggers and foreign keys write or lock rows of %d tables the newest release uses (typed reader)", len(staticRows)),
		}, "")
	}
	for _, tx := range j.Transactions {
		strong := map[string][]string{}
		rows := map[string][]string{}
		for _, lock := range tx.Locks {
			if !j.Kept[lock.Relation] {
				continue
			}
			state := "granted"
			if !lock.Granted {
				state = "waiting"
			}
			if shareOrStronger(lock.Mode) {
				strong[lock.Relation] = append(strong[lock.Relation], modeName(lock.Mode)+" "+state)
			}
			if lock.Granted && locksRows(lock.Mode) {
				rows[lock.Relation] = append(rows[lock.Relation], modeName(lock.Mode))
			}
		}
		if len(rows) > 0 {
			for _, name := range staticRows {
				rows[name] = append(rows[name], "rows the typed reader reads")
			}
		}
		if len(strong) > 1 {
			v.fail(diagnostic{
				Relation: strings.Join(slices.Sorted(maps.Keys(strong)), ", "),
				Mode:     strings.Join(distinctModes(strong), ", "),
				Detail:   "one transaction holds or waits for SHARE or stronger on more than one table the newest release uses: " + describeTables(strong),
			}, tx.Run)
		}
		if len(rows) > 1 {
			v.fail(diagnostic{
				Relation: strings.Join(slices.Sorted(maps.Keys(rows)), ", "),
				Mode:     strings.Join(distinctModes(rows), ", "),
				Detail:   "one transaction writes or locks rows of more than one table the newest release uses: " + describeTables(rows),
			}, tx.Run)
		}
	}
	return v
}

func distinctModes(tables map[string][]string) []string {
	var modes []string
	for _, states := range tables {
		for _, state := range states {
			mode := strings.TrimSuffix(strings.TrimSuffix(state, " granted"), " waiting")
			if !slices.Contains(modes, mode) {
				modes = append(modes, mode)
			}
		}
	}
	slices.Sort(modes)
	return modes
}

func describeTables(tables map[string][]string) string {
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(tables)) {
		states := slices.Clone(tables[name])
		slices.Sort(states)
		parts = append(parts, name+" ("+strings.Join(slices.Compact(states), ", ")+")")
	}
	return strings.Join(parts, ", ")
}

// everyPageList fails an ACCESS EXCLUSIVE lock, requested or held, on a relation of the list:
// one the runs saw, or one the typed reader reads from the migration's statements.
func (j judgement) everyPageList() verdict {
	v := verdict{Judged: true}
	for _, s := range j.Statements {
		for _, request := range s.Requests {
			if request.Created || request.Mode != "AccessExclusiveLock" {
				continue
			}
			if entry, ok := j.List[request.Relation]; ok {
				v.fail(diagnostic{
					Relation: request.Relation,
					Mode:     modeName(request.Mode),
					Detail:   fmt.Sprintf("the statement %q requests it on a table every page reads (%s)", firstLineOf(s.Text), entry.Source),
				}, "")
			}
		}
	}
	for _, tx := range j.Transactions {
		for _, lock := range tx.Locks {
			if lock.Mode != "AccessExclusiveLock" {
				continue
			}
			if entry, ok := j.List[lock.Relation]; ok {
				state := "held"
				if !lock.Granted {
					state = "requested"
				}
				v.fail(diagnostic{
					Relation: lock.Relation,
					Mode:     modeName(lock.Mode),
					Detail:   fmt.Sprintf("the migration's transaction %s it on a table every page reads (%s)", state, entry.Source),
				}, tx.Run)
			}
		}
	}
	return v
}

// readerBound is the lock bound a reader of relation waits behind: the effective bound of the
// migration's ACCESS EXCLUSIVE request on it where the typed reader knows one, else the largest
// known bound of its requests on it (largestKnownBound), and why.
func readerBound(statements []pgmigrate.StatementLock, relation string, runner time.Duration) (time.Duration, string) {
	if statement, request, ok := pgmigrate.MatchStatementLock(statements, relation, "AccessExclusiveLock"); ok && request.Timeout.Known && request.Timeout.Duration > 0 {
		return request.Timeout.Duration, fmt.Sprintf("the effective lock_timeout of %q", firstLineOf(statement.Text))
	}
	bound := largestKnownBound(statements, relation, runner)
	return bound, "the largest known lock bound of the migration's requests on " + relation
}

// largestKnownBound is the largest known, nonzero bound of the migration's requests on relation,
// or the runner's Timeout where none is known.
func largestKnownBound(statements []pgmigrate.StatementLock, relation string, runner time.Duration) time.Duration {
	var largest time.Duration
	for _, s := range statements {
		for _, request := range s.Requests {
			if request.Relation == relation && request.Timeout.Known && request.Timeout.Duration > largest {
				largest = request.Timeout.Duration
			}
		}
	}
	if largest == 0 {
		return cmp.Or(runner, pgmigrate.LockTimeout)
	}
	return largest
}

// readerProbeTimeout is a reader probe's own lock_timeout on relation: the largest known bound of
// the migration's requests on it plus readerProbeHeadroom, so a wait past the read bound is seen.
func readerProbeTimeout(statements []pgmigrate.StatementLock, relation string, runner time.Duration) time.Duration {
	return largestKnownBound(statements, relation, runner) + readerProbeHeadroom
}

// readProbe fails a reader probe whose wait, from its send to its return, passed its request's
// bound plus readMargin, and a reader probe that failed for another reason.
func (j judgement) readProbe() verdict {
	v := verdict{Judged: true}
	for _, p := range j.Probes {
		if p.Kind != holdRead {
			continue
		}
		bound, basis := readerBound(j.Statements, p.Relation, j.RunnerTimeout)
		if p.Err != "" {
			v.fail(diagnostic{Relation: p.Relation, Mode: "ACCESS SHARE",
				Detail: fmt.Sprintf("a %s reader probe failed: %s", p.Trigger, p.Err)}, p.Run)
			continue
		}
		if p.Took > bound+readMargin {
			v.fail(diagnostic{Relation: p.Relation, Mode: "ACCESS SHARE",
				Detail: fmt.Sprintf("a %s reader probe waited %s, past %s plus %s (%s; the probe's own lock_timeout %s, timed out %t)",
					p.Trigger, roundDuration(p.Took), bound, readMargin, basis, p.LockTimeout, p.TimedOut),
				key: p.Relation + "\x00reader\x00" + p.Trigger}, p.Run)
		}
	}
	return v
}

// holdTimer fails a lock of SHARE or stronger on a kept relation whose hold, from the bracket's
// lower end to its transaction's end, has an upper bound above holdBound.
func (j judgement) holdTimer() verdict {
	v := verdict{Judged: true}
	for _, tx := range j.Transactions {
		for _, lock := range tx.Locks {
			if !lock.Granted || !shareOrStronger(lock.Mode) || !j.Kept[lock.Relation] || lock.Hold <= holdBound {
				continue
			}
			end := tx.ending()
			v.fail(diagnostic{Relation: lock.Relation, Mode: modeName(lock.Mode),
				Detail: fmt.Sprintf("held for an upper bound of %s, past %s: granted within [%s, %s], transaction %s %s by %s",
					roundDuration(lock.Hold), holdBound, clockText(lock.GrantAfter), clockText(lock.GrantBy), tx.Transaction, end, clockText(tx.End)),
				key: lock.Relation + "\x00" + lock.Mode + "\x00hold\x00" + tx.Run + tx.Transaction}, tx.Run)
		}
	}
	return v
}

// writeBound fails a writer-blocking request on a kept relation whose effective bound is unknown,
// zero or above writeBound, and a writer probe that timed out or failed. Each request the typed
// reader reads is judged under its own bound, so a later request of the same relation and mode
// under a weaker bound (after a savepoint's rollback released the first, say) is never hidden by
// an earlier, bounded one. An observed lock no request of its relation and mode explains has no
// known bound.
func (j judgement) writeBound() verdict {
	v := verdict{Judged: true}
	type request struct{ relation, mode string }
	explained := map[request]bool{}
	for _, s := range j.Statements {
		where := fmt.Sprintf("statement %q", firstLineOf(s.Text))
		for _, r := range s.Requests {
			if r.Created || !j.Kept[r.Relation] || !shareOrStronger(r.Mode) {
				continue
			}
			explained[request{r.Relation, r.Mode}] = true
			d := diagnostic{Relation: r.Relation, Mode: modeName(r.Mode)}
			switch {
			case !r.Timeout.Known:
				d.Detail = fmt.Sprintf("the lock bound in force is unknown (%s; %s)", r.Timeout.Reason, where)
			case r.Timeout.Duration == 0:
				d.Detail = fmt.Sprintf("lock_timeout is 0, no bound at all (%s)", where)
			case r.Timeout.Duration > writeBound:
				d.Detail = fmt.Sprintf("the effective lock_timeout %s is above %s (%s)", r.Timeout.Duration, writeBound, where)
			default:
				continue
			}
			v.fail(d, "")
		}
	}
	unexplained := map[request]bool{}
	held := map[string]time.Duration{}
	for _, tx := range j.Transactions {
		for _, lock := range tx.Locks {
			if !j.Kept[lock.Relation] || !shareOrStronger(lock.Mode) {
				continue
			}
			if !explained[request{lock.Relation, lock.Mode}] {
				unexplained[request{lock.Relation, lock.Mode}] = true
			}
			if lock.Granted && lock.Hold > held[lock.Relation] {
				held[lock.Relation] = lock.Hold
			}
		}
	}
	keys := slices.SortedFunc(maps.Keys(unexplained), func(a, b request) int {
		return cmp.Or(strings.Compare(a.relation, b.relation), strings.Compare(a.mode, b.mode))
	})
	for _, key := range keys {
		v.fail(diagnostic{Relation: key.relation, Mode: modeName(key.mode),
			Detail: "the lock bound in force is unknown (an observed lock that no statement of the migration explains)"}, "")
	}
	for _, p := range j.Probes {
		if p.Kind != holdWrite {
			continue
		}
		switch {
		case p.Err != "":
			v.fail(diagnostic{Relation: p.Relation, Mode: "ROW EXCLUSIVE",
				Detail: fmt.Sprintf("a %s writer probe failed: %s", p.Trigger, p.Err)}, p.Run)
		case p.TimedOut || p.Took > writeBound:
			v.fail(diagnostic{Relation: p.Relation, Mode: "ROW EXCLUSIVE",
				Detail: fmt.Sprintf("a %s writer probe waited %s, past its %s lock_timeout, while the migration held its lock for an upper bound of %s",
					p.Trigger, roundDuration(p.Took), writeBound, roundDuration(held[p.Relation])),
				key: p.Relation + "\x00writer\x00" + p.Trigger}, p.Run)
		}
	}
	return v
}

// evidence is what the summary names beside the verdicts: each kept relation's requests and their
// effective bounds, each wait, each grant bracket and hold, and the probes.
func (j judgement) evidence() []string {
	var lines []string
	for _, s := range j.Statements {
		for _, r := range s.Requests {
			if r.Created || !j.Kept[r.Relation] {
				continue
			}
			bound := "unknown (" + r.Timeout.Reason + ")"
			if r.Timeout.Known {
				bound = r.Timeout.Duration.String()
			}
			lines = append(lines, fmt.Sprintf("request %s %s: effective lock_timeout %s, statement %q", r.Relation, modeName(r.Mode), bound, firstLineOf(s.Text)))
		}
	}
	for _, tx := range j.Transactions {
		end := tx.ending()
		for _, lock := range tx.Locks {
			if lock.Relation == "" && lock.Object == "" {
				continue
			}
			object := cmp.Or(lock.Relation, lock.Object)
			if lock.Relation != "" && lock.Object != "" {
				object += " (" + lock.Object + ")"
			}
			if lock.WaitStart != nil {
				seen := "not seen ending"
				if lock.WaitSeenEnd != nil {
					seen = "seen ending by " + clockText(*lock.WaitSeenEnd)
				}
				lines = append(lines, fmt.Sprintf("wait %s %s (%s, transaction %s): waitstart %s, %s", object, modeName(lock.Mode), tx.Run, tx.Transaction, clockText(*lock.WaitStart), seen))
			}
			if lock.Granted && lockModeRank[lock.Mode] >= lockModeRank["RowShareLock"] {
				lines = append(lines, fmt.Sprintf("hold %s %s (%s, transaction %s, %s): grant bracket [%s, %s], transaction end by %s, hold upper bound %s",
					object, modeName(lock.Mode), tx.Run, tx.Transaction, end, clockText(lock.GrantAfter), clockText(lock.GrantBy), clockText(tx.End), roundDuration(lock.Hold)))
			}
		}
	}
	type probeKey struct{ run, relation, kind, trigger string }
	type probeSummary struct {
		count, timedOut, waited int
		longest                 time.Duration
		timeout                 time.Duration
	}
	summaries := map[probeKey]*probeSummary{}
	var order []probeKey
	for _, p := range j.Probes {
		key := probeKey{p.Run, p.Relation, p.Kind, p.Trigger}
		s := summaries[key]
		if s == nil {
			s = &probeSummary{timeout: p.LockTimeout}
			summaries[key] = s
			order = append(order, key)
		}
		s.count++
		s.longest = max(s.longest, p.Took)
		if p.TimedOut {
			s.timedOut++
		}
		if p.ObservedWaiting {
			s.waited++
		}
	}
	for _, key := range order {
		s := summaries[key]
		lines = append(lines, fmt.Sprintf("probes %s %s %s (%s): %d, lock_timeout %s, longest wait %s, %d seen waiting, %d timed out",
			key.kind, key.relation, key.trigger, key.run, s.count, s.timeout, roundDuration(s.longest), s.waited, s.timedOut))
	}
	return lines
}

// firstLineOf is the first line of SQL text that is not blank or a comment, at most 120 bytes.
func firstLineOf(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		if len(trimmed) > 120 {
			cut := 120
			for cut > 0 && trimmed[cut]&0xC0 == 0x80 {
				cut--
			}
			return trimmed[:cut] + "…"
		}
		return trimmed
	}
	return strings.TrimSpace(text)
}

func roundDuration(d time.Duration) time.Duration { return d.Round(time.Millisecond) }

// clockText is an instant of the server's clock as the summary prints it.
func clockText(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.UTC().Format("15:04:05.000000")
}
