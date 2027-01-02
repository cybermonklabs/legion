package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestTheEngineOfAFileThatNamesNoHookRunsNone(t *testing.T) {
	t.Parallel()
	const words = "Say what is in your way."
	for _, tc := range []struct {
		name, hooks string
		want        []string
	}{
		{name: "no hooks key"},
		{name: "a hooks key with no value", hooks: "hooks:\n"},
		{
			name:  "a file that names a hook, the control that the engine runs what the file names",
			hooks: "hooks:\n  - name: work-back\n    on: work_back\n    every: 5\n    roles: [implementer, tester, reviewer]\n    prompt: " + words + "\n",
			want:  []string{"work-back"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "legion.yaml")
			if err := os.WriteFile(path, []byte(stateGoldenSettingsFile+tc.hooks), 0o600); err != nil {
				t.Fatalf("write legion.yaml: %v", err)
			}
			cfg, err := config.Load(path, func(string) string { return "" })
			if err != nil {
				t.Fatalf("load legion.yaml: %v", err)
			}
			running := engineConfig(cfg, "", nil).Hooks
			names := []string{}
			for _, hook := range running {
				names = append(names, hook.Name)
			}
			if !slices.Equal(names, tc.want) {
				t.Fatalf("the engine of a file with %s runs hooks %v, want %v: the daemon runs only the hooks the file names", tc.name, names, tc.want)
			}
			if len(running) == 1 && (running[0].Prompt != words || running[0].Every != 5 || len(running[0].Roles) != 3) {
				t.Fatalf("the engine runs hook %+v, want the file's words %q every 5 moves back to three roles", running[0], words)
			}
		})
	}
}
