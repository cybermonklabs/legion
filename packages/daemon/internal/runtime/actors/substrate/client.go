// Package substrate is the daemon's narrow client of Agent Substrate's Control API.
//
// No generated ateapi type appears in a signature here, so the actor runtime and its fakes do not
// depend on the generated code. grpc.go adapts Client to the Control service.
package substrate

import (
	"context"
	"strconv"
	"strings"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
)

// Ref names one actor. UID is empty before the actor exists, or for a read by name alone; every
// lifecycle call needs it.
type Ref struct{ Atespace, Name, UID string }

// State is an actor's lifecycle state. Its values are those of ateapi.ActorState, so a state that
// this package does not name keeps its number.
type State int

const (
	StateUnspecified = State(ateapi.ActorState_ACTOR_STATE_UNSPECIFIED)
	StateResuming    = State(ateapi.ActorState_ACTOR_STATE_RESUMING)
	StateRunning     = State(ateapi.ActorState_ACTOR_STATE_RUNNING)
	StateSuspending  = State(ateapi.ActorState_ACTOR_STATE_SUSPENDING)
	StateSuspended   = State(ateapi.ActorState_ACTOR_STATE_SUSPENDED)
	StateCrashed     = State(ateapi.ActorState_ACTOR_STATE_CRASHED)
	StateDeleting    = State(ateapi.ActorState_ACTOR_STATE_DELETING)
	StateReverting   = State(ateapi.ActorState_ACTOR_STATE_REVERTING)
)

func (s State) String() string {
	if name, ok := ateapi.ActorState_name[int32(s)]; ok && State(int32(s)) == s {
		return strings.TrimPrefix(name, "ACTOR_STATE_")
	}
	return "State(" + strconv.Itoa(int(s)) + ")"
}

// Actor is what Agent Substrate holds for one actor.
//
// Version is the actor's metadata version: it changes on every change to the actor, and
// UpdateActor takes it as its precondition. Template is the name of the actor's template, in the
// actor's atespace. ActivationUID names the actor's current activation: it is set while the actor
// runs, and empty once the actor is SUSPENDED or CRASHED. Placement is where that activation runs,
// from the same answer. Updated is the actor's metadata.update_time: Agent Substrate's own time of
// the write that the answer shows, which for a running actor is the write that set its activation
// running. Volumes are the names of the
// ExternalVolumes that back the template's external volumes; Agent Substrate names them at the
// actor's first resume, also one that finds no worker.
type Actor struct {
	Ref
	Version       string
	Template      string
	State         State
	ActivationUID string
	Placement     Placement
	Updated       time.Time
	Volumes       []string
}

// Placement is the worker that Agent Substrate assigned the actor's current activation to:
// status.worker_assignment's worker pod, by namespace, name and Kubernetes UID, the node that
// hosts it, the name of its Worker resource, and the epoch of the worker process that the
// activation runs under. It is empty while the actor has no worker. The owner records it from a ResumeActor
// answer, before it lets the actor run, so that after a crash it can confirm that this exact
// worker stopped (the INFRA-9380 spec's Recovery): a read after the crash would find the
// assignment released while the old execution may still run.
type Placement struct {
	Namespace, Pod, PodUID, Node string
	Worker                       string
	Epoch                        int64
}

// Worker is what Agent Substrate holds of one Worker resource: its name, the Kubernetes UID of its
// pod, and status.registered_epoch, the epoch of the worker process that registered last. Agent
// Substrate documents that only one worker process runs in a pod at a time, and that a process
// registers only an epoch it acquired, so a rise means every earlier process has exited and lost
// its sandboxes.
type Worker struct {
	Name, PodUID    string
	RegisteredEpoch int64
}

// Workers reads Agent Substrate's Worker resources by name. The client that New returns has it.
type Workers interface {
	GetWorker(ctx context.Context, name string) (Worker, error)
}

// RuleKind is the protocol of one egress rule.
type RuleKind int

const (
	// RuleHTTP allows cleartext HTTP.
	RuleHTTP RuleKind = iota + 1
	// RuleHTTPS allows HTTPS that the egress gateway intercepts, so it can replace request headers.
	RuleHTTPS
	// RuleTLSPassthrough allows TLS that the gateway forwards without decryption.
	RuleTLSPassthrough
)

// Rule is one allow rule of an actor's egress policy.
//
// Ports are the destination ports. The client writes an empty list as the protocol's default
// port, 80 for HTTP and 443 for HTTPS, so the rule reads back with that port named: a rule that
// names its ports is the form EgressPolicy returns. A TLS passthrough rule has no default port and
// needs at least one. Headers are the credentials the gateway puts in place of placeholder
// request headers, and only an HTTPS rule takes them.
type Rule struct {
	Kind      RuleKind
	Hostnames []string
	Ports     []int32
	Headers   []CredentialHeader
}

// CredentialHeader has the egress gateway replace a request header's value with Prefix and a
// credential. The credential is a Substrate-issued JWT of the actor that sent the request, whose
// aud claim is ActorJWTAudiences (1 to 16 audiences) and whose lifetime is ActorJWTSeconds (300 to
// 3600). When TokenExchange is set, the gateway sends that JWT to a token endpoint as the subject
// token, and the header carries the token the endpoint returns.
type CredentialHeader struct {
	Header, Prefix    string
	ActorJWTAudiences []string
	ActorJWTSeconds   int64
	TokenExchange     *TokenExchange
}

// TokenExchange is an RFC 8693 token exchange that the egress gateway makes, such as Google's
// Security Token Service for workload identity federation.
//
// URL is the token endpoint: https, a DNS hostname, and no userinfo, query or fragment. Resources,
// Audiences and Scopes are the RFC 8693 resource, audience and scope parameters, and
// RequestedTokenType is its requested_token_type, which an empty value leaves out. Parameters are
// more form entries, in order; Agent Substrate refuses the names RFC 8693 reserves.
type TokenExchange struct {
	URL                          string
	Resources, Audiences, Scopes []string
	RequestedTokenType           string
	Parameters                   []FormEntry
}

// FormEntry is one application/x-www-form-urlencoded entry.
type FormEntry struct{ Key, Value string }

// Client is the daemon's view of Agent Substrate's Control API. Its errors wrap ErrExists,
// ErrGone, ErrChanged and ErrNoUID where those apply, and the gRPC status of a refused call.
//
// CreateActor creates a suspended actor from a template in the same atespace. It is ErrExists only
// when Agent Substrate reaches the insert of the actor and finds the name taken. At the pinned fork,
// checks before that insert can answer first (cmd/ateapi/internal/controlapi/actor.go:47-163):
// INVALID_ARGUMENT for a request that fails validation, or for a template with an external volume
// while the server's ExternalVolumes gate is off; FAILED_PRECONDITION when the template is gone,
// when the source tag or the template's golden tag does not resolve or cannot be used, or when the
// ExternalVolumeClass or CsiDriver of an external volume is gone (controlapi/volumes.go:97-124);
// and INTERNAL when the actor that the server builds fails validation. So a refusal with another
// code does not show that the name holds no actor. When its connection has no retry policy, as a
// DialControl connection has none (see New), the client never sends again a call that the server
// may have acted on. After an answer that does not say whether the actor was made, such as
// UNAVAILABLE or DEADLINE_EXCEEDED, the caller reads the name with GetActor to learn whether it
// holds an actor, which may be the one that its create made, and does not rely on ErrExists.
//
// CreateActor sends the gRPC metadata header Ate-Preview-Allowed: true. At the pinned fork, a
// create from a template with an external volume needs it (cmd/ateapi/internal/controlapi/actor.go:117-132
// and internal/preview/request.go:67-96), and each Legion actor keeps its files on such a volume.
// The header is the fork's guard against a client that uses a preview feature by accident, not an
// access control (request.go:31-34), and the server's own ExternalVolumes gate still decides. So
// the client sends it on each create, and callers do not choose it. The calls on an actor that
// exists need no header (docs/reference/preview-gates.md:27), and the client sends it on no other
// call.
//
// DeleteActor, SuspendActor, ResumeActor, RevertActor, UpdateActor and PutEgressPolicy need ref's
// atespace, name and UID, and are ErrNoUID without them. The lifecycle calls send the UID, so
// Agent Substrate refuses a call for an actor that now has another UID.
//
// The six calls that change an actor (CreateActor, DeleteActor, SuspendActor, ResumeActor,
// RevertActor and UpdateActor) each run under a context of their own that ends after 20 minutes
// and that the caller's cancel and deadline do not end. On the scratch cluster a canceled suspend
// left an actor in SUSPENDING, and a canceled restore left one in RESUMING, until the same call
// came again; gRPC passes a client's cancel on to the server, so a call the caller gives up on
// would leave the actor half done. The server ends each call after 10 minutes, whatever the client
// allows (maxRPCDeadline, cmd/ateapi/internal/server/server.go:56), so the server's limit comes
// first. A deadline that Until sets on the caller's context ends them too, when it comes first.
//
// When Agent Substrate refuses one of them with NOT_FOUND or ABORTED, the client reads the actor
// again before it answers ErrGone or ErrChanged, because neither code always means the actor. At
// the pinned fork, a resume whose template no longer names one of the actor's volumes is NOT_FOUND
// (cmd/ateapi/internal/controlapi/volumes.go:256), and another call in progress on the same actor
// is ABORTED (controlapi/workflow.go:256). A missing template is FAILED_PRECONDITION there, not
// NOT_FOUND (controlapi/actor_template.go:172). When the actor is still the one named, the call's
// own error stands.
//
// SuspendActor asks for a synchronous snapshot. For a running actor it returns once the snapshot
// is in durable storage, so a restore from it cannot lose what the actor did before the suspend.
// An actor that is already SUSPENDED, for example after another client's asynchronous suspend,
// comes back with the snapshot it holds, which may still be only on its node
// (api/ateapi/v1/ateapi.proto:2631-2634). RevertActor returns the actor to SUSPENDED at its durable
// snapshot. UpdateActor moves the actor to another template while its version is still version.
// Each of these and ResumeActor returns the actor as Agent Substrate answers it, and refuses an
// answer that holds no actor with ErrNoActor.
//
// GetActor reads an actor; when ref.UID is set, an actor with another UID is ErrChanged.
// ListActors reads every actor of one atespace, page by page. EgressPolicy reads the actor's
// egress policy, and ok is false when the actor has none; it then reads the actor again, so the
// policy is the named actor's. PutEgressPolicy creates the actor's egress policy, or replaces all
// of its rules. The reads and PutEgressPolicy take the caller's context.
//
// PutEgressPolicy names the actor by atespace and name alone: the fork's policy requests have no
// field for the actor's UID or version, so the client reads the actor before and after the write.
// The caller must make sure that no other actor ever takes ref's name in ref's atespace. If one
// took it between the two reads, the write could reach that actor, and the final read would then
// answer ErrChanged, after the write.
type Client interface {
	CreateActor(ctx context.Context, atespace, name, template string) (Actor, error)
	GetActor(ctx context.Context, ref Ref) (Actor, error)
	ListActors(ctx context.Context, atespace string) ([]Actor, error)
	DeleteActor(ctx context.Context, ref Ref) error
	SuspendActor(ctx context.Context, ref Ref) (Actor, error)
	ResumeActor(ctx context.Context, ref Ref) (Actor, error)
	RevertActor(ctx context.Context, ref Ref) (Actor, error)
	UpdateActor(ctx context.Context, ref Ref, version, template string) (Actor, error)
	EgressPolicy(ctx context.Context, ref Ref) (rules []Rule, ok bool, err error)
	PutEgressPolicy(ctx context.Context, ref Ref, rules []Rule) error
}

type untilKey struct{}

// Until returns ctx with a deadline that the calls which change an actor keep: each of them ends
// at deadline when that comes before its own 20 minutes. The owner of an actor on a worker that
// drains sets the end of the drain, after which the worker kills the actor and no call of the
// owner can save it.
func Until(ctx context.Context, deadline time.Time) context.Context {
	return context.WithValue(ctx, untilKey{}, deadline)
}
