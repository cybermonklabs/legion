//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func (r *sidesRig) fourActs(t *testing.T, holder, sender, role, when string) {
	t.Helper()
	requireStatus(t, r.claimRole(t, holder, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": role}), http.StatusOK, "a claim "+when)
	requireStatus(t, r.call(t, http.MethodGet, sender, "/v1/roles/"+role, ""), http.StatusOK, "a lookup "+when)
	requireStatus(t, r.publish(t, sender, sidesOther, role, id.New()), http.StatusOK, "a send "+when)
	requireStatus(t, r.claimRole(t, holder, "/v1/interests/unsubscribe", map[string]any{
		"session_id": sidesHolder, "topics": []string{contracts.RoleTopicPrefix + role}, "client_instance_id": "epoch-1",
	}), http.StatusOK, "a release "+when)
	if held := r.claimAtListener(t, role).HolderSessionID; held != "" {
		t.Errorf("after a release %s the claim names %q", when, held)
	}
}

func TestASendAClaimAReleaseAndALookupWorkThroughAMinuteOfSilenceOnAHubWithoutARoleService(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	through, hang := silent(t, url, groupStores)
	rig := &sidesRig{privateRig: newPrivateRigWith(t, privateRigOptions{url: through}), serviceLogs: &logtest.Buffer{}}
	rig.url, rig.admin = url, testnats.Connect(t, url)
	clk := clocktest.New(time.Now())
	rig.followSidesOn(t, clk)
	holder, sender := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	hang(true)
	for since, began := time.Duration(0), clk.Now(); since < time.Minute && !t.Failed(); since = clk.Now().Sub(began) {
		rig.fourActs(t, holder, sender, sidesRole, fmt.Sprintf("%s into the silence", since))
		for next := clk.Now().Add(8 * time.Second); clk.Now().Before(next); {
			rig.timePasses(clk)
			clk.AwaitArmed(t, "the listener to note each look that has ended, and to wait again", len(roleKeys))
		}
	}
	if tried := rig.triedAgain(); len(tried) != 0 {
		t.Errorf("calls heard \"try again\": %v", tried)
	}
	if t.Failed() {
		t.Log(fmt.Sprintf("%+v", rig.deps.sides.now()))
	}
}
