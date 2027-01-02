package requestkit

import (
	"context"
	"errors"

	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	legionFenceChecksMetric = "envoy_dispatch_legion_fence_checks_total"
	legionFenceRaisesMetric = "envoy_dispatch_legion_fence_raises_total"
)

const (
	FenceCheckRequest     = "request"
	FenceCheckTransaction = "transaction"
)

const (
	checkOutcomeUnfenced       = "unfenced"
	checkOutcomeEpochNotRaised = "epoch_not_raised"
	CheckOutcomeEpochInput     = "epoch_input"
	CheckOutcomeIgnored        = "ignored"
)

const (
	raiseOutcomeRaised     = "raised"
	raiseOutcomeUnchanged  = "unchanged"
	raiseOutcomeBusy       = "busy"
	raiseOutcomeNotChecked = "not_checked"
)

const LegionFenceRefusedMessage = "dispatch: the Legion fence refused a daemon's write"

func RegisterLegionFenceMetrics(registry *metrics.Registry) (checks, raises *metrics.Counter) {
	if registry == nil {
		return nil, nil
	}
	checks = registry.NewCounter(legionFenceChecksMetric,
		"Checks of the Legion fence, by check: request, once for each Legion daemon's write the first check judges and each other write that carries Legion-Epoch and whose caller is known to be no daemon (ignored); transaction, once for each transaction of a daemon's write that wrote and whose step read the fence. By outcome: passed, unfenced (no Legion-Epoch while the fence is 0), stale_epoch, epoch_not_raised, epoch_input, isolation (a transaction that wrote at another level than read committed) and ignored.")
	raises = registry.NewCounter(legionFenceRaisesMetric,
		"Raises of a project's Legion fence, PUT /projects/{key}/legion/fence, by outcome: raised, unchanged (at or below the fence), busy (FENCE_BUSY), not_checked (FENCE_NOT_CHECKED), refused (FENCE_WRITER) and input (FENCE_INPUT).")
	return checks, raises
}

func (s *Server) CountFenceCheck(check, outcome string) {
	s.LegionFenceChecks.Inc([2]string{"check", check}, [2]string{"outcome", outcome})
}

var legionEpochNumber = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

func ParseLegionEpoch(header http.Header, project string) (epoch int64, named bool, err error) {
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
			"%s %q names project %s, and this is a write of the Legion daemon of %s, which names its own project and epoch on every write",
			contracts.LegionEpochHeader, values[0], key, project)
	}
	return epoch, true, nil
}

func (s *Server) LegionDaemonProject(r *http.Request) (project string, daemon bool, err error) {
	actor, broker, err := s.BrokerCredentialActor(r)
	if err != nil || !broker {
		return "", false, err
	}
	project, daemon = core.DaemonWriteProject(actor)
	return project, daemon, nil
}

func JudgeLegionEpoch(project string, epoch int64, named bool, fence int64) (string, *apicode.Refused) {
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

type LegionFenceAnswer = legionwire.LegionFenceAnswer

func answerLegionFence(fence legion.Fence) LegionFenceAnswer {
	return LegionFenceAnswer{Project: fence.Project, Epoch: fence.Epoch, RaisedAt: fence.RaisedAt, RaisedBy: fence.RaisedBy}
}

const (
	fenceBusyRetryAfter       = 1
	fenceNotCheckedRetryAfter = 30
)

func (s *Server) PutLegionFence(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	answer, err := s.RaiseLegionFence(r.Context(), r.PathValue("key"), int64(core.V2Body[core.PutLegionFenceInput](r).Epoch), caller.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

// RaiseLegionFence raises the fence of project to epoch for the session by, and counts how the raise ended.
func (s *Server) RaiseLegionFence(ctx context.Context, project string, epoch int64, by string) (LegionFenceAnswer, error) {
	raised, err := legion.RaiseFence(ctx, s.Deps.Store.Pool, project, epoch, by, s.FenceRaiseHooks)
	var notChecked *legion.FenceNotCheckedError
	switch {
	case errors.As(err, &notChecked):
		s.JudgedRaise(project, raiseOutcomeNotChecked, "epoch", epoch, "fence", raised.Fence.Epoch,
			"processes", len(notChecked.Processes), "error", err)
		refusal := core.Errorf(apicode.FenceNotChecked, "%s", notChecked.Error())
		refusal.RetryAfter = fenceNotCheckedRetryAfter
		return LegionFenceAnswer{}, refusal
	case errors.Is(err, legion.ErrFenceBusy):
		s.JudgedRaise(project, raiseOutcomeBusy, "epoch", epoch, "fence", raised.Fence.Epoch, "error", err)
		refusal := core.Errorf(apicode.FenceBusy,
			"the raise of the Legion fence of %s to %d waited longer than %s for a lock (a daemon write's transaction holding the fence's gate, or a server process's registration holding its activation lock), and changed nothing; send it again",
			project, epoch, legion.RaiseLockTimeout)
		refusal.RetryAfter = fenceBusyRetryAfter
		return LegionFenceAnswer{}, refusal
	case err != nil:
		return LegionFenceAnswer{}, err
	}
	outcome := raiseOutcomeUnchanged
	if raised.Raised {
		outcome = raiseOutcomeRaised
	}
	s.JudgedRaise(project, outcome, "epoch", epoch, "fence", raised.Fence.Epoch, "by", by)
	return answerLegionFence(raised.Fence), nil
}

func (s *Server) GetLegionFence(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) refuseUnseenProject(ctx context.Context, actor model.Actor, key string) error {
	viewer, err := s.ViewerAt(ctx, actor)
	if err != nil {
		return err
	}
	if _, sees := slices.BinarySearch(viewer.Sees, key); !sees {
		return core.ErrProjectNotFound()
	}
	return nil
}
