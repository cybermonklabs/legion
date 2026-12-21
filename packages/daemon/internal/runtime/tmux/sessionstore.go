package tmux

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// sessionLookupTimeout bounds a resume's look-up of its session in the session table: connecting
// to the database and reading the row.
const sessionLookupTimeout = 30 * time.Second

// sessionInDatabase is whether the session a resume of backend names is a row of the session table
// rather than a file: an Oh My Pi session under a session database (Options.SessionDSNFile), keyed
// by the path its file would have had, as a pod's launcher holds a resume (internal/launcher).
// Every other session, a Claude Code transcript under either store, is a file.
func (r *Runtime) sessionInDatabase(backend runtime.Backend) bool {
	return r.sessionDSNFile != "" && backend == runtime.BackendOmp
}

// sessionWritten is whether the session table holds the session file names (ompsessions.Written).
// An error is a look-up that could not say: a database it could not reach or read.
func (r *Runtime) sessionWritten(ctx context.Context, file string) (bool, error) {
	var ok bool
	err := r.inSessionTable(ctx, file, func(ctx context.Context, conn *ompsessions.Conn) (err error) {
		_, ok, err = ompsessions.Written(ctx, conn, file)
		return err
	})
	return ok, err
}

// sessionByID is the path of the newest session the session table holds under the session id id
// (ompsessions.FindByID), the path its file would have had, for a resume that names its session by
// its id alone; "" when the table holds none, which the resume answers as a session found nowhere
// (runtime.ErrSessionFileMissing). An error is a look-up that could not say: a database it could
// not reach or read.
func (r *Runtime) sessionByID(ctx context.Context, id string) (string, error) {
	var path string
	err := r.inSessionTable(ctx, id, func(ctx context.Context, conn *ompsessions.Conn) (err error) {
		path, _, err = ompsessions.FindByID(ctx, conn, id)
		return err
	})
	return path, err
}

// inSessionTable runs read on a connection to the session database, the two within
// sessionLookupTimeout, and closes the connection after. A connection that fails is an error naming
// the resume of session, and read does not run.
func (r *Runtime) inSessionTable(ctx context.Context, session string, read func(context.Context, *ompsessions.Conn) error) error {
	ctx, cancel := context.WithTimeout(ctx, sessionLookupTimeout)
	defer cancel()
	conn, err := ompsessions.Connect(ctx, r.sessionDSNFile)
	if err != nil {
		return fmt.Errorf("resume session %s: %w", session, err)
	}
	defer conn.Close(context.Background())
	return read(ctx, conn)
}

// resumedRow is the session a resume of spec continues under a session database
// (sessionInDatabase), where an Oh My Pi session is a row of the session table rather than a
// file, keyed by the path its file would have had. The table is the whole search: the row at the
// path the claim recorded (ResumeSessionFile, sessionWritten) or, for a claim that recorded no file
// of it, the newest row under its id (ResumeSession, sessionByID), whose path takes the id's place
// as a found file's does. No folder is searched, carried from or skipped. A recorded file the table
// lacks is refused as a launch failure the caller charges, never runtime.ErrSessionFileMissing, so
// no fresh agent takes its place. An id the table holds no row of wraps
// runtime.ErrSessionFileMissing, as a search of the folders that finds no file of it does. A table
// that cannot be asked is a launch failure that wraps neither. Under a pane user the row's path is
// one the pane's own Oh My Pi wrote, so the log carries it cut, as it carries every path a pane
// chose (paneuser.CutAttrs).
func (r *Runtime) resumedRow(ctx context.Context, spec runtime.SpawnSpec) (string, error) {
	backend := runtime.Of(spec.Backend)
	harness := runtime.Backends[backend].Name
	if recorded := spec.ResumeSessionFile; recorded != "" {
		written, err := r.sessionWritten(ctx, recorded)
		switch {
		case err != nil:
			return "", fmt.Errorf("spawn %s: %w", spec.Claim, err)
		case !written:
			verb := "respawning"
			if claim.IsTreeArchitect(spec.Role, spec.Issue, spec.Tree) {
				verb = "resurrecting"
			}
			return "", fmt.Errorf("Refusing to start %s fresh while %s: recorded %s session is not in the session table: %s",
				spec.Issue, verb, harness, recorded)
		}
		r.log.Info("tmux runtime: resuming a recorded "+harness+" session", append([]any{"claim", spec.Claim, "backend", backend}, paneuser.CutAttrs("session", recorded)...)...)
		return recorded, nil
	}
	found, err := r.sessionByID(ctx, spec.ResumeSession)
	switch {
	case err != nil:
		return "", fmt.Errorf("spawn %s: %w", spec.Claim, err)
	case found == "":
		return "", fmt.Errorf("resume %s: %w: the session table holds no row of %s session %s",
			spec.Claim, runtime.ErrSessionFileMissing, harness, spec.ResumeSession)
	}
	r.log.Info("tmux runtime: resuming a "+harness+" session the claim recorded no file of, from the session table's row found by its id",
		append([]any{"claim", spec.Claim, "backend", backend}, paneuser.CutAttrs("session", spec.ResumeSession, "sessionFile", found)...)...)
	return found, nil
}
