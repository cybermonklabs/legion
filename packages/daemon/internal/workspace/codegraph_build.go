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

	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
)

var codegraphMemoryCap uint64 = 3328 << 20

const codegraphMemoryPoll = 250 * time.Millisecond

const codegraphParseWorkers = "1"

const warmBuildName = "legion-warm.build"

// warmChildName is the file where the worker image's codegraph writes the PID of CodeGraph's CLI for a build of the
// warm-up (CODEGRAPH_BUILD_CHILD_FILE). It runs the CLI as its child under the pod's build lock
// (packages/daemon/docker/codegraph/codegraph-build-lock.py), so CodeGraph's locks name that child, not the process of
// the build that the record names.
const warmChildName = "legion-warm.child"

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
	PID        int       `json:"pid,omitempty"`
	// child is the process of CodeGraph's CLI that the worker image's codegraph ran for this build, from warmChildName:
	// withChild reads it, since the build learns it only after the record is written.
	child int
}

func (rec warmBuild) sameRun(version string, capBytes uint64, created time.Time, createdOK bool) bool {
	if createdOK && created.After(rec.Started) {
		return false
	}
	return rec.CodeGraph == version && rec.Cap == capBytes
}

func (rec warmBuild) exited() bool { return strings.HasPrefix(rec.Outcome, "exit ") }

func (rec warmBuild) died() bool { return rec.Outcome == warmOutcomeRunning }

// wrote says whether a lock is one of this build: it names the process of the build, or the CLI that the worker image's
// codegraph ran for it, and was written after the build began. A record that names no process knows no lock as its own.
func (rec warmBuild) wrote(written time.Time, pid int) bool {
	return rec.PID != 0 && (pid == rec.PID || rec.child != 0 && pid == rec.child) && !rec.Started.After(written.Add(codegraphHolderSlack))
}

// withChild is rec with the CLI that the worker image's codegraph wrote to warmChildName in dir for this build. A file
// written before the build began names the CLI of another build, and counts for none.
func (rec warmBuild) withChild(dir string) warmBuild {
	written, pid, err := readCodegraphLock(filepath.Join(dir, ".codegraph", warmChildName))
	if err == nil && pid > 0 && !rec.Started.After(written.Add(codegraphHolderSlack)) {
		rec.child = pid
	}
	return rec
}

func removeWarmChild(dir string) error {
	if err := rolefile.Remove(filepath.Join(dir, ".codegraph", warmChildName)); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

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
	rec, err = parseWarmBuild(f, path)
	return rec, err == nil, err
}

func parseWarmBuild(file io.Reader, path string) (rec warmBuild, err error) {
	body, err := io.ReadAll(io.LimitReader(file, warmBuildRecordLimit+1))
	if err != nil {
		return warmBuild{}, err
	}
	if len(body) > warmBuildRecordLimit {
		return warmBuild{}, fmt.Errorf("%s holds more than %d bytes", path, warmBuildRecordLimit)
	}
	if err := json.Unmarshal(body, &rec); err != nil {
		return warmBuild{}, fmt.Errorf("%s does not parse: %w", path, err)
	}
	if rec.Subcommand == "" || rec.Outcome == "" || rec.Started.IsZero() {
		return warmBuild{}, fmt.Errorf("%s names no build: %q", path, body)
	}
	return rec, nil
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

// ForgetStoppedCodegraphBuild takes back the build of the index of dir that a stop of run ended, once no process of run
// is left: its record, so that it is no failed build, and the locks and the lease that it left, so that the next warm-up
// begins at once. A stop before the record was written leaves only the lease, which names run. Any other build, any
// other lease and any lock that another process wrote stay as they are. It follows no symlink, since an agent can write
// in dir.
func ForgetStoppedCodegraphBuild(dir, run string) error {
	kept, err := forgetStoppedRecord(dir, run)
	if kept {
		return err
	}
	return errors.Join(err, forgetRunLease(dir, run))
}

func forgetStoppedRecord(dir, run string) (kept bool, err error) {
	record := filepath.Join(dir, ".codegraph", warmBuildName)
	file, err := rolefile.OpenFile(record, unix.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	defer file.Close()
	rec, err := parseWarmBuild(file, record)
	if err != nil || !rec.died() || rec.Run != run {
		return false, nil
	}
	if err := rolefile.Remove(record); err != nil {
		return true, err
	}
	return false, errors.Join(removeCodegraphLocks(dir, rec.withChild(dir).wrote), removeWarmChild(dir))
}

func forgetRunLease(dir, run string) error {
	path := filepath.Join(dir, ".codegraph", warmLeaseName)
	lease, err := rolefile.OpenFile(path, unix.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	body, err := rolefile.ReadBounded(lease, path, codegraphLockLimit)
	_ = lease.Close()
	if err != nil || !strings.HasPrefix(string(body), run+" ") {
		return err
	}
	if err := rolefile.Remove(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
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
