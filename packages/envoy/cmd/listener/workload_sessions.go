package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/awssdk"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/session"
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
	iam, err := awssdk.RDSSignIn(EnvLoginDatabaseURL, databaseURL)
	if err != nil {
		return nil, err
	}
	mint, err := awssdk.DatabaseSignIn(ctx, iam)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EnvLoginDatabaseURL, err)
	}
	var opts []store.Option
	if mint != nil {
		opts = append(opts, store.WithTokenMinter(mint))
	}
	database, err := logindb.Open(ctx, EnvLoginDatabaseURL, databaseURL, listenerLoginDatabaseDial, opts...)
	if err != nil {
		return nil, err
	}
	record := envoystore.New(database.Pool, database.Schema)
	return &listenerWorkloads{
		sessions: workloadsession.New(config, record, listenerIdentityWaitArm(identityGiveUpBuild), clock.Real()),
		routes:   &workloadsession.Routes{Config: config, Store: record, Caller: listenerWorkloadCaller},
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

// registrationRoutes is the owner's routes, and nil where the listener takes no workload session. A
// registration takes only a name that the listener's record of the sessions it knows ties to the
// account's own person or project, or to nobody (knownTiedElsewhere).
func (l *listenerWorkloads) registrationRoutes(known knownSessionReader) *workloadsession.Routes {
	if l == nil {
		return nil
	}
	routes := *l.routes
	routes.TiedElsewhere = knownTiedElsewhere(known)
	return &routes
}

// knownSessionReader reads the listener's record of a session it knows (session.KnownSessions).
type knownSessionReader interface {
	Read(ctx context.Context, sessionID string) (session.KnownSession, bool, error)
}

// knownTiedElsewhere is the listener's workloadsession.Routes.TiedElsewhere: a session the listener
// knows is another principal's, unless its record is of the account's own person or project
// (knownSessionOf).
func knownTiedElsewhere(known knownSessionReader) func(context.Context, string, workloadsession.Account) (bool, error) {
	return func(ctx context.Context, sessionID string, account workloadsession.Account) (bool, error) {
		record, found, err := known.Read(ctx, sessionID)
		if err != nil {
			return false, err
		}
		return found && !knownSessionOf(record, account), nil
	}
}

// knownSessionOf reports whether record, the listener's record of a session it knows, is a session
// of account's own person or project: its registration recorded a principal of the account's person,
// whatever projects its token named and whether it only read, or the project's own principal, which
// a project's workload session registers with. A record whose principal nobody knows, or that names
// none, is no account's.
func knownSessionOf(record session.KnownSession, account workloadsession.Account) bool {
	if !record.PrincipalRecorded || record.Principal == "" {
		return false
	}
	if person := account.Person(); person != "" {
		return strings.EqualFold(ciphertoken.PersonBehind(record.Principal), person)
	}
	return record.Principal == account.Principal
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
