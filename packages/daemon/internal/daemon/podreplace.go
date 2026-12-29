package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type replacementRecord struct {
	Round      string      `json:"round,omitempty"`
	Reasons    string      `json:"reasons,omitempty"`
	By         string      `json:"by,omitempty"`
	Claim      claim.Token `json:"claim,omitempty"`
	Why        string      `json:"why,omitempty"`
	OpenedAt   *time.Time  `json:"openedAt,omitempty"`
	Repository string      `json:"repository,omitempty"`
}

func roundRecordOf(replace podReplacement) (store.PodReplacement, error) {
	encoded, err := json.Marshal(replacementRecord{Round: replace.round, Reasons: replace.reasons, By: replace.by.String(),
		OpenedAt: replace.openedAt, Repository: replace.repository.StringOrEmpty()})
	if err != nil {
		return store.PodReplacement{}, err
	}
	return store.PodReplacement{Operation: uuid.NewString(), Issue: replace.issue, PodUID: replace.pod, Act: runtime.PodAct(replace.pod), Record: encoded}, nil
}

func launchRecordOf(taken runtime.TakenPod) (store.PodReplacement, error) {
	encoded, err := json.Marshal(replacementRecord{Claim: taken.Claim, Why: taken.Why, Repository: taken.Repository})
	if err != nil {
		return store.PodReplacement{}, err
	}
	return store.PodReplacement{Operation: taken.Operation, Issue: taken.Issue, PodUID: taken.PodUID, Act: taken.Act, WithPod: taken.WithPod,
		Record: encoded}, nil
}

func (s *supervision) recordRoundReplacement(ctx context.Context, replace podReplacement) (store.PodReplacement, bool) {
	recorded, err := roundRecordOf(replace)
	if err == nil {
		err = s.supervisor.store.RecordPodReplacement(ctx, s.plan.project, recorded)
	}
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: write the record of this update round's replacement; nothing is replaced, and the round stays open",
				"issue", replace.issue, "round", replace.round, "pod", replace.pod, "replacer", replace.by.String(), "error", err)
		}
		return store.PodReplacement{}, false
	}
	return recorded, true
}

func (s *supervision) recordedDue(recorded store.PodReplacement, asked *bool, due func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		*asked = true
		err := due(ctx)
		if err != nil {
			s.forgetReplacement(ctx, recorded)
		}
		return err
	}
}

func (s *supervision) forgetReplacement(ctx context.Context, recorded store.PodReplacement) {
	if err := s.supervisor.store.ForgetPodReplacement(ctx, s.plan.project, recorded.Issue, recorded.Operation); err != nil && ctx.Err() == nil {
		s.log.Error("supervise: forget the record of a replacement that took nothing; it stands, and a later sweep reads whether its act was made",
			"issue", recorded.Issue, "pod", recorded.PodUID, "operation", recorded.Operation, "error", err)
	}
}

func (s *supervision) finishReplacement(ctx context.Context, recorded store.PodReplacement, yield bool) (store.PodReplacementFinish, error) {
	finish, err := s.supervisor.store.FinishPodReplacement(ctx, s.plan.project, recorded.Issue, recorded.Operation, yield)
	if err != nil && ctx.Err() == nil {
		s.log.Error("supervise: cannot finish the pod replacement record; a later sweep will try again",
			"issue", recorded.Issue, "pod", recorded.PodUID, "operation", recorded.Operation, "error", err)
	}
	return finish, err
}

func (s *supervision) recordLaunchTakes(ctx context.Context, taken runtime.TakenPod) error {
	recorded, err := launchRecordOf(taken)
	if err != nil {
		return fmt.Errorf("encode the record of the replacement of %s's pod %s: %w", taken.Issue, taken.PodUID, err)
	}
	return s.supervisor.store.RecordPodReplacement(ctx, s.plan.project, recorded)
}

func (s *supervision) tellLaunchTook(ctx context.Context, taken runtime.TakenPod) {
	finish, err := s.finishReplacement(ctx, store.PodReplacement{
		Issue: taken.Issue, PodUID: taken.PodUID, Operation: taken.Operation,
	}, false)
	if err != nil {
		return
	}
	s.endTakenRounds(taken.Issue, finish.Took)
}

func (s *supervision) endTakenRounds(issue string, took []store.PodReplacement) {
	var group []supervise.Claim
	read := false
	for _, r := range took {
		var rec replacementRecord
		if json.Unmarshal(r.Record, &rec) != nil || rec.Round == "" {
			continue
		}
		if !read {
			group, read = s.machinesGroup(issue), true
		}
		s.endTakenRound(group, r, rec)
	}
}

func (s *supervision) endRecordedRound(ctx context.Context, group []supervise.Claim, r store.PodReplacement, rec replacementRecord) (store.PodReplacementFinish, bool) {
	repo, _ := ghrepo.Parse("repository of the replaced pod", rec.Repository)
	replace := podReplacement{issue: r.Issue, round: rec.Round, pod: r.PodUID, reasons: rec.Reasons, openedAt: rec.OpenedAt, repository: repo}
	switch rec.By {
	case viaIssue.String():
		replace.by = viaIssue
	case viaLaunch.String():
		replace.by = viaLaunch
	}
	return s.roundReplaced(ctx, replace, roundEnd{}, group, r, false)
}

func (s *supervision) endTakenRound(group []supervise.Claim, r store.PodReplacement, rec replacementRecord) {
	attrs := []any{"issue", r.Issue, "pod", r.PodUID, "operation", r.Operation, "round", rec.Round}
	if s.roundOver(r.Issue, group, rec.Round) {
		s.log.Info("supervise: the finish of a launch's act took this record of a replacement of the issue's pod, whose update round is over already", attrs...)
		return
	}
	s.log.Info("supervise: a launch removed the pod of this update round; the round is over",
		append(attrs, "unansweredMembers", namesOf(unansweredRoundWorkers(group, rec.Round)))...)
	s.endPodUpdates(r.Issue, group, rec.Round)
}

func (s *supervision) finishReplacements(ctx context.Context, claims []supervise.Claim) (map[string]bool, error) {
	standing, err := s.supervisor.store.PodReplacements(ctx, s.plan.project)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	decided := map[actKey]targetDecided{}
	went := map[string]bool{}
	for _, r := range sweepOrder(standing) {
		if ctx.Err() != nil {
			return held, ctx.Err()
		}
		var rec replacementRecord
		if err := json.Unmarshal(r.Record, &rec); err != nil {
			s.log.Error("supervise: the record of a replacement of an issue's pod is one this daemon cannot read; it stands",
				"issue", r.Issue, "pod", r.PodUID, "operation", r.Operation, "error", err)
			continue
		}
		ofRound := rec.Round != ""
		holds := ofRound && !s.roundOver(r.Issue, claimsOf(claims, r.Issue), rec.Round)
		attrs := []any{"issue", r.Issue, "pod", r.PodUID, "operation", r.Operation, "round", rec.Round}
		if went[r.Operation] {
			s.log.Info("supervise: the finish of a record decided at this sweep took this record of a replacement of the issue's pod with it", attrs...)
			continue
		}
		keys := targetKeys(r)
		if was, ok := decidedOf(decided, keys); ok {
			switch {
			case was.walk:
				s.log.Info("supervise: the walk ends the round of a record of the same target decided at this sweep as a launch's replacement; this record of a replacement of the issue's pod is the walk's too", attrs...)
				continue
			case !was.finished:
				s.log.Info("supervise: a record of the same target decided at this sweep stands; this record of a replacement of the issue's pod stands with it", attrs...)
				held[r.Issue] = held[r.Issue] || holds
				continue
			}
		}
		state, err := s.readAct(ctx, r)
		switch {
		case errors.Is(err, runtime.ErrTurnBusy):
			s.log.Info("supervise: an act on the issue's pod holds its launch turn; the record of a replacement of the pod stands for a later sweep", attrs...)
			held[r.Issue] = held[r.Issue] || holds
			decide(decided, keys, targetDecided{})
		case err != nil:
			if ctx.Err() == nil {
				s.log.Error("supervise: read whether a recorded replacement took the issue's pod, or forget the record of one that took nothing; its record stands",
					append(attrs, "error", err)...)
			}
			held[r.Issue] = held[r.Issue] || holds
			decide(decided, keys, targetDecided{})
		case state == runtime.ActDecided:
			if replacer, ok := s.runtime.(runtime.IssuePodReplacer); ok {
				bounded, cancel := context.WithTimeout(ctx, s.plan.orphanSweep)
				var ended roundEnd
				due := s.replacementDue(r.Issue, supervise.PodRound(r.PodUID), r.Operation, s.plan.clock.Now(), &ended)
				err := replacer.ReplaceIssuePod(bounded, r.Issue, r.PodUID, due)
				cancel()
				if err != nil && ctx.Err() == nil && !errors.Is(err, errReplacementNotDue) && !errors.Is(err, runtime.ErrProjectReleased) {
					s.log.Warn("supervise: could not stop the roles of the recorded worker pod", append(attrs, "error", err)...)
				}
			}
			held[r.Issue] = held[r.Issue] || holds
			decide(decided, keys, targetDecided{})
		case state == runtime.ActUncertain:
			s.log.Info("supervise: the runtime cannot say whether a recorded replacement took the issue's pod; its record stands", attrs...)
			held[r.Issue] = held[r.Issue] || holds
			decide(decided, keys, targetDecided{})
		case state == runtime.ActNotMade:
			s.log.Info("supervise: a recorded replacement of the issue's pod took nothing: its target is still in use, the pod running as the issue's own or the Sandbox of the volume running a pod on it; its record is forgotten", attrs...)
		case !ofRound:
			finish, err := s.finishReplacement(ctx, r, false)
			decideFinish(decided, went, keys, targetDecided{finished: err == nil && finish.Found}, finish)
			s.endTakenRounds(r.Issue, finish.Took)
		default:
			s.log.Info("supervise: Kubernetes confirms the recorded replacement; finish its pending round",
				attrs...)
			finish, ended := s.endRecordedRound(ctx, s.noticeGroup(claimsOf(claims, r.Issue)), r, rec)
			if !ended {
				held[r.Issue] = held[r.Issue] || holds
			}
			decideFinish(decided, went, keys, targetDecided{finished: ended}, finish)
		}
	}
	return held, nil
}

func sweepOrder(standing []store.PodReplacement) []store.PodReplacement {
	order := slices.Clone(standing)
	slices.Reverse(order)
	slices.SortStableFunc(order, func(a, b store.PodReplacement) int {
		switch {
		case a.WithPod == b.WithPod:
			return 0
		case a.WithPod:
			return -1
		}
		return 1
	})
	return order
}

type actKey struct {
	issue string
	act   runtime.RecordedAct
}

type targetDecided struct {
	finished bool
	walk     bool
}

func targetKeys(r store.PodReplacement) []actKey {
	targets := r.Targets()
	keys := make([]actKey, len(targets))
	for i, act := range targets {
		keys[i] = actKey{issue: r.Issue, act: act}
	}
	return keys
}

func decidedOf(decided map[actKey]targetDecided, keys []actKey) (targetDecided, bool) {
	for _, key := range keys {
		if was, ok := decided[key]; ok {
			return was, true
		}
	}
	return targetDecided{}, false
}

func decide(decided map[actKey]targetDecided, keys []actKey, was targetDecided) {
	for _, key := range keys {
		if _, ok := decided[key]; !ok {
			decided[key] = was
		}
	}
}

func decideFinish(decided map[actKey]targetDecided, went map[string]bool, keys []actKey, was targetDecided, finish store.PodReplacementFinish) {
	decide(decided, keys, was)
	for _, r := range finish.Took {
		went[r.Operation] = true
	}
}

func (s *supervision) readAct(ctx context.Context, r store.PodReplacement) (runtime.ActState, error) {
	reader, ok := s.runtime.(runtime.ActReader)
	if !ok {
		return runtime.ActUncertain, nil
	}
	state := runtime.ActUncertain
	err := reader.ReadAct(ctx, r.Issue, r.Act, func(ctx context.Context, read runtime.ActState) error {
		state = read
		if read != runtime.ActNotMade {
			return nil
		}
		if err := s.releaseRoundMembers(ctx, r.Issue, r.Operation); err != nil {
			return err
		}
		return s.supervisor.store.ForgetPodReplacement(ctx, s.plan.project, r.Issue, r.Operation)
	})
	return state, err
}

func (s *supervision) workerEvictionDue(ctx context.Context, issue string, token claim.Token, podUID string, _ ghrepo.Repository) error {
	if s.plan.release.held() {
		return runtime.ErrProjectReleased
	}
	round := supervise.PodRound(podUID)
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return fmt.Errorf("%w: read the claims of %s: %w", errReplacementNotDue, issue, err)
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	clock := s.roundClockNow()
	if allowed, why := roundPodEnds(group, round, clock); !allowed {
		return fmt.Errorf("%w: %s", errReplacementNotDue, why)
	}
	records, err := s.supervisor.store.PodReplacements(ctx, s.plan.project)
	if err != nil {
		return fmt.Errorf("%w: read the recorded eviction of %s: %w", errReplacementNotDue, podUID, err)
	}
	match := func(r store.PodReplacement) bool { return r.Issue == issue && r.Act == runtime.PodAct(podUID) }
	idx := slices.IndexFunc(records, match)
	if idx < 0 {
		return fmt.Errorf("%w: worker %s has no recorded replacement", errReplacementNotDue, podUID)
	}
	operation := records[idx].Operation
	var members []supervise.Claim
	for _, c := range group {
		if !inRoundPod(c, round) {
			continue
		}
		if hold := c.PodReplacement; hold.Matches(c.Locator) && hold.Operation != operation {
			if !slices.ContainsFunc(records, func(r store.PodReplacement) bool { return match(r) && r.Operation == hold.Operation }) {
				return fmt.Errorf("%w: worker %s is held by another operation", errReplacementNotDue, podUID)
			}
			operation = hold.Operation
		}
		if processEndRecorded(c) && !c.Gone() {
			if err := s.confirmEndsWithoutReports(ctx, []supervise.Claim{c}); err != nil {
				return err
			}
		}
		if c.Token == token && (c.Gone() || processEndRecorded(c)) {
			continue
		}
		members = append(members, c)
	}
	return s.holdRoundMembers(ctx, round, operation, members)
}
