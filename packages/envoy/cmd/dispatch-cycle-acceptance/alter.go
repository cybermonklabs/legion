package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

// fileCopies is the list alter writes beside the copies it makes.
const fileCopies = "copies.json"

// What the evaluation of a copy must answer.
const (
	expectFail = "fail"
	expectPass = "pass"
)

// r4Deadline is R4's deadline, which an altered copy's cycle overruns.
const r4Deadline = 20 * time.Hour

// Copy is one copy alter made: its directory's name, what its evaluation must answer, for an
// altered copy the rule it must fail on, what the copy changes and the files it changes.
type Copy struct {
	Name   string   `json:"name"`
	Expect string   `json:"expect"`
	Rule   string   `json:"rule,omitempty"`
	What   string   `json:"what"`
	Files  []string `json:"files"`
}

// Copies is the list of copies alter made.
type Copies struct {
	Copies []Copy `json:"copies"`
}

// alteration is one copy cf-production's negative control lists, and the change that makes it from
// a passing record. Each change reads what it changes from the record, so it stays one fault on any
// record whose cycle, rebuilds and readings have the passing record's shape.
type alteration struct {
	Copy
	change func(r *Record) error
}

// alterations is every copy the negative control lists, twelve that fail, each on its own rule, and
// two that pass; five more that fail on a missing rule: copies that keep the spans a reading
// claims and empty its rows, which an hour that holds no row would otherwise read as a zero; and a
// relation past R1's threshold that the freeze did not freeze, which fails, and one it froze,
// which passes.
var alterations = []alteration{
	{Copy{Name: "pg-type-age-at-limit", Expect: expectFail, Rule: "age-reading", Files: []string{fileAges},
		What: "pg_type's last daily age is 200,000,000"}, alterPgTypeAge},
	{Copy{Name: "bound-crosses-limit", Expect: expectFail, Rule: "age-bound", Files: []string{fileXIDs},
		What: "every reading stays below 150,000,000, and the hour after the first daily read assigns 80,000,000 more transaction IDs, so an interval's bound crosses 200,000,000"}, alterBound},
	{Copy{Name: "embeddings-wraparound-after-deploy", Expect: expectFail, Rule: "wraparound", Files: []string{fileWraparounds},
		What: "a wraparound vacuum of the table started 14.5 h after the deploy"}, alterEmbeddingsWraparound},
	{Copy{Name: "cycle-unfinished-at-deadline", Expect: expectFail, Rule: "cycle-deadline", Files: []string{fileMeta},
		What: "the cycle became due 30 minutes more than R4's deadline before it ended, so it was unfinished at the deadline"}, alterDueEarlier},
	{Copy{Name: "vector-changes-a-tenth", Expect: expectFail, Rule: "write-rate", Files: []string{fileWriteCounts},
		What: "the cycle's first hour holds a tenth of the quietest same hour's update_vector writes"}, alterVectorChanges},
	{Copy{Name: "meaning-timeout-share-doubled", Expect: expectFail, Rule: "search-share", Files: []string{fileSearches},
		What: "the cycle's last hour's meaning-timeout share is twice the worst same hour's share before it"}, alterMeaningTimeouts},
	{Copy{Name: "release-failed-behind-maintenance", Expect: expectFail, Rule: "release", Files: []string{fileReleases},
		What: "the release applied during the cycle failed while its migration's wait named a maintenance backend"}, alterReleaseFailed},
	{Copy{Name: "replacement-without-scans", Expect: expectFail, Rule: "replacement-scans", Files: []string{fileIndexScans},
		What: "the last rebuilt index's old OID shows scans before its swap, and its replacement's idx_scan stays flat after it"}, alterReplacementFlat},
	{Copy{Name: "explain-inside-window", Expect: expectFail, Rule: "statement-in-window", Files: []string{fileStatements},
		What: "an EXPLAIN (ANALYZE) ran inside the traffic window"}, alterExplainInside},
	{Copy{Name: "write-counts-without-baseline", Expect: expectFail, Rule: "missing:write-counts", Files: []string{fileWriteCounts},
		What: "the write counts hold the cycle's hours alone, not the seven days before it"}, alterNoBaseline},
	{Copy{Name: "write-counts-rows-empty", Expect: expectFail, Rule: "missing:write-counts", Files: []string{fileWriteCounts},
		What: "the write counts keep their claimed spans and coverage and hold no row"}, alterWriteCountsEmpty},
	{Copy{Name: "write-counts-baseline-day-empty", Expect: expectFail, Rule: "missing:write-counts", Files: []string{fileWriteCounts},
		What: "the write counts hold no row of any class on the day before the cycle's first hour"}, alterWriteCountsDayEmpty},
	{Copy{Name: "write-counts-cycle-hour-empty", Expect: expectFail, Rule: "missing:write-counts", Files: []string{fileWriteCounts},
		What: "the write counts hold no row of any class in the cycle's last hour"}, alterWriteCountsHourEmpty},
	{Copy{Name: "search-records-rows-empty", Expect: expectFail, Rule: "missing:search-records", Files: []string{fileSearches},
		What: "the search records keep their claimed spans and hold no hour"}, alterSearchesEmpty},
	{Copy{Name: "search-records-cycle-hour-empty", Expect: expectFail, Rule: "missing:search-records", Files: []string{fileSearches},
		What: "the search records hold no entry for the cycle's last hour"}, alterSearchesHourEmpty},
	{Copy{Name: "platform-factor-missing", Expect: expectFail, Rule: "missing:platform-factor", Files: []string{filePlatform},
		What: "the record names no measured platform factor"}, alterNoFactor},
	{Copy{Name: "platform-factor-from-cycles", Expect: expectFail, Rule: "platform-factor", Files: []string{filePlatform},
		What: "the platform factor divides the two cycles' durations instead of their rebuild windows"}, alterFactorFromCycles},
	{Copy{Name: "relation-past-threshold-not-frozen", Expect: expectFail, Rule: "freeze-each-past-threshold", Files: []string{fileAges},
		What: "public.schema_migrations' first daily age is 152,000,000, past R1's threshold, no freeze line with outcome=done names it, and its next daily age is that age plus the transaction IDs assigned since"}, alterPastThresholdNotFrozen},
	{Copy{Name: "pg-authid-wraparound-reported", Expect: expectPass, Files: []string{fileWraparounds},
		What: "an 11-minute wraparound vacuum of pg_authid, a shared catalog, 14.5 h after the deploy: reported, not judged"}, alterAuthidWraparound},
	{Copy{Name: "catalog-reads-inside-window", Expect: expectPass, Files: []string{fileStatements},
		What: "the six catalog and statistics reads the check needs, run inside the traffic window"}, alterCatalogReadsInside},
	{Copy{Name: "relation-past-threshold-frozen", Expect: expectPass, Files: []string{fileAges, fileServerLines},
		What: "public.schema_migrations' first daily age is 152,000,000, past R1's threshold, the freeze's line with outcome=done names it an hour later, and its next daily age is the transaction IDs assigned since that line"}, alterPastThresholdFrozen},
}

// alter writes each copy of alterations, made from the record in from, under into, which must be
// empty or absent, and the list of them in into/copies.json.
func alter(from, into string) error {
	if entries, err := os.ReadDir(into); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s holds files; alter writes into an empty directory, so no earlier copy is taken for one of these", into)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(into, 0o700); err != nil {
		return err
	}
	var made Copies
	for _, alteration := range alterations {
		record, err := readRecord(from)
		if err != nil {
			return err
		}
		if err := alteration.change(record); err != nil {
			return fmt.Errorf("make %s: %w", alteration.Name, err)
		}
		if err := writeRecord(filepath.Join(into, alteration.Name), record); err != nil {
			return err
		}
		made.Copies = append(made.Copies, alteration.Copy)
	}
	return writeJSON(filepath.Join(into, fileCopies), made)
}

// recordCycle is the cycle of a record an alteration changes.
func recordCycle(r *Record) (cycle, error) {
	c, ok := deriveCycle(r)
	if !ok || c.End == nil {
		return cycle{}, errors.New("the record holds no complete cycle")
	}
	return c, nil
}

func alterPgTypeAge(r *Record) error {
	last := -1
	for at, reading := range r.Ages.Readings {
		if reading.Relation == "pg_catalog.pg_type" && (last < 0 || reading.ReadAt.After(r.Ages.Readings[last].ReadAt)) {
			last = at
		}
	}
	if last < 0 {
		return errors.New("no daily read of pg_catalog.pg_type")
	}
	r.Ages.Readings[last].Age = ageLimit
	return nil
}

func alterBound(r *Record) error {
	const below = 150_000_000
	for _, reading := range r.Ages.Readings {
		if reading.Age >= below {
			return fmt.Errorf("%s's reading %d is not below %d", reading.Relation, reading.Age, below)
		}
	}
	first := r.Ages.Readings[0].ReadAt
	for _, reading := range r.Ages.Readings {
		if reading.ReadAt.Before(first) {
			first = reading.ReadAt
		}
	}
	for at, point := range r.XIDs.Points {
		if !point.Start.Before(first) {
			r.XIDs.Points[at].Value += 80_000_000
			return nil
		}
	}
	return errors.New("no transaction-ID point after the first daily read")
}

func alterEmbeddingsWraparound(r *Record) error {
	start := r.Meta.DeployAt.Add(14*time.Hour + 30*time.Minute)
	r.Wraparounds.Vacuums = append(r.Wraparounds.Vacuums, Wraparound{Relation: r.Meta.Table, StartedAt: start, EndedAt: start.Add(40 * time.Minute),
		Line: `automatic aggressive vacuum to prevent wraparound of table "dispatch.` + r.Meta.Table + `": index scans: 0`})
	return nil
}

func alterDueEarlier(r *Record) error {
	c, err := recordCycle(r)
	if err != nil {
		return err
	}
	due := c.End.Add(-r4Deadline - 30*time.Minute)
	if due.Before(r.Meta.DeployAt) {
		return fmt.Errorf("a due time of %s would precede the deploy", stamp(due))
	}
	r.Meta.CycleDueAt = due
	return nil
}

func alterVectorChanges(r *Record) error {
	c, err := recordCycle(r)
	if err != nil {
		return err
	}
	hour := c.Start.UTC().Truncate(time.Hour)
	quietest := int64(math.MaxInt64)
	for day := 1; day <= baselineDays; day++ {
		quietest = min(quietest, countOf(r.WriteCounts.Hours, "update_vector", hour.Add(-time.Duration(day)*24*time.Hour)))
	}
	for at, row := range r.WriteCounts.Hours {
		if row.Class == "update_vector" && row.Hour.Equal(hour) {
			r.WriteCounts.Hours[at].N = quietest / 10
			return nil
		}
	}
	return fmt.Errorf("no update_vector count at %s", stamp(hour))
}

func alterMeaningTimeouts(r *Record) error {
	c, err := recordCycle(r)
	if err != nil {
		return err
	}
	hours := cycleHours(c, r.Meta.CollectedAt)
	last := hours[len(hours)-1]
	var worst SearchHour
	for _, hour := range r.Searches.Hours {
		for day := 1; day <= baselineDays; day++ {
			if hour.Hour.Equal(last.Add(-time.Duration(day)*24*time.Hour)) && higherShare(hour, worst) {
				worst = hour
			}
		}
	}
	if worst.Total == 0 {
		return fmt.Errorf("no search before %s's same hour", stamp(last))
	}
	for at, hour := range r.Searches.Hours {
		if hour.Hour.Equal(last) {
			meaning := int64(math.Ceil(2 * float64(worst.Bad) / float64(worst.Total) * float64(hour.Total)))
			r.Searches.Hours[at].MeaningTimeout = meaning
			r.Searches.Hours[at].Bad = hour.Failed + hour.TimedOut + meaning
			return nil
		}
	}
	return fmt.Errorf("no search records at %s", stamp(last))
}

func alterReleaseFailed(r *Record) error {
	c, err := recordCycle(r)
	if err != nil {
		return err
	}
	for at, release := range r.Releases.Releases {
		if release.AppliedAt.Before(c.Start) || release.AppliedAt.After(*c.End) {
			continue
		}
		waited := release.AppliedAt.Add(2 * time.Second)
		r.Releases.Releases[at].Outcome = "failed"
		r.Releases.Releases[at].Waits = append(release.Waits, Wait{At: waited, Waiter: "migration of release " + release.Commit,
			Blocker: "dispatch-maintenance:cleanup", Maintenance: true, Waited: Duration(40 * time.Second)})
		r.Releases.Releases[at].Lines = append(release.Lines, fmt.Sprintf(
			`time=%s level=ERROR msg="dispatch: migrate database" error="canceling statement due to lock timeout"`, waited.Add(40*time.Second).Format(time.RFC3339Nano)))
		return nil
	}
	return errors.New("no release applied during the cycle")
}

func alterReplacementFlat(r *Record) error {
	c, err := recordCycle(r)
	if err != nil {
		return err
	}
	rebuilt := rebuildsOf(r, r.Meta.Table, c.Start, *c.End)
	if len(rebuilt) == 0 {
		return errors.New("the cycle holds no completed rebuild")
	}
	last := rebuilt[len(rebuilt)-1]
	var before *IndexScan
	for at, reading := range r.IndexScans.Readings {
		if reading.Index == last.index && reading.OID == last.oidBefore && (before == nil || reading.ReadAt.After(before.ReadAt)) {
			before = &r.IndexScans.Readings[at]
		}
	}
	if before == nil {
		return fmt.Errorf("no reading of %s's old OID", last.index)
	}
	scanned := before.IdxScan + 600
	readings := r.IndexScans.Readings
	for at, reading := range readings {
		if reading.Index == last.index && reading.OID == last.oidAfter {
			readings[at].IdxScan = scanned
		}
	}
	r.IndexScans.Readings = append(readings, IndexScan{ReadAt: last.line.At.Add(-time.Minute), Index: last.index, OID: last.oidBefore, IdxScan: scanned})
	return nil
}

func alterExplainInside(r *Record) error {
	c, err := recordCycle(r)
	if err != nil {
		return err
	}
	r.Statements.Statements = append(r.Statements.Statements, Statement{At: c.Start.Add(74 * time.Minute),
		Purpose: "diagnostic EXPLAIN (ANALYZE) of the issue search's meaning statement",
		SQL:     "explain (analyze, format json) select 1 from embeddings e where e.kind = $1 order by e.embedding <=> $2::vector limit 20",
		CanScan: true})
	return nil
}

func alterNoBaseline(r *Record) error {
	counts := r.WriteCounts
	counts.BaselineFrom, counts.BaselineTo = nil, nil
	counts.Hours = slices.DeleteFunc(counts.Hours, func(row ClassHour) bool { return row.Hour.Before(counts.CycleFrom) })
	return nil
}

func alterWriteCountsEmpty(r *Record) error {
	if len(r.WriteCounts.Hours) == 0 {
		return errors.New("the write counts hold no row to take out")
	}
	r.WriteCounts.Hours = []ClassHour{}
	return nil
}

func alterWriteCountsDayEmpty(r *Record) error {
	c, err := recordCycle(r)
	if err != nil {
		return err
	}
	first := c.Start.UTC().Truncate(time.Hour)
	return dropWriteCounts(r, first.Add(-24*time.Hour), first)
}

func alterWriteCountsHourEmpty(r *Record) error {
	c, err := recordCycle(r)
	if err != nil {
		return err
	}
	hours := cycleHours(c, r.Meta.CollectedAt)
	last := hours[len(hours)-1]
	return dropWriteCounts(r, last, last.Add(time.Hour))
}

// dropWriteCounts takes out every row of the write counts from from to to.
func dropWriteCounts(r *Record, from, to time.Time) error {
	held := len(r.WriteCounts.Hours)
	r.WriteCounts.Hours = slices.DeleteFunc(r.WriteCounts.Hours, func(row ClassHour) bool { return !row.Hour.Before(from) && row.Hour.Before(to) })
	if len(r.WriteCounts.Hours) == held {
		return fmt.Errorf("no write count from %s to %s", stamp(from), stamp(to))
	}
	return nil
}

func alterSearchesEmpty(r *Record) error {
	if len(r.Searches.Hours) == 0 {
		return errors.New("the search records hold no hour to take out")
	}
	r.Searches.Hours = []SearchHour{}
	return nil
}

func alterSearchesHourEmpty(r *Record) error {
	c, err := recordCycle(r)
	if err != nil {
		return err
	}
	hours := cycleHours(c, r.Meta.CollectedAt)
	last := hours[len(hours)-1]
	held := len(r.Searches.Hours)
	r.Searches.Hours = slices.DeleteFunc(r.Searches.Hours, func(hour SearchHour) bool { return hour.Hour.Equal(last) })
	if len(r.Searches.Hours) == held {
		return fmt.Errorf("no search records at %s", stamp(last))
	}
	return nil
}

func alterNoFactor(r *Record) error {
	r.Platform.Factor, r.Platform.Estimate, r.Platform.Note = 0, 0, ""
	return nil
}

func alterFactorFromCycles(r *Record) error {
	p := r.Platform
	p.Factor = float64(p.Cycle) / float64(p.Copy.Cycle)
	estimate := time.Duration(p.Factor*float64(p.Copy.RebuildWindow) + math.Pow(p.Factor, 1.8)*float64(p.Copy.GraphRepair) + p.Factor*float64(p.Copy.CleanupRest))
	p.Estimate, p.EstimatePassesDeadline = Duration(estimate), estimate > time.Duration(p.Deadline)
	p.Note = fmt.Sprintf("at f = %.3f the estimate of the cycle is %s, against the deadline of %s", p.Factor, estimate.Round(time.Second), time.Duration(p.Deadline))
	return nil
}

func alterAuthidWraparound(r *Record) error {
	start := r.Meta.DeployAt.Add(14*time.Hour + 30*time.Minute)
	r.Wraparounds.Vacuums = append(r.Wraparounds.Vacuums, Wraparound{Relation: "pg_catalog.pg_authid", StartedAt: start, EndedAt: start.Add(11 * time.Minute),
		Line: `automatic aggressive vacuum to prevent wraparound of table "dispatch.pg_catalog.pg_authid": index scans: 0`})
	return nil
}

// catalogReads are the catalog and statistics reads the check runs inside the traffic window, each
// naming the table it reads as a parameter.
var catalogReads = []Statement{
	{Purpose: "the table's indexes in pg_class", SQL: "select c.oid, c.relname from pg_class c where c.oid in (select indexrelid from pg_index where indrelid = $1::regclass)"},
	{Purpose: "the table's indexes in pg_index", SQL: "select i.indexrelid, i.indisvalid from pg_index i where i.indrelid = $1::regclass"},
	{Purpose: "idx_scan of the table's indexes", SQL: "select s.schemaname || '.' || s.indexrelname, s.indexrelid, s.idx_scan from pg_stat_user_indexes s where s.relid = $1::regclass"},
	{Purpose: "the table's statistics", SQL: "select n_tup_upd, n_tup_del, vacuum_count from pg_stat_user_tables where relid = $1::regclass"},
	{Purpose: "the write counts of the hour", SQL: "select date_trunc('hour', at), class, sum(n) from public.embeddings_write_counts where at >= $1 and at < $2 group by 1, 2"},
	{Purpose: "legion_read.activity()", SQL: "select * from legion_read.activity()"},
}

func alterCatalogReadsInside(r *Record) error {
	c, err := recordCycle(r)
	if err != nil {
		return err
	}
	for at, read := range catalogReads {
		read.At = c.End.Add(time.Duration(at) * time.Minute)
		r.Statements.Statements = append(r.Statements.Statements, read)
	}
	return nil
}

// pastThresholdRelation is the table the past-threshold copies move past R1's threshold: an
// application table with a daily reading on each day of the record.
const pastThresholdRelation = "public.schema_migrations"

func alterPastThresholdNotFrozen(r *Record) error { return pastThreshold(r, false) }

func alterPastThresholdFrozen(r *Record) error { return pastThreshold(r, true) }

// pastThreshold sets pastThresholdRelation's first daily age 2,000,000 past R1's threshold. Where
// frozen, the freeze's line with outcome=done names it an hour after that reading, and its next
// daily age is the transaction IDs the instance assigned from that line to the reading; otherwise
// no line names it, and its next daily age is the first plus those assigned between the two
// readings. Either way no age rule fails beside the rule the copy is for.
func pastThreshold(r *Record, frozen bool) error {
	var series []int
	for at, reading := range r.Ages.Readings {
		if reading.Relation == pastThresholdRelation {
			series = append(series, at)
		}
	}
	if len(series) < 2 {
		return fmt.Errorf("%s has %d daily readings, not two", pastThresholdRelation, len(series))
	}
	slices.SortFunc(series, func(a, b int) int { return r.Ages.Readings[a].ReadAt.Compare(r.Ages.Readings[b].ReadAt) })
	first, next := &r.Ages.Readings[series[0]], &r.Ages.Readings[series[1]]
	first.Age = freezeThreshold + 2_000_000
	from := first.ReadAt
	if frozen {
		from = first.ReadAt.Add(time.Hour)
	}
	assigned, covered := assignedBetween(r.XIDs.Points, from, next.ReadAt)
	if !covered {
		return fmt.Errorf("the transaction IDs assigned from %s to %s are not all read", stamp(from), stamp(next.ReadAt))
	}
	if !frozen {
		next.Age = first.Age + assigned
		return nil
	}
	before, _ := assignedBetween(r.XIDs.Points, first.ReadAt, from)
	next.Age = assigned
	r.ServerLines.Lines = append(r.ServerLines.Lines, ServerLine{At: from, Level: "INFO", Message: freezeLine, Fields: map[string]string{
		"table": pastThresholdRelation, "age_before": strconv.FormatInt(first.Age+before, 10), "outcome": "done",
		"age_after": "1200", "index_scans": "0"}})
	return nil
}
