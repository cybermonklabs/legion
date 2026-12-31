package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	statePodUID  = "7f0c2f9a-6a4b-4f2e-9a1c-2f0d5a3b7e11"
	statePodAddr = "10.1.24.6"
)

func stateServer(t *testing.T, state State, claims []supervise.Claim) http.Handler {
	t.Helper()
	return NewServer("127.0.0.1", 8437, stateOptions(state, claims)).Handler
}

func stateOptions(state State, claims []supervise.Claim) Options {
	return Options{
		Steps: config.DesignGateRootIssues.Steps(), OperatorToken: testOperatorToken,
		State: fakeSource{state: state, claims: claims}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
	}
}

func asked(t *testing.T, handler http.Handler, remote, target string, contract int) *httptest.ResponseRecorder {
	t.Helper()
	request := operatorRead(target)
	request.RemoteAddr = remote
	if contract > 0 {
		request.Header.Set(pluginContractHeader, strconv.Itoa(contract))
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func stateAsked(t *testing.T, handler http.Handler, remote string) []byte {
	t.Helper()
	return stateStating(t, handler, remote, 0)
}

func stateFrom(t *testing.T, state State, remote string, claims []supervise.Claim) []byte {
	t.Helper()
	return stateAsked(t, stateServer(t, state, claims), remote)
}

func podClaims(contract int) []supervise.Claim {
	return []supervise.Claim{
		claimInPod("legion-legion-legion-208-planner", statePodUID, contract),
		claimInPod("legion-legion-legion-208-implementer", statePodUID, contract),
		claimInPod("legion-legion-legion-210-planner", "4b8e1d60-3c92-4f7a-ae15-8d0c2b5f6a34", DaemonAPIVersion()),
	}
}

func claimInPod(token claim.Token, pod string, contract int) supervise.Claim {
	return supervise.Claim{Token: token, State: supervise.StateReady, PluginContract: contract, Locator: &runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: pod + "/1",
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-legion-208", PodUID: pod, Container: "roles", Generation: 1},
	}}
}

func wakesServed(t *testing.T, body []byte) (wakes []map[string]any, carried bool) {
	t.Helper()
	var state struct {
		WakesWaiting json.RawMessage `json:"wakesWaiting"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	if state.WakesWaiting == nil {
		return nil, false
	}
	if err := json.Unmarshal(state.WakesWaiting, &wakes); err != nil {
		t.Fatalf("decode wakesWaiting %s: %v", state.WakesWaiting, err)
	}
	return wakes, true
}

func claimsToRefreshServed(t *testing.T, body []byte) (count int, carried bool) {
	t.Helper()
	var state map[string]json.RawMessage
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	raw, carried := state[ClaimsToRefreshField]
	if !carried {
		return 0, false
	}
	if err := json.Unmarshal(raw, &count); err != nil {
		t.Fatalf("decode %s %s: %v", ClaimsToRefreshField, raw, err)
	}
	return count, true
}

func claimViews(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	var state struct {
		Issues map[string]struct {
			Architect map[string]any `json:"architect"`
			Workers   map[string]struct {
				Claim map[string]any `json:"claim"`
			} `json:"workers"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	var views []map[string]any
	for _, issue := range state.Issues {
		if issue.Architect != nil {
			views = append(views, issue.Architect)
		}
		for _, worker := range issue.Workers {
			views = append(views, worker.Claim)
		}
	}
	return views
}

func stripCachesSources(served map[string]any) {
	for _, row := range served["capabilities"].([]any) {
		if row := row.(map[string]any); row["source"] == cachesSource {
			delete(row, "source")
		}
	}
}

func withoutCachesSources(t *testing.T, body []byte) []byte {
	t.Helper()
	var served map[string]any
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	stripCachesSources(served)
	encoded, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the state %s without its caches' source: %v", body, err)
	}
	return encoded
}

// populatedWithClaimsLeft is the populated fixture's state with claims left to the stale-plugin lane.
// No claim of the fixture owes its process work it has not taken, so the lane counts none of them;
// the count here lets a test see that each caller is served the lane's number, and not only a 0.
func populatedWithClaimsLeft(t *testing.T) State {
	t.Helper()
	state := withGoldenProjectRelease(populatedState(t))
	state.ClaimsToRefresh = 6
	return state
}

// If this test fails because it is brittle, delete it.
func TestTheStateRouteServesAPodItsPluginContractsClaimViews(t *testing.T) {
	t.Parallel()
	full := stateFrom(t, populatedWithClaimsLeft(t), "192.0.2.1:41000", podClaims(ServingFloor))
	fullWakes, fullCarried := wakesServed(t, full)
	fullCalls, _ := stepsServed(t, full)
	fullCount, fullCounted := claimsToRefreshServed(t, full)
	if !strings.Contains(string(full), `"updateRound"`) || !strings.Contains(string(full), `"updateHead"`) ||
		len(fullCalls) == 0 || !fullCarried || len(fullWakes) == 0 || !fullCounted || fullCount == 0 {
		t.Fatalf("the fixture's state %s carries no update round, no step record, no waiting wake or no claim left to refresh; this test proves nothing", full)
	}

	for _, tc := range []struct {
		name   string
		remote string
		claims []supervise.Claim
	}{
		{name: "a pod at the first contract whose builds state it", remote: statePodAddr + ":41000", claims: podClaims(shapedAnswersContract)},
		{name: "a pod at the project release entry's contract", remote: statePodAddr + ":41000", claims: podClaims(entryNumber(projectReleaseContract))},
		{name: "a pod whose claims record no contract", remote: statePodAddr + ":41000", claims: podClaims(0)},
		{name: "a caller in no pod", remote: "192.0.2.1:41000", claims: podClaims(ServingFloor)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := stateFrom(t, populatedWithClaimsLeft(t), tc.remote, tc.claims)

			wakes, carried := wakesServed(t, body)
			if !carried {
				t.Errorf("the state %s carries no `wakesWaiting` key, want it, empty as much as filled", body)
			}
			if len(wakes) != len(fullWakes) {
				t.Errorf("the state %s names %d of the wakes the pacing holds, want the fixture's %d", body, len(wakes), len(fullWakes))
			}
			count, counted := claimsToRefreshServed(t, body)
			if !counted {
				t.Errorf("the state %s carries no `%s` key, want it, 0 as much as a number", body, ClaimsToRefreshField)
			}
			if count != fullCount {
				t.Errorf("the state %s says the lane has %d claims left, want the fixture's %d", body, count, fullCount)
			}
			if withoutLowestContract(t, body) != withoutLowestContract(t, full) {
				t.Fatalf("state = %s, want the daemon's own body, %s", body, full)
			}
		})
	}
}

func withoutLowestContract(t *testing.T, body []byte) string {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	delete(decoded, "lowestPluginContract")
	delete(decoded, "contract")
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("encode the state: %v", err)
	}
	return string(encoded)
}

func repositoriesServed(t *testing.T, body []byte) ([]string, json.RawMessage) {
	t.Helper()
	block := keysOf(t, body)["repositories"]
	return slices.Sorted(maps.Keys(keysOf(t, block))), block
}

func sameJSON(t *testing.T, got []byte, want any) bool {
	t.Helper()
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("encode %+v: %v", want, err)
	}
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("decode %s: %v", got, err)
	}
	if err := json.Unmarshal(encoded, &wantValue); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	return reflect.DeepEqual(gotValue, wantValue)
}

func populatedRepositoriesAt152(t *testing.T) repositoriesAt152 {
	t.Helper()
	block := populatedState(t).Repositories
	entry := func(repo string) LiveRepositoryView {
		for _, live := range block.Live {
			if live.Repo == repo {
				return live
			}
		}
		t.Fatalf("the fixture's repositories %+v name no %s; this test proves nothing", block.Live, repo)
		return LiveRepositoryView{}
	}
	both := AppInstallationsView{Implement: true, Review: true}
	return repositoriesAt152{
		Owners: []string{"acme", "cybermonklabs", "zeta"},
		Mapped: []servedRepositoryAt152{
			{Repo: "acme/widgets", Apps: &both, Cache: entry("acme/widgets").Cache},
			{Repo: "cybermonklabs/legion", Apps: &both},
			{Repo: "zeta/tools", Apps: &both, Cache: entry("zeta/tools").Cache},
		},
		Refused: []refusedRepositoryAt152{
			{Repo: "acme/gadgets", Reason: "the review App is not installed on acme/gadgets", Apps: &AppInstallationsView{Implement: true}},
			{Repo: "zeta/archive", Reason: entry("zeta/archive").ReadError},
		},
		WithoutWebhookApp: block.WithoutWebhookApp,
		Caches:            block.Caches,
	}
}

func TestTheRepositoriesBlockIsNarrowedBelowItsContract(t *testing.T) {
	t.Parallel()
	full := populatedState(t).Repositories
	if len(full.Live) == 0 || len(full.Caches) == 0 {
		t.Fatalf("the fixture's repositories %+v name no live repository or no cache; this test proves nothing", full)
	}
	narrowed := populatedRepositoriesAt152(t)
	if len(narrowed.Mapped) == 0 || len(narrowed.Refused) == 0 || len(narrowed.WithoutWebhookApp) == 0 {
		t.Fatalf("the fixture's repositories %+v leave one of contract 152's lists empty; this test proves nothing", full)
	}

	for _, tc := range []struct {
		name   string
		remote string
		claims []supervise.Claim
		stated int
		live   bool
	}{
		{name: "a pod whose plugin is the contract before this one", remote: statePodAddr + ":41000", claims: podClaims(repositoriesLiveContract - 1), stated: repositoriesLiveContract - 1},
		{name: "a caller in no pod stating the contract before this one", remote: "192.0.2.1:41000", claims: podClaims(DaemonAPIVersion()), stated: repositoriesLiveContract - 1},
		{name: "a pod at this contract", remote: statePodAddr + ":41000", claims: podClaims(repositoriesLiveContract), stated: repositoriesLiveContract, live: true},
		{name: "a pod whose claims record no contract", remote: statePodAddr + ":41000", claims: podClaims(0), live: true},
		{name: "a caller in no pod", remote: "192.0.2.1:41000", claims: podClaims(repositoriesLiveContract - 1), live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys, block := repositoriesServed(t, stateStating(t, stateServer(t, populatedState(t), tc.claims), tc.remote, tc.stated))
			if !tc.live {
				if want := []string{"caches", "mapped", "owners", "refused", "withoutWebhookApp"}; !slices.Equal(keys, want) {
					t.Fatalf("the repositories block %s carries the keys %q, want contract 152's %q", block, keys, want)
				}
				if !sameJSON(t, block, narrowed) {
					t.Fatalf("the repositories block %s, want contract 152's shape of the fixture's entries, %+v", block, narrowed)
				}
				return
			}
			if want := []string{"caches", "live", "withoutWebhookApp"}; !slices.Equal(keys, want) {
				t.Fatalf("the repositories block %s carries the keys %q, want %q", block, keys, want)
			}
			if !sameJSON(t, block, full) {
				t.Fatalf("the repositories block %s, want the fixture's %+v", block, full)
			}
		})
	}

	t.Run("each refused entry says why, and an entry both Apps are installed on is mapped", func(t *testing.T) {
		state := populatedState(t)
		state.Repositories = RepositoriesView{Live: []LiveRepositoryView{
			{Repo: "acme/fresh"},
			{Repo: "acme/stale", ReadError: "the name and default branch of acme/stale could not be read: GitHub answered 502", Apps: &AppInstallationsView{Implement: true, Review: true}},
			{Repo: "sjawhar/moved", ServedAs: "cybermonklabs/moved", Apps: &AppInstallationsView{}},
			{Repo: "zeta/gone", ReadError: "GitHub answered 404 for zeta/gone", Apps: &AppInstallationsView{Review: true}},
		}}
		server := stateServer(t, state, podClaims(repositoriesLiveContract-1))
		_, block := repositoriesServed(t, stateStating(t, server, statePodAddr+":41000", repositoriesLiveContract-1))
		want := repositoriesAt152{
			Owners: []string{"acme"},
			Mapped: []servedRepositoryAt152{{Repo: "acme/stale", Apps: &AppInstallationsView{Implement: true, Review: true}}},
			Refused: []refusedRepositoryAt152{
				{Repo: "acme/fresh", Reason: "GitHub has not answered for it yet"},
				{Repo: "sjawhar/moved", Reason: "the implement and review Apps are not installed on cybermonklabs/moved", Apps: &AppInstallationsView{}},
				{Repo: "zeta/gone", Reason: "GitHub answered 404 for zeta/gone", Apps: &AppInstallationsView{Review: true}},
			},
			WithoutWebhookApp: []WebhookAppGapView{},
			Caches:            []CacheView{},
		}
		if !sameJSON(t, block, want) {
			t.Fatalf("the repositories block %s, want %+v", block, want)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestTheStateServedToAPodBeforeTheRepositoriesContractLeavesTheNextCallersStateWhole(t *testing.T) {
	t.Parallel()
	handler := stateServer(t, populatedState(t), podClaims(repositoriesLiveContract-1))

	behind := stateStating(t, handler, statePodAddr+":41000", repositoriesLiveContract-1)
	operator := stateAsked(t, handler, "192.0.2.1:41000")

	if keys, block := repositoriesServed(t, behind); slices.Contains(keys, "live") {
		t.Fatalf("the pod before the contract was served the repositories %s, want contract 152's shape", block)
	}
	if keys, block := repositoriesServed(t, operator); !slices.Equal(keys, []string{"caches", "live", "withoutWebhookApp"}) || !sameJSON(t, block, populatedState(t).Repositories) {
		t.Fatalf("the operator after it was served the repositories %s, want the entries the source answered", block)
	}
}
