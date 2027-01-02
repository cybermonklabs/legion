//go:build testhooks

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheServicesCopyIsPassedOverOnlyWhereTheListenerMayGiveTheRolesMailOutItself(t *testing.T) {
	t.Parallel()
	came, before, service := onSide(roles.GroupListener, 5), onSide(roles.GroupListener, 1), onSide(roles.GroupService, 3)
	moving := func(from roles.GroupSide) keyAnswer {
		return keyAnswer{read: groupRead(roles.Group{Side: roles.GroupMoving, From: from, Number: 4})}
	}
	for _, row := range []struct {
		name          string
		noted, leader keyAnswer
		cutoff        uint64
		cutoffErr     error
		late, want    bool
	}{
		{name: "the group came back", noted: came, leader: came, cutoff: 4, want: true},
		{name: "the group came back, and the leader of the record is silent", noted: came, leader: silence, cutoff: 4, want: true},
		{name: "the group came back, and its cutoff is lost", noted: came, leader: came, want: true},
		{name: "the group came back, its cutoff is lost and the leader is silent", noted: came, leader: silence},
		{name: "its cutoff is lost and the record too", noted: came, leader: keyAnswer{read: nobodyRead(roles.StopMissing, roles.GroupAbsent, roles.GroupAbsent)}},
		{name: "its cutoff is lost and the stores contradict each other", noted: came, leader: keyAnswer{read: nobodyRead(roles.StopContradicted)}},
		{name: "its cutoff is lost and the leader's answer comes too late", noted: came, leader: came, late: true},
		{name: "nobody can read the cutoff", noted: came, leader: came, cutoffErr: errStoreTimedOut},
		{name: "a later move has cut the listener off", noted: came, leader: came, cutoff: 6},
		{name: "the listener still reads that the service serves", noted: service, leader: came, cutoff: 4},
		{name: "the group has gone to the service since", noted: before, leader: service, cutoff: 2},
		{name: "the group has gone to the service since, and the cutoff is lost", noted: before, leader: service},
		{name: "the group leaves the service", noted: moving(roles.GroupService), leader: moving(roles.GroupService)},
		{name: "the group leaves the listener", noted: moving(roles.GroupListener), leader: moving(roles.GroupListener), cutoff: 2},
		{name: "the hub has no role service", noted: noSuchStore, leader: noSuchStore},
	} {
		for group, key := range map[contracts.CutoffGroup]string{contracts.CutoffSmall: bus.RoleGroupSmall, contracts.CutoffRest: bus.RoleGroupRest} {
			t.Run(row.name+"/"+key, func(t *testing.T) {
				t.Parallel()
				sides := newRouterRig(t, before, before)
				says := func(answer keyAnswer) {
					if errors.Is(answer.err, rolestore.ErrNoRoleService) {
						sides.says(bus.RoleGroupSmall, answer)
					}
					if group == contracts.CutoffSmall {
						answer.read.Roles = []string{mailRole}
					}
					sides.says(key, answer)
				}
				says(row.noted)
				sides.lookAll(t)
				says(row.leader)
				if row.late {
					read := sides.read
					sides.read = func(ctx context.Context, asked string) (rolestore.GroupRead, error) {
						defer sides.clock.Advance(roleKeyServes)
						return read(ctx, asked)
					}
				}
				sides.last = func(_ context.Context, stream, subject string) (bus.StreamValue, error) {
					switch {
					case stream != roleClaimStream || subject != holderCutoffSubject(group):
						return bus.StreamValue{}, nil
					case row.cutoff == 0:
						return bus.StreamValue{}, row.cutoffErr
					}
					return bus.StreamValue{Data: contracts.CutoffValue(row.cutoff)}, nil
				}
				name, err := contracts.RoleClaimOf(mailRole)
				require.NoError(t, err)
				host := roleMailHost{cfg: listenerDeliveryHandlerConfig{sides: sides.roleSides}}
				require.Equal(t, row.want, host.ServedHere(t.Context(), native.HeldRole{Role: name.Role, Project: name.Project, HolderEpoch: 7}))
			})
		}
	}
}
