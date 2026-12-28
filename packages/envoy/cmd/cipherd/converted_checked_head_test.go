//go:build multiprocess

package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/testwait"
)

// conversionRows is what a conversion writes, as counts, and the head it moves.
type conversionRows struct {
	head                                int64
	revisions, conversions, activations int
}

func (c *crashFleet) rows(t *testing.T) conversionRows {
	t.Helper()
	return conversionRows{
		head:        c.f.head(t).revision,
		revisions:   c.f.count(t, `select count(*) from policy_revisions`),
		conversions: c.f.count(t, `select count(*) from policy_conversions`),
		activations: c.f.count(t, `select count(*) from policy_activations`),
	}
}

// staysAt fails unless the database holds before still and both serving processes go on deciding.
func (c *crashFleet) staysAt(t *testing.T, before conversionRows, when string) {
	t.Helper()
	if now := c.rows(t); now != before {
		t.Fatalf("%s the database holds %+v; want %+v still", when, now, before)
	}
	c.ask(t, c.oldA, c.loginA, crashPlain).granted(t, "an ask at one address "+when)
	c.ask(t, c.oldB, c.loginB, crashPlain).granted(t, "an ask at the other address "+when)
}

// refuses waits until each serving process has refused the published request, saying why.
func (c *crashFleet) refuses(t *testing.T, before conversionRows, why string) {
	t.Helper()
	for _, p := range []*fleetProcess{c.oldA, c.oldB} {
		testwait.Until(t, fmt.Sprintf("the broker at %s to refuse the request, saying %q", p.Addr, why), func() (string, bool) {
			if now := c.rows(t); now != before {
				t.Fatalf("the request that is to be refused, saying %q, moved the database from %+v to %+v", why, before, now)
			}
			log := p.Log()
			return log, slices.ContainsFunc(recordsWith(log, policyActivationRefusedMessage, map[string]any{"request_id": c.next.request.ID}), func(record map[string]any) bool {
				said, _ := record["error"].(string)
				return strings.Contains(said, why)
			})
		})
	}
	c.staysAt(t, before, "once the request was refused")
}

// receipt is what policy-activation answers of the published request file.
func (c *crashFleet) receipt(t *testing.T) (code int, stdout, stderr string) {
	t.Helper()
	return runBinary(t, c.f.binary, []string{"BROKER_DATABASE_URL=" + c.f.databaseURL}, policyActivationCommand, "--"+policyActivationRequestFileFlag, c.next.file)
}

// TestAConversionCommitsOnlyOverTheHeadItWasChecked: two brokers hold a generation that converts the
// policy store. A third that is given that generation as its own converts nothing by starting. A request
// that names no checked head is refused. A request whose head has moved since its check is refused too,
// though both brokers have prepared the generation again over the new head. Each time nothing is written
// and both go on deciding. The request made again over the head commits once, under the same id.
func TestAConversionCommitsOnlyOverTheHeadItWasChecked(t *testing.T) {
	t.Parallel()
	c := newCrashFleet(t)
	checked, before := headUnder(t, c.f.databaseURL).Checked(), c.rows(t)

	alone := c.f.launchAt(t, fleetPublicURL, crashProfilesAt(t, 2))
	alone.AwaitRecord(t, activationWaitMessage, nil)
	c.staysAt(t, before, "beside a process that starts with the converting generation")
	alone.stop(t)

	c.next.write(t, c.next.request)
	c.refuses(t, before, "holds no checked_head")

	c.f.write(t, append(slices.Clone(c.secrets), fleetSecret{name: "CRASH_LATER", owner: ada, tier: policy.TierAgent, value: "crash-later-value"})...)
	committer := c.f.serving(t, c.f.launchAt(t, fleetPublicURL, crashProfilesAt(t, 1)), fleetPublicURL)
	moved := c.f.awaitMove(t, checked.Revision)
	// It holds no candidate, so an activation would wait for it.
	committer.stop(t)
	before = c.rows(t)
	stale := c.next.request
	stale.CheckedHead = checked
	c.next.write(t, stale)
	c.refuses(t, before, "checked over "+checked.String())
	if code, stdout, stderr := c.receipt(t); code != 1 || stdout != "" || !strings.Contains(stderr, "no broker will commit request "+stale.ID) || !strings.Contains(stderr, checked.String()) {
		t.Errorf("policy-activation of the refused request = exit %d, %s%s; want 1, saying that no broker will commit it and that it was checked over %s", code, stdout, stderr, checked)
	}

	c.next.publish(t)
	activated := c.f.awaitMove(t, moved)
	for _, p := range []*fleetProcess{c.oldA, c.oldB} {
		adopted(t, p, activated)
		c.ask(t, p, c.f.login(t, p, ada), crashRead).granted(t, "a request that the converted policy permits, at "+p.Addr)
	}
	if now, want := c.rows(t), (conversionRows{head: activated, revisions: before.revisions + 1, conversions: 1, activations: 1}); now != want {
		t.Errorf("the conversion checked again left %+v; want %+v", now, want)
	}
	if code, stdout, stderr := c.receipt(t); code != 0 || !strings.Contains(stdout, `"checked_head":{"revision":"`+strconv.FormatInt(moved, 10)+`"`) {
		t.Errorf("policy-activation of the committed request = exit %d, %s%s; want 0 with revision %d as the checked head", code, stdout, stderr, moved)
	}
}
