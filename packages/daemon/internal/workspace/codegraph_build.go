package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

var codegraphMemoryCap uint64 = 3328 << 20

const codegraphMemoryPoll = 250 * time.Millisecond

const codegraphParseWorkers = "1"

const warmBuildName = "legion-warm.build"

const (
	warmOutcomeRunning   = "running"
	warmOutcomeKilled    = "killed"
	warmOutcomeMemoryCap = "memory cap"
	warmOutcomeTimedOut  = "timed out"
)

const warmExitsHeld = 2

const warmBuildRecordLimit = 4096

type warmBuild struct {
	Subcommand string    `json:"subcommand"`
	Started    time.Time `json:"started"`
	Outcome    string    `json:"outcome"`
	CodeGraph  string    `json:"codegraph"`
	Cap        uint64    `json:"cap_bytes"`
	Peak       uint64    `json:"peak_bytes,omitempty"`
	Exits      int       `json:"exits,omitempty"`
	Run        string    `json:"run,omitempty"`
}

func (rec warmBuild) sameRun(version string, capBytes uint64, created time.Time, createdOK bool) bool {
	if createdOK && created.After(rec.Started) {
		return false
	}
	return rec.CodeGraph == version && rec.Cap == capBytes
}

func (rec warmBuild) exited() bool { return strings.HasPrefix(rec.Outcome, "exit ") }

func (rec warmBuild) died() bool { return rec.Outcome == warmOutcomeRunning }

// failures counts the builds in a row that ended in a way that can come again, this one with them. run is the run of
// the agent (shimwire.AgentRunEnv) that asks. A build of an earlier run under the same process of the launcher is
// none: the launcher ended it with that agent. One of this very run died while its agent lives, so no stop ended it.
func (rec warmBuild) failures(run string) int {
	launcher, _, named := strings.Cut(rec.Run, "/")
	if rec.died() && !(named && rec.Run != run && strings.HasPrefix(run, launcher+"/")) {
		return rec.Exits + 1
	}
	return rec.Exits
}

func (rec warmBuild) holds(version string, capBytes uint64, created time.Time, createdOK bool, run string) bool {
	if !rec.sameRun(version, capBytes, created, createdOK) {
		return false
	}
	return !rec.exited() && !rec.died() || rec.failures(run) >= warmExitsHeld
}

func (rec warmBuild) describe() string {
	return fmt.Sprintf("codegraph %s started %s, ended %q", rec.Subcommand, rec.Started.UTC().Format(time.RFC3339), rec.Outcome)
}

func exitOutcome(code int) string { return "exit " + strconv.Itoa(code) }

func readWarmBuild(path string) (rec warmBuild, found bool, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return warmBuild{}, false, nil
	}
	if err != nil {
		return warmBuild{}, false, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return warmBuild{}, false, err
	} else if !info.Mode().IsRegular() {
		return warmBuild{}, false, fmt.Errorf("%s is no regular file", path)
	}
	body, err := io.ReadAll(io.LimitReader(f, warmBuildRecordLimit+1))
	if err != nil {
		return warmBuild{}, false, err
	}
	if len(body) > warmBuildRecordLimit {
		return warmBuild{}, false, fmt.Errorf("%s holds more than %d bytes", path, warmBuildRecordLimit)
	}
	if err := json.Unmarshal(body, &rec); err != nil {
		return warmBuild{}, false, fmt.Errorf("%s does not parse: %w", path, err)
	}
	if rec.Subcommand == "" || rec.Outcome == "" || rec.Started.IsZero() {
		return warmBuild{}, false, fmt.Errorf("%s names no build: %q", path, body)
	}
	return rec, true, nil
}

func writeWarmBuild(path string, rec warmBuild) error {
	rec.Started = rec.Started.UTC()
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(append(line, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func removeWarmBuild(dir, path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not remove its build record: %s\n", dir, err)
	}
}

func codegraphVersion(codegraphPath string) string {
	resolved, err := filepath.EvalSymlinks(codegraphPath)
	if err != nil {
		return ""
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(resolved)), "package.json"))
	if err != nil {
		return ""
	}
	var manifest struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(body, &manifest) != nil {
		return ""
	}
	return manifest.Version
}
