package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// identifierLiveRevision is api/live_frames.go's deliveryLiveRevision: the 64-bit FNV-1a of an
// encoding, as 16 lowercase hex digits.
func identifierLiveRevision(encoded []byte) string {
	hash := fnv.New64a()
	_, _ = hash.Write(encoded)
	return hex.EncodeToString(hash.Sum(nil))
}

// identifierLiveRevisionWithout is api/delivery_live_diff.go's deliveryLiveRevisionWithout: the
// revision of a field's encoding less the subfields excluded leaves out, as json.Marshal writes
// what is left.
func identifierLiveRevisionWithout(value json.RawMessage, excluded []string) (string, error) {
	if len(excluded) == 0 {
		return identifierLiveRevision(value), nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(value, &object); err != nil {
		return "", err
	}
	for _, name := range excluded {
		delete(object, name)
	}
	kept, err := json.Marshal(object)
	if err != nil {
		return "", err
	}
	return identifierLiveRevision(kept), nil
}

// identifierLiveRevisedFields is, for each view kind whose revised fields hold a mapped clock value,
// each such field with the subfields its native revision leaves out (api/live_frames.go
// deliveryLiveKinds): the window revised whole, the timeline's measures less their computed_at,
// window and freshness, and the measures view's measures whole.
var identifierLiveRevisedFields = map[string]map[string][]string{
	"timeline": {"window": nil, "measures": {"computed_at", "window", "freshness"}},
	"measures": {"window": nil, "measures": nil},
}

// identifierLiveFrameParts is a snapshot's or delta's members as the frame's own bytes hold them.
type identifierLiveFrameParts struct {
	Type string                     `json:"type"`
	Body map[string]json.RawMessage `json:"body"`
	Set  map[string]json.RawMessage `json:"set"`
	Revs struct {
		Fields map[string]string `json:"fields"`
	} `json:"revs"`
}

func identifierLiveFramePartsOf(raw []byte) (identifierLiveFrameParts, error) {
	var parts identifierLiveFrameParts
	if err := json.Unmarshal(raw, &parts); err != nil {
		return parts, fmt.Errorf("the frame does not decode: %w", err)
	}
	switch parts.Type {
	case "snapshot", "delta":
		return parts, nil
	}
	return parts, fmt.Errorf("a %q frame is no snapshot or delta", parts.Type)
}

// members is what the frame carries of the view's body: a snapshot's whole body, or the fields a
// delta's set replaces, with the path prefix Verification v11 gives each.
func (p identifierLiveFrameParts) members() (map[string]json.RawMessage, string) {
	if p.Type == "snapshot" {
		return p.Body, "$.body"
	}
	return p.Set, "$.set"
}

// identifierLiveRevisionError says why the frame's revs.fields[field] is not the native revision
// of the same frame's own field bytes: a snapshot revises every field it holds, and a delta
// revises exactly the fields its set sends.
func identifierLiveRevisionError(raw []byte, kind, field string) error {
	excluded, ok := identifierLiveRevisedFields[kind][field]
	if !ok {
		return fmt.Errorf("a %s view revises no field %q that holds a mapped clock value", kind, field)
	}
	parts, err := identifierLiveFramePartsOf(raw)
	if err != nil {
		return err
	}
	members, prefix := parts.members()
	value, sent := members[field]
	printed, revised := parts.Revs.Fields[field]
	switch {
	case !sent && !revised && parts.Type == "delta":
		return nil
	case !sent || !revised:
		return fmt.Errorf("the %s holds %s.%s=%t and revs.fields.%s=%t", parts.Type, prefix, field, sent, field, revised)
	}
	want, err := identifierLiveRevisionWithout(value, excluded)
	if err != nil {
		return fmt.Errorf("%s.%s does not decode: %w", prefix, field, err)
	}
	if printed != want {
		return fmt.Errorf("revs.fields.%s %s is not the native revision %s of the frame's own %s.%s bytes", field, printed, want, prefix, field)
	}
	return nil
}

// identifierLiveRevisionBinding binds a frame's revs.fields[field] on each side through that
// side's own frame bytes, left and right, never by comparing the two hashes: the hashed inputs are
// compared at their own paths under their own bindings.
func identifierLiveRevisionBinding(kind, field string, left, right []byte) identifierTimestampBinding {
	return identifierTimestampBinding{Derived: func(path string, lv, rv any, _ func(left, right any) error, res *identifierComparisonResult) {
		bound := true
		for _, side := range []struct {
			name  string
			value any
			raw   []byte
		}{{"left", lv, left}, {"right", rv, right}} {
			fail := func(detail string) {
				res.differ(path+" "+side.name+" "+detail, identifierGeneratedFact("live-revision", path, side.name+" "+detail, lv, rv))
				bound = false
			}
			if side.raw == nil {
				fail("frame was not captured")
				continue
			}
			if err := identifierLiveRevisionError(side.raw, kind, field); err != nil {
				fail(err.Error())
				continue
			}
			parts, _ := identifierLiveFramePartsOf(side.raw)
			if printed, _ := side.value.(string); printed != parts.Revs.Fields[field] {
				fail("revision is not the one its captured frame carries")
			}
		}
		if bound {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "live-revision",
				Source: "api/live_frames.go deliveryLiveRevision of each side's own frame " + field + " bytes, " + identifierLiveRevisionRule(kind, field)})
		}
	}}
}

func identifierLiveRevisionRule(kind, field string) string {
	if excluded := identifierLiveRevisedFields[kind][field]; len(excluded) > 0 {
		return "less " + strings.Join(excluded, ", ") + " (api/delivery_live_diff.go deliveryLiveRevisionWithout)"
	}
	return "whole"
}

// identifierLiveView is a subscribed delivery view as the hub resolves it
// (api/delivery_live_hub_view.go parseDeliveryLiveView): its kind, its preset's days, 0 for a
// custom range and for a pipeline view, and the canonical key every identical view shares.
type identifierLiveView struct {
	Kind   string
	Preset int
	Key    string
}

// identifierLiveViewOf resolves a subscribe frame's view as parseDeliveryWindowView and
// parsePipelineLiveView key it.
func identifierLiveViewOf(view any) (identifierLiveView, error) {
	encoded, err := json.Marshal(view)
	if err != nil {
		return identifierLiveView{}, err
	}
	var decoded struct {
		Kind   string `json:"kind"`
		Window *struct {
			Preset *int    `json:"preset"`
			From   *string `json:"from"`
			To     *string `json:"to"`
		} `json:"window"`
		Query *string `json:"query"`
		At    *string `json:"at"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return identifierLiveView{}, err
	}
	resolved := identifierLiveView{Kind: decoded.Kind}
	switch decoded.Kind {
	case "timeline", "measures":
		query := url.Values{}
		if decoded.Query != nil {
			if query, err = url.ParseQuery(*decoded.Query); err != nil {
				return identifierLiveView{}, err
			}
		}
		query.Del("from")
		query.Del("to")
		var named string
		switch window := decoded.Window; {
		case window != nil && window.Preset != nil && window.From == nil && window.To == nil:
			resolved.Preset = *window.Preset
			named = "preset:" + strconv.Itoa(resolved.Preset)
		case window != nil && window.Preset == nil && window.From != nil && window.To != nil:
			from, err := time.Parse(time.RFC3339, strings.TrimSpace(*window.From))
			if err != nil {
				return identifierLiveView{}, err
			}
			to, err := time.Parse(time.RFC3339, strings.TrimSpace(*window.To))
			if err != nil {
				return identifierLiveView{}, err
			}
			named = from.UTC().Format(time.RFC3339Nano) + "," + to.UTC().Format(time.RFC3339Nano)
		default:
			return identifierLiveView{}, fmt.Errorf("a %s view names a preset or a from and to", decoded.Kind)
		}
		resolved.Key = decoded.Kind + "|" + named + "|" + query.Encode()
	case "pipeline":
		resolved.Key = "pipeline|now|"
		if decoded.At != nil {
			at, err := time.Parse(time.RFC3339, *decoded.At)
			if err != nil {
				return identifierLiveView{}, err
			}
			resolved.Key = "pipeline|" + at.UTC().Format(time.RFC3339Nano) + "|"
		}
	default:
		return identifierLiveView{}, fmt.Errorf("view kind %q carries no mapped clock value", decoded.Kind)
	}
	return resolved, nil
}

// identifierLiveProducer is the generating operation of a live frame's clock values: a recompute's
// read (api/delivery_live_hub_worker.go (*deliveryHub).read), whose hub sample the view's read and
// compute take, or an expiry, which samples again and computes over the population it retained,
// narrowed to the window then ((*deliveryHub).expire).
func identifierLiveProducer(kind string, expiry bool) string {
	if expiry {
		return "api/delivery_live_hub_worker.go (*deliveryHub).expire: h.clock.Now() over the retained population narrowed to the window"
	}
	if kind == "pipeline" {
		return "api/delivery_live_hub_worker.go (*deliveryHub).read: h.clock.Now() handed to readPipelineView"
	}
	return "api/delivery_live_hub_worker.go (*deliveryHub).read: h.clock.Now() handed to readDeliveryView and deliveryLiveCompute"
}

// identifierLiveMappedClocks is Verification v11's /ws/live rows for one frame of view: each clock
// value a snapshot's body, or a delta's set as it sends it, carries from the generating sample, and
// what the hub adds to that sample. The hub's sample is in UTC (hubClockOf) and the body is
// json.Marshal's (encodeDeliveryBody). A custom window's ends stay exact, and so does a pinned at.
func identifierLiveMappedClocks(view identifierLiveView, raw []byte, expiry bool) (map[string]identifierMappedClock, error) {
	parts, err := identifierLiveFramePartsOf(raw)
	if err != nil {
		return nil, err
	}
	members, prefix := parts.members()
	clock := func(offset time.Duration) identifierMappedClock {
		return identifierMappedClock{Clock: identifierClockProcess, Producer: identifierLiveProducer(view.Kind, expiry), Precision: time.Nanosecond,
			Encoder: identifierEncoderJSONTime, Offset: offset}
	}
	days := time.Duration(view.Preset) * 24 * time.Hour
	paths := map[string]identifierMappedClock{}
	window := func(object string) {
		if view.Preset == 0 {
			return
		}
		paths[object+".to"] = clock(0)
		paths[object+".from"] = clock(-days)
	}
	_, sendsWindow := members["window"]
	_, sendsMeasures := members["measures"]
	switch view.Kind {
	case "timeline":
		if sendsWindow {
			window(prefix + ".window")
		}
		if sendsMeasures {
			window(prefix + ".measures.window")
			paths[prefix+".measures.computed_at"] = clock(0)
		}
	case "measures":
		if sendsWindow {
			window(prefix + ".window")
		}
		if parts.Type == "snapshot" {
			paths[prefix+".computed_at"] = clock(0)
		}
	case "pipeline":
		if parts.Type == "snapshot" {
			paths[prefix+".computed_at"] = clock(0)
		}
	}
	return paths, nil
}

// identifierLivePresetError checks one frame of a preset view against the exact derivations of
// its one hub sample, which witness no clock: each window's from is exactly its to less the
// preset's days of 24 hours, the computation timestamp is that to, and a frame that holds both of
// the timeline's window objects holds the same window twice.
func identifierLivePresetError(view identifierLiveView, raw []byte) error {
	if view.Preset == 0 {
		return nil
	}
	parts, err := identifierLiveFramePartsOf(raw)
	if err != nil {
		return err
	}
	members, prefix := parts.members()
	days := time.Duration(view.Preset) * 24 * time.Hour
	type windowed struct {
		Window *struct {
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"window"`
		ComputedAt *string `json:"computed_at"`
	}
	check := func(path string, object windowed) error {
		if object.Window == nil {
			return nil
		}
		to, err := time.Parse(time.RFC3339Nano, object.Window.To)
		if err != nil {
			return fmt.Errorf("%s.window.to is no RFC3339 timestamp", path)
		}
		if want := to.Add(-days).UTC().Format(time.RFC3339Nano); object.Window.From != want {
			return fmt.Errorf("%s.window.from %s is not its to less %d days of 24 hours, %s", path, object.Window.From, view.Preset, want)
		}
		if object.ComputedAt != nil && *object.ComputedAt != object.Window.To {
			return fmt.Errorf("%s.computed_at %s is not its window's to %s", path, *object.ComputedAt, object.Window.To)
		}
		return nil
	}
	top := windowed{}
	if rawWindow, ok := members["window"]; ok {
		if err := json.Unmarshal(rawWindow, &top.Window); err != nil {
			return fmt.Errorf("%s.window does not decode: %w", prefix, err)
		}
	}
	if rawComputed, ok := members["computed_at"]; ok {
		if err := json.Unmarshal(rawComputed, &top.ComputedAt); err != nil {
			return fmt.Errorf("%s.computed_at does not decode: %w", prefix, err)
		}
	}
	if err := check(prefix, top); err != nil {
		return err
	}
	if view.Kind != "timeline" {
		return nil
	}
	rawMeasures, ok := members["measures"]
	if !ok {
		return nil
	}
	var measures windowed
	if err := json.Unmarshal(rawMeasures, &measures); err != nil {
		return fmt.Errorf("%s.measures does not decode: %w", prefix, err)
	}
	if err := check(prefix+".measures", measures); err != nil {
		return err
	}
	if top.Window != nil && measures.Window != nil && *top.Window != *measures.Window {
		return fmt.Errorf("%s.measures.window is not the same window as %s.window", prefix, prefix)
	}
	return nil
}

// How the hub produced a captured frame (api/delivery_live_hub.go Subscribe): fresh, by the
// recompute or expiry the harness bracketed; retained, from the clean body an earlier computation
// left; or recomputed, a snapshot of a view an earlier subscription named whose bytes are not that
// body's, which a recompute already under way at the subscribe may have answered.
const (
	identifierLiveFresh      = "fresh"
	identifierLiveRetained   = "retained"
	identifierLiveRecomputed = "recomputed"
)

// identifierLiveFrame is one snapshot or delta of a delivery view as the harness captured it: its
// bytes unmodified, the view, how the hub produced it (Origin), and the witness of the generating
// operation: for a fresh frame the harness bracket of the subscribe frame, write or expiry that
// caused it, and for a retained snapshot that of the computation that produced it (Original).
type identifierLiveFrame struct {
	View     identifierLiveView
	Raw      []byte
	Origin   string
	Expiry   bool
	Witness  *identifierClockWitness
	Original *identifierLiveFrame
}

// clocks is each mapped clock value of the frame, by its frame path, with its witness. A retained
// snapshot binds to its original computation's witness and must hold that computation's exact
// timestamp bytes. One whose original computation was not witnessed, and a recomputed snapshot, are
// gaps, answered without a witness so that no comparison binds them.
func (f *identifierLiveFrame) clocks() (map[string]identifierClockValue, error) {
	mapped, err := identifierLiveMappedClocks(f.View, f.Raw, f.Expiry)
	if err != nil {
		return nil, err
	}
	witness := f.Witness
	var gap error
	switch f.Origin {
	case identifierLiveFresh:
	case identifierLiveRetained:
		witness = nil
		switch {
		case f.Original == nil || f.Original.Witness == nil:
			gap = fmt.Errorf("a retained snapshot of %s whose original computation was not witnessed is a gap", f.View.Key)
		default:
			if gap = identifierLiveRetainedError(f, f.Original, mapped); gap == nil {
				witness = f.Original.Witness
			}
		}
	default:
		witness = nil
		gap = fmt.Errorf("a %s snapshot of %s may come from a computation that began before its subscribe frame: a gap", f.Origin, f.View.Key)
	}
	return identifierWitnessedClocks(mapped, witness), gap
}

// identifierLiveRetainedError says why retained does not hold, at every mapped path, the exact
// timestamp bytes of original, the snapshot of the computation that produced it.
func identifierLiveRetainedError(retained, original *identifierLiveFrame, mapped map[string]identifierMappedClock) error {
	if original.View.Key != retained.View.Key {
		return fmt.Errorf("a retained snapshot of %s names an original of %s", retained.View.Key, original.View.Key)
	}
	retainedRoot, err := decodeStrictJSON(retained.Raw)
	if err != nil {
		return err
	}
	originalRoot, err := decodeStrictJSON(original.Raw)
	if err != nil {
		return err
	}
	for _, path := range sortedMapKeys(mapped, nil) {
		have, _ := identifierJSONPathValue(retainedRoot, path)
		want, _ := identifierJSONPathValue(originalRoot, path)
		if !jsonEqualExact(have, want) {
			return fmt.Errorf("a retained snapshot of %s holds %s=%v, not its original computation's %v", retained.View.Key, path, have, want)
		}
	}
	return nil
}

// identifierLiveHeldClocks is what a subscriber holds after a snapshot and then each delta, by
// body path: a delta replaces the clock values of the fields its set sends, and a field it does not
// send keeps the earlier value and that value's witness.
func identifierLiveHeldClocks(frames []*identifierLiveFrame) (map[string]identifierClockValue, error) {
	held := map[string]identifierClockValue{}
	for index, frame := range frames {
		parts, err := identifierLiveFramePartsOf(frame.Raw)
		if err != nil {
			return nil, err
		}
		if (index == 0) != (parts.Type == "snapshot") {
			return nil, fmt.Errorf("frame %d is a %s; a subscriber holds a snapshot and then deltas", index, parts.Type)
		}
		clocks, err := frame.clocks()
		if err != nil {
			return nil, err
		}
		members, prefix := parts.members()
		for field := range members {
			for path := range held {
				if path == "$."+field || strings.HasPrefix(path, "$."+field+".") {
					delete(held, path)
				}
			}
		}
		for path, value := range clocks {
			held["$"+strings.TrimPrefix(path, prefix)] = value
		}
	}
	return held, nil
}

// identifierRerootedClocks is clocks with the from prefix of each path replaced by to: a frame's
// body paths as an answer that holds the body alone names them, or as a table row holding the
// frame names them.
func identifierRerootedClocks(clocks map[string]identifierClockValue, from, to string) map[string]identifierClockValue {
	if clocks == nil {
		return nil
	}
	out := make(map[string]identifierClockValue, len(clocks))
	for path, value := range clocks {
		if rest, ok := strings.CutPrefix(path, from); ok {
			out[to+rest] = value
		}
	}
	return out
}

// identifierWitnessedValuesError says why a mapped clock value of body does not bind through its
// own witness, for a read whose answer no comparison holds.
func identifierWitnessedValuesError(body []byte, clocks map[string]identifierClockValue) error {
	root, err := decodeStrictJSON(body)
	if err != nil {
		return err
	}
	for _, path := range sortedMapKeys(clocks, nil) {
		value, _ := identifierJSONPathValue(root, path)
		raw, ok := value.(string)
		if !ok {
			return fmt.Errorf("%s holds no timestamp", path)
		}
		clock := clocks[path]
		if err := identifierClockValueError(raw, clock.identifierMappedClock, clock.Witness); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

// Delivery/reconcile.go's BackfillWindow and reconcileOverlap, which stepSince derives a step's
// since from.
const (
	identifierReconcileBackfill = 28 * 24 * time.Hour
	identifierReconcileOverlap  = time.Hour
)

// identifierStandInRequest is one request the harness's GitHub stand-in received, read on the
// harness clock as its handler began.
type identifierStandInRequest struct {
	Key     string
	Receipt identifierClockReading
}

// identifierReconcileStep is one windowed step of a reconcile pass: the scope walkWindowed writes
// before the step's window, the delivery_reconcile_progress row stepSince reads (step and scope),
// and the through the pass read from it, nil where it read none.
type identifierReconcileStep struct {
	Scope         string
	Step          string
	ProgressScope string
	Through       *time.Time
}

// identifierReconcilePass is one reconcile pass's witness: the harness readings that bound the
// sample (*Reconcile).runOnce takes before its first GitHub call, the steps the pass read progress
// for, and the process the alignment record aligns. Gap says why no witness exists.
type identifierReconcilePass struct {
	Lower, Upper             identifierClockReading
	LowerSource, UpperSource string
	Steps                    []identifierReconcileStep
	DispatchPID              int
	Alignment                *identifierProcessAlignment
	Gap                      string
}

// identifierReconcilePassesOf is the witness of each reconcile pass of one process, in order, from
// the harness reading before the process started and the stand-in's receipts of each pass's
// requests. A pass samples its clock before its first GitHub call, and a process runs its passes
// one at a time, each after the last request of the one before returned: the first pass is bounded
// below by the process's start, a later one by the previous pass's last receipt, and every pass
// above by its own first receipt.
func identifierReconcilePassesOf(start identifierClockReading, passes [][]identifierStandInRequest) []identifierReconcilePass {
	out := make([]identifierReconcilePass, len(passes))
	extremes := func(requests []identifierStandInRequest) (first, last identifierStandInRequest) {
		first, last = requests[0], requests[0]
		for _, request := range requests[1:] {
			if request.Receipt.Mono < first.Receipt.Mono {
				first = request
			}
			if request.Receipt.Mono > last.Receipt.Mono {
				last = request
			}
		}
		return first, last
	}
	for index, requests := range passes {
		pass := &out[index]
		if len(requests) == 0 {
			pass.Gap = fmt.Sprintf("pass %d sent the stand-in no request, so nothing bounds its sample above", index+1)
			continue
		}
		first, _ := extremes(requests)
		pass.Upper, pass.UpperSource = first.Receipt, "the stand-in's receipt of the pass's first request ("+first.Key+")"
		if index == 0 {
			pass.Lower, pass.LowerSource = start, "the harness reading before the process started"
		} else {
			if len(passes[index-1]) == 0 {
				pass.Gap = fmt.Sprintf("later pass %d has no proven lower bound: the pass before it sent the stand-in no request", index+1)
				continue
			}
			_, previous := extremes(passes[index-1])
			if previous.Receipt.Mono > first.Receipt.Mono {
				gap := fmt.Sprintf("a request is attributed to the wrong pass: pass %d holds a receipt after pass %d's first request", index, index+1)
				pass.Gap = gap
				if out[index-1].Gap == "" {
					out[index-1].Gap = gap
				}
				continue
			}
			pass.Lower, pass.LowerSource = previous.Receipt, "the stand-in's receipt of the previous pass's last request ("+previous.Key+")"
		}
		if err := identifierHarnessBracketError(pass.Lower, pass.Upper); err != nil {
			pass.Gap = fmt.Sprintf("pass %d's bounds: %v", index+1, err)
		}
	}
	return out
}

// identifierSampleInterval is a closed interval of pass samples, empty where From is after To.
type identifierSampleInterval struct{ From, To time.Time }

type identifierSampleSet []identifierSampleInterval

func (s identifierSampleSet) intersect(other identifierSampleSet) identifierSampleSet {
	var out identifierSampleSet
	for _, a := range s {
		for _, b := range other {
			from, to := a.From, a.To
			if b.From.After(from) {
				from = b.From
			}
			if b.To.Before(to) {
				to = b.To
			}
			if !from.After(to) {
				out = append(out, identifierSampleInterval{from, to})
			}
		}
	}
	return out
}

func (s identifierSampleSet) String() string {
	if len(s) == 0 {
		return "{}"
	}
	parts := make([]string, len(s))
	for index, interval := range s {
		parts[index] = "[" + interval.From.UTC().Format(time.RFC3339Nano) + ", " + interval.To.UTC().Format(time.RFC3339Nano) + "]"
	}
	return strings.Join(parts, " ∪ ")
}

// identifierWindowFragmentPattern is walkWindowed's two spellings of a window
// (delivery/windowed.go): "<scope> in [<a>, <b>]" for a fetch error and "<scope>: <n> results in
// the window [<a>, <b>]" for a result cap, each bound formatWindowBound's UTC RFC3339 seconds.
var identifierWindowFragmentPattern = regexp.MustCompile(`( in |: \d+ results in the window )\[(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ), (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ)\]`)

// identifierWindowFragment is one window a diagnostic prints: the text before its spelling, which
// ends with the step's scope, its two printed bounds and where they start, and the halvings
// walkWindowed made from the step's top-level window to it, true for a second half.
type identifierWindowFragment struct {
	Before       string
	From, To     string
	FromAt, ToAt int
	Halves       []bool
}

func identifierWindowFragments(text string) []identifierWindowFragment {
	var out []identifierWindowFragment
	for _, match := range identifierWindowFragmentPattern.FindAllStringSubmatchIndex(text, -1) {
		out = append(out, identifierWindowFragment{
			Before: text[:match[0]], From: text[match[4]:match[5]], To: text[match[6]:match[7]],
			FromAt: match[4], ToAt: match[6],
		})
	}
	return out
}

// identifierFragmentSamples is every sample s in within for which step's window, from stepSince's
// since to s and halved as f.Halves says, prints f's bounds. since is the stored through less
// reconcileOverlap where that is after s less BackfillWindow, else s less BackfillWindow
// (stepSince); each halving takes mid = lo + (hi - lo) / 2 in integer nanoseconds, the first half
// [lo, mid] and the second [mid + 1s, hi], and only a window two seconds wide or more halves
// (walkWindowed); each bound prints truncated to whole UTC seconds (formatWindowBound). Every
// bound is non-decreasing in s, so each printed bound's preimage is one interval.
func identifierFragmentSamples(f identifierWindowFragment, step identifierReconcileStep, within identifierSampleInterval) (identifierSampleSet, error) {
	bound := func(printed string) (time.Time, error) {
		at, err := time.Parse(time.RFC3339, printed)
		if err != nil || at.UTC().Format(time.RFC3339) != printed {
			return time.Time{}, fmt.Errorf("window bound %q is not formatWindowBound's UTC RFC3339 seconds", printed)
		}
		return at, nil
	}
	a, err := bound(f.From)
	if err != nil {
		return nil, err
	}
	b, err := bound(f.To)
	if err != nil {
		return nil, err
	}
	printedAs := func(at time.Time, shift time.Duration) identifierSampleInterval {
		return identifierSampleInterval{at.Add(shift), at.Add(shift + time.Second - time.Nanosecond)}
	}
	whole := identifierSampleSet{within}
	// The backfill window's width does not depend on s, so each halving moves both ends by the
	// same offset from s - BackfillWindow.
	lo, hi := time.Duration(0), identifierReconcileBackfill
	halvable := true
	for _, second := range f.Halves {
		if hi-lo < 2*time.Second {
			halvable = false
			break
		}
		mid := lo + (hi-lo)/2
		if second {
			lo = mid + time.Second
		} else {
			hi = mid
		}
	}
	var feasible identifierSampleSet
	if halvable {
		floor := whole.intersect(identifierSampleSet{printedAs(a, identifierReconcileBackfill-lo)}).
			intersect(identifierSampleSet{printedAs(b, identifierReconcileBackfill-hi)})
		if step.Through != nil {
			floor = floor.intersect(identifierSampleSet{{step.Through.Add(identifierReconcileBackfill - identifierReconcileOverlap), within.To}})
		}
		feasible = append(feasible, floor...)
	}
	if step.Through != nil && len(f.Halves) == 0 {
		since := step.Through.Add(-identifierReconcileOverlap)
		if since.UTC().Format(time.RFC3339) == f.From {
			resumed := whole.intersect(identifierSampleSet{printedAs(b, 0)}).
				intersect(identifierSampleSet{{within.From, since.Add(identifierReconcileBackfill - time.Nanosecond)}})
			feasible = append(feasible, resumed...)
		}
	}
	return feasible, nil
}

// identifierPassSamples is every sample of pass that explains each window text prints, by the step
// whose scope ends the text before the window: one sample must give every bound.
func identifierPassSamples(text string, pass *identifierReconcilePass) ([]identifierWindowFragment, identifierSampleSet, error) {
	fragments := identifierWindowFragments(text)
	if len(fragments) == 0 {
		return nil, nil, nil
	}
	if pass == nil {
		return nil, nil, fmt.Errorf("its window fragment has no pass witness")
	}
	if pass.Gap != "" {
		return nil, nil, fmt.Errorf("its pass has no witness: %s", pass.Gap)
	}
	witness := &identifierClockWitness{Clock: identifierClockProcess, DispatchPID: pass.DispatchPID, Before: pass.Lower, After: pass.Upper, Alignment: pass.Alignment}
	if err := witness.check(identifierClockProcess); err != nil {
		return nil, nil, fmt.Errorf("its pass witness: %w", err)
	}
	feasible := identifierSampleSet{{pass.Lower.Wall, pass.Upper.Wall}}
	for _, fragment := range fragments {
		var step *identifierReconcileStep
		for index := range pass.Steps {
			candidate := &pass.Steps[index]
			if strings.HasSuffix(fragment.Before, candidate.Scope) && (step == nil || len(candidate.Scope) > len(step.Scope)) {
				step = candidate
			}
		}
		if step == nil {
			return nil, nil, fmt.Errorf("window [%s, %s] names no windowed step of its pass", fragment.From, fragment.To)
		}
		samples, err := identifierFragmentSamples(fragment, *step, identifierSampleInterval{pass.Lower.Wall, pass.Upper.Wall})
		if err != nil {
			return nil, nil, err
		}
		feasible = feasible.intersect(samples)
	}
	if len(feasible) == 0 {
		var printed []string
		for _, fragment := range fragments {
			printed = append(printed, "["+fragment.From+", "+fragment.To+"]")
		}
		return nil, nil, fmt.Errorf("no single sample of its pass in [%s, %s] gives every printed bound %s",
			pass.Lower.Wall.Format(time.RFC3339Nano), pass.Upper.Wall.Format(time.RFC3339Nano), strings.Join(printed, " "))
	}
	return fragments, feasible, nil
}

// summary is the pass's witness as a binding audit keeps it, with the samples that explain the
// bound diagnostic where one was bound.
func (p *identifierReconcilePass) summary(feasible identifierSampleSet) string {
	var steps []string
	for _, step := range p.Steps {
		through := "none"
		if step.Through != nil {
			through = step.Through.UTC().Format(time.RFC3339Nano)
		}
		steps = append(steps, step.Step+" through="+through)
	}
	text := fmt.Sprintf("pass pid=%d L=%s (%s) U=%s (%s) width=%s steps=[%s]", p.DispatchPID,
		p.Lower.Wall.Format(time.RFC3339Nano), p.LowerSource, p.Upper.Wall.Format(time.RFC3339Nano), p.UpperSource,
		p.Upper.Wall.Sub(p.Lower.Wall), strings.Join(steps, ", "))
	if feasible != nil {
		text += " explaining samples=" + feasible.String()
	}
	return text
}

// identifierFragmentBound binds the same diagnostic of two programs, each written by its own pass:
// every window fragment of each must be explained by one sample of that side's pass, and left is
// answered with each printed bound replaced by right's, so that every other byte compares exactly.
func identifierFragmentBound(left, right string, lp, rp *identifierReconcilePass) (string, string, error) {
	lf, lset, err := identifierPassSamples(left, lp)
	if err != nil {
		return "", "", fmt.Errorf("left %w", err)
	}
	rf, rset, err := identifierPassSamples(right, rp)
	if err != nil {
		return "", "", fmt.Errorf("right %w", err)
	}
	if len(lf) != len(rf) {
		return "", "", fmt.Errorf("the two sides print %d and %d window fragments", len(lf), len(rf))
	}
	if len(lf) == 0 {
		return left, "", nil
	}
	bound := left
	for index := len(lf) - 1; index >= 0; index-- {
		bound = bound[:lf[index].ToAt] + rf[index].To + bound[lf[index].ToAt+len(lf[index].To):]
		bound = bound[:lf[index].FromAt] + rf[index].From + bound[lf[index].FromAt+len(lf[index].From):]
	}
	return bound, "delivery/windowed.go walkWindowed's window from delivery/reconcile.go stepSince over the pass sample; left " +
		lp.summary(lset) + "; right " + rp.summary(rset), nil
}

// identifierFragmentBinding binds a diagnostic on each side through its own pass's witness, then
// holds left, with right's printed bounds in place of its own, to right under the R4 rule at the
// same path where one applies, and exactly where none does. The bytes outside the windows are held
// so even where a window binds on neither side, and that rule is then still judged.
func identifierFragmentBinding(lp, rp *identifierReconcilePass) identifierTimestampBinding {
	return identifierTimestampBinding{Derived: func(path string, left, right any, permit func(left, right any) error, res *identifierComparisonResult) {
		fail := func(kind, detail string) {
			res.differ(path+" "+detail, identifierGeneratedFact(kind, path, detail, left, right))
		}
		ls, lok := left.(string)
		rs, rok := right.(string)
		if !lok || !rok {
			fail("reconcile-fragment", "a window fragment binding holds no text on both sides")
			return
		}
		bound, source, err := identifierFragmentBound(ls, rs, lp, rp)
		witnessed, fragmented := err == nil, source != ""
		if !witnessed {
			fail("reconcile-fragment", err.Error())
			if bound, err = identifierFragmentBoundsReplaced(ls, rs); err != nil {
				return
			}
		}
		if permit != nil {
			if err := permit(bound, rs); err != nil {
				fail("r4-permission", "failed its R4 rule outside its window fragments: "+err.Error())
				return
			}
			source += "; the rest under its R4 rule"
		} else if bound != rs {
			fail("reconcile-fragment", "differs outside its window fragments")
			return
		}
		if witnessed && fragmented {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "reconcile-fragment", Source: source})
		}
	}}
}

// identifierFragmentLogCheck is identifierFragmentBinding for a log attribute, which no R4 rule
// covers.
func identifierFragmentLogCheck(lp, rp *identifierReconcilePass) func(left, right string) error {
	return func(left, right string) error {
		bound, _, err := identifierFragmentBound(left, right, lp, rp)
		if err != nil {
			return err
		}
		if bound != right {
			return fmt.Errorf("differs outside its window fragments")
		}
		return nil
	}
}

// identifierFragmentBoundsReplaced is text with each window bound it prints replaced, in order,
// by the bound from prints at the same place.
func identifierFragmentBoundsReplaced(text, from string) (string, error) {
	tf, ff := identifierWindowFragments(text), identifierWindowFragments(from)
	if len(tf) != len(ff) {
		return "", fmt.Errorf("the two texts print %d and %d window fragments", len(tf), len(ff))
	}
	for index := len(tf) - 1; index >= 0; index-- {
		text = text[:tf[index].ToAt] + ff[index].To + text[tf[index].ToAt+len(tf[index].To):]
		text = text[:tf[index].FromAt] + ff[index].From + text[tf[index].FromAt+len(tf[index].From):]
	}
	return text, nil
}

func TestIdentifierClockDerivedValuesRejectUnexplainedForms(t *testing.T) {
	t.Parallel()
	const harnessPID, leftPID, rightPID = 4100, 4200, 4300
	start := time.Date(2026, 12, 14, 6, 0, 0, 123456789, time.UTC)
	harness := func(wall time.Time) identifierClockReading {
		return identifierClockReading{Source: identifierHarnessClockSource, Wall: wall, Mono: time.Hour + wall.Sub(start)}
	}
	alignment := func(pid int) *identifierProcessAlignment {
		record := &identifierProcessAlignment{Role: "control", BuildCommit: strings.Repeat("c", 40), HarnessPID: harnessPID, DispatchPID: pid,
			DispatchPPID: harnessPID, KernelRelease: "6.1.0-control"}
		for call := range 3 {
			before := start.Add(time.Duration(call-3) * time.Second)
			record.Healthz = append(record.Healthz, identifierHealthzBracket{Before: harness(before), After: harness(before.Add(2 * time.Millisecond)),
				Status: http.StatusOK, Date: before.Format(http.TimeFormat)})
		}
		return record
	}
	witness := func(pid int, from time.Time) *identifierClockWitness {
		return &identifierClockWitness{Clock: identifierClockProcess, Provenance: "control subscribe bracket", DispatchPID: pid,
			Before: harness(from), After: harness(from.Add(5 * time.Millisecond)), Alignment: alignment(pid)}
	}
	stamp := func(at time.Time) string { return at.Format(time.RFC3339Nano) }
	encode := func(value any) json.RawMessage {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	week := identifierLiveView{Kind: "timeline", Preset: 7, Key: "timeline|preset:7|"}
	snapshot := func(sample time.Time, fromShift time.Duration, deploys int) []byte {
		window := encode(map[string]string{"from": stamp(sample.Add(-7*24*time.Hour + fromShift)), "to": stamp(sample)})
		measures := encode(map[string]any{"window": window, "computed_at": stamp(sample), "freshness": map[string]any{"last_error": nil},
			"measures": map[string]int{"deploys": deploys}})
		body := encode(map[string]any{"window": window, "measures": measures, "prs": []any{}})
		measuresRev, err := identifierLiveRevisionWithout(measures, identifierLiveRevisedFields["timeline"]["measures"])
		if err != nil {
			t.Fatal(err)
		}
		return encode(map[string]any{"type": "snapshot", "sub": "control", "seq": "4", "changed_at": nil, "body": body,
			"revs": map[string]any{"fields": map[string]string{"window": identifierLiveRevision(window), "measures": measuresRev}}})
	}
	revisions := map[string]identifierTimestampBinding{}
	compareFrames := func(left, right *identifierLiveFrame, change func(*identifierObservedAnswer)) identifierComparisonResult {
		answer := func(frame *identifierLiveFrame) identifierObservedAnswer {
			clocks, _ := frame.clocks()
			return identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Body: frame.Raw, Clocks: clocks}
		}
		la, ra := answer(left), answer(right)
		if change != nil {
			change(&la)
		}
		for _, field := range []string{"window", "measures"} {
			revisions["$.revs.fields."+field] = identifierLiveRevisionBinding("timeline", field, la.Body, ra.Body)
		}
		return compareIdentifierAnswers(la, ra, identifierComparisonConfig{Mode: compareBToH, TimestampPaths: revisions})
	}
	failsFor := func(t *testing.T, result identifierComparisonResult, kind, reason string) {
		t.Helper()
		if result.Equal {
			t.Fatalf("an unexplained value compared equal; want it refused because of %q", reason)
		}
		if len(result.facts) != len(result.Differences) {
			t.Fatalf("failed with a difference no check names: %v", result.Differences)
		}
		for _, fact := range result.facts {
			if fact.Kind != kind || !strings.Contains(fact.Detail, reason) {
				t.Fatalf("failed for another reason than %s %q: %v", kind, reason, result.Differences)
			}
		}
	}
	count := func(result identifierComparisonResult, kind string) int {
		bound := 0
		for _, binding := range result.Bindings {
			if binding.Kind == kind {
				bound++
			}
		}
		return bound
	}

	leftAt, rightAt := start.Add(2*time.Millisecond+11), start.Add(time.Hour+3*time.Millisecond+5)
	fresh := func(pid int, sample, from time.Time) *identifierLiveFrame {
		return &identifierLiveFrame{View: week, Raw: snapshot(sample, 0, 3), Origin: identifierLiveFresh, Witness: witness(pid, from)}
	}
	leftFresh, rightFresh := fresh(leftPID, leftAt, start), fresh(rightPID, rightAt, start.Add(time.Hour))

	t.Run("revision-known-answer", func(t *testing.T) {
		if got := identifierLiveRevision(nil); got != "cbf29ce484222325" {
			t.Fatalf("FNV-1a 64 of nothing = %s, want the offset basis cbf29ce484222325", got)
		}
		if got := identifierLiveRevision([]byte("a")); got != "af63dc4c8601ec8c" {
			t.Fatalf("FNV-1a 64 of %q = %s, want af63dc4c8601ec8c", "a", got)
		}
	})
	t.Run("fresh-preset-snapshots-bind", func(t *testing.T) {
		result := compareFrames(leftFresh, rightFresh, nil)
		if !result.Equal {
			t.Fatalf("witnessed preset snapshots did not bind: %v", result.Differences)
		}
		if got := count(result, "witnessed-clock"); got != 5 {
			t.Fatalf("bound %d mapped values, want the 5 of a preset timeline snapshot", got)
		}
		if got := count(result, "live-revision"); got != 2 {
			t.Fatalf("bound %d revisions, want window and measures", got)
		}
		for _, frame := range []*identifierLiveFrame{leftFresh, rightFresh} {
			if err := identifierLivePresetError(week, frame.Raw); err != nil {
				t.Fatalf("a consistent preset frame failed its derivations: %v", err)
			}
		}
	})
	t.Run("retained-snapshot-binds-to-its-original-witness", func(t *testing.T) {
		retained := &identifierLiveFrame{View: week, Raw: leftFresh.Raw, Origin: identifierLiveRetained, Witness: witness(leftPID, start.Add(time.Second)), Original: leftFresh}
		if _, err := retained.clocks(); err != nil {
			t.Fatalf("a retained snapshot with its original witness: %v", err)
		}
		if result := compareFrames(retained, rightFresh, nil); !result.Equal {
			t.Fatalf("a retained snapshot did not bind to its original witness: %v", result.Differences)
		}
	})
	t.Run("delta-without-measures-keeps-the-earlier-witness", func(t *testing.T) {
		window := encode(map[string]string{"from": stamp(leftAt.Add(time.Minute - 7*24*time.Hour)), "to": stamp(leftAt.Add(time.Minute))})
		delta := encode(map[string]any{"type": "delta", "sub": "control", "seq": "5", "changed_at": nil,
			"set": map[string]any{"window": window, "waiting": []any{}}, "revs": map[string]any{"fields": map[string]string{"window": identifierLiveRevision(window)}}})
		later := &identifierLiveFrame{View: week, Raw: delta, Origin: identifierLiveFresh, Witness: witness(leftPID, leftAt.Add(time.Minute-time.Millisecond))}
		if err := identifierLiveRevisionError(delta, "timeline", "window"); err != nil {
			t.Fatal(err)
		}
		held, err := identifierLiveHeldClocks([]*identifierLiveFrame{leftFresh, later})
		if err != nil {
			t.Fatal(err)
		}
		if held["$.measures.computed_at"].Witness != leftFresh.Witness || held["$.window.to"].Witness != later.Witness {
			t.Fatalf("a delta that sends no measures replaced computed_at's witness, or kept the window's")
		}
	})

	for _, control := range []struct {
		name, kind, reason string
		left               *identifierLiveFrame
		change             func(*identifierObservedAnswer)
	}{
		{"live-value-outside-its-witness", "witnessed-clock", "after its witness",
			&identifierLiveFrame{View: week, Raw: snapshot(start.Add(6*time.Millisecond), 0, 3), Origin: identifierLiveFresh, Witness: witness(leftPID, start)}, nil},
		{"retained-snapshot-rebound-to-a-later-witness", "witnessed-clock", "before its witness",
			&identifierLiveFrame{View: week, Raw: leftFresh.Raw, Origin: identifierLiveFresh, Witness: witness(leftPID, start.Add(time.Second))}, nil},
		{"retained-snapshot-with-no-original-witness", "witnessed-clock", "has no witness",
			&identifierLiveFrame{View: week, Raw: leftFresh.Raw, Origin: identifierLiveRetained, Witness: witness(leftPID, start)}, nil},
		{"wrong-revision-hash", "live-revision", "is not the native revision", leftFresh, func(answer *identifierObservedAnswer) {
			answer.Body = bytes.Replace(answer.Body, []byte(identifierLiveRevision(encode(map[string]string{"from": stamp(leftAt.Add(-7 * 24 * time.Hour)), "to": stamp(leftAt)}))),
				[]byte("0123456789abcdef"), 1)
		}},
		{"hash-used-as-a-witness", "witnessed-clock", "a mapped output ($.revs.fields.window) cannot witness", leftFresh, func(answer *identifierObservedAnswer) {
			for path, value := range answer.Clocks {
				offered := *value.Witness
				offered.Before.Source, offered.After.Source = "$.revs.fields.window", "$.revs.fields.window"
				value.Witness = &offered
				answer.Clocks[path] = value
			}
		}},
	} {
		t.Run(control.name, func(t *testing.T) {
			failsFor(t, compareFrames(control.left, rightFresh, control.change), control.kind, control.reason)
		})
	}
	t.Run("preset-from-off-by-one-second", func(t *testing.T) {
		err := identifierLivePresetError(week, snapshot(leftAt, time.Second, 3))
		if err == nil || !strings.Contains(err.Error(), "is not its to less 7 days") {
			t.Fatalf("a preset from one second off gave %v", err)
		}
	})
	t.Run("retained-snapshot-of-other-bytes", func(t *testing.T) {
		retained := &identifierLiveFrame{View: week, Raw: snapshot(leftAt.Add(time.Nanosecond), 0, 3), Origin: identifierLiveRetained, Original: leftFresh}
		if _, err := retained.clocks(); err == nil || !strings.Contains(err.Error(), "not its original computation's") {
			t.Fatalf("a retained snapshot whose bytes are not its original's gave %v", err)
		}
	})

	// The reconcile window fragment. The pass of each side samples inside its bracket, and the
	// merged-pull-request step either resumes from its stored progress or backfills 28 days.
	scope := "search merged PRs for acme/deploy"
	leftSample, rightSample := start.Add(1500*time.Millisecond), start.Add(time.Hour+2700*time.Millisecond)
	through := start.Add(-30 * time.Minute).Truncate(time.Microsecond)
	// pass is the last pass of a process started at the harness reading started, whose passes'
	// requests the stand-in received as requests says.
	pass := func(pid int, started time.Time, requests [][]identifierStandInRequest, steps []identifierReconcileStep) *identifierReconcilePass {
		passes := identifierReconcilePassesOf(harness(started), requests)
		last := passes[len(passes)-1]
		last.Steps, last.DispatchPID, last.Alignment = steps, pid, alignment(pid)
		return &last
	}
	resumed := []identifierReconcileStep{{Scope: scope, Step: "merged_pull_requests/installation/1", Through: &through}}
	backfill := []identifierReconcileStep{{Scope: scope, Step: "merged_pull_requests/installation/1"}}
	firstPass := func(at time.Time) [][]identifierStandInRequest {
		return [][]identifierStandInRequest{{{"install", harness(at.Add(time.Millisecond))}, {"graphql", harness(at.Add(3 * time.Millisecond))}}}
	}
	text := func(since, until time.Time, tail string) string {
		return "reconcile merged pull requests: " + scope + " in [" + since.UTC().Format(time.RFC3339) + ", " + until.UTC().Format(time.RFC3339) + "]: " + tail
	}
	// compareText compares B's diagnostic left with H's right as a stored column, which H writes
	// with each lone CR as LF under its R4 rule where permitted, and as the failing step's log
	// attribute, which carries the returned error as it is.
	compareText := func(left, right string, lp, rp *identifierReconcilePass, permitted bool) identifierComparisonResult {
		cfg := r4ComparisonConfig{
			TableTimestamps:   map[string]identifierTimestampBinding{"table:delivery_settings[singleton=true].last_error": identifierFragmentBinding(lp, rp)},
			LogRunScopedAttrs: map[string]func(string, string) error{"error-log.error": identifierFragmentLogCheck(lp, rp)},
		}
		stored := right
		if permitted {
			cfg.Permitted = []r4PermittedTransform{{RuleID: "P10-last-error", Location: r4TableLocation("delivery_settings", "singleton=true", "last_error"), Kind: r4TransformLoneCRToLF}}
			stored = strings.ReplaceAll(right, "\r", "\n")
		}
		observe := func(role, column, attribute string) r4Observation {
			return r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{},
				Tables: map[string][]r4TableRow{"delivery_settings": {{Key: "singleton=true", Columns: map[string]any{"last_error": column}}}},
				Logs:   map[string][]r4LogEntry{"error-log": {{Attrs: map[string]any{"error": attribute}}}}, Probes: map[string]int64{}}
		}
		return compareR4BToH(observe("B", left, left), observe("H", stored, right), cfg)
	}
	leftPass := pass(leftPID, leftSample.Add(-100*time.Millisecond), firstPass(leftSample), resumed)
	rightPass := pass(rightPID, rightSample.Add(-100*time.Millisecond), firstPass(rightSample), resumed)
	laterPass := func(lastOfFirst time.Duration) *identifierReconcilePass {
		return pass(leftPID, leftSample.Add(-1100*time.Millisecond), [][]identifierStandInRequest{
			{{"install", harness(leftSample.Add(-900 * time.Millisecond))}, {"pr_runs", harness(leftSample.Add(lastOfFirst))}},
			{{"install", harness(leftSample.Add(time.Millisecond))}},
		}, resumed)
	}
	resumedText := func(until time.Time) string { return text(through.Add(-time.Hour), until, "R4A\rB") }

	t.Run("fragments-of-each-pass-bind", func(t *testing.T) {
		for _, form := range []struct {
			name        string
			left, right string
			lp, rp      *identifierReconcilePass
		}{
			{"resumed-from-stored-progress", resumedText(leftSample), resumedText(rightSample), leftPass, rightPass},
			{"backfill-without-progress", text(leftSample.Add(-28*24*time.Hour), leftSample, "R4A\rB"), text(rightSample.Add(-28*24*time.Hour), rightSample, "R4A\rB"),
				pass(leftPID, leftSample.Add(-100*time.Millisecond), firstPass(leftSample), backfill),
				pass(rightPID, rightSample.Add(-100*time.Millisecond), firstPass(rightSample), backfill)},
			{"later-pass-bounded-by-the-previous-pass", resumedText(leftSample), resumedText(rightSample), laterPass(-time.Millisecond), rightPass},
		} {
			t.Run(form.name, func(t *testing.T) {
				result := compareText(form.left, form.right, form.lp, form.rp, true)
				if !result.Equal {
					t.Fatalf("witnessed window fragments did not bind: %v", result.Differences)
				}
				if got := count(result, "reconcile-fragment"); got != 1 {
					t.Fatalf("bound %d stored fragments, want 1", got)
				}
				if got := count(result, "log-run-scoped"); got != 1 {
					t.Fatalf("bound %d log fragments, want 1", got)
				}
			})
		}
	})
	t.Run("second-half-of-a-halved-backfill-binds", func(t *testing.T) {
		fragment := identifierWindowFragments(text(leftSample.Add(-14*24*time.Hour+time.Second), leftSample, "x"))[0]
		fragment.Halves = []bool{true}
		samples, err := identifierFragmentSamples(fragment, backfill[0], identifierSampleInterval{leftPass.Lower.Wall, leftPass.Upper.Wall})
		if err != nil || len(samples) == 0 {
			t.Fatalf("a second half of the backfill window explained no sample: %v %s", err, samples)
		}
	})
	// The straddling pass's bracket crosses a second, so each bound alone has a sample that prints
	// it, and no one sample prints both.
	second := time.Date(2026, 12, 14, 6, 0, 1, 0, time.UTC)
	straddling := pass(leftPID, second.Add(-50*time.Millisecond), [][]identifierStandInRequest{{{"install", harness(second.Add(50 * time.Millisecond))}}}, backfill)
	otherProcess := *leftPass
	otherProcess.Alignment = alignment(4999)
	for _, control := range []struct {
		name, reason string
		left         string
		lp           *identifierReconcilePass
	}{
		{"fragment-bound-no-single-sample-explains", "no single sample", text(second.Add(-time.Nanosecond-28*24*time.Hour), second, "R4A\rB"), straddling},
		{"bound-off-by-one-second", "no single sample", resumedText(leftSample.Add(-time.Second)), leftPass},
		{"stored-progress-off-by-one-second", "no single sample", text(through.Add(-time.Hour+time.Second), leftSample, "R4A\rB"), leftPass},
		{"request-attributed-to-the-wrong-pass", "attributed to the wrong pass", resumedText(leftSample), laterPass(2 * time.Millisecond)},
		{"later-pass-with-no-proven-lower-bound", "no proven lower bound", resumedText(leftSample),
			pass(leftPID, leftSample.Add(-1100*time.Millisecond), [][]identifierStandInRequest{{}, {{"install", harness(leftSample.Add(time.Millisecond))}}}, resumed)},
		{"fragment-with-no-pass", "has no pass witness", resumedText(leftSample), nil},
		{"pass-witness-aligned-to-another-process", "names pid 4999", resumedText(leftSample), &otherProcess},
	} {
		t.Run(control.name, func(t *testing.T) {
			result := compareText(control.left, resumedText(rightSample), control.lp, rightPass, true)
			if result.Equal {
				t.Fatalf("an unexplained fragment compared equal; want it refused because of %q", control.reason)
			}
			for _, difference := range result.Differences {
				if !strings.Contains(difference, control.reason) {
					t.Fatalf("failed for another reason than %q: %v", control.reason, result.Differences)
				}
			}
		})
	}
	t.Run("other-diagnostic-bytes-compare-exactly", func(t *testing.T) {
		result := compareText(resumedText(leftSample), text(through.Add(-time.Hour), rightSample, "R4A\rC"), leftPass, rightPass, false)
		if result.Equal || len(result.Differences) != 2 {
			t.Fatalf("a diagnostic that differs outside its window compared %v: %v", result.Equal, result.Differences)
		}
		for _, difference := range result.Differences {
			if !strings.Contains(difference, "differs outside its window fragments") {
				t.Fatalf("failed for another reason: %v", result.Differences)
			}
		}
	})
	t.Run("store-safety-expectation-takes-the-right-bounds", func(t *testing.T) {
		got, err := identifierFragmentBoundsReplaced(text(through.Add(-time.Hour), leftSample, "x"), text(through.Add(-time.Hour), rightSample, "y"))
		if err != nil || got != text(through.Add(-time.Hour), rightSample, "x") {
			t.Fatalf("bounds replaced to %q (%v)", got, err)
		}
	})
}
