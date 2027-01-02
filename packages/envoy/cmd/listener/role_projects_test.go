//go:build testhooks

package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func (r *sidesRig) storedLease(t *testing.T, role rolelease.Role) rolelease.Lease {
	t.Helper()
	leases, err := r.harness.client.JS().KeyValue(bus.RoleLeasesBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := leases.Get(role.Key())
	if err != nil {
		t.Fatalf("read the lease of %s: %v", role.Key(), err)
	}
	lease, err := rolelease.DecodeLease(role, entry.Value())
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func sessionWith(projects ...string) roleCaller {
	return roleCaller{
		Kind: native.RoleCallerSession, Identity: sidesHolder, Session: sidesHolder, Process: "epoch-1",
		Scope: native.CanonicalScope{Scope: native.RoleScopePerson, Projects: projects, OnBehalfOf: "person:" + sidesPerson},
	}
}

func TestTheServiceHearsTheNewProjectsOfARolesHolderFromItsNextRegistration(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	role := rolelease.Role{Project: "INFRA", Name: "reviewer"}
	epoch := rig.takes(t, rig.register(t, sidesHolder, "epoch-1", "INFRA", "OPEN"), sidesHolder, sidesRole)
	before := rig.storedLease(t, role)
	if before.Holder == nil || !slices.Equal(before.Holder.Sees.Projects, []string{"INFRA", "OPEN"}) {
		t.Fatalf("UNKNOWN: the claim left the holder %+v, want one that sees INFRA and OPEN", before.Holder)
	}

	rig.register(t, sidesHolder, "epoch-1", "INFRA", "OPEN", "PRIV")
	after := testwait.Until(t, "the role's lease to name the session's new project", func() (rolelease.Lease, bool) {
		lease := rig.storedLease(t, role)
		return lease, lease.Holder != nil && slices.Contains(lease.Holder.Sees.Projects, "PRIV")
	})
	want := before
	holder := *before.Holder
	holder.Context, holder.Sees.Projects = after.Holder.Context, []string{"INFRA", "OPEN", "PRIV"}
	want.Holder = &holder
	if after.Epoch != epoch || !reflect.DeepEqual(after, want) {
		t.Errorf("after the registration the lease is %+v (holder %+v), want %+v (holder %+v) with epoch %d", after, after.Holder, want, want.Holder, epoch)
	}
}

func TestProjectsThatASessionNoLongerHasDoNotReachItsLease(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	role := rolelease.Role{Project: "INFRA", Name: "reviewer"}
	rig.takes(t, rig.register(t, sidesHolder, "epoch-1", "INFRA", "OPEN"), sidesHolder, sidesRole)
	before := rig.storedLease(t, role)
	for name, late := range map[string]roleCaller{
		"an older registration":            sessionWith("INFRA", "OPEN", "PRIV"),
		"the process that the session had": {Kind: native.RoleCallerSession, Identity: sidesHolder, Session: sidesHolder, Process: "epoch-0", Scope: sessionWith("INFRA", "OPEN").Scope},
	} {
		if err := rig.deps.claimWithProjects(testwait.Context(t), late, late.Scope.Projects); err != nil {
			t.Errorf("a try of %s failed: %v", name, err)
		}
		if after := rig.storedLease(t, role); !reflect.DeepEqual(after, before) {
			t.Errorf("a try of %s changed the lease to %+v (holder %+v), want it as it was", name, after, after.Holder)
		}
	}
}

func TestARoleThatTheSessionHoldsNoMoreIsNotTakenForItsNewProjects(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	role := rolelease.Role{Project: "INFRA", Name: "reviewer"}
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA", "OPEN")
	rig.takes(t, token, sidesHolder, sidesRole)
	other := rig.register(t, sidesOther, "epoch-1", "INFRA", "OPEN")
	rig.takes(t, other, sidesOther, sidesRole)
	held := rig.storedLease(t, role)
	if err := rig.deps.claimRoleWithProjects(testwait.Context(t), sessionWith("INFRA", "OPEN"), sidesRole); err != nil {
		t.Errorf("the try for a role that another session holds failed: %v", err)
	}
	if after := rig.storedLease(t, role); after.Holder == nil || after.Holder.Session != sidesOther || after.Epoch != held.Epoch {
		t.Errorf("the lease is %+v (holder %+v), want it with %s as it was", after, after.Holder, sidesOther)
	}

	if err := rig.deps.claimRoleWithProjects(testwait.Context(t), sessionWith("INFRA", "OPEN"), sidesFree); err != nil {
		t.Errorf("the try for a role that nobody holds failed: %v", err)
	}
	if free := rig.lease(t, sidesFree); free.Holder != nil {
		t.Errorf("the free role has the holder %+v, want none", free.Holder)
	}
}

func TestNewProjectsAreTriedAgainForTenMinutes(t *testing.T) {
	t.Parallel()
	silent := errors.New("the role service does not answer")
	for name, row := range map[string]struct {
		fails int
		want  error
		tries int
	}{
		"a service that answers the third time": {fails: 2, tries: 3},
		"a service that never answers":          {fails: 1 << 20, want: silent, tries: 121},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				tries, started := 0, time.Now()
				err := (&listenerDeps{}).untilPassed(context.Background(), func() error {
					if tries++; tries > row.fails {
						return nil
					}
					return silent
				})
				if !errors.Is(err, row.want) || tries != row.tries || time.Since(started) > roleProjectsTries {
					t.Errorf("after %s and %d tries: %v, want %v after %d tries", time.Since(started), tries, err, row.want, row.tries)
				}
			})
		})
	}
}
