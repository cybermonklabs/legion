package cistore

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const directReadsAtOnce = 4

type directReads struct {
	slots chan struct{}

	mu      sync.Mutex
	round   *directRound
	unasked map[directQuestion]*directAsk
}

type directRound struct {
	running sync.WaitGroup
	awaited bool

	reads, found, failed, fromCopy, questions int
}

type directQuestion struct {
	commit     string
	leaderOnly bool
	made       int64
}

type directAsk struct {
	question         directQuestion
	owner, repo, sha string
	made             time.Time
	round            *directRound

	waiting  int
	abandon  context.CancelFunc
	answered chan struct{}
	answer   directAnswer
}

type directAnswer struct {
	heads       []contracts.CIHead
	unread, err error
	fromCopy    bool
	panicked    any
}

func (s *Store) headsOfCommit(ctx context.Context, owner, repo, sha string) (heads []contracts.CIHead, unread, err error) {
	if s.watcher.Following() {
		return s.heldHeads(owner, repo, sha), nil, nil
	}
	round := s.joinDirectRound()
	defer round.running.Done()
	answer := s.askWithOthers(ctx, &directAsk{
		question: directQuestion{commit: commitKey(owner, repo, sha)},
		owner:    owner, repo: repo, sha: sha,
		round: round,
	})
	s.direct.mu.Lock()
	defer s.direct.mu.Unlock()
	round.reads++
	if len(answer.heads) > 0 {
		round.found++
	}
	if answer.unread != nil || answer.err != nil {
		round.failed++
	}
	if answer.fromCopy {
		round.fromCopy++
	}
	return answer.heads, answer.unread, answer.err
}

func (s *Store) headsOnLeader(ctx context.Context, made time.Time, owner, repo, sha string) (heads []contracts.CIHead, unread, err error) {
	answer := s.askWithOthers(ctx, &directAsk{
		question: directQuestion{commit: commitKey(owner, repo, sha), leaderOnly: true, made: made.UnixNano()},
		owner:    owner, repo: repo, sha: sha,
		made: made,
	})
	return answer.heads, answer.unread, answer.err
}

func (s *Store) askWithOthers(ctx context.Context, own *directAsk) directAnswer {
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return directAnswer{err: fmt.Errorf("%w: %w", errKVUnanswered, err)}
	}
	ask := s.joinDirectAsk(own)
	var answer directAnswer
	select {
	case <-ask.answered:
		answer = ask.answer
	case <-ctx.Done():
		answer = s.leaveDirectAsk(ask, ctx.Err())
	}
	if answer.panicked != nil {
		panic(answer.panicked)
	}
	return answer
}

func (s *Store) joinDirectAsk(own *directAsk) *directAsk {
	s.direct.mu.Lock()
	defer s.direct.mu.Unlock()
	ask := s.direct.unasked[own.question]
	if ask == nil {
		ask = own
		ctx, abandon := context.WithCancel(context.Background())
		ask.abandon, ask.answered = abandon, make(chan struct{})
		s.direct.unasked[ask.question] = ask
		if ask.round != nil {
			ask.round.running.Add(1)
		}
		go s.runDirectAsk(ctx, ask)
	}
	ask.waiting++
	return ask
}

func (s *Store) leaveDirectAsk(ask *directAsk, cause error) directAnswer {
	s.direct.mu.Lock()
	defer s.direct.mu.Unlock()
	select {
	case <-ask.answered:
		return ask.answer
	default:
	}
	err := fmt.Errorf("%w: %w", errKVUnanswered, cause)
	unasked := s.direct.unasked[ask.question] == ask
	if unasked {
		err = fmt.Errorf("cistore: %d other questions to the store were ahead of the one for the records of this commit: %w", directReadsAtOnce, cause)
	}
	ask.waiting--
	if ask.waiting == 0 {
		ask.abandon()
		if unasked {
			delete(s.direct.unasked, ask.question)
		}
	}
	return directAnswer{err: err}
}

func (s *Store) runDirectAsk(ctx context.Context, ask *directAsk) {
	if ask.round != nil {
		defer ask.round.running.Done()
	}
	defer ask.abandon()
	var follows <-chan struct{}
	if !ask.question.leaderOnly {
		follows = s.copyFollows(ctx)
	}
	for ctx.Err() == nil {
		turn := false
		select {
		case s.direct.slots <- struct{}{}:
			turn = true
		case <-follows:
		case <-ctx.Done():
		}
		closed, fromCopy := s.closeDirectAsk(ask, turn)
		if closed {
			s.publishDirectAnswer(ask, s.answerDirectAsk(ctx, ask, turn, fromCopy))
			return
		}
		if turn {
			<-s.direct.slots
		}
	}
}

func (s *Store) copyFollows(ctx context.Context) <-chan struct{} {
	follows := make(chan struct{})
	go func() {
		for ctx.Err() == nil {
			rewatched := s.nextRewatch()
			if err := s.watcher.WaitFollowing(ctx); err != nil {
				select {
				case <-rewatched:
				case <-ctx.Done():
				}
				continue
			}
			select {
			case follows <- struct{}{}:
			case <-ctx.Done():
			}
		}
	}()
	return follows
}

func (s *Store) closeDirectAsk(ask *directAsk, turn bool) (closed, fromCopy bool) {
	s.direct.mu.Lock()
	defer s.direct.mu.Unlock()
	if s.direct.unasked[ask.question] != ask {
		return false, false
	}
	fromCopy = !ask.question.leaderOnly && s.watcher.Following()
	if !fromCopy && !turn {
		return false, false
	}
	delete(s.direct.unasked, ask.question)
	if !fromCopy && ask.round != nil {
		ask.round.questions++
	}
	return true, fromCopy
}

func (s *Store) answerDirectAsk(ctx context.Context, ask *directAsk, turn, fromCopy bool) (answer directAnswer) {
	defer func() {
		if p := recover(); p != nil {
			answer = directAnswer{panicked: p}
		}
		if turn {
			<-s.direct.slots
		}
	}()
	if fromCopy {
		return directAnswer{heads: s.heldHeads(ask.owner, ask.repo, ask.sha), fromCopy: true}
	}
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	reads := s.newBucketReads()
	reads.made = ask.made
	answer.heads, answer.unread, answer.err = s.recordsOnLeader(ctx, reads, ask.owner, ask.repo, ask.sha)
	slices.SortFunc(answer.heads, headOrder)
	return answer
}

func (s *Store) publishDirectAnswer(ask *directAsk, answer directAnswer) {
	s.direct.mu.Lock()
	defer s.direct.mu.Unlock()
	if answer.panicked != nil && ask.waiting == 0 {
		s.logger.Error("cistore: a question to the store that no event waited for panicked", slog.String("panic", fmt.Sprint(answer.panicked)))
	}
	ask.answer = answer
	close(ask.answered)
}

func (s *Store) joinDirectRound() *directRound {
	s.direct.mu.Lock()
	defer s.direct.mu.Unlock()
	if s.direct.round == nil {
		s.direct.round = &directRound{}
	}
	round := s.direct.round
	round.running.Add(1)
	if !round.awaited {
		round.awaited = true
		go s.logDirectRound(round)
	}
	return round
}

func (s *Store) logDirectRound(round *directRound) {
	err := s.watcher.WaitFollowing(context.Background())
	s.direct.mu.Lock()
	if err != nil {
		round.awaited = false
		s.direct.mu.Unlock()
		return
	}
	s.direct.round = nil
	s.direct.mu.Unlock()
	round.running.Wait()
	s.logger.Info("ci store asked in place of a copy that did not follow it",
		slog.Int("reads", round.reads), slog.Int("found", round.found), slog.Int("failed", round.failed),
		slog.Int("from_copy", round.fromCopy), slog.Int("questions", round.questions))
}
