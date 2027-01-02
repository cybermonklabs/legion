package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

type namelessFiles struct {
	dir   string
	files []*os.File
}

func (n *namelessFiles) add(name, content string) error {
	file, err := os.CreateTemp(n.dir, "")
	if err != nil {
		return err
	}
	n.files = append(n.files, file)
	link := fmt.Sprintf("/dev/fd/%d", 2+len(n.files))
	if err := errors.Join(os.Remove(file.Name()), os.Symlink(link, filepath.Join(n.dir, name))); err != nil {
		return err
	}
	_, err = file.WriteString(content)
	return err
}

func (n *namelessFiles) passTo(cmd *exec.Cmd) error {
	for _, file := range n.files {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return err
		}
	}
	cmd.ExtraFiles = n.files
	return nil
}

func (n *namelessFiles) close() {
	for _, file := range n.files {
		_ = file.Close()
	}
}

// TestACopiedKeyReachesTheProgramAndNoFile holds because a file without a name goes when the last
// process that has it open ends, also after a kill, and no copy of a folder can take it along.
func TestACopiedKeyReachesTheProgramAndNoFile(t *testing.T) {
	// Not parallel: t.Setenv changes the process environment.
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	copied := namelessFiles{dir: filepath.Join(scratch, "keydir")}
	defer copied.close()
	const key, enrollment = "made-up key\n", "made-up enrollment\n"
	if err := errors.Join(os.Mkdir(copied.dir, 0o700), copied.add("key.pem", key), copied.add("enrollment", enrollment)); err != nil {
		t.Fatal(err)
	}
	for start := range 2 {
		program := exec.CommandContext(t.Context(), "cat", filepath.Join(copied.dir, "key.pem"), filepath.Join(copied.dir, "enrollment"))
		if err := copied.passTo(program); err != nil {
			t.Fatal(err)
		}
		if out, err := program.CombinedOutput(); err != nil || string(out) != key+enrollment {
			t.Errorf("start %d of the program read %q (%v), want the key and the enrollment", start+1, out, err)
		}
	}
	err := filepath.WalkDir(scratch, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		content, err := os.ReadFile(path)
		if bytes.Contains(content, []byte("made-up")) {
			t.Errorf("%s holds %q", path, content)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}
