package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/workloadsession"
	"github.com/sjawhar/envoy/internal/workloadsession/envoystore"
	"github.com/sjawhar/envoy/listenerwire"
)

// The settings of the listener's workload sessions (internal/workloadsession): the issuers whose
// workloads sign in as sessions, the accounts of those workloads, and the NATS login's database,
// where Envoy keeps the record of each session's assignment that its NATS auth service reads too.
const (
	EnvWorkloadIssuers  = "ENVOY_WORKLOAD_ISSUERS"
	EnvWorkloadAccounts = "ENVOY_WORKLOAD_ACCOUNTS"
	EnvLoginDatabaseURL = "ENVOY_LOGIN_DATABASE_URL"
)

// The owner's registration routes of a workload session's assignment.
const (
	workloadAssignmentsRoute = "/v1/session-assignments"
	workloadReleaseRoute     = "/v1/session-assignments/release"
)

const listenerLoginDatabaseDial = 5 * time.Second

// listenerWorkloads is the listener's sign-in of workload sessions and its registration routes.
type listenerWorkloads struct {
	sessions *workloadsession.Sessions
	routes   *workloadsession.Routes
	database *logindb.Database
}

// resolveListenerWorkloads reads the listener's workload settings, and answers nil where
// ENVOY_WORKLOAD_ISSUERS names no issuer. A listener that lists issuers takes broker tokens too
// (ENVOY_BROKER_URL and the rest), since a workload session signs in through the same verifier of
// DPoP-bound tokens, and names the NATS login's own database, where the record stands.
func resolveListenerWorkloads(ctx context.Context, getenv func(string) string, brokers listenerBrokerConfig) (*listenerWorkloads, error) {
	config, err := workloadsession.LoadConfig(getenv, workloadsession.Settings{
		Issuers: EnvWorkloadIssuers, Accounts: EnvWorkloadAccounts, Owner: workloadsession.EnvoyOwner, OwnerForm: workloadsession.EnvoyOwnerForm,
	})
	if err != nil {
		return nil, err
	}
	databaseURL := strings.TrimSpace(getenv(EnvLoginDatabaseURL))
	if !config.Enabled() {
		if databaseURL != "" {
			return nil, fmt.Errorf("%s is set, and %s names no issuer: only the record of the workload sessions' assignments reads it; unset %s, or set %s",
				EnvLoginDatabaseURL, EnvWorkloadIssuers, EnvLoginDatabaseURL, EnvWorkloadIssuers)
		}
		return nil, nil
	}
	if databaseURL == "" {
		return nil, fmt.Errorf("%s names issuers, and %s is not set: name the NATS login's own database (BROKER_NATS_LOGIN_DATABASE_URL), where Envoy keeps the record of each session's assignment",
			EnvWorkloadIssuers, EnvLoginDatabaseURL)
	}
	if !brokers.configured() {
		return nil, fmt.Errorf("%s names issuers, and %s is not set: a workload session signs in with a DPoP-bound token, which this listener checks only where it takes broker tokens too",
			EnvWorkloadIssuers, EnvBrokerURL)
	}
	database, err := logindb.Open(ctx, EnvLoginDatabaseURL, databaseURL, listenerLoginDatabaseDial)
	if err != nil {
		return nil, err
	}
	store := envoystore.New(database.Pool, database.Schema)
	return &listenerWorkloads{
		sessions: workloadsession.New(config, store, listenerIdentityWaitArm(identityGiveUpBuild), clock.Real()),
		routes:   &workloadsession.Routes{Config: config, Store: store, Caller: listenerWorkloadCaller},
		database: database,
	}, nil
}

// describe is the boot line of the listener's workload sessions.
func (l *listenerWorkloads) describe() string {
	if l == nil {
		return "workload sessions: off (" + EnvWorkloadIssuers + " names no issuer)"
	}
	return fmt.Sprintf("workload sessions: on, the record in the schema %s of %s", l.database.Schema, EnvLoginDatabaseURL)
}

// registrationRoutes is the owner's routes, and nil where the listener takes no workload session.
func (l *listenerWorkloads) registrationRoutes() *workloadsession.Routes {
	if l == nil {
		return nil
	}
	return l.routes
}

// verifierSessions is what the verifier of DPoP-bound tokens answers workload tokens from, and nil
// where the listener takes none.
func (l *listenerWorkloads) verifierSessions() ciphertoken.Sessions {
	if l == nil {
		return nil
	}
	return l.sessions
}

// listenerWorkloadCaller is the caller of a registration route: the identity the listener's API
// verified from the caller's own identity token (ENVOY_OIDC_ISSUER or ENVOY_OIDC_GOOGLE_AUDIENCE).
// A request that came in by any other credential, a broker token, the shared token or none, names
// no owner.
func listenerWorkloadCaller(w http.ResponseWriter, r *http.Request) (string, bool) {
	if owner := verifiedPrincipal(r); owner != "" {
		return owner, true
	}
	writeJSON(w, http.StatusUnauthorized, listenerwire.APIError{
		Error: "a session's assignment is registered by its account's owner, with the owner's own identity token (Authorization: Bearer)",
	})
	return "", false
}

// registerWorkloadRoutes registers the owner's routes, where the listener takes workload sessions.
func registerWorkloadRoutes(v1 privateRoutes, routes *workloadsession.Routes) {
	if routes == nil {
		return
	}
	v1.HandleFunc(workloadAssignmentsRoute, routes.Register)
	v1.HandleFunc(workloadReleaseRoute, routes.Release)
}

// workloadUnavailable is the code and the words of a workload session's refusal that the caller
// tries again, and false for every other refusal: a move not yet in force, a record that could not
// be read, and an issuer whose keys could not be read.
func workloadUnavailable(err error) (string, string, bool) {
	switch {
	case errors.Is(err, ciphertoken.ErrAssignmentFencing):
		return listenerwire.CodeAssignmentFencing, "the session's move is recorded, and it is admitted once the old assignment's refusal is in force; try again", true
	case errors.Is(err, ciphertoken.ErrAssignmentsUnread):
		return listenerwire.CodeAssignmentsUnavailable, "the record of the sessions' assignments could not be read; try again", true
	case errors.Is(err, ciphertoken.ErrWorkloadIssuerDown):
		return listenerwire.CodeIdentityUnchecked, "the workload token's issuer could not be read for its keys; try again in a minute", true
	}
	return "", "", false
}

// workloadRetried reports whether err is a workload session's refusal that the caller tries again
// (workloadUnavailable).
func workloadRetried(err error) bool {
	_, _, retried := workloadUnavailable(err)
	return retried
}
