package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const startupPodUpdateReasons = requestedPodUpdateReasons + " after its roles container failed to start before registration"

type startupPodRuntime interface {
	StartupPodFailed(context.Context, string, string) (bool, error)
	ReplaceStartupPod(context.Context, string, string, ghrepo.Repository, func(context.Context) error) error
}

type failedPodStart struct {
	claim claim.Token
	pod   string
}

func (s *supervision) failedPodStart(ctx context.Context, issue string, group []supervise.Claim, round string) (failedPodStart, error) {
	var candidates []string
	for _, c := range group {
		if c.Project != s.plan.project || c.Issue != issue || c.Locator != nil || c.AwaitsPod != nil ||
			c.RegisteredPods.Unknown || c.State != supervise.StateQueued && !supervise.IsGone(c.State) {
			return failedPodStart{}, nil
		}
		if c.State == supervise.StateQueued && (round == "" || c.InOpenPodRound() && c.UpdateRound == round && c.UpdateReasons == startupPodUpdateReasons) {
			candidates = append(candidates, string(c.Token))
		}
	}
	if len(candidates) == 0 {
		return failedPodStart{}, nil
	}
	st := s.supervisor.store
	start, err := store.ReadOnly(ctx, st.Pool(), "read the pod a failed start waited in", func(ctx context.Context, tx pgx.Tx) (failedPodStart, error) {
		var failed failedPodStart
		err := tx.QueryRow(ctx, `select split_part(event_id, '/', 2), split_part(event_id, '/', 3)
			from processed_events where source = $1 and starts_with(event_id, $2 || '/')
				and split_part(event_id, '/', 2) = any($3::text[]) and split_part(event_id, '/', 3) <> ''
			order by processed_at desc, event_id desc limit 1`, record.PodStartFailedSource, issue, candidates).Scan(&failed.claim, &failed.pod)
		if errors.Is(err, pgx.ErrNoRows) {
			return failedPodStart{}, nil
		}
		return failed, err
	})
	if err != nil || start.pod == "" {
		return failedPodStart{}, err
	}
	for _, c := range group {
		if m, ok := s.supervisor.Machine(c.Token); ok {
			c.RegisteredPods = m.RegisteredPods()
		}
		if strings.HasPrefix(c.PodSessionRegistered, start.pod+"/") || c.RegisteredPods.Unknown || slices.Contains(c.RegisteredPods.Pods, start.pod) {
			return failedPodStart{}, nil
		}
	}
	scopes, err := st.UnresolvedIssueScopes(ctx, s.plan.project, issue)
	if err != nil || len(scopes) != 0 {
		return failedPodStart{}, err
	}
	return start, nil
}

func (s *supervision) startupPodRequest(ctx context.Context, issue string, group []supervise.Claim, expected string) (string, []supervise.Claim, error) {
	rt, ok := s.runtime.(startupPodRuntime)
	if !ok {
		return "", nil, nil
	}
	start, err := s.failedPodStart(ctx, issue, group, "")
	if err != nil {
		return "", nil, err
	}
	pod := expected
	if pod == "" {
		pod = start.pod
	}
	if pod == "" {
		return "", nil, nil
	}
	failed, err := rt.StartupPodFailed(ctx, issue, pod)
	if err != nil || !failed || start.pod != pod {
		return "", nil, err
	}
	for _, c := range group {
		if c.Token == start.claim {
			return start.pod, []supervise.Claim{c}, nil
		}
	}
	return "", nil, nil
}

func (s *supervision) reopenWithdrawnStartup(ctx context.Context, sweep *podUpdateSweep, issue string,
	group []supervise.Claim, pod string, podRead bool, clock roundClock) bool {
	st := s.supervisor.store
	room, err := st.ReadPodUpdateRoom(ctx, s.plan.project, issue, pod, clock.now)
	if err != nil {
		s.log.Warn("supervise: cannot read the reason for the pending pod replacement", "issue", issue, "pod", pod, "error", err)
		return true
	}
	if room.RequestReason != startupPodUpdateReasons {
		return false
	}
	if !podRead {
		return true
	}
	failedPod, asked, err := s.startupPodRequest(ctx, issue, s.noticeGroup(group), pod)
	switch {
	case errors.Is(err, runtime.ErrStartupPodRecovered):
		if err := st.CancelPodUpdateRoomRequest(ctx, s.plan.project, issue, pod, room.RequestReason); err != nil {
			s.log.Warn("supervise: cannot clear the recovered startup pod's pending replacement", "issue", issue, "pod", pod, "error", err)
		}
	case err != nil:
		s.log.Warn("supervise: cannot confirm the pending startup replacement", "issue", issue, "pod", pod, "error", err)
	case failedPod != "":
		s.openPodUpdateUnderLimits(ctx, sweep, issue, asked, pod, room.RequestReason, ghrepo.Repository{}, clock)
	}
	return true
}

func (s *supervision) replaceStartupPod(ctx context.Context, issue, pod string, due func(context.Context) error) error {
	rt, ok := s.runtime.(startupPodRuntime)
	if !ok || s.plan.recordedRepository == nil {
		return errReplacementNotDue
	}
	current, err := s.plan.recordedRepository(ctx, issue)
	if err != nil {
		return err
	}
	repo, err := ghrepo.Parse("the current repository of "+issue, current)
	if err != nil {
		return err
	}
	return rt.ReplaceStartupPod(ctx, issue, pod, repo, due)
}

func (s *supervision) startupPodStillDue(ctx context.Context, issue, round, pod string) error {
	if _, err := s.plan.codexIssues.admitted(ctx, issue); err != nil {
		return err
	}
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return err
	}
	start, err := s.failedPodStart(ctx, issue, claimsOf(claims, issue), round)
	if err != nil {
		return err
	}
	if start.pod != pod {
		return fmt.Errorf("%w: the recorded startup of %s in pod %s changed", errReplacementNotDue, issue, pod)
	}
	return nil
}
