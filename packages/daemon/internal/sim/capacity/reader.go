package capacity

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The caller-id prefixes of the dedicated shared reader App's windows in the background manifest,
// as its producer writes them: one bounded caller per scheduled window and rate resource, the
// reading's work under the first and the result reading's reads under the second, each followed by
// the window's start in UTC RFC 3339.
const (
	ReaderReadingPrefix = "reader-app/reading/"
	ReaderResultsPrefix = "reader-app/results/"
)

// ReaderReportVersion is the schema_version of the reader report (`capacity run --reader-report`).
const ReaderReportVersion = 1

// ReaderWindow is one scheduled window of the reader App: its caller, its prefix, its budget, the
// window [Start, End), its bound (every request of the window, in its resource's units) and its
// count of content-creating units (nil where unknown).
type ReaderWindow struct {
	CallerID     string
	Prefix       string
	Budget       BudgetKey
	Start, End   time.Time
	Value        int64
	ContentUnits *int64
}

// Results says whether the window is one of the result reading's.
func (w ReaderWindow) Results() bool { return w.Prefix == ReaderResultsPrefix }

// covers says whether at lies in the window.
func (w ReaderWindow) covers(at time.Time) bool { return !at.Before(w.Start) && at.Before(w.End) }

// ReaderWindows is the reader App's windows of a target-load run (candidate mode under the
// manifest's multiplicity), found by their two caller-id prefixes, in caller order. It refuses, each
// naming the caller: a window that is not a bounded caller of an App installation; a window whose
// budget_owner_id differs from the first window's, or, where the trace bindings' reader identity
// names the dedicated shared reader's installation (reader, "" for none), from that one; a caller id
// whose suffix is not a UTC RFC 3339 time equal to its interval's start; a window that starts
// before the cohort week [cohortFrom, cohortEnd) or ends after it; and a run with no window of
// either prefix. A recorded-load run reads no window at all.
func ReaderWindows(m BackgroundManifest, cohortFrom, cohortEnd time.Time, reader string) ([]ReaderWindow, error) {
	var out []ReaderWindow
	for _, c := range m.Callers {
		prefix := ""
		for _, p := range []string{ReaderReadingPrefix, ReaderResultsPrefix} {
			if strings.HasPrefix(c.CallerID, p) {
				prefix = p
			}
		}
		if prefix == "" {
			continue
		}
		if c.LoadRelation != RelationBounded || c.BudgetOwnerKind != "app_installation" {
			return nil, fmt.Errorf("reader window %s is %s of a %s owner, not a bounded caller of an App installation", c.CallerID, c.LoadRelation, c.BudgetOwnerKind)
		}
		w := ReaderWindow{CallerID: c.CallerID, Prefix: prefix, Budget: c.Budget(), Start: c.Bound.Interval.Start, End: c.Bound.Interval.End, Value: c.Bound.Value}
		if n, known := c.ContentUnits(); known {
			w.ContentUnits = &n
		}
		suffix := strings.TrimPrefix(c.CallerID, prefix)
		start, err := time.Parse(time.RFC3339, suffix)
		switch {
		case err != nil || !strings.HasSuffix(suffix, "Z") || !start.Equal(w.Start):
			return nil, fmt.Errorf("reader window %s: its caller id's suffix %q is not a UTC RFC 3339 time equal to its interval's start %s", c.CallerID, suffix, stamp(w.Start))
		case len(out) > 0 && w.Budget.OwnerID != out[0].Budget.OwnerID:
			return nil, fmt.Errorf("reader window %s is under budget owner %s, and window %s under %s: the reader App is one installation", c.CallerID, w.Budget.OwnerID,
				out[0].CallerID, out[0].Budget.OwnerID)
		case reader != "" && w.Budget.OwnerID != reader:
			return nil, fmt.Errorf("reader window %s is under budget owner %s, not the installation %s the trace bindings' reader identity names", c.CallerID, w.Budget.OwnerID, reader)
		case w.Start.Before(cohortFrom) || w.End.After(cohortEnd):
			return nil, fmt.Errorf("reader window %s over [%s, %s) lies outside the cohort week [%s, %s)", c.CallerID, stamp(w.Start), stamp(w.End), stamp(cohortFrom), stamp(cohortEnd))
		}
		out = append(out, w)
	}
	for _, prefix := range []string{ReaderReadingPrefix, ReaderResultsPrefix} {
		if !slices.ContainsFunc(out, func(w ReaderWindow) bool { return w.Prefix == prefix }) {
			return nil, fmt.Errorf("the background manifest holds no %s caller, and a target-load run needs the reader App's reading and result windows both", prefix)
		}
	}
	return out, nil
}

// ReaderReport is the reader App's report of a target-load run (`capacity run --reader-report`),
// one strict JSON document in canonical key order: its installation, the last completion (the end
// of the last window that holds a read), the placed reads of each prefix and rate resource, and each
// of the installation's rate resources with its busiest rolling hour, its measured limit, the
// hour's share of it and its verdict under the API budget's 80% criterion, with each contribution it
// lacks.
type ReaderReport struct {
	BudgetOwnerID  string           `json:"budget_owner_id"`
	LastCompletion *time.Time       `json:"last_completion"`
	Reads          []ReaderReads    `json:"reads"`
	Resources      []ReaderResource `json:"resources"`
	SchemaVersion  int              `json:"schema_version"`
}

// ReaderReads is the reads the windows of one prefix place on one rate resource: their bounds'
// sum, in the resource's units, and how many windows.
type ReaderReads struct {
	PlacedReads  int64  `json:"placed_reads"`
	Prefix       string `json:"prefix"`
	RateResource string `json:"rate_resource"`
	Windows      int    `json:"windows"`
}

// ReaderResource is one rate resource of the reader installation: its budget's busiest rolling
// hour, its primary hourly limit (null where unknown), the hour's share of that limit (null
// where the limit is unknown), the budget's verdict, and each contribution it lacks.
type ReaderResource struct {
	MissingContributions []string   `json:"missing_contributions"`
	PrimaryHourlyLimit   *int64     `json:"primary_hourly_limit"`
	RateResource         string     `json:"rate_resource"`
	Ratio                *string    `json:"ratio"`
	RollingPeak          ReaderPeak `json:"rolling_peak"`
	Verdict              string     `json:"verdict"`
}

// ReaderPeak is a busiest rolling hour, API-contract v18's peak: its interval and the units or bound
// it holds, rounded up to a whole unit where a modeled count makes it a fraction (null bounds where
// it holds none).
type ReaderPeak struct {
	IntervalEnd   *time.Time `json:"interval_end"`
	IntervalStart *time.Time `json:"interval_start"`
	UnitsOrBound  int64      `json:"units_or_bound"`
}

// Document is the peak as API-contract v18 writes one (ReaderPeak): the reader report's, and each
// budget's peaks in a stream's report (task cr-compare).
func (p Peak) Document() ReaderPeak {
	d := ReaderPeak{UnitsOrBound: p.Ceil()}
	if p.Total().Sign() > 0 {
		d.IntervalStart, d.IntervalEnd = new(p.Start), new(p.End)
	}
	return d
}

// BuildReaderReport is the reader report of an accounting a: nil where a holds no reader window
// (a recorded-load run, which plays none). Each window's bound is placed as given.
func BuildReaderReport(a Accounting) *ReaderReport {
	if len(a.Reader) == 0 {
		return nil
	}
	r := &ReaderReport{BudgetOwnerID: a.Reader[0].Budget.OwnerID, Reads: []ReaderReads{}, Resources: []ReaderResource{}, SchemaVersion: ReaderReportVersion}
	for _, w := range a.Reader {
		i := slices.IndexFunc(r.Reads, func(x ReaderReads) bool { return x.Prefix == w.Prefix && x.RateResource == w.Budget.Resource })
		if i < 0 {
			r.Reads, i = append(r.Reads, ReaderReads{Prefix: w.Prefix, RateResource: w.Budget.Resource}), len(r.Reads)
		}
		r.Reads[i].PlacedReads += w.Value
		r.Reads[i].Windows++
		if w.Value > 0 && (r.LastCompletion == nil || w.End.After(*r.LastCompletion)) {
			r.LastCompletion = new(w.End)
		}
	}
	slices.SortFunc(r.Reads, func(x, y ReaderReads) int {
		return cmp.Or(strings.Compare(x.Prefix, y.Prefix), strings.Compare(x.RateResource, y.RateResource))
	})
	for _, b := range a.Budgets {
		if b.Budget.OwnerKind != "app_installation" || b.Budget.OwnerID != r.BudgetOwnerID {
			continue
		}
		res := ReaderResource{MissingContributions: []string{}, PrimaryHourlyLimit: b.Limits.PrimaryHourly, RateResource: b.Budget.Resource, Verdict: b.Verdict,
			RollingPeak: b.RollingPeak.Document()}
		if limit := b.Limits.PrimaryHourly; limit != nil {
			res.Ratio = new(b.RollingPeak.Ratio(*limit))
		}
		for _, m := range b.MissingContributions {
			res.MissingContributions = append(res.MissingContributions, m.Source+": "+m.Reason)
		}
		r.Resources = append(r.Resources, res)
	}
	return r
}

// WriteReaderReport writes the reader report to path as one JSON object in canonical key order
// (WriteDocument), through window.WriteFile's atomic replacement, and answers its SHA-256.
func WriteReaderReport(path string, r ReaderReport) (string, error) {
	digest, _, err := WriteDocument("reader report", path, r)
	return digest, err
}
