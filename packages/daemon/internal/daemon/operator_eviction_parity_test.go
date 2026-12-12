package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type operatorParityCase struct {
	name string
	body any
}

type operatorParityResult struct {
	status      int
	body        string
	log         string
	state       supervise.ClaimState
	session     string
	sessionFile string
	failure     string
	pending     *supervise.Delivery
}

func runOperatorParity(t *testing.T, keep bool, tc operatorParityCase) operatorParityResult {
	t.Helper()
	ctx := context.Background()
	st := testpg.CloneStore(t, "legion_operator_parity")
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.keepRetiredMachines = keep
	const issue, tree = "LEGION-209", "LEGION-208"
	life, err := st.OpenTreeLifecycle(ctx, "legion", tree, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	token := mustClaimToken(t, issue, claim.RoleTester)
	c := supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: claim.RoleTester,
		TreeEpoch: life.Epoch, Generation: 1, State: supervise.StateRetired, Session: "ses-fixed", SessionFile: "/sessions/fixed.jsonl",
		Failure: "fixed failure", FailureCause: supervise.CauseDied}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	_, release, found, err := r.sup.MachineOf(ctx, token)
	if err != nil || !found || release == nil {
		t.Fatalf("load retired claim: found=%t err=%v", found, err)
	}
	release()
	want := 0
	if keep {
		want = 1
	}
	if got := r.sup.count(); got != want {
		t.Fatalf("retention=%t: supervisor holds %d machines, want %d", keep, got, want)
	}
	gate := make(chan struct{})
	var gateOnce sync.Once
	r.rt.HoldResume(func() { <-gate })
	defer gateOnce.Do(func() { close(gate) })
	var logs testlog.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
		if attr.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return attr
	}}))
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: r.sup, Project: "legion", DispatchProject: "LEGION",
		OperatorToken: "operator", Trees: st, Releaser: r.rt, Log: log, Now: func() time.Time { return time.Unix(100, 0).UTC() }})
	var body string
	if tc.body != nil {
		encoded, err := json.Marshal(tc.body)
		if err != nil {
			t.Fatal(err)
		}
		body = string(encoded)
	}
	req := httptest.NewRequest(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+tc.name, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer operator")
	response := httptest.NewRecorder()
	server.Handler.ServeHTTP(response, req)
	if response.Code == http.StatusNotFound {
		t.Fatalf("%s did not reach the retired claim: %s", tc.name, response.Body.String())
	}
	stored, found, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !found {
		t.Fatalf("read the claim after %s: found=%t err=%v", tc.name, found, err)
	}
	result := operatorParityResult{status: response.Code, body: response.Body.String(), log: logs.String(), state: stored.State,
		session: stored.Session, sessionFile: stored.SessionFile, failure: stored.Failure, pending: stored.Pending}
	gateOnce.Do(func() { close(gate) })
	if machine, ok := r.sup.Machine(token); ok {
		machine.Wait()
	}
	return result
}

func TestOperatorRequestsMatchBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, tc := range []operatorParityCase{
		{name: "stop"}, {name: "suspend"}, {name: "resume"},
		{name: "deliver", body: api.DeliverRequest{Task: "fixed task"}},
		{name: "retry"}, {name: "forget-session", body: api.ForgetSessionRequest{Session: "ses-fixed"}},
		{name: "compact"}, {name: "release-names"}, {name: "close"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retained := runOperatorParity(t, true, tc)
			evicted := runOperatorParity(t, false, tc)
			if !reflect.DeepEqual(retained, evicted) {
				t.Errorf("%s differs after eviction:\nretained: %s\nevicted:  %s", tc.name, fmt.Sprintf("%+v", retained), fmt.Sprintf("%+v", evicted))
			}
		})
	}
}
