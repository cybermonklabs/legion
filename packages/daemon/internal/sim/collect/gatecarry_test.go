package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

func gateHistory() []string {
	return []string{
		`{"time":"2001-03-05T07:00:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-old","version":1,"open":true,"policy":"root-issues"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-1","version":2,"open":false,"policy":"root-issues"}`,
		`{"time":"2001-03-05T08:10:00Z","msg":"workflow: design gate opened","issue":"ACME-1","artifact":"art-1","version":2,"event":"approved"}`,
		`{"time":"2001-03-05T08:20:00Z","msg":"workflow: design gate closed","issue":"ACME-1","artifact":"art-1","version":3,"event":"version"}`,
		`{"time":"2001-03-05T08:30:00Z","msg":"workflow: design gate opened","issue":"ACME-1","artifact":"art-1","version":3,"event":"approved"}`,
	}
}

func TestACollectionCarriesGateRegistrationAndItsLaterChanges(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	history := gateHistory()
	// Unrelated pre-reach work and an old boot must never widen the log reach.
	source := strings.Join(append(slices.Clone(history), `{"time":"2001-03-05T07:30:00Z","msg":"legion daemon started","project":"ACME","admissionCap":4}`, `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`), "\n") + "\n"
	exported := writeInput(t, t.TempDir(), "gates.jsonl", source)
	fixture.cfg.Logs = append(fixture.cfg.Logs, exported)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	checkCarriedGates(t, out, history[1:], source)
	content, err := os.ReadFile(filepath.Join(out, raw.RawLogFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range history {
		if bytes.Contains(content, []byte(line)) {
			t.Errorf("pre-reach gate line entered log.jsonl: %s", line)
		}
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, event := range w.Issues["ACME-1"].Gates {
		if event.Kind == "registered" || event.Kind == "opened" || event.Kind == "closed" {
			got = append(got, event.Kind)
		}
	}
	if !slices.Equal(got, []string{"registered", "opened", "closed", "opened"}) {
		t.Errorf("built gate history = %v; want original registration/open/close/open", got)
	}
	if len(w.Boots) != 1 || !w.Boots[0].Started.Equal(at(t, "2001-03-05T09:30:00Z")) || len(w.DownSpans) != 0 {
		t.Errorf("carried gates changed boot accounting: %+v / %+v", w.Boots, w.DownSpans)
	}
}

func TestARefreshAddsCarriedGatesWithoutChangingCachedInputs(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixtureWithoutReads(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	before := rawFiles(t, out)
	unrefreshed, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	history := gateHistory()
	grant := `{"time":"2001-03-05T08:50:00Z","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":[],"passed":[]}`
	source := strings.Join(history, "\n") + "\n" + grant + "\n"
	exported := writeInput(t, t.TempDir(), "gates.jsonl", source)
	cfg := fixture.cfg
	cfg.Logs = append(slices.Clone(cfg.Logs), exported)
	cfg.Resume, cfg.RefreshLogs = true, true
	mark, commands := fixture.mark(), len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	checkCarriedGates(t, out, history[1:], source)
	after := rawFiles(t, out)
	for name, held := range before {
		if name == raw.RawManifestFile || name == collectMarkerFile || name == raw.RawCarriedGatesFile || name == slotCarryPath {
			continue
		}
		if !bytes.Equal(held, after[name]) {
			t.Errorf("refresh changed cached %s", name)
		}
	}
	for _, sent := range fixture.since(mark) {
		if name := answeredFile(sent); name != "" {
			if _, held := before[name]; held {
				t.Errorf("refresh requested cached %s", name)
			}
		}
	}
	if merges := mergeCommands(fixture.gitCommands()[commands:]); len(merges) > 0 {
		t.Errorf("refresh repeated merges: %v", merges)
	}
	refreshed, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requireCarriedSlot(t, refreshed, "ACME-1", "queued_root")
	if !reflect.DeepEqual(unrefreshed.Issues["ACME-1"].Timeline.MergeStateReads, refreshed.Issues["ACME-1"].Timeline.MergeStateReads) {
		t.Error("the carried gates changed the window's reads of a merge state")
	}
	cfg.RefreshLogs = false
	// An ordinary resume takes the carried file as it stands.
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	checkCarriedGates(t, out, history[1:], source)
}

// A collection that stops after it wrote the daemon's log and before it wrote the carried gates
// leaves a directory whose plain resume takes the log it holds: the resume reads the gathered
// lines again, held to their manifests, for the gate facts before the reach, and writes the
// carried file an uninterrupted collection writes.
func TestAResumeAfterAStopBeforeTheCarriedGatesGathersThem(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, resumed := filepath.Join(dirs, "whole"), filepath.Join(dirs, "resumed")
	fixture := newFixture(t, whole)
	cfg := fixture.cfg
	cfg.Logs = append(slices.Clone(cfg.Logs), writeInput(t, t.TempDir(), "gates.jsonl", strings.Join(gateHistory(), "\n")+"\n"))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}

	// The same window into another directory, through a Dispatch that refuses its event log, the
	// first read after the gathered lines: the collection stops with log.jsonl written and the
	// carried gates not.
	var refusing atomic.Bool
	refusing.Store(true)
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.dispatch.record(r)
		if refusing.Load() && r.URL.Path == "/api/v1/events/log" {
			http.Error(w, `{"error":"refused"}`, http.StatusForbidden)
			return
		}
		fixture.serveDispatch(t, w, r)
	}))
	t.Cleanup(dispatch.Close)
	cfg.Out, cfg.DispatchURL = resumed, dispatch.URL
	if _, err := Collect(context.Background(), cfg); err == nil {
		t.Fatal("the collection Dispatch refused ended with no error")
	}
	left := rawFiles(t, resumed)
	if _, held := left[raw.RawLogFile]; !held {
		t.Fatalf("the collection that stopped left no %s; this test means nothing without it", raw.RawLogFile)
	}
	if _, held := left[raw.RawCarriedGatesFile]; held {
		t.Fatalf("the collection that stopped wrote %s; this test means nothing with it", raw.RawCarriedGatesFile)
	}

	refusing.Store(false)
	cfg.Resume = true
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	sameRawDirectories(t, whole, resumed)
}

func checkCarriedGates(t *testing.T, out string, want []string, source string) {
	t.Helper()
	content := readRaw(t, out, raw.RawCarriedGatesFile)
	var got []string
	sum := sha256.Sum256([]byte(source))
	for _, line := range bytes.Split(bytes.TrimSpace(content), []byte("\n")) {
		var kept struct {
			SourceSHA256 string          `json:"sourceSha256"`
			Line         json.RawMessage `json:"line"`
		}
		if err := json.Unmarshal(line, &kept); err != nil {
			t.Fatal(err)
		}
		if kept.SourceSHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("carried source digest = %q; want %x", kept.SourceSHA256, sum)
		}
		got = append(got, string(kept.Line))
	}
	if !slices.Equal(got, want) {
		t.Errorf("carried gate lines = %v; want %v", got, want)
	}
	var marker map[string]json.RawMessage
	decodeRaw(t, readRaw(t, out, collectMarkerFile), &marker)
	if string(marker["carriedGates"]) != `"carried/gates.jsonl"` {
		t.Errorf("collect.json does not name carried gate file: %s", marker["carriedGates"])
	}
}

func TestCarriedGatePayloadBytesSurviveCollectionAndRefresh(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	registered := `{ "time" : "2001-03-05T08:40:00Z", "msg" : "workflow: design gate registered", "issue" : "ACME-1", "artifact" : "art\u002d1", "version" : 1, "open" : true, "changes_requested" : false, "step" : "spec", "gated_steps" : ["spec"] }`
	source := registered + "\n" + `{"time":"2001-03-05T08:59:00Z","msg":"not kept","padding":"` + strings.Repeat("x", 1<<16) + `"}` + "\n"
	fixture.cfg.Logs = append(fixture.cfg.Logs, writeInput(t, t.TempDir(), "spaced-gate.jsonl", source))
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	checkCarriedGates(t, out, []string{registered}, source)
	cfg := fixture.cfg
	cfg.Resume, cfg.RefreshLogs = true, true
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	checkCarriedGates(t, out, []string{registered}, source)
}
