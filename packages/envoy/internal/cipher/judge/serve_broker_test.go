package judge

import (
	"context"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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
