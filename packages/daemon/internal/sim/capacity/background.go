package capacity

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// The load relations of a background caller (API-contract v18): fixed, played as observed whatever
// the arrivals; arrival_driven, mapped to arrival copies by its arrival_mapping; bounded, its
// target-load contribution a bound over an interval; and unknown, which prevents a pass.
const (
	RelationFixed         = "fixed"
	RelationArrivalDriven = "arrival_driven"
	RelationBounded       = "bounded"
	RelationUnknown       = "unknown"
)

var loadRelations = []string{RelationArrivalDriven, RelationBounded, RelationFixed, RelationUnknown}

// The statuses of an observation-coverage interval, and of a span of a caller's coverage: complete,
// the caller's observed events hold every request of it; partial, some, with the known gaps; unknown,
// the producer cannot say, which is also every time no interval covers and a caller's whole period
// where its coverage is missing or invalid.
const (
	CoverageStatusComplete = "complete"
	CoverageStatusPartial  = "partial"
	CoverageStatusUnknown  = "unknown"
)

var coverageStatuses = []string{CoverageStatusComplete, CoverageStatusPartial, CoverageStatusUnknown}

// observedEventsBasis is the basis of a coverage interval that rests on the observed events
// themselves, which is no evidence from outside them.
const observedEventsBasis = "observed_events"

// BackgroundManifest is API-contract v18's background manifest: each classified caller of a shared
// budget, with the digest of the evidence it was produced from and the producer's revision.
type BackgroundManifest struct {
	Callers          []BackgroundCaller `json:"callers"`
	ProducerRevision string             `json:"producer_revision"`
	SchemaVersion    int                `json:"schema_version"`
	SourceDigest     string             `json:"source_digest"`
}

// BackgroundCaller is one caller: its id, the budget it is charged to (owner kind, owner id and
// rate resource), how target load changes it, its evidence, its observed events, which times those
// events record completely (absent or null, the whole period is unknown), its target-load bound
// (present on a bounded caller alone), beside the bound how many of the bound's units create
// content (an integer from 0 to the bound's value on a bounded caller, null on any other, and null
// or absent on a bounded caller where it is not known, which leaves that budget's content
// comparison incomplete, never 0), and its arrival_mapping, null on every caller that is not
// arrival_driven (ArrivalMapping; nil on an arrival_driven caller whose mapping is absent).
type BackgroundCaller struct {
	ArrivalMapping       *ArrivalMapping     `json:"arrival_mapping,omitzero"`
	Bound                *CallerBound        `json:"bound"`
	BudgetOwnerID        string              `json:"budget_owner_id"`
	BudgetOwnerKind      string              `json:"budget_owner_kind"`
	CallerID             string              `json:"caller_id"`
	ContentCreatingUnits *int64              `json:"content_creating_units,omitzero"`
	EvidenceRef          *EvidenceRef        `json:"evidence_ref"`
	LoadRelation         string              `json:"load_relation"`
	ObservationCoverage  *[]CoverageInterval `json:"observation_coverage,omitzero"`
	ObservedEvents       []ObservedEvent     `json:"observed_events"`
	RateResource         *string             `json:"rate_resource"`
}

// CallerBound is a bounded caller's target-load contribution: at most Value units of its rate
// resource's own (requests, or points for graphql) in the half-open interval, with why.
type CallerBound struct {
	Interval      BoundInterval `json:"interval"`
	Justification string        `json:"justification"`
	Value         int64         `json:"value"`
}

// BoundInterval is a half-open interval [Start, End) in UTC.
type BoundInterval struct {
	End   time.Time `json:"end"`
	Start time.Time `json:"start"`
}

// ObservedEvent is one observed event of a caller: when, how many requests, and their charge and
// content classification, each null where unknown.
type ObservedEvent struct {
	At               time.Time `json:"at"`
	ChargeClass      string    `json:"charge_class"`
	ChargeUpperBound *int64    `json:"charge_upper_bound"`
	ChargedUnits     *int64    `json:"charged_units"`
	ContentCreation  *bool     `json:"content_creation"`
	RequestCount     int64     `json:"request_count"`
}

// CoverageInterval is one interval of a caller's observation coverage: [Start, End) in UTC, its
// status, the kind of evidence it rests on, that evidence, and the known gaps of a partial interval.
type CoverageInterval struct {
	Basis       string        `json:"basis"`
	End         time.Time     `json:"end"`
	EvidenceRef *EvidenceRef  `json:"evidence_ref"`
	Gaps        []CoverageGap `json:"gaps"`
	Start       time.Time     `json:"start"`
	Status      string        `json:"status"`
}

// CoverageGap is a part of a partial interval known to be missing, and why.
type CoverageGap struct {
	End    time.Time `json:"end"`
	Reason string    `json:"reason"`
	Start  time.Time `json:"start"`
}

// ReadBackgroundManifest reads API-contract v18's background manifest strictly (readDocument) and
// answers it with its SHA-256. It refuses an unknown member (a content_creating_units nested in
// bound, and a member of an arrival_mapping its type table does not name, among them), a missing or
// null member where a value is due, a schema_version other than 1, a caller that is not
// arrival_driven and writes no arrival_mapping key, and each rule validate holds. A bounded
// caller's null or absent content_creating_units is no refusal, and neither is a coverage that is
// invalid, which reads as unknown (CoverageOver), nor an arrival_driven caller's absent or
// malformed mapping, which leaves its budget's target-load verdict incomplete.
func ReadBackgroundManifest(path string) (BackgroundManifest, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return BackgroundManifest{}, "", fmt.Errorf("background manifest: read %s: %w", path, err)
	}
	var m BackgroundManifest
	if err := DecodeDocument(data, &m); err != nil {
		return BackgroundManifest{}, "", fmt.Errorf("background manifest: read %s: %w", path, err)
	}
	var written struct {
		Callers []map[string]json.RawMessage `json:"callers"`
	}
	if err := json.Unmarshal(data, &written); err != nil {
		return BackgroundManifest{}, "", fmt.Errorf("background manifest: read %s: %w", path, err)
	}
	for i, members := range written.Callers {
		if _, held := members["arrival_mapping"]; !held && m.Callers[i].LoadRelation != RelationArrivalDriven {
			return BackgroundManifest{}, "", fmt.Errorf("background manifest %s: caller %s is %s and writes no arrival_mapping, which every caller but an arrival_driven one writes as null",
				path, m.Callers[i].CallerID, m.Callers[i].LoadRelation)
		}
	}
	if err := m.validate(); err != nil {
		return BackgroundManifest{}, "", fmt.Errorf("background manifest %s: %w", path, err)
	}
	return m, digestOf(data), nil
}

// validate holds a background manifest to its schema version, source digest and producer, and each
// caller to its id, named once, its budget, its relation, its evidence, its events, the shape of its
// coverage intervals, the bound and content count its relation allows, and an arrival_mapping on
// an arrival_driven caller alone.
func (m BackgroundManifest) validate() error {
	if m.SchemaVersion != TraceInputVersion {
		return fmt.Errorf("schema_version %d, want %d", m.SchemaVersion, TraceInputVersion)
	}
	if m.SourceDigest == "" || m.ProducerRevision == "" {
		return errors.New("no source_digest or no producer_revision")
	}
	ids := map[string]bool{}
	for _, c := range m.Callers {
		if c.CallerID == "" || ids[c.CallerID] {
			return fmt.Errorf("caller %q has no id, or is listed twice", c.CallerID)
		}
		ids[c.CallerID] = true
		if err := c.validate(); err != nil {
			return fmt.Errorf("caller %s: %w", c.CallerID, err)
		}
	}
	return nil
}

func (c BackgroundCaller) validate() error {
	switch {
	case !slices.Contains(budgetOwnerKinds, c.BudgetOwnerKind) || c.BudgetOwnerID == "":
		return fmt.Errorf("budget owner %q %q is not one of API-contract v18's", c.BudgetOwnerKind, c.BudgetOwnerID)
	case c.RateResource != nil && *c.RateResource == "":
		return errors.New("rate_resource is empty, where none is null")
	case !slices.Contains(loadRelations, c.LoadRelation):
		return fmt.Errorf("load_relation %q is none of %s", c.LoadRelation, strings.Join(loadRelations, ", "))
	}
	if c.EvidenceRef != nil {
		if err := c.EvidenceRef.check(); err != nil {
			return err
		}
	}
	bounded := c.LoadRelation == RelationBounded
	switch {
	case bounded && c.Bound == nil:
		return errors.New("it is bounded, and its bound is missing or null")
	case !bounded && c.Bound != nil:
		return fmt.Errorf("it is %s, and carries a bound, which only a bounded caller does", c.LoadRelation)
	case !bounded && c.ContentCreatingUnits != nil:
		return fmt.Errorf("it is %s, and carries content_creating_units %d, which only a bounded caller does", c.LoadRelation, *c.ContentCreatingUnits)
	case c.LoadRelation != RelationArrivalDriven && c.ArrivalMapping != nil:
		return fmt.Errorf("it is %s, and carries an arrival_mapping, which only an arrival_driven caller does", c.LoadRelation)
	}
	if b := c.Bound; b != nil {
		switch {
		case b.Value < 0:
			return fmt.Errorf("its bound's value %d is below zero", b.Value)
		case !isUTC(b.Interval.Start) || !isUTC(b.Interval.End):
			return errors.New("its bound's interval is not in UTC")
		case b.Interval.End.Before(b.Interval.Start):
			return errors.New("its bound's interval ends before its start")
		case b.Justification == "":
			return errors.New("its bound has no justification")
		}
		if n := c.ContentCreatingUnits; n != nil && (*n < 0 || *n > b.Value) {
			return fmt.Errorf("its content_creating_units %d is not from 0 to its bound's value %d", *n, b.Value)
		}
	}
	for i, ev := range c.ObservedEvents {
		switch {
		case !isUTC(ev.At):
			return fmt.Errorf("observed event %d is not at a UTC instant", i)
		case ev.RequestCount < 1:
			return fmt.Errorf("observed event %d counts %d requests", i, ev.RequestCount)
		case !slices.Contains(chargeClasses, ev.ChargeClass):
			return fmt.Errorf("observed event %d's charge_class %q is not one of API-contract v18's", i, ev.ChargeClass)
		case negative(ev.ChargedUnits) || negative(ev.ChargeUpperBound):
			return fmt.Errorf("observed event %d has a charge below zero", i)
		}
	}
	if c.ObservationCoverage != nil {
		for i, interval := range *c.ObservationCoverage {
			switch {
			case !slices.Contains(coverageStatuses, interval.Status):
				return fmt.Errorf("coverage interval %d's status %q is none of %s", i, interval.Status, strings.Join(coverageStatuses, ", "))
			case !isUTC(interval.Start) || !isUTC(interval.End):
				return fmt.Errorf("coverage interval %d is not in UTC", i)
			case interval.Gaps == nil:
				return fmt.Errorf("coverage interval %d has no gaps list", i)
			}
			if interval.EvidenceRef != nil {
				if err := interval.EvidenceRef.check(); err != nil {
					return fmt.Errorf("coverage interval %d: %w", i, err)
				}
			}
			for _, gap := range interval.Gaps {
				if !isUTC(gap.Start) || !isUTC(gap.End) {
					return fmt.Errorf("coverage interval %d has a gap not in UTC", i)
				}
			}
		}
	}
	return nil
}

// ContentUnits is a bounded caller's count of content-creating units, and whether it is known: a
// null or absent count is unknown, never 0, and leaves its budget's content comparison incomplete.
func (c BackgroundCaller) ContentUnits() (int64, bool) {
	if c.LoadRelation != RelationBounded || c.ContentCreatingUnits == nil {
		return 0, false
	}
	return *c.ContentCreatingUnits, true
}

// BudgetKey is a shared budget: its owner's kind and id and its rate resource ("" where GitHub
// supplied none).
type BudgetKey struct {
	OwnerKind, OwnerID, Resource string
}

func (k BudgetKey) String() string {
	return k.OwnerKind + " " + k.OwnerID + " " + cmp.Or(k.Resource, "(no rate resource)")
}

func compareBudgets(a, b BudgetKey) int {
	return cmp.Or(strings.Compare(a.OwnerKind, b.OwnerKind), strings.Compare(a.OwnerID, b.OwnerID), strings.Compare(a.Resource, b.Resource))
}

// exclusive says whether k is a complete key, a known owner with its rate resource: a contribution
// counted under it is a contribution to that budget alone.
func (k BudgetKey) exclusive() bool {
	return k.OwnerKind != "unknown" && k.Resource != ""
}

// mayCharge says whether a contribution counted under k may have charged budget b, as API-record
// contract v42 reads an unknown owner and a null rate resource: b is k where k is exclusive; where
// k names no rate resource, b may be any resource of k's owner; where k's owner is unknown, b may be
// any budget, since no record shows which budgets its job could reach. The contribution still counts
// under k alone.
func (k BudgetKey) mayCharge(b BudgetKey) bool {
	switch {
	case k.OwnerKind == "unknown":
		return true
	case k.Resource == "":
		return b.OwnerKind == k.OwnerKind && b.OwnerID == k.OwnerID
	}
	return b == k
}

// Budget is the caller's budget.
func (c BackgroundCaller) Budget() BudgetKey {
	k := BudgetKey{OwnerKind: c.BudgetOwnerKind, OwnerID: c.BudgetOwnerID}
	if c.RateResource != nil {
		k.Resource = *c.RateResource
	}
	return k
}

// ContentIncomplete is each budget of the manifest whose content comparison a bounded caller with an
// unknown content count leaves incomplete, with those callers, in budget and caller order.
func (m BackgroundManifest) ContentIncomplete() map[BudgetKey][]string {
	out := map[BudgetKey][]string{}
	for _, c := range m.Callers {
		if _, known := c.ContentUnits(); c.LoadRelation == RelationBounded && !known {
			out[c.Budget()] = append(out[c.Budget()], c.CallerID)
		}
	}
	for k := range out {
		slices.Sort(out[k])
	}
	return out
}

// Caller is the caller of the manifest named id.
func (m BackgroundManifest) Caller(id string) (BackgroundCaller, bool) {
	i := slices.IndexFunc(m.Callers, func(c BackgroundCaller) bool { return c.CallerID == id })
	if i < 0 {
		return BackgroundCaller{}, false
	}
	return m.Callers[i], true
}

// CoverageSpan is one span [Start, End) of a caller's coverage: complete, partial with its known
// gaps, or unknown with why.
type CoverageSpan struct {
	Start, End time.Time
	Status     string
	Gaps       []CoverageGap
	Reason     string
}

// coverageInvalid is why a caller's coverage is invalid, "" where it is valid: intervals out of the
// order of their starts, one that ends before its start or overlaps the one before it, a complete
// interval with no evidence or whose evidence is the observed list itself (its basis
// observed_events, or its evidence's digest the manifest's own source digest), and gaps on an
// interval that is not partial or a gap that is no part of its interval. Invalid coverage is read as
// unknown, never as a refusal of the manifest and never as complete. Neither the caller's bound nor
// its load relation is read: they describe target load, which coverage does not.
func (c BackgroundCaller) coverageInvalid(sourceDigest string) string {
	intervals := *c.ObservationCoverage
	for i, interval := range intervals {
		switch {
		case interval.End.Before(interval.Start):
			return fmt.Sprintf("interval %d ends at %s, before its start %s", i, stamp(interval.End), stamp(interval.Start))
		case i > 0 && interval.Start.Before(intervals[i-1].Start):
			return fmt.Sprintf("interval %d starts before interval %d, out of their order", i, i-1)
		case i > 0 && interval.Start.Before(intervals[i-1].End):
			return fmt.Sprintf("interval %d overlaps interval %d", i, i-1)
		case interval.Status == CoverageStatusComplete && interval.EvidenceRef == nil:
			return fmt.Sprintf("interval %d is complete with no evidence_ref", i)
		case interval.Status == CoverageStatusComplete && (interval.Basis == observedEventsBasis || interval.EvidenceRef.Digest == sourceDigest):
			return fmt.Sprintf("interval %d is complete on the observed list alone, which is no evidence from outside it", i)
		case interval.Status != CoverageStatusPartial && len(interval.Gaps) > 0:
			return fmt.Sprintf("interval %d is %s and lists gaps, which only a partial interval does", i, interval.Status)
		}
		for _, gap := range interval.Gaps {
			if !gap.Start.Before(gap.End) || gap.Start.Before(interval.Start) || interval.End.Before(gap.End) || gap.Reason == "" {
				return fmt.Sprintf("interval %d has a gap [%s, %s) that is empty, outside it or has no reason", i, stamp(gap.Start), stamp(gap.End))
			}
		}
	}
	return ""
}

// CoverageOver is the caller's coverage of [from, end), in spans in time order that cover it whole:
// each interval clipped to it, a partial one keeping the gaps inside it, two complete intervals that
// meet at one endpoint one span, and every time no interval covers unknown. A missing coverage makes
// the whole of it unknown, and so does an invalid one (coverageInvalid). sourceDigest is the
// background manifest's own source_digest.
func (c BackgroundCaller) CoverageOver(sourceDigest string, from, end time.Time) []CoverageSpan {
	if !from.Before(end) {
		return nil
	}
	if c.ObservationCoverage == nil {
		return []CoverageSpan{{Start: from, End: end, Status: CoverageStatusUnknown, Reason: "the caller has no observation_coverage, so its whole period is unknown"}}
	}
	if why := c.coverageInvalid(sourceDigest); why != "" {
		return []CoverageSpan{{Start: from, End: end, Status: CoverageStatusUnknown, Reason: "its observation_coverage is invalid, so it is unknown: " + why}}
	}
	var spans []CoverageSpan
	add := func(span CoverageSpan) {
		if !span.Start.Before(span.End) {
			return
		}
		if n := len(spans); n > 0 {
			last := &spans[n-1]
			if last.End.Equal(span.Start) && last.Status == span.Status && last.Status != CoverageStatusPartial && last.Reason == span.Reason {
				last.End = span.End
				return
			}
		}
		spans = append(spans, span)
	}
	at := from
	for _, interval := range *c.ObservationCoverage {
		start, stop := maxInstant(interval.Start, from), minInstant(interval.End, end)
		if !start.Before(stop) {
			continue
		}
		add(CoverageSpan{Start: at, End: start, Status: CoverageStatusUnknown, Reason: "no coverage interval covers it"})
		span := CoverageSpan{Start: start, End: stop, Status: interval.Status}
		for _, gap := range interval.Gaps {
			if g := (CoverageGap{Start: maxInstant(gap.Start, start), End: minInstant(gap.End, stop), Reason: gap.Reason}); g.Start.Before(g.End) {
				span.Gaps = append(span.Gaps, g)
			}
		}
		if interval.Status == CoverageStatusUnknown {
			span.Reason = "the producer cannot say what it holds"
		}
		add(span)
		at = stop
	}
	add(CoverageSpan{Start: at, End: end, Status: CoverageStatusUnknown, Reason: "no coverage interval covers it"})
	return spans
}

// ObservedRequests is how many requests the caller's observed events hold in [from, end).
func (c BackgroundCaller) ObservedRequests(from, end time.Time) int64 {
	var n int64
	for _, ev := range c.ObservedEvents {
		if !ev.At.Before(from) && ev.At.Before(end) {
			n += ev.RequestCount
		}
	}
	return n
}

func maxInstant(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minInstant(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// LimitManifest is API-contract v18's resource-limit manifest: each shared budget's authoritative
// limits, with the digest of the evidence it was produced from and the producer's revision.
type LimitManifest struct {
	Budgets          []LimitBudget `json:"budgets"`
	ProducerRevision string        `json:"producer_revision"`
	SchemaVersion    int           `json:"schema_version"`
	SourceDigest     string        `json:"source_digest"`
}

// LimitBudget is one budget's limits: its primary hourly limit, its reset observations, its content
// minute and hour limits, each null where unknown (which prevents a passing comparison where it is
// required), and its evidence.
type LimitBudget struct {
	BudgetOwnerID      string             `json:"budget_owner_id"`
	BudgetOwnerKind    string             `json:"budget_owner_kind"`
	ContentHourLimit   *int64             `json:"content_hour_limit"`
	ContentMinuteLimit *int64             `json:"content_minute_limit"`
	EvidenceRef        *EvidenceRef       `json:"evidence_ref"`
	PrimaryHourlyLimit *int64             `json:"primary_hourly_limit"`
	RateResource       *string            `json:"rate_resource"`
	ResetObservations  []ResetObservation `json:"reset_observations"`
}

// ResetObservation is one observation of a budget's reset: when it was observed, the reset it named
// and the limit GitHub answered.
type ResetObservation struct {
	Limit      int64     `json:"limit"`
	ObservedAt time.Time `json:"observed_at"`
	ResetAt    time.Time `json:"reset_at"`
}

// Budget is the budget the limits are of.
func (b LimitBudget) Budget() BudgetKey {
	k := BudgetKey{OwnerKind: b.BudgetOwnerKind, OwnerID: b.BudgetOwnerID}
	if b.RateResource != nil {
		k.Resource = *b.RateResource
	}
	return k
}

// ReadLimitManifest reads API-contract v18's resource-limit manifest strictly (readDocument) and
// answers it with its SHA-256: an unknown member, a missing member, a null where a value is due, a
// schema_version other than 1, a budget named twice, a limit below zero, a reset observation out of
// UTC or a malformed evidence_ref refuse it.
func ReadLimitManifest(path string) (LimitManifest, string, error) {
	var m LimitManifest
	digest, err := readDocument("limit manifest", path, &m)
	if err != nil {
		return LimitManifest{}, "", err
	}
	if err := m.validate(); err != nil {
		return LimitManifest{}, "", fmt.Errorf("limit manifest %s: %w", path, err)
	}
	return m, digest, nil
}

func (m LimitManifest) validate() error {
	if m.SchemaVersion != TraceInputVersion {
		return fmt.Errorf("schema_version %d, want %d", m.SchemaVersion, TraceInputVersion)
	}
	if m.SourceDigest == "" || m.ProducerRevision == "" {
		return errors.New("no source_digest or no producer_revision")
	}
	seen := map[BudgetKey]bool{}
	for _, b := range m.Budgets {
		k := b.Budget()
		switch {
		case !slices.Contains(budgetOwnerKinds, b.BudgetOwnerKind) || b.BudgetOwnerID == "" || b.RateResource != nil && *b.RateResource == "":
			return fmt.Errorf("budget %s is no budget of API-contract v18's", k)
		case seen[k]:
			return fmt.Errorf("budget %s is listed twice", k)
		case negative(b.PrimaryHourlyLimit) || negative(b.ContentMinuteLimit) || negative(b.ContentHourLimit):
			return fmt.Errorf("budget %s has a limit below zero", k)
		}
		seen[k] = true
		if b.EvidenceRef != nil {
			if err := b.EvidenceRef.check(); err != nil {
				return fmt.Errorf("budget %s: %w", k, err)
			}
		}
		for _, r := range b.ResetObservations {
			if !isUTC(r.ObservedAt) || !isUTC(r.ResetAt) || r.Limit < 0 {
				return fmt.Errorf("budget %s has a reset observation out of UTC or with a limit below zero", k)
			}
		}
	}
	return nil
}
