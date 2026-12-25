//go:build !legion_worker

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

const ghStepFileVar = "LEGION_GH_STEP_FILE"

const (
	ghStepConfig leakguard.Step = "config"
	ghStepHelp   leakguard.Step = "help"
	ghStepGh     leakguard.Step = "gh"
)

type ghSteps struct {
	dir     *os.File
	name    string
	started time.Time
}

func openGhSteps(path string, started time.Time) *ghSteps {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil
	}
	dir := filepath.Dir(path)
	f, err := ghOpenDir(dir)
	if err != nil {
		return nil
	}
	if _, err := ghOpenedAs(f, dir, fs.ModeDir, os.Getuid()); err != nil {
		f.Close()
		return nil
	}
	return &ghSteps{dir: f, name: filepath.Base(path), started: started}
}

func (s *ghSteps) write(step leakguard.Step) {
	if s == nil {
		return
	}
	line := string(step) + " " + strconv.FormatInt(time.Since(s.started).Milliseconds(), 10) + "\n"
	dir := int(s.dir.Fd())
	tmp := "." + s.name + "." + strconv.Itoa(os.Getpid()) + ".tmp"
	_ = unix.Unlinkat(dir, tmp, 0)
	fd, err := unix.Openat(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return
	}
	file := os.NewFile(uintptr(fd), tmp)
	_, err = file.WriteString(line)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = unix.Renameat(dir, tmp, dir, s.name)
	}
	if err != nil {
		_ = unix.Unlinkat(dir, tmp, 0)
	}
}

func (s *ghSteps) close() {
	if s != nil {
		s.dir.Close()
	}
}
