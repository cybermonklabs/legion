package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const detachedWriteBound = 30 * time.Second

func (s *supervision) displacementHolds(ctx context.Context, d runtime.Displacement) (answer error) {
	defer func() {
		if answer != nil {
			s.forgetOwnTry(ctx, d)
		}
	}()
	if cut := displacementCut(ctx); cut != nil {
		return cut
	}
	why := s.unsettledAct(ctx, d)
	if why == "" {
		why = s.siblingWorks(ctx, d)
	}
	var held []heldSibling
	if why == "" {
		held, why = s.holdSiblings(ctx, d)
		if why == "" && len(held) > 0 {
			why = s.siblingWorks(ctx, d)
		}
		if why == "" {
			why = s.heldSiblingsStream(ctx, held)
		}
	}
	if why == "" && d.Stands != nil {
		if err := d.Stands(ctx); err != nil {
			why = "the Sandbox is not the object the launch decided to displace: " + err.Error()
		}
	}
	if cut := displacementCut(ctx); cut != nil {
		s.releaseSiblings(ctx, held)
		return cut
	}
	if why == "" && s.plan.release.held() {
		s.releaseSiblings(ctx, held)
		s.noteDisplacement(d, false)
		return fmt.Errorf("a project release holds every launch of the project: %w", runtime.ErrProjectReleased)
	}
	if why == "" {
		s.noteDisplacement(d, false)
		return nil
	}
	s.releaseSiblings(ctx, held)
	s.noteDisplacement(d, true)
	s.log.Info("supervise: this launch waits to displace its issue's Sandbox; its machine tries the same start again, charging nothing",
		"issue", d.Issue, "claim", d.Claim, "generation", d.Generation, "pod", d.PodUID, "reason", why)
	return fmt.Errorf("%w: %s: %w", runtime.ErrDisplacementWaits, why, supervise.ErrLaunchWaits)
}

func displacementCut(ctx context.Context) error {
	cause := context.Cause(ctx)
	if cause == nil {
		return nil
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		return fmt.Errorf("%w: the try's bound ran out while the daemon answered (%w): %w", runtime.ErrDisplacementWaits, cause, supervise.ErrLaunchWaits)
	}
	return cause
}

func (s *supervision) unsettledAct(ctx context.Context, d runtime.Displacement) string {
	standing, err := s.supervisor.store.PodReplacements(ctx, s.plan.project)
	if err != nil {
		return "the records of the acts on its Sandbox could not be read: " + err.Error()
	}
	var launched uint64
	if d.Start.IsZero() {
		if launched, err = s.supervisor.store.LastLaunchedGeneration(ctx, d.Claim); err != nil {
			return "the claim's last launch, which bounds the acts of this relaunch, could not be read: " + err.Error()
		}
	}
	left, err := s.releaseLeftOver(ctx)
	if err != nil {
		return "the acts the newest project release left a Sandbox over could not be read: " + err.Error()
	}
	round := s.ownRound(d)
	for _, recorded := range standing {
		if recorded.Issue != d.Issue || ownAct(d, recorded, launched, round, left) {
			continue
		}
		state, err := d.Read(ctx, recorded.Act)
		switch {
		case err != nil:
			return fmt.Sprintf("whether the recorded act %s on its Sandbox was made could not be read: %v", recorded.Operation, err)
		case state == runtime.ActUncertain:
			return fmt.Sprintf("the runtime cannot say whether the recorded act %s on its Sandbox was made", recorded.Operation)
		}
	}
	return ""
}

func (s *supervision) ownRound(d runtime.Displacement) string {
	if !d.Round || d.PodUID == "" {
		return ""
	}
	m, ok := s.supervisor.Machine(d.Claim)
	if !ok {
		return ""
	}
	round := supervise.PodRound(d.PodUID)
	if !memberOf(m.View().Claim, round) {
		return ""
	}
	return round
}

func (s *supervision) releaseLeftOver(ctx context.Context) (releaseLeft, error) {
	release, found, err := s.supervisor.store.ReadProjectRelease(ctx, s.plan.project)
	if err != nil || !found {
		return releaseLeft{}, err
	}
	return releaseLeftOver(release)
}

func ownAct(d runtime.Displacement, recorded store.PodReplacement, launched uint64, round string, left releaseLeft) bool {
	if d.Taken != nil && recorded.Operation == d.Taken.Operation {
		return true
	}
	if left.all {
		return false
	}
	if slices.Contains(left.ops, recorded.Operation) {
		return false
	}
	var rec replacementRecord
	if json.Unmarshal(recorded.Record, &rec) != nil || nullStart(recorded.Record) {
		return false
	}
	if rec.Claim == "" {
		return round != "" && rec.Round == round
	}
	if rec.Claim != d.Claim {
		return false
	}
	if !d.Start.IsZero() {
		return rec.Start != nil && *rec.Start == d.Start
	}
	return rec.Start == nil && rec.Generation > launched
}

func nullStart(record []byte) bool {
	var keys map[string]json.RawMessage
	if json.Unmarshal(record, &keys) != nil {
		return false
	}
	start, ok := keys["start"]
	return ok && bytes.Equal(bytes.TrimSpace(start), []byte("null"))
}

func (s *supervision) siblingWorks(ctx context.Context, d runtime.Displacement) string {
	if !d.Live || d.Round || d.PodUID == "" {
		return ""
	}
	round := supervise.PodRound(d.PodUID)
	var working, asked []string
	var hold backgroundHold
	now := s.supervisor.deps.Clock.Now()
	for _, m := range s.supervisor.supervised() {
		v := m.View()
		if v.Issue != d.Issue || v.Token == d.Claim || v.Gone() || !inRoundPod(v.Claim, round) {
			continue
		}
		if v.State == supervise.StateWorking {
			working = append(working, roundClaimName(v.Role, v.Token))
			continue
		}
		if v.TurnAsked(now) {
			asked = append(asked, roundClaimName(v.Role, v.Token))
			continue
		}
		if s.waitsToDisplace(v.Claim, d.PodUID) {
			continue
		}
		c := v.Claim
		report, _, err := s.supervisor.store.ClaimActivity(ctx, c.Token, c.Generation)
		if err != nil {
			s.log.Warn("supervise: read the activity report of another role of the pod a launch displaces; it holds the pod as a role with no report",
				"claim", c.Token, "generation", c.Generation, "error", err)
			report = supervise.ActivityReport{}
		}
		c.ActivityAt, c.ActivityBackground, c.ActivityKinds = report.At, report.Background, report.Kinds
		if reportWaivedByProcessEnd(c) {
			continue
		}
		hold.weigh(c)
	}
	var named []string
	if len(working) > 0 {
		named = append(named, strings.Join(working, ", ")+" is in a turn in the pod")
	}
	if len(asked) > 0 {
		named = append(named, strings.Join(asked, ", ")+" was let start a turn of its own in the pod")
	}
	if hold.holds() {
		named = append(named, hold.refusal())
	}
	return strings.Join(named, "; ")
}

type heldSibling struct {
	token claim.Token
	hold  supervise.PodReplacementHold
}

func (s *supervision) holdSiblings(ctx context.Context, d runtime.Displacement) ([]heldSibling, string) {
	if !d.Live || d.Round || d.PodUID == "" {
		return nil, ""
	}
	round := supervise.PodRound(d.PodUID)
	operation := "launch:" + string(d.Claim)
	var held []heldSibling
	for _, m := range s.supervisor.supervised() {
		v := m.View()
		if v.Issue != d.Issue || v.Token == d.Claim || v.Gone() || !inRoundPod(v.Claim, round) || s.waitsToDisplace(v.Claim, d.PodUID) {
			continue
		}
		loc := v.Claim.Locator
		hold := supervise.PodReplacementHold{Operation: operation, Incarnation: loc.Incarnation, PodUID: loc.Sandbox.PodUID}
		if err := m.HoldForPodReplacement(ctx, round, time.Time{}, loc.Incarnation, operation); err != nil {
			s.releaseSiblings(ctx, append(held, heldSibling{token: v.Token, hold: hold}))
			return nil, fmt.Sprintf("the %s cannot be held from new tasks while the launch displaces the pod: %v", roundClaimName(v.Role, v.Token), err)
		}
		held = append(held, heldSibling{token: v.Token, hold: hold})
	}
	return held, ""
}

func (s *supervision) releaseSiblings(ctx context.Context, held []heldSibling) {
	if len(held) == 0 {
		return
	}
	releasing, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachedWriteBound)
	defer cancel()
	for _, h := range held {
		if err := s.releasePodReplacementHold(releasing, h.token, h.hold); err != nil {
			s.log.Error("supervise: release the hold a waiting launch took on another role of its pod; the sweep releases it once the launch took nothing",
				"claim", h.token, "operation", h.hold.Operation, "error", err)
		}
	}
}

func (s *supervision) heldSiblingsStream(ctx context.Context, held []heldSibling) string {
	now := s.supervisor.deps.Clock.Now()
	var streaming, silent []string
	for _, h := range held {
		conn, connected := s.supervisor.deps.Conns.Conn(h.token)
		if !connected {
			s.heard(h.token)
			continue
		}
		asking, cancel := context.WithTimeout(ctx, s.supervisor.deps.Timeouts.RPC)
		state, err := conn.GetState(asking)
		cancel()
		if err == nil {
			s.heard(h.token)
			if state.IsStreaming {
				streaming = append(streaming, string(h.token))
			}
			continue
		}
		if quiet := s.silentFor(h.token, now); quiet >= supervise.TurnAskBound {
			s.log.Warn("supervise: another role's agent in the pod a launch displaces has not said whether it is in a turn for the bound; the launch no longer waits on it",
				"claim", h.token, "silent", quiet, "bound", supervise.TurnAskBound, "error", err)
			continue
		}
		s.log.Info("supervise: another role's agent in the pod a launch displaces did not say whether it is in a turn; the launch waits",
			"claim", h.token, "error", err)
		silent = append(silent, string(h.token))
	}
	var named []string
	if len(streaming) > 0 {
		named = append(named, strings.Join(streaming, ", ")+" says its agent is in a turn the daemon has not seen begin")
	}
	if len(silent) > 0 {
		named = append(named, strings.Join(silent, ", ")+" cannot say whether its agent is in a turn")
	}
	return strings.Join(named, "; ")
}

type siblingSilence struct {
	first, last time.Time
}

func (s *supervision) silentFor(token claim.Token, now time.Time) time.Duration {
	gap := max(supervise.TurnAskBound, 2*s.supervisor.deps.Timeouts.Probe)
	s.silencesMu.Lock()
	defer s.silencesMu.Unlock()
	if s.silences == nil {
		s.silences = map[claim.Token]siblingSilence{}
	}
	seen, ok := s.silences[token]
	if !ok || now.Sub(seen.last) > gap {
		seen.first = now
	}
	seen.last = now
	s.silences[token] = seen
	return now.Sub(seen.first)
}

func (s *supervision) heard(token claim.Token) {
	s.silencesMu.Lock()
	defer s.silencesMu.Unlock()
	delete(s.silences, token)
}

func (s *supervision) forgetOwnTry(ctx context.Context, d runtime.Displacement) {
	if d.Taken == nil {
		return
	}
	forgetting, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachedWriteBound)
	defer cancel()
	if err := s.supervisor.store.ForgetPodReplacement(forgetting, s.plan.project, d.Issue, d.Taken.Operation); err != nil {
		s.log.Error("supervise: forget the record of what a waiting launch would take; it stands as that claim's own, and a later launch of the claim takes it with its own",
			"issue", d.Issue, "claim", d.Claim, "operation", d.Taken.Operation, "error", err)
	}
}

type waitingDisplacement struct {
	generation uint64
	pod        string
}

func (s *supervision) noteDisplacement(d runtime.Displacement, waits bool) {
	s.displacingMu.Lock()
	defer s.displacingMu.Unlock()
	if !waits {
		delete(s.displacing, d.Claim)
		return
	}
	if s.displacing == nil {
		s.displacing = map[claim.Token]waitingDisplacement{}
	}
	s.displacing[d.Claim] = waitingDisplacement{generation: d.Generation, pod: d.PodUID}
}

func (s *supervision) waitsToDisplace(c supervise.Claim, pod string) bool {
	s.displacingMu.Lock()
	defer s.displacingMu.Unlock()
	w, ok := s.displacing[c.Token]
	return ok && pod != "" && w.generation == c.Generation && w.pod == pod
}
