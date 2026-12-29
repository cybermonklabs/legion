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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
	storetest.TurnRowSecurityOn(t, system)
	return newPublicPairAsItStands(t, shared, system)
}

func newPublicPairAsItStands(t *testing.T, shared Deps, system *store.Store) allPublicPair {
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
		request: build(storetest.RequestAsReleased(t, system)),
	}
}

// publicState is a state of a release while every project is public, with the role that a request works as in it.
type publicState struct {
	name  string
	enter func(testing.TB, *store.Store)
	role  string
}

// publicStates are in the order in which production goes through them.
var publicStates = []publicState{
	{"as released", storetest.AsReleased, store.OpenRole},
	{"as the key fill begins", storetest.AsTheKeyFillBegins, store.RequestRole},
	{"once every key is filled", storetest.AsFilled, store.RequestRole},
}

// refusedToAPerson are the reads that are for the session that a credential proves, or for the author of a run. The runs of
// the drives are a session's.
var refusedToAPerson = map[string]apicode.Code{
	latestReportReadRow:                      apicode.ActorKind,
	receiptReportReadRow:                     apicode.ActorKind,
	"GET /api/v2/going-requests/{id}/stream": apicode.GoingRequestNotFound,
}

// TestAllPublicDeploymentUnchanged takes one world through the states of a release. In each one two new servers, which
// keep no answer of the state before, answer every read: one works as the tables' owner, whom no policy holds, and the
// other as the state has it. The database takes the rights of a session and of a person from different settings, so each
// read is sent with a token of both.
func TestAllPublicDeploymentUnchanged(t *testing.T) {
	t.Parallel()
	world := newDriveWorld(t)
	callers := []driveSend{world.brokerSend("a session's token", world.writer), personalSend("a person's token", world.personalWriter)}
	login := storetest.Login(t, world.raw)
	drives := maps.Clone(readRowDrives)
	maps.Copy(drives, getWriteDrives)
	for _, state := range publicStates {
		t.Run(state.name, func(t *testing.T) {
			state.enter(t, world.raw)
			pair := newPublicPairAsItStands(t, world.rig.deps, world.raw)
			asOwner, asRequest := make([]storetest.RequestRoles, len(callers)), make([]storetest.RequestRoles, len(callers))
			compared := 0
			for _, route := range pair.request.served.routes() {
				if route.Method != http.MethodGet {
					continue
				}
				name := route.Method + " " + route.Pattern
				drive, driven := drives[name]
				if !driven {
					t.Errorf("%s has no drive in readRowDrives or getWriteDrives", name)
					continue
				}
				compared++
				t.Run(name, func(t *testing.T) {
					target := world.fill(t, drive.target)
					// The callers ask one server at the same time, since the walk has to end within the minute of a test case.
					answer := func(server *rlsServer, roles []storetest.RequestRoles) []*httptest.ResponseRecorder {
						answered := make([]chan *httptest.ResponseRecorder, len(callers))
						for index, caller := range callers {
							request := caller.request(t, target)
							answered[index] = make(chan *httptest.ResponseRecorder, 1)
							go func() {
								response := httptest.NewRecorder()
								server.handler.ServeHTTP(response, request.WithContext(roles[index].Watch(request.Context(), name)))
								answered[index] <- response
							}()
						}
						answers := make([]*httptest.ResponseRecorder, len(callers))
						for index, caller := range callers {
							answers[index] = testwait.Receive(t, target+" to answer "+caller.who, answered[index])
						}
						server.awaitWork(t)
						return answers
					}
					baselines, requests := answer(pair.owner, asOwner), answer(pair.request, asRequest)
					for index, caller := range callers {
						baseline, request := baselines[index], requests[index]
						if refusal, refused := refusedToAPerson[name]; refused && caller.personal {
							if code, _ := refusalOf(t, baseline); code != refusal.Name() {
								t.Errorf("%s, %s: current-source owner arm answered %d %s, want %s",
									caller.who, target, baseline.Code, cutBody(baseline.Body.String()), refusal.Name())
							}
						} else if want := max(drive.status, http.StatusOK); baseline.Code != want {
							t.Errorf("%s, %s: current-source owner arm answered %d %s, want %d", caller.who, target, baseline.Code, cutBody(baseline.Body.String()), want)
							continue
						}
						if difference := allPublicDifference(request, baseline, drive.volatile); difference != "" {
							t.Errorf("%s: %s", caller.who, difference)
						}
					}
				})
			}
			if compared == 0 {
				t.Fatal("the server mounts no GET row with a drive")
			}
			for index, caller := range callers {
				asOwner[index].Require(t, state.name+", "+caller.who+", on the owner's server", login)
				asRequest[index].Require(t, state.name+", "+caller.who, state.role)
			}
			t.Logf("%s, compared all %d GET rows for current-source owner/request RLS parity; this is not an earlier-source compatibility oracle", state.name, compared)
		})
	}
}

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
		return fmt.Sprintf("the request store's answer, but for [%s], differs from the current-source owner arm's in %d members (request store first):\n  %s", strings.Join(left, "; "), len(differences), strings.Join(differences, "\n  "))
	case len(volatile) == 0:
		return fmt.Sprintf("the two bodies hold the same JSON in other bytes:\n%s\nand\n%s", cutBody(got.Body.String()), cutBody(want.Body.String()))
	}
	return ""
}
