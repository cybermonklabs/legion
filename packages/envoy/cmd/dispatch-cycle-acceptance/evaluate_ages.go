package main

import (
	"maps"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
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
