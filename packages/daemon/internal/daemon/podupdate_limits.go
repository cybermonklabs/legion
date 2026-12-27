package daemon

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const podUpdateOpeningGap = 50 * time.Second

type podUpdateLimit string

const (
	limitPodUpdateOpenRounds      podUpdateLimit = "pod_update_max_open_rounds"
	limitPodUpdateRoundsPerMinute podUpdateLimit = "pod_update_rounds_per_minute"
)

type podUpdateAllowance struct {
	left    int
	limited bool
	set     int
}

func (a podUpdateAllowance) exhausted() bool { return a.limited && a.left <= 0 }

func (a *podUpdateAllowance) take() {
	if a.limited {
		a.left--
	}
}

type podUpdateSweep struct {
	slots    podUpdateAllowance
	budget   podUpdateAllowance
	inFlight map[string]podUpdateOpening
	ended    map[string]string
	inRound  []string
}

type podUpdateOpening struct {
	round   string
	reasons string
}

func (sweep *podUpdateSweep) holds() (podUpdateLimit, int, bool) {
	switch {
	case sweep.slots.exhausted():
		return limitPodUpdateOpenRounds, sweep.slots.set, true
	case sweep.budget.exhausted():
		return limitPodUpdateRoundsPerMinute, sweep.budget.set, true
	}
	return "", 0, false
}

func (sweep *podUpdateSweep) charge(issue string) {
	sweep.slots.take()
	sweep.budget.take()
	sweep.inRound = append(sweep.inRound, issue)
}

func (sweep *podUpdateSweep) reposts(issue, round string) (podUpdateOpening, bool) {
	opening := sweep.inFlight[issue]
	if opening.round != round {
		return podUpdateOpening{}, false
	}
	sweep.inRound = append(sweep.inRound, issue)
	return opening, true
}

func (sweep podUpdateSweep) asEnded(issue string, group []supervise.Claim) []supervise.Claim {
	return withoutRound(group, sweep.ended[issue])
}

func (s *supervision) beginPodUpdateSweep(now time.Time, byIssue map[string][]supervise.Claim) podUpdateSweep {
	return s.podUpdateSweepOf(now, byIssue, true)
}

func (s *supervision) readPodUpdateSweep(now time.Time, byIssue map[string][]supervise.Claim) podUpdateSweep {
	return s.podUpdateSweepOf(now, byIssue, false)
}

func (s *supervision) podUpdateSweepOf(now time.Time, byIssue map[string][]supervise.Claim, prune bool) podUpdateSweep {
	opened, inFlight := s.podUpdateOpenings(byIssue, prune)
	sweep := podUpdateSweep{inFlight: inFlight, ended: s.endedRounds(byIssue, prune)}
	if rounds := s.cfg.PodUpdateMaxOpenRounds; rounds != nil {
		held := len(inFlight)
		for issue, group := range byIssue {
			if holdsOpenRound(sweep.asEnded(issue, group)) {
				held++
			}
		}
		sweep.slots = podUpdateAllowance{left: *rounds - held, limited: true, set: *rounds}
	}
	if perMinute := s.cfg.PodUpdateRoundsPerMinute; perMinute != nil {
		sweep.budget = podUpdateAllowance{left: *perMinute, limited: true, set: *perMinute}
		if !opened.IsZero() && now.Sub(opened) <= podUpdateOpeningGap {
			sweep.budget.left = 0
		}
	}
	return sweep
}

func (s *supervision) podUpdateOpenings(byIssue map[string][]supervise.Claim, prune bool) (time.Time, map[string]podUpdateOpening) {
	s.podUpdateMu.Lock()
	defer s.podUpdateMu.Unlock()
	inFlight := make(map[string]podUpdateOpening, len(s.podUpdateOpened))
	for issue, opening := range s.podUpdateOpened {
		group := byIssue[issue]
		if _, inItsPod := podProcess(group, opening.round); inItsPod && !recordsRound(group, opening.round) {
			inFlight[issue] = opening
		} else if prune {
			delete(s.podUpdateOpened, issue)
		}
	}
	return s.podUpdateOpenedAt, inFlight
}

func (s *supervision) recordPodUpdateOpening(sweep *podUpdateSweep, issue, round, reasons string, now time.Time) {
	sweep.charge(issue)
	s.podUpdateMu.Lock()
	defer s.podUpdateMu.Unlock()
	if s.podUpdateOpened == nil {
		s.podUpdateOpened = map[string]podUpdateOpening{}
	}
	s.podUpdateOpened[issue] = podUpdateOpening{round: round, reasons: reasons}
	s.podUpdateOpenedAt = now
}

func (s *supervision) recordPodUpdateSweep(issues []string, byIssue map[string][]supervise.Claim, sweep podUpdateSweep) {
	inRound := map[string]bool{}
	for _, issue := range sweep.inRound {
		inRound[issue] = true
	}
	rounds := api.PodUpdateRounds{
		Swept:           true,
		MaxOpenRounds:   s.cfg.PodUpdateMaxOpenRounds,
		RoundsPerMinute: s.cfg.PodUpdateRoundsPerMinute,
	}
	for _, issue := range issues {
		if inRound[issue] || holdsOpenRound(sweep.asEnded(issue, byIssue[issue])) {
			rounds.InRound = append(rounds.InRound, issue)
		}
	}
	s.podUpdateRoundsMu.Lock()
	defer s.podUpdateRoundsMu.Unlock()
	s.podUpdateRounds = rounds
}

func (s *supervision) podUpdateRoundsView() api.PodUpdateRounds {
	s.podUpdateRoundsMu.Lock()
	defer s.podUpdateRoundsMu.Unlock()
	return s.podUpdateRounds
}

func holdsOpenRound(group []supervise.Claim) bool {
	pod, split := groupPod(group)
	if split {
		return openPodRound(group) != ""
	}
	return pod != "" && recordsRound(group, supervise.PodRound(pod))
}

func recordsRound(group []supervise.Claim, round string) bool {
	return slices.ContainsFunc(group, func(c supervise.Claim) bool { return memberOf(c, round) })
}
