package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type podWaitHeld struct {
	pod, holder string
	at, since   time.Time
	waits       []podWaitKey
}

func (told podWaitHeld) marks(holder podWaitHeld) bool {
	if told.pod != holder.pod || told.holder != holder.holder {
		return false
	}
	if holder.since.IsZero() {
		return told.at.Equal(holder.at)
	}
	return !told.at.Before(holder.since)
}

type podWaitKey struct {
	role claim.Role
	slot claim.Agent
}

type podWaiter struct {
	role          claim.Role
	slot          claim.Agent
	lack          runtime.PodLack
	reviewCommits bool
	held          bool
	unasked       bool
}

func (w podWaiter) key() podWaitKey { return podWaitKey{role: w.role, slot: w.slot} }

func (s *supervision) waitingRoles(issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds reviewHolds) []podWaiter {
	var waiters []podWaiter
	named := func(key podWaitKey) bool {
		return slices.ContainsFunc(waiters, func(w podWaiter) bool { return w.key() == key })
	}
	for _, start := range waiting {
		if named(podWaitKey{role: start.Role, slot: start.Slot}) {
			continue
		}
		if lack := startPodLack(s.runtime, issue, pod, start.Slot, start.Role, plans); lack.Any() {
			waiters = append(waiters, podWaiter{role: start.Role, slot: start.Slot, lack: lack})
		}
	}
	for _, a := range awaitingPodClaims(s.runtime, issue, pod, group) {
		if !named(podWaitKey{role: a.claim.Role, slot: a.slot}) {
			waiters = append(waiters, podWaiter{role: a.claim.Role, slot: a.slot, lack: a.lack, unasked: runtime.OtherSlot(a.slot, a.claim.Role)})
		}
	}
	for _, c := range group {
		slot := c.Slot()
		if named(podWaitKey{role: c.Role, slot: slot}) || podOf(podLocator(c)) != pod {
			continue
		}
		if _, held := holds[c.Token]; c.Locator != nil && !held {
			continue
		}
		_, reviewCommits := reviewCommitsLack(s.runtime, issue, pod, c.Role, plans)
		if !reviewCommits {
			_, reviewCommits = sha256ReviewHeadLack(s.runtime, issue, pod, c)
		}
		if reviewCommits {
			waiters = append(waiters, podWaiter{role: c.Role, slot: slot, reviewCommits: true, held: c.Locator != nil})
		}
	}
	return waiters
}

type awaitingPodClaim struct {
	claim supervise.Claim
	slot  claim.Agent
	lack  runtime.PodLack
}

func awaitingPodClaims(rt runtime.Runtime, issue, pod string, group []supervise.Claim) []awaitingPodClaim {
	var claims []awaitingPodClaim
	for _, c := range group {
		if c.Locator != nil || podOf(c.AwaitsPod) != pod {
			continue
		}
		slot := c.Slot()
		if lack := startPodLack(rt, issue, pod, slot, c.Role, podPlanRoles{}); lack.Any() {
			claims = append(claims, awaitingPodClaim{claim: c, slot: slot, lack: lack})
		}
	}
	return claims
}

func (s *supervision) logLimitHeldWait(issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds reviewHolds, limit podUpdateLimit, number int, now time.Time) {
	holder := podWaitHeld{pod: pod, holder: "the project's update round limits", at: now,
		since: waitBegan(s.runtime, issue, pod, group, waiting, plans, holds)}
	told := s.podWaitHeldTold[issue]
	if !told.marks(holder) {
		told = holder
	}
	var pending []podWaiter
	var keys []podWaitKey
	for _, w := range s.waitingRoles(issue, pod, group, waiting, plans, holds) {
		if key := w.key(); !slices.Contains(told.waits, key) {
			pending = append(pending, w)
			keys = append(keys, key)
		}
	}
	if len(pending) == 0 {
		return
	}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	s.log.Info(limitHeldWaitLine, "issue", issue, "round", supervise.PodRound(pod), "pod", pod, "roles", waiterRoles(pending),
		"limit", string(limit), "limitValue", number, "waits", podWaitLead(issue, pod, pending))
=======
	roles := waiterRoles(pending)
	notice := record.Notice{Kind: record.PodWaitHeldNotice, Role: roles[0], Reason: words(pending)}
	wrote, err := s.plan.enqueue(ctx, issue, notice)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: queue an architect notice for a role waiting on its pod",
				"issue", issue, "pod", pod, "roles", roles, "holder", holder.holder, "error", err)
		}
		return
	}
	if !wrote {
		return
	}
	s.log.Info(line, "issue", issue, "pod", pod, "roles", roles, "holder", holder.holder)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	told.waits = append(slices.Clone(told.waits), keys...)
	if !holder.since.IsZero() {
		told.at = holder.at
	}
	if s.podWaitHeldTold == nil {
		s.podWaitHeldTold = map[string]podWaitHeld{}
	}
	s.podWaitHeldTold[issue] = told
}

const limitHeldWaitLine = "supervise: a limit of the project holds back the update round that a start or a claim waits on for this issue's pod; the daemon opens it at a later sweep, when the limit lets it"

func roundPodWaiters(group []supervise.Claim, round string) []supervise.Claim {
	var waiting []supervise.Claim
	for _, c := range group {
		if awaitsRoundPod(c, round) {
			waiting = append(waiting, c)
		}
	}
	return waiting
}

func waiterRoles(waiters []podWaiter) []claim.Role {
	var roles []claim.Role
	for _, w := range waiters {
		if !slices.Contains(roles, w.role) {
			roles = append(roles, w.role)
		}
	}
	return roles
}

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
func podWaitLead(issue, pod string, waiters []podWaiter) string {
	both := func(w podWaiter) bool {
		return slices.ContainsFunc(waiters, func(other podWaiter) bool { return other.role == w.role && other.held != w.held })
	}
	var starting, held []string
	for _, w := range waiters {
		name := string(w.role)
		if both(w) {
			name = fmt.Sprintf("%s of the agent %s", w.role, w.slot)
		}
		into := &starting
		if w.held {
			into = &held
		}
		if !slices.Contains(*into, name) {
			*into = append(*into, name)
		}
	}
	var lead []string
	if len(starting) > 0 {
		lead = append(lead, fmt.Sprintf("%s of %s cannot start.", strings.Join(starting, ", "), issue))
	}
	switch len(held) {
	case 0:
	case 1:
		lead = append(lead, fmt.Sprintf("%s of %s runs in the pod %s, but the daemon holds each new task and message for it there.", held[0], issue, pod))
	default:
		lead = append(lead, fmt.Sprintf("%s of %s run in the pod %s, but the daemon holds each new task and message for them there.", strings.Join(held, ", "), issue, pod))
	}
	lead = append(lead, fmt.Sprintf("The pod %s of %s was made %s.", pod, issue, podMadeList(waiters)))
	return strings.Join(lead, " ")
}

func podMadeList(waiters []podWaiter) string {
	var slotMissing []string
	var roleOnly, reviews []claim.Role
	unnamed := false
	for _, w := range waiters {
		if w.reviewCommits {
			if !slices.Contains(reviews, w.role) {
				reviews = append(reviews, w.role)
			}
			continue
		}
		switch {
		case w.lack.Slot:
			if names := w.lack.Names(w.slot, w.role); !slices.Contains(slotMissing, names) {
				slotMissing = append(slotMissing, names)
			}
		case w.lack.Role && w.unasked:
			unnamed = true
		case w.lack.Role:
			if !slices.Contains(roleOnly, w.role) {
				roleOnly = append(roleOnly, w.role)
			}
		}
		unnamed = unnamed || !w.lack.Any()
	}
	var made []string
	if len(slotMissing) > 0 {
		made = append(made, "without "+strings.Join(slotMissing, "; "))
	}
	if len(roleOnly) > 0 {
		made = append(made, "before the issue's plan named "+runtime.JoinRoles(roleOnly))
	}
	if len(reviews) > 0 {
		made = append(made, "before it could prepare the recorded review commits of "+runtime.JoinRoles(reviews))
	}
	if unnamed {
		made = append(made, "without a slot or a role this start needs")
	}
	return strings.Join(made, ", and ")
=======
func (s *supervision) tellLimitHeldWait(ctx context.Context, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds reviewHolds, limit podUpdateLimit, number int, now time.Time) {
	holder := podWaitHeld{pod: pod, holder: "the project's update round limits", at: now,
		since: waitBegan(s.runtime, issue, pod, group, waiting, plans, holds)}
	s.tellWaitOnce(ctx, issue, pod, holder, s.waitingRoles(issue, pod, group, waiting, plans, holds),
		func(waiters []podWaiter) string {
			return podWaitLimitHeldWords(issue, pod, waiters, limit, number)
		},
		"supervise: queued an architect notice because a project limit holds back the round")
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
}

func turnsSince(group []supervise.Claim, at time.Time) []string {
	var turned []string
	for _, c := range group {
		if c.LastTurnStart.After(at) {
			turned = append(turned, string(c.Role))
		}
	}
	return turned
}
