// Package waysback runs, inside one transaction, the ways back that take a daemon store back to an
// earlier release: those of the migrations the store recorded and that release does not hold, and
// the procedures of packages/daemon/internal/store whose change that release lacks
// (docs/kubernetes/the-ways-back-a-rollback-runs.md).
package waysback

import (
	"context"
	"io"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The exit codes of legiond ways-back.
const (
	ExitDone    = 0
	ExitError   = 1
	ExitUsage   = 2
	ExitRefused = 3
)

type Options struct {
	DSN      string
	Manifest Manifest
	// Plan reads and prints what a run would do, in a read-only transaction that takes no lock.
	Plan bool
	// Projects names the projects that roll back where no migration's way back runs.
	Projects []string
	// Migrations are the newer release's migrations; nil reads the embedded ones.
	Migrations []migrations.Migration
	// SQLFiles holds every .sql file of packages/daemon/internal/store by name.
	SQLFiles map[string]string
	Out      io.Writer
}

type Result struct {
	Code       int
	Selected   []Selected
	Procedures []ProcedureRun
	Projects   []string
	// Deleted counts the queued outbox rows deleted, by kind.
	Deleted  map[string]int64
	Refusals []string
	Daemons  []string
	// Kept are the selected versions that stay recorded.
	Kept []int
}

type Selected struct {
	Version int
	Name    string
	WayBack bool
}

type ProcedureRun struct {
	File, Feature string
	Projects      []string
}

func Run(ctx context.Context, o Options) Result {
	return Result{}
}
