package judge

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestServeCommitsAGrantThroughTheBroker: serve and cipherd together over real HTTP (brokerRig):
// cipherd holds a request for the judge; serve's poll reads it from the real held answer, the run
// makes its checks on the answer's facts, reads the issue from Dispatch (a stand-in), reads the
// record again, asks the model (a stand-in that grants, naming the request's issue) about the key
// the admitted-keys file names, and posts its verdict, which cipherd commits: the request is
// granted, with its grant, its request.granted row and one request.judged row saying granted, and
// is in no held answer since. Serve logs "judge serving" and returns nil once stopped.
func TestServeCommitsAGrantThroughTheBroker(t *testing.T) {
	var records logtest.Recorder
	logtest.SetDefault(t, &records)
	st := storetest.Open(t)
	local := memory.New(policytest.Judged(policytest.Secret(testSecret, testApprover, policy.TierHuman, "deel-v1"), 900, testGuidance))
	cur := policytest.BoundCurrent(t, local, st)
	rig := newBrokerRig(t, st, local, cur)
	_, requestID := rig.hold(t, testSecret, "Running the broker's own tests for "+testIssue, 600)

	dispatch, model := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason))
	opts := testOptions(t, dispatch, model, newBroker())
	opts.Broker, opts.Admitted = rig.client, admittedOf(cur.Get())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runner := New(ctx, opts)
	served := make(chan error, 1)
	go func() { served <- runner.Serve(ctx) }()

	w := testwait.Until(t, "cipherd to commit the judge's grant", func() (written, bool) {
		w := rig.written(t, requestID)
		return w, w.state == "granted"
	})
	cancel()
	if err := testwait.Receive(t, "serve to return once stopped", served); err != nil {
		t.Errorf("Serve = %v; want nil once stopped", err)
	}
	if w.grants != 1 || w.decisions != 1 || len(w.judged) != 1 || w.judged[0] != requests.JudgedGranted {
		t.Errorf("the request is %+v; want granted, with one grant, one decision row and one request.judged row saying granted", w)
	}
	if held, err := rig.client.Held(t.Context(), ""); err != nil || len(held.Records) != 0 {
		t.Errorf("the held answer after the grant is %+v, %v; want no record", held.Records, err)
	}
	if model.asked() != 1 {
		t.Errorf("the model got %d calls; want one", model.asked())
	}
	serving := false
	for _, r := range records.Records() {
		serving = serving || (r.Message == "judge serving" && r.Level == slog.LevelInfo)
	}
	if !serving {
		t.Errorf("serve logged no \"judge serving\" line")
	}
}

// TestTheIssueCheckReadsTheCredentialsProjects: the issue check holds the reason's issue to the
// projects the held answer says the requester's credential names (wire.JudgeHeldRecord.Projects),
// the projects cipherd reads of the credential (requests.Machine.credentialProjects) and never of
// the key. The projects cipherd answers for a pod whose account an operator's entry maps to the
// issue's project let the request reach the model; a credential that names no project hands it to
// its person at the issue check, project, with no model call. And on a real cipherd (brokerRig),
// whose held answer is the broker's own, a key tagged dispatch-project with the issue's project
// and an untagged key get the same answer from one credential: both granted from a session
// naming that project, and both handed over at the issue check from a session naming none.
func TestTheIssueCheckReadsTheCredentialsProjects(t *testing.T) {
	for _, c := range []struct {
		name     string
		projects []string
		granted  bool
	}{
		{"a pod's mapped project passes", []string{testProject}, true},
		{"a credential that names no project fails", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, broker := newDispatch(t, "in_progress", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
			broker.projects = c.projects
			New(t.Context(), testOptions(t, dispatch, model, broker)).consider(t.Context(), broker.request(pending()))
			if !c.granted {
				requireIssueHandOver(t, broker, model, wire.IssueProject)
				return
			}
			if granted, _ := broker.rows(); len(granted) != 1 || model.asked() != 1 {
				t.Fatalf("the run posted %d grants after %d model calls; want the model's one grant", len(granted), model.asked())
			}
		})
	}

	t.Run("a key tagged dispatch-project and an untagged key get the same answer", func(t *testing.T) {
		const tagged = "TEAM_JUDGE_KEY"
		st := storetest.Open(t)
		team := policytest.Judged(policytest.Secret(tagged, testApprover, policy.TierHuman, "team-v1"), 900, testGuidance)
		team.Tags[policy.TagProject] = testProject
		local := memory.New(policytest.Judged(policytest.Secret(testSecret, testApprover, policy.TierHuman, "deel-v1"), 900, testGuidance), team)
		loader := policytest.Loader(local)
		loader.Configuration.ProjectChecks = true
		cur := policytest.Bound(t, loader, st, nil)
		if refused := cur.Get().Refused; len(refused) != 0 {
			t.Fatalf("the loader refused %+v; want both keys served", refused)
		}
		rig := newBrokerRig(t, st, local, cur)
		access := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{testProject: {Visibility: "public"}}, map[string]string{testApprover: "full"})
		rig.machine.Projects = projectaccess.New(access.URL, access.Account, nil)
		for _, from := range []struct {
			name     string
			projects []string
			want     string
		}{
			{"a session naming the issue's project", []string{testProject}, requests.JudgedGranted},
			{"a session naming none", []string{}, requests.JudgedHandedOver},
		} {
			t.Run(from.name, func(t *testing.T) {
				for _, key := range []string{testSecret, tagged} {
					recordID, requestID := rig.holdFrom(t, key, "Running the broker's own tests for "+testIssue, 600, from.projects)
					held, err := rig.client.Record(t.Context(), recordID)
					if err != nil {
						t.Fatalf("the held answer of %s: %v", key, err)
					}
					if !slices.Equal(held.Projects, from.projects) {
						t.Errorf("the held answer of %s names the projects %v; want the session's own %v", key, held.Projects, from.projects)
					}
					dispatch, model := newDispatch(t, "in_progress", testSpec), newModel(t, verdictReply(Grant, grantReason))
					opts := testOptions(t, dispatch, model, newBroker())
					opts.Broker, opts.Admitted = rig.client, admittedOf(cur.Get())
					New(t.Context(), opts).consider(t.Context(), newRequest(held))
					w := rig.written(t, requestID)
					if len(w.judged) != 1 || w.judged[0] != from.want {
						t.Fatalf("the request for %s left the request.judged rows %v (state %s); want one saying %s", key, w.judged, w.state, from.want)
					}
					if from.want == requests.JudgedGranted {
						continue
					}
					if model.asked() != 0 {
						t.Errorf("the model got %d calls for %s; want none", model.asked(), key)
					}
					var check, detail string
					if err := st.Pool.QueryRow(t.Context(), `select c->>'check', c->>'detail' from audit, jsonb_array_elements(detail->'checks') c
						where request_id = $1 and kind = 'request.judged' and not (c->>'passed')::boolean`, requestID).Scan(&check, &detail); err != nil {
						t.Fatalf("read the failed check of %s's request.judged row: %v", key, err)
					}
					if check != checkIssue || !strings.HasPrefix(detail, wire.IssueProject+": ") {
						t.Errorf("the request.judged row of %s names the failed check %q, %q; want %q, %q", key, check, detail, checkIssue, wire.IssueProject+": …")
					}
				}
			})
		}
	})
}
