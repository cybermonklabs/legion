package sandbox

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAPromptOver131072BytesLaunchesInAPodAsAPath(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	const size = 200_000
	line, last := "A line of the role's prompt, which grows with the deployment's instructions.\n", "The prompt's own last line."
	text := strings.Repeat(line, size/len(line)+1)[:size-len(last)-1] + "\n" + last
	rolePrompt := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(rolePrompt, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		spec runtime.SpawnSpec
	}{
		{"an Oh My Pi role", workerSpec(t)},
		{"a Claude Code role", claudeWorkerSpec(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := tc.spec
			spec.Prompt = runtime.PromptParts{RolePromptPaths: []string{rolePrompt}}
			l, err := r.prepare(spec)
			if err != nil {
				t.Fatalf("prepare refused a launch whose system prompt is %d bytes: %v", len(text), err)
			}
			start := launcherCommand(l, r)
			for i, arg := range start.Argv {
				if len(arg) > 4096 {
					t.Errorf("word %d of the start command's argv is %d bytes, want none over 4096: %.80q", i, len(arg), arg)
				}
			}
			path := start.Agent.RoleTextFile
			if dir := generationDir(spec.Generation); !filepath.IsAbs(path) || filepath.Dir(path) != dir {
				t.Errorf("the order names the role text %q, want an absolute path of the generation's own directory %s", path, dir)
			}
			carried, ok := start.Files[filepath.Base(path)]
			switch {
			case !ok:
				t.Errorf("the start command carries the files %v, want %s among them, the role text of its order",
					slices.Sorted(maps.Keys(start.Files)), filepath.Base(path))
			case carried != text:
				t.Errorf("the start command carries %s as %d bytes, want the whole %d-byte prompt, byte for byte",
					filepath.Base(path), len(carried), len(text))
			}
		})
	}
}
