package shimwire

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// This is the deployed launcher_start shape before readiness. decodeInto is the old decoder's
// actual unknown-member behavior; the test does not replace it with a stricter test decoder.
type olderReadinessStart struct {
	ID               string                    `json:"id"`
	Generation       uint64                    `json:"generation"`
	Argv             []string                  `json:"argv"`
	Env              []string                  `json:"env"`
	Files            map[string]string         `json:"files,omitempty"`
	ResumeFile       string                    `json:"resumeFile,omitempty"`
	ResumeSession    string                    `json:"resumeSession,omitempty"`
	AgentExecutable  string                    `json:"agentExecutable,omitempty"`
	GitHubCredential *LauncherGitHubCredential `json:"gitHubCredential,omitempty"`
}

func (olderReadinessStart) FrameType() string { return TypeLauncherStart }

func TestAnOlderLauncherDecodesAStartWithAPublicReadiness(t *testing.T) {
	base := LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"omp"}, Env: []string{"A=B"}, Files: map[string]string{"LEGION_BOOT_TOKEN": "one"}}
	old := olderReadinessStart{ID: base.ID, Generation: base.Generation, Argv: base.Argv, Env: base.Env, Files: base.Files}
	before, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	oldBytes, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, oldBytes) {
		t.Fatalf("start without readiness changed old bytes:\n%s\n%s", before, oldBytes)
	}
	for _, private := range []bool{false, true} {
		start := base
		if private {
			start.PrivateReadiness = &PrivateReadiness{State: "private"}
		} else {
			start.PublicReadiness = new(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
		}
		line, err := json.Marshal(start)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := decodeInto[olderReadinessStart](line)
		if err != nil || !reflect.DeepEqual(decoded, old) {
			t.Fatalf("old launcher read of %s = %#v, %v; want %#v", line, decoded, err, old)
		}
	}
}
