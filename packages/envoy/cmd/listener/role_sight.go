package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type roleLook struct {
	done chan struct{}
	key  roleKey
}

type roleLooks struct {
	next *roleLook
	turn sync.Mutex

	over  rolePassLifetime
	first chan struct{}
}

func (s *roleSides) looksOf(key string) *roleLooks {
	looks := s.looks[key]
	if looks == nil {
		if s.looks == nil {
			s.looks = map[string]*roleLooks{}
		}
		looks = &roleLooks{}
		s.looks[key] = looks
	}
	return looks
}

func (s *roleSides) fresh(ctx context.Context, key string) roleKey {
	s.mu.Lock()
	looks := s.looksOf(key)
	look := looks.next
	if look == nil {
		look = &roleLook{done: make(chan struct{})}
		looks.next = look
		go s.lookInTurn(context.WithoutCancel(ctx), key, looks)
	}
	s.mu.Unlock()
	select {
	case <-look.done:
		return look.key
	case <-ctx.Done():
		return roleKey{why: roleKeyUnread}
	}
}

func (s *roleSides) lookInTurn(ctx context.Context, key string, looks *roleLooks) {
	looks.turn.Lock()
	defer looks.turn.Unlock()
	s.mu.Lock()
	look := looks.next
	looks.next = nil
	s.mu.Unlock()
	look.key, _ = s.lookAt(ctx, key)
	close(look.done)
}

func (s *roleSides) freshKeys(ctx context.Context) roleKeysNow {
	var now roleKeysNow
	var looks sync.WaitGroup
	looks.Go(func() { now.small = s.fresh(ctx, bus.RoleGroupSmall) })
	looks.Go(func() { now.rest = s.fresh(ctx, bus.RoleGroupRest) })
	looks.Wait()
	if noted := s.now(); noted.goesOn() && s.neverMoved(ctx) == nil {
		return noted
	}
	now.at = s.clk.Now()
	return now.asOfOneService()
}

func (s *roleSides) firstLook(ctx context.Context, key string, link rolePassLifetime) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	looks := s.looksOf(key)
	if looks.first == nil || looks.over != link {
		first := make(chan struct{})
		looks.first, looks.over = first, link
		go func() {
			defer close(first)
			_ = s.look(context.WithoutCancel(ctx), key)
		}()
	}
	return looks.first
}

func (s *roleSides) keysOver(ctx context.Context, link rolePassLifetime) roleKeysNow {
	if !s.now().goesOn() {
		return s.freshKeys(ctx)
	}
	for _, looked := range []<-chan struct{}{s.firstLook(ctx, bus.RoleGroupSmall, link), s.firstLook(ctx, bus.RoleGroupRest, link)} {
		select {
		case <-looked:
		case <-ctx.Done():
		}
	}
	if noted := s.now(); ctx.Err() == nil && noted.goesOn() && s.neverMoved(ctx) == nil && s.link() == link {
		return noted
	}
	return s.freshKeys(ctx)
}

func (s *roleSides) waiting() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}

func (s *roleSides) tellWaiting() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

func (s *roleSides) keeps() (ends func()) {
	since := s.clk.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kept == nil {
		s.kept = map[*time.Time]struct{}{}
	}
	s.kept[&since] = struct{}{}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.kept, &since)
	}
}

func (s *roleSides) keptNow() (calls int, longest time.Duration) {
	if s == nil {
		return 0, 0
	}
	now := s.clk.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for since := range s.kept {
		longest = max(longest, now.Sub(*since))
	}
	return len(s.kept), longest
}

func inAStop(err error) bool {
	away, is := awayOf(err)
	return is && away.why == roleMoves
}

type roleCutoff struct {
	contracts.CutoffRecord
	on bus.LastOn
}

func (s *roleSides) cutoff(ctx context.Context, stream, subject string) (roleCutoff, error) {
	value, err := s.last(ctx, stream, subject)
	if errors.Is(err, bus.ErrBrokenHeader) {
		err = nil
	}
	s.heardCutoff(subject, err)
	if err != nil {
		return roleCutoff{}, fmt.Errorf("read the cutoff %s: %w", subject, err)
	}
	return roleCutoff{contracts.ReadCutoff(value.Data), bus.LastOn{Subject: subject, Sequence: value.Seq}}, nil
}

func (s *roleSides) heardCutoff(subject string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	now := s.clk.Now()
	s.mu.Lock()
	held, fails := s.unread[subject]
	fails = fails && now.Sub(held.last) < cutoffUnreadHolds
	if err == nil {
		delete(s.unread, subject)
	} else {
		if !fails {
			held.since = now
		}
		held.last = now
		if s.unread == nil {
			s.unread = map[string]unreadCutoff{}
		}
		s.unread[subject] = held
	}
	s.mu.Unlock()
	switch {
	case err != nil && !fails:
		s.logger.Warn("listener cannot read a cutoff of a group's move, so it serves no role that the cutoff stands for until it can",
			slog.String("cutoff", subject), slog.String("error", err.Error()))
	case err == nil && fails:
		s.logger.Info("listener can read the cutoff of a group's move again",
			slog.String("cutoff", subject), slog.Duration("unread", now.Sub(held.since)))
	}
}

func (s *roleSides) cutoffUnread() (longest time.Duration) {
	if s == nil {
		return 0
	}
	now := s.clk.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, held := range s.unread {
		if now.Sub(held.last) < cutoffUnreadHolds {
			longest = max(longest, held.last.Sub(held.since))
		}
	}
	return longest
}

const roleClaimStream = "KV_" + bus.RoleClaimBucket

func holderCutoffSubject(group contracts.CutoffGroup) string {
	return "$KV." + bus.RoleClaimBucket + "." + contracts.CutoffKey(group)
}

func (s *roleSides) holderCutoff(ctx context.Context, group contracts.CutoffGroup) (roleCutoff, error) {
	return s.cutoff(ctx, roleClaimStream, holderCutoffSubject(group))
}

func (s *roleSides) stillServes(ctx context.Context, act rolelease.Act, role string) error {
	if s == nil {
		return nil
	}
	_, err := s.mayGoOn(ctx, act, role, storeMoves{s}.Cutoff)
	return err
}

func (s *roleSides) neverMoved(ctx context.Context) error {
	groups := []contracts.CutoffGroup{contracts.CutoffSmall, contracts.CutoffRest}
	failed := make([]error, len(groups))
	var reads sync.WaitGroup
	for i, group := range groups {
		reads.Go(func() {
			cutoff, err := s.holderCutoff(ctx, group)
			if err == nil && cutoff.Ours {
				err = errRoleStoresLost
			}
			failed[i] = err
		})
	}
	reads.Wait()
	failed = slices.DeleteFunc(failed, func(err error) bool { return err == nil })
	if len(failed) == 0 {
		return nil
	}
	return failed[max(0, slices.IndexFunc(failed, func(err error) bool { return !rolestore.Silent(err) }))]
}

func (s *roleSides) linksSessions(ctx context.Context) (bool, error) {
	if s == nil || s.service.scope.Scope != native.RoleScopeAll {
		return false, nil
	}
	now := s.now()
	if now.small.none && !now.rest.read() && now.unfit(now.small) == "" {
		return false, s.neverMoved(ctx)
	}
	for i, key := range []roleKey{now.small, now.rest} {
		if why := now.unfit(key); why != "" {
			return false, fmt.Errorf("who serves the group of roles %s is not known: %s", roleKeys[i], why)
		}
	}
	return true, nil
}

func (k roleKey) note(atLeader bool) rolelease.GroupNote {
	if k.none {
		return rolelease.GroupNote{Side: rolelease.SideListener, AtLeader: atLeader}
	}
	return k.group.Note(atLeader)
}

func (s *roleSides) mayGoOn(ctx context.Context, act rolelease.Act, role string, cutoffOf store.RoleCutoffOf) (store.RoleSight, error) {
	keys, atLeader := s.now(), false
	if link := s.link(); keys.small.on != link || keys.rest.on != link {
		keys, atLeader = s.keysOver(ctx, link), true
	}
	var sight store.RoleSight
	for ; ; keys, atLeader = s.freshKeys(ctx), true {
		key, group, why := keys.keyOf(role)
		if why != "" {
			return store.RoleSight{}, s.away(role, why)
		}
		sight.Note = key.note(atLeader)
		of := []contracts.CutoffGroup{group}
		if key.none {
			of = []contracts.CutoffGroup{contracts.CutoffSmall, contracts.CutoffRest}
		}
		switch {
		case sight.Note.Side != rolelease.SideListener:
			sight.Cutoff, sight.CutoffOf = rolelease.Cutoff{}, nil
		case !slices.Equal(of, sight.CutoffOf):
			cutoff := rolelease.Cutoff{Known: true}
			for _, group := range of {
				number, err := cutoffOf(ctx, group)
				if err != nil {
					away := s.away(role, roleCutoffUnread)
					away.cause = err
					return sight, away
				}
				cutoff.Number = max(cutoff.Number, number)
			}
			sight.Cutoff, sight.CutoffOf = cutoff, of
			sight.Note.AtLeader = key.none && cutoff.Number == 0
		}
		switch rolelease.MayGoOn(act, rolelease.SideListener, sight.GroupSight) {
		case rolelease.GoOnNow:
			return sight, nil
		case rolelease.GoOnReadLeader:
			continue
		case rolelease.GoOnWait:
			return sight, s.away(role, roleMoves)
		case rolelease.GoOnElsewhere:
			return sight, s.away(role, roleAtService)
		}
		return sight, s.away(role, roleCutOff)
	}
}

type storeMoves struct{ *roleSides }

func (m storeMoves) MayGoOn(ctx context.Context, act rolelease.Act, role string, cutoff store.RoleCutoffOf) (store.RoleSight, error) {
	return m.mayGoOn(ctx, act, role, cutoff)
}

func (m storeMoves) Cutoff(ctx context.Context, group contracts.CutoffGroup) (uint64, error) {
	cutoff, err := m.holderCutoff(ctx, group)
	return cutoff.Number, err
}

func (m storeMoves) Notes(ctx context.Context) store.RoleNotes {
	keys := m.now()
	if link := m.link(); !keys.small.none || keys.small.on != link || keys.unfit(keys.small) != "" {
		keys = m.keysOver(ctx, link)
	}
	return func(role string) (rolelease.GroupNote, error) {
		key, _, why := keys.keyOf(role)
		if why != "" {
			return rolelease.GroupNote{}, m.away(role, why)
		}
		return key.note(true), nil
	}
}

func (m storeMoves) Unsure(role string, cause error) error {
	away := m.away(role, roleCutoffUnread)
	away.cause, away.maybeDone = cause, true
	return away
}
