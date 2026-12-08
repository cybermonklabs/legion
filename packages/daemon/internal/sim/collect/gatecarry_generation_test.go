package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// acmeOneStatus is an issue.updated event of ACME-1, the seq'th of its log, that sets its status
// at clock on the fixtures' day.
func acmeOneStatus(seq int, clock, status string) string {
	return fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T%sZ","payload":{"key":"ACME-1","project":"ACME","status":%q,"rank":"a0","priority":1,"labels":["legion"],"repo":"acme/repo-1","blocked_by":[],"parent":null,"changed":["status"]}}`, 100+seq, seq, clock, status)
}

// heldRootRetried is ACME-1's events as a root that stood at todo from 07:00, was taken into work
// at 07:20, and was set to todo again at 08:00 while its phase was held: the daemon's retry of a
// held root, which starts no new generation of its tree.
func heldRootRetried() string {
	return "[" + strings.Join([]string{acmeOneStatus(1, "07:00:00", "todo"), acmeOneStatus(2, "07:20:00", "in_progress"),
		acmeOneStatus(3, "08:00:00", "todo")}, ",") + "]"
}

// gateRegistration is a `workflow: design gate registered` line of ACME-1 at clock on the
// fixtures' day, of the design step step under the gated steps spec and criteria.
func gateRegistration(clock, artifact, step string) string {
	return fmt.Sprintf(`{"time":"2001-03-05T%sZ","msg":"workflow: design gate registered","issue":"ACME-1","artifact":%q,"version":1,"open":true,"changes_requested":false,"step":%q,"gated_steps":["spec","criteria"]}`, clock, artifact, step)
}

// dispatchServing stands up a Dispatch that answers ACME-1's events with events and every other
// read as the fixture's own, recording each read with the fixture's, and answers its URL.
func (f *fixture) dispatchServing(t *testing.T, events string) string {
	t.Helper()
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.dispatch.record(r)
		if r.URL.Path == "/api/v1/issues/ACME-1/events" {
			fmt.Fprint(w, events)
			return
		}
		f.serveDispatch(t, w, r)
	}))
	t.Cleanup(dispatch.Close)
	return dispatch.URL
}

func TestCarriedGateStepsBelongToTheRootGenerationAtTheReach(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	events := "[" + strings.Join([]string{acmeOneStatus(1, "07:00:00", "todo"), acmeOneStatus(2, "07:45:00", "backlog"), acmeOneStatus(3, "08:00:00", "todo")}, ",") + "]"
	lines := []string{gateRegistration("07:10:00", "old-spec", "spec"), gateRegistration("07:20:00", "old-criteria", "criteria"), gateRegistration("08:10:00", "new-spec", "spec")}
	cfg := fixture.cfg
	cfg.DispatchURL = fixture.dispatchServing(t, events)
	cfg.GateSteps = []string{"spec", "criteria"}
	cfg.Logs = append(slices.Clone(cfg.Logs), writeInput(t, t.TempDir(), "gates.jsonl", strings.Join(lines, "\n")+"\n"))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	content := readRaw(t, out, raw.RawCarriedGatesFile)
	var kept struct {
		Line json.RawMessage `json:"line"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(content))), &kept); err != nil {
		t.Fatalf("want only current spec registration: %s: %v", content, err)
	}
	if string(kept.Line) != lines[2] {
		t.Errorf("carried an older generation: %s; want %s", kept.Line, lines[2])
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(w.Unreadable, func(in window.UnreadableInput) bool {
		return in.Kind == "gate-history" && in.Subject == "ACME-1" && strings.Contains(in.Detail, "criteria")
	}) {
		t.Errorf("missing current-generation criteria history was not listed: %+v", w.Unreadable)
	}
}

// The daemon's retry of a held root, a todo written over the status of the phase it was held in,
// starts no new generation of the root's tree, so the registration the root made before the retry
// is its generation's still and is carried into the window.
func TestAHeldRootRetriedByTodoBeforeTheReachKeepsItsRegistration(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	registered := gateRegistration("07:30:00", "art-1", "spec")
	source := registered + "\n"
	cfg := fixture.cfg
	cfg.DispatchURL = fixture.dispatchServing(t, heldRootRetried())
	cfg.Logs = append(slices.Clone(cfg.Logs), writeInput(t, t.TempDir(), "gates.jsonl", source))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	checkCarriedGates(t, out, []string{registered}, source)
}

// A directory a collector of an earlier generation rule wrote holds a carried file that rule wrote.
// A refresh of the gathered logs writes that file again under this collector's rule from the
// facts it holds and the facts the files given hold: a registration the earlier rule left out at
// a held root's retry comes back, and every other input of the directory stays as it was, with no
// request for an answer it holds and no merge made again.
func TestARefreshWritesTheCarriedGatesAgainUnderTheGenerationRule(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	lines := []string{gateRegistration("07:30:00", "art-spec", "spec"), gateRegistration("08:10:00", "art-criteria", "criteria")}
	source := strings.Join(lines, "\n") + "\n"
	cfg := fixture.cfg
	cfg.DispatchURL = fixture.dispatchServing(t, heldRootRetried())
	cfg.GateSteps = []string{"spec", "criteria"}
	cfg.Logs = append(slices.Clone(cfg.Logs), writeInput(t, t.TempDir(), "gates.jsonl", source))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	// The file the earlier rule wrote, which fenced the root's generation at the retry and so
	// carried the criteria registration alone.
	sum := sha256.Sum256([]byte(source))
	earlier, err := json.Marshal(raw.CarriedGateLine{SourceSHA256: hex.EncodeToString(sum[:]), Line: json.RawMessage(lines[1])})
	if err != nil {
		t.Fatal(err)
	}
	writeRaw(t, out, raw.RawCarriedGatesFile, append(earlier, '\n'))
	before := rawFiles(t, out)
	cfg.Resume, cfg.RefreshLogs = true, true
	mark, commands := fixture.mark(), len(fixture.gitCommands())
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	checkCarriedGates(t, out, lines, source)
	after := rawFiles(t, out)
	for name, held := range before {
		if name == raw.RawManifestFile || name == collectMarkerFile || name == raw.RawCarriedGatesFile {
			continue
		}
		if !bytes.Equal(held, after[name]) {
			t.Errorf("the refresh changed %s", name)
		}
	}
	for _, sent := range fixture.since(mark) {
		if name := answeredFile(sent); name != "" {
			if _, held := before[name]; held {
				t.Errorf("the refresh read %s again, whose answer the directory holds", name)
			}
		}
	}
	if merges := mergeCommands(fixture.gitCommands()[commands:]); len(merges) > 0 {
		t.Errorf("the refresh made merges again: %v", merges)
	}
}

// A refresh under whose rule no line of the carried file stands writes that file empty: it still
// belongs to the directory. A refresh after it whose files hold no gate fact before the reach
// writes it again, empty, rather than leaving it a file of the directory that no read of this
// collection wrote, which the manifest would not name.
func TestARefreshAfterOneThatFencedEveryCarriedLineKeepsTheEmptyFile(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	registered := gateRegistration("07:30:00", "art-spec", "spec")
	source := registered + "\n"
	cfg := fixture.cfg
	// ACME-1 went back to the backlog and was set to todo again at 08:00: a new generation of its
	// tree, which fences the registration before it.
	cfg.DispatchURL = fixture.dispatchServing(t, "["+strings.Join([]string{acmeOneStatus(1, "07:00:00", "todo"),
		acmeOneStatus(2, "07:45:00", "backlog"), acmeOneStatus(3, "08:00:00", "todo")}, ",")+"]")
	cfg.Logs = append(slices.Clone(cfg.Logs), writeInput(t, t.TempDir(), "gates.jsonl", source))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	// The file an earlier rule wrote, which carried that registration.
	sum := sha256.Sum256([]byte(source))
	earlier, err := json.Marshal(raw.CarriedGateLine{SourceSHA256: hex.EncodeToString(sum[:]), Line: json.RawMessage(registered)})
	if err != nil {
		t.Fatal(err)
	}
	writeRecord(t, out, raw.RawCarriedGatesFile, append(earlier, '\n'))

	cfg.Resume, cfg.RefreshLogs = true, true
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the refresh that fenced every carried line: %v", err)
	}
	if content := readRaw(t, out, raw.RawCarriedGatesFile); len(content) > 0 {
		t.Fatalf("the refresh carried %s; want the file empty, every line of it fenced", content)
	}

	// The files given now hold no gate fact before the reach.
	cfg.Logs = fixture.cfg.Logs
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the refresh after it, given no gate fact before the reach: %v", err)
	}
	if content := readRaw(t, out, raw.RawCarriedGatesFile); len(content) > 0 {
		t.Errorf("the second refresh carried %s; want the file empty still", content)
	}
	if _, err := raw.Build(out, raw.BuildOptions{}); err != nil {
		t.Errorf("the directory the refreshes left builds no window: %v", err)
	}
}
