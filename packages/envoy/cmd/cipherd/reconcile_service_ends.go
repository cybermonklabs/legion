package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/oidc"
)

const reconcileServiceEndsCommand = "reconcile-service-ends"

func runReconcileServiceEnds(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if !noArgument(args, stderr) {
		return 2
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		return 2
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		return 1
	}
	defer st.Close()
	login, err := openLoginDatabase(ctx, cfg, st, nil)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", reconcileServiceEndsCommand, err)
		return 1
	}
	defer login.Close()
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
		return 1
	}
	r := reconciler{login: ends.Store{Pool: login.Pool, Schema: login.Schema}, broker: serviceends.Store{Pool: st.Pool}, enrollments: enrollments}
	changed, failed := r.run(ctx)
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

func (r reconciler) run(ctx context.Context) (changed reconciled, failed []error) {
	return changed, failed
}
