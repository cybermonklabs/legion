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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	onTheClaimsStore(r.sup, st, keep)
	const issue, tree = "LEGION-209", "LEGION-208"
	parent := tree
	records := record.NewStore()
	putOutboxIssue(t, st.Pool(), records, runningRoot(tree, phase.Implementing))
	putOutboxIssue(t, st.Pool(), records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: tree, Title: "child", Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"})
	life, err := st.OpenTreeLifecycle(ctx, "legion", tree, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	token := mustClaimToken(t, issue, claim.RoleTester)
	putOverClaim(t, st, st.Pool(), supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: claim.RoleTester,
		TreeEpoch: life.Epoch, Generation: 1, Session: "ses-fixed", SessionFile: "/sessions/fixed.jsonl",
		Failure: "fixed failure", FailureCause: supervise.CauseDied})
	loadOverMachine(t, r.sup, token)
	requireOverMachines(t, r.sup, keep)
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
		t.Fatalf("%s did not reach the over claim: %s", tc.name, response.Body.String())
	}
	stored, found, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !found {
		t.Fatalf("read the claim after %s: found=%t err=%v", tc.name, found, err)
	}
	result := operatorParityResult{status: response.Code, body: response.Body.String(), log: logs.String(), state: stored.State,
		session: stored.Session, sessionFile: stored.SessionFile, failure: stored.Failure, pending: stored.Pending}
	if p := stored.Pending; p != nil {
		result = withoutMintedPending(t, result, *p)
	}
	gateOnce.Do(func() { close(gate) })
	if machine, ok := r.sup.Machine(token); ok {
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	}
	return result
}

// withoutMintedPending is result with the id and the queue time of the task the request queued,
// pending, left out of its stored task, its body and its log. Each run mints both afresh (a
// deliver's queued task), so the runs compare every other field of the task, and the body and the
// log with the id read as one placeholder and the body's queue time of the task as another.
func withoutMintedPending(t *testing.T, result operatorParityResult, pending supervise.Delivery) operatorParityResult {
	t.Helper()
	const mintedID, mintedAt = "<the pending task's id>", "<the pending task's queue time>"
	kept := pending
	kept.ID, kept.QueuedAt = "", time.Time{}
	result.pending = &kept
	var body any
	if err := json.Unmarshal([]byte(result.body), &body); err == nil {
		withoutMintedPendingFields(body, mintedID, mintedAt)
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the answer's body again: %v", err)
		}
		result.body = string(encoded)
	}
	if pending.ID != "" {
		result.body = strings.ReplaceAll(result.body, pending.ID, mintedID)
		result.log = strings.ReplaceAll(result.log, pending.ID, mintedID)
	}
	return result
}

// withoutMintedPendingFields sets the id and queuedAt of every object named pending within value,
// where it holds them, to mintedID and mintedAt.
func withoutMintedPendingFields(value any, mintedID, mintedAt string) {
	switch v := value.(type) {
	case map[string]any:
		for key, field := range v {
			if pending, ok := field.(map[string]any); ok && key == "pending" {
				if _, held := pending["id"]; held {
					pending["id"] = mintedID
				}
				if _, held := pending["queuedAt"]; held {
					pending["queuedAt"] = mintedAt
				}
			}
			withoutMintedPendingFields(field, mintedID, mintedAt)
		}
	case []any:
		for _, item := range v {
			withoutMintedPendingFields(item, mintedID, mintedAt)
		}
	}
}

// Each of the operator's requests on one claim answers an over claim (queued, its issue done) the
// same, logs the same and leaves the same stored claim whether the daemon still holds the claim's
// machine or has evicted it. The operator's suspend, resume and forget-session are not asked: this
// daemon answers them 410 ROUTE_REMOVED without reading the body or the claim
// (removedSuspensionRoute). A deliver queues the task on the claim in both runs, each under an id
// and a queue time of its own, which the runs do not compare (withoutMintedPending): each run holds
// the pending task "fixed task", and every other field of it is compared.
func TestOperatorRequestsMatchBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, tc := range []operatorParityCase{
		{name: "stop"},
		{name: "deliver", body: api.DeliverRequest{Task: "fixed task"}},
		{name: "retry"}, {name: "compact"}, {name: "release-names"}, {name: "close"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retained := runOperatorParity(t, true, tc)
			evicted := runOperatorParity(t, false, tc)
			if tc.name == "deliver" {
				for name, run := range map[string]operatorParityResult{"retained": retained, "evicted": evicted} {
					if run.pending == nil || run.pending.Task != "fixed task" {
						t.Errorf("the deliver to the %s claim holds the pending task %+v, want \"fixed task\"", name, run.pending)
					}
				}
			}
			if !reflect.DeepEqual(retained, evicted) {
				t.Errorf("%s differs after eviction:\nretained: %s\nevicted:  %s", tc.name, fmt.Sprintf("%+v", retained), fmt.Sprintf("%+v", evicted))
			}
		})
	}
}
