package launcher

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func TestAStartWritesAFileWhoseNameHasDirectoriesUnderItsGeneration(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	command := shimwire.LauncherStart{ID: "start-7", Generation: 7, Argv: []string{"/bin/true"},
		Files: map[string]string{"LEGION_BOOT_TOKEN": "boot-7", "omp-rules/rules/github-api-budget.md": "the rule\n"}}
	dir, err := m.writeFiles(command)
	if err != nil {
		t.Fatalf("writing the files of a start whose file names have directories: %v", err)
	}
	if want := generationDir(m.private, 7); dir != want {
		t.Fatalf("the start's files went to %s, want %s", dir, want)
	}
	for name, want := range command.Files {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Errorf("%s under the generation's directory = %q, %v; want %q", name, got, err, want)
		}
	}
	for _, made := range []string{"omp-rules", filepath.Join("omp-rules", "rules")} {
		info, err := os.Lstat(filepath.Join(dir, made))
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Errorf("%s under the generation's directory = %v, %v; want a directory of mode 0700", made, info, err)
		}
	}
}

func TestTheLauncherHelloSaysItWritesFilesWhoseNamesHaveDirectories(t *testing.T) {
	t.Parallel()
	if hello := newRig(t).hello; !hello.NestedFiles {
		t.Errorf("the role's hello = %#v, want it to say it writes start files whose names have directories", hello)
	}
}
