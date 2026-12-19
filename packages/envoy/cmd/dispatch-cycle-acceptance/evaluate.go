package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// ageLimit is the age at which autovacuum starts a wraparound vacuum on production
// (autovacuum_freeze_max_age): a reading or an interval's bound that reaches it fails.
const ageLimit = 200_000_000

// freezeThreshold is R1's threshold on production: autovacuum_freeze_max_age (ageLimit) less
// hnswfreeze.Margin, 150,000,000. The freeze vacuums a relation whose age passes it.
const freezeThreshold = ageLimit - hnswfreeze.Margin

// freezeLine is the message of the freeze's line for each relation past the threshold
// (hnswfreeze's Pass), whose outcome is done for a completed run.
const freezeLine = "dispatch: HNSW freeze"

// writeClasses are embeddings_write_counts' classes, each judged on its own.
var writeClasses = []string{"insert", "delete", "update_embed", "update_vector", "update_keep"}

// baselineDays is how many days before the cycle the write rate and the search share are read.
const baselineDays = 7

// readingSlack is how far from the window's start or end a reading of idx_scan may be and still
// stand for it, and hourGap the longest gap between two readings of the window: collect reads each
// hour from a loop that sleeps between reads, so a reading is late by that loop's step.
const (
	readingSlack = 15 * time.Minute
	hourGap      = 75 * time.Minute
)

// trafficTail is how long after the cycle's end the traffic window runs: cf-production reads the
// API's traffic from the cycle's start to one hour after its end.
const trafficTail = time.Hour

// rules is every rule a verdict can name, in the order the evaluation applies them. testdata's
// README describes each.
var rules = []string{
	"missing:record", "missing:server-lines", "missing:cycle", "missing:ages", "missing:activity", "missing:shared-ages",
	"missing:transaction-ids", "missing:wraparound-vacuums", "missing:write-counts", "missing:search-records",
	"missing:index-scans", "missing:releases", "missing:statement-times", "missing:plans", "missing:growth",
	"missing:platform-factor",
	"cycle-deadline", "age-reading", "age-bound", "wraparound", "freeze-each-past-threshold", "write-rate", "search-share",
	"release", "replacement-scans", "statement-in-window", "plan-scan", "platform-factor",
}

// Failure is one failing rule of a verdict and what failed it.
type Failure struct {
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
}

// Verdict is the evaluation of one record: pass, or each rule that failed with the first in Rule,
// and what the check reports without judging.
type Verdict struct {
	Check    string    `json:"check"`
	Pass     bool      `json:"pass"`
	Rule     string    `json:"rule,omitempty"`
	Failures []Failure `json:"failures"`
	Reported Reported  `json:"reported"`
}

// Reported is what the evaluation reports and does not judge: the cycle and its statements, every
// give-way, cancel, failure and restart, the freeze's progress, the growth, the platform factor and
// the shared catalogs.
type Reported struct {
	Cycle                  ReportedCycle    `json:"cycle"`
	Rebuilds               []ServerLine     `json:"rebuilds"`
	Cleanups               []ServerLine     `json:"cleanups"`
	GaveWay                []ServerLine     `json:"gave_way"`
	Refused                int              `json:"refused"`
	NotCompleted           []ServerLine     `json:"not_completed"`
	Freezes                int              `json:"freezes"`
	OldestRelation         *ServerLine      `json:"oldest_relation"`
	OldestSnapshot         *ActivityRow     `json:"oldest_snapshot"`
	SharedCatalogs         ReportedShared   `json:"shared_catalogs"`
	StatementsInsideWindow int              `json:"statements_inside_window"`
	DiskGrowthBytes        *int64           `json:"disk_growth_bytes"`
	WALWrittenBytes        *int64           `json:"wal_written_bytes"`
	Platform               *ReportedFactor  `json:"platform"`
	SearchSteps            map[string]int64 `json:"search_step_p90_us_worst_cycle_hour"`
}

// ReportedCycle is the cycle as the server's lines give it, and its traffic window.
type ReportedCycle struct {
	DueAt       time.Time  `json:"due_at"`
	Start       time.Time  `json:"start"`
	End         *time.Time `json:"end"`
	WindowEnd   time.Time  `json:"window_end"`
	DeadlineAt  time.Time  `json:"deadline_at"`
	RebuildEnds *time.Time `json:"last_rebuild_end"`
}

// ReportedShared is the condition of the catalogs shared by every database, reported, not judged.
type ReportedShared struct {
	OldestAge   int64        `json:"oldest_age"`
	Oldest      string       `json:"oldest"`
	Wraparounds []Wraparound `json:"wraparound_vacuums"`
}

// ReportedFactor is the platform factor and the estimate at it, recomputed from the record.
type ReportedFactor struct {
	Factor                 float64  `json:"factor"`
	Estimate               Duration `json:"estimate"`
	EstimatePassesDeadline bool     `json:"estimate_passes_deadline"`
	Note                   string   `json:"note"`
}

// cycle is a cycle as the server's lines give it: the start of its first rebuild at or after the
// time it became due, and the end of the first cycle cleanup that completed after that.
type cycle struct {
	Start time.Time
	End   *time.Time
}

// windowEnd is the end of the traffic window: one hour after the cycle's end, or the record's end
// for a cycle that has not ended.
func (c cycle) windowEnd(collected time.Time) time.Time {
	if c.End != nil {
		return c.End.Add(trafficTail)
	}
	return collected
}

// last is the cycle's end, or the record's end for a cycle that has not ended.
func (c cycle) last(collected time.Time) time.Time {
	if c.End != nil {
		return *c.End
	}
	return collected
}

// evaluation is one evaluate's state: the record, its deadline, the failures so far and what it
// reports.
type evaluation struct {
	record   *Record
	deadline time.Duration
	failures []Failure
	reported Reported
}

func (e *evaluation) fail(rule, format string, args ...any) {
	e.failures = append(e.failures, Failure{Rule: rule, Detail: fmt.Sprintf(format, args...)})
}

// evaluate applies every failing rule of cf-production's negative control to record, with deadline
// R4's time from the cycle's due time to its end. A reading the record lacks fails on that
// reading's missing rule; a rule that needs a missing reading is not applied, so one absence fails
// once.
func evaluate(record *Record, deadline time.Duration) Verdict {
	e := &evaluation{record: record, deadline: deadline}
	e.run()
	verdict := Verdict{Check: "cf-production", Pass: len(e.failures) == 0, Failures: e.failures, Reported: e.reported}
	if verdict.Failures == nil {
		verdict.Failures = []Failure{}
	}
	if !verdict.Pass {
		verdict.Rule = e.failures[0].Rule
	}
	return verdict
}

func (e *evaluation) run() {
	r := e.record
	if r.Meta == nil {
		e.fail("missing:record", "%s is absent", fileMeta)
		return
	}
	meta := r.Meta
	e.reported.Cycle.DueAt = meta.CycleDueAt
	e.reported.Cycle.DeadlineAt = meta.CycleDueAt.Add(e.deadline)
	e.ages()
	e.activity()
	e.wraparounds()
	if r.ServerLines == nil {
		e.fail("missing:server-lines", "%s is absent", fileServerLines)
		e.otherReadingsPresent()
		return
	}
	if r.ServerLines.ReadFrom.After(meta.From) || r.ServerLines.ReadTo.Before(meta.CollectedAt) {
		e.fail("missing:server-lines", "the server's lines were read from %s to %s, not the whole record from %s to %s",
			stamp(r.ServerLines.ReadFrom), stamp(r.ServerLines.ReadTo), stamp(meta.From), stamp(meta.CollectedAt))
	}
	e.reportLines()
	e.freezes()
	c, ok := deriveCycle(r)
	if !ok {
		if !meta.CollectedAt.Before(meta.CycleDueAt.Add(e.deadline)) {
			e.fail("cycle-deadline", "no rebuild of %s's cycle started between its due time %s and the deadline %s",
				meta.Table, stamp(meta.CycleDueAt), stamp(meta.CycleDueAt.Add(e.deadline)))
		} else {
			e.fail("missing:cycle", "the record ends at %s, before %s's cycle started and before its deadline", stamp(meta.CollectedAt), meta.Table)
		}
		e.otherReadingsPresent()
		return
	}
	e.reported.Cycle.Start, e.reported.Cycle.End = c.Start, c.End
	e.reported.Cycle.WindowEnd = c.windowEnd(meta.CollectedAt)
	e.cycleDeadline(c)
	e.writeRate(c)
	e.searchShare(c)
	e.releases(c)
	rebuilt := rebuildsOf(r, meta.Table, c.Start, c.last(meta.CollectedAt))
	e.indexScanCoverage(c, rebuilt)
	e.failures = append(e.failures, windowFailures(r, rebuilt, c.Start, c.windowEnd(meta.CollectedAt), &e.reported.StatementsInsideWindow)...)
	e.growth(c)
	e.platform(c, rebuilt)
}

// otherReadingsPresent fails each reading's missing rule for a record whose cycle could not be
// read, so a record without its server lines still names every other reading it lacks.
func (e *evaluation) otherReadingsPresent() {
	r := e.record
	for _, member := range []struct {
		absent bool
		rule   string
		file   string
	}{
		{r.WriteCounts == nil, "missing:write-counts", fileWriteCounts}, {r.Searches == nil, "missing:search-records", fileSearches},
		{r.IndexScans == nil, "missing:index-scans", fileIndexScans}, {r.Releases == nil, "missing:releases", fileReleases},
		{r.Statements == nil, "missing:statement-times", fileStatements}, {r.Plans == nil, "missing:plans", filePlans},
		{r.Growth == nil, "missing:growth", fileGrowth}, {r.Platform == nil, "missing:platform-factor", filePlatform},
	} {
		if member.absent {
			e.fail(member.rule, "%s is absent", member.file)
		}
	}
}

// deriveCycle reads the cycle of the record's table from the server's lines: the first rebuild
// started at or after the cycle's due time, and the first cleanup of the table that completed after
// that start.
func deriveCycle(record *Record) (cycle, bool) {
	if record.Meta == nil || record.ServerLines == nil {
		return cycle{}, false
	}
	table, due := record.Meta.Table, record.Meta.CycleDueAt
	var c cycle
	found := false
	for _, line := range sortedLines(record.ServerLines.Lines) {
		switch {
		case !found && line.Message == indexupkeep.LineStarted && line.Fields["table"] == table &&
			line.Fields["statement"] == string(indexupkeep.StatementRebuild) && !line.At.Before(due):
			c.Start, found = line.At, true
		case found && line.Message == indexupkeep.LineCleanup && line.Fields["table"] == table &&
			completed(line.Fields["outcome"]) && line.At.After(c.Start):
			end := line.At
			c.End = &end
			return c, true
		}
	}
	return c, found
}

func completed(outcome string) bool {
	return outcome == string(indexupkeep.OutcomeCompleted) || outcome == string(indexupkeep.OutcomeCompletedFound)
}

func sortedLines(lines []ServerLine) []ServerLine {
	sorted := slices.Clone(lines)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].At.Before(sorted[j].At) })
	return sorted
}

func (e *evaluation) cycleDeadline(c cycle) {
	meta := e.record.Meta
	deadlineAt := meta.CycleDueAt.Add(e.deadline)
	switch {
	case c.End == nil && !meta.CollectedAt.Before(deadlineAt):
		e.fail("cycle-deadline", "%s's cycle, due at %s, had not ended at its deadline %s", meta.Table, stamp(meta.CycleDueAt), stamp(deadlineAt))
	case c.End == nil:
		e.fail("missing:cycle", "the record ends at %s, before %s's cycle ended and before its deadline %s", stamp(meta.CollectedAt), meta.Table, stamp(deadlineAt))
	case c.End.After(deadlineAt):
		e.fail("cycle-deadline", "%s's cycle, due at %s, ended at %s, after its deadline %s", meta.Table, stamp(meta.CycleDueAt), stamp(*c.End), stamp(deadlineAt))
	}
}

// ages applies the age rules: each daily read and each oldest-relation line is a reading, and
// between two readings of one relation its age is at most the earlier reading plus the
// transaction IDs the instance assigned between them.
func (e *evaluation) ages() {
	r := e.record
	meta := r.Meta
	if r.SharedAges == nil {
		e.fail("missing:shared-ages", "%s is absent", fileSharedAges)
	} else {
		for _, reading := range r.SharedAges.Readings {
			if reading.Age > e.reported.SharedCatalogs.OldestAge {
				e.reported.SharedCatalogs.OldestAge, e.reported.SharedCatalogs.Oldest = reading.Age, reading.Relation
			}
		}
	}
	if r.Ages == nil {
		e.fail("missing:ages", "%s is absent", fileAges)
		if r.XIDs == nil {
			e.fail("missing:transaction-ids", "%s is absent", fileXIDs)
		}
		return
	}
	for day := meta.From.UTC().Truncate(24 * time.Hour); day.Before(meta.CollectedAt); day = day.Add(24 * time.Hour) {
		if !slices.ContainsFunc(r.Ages.Readings, func(reading AgeReading) bool {
			return !reading.ReadAt.Before(day) && reading.ReadAt.Before(day.Add(24*time.Hour))
		}) {
			e.fail("missing:ages", "no catalog read of the relations' ages on %s", day.Format(time.DateOnly))
		}
	}
	readings := slices.Clone(r.Ages.Readings)
	if r.ServerLines != nil {
		for _, line := range r.ServerLines.Lines {
			if line.Message != hnswfreeze.OldestRelationMessage {
				continue
			}
			age, ageErr := strconv.ParseInt(line.Fields["age"], 10, 64)
			at, atErr := time.Parse(time.RFC3339Nano, line.Fields["read_at"])
			if ageErr != nil || atErr != nil {
				e.fail("missing:ages", "an oldest-relation line at %s names no age or reading time it can be read by", stamp(line.At))
				continue
			}
			readings = append(readings, AgeReading{ReadAt: at, Relation: line.Fields["relation"], Age: age})
		}
	}
	byRelation := map[string][]AgeReading{}
	for _, reading := range readings {
		if reading.Age >= ageLimit {
			e.fail("age-reading", "%s's age read at %s is %d, at or past %d", reading.Relation, stamp(reading.ReadAt), reading.Age, int64(ageLimit))
		}
		byRelation[reading.Relation] = append(byRelation[reading.Relation], reading)
	}
	if r.XIDs == nil {
		e.fail("missing:transaction-ids", "%s is absent", fileXIDs)
		return
	}
	relations := slices.Sorted(maps.Keys(byRelation))
	for _, relation := range relations {
		series := byRelation[relation]
		sort.SliceStable(series, func(i, j int) bool { return series[i].ReadAt.Before(series[j].ReadAt) })
		for at := 1; at < len(series); at++ {
			earlier, later := series[at-1], series[at]
			assigned, covered := assignedBetween(r.XIDs.Points, earlier.ReadAt, later.ReadAt)
			if !covered {
				e.fail("missing:transaction-ids", "the transaction IDs assigned from %s to %s are not all read", stamp(earlier.ReadAt), stamp(later.ReadAt))
				continue
			}
			if bound := earlier.Age + assigned; bound >= ageLimit {
				e.fail("age-bound", "%s's age between %s and %s is bounded by %d + %d = %d, at or past %d",
					relation, stamp(earlier.ReadAt), stamp(later.ReadAt), earlier.Age, assigned, bound, int64(ageLimit))
			}
		}
	}
}

// activity fails a record without a read of legion_read.activity() on each UTC day of the
// acceptance, and reports the session whose snapshot held the removable cutoff furthest back.
func (e *evaluation) activity() {
	r := e.record
	if r.Activity == nil {
		e.fail("missing:activity", "%s is absent", fileActivity)
		return
	}
	for day := r.Meta.From.UTC().Truncate(24 * time.Hour); day.Before(r.Meta.CollectedAt); day = day.Add(24 * time.Hour) {
		if !slices.ContainsFunc(r.Activity.Reads, func(read ActivityRead) bool {
			return !read.ReadAt.Before(day) && read.ReadAt.Before(day.Add(24*time.Hour))
		}) {
			e.fail("missing:activity", "no read of legion_read.activity() on %s", day.Format(time.DateOnly))
		}
	}
	for _, read := range r.Activity.Reads {
		for _, row := range read.Rows {
			if row.XminAge != nil && (e.reported.OldestSnapshot == nil || *row.XminAge > *e.reported.OldestSnapshot.XminAge) {
				oldest := row
				e.reported.OldestSnapshot = &oldest
			}
		}
	}
}

// assignedBetween is the transaction IDs the instance assigned between from and to: every point
// that overlaps the span, counted whole, so the sum bounds the span's own from above. covered is
// false where the points leave part of the span unread.
func assignedBetween(points []XIDPoint, from, to time.Time) (int64, bool) {
	var overlapping []XIDPoint
	for _, point := range points {
		if point.End.After(from) && point.Start.Before(to) {
			overlapping = append(overlapping, point)
		}
	}
	sort.SliceStable(overlapping, func(i, j int) bool { return overlapping[i].Start.Before(overlapping[j].Start) })
	reach := from
	var sum int64
	for _, point := range overlapping {
		if point.Start.After(reach) {
			return 0, false
		}
		if point.End.After(reach) {
			reach = point.End
		}
		sum += point.Value
	}
	return sum, !reach.Before(to)
}

// wraparounds fails a wraparound vacuum, started after the deploy, of any relation of Dispatch's
// database but a shared catalog (collect keeps only that database's, parseWraparound), and reports
// those of the shared catalogs, which the check does not judge. These are the relations the freeze
// may vacuum as production runs: autovacuum never vacuums a temporary table, and Dispatch's login,
// through cloudsqlsuperuser, may vacuum every other relation of its database. Where that would not
// hold, the rule can only fail more, never pass a wraparound the freeze should have prevented.
func (e *evaluation) wraparounds() {
	r := e.record
	meta := r.Meta
	if r.Wraparounds == nil {
		e.fail("missing:wraparound-vacuums", "%s is absent", fileWraparounds)
		return
	}
	if r.Wraparounds.ReadFrom.After(meta.From) || r.Wraparounds.ReadTo.Before(meta.CollectedAt) {
		e.fail("missing:wraparound-vacuums", "the instance log was read from %s to %s, not the whole record from %s to %s",
			stamp(r.Wraparounds.ReadFrom), stamp(r.Wraparounds.ReadTo), stamp(meta.From), stamp(meta.CollectedAt))
	}
	if r.SharedAges == nil {
		return // which relations are shared is the catalog's own list, which the record lacks
	}
	shared := map[string]bool{}
	for _, reading := range r.SharedAges.Readings {
		shared[reading.Relation] = true
	}
	for _, vacuum := range r.Wraparounds.Vacuums {
		switch {
		case shared[vacuum.Relation]:
			e.reported.SharedCatalogs.Wraparounds = append(e.reported.SharedCatalogs.Wraparounds, vacuum)
		case vacuum.StartedAt.After(meta.DeployAt):
			e.fail("wraparound", "a wraparound vacuum of %s started at %s, after the deploy at %s", vacuum.Relation, stamp(vacuum.StartedAt), stamp(meta.DeployAt))
		}
	}
}

// freezes applies freeze-each-past-threshold, R4's "the job freezes each such relation that
// passes R1's threshold": each relation the freeze may vacuum (a table or materialized view of the
// daily ages) whose daily age reading passes R1's threshold, autovacuum_freeze_max_age less
// 50,000,000 (150,000,000 on production), has a `dispatch: HNSW freeze` line naming it with
// outcome=done after that reading and before its next daily reading, or its next daily reading no
// longer passes the threshold. A TOAST table is judged through its table, whose reading is the
// older of the two. A relation's last daily reading, which no reading follows, is left to the age
// rules.
func (e *evaluation) freezes() {
	r := e.record
	if r.Ages == nil {
		return // missing:ages names the absence
	}
	done := map[string][]time.Time{}
	for _, line := range r.ServerLines.Lines {
		if line.Message == freezeLine && line.Fields["outcome"] == "done" {
			done[line.Fields["table"]] = append(done[line.Fields["table"]], line.At)
		}
	}
	byRelation := map[string][]AgeReading{}
	for _, reading := range r.Ages.Readings {
		if reading.Kind == "r" || reading.Kind == "m" {
			byRelation[reading.Relation] = append(byRelation[reading.Relation], reading)
		}
	}
	for _, relation := range slices.Sorted(maps.Keys(byRelation)) {
		series := byRelation[relation]
		sort.SliceStable(series, func(i, j int) bool { return series[i].ReadAt.Before(series[j].ReadAt) })
		for at := 0; at+1 < len(series); at++ {
			reading, next := series[at], series[at+1]
			if reading.Age <= freezeThreshold || next.Age <= freezeThreshold {
				continue
			}
			if slices.ContainsFunc(done[relation], func(t time.Time) bool { return t.After(reading.ReadAt) && t.Before(next.ReadAt) }) {
				continue
			}
			e.fail("freeze-each-past-threshold", "%s's age read at %s is %d, past R1's threshold %d; no %q line with outcome=done names it before its next reading at %s, which reads %d",
				relation, stamp(reading.ReadAt), reading.Age, int64(freezeThreshold), freezeLine, stamp(next.ReadAt), next.Age)
		}
	}
}

// cycleHours is each UTC hour the cycle runs in, from its start's hour to the hour of its end.
func cycleHours(c cycle, collected time.Time) []time.Time {
	var hours []time.Time
	for hour := c.Start.UTC().Truncate(time.Hour); hour.Before(c.last(collected)); hour = hour.Add(time.Hour) {
		hours = append(hours, hour)
	}
	return hours
}

// baselineRead reports, as a failure detail, why a read of the seven days before the cycle and of
// the cycle's own hours does not cover what the rules compare; "" where it does.
func baselineRead(from, to *time.Time, cycleFrom, cycleTo time.Time, hours []time.Time) string {
	if from == nil || to == nil {
		return "no read of the seven days before the cycle"
	}
	first := hours[0]
	if to.Sub(*from) < baselineDays*24*time.Hour || from.After(first.Add(-baselineDays*24*time.Hour)) || to.After(first) {
		return fmt.Sprintf("the read of the days before the cycle runs from %s to %s, not the seven days before %s", stamp(*from), stamp(*to), stamp(first))
	}
	if cycleFrom.After(first) || cycleTo.Before(hours[len(hours)-1].Add(time.Hour)) {
		return fmt.Sprintf("the read of the cycle's hours runs from %s to %s, not %s to %s", stamp(cycleFrom), stamp(cycleTo), stamp(first), stamp(hours[len(hours)-1].Add(time.Hour)))
	}
	return ""
}

// countOf is the committed writes of class in hour: the sum of its rows, none being zero. writeRate
// reads it only once each day of the seven and each hour of the cycle holds a row of some class
// (rowsRead), so a read that returned no rows is a missing reading, never an hour of no writes.
func countOf(hours []ClassHour, class string, hour time.Time) int64 {
	var n int64
	for _, row := range hours {
		if row.Class == class && row.Hour.Equal(hour) {
			n += row.N
		}
	}
	return n
}

// rowsRead fails missing:write-counts for each day of the seven before the cycle's first hour, and
// each hour of the cycle, that holds no row of any class, and reports whether every one holds one.
func (e *evaluation) rowsRead(counts *WriteCounts, hours []time.Time) bool {
	held := func(from, to time.Time) bool {
		return slices.ContainsFunc(counts.Hours, func(row ClassHour) bool { return !row.Hour.Before(from) && row.Hour.Before(to) })
	}
	read := true
	for day := 1; day <= baselineDays; day++ {
		to := hours[0].Add(-time.Duration(day-1) * 24 * time.Hour)
		if from := to.Add(-24 * time.Hour); !held(from, to) {
			e.fail("missing:write-counts", "the write counts hold no row of any class from %s to %s, a day of the seven before the cycle", stamp(from), stamp(to))
			read = false
		}
	}
	for _, hour := range hours {
		if !held(hour, hour.Add(time.Hour)) {
			e.fail("missing:write-counts", "the write counts hold no row of any class in the cycle's hour %s", stamp(hour))
			read = false
		}
	}
	return read
}

// writeRate fails an hour of the cycle that holds fewer committed writes of a class than the same
// UTC hour of the quietest of the seven days before it, for that class.
func (e *evaluation) writeRate(c cycle) {
	counts := e.record.WriteCounts
	if counts == nil {
		e.fail("missing:write-counts", "%s is absent", fileWriteCounts)
		return
	}
	hours := cycleHours(c, e.record.Meta.CollectedAt)
	if why := baselineRead(counts.BaselineFrom, counts.BaselineTo, counts.CycleFrom, counts.CycleTo, hours); why != "" {
		e.fail("missing:write-counts", "%s", why)
		return
	}
	if counts.CoverageStart == nil || counts.CoverageStart.After(*counts.BaselineFrom) {
		e.fail("missing:write-counts", "the write counts' triggers cover the table from %s, after the seven days before the cycle start at %s",
			stampOf(counts.CoverageStart), stamp(*counts.BaselineFrom))
		return
	}
	if !e.rowsRead(counts, hours) {
		return
	}
	for _, hour := range hours {
		for _, class := range writeClasses {
			quietest, quietDay := int64(math.MaxInt64), time.Time{}
			for day := 1; day <= baselineDays; day++ {
				same := hour.Add(-time.Duration(day) * 24 * time.Hour)
				if n := countOf(counts.Hours, class, same); n < quietest {
					quietest, quietDay = n, same
				}
			}
			if n := countOf(counts.Hours, class, hour); n < quietest {
				e.fail("write-rate", "%s holds %d committed %s writes, fewer than the %d of the quietest same hour before it, %s",
					stamp(hour), n, class, quietest, stamp(quietDay))
			}
		}
	}
}

// searchShare fails an hour of the cycle whose share of failed, timed-out or meaning-timeout
// searches is higher than the same UTC hour's of the worst of the seven days before it. An hour of
// the cycle with no entry is a missing reading, never an hour with no bad search; an hour of the
// seven days with none held no search.
func (e *evaluation) searchShare(c cycle) {
	searches := e.record.Searches
	if searches == nil {
		e.fail("missing:search-records", "%s is absent", fileSearches)
		return
	}
	hours := cycleHours(c, e.record.Meta.CollectedAt)
	if why := baselineRead(searches.BaselineFrom, searches.BaselineTo, searches.CycleFrom, searches.CycleTo, hours); why != "" {
		e.fail("missing:search-records", "%s", why)
		return
	}
	byHour := map[time.Time]SearchHour{}
	for _, hour := range searches.Hours {
		if hour.Bad > hour.Total || hour.Bad < max(hour.Failed, hour.TimedOut, hour.MeaningTimeout) {
			e.fail("missing:search-records", "the search records of %s count %d bad searches of %d, which their %d failed, %d timed out and %d meaning timeouts cannot give",
				stamp(hour.Hour), hour.Bad, hour.Total, hour.Failed, hour.TimedOut, hour.MeaningTimeout)
			return
		}
		byHour[hour.Hour.UTC()] = hour
	}
	read := true
	for _, hour := range hours {
		if _, ok := byHour[hour]; !ok {
			e.fail("missing:search-records", "the search records hold no entry for the cycle's hour %s", stamp(hour))
			read = false
		}
	}
	if !read {
		return
	}
	e.reported.SearchSteps = map[string]int64{}
	for _, hour := range hours {
		got := byHour[hour]
		for step, timing := range got.Steps {
			e.reported.SearchSteps[step] = max(e.reported.SearchSteps[step], timing.P90US)
		}
		worst, worstDay := SearchHour{}, time.Time{}
		for day := 1; day <= baselineDays; day++ {
			same := hour.Add(-time.Duration(day) * 24 * time.Hour)
			if higherShare(byHour[same], worst) {
				worst, worstDay = byHour[same], same
			}
		}
		if higherShare(got, worst) {
			e.fail("search-share", "%s's share of failed, timed-out or meaning-timeout searches, %d of %d, is higher than the worst same hour's before it, %d of %d at %s",
				stamp(hour), got.Bad, got.Total, worst.Bad, worst.Total, stampOrNone(worstDay))
		}
	}
}

// higherShare reports whether a's share of bad searches is higher than b's, an hour with no
// search holding a share of none; it compares by cross-multiplying, so no share is rounded.
func higherShare(a, b SearchHour) bool {
	if a.Total == 0 {
		return false
	}
	if b.Total == 0 {
		return a.Bad > 0
	}
	return a.Bad*b.Total > b.Bad*a.Total
}

// releases fails a release applied during the cycle whose apply failed, or whose migration waited
// on a maintenance backend past one watch interval.
func (e *evaluation) releases(c cycle) {
	r := e.record
	if r.Releases == nil {
		e.fail("missing:releases", "%s is absent", fileReleases)
		return
	}
	end := c.last(r.Meta.CollectedAt)
	for _, release := range r.Releases.Releases {
		if release.AppliedAt.Before(c.Start) || release.AppliedAt.After(end) {
			continue
		}
		if release.Outcome != "applied" {
			e.fail("release", "release %s, applied at %s during the cycle, ended %q", release.Commit, stamp(release.AppliedAt), release.Outcome)
		}
		for _, wait := range release.Waits {
			if wait.Maintenance && time.Duration(wait.Waited) > time.Duration(r.Meta.WatchInterval) {
				e.fail("release", "release %s's %s waited %s on the maintenance backend %s, past one watch interval of %s",
					release.Commit, wait.Waiter, time.Duration(wait.Waited), wait.Blocker, time.Duration(r.Meta.WatchInterval))
			}
		}
	}
}

// rebuild is one completed rebuild of the cycle: its line, the logical index it rebuilt and the OID
// of its replacement.
type rebuild struct {
	line      ServerLine
	index     string
	oidBefore uint32
	oidAfter  uint32
}

// rebuildsOf is each completed rebuild of table between from and to, from the server's rebuild
// lines, in their order; a rebuild line of another table, outside the span or not completed is
// none. table "" takes every table's.
func rebuildsOf(record *Record, table string, from, to time.Time) []rebuild {
	if record.ServerLines == nil {
		return nil
	}
	var rebuilt []rebuild
	for _, line := range sortedLines(record.ServerLines.Lines) {
		if line.Message != indexupkeep.LineRebuild || (table != "" && line.Fields["table"] != table) ||
			line.At.Before(from) || line.At.After(to) || !completed(line.Fields["outcome"]) {
			continue
		}
		before, _ := strconv.ParseUint(line.Fields["oid_before"], 10, 32)
		after, _ := strconv.ParseUint(line.Fields["oid_after"], 10, 32)
		rebuilt = append(rebuilt, rebuild{line: line, index: line.Fields["index"], oidBefore: uint32(before), oidAfter: uint32(after)})
	}
	return rebuilt
}

// indexScanCoverage fails a rebuilt index whose idx_scan was not read at the window's start, each
// hour, and its end.
func (e *evaluation) indexScanCoverage(c cycle, rebuilt []rebuild) {
	r := e.record
	if r.IndexScans == nil {
		e.fail("missing:index-scans", "%s is absent", fileIndexScans)
		return
	}
	start, end := c.Start, c.windowEnd(r.Meta.CollectedAt)
	for _, index := range uniqueIndexes(rebuilt) {
		var times []time.Time
		for _, reading := range r.IndexScans.Readings {
			if reading.Index == index && !reading.ReadAt.Before(start.Add(-readingSlack)) && !reading.ReadAt.After(end.Add(readingSlack)) {
				times = append(times, reading.ReadAt)
			}
		}
		slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
		switch {
		case len(times) == 0 || times[0].After(start.Add(readingSlack)):
			e.fail("missing:index-scans", "no reading of %s's idx_scan at the window's start, %s", index, stamp(start))
		case times[len(times)-1].Before(end.Add(-readingSlack)):
			e.fail("missing:index-scans", "no reading of %s's idx_scan at the window's end, %s", index, stamp(end))
		default:
			for at := 1; at < len(times); at++ {
				if gap := times[at].Sub(times[at-1]); gap > hourGap {
					e.fail("missing:index-scans", "no reading of %s's idx_scan from %s to %s, %s with none", index, stamp(times[at-1]), stamp(times[at]), gap)
				}
			}
		}
	}
}

func uniqueIndexes(rebuilt []rebuild) []string {
	var indexes []string
	for _, rebuild := range rebuilt {
		if !slices.Contains(indexes, rebuild.index) {
			indexes = append(indexes, rebuild.index)
		}
	}
	return indexes
}

// windowFailures applies the rules of the traffic window from start to end: each rebuilt index's
// replacement shows a rise of idx_scan between two readings after its swap, no statement that can
// scan a measured index ran inside the window, and an identified search's executed plan, read
// after the window, scans each rebuilt index. inside counts the statements inside the window. The
// probe applies the same rules to the windows it makes.
func windowFailures(record *Record, rebuilt []rebuild, start, end time.Time, inside *int) []Failure {
	var failures []Failure
	fail := func(rule, format string, args ...any) {
		failures = append(failures, Failure{Rule: rule, Detail: fmt.Sprintf(format, args...)})
	}
	if record.IndexScans != nil {
		for _, rebuild := range rebuilt {
			if rebuild.oidAfter == 0 || rebuild.oidAfter == rebuild.oidBefore {
				fail("replacement-scans", "the rebuild of %s at %s names no replacement OID", rebuild.index, stamp(rebuild.line.At))
				continue
			}
			var after []IndexScan
			for _, reading := range record.IndexScans.Readings {
				if reading.Index == rebuild.index && reading.OID == rebuild.oidAfter && reading.ReadAt.After(rebuild.line.At) && !reading.ReadAt.After(end) {
					after = append(after, reading)
				}
			}
			if !rises(after) {
				fail("replacement-scans", "%s's replacement (OID %d, swapped in by %s) shows no rise of idx_scan between two readings after the swap: %s",
					rebuild.index, rebuild.oidAfter, stamp(rebuild.line.At), scanSeries(after))
			}
		}
	}
	if record.Statements == nil {
		fail("missing:statement-times", "%s is absent", fileStatements)
	} else if len(record.Statements.Statements) == 0 {
		fail("missing:statement-times", "the record names no statement the check ran on the instance")
	} else {
		for _, statement := range record.Statements.Statements {
			if statement.At.Before(start) || statement.At.After(end) {
				continue
			}
			*inside++
			if statement.CanScan || canScanMeasuredIndex(statement.SQL) {
				fail("statement-in-window", "%q at %s can scan a measured index and ran inside the traffic window from %s to %s",
					statement.Purpose, stamp(statement.At), stamp(start), stamp(end))
			}
		}
	}
	if record.Plans == nil {
		fail("missing:plans", "%s is absent", filePlans)
		return failures
	}
	for _, index := range uniqueIndexes(rebuilt) {
		name := index[strings.LastIndex(index, ".")+1:]
		scanned := false
		for _, plan := range record.Plans.Plans {
			if !plan.ExplainedAt.After(end) {
				continue
			}
			scans, err := planScans(plan.Plan)
			if err != nil {
				fail("missing:plans", "the plan of the identified %s search %s is unreadable: %v", plan.Kind, plan.SearchID, err)
				continue
			}
			scanned = scanned || slices.Contains(scans, name)
		}
		if !scanned {
			fail("plan-scan", "no identified search's executed plan, read after the window's end at %s, scans %s", stamp(end), index)
		}
	}
	return failures
}

// rises reports whether some reading is above an earlier one.
func rises(readings []IndexScan) bool {
	sorted := slices.Clone(readings)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ReadAt.Before(sorted[j].ReadAt) })
	for at := 1; at < len(sorted); at++ {
		for earlier := range at {
			if sorted[at].IdxScan > sorted[earlier].IdxScan {
				return true
			}
		}
	}
	return false
}

func scanSeries(readings []IndexScan) string {
	if len(readings) == 0 {
		return "no reading"
	}
	parts := make([]string, 0, len(readings))
	for _, reading := range readings {
		parts = append(parts, fmt.Sprintf("%d at %s", reading.IdxScan, stamp(reading.ReadAt)))
	}
	return strings.Join(parts, ", ")
}

// stringLiteral is one SQL string literal, its doubled quotes included.
var stringLiteral = regexp.MustCompile(`'(?:[^']|'')*'`)

// explainAnalyze is an EXPLAIN that executes its statement.
var explainAnalyze = regexp.MustCompile(`\bexplain\s*(\([^)]*\banalyze\b|analy[sz]e\b)`)

// identifier is a bare or quoted identifier's characters.
var identifier = regexp.MustCompile(`[a-z_][a-z0-9_$]*`)

// canScanMeasuredIndex reports whether sql can scan a measured index: an EXPLAIN that executes its
// statement, or a statement that names embeddings or a meaning_vectors table, whose rows only the
// indexes measured serve. A name inside a string literal is no read, so a catalog read that names
// the table as a value is not one; the check's own reads name it as a parameter.
func canScanMeasuredIndex(sql string) bool {
	text := strings.ToLower(stringLiteral.ReplaceAllString(sql, "''"))
	if explainAnalyze.MatchString(text) {
		return true
	}
	for _, name := range identifier.FindAllString(text, -1) {
		if name == "embeddings" || name == "meaning_vectors" || strings.HasPrefix(name, "meaning_vectors_p_") {
			return true
		}
	}
	return false
}

// planNode is the part of an EXPLAIN (FORMAT JSON) node the evaluation reads.
type planNode struct {
	IndexName string     `json:"Index Name"`
	Plans     []planNode `json:"Plans"`
}

// planScans is every index plan's nodes scan, nested plans, init plans and subplans included,
// read from EXPLAIN (FORMAT JSON)'s output: a list of one object with a Plan.
func planScans(plan json.RawMessage) ([]string, error) {
	var explained []struct {
		Plan *planNode `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &explained); err != nil {
		return nil, fmt.Errorf("not EXPLAIN (FORMAT JSON) output: %w", err)
	}
	if len(explained) == 0 || explained[0].Plan == nil {
		return nil, errors.New("not EXPLAIN (FORMAT JSON) output: no Plan")
	}
	var scans []string
	var walk func(node planNode)
	walk = func(node planNode) {
		if node.IndexName != "" && !slices.Contains(scans, node.IndexName) {
			scans = append(scans, node.IndexName)
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	for _, each := range explained {
		if each.Plan != nil {
			walk(*each.Plan)
		}
	}
	return scans, nil
}

// growth reports the disk and write-ahead-log growth over the cycle, and fails a record whose
// series do not span it.
func (e *evaluation) growth(c cycle) {
	growth := e.record.Growth
	if growth == nil {
		e.fail("missing:growth", "%s is absent", fileGrowth)
		return
	}
	end := c.last(e.record.Meta.CollectedAt)
	var before, after *SeriesPoint
	for at := range growth.Disk {
		point := &growth.Disk[at]
		if !point.At.After(c.Start) && (before == nil || point.At.After(before.At)) {
			before = point
		}
		if !point.At.Before(end) && (after == nil || point.At.Before(after.At)) {
			after = point
		}
	}
	if before == nil || after == nil {
		e.fail("missing:growth", "the disk in use is not read at or before the cycle's start %s and at or after its end %s", stamp(c.Start), stamp(end))
	} else {
		grown := after.Value - before.Value
		e.reported.DiskGrowthBytes = &grown
	}
	written, covered := assignedBetween(growth.WAL, c.Start, end)
	if !covered {
		e.fail("missing:growth", "the write-ahead log written is not read for the whole cycle from %s to %s", stamp(c.Start), stamp(end))
		return
	}
	e.reported.WALWrittenBytes = &written
}

// platform checks the measured platform factor against the server's lines and the copy's run:
// production's rebuild window over the copy's, under one build setting, and the spec Design's
// estimate at that factor, f × the copy's rebuild window + f^1.8 × its graph repair + f × the rest
// of its cleanup, against the deadline.
func (e *evaluation) platform(c cycle, rebuilt []rebuild) {
	p := e.record.Platform
	if p == nil {
		e.fail("missing:platform-factor", "%s is absent", filePlatform)
		return
	}
	if p.Factor <= 0 || p.Copy.RebuildWindow <= 0 || p.RebuildWindow <= 0 || p.Copy.Run == "" {
		e.fail("missing:platform-factor", "the record names no measured platform factor (factor %g, production's rebuild window %s, the copy's %s, run %q)",
			p.Factor, time.Duration(p.RebuildWindow), time.Duration(p.Copy.RebuildWindow), p.Copy.Run)
		return
	}
	if len(rebuilt) == 0 {
		e.fail("platform-factor", "the cycle holds no completed rebuild to measure a rebuild window by")
		return
	}
	lastEnd := rebuilt[len(rebuilt)-1].line.At
	e.reported.Cycle.RebuildEnds = &lastEnd
	if window := lastEnd.Sub(c.Start); !within(window, time.Duration(p.RebuildWindow), time.Second) {
		e.fail("platform-factor", "the record's rebuild window is %s, the server's lines give %s, from %s to %s",
			time.Duration(p.RebuildWindow), window, stamp(c.Start), stamp(lastEnd))
	}
	if c.End != nil && !within(c.End.Sub(c.Start), time.Duration(p.Cycle), time.Second) {
		e.fail("platform-factor", "the record's cycle is %s, the server's lines give %s", time.Duration(p.Cycle), c.End.Sub(c.Start))
	}
	if p.BuildSetting != p.Copy.BuildSetting {
		e.fail("platform-factor", "the copy's run %s ran under %+v, not production's build setting %+v", p.Copy.Run, p.Copy.BuildSetting, p.BuildSetting)
	}
	for _, rebuild := range rebuilt {
		if rebuild.line.Fields["workers"] != strconv.Itoa(p.BuildSetting.Workers) || rebuild.line.Fields["memory"] != p.BuildSetting.Memory {
			e.fail("platform-factor", "the rebuild of %s ran with %s workers and %s, not the record's build setting %+v",
				rebuild.index, rebuild.line.Fields["workers"], rebuild.line.Fields["memory"], p.BuildSetting)
		}
	}
	factor := float64(p.RebuildWindow) / float64(p.Copy.RebuildWindow)
	if math.Abs(p.Factor-factor) > 1e-9*factor {
		e.fail("platform-factor", "the record's platform factor is %g; production's rebuild window over the copy's is %s / %s = %g",
			p.Factor, time.Duration(p.RebuildWindow), time.Duration(p.Copy.RebuildWindow), factor)
	}
	// The estimate is held to the record's own factor, so a wrong factor fails on the check above
	// and a wrong sum on its own; the report gives the estimate at the measured factor.
	recorded := cycleEstimate(p.Factor, p.Copy)
	if !within(recorded, time.Duration(p.Estimate), time.Second) {
		e.fail("platform-factor", "the record's estimate at its factor is %s; %g × %s + %g^1.8 × %s + %g × %s is %s",
			time.Duration(p.Estimate), p.Factor, time.Duration(p.Copy.RebuildWindow), p.Factor, time.Duration(p.Copy.GraphRepair), p.Factor, time.Duration(p.Copy.CleanupRest), recorded)
	}
	if time.Duration(p.Deadline) != e.deadline || p.EstimatePassesDeadline != (recorded > e.deadline) {
		e.fail("platform-factor", "the record says the estimate %s passes the deadline %s: %t; against the deadline %s it does: %t",
			recorded, time.Duration(p.Deadline), p.EstimatePassesDeadline, e.deadline, recorded > e.deadline)
	}
	estimate := cycleEstimate(factor, p.Copy)
	e.reported.Platform = &ReportedFactor{Factor: factor, Estimate: Duration(estimate), EstimatePassesDeadline: estimate > e.deadline, Note: p.Note}
}

func within(a, b, slack time.Duration) bool { return (a - b).Abs() <= slack }

// cycleEstimate is the spec Design's estimate of production's cycle at platform factor f, from the
// copy's run: f × its rebuild window + f^1.8 × its graph repair + f × the rest of its cleanup.
func cycleEstimate(f float64, copy CopyRun) time.Duration {
	return time.Duration(f*float64(copy.RebuildWindow) + math.Pow(f, 1.8)*float64(copy.GraphRepair) + f*float64(copy.CleanupRest))
}

// reportLines reports the cycle's statements and the freeze's progress from the server's lines.
func (e *evaluation) reportLines() {
	for _, line := range sortedLines(e.record.ServerLines.Lines) {
		switch line.Message {
		case indexupkeep.LineRebuild:
			e.reported.Rebuilds = append(e.reported.Rebuilds, line)
		case indexupkeep.LineCleanup:
			e.reported.Cleanups = append(e.reported.Cleanups, line)
		case indexupkeep.LineGaveWay:
			e.reported.GaveWay = append(e.reported.GaveWay, line)
		case indexupkeep.LineRefused:
			e.reported.Refused++
		case freezeLine:
			e.reported.Freezes++
		case hnswfreeze.OldestRelationMessage:
			oldest := line
			e.reported.OldestRelation = &oldest
		}
		if (line.Message == indexupkeep.LineRebuild || line.Message == indexupkeep.LineCleanup) && !completed(line.Fields["outcome"]) {
			e.reported.NotCompleted = append(e.reported.NotCompleted, line)
		}
	}
}

// clearMember sets the record member that value points at to nil, as if its file were absent.
func clearMember(value any) {
	member := reflect.ValueOf(value).Elem()
	member.Set(reflect.Zero(member.Type()))
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func stampOf(t *time.Time) string {
	if t == nil {
		return "no recorded time"
	}
	return stamp(*t)
}

func stampOrNone(t time.Time) string {
	if t.IsZero() {
		return "no hour"
	}
	return stamp(t)
}
