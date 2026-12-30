package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

const reconcileServiceEndsCommand = "reconcile-service-ends"

// reconcileSkew is the most that a stack can allow its clocks, since the command does not know what this one allows: with
// less, a machine login of an ended account could stay and nobody would see it. With more than the stack's own, a
// machine whose token is a few minutes younger than the end logs in once more.
const reconcileSkew = config.MaxProofSkewSeconds * time.Second

func runReconcileServiceEnds(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := config.LoadDatabases(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		return 2
	}
	if cfg.NATS.LoginDatabaseURL == "" {
		fmt.Fprintf(stderr, "%s: %s is not set, so the login's tables are those in the broker's database\n", reconcileServiceEndsCommand, config.NATSLoginDatabaseVariable)
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: the broker's database: %v\n", reconcileServiceEndsCommand, err)
		return exitUnknown
	}
	defer st.Close()
	login, err := openLoginDatabase(ctx, cfg, st, nil)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		// A login's database of its own is not connected to before the first read, so only its setting is refused here.
		if cfg.NATS.LoginDatabaseURL != "" {
			return 2
		}
		return exitUnknown
	}
	defer login.Close()
	if err := bringTables(ctx, st, login); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		return exitUnknown
	}
	subjects, err := identityboot.Subjects(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		return exitUnknown
	}
	enrollments, err := enroll.New(&enroll.Service{Store: st, Skew: reconcileSkew, Subjects: subjects}, requests.PendingEnder{})
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		return exitUnknown
	}
	r := reconciler{login: ends.Store{Pool: login.Pool, Schema: login.Schema}, broker: serviceends.Store{Pool: st.Pool}, enrollments: enrollments}
	changed, failed, err := r.run(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "%s: stored no end: %v\n", reconcileServiceEndsCommand, err)
		return exitUnknown
	}
	fmt.Fprintf(stdout, "ends stored in the login's database: %d\nends stored in the broker's database: %d\nmachine logins ended: %d\nenrollments ended: %d\n",
		changed.login, changed.broker, changed.logins, changed.enrollments)
	for _, err := range failed {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
	}
	if len(failed) != 0 {
		fmt.Fprintf(stderr, "%s: not finished: run it again\n", reconcileServiceEndsCommand)
		return 1
	}
	return 0
}

// bringTables makes in both databases what a copy's start would make there, for a run on a restored backup before any
// copy starts. While a copy serves it makes nothing and refuses a database that lacks a table. That a copy serves, the
// broker's database tells for both, by the copies' beats: the login's database has no record of the copies that use it.
func bringTables(ctx context.Context, st *store.Store, login *loginDatabase) error {
	const brokers, logins = "the broker's database", "the login's database"
	brokerDue, err := tablesDue(ctx, st.Pool, st.CheckVersions, false)
	if err != nil {
		return fmt.Errorf("changed nothing: %s: %w", brokers, err)
	}
	loginDue, err := tablesDue(ctx, login.Pool, login.CheckVersions, !login.Apart())
	if err != nil {
		return fmt.Errorf("changed nothing: %s: %w", logins, err)
	}
	var lacking []string
	if brokerDue {
		lacking = append(lacking, brokers)
	}
	if loginDue {
		lacking = append(lacking, logins)
	}
	if len(lacking) == 0 {
		return nil
	}
	err = enroll.RefuseBesideServing(ctx, st.Pool)
	var serving *enroll.StillServingError
	switch {
	case errors.As(err, &serving):
		return fmt.Errorf("changed nothing: %s: tables of this release are missing, and this command makes them only while no copy serves: stop each copy and run it again, or let a copy of this release start first: %w", strings.Join(lacking, " and "), err)
	case err != nil:
		return fmt.Errorf("changed nothing: %s: %w", brokers, err)
	}
	if brokerDue {
		if err := st.Migrate(ctx); err != nil {
			return fmt.Errorf("stored no end: make the tables of this release in %s: %w", brokers, err)
		}
	}
	if loginDue {
		if err := login.Migrate(ctx); err != nil {
			return fmt.Errorf("stored no end: make the tables of this release in %s: %w", logins, err)
		}
	}
	return nil
}

type reconciler struct {
	login       ends.Store
	broker      serviceends.Store
	enrollments *enroll.Service
}

type reconciled struct{ login, broker, logins, enrollments int }

// run gives each side what the other one has, and goes on after an end that it could not give. It ends what an
// end takes on the broker's side also where that side has the end already: a restore of an older backup can
// bring back a machine login or an enrollment beside it.
func (r reconciler) run(ctx context.Context) (changed reconciled, failed []error, err error) {
	atLogin, err := r.login.Ends(ctx)
	if err != nil {
		return reconciled{}, nil, fmt.Errorf("the login's database: %w", err)
	}
	atBroker, err := r.broker.Ends(ctx)
	if err != nil {
		return reconciled{}, nil, fmt.Errorf("the broker's database: %w", err)
	}
	for _, end := range serviceends.Merge(atLogin, atBroker) {
		met, err := r.endAtBroker(ctx, end)
		if err != nil {
			failed = append(failed, fmt.Errorf("the broker's database: the end of the %s %s: %w", end.Kind, end.Record, err))
		} else {
			changed.logins += met.NewLogins
			changed.enrollments += met.NewEnrollments
			if !slices.ContainsFunc(atBroker, func(stored serviceends.End) bool { return stored.Names(end) && stored.At.Equal(end.At) }) {
				changed.broker++
			}
		}
		taken, err := r.login.Take(ctx, end)
		if err != nil {
			failed = append(failed, fmt.Errorf("the login's database: the end of the %s %s: %w", end.Kind, end.Record, err))
		} else if taken {
			changed.login++
		}
	}
	return changed, failed, nil
}

func (r reconciler) endAtBroker(ctx context.Context, end serviceends.End) (met enroll.Inspection, err error) {
	err = pgx.BeginTxFunc(ctx, r.broker.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		met, err = r.enrollments.EndService(ctx, tx, end)
		return err
	})
	return met, err
}
