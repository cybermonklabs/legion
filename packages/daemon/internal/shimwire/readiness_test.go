package shimwire

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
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
	for _, proof := range []string{"none", "public", "private"} {
		start := base
		switch proof {
		case "private":
			start.PrivateReadiness = &PrivateReadiness{State: "private"}
		case "public":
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

func TestAStartsPrivateReadinessNamesAClosingOrPrivateState(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	start := LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"omp"}}
	for _, readiness := range []PrivateReadiness{{State: "closing", ClosingSince: &since}, {State: "private"}, {State: "private", ClosingSince: &since}} {
		start.PrivateReadiness = &readiness
		if err := start.Validate(); err != nil {
			t.Errorf("privateReadiness %+v: Validate = %v, want nil", readiness, err)
		}
	}
	for _, readiness := range []PrivateReadiness{{}, {State: "public", ClosingSince: &since}, {State: "Closing", ClosingSince: &since}, {State: "closing"}, {State: "closing", ClosingSince: &time.Time{}}} {
		start.PrivateReadiness = &readiness
		if err := start.Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "privateReadiness") {
			t.Errorf("privateReadiness %+v: Validate = %v, want ErrMalformedFrame naming privateReadiness", readiness, err)
		}
	}
}
