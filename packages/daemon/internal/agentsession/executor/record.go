package executor

import (
	"fmt"
	"path/filepath"
	"regexp"

	"github.com/google/uuid"
)

// callID is the form of a call id the executor names files after. Providers' call ids
// (call_…, toolu_…) fit it; one that does not is refused, since it would name a path outside
// the session's directory or another call's file.
var callID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func validCall(call string) error {
	if !callID.MatchString(call) {
		return fmt.Errorf("executor: call id %q is not 1 to 128 of A-Z, a-z, 0-9, _ and -", call)
	}
	return nil
}

func sessionDir(dir string, session uuid.UUID) string {
	return filepath.Join(dir, session.String())
}

// recordPath is the call's record (toolwrap.Record).
func recordPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".json")
}

func outputPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".out")
}

func stdinPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".in")
}

func logPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".log")
}
