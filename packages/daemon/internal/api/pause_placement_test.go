package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
