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
	"github.com/sjawhar/envoy/internal/oidc"
)

const reconcileServiceEndsCommand = "reconcile-service-ends"

func runReconcileServiceEnds(ctx context.Context, stdout, stderr io.Writer) int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		return 2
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
	// This command verifies no token, so it asks no issuer for its keys.
	identities, err := identityboot.Open(ctx, cfg.Identity, func(_ context.Context, issuer string) (*oidc.Keys, error) { return oidc.NewKeysAt(issuer), nil })
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		return 2
	}
	enrollments, err := enroll.New(&enroll.Service{
		Store: st, Skew: time.Duration(cfg.ProofSkewSeconds) * time.Second, Subjects: identities.Registry, ActorPilot: cfg.ActorPilot,
	}, requests.PendingEnder{})
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		return 2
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
	for _, end := range mergeEnds(atLogin, atBroker) {
		met, err := r.endAtBroker(ctx, end)
		if err != nil {
			failed = append(failed, fmt.Errorf("the broker's database: the end of the %s %s: %w", end.Kind, end.Record, err))
		} else {
			changed.logins += met.NewLogins
			changed.enrollments += met.NewEnrollments
			if !slices.ContainsFunc(atBroker, func(stored serviceends.End) bool { return sameRecord(stored, end) && stored.At.Equal(end.At) }) {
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

// endsUnread names the step that comes first where database came back from a backup of an older release: no
// command applies a migration.
func endsUnread(database string, err error) error {
	if store.IsUndefinedTable(err) {
		return fmt.Errorf("%s has no table of the ends yet: start one copy of this release that gets no calls, which makes the table, and run this again: %w", database, err)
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

func sameRecord(a, b serviceends.End) bool { return a.Kind == b.Kind && a.Record == b.Record }

// mergeEnds answers one end for each pod and each account of both sides: a pod's earliest and an account's
// latest, with the reason and the operator of that one.
func mergeEnds(sides ...[]serviceends.End) []serviceends.End {
	var merged []serviceends.End
	for _, end := range slices.Concat(sides...) {
		i := slices.IndexFunc(merged, func(have serviceends.End) bool { return sameRecord(have, end) })
		switch {
		case i < 0:
			merged = append(merged, end)
		case end.Kind == serviceends.KindPod && end.At.Before(merged[i].At), end.Kind == serviceends.KindAccount && end.At.After(merged[i].At):
			merged[i] = end
		}
	}
	return merged
}
