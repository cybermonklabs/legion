package daemon

import (
	"fmt"
	"maps"
	"slices"
	"strings"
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

type podUpdateHeld struct {
	issue string
	limit podUpdateLimit
}

type podUpdateAllowance struct {
	left    int
	limited bool
	set     int
	// next is what this limit waits for before the next round, and is empty until the limit is reached.
	next string
}

func (a podUpdateAllowance) exhausted() bool { return a.limited && a.left <= 0 }

func (a *podUpdateAllowance) take() {
	if a.limited {
		a.left--
	}
}

type podUpdateSweep struct {
	slots        podUpdateAllowance
	budget       podUpdateAllowance
	inFlight     map[string]podUpdateOpening
	ended        map[string]map[string]bool
	waiting      []podUpdateHeld
	inRound      []string
	roomWaits    int
	roomErr      error
	roomRequests map[string][]string
}

type podUpdateOpening struct {
	round   string
	reasons string
}

func (sweep *podUpdateSweep) holds(issue string) (podUpdateLimit, podUpdateAllowance, bool) {
	var limit podUpdateLimit
	var reached podUpdateAllowance
	switch {
	case sweep.slots.exhausted():
		limit, reached = limitPodUpdateOpenRounds, sweep.slots
	case sweep.budget.exhausted():
		limit, reached = limitPodUpdateRoundsPerMinute, sweep.budget
	default:
		return "", podUpdateAllowance{}, false
	}
	sweep.waiting = append(sweep.waiting, podUpdateHeld{issue: issue, limit: limit})
	return limit, reached, true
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

func (sweep podUpdateSweep) held() []string {
	named := make([]string, len(sweep.waiting))
	for i, h := range sweep.waiting {
		named[i] = fmt.Sprintf("%s (%s)", h.issue, h.limit)
	}
	return named
}

func (sweep podUpdateSweep) asEnded(issue string, group []supervise.Claim) []supervise.Claim {
	ended := sweep.ended[issue]
	if len(ended) == 0 {
		return group
	}
	group = slices.Clone(group)
	for i := range group {
		if ended[group[i].UpdateWireRound()] {
			group[i].UpdateRound = ""
		}
	}
	return group
}

func (s *supervision) beginPodUpdateSweep(now time.Time, byIssue map[string][]supervise.Claim) podUpdateSweep {
	return s.podUpdateSweepOf(now, byIssue, true)
}

func (s *supervision) readPodUpdateSweep(now time.Time, byIssue map[string][]supervise.Claim) podUpdateSweep {
	return s.podUpdateSweepOf(now, byIssue, false)
}

func (s *supervision) podUpdateSweepOf(now time.Time, byIssue map[string][]supervise.Claim, prune bool) podUpdateSweep {
	opened, inFlight := s.podUpdateOpenings(now, byIssue, prune)
	sweep := podUpdateSweep{inFlight: inFlight, ended: s.endedRounds(byIssue, prune)}
	if rounds := s.cfg.PodUpdateMaxOpenRounds; rounds != nil {
		open := slices.Collect(maps.Keys(inFlight))
		for issue, group := range byIssue {
			if holdsOpenRound(sweep.asEnded(issue, group)) {
				open = append(open, issue)
			}
		}
		slices.Sort(open)
		sweep.slots = podUpdateAllowance{left: *rounds - len(open), limited: true, set: *rounds,
			next: "the round of one of these issues ends: " + strings.Join(open, ", ")}
	}
	if perMinute := s.cfg.PodUpdateRoundsPerMinute; perMinute != nil {
		sweep.budget = podUpdateAllowance{left: *perMinute, limited: true, set: *perMinute}
		if !opened.IsZero() && now.Sub(opened) <= podUpdateOpeningGap {
			sweep.budget.left = 0
			sweep.budget.next = opened.Add(podUpdateOpeningGap).UTC().Format(time.RFC3339)
		}
	}
	return sweep
}

func (s *supervision) podUpdateOpenings(now time.Time, byIssue map[string][]supervise.Claim, prune bool) (time.Time, map[string]podUpdateOpening) {
	s.podUpdateMu.Lock()
	defer s.podUpdateMu.Unlock()
	inFlight := make(map[string]podUpdateOpening, len(s.podUpdateOpened))
	for issue, opening := range s.podUpdateOpened {
		group := byIssue[issue]
		pod, split := groupPod(group)
		if opening.reasons == startupPodUpdateReasons && !split && pod == "" && !recordsWireRound(group, opening.round) &&
			slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.State == supervise.StateQueued }) {
			inFlight[issue] = opening
			continue
		}
		if c, inItsPod := podProcess(group, opening.round); inItsPod && !recordsWireRound(group, opening.round) &&
			s.livePodVolumeBlock(issue, podOf(c.Locator), now) == "" {
			inFlight[issue] = opening
		} else if prune {
			delete(s.podUpdateOpened, issue)
		}
	}
	return s.podUpdateOpenedAt, inFlight
}

func (s *supervision) forgetPodUpdateOpening(issue, round string) {
	s.podUpdateMu.Lock()
	defer s.podUpdateMu.Unlock()
	if opening, exists := s.podUpdateOpened[issue]; exists && opening.round == round {
		delete(s.podUpdateOpened, issue)
	}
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
	for _, held := range sweep.waiting {
		switch held.limit {
		case limitPodUpdateOpenRounds:
			rounds.WaitingOnMaxOpenRounds = append(rounds.WaitingOnMaxOpenRounds, held.issue)
		case limitPodUpdateRoundsPerMinute:
			rounds.WaitingOnRoundsPerMinute = append(rounds.WaitingOnRoundsPerMinute, held.issue)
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
	if pod == "" {
		round := openPodRound(group)
		return round != "" && roundReasons(group, round) == startupPodUpdateReasons
	}
	return recordsRound(group, supervise.PodRound(pod))
}

func recordsRound(group []supervise.Claim, round string) bool {
	return slices.ContainsFunc(group, func(c supervise.Claim) bool { return memberOf(c, round) })
}

func recordsWireRound(group []supervise.Claim, wire string) bool {
	return slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.UpdateWireRound() == wire })
}
