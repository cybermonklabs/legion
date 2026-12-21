package daemon

import (
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// turnAdmissions guards only admission to new daemon work. In-flight turns and reported
// jobs still hold adoption through the ordinary predicates. No call out to a machine,
// the runtime or Envoy runs under this lock.
type turnAdmissions struct {
	mu     sync.Mutex
	issues map[string]*issueTurnAdmissions
}

type issueTurnAdmissions struct {
	waiting map[claim.Token]waitingAdoption
	starts  map[*admittedTurn]struct{}
}

type waitingAdoption struct {
	branch string
	since  time.Time
}

type admittedTurn struct {
	branch  string
	claim   claim.Token
	adopts  bool
	blocked map[claim.Token]struct{}
}

func (g *turnAdmissions) issue(issue string) *issueTurnAdmissions {
	if g.issues == nil {
		g.issues = make(map[string]*issueTurnAdmissions)
	}
	turns := g.issues[issue]
	if turns == nil {
		turns = &issueTurnAdmissions{}
		g.issues[issue] = turns
	}
	return turns
}

func (s *supervisor) adoptionWaitChanged(copy supervise.AdoptionCopy, since time.Time) {
	g := &s.turns
	g.mu.Lock()
	turns := g.issues[copy.Issue]
	if since.IsZero() && turns == nil {
		g.mu.Unlock()
		return
	}
	if turns == nil {
		turns = g.issue(copy.Issue)
	}
	old, held := turns.waiting[copy.Claim]
	if since.IsZero() {
		delete(turns.waiting, copy.Claim)
		if len(turns.waiting) == 0 && len(turns.starts) == 0 {
			delete(g.issues, copy.Issue)
		}
	} else {
		if turns.waiting == nil {
			turns.waiting = make(map[claim.Token]waitingAdoption)
		}
		turns.waiting[copy.Claim] = waitingAdoption{copy.Branch, since}
	}
	g.mu.Unlock()
	if held && (since != old.since || old.branch != copy.Branch) && s.deps.Clock.Now().Sub(old.since) >= s.deps.AdoptionBackgroundLimit {
		s.wakeIssue(copy.Claim)
	}
}

func sameTurnCopy(a, b string) bool { return a == "" || b == "" || a == b }

// admitTurn closes the interval between deciding the next send may start and exposing it to
// competing adoptions. An already admitted operation is not recalled when a wait becomes old.
func (s *supervisor) admitTurn(copy supervise.AdoptionCopy, adopts bool) (func(), claim.Token) {
	return s.admitTurnWithPriority(copy, adopts, true)
}

func (s *supervisor) admitTurnWithPriority(copy supervise.AdoptionCopy, adopts, honorPriority bool) (func(), claim.Token) {
	issue := copy.Issue
	limit := s.deps.AdoptionBackgroundLimit
	if limit <= 0 || issue == "" {
		return nil, ""
	}
	g := &s.turns
	g.mu.Lock()
	turns := g.issue(issue)
	if honorPriority {
		now := s.deps.Clock.Now()
		var winner claim.Token
		var oldest time.Time
		for token, wait := range turns.waiting {
			if sameTurnCopy(wait.branch, copy.Branch) && now.Sub(wait.since) >= limit &&
				(winner == "" || wait.since.Before(oldest) || wait.since.Equal(oldest) && token < winner) {
				winner, oldest = token, wait.since
			}
		}
		if winner != "" && (!adopts || winner != copy.Claim) {
			g.mu.Unlock()
			return nil, winner
		}
	}
	for running := range turns.starts {
		if (!adopts && !running.adopts) || !sameTurnCopy(running.branch, copy.Branch) {
			continue
		}
		// A non-adopting send can finish at its acknowledgement, before the turn
		// is reported. The adopter should retry at that turn's end or the sweep.
		if running.adopts {
			if running.blocked == nil {
				running.blocked = make(map[claim.Token]struct{})
			}
			running.blocked[copy.Claim] = struct{}{}
		}
		g.mu.Unlock()
		return nil, running.claim
	}
	start := &admittedTurn{branch: copy.Branch, claim: copy.Claim, adopts: adopts}
	if turns.starts == nil {
		turns.starts = make(map[*admittedTurn]struct{})
	}
	turns.starts[start] = struct{}{}
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		delete(turns.starts, start)
		if len(turns.waiting) == 0 && len(turns.starts) == 0 {
			delete(g.issues, issue)
		}
		g.mu.Unlock()
		for token := range start.blocked {
			if m, ok := s.supervisedMember(token); ok {
				m.inbox.put(supervise.IssueTurnEnded{Claim: token})
			}
		}
	}, ""
}
