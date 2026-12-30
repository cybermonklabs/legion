package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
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
		fmt.Fprintf(stderr, "%s: changed nothing: %v\n", reconcileServiceEndsCommand, err)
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
		return reconciled{}, nil, endsUnread("the login's database", err)
	}
	atBroker, err := r.broker.Ends(ctx)
	if err != nil {
		return reconciled{}, nil, endsUnread("the broker's database", err)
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

// endsUnread names the step that comes first where database lacks the table of the ends: this command makes no table.
func endsUnread(database string, err error) error {
	if store.IsUndefinedTable(err) {
		return fmt.Errorf("%s has no table of the ends: start a copy of this release, which makes it, and run this again: %w", database, err)
	}
	return fmt.Errorf("%s: %w", database, err)
}

func (r reconciler) endAtBroker(ctx context.Context, end serviceends.End) (met enroll.Inspection, err error) {
	err = pgx.BeginTxFunc(ctx, r.broker.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		met, err = r.enrollments.EndService(ctx, tx, end)
		return err
	})
	return met, err
}
