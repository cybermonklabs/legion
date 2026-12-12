package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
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

// refreshPod is the UID of ACME-1's pod in the lines these tests gather, by which a launch's
// incarnation names it.
const refreshPod = "00000000-0000-4000-8000-000000000031"

// refreshPodLines is the start of ACME-1's implementer in its pod, as the daemon's standard error
// writes it: the launch, which names the pod by its UID, and the start of the role's process in
// it, which names it by its name. Every collection of these tests gathers them.
var refreshPodLines = []string{
	`{"time":"2001-03-05T10:06:00Z","level":"INFO","msg":"supervise: launched","claim":"legion-acme-acme-1-implementer",` +
		`"generation":1,"incarnation":"` + refreshPod + `/1","resumed":false}`,
	`{"time":"2001-03-05T10:06:00.0001Z","level":"INFO","msg":"supervise: started a role's process in its issue pod",` +
		`"claim":"legion-acme-acme-1-implementer","generation":1,"pod":"legion-acme-acme-1"}`,
}

// refreshIdleRelease is the msg of the outbox's line of the idle release of an issue's pod.
const refreshIdleRelease = "outbox: released the idle pod of an issue, whose workspace held no unpushed commit on a " +
	"working copy or a bookmark and no working-copy change; its roles resume in the same sessions at the next wake"

// refreshTeardown is the teardown of ACME-1's pod at 11:10 as a log export's row holds it, its
// members sorted. The lines gathered for the collection before a refresh lack it.
const refreshTeardown = `{"generation":1,"issue":"ACME-1","level":"INFO","msg":"` + refreshIdleRelease +
	`","time":"2001-03-05T11:10:00Z","tree":"ACME-1"}`

// refreshExport is a log export of ACME-1's pod lines, a Cloud Logging row each, whose payloads'
// members come sorted: the start of its implementer, which the daemon's lines the collection
// gathered hold already, and the teardown, which they lack.
func refreshExport() string {
	row := func(payload, stamp string) string {
		return `{"jsonPayload":` + payload + `,"timestamp":"` + stamp + `"}` + "\n"
	}
	return row(`{"claim":"legion-acme-acme-1-implementer","generation":1,"incarnation":"`+refreshPod+`/1","level":"INFO",`+
		`"msg":"supervise: launched","resumed":false,"time":"2001-03-05T10:06:00Z"}`, "2001-03-05T10:06:00.0003Z") +
		row(`{"claim":"legion-acme-acme-1-implementer","generation":1,"level":"INFO","msg":"supervise: started a role's `+
			`process in its issue pod","pod":"legion-acme-acme-1","time":"2001-03-05T10:06:00.0001Z"}`, "2001-03-05T10:06:00.0004Z") +
		row(refreshTeardown, "2001-03-05T11:10:00.0002Z")
}

// A window collected from lines that lacked the teardown of an issue's pod reads that pod as
// living on past it. A resume with RefreshLogs reads the daemon's lines again from the files
// given now: those the collection read, and a log export, held to its manifest, that holds the
// pod's start again, its members sorted, beside the teardown. The teardown joins the log at its
// moment, a line the files give twice is one line, a pod line the files no longer give leaves
// the log, and every other line of the log stands where it stood, byte for byte; the window
// built from the directory then ends the pod at its teardown. Every answer of Dispatch and GitHub
// and every git verdict the directory held stands as it was: the refresh sends no request for one
// of them and makes no merge, whether the log holds reads of a merge state or the reader builds
// them at the ends of the issue's stretches of work, which no pod line moves.
func TestARefreshOfTheLogsEndsAPodAtTheTeardownTheCollectionLacked(t *testing.T) {
	t.Parallel()
	opened := window.PodSpan{Pod: refreshPod, Start: at(t, "2001-03-05T10:06:00Z")}
	tornDown := func(clock string) []window.PodSpan {
		span := opened
		span.End, span.Released = at(t, "2001-03-05T"+clock+"Z"), true
		return []window.PodSpan{span}
	}
	// teardownThen is a teardown of the pod at 11:40, which a file the collection before the
	// refresh read gave and no file given to the refresh does.
	teardownThen := `{"time":"2001-03-05T11:40:00Z","level":"INFO","msg":"` + refreshIdleRelease +
		`","issue":"ACME-1","tree":"ACME-1","generation":1}`
	for _, row := range []struct {
		name    string
		fixture func(t *testing.T, out string) *fixture
		// then is a line the collection before the refresh gathered that no file given to the
		// refresh holds, "" for none, and before the pods of the window built before the refresh.
		then   string
		before []window.PodSpan
		// teardownAt is the place of the teardown among the lines of the refreshed log: right
		// after the read of #10's merge state at 11:00, or after the issue's move to testing at
		// 10:20.
		teardownAt int
	}{
		{
			name:       "a log that holds reads of a merge state",
			fixture:    newFixture,
			before:     []window.PodSpan{opened},
			teardownAt: 5,
		},
		{
			name:       "a log that holds none, whose reads the reader builds",
			fixture:    newFixtureWithoutReads,
			before:     []window.PodSpan{opened},
			teardownAt: 5,
		},
		{
			name:       "a teardown the collection read at another moment",
			fixture:    newFixture,
			then:       teardownThen,
			before:     tornDown("11:40:00"),
			teardownAt: 5,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := row.fixture(t, out)
			gathered := t.TempDir()
			pods := writeInput(t, gathered, "pods.jsonl", strings.Join(refreshPodLines, "\n")+"\n")
			cfg := fixture.cfg
			cfg.Logs = append(slices.Clone(fixture.cfg.Logs), pods)
			if row.then != "" {
				cfg.Logs = append(cfg.Logs, writeInput(t, gathered, "then.jsonl", row.then+"\n"))
			}
			if _, err := Collect(context.Background(), cfg); err != nil {
				t.Fatalf("the collection: %v", err)
			}
			if got := builtPods(t, out); !reflect.DeepEqual(got, row.before) {
				t.Fatalf("before the refresh ACME-1's pods are\n  %+v\nwant\n  %+v", got, row.before)
			}
			before := rawFiles(t, out)

			exported := t.TempDir()
			export := writeInput(t, exported, "export.jsonl", refreshExport())
			digest := sha256.Sum256([]byte(refreshExport()))
			manifest := writeInput(t, exported, "manifest.sha256", hex.EncodeToString(digest[:])+"  export.jsonl rows=3\n")
			refresh := fixture.cfg
			refresh.Logs = append(slices.Clone(fixture.cfg.Logs), pods, export)
			refresh.Manifests = []string{manifest}
			refresh.Resume, refresh.RefreshLogs = true, true
			mark, commands := fixture.mark(), len(fixture.gitCommands())
			if _, err := Collect(context.Background(), refresh); err != nil {
				t.Fatalf("the refresh: %v", err)
			}
			after := rawFiles(t, out)

			lines := strings.Split(strings.TrimSuffix(string(before[raw.RawLogFile]), "\n"), "\n")
			if row.then != "" {
				lines = slices.DeleteFunc(lines, func(line string) bool { return line == row.then })
			}
			want := strings.Join(slices.Insert(lines, row.teardownAt, refreshTeardown), "\n") + "\n"
			if got := string(after[raw.RawLogFile]); got != want {
				t.Errorf("the refreshed %s is\n%s\nwant\n%s", raw.RawLogFile, got, want)
			}
			if changed := changedFiles(before, after); !slices.Equal(changed,
				[]string{collectMarkerFile, raw.RawLogFile, raw.RawManifestFile}) {
				t.Errorf("the refresh changed %v, want the log, its digest in %s and the files %s names alone",
					changed, raw.RawManifestFile, collectMarkerFile)
			}
			var manifestBefore, manifestAfter raw.RawManifest
			decodeRaw(t, before[raw.RawManifestFile], &manifestBefore)
			decodeRaw(t, after[raw.RawManifestFile], &manifestAfter)
			logDigest := sha256.Sum256(after[raw.RawLogFile])
			manifestBefore.Files[raw.RawLogFile] = hex.EncodeToString(logDigest[:])
			if !reflect.DeepEqual(manifestAfter, manifestBefore) {
				t.Errorf("the refresh wrote the manifest\n  %+v\nwant the one before it with the log's new digest\n  %+v",
					manifestAfter, manifestBefore)
			}
			var markerBefore, markerAfter marker
			decodeRaw(t, before[collectMarkerFile], &markerBefore)
			decodeRaw(t, after[collectMarkerFile], &markerAfter)
			markerBefore.Logs, markerBefore.Manifests = refresh.Logs, refresh.Manifests
			if !reflect.DeepEqual(markerAfter, markerBefore) {
				t.Errorf("the refresh wrote the marker\n  %+v\nwant the one before it with the files given now\n  %+v",
					markerAfter, markerBefore)
			}
			for _, sent := range fixture.since(mark) {
				if name := answeredFile(sent); name != "" {
					if _, held := before[name]; held {
						t.Errorf("the refresh read %s?%s again, whose answer the directory held as %s", sent.path, sent.query, name)
					}
				}
			}
			if merges := mergeCommands(fixture.gitCommands()[commands:]); len(merges) > 0 {
				t.Errorf("the refresh made the merges %v, whose verdicts the directory held", merges)
			}
			if got, want := builtPods(t, out), tornDown("11:10:00"); !reflect.DeepEqual(got, want) {
				t.Errorf("after the refresh ACME-1's pods are\n  %+v\nwant\n  %+v", got, want)
			}
		})
	}
}

// A refresh adds and corrects the lines of a pod's start, teardown or absence, and nothing
// else. The files given to it are refused where their other lines are not the log's (a slot
// released that the log does not hold, the log's own lines they lack, a read of a merge state
// answered otherwise, a launch whose incarnation names another pod), naming such lines and the new
// collection that would take them; where a pod line names an issue no other line names, whose
// events the collection never read; and where a manifest gives a file another sha256. A resume
// that is no refresh is refused those files, as every resume is refused a change of its
// configuration, and a refresh is refused that is no resume, that resumes a directory with no
// marker or no whole log, or that names another record of the provider or another window. Each
// refusal comes before any request, and the directory stays as it stood, its log and its marker
// among it.
func TestARefreshOfTheLogsRefusesWhatIsNoPodLineAndLeavesTheDirectory(t *testing.T) {
	t.Parallel()
	collected := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, collected)
	podLines := strings.Join(refreshPodLines, "\n") + "\n"
	pods := writeInput(t, t.TempDir(), "pods.jsonl", podLines)
	cfg := fixture.cfg
	cfg.Logs = append(slices.Clone(fixture.cfg.Logs), pods)
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}

	daemonLog, err := os.ReadFile(fixture.cfg.Logs[0])
	if err != nil {
		t.Fatal(err)
	}
	read10 := `"mergeable":"MERGEABLE","mergeState":"clean","readAt":"2001-03-05T11:00:00Z"`
	if !strings.Contains(string(daemonLog), read10) {
		t.Fatalf("the daemon's lines hold no read of #10's merge state answered %s, so this test means nothing", read10)
	}
	answeredOtherwise := writeInput(t, t.TempDir(), "daemon.jsonl", strings.Replace(string(daemonLog), read10,
		`"mergeable":"CONFLICTING","mergeState":"dirty","readAt":"2001-03-05T11:00:00Z"`, 1))
	released := writeInput(t, t.TempDir(), "released.jsonl",
		`{"time":"2001-03-05T11:50:00Z","level":"INFO","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`+"\n")
	movedPod := writeInput(t, t.TempDir(), "pods.jsonl",
		strings.Replace(podLines, refreshPod, "00000000-0000-4000-8000-000000000032", 1))
	unnamed := writeInput(t, t.TempDir(), "teardown.jsonl", `{"time":"2001-03-05T11:20:00Z","level":"INFO","msg":"`+
		refreshIdleRelease+`","issue":"ACME-9","tree":"ACME-9","generation":1}`+"\n")
	exported := t.TempDir()
	export := writeInput(t, exported, "export.jsonl", refreshExport())
	wrongDigest := writeInput(t, exported, "manifest.sha256", strings.Repeat("0", 64)+"  export.jsonl rows=3\n")
	provider, err := os.ReadFile(fixture.cfg.Provider)
	if err != nil {
		t.Fatal(err)
	}
	otherProvider := writeInput(t, t.TempDir(), "provider.jsonl", string(provider))
	notResumed := filepath.Join(t.TempDir(), "raw")

	// The rows read one pair of fake servers, whose requests each row counts from its own mark,
	// so they run one after another.
	for _, row := range []struct {
		name    string
		change  func(cfg *Config)
		prepare func(t *testing.T, dir string)
		says    []string
	}{
		{
			name:   "a slot released that the log does not hold",
			change: func(cfg *Config) { cfg.Logs = append(cfg.Logs, released) },
			says:   []string{`"admission: slot released" at 2001-03-05T11:50:00Z`, "--verdicts-from"},
		},
		{
			name:   "the files given without those of the daemon's lines the log holds",
			change: func(cfg *Config) { cfg.Logs = []string{pods, export} },
			says:   []string{`"legion daemon started" at 2001-03-05T09:30:00Z`, "--verdicts-from"},
		},
		{
			name:   "a read of a merge state answered otherwise",
			change: func(cfg *Config) { cfg.Logs = []string{answeredOtherwise, pods} },
			says: []string{`"workflow: GitHub's merge state of a pull request was read" at 2001-03-05T11:00:00Z`,
				"--verdicts-from"},
		},
		{
			name:   "a launch whose incarnation names another pod",
			change: func(cfg *Config) { cfg.Logs = []string{fixture.cfg.Logs[0], movedPod} },
			says:   []string{`"supervise: launched" at 2001-03-05T10:06:00Z`, "--verdicts-from"},
		},
		{
			name:   "a teardown of an issue no other line names",
			change: func(cfg *Config) { cfg.Logs = append(cfg.Logs, unnamed) },
			says:   []string{"ACME-9", "--verdicts-from"},
		},
		{
			name: "a file its manifest gives another sha256",
			change: func(cfg *Config) {
				cfg.Logs, cfg.Manifests = append(cfg.Logs, export), []string{wrongDigest}
			},
			says: []string{"did not arrive whole"},
		},
		{
			name: "the files of a refresh given to a resume that is no refresh",
			change: func(cfg *Config) {
				cfg.Logs, cfg.RefreshLogs = append(cfg.Logs, export), false
			},
			says: []string{"logs ("},
		},
		{
			name:   "a refresh that is no resume",
			change: func(cfg *Config) { cfg.Out, cfg.Resume = notResumed, false },
			says:   []string{"--resume"},
		},
		{
			name:    "a directory with no marker",
			prepare: func(t *testing.T, dir string) { removeRaw(t, dir, collectMarkerFile) },
			change:  func(*Config) {},
			says:    []string{"holds no " + collectMarkerFile},
		},
		{
			name:    "a directory with no whole log",
			prepare: func(t *testing.T, dir string) { removeRaw(t, dir, raw.RawLogFile) },
			change:  func(*Config) {},
			says:    []string{"holds no whole " + raw.RawLogFile},
		},
		{
			name:   "another record of the provider",
			change: func(cfg *Config) { cfg.Provider = otherProvider },
			says:   []string{"provider ("},
		},
		{
			name:   "another window",
			change: func(cfg *Config) { cfg.To = cfg.To.Add(time.Hour) },
			says:   []string{"to ("},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "raw")
			copyRawDir(t, collected, dir)
			if row.prepare != nil {
				row.prepare(t, dir)
			}
			held := rawFiles(t, dir)
			refresh := cfg
			refresh.Logs = slices.Clone(cfg.Logs)
			refresh.Out, refresh.Resume, refresh.RefreshLogs = dir, true, true
			row.change(&refresh)
			mark := fixture.mark()
			_, err := Collect(context.Background(), refresh)
			if err == nil {
				t.Fatal("the refresh ran, and it is one to refuse")
			}
			for _, says := range row.says {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the refresh was refused with\n%v\nwant %q in it", err, says)
				}
			}
			for _, sent := range fixture.since(mark) {
				t.Errorf("the refused refresh sent %s %s?%s", sent.method, sent.path, sent.query)
			}
			if changed := changedFiles(held, rawFiles(t, dir)); len(changed) > 0 {
				t.Errorf("the refused refresh changed %v of the directory", changed)
			}
			if refresh.Out != dir {
				if _, err := os.Stat(refresh.Out); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the refused refresh made %s (%v)", refresh.Out, err)
				}
			}
		})
	}
}

// The collector keeps no `workflow: a closed tree's member joined a live tree` line: raw's
// ParseLogLine reads it as nil, and only the reader's own read of log.jsonl reads it. A gathered
// file that holds one collects the log the collection holds without it, and a refresh of the logs
// given that file leaves the log as it stands.
func TestAClosedTreesMemberLineChangesNoCollectedLog(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	log := readRaw(t, out, raw.RawLogFile)
	member := writeInput(t, t.TempDir(), "member.jsonl", `{"time":"2001-03-05T10:05:00Z","level":"INFO",`+
		`"msg":"workflow: a closed tree's member joined a live tree","issue":"ACME-1","tree":"ACME-9","from":"ACME-3","generation":2}`+"\n")
	logs := append(slices.Clone(fixture.cfg.Logs), member)

	fresh := fixture.cfg
	fresh.Out, fresh.Logs = filepath.Join(t.TempDir(), "raw"), logs
	if _, err := Collect(context.Background(), fresh); err != nil {
		t.Fatalf("the collection given the member's line: %v", err)
	}
	if got := readRaw(t, fresh.Out, raw.RawLogFile); !bytes.Equal(got, log) {
		t.Errorf("the collection given the member's line wrote %s\n%s\nwant\n%s", raw.RawLogFile, got, log)
	}

	refresh := fixture.cfg
	refresh.Logs = logs
	refresh.Resume, refresh.RefreshLogs = true, true
	if _, err := Collect(context.Background(), refresh); err != nil {
		t.Fatalf("the refresh given the member's line: %v", err)
	}
	if got := readRaw(t, out, raw.RawLogFile); !bytes.Equal(got, log) {
		t.Errorf("the refresh given the member's line wrote %s\n%s\nwant\n%s", raw.RawLogFile, got, log)
	}
}

// writeInput writes one file an operator gathered into dir, and answers its path.
func writeInput(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// builtPods is the lifetimes of ACME-1's pods in the window built from the raw directory.
func builtPods(t *testing.T, dir string) []window.PodSpan {
	t.Helper()
	w, err := raw.Build(dir, raw.BuildOptions{})
	if err != nil {
		t.Fatalf("raw.Build of %s: %v", dir, err)
	}
	issue := w.Issues["ACME-1"]
	if issue == nil {
		t.Fatalf("the window built from %s holds no ACME-1; it holds %v", dir, issueKeys(w))
	}
	return issue.Timeline.Pods
}

// changedFiles is each file of a raw directory whose bytes two readings of it differ in, or that
// one of them holds and the other does not, sorted.
func changedFiles(before, after map[string][]byte) []string {
	var changed []string
	for name, content := range before {
		if held, there := after[name]; !there || !bytes.Equal(held, content) {
			changed = append(changed, name)
		}
	}
	for name := range after {
		if _, there := before[name]; !there {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	return changed
}

// decodeRaw reads one JSON file of a raw directory into into.
func decodeRaw(t *testing.T, content []byte, into any) {
	t.Helper()
	if err := json.Unmarshal(content, into); err != nil {
		t.Fatalf("decode %s: %v", excerpt(content), err)
	}
}
