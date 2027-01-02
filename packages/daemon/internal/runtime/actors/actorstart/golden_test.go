package actorstart_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
)

const actorStartFramesVariable = "LEGION_TEST_ACTOR_START_FRAMES"

func frameShapes() []struct {
	name string
	spec func(*testing.T) runtime.SpawnSpec
} {
	return []struct {
		name string
		spec func(*testing.T) runtime.SpawnSpec
	}{
		{"fresh", func(t *testing.T) runtime.SpawnSpec { return issueSpec(t, claim.RoleTester) }},
		{"resume", func(t *testing.T) runtime.SpawnSpec {
			spec := issueSpec(t, claim.RoleTester)
			spec.Generation, spec.BootToken = 2, "boot-g2"
			spec.ResumeSessionFile = rolestart.ClaudeConfigDir("tester") + "/projects/--legion-workspaces-sjawhar-legion-smoke-legion-208--/" + testTranscript + ".jsonl"
			spec.ResumeSessionID = testSession
			return spec
		}},
		{"controller", controllerSpec},
	}
}

// TestAnActorsStartFramesAreTheCommittedOnes renders the whole start frame of a role's fresh
// and resumed start in an actor and of the controller, and holds each to the
// bytes in testdata/start-frames. A change to what an actor's role starts with shows there as a
// change of a file. With LEGION_TEST_ACTOR_START_FRAMES naming a directory it writes the frames
// there instead of comparing; the committed files were written that way.
func TestAnActorsStartFramesAreTheCommittedOnes(t *testing.T) {
	t.Parallel()
	out := os.Getenv(actorStartFramesVariable)
	for _, shape := range frameShapes() {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			frame, err := actorstart.Frame(input(t, shape.spec(t)))
			if err != nil {
				t.Fatal(err)
			}
			var rendered bytes.Buffer
			encoder := json.NewEncoder(&rendered)
			encoder.SetEscapeHTML(false)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(frame); err != nil {
				t.Fatal(err)
			}
			if out != "" {
				if err := os.MkdirAll(out, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(out, shape.name+".json"), rendered.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			path := filepath.Join("testdata", "start-frames", shape.name+".json")
			committed, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(committed, rendered.Bytes()) {
				t.Errorf("the start frame of %s is not the one %s holds:\ncommitted:\n%s\nrendered:\n%s",
					shape.name, path, committed, rendered.Bytes())
			}
		})
	}
}
