package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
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
	for _, role := range []string{"implementer", "planner"} {
		skill := filepath.Join(staged, role, "omp", "skills", "planning")
		mkdir(t, skill)
		if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: planning\n---\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return home, staged
}

func rootsOf(staged string) string {
	return filepath.Join(staged, "implementer", "omp") + ":" + filepath.Join(staged, "planner", "omp")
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
	if got, want := f.calls(t), []string{"agents", "load", "session"}; !slices.Equal(got, want) {
		t.Errorf("probes ran as %v, want %v", got, want)
	}
	if args := f.args(t, "load.argv.1"); len(args) != 4 || args[0] != "models" || args[1] != "--extension" || args[3] != "--json" {
		t.Errorf("the launch probe ran `omp %q`, want models --extension <probe> --json, with discovery on and no plugin", args)
	}
	if got, want := envlisting.Vars(f.read(t, "load.env.1"))[promptRootsVariable], rootsOf(staged); got != want {
		t.Errorf("the launch probe was told %s=%q, want each role's files, %q", promptRootsVariable, got, want)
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

	err := ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Contract: 3, Env: imageEnv(home), WorkDir: t.TempDir(), RoleFiles: staged, SkipAgentModels: true,
		RoleReferences: references, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	for _, want := range []string{
		"Oh My Pi, with the role files in " + staged + ", as a role in a pod has them, finds no task agent fresh-reader (dispatched by roles/planner.md)",
		"build the worker image from this daemon's commit",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ProbeImage = %v, want it to say %q", err, want)
		}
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
	if got, want := envlisting.Vars(f.read(t, "load.env.1"))[promptRootsVariable], rootsOf(filepath.Join(here, "role-files")); got != want {
		t.Errorf("the launch probe was told %s=%q, want absolute directories, %q", promptRootsVariable, got, want)
	}
}
