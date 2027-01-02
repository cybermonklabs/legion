package natscallout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// Deps is what a decision asks. Without Paths a session gets natsgrant.Session and its role sends,
// and without Label a connection gets no label. While Label answers no label but how the last read of the key ended, only
// the operator is admitted: a connection without its labels could not be found and ended.
// NativeGrant is the grant of a session on sessionpath.Native under the context id of its token's
// authority, and Lists stores its list of projects (sessionlist.Store.Hold). Such a session is refused
// without either, without an authority that can be read, and where the hub's layout step places sessions
// in natslayout.ClientsAccount. Ended says whether the operator has ended pod, or the tokens of account from
// issued and before (ends.Store.IsEnded). It is asked about the token of a service, and about the token that a
// session's token was traded for. Without it neither is asked about.
// LoginDraw, when set, replaces the independent uniform draw in [0, 1) for each service login;
// it must be safe for concurrent calls.
// DaemonProjects sizes a scoped daemon's grant before policy activation. A standalone callout
// also uses it for logins if it has no DaemonProjectsAtHead. When provided, DaemonProjectsAtHead
// decides scoped daemon logins under the committed policy, and its error refuses the login.
// Policy fences session and scoped daemon logins to the committed generation.
type Deps struct {
	DaemonProjects       func(account, issuer string) ([]string, bool)
	DaemonProjectsAtHead func(ctx context.Context, account, issuer string) ([]string, bool, error)

	Policy *policy.Current

	Introspect   func(ctx context.Context, token string) (oauthwire.Introspection, error)
	ServiceToken func(ctx context.Context, raw string) (identity.Caller, error)
	Paths        func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error)
	NativeGrant  func(session, contextID string) (natsgrant.Permissions, error)
	Lists        func(ctx context.Context, session string, list sessionlist.List, lasts time.Duration) (id string, differs []string, err error)
	Label        func() (label func(kind, id string) string, unread ReadResult)
	Ended        func(ctx context.Context, pod, account string, issued time.Time) (bool, error)
	Now          func() time.Time
	LoginDraw    func() float64
	Clock        clock.Clock
	Log          *slog.Logger
	Metrics      *Metrics
	Hold         *HoldView
	// StreamsOperatorMade is BROKER_NATS_STREAMS_OPERATOR_MADE: true, every client but the operator,
	// the topology service and the buckets Job is answered its grant less any stream create, update,
	// delete or restore (natsgrant.ForCallout), except that the two audit drills keep the delete of
	// audit/drill, a stream that cannot exist. The topology service keeps natsgrant.Topology whole,
	// the create and update of each stream of its table by name, the update of the log, to which it
	// adds lanes, and the delete of topology.LeftoverStream, since the topology Job makes the first
	// and removes the last. The buckets Job keeps natsgrant.BucketsCreate whole, the create of each
	// operator-managed bucket, since it makes them, and only while the writer hold is released
	// (decideBuckets). It is for a hub whose every other program beside the auth service starts with
	// ENVOY_STREAMS_OPERATOR_MADE=1, reads its streams and makes none. False, the default, answers
	// each its grant whole, stream calls included, so a program that makes its own streams keeps the
	// calls its start sends.
	StreamsOperatorMade bool
	ClickHouseIssuer    string
	// MayServe returns once this process may answer the hub, and reports whether it had to wait for that.
	// It is asked before each decision and before its answer, and a wait between the two has the request
	// decided again. Nil is one that always may.
	MayServe func() (waited bool)
	// wakeReaders are the readers the wake-advisories subscriber's grant enrolls
	// (BROKER_NATS_WAKE_READERS, Settings.WakeReaders, natsgrant.WakeAdvisories). prepare and
	// answerSizes set them from the settings (hubDeps).
	wakeReaders []string
	// LetsIn are the paths on which a session gets in at these servers, and nil lets each path in. It is
	// compared with the path that the session's token was told, and a refused session leaves nothing stored.
	LetsIn []sessionpath.Path
	// Program is who decides, as each decision's line in the log names it (signinlog.Line), and Hub the servers
	// that it answers. Without Program no decision gets a line.
	Program, Hub string
	// NeedsLayout is set for the new servers, which all name the step native, and refuses each sign-in at a
	// server that does not. Without it each sign-in at a server that does is refused. An address can lead to a
	// server of the other set by a second name, and the two sets differ in who gets in and in whose writer
	// hold counts.
	NeedsLayout bool
}

func (d Deps) now() time.Time {
	if d.Now == nil {
		return time.Now()
	}
	return d.Now()
}

func (d Deps) clock() clock.Clock {
	if d.Clock == nil {
		return clock.Real()
	}
	return d.Clock
}

func (d Deps) loginDraw() func() float64 {
	if d.LoginDraw == nil {
		return rand.Float64
	}
	return d.LoginDraw
}

// Request is what the hub asks about one connection. IssuedAt is the hub's own time of the request,
// zero where it names none. Received is when this service read the request, on the clock Deps.Now
// names: a life the decision grants counts from there, so a login keeps the time its decision takes
// and still ends within that life of the hub's request. Decide requires a receipt.
type Request struct {
	UserNkey, ServerID string
	IssuedAt           time.Time
	Received           time.Time
	Nonce              string
	Token, Sig         string
	User, Password     string
	Host               string
	ServerTags         []string
}

type Decision struct {
	Name     string
	Grant    natsgrant.Permissions
	Expires  time.Time
	Owner    natsgrant.ConsumerOwner
	Families natsgrant.FamilyGrant
	Labels   []string
	// The operator keeps its own limit, and topology's tool does not reconnect.
	// Neither gets a drawn length.
	Drawn bool
	// Account is the account the user is placed in: the one the layout step of the request's server
	// places it in, the system account for the hold's census user and the connection-cut login, and ""
	// for the account BROKER_NATS_ACCOUNT names (admit).
	Account         string
	UnreadAuthority error
	// EndUnread is whether the user is let in though nobody could read if its pod or account has ended.
	// It then lasts unreadEndLife at most, so that the next sign-in asks again: the row that ended the
	// pod's connections can be finished by now, and no look would find this one.
	EndUnread bool
	// HoldUnread is whether the user is let in though the writer hold could not be read.
	HoldUnread bool
	// LabelsUnread is how the read of the labels' key ended, where the user is let in without labels for it.
	LabelsUnread ReadResult
	// Path is the stored path of a session, and "" for every other user.
	Path sessionpath.Path

	valid *answerDeadline
}

const (
	credentialSession    = "session"
	credentialService    = "service"
	credentialClickHouse = "clickhouse"
	credentialNone       = "none"
)

// Refusal is why a connection is refused. Session is set where the session's stored path or list refuses it,
// and names the session for the log alone.
type Refusal struct {
	Label, Reason string
	Session       string
	Cause         error
}

func (r *Refusal) Error() string { return r.Reason }

func refuse(label, reason string) *Refusal {
	return &Refusal{Label: label, Reason: reason}
}

func (r *Refusal) because(cause error) *Refusal {
	r.Cause = cause
	return r
}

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
	labelConnectionCutHeld = "connection_cut_held"
	labelBucketsUnreleased = "buckets_not_released"
	labelPathGetNewToken   = "path_get_new_token"
	labelPathNotMoved      = "path_not_moved"
	labelPathTryAgain      = "path_try_again"
	labelPathAnotherList   = "path_another_list"
	labelLoginDatabase     = "login_database_unread"
	labelServiceEnded      = "service_ended"
	labelPathNotHere       = "path_not_here"
	labelNoAccount         = "no_account"
)

func credentialKind(req Request) string {
	switch {
	case req.Token != "" && req.Sig != "" && req.User == "":
		return credentialSession
	case natscred.IsServiceUser(req.User) && req.Password != "":
		return credentialService
	case req.User == natscred.ClickHouseUser && req.Password != "":
		if natsSigned(req.Password) {
			return credentialClickHouse
		}
		return credentialService
	}
	return credentialNone
}

func natsSigned(password string) bool {
	encoded, _, found := strings.Cut(password, ".")
	if !found {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil {
		return false
	}
	var header jwt.Header
	return json.Unmarshal(raw, &header) == nil && jwt.IsAllowedAlgorithm(header.Algorithm)
}

func serviceGrant(entry config.NATSService) natsgrant.Permissions {
	switch entry.Kind {
	case config.NATSDispatch, config.NATSDispatchListener, config.NATSListener, config.NATSWebhookListener, config.NATSEdgeListener:
		grant, _ := natsgrant.ListenerEntry(string(entry.Kind), entry.MachineID, natslayout.StoreAccountWords(), entry.AllProjects, entry.Projects)
		return grant
	case config.NATSIntakeReceiver:
		return natsgrant.IntakeReceiver()
	case config.NATSRoleService:
		return natsgrant.RoleService()
	case config.NATSBrokerWake:
		return natsgrant.BrokerWake()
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
	case config.NATSWakeAdvisories:
		// The grant that the service issues enrolls the hub's wake readers (entryGrant); this one
		// enrolls none.
		grant, _ := natsgrant.WakeAdvisories(natslayout.AccountWord(natslayout.JetStreamAccount), nil)
		return grant
	case config.NATSConsumerDrill:
		return natsgrant.ConsumerDrill()
	case config.NATSCatchupStore:
		return natsgrant.CatchupStore()
	case config.NATSCatchupAnswer:
		return natsgrant.CatchupAnswer()
	case config.NATSFanout:
		return natsgrant.Fanout()
	case config.NATSFanoutAnswer:
		return natsgrant.FanoutAnswer()
	case config.NATSCaptureRead:
		return natsgrant.CaptureRead()
	case config.NATSRoleStorage:
		return natsgrant.RoleStorage()
	case config.NATSAuditRead:
		return natsgrant.AuditRead()
	case config.NATSAuditDrill:
		return natsgrant.AuditDrill()
	case config.NATSAuditDrillControl:
		return natsgrant.AuditDrillControl()
	case config.NATSSessionMove:
		return natsgrant.SessionMove()
	case config.NATSConnectionCut:
		return natsgrant.ConnectionCut()
	case config.NATSSessionWatch:
		return natsgrant.SessionWatch()
	case config.NATSClickHouse:
		return natsgrant.ClickHouse()
	case config.NATSBuckets:
		return natsgrant.BucketsCreate()
	case config.NATSProbe:
		return natsgrant.HoldProbe()
	}
	return natsgrant.Permissions{}
}

func joined(grant, added natsgrant.Permissions) natsgrant.Permissions {
	return natsgrant.Permissions{
		Publish:       slices.Concat(grant.Publish, added.Publish),
		Subscribe:     slices.Concat(grant.Subscribe, added.Subscribe),
		PublishDeny:   slices.Concat(grant.PublishDeny, added.PublishDeny),
		SubscribeDeny: slices.Concat(grant.SubscribeDeny, added.SubscribeDeny),
	}
}

func ownerOf(entry config.NATSService) natsgrant.ConsumerOwner {
	switch entry.Kind {
	case config.NATSListener:
		return natsgrant.SessionListenerOwner(entry.MachineID)
	case config.NATSWebhookListener:
		return natsgrant.WebhookListenerOwner(entry.MachineID)
	case config.NATSEdgeListener, config.NATSDispatchListener:
		return natsgrant.ListenerPairOwner(entry.MachineID)
	case config.NATSDispatch:
		return natsgrant.DispatchOwner(entry.MachineID)
	case config.NATSDaemon:
		return natsgrant.DaemonOwner()
	case config.NATSProofFrontier:
		return natsgrant.ProofFrontierOwner(entry.Projects)
	case config.NATSOSSVFind:
		return natsgrant.OSSVFindOwner()
	case config.NATSSessionWatch:
		return natsgrant.SessionWatchOwner()
	case config.NATSClickHouse:
		return natsgrant.ClickHouseOwner()
	case config.NATSOSSVFindConsumers:
		return natsgrant.OSSVFindConsumersOwner()
	case config.NATSTopology:
		return natsgrant.TopologyOwner()
	case config.NATSFanout:
		return natsgrant.FanoutOwner()
	case config.NATSCatchupStore:
		return natsgrant.CatchupStoreOwner()
	default:
		return natsgrant.ConsumerOwner{}
	}
}

func familiesOf(kind config.NATSServiceKind) natsgrant.FamilyGrant {
	switch kind {
	case config.NATSDispatch:
		return natsgrant.FamilyGrantDispatch
	case config.NATSDispatchListener:
		return natsgrant.FamilyGrantDispatchListener
	case config.NATSEdgeListener:
		return natsgrant.FamilyGrantEdge
	case config.NATSListener, config.NATSWebhookListener:
		return natsgrant.FamilyGrantListener
	case config.NATSRoleStorage:
		return natsgrant.FamilyGrantRoleStorage
	case config.NATSCatchupStore:
		return natsgrant.FamilyGrantCatchupStore
	case config.NATSSessionMove:
		return natsgrant.FamilyGrantSessionMove
	default:
		return natsgrant.FamilyGrantNone
	}
}

func longestLogin(kind config.NATSServiceKind) time.Duration {
	switch kind {
	case config.NATSRoleService:
		return natsgrant.MailLoginLife
	case config.NATSRoleStorage:
		return natsgrant.MailLoginLife
	case config.NATSCatchupStore, config.NATSCatchupAnswer:
		return natsgrant.MailLoginLife
	case config.NATSFanout, config.NATSFanoutAnswer:
		return natsgrant.MailLoginLife
	default:
		return longestServiceToken
	}
}

const operatorLife = 10 * time.Minute

const holdUnknownReason = "hold_unknown: the NATS writer hold cannot be read"

func outsideTheHold(ctx context.Context, deps Deps, decision Decision) (Decision, error) {
	if _, err := deps.Hold.phase(ctx); err != nil {
		return Decision{}, refuse(labelHoldUnknown, holdUnknownReason).because(err)
	}
	decision.Grant = deps.answered(decision.Grant)
	return decision, nil
}

func (d Deps) answered(grant natsgrant.Permissions) natsgrant.Permissions {
	if d.StreamsOperatorMade {
		return natsgrant.ForCallout(grant)
	}
	return grant
}

func operatorNotHeldReason(user string) string {
	return "operator_user_not_held: the user " + user + " is admitted only while the NATS writer hold is held, where its server's layout step places it"
}

func operatorDecision(entry config.NATSService, user string, layout natslayout.Layout, phase natsgrant.OperatorPhase) (decision Decision, admitted bool, err error) {
	held := phase == natsgrant.OperatorPhaseHeld
	var grant natsgrant.Permissions
	var account string
	switch user {
	case natscred.ServiceUser:
		grant = natsgrant.Operator(phase)
		if layout.Step == natslayout.StepNative && phase == natsgrant.OperatorPhaseReleased {
			grant = natslayout.OperatorAtNative()
		} else if held && layout.Step != natslayout.StepNone {
			phase, grant = natsgrant.OperatorPhasePrepare, natsgrant.HeldClientsOperator()
		}
		if held && layout.Step == natslayout.StepNone {
			rows, err := globalSourceRows()
			if err != nil {
				return Decision{}, false, refuse(labelLayoutUnknown, layoutUnknownReason).because(err)
			}
			grant = withPublish(grant, rows)
		}
		account = layout.Place(natslayout.Occupant{Kind: natsgrant.KindOperator, User: user})
	case natscred.HoldCensusUser:
		if !held {
			return Decision{}, false, nil
		}
		grant, account = natsgrant.HoldCensus(), natslayout.SystemAccount
	default:
		store, declared := storeAccountOf(layout, user)
		switch {
		case !declared, !held && layout.Step != natslayout.StepNative:
			return Decision{}, false, nil
		case layout.Step == natslayout.StepNative:
			grant = natsgrant.OperatorReleasedIn(store.JetStream.Streams)
		default:
			grant = withPublish(natsgrant.OperatorHeldIn(store.JetStream.Streams), moveRows(layout, store.Name))
		}
		account = store.Name
	}
	grant, err = scopeGrant(entry, grant)
	if err != nil {
		return Decision{}, false, err
	}
	return Decision{Name: entry.Name(), Grant: grant, Owner: natsgrant.OperatorOwner(phase), Account: account}, true, nil
}

func decideOperator(ctx context.Context, deps Deps, entry config.NATSService, user string, layout natslayout.Layout, expiry, received time.Time) (Decision, error) {
	phase, holdErr := deps.Hold.phase(ctx)
	decision, admitted, err := operatorDecision(entry, user, layout, phase)
	if err != nil {
		return Decision{}, err
	}
	if !admitted {
		return Decision{}, refuse(labelOperatorNotHeld, operatorNotHeldReason(user)).because(holdErr)
	}
	if longest := received.Add(operatorLife); expiry.After(longest) {
		expiry = longest
	}
	decision.Expires, decision.HoldUnread = expiry, holdErr != nil
	return decision, nil
}

// Decide is the user the service answers req with, or the *Refusal it refuses it with. A session
// is answered with natsgrant.Session of the session its live token names, and its role sends
// (withRoleSends), once its proof verifies over req's nonce and while Dispatch does not hold the
// person its token names (decideSession), unless its stored path (Deps.Paths) refuses it or gives
// it other rights (onStoredPath). A program too old for that path may publish nothing, including
// role sends; a service with its kind's grant, held to its projects
// (scopeGrant), once its platform token verifies and lives no longer than a token login may (an
// hour, beside the proof clock skew) and its account is listed in services in an entry of the
// CONNECT user it sent (config.NATSService.HasUser) that names the token's issuer (decideService),
// unless its pod or its account has ended (Deps.Ended). While that cannot be read every other
// service is refused but the operator's; the connection-cut login gets in too then, since an
// unread end would else keep ended connections. Both last a minute at most then (loginEnd).
// The CONNECT user clickhouse with a password that a NATS key signed, a user JWT, is ClickHouse's
// reader (decideClickHouse); with any other password it is a service's, the reader's platform
// token for a clickhouse entry, with the same grant.
// While Deps.StreamsOperatorMade is true, every answer but the operator's, the topology
// service's and the buckets Job's is the grant so decided less any stream create, update, delete or restore
// (natsgrant.ForCallout, applied to whatever natsgrant.Session with its role sends,
// Deps.NativeGrant or scopeGrant returns, never in place of them), except that the two audit
// drills keep the delete of audit/drill, a stream that cannot exist, so no connection it admits
// but those three makes or changes a stream, and only the operator's removes one, beside the topology
// service's delete of topology.LeftoverStream, while what a kind
// may reach and the projects it is held to stay scopeGrant's; while it is false, every answer is
// the grant so decided, stream calls included. The operator entry's grant is the writer hold's
// phase's (decideOperator). While the hold row cannot be read, it is natsgrant.Operator's of no
// phase, and every other client it would admit is refused (outsideTheHold), but for the
// connection-cut login, which is refused while that row reads held and admitted while it cannot
// be read (decideConnectionCut). The buckets Job is admitted only while the row reads released, and
// refused while it reads prepare or held or cannot be read (decideBuckets); a broker that reads no
// row (BROKER_NATS_HOLD_READ false) admits it as it admits every other client. Each reads the row once, after the credential verified, so a
// client refused for its credential costs the broker's
// Postgres nothing. A session's answer is held to its deadline after each later step of its
// decision that can wait: that read, the read of its path, and on sessionpath.Native the store of
// its list (answerDeadline). An answer that ran out in one of them admits nobody, since the
// decision's 1.5 s budget is longer than an answer of one second holds. The grant it answers is
// not yet checked, nor its user's end told by the hub's clock: every answer passes the guard and
// loginEnd in admit (callout.go), whatever decided it. Each answer it admits is placed in the
// account the layout step of req's server gives its occupant (requestLayout).
func Decide(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
	if req.Received.IsZero() {
		return Decision{}, errors.New("the request names no time of receipt: Request.Received is set where the service takes the hub's request")
	}
	layout, refused := deps.requestLayout(req)
	if refused != nil {
		return Decision{}, refused
	}
	switch credentialKind(req) {
	case credentialSession:
		return decideAtHead(ctx, deps, deps.Policy, func(ctx context.Context, _ *policy.Set) (Decision, error) {
			return decideSession(ctx, deps, req, layout)
		})
	case credentialService:
		return decideService(ctx, deps, services, req, layout)
	case credentialClickHouse:
		decision, err := decideClickHouse(deps, req, layout)
		if err != nil {
			return Decision{}, err
		}
		return outsideTheHold(ctx, deps, decision)
	}
	return Decision{}, refuse(labelNoCredential, "no credential this hub admits")
}

func decideAtHead(ctx context.Context, deps Deps, current *policy.Current, decide func(context.Context, *policy.Set) (Decision, error)) (Decision, error) {
	if current == nil {
		return decide(ctx, nil)
	}
	var tries policy.Tries
	for {
		under, set, err := current.PinHeadGeneration(ctx)
		if err != nil {
			return Decision{}, policyRefusal(ctx, err)
		}
		if !tries.Under(set) {
			return Decision{}, policyRefusal(ctx, policy.ErrPolicyStale)
		}
		decision, decided := decide(under, set)
		holds, err := current.HoldsGeneration(ctx, set.Head)
		if err != nil {
			return Decision{}, policyRefusal(ctx, err)
		}
		if !holds {
			continue
		}
		if decision.valid != nil {
			if refused := decision.valid.refusal(deps.clock().Now()); refused != nil {
				return Decision{}, refused
			}
		}
		return decision, decided
	}
}

func policyRefusal(ctx context.Context, err error) *Refusal {
	if ctx.Err() != nil {
		return budgetRefusal("the committed policy generation")
	}
	return refuse(labelBrokerUnreachable, "broker unreachable: the committed policy could not be checked").because(err)
}

const longestClickHouseCredential = 30*24*time.Hour + ciphertoken.ProofClockSkew

var clickHouseReader = natslayout.Occupant{Kind: natsgrant.KindClickHouse, User: natscred.ClickHouseUser}

func clickHouseDecision(userKey string, layout natslayout.Layout) (decision Decision, placed bool) {
	account, placed := placeOf(layout, clickHouseReader)
	return Decision{Name: credentialClickHouse + "/" + userKey, Grant: natsgrant.ClickHouse(), Owner: natsgrant.ClickHouseOwner(), Account: account}, placed
}

func decideClickHouse(deps Deps, req Request, layout natslayout.Layout) (Decision, error) {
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
	labels, err := deps.labels(clickHouseRecord)
	if err != nil {
		return Decision{}, err
	}
	decision, placed := clickHouseDecision(user.Subject, layout)
	if !placed {
		return Decision{}, noAccount(clickHouseReader)
	}
	decision.Expires, decision.Labels = expires, labels
	return decision, nil
}

func guard(account string, d Decision) *Refusal {
	census, system := natsgrant.IsHoldCensus(d.Grant), account == natslayout.SystemAccount
	if system && natsgrant.IsConnectionCut(d.Grant) {
		return nil
	}
	if entry, named := natsgrant.NamesSystemSubject(d.Grant); named && !(census && system) {
		return refuse(labelSystemSubject, "grant names a system subject: "+entry)
	}
	if system && !census {
		return refuse(labelSystemSubject, "the system account holds the grants of the hold's census and of the connection cut alone")
	}
	if direction, open := natsgrant.OpenDirection(d.Grant); open {
		return refuse(labelOpenDirection, openDirectionReason(direction))
	}
	return nil
}

func openDirectionReason(direction string) string {
	return "grant opens every subject: its " + direction + " allow list is empty"
}

const sessionNamePrefix = "session/"

var sessionLifeBuild string

var sessionLife = parseSessionLife(sessionLifeBuild)

func parseSessionLife(value string) time.Duration {
	if value == "" {
		return sessionpath.LoginLasts
	}
	life, err := time.ParseDuration(value)
	if err != nil || life <= 0 {
		panic(fmt.Sprintf("natscallout: sessionLifeBuild %q is not a positive duration; a test build sets it with -X github.com/sjawhar/envoy/internal/cipher/natscallout.sessionLifeBuild=<d>", value))
	}
	return life
}

func statedRights(authority json.RawMessage) (*native.TokenAnswer, error) {
	if len(authority) == 0 {
		return nil, nil
	}
	var stated native.TokenAnswer
	if err := json.Unmarshal(authority, &stated); err != nil {
		return nil, err
	}
	return &stated, nil
}

func withRoleSends(grant natsgrant.Permissions, session string, stated *native.TokenAnswer) (natsgrant.Permissions, error) {
	contextID, err := stated.ContextID(session)
	if err != nil {
		return grant, err
	}
	sends, err := natsgrant.RoleSession(session, contextID)
	if err != nil {
		return grant, nil
	}
	return joined(grant, sends), nil
}

func sessionDecision(session string, layout natslayout.Layout) (Decision, error) {
	grant, err := natsgrant.Session(session)
	if err != nil {
		return Decision{}, refuse(labelBadSessionID, "session id is not one subject token")
	}
	if len(session) > exchange.MaxSessionBytes {
		return Decision{}, refuse(labelBadSessionID, fmt.Sprintf("session id is longer than %d bytes", exchange.MaxSessionBytes))
	}
	return Decision{Name: sessionNamePrefix + session, Grant: grant,
		Account: layout.Place(natslayout.Occupant{Kind: natslayout.KindSession})}, nil
}

func decideSession(ctx context.Context, deps Deps, req Request, layout natslayout.Layout) (Decision, error) {
	sent := deps.clock().Now()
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
	now := deps.now()
	if err := ciphertoken.VerifyConnectionProof(string(proof), req.Token, req.Nonce, answer.Thumbprint, now); err != nil {
		var claim *ciphertoken.ProofClaimError
		if errors.As(err, &claim) {
			return Decision{}, refuse(labelProofInvalid, "proof invalid: "+claim.Claim)
		}
		return Decision{}, refuse(labelKeyMismatch, "key mismatch")
	}
	if err := ciphertoken.HubRefusal(answer, deps.clock().Now().Sub(sent)); err != nil {
		return Decision{}, sessionRefusal(err)
	}
	decision, err := sessionDecision(caller.Session, layout)
	if err != nil {
		return Decision{}, err
	}
	stated, err := statedRights(answer.Authority)
	if stated != nil {
		decision.Grant, err = withRoleSends(decision.Grant, caller.Session, stated)
	}
	decision.UnreadAuthority = err
	validFor, err := ciphertoken.ValidFor(answer)
	if err != nil {
		return Decision{}, sessionRefusal(err)
	}
	valid := answerDeadline{answer: answer, at: sent.Add(validFor), stated: stated, unread: decision.UnreadAuthority}
	if deps.Policy != nil {
		decision.valid = &valid
	}
	expires := time.Unix(answer.ExpiresAt, 0)
	if answer.NotHeldUntil > 0 {
		if deadline := time.Unix(answer.NotHeldUntil, 0); deadline.Before(expires) {
			expires = deadline
		}
	}
	if longest := req.Received.Add(sessionLife); expires.After(longest) {
		expires = longest
	}
	decision.Expires = expires
	if refused := sessionEnded(ctx, deps, answer.Records); refused != nil {
		return Decision{}, refused
	}
	decision, err = outsideTheHold(ctx, deps, decision)
	if err != nil {
		return Decision{}, err
	}
	if refused := valid.refusal(deps.clock().Now()); refused != nil {
		return Decision{}, refused
	}
	return onStoredPath(ctx, deps, valid, decision)
}

// sessionRefusal is the refusal of a session's token for err, one of ciphertoken.HubRefusal's or Exhausted's.
func sessionRefusal(err error) *Refusal {
	switch {
	case errors.Is(err, ciphertoken.ErrNoExpiry):
		return refuse(labelNoExpiry, "token names no expiry")
	case errors.Is(err, ciphertoken.ErrSessionName):
		return refuse(labelBadSessionID, "session id is not one subject token")
	case errors.Is(err, ciphertoken.ErrPersonHeld):
		return refuse(labelMembershipHeld, "membership held: Dispatch holds the token's person")
	case errors.Is(err, ciphertoken.ErrStandingLapsed):
		return refuse(labelDeadlinePassed, "hold unchecked: Dispatch's answer that the token's person is not held has passed its deadline")
	case errors.Is(err, ciphertoken.ErrNotActive):
		return refuse(labelTokenNotLive, "token not live")
	case ciphertoken.RanOut(err):
		return refuse(labelBrokerUnreachable, "broker unreachable: the token's introspection answer ran out before the decision ended").because(err)
	}
	return refuse(labelBrokerUnreachable, "broker unreachable: the token's introspection named no validity this service reads").because(err)
}

// answerDeadline is a session's live answer and the moment, on the decision's own clock
// (Deps.Clock), from which it admits nobody: the clock's reading as the introspection was asked,
// plus the answer's validity. Neither the answer's arrival nor anything later moves it.
type answerDeadline struct {
	answer oauthwire.Introspection
	at     time.Time
	// stated is what the answer says of the token's rights. It is nil where the answer says nothing of
	// them, and where unread is why they cannot be read.
	stated *native.TokenAnswer
	unread error
}

// refusal is nil while now is before the deadline, and otherwise the refusal of an answer that
// admits nobody (ciphertoken.Exhausted): an answer whose not-held deadline bounded it to no time
// is refused deadline_passed; one whose token expires within the broker's margin, or that names no
// expiry, token_not_live; and one that held for a while and ran out before the decision ended,
// broker_unreachable, since its token may well be live and its client connects again.
func (d answerDeadline) refusal(now time.Time) *Refusal {
	if now.Before(d.at) {
		return nil
	}
	return sessionRefusal(ciphertoken.Exhausted(d.answer))
}

const longestServiceToken = machine.MaxTokenLoginLifetime + ciphertoken.ProofClockSkew

func decideService(ctx context.Context, deps Deps, services []config.NATSService, req Request, layout natslayout.Layout) (Decision, error) {
	caller, err := deps.ServiceToken(ctx, req.Password)
	if err != nil {
		if ctx.Err() != nil {
			return Decision{}, budgetRefusal("the service token's verification")
		}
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
		entry.Kind.CheckAccount(caller.Account.Kind) != nil {
		reason := "service not listed: " + caller.Account.Address
		if req.User != natscred.ServiceUser {
			reason += " as user " + req.User
		}
		return Decision{}, refuse(labelServiceNotListed, reason)
	}
	ended, unread := serviceEnded(ctx, deps, caller)
	if ended {
		return Decision{}, refuse(labelServiceEnded, "service ended: the operator has ended this pod, or the tokens of this account up to this one")
	}
	records := serviceRecords(caller.Account.Address, caller.Pod)
	if entry.Kind == config.NATSOperator {
		decision, err := decideOperator(ctx, deps, *entry, req.User, layout, caller.Expiry, req.Received)
		if err != nil {
			return Decision{}, err
		}
		decision.EndUnread = unread != nil
		decision.Labels, decision.LabelsUnread = deps.labelsWhereRead(records...)
		return decision, nil
	}
	labels, err := deps.labels(records...)
	if err != nil {
		return Decision{}, err
	}
	if longest := req.Received.Add(longestLogin(entry.Kind)); caller.Expiry.After(longest) {
		caller.Expiry = longest
	}
	if entry.Kind == config.NATSConnectionCut {
		decision, err := decideConnectionCut(ctx, deps, *entry, caller, labels)
		decision.EndUnread = unread != nil
		return decision, err
	}
	if unread != nil {
		return Decision{}, refuse(labelLoginDatabase, "whether the operator has ended this pod or this account cannot be read").because(unread)
	}
	var current *policy.Current
	if entry.Kind == config.NATSDaemon && !entry.AllProjects {
		current = deps.Policy
	}
	return decideAtHead(ctx, deps, current, func(ctx context.Context, _ *policy.Set) (Decision, error) {
		grant, err := liveEntryGrant(ctx, deps, *entry, caller.Issuer)
		if err != nil {
			return Decision{}, err
		}
		if entry.Kind == config.NATSTopology {
			deps.StreamsOperatorMade = false
		}
		if entry.Kind == config.NATSBuckets {
			return decideBuckets(ctx, deps, *entry, grant, caller, labels, layout)
		}
		decision, placed := serviceDecision(*entry, req.User, grant, layout)
		if !placed {
			return Decision{}, noAccount(natslayout.Occupant{Kind: string(entry.Kind), User: req.User})
		}
		decision.Expires, decision.Labels = caller.Expiry, labels
		return outsideTheHold(ctx, deps, decision)
	})
}

const endLimit = 200 * time.Millisecond

func sessionEnded(ctx context.Context, deps Deps, records oauthwire.TokenRecords) *Refusal {
	if records.Pod == "" && records.Account == "" {
		return nil
	}
	ended, unread := serviceEnded(ctx, deps, identity.Caller{
		Pod: records.Pod, Account: identity.Account{Address: records.Account}, IssuedAt: time.Unix(records.Issued, 0),
	})
	switch {
	case unread != nil:
		return refuse(labelLoginDatabase, "whether the operator has ended the pod or the account of this token cannot be read now, try again").because(unread)
	case ended:
		return refuse(labelServiceEnded, "service ended: the operator has ended the pod that this token comes from, or the tokens of its account up to the one that was traded for it")
	}
	return nil
}

func serviceEnded(ctx context.Context, deps Deps, caller identity.Caller) (ended bool, unread error) {
	if deps.Ended == nil {
		return false, nil
	}
	ctx, cancel := deps.clock().WithTimeout(ctx, endLimit)
	defer cancel()
	reading := deps.Metrics.Reading(ctx, ReadEnd)
	ended, err := deps.Ended(ctx, caller.Pod, caller.Account.Address, caller.IssuedAt)
	reading(ReadOK, err)
	return ended && err == nil, err
}

const connectionCutHeldReason = "connection_cut_held: the login that ends connections is refused while the NATS writer hold is held"

// decideConnectionCut admits the login also while the hold row or the ended pods cannot be read: it can
// only list and end connections, and an ended session must not stay because a record is damaged.
func decideConnectionCut(ctx context.Context, deps Deps, entry config.NATSService, caller identity.Caller, labels []string) (Decision, error) {
	phase, holdErr := deps.Hold.phase(ctx)
	if holdErr == nil && phase == natsgrant.OperatorPhaseHeld {
		return Decision{}, refuse(labelConnectionCutHeld, connectionCutHeldReason)
	}
	decision, _ := serviceDecision(entry, entry.User(), serviceGrant(entry), natslayout.Layout{})
	decision.Expires, decision.Labels, decision.HoldUnread = caller.Expiry, labels, holdErr != nil
	return decision, nil
}

func bucketsUnreleasedReason(phase natsgrant.OperatorPhase) string {
	return "buckets_not_released: the buckets Job is admitted only while the NATS writer hold is released, and the hold reads " + string(phase)
}

// decideBuckets answers the buckets Job with natsgrant.BucketsCreate whole, its stream create
// included whether or not Deps.StreamsOperatorMade is set, since the Job makes the operator-managed
// buckets. It reads the hold row once and admits the Job only while the row reads released: it
// refuses it while the row reads prepare or held, so a Job that connects again while the hold is
// prepared gets no create, and while the row cannot be read, as outsideTheHold refuses every other
// client then.
func decideBuckets(ctx context.Context, deps Deps, entry config.NATSService, grant natsgrant.Permissions, caller identity.Caller, labels []string, layout natslayout.Layout) (Decision, error) {
	phase, err := deps.Hold.phase(ctx)
	if err != nil {
		return Decision{}, refuse(labelHoldUnknown, holdUnknownReason).because(err)
	}
	if phase != natsgrant.OperatorPhaseReleased {
		return Decision{}, refuse(labelBucketsUnreleased, bucketsUnreleasedReason(phase))
	}
	decision, placed := serviceDecision(entry, entry.User(), grant, layout)
	if !placed {
		return Decision{}, noAccount(natslayout.Occupant{Kind: string(entry.Kind), User: entry.User()})
	}
	decision.Expires, decision.Labels = caller.Expiry, labels
	return decision, nil
}

func liveEntryGrant(ctx context.Context, deps Deps, entry config.NATSService, issuer string) (natsgrant.Permissions, error) {
	if entry.Kind != config.NATSDaemon || entry.AllProjects || deps.DaemonProjectsAtHead == nil {
		return entryGrant(deps, entry, issuer)
	}
	account := entry.Account.Address
	projects, listed, err := deps.DaemonProjectsAtHead(ctx, account, issuer)
	if err != nil {
		if ctx.Err() != nil {
			return natsgrant.Permissions{}, budgetRefusal("the daemon's policy generation")
		}
		return natsgrant.Permissions{}, refuse(labelBrokerUnreachable, "broker unreachable: the daemon's committed policy could not be checked").because(err)
	}
	return daemonGrant(account, issuer, projects, listed)
}

func serviceDecision(entry config.NATSService, user string, grant natsgrant.Permissions, layout natslayout.Layout) (decision Decision, placed bool) {
	var account string
	switch entry.Kind {
	case config.NATSConnectionCut:
		account, placed = natslayout.SystemAccount, true
	case config.NATSJSRead:
		account, placed = placeOfReader(layout, user)
	default:
		account, placed = placeOf(layout, natslayout.Occupant{Kind: string(entry.Kind), User: user})
	}
	return Decision{Name: entry.Name(), Grant: grant, Owner: ownerOf(entry), Families: familiesOf(entry.Kind), Drawn: entry.Kind != config.NATSTopology, Account: account}, placed
}

func entryGrant(deps Deps, entry config.NATSService, issuer string) (natsgrant.Permissions, error) {
	if entry.Kind == config.NATSWakeAdvisories {
		grant, err := natsgrant.WakeAdvisories(natslayout.AccountWord(natslayout.JetStreamAccount), deps.wakeReaders)
		if err != nil {
			return natsgrant.Permissions{}, refuse(labelHeldToProjects, "the hub's wake readers cannot build the wake-advisories grant").because(err)
		}
		return scopeGrant(entry, grant)
	}
	if entry.Kind != config.NATSDaemon || entry.AllProjects || deps.DaemonProjects == nil {
		return scopeGrant(entry, serviceGrant(entry))
	}
	account := entry.Account.Address
	projects, listed := deps.DaemonProjects(account, issuer)
	return daemonGrant(account, issuer, projects, listed)
}

func daemonGrant(account, issuer string, projects []string, listed bool) (natsgrant.Permissions, error) {
	if !listed || len(projects) == 0 {
		return natsgrant.Permissions{}, refuse(labelHeldToProjects, "daemon account has no exchange projects").because(fmt.Errorf("no exchange entry of %s under the issuer %q names a project", account, issuer))
	}
	grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), projects, account)
	if err != nil {
		return natsgrant.Permissions{}, refuse(labelHeldToProjects, "daemon account's exchange projects cannot scope its grant").because(err)
	}
	return grant, nil
}
