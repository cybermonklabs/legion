package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
)

var errRoleEndWaits = errors.New("the end of a role message waits for the move of its group")

var errCutoffUnheard = errors.New("this listener has not read the cutoff on this connection")

type roleEndSight struct {
	rolelease.GroupSight
	terms storeTerms
}

func (s *roleSides) endSightOf(keys roleKeysNow, role string, cutoffOf func(subject string) (roleCutoff, error)) (roleEndSight, error) {
	key, group, why := keys.keyOf(role)
	if why != "" {
		return roleEndSight{}, s.away(role, why)
	}
	of := []contracts.CutoffGroup{group}
	if key.none {
		of = []contracts.CutoffGroup{contracts.CutoffSmall, contracts.CutoffRest}
	}
	sight := roleEndSight{GroupSight: rolelease.GroupSight{Note: key.note(false), Cutoff: rolelease.Cutoff{Known: true}}}
	for i, group := range of {
		cutoff, err := cutoffOf(roleCutoffSubject(group, role))
		if err != nil {
			away := s.away(role, roleCutoffUnread)
			away.cause = err
			return roleEndSight{}, away
		}
		sight.Cutoff.Number = max(sight.Cutoff.Number, cutoff.Number)
		if i == 0 {
			sight.terms.on = cutoff.on
		} else {
			sight.terms.beside = cutoff.on.Subject
		}
	}
	return sight, nil
}

func (s *roleSides) endSight(ctx context.Context, role string) (roleEndSight, error) {
	keys := s.now()
	if link := s.link(); keys.small.on != link || keys.rest.on != link {
		keys = s.freshKeys(ctx)
	}
	return s.endSightOf(keys, role, func(subject string) (roleCutoff, error) { return s.logCutoff(ctx, subject) })
}

func (s *roleSides) readForEnds(ctx context.Context, role string) error {
	if s == nil {
		return nil
	}
	_, err := s.endSight(ctx, role)
	return err
}

func (s *roleSides) mayEndForAge(role string, byMover bool) bool {
	if s == nil {
		return true
	}
	keys, over := s.now(), s.link()
	if keys.small.on != over || keys.rest.on != over {
		return false
	}
	sight, err := s.endSightOf(keys, role, func(subject string) (roleCutoff, error) {
		if cutoff, heard := s.stores.heard(subject, over); heard {
			return cutoff, nil
		}
		return roleCutoff{}, errCutoffUnheard
	})
	return err == nil && rolelease.MayEndForAge(rolelease.SideListener, byMover, sight.GroupSight)
}

func (s *roleSides) noticeTerms(ctx context.Context, role string) (*storeTerms, error) {
	if s == nil {
		return nil, nil
	}
	sight, err := s.endSight(ctx, role)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRoleEndWaits, err)
	}
	serves := rolelease.MayGoOn(rolelease.ActMessage, rolelease.SideListener, sight.GroupSight) == rolelease.GoOnNow
	if !serves && !rolelease.MayEndForAge(rolelease.SideListener, false, sight.GroupSight) {
		return nil, errRoleEndWaits
	}
	return &sight.terms, nil
}

func (s *roleSides) publishNotice(ctx context.Context, terms *storeTerms, publish func(ctx context.Context) error) error {
	if terms == nil {
		return publish(ctx)
	}
	conditioned := bus.WithLastOn(ctx, terms.on)
	err := publish(conditioned)
	for tries := 0; bus.LastOnBusy(err) && pauseForCondition(ctx, tries); tries++ {
		err = publish(conditioned)
	}
	switch {
	case bus.LastOnMoved(err):
		s.stores.forget(terms.on.Subject)
		return fmt.Errorf("%w: the log refused its notice: %w", errRoleEndWaits, err)
	case err != nil || terms.beside == "":
		return err
	}
	cutoff, err := s.cutoff(ctx, bus.Stream, terms.beside)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", bus.ErrUnacknowledged, err)
	case cutoff.Ours:
		s.stores.forget(terms.beside)
		return fmt.Errorf("%w: a cutoff of the other group stands beside its notice", errRoleEndWaits)
	}
	return nil
}
