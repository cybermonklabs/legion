// Command dispatch-migration-locks applies one set of Dispatch's migrations to one database, as a
// deployed runner does, and logs as JSON to standard error:
//
//	dispatch-migration-locks --set <dir> [--index-build-timeout <duration>] [--retry-budget <duration>] [--test-lock-timeout <duration>] [--watch-completion]
//
// This package's tests start it as the runner whose locks they judge
// (internal/dispatch/store/README.md); it is no command to run by hand. The database is the one that
// DISPATCH_MIGRATION_LOCKS_DATABASE_URL names, and the set is <dir>/migrations. Index-build and retry
// durations are options of this one run; the test-only lock timeout changes its newly opened store.
// Zero keeps production's settings.
// Watched children use descriptors 3 and 4 for completion and acknowledgment, and descriptor 5
// for their append-only ownership ledger. The observer censuses the existing pool before closure.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	databaseURLVariable = "DISPATCH_MIGRATION_LOCKS_DATABASE_URL"
	applyFailed         = "dispatch-migration-locks: the migration set failed"
	completionFailed    = "dispatch-migration-locks: the completion census failed"
	ownershipFailed     = "dispatch-migration-locks: the connection ownership observation failed"
)

func main() {
	set := flag.String("set", "", "a directory whose migrations/ holds the set to apply")
	var options store.MigrateOptions
	flag.DurationVar(&options.IndexBuildTimeout, "index-build-timeout", 0, "the lock bound of a concurrent index build or drop; zero keeps production's")
	flag.DurationVar(&options.RetryBudget, "retry-budget", 0, "the budget of the run's timed-out attempts and pauses; zero keeps production's")
	lockingTimeoutForTest := flag.Duration("test-lock-timeout", 0, "test-only lock timeout of the child store; zero keeps production's")
	watchCompletion := flag.Bool("watch-completion", false, "keep the completed runner's pool open until the watcher acknowledges its final census")
	ownershipRun := flag.String("ownership-run", "", "the watched invocation's ownership run identity")
	ownershipChild := flag.String("ownership-child", "", "the watched invocation's unique ownership child identity")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err, observationErr := apply(ctx, *set, options, *lockingTimeoutForTest, *watchCompletion, *ownershipRun, *ownershipChild)
	stop()
	if err != nil {
		slog.Error(applyFailed, "error", err.Error())
	}
	if observationErr != nil {
		slog.Error(ownershipFailed, "error", observationErr.Error())
	}
	if err != nil || observationErr != nil {
		os.Exit(1)
	}
}

func apply(ctx context.Context, set string, options store.MigrateOptions, lockingTimeoutForTest time.Duration, watchCompletion bool, ownershipRun, ownershipChild string) (ordinary, observation error) {
	var completed, acknowledged *os.File
	var invocation *ownershipInvocation
	var database *store.Store
	completionCtx := ctx
	defer func() {
		if invocation != nil {
			invocation.sealAndJoin()
		}
		if database != nil {
			database.Pool.Close()
		}
		if invocation != nil {
			invocation.sealAndJoin()
			_ = invocation.closeWriter()
			observation = invocation.err()
		}
	}()
	if !watchCompletion && (ownershipRun != "" || ownershipChild != "") {
		return fmt.Errorf("ownership identities require --watch-completion"), nil
	}
	var openOptions []store.OpenOption
	if watchCompletion {
		writer := os.NewFile(5, "migration-ownership-ledger")
		invocation = newOwnershipInvocation(ctx, ownershipRun, ownershipChild, writer)
		if ownershipRun == "" || ownershipChild == "" {
			invocation.fail(fmt.Errorf("watched ownership requires nonempty run and child identities"))
			return nil, nil
		}
		info, err := writer.Stat()
		if err != nil {
			invocation.fail(fmt.Errorf("inspect the ownership ledger: %w", err))
			return nil, nil
		}
		if !info.Mode().IsRegular() || info.Size() != 0 {
			invocation.fail(fmt.Errorf("the ownership ledger must be an empty regular file"))
			return nil, nil
		}
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, writer.Fd(), syscall.F_GETFL, 0)
		if errno != 0 || flags&syscall.O_APPEND == 0 || flags&syscall.O_ACCMODE == syscall.O_RDONLY {
			invocation.fail(fmt.Errorf("the ownership ledger must be open for append: %v", errno))
			return nil, nil
		}
		ctx = invocation.ctx
		openOptions = append(openOptions, store.WithConnectionObservationForTest(invocation.hooks()))
		if err := syscall.SetNonblock(4, true); err != nil {
			return fmt.Errorf("prepare the completion census acknowledgment pipe: %w", err), nil
		}
		completed = os.NewFile(3, "migration-completed")
		acknowledged = os.NewFile(4, "migration-completion-acknowledged")
		defer completed.Close()
		defer acknowledged.Close()
	}
	var err error
	database, err = store.Open(ctx, os.Getenv(databaseURLVariable), openOptions...)
	if err != nil {
		return err, nil
	}
	if lockingTimeoutForTest != 0 {
		database.SetLockingTimeoutForTest(lockingTimeoutForTest)
	}
	err = database.MigrateSet(ctx, os.DirFS(set), options)
	if watchCompletion {
		if censusErr := awaitCompletionCensus(completionCtx, completed, acknowledged); censusErr != nil {
			slog.Error(completionFailed, "error", censusErr.Error())
			if err == nil {
				return censusErr, nil
			}
		}
	}
	return err, nil
}

func awaitCompletionCensus(ctx context.Context, completed, acknowledged *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() {
		_ = completed.Close()
		_ = acknowledged.Close()
	})
	defer stop()
	if _, err := completed.Write([]byte{1}); err != nil {
		return fmt.Errorf("notify the watcher that migration work ended: %w", err)
	}
	var ack [1]byte
	if _, err := io.ReadFull(acknowledged, ack[:]); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("wait for the watcher's completion census: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if ack[0] != 1 {
		return fmt.Errorf("invalid completion census acknowledgment: %d", ack[0])
	}
	return nil
}
