package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	pauseAtPodUID  = "c3a9e2d4-5b1f-4e8a-9d70-6f2b8e4a1c95"
	pauseAtPodAddr = "10.1.24.7"
)

func pausePodClaims() []supervise.Claim {
	return append(podClaims(pauseContract-1),
		claimInPod("legion-legion-legion-211-planner", pauseAtPodUID, pauseContract),
		claimInPod("legion-legion-legion-211-implementer", pauseAtPodUID, pauseContract))
}

func (h *pauseHarness) placePodCallers() {
	h.t.Helper()
	pods := map[netip.Addr]string{
		netip.MustParseAddr(statePodAddr):   statePodUID,
		netip.MustParseAddr(pauseAtPodAddr): pauseAtPodUID,
	}
	options := h.pauseOptions(h.svc)
	options.Supervisor = podSupervisor{testSupervisor: h.supervisor, claims: pausePodClaims()}
	options.ReleaseRecords = h.store
	options.CallerPod = func(addr netip.Addr) (runtime.CallerPod, bool) {
		pod, inPod := pods[addr]
		return runtime.CallerPod{UID: pod, Issue: statePodIssue}, inPod
	}
	h.handler = NewServer("127.0.0.1", 8437, options).Handler
}

type pausePlacedCaller struct {
	name   string
	remote string
	stated int
	served bool
}

func pausePlacedCallers() []pausePlacedCaller {
	return []pausePlacedCaller{
		{name: "a pod whose plugin is the contract before pauseContract", remote: statePodAddr + ":41000"},
		{name: "a pod whose plugin is at pauseContract", remote: pauseAtPodAddr + ":41000", served: true},
		{name: "a caller in no pod stating this daemon's contract", remote: "192.0.2.1:41000", stated: DaemonAPIVersion(), served: true},
	}
}

func askedAs(t *testing.T, handler http.Handler, caller pausePlacedCaller, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the request body: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(encoded))
	request.RemoteAddr = caller.remote
	if caller.stated > 0 {
		request.Header.Set(pluginContractHeader, strconv.Itoa(caller.stated))
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func pauseRefusalServed(t *testing.T, recorder *httptest.ResponseRecorder, target, code string) map[string]json.RawMessage {
	t.Helper()
	encoded := bytes.Clone(recorder.Body.Bytes())
	refusalServed(t, recorder, target, http.StatusConflict, code)
	return keysOf(t, encoded)
}

// A held wake's resume carries `pause`, the key pauseContract added to the release records, which
// the reader of a plugin below that contract does not name. placedByPod places the records'
// caller by its pod, so a pod whose plugin is the contract before is served the resume without
// the key, while a pod at the contract and a caller stating this daemon's contract are served the
// pause that held the wake. Were placedByPod to answer false for the records, the route would
// serve every caller that states no contract this daemon's own body, the key with it.
func TestTheReleaseRecordsPlaceACallerThatStatesNoContractByItsPod(t *testing.T) {
	h := newPauseHarness(t, pauseCapable())
	h.placePodCallers()
	token, bootToken := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(bootToken, "ses_implementer")
	began := beganPause(t, h.pauseOK(operatorPauseRoute, OperatorPauseRequest{Reason: "a provider outage"}, bearer))

	var resumeID int64
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var (
			taken bool
			err   error
		)
		resumeID, taken, err = store.RecordPodWakeTx(ctx, tx, store.PodResume{
			Project: testProject, Issue: "LEGION-209", Role: "tester", Claim: "legion-legion-legion-209-tester", Kind: "delivery",
			At: pauseStartsAt.Add(10 * time.Minute), Pause: began.ID,
		})
		if err == nil && !taken {
			t.Error("the held wake was not taken")
		}
		return err
	}); err != nil {
		t.Fatalf("record the held wake: %v", err)
	}
	since := pauseStartsAt.Add(-time.Minute)
	records, err := h.store.PodReleaseRecords(h.ctx, testProject, since)
	if err != nil {
		t.Fatalf("read the release records: %v", err)
	}
	held := false
	for _, resume := range records.Resumes {
		held = held || (resume.ID == resumeID && resume.Pause == began.ID)
	}
	if !held {
		t.Fatalf("the store's records hold no resume %d of pause %d; this test proves nothing: %+v", resumeID, began.ID, records.Resumes)
	}

	for _, caller := range pausePlacedCallers() {
		t.Run(caller.name, func(t *testing.T) {
			recorder := askedAs(t, h.handler, caller, releaseRecordsRoute, readRecords(token, registered.Secret, since.Format(time.RFC3339)))
			if recorder.Code != http.StatusOK {
				t.Fatalf("release-records = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			var body struct {
				Resumes []map[string]json.RawMessage `json:"resumes"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode the records %s: %v", recorder.Body, err)
			}
			var resume map[string]json.RawMessage
			for _, served := range body.Resumes {
				if string(served["id"]) == strconv.FormatInt(resumeID, 10) {
					resume = served
				}
			}
			if resume == nil {
				t.Fatalf("the records serve no resume %d: %s", resumeID, recorder.Body)
			}
			heldBy, carried := resume["pause"]
			if carried != caller.served {
				t.Fatalf("the held resume carries `pause` = %t, want %t: %s", carried, caller.served, recorder.Body)
			}
			if caller.served && string(heldBy) != strconv.FormatInt(began.ID, 10) {
				t.Fatalf("the held resume's pause = %s, want %d", heldBy, began.ID)
			}
		})
	}
}

// A pause refused for the daemon's configuration (here the idle release turned off, on the
// kubernetes runtime whose callers are pods) names the setting in `setting`, a key
// pauseContract added to a refusal. placedByPod places the caller of a PauseFailure by its pod,
// so the controller's plugin in a pod below that contract is served the plain Failure, its `code`
// and `error` alone, while a pod at the contract and a caller stating this daemon's contract are
// served the setting. Were placedByPod to answer false for it, the writer would serve every
// caller that states no contract the setting.
func TestAPauseUnavailableRefusalPlacesACallerThatStatesNoContractByItsPod(t *testing.T) {
	offIdle := pauseCapable()
	offIdle.Runtime.Kubernetes.IdleRelease.IdleMinutes = 0
	h := newPauseHarness(t, offIdle)
	h.placePodCallers()
	grant := h.controllerSession()

	for _, caller := range pausePlacedCallers() {
		t.Run(caller.name, func(t *testing.T) {
			recorder := askedAs(t, h.handler, caller, controllerPauseRoute, ProjectPauseRequest{GrantID: grant, Reason: "a provider outage"})
			body := pauseRefusalServed(t, recorder, controllerPauseRoute, pause.CodeUnavailable)
			if !caller.served {
				assertKeys(t, "the refusal served below pauseContract", body, []string{"code", "error"})
				return
			}
			assertKeys(t, "the refusal served at pauseContract", body, []string{"code", "error", "setting"})
			var setting string
			if err := json.Unmarshal(body["setting"], &setting); err != nil || setting != string(pause.SettingIdleReleaseOff) {
				t.Fatalf("the refusal's setting = %s (%v), want %q", body["setting"], err, pause.SettingIdleReleaseOff)
			}
		})
	}
	if n := h.pauseCount(); n != 0 {
		t.Fatalf("the refused pauses recorded %d", n)
	}
}

// While the project is paused, the controller's compaction of a worker's claim is refused
// PROJECT_PAUSED naming the standing pause in `pause`, a key pauseContract added to a refusal
// (refusedWhilePaused). placedByPod places the caller of a PauseFailure by its pod, so the
// controller's plugin in a pod below that contract is served the plain Failure, its `code` and
// `error` alone, while a pod at the contract and a caller stating this daemon's contract are
// served the pause. Were placedByPod to answer false for it, the writer would serve every caller
// that states no contract the pause.
func TestAProjectPausedRefusalPlacesACallerThatStatesNoContractByItsPod(t *testing.T) {
	h := newPauseHarness(t, pauseCapable())
	h.placePodCallers()
	grant := h.controllerSession()
	implementer, _ := h.launch("LEGION-208", claim.RoleImplementer)
	h.ready(implementer, "ses_implementer", 1)
	began := beganPause(t, h.pauseOK(operatorPauseRoute, OperatorPauseRequest{Reason: "a provider outage"}, bearer))

	for _, caller := range pausePlacedCallers() {
		t.Run(caller.name, func(t *testing.T) {
			const compactRoute = "/legion/v1/claims/compact"
			recorder := askedAs(t, h.handler, caller, compactRoute,
				ClaimRequest{GrantID: grant, Issue: "LEGION-208", Role: string(claim.RoleImplementer)})
			body := pauseRefusalServed(t, recorder, compactRoute, projectPaused)
			if !caller.served {
				assertKeys(t, "the refusal served below pauseContract", body, []string{"code", "error"})
				return
			}
			assertKeys(t, "the refusal served at pauseContract", body, []string{"code", "error", "pause"})
			var standing PauseView
			if err := json.Unmarshal(body["pause"], &standing); err != nil || standing.ID != began.ID {
				t.Fatalf("the refusal's pause = %s (%v), want pause %d", body["pause"], err, began.ID)
			}
		})
	}
	if _, open := h.svc.Paused(); !open {
		t.Fatal("the pause ended under the refused compactions")
	}
}
