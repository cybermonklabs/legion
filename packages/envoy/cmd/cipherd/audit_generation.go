package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/pgdsn"
)

// auditGenerationCommand and auditGenerationRotateCommand name the subcommand that rotates the
// audit table's source generation: `envoy-broker audit-generation rotate <fresh-uuid>`.
const (
	auditGenerationCommand       = "audit-generation"
	auditGenerationRotateCommand = "rotate"
	auditGenerationRotateForm    = auditGenerationCommand + " " + auditGenerationRotateCommand + " <fresh-uuid>"
)

// The exits of audit-generation rotate. A move or restore procedure reads them, so each says what
// changed and what to run next; every exit but exitRotated keeps the destination stopped.
const (
	// exitRotated: the UUID is the active generation, rotated now or by an earlier identical
	// rotation, and standard output holds one JSON line saying which.
	exitRotated = 0
	// exitRotationFailed: a failure before the commit, the database unreachable or the sign-in
	// refused among them; nothing changed.
	exitRotationFailed = 1
	// exitRotationUsage: the arguments or the database configuration are wrong; nothing ran.
	exitRotationUsage = 2
	// exitRotationFenceTimeout: the five-second lock wait ran out; nothing changed, and the same
	// UUID is run again.
	exitRotationFenceTimeout = 3
	// exitRotationNotFresh: the UUID is the initial generation or one a rotation sealed; nothing
	// changed, and the command chooses no other UUID.
	exitRotationNotFresh = 4
	// exitRotationOutcomeUnknown: the commit got no answer that says what became of it; the same
	// UUID run again answers exitRotated or a retry.
	exitRotationOutcomeUnknown = 5
)

// rotationLine is the one JSON line a rotation that answers exitRotated writes.
type rotationLine struct {
	Result      store.RotationResult `json:"result"`
	Generation  string               `json:"generation"`
	Predecessor string               `json:"predecessor"`
}

// auditGenerationRotate makes fresh the active source generation of the broker's audit rows
// (store.RotateAuditGeneration), the step a database move or restore runs on its destination
// before any writer or exporter resumes. It reads no broker setting but BROKER_DATABASE_URL
// (config.LoadDatabase) and signs in to that database as the server does (openStore), as the
// login the migrations run as: the fence takes the audit table in a mode only its owner may. It
// binds no listener and migrates nothing. SIGINT or SIGTERM cancels it.
//
// It exits exitRotated with one JSON line, {"result":"rotated"|"already-active","generation":…,
// "predecessor":…}, or another exit with nothing on standard output and one line on standard
// error naming the reason.
func auditGenerationRotate(ctx context.Context, freshArg string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	refuse := func(exit int, err error) int {
		fmt.Fprintf(stderr, "%s: %s\n", auditGenerationRotateForm, strings.Join(strings.Fields(err.Error()), " "))
		return exit
	}
	fresh, err := uuid.Parse(freshArg)
	if err != nil || fresh == uuid.Nil {
		return refuse(exitRotationUsage, fmt.Errorf("%q is not a fresh UUID", freshArg))
	}
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		return refuse(exitRotationUsage, err)
	}
	if err := pgdsn.Refusal(store.DSNSetting, cfg.DatabaseURL); err != nil {
		return refuse(exitRotationUsage, err)
	}
	if _, err := pgxpool.ParseConfig(cfg.DatabaseURL); err != nil {
		return refuse(exitRotationUsage, pgdsn.ConnectError(store.DSNSetting, cfg.DatabaseURL, err))
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return refuse(exitRotationFailed, err)
	}
	defer st.Close()
	rotation, err := store.RotateAuditGeneration(ctx, st, fresh)
	switch {
	case errors.Is(err, store.ErrAuditFenceTimeout):
		return refuse(exitRotationFenceTimeout, err)
	case errors.Is(err, store.ErrAuditGenerationNotFresh):
		return refuse(exitRotationNotFresh, err)
	case errors.Is(err, store.ErrAuditRotationOutcomeUnknown):
		return refuse(exitRotationOutcomeUnknown, err)
	case err != nil:
		return refuse(exitRotationFailed, err)
	}
	// A struct of three strings always marshals, and the rotation is committed by now: no
	// failure exit may follow it.
	line, _ := json.Marshal(rotationLine{Result: rotation.Result, Generation: rotation.Generation.String(), Predecessor: rotation.Predecessor.String()})
	fmt.Fprintf(stdout, "%s\n", line)
	return exitRotated
}
