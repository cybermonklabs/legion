package api

import (
	"context"
	"net/http"
	"time"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	apiusecases "github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

// background is the Background of s, which Register answers.
func (s *server) background() Background {
	return Background{
		Wait:                      s.waitBackground,
		Stop:                      s.stopAdmission,
		Running:                   s.running,
		ListenAgent:               (&apigoing.Server{Server: s.Server}).ListenAgentAtItsDirectory,
		ArmExit:                   s.NatsExit.Arm,
		SettleDeliveries:          (&conversations.Server{Server: s.Server}).SettleOwedDeliveries,
		EventHead:                 (&apiaccess.Server{Server: s.Server}).EventFeedHead,
		PageLogin:                 (&apiaccess.Server{Server: s.Server}).PageLogin,
		EventHorizon:              s.Horizon,
		RunRankOrders:             (&apiissues.Server{Server: s.Server}).RunRankOrders,
		RunCheckStates:            (&apidelivery.Server{Server: s.Server}).RunCheckStates,
		PostSystemMessage:         (&conversations.Server{Server: s.Server}).PostSystemMessage,
		Undelivered:               undeliveredWriter{server: s},
		RelayIntent:               (&conversations.Server{Server: s.Server}).RelayIntent,
		TimeAuth:                  requestkit.Of(s.Server).TimeAuth,
		SourceMap:                 s.routeHandler(platform.SourceMapRoute(s.Server)),
		AskAtCommit:               apiusecases.Of(s.Server).AskAtLinkCommit,
		RunGitHubSnippetEvictions: (&github.Server{Server: s.Server}).RunGitHubSnippetEvictions,
		PrepareOpenAPI:            s.prepareOpenAPI,
		WrapWriteMount:            s.wrapWriteMount,
		RunChangePlanner: func(ctx context.Context) {
			s.Detached.Go(func() { apigoing.Of(s.Server).RunChangePlanner(ctx) })
		},
		Mux:     s.mux,
		Server:  s.Server,
		Chain:   s.operationChain,
		Request: s.requestValue,
		WarmCommentLists: func() {
			s.Detached.Go(func() {
				(&conversations.Server{Server: s.Server}).WarmCommentLists(s.Lifetime, conversations.CommentListWarm)
			})
		},
		StartHorizonObserver:     (&platform.Server{Server: s.Server}).StartHorizonObserver,
		StartSocketAccessRefresh: apiaccess.Of(s.Server).StartSocketAccessRefresh,
	}
}

// Background is the work a registered server does beside answering its requests, for the process
// that serves it to drive, and what the operations of modules are mounted with in a process with
// the api role. They register on Mux, so that a going run reaches an operation as it reaches a row
// of the table. Chain is the layers that each row of the table has, around the handler that Huma's
// policy layer gives, for the operation of facts at the version served, which the composition that
// the server registered with holds. Request is what the handler of an operation reads of r.
//
// Shutdown calls ArmExit first, lets HTTP drain, then calls Stop, which refuses new work, then Wait,
// which joins the work in flight, and closes the pools last.
type Background struct {
	Wait    func()
	Stop    func()
	Running func() map[string]int
	// ListenAgent binds the private socket the worker supervisor uses.
	ListenAgent func(runtime string) (*apigoing.AgentListener, error)
	ArmExit     func(time.Time)
	// SettleDeliveries is one pass of the delivery sweep (settleOwedDeliveries): it settles the
	// owed attempts nothing can send any more and sends none, since the outbox's relay sends every
	// delivery. RunDeliveryResume runs it under a lease of its own.
	SettleDeliveries func(context.Context) error
	// EventHead is the event_head GET /auth/whoami answers (eventFeedHead): an id at or below which
	// every event is already final, which a page resumes its first events subscription from.
	EventHead func(context.Context) (int64, error)
	// PageLogin is the person GET /auth/whoami answers, as the page's admission resolves the
	// request's credential (pageLogin): the sign-in, or the credential its Authorization header
	// presents, which must act for a person. signIn says the credential is the browser's sign-in.
	// A refusal is written, and ok is false. Only a missing sign-in can include formerHostOrigins.
	PageLogin func(w http.ResponseWriter, r *http.Request, formerHostOrigins []string) (login string, signIn, ok bool)
	// EventHorizon answers the server's one events.Horizon (core.Server.Horizon),
	// built on the first call: the safe horizon every reader that pages the event log by a global
	// id cursor reads up to. The suggestion outcome sweep takes it (RunSuggestionOutcomeSweep) so
	// it trails that horizon as the live event feed does, rather than observing on a Horizon of
	// its own: one per process is what lets its readers share an observation. Only a server
	// registered with a Store has an event log to answer for.
	EventHorizon func() *events.Horizon
	// WrapWriteMount serves handler as every write of the route table is served: it runs again after a
	// conflict in Postgres that stored nothing (writeAttempts). A write mounted beside the table takes
	// it, and says with AnswersConflict which error it answers. The WRITE_CONFLICT that ends its attempts
	// tells the person to do what remedy says: SendAgain where the same request can still work.
	WrapWriteMount func(method, pattern, remedy string, handler http.HandlerFunc) http.HandlerFunc
	RunRankOrders  func(context.Context, <-chan struct{})
	// RunCheckStates is the check states settler's loop (RunCheckStates, api/delivery/check_states.go), which
	// each process whose roles include worker runs on its own reservation of the lease pool and its
	// listener hub's wake on CheckStatesOwedChannel, until ctx ends: it publishes one
	// check.state_changed event for each change of the state of a `before_merge` check at an open
	// head, or at a head an open pull request has left, and of the results or the failed CI runs
	// that the state names.
	RunCheckStates func(ctx context.Context, leases duty.Leases, wake <-chan struct{})
	// PostSystemMessage posts message on its issue under its own id (model.SystemMessage) as a
	// comment written by actor, a system actor of Dispatch's own, through the writer by which an
	// issue write leaves a comment (postSystemMessage, queueIssueCommentAs), and answers the
	// comment's id; a post made again under the same id writes no second comment. Dispatch's outbox
	// posts the note about the events that an older build noted as undelivered to a role with it
	// (internal/dispatch/outbox, postUndeliveredNotes).
	PostSystemMessage func(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error)
	// Undelivered queues the comment about end, a send to a role that ended undelivered in tx, a
	// transaction that the caller opened (queueUndelivered). It locks the issue or the document that
	// the comment goes to, and the caller commits tx through the model.CommitComment it answers, so
	// the end and its comment are stored together or not at all. It answers nil where no comment
	// tells of the end, and the caller then commits tx itself: where the post, its mention or its
	// document is gone, or another attempt of it for the role is on its way or arrived, and, with one
	// Error line, where the event's row or its document is gone or the event is of neither an issue
	// nor a document. The relay calls it for the posts it ends, and Dispatch's outbox for the ends it
	// writes (outbox.Deps.Undelivered).
	Undelivered rolesend.UndeliveredWriter
	// RelayIntent relays one delivery intent (model.DeliveryIntent) that a write of this API
	// committed: it sends the intent's post to its addressee through the Envoy listener, and
	// settles the intent and its attempt on the answer in a transaction whose last statement before
	// its commit is the fence's lock of the outbox's publisher hold. The outbox calls it for each
	// intent it relays, with the intent's turn on its chain (outbox.Deps.Intents).
	RelayIntent model.RelayFunc
	// TimeAuth wraps a handler mounted beside the API route table that resolves a caller (the
	// /auth routes that resolve one, the RUM forward and the GitHub proxy) so each request carries
	// an authentication-time accumulator observed once the handler
	// returns, on the server's envoy_dispatch_auth_duration_seconds histogram (TimeAuth). A
	// request whose handler neither resolves a credential (TimeSignIn) nor names the one it
	// refuses (NameCredential) records nothing.
	TimeAuth func(http.HandlerFunc) http.HandlerFunc
	// SourceMap answers the requests that platform.NamesSourceMap accepts, behind the gates of an API read.
	SourceMap   http.HandlerFunc
	AskAtCommit func(ctx context.Context, w http.ResponseWriter, aboutToResolve *http.Request) context.Context
	// RunGitHubSnippetEvictions removes the GitHub snippet route's hot copies of each repository
	// whose durable invalidation generation moved, on each signal of wake, until ctx ends
	// (runGitHubSnippetEvictions). cmd/dispatch gives it the shared listener's wake on
	// github.AuthorityChannel.
	RunGitHubSnippetEvictions func(ctx context.Context, wake <-chan struct{})
	// PrepareOpenAPI renders and caches the documents of /api/v2 and /api/internal before serving starts.
	// A server that does not call it waits to render until the first document request.
	PrepareOpenAPI func() error
	// RunChangePlanner starts planning the queued command-bar runs and carrying out the approved
	// ones, until ctx ends (going.Server.RunChangePlanner). Wait joins it.
	RunChangePlanner func(ctx context.Context)
	// WarmCommentLists starts the paced build of the comment lists a starting process keeps for
	// readers (warmCommentLists). The process calls it once, as it starts serving.
	WarmCommentLists func()
	Mux              RouteMux
	// Server is the server itself, for the operations whose handlers are still in a package under api.
	Server  *core.Server
	Chain   func(facts routing.OperationFacts) func(http.Handler) http.Handler
	Request func(r *http.Request) *routing.Request
	// StartHorizonObserver registers the gauge of the safe horizon's lag and starts the loop that
	// observes the horizon for it, which ends with the server's lifetime (startHorizonObserver).
	// Only a process whose roles open the horizon's pool calls it, once, on a server registered
	// with a Store and a metrics registry.
	StartHorizonObserver func()
	// StartSocketAccessRefresh starts the loop that asks, every socketAccessRefreshInterval while a
	// live socket is open, whether anything is restricted. Where something was at the check before, it
	// has each socket read its reader again before it asks, so a check that gets no answer holds
	// nothing up, and where the answer changed, it does so after it. It ends with the server's
	// lifetime. Each process that serves live sockets calls it once, on a server registered with a
	// Store.
	StartSocketAccessRefresh func()
}

func (s *server) stopAdmission() {
	s.joinRelay()
	for _, counted := range s.backgroundKinds() {
		counted.work.Stop()
	}
}

func (s *server) joinRelay() { s.RelayJoin.Go(s.EventRelay.Wait) }

func (s *server) waitBackground() {
	s.joinRelay()
	kinds := s.backgroundKinds()
	var passed []any
	for _, counted := range kinds {
		if !counted.passable || counted.work.WaitContext(s.NatsExit.Ctx) == nil {
			continue
		}
		if count := counted.work.Running(); count != 0 {
			passed = append(passed, counted.kind, count)
		}
	}
	if len(passed) != 0 {
		s.Log().Warn(backgroundExitWarning, passed...)
	}
	for _, counted := range kinds {
		if !counted.passable {
			counted.work.Wait()
		}
	}
}

const backgroundExitWarning = "dispatch: stopped waiting for agent-stream work at the exit deadline"

type countedWork struct {
	kind     string
	work     *duty.Work
	passable bool
}

func (s *server) backgroundKinds() []countedWork {
	kinds := []countedWork{
		{kind: "listeners", work: &s.AgentListeners},
		{kind: "detached", work: &s.Detached},
		{kind: "sockets", work: &s.LiveSockets.Serving},
		{kind: "socket_handlers", work: &s.SocketHandlers},
		{kind: "subscriptions", work: &s.Subscriptions},
		{kind: "agent_subscriptions", work: &s.AgentSubscriptions, passable: true},
		{kind: "interrupts", work: &s.AgentInterrupts, passable: true},
		{kind: "hub", work: &s.DeliveryHub.Running},
		{kind: "relay", work: &s.RelayJoin},
		{kind: "fetches", work: &s.GithubSnippets.Running},
		{kind: "workers", work: &s.ReadWork},
		{kind: "horizon", work: &s.HorizonObserver},
		{kind: "socket_access", work: &s.SocketAccessRefresh},
	}
	return append(kinds, s.testHookKinds()...)
}

func (s *server) running() map[string]int {
	counts := map[string]int{}
	for _, counted := range s.backgroundKinds() {
		if count := counted.work.Running(); count != 0 {
			counts[counted.kind] = count
		}
	}
	return counts
}
