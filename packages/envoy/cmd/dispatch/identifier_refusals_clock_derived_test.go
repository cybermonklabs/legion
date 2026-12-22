package main

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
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
// delta's set replaces, with the path prefix of each.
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

// identifierLiveMappedClocks is the closed map's /ws/live rows for one frame of view: each clock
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

func identifierRunsStepKey(workflowPath string) string {
	return "runs " + sha256HexString(workflowPath)[:16]
}

// identifierStepRequests is each of requests that a step of steps sends after its pass's sample
// (identifierPassStepKey): the merged search, and a listing of a workflow one of the steps reads.
func identifierStepRequests(steps []identifierReconcileStep, requests []identifierStandInRequest) []identifierStandInRequest {
	keys := map[string]bool{"search": true}
	for _, step := range steps {
		if step.WorkflowPath != "" {
			keys[identifierRunsStepKey(step.WorkflowPath)] = true
		}
	}
	var out []identifierStandInRequest
	for _, request := range requests {
		if keys[request.Key] {
			out = append(out, request)
		}
	}
	return out
}

// identifierPassRequestLines is a line for each request a GitHub stand-in received from the launch
// of a pass's process, read at launch, until the next launch it marked, which attributes the
// request to that pass (identifierStandInLaunches), in the order received: its step key and the
// steps of the pass that send it, its receipt, and whether it is the earliest request a step sends
// after the sample, which bounds the sample above unless a failure line reached the harness first
// (identifierOnePassOf). A key is fixed text or a digest, so a line holds no identifier.
func identifierPassRequestLines(pass string, steps []identifierReconcileStep, launch identifierClockReading, requests []identifierStandInRequest) []string {
	sent := map[string][]string{}
	for _, step := range steps {
		key := "search"
		if step.WorkflowPath != "" {
			key = identifierRunsStepKey(step.WorkflowPath)
		}
		sent[key] = append(sent[key], step.Step)
	}
	ordered := slices.Clone(requests)
	slices.SortStableFunc(ordered, func(a, b identifierStandInRequest) int { return cmp.Compare(a.Receipt.Mono, b.Receipt.Mono) })
	earliest := slices.IndexFunc(ordered, func(request identifierStandInRequest) bool { return sent[request.Key] != nil })
	lines := make([]string, 0, len(ordered))
	for index, request := range ordered {
		key, use := "none", "no step of the pass sends it after the sample, so it bounds nothing"
		if request.Key != "" {
			key = strconv.Quote(request.Key)
		}
		switch {
		case index == earliest:
			use = "the earliest request a step of the pass sends after the sample (" + strings.Join(sent[request.Key], ", ") + ")"
		case sent[request.Key] != nil:
			use = "a later request a step of the pass sends (" + strings.Join(sent[request.Key], ", ") + ")"
		case request.Key != "":
			use = "a listing of a workflow no step of the pass reads, so it bounds nothing"
		}
		lines = append(lines, fmt.Sprintf("request %d of %d, attributed to %s: key=%s received %s, launch+%s: %s",
			index+1, len(ordered), pass, key, request.Receipt.Wall.Format(time.RFC3339Nano), request.Receipt.Mono-launch.Mono, use))
	}
	return lines
}

// identifierReconcileStep is one windowed step of a reconcile pass: the scope walkWindowed writes
// before the step's window, the delivery_reconcile_progress row stepSince reads (step and scope),
// the through the pass read from it, nil where it read none, and the workflow path a runs step asks
// GitHub for, empty for the merged-pull-request search. A runs backfill's step carries the rows it
// walks in place of a through.
type identifierReconcileStep struct {
	Scope         string
	Step          string
	ProgressScope string
	Through       *time.Time
	WorkflowPath  string
	Backfill      *identifierBackfillRows
}

// identifierBackfillRows is a runs backfill's delivery_reconcile_progress row (through and
// began_at) as the pass found it, nil where it found none, and as the pass left it, nil where it
// left none (delivery/reconcile_backfill.go backfillRuns).
type identifierBackfillRows struct {
	Before, After *identifierBackfillRow
}

type identifierBackfillRow struct{ Through, BeganAt time.Time }

// Delivery/reconcile_backfill.go's backfillWindow and backfillWindowsPerPass.
const (
	identifierBackfillWindow         = time.Hour
	identifierBackfillWindowsPerPass = 24
)

// identifierPassScopes is how one program names its pass's steps: the repository the merged
// search names (delivery/github_prs.go searchScopeLabel of the one installation's repositories),
// how a diagnostic names a workflow path (delivery/github_runs.go shownWorkflowPath), and whether
// the case observes the runs backfills, whose rows are then read before and after the pass. A
// case that observes them reads the pass's witness (identifierPassRecord.settle) once its process
// has exited and before another process on the database runs a pass.
type identifierPassScopes struct {
	SearchRepo string
	Shown      func(workflowPath string) string
	Backfills  bool
}

// identifierPassSteps is the windowed steps of a reconcile pass over the stored delivery settings
// (delivery/reconcile.go runOnce): the merged search, each workflow's runs listing and, where the
// case observes them, the runs backfills. A workflow's listing and its backfills write one scope
// (delivery/github_runs.go listWorkflowRuns), and reconcileWorkflow and backfillWindow wrap the walk's
// failure alike, as "list <kind> workflow runs: %w" (reconcile.go, reconcile_backfill.go), so a
// window printed behind that scope is any of those steps' (identifierPassSamples).
func identifierPassSteps(deployRepo, deployPath, prPath string, authors, excluded []string, scopes identifierPassScopes) []identifierReconcileStep {
	runs := func(step, path string, backfill bool) identifierReconcileStep {
		out := identifierReconcileStep{Scope: scopes.Shown(path) + " workflow runs for " + deployRepo, Step: step,
			ProgressScope: deployRepo + " " + path, WorkflowPath: path}
		if backfill {
			out.Backfill = &identifierBackfillRows{}
		}
		return out
	}
	// The stand-in's App has one installation, 1, covering the deploy repository alone, which the
	// merged search names by its repositories.
	steps := []identifierReconcileStep{{
		Scope: "search merged PRs for " + scopes.SearchRepo, Step: "merged_pull_requests/installation/1",
		ProgressScope: fmt.Sprintf("authors=%s excluded=%s deploy=%s", strings.Join(authors, ","), strings.Join(excluded, ","), deployRepo),
	}, runs("runs/deploy", deployPath, false)}
	if prPath != deployPath {
		steps = append(steps, runs("runs/pr_checks", prPath, false))
	}
	if scopes.Backfills {
		steps = append(steps, runs("backfill/runs/deploy", deployPath, true))
		if prPath != deployPath {
			steps = append(steps, runs("backfill/runs/pr_checks", prPath, true))
		}
		steps = append(steps, runs("backfill/created_at/deploy", deployPath, true))
	}
	return steps
}

// identifierReconcilePass is one reconcile pass's witness: the harness readings that bound the
// sample (*Reconcile).runOnce takes before its first GitHub call, the steps the pass read progress
// for, the github_rate_limits rows read before and after its process ran, and the process the
// alignment record aligns. Gap says why no witness exists.
type identifierReconcilePass struct {
	Lower, Upper             identifierClockReading
	LowerSource, UpperSource string
	Steps                    []identifierReconcileStep
	Limits                   map[string]identifierLimitRows
	DispatchPID              int
	Alignment                *identifierProcessAlignment
	Gap                      string
}

// identifierLimitRows is one scope's github_rate_limits.updated_at as the harness read it before
// the pass's process started and after it exited, nil where the scope had no row. Record and
// Strike (githubapp/ratelimit/ratelimit.go) write the column with the database's now(), so a value
// that changed between the reads was written while the process ran.
type identifierLimitRows struct {
	Before, After *time.Time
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

// identifierPassOutput is a line the process of a reconcile pass wrote to its output pipe, with the
// harness reading taken as the line reached the harness (logtest.Buffer.Observe).
type identifierPassOutput struct {
	Line    string
	Receipt identifierClockReading
}

// identifierPassFailureLine is a line (*Reconcile).runOnce logs only after a step it runs after its
// clock sample (delivery/reconcile.go:236 at W, :238 at B and H) has returned: record's
// "dispatch delivery: <step>" for a step that reads GitHub, logEarlyFailures' for the head refresh
// and the close, and the permission check's, each with the step's error. Nothing else logs these
// messages; the two recorded steps whose names other files use as well are left out.
var identifierPassFailureLine = regexp.MustCompile(`^time=\S+ level=ERROR msg="dispatch delivery: (` +
	`reconcile merged pull requests|reconcile partial pull requests|reconcile pull request heads|close pull requests|` +
	`reconcile deploy workflow runs|reconcile PR-checks workflow runs|read attribution inputs of stored pull requests|` +
	`attribute merged pull requests to deploys|GitHub App permission check)" error=`)

// identifierPassWarningLine is a line (*Reconcile).runOnce logs at ERROR or WARN with the messages
// only delivery/reconcile.go and delivery/reconcile_backfill.go give: the pass's own failures, and
// the warning of one pull request, run or backfill window a step went past.
var identifierPassWarningLine = regexp.MustCompile(`^time=\S+ level=(ERROR|WARN) msg="dispatch delivery: (` +
	`prune the applied deliveries|read settings for reconcile|deploy_repo setting|record reconcile success|record reconcile error|` +
	`record issue\.deployed events|merged-PR search result|reconcile pull request|re-read a pull request head|read attribution inputs|` +
	`stopped reading attribution inputs: rate limit|store back the attribution inputs of a gone pull request|` +
	`mark pull request unfetchable|resolve the issue of a backfilled pull request|store attribution inputs|partial pull request|` +
	`stopped completing partial pull requests?: rate limit|complete partial pull request(; it stays partial for the next pass)?|` +
	`reconcile run|mark run jobs unfetchable|backfill runs: [^"]*)" `)

// identifierPassLogged reports whether line is one a reconcile pass logs with a diagnostic: a
// step's failure (identifierPassFailureLine) or identifierPassWarningLine's.
func identifierPassLogged(line string) bool {
	return identifierPassFailureLine.MatchString(line) || identifierPassWarningLine.MatchString(line)
}

// identifierOnePassOf is the witness of a process's one reconcile pass from the stand-in's receipts
// of its requests (identifierReconcilePassesOf) and the lines the process wrote. Where the pass sent
// the stand-in no request, or one of its failure lines reached the harness before its first request,
// the harness's receipt of that line bounds the sample above instead. With one pass in the process,
// each such line is the pass's. The line's own time attribute is the process's clock and witnesses
// nothing.
func identifierOnePassOf(start identifierClockReading, requests []identifierStandInRequest, outputs []identifierPassOutput) identifierReconcilePass {
	pass := identifierReconcilePassesOf(start, [][]identifierStandInRequest{requests})[0]
	var first *identifierPassOutput
	for index := range outputs {
		if identifierPassFailureLine.MatchString(outputs[index].Line) && (first == nil || outputs[index].Receipt.Mono < first.Receipt.Mono) {
			first = &outputs[index]
		}
	}
	switch {
	case first == nil:
		if len(requests) == 0 {
			pass.Gap = "pass 1 sent the stand-in no request and logged no step failure the harness received, so nothing bounds its sample above"
		}
		return pass
	case len(requests) > 0 && (pass.Gap != "" || pass.Upper.Mono <= first.Receipt.Mono):
		return pass
	}
	step := identifierPassFailureLine.FindStringSubmatch(first.Line)[1]
	pass.Lower, pass.LowerSource = start, "the harness reading before the process started"
	pass.Upper, pass.UpperSource = first.Receipt, "the harness's receipt of the pass's "+strconv.Quote(step)+" failure line on the process's output pipe"
	pass.Gap = ""
	if err := identifierHarnessBracketError(pass.Lower, pass.Upper); err != nil {
		pass.Gap = fmt.Sprintf("pass 1's bounds: %v", err)
	}
	return pass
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

// identifierStepSince is stepSince's since for sample s (delivery/reconcile.go): the stored through
// less reconcileOverlap where that is after s less BackfillWindow, else s less BackfillWindow.
func identifierStepSince(step identifierReconcileStep, s time.Time) time.Time {
	floor := s.Add(-identifierReconcileBackfill)
	if step.Through != nil {
		if since := step.Through.Add(-identifierReconcileOverlap); since.After(floor) {
			return since
		}
	}
	return floor
}

// identifierWindowAt is the window walkWindowed (delivery/windowed.go) reaches by halves for sample
// s, from step's since to s: each halving takes mid = lo + (hi - lo) / 2 in Go's integer duration
// arithmetic, the first half [lo, mid] and the second [mid + 1s, hi]. made is false where a window
// along the way is under two seconds wide, which walkWindowed does not halve; the bounds still
// follow the arithmetic, so each is non-decreasing in s, as since and s are, and so is each
// window's width, so the samples that make every halving are those from one sample on.
func identifierWindowAt(step identifierReconcileStep, s time.Time, halves []bool) (lo, hi time.Time, made bool) {
	lo, hi, made = identifierStepSince(step, s), s, true
	for _, second := range halves {
		if hi.Sub(lo) < 2*time.Second {
			made = false
		}
		mid := lo.Add(hi.Sub(lo) / 2)
		if second {
			lo = mid.Add(time.Second)
		} else {
			hi = mid
		}
	}
	return lo, hi, made
}

// identifierFirstSample is the earliest sample in within for which holds is true, where holds turns
// true once as the sample grows and stays true; within.To plus 1ns where it never holds.
func identifierFirstSample(within identifierSampleInterval, holds func(time.Time) bool) time.Time {
	if !holds(within.To) {
		return within.To.Add(time.Nanosecond)
	}
	if holds(within.From) {
		return within.From
	}
	low, high := within.From, within.To
	for high.Sub(low) > time.Nanosecond {
		mid := low.Add(high.Sub(low) / 2)
		if holds(mid) {
			high = mid
		} else {
			low = mid
		}
	}
	return high
}

// identifierFragmentSamples is every sample s in within for which step's window, halved as f.Halves
// says (identifierWindowAt), prints f's bounds, each truncated to whole UTC seconds
// (formatWindowBound). Each bound is non-decreasing in s, so each printed bound's preimage is one
// interval, found exactly by search.
func identifierFragmentSamples(f identifierWindowFragment, step identifierReconcileStep, within identifierSampleInterval) (identifierSampleSet, error) {
	a, err := identifierWindowBound(f.From)
	if err != nil {
		return nil, err
	}
	b, err := identifierWindowBound(f.To)
	if err != nil {
		return nil, err
	}
	made := identifierFirstSample(within, func(s time.Time) bool {
		_, _, made := identifierWindowAt(step, s, f.Halves)
		return made
	})
	printed := func(at time.Time, upper bool) identifierSampleInterval {
		reaches := func(at time.Time) func(time.Time) bool {
			return func(s time.Time) bool {
				lo, hi, _ := identifierWindowAt(step, s, f.Halves)
				if upper {
					return !hi.Before(at)
				}
				return !lo.Before(at)
			}
		}
		return identifierSampleInterval{identifierFirstSample(within, reaches(at)), identifierFirstSample(within, reaches(at.Add(time.Second))).Add(-time.Nanosecond)}
	}
	return identifierSampleSet{within}.
		intersect(identifierSampleSet{{made, within.To}}).
		intersect(identifierSampleSet{printed(a, false)}).
		intersect(identifierSampleSet{printed(b, true)}), nil
}

func identifierWindowBound(printed string) (time.Time, error) {
	at, err := time.Parse(time.RFC3339, printed)
	if err != nil || at.UTC().Format(time.RFC3339) != printed {
		return time.Time{}, fmt.Errorf("window bound %q is not formatWindowBound's UTC RFC3339 seconds", printed)
	}
	return at, nil
}

// identifierFragmentHalvings is every halving of step's window that walkWindowed makes for some
// sample in within and whose window could print f's bounds. Over the samples that make a window,
// its bounds run between their values at the first such sample and at within.To, and each later
// halving's window lies inside it.
func identifierFragmentHalvings(f identifierWindowFragment, step identifierReconcileStep, within identifierSampleInterval) ([][]bool, error) {
	a, err := identifierWindowBound(f.From)
	if err != nil {
		return nil, err
	}
	b, err := identifierWindowBound(f.To)
	if err != nil {
		return nil, err
	}
	var out [][]bool
	var walk func(halves []bool)
	walk = func(halves []bool) {
		first := identifierFirstSample(within, func(s time.Time) bool {
			_, _, made := identifierWindowAt(step, s, halves)
			return made
		})
		if first.After(within.To) {
			return
		}
		loFirst, hiFirst, _ := identifierWindowAt(step, first, halves)
		loLast, hiLast, _ := identifierWindowAt(step, within.To, halves)
		if loFirst.After(a.Add(time.Second-time.Nanosecond)) || hiLast.Before(b) {
			return
		}
		if len(halves) > 0 && !loLast.Before(a) && !hiFirst.After(b.Add(time.Second-time.Nanosecond)) {
			out = append(out, halves)
		}
		if hiLast.Sub(loLast) < 2*time.Second {
			return
		}
		walk(append(slices.Clone(halves), false))
		walk(append(slices.Clone(halves), true))
	}
	walk(nil)
	return out, nil
}

// identifierRegularSamples is identifierFragmentSamples over every halving that could print f's
// window, where f names none.
func identifierRegularSamples(f identifierWindowFragment, step identifierReconcileStep, within identifierSampleInterval) (identifierSampleSet, error) {
	feasible, err := identifierFragmentSamples(f, step, within)
	if err != nil || f.Halves != nil {
		return feasible, err
	}
	halvings, err := identifierFragmentHalvings(f, step, within)
	if err != nil {
		return nil, err
	}
	for _, halves := range halvings {
		halved := f
		halved.Halves = halves
		samples, err := identifierFragmentSamples(halved, step, within)
		if err != nil {
			return nil, err
		}
		feasible = append(feasible, samples...)
	}
	return feasible, nil
}

// identifierBackfillWindows is every window a runs backfill step's pass asked for, oldest first,
// the one it stopped at, nil where it stopped at none, and every sample in within that leaves the
// row the pass left (delivery/reconcile_backfill.go backfillRuns). A pass that found a row walks
// on from its through and keeps its began_at; one that found none starts the row with began_at its
// sample, which the database keeps to the microsecond, and through that sample less
// BackfillWindow to the second. Each window runs an hour from the through it starts at, cut at
// began_at, and the pass walks at most backfillWindowsPerPass of them, moving through to each
// one's end, so it stopped at the window its through starts unless it walked them all or reached
// began_at.
func identifierBackfillWindows(step identifierReconcileStep, within identifierSampleInterval) ([]identifierSampleInterval, *identifierSampleInterval, identifierSampleSet, error) {
	rows := step.Backfill
	if rows == nil || rows.After == nil {
		return nil, nil, nil, fmt.Errorf("its pass left no %s row", step.Step)
	}
	after := *rows.After
	samples := identifierSampleSet{within}
	from := after.BeganAt.Add(-identifierReconcileBackfill).Truncate(time.Second)
	if rows.Before != nil {
		if !after.BeganAt.Equal(rows.Before.BeganAt) {
			return nil, nil, nil, fmt.Errorf("its pass moved %s's began_at", step.Step)
		}
		from = rows.Before.Through
	} else {
		samples = samples.intersect(identifierSampleSet{{after.BeganAt, after.BeganAt.Add(time.Microsecond - time.Nanosecond)}})
		if len(samples) == 0 {
			return nil, nil, nil, fmt.Errorf("its pass started %s with a began_at no sample of it gives", step.Step)
		}
	}
	finished := after.Through.Equal(after.BeganAt)
	walked := after.Through.Sub(from)
	if walked < 0 || walked > identifierBackfillWindowsPerPass*identifierBackfillWindow || !finished && walked%identifierBackfillWindow != 0 {
		return nil, nil, nil, fmt.Errorf("its pass left %s at through %s, which no walk of whole windows from %s reaches",
			step.Step, after.Through.UTC().Format(time.RFC3339Nano), from.UTC().Format(time.RFC3339Nano))
	}
	var windows []identifierSampleInterval
	for since := from; since.Before(after.BeganAt) && !since.After(after.Through) && len(windows) < identifierBackfillWindowsPerPass; since = since.Add(identifierBackfillWindow) {
		until := since.Add(identifierBackfillWindow)
		if after.BeganAt.Before(until) {
			until = after.BeganAt
		}
		windows = append(windows, identifierSampleInterval{since, until})
	}
	var stopped *identifierSampleInterval
	if !finished && len(windows) > 0 && windows[len(windows)-1].From.Equal(after.Through) {
		stopped = &windows[len(windows)-1]
	}
	return windows, stopped, samples, nil
}

// identifierStepSamples is every sample in within for which step asks for f's window: for a
// regular step, the window from stepSince's since to the sample, halved however a window of f's
// bounds could be; for a runs backfill, the window it stopped at, or, where walked, any window it
// asked for, which walkWindowed reads as [since, until - 1s] (backfillWindow), whole or halved
// (identifierBackfillPrints).
func identifierStepSamples(f identifierWindowFragment, step identifierReconcileStep, within identifierSampleInterval, walked bool) (identifierSampleSet, error) {
	if step.Backfill == nil {
		return identifierRegularSamples(f, step, within)
	}
	windows, stopped, samples, err := identifierBackfillWindows(step, within)
	if err != nil || len(f.Halves) > 0 {
		return nil, nil
	}
	if !walked {
		windows = nil
		if stopped != nil {
			windows = []identifierSampleInterval{*stopped}
		}
	}
	for _, window := range windows {
		if identifierBackfillPrints(window, f, walked) {
			return samples, nil
		}
	}
	return nil, nil
}

// identifierBackfillPrints reports whether walkWindowed, reading a backfill window as [since,
// until - 1s], asks for f's printed bounds: the window whole or, where halved is true, a window it
// halves down to once the window's total passes githubResultCap (delivery/windowed.go
// walkWindowed, :71 and :75 at W 6cece6d2, :81 and :85 at B 222d669e and H): mid = lo +
// (hi - lo) / 2 in Go's integer duration arithmetic, the first half [lo, mid] and the second
// [mid + 1s, hi], and a window under two seconds wide halved no further.
func identifierBackfillPrints(window identifierSampleInterval, f identifierWindowFragment, halved bool) bool {
	printed := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	var walk func(lo, hi time.Time) bool
	walk = func(lo, hi time.Time) bool {
		switch {
		case printed(lo) == f.From && printed(hi) == f.To:
			return true
		case !halved || hi.Sub(lo) < 2*time.Second || printed(lo) > f.From || printed(hi) < f.To:
			return false
		}
		mid := lo.Add(hi.Sub(lo) / 2)
		return walk(lo, mid) || walk(mid.Add(time.Second), hi)
	}
	return walk(window.From, window.To.Add(-time.Second))
}

// identifierPassWithin is the interval pass's witness bounds its sample to, once that witness
// holds; what names the value that asks for it.
func identifierPassWithin(pass *identifierReconcilePass, what string) (identifierSampleInterval, error) {
	if pass == nil {
		return identifierSampleInterval{}, fmt.Errorf("its %s has no pass witness", what)
	}
	if pass.Gap != "" {
		return identifierSampleInterval{}, fmt.Errorf("its pass has no witness: %s", pass.Gap)
	}
	witness := &identifierClockWitness{Clock: identifierClockProcess, DispatchPID: pass.DispatchPID, Before: pass.Lower, After: pass.Upper, Alignment: pass.Alignment}
	if err := witness.check(identifierClockProcess); err != nil {
		return identifierSampleInterval{}, fmt.Errorf("its pass witness: %w", err)
	}
	return identifierSampleInterval{pass.Lower.Wall, pass.Upper.Wall}, nil
}

// identifierPassPrints is the windows one text prints: its walkWindowed window fragments and the
// created windows of the runs requests it names.
type identifierPassPrints struct {
	Fragments []identifierWindowFragment
	Created   []identifierTargetCreated
}

// identifierPassSamples is every sample of pass that explains each window text prints: a window
// fragment by every step that writes the longest scope ending the text before it (a workflow's
// listing and its backfills write one, identifierPassSteps), and a created window by the steps that
// read its workflow. One sample must give every bound.
func identifierPassSamples(text string, pass *identifierReconcilePass) (identifierPassPrints, identifierSampleSet, error) {
	fragments := identifierWindowFragments(text)
	created, err := identifierTargetWindows(text)
	if err != nil {
		return identifierPassPrints{}, nil, err
	}
	if len(fragments) == 0 && len(created) == 0 {
		return identifierPassPrints{}, nil, nil
	}
	within, err := identifierPassWithin(pass, "window fragment")
	if err != nil {
		return identifierPassPrints{}, nil, err
	}
	feasible, err := identifierCreatedSamples(created, pass, within)
	if err != nil {
		return identifierPassPrints{}, nil, err
	}
	for _, fragment := range fragments {
		steps := identifierFragmentSteps(fragment, pass.Steps)
		if len(steps) == 0 {
			return identifierPassPrints{}, nil, fmt.Errorf("window [%s, %s] names no windowed step of its pass", fragment.From, fragment.To)
		}
		var samples identifierSampleSet
		for _, step := range steps {
			stepSamples, err := identifierStepSamples(fragment, step, within, false)
			if err != nil {
				return identifierPassPrints{}, nil, err
			}
			samples = append(samples, stepSamples...)
		}
		feasible = feasible.intersect(samples)
	}
	if len(feasible) == 0 {
		var printed []string
		for _, fragment := range fragments {
			printed = append(printed, "["+fragment.From+", "+fragment.To+"]")
		}
		for _, window := range created {
			printed = append(printed, "created "+window.Window.From+".."+window.Window.To)
		}
		return identifierPassPrints{}, nil, fmt.Errorf("no single sample of its pass in [%s, %s] gives every printed bound %s",
			pass.Lower.Wall.Format(time.RFC3339Nano), pass.Upper.Wall.Format(time.RFC3339Nano), strings.Join(printed, " "))
	}
	return identifierPassPrints{fragments, created}, feasible, nil
}

// identifierFragmentSteps is every step of steps that writes the longest scope ending the text
// before fragment: a workflow's listing and its backfills write one (identifierPassSteps).
func identifierFragmentSteps(fragment identifierWindowFragment, steps []identifierReconcileStep) []identifierReconcileStep {
	var out []identifierReconcileStep
	for _, candidate := range steps {
		switch {
		case !strings.HasSuffix(fragment.Before, candidate.Scope):
		case len(out) == 0 || len(candidate.Scope) > len(out[0].Scope):
			out = []identifierReconcileStep{candidate}
		case len(candidate.Scope) == len(out[0].Scope):
			out = append(out, candidate)
		}
	}
	return out
}

// identifierFragmentWalk is how one step of a pass reaches a window fragment a text prints: for a
// regular step, the halvings walkWindowed made from the step's top-level window, true for a second
// half, and each window the walk asked for from that one down; for a runs backfill, the window it
// stopped at as walkWindowed reads it. The windows are those of the earliest sample that explains
// the text, and Samples is every such sample.
type identifierFragmentWalk struct {
	Fragment identifierWindowFragment
	Step     string
	Backfill bool
	Halves   []bool
	Windows  []identifierSampleInterval
	Samples  identifierSampleSet
}

// identifierFragmentWalks is every walk of a step of pass that reaches a window fragment text
// prints for a sample that explains every window the text prints (identifierPassSamples): a
// regular step's window from stepSince's since to the sample, whole or halved as walkWindowed halves
// it (identifierFragmentHalvings), and the window a runs backfill stopped at, which walkWindowed
// reads as [since, until - 1s] (backfillWindow). A fragment no walk reaches is an error.
func identifierFragmentWalks(text string, pass *identifierReconcilePass) ([]identifierFragmentWalk, error) {
	prints, feasible, err := identifierPassSamples(text, pass)
	if err != nil {
		return nil, err
	}
	within := identifierSampleInterval{pass.Lower.Wall, pass.Upper.Wall}
	var walks []identifierFragmentWalk
	for _, fragment := range prints.Fragments {
		reached := len(walks)
		for _, step := range identifierFragmentSteps(fragment, pass.Steps) {
			if step.Backfill != nil {
				samples, err := identifierStepSamples(fragment, step, within, false)
				if err != nil {
					return nil, err
				}
				_, stopped, _, _ := identifierBackfillWindows(step, within)
				if samples = samples.intersect(feasible); len(samples) > 0 && stopped != nil {
					walks = append(walks, identifierFragmentWalk{Fragment: fragment, Step: step.Step, Backfill: true,
						Windows: []identifierSampleInterval{{stopped.From, stopped.To.Add(-time.Second)}}, Samples: samples})
				}
				continue
			}
			halvings, err := identifierFragmentHalvings(fragment, step, within)
			if err != nil {
				return nil, err
			}
			for _, halves := range append([][]bool{nil}, halvings...) {
				walked := fragment
				walked.Halves = halves
				samples, err := identifierFragmentSamples(walked, step, within)
				if err != nil {
					return nil, err
				}
				if samples = samples.intersect(feasible); len(samples) == 0 {
					continue
				}
				earliest := samples[0].From
				for _, interval := range samples[1:] {
					if interval.From.Before(earliest) {
						earliest = interval.From
					}
				}
				walk := identifierFragmentWalk{Fragment: fragment, Step: step.Step, Halves: halves, Samples: samples}
				for depth := range len(halves) + 1 {
					lo, hi, _ := identifierWindowAt(step, earliest, halves[:depth])
					walk.Windows = append(walk.Windows, identifierSampleInterval{lo, hi})
				}
				walks = append(walks, walk)
			}
		}
		if len(walks) == reached {
			return nil, fmt.Errorf("window [%s, %s] is reached by no walk of a step of its pass", fragment.From, fragment.To)
		}
	}
	return walks, nil
}

// identifierRunsTargetPattern is a workflow runs listing's request target, alone or inside a
// diagnostic's URL, as W's fetchWorkflowRunsPage (delivery/github_runs.go) and B's and H's githubapp
// Client.ListWorkflowRuns (githubapp/pages.go) write it: the workflow path PathEscape wrote and the
// raw created value, which QueryEscape leaves with no colon.
var identifierRunsTargetPattern = regexp.MustCompile(`/repos/[^/\s?"]+/[^/\s?"]+/actions/workflows/([^/\s?"]+)/runs\?(?:[^\s&"]+&)*created=([^&\s:"]+)`)

// identifierTargetCreated is one created qualifier of a workflow runs request target: the
// workflow path the target asks for, its window, and where its raw value starts and ends.
type identifierTargetCreated struct {
	WorkflowPath string
	Window       identifierWindowFragment
	At, End      int
}

func identifierTargetWindows(text string) ([]identifierTargetCreated, error) {
	var out []identifierTargetCreated
	for _, match := range identifierRunsTargetPattern.FindAllStringSubmatchIndex(text, -1) {
		workflowPath, err := url.PathUnescape(text[match[2]:match[3]])
		if err != nil {
			return nil, fmt.Errorf("a runs request's workflow path does not unescape: %w", err)
		}
		value, err := url.QueryUnescape(text[match[4]:match[5]])
		if err != nil {
			return nil, fmt.Errorf("a created window does not unescape: %w", err)
		}
		from, to, cut := strings.Cut(value, "..")
		if !cut {
			return nil, fmt.Errorf("created window %q is not from..to", value)
		}
		out = append(out, identifierTargetCreated{WorkflowPath: workflowPath, Window: identifierWindowFragment{From: from, To: to}, At: match[4], End: match[5]})
	}
	return out, nil
}

// identifierPrintsPassValue reports whether text prints a value its pass derives or stores: a
// reconcile window, a created window or a held limit's recorded time.
func identifierPrintsPassValue(text string) bool {
	return len(identifierWindowFragments(text)) > 0 || identifierRunsTargetPattern.MatchString(text) || identifierHeldLimitPattern.MatchString(text)
}

// identifierFragmentPaths adds to found the path of every string under value that prints a
// reconcile window or names a runs request's created window.
func identifierFragmentPaths(path string, value any, found map[string]bool) {
	switch node := value.(type) {
	case string:
		if identifierPrintsPassValue(node) {
			found[path] = true
		}
	case map[string]any:
		for key, member := range node {
			identifierFragmentPaths(path+"."+key, member, found)
		}
	case []any:
		for index, member := range node {
			identifierFragmentPaths(fmt.Sprintf("%s[%d]", path, index), member, found)
		}
	}
}

// identifierHeldLimitPattern is the text of a request the client held behind a rate limit
// (githubapp/deliveries.go:186): the limit's scope and its github_rate_limits.updated_at as the
// client read it (ratelimit.Store.Wait), formatted RFC3339Nano in UTC.
var identifierHeldLimitPattern = regexp.MustCompile(`GitHub rate limit on (\S+) recorded at (\S+) is in force; the request was not sent`)

// identifierHeldLimit is one held request in a text: its limit's scope, and its recorded time and
// where that starts and ends.
type identifierHeldLimit struct {
	Scope, Recorded string
	At, End         int
}

func identifierHeldLimits(text string) []identifierHeldLimit {
	var out []identifierHeldLimit
	for _, match := range identifierHeldLimitPattern.FindAllStringSubmatchIndex(text, -1) {
		out = append(out, identifierHeldLimit{Scope: text[match[2]:match[3]], Recorded: text[match[4]:match[5]], At: match[4], End: match[5]})
	}
	return out
}

// identifierHeldLimitsError checks that each held limit names the row its pass wrote: the scope's
// github_rate_limits.updated_at as the harness read it after the process exited, which a write
// while the process ran set (identifierLimitRows).
func identifierHeldLimitsError(limits []identifierHeldLimit, pass *identifierReconcilePass) error {
	if len(limits) > 0 && pass == nil {
		return fmt.Errorf("its held limit has no pass")
	}
	for _, limit := range limits {
		rows, ok := pass.Limits[limit.Scope]
		switch {
		case !ok || rows.After == nil:
			return fmt.Errorf("its held limit on %s names no github_rate_limits row its pass left", limit.Scope)
		case rows.Before != nil && rows.Before.Equal(*rows.After):
			return fmt.Errorf("its held limit on %s names a github_rate_limits row no write while its pass ran set", limit.Scope)
		case limit.Recorded != rows.After.UTC().Format(time.RFC3339Nano):
			return fmt.Errorf("its held limit on %s recorded at %s is not the updated_at %s its pass wrote", limit.Scope, limit.Recorded,
				rows.After.UTC().Format(time.RFC3339Nano))
		}
	}
	return nil
}

// identifierCreatedSamples is every sample in within for which, for each created window, a step
// of pass that reads its workflow asks for it: one sample for them all.
func identifierCreatedSamples(windows []identifierTargetCreated, pass *identifierReconcilePass, within identifierSampleInterval) (identifierSampleSet, error) {
	feasible := identifierSampleSet{within}
	for _, created := range windows {
		var samples identifierSampleSet
		read := false
		for _, step := range pass.Steps {
			if step.WorkflowPath == "" || step.WorkflowPath != created.WorkflowPath {
				continue
			}
			read = true
			stepSamples, err := identifierStepSamples(created.Window, step, within, true)
			if err != nil {
				return nil, err
			}
			samples = append(samples, stepSamples...)
		}
		if !read {
			return nil, fmt.Errorf("created window %s..%s asks for a workflow no windowed step of its pass reads", created.Window.From, created.Window.To)
		}
		feasible = feasible.intersect(samples)
	}
	return feasible, nil
}

// identifierBackfillBoundBinding binds a runs backfill warning's window_start, or its window_end
// where until, on each side to the window step's pass stopped at, from the row it left
// (identifierBackfillWindows): backfillRuns logs both bounds of that window as formatWindowBound
// writes them.
func identifierBackfillBoundBinding(lp, rp *identifierReconcilePass, step string, until bool) identifierTimestampBinding {
	explain := func(value any, pass *identifierReconcilePass) (string, error) {
		text, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("holds no text")
		}
		within, err := identifierPassWithin(pass, "backfill window")
		if err != nil {
			return "", err
		}
		for _, candidate := range pass.Steps {
			if candidate.Step != step || candidate.Backfill == nil {
				continue
			}
			_, stopped, samples, err := identifierBackfillWindows(candidate, within)
			if err != nil {
				return "", err
			}
			if stopped == nil {
				return "", fmt.Errorf("its pass stopped %s at no window", step)
			}
			bound := stopped.From
			if until {
				bound = stopped.To
			}
			if text != bound.UTC().Format(time.RFC3339) {
				return "", fmt.Errorf("is not the bound of the window its pass stopped %s at", step)
			}
			return pass.summary(samples), nil
		}
		return "", fmt.Errorf("its pass walks no %s", step)
	}
	return identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		lsum, err := explain(left, lp)
		if err != nil {
			res.differ(path+" left "+err.Error(), identifierGeneratedFact("backfill-window", path, err.Error(), left, right))
			return
		}
		rsum, err := explain(right, rp)
		if err != nil {
			res.differ(path+" right "+err.Error(), identifierGeneratedFact("backfill-window", path, err.Error(), left, right))
			return
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "backfill-window",
			Source: "delivery/reconcile_backfill.go backfillRuns's window from the delivery_reconcile_progress row its pass left; left " + lsum + "; right " + rsum})
	}}
}

// summary is the pass's witness as a binding audit keeps it, with the samples that explain the
// bound value where one was bound.
func (p *identifierReconcilePass) summary(feasible identifierSampleSet) string {
	row := func(row *identifierBackfillRow) string {
		if row == nil {
			return "none"
		}
		return row.Through.UTC().Format(time.RFC3339Nano) + "/" + row.BeganAt.UTC().Format(time.RFC3339Nano)
	}
	var steps []string
	for _, step := range p.Steps {
		if rows := step.Backfill; rows != nil {
			from := "its row's through"
			if rows.Before == nil {
				from = "sample-28d to the second"
			}
			steps = append(steps, step.Step+" before="+row(rows.Before)+" after="+row(rows.After)+" from="+from)
			continue
		}
		through, since := "none", "sample-28d"
		if step.Through != nil {
			through, since = step.Through.UTC().Format(time.RFC3339Nano), "max(through-1h, sample-28d)"
		}
		steps = append(steps, step.Step+" through="+through+" since="+since)
	}
	text := fmt.Sprintf("pass pid=%d L=%s (%s) U=%s (%s) width=%s steps=[%s]", p.DispatchPID,
		p.Lower.Wall.Format(time.RFC3339Nano), p.LowerSource, p.Upper.Wall.Format(time.RFC3339Nano), p.UpperSource,
		p.Upper.Wall.Sub(p.Lower.Wall), strings.Join(steps, ", "))
	if len(p.Limits) > 0 {
		stamp := func(at *time.Time) string {
			if at == nil {
				return "none"
			}
			return at.UTC().Format(time.RFC3339Nano)
		}
		var limits []string
		for _, scope := range slices.Sorted(maps.Keys(p.Limits)) {
			limits = append(limits, scope+" before="+stamp(p.Limits[scope].Before)+" after="+stamp(p.Limits[scope].After))
		}
		text += " limits=[" + strings.Join(limits, ", ") + "]"
	}
	if feasible != nil {
		text += " explaining samples=" + feasible.String()
	}
	return text
}

// sinceSource names the product code each window p's steps walk starts from, at the build p's
// process ran (the since and from summary gives each step): a regular step's since
// (identifierStepSince), the 28-day floor wherever the step read no stored progress, and a runs
// backfill's first row (identifierBackfillWindows), each from the sample (*Reconcile).runOnce
// takes.
func (p *identifierReconcilePass) sinceSource() string {
	text := "since from delivery/reconcile.go (*Reconcile).stepSince: floor := now.Add(-BackfillWindow) with BackfillWindow = 28 * 24 * time.Hour, " +
		"the since of a step with no delivery_reconcile_progress row, else through.Add(-reconcileOverlap) where that is after floor; " +
		"a backfill's first row from delivery/reconcile_backfill.go backfillRuns: StartBackfillProgress at now.Add(-BackfillWindow).Truncate(time.Second); " +
		"now is the pass sample, delivery/reconcile.go (*Reconcile).runOnce's now := r.clock.Now()"
	if p.Alignment != nil && p.Alignment.BuildCommit != "" {
		text += "; build " + p.Alignment.BuildCommit
	}
	return text
}

// identifierFragmentBound binds the same diagnostic or request target of two programs, each
// written by its own pass: every window fragment and created window of each must be explained by
// one sample of that side's pass, every held limit must name the github_rate_limits row that side's
// pass wrote (identifierHeldLimitsError), and left is answered with each printed bound, created
// window and recorded time replaced by right's, so that every other byte compares exactly. A side
// that names runs requests the other does not keeps its own created windows, for the R4 rule to
// judge.
func identifierFragmentBound(left, right string, lp, rp *identifierReconcilePass) (string, string, error) {
	lprints, lset, err := identifierPassSamples(left, lp)
	if err != nil {
		return "", "", fmt.Errorf("left %w", err)
	}
	rprints, rset, err := identifierPassSamples(right, rp)
	if err != nil {
		return "", "", fmt.Errorf("right %w", err)
	}
	lf, rf := lprints.Fragments, rprints.Fragments
	if len(lf) != len(rf) {
		return "", "", fmt.Errorf("the two sides print %d and %d window fragments", len(lf), len(rf))
	}
	lh, rh := identifierHeldLimits(left), identifierHeldLimits(right)
	if len(lh) != len(rh) {
		return "", "", fmt.Errorf("the two sides print %d and %d held limits", len(lh), len(rh))
	}
	if err := identifierHeldLimitsError(lh, lp); err != nil {
		return "", "", fmt.Errorf("left %w", err)
	}
	if err := identifierHeldLimitsError(rh, rp); err != nil {
		return "", "", fmt.Errorf("right %w", err)
	}
	windowed := len(lf) > 0 || len(lprints.Created) > 0 || len(rprints.Created) > 0
	if !windowed && len(lh) == 0 {
		return left, "", nil
	}
	var sources []string
	if windowed {
		sources = append(sources, "delivery/windowed.go walkWindowed's window from delivery/reconcile.go stepSince over the pass sample, and the created "+
			"windows each side's runs listing asked for (delivery/github_runs.go fetchWorkflowRunsPage at W, githubapp/pages.go Client.ListWorkflowRuns at B and H)")
	}
	if len(lh) > 0 {
		sources = append(sources, "the github_rate_limits.updated_at each held request's limit was written with while its pass ran")
	}
	return identifierWindowsReplaced(left, right, lf, rf, lprints.Created, rprints.Created, lh, rh),
		strings.Join(sources, "; ") + "; left " + lp.summary(lset) + "; right " + rp.summary(rset), nil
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

// identifierUniquePermissions is permissions with each location permitted once, by its first
// permission.
func identifierUniquePermissions(permissions []r4PermittedTransform) []r4PermittedTransform {
	seen := map[string]bool{}
	var out []r4PermittedTransform
	for _, permission := range permissions {
		if path := permission.Location.canonicalPath(); !seen[path] {
			seen[path] = true
			out = append(out, permission)
		}
	}
	return out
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

// identifierBackfillBoundLogCheck is identifierBackfillBoundBinding for the window_start, or the
// window_end where until, of a runs backfill's warning line of step.
func identifierBackfillBoundLogCheck(lp, rp *identifierReconcilePass, step string, until bool) func(left, right string) error {
	binding := identifierBackfillBoundBinding(lp, rp, step, until)
	return func(left, right string) error {
		var res identifierComparisonResult
		binding.Derived("its bound", left, right, nil, &res)
		if len(res.Differences) > 0 {
			return fmt.Errorf("%s", strings.Join(res.Differences, "; "))
		}
		return nil
	}
}

// identifierFragmentBoundsReplaced is text with each window bound, created window and held limit's
// recorded time it prints replaced, in order, by the one from prints at the same place.
func identifierFragmentBoundsReplaced(text, from string) (string, error) {
	tf, ff := identifierWindowFragments(text), identifierWindowFragments(from)
	if len(tf) != len(ff) {
		return "", fmt.Errorf("the two texts print %d and %d window fragments", len(tf), len(ff))
	}
	th, fh := identifierHeldLimits(text), identifierHeldLimits(from)
	if len(th) != len(fh) {
		return "", fmt.Errorf("the two texts print %d and %d held limits", len(th), len(fh))
	}
	tc, err := identifierTargetWindows(text)
	if err != nil {
		return "", err
	}
	fc, err := identifierTargetWindows(from)
	if err != nil {
		return "", err
	}
	return identifierWindowsReplaced(text, from, tf, ff, tc, fc, th, fh), nil
}

// identifierWindowsReplaced is text, which prints the window fragments tf, created windows tc and
// held limits th, with each replaced by the one from prints at the same place (ff, fc, fh): every
// fragment and held limit's recorded time, and the created windows where the two print as many.
func identifierWindowsReplaced(text, from string, tf, ff []identifierWindowFragment, tc, fc []identifierTargetCreated, th, fh []identifierHeldLimit) string {
	type replacement struct {
		at, end int
		with    string
	}
	var replacements []replacement
	for index := range tf {
		replacements = append(replacements,
			replacement{tf[index].FromAt, tf[index].FromAt + len(tf[index].From), ff[index].From},
			replacement{tf[index].ToAt, tf[index].ToAt + len(tf[index].To), ff[index].To})
	}
	if len(tc) == len(fc) {
		for index, created := range tc {
			replacements = append(replacements, replacement{created.At, created.End, from[fc[index].At:fc[index].End]})
		}
	}
	for index, held := range th {
		replacements = append(replacements, replacement{held.At, held.End, fh[index].Recorded})
	}
	slices.SortFunc(replacements, func(a, b replacement) int { return b.at - a.at })
	for _, r := range replacements {
		text = text[:r.at] + r.with + text[r.end:]
	}
	return text
}

// r4PreparedLastErrorLimit is the most bytes of a reconcile failure message that P10 keeps in
// last_error before a cut's marker.
const r4PreparedLastErrorLimit = 4000

// r4PreparedStorable reports whether Postgres stores value in a text column: valid UTF-8 without NUL.
func r4PreparedStorable(value string) bool {
	return utf8.ValidString(value) && strings.IndexByte(value, 0) < 0
}

// r4PreparedStoredBounds is how P10 keeps raw, a reconcile failure message: repaired by
// text.StorableReplacement where its legacy cut, its first r4PreparedLastErrorLimit bytes, is not
// storable, and the bytes of raw, or of its repair, that the value holds before a cut's marker:
// all of them within the budget, otherwise the budget's worth, cut back to whole characters where
// repaired.
func r4PreparedStoredBounds(raw string) (repaired bool, kept int) {
	if r4PreparedStorable(raw[:min(len(raw), r4PreparedLastErrorLimit)]) {
		return false, min(len(raw), r4PreparedLastErrorLimit)
	}
	value := text.StorableReplacement(raw)
	kept = min(len(value), r4PreparedLastErrorLimit)
	for kept < len(value) && kept > 0 && !utf8.RuneStart(value[kept]) {
		kept--
	}
	return true, kept
}

// r4PreparedStepFailure is one entry of a reconcile pass's raw failure message: a failed step and
// the error record logs on the step's ERROR line and joins into the message as "<step>: <error>"
// (delivery/reconcile.go runOnce).
type r4PreparedStepFailure struct{ Step, Error string }

// r4PreparedJoinFailures is the raw failure message of failures: their entries joined by "; ".
func r4PreparedJoinFailures(failures []r4PreparedStepFailure) string {
	entries := make([]string, len(failures))
	for index, failure := range failures {
		entries[index] = failure.Step + ": " + failure.Error
	}
	return strings.Join(entries, "; ")
}

// r4PreparedStoredEntryError checks that stored, the last_error of the pass whose raw failure
// message failures join, holds failures[index]'s entry with the error as the step's log line
// carries it, and names how P10 kept the entry. A whole entry's bytes are compared directly. Where
// P10 repairs the message, stored holds the entry's repair, since text.StorableReplacement repairs
// each entry alone between the ASCII joins. Where P10 cuts the message inside the entry, stored
// holds the entry's bytes up to the cut, with a CR the cut parts from its LF written as LF by the
// conversion after the cut. No other byte may differ: a lone CR the log line keeps where stored
// holds an LF fails.
func r4PreparedStoredEntryError(stored string, failures []r4PreparedStepFailure, index int) (string, error) {
	repaired, kept := r4PreparedStoredBounds(r4PreparedJoinFailures(failures))
	prefix := r4PreparedJoinFailures(failures[:index])
	if index > 0 {
		prefix += "; "
	}
	entry := failures[index].Step + ": " + failures[index].Error
	relation := "whole"
	if repaired {
		prefix = text.StorableReplacement(prefix)
		if repair := text.StorableReplacement(entry); repair != entry {
			entry, relation = repair, "repaired"
		}
	}
	at := len(prefix)
	if at >= kept {
		return "", fmt.Errorf("last_error keeps none of the entry, which starts at byte %d of the %d it keeps", at, kept)
	}
	end := min(at+len(entry), kept)
	want := entry[:end-at]
	if end < at+len(entry) {
		relation += fmt.Sprintf(", cut at byte %d", end)
		if strings.HasSuffix(want, "\r") && entry[len(want)] == '\n' {
			want = want[:len(want)-1] + "\n"
		}
	}
	if len(stored) < end {
		return "", fmt.Errorf("last_error ends at byte %d, before the end of the entry (%s) at byte %d", len(stored), relation, end)
	}
	if got := stored[at:end]; got != want {
		first := 0
		for got[first] == want[first] {
			first++
		}
		return "", fmt.Errorf("last_error's bytes [%d, %d) differ from the entry (%s) first at its byte %d: %q, want %q",
			at, end, relation, first, got[first:min(first+16, len(got))], want[first:min(first+16, len(want))])
	}
	return relation, nil
}

// r4PreparedContributionError is an error the delivery package's reconciliation logs that is, or
// wraps with fixed text, a named contribution's prepared view of a page GitHub answered. W words a
// page as its own page reads do; B and H word it as githubapp's listActionsPages does
// (githubapp/pages.go), "list <what> (page <n>): ", and name no attempts.
//   - A workflow's page, "list <kind> workflow runs: <scope> in [<a>, <b>]: " and then W's
//     "page <n> (after <k> attempts): " (delivery/github_runs.go fetchWorkflowRunsPage) or B's and
//     H's "list workflow runs (page <n>): ", which H's listViewedWorkflowRuns keeps before
//     reconciledView's text of the failure, as reconcileWorkflow and backfillWindow wrap it
//     (delivery/reconcile.go, delivery/reconcile_backfill.go).
//   - A run's jobs page, "list jobs: list jobs of <repo> run <id> (page <n>[, after <k> attempts]): "
//     from W's readRunPages, or B's and H's "list jobs: list jobs of <repo> run <id> (page <n>): "
//     from githubapp's ListWorkflowRunJobs, with ErrRunRefused's words before "list jobs of" where
//     GitHub refused the page with a 403 (delivery/github_runs.go readActionsItems), at H through
//     githubapp.PreparedError: as reconcileRun returns it (the reconcile run line), as
//     backfillWindow wraps it, and as reconcileWorkflow joins it as the pass's one run failure
//     (delivery/reconcile.go, delivery/reconcile_backfill.go).
//
// The repository token's view (delivery/github_runs.go listViewedWorkflowRuns at H) is
// githubapp.PreparedError too. Of the failures RepositoryToken returns, an installation lookup's
// (githubapp/client.go installationID) holds GitHub's answer, a *githubapp.StatusError, which
// PreparedError prepares, so the line of a workflow's page whose token that lookup failed carries
// a view too: "list <kind> workflow runs: <scope> in [<a>, <b>]: " and then B's and H's "mint
// installation token for workflow runs (page <n>): GET <base>/repos/<repo>/installation: ". A
// mint's (Client.token) is text that holds no answer, which PreparedError leaves as it is
// (githubapp/diagnostic_view.go PreparedError), so a line that carries one keeps B's bytes.
var r4PreparedContributionError = regexp.MustCompile(`^(` +
	`list (deploy|pr_checks) workflow runs: .* in \[[^\]]*\]: ` +
	`(page \d+ \(after \d+ attempts\)|list workflow runs \(page \d+\)|mint installation token for workflow runs \(page \d+\): GET \S+/repos/\S+/installation): |` +
	`(run \d+: )?list jobs: (GitHub refused the read of the workflow run: )?list jobs of \S+ run \d+ \(page \d+(, after \d+ attempts)?\): |` +
	`1 of \d+ (deploy|pr_checks) runs (failed|attempted before a rate limit stopped the rest): run \d+: ` +
	`list jobs: (GitHub refused the read of the workflow run: )?list jobs of \S+ run \d+ \(page \d+(, after \d+ attempts)?\): )`)

// r4PreparedContributionLine names entry where the delivery package's reconciliation logs it with a
// contribution's prepared view as its error (r4PreparedContributionError).
func r4PreparedContributionLine(entry r4LogEntry) (string, bool) {
	msg, _ := entry.Attrs["msg"].(string)
	step, _ := entry.Attrs["step"].(string)
	failure, _ := entry.Attrs["error"].(string)
	return msg + "|" + step, strings.HasPrefix(msg, "dispatch delivery: ") && r4PreparedContributionError.MatchString(failure)
}

// r4PreparedPermitContributionLines lets the error attribute of each line of stream that B and H
// both log as the same contribution line (r4PreparedContributionLine) differ only by the
// lone-CR-to-LF conversion of B's value, which the view gives GitHub's text on H: the window and
// held-limit bindings and every other check of the attribute read B's value converted.
func r4PreparedPermitContributionLines(cfg *r4ComparisonConfig, b, h *r4Observation, stream string) {
	for index := range min(len(b.Logs[stream]), len(h.Logs[stream])) {
		bLine, bView := r4PreparedContributionLine(b.Logs[stream][index])
		hLine, hView := r4PreparedContributionLine(h.Logs[stream][index])
		if !bView || !hView || bLine != hLine {
			continue
		}
		if cfg.LogLeftLineFeeds == nil {
			cfg.LogLeftLineFeeds = map[string]bool{}
		}
		cfg.LogLeftLineFeeds[r4LogLocation(stream, index, "error").canonicalPath()] = true
	}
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
	failureLine := `time=2026-12-14T06:00:01.623Z level=ERROR msg="dispatch delivery: reconcile merged pull requests" error="x"`
	// outputPass is the one pass of a process launched at started that sent the stand-in requests
	// and wrote line, which reached the harness at received.
	outputPass := func(started time.Time, requests []identifierStandInRequest, received time.Time, line string) *identifierReconcilePass {
		one := identifierOnePassOf(harness(started), requests, []identifierPassOutput{{Line: line, Receipt: harness(received)}})
		one.Steps, one.DispatchPID, one.Alignment = resumed, leftPID, alignment(leftPID)
		return &one
	}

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
			{"pass-bounded-by-the-receipt-of-its-failure-line", resumedText(leftSample), resumedText(rightSample),
				outputPass(leftSample.Add(-100*time.Millisecond), nil, leftSample.Add(2*time.Millisecond), failureLine), rightPass},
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
		{"failure-line-received-before-the-pass-sample", "no single sample", resumedText(second.Add(50 * time.Millisecond)),
			outputPass(second.Add(-100*time.Millisecond), nil, second.Add(-50*time.Millisecond), failureLine)},
		{"bound-after-the-first-failure-line", "no single sample", resumedText(second.Add(time.Second)),
			outputPass(second.Add(-100*time.Millisecond), []identifierStandInRequest{{"search", harness(second.Add(1100 * time.Millisecond))}}, second.Add(50*time.Millisecond), failureLine)},
		{"failure-line-received-before-the-launch", "its pass has no witness", resumedText(leftSample),
			outputPass(leftSample.Add(-100*time.Millisecond), nil, leftSample.Add(-200*time.Millisecond), failureLine)},
		{"output-not-attributable-to-the-pass", "its pass has no witness", resumedText(leftSample),
			outputPass(leftSample.Add(-100*time.Millisecond), nil, leftSample.Add(2*time.Millisecond), `time=2026-12-14T06:00:01.625Z level=INFO msg="dispatch duty: leased pass ran" lease=delivery-reconcile`)},
		{"step-warning-is-no-failure-line", "its pass has no witness", resumedText(leftSample),
			outputPass(leftSample.Add(-100*time.Millisecond), nil, leftSample.Add(2*time.Millisecond), `time=2026-12-14T06:00:01.625Z level=WARN msg="dispatch delivery: reconcile pull request" error="x"`)},
		{"another-logger-failure-line", "its pass has no witness", resumedText(leftSample),
			outputPass(leftSample.Add(-100*time.Millisecond), nil, leftSample.Add(2*time.Millisecond), `time=2026-12-14T06:00:01.625Z level=ERROR msg="dispatch delivery: acknowledge message" error="x"`)},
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
	// One pass writes last_error and the cause, so a cause with the stored text is copied at the
	// same places as the stored value: each place takes one R4 permission, which the window
	// binding then applies outside the windows.
	t.Run("copies-of-one-pass-two-values-bind-once", func(t *testing.T) {
		var permitted []r4PermittedTransform
		for _, rule := range []string{"P10-last-error", "P09-cause"} {
			for _, key := range []string{"copy=stored", "copy=cause"} {
				permitted = append(permitted, r4PermittedTransform{RuleID: rule, Location: r4TableLocation("copies", key, "value"), Kind: r4TransformLoneCRToLF})
			}
		}
		observe := func(role, value string) r4Observation {
			return r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
				Tables: map[string][]r4TableRow{"copies": {
					{Key: "copy=stored", Columns: map[string]any{"value": value}},
					{Key: "copy=cause", Columns: map[string]any{"value": value}},
				}}}
		}
		compare := func(permitted []r4PermittedTransform) identifierComparisonResult {
			return compareR4BToH(observe("B", resumedText(leftSample)), observe("H", strings.ReplaceAll(resumedText(rightSample), "\r", "\n")),
				r4ComparisonConfig{Permitted: permitted, TableTimestamps: map[string]identifierTimestampBinding{
					"table:copies[copy=stored].value": identifierFragmentBinding(leftPass, rightPass),
					"table:copies[copy=cause].value":  identifierFragmentBinding(leftPass, rightPass),
				}})
		}
		twice := compare(permitted)
		if twice.Equal || !strings.Contains(strings.Join(twice.Differences, "\n"), "duplicate permitted R4 location") {
			t.Fatalf("each place permitted twice compared %v: %v", twice.Equal, twice.Differences)
		}
		once := compare(identifierUniquePermissions(permitted))
		if !once.Equal || count(once, "reconcile-fragment") != 2 {
			t.Fatalf("each place permitted once did not bind both copies: %v", once.Differences)
		}
	})

	// The workflow runs requests and the runs backfill's warning, each bound to its own pass: the
	// regular step's window from the pass sample, and the backfill's from the row the pass left.
	const runsPath = ".github/workflows/deploy.yml"
	runsScope := runsPath + " workflow runs for acme/r4widgets"
	bound := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	startedRows := func(sample time.Time) *identifierBackfillRows {
		began := sample.Truncate(time.Microsecond)
		return &identifierBackfillRows{After: &identifierBackfillRow{Through: began.Add(-28 * 24 * time.Hour).Truncate(time.Second), BeganAt: began}}
	}
	runsPass := func(pid int, sample time.Time, rows *identifierBackfillRows) *identifierReconcilePass {
		steps := identifierPassSteps("acme/r4widgets", runsPath, runsPath, nil, nil,
			identifierPassScopes{SearchRepo: "acme/r4widgets", Shown: func(path string) string { return path }, Backfills: true})
		for index := range steps {
			if steps[index].Backfill != nil {
				steps[index].Backfill = rows
			}
		}
		return pass(pid, sample.Add(-100*time.Millisecond), firstPass(sample), steps)
	}
	target := func(since, until time.Time, page int) string {
		return "/repos/acme/r4widgets/actions/workflows/" + url.PathEscape(runsPath) + "/runs?created=" +
			url.QueryEscape(bound(since)+".."+bound(until)) + "&page=" + strconv.Itoa(page) + "&per_page=10"
	}
	// diagnostic is the failing page's step error as runOnce records it: reconcileWorkflow's wrap of
	// the walk's failure, which names its request's URL beside its window.
	diagnostic := func(sample, requested time.Time) string {
		return "reconcile deploy workflow runs: list deploy workflow runs: " + runsScope + " in [" + bound(sample.Add(-28*24*time.Hour)) + ", " + bound(sample) +
			"]: list workflow runs (page 1): GET http://github-stand-in" + target(requested.Add(-28*24*time.Hour), requested, 1) + ": status 404: x"
	}
	runsObservation := func(role string, sample time.Time, rows *identifierBackfillRows, change func(columns map[string]map[string]any)) r4Observation {
		since := rows.After.Through
		until := since.Add(time.Hour)
		if rows.After.BeganAt.Before(until) {
			until = rows.After.BeganAt
		}
		columns := map[string]map[string]any{
			"call=1":          {"target": target(sample.Add(-28*24*time.Hour), sample, 1)},
			"call=2":          {"target": target(since, until.Add(-time.Second), 1)},
			"copy=last_error": {"text": diagnostic(sample, sample)},
			"line=window": {
				"error":        "list deploy workflow runs: " + runsScope + " in [" + bound(since) + ", " + bound(until.Add(-time.Second)) + "]: page 1: status 404",
				"window_start": bound(since), "window_end": bound(until),
			},
		}
		if change != nil {
			change(columns)
		}
		return r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
			Tables: map[string][]r4TableRow{
				"github_wire":  {{Key: "call=1", Columns: columns["call=1"]}, {Key: "call=2", Columns: columns["call=2"]}},
				"diagnostics":  {{Key: "copy=last_error", Columns: columns["copy=last_error"]}},
				"backfill_log": {{Key: "line=window", Columns: columns["line=window"]}},
			}}
	}
	compareRuns := func(left, right r4Observation, lp, rp *identifierReconcilePass) identifierComparisonResult {
		return compareR4BToH(left, right, r4ComparisonConfig{TableTimestamps: map[string]identifierTimestampBinding{
			"table:github_wire[call=1].target":             identifierFragmentBinding(lp, rp),
			"table:github_wire[call=2].target":             identifierFragmentBinding(lp, rp),
			"table:diagnostics[copy=last_error].text":      identifierFragmentBinding(lp, rp),
			"table:backfill_log[line=window].error":        identifierFragmentBinding(lp, rp),
			"table:backfill_log[line=window].window_start": identifierBackfillBoundBinding(lp, rp, "backfill/runs/deploy", false),
			"table:backfill_log[line=window].window_end":   identifierBackfillBoundBinding(lp, rp, "backfill/runs/deploy", true),
		}})
	}
	leftRows, rightRows := startedRows(leftSample), startedRows(rightSample)
	rightRuns := runsPass(rightPID, rightSample, rightRows)
	rightObservation := runsObservation("H", rightSample, rightRows, nil)
	began := start.Add(-2 * 24 * time.Hour).Truncate(time.Microsecond)
	walkedFrom := began.Add(-28 * 24 * time.Hour).Truncate(time.Second).Add(5 * time.Hour)
	resumedRows := &identifierBackfillRows{
		Before: &identifierBackfillRow{Through: walkedFrom, BeganAt: began},
		After:  &identifierBackfillRow{Through: walkedFrom.Add(2 * time.Hour), BeganAt: began},
	}
	t.Run("requests-and-backfill-windows-of-each-pass-bind", func(t *testing.T) {
		for _, form := range []struct {
			name string
			rows *identifierBackfillRows
		}{
			{"backfill-started-by-its-pass", leftRows},
			{"backfill-resumed-from-its-row", resumedRows},
		} {
			t.Run(form.name, func(t *testing.T) {
				result := compareRuns(runsObservation("B", leftSample, form.rows, nil), rightObservation, runsPass(leftPID, leftSample, form.rows), rightRuns)
				if !result.Equal {
					t.Fatalf("witnessed request and backfill windows did not bind: %v", result.Differences)
				}
				for kind, want := range map[string]int{"backfill-window": 2, "reconcile-fragment": 4} {
					if got := count(result, kind); got != want {
						t.Fatalf("bound %d %s values, want %d", got, kind, want)
					}
				}
			})
		}
	})
	// The halvings walkWindowed makes of the window the pass stopped at, which a listing past
	// githubResultCap asks for: [since, mid] and [mid + 1s, until - 1s], and so on down.
	halfSince := leftRows.After.Through
	halfTo := halfSince.Add(time.Hour - time.Second)
	halfMid := halfSince.Add(halfTo.Sub(halfSince) / 2)
	t.Run("halvings-of-a-backfill-window-bind", func(t *testing.T) {
		quarterMid := halfSince.Add(halfMid.Sub(halfSince) / 2)
		for name, window := range map[string][2]time.Time{
			"first-half":               {halfSince, halfMid},
			"second-half":              {halfMid.Add(time.Second), halfTo},
			"second-half-of-the-first": {quarterMid.Add(time.Second), halfMid},
		} {
			t.Run(name, func(t *testing.T) {
				left := runsObservation("B", leftSample, leftRows, func(columns map[string]map[string]any) {
					columns["call=2"]["target"] = target(window[0], window[1], 1)
				})
				if result := compareRuns(left, rightObservation, runsPass(leftPID, leftSample, leftRows), rightRuns); !result.Equal {
					t.Fatalf("a halving walkWindowed makes of the backfill window did not bind: %v", result.Differences)
				}
			})
		}
	})
	for _, control := range []struct {
		name    string
		reasons []string
		rows    *identifierBackfillRows
		change  func(columns map[string]map[string]any)
	}{
		{"target-bound-off-by-one-second", []string{"no single sample of its pass"}, leftRows, func(columns map[string]map[string]any) {
			columns["call=1"]["target"] = target(leftSample.Add(-28*24*time.Hour), leftSample.Add(time.Second), 1)
		}},
		{"target-from-another-pass", []string{"no single sample of its pass"}, leftRows, func(columns map[string]map[string]any) {
			columns["call=1"]["target"] = target(leftSample.Add(-3*time.Second-28*24*time.Hour), leftSample.Add(-3*time.Second), 1)
		}},
		{"request-in-a-diagnostic-from-another-pass", []string{"no single sample of its pass"}, leftRows, func(columns map[string]map[string]any) {
			columns["copy=last_error"]["text"] = diagnostic(leftSample, leftSample.Add(-3*time.Second))
		}},
		{"listing-failure-beside-backfills-off-by-one-second", []string{"no single sample of its pass"}, leftRows, func(columns map[string]map[string]any) {
			columns["copy=last_error"]["text"] = diagnostic(leftSample.Add(time.Second), leftSample)
		}},
		{"target-differs-outside-its-window", []string{"differs outside its window fragments"}, leftRows, func(columns map[string]map[string]any) {
			columns["call=1"]["target"] = target(leftSample.Add(-28*24*time.Hour), leftSample, 2)
		}},
		{"backfill-bound-off-by-one-second", []string{"is not the bound of the window its pass stopped"}, leftRows, func(columns map[string]map[string]any) {
			columns["line=window"]["window_start"] = bound(leftRows.After.Through.Add(time.Second))
		}},
		{"backfill-row-started-outside-its-pass", []string{"no single sample", "began_at no sample of it gives"}, startedRows(leftSample.Add(2 * time.Millisecond)), nil},
		{"backfill-through-no-walk-reaches", []string{"no single sample", "no walk of whole windows"}, &identifierBackfillRows{After: &identifierBackfillRow{
			Through: leftRows.After.Through.Add(30 * time.Minute), BeganAt: leftRows.After.BeganAt}}, nil},
		{"backfill-halved-at-a-bare-midpoint", []string{"no single sample of its pass"}, leftRows, func(columns map[string]map[string]any) {
			columns["call=2"]["target"] = target(halfMid, halfTo, 1)
		}},
		{"backfill-halving-shifted-by-a-second", []string{"no single sample of its pass"}, leftRows, func(columns map[string]map[string]any) {
			columns["call=2"]["target"] = target(halfSince.Add(time.Second), halfMid.Add(time.Second), 1)
		}},
		{"a-halving-of-a-window-its-pass-did-not-ask-for", []string{"no single sample of its pass"}, leftRows, func(columns map[string]map[string]any) {
			columns["call=2"]["target"] = target(halfSince.Add(time.Hour), halfMid.Add(time.Hour), 1)
		}},
	} {
		t.Run(control.name, func(t *testing.T) {
			result := compareRuns(runsObservation("B", leftSample, control.rows, control.change), rightObservation, runsPass(leftPID, leftSample, control.rows), rightRuns)
			if result.Equal {
				t.Fatalf("an unexplained window compared equal; want it refused because of %q", control.reasons)
			}
			seen := map[string]bool{}
			for _, difference := range result.Differences {
				matched := false
				for _, reason := range control.reasons {
					if strings.Contains(difference, reason) {
						seen[reason], matched = true, true
					}
				}
				if !matched {
					t.Fatalf("failed for another reason than %q: %v", control.reasons, result.Differences)
				}
			}
			if len(seen) != len(control.reasons) {
				t.Fatalf("failed for %v of the reasons %q: %v", seen, control.reasons, result.Differences)
			}
		})
	}
	// The runs backfill's warning as its pass logs it: the listing's failure through reconciledView,
	// GitHub's answer or a request the client held behind the limit the pass recorded, whose text
	// names the limit's stored updated_at.
	const limitScope, backfillStream = "installation:1", "backfill-log|backfill/runs/deploy"
	leftWrote, rightWrote := leftSample.Add(40*time.Millisecond).Truncate(time.Microsecond), rightSample.Add(40*time.Millisecond).Truncate(time.Microsecond)
	otherWrote := leftWrote.Add(-time.Hour)
	limitedPass := func(pid int, sample time.Time, rows *identifierBackfillRows, limits map[string]identifierLimitRows) *identifierReconcilePass {
		limited := runsPass(pid, sample, rows)
		limited.Limits = limits
		return limited
	}
	wrote := func(before *time.Time, after time.Time) map[string]identifierLimitRows {
		return map[string]identifierLimitRows{limitScope: {Before: before, After: &after}, "graphql": {After: &otherWrote}}
	}
	held := func(recorded time.Time) string {
		return "GitHub rate limit on " + limitScope + " recorded at " + recorded.UTC().Format(time.RFC3339Nano) + " is in force; the request was not sent"
	}
	backfillLine := func(rows *identifierBackfillRows, failure string) r4LogEntry {
		since := rows.After.Through
		until := since.Add(time.Hour)
		if rows.After.BeganAt.Before(until) {
			until = rows.After.BeganAt
		}
		return r4LogEntry{Attrs: map[string]any{"level": "WARN", "msg": "dispatch delivery: backfill runs: window", "step": "backfill/runs/deploy",
			"error":        "list deploy workflow runs: " + runsScope + " in [" + bound(since) + ", " + bound(until.Add(-time.Second)) + "]: list workflow runs (page 1): " + failure,
			"window_start": bound(since), "window_end": bound(until)}}
	}
	// unlisted is the backfill's warning for a window whose runs listed and whose next read failed
	// (delivery/reconcile_backfill.go:110), no contribution's view.
	unlisted := func(rows *identifierBackfillRows, failure string) r4LogEntry {
		line := backfillLine(rows, "")
		line.Attrs["error"] = "list deploy runs whose jobs the backfill skips: " + failure
		return line
	}
	compareBackfillLines := func(left, right r4LogEntry, lp, rp *identifierReconcilePass) identifierComparisonResult {
		observe := func(role string, entry r4LogEntry) *r4Observation {
			return &r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{},
				Logs: map[string][]r4LogEntry{backfillStream: {entry}}, Probes: map[string]int64{}}
		}
		b, h := observe("B", left), observe("H", right)
		cfg := r4ComparisonConfig{LogRunScopedAttrs: map[string]func(string, string) error{
			backfillStream + ".error":        identifierFragmentLogCheck(lp, rp),
			backfillStream + ".window_start": identifierBackfillBoundLogCheck(lp, rp, "backfill/runs/deploy", false),
			backfillStream + ".window_end":   identifierBackfillBoundLogCheck(lp, rp, "backfill/runs/deploy", true),
		}}
		r4PreparedPermitContributionLines(&cfg, b, h, backfillStream)
		return compareR4BToH(*b, *h, cfg)
	}
	leftLimited, rightLimited := limitedPass(leftPID, leftSample, leftRows, wrote(nil, leftWrote)), limitedPass(rightPID, rightSample, rightRows, wrote(nil, rightWrote))
	t.Run("backfill-lines-of-each-pass-bind", func(t *testing.T) {
		for _, form := range []struct{ name, left, right string }{
			{"held-behind-the-limit-its-pass-wrote", held(leftWrote), held(rightWrote)},
			{"github-text-takes-the-lone-cr-conversion", "GET http://github-stand-in/x: status 404: R4A\rB\r\nC", "GET http://github-stand-in/x: status 404: R4A\nB\r\nC"},
		} {
			t.Run(form.name, func(t *testing.T) {
				result := compareBackfillLines(backfillLine(leftRows, form.left), backfillLine(rightRows, form.right), leftLimited, rightLimited)
				if !result.Equal {
					t.Fatalf("a backfill line of each pass did not bind: %v", result.Differences)
				}
				if got := count(result, "log-run-scoped"); got != 3 {
					t.Fatalf("bound %d backfill line attributes, want 3", got)
				}
			})
		}
	})
	for _, control := range []struct {
		name, reason string
		left, right  r4LogEntry
		lp           *identifierReconcilePass
	}{
		{"held-limit-bound-to-another-row", "is not the updated_at", backfillLine(leftRows, held(otherWrote)), backfillLine(rightRows, held(rightWrote)), leftLimited},
		{"held-limit-of-a-write-not-watched", "no write while its pass ran set", backfillLine(leftRows, held(leftWrote)), backfillLine(rightRows, held(rightWrote)),
			limitedPass(leftPID, leftSample, leftRows, wrote(&leftWrote, leftWrote))},
		{"held-limit-of-no-row-its-pass-left", "names no github_rate_limits row", backfillLine(leftRows, held(leftWrote)), backfillLine(rightRows, held(rightWrote)),
			limitedPass(leftPID, leftSample, leftRows, nil)},
		{"backfill-line-differs-by-another-byte", "differs outside its window fragments",
			backfillLine(leftRows, "status 404: R4A\rB"), backfillLine(rightRows, "status 404: R4A\nBX"), leftLimited},
		{"backfill-line-keeps-a-lone-cr-its-view-converts", "differs outside its window fragments",
			backfillLine(leftRows, "status 404: R4A\nB"), backfillLine(rightRows, "status 404: R4A\rB"), leftLimited},
		{"conversion-on-an-unlisted-caller-s-line", "differs outside its window fragments",
			unlisted(leftRows, "R4A\rB"), unlisted(rightRows, "R4A\nB"), leftLimited},
	} {
		t.Run(control.name, func(t *testing.T) {
			result := compareBackfillLines(control.left, control.right, control.lp, rightLimited)
			if result.Equal {
				t.Fatalf("an unexplained backfill line compared equal; want it refused because of %q", control.reason)
			}
			for _, difference := range result.Differences {
				if !strings.Contains(difference, control.reason) {
					t.Fatalf("failed for another reason than %q: %v", control.reason, result.Differences)
				}
			}
		})
	}
	// Every reconciliation line whose error is, or wraps with fixed text, a contribution's prepared
	// view takes the conversion, and no other line does.
	compareLines := func(left, right map[string]any) identifierComparisonResult {
		const stream = "pass-log"
		observe := func(role string, attrs map[string]any) *r4Observation {
			return &r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{},
				Logs: map[string][]r4LogEntry{stream: {{Attrs: attrs}}}, Probes: map[string]int64{}}
		}
		b, h := observe("B", left), observe("H", right)
		var cfg r4ComparisonConfig
		r4PreparedPermitContributionLines(&cfg, b, h, stream)
		return compareR4BToH(*b, *h, cfg)
	}
	runLine := func(failure string) map[string]any {
		return map[string]any{"level": "WARN", "msg": "dispatch delivery: reconcile run", "repo": "acme/r4widgets", "run_id": "7001", "error": failure}
	}
	stepLine := func(failure string) map[string]any {
		return map[string]any{"level": "ERROR", "msg": "dispatch delivery: reconcile deploy workflow runs", "error": failure}
	}
	const jobs = "list jobs: list jobs of acme/r4widgets run 7001 (page 1): status 422: "
	// refusedJobs is a jobs page GitHub refused with a 403, whose ErrRunRefused words B and H put
	// before the listing's (delivery/github_runs.go readActionsItems).
	const refusedJobs = "list jobs: GitHub refused the read of the workflow run: list jobs of acme/r4widgets run 7001 (page 1): status 403: "
	// runsFailure is the deploy step's failure of its listing's page 1: the page's words, then the
	// failure.
	runsFailure := func(page string) string {
		return "list deploy workflow runs: " + runsScope + " in [" + bound(leftSample.Add(-28*24*time.Hour)) + ", " + bound(leftSample) + "]: " + page
	}
	// tokenFailure is a listing's failure to mint its repository token at the mint, whose text holds
	// no answer for the view to prepare (githubapp/client.go:1227 at W, Client.token at B and H).
	tokenFailure := func(failure string) string {
		return runsFailure("mint installation token for workflow runs (page 1): POST http://github-stand-in/app/installations/1/access_tokens: status 500: " + failure)
	}
	// lookupFailure is the same listing's failure at the installation lookup, whose refusal at B and
	// H is GitHub's answer (githubapp/client.go installationID), which the view prepares.
	lookupFailure := func(failure string) string {
		return runsFailure("mint installation token for workflow runs (page 1): GET http://github-stand-in/repos/acme/r4widgets/installation: status 422: " + failure)
	}
	t.Run("contribution-views-of-every-reconciliation-line-convert", func(t *testing.T) {
		for _, form := range []struct {
			name        string
			left, right map[string]any
		}{
			{"per-run-read-on-its-run-line", runLine(jobs + "R4A\rB"), runLine(jobs + "R4A\nB")},
			{"per-run-read-joined-on-its-step-line", stepLine("1 of 1 deploy runs failed: run 7001: " + jobs + "R4A\rB"), stepLine("1 of 1 deploy runs failed: run 7001: " + jobs + "R4A\nB")},
			{"repository-token-failure-keeps-its-bytes", stepLine(tokenFailure("R4A\rB")), stepLine(tokenFailure("R4A\rB"))},
			{"workflow-page-on-its-step-line", stepLine(runsFailure("list workflow runs (page 1): status 422: R4A\rB")), stepLine(runsFailure("list workflow runs (page 1): status 422: R4A\nB"))},
			{"per-run-read-refused-on-its-run-line", runLine(refusedJobs + "R4A\rB"), runLine(refusedJobs + "R4A\nB")},
			// W words a workflow's page as its fetchWorkflowRunsPage does, and production mode, which
			// runs no B, compares H with W.
			{"w-workflow-page-on-its-step-line", stepLine(runsFailure("page 1 (after 3 attempts): status 422: R4A\rB")), stepLine(runsFailure("page 1 (after 3 attempts): status 422: R4A\nB"))},
			{"installation-lookup-failure-on-its-step-line", stepLine(lookupFailure("R4A\rB")), stepLine(lookupFailure("R4A\nB"))},
		} {
			t.Run(form.name, func(t *testing.T) {
				if result := compareLines(form.left, form.right); !result.Equal {
					t.Fatalf("a reconciliation line did not compare under its view: %v", result.Differences)
				}
			})
		}
	})
	for _, control := range []struct {
		name        string
		left, right map[string]any
	}{
		{"run-line-differs-by-another-byte", runLine(jobs + "R4A\rB"), runLine(jobs + "R4A\nBX")},
		{"run-line-other-attribute-differs", runLine(jobs + "R4A\rB"), map[string]any{"level": "WARN", "msg": "dispatch delivery: reconcile run",
			"repo": "acme/r4widgets", "run_id": "7002", "error": jobs + "R4A\nB"}},
		{"conversion-on-a-run-line-s-store-failure", runLine("upsert run: R4A\rB"), runLine("upsert run: R4A\nB")},
		{"conversion-on-a-step-line-s-store-failure", stepLine("list unfetchable deploy run jobs: R4A\rB"), stepLine("list unfetchable deploy run jobs: R4A\nB")},
		{"conversion-on-two-joined-run-failures", stepLine("2 of 2 deploy runs failed: run 7001: " + jobs + "R4A\rB; run 7002: upsert run: R4C\rD"),
			stepLine("2 of 2 deploy runs failed: run 7001: " + jobs + "R4A\nB; run 7002: upsert run: R4C\nD")},
		{"conversion-on-a-repository-token-failure", stepLine(tokenFailure("R4A\rB")), stepLine(tokenFailure("R4A\nB"))},
		{"conversion-on-a-run-line-s-token-failure", runLine("list jobs: mint installation token for jobs of acme/r4widgets run 7001 (page 1): POST x: status 500: R4A\rB"),
			runLine("list jobs: mint installation token for jobs of acme/r4widgets run 7001 (page 1): POST x: status 500: R4A\nB")},
	} {
		t.Run(control.name, func(t *testing.T) {
			if result := compareLines(control.left, control.right); result.Equal {
				t.Fatalf("a line outside the contribution views compared equal")
			}
		})
	}
	// A result cap halves the window to its leftmost second (delivery/windowed.go walkWindowed),
	// whose bounds name no halving: the walk is found from them.
	lo, hi := time.Duration(0), 28*24*time.Hour
	for hi-lo >= 2*time.Second {
		hi = lo + (hi-lo)/2
	}
	capText := func(sample time.Time, shift time.Duration) string {
		floor := sample.Add(-28 * 24 * time.Hour)
		return "reconcile deploy workflow runs: list deploy workflow runs: " + runsScope + ": 1001 results in the window [" + bound(floor.Add(lo+shift)) + ", " +
			bound(floor.Add(hi)) + "], which cannot be narrowed further"
	}
	t.Run("halved-window-binds", func(t *testing.T) {
		if _, samples, err := identifierPassSamples(capText(leftSample, 0), runsPass(leftPID, leftSample, leftRows)); err != nil || len(samples) == 0 {
			t.Fatalf("the leftmost second of a halved window explained no sample: %v %s", err, samples)
		}
	})
	t.Run("halved-window-off-by-one-second", func(t *testing.T) {
		_, _, err := identifierPassSamples(capText(leftSample, -time.Second), runsPass(leftPID, leftSample, leftRows))
		if err == nil || !strings.Contains(err.Error(), "no single sample") {
			t.Fatalf("a halved window one second off gave %v", err)
		}
	})
	// A window resumed from stored progress runs from through less an hour to the sample, so its
	// halvings' bounds move with the sample (walkWindowed's mid = lo + (hi - lo) / 2).
	resumedRuns := pass(leftPID, leftSample.Add(-100*time.Millisecond), firstPass(leftSample), []identifierReconcileStep{
		{Scope: runsScope, Step: "runs/deploy", WorkflowPath: runsPath, Through: &through},
	})
	halvedFromProgress := func(secondFirst bool, shift time.Duration) string {
		lo, hi := through.Add(-time.Hour), leftSample
		if secondFirst {
			lo = lo.Add(hi.Sub(lo)/2 + time.Second)
		}
		for hi.Sub(lo) >= 2*time.Second {
			hi = lo.Add(hi.Sub(lo) / 2)
		}
		return "reconcile deploy workflow runs: list deploy workflow runs: " + runsScope + ": 1001 results in the window [" + bound(lo.Add(shift)) + ", " +
			bound(hi) + "], which cannot be narrowed further"
	}
	for _, form := range []struct {
		name        string
		secondFirst bool
	}{{"halved-from-stored-progress-binds", false}, {"second-half-from-stored-progress-binds", true}} {
		t.Run(form.name, func(t *testing.T) {
			if _, samples, err := identifierPassSamples(halvedFromProgress(form.secondFirst, 0), resumedRuns); err != nil || len(samples) == 0 {
				t.Fatalf("a halved window resumed from stored progress explained no sample: %v %s", err, samples)
			}
		})
	}
	t.Run("halved-from-stored-progress-off-by-one-second", func(t *testing.T) {
		_, _, err := identifierPassSamples(halvedFromProgress(true, -time.Second), resumedRuns)
		if err == nil || !strings.Contains(err.Error(), "no single sample") {
			t.Fatalf("a halved resumed window one second off gave %v", err)
		}
	})
	// The walk of a halved window names each window walkWindowed asked for, from the step's
	// top-level window down to the one the text prints, at the earliest sample that prints it.
	t.Run("halved-window-walks-name-each-window", func(t *testing.T) {
		for _, form := range []struct {
			name        string
			text        string
			pass        *identifierReconcilePass
			since       func(sample time.Time) time.Time
			secondFirst bool
		}{
			{"28-day-window-without-progress", capText(leftSample, 0), runsPass(leftPID, leftSample, leftRows),
				func(sample time.Time) time.Time { return sample.Add(-28 * 24 * time.Hour) }, false},
			{"second-half-from-stored-progress", halvedFromProgress(true, 0), resumedRuns, func(time.Time) time.Time { return through.Add(-time.Hour) }, true},
		} {
			t.Run(form.name, func(t *testing.T) {
				walks, err := identifierFragmentWalks(form.text, form.pass)
				if err != nil || len(walks) != 1 {
					t.Fatalf("walks %+v (%v); want one", walks, err)
				}
				walk := walks[0]
				if walk.Step != "runs/deploy" || walk.Backfill || len(walk.Halves) == 0 || walk.Halves[0] != form.secondFirst ||
					slices.Contains(walk.Halves[1:], true) || len(walk.Windows) != len(walk.Halves)+1 || len(walk.Samples) == 0 {
					t.Fatalf("walk %+v; want runs/deploy's halvings, the first a second half only where %v", walk, form.secondFirst)
				}
				sample := walk.Samples[0].From
				for _, interval := range walk.Samples {
					if interval.From.Before(sample) {
						sample = interval.From
					}
				}
				top, last := walk.Windows[0], walk.Windows[len(walk.Windows)-1]
				if !top.From.Equal(form.since(sample)) || !top.To.Equal(sample) || bound(last.From) != walk.Fragment.From || bound(last.To) != walk.Fragment.To ||
					last.To.Sub(last.From) >= 2*time.Second {
					t.Fatalf("walk windows run from %v to %v at sample %s; want the top-level window down to the printed one", top, last, stamp(sample))
				}
			})
		}
	})
	t.Run("halved-window-walk-off-by-one-second", func(t *testing.T) {
		_, err := identifierFragmentWalks(capText(leftSample, -time.Second), runsPass(leftPID, leftSample, leftRows))
		if err == nil || !strings.Contains(err.Error(), "no single sample") {
			t.Fatalf("a halved window one second off gave walk error %v", err)
		}
	})
	// Each request a stand-in received from a pass's launch until the next launch is listed with
	// its step key, the steps that send it, the pass it is attributed to and its receipt.
	t.Run("pass-requests-list-key-steps-pass-and-receipt", func(t *testing.T) {
		const otherPath = ".github/workflows/other.yml"
		steps := runsPass(leftPID, leftSample, leftRows).Steps
		launch := harness(leftSample.Add(-100 * time.Millisecond))
		at := func(offset time.Duration) identifierClockReading { return harness(launch.Wall.Add(offset)) }
		requests := []identifierStandInRequest{
			{"search", at(5 * time.Millisecond)}, {"", at(time.Millisecond)},
			{identifierRunsStepKey(runsPath), at(3 * time.Millisecond)}, {identifierRunsStepKey(otherPath), at(7 * time.Millisecond)},
		}
		if got := identifierStepRequests(steps, requests); len(got) != 2 || got[0].Key != "search" || got[1].Key != identifierRunsStepKey(runsPath) {
			t.Fatalf("step requests %v; want the search and the listing of the pass's workflow", got)
		}
		lines := identifierPassRequestLines("pass pid=4200", steps, launch, requests)
		want := [][]string{
			{"request 1 of 4, attributed to pass pid=4200: key=none received " + stamp(at(time.Millisecond).Wall) + ", launch+1ms: no step"},
			{"request 2 of 4, attributed to pass pid=4200: key=" + strconv.Quote(identifierRunsStepKey(runsPath)), "launch+3ms: the earliest request",
				"(runs/deploy, backfill/runs/deploy, backfill/created_at/deploy)"},
			{"request 3 of 4", `key="search"`, "launch+5ms: a later request", "(merged_pull_requests/installation/1)"},
			{"request 4 of 4", "key=" + strconv.Quote(identifierRunsStepKey(otherPath)), "launch+7ms: a listing of a workflow no step of the pass reads"},
		}
		if len(lines) != len(want) {
			t.Fatalf("listed %d requests, want %d: %q", len(lines), len(want), lines)
		}
		for index, parts := range want {
			for _, part := range parts {
				if !strings.Contains(lines[index], part) {
					t.Fatalf("line %q lacks %q", lines[index], part)
				}
			}
			if strings.Contains(lines[index], runsPath) || strings.Contains(lines[index], otherPath) {
				t.Fatalf("line %q names a workflow path; a request line holds only fixed text and digests", lines[index])
			}
		}
	})
	t.Run("pass-witness-names-the-source-of-each-window-start", func(t *testing.T) {
		witnessed := runsPass(leftPID, leftSample, leftRows)
		witnessed.Steps = append([]identifierReconcileStep{{Scope: scope, Step: "merged_pull_requests/installation/1", Through: &through}}, witnessed.Steps[1:]...)
		summary, source := witnessed.summary(nil), witnessed.sinceSource()
		for _, want := range []string{
			"merged_pull_requests/installation/1 through=" + stamp(through) + " since=max(through-1h, sample-28d)",
			"runs/deploy through=none since=sample-28d",
			"backfill/runs/deploy before=none after=",
			" from=sample-28d to the second",
		} {
			if !strings.Contains(summary, want) {
				t.Fatalf("pass witness %q lacks %q", summary, want)
			}
		}
		for _, want := range []string{
			"delivery/reconcile.go (*Reconcile).stepSince: floor := now.Add(-BackfillWindow)",
			"delivery/reconcile_backfill.go backfillRuns: StartBackfillProgress at now.Add(-BackfillWindow).Truncate(time.Second)",
			"build " + strings.Repeat("c", 40),
		} {
			if !strings.Contains(source, want) {
				t.Fatalf("source of the pass's window starts %q lacks %q", source, want)
			}
		}
	})

	// A named contribution's step-failure line: on H the step's view writes each lone CR of
	// GitHub's text as LF in the one error record logs and joins into last_error
	// (delivery/reconcile.go runOnce).
	const prPath = ".github/workflows/pr.yml"
	prScope := prPath + " workflow runs for acme/r4widgets"
	stepsPass := func(pid int, sample time.Time) *identifierReconcilePass {
		return pass(pid, sample.Add(-100*time.Millisecond), firstPass(sample), []identifierReconcileStep{
			{Scope: scope, Step: "merged_pull_requests/installation/1", Through: &through},
			{Scope: runsScope, Step: "runs/deploy", WorkflowPath: runsPath},
			{Scope: prScope, Step: "runs/pr_checks", WorkflowPath: prPath},
		})
	}
	leftSteps, rightSteps := stepsPass(leftPID, leftSample), stepsPass(rightPID, rightSample)
	const searchStep, deployStep, prStep = "reconcile merged pull requests", "reconcile deploy workflow runs", "reconcile PR-checks workflow runs"
	// stepError is the error step's line logs for a pass sampled at sample, ending in GitHub's text.
	stepError := func(step string, sample time.Time, github string) string {
		runs := func(kind, listed string) string {
			return "list " + kind + " workflow runs: " + listed + " in [" + bound(sample.Add(-28*24*time.Hour)) + ", " + bound(sample) +
				"]: list workflow runs (page 1): status 422: " + github
		}
		switch step {
		case deployStep:
			return runs("deploy", runsScope)
		case prStep:
			return runs("pr_checks", prScope)
		}
		return scope + " in [" + bound(through.Add(-time.Hour)) + ", " + bound(sample) + "]: status 422: " + github
	}
	// stepForm is one failed step's line: the GitHub text of its error on B and on H, and of a
	// cause attribute where one is set.
	type stepForm struct{ step, left, right, leftCause, rightCause string }
	const stepStream = "sub|error-log"
	stepLogs := func(forms ...stepForm) (*r4Observation, *r4Observation) {
		observe := func(role string, sample time.Time, github func(stepForm) (string, string)) *r4Observation {
			obs := &r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{},
				Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}}
			for _, form := range forms {
				errorText, cause := github(form)
				attrs := map[string]any{"level": "ERROR", "msg": "dispatch delivery: " + form.step, "error": stepError(form.step, sample, errorText)}
				if cause != "" {
					attrs["cause"] = stepError(form.step, sample, cause)
				}
				obs.Logs[stepStream] = append(obs.Logs[stepStream], r4LogEntry{Attrs: attrs})
			}
			return obs
		}
		return observe("B", leftSample, func(form stepForm) (string, string) { return form.left, form.leftCause }),
			observe("H", rightSample, func(form stepForm) (string, string) { return form.right, form.rightCause })
	}
	compareStepLogs := func(b, h *r4Observation) identifierComparisonResult {
		cfg := r4ComparisonConfig{LogRunScopedAttrs: map[string]func(string, string) error{
			stepStream + ".error": identifierFragmentLogCheck(leftSteps, rightSteps),
			stepStream + ".cause": identifierFragmentLogCheck(leftSteps, rightSteps),
		}}
		r4PreparedPermitContributionLines(&cfg, b, h, stepStream)
		return compareR4BToH(*b, *h, cfg)
	}
	t.Run("contribution-step-lines-take-the-lone-cr-conversion", func(t *testing.T) {
		result := compareStepLogs(stepLogs(
			stepForm{step: searchStep, left: "R4S\r\nT", right: "R4S\r\nT"},
			stepForm{step: deployStep, left: "R4A\rB\r\nC", right: "R4A\nB\r\nC"},
			stepForm{step: prStep, left: "R4P\rQ\r", right: "R4P\nQ\n"},
		))
		if !result.Equal {
			t.Fatalf("a contribution step's line that differs from B only by the lone-CR conversion did not bind: %v", result.Differences)
		}
		if got := count(result, "log-run-scoped"); got != 3 {
			t.Fatalf("bound %d step lines through their windows, want 3", got)
		}
	})
	for _, control := range []struct {
		name, path string
		forms      []stepForm
	}{
		{"contribution-line-keeps-a-lone-cr", "[1].error", []stepForm{{step: searchStep, left: "x", right: "x"}, {step: deployStep, left: "R4A\rB", right: "R4A\rB"}}},
		{"contribution-line-adds-a-byte", "[0].error", []stepForm{{step: deployStep, left: "R4A\rB", right: "R4A\nBX"}}},
		{"contribution-line-converts-a-crlf", "[0].error", []stepForm{{step: prStep, left: "R4A\r\nB", right: "R4A\nB"}}},
		{"contribution-line-converts-a-literal-cr", "[0].error", []stepForm{{step: deployStep, left: `R4A\rB`, right: `R4A\nB`}}},
		{"other-step-line-takes-the-conversion", "[0].error", []stepForm{{step: searchStep, left: "R4A\rB", right: "R4A\nB"}, {step: deployStep, left: "R4A\rB", right: "R4A\nB"}}},
		{"contribution-line-other-attribute-takes-the-conversion", "[0].cause", []stepForm{
			{step: deployStep, left: "R4A\rB", right: "R4A\nB", leftCause: "R4C\rD", rightCause: "R4C\nD"}}},
	} {
		t.Run(control.name, func(t *testing.T) {
			result := compareStepLogs(stepLogs(control.forms...))
			want := "log:" + stepStream + control.path + " run-scoped binding failed: differs outside its window fragments"
			if result.Equal || len(result.Differences) != 1 || result.Differences[0] != want {
				t.Fatalf("compared %v with differences %v; want only %q", result.Equal, result.Differences, want)
			}
		})
	}
	t.Run("contribution-line-conversion-refused-from-w-to-b", func(t *testing.T) {
		w, b := stepLogs(stepForm{step: deployStep, left: "R4A\rB", right: "R4A\nB"})
		var cfg r4ComparisonConfig
		r4PreparedPermitContributionLines(&cfg, w, b, stepStream)
		if len(cfg.LogLeftLineFeeds) != 1 {
			t.Fatalf("declared %v, want the one deploy line", cfg.LogLeftLineFeeds)
		}
		result := compareR4WToB(*w, *b, cfg)
		if result.Equal || !slices.Contains(result.Differences, "w-to-b R4 comparison forbids R4 permitted transformations") {
			t.Fatalf("a W-to-B comparison took the lone-CR conversion: equal=%v %v", result.Equal, result.Differences)
		}
	})

	// H's line must carry its own last_error entry: whole, repaired or cut as P10 keeps it.
	const searchEntry, deployEntry = searchStep + ": ", "; " + deployStep + ": "
	marker := func(length int) string { return fmt.Sprintf(" ... (truncated from %d bytes)", length) }
	// padTo is the deploy error "status 422: " and as many a's as put the message's next byte at
	// at, after a search entry of search.
	padTo := func(at int, search string) string {
		head := "status 422: "
		return head + strings.Repeat("a", at-len(searchEntry+search+deployEntry+head))
	}
	cutCRLF := padTo(r4PreparedLastErrorLimit-1, "s") + "\r\n" + strings.Repeat("t", 40)
	cutCRLFRaw := searchEntry + "s" + deployEntry + cutCRLF
	splitRune := padTo(r4PreparedLastErrorLimit-2, "s") + "\xffB\nC" + strings.Repeat("u", 40)
	splitRuneRepaired := searchEntry + "s" + deployEntry + strings.Replace(splitRune, "\xff", "\uFFFD", 1)
	cutLoneCR := padTo(r4PreparedLastErrorLimit-1, "s") + "\rx" + strings.Repeat("t", 40)
	cutLoneCRRaw := searchEntry + "s" + deployEntry + cutLoneCR
	pastSearch := strings.Repeat("s", r4PreparedLastErrorLimit)
	pastRaw := searchEntry + pastSearch + deployEntry + "status 422: A\nB"
	// differsAt is the refusal of an entry, kept as relation, whose bytes first differ after the
	// deploy step's entry begins with head.
	differsAt := func(relation, head string) string {
		return fmt.Sprintf("differ from the entry (%s) first at its byte %d", relation, len(deployStep+": "+head))
	}
	for _, form := range []struct {
		name, search, deploy, stored, relation, reason string
	}{
		{name: "whole-entry", search: "m\rx", deploy: "status 422: A\nB\r\nC",
			stored: searchEntry + "m\nx" + deployEntry + "status 422: A\nB\r\nC", relation: "whole"},
		{name: "whole-entry-after-a-repaired-one", search: "m\x00x", deploy: "status 422: A\nB",
			stored: searchEntry + "m\uFFFDx" + deployEntry + "status 422: A\nB", relation: "whole"},
		{name: "repaired-entry", search: "m", deploy: "status 422: A\xffB\nC",
			stored: searchEntry + "m" + deployEntry + "status 422: A\uFFFDB\nC", relation: "repaired"},
		{name: "entry-cut-through-a-crlf", search: "s", deploy: cutCRLF,
			stored: cutCRLFRaw[:r4PreparedLastErrorLimit-1] + "\n" + marker(len(cutCRLFRaw)), relation: "whole, cut at byte 4000"},
		{name: "repaired-entry-cut-before-a-split-character", search: "s", deploy: splitRune,
			stored: splitRuneRepaired[:r4PreparedLastErrorLimit-2] + marker(len(splitRuneRepaired)), relation: "repaired, cut at byte 3998"},
		{name: "line-keeps-a-lone-cr-its-entry-holds-as-lf", search: "s", deploy: "status 422: A\rB",
			stored: searchEntry + "s" + deployEntry + "status 422: A\nB", reason: differsAt("whole", "status 422: A")},
		{name: "line-differs-by-a-byte", search: "s", deploy: "status 422: A\nB",
			stored: searchEntry + "s" + deployEntry + "status 422: A\nC", reason: differsAt("whole", "status 422: A\n")},
		{name: "repaired-line-differs-by-a-byte", search: "s", deploy: "status 422: A\xffB\nC",
			stored: searchEntry + "s" + deployEntry + "status 422: A\uFFFDB\nD", reason: differsAt("repaired", "status 422: A\uFFFDB\n")},
		{name: "cut-line-keeps-a-lone-cr", search: "s", deploy: cutLoneCR,
			stored: cutLoneCRRaw[:r4PreparedLastErrorLimit-1] + "\n" + marker(len(cutLoneCRRaw)),
			reason: differsAt("whole, cut at byte 4000", cutLoneCR[:len(cutLoneCR)-len("\rx")-40])},
		{name: "entry-past-the-cut", search: pastSearch, deploy: "status 422: A\nB",
			stored: pastRaw[:r4PreparedLastErrorLimit] + marker(len(pastRaw)), reason: "keeps none of the entry"},
	} {
		t.Run("stored-entry-"+form.name, func(t *testing.T) {
			failures := []r4PreparedStepFailure{{Step: searchStep, Error: form.search}, {Step: deployStep, Error: form.deploy}}
			relation, err := r4PreparedStoredEntryError(form.stored, failures, 1)
			if form.reason == "" {
				if err != nil || relation != form.relation {
					t.Fatalf("tied the line as %q (%v); want %q", relation, err, form.relation)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), form.reason) {
				t.Fatalf("tied a line its entry does not hold as %q (%v); want it refused because of %q", relation, err, form.reason)
			}
		})
	}

	// A reconcile pass's window prints that pass's times in its calls and its rows' images after it,
	// and the earlier pass's in their images before it; each binds through that pass on each side,
	// as the observed rows' texts do.
	t.Run("a-window's-rows-and-calls-bind-their-times-through-its-own-pass", func(t *testing.T) {
		const workflow = ".github/workflows/deploy.yml"
		runsScope, progressScope := workflow+" workflow runs for acme/deploy", "acme/deploy "+workflow
		listingPath := "/repos/acme/deploy/actions/workflows/" + url.PathEscape(workflow) + "/runs"
		type side struct {
			pass, prior               *identifierReconcilePass
			sample, from, priorSample time.Time
		}
		sideOf := func(pid int, sample time.Time) side {
			began := sample.Add(-time.Hour).Truncate(time.Microsecond)
			from := began.Add(-identifierReconcileBackfill).Truncate(time.Second)
			steps := []identifierReconcileStep{
				{Scope: scope, Step: "merged_pull_requests/installation/1", Through: &through},
				{Scope: runsScope, Step: "runs/deploy", ProgressScope: progressScope, WorkflowPath: workflow, Through: &through},
				{Scope: runsScope, Step: "backfill/runs/deploy", ProgressScope: progressScope, WorkflowPath: workflow, Backfill: &identifierBackfillRows{
					Before: &identifierBackfillRow{Through: from, BeganAt: began}, After: &identifierBackfillRow{Through: from.Add(24 * time.Hour), BeganAt: began}}},
			}
			priorSample := sample.Add(-10 * time.Minute)
			return side{pass(pid, sample.Add(-100*time.Millisecond), firstPass(sample), steps), pass(pid, priorSample.Add(-100*time.Millisecond), firstPass(priorSample), resumed),
				sample, from, priorSample}
		}
		// printed is the times one window prints: the stored diagnostic's, the runs listing's and
		// the merged search's window ends, the backfill listing's window start, the progress row's
		// through and the window end of the diagnostic the row held before the window.
		type printed struct{ text, created, merged, backfill, through, prior time.Time }
		own := func(s side) printed {
			return printed{s.sample, s.sample, s.sample, s.from, s.from.Add(24 * time.Hour), s.priorSample}
		}
		bound := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
		since := through.Add(-identifierReconcileOverlap)
		listing := func(window string) map[string]any {
			raw := "created=" + url.QueryEscape(window) + "&page=1&per_page=10"
			return identifierProbeCall(http.MethodGet, listingPath, http.StatusOK, &identifierCapturedRequest{Host: "h", EscapedPath: listingPath, RawQuery: raw,
				RequestURI: listingPath + "?" + raw, Query: map[string]any{"created": []any{window}, "page": []any{"1"}, "per_page": []any{"10"}}, Header: map[string]any{}})
		}
		window := func(p printed) *identifierRequestEffectDelta {
			body := encode(map[string]any{"query": "search", "variables": map[string]any{"q": "repo:acme/deploy is:pr is:merged merged:" + bound(since) + ".." + bound(p.merged)}})
			search := identifierProbeCall(http.MethodPost, "/graphql", http.StatusOK, &identifierCapturedRequest{Host: "h", EscapedPath: "/graphql", RequestURI: "/graphql",
				Header: map[string]any{}, Body: []byte(body)})
			return &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{
					"delivery_settings": {{Key: "singleton=true", Columns: map[string]any{"operation": "updated",
						"before": map[string]any{"last_error": text(since, p.prior, "x")}, "after": map[string]any{"last_error": text(since, p.text, "x")}}}},
					"delivery_reconcile_progress": {{Key: "step=backfill/runs/deploy", Columns: map[string]any{"operation": "added", "after": map[string]any{
						"step": "backfill/runs/deploy", "scope": progressScope, "through": p.through.Format(time.RFC3339Nano)}}}},
				},
				Probes: map[string]int64{},
				Calls: map[string][]map[string]any{"github": {
					search, listing(bound(since) + ".." + bound(p.created)), listing(bound(p.backfill) + ".." + bound(p.backfill.Add(time.Hour-time.Second))),
				}},
			}
		}
		compareNamed := func(l, r side, lp, rp printed, priors func(side) map[string]*identifierReconcilePass) identifierComparisonResult {
			answer := func(p printed) identifierObservedAnswer {
				return identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), RequestEffects: window(p)}
			}
			return compareIdentifierAnswersUnrecorded(answer(lp), answer(rp), identifierComparisonConfig{Mode: compareBToH,
				EffectPasses: [2]*identifierReconcilePass{l.pass, r.pass}, EffectPriorPasses: [2]map[string]*identifierReconcilePass{priors(l), priors(r)}})
		}
		compare := func(l, r side, lp, rp printed) identifierComparisonResult {
			return compareNamed(l, r, lp, rp, func(s side) map[string]*identifierReconcilePass {
				return map[string]*identifierReconcilePass{"": s.prior}
			})
		}
		left, right := sideOf(leftPID, leftSample), sideOf(rightPID, rightSample)
		result := compare(left, right, own(left), own(right))
		if !result.Equal {
			t.Fatalf("a window's own pass times did not bind: %v", result.Differences)
		}
		members := map[string]int{}
		for _, binding := range result.Bindings {
			if binding.Kind == "pass-window" {
				members[binding.Path]++
			}
		}
		if len(members) != 8 {
			t.Fatalf("bound %d call members through the window's pass, want the search's 2 and each of the two listings' 3: %v", len(members), members)
		}
		for path, times := range members {
			if times != 1 {
				t.Errorf("%s bound %d times through the window's pass, want once", path, times)
			}
		}
		for _, image := range []string{"before", "after"} {
			if !slices.ContainsFunc(result.Bindings, func(b identifierBindingRecord) bool {
				return b.Kind == "reconcile-fragment" && strings.HasSuffix(b.Path, "."+image+".last_error")
			}) {
				t.Errorf("the diagnostic the row holds %s the window did not bind through its pass: %v", image, result.Bindings)
			}
		}
		previous, shifted, prior := leftSample.Add(-time.Hour), leftSample.Add(time.Second), left.priorSample
		after := left.from.Add(24 * time.Hour)
		for name, p := range map[string]printed{
			"a-diagnostic-of-the-previous-pass":       {previous, leftSample, leftSample, left.from, after, prior},
			"a-diagnostic-shifted-by-a-second":        {shifted, leftSample, leftSample, left.from, after, prior},
			"a-listing-window-of-the-previous-pass":   {leftSample, previous, leftSample, left.from, after, prior},
			"a-listing-window-shifted-by-a-second":    {leftSample, shifted, leftSample, left.from, after, prior},
			"a-search-window-of-the-previous-pass":    {leftSample, leftSample, previous, left.from, after, prior},
			"a-search-window-shifted-by-a-second":     {leftSample, leftSample, shifted, left.from, after, prior},
			"a-backfill-window-of-the-previous-pass":  {leftSample, leftSample, leftSample, left.from.Add(-time.Hour), after, prior},
			"a-backfill-window-shifted-by-a-second":   {leftSample, leftSample, leftSample, left.from.Add(time.Second), after, prior},
			"a-progress-through-of-the-previous-pass": {leftSample, leftSample, leftSample, left.from, left.from, prior},
			"a-progress-through-shifted-by-a-second":  {leftSample, leftSample, leftSample, left.from, after.Add(time.Second), prior},
			"a-before-image-of-the-window's-own-pass": {leftSample, leftSample, leftSample, left.from, after, leftSample},
			"a-before-image-shifted-by-a-second":      {leftSample, leftSample, leftSample, left.from, after, prior.Add(time.Second)},
		} {
			if compare(left, right, p, own(right)).Equal {
				t.Errorf("%s: compared equal", name)
			}
		}
		// A table the case names an earlier pass of its own for, as where the window's pass's write
		// of it was refused, binds its before image through that pass in place of the one "" names.
		if result := compareNamed(left, right, own(left), own(right), func(s side) map[string]*identifierReconcilePass {
			return map[string]*identifierReconcilePass{"": s.pass, "delivery_settings": s.prior}
		}); !result.Equal {
			t.Errorf("a table's own earlier pass did not take the place of the one every other table takes: %v", result.Differences)
		}
		if compareNamed(left, right, own(left), own(right), func(s side) map[string]*identifierReconcilePass {
			return map[string]*identifierReconcilePass{"": s.prior, "delivery_settings": s.pass}
		}).Equal {
			t.Error("a before image compared equal through the pass its table was named for, which did not write it")
		}
	})
}
