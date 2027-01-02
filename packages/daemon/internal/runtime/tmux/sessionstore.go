package tmux

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const sessionLookupTimeout = 30 * time.Second

func (r *Runtime) sessionInDatabase(backend runtime.Backend) bool {
	return r.sessionDSNFile != "" && backend == runtime.BackendOmp
}

func (r *Runtime) sessionWritten(ctx context.Context, file string) (bool, error) {
	var ok bool
	err := r.inSessionTable(ctx, file, func(ctx context.Context, conn *ompsessions.Conn) (err error) {
		_, ok, err = ompsessions.Written(ctx, conn, file)
		return err
	})
	return ok, err
}

func (r *Runtime) sessionByID(ctx context.Context, id string) (string, error) {
	var path string
	var unlisted bool
	err := r.inSessionTable(ctx, id, func(ctx context.Context, conn *ompsessions.Conn) (err error) {
		path, _, unlisted, err = ompsessions.FindByID(ctx, conn, id)
		return err
	})
	if unlisted {
		r.log.Warn("tmux runtime: the id table leads to no file of the session, which was found by its name",
			paneuser.CutAttrs("session", id, "sessionFile", path)...)
	}
	return path, err
}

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
