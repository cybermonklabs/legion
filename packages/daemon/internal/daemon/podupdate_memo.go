package daemon

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type roundMemo struct {
	round        string
	opened       []claim.Token
	cacheRefused bool
	keptRead     *keptRead
}

type keptRead struct {
	read   workspaceRead
	reader readerIdentity
}

type readerIdentity struct {
	claim            claim.Token
	pod, incarnation string
}

func readerOf(process runtime.Known) readerIdentity {
	reader := readerIdentity{claim: process.Claim, pod: podOf(process.Locator)}
	if process.Locator != nil {
		reader.incarnation = process.Locator.Incarnation
	}
	return reader
}

func (s *supervision) keepEndedRound(issue, round string) []claim.Token {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	if s.podUpdateEnded == nil {
		s.podUpdateEnded = map[string]string{}
	}
	s.podUpdateEnded[issue] = round
	memo, ok := s.podUpdateMemos[issue]
	delete(s.podUpdateMemos, issue)
	if !ok || memo.round != round {
		return nil
	}
	return memo.opened
}

func (s *supervision) changeMemo(issue, round string, change func(*roundMemo)) {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	s.changeMemoLocked(issue, round, change)
}

func (s *supervision) changeMemoLocked(issue, round string, change func(*roundMemo)) {
	if s.podUpdateEnded[issue] == round {
		return
	}
	memo, ok := s.podUpdateMemos[issue]
	if !ok || memo.round != round {
		memo = roundMemo{round: round}
	}
	change(&memo)
	if s.podUpdateMemos == nil {
		s.podUpdateMemos = map[string]roundMemo{}
	}
	s.podUpdateMemos[issue] = memo
}

func (s *supervision) postRoundOpen(issue string, group, candidates []supervise.Claim, open supervise.PodUpdateOpen) []claim.Token {
	if len(candidates) == 0 {
		return nil
	}
	recorded := recordsRound(group, open.Round)
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	if s.podUpdateEnded[issue] == open.Round && !recorded {
		delete(s.podUpdateEnded, issue)
	}
	var posted []claim.Token
	var joined []supervise.Claim
	s.changeMemoLocked(issue, open.Round, func(memo *roundMemo) {
		for _, c := range candidates {
			open.Claim = c.Token
			if !s.supervisor.post(c.Token, open) {
				continue
			}
			posted = append(posted, c.Token)
			if !memberOf(c, open.Round) && !slices.Contains(memo.opened, c.Token) {
				memo.opened = append(memo.opened, c.Token)
				joined = append(joined, c)
			}
		}
	})
	if recorded && len(joined) > 0 {
		s.log.Info("supervise: claims started in the pod of an open update round join it",
			"issue", issue, "round", open.Round, "claims", namesOf(joined))
	}
	return posted
}

func (s *supervision) roundOpenPending(issue string, token claim.Token, round string) bool {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	if s.podUpdateEnded[issue] == round {
		return false
	}
	memo, ok := s.podUpdateMemos[issue]
	return ok && memo.round == round && slices.Contains(memo.opened, token)
}

func (s *supervision) rememberCacheRefusal(issue, round string) {
	s.changeMemo(issue, round, func(memo *roundMemo) { memo.cacheRefused = true })
}

func (s *supervision) cacheRefusedLive(issue, round string) bool {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	memo, ok := s.podUpdateMemos[issue]
	return ok && memo.round == round && memo.cacheRefused
}

func podQuietSince(group []supervise.Claim, round string, at time.Time) bool {
	for _, c := range group {
		if inRoundPod(c, round) && (c.State == supervise.StateWorking || c.LastTurnStart.After(at) || c.LastTurnEnd.After(at)) {
			return false
		}
	}
	return !backgroundClaims(group, round).holds()
}

func (s *supervision) keepRoundRead(ctx context.Context, replace podReplacement, read workspaceRead, reader runtime.Known, started []supervise.Claim) {
	if !podQuietSince(started, replace.round, read.at) {
		return
	}
	claims, err := s.supervisor.IssueClaims(ctx, replace.issue)
	if err != nil {
		return
	}
	if _, live := s.liveGroup(claimsOf(claims, replace.issue)); !podQuietSince(live, replace.round, read.at) {
		return
	}
	s.changeMemo(replace.issue, replace.round, func(memo *roundMemo) {
		memo.keptRead = &keptRead{read: read, reader: readerOf(reader)}
	})
}

func (s *supervision) takeRoundRead(replace podReplacement, process runtime.Known, live []supervise.Claim, allHeads bool) (workspaceRead, bool) {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	memo, ok := s.podUpdateMemos[replace.issue]
	if !ok || memo.round != replace.round || memo.keptRead == nil {
		return workspaceRead{}, false
	}
	kept := *memo.keptRead
	memo.keptRead = nil
	s.podUpdateMemos[replace.issue] = memo
	if kept.reader != readerOf(process) || kept.read.pod != replace.pod || kept.read.by != replace.by || kept.read.allHeads != allHeads ||
		!podQuietSince(live, replace.round, kept.read.at) {
		return workspaceRead{}, false
	}
	return kept.read, true
}

func (s *supervision) forgetRoundMemos(byIssue map[string][]supervise.Claim) {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	for issue, memo := range s.podUpdateMemos {
		if recordsRound(byIssue[issue], memo.round) {
			continue
		}
		memo.keptRead = nil
		if slices.ContainsFunc(memo.opened, func(token claim.Token) bool {
			_, supervised := s.supervisor.Machine(token)
			return supervised
		}) {
			s.podUpdateMemos[issue] = memo
			continue
		}
		delete(s.podUpdateMemos, issue)
	}
}
