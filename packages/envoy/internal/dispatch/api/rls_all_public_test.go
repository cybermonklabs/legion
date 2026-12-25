package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// allPublicVolatile is the members of a GET row's answer, beside its drive's own volatile members,
// in which two servers' answers on one state differ: each delivery read stamps the moment it
// computed its answer, at /api/v1 and at /api/v2 alike. The read drive reads each of these rows once
// a world, so its drives name no such member.
var allPublicVolatile = map[string][]volatileMember{
	"GET /api/v1/delivery/timeline": {{"measures.computed_at", readTime}},
	"GET /api/v1/delivery/measures": {{"computed_at", readTime}},
	"GET /api/v1/delivery/pipeline": {{"computed_at", readTime}},
	"GET /api/v2/delivery/timeline": {{"measures.computed_at", readTime}},
	"GET /api/v2/delivery/measures": {{"computed_at", readTime}},
	"GET /api/v2/delivery/pipeline": {{"computed_at", readTime}},
}

// allPublicPair is the two servers TestAllPublicDeploymentUnchanged compares on one seeded
// database: the baseline, whose request store sends the viewer's settings as the owner and so
// meets no policy (storetest.RequestAsOwner), and the server production builds, whose request
// store runs as dispatch_app (storetest.Request, as buildTestServer builds it).
type allPublicPair struct {
	baseline, request *rlsServer
}

// newAllPublicPair builds the pair on the drive world's database, each from the drive rig's own
// dependencies with its two stores replaced, so both serve the GitHub, the listener, the broker and
// the identity the world was written with, and neither holds what the rig's own server kept in
// memory while it seeded. NewDeps builds the merge bot's records on the request store, so each
// server's are built again on its own: the baseline sends no statement through the rig's request
// store, which runs as dispatch_app.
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
		baseline: build(storetest.RequestAsOwner(t, system)),
		request:  build(storetest.Request(t, system)),
	}
}

// TestAllPublicDeploymentUnchanged: in a deployment with no private project and no limited member,
// the server on the request store answers every GET row of the table as a server whose request
// store meets no policy answers it on the same state. The state is the read drive's seeded store
// (newDriveWorld), every kind of state a GET row reads. Each row is read at its drive's target
// (readRowDrives, getWriteDrives) with the drive's writing token, from the baseline and then from
// the request store's server, each server's work awaited after its read, in the order the GETs
// that write need (sendOrder). It fails, naming the row, for a row whose two answers differ in
// status or in any member but those its drive and allPublicVolatile name; for a row whose baseline
// answers another status than its drive reads, since two refusals alike prove nothing; and for a
// GET row with no drive.
func TestAllPublicDeploymentUnchanged(t *testing.T) {
	t.Parallel()
	world := newDriveWorld(t)
	writer := world.brokerSend("the drive's writing token", world.writer)
	pair := newAllPublicPair(t, world)
	drives := maps.Clone(readRowDrives)
	maps.Copy(drives, getWriteDrives)
	var names []string
	for _, route := range pair.request.served.routes() {
		if route.Method != http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		if _, driven := drives[name]; !driven {
			t.Errorf("%s has no drive in readRowDrives or getWriteDrives, so nothing compares its answers", name)
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		t.Fatal("the server mounts no GET row with a drive, so the walk compared nothing")
	}
	for _, name := range sendOrder(t, names, drives) {
		t.Run(name, func(t *testing.T) {
			drive := drives[name]
			target := world.fill(t, drive.target)
			baseline := pair.baseline.serve(t, writer.request(t, target))
			pair.baseline.awaitWork(t)
			request := pair.request.serve(t, writer.request(t, target))
			pair.request.awaitWork(t)
			if want := max(drive.status, http.StatusOK); baseline.Code != want {
				t.Fatalf("%s at %s: the baseline answered %d %s, and the drive's state answers %d, so the comparison proves nothing",
					name, target, baseline.Code, cutBody(baseline.Body.String()), want)
			}
			if difference := allPublicDifference(request, baseline, append(slices.Clone(drive.volatile), allPublicVolatile[name]...)); difference != "" {
				t.Errorf("%s at %s: %s", name, target, difference)
			}
		})
	}
	t.Logf("compared %d GET rows", len(names))
}

// allPublicDifference says how got, the request store's answer, differs from want, the baseline's,
// and is empty when the two have one status and the same bytes, or, where the bytes differ, the
// same JSON once the members volatile lists are left out of both.
func allPublicDifference(got, want *httptest.ResponseRecorder, volatile []volatileMember) string {
	if got.Code != want.Code {
		return fmt.Sprintf("the request store answers %d %s, and the baseline %d %s", got.Code, cutBody(got.Body.String()), want.Code, cutBody(want.Body.String()))
	}
	if bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
		return ""
	}
	var gotBody, wantBody any
	if json.Unmarshal(got.Body.Bytes(), &gotBody) != nil || json.Unmarshal(want.Body.Bytes(), &wantBody) != nil {
		return fmt.Sprintf("the request store's body is\n%s\nand the baseline's\n%s", cutBody(got.Body.String()), cutBody(want.Body.String()))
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
		return fmt.Sprintf("the request store's answer, but for [%s], differs from the baseline's in %d members (the request store's value first):\n  %s",
			strings.Join(left, "; "), len(differences), strings.Join(differences, "\n  "))
	case len(volatile) == 0:
		return fmt.Sprintf("the two bodies hold the same JSON in other bytes:\n%s\nand\n%s", cutBody(got.Body.String()), cutBody(want.Body.String()))
	}
	return ""
}
