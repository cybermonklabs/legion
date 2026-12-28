package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type allPublicPair struct {
	owner, request *rlsServer
}

func newAllPublicPair(t *testing.T, world *driveWorld) allPublicPair {
	t.Helper()
	return newAllPublicPairOn(t, world.rig.deps, world.raw)
}

func newAllPublicPairOn(t *testing.T, shared Deps, system *store.Store) allPublicPair {
	t.Helper()
	build := func(request *store.Store) *rlsServer {
		deps := shared
		deps.Store, deps.System = request, system
		if deps.MergeBot != nil {
			deps.MergeBot = mergebotstore.New(request.Pool)
		}
		mux := http.NewServeMux()
		served := register(mux, t.Context(), deps)
		served.readWorkers = &duty.Work{}
		served.referencesBound = testReferencesClosureBound
		testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
		return &rlsServer{handler: mux, served: served, database: system}
	}
	return allPublicPair{
		owner:   build(storetest.RequestAsOwner(t, system)),
		request: build(storetest.Request(t, system)),
	}
}

func TestAllPublicDeploymentUnchanged(t *testing.T) {
	t.Parallel()
	world := newDriveWorld(t)
	writer := world.brokerSend("the drive's writing token", world.writer)
	for _, state := range []publicState{policiesOff, policiesOn} {
		t.Run(state.name, func(t *testing.T) {
			state.enter(t, world.raw)
			pair := newPairWithBackends(t, world)
			compareAllPublicReads(t, world, pair, writer, state, pair.request.served.routes())
		})
	}
}

// compareAllPublicReads sends each GET row of routes to both servers of pair as writer. It wants one answer from the two,
// and the state's role behind each statement of the request store.
func compareAllPublicReads(t *testing.T, world *driveWorld, pair allPublicPair, writer driveSend, state publicState, routes []apiRoute) {
	t.Helper()
	drives := maps.Clone(readRowDrives)
	maps.Copy(drives, getWriteDrives)
	var compared []apiRoute
	for _, route := range routes {
		if route.Method != http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		if _, driven := drives[name]; !driven {
			t.Errorf("%s has no drive in readRowDrives or getWriteDrives, so nothing compares its answers", name)
			continue
		}
		compared = append(compared, route)
	}
	if len(compared) == 0 {
		t.Fatal("the server mounts no GET row with a drive, so the walk compared nothing")
	}
	for _, route := range compared {
		name := route.Method + " " + route.Pattern
		t.Run(name, func(t *testing.T) {
			drive := drives[name]
			target := world.fill(t, drive.target)
			baseline := pair.owner.serve(t, writer.request(t, target))
			pair.owner.awaitWork(t)
			roles := &requestRoles{}
			request := pair.request.serve(t, roles.of(writer.request(t, target)))
			pair.request.awaitWork(t)
			if want := max(drive.status, http.StatusOK); baseline.Code != want {
				t.Fatalf("%s at %s: the current-source owner arm answered %d %s, and the drive's state answers %d, so the comparison proves nothing",
					name, target, baseline.Code, cutBody(baseline.Body.String()), want)
			}
			if difference := allPublicDifference(request, baseline, drive.volatile); difference != "" {
				t.Errorf("%s at %s: %s", name, target, difference)
			}
			if fault := roles.fault(route, request.Code, state.role); fault != "" {
				t.Error(fault)
			}
		})
	}
	t.Logf("compared all %d GET rows for current-source owner/request RLS parity; this is not an earlier-source compatibility oracle", len(compared))
}

// allPublicDifference says how got, the request store's answer, differs from want, the baseline's,
// and is empty when the two have one status and the same bytes, or, where the bytes differ, the
// same JSON once the members volatile lists are left out of both.
func allPublicDifference(got, want *httptest.ResponseRecorder, volatile []volatileMember) string {
	if got.Code != want.Code {
		return fmt.Sprintf("the request store answers %d %s, and the current-source owner arm %d %s", got.Code, cutBody(got.Body.String()), want.Code, cutBody(want.Body.String()))
	}
	if bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
		return ""
	}
	var gotBody, wantBody any
	if json.Unmarshal(got.Body.Bytes(), &gotBody) != nil || json.Unmarshal(want.Body.Bytes(), &wantBody) != nil {
		return fmt.Sprintf("the request store's body is\n%s\nand the current-source owner arm's\n%s", cutBody(got.Body.String()), cutBody(want.Body.String()))
	}
	left := make([]string, 0, len(volatile))
	for _, member := range volatile {
		dropMember(gotBody, strings.Split(member.path, "."))
		dropMember(wantBody, strings.Split(member.path, "."))
		left = append(left, member.path+" ("+member.reason+")")
	}
	differences := memberDifferences("", gotBody, wantBody, nil)
	switch {
	case len(differences) > 0:
		return fmt.Sprintf("the request store's answer, but for [%s], differs from the current-source owner arm's in %d members (the request store's value first):\n  %s",
			strings.Join(left, "; "), len(differences), strings.Join(differences, "\n  "))
	case len(volatile) == 0:
		return fmt.Sprintf("the two bodies hold the same JSON in other bytes:\n%s\nand\n%s", cutBody(got.Body.String()), cutBody(want.Body.String()))
	}
	return ""
}
