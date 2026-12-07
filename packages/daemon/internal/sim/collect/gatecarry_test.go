package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

const carriedGates = "carried/gates.jsonl"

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
	history := gateHistory()
	source := strings.Join(history, "\n") + "\n"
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
		if name == raw.RawManifestFile || name == collectMarkerFile || name == carriedGates {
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
	oldWindow, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.RefreshLogs = false
	// An ordinary resume reuses the carried input too.
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	resumed, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(oldWindow.Issues["ACME-1"].Timeline.MergeStateReads, resumed.Issues["ACME-1"].Timeline.MergeStateReads) {
		t.Error("carried gates changed built git wants on resume")
	}
}

func checkCarriedGates(t *testing.T, out string, want []string, source string) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(out, carriedGates))
	if err != nil {
		t.Fatalf("carried gate input: %v", err)
	}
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
	decodeRaw(t, mustRead(t, filepath.Join(out, collectMarkerFile)), &marker)
	if string(marker["carriedGates"]) != `"carried/gates.jsonl"` {
		t.Errorf("collect.json does not name carried gate file: %s", marker["carriedGates"])
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return content
}
