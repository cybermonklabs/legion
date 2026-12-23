package api

// legion_fence.go is the API side of the Legion fence. Each Legion daemon
// project has one fence, the highest epoch a daemon leader of the project raised it to, 0 until a
// raise sets it; its record, its gate, the step each transaction of a daemon's write takes before
// its COMMIT and the raise are internal/dispatch/legion's (fence.go). Here are:
//
//   - the first check (fenceDaemonWrites), which routeHandler mounts on every write route inside
//     the login, sign-in, session and project checks and outside the body's decoder, the keyed
//     layer and the handler: a write whose credential proves the session legion-daemon:<P> is
//     compared, by its Legion-Epoch, with P's fence before it has any effect, and carries the
//     fence's transaction step (legion.TransactionStep) to every transaction it opens, the work it
//     leaves running after its answer included, but the bookkeeping, statistics and settlement
//     that are no change of the write's own (the fencewrite analyzer's Allowed, under
//     internal/lint, names each with its reason);
//   - the raise and the read of a project's fence, PUT and GET /projects/{key}/legion/fence at both
//     versions, and the raise's two checks before the keyed layer: its caller (FENCE_WRITER) and
//     its body (FENCE_INPUT);
//   - the counters of both checks and of the raise (registerLegionFenceMetrics), which carry no
//     project, since anyone who reaches the port reads /metrics.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The counters of the fence. An absent series reads as 0: a series is written once it
// moves.
const (
	// legionFenceChecksMetric counts each check by check and outcome: check="request" once for
	// each daemon write the first check judges (passed, unfenced, stale_epoch, epoch_not_raised,
	// epoch_input) and once for each write that is known to be no daemon's and carries the header
	// (ignored), a write whose broker-issued token did not resolve counting nothing;
	// check="transaction" once for each transaction of a daemon write that wrote and whose step read
	// the fence (passed, stale_epoch, isolation). A read and the raise rows count nothing.
	legionFenceChecksMetric = "envoy_dispatch_legion_fence_checks_total"
	// legionFenceRaisesMetric counts each raise the raise rows judge by outcome: refused
	// (FENCE_WRITER), input (FENCE_INPUT), unchanged, busy (FENCE_BUSY), not_checked
	// (FENCE_NOT_CHECKED) and raised. A keyed repeat is the keyed layer's answer and counts
	// nothing.
	legionFenceRaisesMetric = "envoy_dispatch_legion_fence_raises_total"
)

// The two checks of legionFenceChecksMetric.
const (
	fenceCheckRequest     = "request"
	fenceCheckTransaction = "transaction"
)

// The outcomes the first check counts under check="request" beside legion.OutcomePassed and
// legion.OutcomeStaleEpoch, which the transaction step counts under check="transaction" too
// (legionFenceChecksMetric).
const (
	checkOutcomeUnfenced       = "unfenced"
	checkOutcomeEpochNotRaised = "epoch_not_raised"
	checkOutcomeEpochInput     = "epoch_input"
	checkOutcomeIgnored        = "ignored"
)

// The outcomes of legionFenceRaisesMetric, one for each raise the raise rows judge.
const (
	raiseOutcomeRaised     = "raised"
	raiseOutcomeUnchanged  = "unchanged"
	raiseOutcomeBusy       = "busy"
	raiseOutcomeNotChecked = "not_checked"
	raiseOutcomeRefused    = "refused"
	raiseOutcomeInput      = "input"
)

// The log lines of the fence: each refusal of either check, and each raise the raise rows judge,
// name the project and, where the request has reached them, the epoch and the fence.
const (
	legionFenceRefusedMessage = "dispatch: the Legion fence refused a daemon's write"
	legionFenceRaiseMessage   = "dispatch: a raise of a Legion fence"
)

// registerLegionFenceMetrics adds the fence's two counters to registry and answers them. A nil
// registry, as this package's tests run but where they read the counters, adds none and answers
// nil, which counts nothing (metrics.Counter.Add).
func registerLegionFenceMetrics(registry *metrics.Registry) (checks, raises *metrics.Counter) {
	if registry == nil {
		return nil, nil
	}
	checks = registry.NewCounter(legionFenceChecksMetric,
		"Checks of the Legion fence, by check: request, once for each Legion daemon's write the first check judges and each other write that carries Legion-Epoch and whose caller is known to be no daemon (ignored); transaction, once for each transaction of a daemon's write that wrote and whose step read the fence. By outcome: passed, unfenced (no Legion-Epoch while the fence is 0), stale_epoch, epoch_not_raised, epoch_input, isolation (a transaction that wrote at another level than read committed) and ignored.")
	raises = registry.NewCounter(legionFenceRaisesMetric,
		"Raises of a project's Legion fence, PUT /projects/{key}/legion/fence, by outcome: raised, unchanged (at or below the fence), busy (FENCE_BUSY), not_checked (FENCE_NOT_CHECKED), refused (FENCE_WRITER) and input (FENCE_INPUT).")
	return checks, raises
}

// countFenceCheck counts one check of the fence, check request or transaction, by its outcome.
func (s *server) countFenceCheck(check, outcome string) {
	s.legionFenceChecks.Inc([2]string{"check", check}, [2]string{"outcome", outcome})
}

// judgedRaise counts one raise the raise rows judged, by its outcome, and logs it
// (legionFenceRaiseMessage) with the project, the outcome and then attrs, in their order.
func (s *server) judgedRaise(project, outcome string, attrs ...any) {
	s.legionFenceRaises.Inc([2]string{"outcome", outcome})
	slog.Info(legionFenceRaiseMessage, append([]any{"project", project, "outcome", outcome}, attrs...)...)
}

// legionEpochNumber is the epoch of a Legion-Epoch value: a whole number from 1 with no sign and
// no leading zero, at most 19 digits, of which strconv.ParseInt then refuses those past int64.
var legionEpochNumber = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

// parseLegionEpoch reads the Legion-Epoch of a write of project's daemon: no field line is a write
// that names no epoch (named false), and exactly one field line whose value, as net/http's trim of
// it leaves it, is <project>/<epoch> is that epoch: project in the project-key
// form (contracts.ProjectKeyPattern) and the daemon's own, epoch a whole number from 1 that int64
// holds. Anything else is 400 EPOCH_INPUT: an empty value, two field lines, a comma list, a sign, a
// leading zero, 0, an inner space, a lower-case or over-long project, a missing or second /, an
// epoch past int64, another project.
func parseLegionEpoch(header http.Header, project string) (epoch int64, named bool, err error) {
	values := header.Values(contracts.LegionEpochHeader)
	switch {
	case len(values) == 0:
		return 0, false, nil
	case len(values) > 1:
		return 0, false, errorf(apicode.EpochInput,
			"%s is sent in %d field lines; a write of the Legion daemon of %s carries one, %s/<epoch>",
			contracts.LegionEpochHeader, len(values), project, project)
	}
	key, number, slashed := strings.Cut(values[0], "/")
	if !slashed || !projectKeyPattern.MatchString(key) || !legionEpochNumber.MatchString(number) {
		return 0, false, errorf(apicode.EpochInput,
			"%s %q is no <project>/<epoch>: a project key and a whole number from 1, with no sign, no leading zero and no space",
			contracts.LegionEpochHeader, values[0])
	}
	if epoch, err = strconv.ParseInt(number, 10, 64); err != nil {
		return 0, false, errorf(apicode.EpochInput, "%s %q names an epoch past the largest, 9223372036854775807",
			contracts.LegionEpochHeader, values[0])
	}
	if key != project {
		return 0, false, errorf(apicode.EpochInput,
			"%s %q names project %s, and this write's credential proves the session of the Legion daemon of %s, whose epoch it names on every write",
			contracts.LegionEpochHeader, values[0], key, project)
	}
	return epoch, true, nil
}

// legionDaemonProject is the project P whose Legion daemon r's credential proves the session of,
// legion-daemon:<P>, whether it proves one, and whether that is known. Only a broker-issued token
// proves a session (credentialProvesSession), and decideBrokerToken has decided it before any
// layer reads it, so this resolves nothing of its own: a request that presents no such token is
// known at once to be no daemon's, the bearer of a daemon's token file among them, and one whose
// broker-issued token did not resolve (a token the broker does not hold live, a broker that did
// not answer) is not known to be a daemon's or another caller's.
func (s *server) legionDaemonProject(r *http.Request) (project string, daemon, known bool) {
	actor, resolved := s.brokerCredentialActor(r)
	if !resolved {
		_, presented := ciphertoken.Presented(r)
		return "", false, !presented
	}
	project, daemon = daemonSessionProject(actor)
	return project, daemon, true
}

// daemonSessionProject is the project P whose Legion daemon's session, legion-daemon:<P>, actor's
// credential proves, and whether it proves one: the one rule both the first check
// (legionDaemonProject) and the raise's caller check (refuseFenceRaiseByAnother) read a daemon's
// session by. Only a credential that proves a session proves a daemon's (credentialProvesSession).
func daemonSessionProject(actor model.Actor) (string, bool) {
	if !credentialProvesSession(actor) {
		return "", false
	}
	return strings.CutPrefix(actor.ID, legionDaemonSessionPrefix)
}

// fenceDaemonWrites is the fence's first check, which routeHandler mounts on every write route
// just inside the project check, so on a request it runs after the login, sign-in, session and
// project checks, whose codes come first, and before the body's decoder, the authority gate, the
// closed-issue check, an upload's spool, the keyed layer and the handler:
// a refusal has no effect at all, no key claimed, no body read or spooled, no handler run.
//
// A write whose credential proves no daemon's session (legionDaemonProject) is passed on as it
// came, its Legion-Epoch unread, and counted ignored where it carries one and its caller is known:
// one whose broker-issued token did not resolve counts nothing, and the layer that resolves its
// caller refuses it further in. A daemon write of P is
// judged on P's fence, read in one statement, and its Legion-Epoch (parseLegionEpoch):
// malformed, sent twice or naming another project is 400 EPOCH_INPUT; none while the fence is 0
// is unfenced and passes; none above 0 is 409 STALE_EPOCH; an epoch below the fence 409
// STALE_EPOCH, above it 409 EPOCH_NOT_RAISED, and at it passes. A daemon write of P's fence
// applies to every issue it writes, another project's included. Each refusal is logged with the
// route, the project and the fence, and with the epoch where its header parsed (an EPOCH_INPUT
// refusal logs how many field lines the header has instead), and each judgment counted. A write
// that passes carries the fence's transaction step at its epoch, 0 for a write that names none
// (legion.TransactionStep), which legion.WithTransactionStep registers as an ordinary commit step
// on the request, before the keyed layer inside registers its commit mark: each transaction the
// write opens on the pool that holds a surviving write runs the step just before its COMMIT, the
// commit mark after it, so a raise that lands while the write runs refuses its later transactions,
// an unfenced write's included, a record's retry, which takes the step over (retryRecord,
// legion.TransactionStepOf), and the record of a GitHub rate limit that one of its calls met
// (ratelimit.Store.Record) among them. No option that a bookkeeping transaction of a daemon write
// takes removes the fence's check; the transactions of admitConditionalEdit and
// insertRelatedChecks each run it, and under a raise each is refused with 409 STALE_EPOCH and
// stores nothing (legion.WithTransactionStep, legion.CheckFence). A refusal at a commit is the
// handler's error and no conflict PostgreSQL returned, so the write attempts run the handler once
// (writeAttempts) and the write answers 409 once. The step's count (judgedTransaction, made once
// for the route) logs that refusal as the first check logs its own, with check="transaction". Its
// request also names the write's project and epoch (withFencedWrite), which writeHandlerError
// reads.
// afterFenceCheck, a test's barrier, runs then, before the handler.
//
// The raise rows (routeRow.RaisesFence) are passed over, since a raise's epoch is the value the
// comparison would read; their caller is checked instead (refuseFenceRaiseByAnother).
// fenceMounted, a test's record, hears the name of each route this mounts on, the raise rows
// among them, as routeHandler builds its chain.
func (s *server) fenceDaemonWrites(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	if s.fenceMounted != nil {
		s.fenceMounted(name)
	}
	if route.RaisesFence {
		return s.refuseFenceRaiseByAnother(handler)
	}
	judgedTransaction := func(outcome string, stale *legion.StaleEpochError) {
		s.countFenceCheck(fenceCheckTransaction, outcome)
		if stale != nil {
			slog.Info(legionFenceRefusedMessage, "route", name, "project", stale.Project, "epoch", stale.Epoch, "named", stale.Epoch > 0,
				"fence", stale.Fence, "code", apicode.StaleEpoch.Name(), "check", fenceCheckTransaction)
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		project, daemon, known := s.legionDaemonProject(r)
		if !daemon {
			if known && len(r.Header.Values(contracts.LegionEpochHeader)) > 0 {
				s.countFenceCheck(fenceCheckRequest, checkOutcomeIgnored)
			}
			handler(w, r)
			return
		}
		fence, err := legion.ReadFence(r.Context(), s.deps.Store.Pool, project)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		epoch, named, err := parseLegionEpoch(r.Header, project)
		if err != nil {
			s.countFenceCheck(fenceCheckRequest, checkOutcomeEpochInput)
			slog.Info(legionFenceRefusedMessage, "route", name, "project", project,
				"field_lines", len(r.Header.Values(contracts.LegionEpochHeader)), "fence", fence.Epoch, "code", apicode.EpochInput.Name())
			s.writeHandlerError(w, r, err)
			return
		}
		outcome, refusal := judgeLegionEpoch(project, epoch, named, fence.Epoch)
		s.countFenceCheck(fenceCheckRequest, outcome)
		if refusal != nil {
			slog.Info(legionFenceRefusedMessage, "route", name, "project", project, "epoch", epoch, "named", named,
				"fence", fence.Epoch, "code", refusal.code.Name())
			s.writeHandlerError(w, r, refusal)
			return
		}
		fenced := r.WithContext(withFencedWrite(legion.WithTransactionStep(r.Context(),
			legion.TransactionStep(project, epoch, judgedTransaction, s.afterFenceGate)), project, epoch))
		if s.afterFenceCheck != nil {
			s.afterFenceCheck()
		}
		handler(w, fenced)
	}
}

// fencedWriteKey carries, on the request of a daemon write that passed the fence's first check,
// the write's project and epoch (fencedWrite).
type fencedWriteKey struct{}

type fencedWrite struct {
	project string
	epoch   int64
}

// withFencedWrite is ctx naming a daemon write of project at epoch, 0 for one that names none.
func withFencedWrite(ctx context.Context, project string, epoch int64) context.Context {
	return context.WithValue(ctx, fencedWriteKey{}, fencedWrite{project: project, epoch: epoch})
}

// staleAtOwnEpoch reports whether stale refuses a write of r's own project at r's own epoch, r a
// daemon write that passed the fence's first check: the fence stands above that epoch, whichever
// write of it the refusal was of. A nil r is no such write.
func staleAtOwnEpoch(r *http.Request, stale *legion.StaleEpochError) bool {
	if r == nil {
		return false
	}
	own, ok := r.Context().Value(fencedWriteKey{}).(fencedWrite)
	return ok && own.project == stale.Project && own.epoch == stale.Epoch
}

// judgeLegionEpoch is the first check's verdict on a write of project's daemon at epoch, named
// false for a write that names none, under the fence: its outcome as legionFenceChecksMetric
// counts it, and its refusal, nil for a write that passes.
func judgeLegionEpoch(project string, epoch int64, named bool, fence int64) (string, *apiError) {
	switch {
	case !named && fence == 0:
		return checkOutcomeUnfenced, nil
	case !named:
		return legion.OutcomeStaleEpoch, errorf(apicode.StaleEpoch,
			"this write of the Legion daemon of %s names no %s, and the project's fence stands at epoch %d: a daemon leader raised it, and this write changed nothing",
			project, contracts.LegionEpochHeader, fence)
	case epoch < fence:
		return legion.OutcomeStaleEpoch, errorf(apicode.StaleEpoch,
			"this write's %s %s/%d is below the project's fence, epoch %d: a newer daemon leader of %s raised it, and this write changed nothing",
			contracts.LegionEpochHeader, project, epoch, fence, project)
	case epoch > fence:
		return checkOutcomeEpochNotRaised, errorf(apicode.EpochNotRaised,
			"this write's %s %s/%d is above the project's fence, epoch %d: raise the fence to it (PUT /api/v1/projects/%s/legion/fence) and send the write again; it changed nothing",
			contracts.LegionEpochHeader, project, epoch, fence, project)
	}
	return legion.OutcomePassed, nil
}

// refuseFenceRaiseByAnother is the raise's check of its caller, which fenceDaemonWrites mounts on
// the raise rows in place of the comparison, so it runs before the body's decoder and the keyed
// layer: no caller but the daemon gets an answer the keyed layer kept under the daemon's key, and
// a refused raise claims no key. The project's daemon is a credential that proves the session
// legion-daemon:{key} of the project the path names, holds legion-status and does not hold person;
// every other caller the outer layers let through is 403 FENCE_WRITER, and the fence stays as it
// stood. A caller that does not resolve is answered its own refusal, as a route answers it.
func (s *server) refuseFenceRaiseByAnother(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, _, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		project := r.PathValue("key")
		if daemonOf, proved := daemonSessionProject(actor); proved && daemonOf == project &&
			actor.Credential.Holds(model.ScopeLegionStatus) && !actor.Credential.Holds(model.ScopePerson) {
			handler(w, r)
			return
		}
		s.judgedRaise(project, raiseOutcomeRefused, "caller", actor.ID, "code", apicode.FenceWriter.Name())
		writeError(w, r, apicode.FenceWriter, "only the Legion daemon of "+project+" raises its fence: a credential that proves the session "+
			legionDaemonSessionPrefix+project+", holds the "+model.ScopeLegionStatus+" scope and does not hold "+model.ScopePerson+
			"; the fence stays as it stood")
	}
}

// refuseFenceInput is the raise's check of its body, a layer of the raise rows that routeHandler
// mounts just outside the keyed layer, as gateApproveOnlyAskAnswer sits, and inside the body's
// decoder: an epoch that is no whole number from 1 is 400 FENCE_INPUT before a key is
// looked up or claimed, and at /api/v1, where no PUT is keyed, before anything of the handler.
// The decoder has read the body by then, so a body that is no JSON, sent under another content
// type or past the bound keeps the decoder's own code.
func (s *server) refuseFenceInput(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if input := v2Body[putLegionFenceInput](r); input.Epoch < 1 {
			s.judgedRaise(r.PathValue("key"), raiseOutcomeInput, "code", apicode.FenceInput.Name())
			writeError(w, r, apicode.FenceInput, "epoch must be a whole number from 1 to 9223372036854775807")
			return
		}
		handler(w, r)
	}
}

// putLegionFenceInput is the body of PUT /projects/{key}/legion/fence at both versions: the epoch
// to raise the project's fence to.
type putLegionFenceInput struct {
	Epoch fenceEpoch `json:"epoch" required:"true"`
}

// fenceEpoch is the epoch of a raise as its body writes it: any JSON value decodes into it, a whole
// number from 1 to 9223372036854775807 as itself and every other value as 0, which is no epoch, so
// 0, -1, 1.5, "x", null and a body without it each reach the raise's own 400 FENCE_INPUT
// (refuseFenceInput) at both versions, rather than the decoder's INVALID_JSON for a value of
// another JSON type. A body that is no JSON at all is still the decoder's to refuse. It is an
// integer, not a struct, so the OpenAPI emitter reaches no object of its own in it.
type fenceEpoch int64

// UnmarshalJSON reads data, any JSON value, as an epoch: an integer literal that int64 holds and
// that is 1 or more is that epoch, and every other value is 0. It refuses nothing.
func (e *fenceEpoch) UnmarshalJSON(data []byte) error {
	value, err := strconv.ParseInt(string(data), 10, 64)
	if err != nil || value < 1 {
		value = 0
	}
	*e = fenceEpoch(value)
	return nil
}

// JSONSchemaBytes is the schema the OpenAPI emitter writes for the epoch (jsonschema-go's
// RawExposer): an integer of 1 or more, which is what refuseFenceInput holds a value to. The
// bytes are built per call, since each property takes the schema as its own and the emitter
// writes on it.
func (fenceEpoch) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{"type":"integer","minimum":1}`), nil
}

// InlineJSONSchema marks the schema to be written where the epoch stands rather than declared
// under a name of its own (jsonschema-go's SchemaInliner): an epoch is an integer, and no client
// imports a name for it.
func (fenceEpoch) InlineJSONSchema() {}

// legionFenceAnswer is what the raise and the read of a project's fence answer: the project, its
// epoch, when the raise that set it wrote it (holding the gate, just before its commit) and the
// session that raised it, with the epoch 0 and both others null where no raise set the fence.
type legionFenceAnswer struct {
	Project  string     `json:"project"`
	Epoch    int64      `json:"epoch"`
	RaisedAt *time.Time `json:"raised_at"`
	RaisedBy *string    `json:"raised_by"`
}

// answerLegionFence is fence as the routes answer it.
func answerLegionFence(fence legion.Fence) legionFenceAnswer {
	return legionFenceAnswer{Project: fence.Project, Epoch: fence.Epoch, RaisedAt: fence.RaisedAt, RaisedBy: fence.RaisedBy}
}

// The Retry-After of the raise's two 503s, in seconds: FENCE_BUSY's wait is a transaction still
// holding the gate, or a registration holding the activation lock (legion.ErrFenceBusy), and
// FENCE_NOT_CHECKED's a server process of an earlier build until it stops and its row leaves the
// registry.
const (
	fenceBusyRetryAfter       = 1
	fenceNotCheckedRetryAfter = 30
)

// putLegionFence answers PUT /projects/{key}/legion/fence at both versions: raise the project's
// fence to the body's epoch, as the session of the project's daemon, whose caller and body the
// layers in front of it have checked (refuseFenceRaiseByAnother, refuseFenceInput), and at
// /api/v2 behind the keyed layer, whose repeat of a key answers the first call's answer.
//
// legion.RaiseFence answers a raise to an epoch at or below the fence it reads at once, with that
// fence, and changes nothing; it runs any other raise, which returns only once every transaction of
// the project that passed its check under an older epoch has committed or rolled back. Either
// answers 200 with the fence as the raise leaves it. A raise answers 503 FENCE_BUSY with
// Retry-After 1 where its wait for the gate, or for the activation lock, outlasted its bound
// (legion.ErrFenceBusy), and 503 FENCE_NOT_CHECKED with Retry-After 30, naming each process, where
// a server process of a build that does not check the fence may still serve. Neither 503 changes the
// fence, and the raise keeps no failure in the keyed layer (keepKeyedFailure), so a repeat of
// either runs again. Each raise that gets one of those answers is logged with the project, the
// epoch and the fence (the one the raise leaves, and for a 503 the one it read at first), and
// counted; any other failure, the read of its caller's among them, is answered that failure alone.
func (s *server) putLegionFence(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("key")
	epoch := int64(v2Body[putLegionFenceInput](r).Epoch)
	// The caller check proved the session the raise records (refuseFenceRaiseByAnother).
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	raised, err := legion.RaiseFence(r.Context(), s.deps.Store.Pool, project, epoch, caller.ID, legion.RaiseHooks{AfterGate: s.afterRaiseGate})
	var notChecked *legion.FenceNotCheckedError
	switch {
	case errors.As(err, &notChecked):
		s.judgedRaise(project, raiseOutcomeNotChecked, "epoch", epoch, "fence", raised.Fence.Epoch,
			"processes", len(notChecked.Processes), "error", err)
		refusal := errorf(apicode.FenceNotChecked, "%s", notChecked.Error())
		refusal.retryAfter = fenceNotCheckedRetryAfter
		s.writeHandlerError(w, r, refusal)
		return
	case errors.Is(err, legion.ErrFenceBusy):
		s.judgedRaise(project, raiseOutcomeBusy, "epoch", epoch, "fence", raised.Fence.Epoch, "error", err)
		refusal := errorf(apicode.FenceBusy,
			"the raise of the Legion fence of %s to %d waited longer than %s for a lock (a daemon write's transaction holding the fence's gate, or a server process's registration holding its activation lock), and changed nothing; send it again",
			project, epoch, legion.RaiseLockTimeout)
		refusal.retryAfter = fenceBusyRetryAfter
		s.writeHandlerError(w, r, refusal)
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	outcome := raiseOutcomeUnchanged
	if raised.Raised {
		outcome = raiseOutcomeRaised
	}
	s.judgedRaise(project, outcome, "epoch", epoch, "fence", raised.Fence.Epoch, "by", caller.ID)
	WriteJSON(w, http.StatusOK, answerLegionFence(raised.Fence))
}

// getLegionFence answers GET /projects/{key}/legion/fence at both versions: the project's fence,
// epoch 0 with raised_at and raised_by null where no raise set it, to each caller that sees the
// project (refuseUnseenProject), by the request's one read of what the caller sees (viewerAt): its
// person's projects (a private one's owner and access list) and, for an agent's credential, the
// private projects its list names (access.CredentialCovers). A key no project holds, and a
// private project the caller does not see, are one answer, 404 PROJECT_NOT_FOUND
// (errProjectNotFound): an object the caller cannot see answers as one that does not exist
// (project_scope.go). The sight gate holds this path's project to the caller before the handler
// runs (sightPath), as it holds GET /api/v2/projects/{key}/controller and every other route whose
// path names a project.
func (s *server) getLegionFence(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	project := r.PathValue("key")
	if err := s.refuseUnseenProject(r.Context(), caller, project); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	fence, err := legion.ReadFence(r.Context(), s.deps.Store.Pool, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answerLegionFence(fence))
}
