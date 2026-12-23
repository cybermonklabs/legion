// Package natscallout is the NATS auth service: the hub sends it the authorization of every
// connection its configuration lists no static user for (nats-server's auth callout, config mode),
// and it answers with a NATS user of that connection's own, or refuses it.
//
// A connection presents one of three credentials. A session sends its broker access token in the
// CONNECT's token field and, in its signature field, a proof of the key the token is bound to over
// the server's own per-connection nonce (ciphertoken.VerifyConnectionProof); it is answered with
// its own delivery channel and nothing of another session's (natsgrant.Session), and refused while
// Dispatch holds the person its token names (decideSession). A service sends the CONNECT user
// for its profile (config.NATSService.Users) and its platform token as the password: a projected
// Kubernetes ServiceAccount token or, where the profile allows, a VM's Google identity token.
// The broker verifies that token and answers with the one grant whose entry in
// BROKER_NATS_SERVICES matches the verified account and the requested user. The operator's entry
// is also asked for by the hold's census user and by each store account's operator user, each
// admitted only while the writer hold is held (decideOperator). ClickHouse's NATS reader, Redpanda
// Connect, sends user "clickhouse" (natscred.ClickHouseUser) and, as the password, a NATS user JWT
// that the issuer BROKER_NATS_CLICKHOUSE_ISSUER names signed, a bearer as a service's platform
// token is; it is answered with natsgrant.ClickHouse (decideClickHouse). Every other connection is
// refused. Each user is placed in the account that BROKER_NATS_ACCOUNT names, unless the layout
// step its server's tags name places it elsewhere (requestLayout), and the hold's census user
// always in the system account.
//
// The service runs inside the secrets broker (cmd/cipherd), whose replicas each subscribe the
// authorization subject in one queue group, so a stopped replica delays no connection.
package natscallout

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// Deps is what the service asks of the broker it runs in.
type Deps struct {
	// Introspect is what the broker knows of one of its access tokens: the provider's own
	// introspection, in the broker's process, as the NATS auth service's reader
	// (cmd/cipherd's natsIntrospect), so it holds a token to its entry's binding.
	Introspect func(ctx context.Context, token string) (oauthwire.Introspection, error)
	// ServiceToken verifies a service's platform identity token for the NATS audiences
	// (PlatformTokens, over the identity registry's NATS verifiers) and answers the caller it
	// names: its account, the name of the issuer that signed it, and when the token was issued and
	// expires.
	ServiceToken func(ctx context.Context, raw string) (identity.Caller, error)
	// Now is the wall clock for proofs, token and hold expiries, operator lifetime and the
	// issueless allowance. It is time.Now unless a test replaces it.
	Now func() time.Time
	// Clock times requests (arrival, budget deadline and remaining budget, the hub's wait, and
	// recorded duration), the heartbeat, Livez and the tally log intervals. Nil, which every
	// deployment leaves it, is clock.Real(). A fake's deadline context reports no deadline for
	// hold.Gate.checkUntil to read, so a test that passes a fake uses no hold gate.
	Clock clock.Clock
	// Log is where the service's reporter writes the refusals, failed answers and drops it
	// counted: a line for each kind at most once a minute and one more as the replica closes, each
	// key with its first event's detail, which for a refusal names the connection's host, and never
	// a credential (reportWhileRunning). Nil logs nothing.
	Log *slog.Logger
	// Metrics is the registry the service's decisions are counted on (NewMetrics); nil counts
	// nothing.
	Metrics *Metrics
	// Hold is the view of the writer hold's row in the broker's Postgres (NewHoldView), which
	// decides the operator's grant and, while it cannot be read, refuses every other client. Every
	// decision made through these Deps reads it, so they share its floor. Nil is a broker whose
	// BROKER_NATS_HOLD_READ is false: nothing reads the row, and every decision is answered as if
	// the row held released.
	Hold *HoldView
	// ClickHouseIssuer is BROKER_NATS_CLICKHOUSE_ISSUER as config.ParseNATSClickHouseIssuer reads
	// it: the public key of the account key that signs ClickHouse's NATS user JWTs, whose seed the
	// deployment holds and the broker never does. Empty admits no such credential.
	ClickHouseIssuer string
}

func (d Deps) now() time.Time {
	if d.Now == nil {
		return time.Now()
	}
	return d.Now()
}

// clock is Clock, or clock.Real() where Clock is nil.
func (d Deps) clock() clock.Clock {
	if d.Clock == nil {
		return clock.Real()
	}
	return d.Clock
}

// Request is what the server asks about one connection, read from its authorization request.
type Request struct {
	// UserNkey is the user key the server made for this connection, which the answer's user
	// must name; ServerID is the server, which the answer's audience must name.
	UserNkey, ServerID string
	// Nonce is the nonce the server sent this connection, which a session's proof signs.
	Nonce string
	// Token and Sig are the CONNECT's token and signature fields: a session's access token
	// and its proof, which nats.go sends base64url-encoded.
	Token, Sig string
	// User and Password are the CONNECT's user and password: a service's profile user, one that
	// natscred.IsServiceUser takes, and its platform identity token; or natscred.ClickHouseUser and
	// ClickHouse's user JWT.
	User, Password string
	// Host is the client's address, for the log.
	Host string
	// ServerTags are the server's tags, which nats-server copies from its configuration into each
	// authorization request (server/auth_callout.go, claim.Server.Tags), lowercased: the step tag
	// that names the server's layout step among them (requestLayout).
	ServerTags []string
}

// Decision is the user the service answers a connection with.
type Decision struct {
	// Name is the user's name, "session/<id>", "<kind>/<machine id or account>" or
	// "clickhouse/<user key>", which the server reports as the connection's authorized user (/connz).
	Name string
	// Grant is what the user may publish and subscribe.
	Grant natsgrant.Permissions
	// Expires is when the user expires: when the credential it was issued for does, and for a
	// session or the operator no later than ten minutes after the decision (sessionLife,
	// operatorLife).
	Expires time.Time
	// Account is the account the user is placed in: the one the layout step of the request's server
	// places it in, the system account for the hold's census user, and "" for the account
	// BROKER_NATS_ACCOUNT names (admit).
	Account string
}

// The credential kinds a request is decided as, the kind label of the decision counter.
const (
	credentialSession    = "session"
	credentialService    = "service"
	credentialClickHouse = "clickhouse"
	credentialNone       = "none"
)

// Refusal is a connection the service refuses. Reason is the one line the server is answered with,
// and names nothing of the credential. Label is the decision counter's reason label, one fixed
// word per kind of refusal, so a reworded Reason changes no series. Cause, when a step on the
// broker's side failed, is why: it is never answered, and the reporter's line carries it in the
// label's first detail (answer). The credential the connection presented is the request's own
// (credentialKind), which the answer reads where it counts.
type Refusal struct {
	Label, Reason string
	Cause         error
}

func (r *Refusal) Error() string { return r.Reason }

func refuse(label, reason string) *Refusal {
	return &Refusal{Label: label, Reason: reason}
}

// because records cause as r's Cause, for the reporter's line.
func (r *Refusal) because(cause error) *Refusal {
	r.Cause = cause
	return r
}

// The reason labels of the decision counter, one per kind of refusal.
const (
	labelNoCredential      = "no_credential"
	labelBrokerUnreachable = "broker_unreachable"
	labelHoldUncheckable   = "hold_uncheckable"
	labelTokenNotLive      = "token_not_live"
	labelMembershipHeld    = "membership_held"
	labelDeadlinePassed    = "deadline_passed"
	labelKeyMismatch       = "key_mismatch"
	labelNotASession       = "not_a_session"
	labelProofInvalid      = "proof_invalid"
	labelNoExpiry          = "no_expiry"
	labelBadSessionID      = "bad_session_id"
	labelServiceToken      = "service_token_not_verified"
	labelTokenTooLong      = "token_too_long"
	labelServiceNotListed  = "service_not_listed"
	labelHeldToProjects    = "held_to_projects"
	labelSystemSubject     = "system_subject"
	labelOpenDirection     = "open_direction"
	labelBudget            = "budget"
	labelServiceFailed     = "service_failed"
	labelUnsealed          = "unsealed"
	labelWaitingBound      = "waiting_bound"
	labelHoldUnknown       = "hold_unknown"
	labelUserJWTInvalid    = "user_jwt_invalid"
	labelLayoutUnknown     = "layout_unknown"
	labelOperatorNotHeld   = "operator_user_not_held"
)

// credentialKind is which credential req presents: a session's token beside a proof and no user,
// a service's profile user (natscred.IsServiceUser) and password, ClickHouse's user and password,
// or none of them.
func credentialKind(req Request) string {
	switch {
	case req.Token != "" && req.Sig != "" && req.User == "":
		return credentialSession
	case natscred.IsServiceUser(req.User) && req.Password != "":
		return credentialService
	case req.User == natscred.ClickHouseUser && req.Password != "":
		return credentialClickHouse
	}
	return credentialNone
}

// serviceGrant is entry's kind's grant, before it is held to the entry's projects. A listener's
// grant denies GitHub's lane, and only the webhook listener's publishes it. An edge listener's
// grant denies both lanes, as a listener's does. Dispatch's grant takes the writes of the
// private-projects bucket (natsgrant.PrivateProjectsWrite), and a listener's and a webhook
// listener's its reads (natsgrant.PrivateProjectsRead): static serving users receive neither.
// An edge listener's grant takes neither, since it holds every session to its own projects already.
// An edge listener's machine id and projects were
// read by config.ParseNATSServices, by the rules natsgrant.Edge holds them to
// (natsgrant.MachineIDToken, bus.CheckListenerMachineID, oauthwire.ValidProjects), so Edge
// refuses none of them; a list it did refuse answers its zero Permissions, no grant, which the
// guard refuses as every empty grant is (guard, natsgrant.OpenDirection). The JetStream reader's
// is natsgrant.JSRead, which reads every stream's and consumer's names and infos and no message,
// and is held to no project: config.ParseNATSServices takes a jsread entry only with *, so
// scopeGrant passes it whole. The leader step-down service's is natsgrant.StepDown, which asks
// the leader of the notification stream or of one of its consumers to step down and reads
// nothing, and is held to no project: config.ParseNATSServices takes a stepdown entry only with
// *, so scopeGrant passes it whole. The OSS Verify find-index runner's is natsgrant.OSSVFind,
// which reads the info of its one durable of the notification stream, pulls its messages and
// acknowledges them, and creates no consumer; the Job that makes that durable is answered with
// natsgrant.OSSVFindConsumers, which creates or updates it and reads its info. Each names a
// consumer of the notification stream, which serves every project, and is held to no project:
// config.ParseNATSServices takes an ossv-find or ossv-find-consumers entry only with *, so
// scopeGrant passes it whole. The topology service's is natsgrant.Topology, which creates and
// updates only the streams and consumers the public topology table declares, and is held to no project:
// config.ParseNATSServices takes a topology entry only with *, so scopeGrant passes it whole. The
// consumer-age job's is natsgrant.ConsumerAge, which reads ClickHouse's durables' infos and the two
// streams' stored messages, and is held to no project the same way. The consumer-drill job's is
// natsgrant.ConsumerDrill, which manages the drill durable and reads the notification stream,
// also without project scope. The proof-frontier grant reaches only Dispatch consumers for the
// entry's validated project list. A proof-frontier entry with any other scope returns zero
// Permissions for the guard to refuse. The operator's grant is the hold row's phase's, which
// decideOperator reads.
func serviceGrant(entry config.NATSService) natsgrant.Permissions {
	switch entry.Kind {
	case config.NATSDispatch:
		return withPublish(natsgrant.Dispatch(entry.MachineID), natsgrant.PrivateProjectsWrite())
	case config.NATSListener:
		return withPublish(natsgrant.Listener(entry.MachineID), natsgrant.PrivateProjectsRead())
	case config.NATSWebhookListener:
		return withPublish(natsgrant.WebhookListener(entry.MachineID), natsgrant.PrivateProjectsRead())
	case config.NATSIntakeReceiver:
		return natsgrant.IntakeReceiver()
	case config.NATSEdgeListener:
		grant, _ := natsgrant.Edge(entry.MachineID, entry.Projects)
		return grant
	case config.NATSDaemon:
		return natsgrant.Daemon()
	case config.NATSMeasure:
		return natsgrant.Measure()
	case config.NATSJSRead:
		return natsgrant.JSRead()
	case config.NATSProofFrontier:
		if entry.AllProjects {
			return natsgrant.Permissions{}
		}
		grant, _ := natsgrant.ProofFrontier(entry.Projects)
		return grant
	case config.NATSStepDown:
		return natsgrant.StepDown()
	case config.NATSOSSVFind:
		return natsgrant.OSSVFind()
	case config.NATSOSSVFindConsumers:
		return natsgrant.OSSVFindConsumers()
	case config.NATSTopology:
		return natsgrant.Topology()
	case config.NATSConsumerAge:
		return natsgrant.ConsumerAge()
	case config.NATSConsumerDrill:
		return natsgrant.ConsumerDrill()
	case config.NATSOwner:
		return natsgrant.Owner()
	case config.NATSCaptureRead:
		return natsgrant.CaptureRead()
	case config.NATSProbe:
		return natsgrant.HoldProbe()
	}
	return natsgrant.Permissions{}
}

// operatorLife is the longest the operator's user lives from its decision, whatever its token's
// life: the server closes the connection at the user's expiry (nats-server client.go, the
// expiration timer), so a long command reconnects and is decided again under the phase the hold
// row holds then, rather than keeping a grant of a phase the row has left.
const operatorLife = 10 * time.Minute

// holdUnknownReason is the refusal of every client but the operator while the hold row cannot be
// read; its label in the decision counter is labelHoldUnknown.
const holdUnknownReason = "hold_unknown: the NATS writer hold cannot be read"

// outsideTheHold is decision, the answer to a client other than the operator, once the hold row
// is known (HoldView), or the refusal hold_unknown while it is not: the row is read once, now,
// inside the decision's budget. Under every known phase the decision stands as it was made, held
// included, since refusing other clients under held is a later step's. With Hold nil nothing is
// read and the decision stands.
func outsideTheHold(ctx context.Context, deps Deps, decision Decision) (Decision, error) {
	if _, err := deps.Hold.phase(ctx); err != nil {
		return Decision{}, refuse(labelHoldUnknown, holdUnknownReason).because(err)
	}
	return decision, nil
}

// operatorNotHeldReason is the refusal of user, a store account's operator user or the hold's
// census user, outside the writer hold or from a server whose layout step declares no store account
// of user's; its label in the decision counter is labelOperatorNotHeld.
func operatorNotHeldReason(user string) string {
	return "operator_user_not_held: the user " + user + " is admitted only while the NATS writer hold is held, where its server's layout step places it"
}

// decideOperator is the answer to the operator entry's verified token, which expires at expiry, for
// user, the CONNECT user it sent, from a server whose layout step is layout's. Its user service is
// answered with natsgrant.Operator of the hold row's phase while the row is known, and of released
// while it is not, so the operator is never refused for the hold's sake and can restore a missing
// or forged row; with no layout step, where it sits in the global account every store moves out of
// at the first hold, a held row also gives it that account's side of those moves
// (globalSourceRows); under a layout step it sits in the step's CLIENTS, which holds no store, so
// there a held row gives it prepare's grant, and the held rows go to each store account's operator
// user. A store account's operator user (natslayout.OperatorUser) is admitted only while the row
// reads held, and only from a server whose layout step declares that store account, into it, with
// the held rows of the streams it holds (natsgrant.OperatorHeldIn) and its side of each of the
// step's moves (moveRows). The hold's census user is admitted only while the row reads held, with no
// layout step and at each, into the system account with natsgrant.HoldCensus. Each user is answered
// under the entry's one name, and expires at expiry or operatorLife after the decision, whichever
// is first.
func decideOperator(ctx context.Context, deps Deps, entry config.NATSService, user string, layout natslayout.Layout, expiry time.Time) (Decision, error) {
	phase, err := deps.Hold.phase(ctx)
	held := err == nil && phase == natsgrant.OperatorPhaseHeld
	var grant natsgrant.Permissions
	var account string
	switch user {
	case natscred.ServiceUser:
		switch {
		case err != nil:
			phase = natsgrant.OperatorPhaseReleased
		case held && layout.Step != natslayout.StepNone:
			phase = natsgrant.OperatorPhasePrepare
		}
		grant = natsgrant.Operator(phase)
		if held && layout.Step == natslayout.StepNone {
			rows, err := globalSourceRows()
			if err != nil {
				return Decision{}, refuse(labelLayoutUnknown, layoutUnknownReason).because(err)
			}
			grant = withPublish(grant, rows)
		}
		account = layout.Place(natslayout.Occupant{Kind: natsgrant.KindOperator, User: user})
	case natscred.HoldCensusUser:
		if !held {
			return Decision{}, refuse(labelOperatorNotHeld, operatorNotHeldReason(user)).because(err)
		}
		grant, account = natsgrant.HoldCensus(), natslayout.SystemAccount
	default:
		store, declared := storeAccountOf(layout, user)
		if !held || !declared {
			return Decision{}, refuse(labelOperatorNotHeld, operatorNotHeldReason(user)).because(err)
		}
		grant, account = withPublish(natsgrant.OperatorHeldIn(store.JetStream.Streams), moveRows(layout, store.Name)), store.Name
	}
	grant, err = scopeGrant(entry, grant)
	if err != nil {
		return Decision{}, err
	}
	if longest := deps.now().Add(operatorLife); expiry.After(longest) {
		expiry = longest
	}
	return Decision{Name: entry.Name(), Grant: grant, Expires: expiry, Account: account}, nil
}

// Decide is the answer to req: the user its credential is admitted as, placed where the layout
// step of req's server places it (requestLayout), or why it is refused.
func Decide(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
	layout, refused := requestLayout(req)
	if refused != nil {
		return Decision{}, refused
	}
	switch credentialKind(req) {
	case credentialSession:
		decision, err := decideSession(ctx, deps, req)
		if err != nil {
			return Decision{}, err
		}
		decision.Account = layout.Place(natslayout.Occupant{Kind: natslayout.KindSession})
		return outsideTheHold(ctx, deps, decision)
	case credentialService:
		return decideService(ctx, deps, services, req, layout)
	case credentialClickHouse:
		decision, err := decideClickHouse(deps, req)
		if err != nil {
			return Decision{}, err
		}
		decision.Account = layout.Place(natslayout.Occupant{Kind: natsgrant.KindClickHouse, User: natscred.ClickHouseUser})
		return outsideTheHold(ctx, deps, decision)
	}
	return Decision{}, refuse(labelNoCredential, "no credential this hub admits")
}

// longestClickHouseCredential is the longest life ClickHouse's user JWT may have from its issue:
// the deployment issues one that expires 30 days after its issue, and the next one well before
// that, so two live JWTs overlap and a rotation stops no read. The proof clock skew beside it is
// the bound every other credential the broker compares with its own clock is held to.
const longestClickHouseCredential = 30*24*time.Hour + ciphertoken.ProofClockSkew

// decideClickHouse decides ClickHouse's NATS reader's connection from the user JWT it presents as
// its password: the JWT decodes with a valid signature of its issuer (jwt.DecodeUserClaims), that
// issuer is BROKER_NATS_CLICKHOUSE_ISSUER and signed for no other account, and it names a user key,
// an expiry this broker's clock has not passed, at most longestClickHouseCredential after now and
// after its own issue, whatever issue time it names. The JWT is a bearer, as a service's platform
// token is: a hub in config mode drops a user JWT sent in the CONNECT's own field and asks for no
// proof of its key (natscred.ClickHouseUser).
// Its own permissions and limits are not read: the answer is natsgrant.ClickHouse, in the account
// Decide places it in, until the JWT's expiry. No issuer configured admits no JWT.
func decideClickHouse(deps Deps, req Request) (Decision, error) {
	if deps.ClickHouseIssuer == "" {
		return Decision{}, refuse(labelNoCredential, "no credential this hub admits")
	}
	user, err := jwt.DecodeUserClaims(req.Password)
	if err != nil {
		return Decision{}, refuse(labelUserJWTInvalid, "user JWT invalid").because(err)
	}
	if user.Issuer != deps.ClickHouseIssuer || user.IssuerAccount != "" {
		return Decision{}, refuse(labelUserJWTInvalid, "user JWT not signed by the ClickHouse issuer")
	}
	if !nkeys.IsValidPublicUserKey(user.Subject) {
		return Decision{}, refuse(labelUserJWTInvalid, "user JWT names no user key")
	}
	if user.Expires <= 0 {
		return Decision{}, refuse(labelNoExpiry, "user JWT names no expiry")
	}
	expires := time.Unix(user.Expires, 0)
	now := deps.now()
	if !expires.After(now) || (user.NotBefore > 0 && time.Unix(user.NotBefore, 0).After(now.Add(ciphertoken.ProofClockSkew))) {
		return Decision{}, refuse(labelTokenNotLive, "user JWT not live")
	}
	if user.IssuedAt <= 0 {
		return Decision{}, refuse(labelUserJWTInvalid, "user JWT names no issue time")
	}
	if expires.Sub(time.Unix(user.IssuedAt, 0)) > longestClickHouseCredential || expires.Sub(now) > longestClickHouseCredential {
		return Decision{}, refuse(labelTokenTooLong, "user JWT lives longer than 30 days")
	}
	return Decision{Name: credentialClickHouse + "/" + user.Subject, Grant: natsgrant.ClickHouse(), Expires: expires}, nil
}

// guard refuses a decision the service must never answer with, whatever produced it, placed in
// account, the account the answer names; admit (callout.go) runs it on every answer before any
// user is encoded.
//
// A grant naming a system subject (natsgrant.NamesSystemSubject): the server takes from every
// client of the callout account only the publish and the subscribe of $SYS.REQ.USER.AUTH and
// $SYS._INBOX.> (denyAuthCalloutSubjects, v2.15.4 server/auth_callout.go:630-638; nats-server
// 2.15.1 took only the publish of the first), so such a grant would give a connection every other
// system subject it names, and on a server before 2.15.3 the authorization requests too. The one
// such grant it answers with is the hold census's exact grant (natsgrant.IsHoldCensus) in the
// system account, where the server answers the census's requests, and the system account holds no
// other grant it answers with. And a grant that opens a direction (natsgrant.OpenDirection): an
// empty allow list is every subject in that direction, not none, whatever deny list stands beside
// it.
func guard(account string, d Decision) *Refusal {
	census, system := natsgrant.IsHoldCensus(d.Grant), account == natslayout.SystemAccount
	if entry, named := natsgrant.NamesSystemSubject(d.Grant); named && !(census && system) {
		return refuse(labelSystemSubject, "grant names a system subject: "+entry)
	}
	if system && !census {
		return refuse(labelSystemSubject, "the system account holds the hold census's grant alone")
	}
	if direction, open := natsgrant.OpenDirection(d.Grant); open {
		return refuse(labelOpenDirection, openDirectionReason(direction))
	}
	return nil
}

// openDirectionReason is the refusal of a grant whose allow list in direction is empty.
func openDirectionReason(direction string) string {
	return "grant opens every subject: its " + direction + " allow list is empty"
}

// sessionNamePrefix opens the name of a session's user.
const sessionNamePrefix = "session/"

// sessionLife is the longest a session's user lives from its decision, whatever its token's life:
// the server closes the connection at the user's expiry (nats-server client.go, the expiration
// timer), and the client's reconnect presents the token it holds then, which is decided again. So
// a token the broker stops holding live, or whose person it stops serving, keeps an open
// connection for at most this long.
const sessionLife = 10 * time.Minute

// decideSession decides a session's connection from the broker's introspection of its token, the
// provider's own in this process, which asks the hold gate (hold.Gate.Decide) about the
// person the token names. After the credential's own checks (live, bound to the key the proof is
// signed with, a session's shape, an expiry, a session id that is one subject token), a person
// Dispatch holds is refused, as every broker route refuses them; a not-held answer whose deadline
// (not_held_until) has passed by this broker's clock is refused, and the user of one admitted
// before it expires at it if that comes before the token's expiry, so the connection does not
// outlive it, as the airlock cuts a call it carries then. A not-held answer the gate judged past
// its deadline, by its own clock or as Dispatch's unavailable answer, whose deadline is its own
// as_of, reaches here with a not_held_until every clock is past (oauth.Provider's withHold), so it
// is refused as a deadline passed too. Every other case the gate cannot tell is introspection's
// *oauth.HoldUncheckableError, refused under its own label, apart from a broker that did not
// answer. An admitted user expires no later than sessionLife after the decision.
func decideSession(ctx context.Context, deps Deps, req Request) (Decision, error) {
	answer, err := deps.Introspect(ctx, req.Token)
	if err != nil {
		if ctx.Err() != nil {
			return Decision{}, budgetRefusal("the token's introspection")
		}
		var uncheckable *oauth.HoldUncheckableError
		if errors.As(err, &uncheckable) {
			return Decision{}, refuse(labelHoldUncheckable, "hold unchecked: whether Dispatch holds the token's person cannot be read").because(err)
		}
		return Decision{}, refuse(labelBrokerUnreachable, "broker unreachable: the token's introspection failed").because(err)
	}
	caller, err := ciphertoken.SessionCaller(answer)
	switch {
	case errors.Is(err, ciphertoken.ErrNotActive):
		return Decision{}, refuse(labelTokenNotLive, "token not live")
	case errors.Is(err, ciphertoken.ErrKeyMismatch):
		return Decision{}, refuse(labelKeyMismatch, "key mismatch")
	case err != nil:
		return Decision{}, refuse(labelNotASession, "token is no session's credential")
	}
	proof, err := base64.RawURLEncoding.DecodeString(req.Sig)
	if err != nil {
		return Decision{}, refuse(labelProofInvalid, "proof invalid: jws")
	}
	if err := ciphertoken.VerifyConnectionProof(string(proof), req.Token, req.Nonce, answer.Thumbprint, deps.now()); err != nil {
		var claim *ciphertoken.ProofClaimError
		if errors.As(err, &claim) {
			return Decision{}, refuse(labelProofInvalid, "proof invalid: "+claim.Claim)
		}
		return Decision{}, refuse(labelKeyMismatch, "key mismatch")
	}
	if answer.ExpiresAt <= 0 {
		return Decision{}, refuse(labelNoExpiry, "token names no expiry")
	}
	grant, err := natsgrant.Session(caller.Session)
	if err != nil {
		return Decision{}, refuse(labelBadSessionID, "session id is not one subject token")
	}
	if caller.Held {
		return Decision{}, refuse(labelMembershipHeld, "membership held: Dispatch holds the token's person")
	}
	expires := time.Unix(answer.ExpiresAt, 0)
	if answer.NotHeldUntil > 0 {
		deadline := time.Unix(answer.NotHeldUntil, 0)
		if !deadline.After(deps.now()) {
			return Decision{}, refuse(labelDeadlinePassed, "hold unchecked: Dispatch's answer that the token's person is not held has passed its deadline")
		}
		if deadline.Before(expires) {
			expires = deadline
		}
	}
	if longest := deps.now().Add(sessionLife); expires.After(longest) {
		expires = longest
	}
	return Decision{Name: sessionNamePrefix + caller.Session, Grant: grant, Expires: expires}, nil
}

// longestServiceToken is the longest life a service's platform token may have from its issue: a
// token login's (machine.MaxTokenLoginLifetime), beside the proof clock skew, the bound the
// broker's API already holds its listed callers to.
const longestServiceToken = machine.MaxTokenLoginLifetime + ciphertoken.ProofClockSkew

// decideService is the answer to a service's request from a server whose layout step is layout's:
// the grant of the entry of services whose account the platform token names and that the CONNECT
// user req sent asks for (config.NATSService.Users), the operator's held users for the operator's
// entry among them. A token whose account has no entry for the user sent is refused
// service_not_listed, whatever other entry its account has. The entry is picked by account and user
// before the token's issuer is judged: the same account name in another cluster is a different
// ServiceAccount, and each entry can name its own issuers (oidc.NamesIssuer). A proof-frontier or
// capture-read entry admits only a verified Kubernetes ServiceAccount (boot.IsPodKind). Each user
// but the operator entry's (decideOperator) is placed where layout places its kind's entry.
func decideService(ctx context.Context, deps Deps, services []config.NATSService, req Request, layout natslayout.Layout) (Decision, error) {
	caller, err := deps.ServiceToken(ctx, req.Password)
	if err != nil {
		if ctx.Err() != nil {
			return Decision{}, budgetRefusal("the service token's verification")
		}
		// The cause names which: a wrong audience, an expired token, an issuer this broker takes no
		// NATS token from, or a key set it could not fetch. The verifiers' errors carry no token
		// (internal/oidc), so the cause is safe to log; it is never answered.
		return Decision{}, refuse(labelServiceToken, "service token not verified").because(err)
	}
	if caller.Expiry.Sub(caller.IssuedAt) > longestServiceToken {
		return Decision{}, refuse(labelTokenTooLong, "token lives longer than an hour")
	}
	if !caller.Expiry.After(deps.now()) {
		return Decision{}, refuse(labelTokenNotLive, "token not live")
	}
	var entry *config.NATSService
	for index := range services {
		if services[index].Account == caller.Account && services[index].HasUser(req.User) {
			entry = &services[index]
			break
		}
	}
	if entry == nil || !oidc.NamesIssuer(entry.Issuers, caller.Issuer) ||
		(entry.Kind.RequiresKubernetes() && !boot.IsPodKind(caller.Account.Kind)) {
		reason := "service not listed: " + caller.Account.Address
		if req.User != natscred.ServiceUser {
			reason += " as user " + req.User
		}
		return Decision{}, refuse(labelServiceNotListed, reason)
	}
	if entry.Kind == config.NATSOperator {
		return decideOperator(ctx, deps, *entry, req.User, layout, caller.Expiry)
	}
	grant, err := scopeGrant(*entry, serviceGrant(*entry))
	if err != nil {
		return Decision{}, err
	}
	return outsideTheHold(ctx, deps, Decision{Name: entry.Name(), Grant: grant, Expires: caller.Expiry,
		Account: layout.Place(natslayout.Occupant{Kind: string(entry.Kind), User: req.User})})
}
