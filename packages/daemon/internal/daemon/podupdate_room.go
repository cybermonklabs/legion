package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const podUpdateRoomBound = 3 * time.Hour

const podUpdateRoomReason = "the cluster has no room for replacement pods"

var errPodUpdateWithdrawn = errors.New("the update round was withdrawn for cluster room")

type clusterRoomReader interface {
	WaitingForClusterRoom() (int, error)
}

func (s *supervision) clusterRoomWaits() (int, error) {
	if reader, ok := s.runtime.(clusterRoomReader); ok {
		return reader.WaitingForClusterRoom()
	}
	return 0, nil
}

func (s *supervision) podRoomRequests(ctx context.Context) (map[string]bool, error) {
	if _, ok := s.runtime.(clusterRoomReader); !ok {
		return nil, nil
	}
	return s.supervisor.store.PodUpdateRoomRequests(ctx, s.plan.project)
}

func (s *supervision) podRoom(ctx context.Context, issue, pod string, now time.Time, waits int) (store.PodUpdateRoom, error) {
	if _, ok := s.runtime.(clusterRoomReader); !ok {
		return store.PodUpdateRoom{}, nil
	}
	st, project := s.supervisor.store, s.plan.project
	room, err := st.ReadPodUpdateRoom(ctx, project, issue, pod, now)
	if err != nil {
		return store.PodUpdateRoom{}, fmt.Errorf("read the cluster room hold: %w", err)
	}
	if waits > 0 && room.Since.IsZero() {
		if err := st.StartPodUpdateRoom(ctx, project, issue, pod, now); err != nil {
			return store.PodUpdateRoom{}, fmt.Errorf("record the start of the cluster room hold: %w", err)
		}
		room, err = st.ReadPodUpdateRoom(ctx, project, issue, pod, now)
		if err != nil {
			return store.PodUpdateRoom{}, fmt.Errorf("read the recorded cluster room hold: %w", err)
		}
	}
	if waits > 0 && room.ActiveFor >= podUpdateRoomBound && !room.ExpirySeen {
		first, err := st.RecordPodUpdateRoomExpiry(ctx, project, issue, pod)
		if err != nil {
			return store.PodUpdateRoom{}, fmt.Errorf("record expiry of the cluster room hold: %w", err)
		}
		if first {
			s.log.Info("supervise: the cluster room hold has expired", "issue", issue, "pod", pod, "since", room.Since, "waits", waits)
		}
	}
	return room, nil
}

func (s *supervision) endWithdrawnRoomRound(issue, round string, group []supervise.Claim) {
	s.endPodUpdates(issue, group, round)
	s.forgetPodUpdateOpening(issue, round)
}

func (s *supervision) recoverRoomWithdrawal(ctx context.Context, issue, round string, group []supervise.Claim) (bool, error) {
	if _, ok := s.runtime.(clusterRoomReader); !ok {
		return false, nil
	}
	withdrawn, err := s.supervisor.store.PodUpdateWithdrawn(ctx, s.plan.project, issue, round)
	if withdrawn && err == nil {
		s.endWithdrawnRoomRound(issue, round, group)
	}
	return withdrawn, err
}

func (s *supervision) roundRoomLastWord(ctx context.Context, issue, round string, group []supervise.Claim) error {
	pod := supervise.PodOfRound(round)
	if _, ok := s.runtime.(clusterRoomReader); !ok {
		return s.roundStopLastWord(ctx, issue, pod)
	}
	unlock := s.supervisor.podUpdateNotices.Lock(issue)
	defer unlock()
	waits, err := s.clusterRoomWaits()
	if err != nil {
		return fmt.Errorf("%w: read cluster room: %w", errReplacementNotDue, err)
	}
	now := s.plan.clock.Now()
	room, err := s.podRoom(ctx, issue, pod, now, waits)
	if err != nil {
		return fmt.Errorf("%w: %w", errReplacementNotDue, err)
	}
	if room.Withdrawals > 0 && round != supervise.PodRoundAfter(pod, room.Withdrawals) {
		s.endWithdrawnRoomRound(issue, round, group)
		return errors.Join(errReplacementNotDue, errPodUpdateWithdrawn)
	}
	if waits == 0 || room.ActiveFor >= podUpdateRoomBound {
		return s.roundStopLastWord(ctx, issue, pod)
	}
	text := fmt.Sprintf("Update round %s for %s was withdrawn because the cluster has no room. Your pod stays. Continue your work.", round, issue)
	writer := ProjectRecords(s.plan.project)
	noticeKey := issue
	if !claim.KeyOfProject(s.plan.project, issue) {
		noticeKey = strings.ToUpper(s.plan.project)
	}
	err = s.supervisor.store.WithdrawPodUpdateForRoom(ctx, s.plan.project, issue, pod, room.Withdrawals,
		controllerAskedRound(s.roundTerms(group, round)), func(ctx context.Context, tx pgx.Tx) error {
			for _, c := range noticeClaims(group, round) {
				if !memberOf(c, round) {
					continue
				}
				row, err := record.NewOutboxRow(noticeKey, record.RoleMessage{Role: string(c.Token), Body: text}, now)
				if err != nil {
					return err
				}
				if err := writer.Enqueue(ctx, tx, row); err != nil {
					return err
				}
			}
			return nil
		})
	if err != nil {
		return fmt.Errorf("%w: record the update round's withdrawal for cluster room: %w", errReplacementNotDue, err)
	}
	s.log.Info("supervise: update round withdrawn because "+podUpdateRoomReason,
		"issue", issue, "pod", pod, "round", round, "since", room.Since,
		"limit_at_if_unpaused", now.Add(podUpdateRoomBound-room.ActiveFor).UTC(), "waits", waits)
	s.endWithdrawnRoomRound(issue, round, group)
	return errors.Join(errReplacementNotDue, errPodUpdateWithdrawn)
}

func (s *supervision) roundStopLastWord(ctx context.Context, issue, pod string) error {
	if err := s.requireRoundStops(ctx, issue, pod); err != nil {
		return fmt.Errorf("%w: %w", errReplacementNotDue, err)
	}
	return nil
}

func (s *supervision) forgetPodRoom(ctx context.Context, issue, pod string) {
	if _, ok := s.runtime.(clusterRoomReader); !ok {
		return
	}
	if err := s.supervisor.store.ForgetPodUpdateRoom(ctx, s.plan.project, issue, pod); err != nil && ctx.Err() == nil {
		s.log.Warn("supervise: could not forget the cluster room hold of a pod that ended", "issue", issue, "pod", pod, "error", err)
	}
}
