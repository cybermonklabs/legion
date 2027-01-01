package testcapture

import (
	"os"
	"os/exec"
	"testing"
)

type stream struct {
	name string
	file *os.File
}

func newStream(t testing.TB, dir, name string) *stream {
	t.Helper()
	file, err := os.CreateTemp(dir, name+"-*")
	if err != nil {
		t.Fatalf("create %s capture file: %v", name, err)
	}
	s := &stream{name: name, file: file}
	t.Cleanup(func() {
		if s.file != nil {
			_ = s.file.Close()
		}
	})
	return s
}

func (s *stream) closeAndRead(t testing.TB) string {
	t.Helper()
	path := s.file.Name()
	if err := s.file.Close(); err != nil {
		t.Fatalf("close %s capture file: %v", s.name, err)
	}
	s.file = nil
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s capture file: %v", s.name, err)
	}
	return string(body)
}

// Run runs cmd with its standard output and standard error written to files, and returns what
// each held and cmd.Run's error. The files are cmd's own streams, so no pipe copy is left for
// cmd.WaitDelay to cut when a child of cmd keeps a stream open.
func Run(t testing.TB, cmd *exec.Cmd) (stdout, stderr string, err error) {
	t.Helper()
	dir := t.TempDir()
	outFile := newStream(t, dir, "stdout")
	errFile := newStream(t, dir, "stderr")
	cmd.Stdout, cmd.Stderr = outFile.file, errFile.file
	err = cmd.Run()
	return outFile.closeAndRead(t), errFile.closeAndRead(t), err
}
