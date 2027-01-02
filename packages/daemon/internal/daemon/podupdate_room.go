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
	"github.com/sjawhar/legion/daemon/internal/runtime"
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

func (s *supervision) podRoomRequests(ctx context.Context) (map[string][]string, error) {
	if _, ok := s.runtime.(clusterRoomReader); !ok {
		return nil, nil
	}
	return s.supervisor.store.PodUpdateRoomRequests(ctx, s.plan.project)
}

func (s *supervision) requestedRoomPod(ctx context.Context, issue string, requests []string) (string, bool) {
	pods, ok := s.runtime.(runtime.IssuePodReader)
	if !ok || len(requests) == 0 {
		return "", false
	}
	current, read := pods.IssuePod(issue)
	if !read {
		return "", false
	}
	var requested string
	for _, pod := range requests {
		if pod == current {
			requested = pod
		} else {
			s.forgetPodRoom(ctx, issue, pod)
		}
	}
	return requested, true
}

func (s *supervision) podRoom(ctx context.Context, issue, pod string, now time.Time, waits int, roomReadErr error) (store.PodUpdateRoom, error) {
	if _, ok := s.runtime.(clusterRoomReader); !ok {
		return store.PodUpdateRoom{}, nil
	}
	st, project := s.supervisor.store, s.plan.project
	room, err := st.ReadPodUpdateRoom(ctx, project, issue, pod, now)
	if err != nil {
		return store.PodUpdateRoom{}, fmt.Errorf("read the cluster room hold: %w", err)
	}
	held := waits > 0 || roomReadErr != nil
	if held && room.Since.IsZero() {
		if err := st.StartPodUpdateRoom(ctx, project, issue, pod, now); err != nil {
			return store.PodUpdateRoom{}, fmt.Errorf("record the start of the cluster room hold: %w", err)
		}
		room, err = st.ReadPodUpdateRoom(ctx, project, issue, pod, now)
		if err != nil {
			return store.PodUpdateRoom{}, fmt.Errorf("read the recorded cluster room hold: %w", err)
		}
	}
	if held && room.ActiveFor >= podUpdateRoomBound && !room.ExpirySeen {
		first, err := st.RecordPodUpdateRoomExpiry(ctx, project, issue, pod)
		if err != nil {
			return store.PodUpdateRoom{}, fmt.Errorf("record expiry of the cluster room hold: %w", err)
		}
		if first {
			s.log.Info("supervise: the cluster room hold has expired", "issue", issue, "pod", pod, "since", room.Since, "waits", waits, "roomReadError", roomReadErr)
		}
	}
	return room, nil
}

func (s *supervision) endPodUpdateKeepingPod(ctx context.Context, issue, round string, group []supervise.Claim) bool {
	wire := wireRoundOf(group, round)
	if _, ok := s.runtime.(clusterRoomReader); ok {
		unlock := s.supervisor.podUpdateNotices.Lock(issue)
		defer unlock()
		pod := supervise.PodOfRound(round)
		clearRequest := roundReasons(group, round) == startupPodUpdateReasons
		if err := s.supervisor.store.AdvancePodUpdateRoomEpoch(ctx, s.plan.project, issue, pod, roundWithdrawalsOf(group, round), clearRequest); err != nil {
			s.log.Warn("supervise: the update round stays open because its packet epoch could not be retired",
				"issue", issue, "pod", pod, "round", wire, "error", err)
			return false
		}
	}
	s.endPodUpdates(issue, wire)
	return true
}

func (s *supervision) reportPodUpdateRequestWaitingForWorker(ctx context.Context, issue, pod string, now time.Time) error {
	key := issue
	if !claim.KeyOfProject(s.plan.project, issue) {
		key = strings.ToUpper(s.plan.project)
	}
	notice := record.ControllerNotice{Kind: record.PodWaitHeldNotice, Reason: fmt.Sprintf(
		"The requested replacement of pod %s for %s waits because its last worker failed. The daemon will try again once a worker can take the request.", pod, issue)}
	row, err := record.NewOutboxRow(key, notice, now)
	if err != nil {
		return err
	}
	writer := ProjectRecords(s.plan.project)
	return s.supervisor.store.ReportPodUpdateRequestWaitingForWorker(ctx, s.plan.project, issue, pod, func(ctx context.Context, tx pgx.Tx) error {
		return writer.Enqueue(ctx, tx, row)
	})
}

func (s *supervision) recoverRoomWithdrawal(ctx context.Context, issue, round string, group []supervise.Claim) (bool, error) {
	if _, ok := s.runtime.(clusterRoomReader); !ok {
		return false, nil
	}
	withdrawn := false
	checked := map[string]bool{}
	for _, c := range group {
		wire := c.UpdateWireRound()
		if !memberOf(c, round) || checked[wire] {
			continue
		}
		checked[wire] = true
		stale, err := s.supervisor.store.PodUpdateWithdrawn(ctx, s.plan.project, issue, wire)
		if err != nil {
			return withdrawn, err
		}
		if stale {
			if err := s.endWithdrawnPodUpdate(ctx, issue, wire); err != nil {
				return withdrawn, err
			}
			withdrawn = true
		}
	}
	return withdrawn, nil
}

func (s *supervision) endWithdrawnPodUpdate(ctx context.Context, issue, wire string) error {
	pod := supervise.PodOfRound(wire)
	if wire == supervise.PodRound(pod) {
		if err := s.supervisor.store.KeepLegacyPodUpdateRequest(ctx, s.plan.project, issue, pod, requestedPodUpdateReasons); err != nil {
			return err
		}
	}
	s.endPodUpdates(issue, wire)
	return nil
}

func (s *supervision) roundRoomLastWord(ctx context.Context, issue, wire string, group []supervise.Claim) error {
	pod := supervise.PodOfRound(wire)
	round := supervise.PodRound(pod)
	if wireRoundOf(group, round) != wire || s.roundOver(issue, group, wire) {
		return fmt.Errorf("%w: the packet epoch %s ended", errReplacementNotDue, wire)
	}
	if _, ok := s.runtime.(clusterRoomReader); !ok {
		return nil
	}
	unlock := s.supervisor.podUpdateNotices.Lock(issue)
	defer unlock()
	waits, roomReadErr := s.clusterRoomWaits()
	now := s.plan.clock.Now()
	room, err := s.podRoom(ctx, issue, pod, now, waits, roomReadErr)
	if err != nil {
		return fmt.Errorf("%w: %w", errReplacementNotDue, err)
	}
	if wire != supervise.PodRoundAfter(pod, room.Withdrawals) {
		if err := s.endWithdrawnPodUpdate(ctx, issue, wire); err != nil {
			return fmt.Errorf("%w: keep the controller's request from the earlier daemon: %w", errReplacementNotDue, err)
		}
		return errors.Join(errReplacementNotDue, errPodUpdateWithdrawn)
	}
	if room.ActiveFor >= podUpdateRoomBound {
		return nil
	}
	if roomReadErr != nil {
		s.log.Info("supervise: cluster room is unread and the update round keeps its pod",
			"issue", issue, "pod", pod, "since", room.Since,
			"limit_at_if_unpaused", now.Add(podUpdateRoomBound-room.ActiveFor).UTC(), "error", roomReadErr)
		return fmt.Errorf("%w: read cluster room: %w", errReplacementNotDue, roomReadErr)
	}
	if waits == 0 {
		return nil
	}
	text := fmt.Sprintf("Update round %s for %s was withdrawn because the cluster has no room. Your pod stays. Continue your work.", wire, issue)
	writer := ProjectRecords(s.plan.project)
	noticeKey := issue
	if !claim.KeyOfProject(s.plan.project, issue) {
		noticeKey = strings.ToUpper(s.plan.project)
	}
	requestReason := s.roundTerms(group, round)
	if !controllerAskedRound(requestReason) {
		requestReason = ""
	}
	err = s.supervisor.store.WithdrawPodUpdateForRoom(ctx, s.plan.project, issue, pod, room.Withdrawals,
		requestReason, func(ctx context.Context, tx pgx.Tx) error {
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
		"issue", issue, "pod", pod, "round", wire, "since", room.Since,
		"limit_at_if_unpaused", now.Add(podUpdateRoomBound-room.ActiveFor).UTC(), "waits", waits)
	s.endPodUpdates(issue, wire)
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
