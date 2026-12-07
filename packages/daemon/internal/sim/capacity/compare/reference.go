// Package compare is the comparison of a capacity run's stream with the raw record (task
// cr-compare): its reading of the raw reference files the trace export writes beside its trace
// manifest and bindings file, the raw instants it reconstructs from them itself, and the
// comparisons of the stream's runs, jobs and API use with that record. The raw side is an
// independent computation: it takes its instants from the reference files alone, never from an
// exported offset, I + d, the stream's own accounting or the replay's placement.
package compare

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// ReferenceVersion is the schema_version of the raw reference file.
const ReferenceVersion = 1

// The events a reference line is of: a request's start, or its response.
const (
	EventRequest  = "request"
	EventResponse = "response"
)

// The bases of a reference line's raw instant: anchored, a directly observed event whose raw
// monotonic offset m the job's one clock anchor (W, M and O) maps, at W + (O - M) + m; timestamp, an
// event whose raw offset is genuinely null, at its stored UTC timestamp T; and unmapped, a present
// offset whose job has no proven mapping (no anchor, two anchors, or a stored timestamp that fails
// the floor check), which gives no instant.
const (
	BasisAnchored  = "anchored"
	BasisTimestamp = "timestamp"
	BasisUnmapped  = "unmapped"
)

// The joins of a job's inventory match, in the reading's own words.
const (
	JoinUnambiguous = "unambiguous"
	JoinAmbiguous   = "ambiguous"
	JoinNone        = "none"
)

// Reference is one raw reference file (task cr-trace-export): its header, and one line for each
// request and each response of each exported job, in the file's order (Lines[i] is the file's line
// i + 2), with the file's lower-case hex SHA-256.
type Reference struct {
	Header ReferenceHeader
	Lines  []ReferenceLine
	Digest string
}

// ReferenceHeader is a reference file's first line: its schema version, the digest of the
// observations it was written from (the paired trace manifest's source_digest), the producer's
// revision, and the file's own scope.
type ReferenceHeader struct {
	ProducerRevision string         `json:"producer_revision"`
	SchemaVersion    int            `json:"schema_version"`
	Scope            ReferenceScope `json:"scope"`
	SourceDigest     string         `json:"source_digest"`
}

// ReferenceScope is what a reference file covers: the interval [start, end) in UTC, its inventory
// capture, and its repository, which every line is of.
type ReferenceScope struct {
	Interval         ReferenceInterval `json:"interval"`
	InventoryCapture string            `json:"inventory_capture"`
	Repository       string            `json:"repository"`
}

// ReferenceInterval is a half-open interval [Start, End) in UTC.
type ReferenceInterval struct {
	End   time.Time `json:"end"`
	Start time.Time `json:"start"`
}

// ReferenceLine is one event's raw basis, keyed by its trace, its request's sequence and its event:
// its source identities (the observation, repository, run, attempt, the recorder's job UUID and the
// inventory's job id), its basis with the raw values it rests on (W, M and O and the raw offset m
// for an anchored line; the stored UTC timestamp T for a timestamp line; m, the stored timestamp
// where there is one, and the reason for an unmapped line), the stored timestamp the reading
// reports for an anchored event, and the inventory origin I with its source precision, beside the
// job's join. Every INT64 is a canonical decimal string, and I, its precision and the inventory job
// id are null where the join is not unambiguous: no I is chosen for such a job.
type ReferenceLine struct {
	Basis                            string     `json:"basis"`
	Event                            string     `json:"event"`
	InventoryJobID                   *string    `json:"inventory_job_id"`
	InventoryJobStartedAt            *time.Time `json:"inventory_job_started_at"`
	InventoryJobStartedAtPrecisionNS *string    `json:"inventory_job_started_at_precision_ns"`
	JobInstanceID                    string     `json:"job_instance_id"`
	Join                             string     `json:"join"`
	MonoNS                           *string    `json:"mono_ns"`
	ObservationID                    string     `json:"observation_id"`
	OffsetOriginMonoNS               *string    `json:"offset_origin_mono_ns"`
	RawOffsetNS                      *string    `json:"raw_offset_ns"`
	Reason                           *string    `json:"reason"`
	Repository                       string     `json:"repository"`
	RequestSeq                       string     `json:"request_seq"`
	RunAttempt                       string     `json:"run_attempt"`
	RunID                            string     `json:"run_id"`
	StoredAt                         *string    `json:"stored_at"`
	TraceID                          string     `json:"trace_id"`
	UTCNS                            *string    `json:"utc_ns"`
}

// EventKey names one event of a trace: the trace, its request's sequence, and the request or its
// response.
type EventKey struct {
	TraceID    string
	RequestSeq int64
	Event      string
}

func (k EventKey) String() string {
	return fmt.Sprintf("%s %d of trace %s", k.Event, k.RequestSeq, k.TraceID)
}

// Key is the event the line is of.
func (l ReferenceLine) Key() EventKey {
	seq, _ := capacity.DecimalInt64(l.RequestSeq)
	return EventKey{TraceID: l.TraceID, RequestSeq: seq, Event: l.Event}
}

// anchor is the line's clock anchor, W, M and O, and whether it carries one.
func (l ReferenceLine) anchor() (string, bool) {
	if l.UTCNS == nil || l.MonoNS == nil || l.OffsetOriginMonoNS == nil {
		return "", false
	}
	return fmt.Sprintf("W %s, M %s, O %s", *l.UTCNS, *l.MonoNS, *l.OffsetOriginMonoNS), true
}

// lineName names the reference line at index i of Lines by its number in the file and its event.
func (r Reference) lineName(i int) string {
	return fmt.Sprintf("reference line %d (%s)", i+2, r.Lines[i].Key())
}

// ReadReference reads a raw reference file strictly, with its SHA-256 (Reference.Digest). Its first
// line is the header and every other line one event, each one JSON object read by
// capacity.DecodeDocument, which refuses an unknown member, a missing one and a null where a value
// is due. It refuses an empty file or line, a schema_version other than 1, a line of another
// repository than the scope's, an integer that is no canonical decimal string, an observation_id
// that is not the recorder's `<job_instance_id>/<request_seq>/<start|response>`, two lines of one
// key, a response with no line of its request, the lines of one trace that name two runs, attempts,
// recorder jobs, joins, inventory jobs or origins, and each line's basis without the raw values it
// rests on: an anchored line without W, M, O, m or its stored timestamp, a timestamp line without
// its stored timestamp or with a raw offset, and an unmapped line without its raw offset or its
// reason. An unambiguous job's line names its inventory job, I and I's precision; an ambiguous or
// unjoined job's names none of them. A valid unmapped line is no refusal: it makes its job's raw
// timing incomplete (Resolve).
func ReadReference(path string) (Reference, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Reference{}, fmt.Errorf("raw reference: read %s: %w", path, err)
	}
	r, err := parseReference(data)
	if err != nil {
		return Reference{}, fmt.Errorf("raw reference %s: %w", path, err)
	}
	sum := sha256.Sum256(data)
	r.Digest = hex.EncodeToString(sum[:])
	return r, nil
}

func parseReference(data []byte) (Reference, error) {
	if len(data) == 0 {
		return Reference{}, errors.New("the file is empty, with no header line")
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	var r Reference
	if err := capacity.DecodeDocument(lines[0], &r.Header); err != nil {
		return Reference{}, fmt.Errorf("line 1 (the header): %w", err)
	}
	if err := r.Header.validate(); err != nil {
		return Reference{}, fmt.Errorf("line 1 (the header): %w", err)
	}
	keys := map[EventKey]int{}
	for i, data := range lines[1:] {
		var l ReferenceLine
		if len(bytes.TrimSpace(data)) == 0 {
			return Reference{}, fmt.Errorf("line %d is empty", i+2)
		}
		if err := capacity.DecodeDocument(data, &l); err != nil {
			return Reference{}, fmt.Errorf("line %d: %w", i+2, err)
		}
		if err := l.validate(r.Header.Scope.Repository); err != nil {
			return Reference{}, fmt.Errorf("line %d: %w", i+2, err)
		}
		key := l.Key()
		if other, held := keys[key]; held {
			return Reference{}, fmt.Errorf("line %d holds %s, which line %d holds too", i+2, key, other)
		}
		keys[key] = i + 2
		r.Lines = append(r.Lines, l)
	}
	jobs := map[string]ReferenceLine{}
	for i, l := range r.Lines {
		if l.Event == EventResponse {
			if _, held := keys[EventKey{TraceID: l.TraceID, RequestSeq: l.Key().RequestSeq, Event: EventRequest}]; !held {
				return Reference{}, fmt.Errorf("line %d holds %s, and no line holds its request", i+2, l.Key())
			}
		}
		first, held := jobs[l.TraceID]
		if !held {
			jobs[l.TraceID] = l
			continue
		}
		if first.Repository != l.Repository || first.RunID != l.RunID || first.RunAttempt != l.RunAttempt || first.JobInstanceID != l.JobInstanceID ||
			first.Join != l.Join || !equalString(first.InventoryJobID, l.InventoryJobID) || !equalString(first.InventoryJobStartedAtPrecisionNS, l.InventoryJobStartedAtPrecisionNS) ||
			!equalTime(first.InventoryJobStartedAt, l.InventoryJobStartedAt) {
			return Reference{}, fmt.Errorf("line %d of trace %s names another run, attempt, recorder job, join, inventory job or origin than the trace's first line", i+2, l.TraceID)
		}
	}
	return r, nil
}

func (h ReferenceHeader) validate() error {
	switch {
	case h.SchemaVersion != ReferenceVersion:
		return fmt.Errorf("schema_version %d, want %d", h.SchemaVersion, ReferenceVersion)
	case h.SourceDigest == "" || h.ProducerRevision == "":
		return errors.New("no source_digest or no producer_revision")
	case !raw.IsRepositoryName(h.Scope.Repository) || h.Scope.InventoryCapture == "":
		return errors.New("its scope names no repository or no inventory capture")
	case !utc(h.Scope.Interval.Start) || !utc(h.Scope.Interval.End) || !h.Scope.Interval.Start.Before(h.Scope.Interval.End):
		return errors.New("its scope's interval is not [start, end) in UTC, start first")
	}
	return nil
}

// validate holds one line to its key, its identities, its join and its basis, each INT64 a
// canonical decimal string.
func (l ReferenceLine) validate(repository string) error {
	seq, okSeq := capacity.DecimalInt64(l.RequestSeq)
	run, okRun := capacity.DecimalInt64(l.RunID)
	attempt, okAttempt := capacity.DecimalInt64(l.RunAttempt)
	marker := "start"
	if l.Event == EventResponse {
		marker = "response"
	}
	switch {
	case l.Event != EventRequest && l.Event != EventResponse:
		return fmt.Errorf("event %q is neither %s nor %s", l.Event, EventRequest, EventResponse)
	case l.TraceID == "":
		return errors.New("no trace_id")
	case !okSeq || seq < 1:
		return fmt.Errorf("request_seq %q is no positive canonical decimal string", l.RequestSeq)
	case !okRun || run < 1 || !okAttempt || attempt < 1:
		return fmt.Errorf("run_id %q or run_attempt %q is no positive canonical decimal string", l.RunID, l.RunAttempt)
	case l.Repository != repository:
		return fmt.Errorf("its repository %q is not its scope's %s", l.Repository, repository)
	case l.JobInstanceID == "":
		return errors.New("no job_instance_id")
	case l.ObservationID != l.JobInstanceID+"/"+l.RequestSeq+"/"+marker:
		return fmt.Errorf("observation_id %q is not %s/%s/%s, the recorder's id of its event", l.ObservationID, l.JobInstanceID, l.RequestSeq, marker)
	}
	for _, v := range []struct {
		name  string
		value *string
	}{{"utc_ns", l.UTCNS}, {"mono_ns", l.MonoNS}, {"offset_origin_mono_ns", l.OffsetOriginMonoNS}, {"raw_offset_ns", l.RawOffsetNS},
		{"inventory_job_started_at_precision_ns", l.InventoryJobStartedAtPrecisionNS}, {"inventory_job_id", l.InventoryJobID}} {
		if v.value != nil {
			if _, ok := capacity.DecimalInt64(*v.value); !ok {
				return fmt.Errorf("%s %q is no canonical decimal INT64 string", v.name, *v.value)
			}
		}
	}
	if l.StoredAt != nil {
		if _, err := storedNS(*l.StoredAt); err != nil {
			return err
		}
	}
	if err := l.validateJoin(); err != nil {
		return err
	}
	return l.validateBasis()
}

// validateJoin holds the line's inventory origin to its job's join: an unambiguous job names its
// inventory job, I in UTC and I's positive precision; an ambiguous or unjoined job names none.
func (l ReferenceLine) validateJoin() error {
	switch l.Join {
	case JoinUnambiguous:
		id, _ := capacity.DecimalInt64(nullable(l.InventoryJobID))
		precision, _ := capacity.DecimalInt64(nullable(l.InventoryJobStartedAtPrecisionNS))
		switch {
		case l.InventoryJobID == nil || id < 1:
			return errors.New("its job's join is unambiguous, and it names no inventory_job_id")
		case l.InventoryJobStartedAt == nil || !utc(*l.InventoryJobStartedAt):
			return errors.New("its job's join is unambiguous, and it names no inventory origin I in UTC (inventory_job_started_at)")
		case l.InventoryJobStartedAtPrecisionNS == nil || precision < 1:
			return errors.New("its job's join is unambiguous, and it names no positive source precision of I (inventory_job_started_at_precision_ns)")
		}
	case JoinAmbiguous, JoinNone:
		if l.InventoryJobID != nil || l.InventoryJobStartedAt != nil || l.InventoryJobStartedAtPrecisionNS != nil {
			return fmt.Errorf("its job's join is %s, and it names an inventory job, an I or I's precision, where no I is chosen for such a job", l.Join)
		}
	default:
		return fmt.Errorf("join %q is none of %s, %s and %s", l.Join, JoinUnambiguous, JoinAmbiguous, JoinNone)
	}
	return nil
}

// validateBasis holds the line to the raw values its basis rests on.
func (l ReferenceLine) validateBasis() error {
	_, anchored := l.anchor()
	anyAnchor := l.UTCNS != nil || l.MonoNS != nil || l.OffsetOriginMonoNS != nil
	switch l.Basis {
	case BasisAnchored:
		switch {
		case !anchored || l.RawOffsetNS == nil:
			return errors.New("it is anchored without its job's W, M and O (utc_ns, mono_ns, offset_origin_mono_ns) or its raw offset m (raw_offset_ns)")
		case l.StoredAt == nil:
			return errors.New("it is anchored without the stored UTC timestamp the reading reports for it (stored_at)")
		case l.Reason != nil:
			return errors.New("it is anchored and gives a reason, which only an unmapped line does")
		}
	case BasisTimestamp:
		switch {
		case l.StoredAt == nil:
			return errors.New("it is a timestamp line without its stored UTC timestamp T (stored_at)")
		case l.RawOffsetNS != nil || anyAnchor:
			return errors.New("it is a timestamp line and carries a raw offset or an anchor, where its event's raw offset is genuinely null")
		case l.Reason != nil:
			return errors.New("it is a timestamp line and gives a reason, which only an unmapped line does")
		}
	case BasisUnmapped:
		switch {
		case l.RawOffsetNS == nil:
			return errors.New("it is unmapped without its present raw offset m (raw_offset_ns)")
		case l.Reason == nil || strings.TrimSpace(*l.Reason) == "":
			return errors.New("it is unmapped without its reason")
		case anyAnchor && !anchored:
			return errors.New("it is unmapped and carries part of an anchor, not W, M and O whole")
		}
	default:
		return fmt.Errorf("basis %q is none of %s, %s and %s", l.Basis, BasisAnchored, BasisTimestamp, BasisUnmapped)
	}
	return nil
}

// storedNS is a stored UTC timestamp as integer epoch nanoseconds, all of its fractional digits
// kept: RFC 3339 in UTC, written with Z.
func storedNS(s string) (int64, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || !strings.HasSuffix(s, "Z") {
		return 0, fmt.Errorf("stored_at %q is no UTC RFC 3339 timestamp", s)
	}
	return t.UnixNano(), nil
}

// FloorUS is v rounded down to a whole microsecond, toward negative infinity: API-contract v18's
// floor "including for negative epoch values", which checks an anchored instant against its stored
// six-fractional-digit timestamp.
func FloorUS(v int64) int64 {
	q := v / 1000
	if v%1000 < 0 {
		q--
	}
	return q * 1000
}

// RawEvent is one reference line's event with the instant the comparison reconstructs from the
// line's raw values alone, as integer epoch nanoseconds: W + (O - M) + m for an anchored line, the
// stored timestamp T for a timestamp line, and none for an unmapped line or an anchored line whose
// floor check fails. Index is the line's index in Lines.
type RawEvent struct {
	Index   int
	Key     EventKey
	Instant int64
	Known   bool
	Why     string
	Floor   string
}

// RawJob is one job of a reference (the lines of one trace): its join, and why its raw timing is
// incomplete (an unmapped line, two anchors among its lines, a failed floor check, or an inventory
// job the capacity input does not hold), none where it is complete.
type RawJob struct {
	TraceID    string
	Join       string
	Incomplete []string
}

// Resolved is a reference's raw side: each event with its raw instant, in the file's order, and
// each job's raw timing.
type Resolved struct {
	Reference Reference
	Events    []RawEvent
	Jobs      map[string]*RawJob
	byKey     map[EventKey]int
}

// Event is the raw event of key, and whether the reference holds a line of it.
func (r Resolved) Event(key EventKey) (RawEvent, bool) {
	i, held := r.byKey[key]
	if !held {
		return RawEvent{}, false
	}
	return r.Events[i], true
}

// Resolve reconstructs each line's raw instant itself (RawEvent) and holds each line's I to the
// collected started_at of the job its inventory_job_id names in the capacity input, refusing a line
// whose I is not that start. A job whose lines carry more than one anchor, a line that is unmapped,
// an anchored line whose floor_us(W + (O - M) + m) is not its stored timestamp, and an inventory job
// the capacity input does not hold each make that job's raw timing incomplete, named; the floor
// check's failure is also the line's own (RawEvent.Floor), which the comparison fails.
func Resolve(r Reference, in capacity.Inputs) (Resolved, error) {
	out := Resolved{Reference: r, Jobs: map[string]*RawJob{}, byKey: map[EventKey]int{}}
	anchors := map[string][]string{}
	for i, l := range r.Lines {
		job := out.Jobs[l.TraceID]
		if job == nil {
			job = &RawJob{TraceID: l.TraceID, Join: l.Join}
			if l.InventoryJobID != nil {
				id, _ := capacity.DecimalInt64(*l.InventoryJobID)
				collected, held := in.CollectedJob(l.Repository, id)
				switch {
				case !held:
					job.Incomplete = append(job.Incomplete, fmt.Sprintf("the capacity input holds no job %d of %s, so I of %s is not checked", id, l.Repository,
						r.lineName(i)))
				case collected.Started == nil || !collected.Started.Equal(*l.InventoryJobStartedAt):
					return Resolved{}, fmt.Errorf("%s names I %s, and job %d's collected started_at is %s", r.lineName(i),
						l.InventoryJobStartedAt.UTC().Format(time.RFC3339Nano), id, startedText(collected))
				}
			}
			out.Jobs[l.TraceID] = job
		}
		if a, held := l.anchor(); held && !slices.Contains(anchors[l.TraceID], a) {
			anchors[l.TraceID] = append(anchors[l.TraceID], a)
		}
		ev := RawEvent{Index: i, Key: l.Key()}
		ev.Instant, ev.Known, ev.Why, ev.Floor = instantOf(l)
		if ev.Why != "" {
			job.Incomplete = append(job.Incomplete, r.lineName(i)+" "+ev.Why)
		}
		out.byKey[ev.Key] = len(out.Events)
		out.Events = append(out.Events, ev)
	}
	for trace, list := range anchors {
		if len(list) > 1 {
			job := out.Jobs[trace]
			job.Incomplete = append(job.Incomplete, fmt.Sprintf("its reference lines carry %d different anchors (%s), where one job has one", len(list),
				strings.Join(list, "; ")))
		}
	}
	return out, nil
}

// instantOf is the raw instant of a line, from its own raw values, with why it has none and the
// floor check's failure: an anchored line's W + (O - M) + m, in integer arithmetic, whose floor_us
// must be its stored timestamp; a timestamp line's T with all of its stored digits; and no instant
// for an unmapped line.
func instantOf(l ReferenceLine) (int64, bool, string, string) {
	switch l.Basis {
	case BasisTimestamp:
		t, _ := storedNS(*l.StoredAt)
		return t, true, "", ""
	case BasisUnmapped:
		return 0, false, "is unmapped: " + *l.Reason, ""
	}
	sum := new(big.Int)
	for i, s := range []string{*l.UTCNS, *l.OffsetOriginMonoNS, *l.MonoNS, *l.RawOffsetNS} {
		v, _ := capacity.DecimalInt64(s)
		if i == 2 {
			sum.Sub(sum, big.NewInt(v))
		} else {
			sum.Add(sum, big.NewInt(v))
		}
	}
	if !sum.IsInt64() {
		return 0, false, "gives W + (O - M) + m past an INT64 of epoch nanoseconds", ""
	}
	at := sum.Int64()
	stored, _ := storedNS(*l.StoredAt)
	if FloorUS(at) != stored {
		floor := fmt.Sprintf("floor_us(W + (O - M) + m) = floor_us(%d) = %d ns is not its stored timestamp %s (%d ns)", at, FloorUS(at), *l.StoredAt, stored)
		return 0, false, "fails the floor check: " + floor, floor
	}
	return at, true, "", ""
}

// startedText is a collected job's started_at as text, null where it has none.
func startedText(job raw.Job) string {
	if job.Started == nil {
		return "null"
	}
	return job.Started.UTC().Format(time.RFC3339Nano)
}

func nullable(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func equalString(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func equalTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func utc(t time.Time) bool { return !t.IsZero() && t.Location() == time.UTC }
