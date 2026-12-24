package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// fakeGcloud is a gcloud that records each call's arguments and credential, fails the first call
// whose arguments hold $FAKE_FAIL_ONCE, and prints, for a call over the first hour whose filter
// names a read's message, that read's entries file: whole entries, more than the projection asks
// for.
const fakeGcloud = `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_DIR/calls"
printf '%s\n' "$CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE" >> "$FAKE_DIR/credentials"
case "$*" in
  *"$FAKE_FAIL_ONCE"*)
    if [ ! -e "$FAKE_DIR/failed" ]; then : > "$FAKE_DIR/failed"; echo "RESOURCE_EXHAUSTED: quota" >&2; exit 1; fi ;;
esac
case "$*" in
  *'jsonPayload.msg="listener subscribe"'*'timestamp>="2026-12-01T00:00:00Z"'*) cat "$FAKE_DIR/subscribe.json" ;;
  *'jsonPayload.msg="listener unsubscribe"'*'timestamp>="2026-12-01T00:00:00Z"'*) cat "$FAKE_DIR/unsubscribe.json" ;;
  *'jsonPayload.msg="session record lifetime resolved; a session record is dropped this long after its last write"'*'timestamp>="2026-12-01T00:00:00Z"'*) cat "$FAKE_DIR/lifetime.json" ;;
  *) echo "[]" ;;
esac
`

const subscribeEntries = `[
 {"insertId":"i-1","jsonPayload":{"msg":"listener subscribe","session_id":"ses_a","topics":["notifications.github.acme.widgets.>"],"dir":"/home/secret-dir","plugin":"omp"},
  "resource":{"labels":{"namespace_name":"ns-a","container_name":"listener-a","pod_name":"listener-a-7d9-x1","project_id":"example-project"},"type":"k8s_container"},
  "labels":{"k8s-pod/app":"listener"},"timestamp":"2026-12-01T00:10:00.5Z","severity":"INFO"},
 {"insertId":"i-2","jsonPayload":{"msg":"listener subscribe","session_id":"ses_b","topics":[]},
  "resource":{"labels":{"namespace_name":"ns-b","container_name":"listener-b","pod_name":"listener-b-5c4-y2"}},"timestamp":"2026-12-01T00:20:00Z"}
]`

const unsubscribeEntries = `[
 {"jsonPayload":{"msg":"listener unsubscribe","session_id":"ses_a","topics":["notifications.github.acme.widgets.>"]},
  "resource":{"labels":{"namespace_name":"ns-a","container_name":"listener-a","pod_name":"listener-a-7d9-x1"}},"timestamp":"2026-12-01T00:30:00Z"}
]`

const lifetimeEntries = `[
 {"jsonPayload":{"msg":"session record lifetime resolved","lifetime":"secret-lifetime"},
  "resource":{"labels":{"namespace_name":"ns-b","container_name":"listener-b","pod_name":"listener-b-5c4-y2"}},"timestamp":"2026-12-01T00:00:05Z"}
]`

type gcloudRig struct {
	dir    string
	gcloud string
}

func newGcloudRig(t *testing.T) *gcloudRig {
	t.Helper()
	dir := t.TempDir()
	rig := &gcloudRig{dir: dir, gcloud: filepath.Join(dir, "gcloud")}
	for path, data := range map[string]string{
		rig.gcloud:                             fakeGcloud,
		filepath.Join(dir, "subscribe.json"):   subscribeEntries,
		filepath.Join(dir, "unsubscribe.json"): unsubscribeEntries,
		filepath.Join(dir, "lifetime.json"):    lifetimeEntries,
	} {
		if err := os.WriteFile(path, []byte(data), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKE_DIR", dir)
	return rig
}

func (r *gcloudRig) calls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, "calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return slices.Collect(strings.Lines(string(data)))
}

func readFileRows(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The logs command reads each kind of line one span at a time with gcloud logging read, over the
// listener's containers named by namespace and container, keeps of each entry its time,
// namespace, pod and container, the session of a session line and the topics of a subscribe or
// unsubscribe line, calls a failed span again, and on a second run reads no span whose file is
// written.
func TestTheLogReadKeepsTheAgreedFieldsOfEachSpan(t *testing.T) {
	rig := newGcloudRig(t)
	t.Setenv("FAKE_FAIL_ONCE", `jsonPayload.msg="listener subscribe" AND timestamp>="2026-12-01T00:00:00Z"`)
	cfg := logCopy{
		gcloud: rig.gcloud, project: "example-project", credentialFile: "/example/credential.json", out: filepath.Join(rig.dir, "logs"),
		containers: []container{{"ns-a", "listener-a"}, {"ns-b", "listener-b"}},
		reads:      logReads,
		from:       time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), to: time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC),
		split: time.Hour, attempts: 3, retryPause: time.Millisecond,
	}
	if err := copyLogs(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the read: %v", err)
	}

	for name, want := range map[string]string{
		"subscribe-2026-12-01T00-00-00Z.jsonl": `{"timestamp":"2026-12-01T00:10:00.5Z","namespace":"ns-a","pod":"listener-a-7d9-x1","container":"listener-a","session_id":"ses_a","topics":["notifications.github.acme.widgets.>"]}
{"timestamp":"2026-12-01T00:20:00Z","namespace":"ns-b","pod":"listener-b-5c4-y2","container":"listener-b","session_id":"ses_b","topics":[]}
`,
		"unsubscribe-2026-12-01T00-00-00Z.jsonl": `{"timestamp":"2026-12-01T00:30:00Z","namespace":"ns-a","pod":"listener-a-7d9-x1","container":"listener-a","session_id":"ses_a","topics":["notifications.github.acme.widgets.>"]}
`,
		"lifetime-2026-12-01T00-00-00Z.jsonl": `{"timestamp":"2026-12-01T00:00:05Z","namespace":"ns-b","pod":"listener-b-5c4-y2","container":"listener-b"}
`,
		"reaped-2026-12-01T01-00-00Z.jsonl": "",
	} {
		if got := readFileRows(t, filepath.Join(cfg.out, name)); got != want {
			t.Errorf("%s holds\n%s\nwant\n%s", name, got, want)
		}
	}
	files, err := filepath.Glob(filepath.Join(cfg.out, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(logReads)*2 {
		t.Errorf("the read wrote %d files, want one for each read and span: %v", len(files), files)
	}
	for _, file := range files {
		for _, word := range []string{"secret", "insertId", "example-project", "k8s-pod", "severity", "plugin"} {
			if strings.Contains(readFileRows(t, file), word) {
				t.Errorf("%s holds %q, which the read does not keep", file, word)
			}
		}
	}

	calls := rig.calls(t)
	if len(calls) != len(logReads)*2+1 {
		t.Errorf("gcloud was called %d times, want each read's two spans and the failed span again", len(calls))
	}
	for _, part := range []string{
		"logging read ", `resource.type="k8s_container"`, `logName="projects/example-project/logs/stderr"`,
		`((resource.labels.namespace_name="ns-a" AND resource.labels.container_name="listener-a") OR (resource.labels.namespace_name="ns-b" AND resource.labels.container_name="listener-b"))`,
		`jsonPayload.msg="listener subscribe"`, `timestamp>="2026-12-01T00:00:00Z" AND timestamp<"2026-12-01T01:00:00Z"`,
		"--project=example-project", "--order=asc", "--format=" + lineProjection,
	} {
		if !strings.Contains(calls[0], part) {
			t.Errorf("the first call %q lacks %q", calls[0], part)
		}
	}
	credentials := readFileRows(t, filepath.Join(rig.dir, "credentials"))
	for line := range strings.Lines(credentials) {
		if strings.TrimSpace(line) != "/example/credential.json" {
			t.Errorf("a call ran with the credential %q, want the -credential-file", line)
		}
	}

	if err := copyLogs(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the second read: %v", err)
	}
	if again := rig.calls(t); len(again) != len(calls) {
		t.Errorf("the second read called gcloud again for spans already written: %q", again[len(calls):])
	}
}

// A filter's `=` on jsonPayload.msg matches the whole message, so each read names its line's
// message whole, as the listener writes it.
func TestEachLogReadFiltersOnItsWholeMessage(t *testing.T) {
	want := map[string]string{
		"subscribe":         "listener subscribe",
		"unsubscribe":       "listener unsubscribe",
		"reaped":            "session reaper deleted the record of a session that reached the gone horizon with no clean stop",
		"refused-principal": "listener known-session record not written; the record may name another principal",
		"refused-store":     "listener known-session record not written; the registration is refused with the store's answer",
		"lifetime":          "session record lifetime resolved; a session record is dropped this long after its last write",
	}
	if len(logReads) != len(want) {
		t.Fatalf("the logs command makes %d reads, want %d", len(logReads), len(want))
	}
	cfg := logCopy{project: "example-project", containers: []container{{"ns", "listener"}}}
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, read := range logReads {
		if filter := cfg.filter(read, day, day.Add(time.Hour)); !strings.Contains(filter, `jsonPayload.msg="`+want[read.name]+`" AND`) {
			t.Errorf("the %s read's filter %q names no whole message %q", read.name, filter, want[read.name])
		}
	}
}

func TestTheLogsCommandRequiresItsInputs(t *testing.T) {
	var stderr bytes.Buffer
	if code := run(testwait.Context(t), []string{"logs", "-project", "example-project", "-out", t.TempDir()}, io.Discard, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "-containers are required") {
		t.Errorf("a read naming no container exited %d with %q, want 2 naming -containers", code, stderr.String())
	}
	stderr.Reset()
	if code := run(testwait.Context(t), []string{"logs", "-project", "p", "-out", t.TempDir(), "-containers", "no-slash"}, io.Discard, &stderr); code != 2 ||
		!strings.Contains(stderr.String(), "is not <namespace>/<container>") {
		t.Errorf("a container with no namespace exited %d with %q, want 2", code, stderr.String())
	}
}
