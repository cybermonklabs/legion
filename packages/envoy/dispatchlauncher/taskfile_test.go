package dispatchlauncher

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
)

const startStartedJSON = `{"state":"started","issue":"TASK-12","task_key":"build","attempt":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","launch":1,"binding_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","team_run":"cccccccc-cccc-4ccc-8ccc-cccccccccccc","session":"dddddddd-dddd-4ddd-8ddd-dddddddddddd","at":"2027-01-01T15:00:00Z"}` + "\n"

func startTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func startWrite(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func startRead(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReadStarted(t *testing.T) {
	dir := t.TempDir()
	startWrite(t, dir, "task.json", startStartedJSON)
	want := launcherwire.TaskStarted{
		Issue: "TASK-12", TaskKey: "build", Attempt: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Launch: 1,
		BindingID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", TeamRun: "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
		Session: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", At: startTime(t, "2027-01-01T15:00:00Z"),
	}
	got, err := ReadStarted(dir)
	if err != nil || got != want {
		t.Fatalf("ReadStarted = %#v, %v, want %#v", got, err, want)
	}
}

func TestReadStartedRefusesMissingFailedOrMalformed(t *testing.T) {
	for _, test := range []struct{ name, data, code string }{
		{"missing", "", "TASK_NOT_STARTED"},
		{"failed", `{"state":"failed","reason":"refused","session":"s","at":"2027-01-01T15:00:00Z"}`, "TASK_NOT_STARTED"},
		{"malformed", `{"state":"started"}`, "TASK_FILE_READ_FAILED"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			if test.data != "" {
				startWrite(t, dir, "task.json", test.data)
			}
			got, err := ReadStarted(dir)
			startError(t, err, test.code, 1)
			if got != (launcherwire.TaskStarted{}) {
				t.Errorf("ReadStarted returned %#v on %s", got, test.name)
			}
		})
	}
}

func TestTaskFileReplacesInodeAndKeepsOriginalDescriptor(t *testing.T) {
	dir := t.TempDir()
	startWrite(t, dir, "task.json", startStartedJSON)
	original, err := os.Open(filepath.Join(dir, "task.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	want := launcherwire.TaskFailed{Reason: "request refused", Session: "s", At: startTime(t, "2027-01-01T15:01:00Z")}
	if err := updateTaskFile(dir, func() (launcherwire.TaskState, error) { return want, nil }); err != nil {
		t.Fatal(err)
	}
	got, err := launcherwire.DecodeTaskState([]byte(startRead(t, dir, "task.json")))
	if err != nil || got != want {
		t.Fatalf("task.json = %#v, %v, want %#v", got, err, want)
	}
	buf := make([]byte, len(startStartedJSON))
	if _, err := original.ReadAt(buf, 0); err != nil || string(buf) != startStartedJSON {
		t.Errorf("old descriptor read %q, %v, want the original bytes", buf, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "task.json" {
		t.Errorf("saved directory after replace = %v, %v", entries, err)
	}
}

func TestTaskFileCleansUpAfterFailedRename(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "task.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := updateTaskFile(dir, func() (launcherwire.TaskState, error) {
		return launcherwire.TaskFailed{Reason: "refused", Session: "s", At: startTime(t, "2027-01-01T15:00:00Z")}, nil
	})
	if err == nil {
		t.Error("task state update succeeded when task.json was a directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "task.json" || !entries[0].IsDir() {
		t.Errorf("saved directory after failed rename = %v, %v", entries, err)
	}
}
