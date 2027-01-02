package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var errRoleSideChanged = errors.New("the role service does not serve the role either, so nothing was done")

const rolePassesMost = 2

func (s *roleSides) route(ctx context.Context, call rolelease.Act, role string, passedOn bool) (roleSide, error) {
	if s == nil {
		return s.of(role), nil
	}
	var ends func()
	defer func() {
		if ends != nil {
			ends()
		}
	}()
	for atLeader := false; ; {
		changed := s.waiting()
		keys := s.now()
		if atLeader {
			keys = s.freshKeys(ctx)
		}
		key, _, _ := keys.keyOf(role)
		side := keys.side(role)
		if side.listener() {
			return side, nil
		}
		if side.away != roleMoves && side.away != roleAtService {
			return side, s.away(role, side.away)
		}
		switch rolelease.RouteCall(call, rolelease.SideListener, passedOn, rolelease.GroupSight{Note: key.note(atLeader)}) {
		case rolelease.RouteReadLeader:
			atLeader = true
			continue
		case rolelease.RoutePassOn:
			return side, nil
		case rolelease.RouteSideChanged:
			away := s.away(role, side.away)
			away.sideChanged = side.number
			return side, away
		case rolelease.RouteKeep:
			if ends != nil && ctx.Err() != nil {
				return side, s.away(role, side.away)
			}
			if ends == nil {
				ends = s.keeps()
			}
			atLeader = false
			select {
			case <-changed:
			case <-ctx.Done():
			}
			continue
		}
		return side, s.away(role, side.away)
	}
}

func (s *roleSides) reached(call rolelease.Act, side roleSide) {
	if side.service() {
		s.elsewhere.Inc([2]string{"act", string(call)})
	}
}

func (e *roleAwayError) nameSideChange(header http.Header) {
	if e.sideChanged != 0 {
		header.Set(native.RoleSideChangedHeader, strconv.FormatUint(e.sideChanged, 10))
	}
}

func respondPassed(msg *nats.Msg, body []byte, header http.Header) error {
	answer := nats.NewMsg(msg.Reply)
	answer.Data = body
	if changed := header.Get(native.RoleSideChangedHeader); changed != "" {
		answer.Header.Set(native.RoleSideChangedHeader, changed)
	}
	return msg.RespondMsg(answer)
}

func movedMeanwhile(err error) bool {
	if away, is := awayOf(err); is {
		return away.moved()
	}
	return errors.Is(err, errRoleSideChanged) || errors.Is(err, store.ErrRoleMoved)
}

// movedSince is asked where the role service did not do a claim or a release. It says "try again" to both while the
// listener serves the role.
func (s *roleSides) movedSince(ctx context.Context, role string, side roleSide, err error) bool {
	if _, is := awayOf(err); !is {
		return false
	}
	s.freshKeys(ctx)
	now := s.of(role)
	return now.side != side.side || now.number != side.number
}

func (s *roleSides) atSide(ctx context.Context, call rolelease.Act, role string, passedOn bool, here func() error, there func(roleSide) error) error {
	for passes := 0; ; {
		side, err := s.route(ctx, call, role, passedOn)
		if passes == 0 && !passedOn {
			s.reached(call, side)
		}
		if err != nil {
			return err
		}
		if side.listener() {
			err = here()
		} else if passes++; passes > rolePassesMost {
			return s.away(role, roleMoves)
		} else {
			err = there(side)
			if call == rolelease.ActClaim && s.movedSince(ctx, role, side, err) {
				continue
			}
		}
		if s == nil || !movedMeanwhile(err) {
			return err
		}
		if ctx.Err() != nil {
			return s.away(role, roleMoves)
		}
		s.freshKeys(ctx)
	}
}
