//go:build testhooks

package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	listedWritesOwner = "bob"
	listedDaemon      = "the project's Legion daemon"
)

var listedCallers = map[string]func(*compatibilityWorld, *testing.T, []string, string) tourCaller{
	"a session's token": func(world *compatibilityWorld, t *testing.T, projects []string, session string) tourCaller {
		t.Helper()
		caller := newBrokerCaller(t)
		answer := liveNamedToken(caller.jkt)
		answer.Projects, answer.Session = projects, session
		token := "a-listed-writer-" + uuid.NewString()
		world.tour.brokerSays(token, answer)
		return tourCaller{Token: token, Broker: caller}
	},
	listedDaemon: func(world *compatibilityWorld, t *testing.T, projects []string, _ string) tourCaller {
		t.Helper()
		caller := newBrokerCaller(t)
		token := "a-listed-daemon-" + uuid.NewString()
		world.tour.brokerSays(token, liveDaemonTokenOf(caller.jkt, projects[0]))
		return tourCaller{Token: token, Broker: caller}
	},
	"a token of the person's sessions": func(world *compatibilityWorld, t *testing.T, projects []string, _ string) tourCaller {
		t.Helper()
		return tourBearer(world.mintListedToken(t, brokerTestPerson, projects))
	},
}

func listedFirstPlanDrives(tour *routeTour) []compatibilityDrive {
	var drives []compatibilityDrive
	for _, route := range tour.served.routes() {
		if route.Method != http.MethodPut || !strings.HasSuffix(route.Pattern, "/issues/{key}/plans/{id}") {
			continue
		}
		drives = append(drives, compatibilityDrive{route: route, name: route.Method + " " + route.Pattern + ": a first plan of tasks", status: http.StatusOK,
			setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				return tourRequest{Path: map[string]string{"key": issue.Key, "id": uuid.NewString()}, As: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As,
					Body: map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}}}}
			}})
	}
	return drives
}

const (
	listedWriteParts  = 6
	listedWritePrefix = "TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart"
)

var listedWritesTaken = []string{
	"PATCH /api/v1/issues/{key}", "PATCH /api/v2/issues/{key}",
	"POST /api/v1/issues/{key}/asks", "POST /api/v2/issues/{key}/asks",
	"POST /api/v1/issues/{key}/claim", "PUT /api/v2/issues/{key}/claim",
	"POST /api/v1/issues/{key}/messages", "POST /api/v2/issues/{key}/messages",
	"POST /api/v1/issues/{key}/results", "POST /api/v2/issues/{key}/results",
	"POST /api/v1/issues/{key}/status-writes", "POST /api/v2/issues/{key}/status-writes",
	"POST /api/v2/issues/{key}/tasks/{task}/take",
	"PUT /api/v1/issues/{key}/plans/{id}: a first plan of tasks", "PUT /api/v2/issues/{key}/plans/{id}: a first plan of tasks",
	"PUT /api/v2/issues/{key}/role-holder-session-set: the set it holds, in another order", "PUT /api/v2/issues/{key}/role-holder-set",
	"PUT /api/v2/issues/{key}/runs/{run}/reports",
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart1(t *testing.T) {
	requireListedWrites(t, 0)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart2(t *testing.T) {
	requireListedWrites(t, 1)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart3(t *testing.T) {
	requireListedWrites(t, 2)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart4(t *testing.T) {
	requireListedWrites(t, 3)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart5(t *testing.T) {
	requireListedWrites(t, 4)
}

func TestAListedCredentialWritesAPrivateProjectAsOnTheOwnersPoolPart6(t *testing.T) {
	requireListedWrites(t, 5)
}

func requireListedWrites(t *testing.T, part int) {
	t.Helper()
	if want := listedWritePrefix + strconv.Itoa(part+1); t.Name() != want {
		t.Fatalf("%s runs the drives of %s", t.Name(), want)
	}
	t.Parallel()
	worlds := []*compatibilityWorld{newCompatibilityWorld(t, false), newCompatibilityWorld(t, true)}
	answered := map[string]*httptest.ResponseRecorder{}
	for at, drive := range listedDrives(t, worlds[0].tour) {
		if (at+1)%listedWriteParts != part {
			continue
		}
		for _, kind := range slices.Sorted(maps.Keys(listedCallers)) {
			t.Run(drive.name+" by "+kind, func(t *testing.T) {
				answers, own := sendListedWrite(t, worlds, drive, kind)
				if own && kind != "a session's token" {
					return
				}
				for attempt, what := range []string{"first", "repeated", "repeated after its key expired"} {
					t.Run(what, func(t *testing.T) {
						requireCompatibleAnswer(t, drive.route, answers[0][attempt], answers[1][attempt])
					})
				}
				if best := answered[drive.name]; best == nil || answers[0][0].Code < best.Code {
					answered[drive.name] = answers[0][0]
				}
			})
		}
	}
	var refused []string
	for name, answer := range answered {
		if answer.Code >= http.StatusBadRequest {
			if slices.Contains(listedWritesTaken, name) {
				t.Errorf("%s is refused on both pools, so its comparison shows nothing: %d %s", name, answer.Code, answer.Body)
			}
			refused = append(refused, fmt.Sprintf("%d %s: %.200s", answer.Code, name, strings.TrimSpace(answer.Body.String())))
		}
	}
	slices.Sort(refused)
	taken := len(answered) - len(refused)
	t.Logf("%d writes taken with a project private to %s that a credential of %s lists, %d refused:\n%s",
		taken, listedWritesOwner, brokerTestPerson, len(refused), strings.Join(refused, "\n"))
	if taken == 0 {
		t.Error(fmt.Sprintf("no write of a %s project was taken, so the comparison shows nothing", model.ProjectPrivate))
	}
}

func listedDrives(t *testing.T, tour *routeTour) []compatibilityDrive {
	t.Helper()
	families := compatibilityDrives(t)
	families["issues"] = append(families["issues"], listedFirstPlanDrives(tour)...)
	order := []string{"issues", "artifacts", "asks", "comments", "messages", "projects", "agents", "me", "other"}
	if known := slices.Sorted(maps.Keys(families)); !slices.Equal(known, slices.Sorted(slices.Values(order))) {
		t.Fatalf("the write families are %v, and the listed writes send %v", known, order)
	}
	var drives []compatibilityDrive
	named := map[string]int{}
	for _, family := range order {
		for _, drive := range families[family] {
			drives, named[drive.name] = append(drives, drive), named[drive.name]+1
		}
	}
	for _, name := range listedWritesTaken {
		if named[name] != 1 {
			t.Errorf("%d writes are named %q, want one that must be taken", named[name], name)
		}
	}
	return drives
}

func writingSession(t *testing.T, sent tourRequest) string {
	t.Helper()
	var actor model.Actor
	if upload, ok := sent.Body.(tourUpload); ok {
		if err := json.Unmarshal([]byte(upload.Fields["actor"]), &actor); err != nil {
			t.Fatalf("read the upload's session: %v", err)
		}
	} else if named, ok := compatibilityBody(t, sent.Body)["actor"].(map[string]any); ok && named["kind"] == "session" {
		actor.ID, _ = named["id"].(string)
	}
	return cmp.Or(actor.ID, sent.Path["session_id"], brokerTestSession)
}

func sendListedWrite(t *testing.T, worlds []*compatibilityWorld, drive compatibilityDrive, kind string) (answers [2][3]*httptest.ResponseRecorder, own bool) {
	t.Helper()
	for index, world := range worlds {
		before := world.projects(t, false)
		sent := drive.setup(t, world.tour)
		targets := slices.DeleteFunc(world.projects(t, false), func(project string) bool { return slices.Contains(before, project) })
		if len(targets) == 0 || len(targets) > maxTokenProjects {
			targets = []string{compatibilityAdmitted}
		}
		if own = sent.As.Broker != nil; !own {
			original, acts := sent.As, world.callers["shared-agent"]
			if kind == listedDaemon {
				acts = listedCallers[kind](world, t, targets, "")
			}
			sent = compatibilitySessionRequest(t, world.tour, drive.route, sent, acts)
			world.prepareSessionDrive(t, drive, &sent, original, "as-the-drive")
			if kind == listedDaemon {
				sent.As = acts
			} else {
				sent.As = listedCallers[kind](world, t, targets, writingSession(t, sent))
			}
		}
		world.server.awaitWork(t)
		for _, project := range targets {
			makeProjectPrivateTo(t, world.tour.database, world.tour.served.deps.Events, project, listedWritesOwner)
		}
		key := uuid.NewString()
		for attempt := range answers[index] {
			if attempt == 2 {
				seedExec(t, world.tour.database, "let the request's key expire", `delete from request_keys`)
			}
			answers[index][attempt] = world.server.serve(t, world.tour.request(t, drive.route, sent, key))
			world.server.awaitWork(t)
		}
		for _, project := range targets {
			giveProjectBackToTheReader(t, world.tour.database, world.tour.served.deps.Events, project)
		}
	}
	return answers, own
}
