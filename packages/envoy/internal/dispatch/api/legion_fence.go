package api

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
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
	raiseOutcomeInput      = "input"
)

const legionFenceRefusedMessage = "dispatch: the Legion fence refused a daemon's write"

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
	s.LegionFenceChecks.Inc([2]string{"check", check}, [2]string{"outcome", outcome})
}

var legionEpochNumber = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

func parseLegionEpoch(header http.Header, project string) (epoch int64, named bool, err error) {
	values := header.Values(contracts.LegionEpochHeader)
	switch {
	case len(values) == 0:
		return 0, false, nil
	case len(values) > 1:
		return 0, false, core.Errorf(apicode.EpochInput,
			"%s is sent in %d field lines; a write of the Legion daemon of %s carries one, %s/<epoch>",
			contracts.LegionEpochHeader, len(values), project, project)
	}
	key, number, slashed := strings.Cut(values[0], "/")
	if !slashed || !core.ProjectKeyPattern.MatchString(key) || !legionEpochNumber.MatchString(number) {
		return 0, false, core.Errorf(apicode.EpochInput,
			"%s %q is no <project>/<epoch>: a project key and a whole number from 1, with no sign, no leading zero and no space",
			contracts.LegionEpochHeader, values[0])
	}
	if epoch, err = strconv.ParseInt(number, 10, 64); err != nil {
		return 0, false, core.Errorf(apicode.EpochInput, "%s %q names an epoch past the largest, 9223372036854775807",
			contracts.LegionEpochHeader, values[0])
	}
	if key != project {
		return 0, false, core.Errorf(apicode.EpochInput,
			"%s %q names project %s, and this write's credential proves the session of the Legion daemon of %s, whose epoch it names on every write",
			contracts.LegionEpochHeader, values[0], key, project)
	}
	return epoch, true, nil
}

func (s *server) legionDaemonProject(r *http.Request) (project string, daemon bool, err error) {
	actor, broker, err := s.BrokerCredentialActor(r)
	if err != nil || !broker {
		return "", false, err
	}
	project, daemon = core.DaemonSessionProject(actor)
	return project, daemon, nil
}

func (s *server) fenceDaemonWrites(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	if s.FenceMounted != nil {
		s.FenceMounted(name)
	}
	if refuses := core.CallerKindFactsOf(route.Caller.Kind).FenceRefuses; refuses != nil {
		return s.refusingGate(route, refuses, handler)
	}
	judgedTransaction := func(outcome string, stale *legion.StaleEpochError) {
		s.countFenceCheck(fenceCheckTransaction, outcome)
		if stale != nil {
			slog.Info(legionFenceRefusedMessage, "route", name, "project", stale.Project, "epoch", stale.Epoch, "named", stale.Epoch > 0,
				"fence", stale.Fence, "code", apicode.StaleEpoch.Name(), "check", fenceCheckTransaction)
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		project, daemon, err := s.legionDaemonProject(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !daemon {
			if len(r.Header.Values(contracts.LegionEpochHeader)) > 0 {
				s.countFenceCheck(fenceCheckRequest, checkOutcomeIgnored)
			}
			handler(w, r)
			return
		}
		fence, err := legion.ReadFence(r.Context(), s.Deps.Store.Pool, project)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		epoch, named, err := parseLegionEpoch(r.Header, project)
		if err != nil {
			s.countFenceCheck(fenceCheckRequest, checkOutcomeEpochInput)
			slog.Info(legionFenceRefusedMessage, "route", name, "project", project,
				"field_lines", len(r.Header.Values(contracts.LegionEpochHeader)), "fence", fence.Epoch, "code", apicode.EpochInput.Name())
			s.WriteHandlerError(w, r, err)
			return
		}
		outcome, refusal := judgeLegionEpoch(project, epoch, named, fence.Epoch)
		s.countFenceCheck(fenceCheckRequest, outcome)
		if refusal != nil {
			slog.Info(legionFenceRefusedMessage, "route", name, "project", project, "epoch", epoch, "named", named,
				"fence", fence.Epoch, "code", refusal.Code.Name())
			s.WriteHandlerError(w, r, refusal)
			return
		}
		fenced := r.WithContext(core.WithFencedWrite(store.WithFenceStep(r.Context(),
			legion.TransactionStep(project, epoch, judgedTransaction, s.FenceStepHooks)), project, epoch))
		if s.AfterFenceCheck != nil {
			s.AfterFenceCheck()
		}
		handler(w, fenced)
	}
}

func judgeLegionEpoch(project string, epoch int64, named bool, fence int64) (string, *apicode.Refused) {
	switch {
	case !named && fence == 0:
		return checkOutcomeUnfenced, nil
	case !named:
		return legion.OutcomeStaleEpoch, core.Errorf(apicode.StaleEpoch,
			"this write of the Legion daemon of %s names no %s, and the project's fence stands at epoch %d: a daemon leader raised it, and this write changed nothing",
			project, contracts.LegionEpochHeader, fence)
	case epoch < fence:
		return legion.OutcomeStaleEpoch, core.Errorf(apicode.StaleEpoch,
			"this write's %s %s/%d is below the project's fence, epoch %d: a newer daemon leader of %s raised it, and this write changed nothing",
			contracts.LegionEpochHeader, project, epoch, fence, project)
	case epoch > fence:
		return checkOutcomeEpochNotRaised, core.Errorf(apicode.EpochNotRaised,
			"this write's %s %s/%d is above the project's fence, epoch %d: raise the fence to it (PUT /api/v2/projects/%s/legion/fence) and send the write again; it changed nothing",
			contracts.LegionEpochHeader, project, epoch, fence, project)
	}
	return legion.OutcomePassed, nil
}

func (s *server) refuseFenceInput(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if input := core.V2Body[putLegionFenceInput](r); input.Epoch < 1 {
			s.JudgedRaise(r.PathValue("key"), raiseOutcomeInput, "code", apicode.FenceInput.Name())
			core.WriteError(w, r, apicode.FenceInput, "epoch must be a whole number from 1 to 9223372036854775807")
			return
		}
		handler(w, r)
	}
}

type putLegionFenceInput struct {
	Epoch fenceEpoch `json:"epoch" required:"true"`
}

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
// RawExposer): an integer of 1 or more. refuseFenceInput holds a value to less than the schema
// says, an integer literal that int64 holds (UnmarshalJSON), so 1.0, 1e0 and a value past
// 9223372036854775807 answer 400 FENCE_INPUT too.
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

func (s *server) putLegionFence(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("key")
	epoch := int64(core.V2Body[putLegionFenceInput](r).Epoch)
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	raised, err := legion.RaiseFence(r.Context(), s.Deps.Store.Pool, project, epoch, caller.ID, s.FenceRaiseHooks)
	var notChecked *legion.FenceNotCheckedError
	switch {
	case errors.As(err, &notChecked):
		s.JudgedRaise(project, raiseOutcomeNotChecked, "epoch", epoch, "fence", raised.Fence.Epoch,
			"processes", len(notChecked.Processes), "error", err)
		refusal := core.Errorf(apicode.FenceNotChecked, "%s", notChecked.Error())
		refusal.RetryAfter = fenceNotCheckedRetryAfter
		s.WriteHandlerError(w, r, refusal)
		return
	case errors.Is(err, legion.ErrFenceBusy):
		s.JudgedRaise(project, raiseOutcomeBusy, "epoch", epoch, "fence", raised.Fence.Epoch, "error", err)
		refusal := core.Errorf(apicode.FenceBusy,
			"the raise of the Legion fence of %s to %d waited longer than %s for a lock (a daemon write's transaction holding the fence's gate, or a server process's registration holding its activation lock), and changed nothing; send it again",
			project, epoch, legion.RaiseLockTimeout)
		refusal.RetryAfter = fenceBusyRetryAfter
		s.WriteHandlerError(w, r, refusal)
		return
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	outcome := raiseOutcomeUnchanged
	if raised.Raised {
		outcome = raiseOutcomeRaised
	}
	s.JudgedRaise(project, outcome, "epoch", epoch, "fence", raised.Fence.Epoch, "by", caller.ID)
	core.WriteJSON(w, http.StatusOK, answerLegionFence(raised.Fence))
}

func (s *server) getLegionFence(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	project := r.PathValue("key")
	if err := s.refuseUnseenProject(r.Context(), caller, project); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	fence, err := legion.ReadFence(r.Context(), s.Deps.Store.Pool, project)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answerLegionFence(fence))
}
