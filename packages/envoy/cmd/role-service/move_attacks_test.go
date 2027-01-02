package main

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/rolelease"
)

type silentAtFirst struct {
	rolemove.Notes
	stores []int
	left   int
}

func (n *silentAtFirst) Read(ctx context.Context) rolemove.NotesRead {
	read := n.Notes.Read(ctx)
	if n.left == 0 {
		return read
	}
	n.left--
	silent := rolemove.NoteRead{State: rolemove.ReadUnknown, Answer: roles.GroupAnswer{Said: roles.GroupUnread}, Cause: "no answer"}
	for _, store := range n.stores {
		read.Small[store], read.Rest[store] = silent, silent
	}
	return read
}

func (r *moveRig) callSilentAtFirst(stores []int, args ...string) ended {
	r.t.Helper()
	reach := r.reach()
	open := reach.open
	reach.open = func(ctx context.Context, call moveCall) (moveStores, error) {
		s, err := open(ctx, call)
		s.notes = &silentAtFirst{Notes: s.notes, stores: stores, left: 1}
		return s, err
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), time.Hour)
	defer cancel()
	var out, errs bytes.Buffer
	code := runMove(ctx, args, r.env, &out, &errs, reach)
	return read(r.t, code, out.String(), errs.String())
}

var firstReadings = []struct {
	name   string
	stores []int
}{
	{"the first reading has both records", nil},
	{"the first store has no answer at first", []int{0}},
	{"the second store has no answer at first", []int{1}},
	{"neither store has an answer at first", []int{0, 1}},
}

func TestARoleOfLegionKeepsTheSmallGroupBackWhateverTheFirstReadingSays(t *testing.T) {
	t.Parallel()
	for _, first := range firstReadings {
		t.Run(first.name, func(t *testing.T) {
			t.Parallel()
			onStack(t, func(t *testing.T, r *moveRig) {
				r.world.Group = bus.RoleGroupSmall
				for store := range 2 {
					r.world.Notes.Put(store, bus.RoleGroupSmall, roles.Group{Side: roles.GroupListener, Number: 7, Roles: []string{"ACME.reviewer", "INFRA.legion-infra-12-architect"}})
				}
				end := r.callSilentAtFirst(first.stores, append([]string{"--group=small"}, toService[1:]...)...)
				if end.word != "blocked" || r.writes != 0 {
					t.Errorf("the call ends with %q after %d writes, and the group is at the side %s:\n%s", end.word, r.writes, r.world.Notes.Group(bus.RoleGroupSmall).Side, end.out)
				}
			})
		})
	}
}

func TestNoObstacleLetsAMoveStartWhateverTheFirstReadingSays(t *testing.T) {
	t.Parallel()
	obstacles := []struct {
		name string
		set  func(*movecheck.Found)
	}{
		{"a server that does not say its build", func(f *movecheck.Found) { f.Builds[0].Err = errors.New("no answer") }},
		{"a server under another name", func(f *movecheck.Found) { f.Builds[0].Said = "log-9" }},
		{"a build that is not repaired", func(f *movecheck.Found) { f.Builds[0].Build = natsversion.HubBuild{Version: "2.10.1", GitCommit: "old"} }},
		{"a listener without rules", func(f *movecheck.Found) {
			f.Connections = append(f.Connections, natscensus.Connection{Server: "log-1", ClientName: "envoy-listener two"})
		}},
		{"a listener with older rules", func(f *movecheck.Found) {
			f.Connections = append(f.Connections, natscensus.Connection{Server: "log-1", ClientName: "envoy-listener two role-rules=1 role-keys=yes"})
		}},
		{"a listener without role keys", func(f *movecheck.Found) {
			f.Connections = append(f.Connections, natscensus.Connection{Server: "log-1", ClientName: "envoy-listener two role-rules=2"})
		}},
		{"a listener without an instance name", func(f *movecheck.Found) {
			f.Connections = append(f.Connections, natscensus.Connection{Server: "log-1", ClientName: "envoy-listener"})
		}},
		{"no listener at all", func(f *movecheck.Found) { f.Connections = nil }},
		{"connections that are not whole", func(f *movecheck.Found) { f.ConnectionsErr = errors.New("log-2 is silent") }},
		{"a session store that nobody speaks of", func(f *movecheck.Found) { f.Sessions.State = movecheck.StoreUnknown }},
		{"a session store that may not be asked for", func(f *movecheck.Found) { f.Sessions.State = movecheck.StoreForbidden }},
		{"no session store", func(f *movecheck.Found) { f.Sessions.State = movecheck.StoreAbsent }},
		{"a session store without a leader", func(f *movecheck.Found) { f.Sessions.State = movecheck.StoreLeaderless }},
		{"a store in the wrong place", func(f *movecheck.Found) { f.Strays = []movecheck.Store{{Name: "KV_x", State: movecheck.StoreReady}} }},
		{"a store in the wrong place without a leader", func(f *movecheck.Found) { f.Strays = []movecheck.Store{{Name: "KV_x", State: movecheck.StoreLeaderless}} }},
		{"a store in the wrong place that nobody speaks of", func(f *movecheck.Found) { f.Strays = []movecheck.Store{{Name: "KV_x"}} }},
		{"nothing was read", func(f *movecheck.Found) { *f = movecheck.Found{} }},
	}
	for _, obstacle := range obstacles {
		for _, first := range firstReadings {
			t.Run(obstacle.name+"/"+first.name, func(t *testing.T) {
				t.Parallel()
				onStack(t, func(t *testing.T, r *moveRig) {
					obstacle.set(&r.found)
					end := r.callSilentAtFirst(first.stores, toService...)
					if end.word != "blocked" || r.writes != 0 {
						t.Errorf("the call ends with %q after %d writes:\n%s", end.word, r.writes, end.out)
					}
				})
			})
		}
	}
}

func TestAlreadySaysWhatStillWaitsAtTheOtherSide(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		args []string
	}{
		{"the same goal again", toService},
		{"the status", showRest},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			onStack(t, func(t *testing.T, r *moveRig) {
				for store := range 2 {
					r.world.Notes.Put(store, bus.RoleGroupRest, roles.Group{Side: roles.GroupService, Number: 9})
				}
				r.send(r.world.Listener, "m1")
				end := r.call(row.args...)
				require.Equal(t, []string{"m1"}, r.waiting(r.world.Listener))
				require.Zero(t, r.writes, end.out)
				require.Regexp(t, `wait unread|unread messages`, end.out, "a message waits at the listeners, which do not serve, and nobody hears of it")
			})
		})
	}
}

func TestTwoDifferentRecordsOfEitherGroupAreMended(t *testing.T) {
	t.Parallel()
	for _, group := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
		for _, goal := range []rolelease.Side{rolelease.SideService, rolelease.SideListener} {
			t.Run(groupWord(group)+" to "+string(goal), func(t *testing.T) {
				t.Parallel()
				onStack(t, func(t *testing.T, r *moveRig) {
					r.world.Group = group
					var list []string
					if group == bus.RoleGroupSmall {
						list = []string{"ACME.reviewer"}
					}
					started := time.Now().UTC().Truncate(time.Millisecond)
					r.world.Notes.Put(0, group, roles.Group{Side: roles.GroupListener, Number: 9, Roles: list})
					r.world.Notes.Put(1, group, roles.Group{Side: roles.GroupService, Number: 9, StartedAt: started, Goal: roles.GroupService, Roles: list, Read: []uint64{1}})
					r.send(r.world.Listener, "m1")
					r.send(r.world.Service, "m2")
					args := append([]string{"--group=" + groupWord(group), "--to=" + string(goal)}, toService[2:]...)
					end := r.call(args...)
					side := r.world.Listener
					if goal == rolelease.SideService {
						side = r.world.Service
					}
					if end.word != "moved" {
						t.Fatalf("the call ends with %q, exit %d:\n%s", end.word, end.code, end.out)
					}
					require.ElementsMatch(t, []string{"m1", "m2"}, r.waiting(side), end.out)
				})
			})
		}
	}
}
