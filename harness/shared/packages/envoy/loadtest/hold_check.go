package main

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

var holdParts = []string{"queued", "locked", "committed", "released", "held"}

func (s stepData) holdMs() map[string]map[string]uint64 {
	if s.sum.Rooms == nil || s.sum.Rooms.Batches == nil {
		return nil
	}
	return s.sum.Rooms.Batches.HoldMs
}

func holdPartsTable(md *markdown, steps []stepData) {
	served := false
	for _, s := range steps {
		served = served || s.holdMs() != nil
	}
	if !served {
		return
	}
	md.line("\n## Store wait parts\n")
	md.line("Each browser update a room append stored, from dispatch_rooms.hold_ms in the window: queued, from its classification to the start of the append that stored it; locked, from that start (or the classification, if later) to the answer of the append's opening pipeline (a room-appends connection, the document's advisory lock, begin, the gate's read); committed, from there to the commit's answer. Released: once per releaser wait that ends in a release, for the oldest held commit position it waited for, from the last commit that position waited for to the end of the wait (the positions let go with it add none). Held: once per held commit position let go, from the offer of its first message to its release. Each cell is p50 / p95 / p99 as the upper bound of the bucket it falls in (1, 2, 5, 10, 20, 50 ... 10,000 ms, then more), with the count.\n")
	columns := append([]string{"step"}, holdParts...)
	md.header(columns...)
	for _, s := range steps {
		parts := s.holdMs()
		if parts == nil {
			md.emptyRow(s.label(), len(columns))
			continue
		}
		cells := []string{s.label()}
		for _, part := range holdParts {
			cells = append(cells, holdPartText(parts[part]))
		}
		md.row(cells...)
	}
}

func holdPartText(buckets map[string]uint64) string {
	n := holdCount(buckets)
	if n == 0 {
		return "-"
	}
	text := func(q float64) string { return holdBoundText(holdQuantile(buckets, q)) }
	return fmt.Sprintf("%s / %s / %s (%s)", text(0.50), text(0.95), text(0.99), num(float64(n), 0))
}

func holdCount(buckets map[string]uint64) (n uint64) {
	for _, count := range buckets {
		n += count
	}
	return n
}

func holdQuantile(buckets map[string]uint64, q float64) float64 {
	type bucket struct {
		upper float64
		count uint64
	}
	var all []bucket
	var n uint64
	for label, count := range buckets {
		upper := math.Inf(1)
		if label != "inf" {
			parsed, err := strconv.ParseFloat(label, 64)
			if err != nil {
				continue
			}
			upper = parsed
		}
		all = append(all, bucket{upper, count})
		n += count
	}
	if n == 0 {
		return math.NaN()
	}
	sort.Slice(all, func(i, j int) bool { return all[i].upper < all[j].upper })
	var cum uint64
	for _, b := range all {
		cum += b.count
		if float64(cum) >= q*float64(n) {
			return b.upper
		}
	}
	return all[len(all)-1].upper
}

func holdBoundText(upper float64) string {
	if math.IsInf(upper, 1) {
		return "> 10,000"
	}
	return num(upper, 0)
}

const holdMinSentShare = 0.9

const holdMinPairedMarkers = 1000

const (
	holdPartP95Ms     = 50
	holdPartP99Ms     = 200
	holdDeliveryP95Ms = 500
	holdDeliveryP99Ms = 2000
	holdStoreWaitMs   = 10000
)

func holdLimitText(ms float64) string {
	if ms >= 1000 {
		return num(ms/1000, 0) + " s"
	}
	return num(ms, 0) + " ms"
}

func holdCheckTable(md *markdown, steps []stepData) {
	withEditors := false
	for _, s := range steps {
		withEditors = withEditors || s.sum.Editors != nil
	}
	if !withEditors {
		return
	}
	md.line("\n## Hold check\n")
	md.line("The hold check's judgments for each step with editors. 1: the hold's own part (Store wait parts, released) p95 at most %s and p99 at most %s, by the upper bound of each one's bucket. 2: for each marker edit, its delivery delay to another editor minus its own store wait (from its send to the commit of its row, which the durable probe reads), p95 at most %s and p99 at most %s over a step's paired markers. 3: delivery p95 at most %s and p99 at most %s, and the longest store wait under %s. A step whose editors sent under %s of their target rate, judgment 2 under %s paired markers, judgment 3 with no store wait measured, and judgments 2 and 3 with a marker the probe never found whose delivery cannot be told cannot pass: a judgment that would pass reads UNKNOWN, and one that fails on what was measured reads FAIL. A marker delivered to another editor but never found fails judgments 2 and 3: an editor read an edit the store never held. A marker neither found nor delivered measures neither judgment; the cell counts it after the verdict. A judgment with nothing measured (no parts served, no paired marker, no delivery) reads UNKNOWN.\n",
		holdLimitText(holdPartP95Ms), holdLimitText(holdPartP99Ms), holdLimitText(holdPartP95Ms), holdLimitText(holdPartP99Ms),
		holdLimitText(holdDeliveryP95Ms), holdLimitText(holdDeliveryP99Ms), holdLimitText(holdStoreWaitMs),
		num(100*holdMinSentShare, 0)+"%", num(holdMinPairedMarkers, 0))
	columns := []string{"step", "editors sent of target",
		fmt.Sprintf("1: hold's own part p95 ≤ %s, p99 ≤ %s", num(holdPartP95Ms, 0), holdLimitText(holdPartP99Ms)),
		fmt.Sprintf("2: delivery − own store wait p95 ≤ %s, p99 ≤ %s", num(holdPartP95Ms, 0), holdLimitText(holdPartP99Ms)),
		fmt.Sprintf("3: delivery p95 ≤ %s, p99 ≤ %s, longest store wait < %s",
			holdLimitText(holdDeliveryP95Ms), holdLimitText(holdDeliveryP99Ms), holdLimitText(holdStoreWaitMs))}
	md.header(columns...)
	for _, s := range steps {
		e := s.sum.Editors
		if e == nil {
			continue
		}
		share := 0.0
		if e.TargetPerS > 0 {
			share = e.SentPerS / e.TargetPerS
		}
		sent := num(100*share, 0) + "%"
		short := share < holdMinSentShare
		verdict := func(pass bool, detail string, floors ...string) string {
			if short {
				floors = append([]string{"editors sent " + sent + " of target"}, floors...)
			}
			switch {
			case pass && len(floors) > 0:
				return "UNKNOWN (" + strings.Join(floors, "; ") + ")"
			case pass:
				return "PASS (" + detail + ")"
			case short:
				return "FAIL (" + detail + "; editors sent " + sent + ")"
			}
			return "FAIL (" + detail + ")"
		}
		own := "UNKNOWN (no parts served)"
		if parts := s.holdMs(); parts != nil {
			released := parts["released"]
			if holdCount(released) == 0 {
				own = "UNKNOWN (no message held)"
			} else {
				p95, p99 := holdQuantile(released, 0.95), holdQuantile(released, 0.99)
				own = verdict(p95 <= holdPartP95Ms && p99 <= holdPartP99Ms, "≤ "+holdBoundText(p95)+" / ≤ "+holdBoundText(p99))
			}
		}
		failed, unfound, neither := markerCheck(e)
		relative := "UNKNOWN (no paired markers)"
		if over, paired := e.DeliveryOverStoreMs, e.PairedMarkers; paired > 0 {
			floors := slices.Clone(unfound)
			if paired < holdMinPairedMarkers {
				floors = append(floors, num(float64(paired), 0)+" paired markers")
			}
			if over.noP95 {
				floors = append(floors, "p95 not recorded")
			}
			relative = verdict((over.noP95 || over.P95 <= holdPartP95Ms) && over.P99 <= holdPartP99Ms && failed == "", num(over.measuredP95(), 0)+" / "+num(over.P99, 0)+" ("+num(float64(paired), 0)+")"+failed, floors...)
		} else if failed != "" {
			relative = verdict(false, "no paired markers"+failed)
		}
		relative += neither
		relayPass := (e.RelayMs.noP95 || e.RelayMs.P95 <= holdDeliveryP95Ms) && e.RelayMs.P99 <= holdDeliveryP99Ms
		relay := num(e.RelayMs.measuredP95(), 0) + " / " + num(e.RelayMs.P99, 0)
		var relayFloor []string
		if e.RelayMs.noP95 {
			relayFloor = []string{"delivery p95 not recorded"}
		}
		var absolute string
		switch {
		case e.RelayMs.N == 0:
			absolute = "UNKNOWN (no delivery measured)"
			if e.MarkersFound > 0 && e.DurableMs.Max >= holdStoreWaitMs {
				absolute = verdict(false, "no delivery measured, store max "+num(e.DurableMs.Max, 0))
			}
		case e.MarkersFound == 0:
			absolute = verdict(relayPass && failed == "", relay+", store not measured"+failed, append([]string{"no store wait measured"}, relayFloor...)...)
		default:
			absolute = verdict(relayPass && e.DurableMs.Max < holdStoreWaitMs && failed == "", relay+", store max "+num(e.DurableMs.Max, 0)+failed, append(slices.Clone(unfound), relayFloor...)...)
		}
		absolute += neither
		md.row(s.label(), sent, own, relative, absolute)
	}
}

func markerCheck(e *editorsSummary) (failed string, unfound []string, neither string) {
	markers := func(n int) string {
		if n == 1 {
			return "1 marker"
		}
		return num(float64(n), 0) + " markers"
	}
	if n := e.MarkersDeliveredNotFound; n > 0 {
		failed = "; " + markers(n) + " delivered, never stored"
	}
	if n := e.MarkersDeliveryUnknownNotFound; n > 0 {
		unfound = append(unfound, markers(n)+" not found, delivery not told")
	}
	told := e.MarkersDeliveredNotFound + e.MarkersDeliveryUnknownNotFound + e.MarkersNeitherStoredNorDelivered
	if n := e.Markers - e.MarkersFound - told; n > 0 {
		unfound = append(unfound, num(float64(n), 0)+" of "+num(float64(e.Markers), 0)+" markers not found, delivery not recorded")
	}
	if n := e.MarkersNeitherStoredNorDelivered; n > 0 {
		neither = ", " + markers(n) + " neither stored nor delivered"
	}
	return failed, unfound, neither
}
