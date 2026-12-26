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

const (
	ruleOneTable      = "one-table"
	ruleEveryPageList = "every-page-list"
	ruleReadProbe     = "read-probe"
	ruleHoldTimer     = "hold-timer"
	ruleWriteBound    = "write-bound"
)

const (
	writeBound          = 500 * time.Millisecond
	readMargin          = 500 * time.Millisecond
	holdBound           = 500 * time.Millisecond
	readerProbeHeadroom = 1500 * time.Millisecond
)

var lockModeRank = map[string]int{
	"AccessShareLock": 1, "RowShareLock": 2, "RowExclusiveLock": 3, "ShareUpdateExclusiveLock": 4,
	"ShareLock": 5, "ShareRowExclusiveLock": 6, "ExclusiveLock": 7, "AccessExclusiveLock": 8,
}

func shareOrStronger(mode string) bool { return lockModeRank[mode] >= lockModeRank["ShareLock"] }

func locksRows(mode string) bool { return mode == "RowExclusiveLock" || mode == "RowShareLock" }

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

type diagnostic struct {
	Relation string
	Mode     string
	Detail   string
	Runs     []string
	key      string
}

type verdict struct {
	Judged   bool
	Failures []diagnostic
	Note     string
}

func (v verdict) passed() bool { return v.Judged && len(v.Failures) == 0 }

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

type ruleVerdict struct {
	Rule    string
	Verdict *verdict
}

func (r *report) verdicts() []ruleVerdict {
	return []ruleVerdict{
		{ruleOneTable, &r.OneTable},
		{ruleEveryPageList, &r.EveryPageList},
		{ruleReadProbe, &r.ReadProbe},
		{ruleHoldTimer, &r.HoldTimer},
		{ruleWriteBound, &r.WriteBound},
	}
}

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

func remedy(rule string) string {
	if rule == ruleWriteBound {
		return "set local lock_timeout = '500ms' in the migration, before the statement"
	}
	return "one transaction per table, or a table of its own"
}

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

type observedLock struct {
	Relation    string
	Object      string
	Mode        string
	Granted     bool
	WaitStart   *time.Time
	WaitSeenEnd *time.Time
	GrantAfter  time.Time
	GrantBy     time.Time
	Hold        time.Duration
	Source      string
	Unresolved  bool
}

type observedTransaction struct {
	Run                 string
	PID                 int32
	Transaction         string
	End                 time.Time
	Committed           bool
	Locks               []observedLock
	Incarnation         incarnationKey
	UnresolvedReads     []int
	EndObserved         bool
	EndState            evidenceState
	ObservedThrough     time.Time
	ObservationFailures []string
}

func (tx observedTransaction) ending() string {
	if tx.Committed {
		return "committed its version row"
	}
	return "ended without a version row"
}

type probeResult struct {
	Run             string
	Relation        string
	Kind            string
	Trigger         string
	Transaction     string
	LockTimeout     time.Duration
	Took            time.Duration
	Started         time.Time
	Ended           time.Time
	TimedOut        bool
	ObservedWaiting bool
	Err             string
	Completion      string
	SQLState        string
	StatementError  string
	RollbackError   string
	CloseError      string
	Incarnation     incarnationKey
	ProbeIdentity   backendIdentity
}

type judgement struct {
	Migration     string
	Statements    []pgmigrate.StatementLock
	Catalog       catalog
	RunnerTimeout time.Duration
	Kept          map[string]bool
	List          everyPageList
	Transactions  []observedTransaction
	Probes        []probeResult
	Evidence      []string
	Failures      []string
	Refusals      []string
}

func judge(j judgement) report {
	r := report{Migration: j.Migration, Evidence: slices.Clone(j.Evidence), Failures: slices.Concat(j.Failures, j.Refusals)}
	for _, tx := range j.Transactions {
		for _, failure := range tx.ObservationFailures {
			if !slices.Contains(r.Failures, failure) && !slices.Contains(r.Failures, tx.Run+": "+failure) {
				r.Failures = append(r.Failures, failure)
			}
		}
	}
	r.OneTable = j.oneTable()
	r.EveryPageList = j.everyPageList()
	r.ReadProbe = j.readProbe()
	r.HoldTimer = j.holdTimer()
	r.WriteBound = j.writeBound()
	r.Evidence = append(r.Evidence, j.evidence()...)
	if len(r.Failures) > 0 {
		for _, v := range r.verdicts() {
			if v.Verdict.passed() {
				v.Verdict.Judged = false
				v.Verdict.Note = "this migration's evidence is incomplete (" + r.Failures[0] + ")"
			}
		}
	}
	return r
}

func (j judgement) staticRowTables() []string {
	rows := map[string]bool{}
	for _, s := range j.Statements {
		for _, name := range slices.Concat(s.RowEffects.Writes, s.RowEffects.RowLocks) {
			if j.Kept[name] && statementTargetsExisting(s, name) {
				rows[name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(rows))
}

func (j judgement) oneTable() verdict {
	v := verdict{Judged: true}
	staticRows := j.staticRowTables()
	if len(staticRows) > 1 {
		v.fail(diagnostic{
			Relation: strings.Join(staticRows, ", "),
			Mode:     "ROW EXCLUSIVE or ROW SHARE",
			Detail:   fmt.Sprintf("the migration's statements, their triggers and foreign keys write or lock rows of %d existing tables (typed reader)", len(staticRows)),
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
			if lock.Granted && locksRows(lock.Mode) && j.Catalog.byName[lock.Relation].Kind != "v" && !j.relationOnlyLock(lock.Relation, lock.Mode) {
				rows[lock.Relation] = append(rows[lock.Relation], modeName(lock.Mode))
			}
		}
		rowTables := maps.Clone(rows)
		var staticOnly []string
		if len(rows) > 0 {
			for _, name := range staticRows {
				if _, observed := rowTables[name]; !observed {
					rowTables[name] = nil
					staticOnly = append(staticOnly, name)
				}
			}
		}
		if len(strong) > 1 {
			v.fail(diagnostic{
				Relation: strings.Join(slices.Sorted(maps.Keys(strong)), ", "),
				Mode:     strings.Join(distinctModes(strong), ", "),
				Detail:   "one transaction holds or waits for SHARE or stronger on more than one existing table: " + describeTables(strong),
			}, tx.Run)
		}
		if len(rowTables) > 1 {
			detail := "one transaction writes or locks rows of more than one existing table: " + describeTables(rows)
			if len(staticOnly) > 0 {
				detail += "; typed reader row effects on: " + strings.Join(staticOnly, ", ")
			}
			v.fail(diagnostic{
				Relation: strings.Join(slices.Sorted(maps.Keys(rowTables)), ", "),
				Mode:     strings.Join(distinctModes(rows), ", "),
				Detail:   detail,
			}, tx.Run)
		}
	}
	return v
}

func (j judgement) relationOnlyLock(relation, mode string) bool {
	explained := false
	for _, statement := range j.Statements {
		if len(statement.Reasons) != 0 || slices.Contains(statement.RowEffects.Writes, relation) || slices.Contains(statement.RowEffects.RowLocks, relation) {
			return false
		}
		for _, request := range statement.Requests {
			if request.Relation != relation || request.Mode != mode || request.Created {
				continue
			}
			if !request.RelationOnly {
				return false
			}
			explained = true
		}
	}
	return explained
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

func (j judgement) everyPageList() verdict {
	v := verdict{Judged: true}
	for _, s := range j.Statements {
		for _, request := range s.Requests {
			if request.Created || request.Inactive || request.Mode != "AccessExclusiveLock" {
				continue
			}
			if entry, ok := j.Catalog.pageEntry(request.Relation, j.List); ok {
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
			if entry, ok := j.Catalog.pageEntry(lock.Relation, j.List); ok {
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

func readerBound(statements []pgmigrate.StatementLock, relation string) (time.Duration, string) {
	var bound time.Duration
	var requests []string
	unresolved := false
	for _, statement := range statements {
		for _, request := range statement.Requests {
			if request.Created || request.Inactive || request.Relation != strings.TrimPrefix(relation, "public.") || request.Mode != "AccessExclusiveLock" {
				continue
			}
			setting := request.Timeout.Duration.String()
			switch {
			case !request.Timeout.Known:
				setting = "unknown (" + request.Timeout.Reason + ")"
				unresolved = true
			case request.Timeout.Duration <= 0:
				setting = "0 (no finite bound)"
				unresolved = true
			case bound != 0 && bound != request.Timeout.Duration:
				unresolved = true
			default:
				bound = request.Timeout.Duration
			}
			requests = append(requests, fmt.Sprintf("%s in %q", setting, firstLineOf(statement.Text)))
		}
	}
	if len(requests) == 0 {
		return 0, ""
	}
	if unresolved {
		return 0, "unresolved request attribution: the ACCESS EXCLUSIVE requests on " + relation + " have conflicting or unknown effective lock_timeout values (" + strings.Join(requests, "; ") + ")"
	}
	return bound, "the unique effective lock_timeout of the ACCESS EXCLUSIVE requests on " + relation
}

func largestKnownBound(statements []pgmigrate.StatementLock, relation string, runner time.Duration) time.Duration {
	var largest time.Duration
	for _, s := range statements {
		for _, request := range s.Requests {
			if !request.Created && !request.Inactive && request.Relation == relation && request.Timeout.Known && request.Timeout.Duration > largest {
				largest = request.Timeout.Duration
			}
		}
	}
	if largest == 0 {
		return cmp.Or(runner, pgmigrate.LockTimeout)
	}
	return largest
}

func readerProbeTimeout(statements []pgmigrate.StatementLock, relation string, runner time.Duration) time.Duration {
	var largest time.Duration
	for _, statement := range statements {
		for _, request := range statement.Requests {
			if !request.Created && !request.Inactive && request.Relation == strings.TrimPrefix(relation, "public.") && request.Mode == "AccessExclusiveLock" && request.Timeout.Known {
				largest = max(largest, request.Timeout.Duration)
			}
		}
	}
	return cmp.Or(largest, runner, pgmigrate.LockTimeout) + readerProbeHeadroom
}

func (j judgement) readProbe() verdict {
	v := verdict{Judged: true}
	for _, p := range j.Probes {
		if p.Kind != holdRead {
			continue
		}
		bound, basis := readerBound(j.Statements, p.Relation)
		if p.Err != "" {
			v.fail(diagnostic{Relation: p.Relation, Mode: "ACCESS SHARE",
				Detail: fmt.Sprintf("a %s reader probe failed: %s", p.Trigger, p.Err)}, p.Run)
			continue
		}
		if bound == 0 {
			if p.Took <= readMargin {
				continue
			}
			if basis == "" {
				basis = "unresolved request attribution: no ACCESS EXCLUSIVE request explains a reader wait on " + p.Relation
			}
			v.fail(diagnostic{Relation: p.Relation, Mode: "ACCESS SHARE",
				Detail: fmt.Sprintf("a %s reader probe waited %s, but its request's lock bound cannot be judged: %s", p.Trigger, roundDuration(p.Took), basis)}, p.Run)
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

func (j judgement) holdTimer() verdict {
	v := verdict{Judged: true}
	for _, tx := range j.Transactions {
		for _, lock := range tx.Locks {
			if !lock.Granted || lock.Unresolved || !shareOrStronger(lock.Mode) || !j.Kept[lock.Relation] || lock.Hold <= holdBound {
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

func (j judgement) writeBound() verdict {
	v := verdict{Judged: true}
	type request struct{ relation, mode string }
	explained := map[request]bool{}
	for _, s := range j.Statements {
		where := fmt.Sprintf("statement %q", firstLineOf(s.Text))
		for _, r := range s.Requests {
			if r.Created || r.Inactive || !j.Kept[r.Relation] || !shareOrStronger(r.Mode) {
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

func (j judgement) evidence() []string {
	var lines []string
	for _, s := range j.Statements {
		for _, r := range s.Requests {
			if r.Created || !j.Kept[r.Relation] {
				continue
			}
			if r.Inactive {
				lines = append(lines, fmt.Sprintf("dependency %s %s: inventory only, not an executable lock request; statement %q", r.Relation, modeName(r.Mode), firstLineOf(s.Text)))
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
		lines = append(lines, tx.ObservationFailures...)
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
				if lock.Unresolved {
					lines = append(lines, fmt.Sprintf("hold %s %s (%s, transaction %s, %s): grant bracket [%s, %s], end unresolved, observed through %s, unresolved reads %v",
						object, modeName(lock.Mode), tx.Run, tx.Transaction, end, clockText(lock.GrantAfter), clockText(lock.GrantBy), clockText(tx.ObservedThrough), tx.UnresolvedReads))
					continue
				}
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
		if p.Completion != "" {
			lines = append(lines, fmt.Sprintf("probe %s %s (%s): %s; statement duration %s, lock_timeout %s", p.Kind, p.Relation, p.Run, p.Completion, roundDuration(p.Took), p.LockTimeout))
		}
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

func clockText(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.UTC().Format("15:04:05.000000")
}
