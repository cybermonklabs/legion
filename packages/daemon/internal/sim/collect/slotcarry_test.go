package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Literal paths and existing reader types keep these collect+Build regressions compilable on
// the source before slot carry existed. Their failure there must be missing behavior, not APIs.
const slotCarryPath = "carried/slots.jsonl"

func slotlessDaemonInput(t *testing.T, fixture *fixture) string {
	t.Helper()
	var kept []string
	for _, line := range strings.Split(strings.TrimSpace(fixture.daemonLog()), "\n") {
		parsed, err := raw.ParseLogLine([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		switch parsed.(type) {
		case raw.SlotTaken, raw.SlotReleased, raw.PassMovedSlots:
			continue
		}
		kept = append(kept, line)
	}
	return writeInput(t, t.TempDir(), "daemon.jsonl", strings.Join(kept, "\n")+"\n")
}

func requireCarriedSlot(t *testing.T, w window.Window, key, kind string) {
	t.Helper()
	iss := w.Issues[key]
	if iss == nil {
		t.Fatalf("built window has no issue %s", key)
	}
	if len(iss.Timeline.Slots) == 0 {
		t.Fatalf("%s has no carried holding at From: %+v", key, iss.Timeline.Slots)
	}
	held := iss.Timeline.Slots[0]
	if !held.Start.Equal(w.From.Add(-time.Duration(w.Before))) || !held.Before || held.Inferred || held.Kind != kind ||
		!held.Start.Before(w.From) || !held.End.IsZero() && !held.End.After(w.From) {
		t.Errorf("%s carried holding = %+v; want an actual %q holding from reach through From, Before=true", key, held, kind)
	}
}

func TestACollectionCarriesAnOutstandingGrantWithoutAnInReachSlotLine(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	fixture.cfg.Logs = []string{slotlessDaemonInput(t, fixture)}
	grant := `{ "time" : "2001-03-05T08:40:00Z", "msg" : "admission: a pass moved slots", "slots":1, "cap":71, "given":[{"issue":"ACME-1","kind":"waiting\u005fon_issue"}], "passed":[], "taken":[] }`
	// This later scanner read also belongs to the source digest, but to neither carried state
	// nor log.jsonl. Keeping the scanner's buffer instead of owning the grant corrupts its bytes.
	source := grant + "\n" + `{"time":"2001-03-05T08:59:00Z","msg":"not kept","padding":"` + strings.Repeat("x", 1<<16) + `"}` + "\n"
	fixture.cfg.Logs = append(fixture.cfg.Logs, writeInput(t, t.TempDir(), "grant.jsonl", source))
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requireCarriedSlot(t, w, "ACME-1", "waiting_on_issue")
	var record struct {
		Issues       []string        `json:"issues"`
		SourceSHA256 string          `json:"sourceSha256"`
		Line         json.RawMessage `json:"line"`
	}
	content := readRaw(t, out, slotCarryPath)
	if err := json.Unmarshal(bytes.TrimSpace(content), &record); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(source))
	if !slices.Equal(record.Issues, []string{"ACME-1"}) || string(record.Line) != grant || record.SourceSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("carried grant = %s; want ACME-1, the exact spaced/escaped payload and complete source sha256 %x", content, sum)
	}
	if bytes.Contains(readRaw(t, out, raw.RawLogFile), []byte(grant)) {
		t.Error("the pre-reach grant entered log.jsonl")
	}
	var marker map[string]json.RawMessage
	decodeRaw(t, readRaw(t, out, collectMarkerFile), &marker)
	if string(marker["carriedSlots"]) != `"carried/slots.jsonl"` || w.RawFiles[slotCarryPath] == "" {
		t.Error("marker or manifest does not own the slot carry")
	}
}

func TestAClosedPreReachSlotSpanDoesNotCarryOrClearAnotherIssue(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	fixture.cfg.Logs = []string{slotlessDaemonInput(t, fixture)}
	// The newer release is visited first. An older grant visited later must not resurrect it.
	released := `{"time":"2001-03-05T08:50:00Z","msg":"admission: slot released","issue":"ACME-1","slots":1,"cap":4}`
	granted := `{"time":"2001-03-05T08:40:00Z","msg":"admission: a pass moved slots","slots":2,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"},{"issue":"OTHERA-1","kind":"returning"}],"taken":[],"passed":[]}`
	fixture.cfg.Logs = append(fixture.cfg.Logs,
		writeInput(t, t.TempDir(), "newer.jsonl", released+"\n"),
		writeInput(t, t.TempDir(), "older.jsonl", granted+"\n"))
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.Issues["ACME-1"].Timeline.Slots; len(got) != 0 {
		t.Errorf("the closed pre-reach span carried a holding: %+v", got)
	}
	requireCarriedSlot(t, w, "OTHERA-1", "returning")
	var record struct {
		Issues []string `json:"issues"`
	}
	decodeRaw(t, bytes.TrimSpace(readRaw(t, out, slotCarryPath)), &record)
	if !slices.Equal(record.Issues, []string{"OTHERA-1"}) {
		t.Errorf("selected pass grants = %v; want only OTHERA-1, not the whole pass", record.Issues)
	}
}

func TestCarriedSlotsPreserveCapsPartsBootsAndKeptLogBytes(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	control, carried := filepath.Join(dirs, "control"), filepath.Join(dirs, "carried")
	fixture := newFixture(t, control)
	fixture.cfg.Logs = []string{slotlessDaemonInput(t, fixture)}
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	before, err := raw.Build(control, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Issues["ACME-1"].Timeline.Slots) != 0 {
		t.Fatal("the control already holds a slot; dropping the carry would not distinguish it")
	}
	cfg := fixture.cfg
	cfg.Out = carried
	cfg.Logs = append(slices.Clone(cfg.Logs), writeInput(t, t.TempDir(), "earlier.jsonl",
		`{"time":"2001-03-05T08:00:00Z","msg":"legion daemon started","project":"ACME","admissionCap":999}`+"\n"+
			`{"time":"2001-03-05T08:40:00Z","msg":"admission: a pass moved slots","slots":1,"cap":999,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":[],"passed":[]}`+"\n"))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	after, err := raw.Build(carried, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requireCarriedSlot(t, after, "ACME-1", "queued_root")
	if !reflect.DeepEqual(before.Caps, after.Caps) || !reflect.DeepEqual(before.Parts, after.Parts) ||
		!reflect.DeepEqual(before.Boots, after.Boots) || !reflect.DeepEqual(before.DownSpans, after.DownSpans) {
		t.Errorf("carry changed caps/parts/boots/down spans: before %+v/%+v/%+v/%+v; after %+v/%+v/%+v/%+v",
			before.Caps, before.Parts, before.Boots, before.DownSpans, after.Caps, after.Parts, after.Boots, after.DownSpans)
	}
	if !bytes.Equal(readRaw(t, control, raw.RawLogFile), readRaw(t, carried, raw.RawLogFile)) {
		t.Error("carrying a slot changed the kept log bytes or message types")
	}
}

func TestACollectionCarriesEachSurvivingIssueOfAPass(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	fixture.cfg.Logs = []string{slotlessDaemonInput(t, fixture)}
	// Releases precede grants within a pass, even for the same issue. Passed is not a grant.
	grant := `{"time":"2001-03-05T08:40:00Z","msg":"admission: a pass moved slots","slots":3,"cap":4,"taken":[{"issue":"ACME-1","reason":"root_readmitted"}],"given":[{"issue":"ACME-1","kind":"returning"},{"issue":"OTHERA-1","kind":"waiting_on_issue"},{"issue":"ACME-99","kind":"queued_root"}],"passed":[{"issue":"ACME-98","kind":"queued_root","place":4,"reason":"cap"}]}`
	fixture.cfg.Logs = append(fixture.cfg.Logs, writeInput(t, t.TempDir(), "pass.jsonl", grant+"\n"))
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requireCarriedSlot(t, w, "ACME-1", "returning")
	requireCarriedSlot(t, w, "OTHERA-1", "waiting_on_issue")
	content := readRaw(t, out, slotCarryPath)
	if bytes.Count(content, []byte(`"sourceSha256"`)) != 1 {
		t.Errorf("a shared pass payload was stored more than once: %s", content)
	}
	for _, key := range []string{"ACME-98", "ACME-99"} {
		if w.Issues[key] != nil {
			t.Errorf("carry invented an issue absent from ordinary inputs: %s", key)
		}
	}
	if !slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
		return input.Kind == "unplaced-slot" && input.Subject == "ACME-99" && strings.Contains(input.Reason, "source sha256")
	}) {
		t.Errorf("no unplaceable grant evidence for ACME-99: %+v", w.Unreadable)
	}
	if slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool { return input.Subject == "ACME-98" }) {
		t.Error("a Passed candidate became carried holding evidence")
	}
}

func TestAResumeRecoversAMissingSlotCarryWithoutRewritingGateCarry(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, resumed := filepath.Join(dirs, "whole"), filepath.Join(dirs, "resumed")
	fixture := newFixture(t, whole)
	fixture.cfg.Logs = append(fixture.cfg.Logs, writeInput(t, t.TempDir(), "gates.jsonl", strings.Join(gateHistory(), "\n")+"\n"))
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	copyRawDir(t, whole, resumed)
	if err := os.Remove(filepath.Join(resumed, slotCarryPath)); err != nil {
		t.Fatal(err)
	}
	cfg := fixture.cfg
	cfg.Out, cfg.Resume = resumed, true
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	sameRawDirectories(t, whole, resumed)
}

func TestARefreshRecomputesSlotsAndKeepsAnEmptyCarryOwned(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	plain := slotlessDaemonInput(t, fixture)
	grant := writeInput(t, t.TempDir(), "grant.jsonl", `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`+"\n")
	fixture.cfg.Logs = []string{plain, grant}
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requireCarriedSlot(t, w, "ACME-1", "")
	cfg := fixture.cfg
	cfg.Resume, cfg.RefreshLogs = true, true
	cfg.Logs = append(slices.Clone(cfg.Logs), writeInput(t, t.TempDir(), "release.jsonl", `{"time":"2001-03-05T08:50:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`+"\n"))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Logs = []string{plain}
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if content := readRaw(t, out, slotCarryPath); len(content) != 0 {
		t.Errorf("a closed or absent grant survived recomputation: %s", content)
	}
	w, err = raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.Issues["ACME-1"].Timeline.Slots; len(got) != 0 {
		t.Errorf("a closed grant still seeds slots: %+v", got)
	}
}

func TestACollectionChecksTheWholeSourceBeforePublishingSlotCarry(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	grant := `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}` + "\n"
	dir := t.TempDir()
	file := writeInput(t, dir, "grant.jsonl", grant+`{"time":"2001-03-05T08:59:00Z","msg":"the source continues after the grant"}`+"\n")
	sum := sha256.Sum256([]byte(grant))
	fixture.cfg.Logs = []string{slotlessDaemonInput(t, fixture), file}
	fixture.cfg.Manifests = []string{writeInput(t, dir, "manifest.sha256", fmt.Sprintf("%x  grant.jsonl\n", sum))}
	mark := fixture.mark()
	if _, err := Collect(context.Background(), fixture.cfg); err == nil || !strings.Contains(err.Error(), "did not arrive whole") {
		t.Fatalf("collection = %v; want complete-source digest refusal", err)
	}
	if _, present := rawFiles(t, out)[slotCarryPath]; present {
		t.Error("a source that failed its digest published slot carry")
	}
	if reads := fixture.since(mark); len(reads) != 0 {
		t.Errorf("a source that failed its digest reached remote reads: %+v", reads)
	}
}

func TestPreReachSlotsUseTheLatestGrantAndStableEqualTimeOrder(t *testing.T) {
	t.Parallel()
	grant := `{"time":"2001-03-05T08:40:00Z","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"returning"}],"taken":[],"passed":[]}`
	release := `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`
	for _, row := range []struct {
		name  string
		lines []string
		held  bool
		again []string
	}{
		{"grant then release", []string{grant, release}, false, nil},
		{"release then grant", []string{release, grant}, true, nil},
		{"repeated grant after release", []string{grant, release}, false, []string{grant}},
		{"repeated release after grant", []string{release, grant}, true, []string{release}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := newFixture(t, out)
			// This older grant is visited last and must neither resurrect the closed span nor
			// replace the later grant's kind. Equal-time moves follow their stable log order.
			older := `{"time":"2001-03-05T08:00:00Z","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":[],"passed":[]}`
			fixture.cfg.Logs = []string{slotlessDaemonInput(t, fixture),
				writeInput(t, t.TempDir(), "latest.jsonl", strings.Join(row.lines, "\n")+"\n"),
				writeInput(t, t.TempDir(), "older.jsonl", older+"\n")}
			if len(row.again) > 0 {
				fixture.cfg.Logs = append(fixture.cfg.Logs, writeInput(t, t.TempDir(), "duplicate.jsonl", strings.Join(row.again, "\n")+"\n"))
			}
			if _, err := Collect(context.Background(), fixture.cfg); err != nil {
				t.Fatal(err)
			}
			w, err := raw.Build(out, raw.BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if row.held {
				requireCarriedSlot(t, w, "ACME-1", "returning")
			} else if got := w.Issues["ACME-1"].Timeline.Slots; len(got) != 0 {
				t.Errorf("equal-time release did not close the grant: %+v", got)
			}
		})
	}
}

// preReachPass is a pass that gives ACME-1 a slot before the reach, written at clock under the
// observation id obs-1.
func preReachPass(clock string) string {
	return `{"time":"2001-03-05T` + clock + `Z","msg":"admission: a pass moved slots","observation":"obs-1","slots":1,"cap":4,` +
		`"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":[],"passed":[]}`
}

// A pass the daemon wrote again after a stop, under the observation id of its first line, is that
// pass and no later grant: written after a release of the slot it gave, it does not carry the slot
// the release closed.
func TestAPreReachRepeatOfAPassCarriesNoSlot(t *testing.T) {
	t.Parallel()
	released := `{"time":"2001-03-05T08:50:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	fixture.cfg.Logs = []string{slotlessDaemonInput(t, fixture),
		writeInput(t, t.TempDir(), "pre-reach.jsonl", strings.Join([]string{preReachPass("08:40:00"), released, preReachPass("08:55:00")}, "\n")+"\n")}
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.Issues["ACME-1"].Timeline.Slots; len(got) != 0 {
		t.Errorf("the repeat of the released pass carried a holding: %+v", got)
	}
	if carried := bytes.TrimSpace(rawFiles(t, out)[slotCarryPath]); len(carried) != 0 {
		t.Errorf("the slot carry holds %s; want no grant", carried)
	}
}

// The first line a collection reads of an observation stands for it only where the gathered files
// give its lines in the order the daemon wrote them: a later line read before the first refuses
// the collection, naming both, rather than carrying the later line's grant.
func TestAPreReachRepeatReadBeforeItsFirstLineIsRefused(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	dir := t.TempDir()
	fixture.cfg.Logs = []string{slotlessDaemonInput(t, fixture),
		writeInput(t, dir, "a.jsonl", preReachPass("08:55:00")+"\n"), writeInput(t, dir, "b.jsonl", preReachPass("08:40:00")+"\n")}
	_, err := Collect(context.Background(), fixture.cfg)
	if err == nil {
		t.Fatal("Collect carried the pass's later line, read before its first")
	}
	for _, part := range []string{"out of the order the daemon wrote it", "a.jsonl line", "b.jsonl line"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("Collect refused with %q, which does not name %q", err, part)
		}
	}
}

func TestCarriedSlotPayloadBytesSurviveAMultilineGatheredArray(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	grant := "{\n  \"time\": \"2001-03-05T08:40:00Z\",\n  \"msg\": \"admission: a pass moved slots\",\n  \"slots\": 1, \"cap\": 4,\n  \"given\": [{\"issue\":\"ACME-1\", \"kind\":\"returning\"}],\n  \"taken\": [], \"passed\": []\n}"
	registered := "{\n  \"time\": \"2001-03-05T08:30:00Z\",\n  \"msg\": \"workflow: design gate registered\",\n  \"issue\": \"ACME-1\", \"artifact\": \"art-1\", \"version\": 1, \"open\": true, \"policy\": \"root-issues\"\n}"
	source := "[\n" + grant + ",\n" + registered + "\n]\n"
	fixture.cfg.Logs = []string{slotlessDaemonInput(t, fixture), writeInput(t, t.TempDir(), "grant.json", source)}
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	content := readRaw(t, out, slotCarryPath)
	if bytes.Count(content, []byte("\n")) != 1 {
		t.Errorf("a multiline payload broke its JSONL record: %q", content)
	}
	var record struct {
		SourceSHA256 string `json:"sourceSha256"`
		Line         string `json:"line"`
	}
	decodeRaw(t, content, &record)
	sum := sha256.Sum256([]byte(source))
	if record.Line != grant || record.SourceSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("multiline payload or complete source digest changed: %+v", record)
	}
	gates := readRaw(t, out, raw.RawCarriedGatesFile)
	decodeRaw(t, gates, &record)
	if record.Line != registered || record.SourceSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("multiline gate payload or complete source digest changed: %+v", record)
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requireCarriedSlot(t, w, "ACME-1", "returning")
	cfg := fixture.cfg
	cfg.Resume, cfg.RefreshLogs = true, true
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content, readRaw(t, out, slotCarryPath)) || !bytes.Equal(gates, readRaw(t, out, raw.RawCarriedGatesFile)) {
		t.Error("refresh changed exact multiline payload bytes or their source digests")
	}
	w, err = raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requireCarriedSlot(t, w, "ACME-1", "returning")
}
