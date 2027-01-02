package daemon

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/promptrefs"
)

// roleFilesAt writes the files of one role as a worker image holds them, <dir>/role-files/<role>/omp/{skills,agents},
// and returns the directory of all roles.
func roleFilesAt(t *testing.T, dir, role string, files map[string]string) string {
	t.Helper()
	staged := filepath.Join(dir, "role-files")
	root := filepath.Join(staged, role, "omp")
	mkdir(t, filepath.Join(root, "skills"))
	mkdir(t, filepath.Join(root, "agents"))
	writeTree(t, root, files)
	return staged
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, name)
		mkdir(t, filepath.Dir(path))
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func referenceRoleFiles(t *testing.T, dir string, agent, rubric bool) string {
	t.Helper()
	files := map[string]string{
		filepath.Join("skills", "legion-worker", "SKILL.md"): "---\nname: legion-worker\ndescription: test\n---\n" +
			"Read `skill://legion-worker/references/x.md`. Run `task(agent=\"thermonuclear-deep-review\")`, then `task(agent=\"scout\")`.\n",
	}
	if agent {
		files[filepath.Join("agents", "thermonuclear-deep-review.md")] = "---\nname: thermonuclear-deep-review\ndescription: test\n---\n" +
			"Load `skill://thermonuclear-deep-review` and use its rubric.\n"
	}
	if rubric {
		files[filepath.Join("skills", "thermonuclear-deep-review", "SKILL.md")] = "---\nname: thermonuclear-deep-review\ndescription: test\n---\nThe rubric.\n"
	}
	return roleFilesAt(t, dir, "tester", files)
}

func TestTheGateReadsTheNamesInTheSkillsAndTheAgentsOfEachRole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	staged := referenceRoleFiles(t, dir, true, false)
	roleFilesAt(t, dir, "planner", map[string]string{
		filepath.Join("skills", "planning", "SKILL.md"): "Consult `task(agent=\"oracle\")` on a hard tradeoff.\n",
		filepath.Join("agents", "notes.txt"):            "task(agent=\"not-a-prompt\") skill://not-a-prompt\n",
	})
	linked, agents := filepath.Join(dir, "linked"), filepath.Join(staged, "planner", "omp", "agents")
	if err := os.Rename(agents, linked); err != nil {
		t.Fatal(err)
	}
	writeTree(t, linked, map[string]string{"critic.md": "Run `skill://simplify-settled-diff`.\n"})
	if err := os.Symlink(linked, agents); err != nil {
		t.Fatal(err)
	}

	read, err := ompGate{roleFiles: staged}.readRoleFiles()

	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(staged, "planner", "omp"), filepath.Join(staged, "tester", "omp")}; !slices.Equal(read.roots, want) {
		t.Errorf("the roots of the roles are %q, want %q", read.roots, want)
	}
	worker := filepath.Join("tester", "omp", "skills", "legion-worker", "SKILL.md")
	review := filepath.Join("tester", "omp", "agents", "thermonuclear-deep-review.md")
	want := promptrefs.Names{
		promptrefs.TaskAgents: {
			"oracle":                    {filepath.Join("planner", "omp", "skills", "planning", "SKILL.md")},
			"scout":                     {worker},
			"thermonuclear-deep-review": {worker},
		},
		promptrefs.Skills: {
			"legion-worker":             {worker},
			"simplify-settled-diff":     {filepath.Join("planner", "omp", "agents", "critic.md")},
			"thermonuclear-deep-review": {review},
		},
	}
	for _, kind := range promptrefs.Kinds {
		if !maps.EqualFunc(read.names[kind], want[kind], slices.Equal) {
			t.Errorf("the gate's %ss = %v, want %v", promptKinds[kind].noun, read.names[kind], want[kind])
		}
	}
}

func TestTheGateRefusesRoleFilesItCannotRead(t *testing.T) {
	t.Parallel()
	empty, half := t.TempDir(), t.TempDir()
	mkdir(t, filepath.Join(half, "tester", "omp", "skills"))
	for name, row := range map[string]struct{ staged, want string }{
		"no role":               {empty, empty + " holds no <role>/omp, where a role's Oh My Pi gets its skills and task agents from"},
		"a role with no agents": {half, filepath.Join(half, "tester", "omp") + " have agents that cannot be read"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := (ompGate{roleFiles: row.staged}).readRoleFiles(); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("the role files in %s = %v, want the refusal to say %q", row.staged, err, row.want)
			}
		})
	}
}

func TestAgentModelRefusalReadsTheProbesAnswer(t *testing.T) {
	t.Parallel()
	agents := map[string][]string{"oracle": {"dist/skills/legion-oracle/SKILL.md"}}
	for _, testCase := range []struct {
		name, output string
		want         []string
	}{
		{name: "resolved", output: "LEGION_PROMPT_AGENTS=resolved\nLEGION_AGENT_MODELS=resolved\n"},
		{name: "unresolved", output: `LEGION_AGENT_MODEL_UNRESOLVED={"agent":"oracle","model":"@oracle","why":"role oracle is not configured"}` + "\n",
			want: []string{"in a pane of the default profile, cannot run task agent oracle (dispatched by dist/skills/legion-oracle/SKILL.md) on its model @oracle: role oracle is not configured"}},
		{name: "unreadable", output: "LEGION_AGENT_MODEL_UNRESOLVED=oracle @oracle role oracle is not configured\n",
			want: []string{"which the gate cannot read"}},
		{name: "no answer", output: "LEGION_PROMPT_AGENTS=resolved\n",
			want: []string{"gave no answer on the models of the task agents Legion's prompts name (oracle)", "session_shutdown handler", "2 s"}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			err := agentModelRefusal(testCase.output, agents, "in a pane of the default profile")

			if len(testCase.want) == 0 {
				if err != nil {
					t.Fatalf("agentModelRefusal = %v, want a pass", err)
				}
				return
			}
			for _, want := range testCase.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("agentModelRefusal = %v, want it to say %q", err, want)
				}
			}
		})
	}
}

func TestAnAgentDiscoveryThatFailedIsTheWholeRefusal(t *testing.T) {
	t.Parallel()
	check := promptCheck{names: promptrefs.New()}
	check.names[promptrefs.TaskAgents]["oracle"] = []string{"dist/skills/legion-oracle/SKILL.md"}

	err := check.refusal("LEGION_PLUGIN_LOADED=yes\nLEGION_PROMPT_AGENTS_UNRESOLVABLE=Cannot find module task/discovery\n", "in a pane of the default profile")

	if err == nil || !strings.Contains(err.Error(), "could not resolve task agents for the load probe (Cannot find module task/discovery)") {
		t.Fatalf("refusal = %v, want the discovery's refusal", err)
	}
	if strings.Contains(err.Error(), "gave no answer") {
		t.Errorf("refusal = %v, want no word on the models, which the probe never checked", err)
	}
}
