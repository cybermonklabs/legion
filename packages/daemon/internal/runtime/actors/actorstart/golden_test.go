package actorstart_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
		{"omp-fresh", func(t *testing.T) runtime.SpawnSpec { return issueSpec(t, claim.RoleTester, runtime.BackendOmp) }},
		{"omp-resume", func(t *testing.T) runtime.SpawnSpec {
			spec := issueSpec(t, claim.RoleTester, runtime.BackendOmp)
			spec.Generation, spec.BootToken = 2, "boot-g2"
			spec.ResumeSessionFile = launcher.RoleStateHome("tester") + "/omp/sessions/--legion-workspaces-sjawhar-legion-smoke-legion-208--/" + testSession + ".jsonl"
			spec.ResumeSessionID = testSession
			return spec
		}},
		{"claude-fresh", func(t *testing.T) runtime.SpawnSpec { return issueSpec(t, claim.RoleTester, runtime.BackendClaude) }},
		{"claude-resume", func(t *testing.T) runtime.SpawnSpec {
			spec := issueSpec(t, claim.RoleTester, runtime.BackendClaude)
			spec.Generation, spec.BootToken = 2, "boot-g2"
			spec.ResumeSessionFile = rolestart.ClaudeConfigDir("tester") + "/projects/--legion-workspaces-sjawhar-legion-smoke-legion-208--/" + testCodexID + ".jsonl"
			spec.ResumeSessionID = testSession
			return spec
		}},
		{"codex-fresh", func(t *testing.T) runtime.SpawnSpec {
			return issueSpec(t, claim.RoleImplementer, runtime.BackendCodex)
		}},
		{"codex-resume", func(t *testing.T) runtime.SpawnSpec {
			spec := issueSpec(t, claim.RoleImplementer, runtime.BackendCodex)
			spec.Generation, spec.BootToken = 2, "boot-g2"
			spec.ResumeSessionFile = launcher.RoleStateHome("implementer") + "/codex/" + string(spec.Claim) +
				"/1/sessions/2026/12/31/rollout-2026-12-31T10-00-00-" + testCodexID + ".jsonl"
			spec.ResumeSessionID = testCodexID
			return spec
		}},
		{"implementer-program", func(t *testing.T) runtime.SpawnSpec {
			spec := issueSpec(t, claim.RoleImplementer, runtime.BackendClaude)
			spec.AgentProgram = shimwire.AgentProgramClaudeCode
			return spec
		}},
		{"controller", controllerSpec},
	}
}

// TestAnActorsStartFramesAreTheCommittedOnes renders the whole start frame of each backend's fresh
// and resumed start in an actor, of an agent program and of the controller, and holds each to the
// bytes in testdata/start-frames. Each start enrolls as the daemon's starts do (enrolled). A change
// to what an actor's role starts with shows there as a change of a file. With
// LEGION_TEST_ACTOR_START_FRAMES naming a directory it writes the frames there instead of
// comparing; the committed files were written that way.
func TestAnActorsStartFramesAreTheCommittedOnes(t *testing.T) {
	t.Parallel()
	out := os.Getenv(actorStartFramesVariable)
	for _, shape := range frameShapes() {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			frame, err := actorstart.Frame(enrolled(input(t, shape.spec(t))))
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

// enrolled is in as the daemon gives every actor role (daemon actorStartInput): enrolled with the
// secrets broker, whose clients trade the actor token for their Dispatch token.
func enrolled(in actorstart.Input) actorstart.Input {
	in.AgentSecretsURL, in.AgentSecretsKeyDir, in.DispatchBroker = "https://cipher.legion.example:8443", "/var/run/legion/agent-secrets", true
	return in
}
