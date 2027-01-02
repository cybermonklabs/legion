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
	backend, recorded := runtime.Of(spec.Backend), spec.ResumeSessionFile
	harness := runtime.Backends[backend].Name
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
