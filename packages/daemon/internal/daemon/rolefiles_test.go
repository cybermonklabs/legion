package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/capabilities/capabilitiestest"
	"github.com/sjawhar/legion/daemon/internal/envlisting"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
)

func homeWithRoleFiles(t *testing.T) (home, staged string) {
	t.Helper()
	home = t.TempDir()
	staged = filepath.Join(home, "role-files")
	mkdir(t, filepath.Join(home, ".omp", "profiles", "legion"))
	for _, role := range imageRoles {
		writeSkill(t, staged, string(role), "planning", "")
	}
	return home, staged
}

func writeSkill(t *testing.T, staged, role, name, body string) {
	t.Helper()
	skill := filepath.Join(staged, role, "omp", "skills", name)
	mkdir(t, skill)
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: "+name+"\n---\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func roleRoot(staged, role string) string {
	return filepath.Join(staged, role, "omp")
}

func probeRoleFiles(t *testing.T, home, staged string, f imageOmp, references promptrefs.Names) error {
	t.Helper()
	return ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Contract: 3, Env: imageEnv(home), WorkDir: t.TempDir(), RoleFiles: staged, SkipAgentModels: true,
		RoleReferences: references, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})
}

func TestProbeImageLooksForTheNamesInTheRoleFilesOfAnImageWithoutPlugins(t *testing.T) {
	t.Parallel()
	home, staged := homeWithRoleFiles(t)
	pin := capabilitiestest.ClaudeCodePin(t)
	probe := func(f imageOmp, change func(*ImageProbe)) error {
		p := ImageProbe{
			Omp: f.invocation, Contract: 3, Env: imageEnv(home), WorkDir: t.TempDir(), RoleFiles: staged, ClaudeCodePin: pin,
			RoleReferences: promptrefs.New(), Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		}
		change(&p)
		return ProbeImage(context.Background(), p)
	}

	f := newImageOmp(t, []string{"available"}, []string{"no"}, []string{"refuses"})
	if err := probe(f, func(*ImageProbe) {}); err != nil {
		t.Fatalf("ProbeImage = %v, want every probe to pass", err)
	}
	want := []string{"agents"}
	for range imageRoles {
		want = append(want, "load")
	}
	if got := f.calls(t); !slices.Equal(got, append(want, "session")) {
		t.Errorf("probes ran as %v, want %v and session: one launch probe for each role", got, want)
	}
	if args := f.args(t, "load.argv.1"); len(args) != 4 || args[0] != "models" || args[1] != "--extension" || args[3] != "--json" {
		t.Errorf("the launch probe ran `omp %q`, want models --extension <probe> --json, with discovery on and no plugin", args)
	}
	for i, role := range imageRoles {
		if got, want := envlisting.Vars(f.read(t, "load.env."+strconv.Itoa(i+1)))[promptRootsVariable], roleRoot(staged, string(role)); got != want {
			t.Errorf("launch probe %d was told %s=%q, want the files of the %s alone, %q", i+1, promptRootsVariable, got, role, want)
		}
	}

	empty := t.TempDir()
	for _, testCase := range []struct {
		name   string
		load   string
		change func(*ImageProbe)
		want   string
	}{
		{"a directory that holds no role", "no", func(p *ImageProbe) { p.RoleFiles = empty }, "the worker image holds no plugin, and " + empty + " holds no <role>/omp"},
		{"a plugin root beside them", "no", func(p *ImageProbe) { p.PluginRoot = home }, "ImageProbe.RoleFiles checks an image without plugins"},
		{"a claude-envoy root beside them", "no", func(p *ImageProbe) { p.ClaudeRoot = home }, "ImageProbe.RoleFiles checks an image without plugins"},
		{"no pin in the image", "no", func(p *ImageProbe) { p.ClaudeCodePin = empty }, "the Claude Code pin cannot be read"},
		{"an Oh My Pi that loads no extension", "silent", func(*ImageProbe) {}, "loaded no extension that --extension names"},
		{"an Oh My Pi that does not start", "denied", func(*ImageProbe) {}, "secrets: ANTHROPIC_API_KEY was denied"},
	} {
		f := newImageOmp(t, []string{"available"}, []string{testCase.load}, []string{"refuses"})
		if err := probe(f, testCase.change); err == nil || !strings.Contains(err.Error(), testCase.want) {
			t.Errorf("ProbeImage with %s = %v, want it refused saying %q", testCase.name, err, testCase.want)
		}
	}
}

func TestTheRefusalOfAnImageWithoutPluginsNamesItsRoleFiles(t *testing.T) {
	t.Parallel()
	home, staged := homeWithRoleFiles(t)
	f := newImageOmp(t, []string{"available"}, []string{"no-agents"}, []string{"refuses"})
	references := promptrefs.New()
	references.Text("roles/planner.md", []byte(`Send the draft to agent="fresh-reader".`+"\n"))

	err := probeRoleFiles(t, home, staged, f, references)

	for _, want := range []string{
		"Oh My Pi, with the role files of the planner in " + roleRoot(staged, "planner") + ", as its pod has them, finds no task agent fresh-reader (dispatched by roles/planner.md)",
		"build the worker image from this daemon's commit",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ProbeImage = %v, want it to say %q", err, want)
		}
	}
	if err != nil && strings.Contains(err.Error(), "role files of the tester") {
		t.Errorf("ProbeImage = %v, want no refusal for the tester, whose prompts name no task agent", err)
	}
}

func TestEachRoleOfAnImageWithoutPluginsIsCheckedAgainstItsOwnFiles(t *testing.T) {
	t.Parallel()
	home, staged := homeWithRoleFiles(t)
	references := promptrefs.New()
	references.Text("roles/tester.md", []byte("Load skill://ce-dogfood.\n"))
	references.Text("roles/architect.md", []byte("Load skill://ce-dogfood.\n"))
	writeSkill(t, staged, "architect", "ce-dogfood", "")

	err := probeRoleFiles(t, home, staged, newImageOmp(t, []string{"available"}, []string{"roots"}, []string{"refuses"}), references)

	want := "Oh My Pi, with the role files of the tester in " + roleRoot(staged, "tester") + ", as its pod has them, finds no skill ce-dogfood (loaded by roles/tester.md)"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("ProbeImage with the skill in the architect's files alone = %v, want it to say %q", err, want)
	}
	if strings.Contains(err.Error(), "role files of the architect") || strings.Contains(err.Error(), "roles/architect.md") {
		t.Errorf("ProbeImage = %v, want no refusal for the architect, whose files hold the skill", err)
	}

	writeSkill(t, staged, "tester", "ce-dogfood", "")
	if err := probeRoleFiles(t, home, staged, newImageOmp(t, []string{"available"}, []string{"roots"}, []string{"refuses"}), references); err != nil {
		t.Fatalf("ProbeImage with the skill in the files of both roles = %v, want every probe to pass", err)
	}

	if err := os.RemoveAll(roleRoot(staged, "tester")); err != nil {
		t.Fatal(err)
	}
	err = probeRoleFiles(t, home, staged, newImageOmp(t, []string{"available"}, []string{"roots"}, []string{"refuses"}), references)
	if want := "holds no <role>/omp for the tester, "; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("ProbeImage without the tester's files = %v, want it to say %q", err, want)
	}
}

func TestASkillInTheRoleFilesThatNamesAnotherNeedsItInTheSameRole(t *testing.T) {
	t.Parallel()
	home, staged := homeWithRoleFiles(t)
	writeSkill(t, staged, "implementer", "planning", "Then load skill://writing-plans.\n")
	writeSkill(t, staged, "planner", "writing-plans", "")

	err := probeRoleFiles(t, home, staged, newImageOmp(t, []string{"available"}, []string{"roots"}, []string{"refuses"}), promptrefs.New())

	want := "with the role files of the implementer in " + roleRoot(staged, "implementer") +
		", as its pod has them, finds no skill writing-plans (loaded by implementer/omp/skills/planning/SKILL.md)"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("ProbeImage = %v, want it to say %q", err, want)
	}

	writeSkill(t, staged, "implementer", "writing-plans", "")
	if err := probeRoleFiles(t, home, staged, newImageOmp(t, []string{"available"}, []string{"roots"}, []string{"refuses"}), promptrefs.New()); err != nil {
		t.Fatalf("ProbeImage with the named skill in the implementer's files = %v, want every probe to pass", err)
	}
}

//nolint:paralleltest // it changes the whole process's working directory.
func TestTheImageProbeResolvesARelativeDirectoryOfRoleFiles(t *testing.T) {
	home, _ := homeWithRoleFiles(t)
	t.Chdir(home)
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	f := newImageOmp(t, []string{"available"}, []string{"no"}, []string{"refuses"})

	err = ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Contract: 3, Env: imageEnv(home), WorkDir: home, RoleFiles: "role-files",
		RoleReferences: promptrefs.New(), Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	if err != nil {
		t.Fatalf("ProbeImage with a relative directory of role files = %v, want every probe to pass", err)
	}
	if got, want := envlisting.Vars(f.read(t, "load.env.1"))[promptRootsVariable], roleRoot(filepath.Join(here, "role-files"), string(imageRoles[0])); got != want {
		t.Errorf("the launch probe was told %s=%q, want an absolute directory, %q", promptRootsVariable, got, want)
	}
}
