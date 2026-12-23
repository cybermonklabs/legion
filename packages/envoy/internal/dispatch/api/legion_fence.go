package api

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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	legionFenceChecksMetric = "envoy_dispatch_legion_fence_checks_total"
	legionFenceRaisesMetric = "envoy_dispatch_legion_fence_raises_total"
)

const (
	fenceCheckRequest     = "request"
	fenceCheckTransaction = "transaction"
)

const (
	checkOutcomeUnfenced       = "unfenced"
	checkOutcomeEpochNotRaised = "epoch_not_raised"
	checkOutcomeEpochInput     = "epoch_input"
	checkOutcomeIgnored        = "ignored"
)

const (
	raiseOutcomeRaised     = "raised"
	raiseOutcomeUnchanged  = "unchanged"
	raiseOutcomeBusy       = "busy"
	raiseOutcomeNotChecked = "not_checked"
	raiseOutcomeRefused    = "refused"
	raiseOutcomeInput      = "input"
)

const (
	legionFenceRefusedMessage = "dispatch: the Legion fence refused a daemon's write"
	legionFenceRaiseMessage   = "dispatch: a raise of a Legion fence"
)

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

func (s *server) countFenceCheck(check, outcome string) {
	s.legionFenceChecks.Inc([2]string{"check", check}, [2]string{"outcome", outcome})
}

func (s *server) judgedRaise(project, outcome string, attrs ...any) {
	s.legionFenceRaises.Inc([2]string{"outcome", outcome})
	slog.Info(legionFenceRaiseMessage, append([]any{"project", project, "outcome", outcome}, attrs...)...)
}

var legionEpochNumber = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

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

func (s *server) legionDaemonProject(r *http.Request) (project string, daemon, known bool) {
	actor, resolved := s.brokerCredentialActor(r)
	if !resolved {
		_, presented := ciphertoken.Presented(r)
		return "", false, !presented
	}
	project, daemon = daemonSessionProject(actor)
	return project, daemon, true
}

// (legionDaemonProject) and the raise's caller check (refuseFenceRaiseByAnother) read a daemon's
func daemonSessionProject(actor model.Actor) (string, bool) {
	if !credentialProvesSession(actor) {
		return "", false
	}
	return strings.CutPrefix(actor.ID, legionDaemonSessionPrefix)
}

// comparison would read; their caller is checked instead (refuseFenceRaiseByAnother).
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
		fenced := r.WithContext(withFencedWrite(store.WithFenceStep(r.Context(),
			legion.TransactionStep(project, epoch, judgedTransaction, s.afterFenceGate)), project, epoch))
		if s.afterFenceCheck != nil {
			s.afterFenceCheck()
		}
		handler(w, fenced)
	}
}

type fencedWriteKey struct{}

type fencedWrite struct {
	project string
	epoch   int64
}

func withFencedWrite(ctx context.Context, project string, epoch int64) context.Context {
	return context.WithValue(ctx, fencedWriteKey{}, fencedWrite{project: project, epoch: epoch})
}

func staleAtOwnEpoch(r *http.Request, stale *legion.StaleEpochError) bool {
	if r == nil {
		return false
	}
	own, ok := r.Context().Value(fencedWriteKey{}).(fencedWrite)
	return ok && own.project == stale.Project && own.epoch == stale.Epoch
}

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

type putLegionFenceInput struct {
	Epoch fenceEpoch `json:"epoch" required:"true"`
}

// (refuseFenceInput) at both versions, rather than the decoder's INVALID_JSON for a value of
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

type legionFenceAnswer struct {
	Project  string     `json:"project"`
	Epoch    int64      `json:"epoch"`
	RaisedAt *time.Time `json:"raised_at"`
	RaisedBy *string    `json:"raised_by"`
}

func answerLegionFence(fence legion.Fence) legionFenceAnswer {
	return legionFenceAnswer{Project: fence.Project, Epoch: fence.Epoch, RaisedAt: fence.RaisedAt, RaisedBy: fence.RaisedBy}
}

const (
	fenceBusyRetryAfter       = 1
	fenceNotCheckedRetryAfter = 30
)

// layers in front of it have checked (refuseFenceRaiseByAnother, refuseFenceInput), and at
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

// project (refuseUnseenProject), by the request's one read of what the caller sees (viewerAt): its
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
