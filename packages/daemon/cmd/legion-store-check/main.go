// Command legion-store-check says whether this build of the Legion daemon takes over a project's
// store without losing stored work. It restores a dump of the store on a scratch server, runs the
// build's migration and the store-only part of its boot on copies, compares every row before and
// after, and refuses each difference that reviewed.json does not explain.
//
// The dump is code: a restore and a migration run what it holds. So a user without special rights
// runs both, and the check refuses code that no migration of the build makes. It cannot close the
// network around the scratch server; whoever starts it must.
package main

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

//go:embed reviewed.json
var reviewedJSON []byte

const (
	exitOK      = 0
	exitUnknown = 2
	exitRefused = 3
)

type inputs struct {
	dump, record, dsn, artifacts string
}

func main() {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	forgetPostgresVariables()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, inputs{
		dump:      os.Getenv("SNAPSHOT_DUMP"),
		record:    os.Getenv("SNAPSHOT_RECORD"),
		dsn:       os.Getenv("SCRATCH_DSN"),
		artifacts: os.Getenv("CHECK_ARTIFACTS"),
	}, reviewedJSON, os.Stdout)
	stop()
	os.Exit(code)
}

func forgetPostgresVariables() {
	for _, setting := range os.Environ() {
		if name, _, _ := strings.Cut(setting, "="); strings.HasPrefix(name, "PG") {
			_ = os.Unsetenv(name)
		}
	}
	_ = os.Setenv("PGPASSFILE", os.DevNull)
}

func run(ctx context.Context, in inputs, reviewed []byte, out io.Writer) int {
	r := &report{out: out, Steps: []stepResult{}, Findings: []finding{}, Groups: []*group{}, Notes: []word{}}
	for _, setting := range []struct{ name, value string }{
		{"SNAPSHOT_DUMP", in.dump}, {"SCRATCH_DSN", in.dsn}, {"CHECK_ARTIFACTS", in.artifacts},
	} {
		if setting.value == "" {
			return r.end(in.artifacts, unknown("%s is not set", word(setting.name)))
		}
	}
	m, err := loadManifest(reviewed)
	if err != nil {
		return r.end(in.artifacts, unknown("reviewed.json does not load: %s", word(err.Error())))
	}
	c := &check{in: in, manifest: m, report: r}
	err = guarded(func() error { return c.run(ctx) })
	switch {
	case ctx.Err() != nil && err != nil:
		err = unknown("the check was stopped before it finished")
	case errors.Is(err, errPanicked):
		err = unknown("the check itself failed, so it says nothing about this store")
	}
	return r.end(in.artifacts, err)
}
