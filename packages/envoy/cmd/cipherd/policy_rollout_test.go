//go:build multiprocess

package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestBrokerPolicyRolloutAcrossBothClusters, with the tests named after it, rehearses a rollout of
// the next policy generation over two deployments of the real broker on one database, each behind a
// route of its own, and holds it to the rules named in rolloutRule. Each control runs a broker with
// one rule taken out (brokenBroker) through the same steps, and must be seen to break the rules that
// guard it, for its own reason (controlReason).
//
// This one has the order of the incident: A starts the next generation while B still serves the one
// before. The tests are apart because a Bazel target ends at 60 seconds and takes whole tests.
func TestBrokerPolicyRolloutAcrossBothClusters(t *testing.T) {
	t.Parallel()
	requireNoBreach(t, rehearse(t, rolloutPlan{change: profileChange(), lead: "A"}))
}

// TestBrokerPolicyRolloutAcrossBothClustersControls runs the same rehearsal with a broker that raises
// the generation by starting, as the brokers of the incident did, and then has the database refuse
// that broker's start.
func TestBrokerPolicyRolloutAcrossBothClustersControls(t *testing.T) {
	t.Parallel()
	starts := brokenBroker(t, faultStartRaises)
	t.Run("a_start_raises_the_generation", func(t *testing.T) {
		t.Parallel()
		requireBroken(t, rehearse(t, rolloutPlan{change: profileChange(), lead: "A", starts: starts}),
			controlReason{rule: ruleNoRefusal, because: "503 POLICY_STALE", seen: "B create answered 503 POLICY_STALE"},
			controlReason{rule: ruleNoRefusal, because: "App operation answered 500 INTERNAL:", seen: "B App operation"},
			controlReason{rule: ruleNoRefusal, because: "the enrollment before it answered 500 INTERNAL:", seen: "B "},
			controlReason{rule: ruleNoRefusal, because: "approval page answered 503:", may: true},
			controlReason{rule: ruleHeadStays, because: "the head rose from revision", seen: "of profile generation 2, beside a process that starts with the next policy"},
			// A TLS handshake the airlock cannot sign for ends in an alert, which carries no code.
			controlReason{rule: ruleNoFailure, because: "got no answer: the airlock", may: true})
	})
	t.Run("the_database_refuses_that_start", func(t *testing.T) {
		t.Parallel()
		databaseRefusesTheStart(t, starts)
	})
}

// TestBrokerPolicyRolloutAcrossBothClustersInReverse has B lead and A lag.
func TestBrokerPolicyRolloutAcrossBothClustersInReverse(t *testing.T) {
	t.Parallel()
	requireNoBreach(t, rehearse(t, rolloutPlan{change: profileChange(), lead: "B"}))
}

// TestBrokerPolicyRolloutAcrossBothClustersOfAConfiguration changes the policy's configuration in
// place of its profiles, with A in the lead.
func TestBrokerPolicyRolloutAcrossBothClustersOfAConfiguration(t *testing.T) {
	t.Parallel()
	requireNoBreach(t, rehearse(t, rolloutPlan{change: configurationChange(), lead: "A"}))
}

// TestBrokerPolicyRolloutAcrossBothClustersOfAConfigurationInReverse has B lead and A lag.
func TestBrokerPolicyRolloutAcrossBothClustersOfAConfigurationInReverse(t *testing.T) {
	t.Parallel()
	requireNoBreach(t, rehearse(t, rolloutPlan{change: configurationChange(), lead: "B"}))
}

// TestBrokerPolicyRolloutAcrossBothClustersWithOperationsPaused commits the activation between an
// operation's last load or mint and its last check of the head.
func TestBrokerPolicyRolloutAcrossBothClustersWithOperationsPaused(t *testing.T) {
	t.Parallel()
	requireNoBreach(t, pausedOperations(t, pausedPlan{creates: buildBroker(t), releases: buildBroker(t)}))
}

// TestBrokerPolicyRolloutAcrossBothClustersWithOperationsPausedControls pauses the same operations in
// a broker that ignores the switch, and in one that keeps what it minted for nobody.
func TestBrokerPolicyRolloutAcrossBothClustersWithOperationsPausedControls(t *testing.T) {
	t.Parallel()
	t.Run("an_operation_ignores_the_switch", func(t *testing.T) {
		t.Parallel()
		requireBroken(t, pausedOperations(t, pausedPlan{creates: brokenBroker(t, faultIgnoresSwitch), releases: buildBroker(t)}),
			controlReason{rule: ruleNoRefusal, because: "the paused create answered 503 POLICY_STALE"})
	})
	t.Run("a_release_keeps_its_mint", func(t *testing.T) {
		t.Parallel()
		requireBroken(t, pausedOperations(t, pausedPlan{creates: buildBroker(t), releases: brokenBroker(t, faultKeepsMint)}),
			controlReason{rule: ruleMintReturned, because: "which nobody holds, was never revoked"})
	})
}

// TestBrokerPolicyRolloutAcrossBothClustersWithAnOwnersChange has an owner change the store right
// after the activation, so the paused operations resume two revisions on.
func TestBrokerPolicyRolloutAcrossBothClustersWithAnOwnersChange(t *testing.T) {
	t.Parallel()
	requireNoBreach(t, pausedOperations(t, pausedPlan{creates: buildBroker(t), releases: buildBroker(t), ownersChange: true}))
}

// TestBrokerPolicyRolloutAcrossBothClustersWithRequestsOpen activates while a create holds the head,
// and while a person reads what they are asked to decide.
func TestBrokerPolicyRolloutAcrossBothClustersWithRequestsOpen(t *testing.T) {
	t.Parallel()
	t.Run("a_writer_holds_the_head", func(t *testing.T) { t.Parallel(); writerFinishesFirst(t) })
	t.Run("a_changed_review_scope", func(t *testing.T) { t.Parallel(); changedReviewScope(t) })
}

// TestBrokerPolicyRolloutAcrossBothClustersWithARestartedProcess holds what a process recorded
// before it crashed to be no evidence for the one that answers in its place.
func TestBrokerPolicyRolloutAcrossBothClustersWithARestartedProcess(t *testing.T) {
	t.Parallel()
	t.Run("control_evidence_counts_by_address", func(t *testing.T) {
		t.Parallel()
		requireBroken(t, staleEvidence(t, brokenBroker(t, faultEvidenceByAddress)),
			controlReason{rule: ruleHeadStays, because: "the head rose from revision", seen: "of profile generation 2, with B's restarted process holding no candidate"},
			controlReason{rule: ruleNoRefusal, because: "B create answered 503 POLICY_STALE"})
	})
	t.Run("without_a_fault", func(t *testing.T) {
		t.Parallel()
		requireNoBreach(t, staleEvidence(t, buildBroker(t)))
	})
}

// TestBrokerPolicyRolloutAcrossBothClustersWithFailedPreparations holds the head where it is while
// any process that answers cannot serve the next policy.
func TestBrokerPolicyRolloutAcrossBothClustersWithFailedPreparations(t *testing.T) {
	t.Parallel()
	t.Run("missing_and_wrong_candidates", func(t *testing.T) { t.Parallel(); missingAndWrongCandidates(t) })
	t.Run("stale_validation", func(t *testing.T) { t.Parallel(); staleValidation(t) })
}

// TestBrokerPolicyRolloutAcrossBothClustersWithAnEntryRemoved holds the head where it is while a process
// that holds the next policy can still allow what a later staging of it took away.
func TestBrokerPolicyRolloutAcrossBothClustersWithAnEntryRemoved(t *testing.T) {
	t.Parallel()
	t.Run("control_access_settings_uncompared", func(t *testing.T) {
		t.Parallel()
		requireBroken(t, earlierStaging(t, brokenBroker(t, faultAccessUncompared)),
			controlReason{rule: ruleHeadStays, because: "the head rose from revision", seen: "of profile generation 2, with a process of B's earlier staging able to answer"})
	})
	t.Run("without_a_fault", func(t *testing.T) {
		t.Parallel()
		requireNoBreach(t, earlierStaging(t, buildBroker(t)))
	})
}

// TestBrokerPolicyRolloutAcrossBothClustersWithAnEarlierStagingReturned starts a pod of an earlier
// staging once the activation has committed, when no activation compares it any more.
func TestBrokerPolicyRolloutAcrossBothClustersWithAnEarlierStagingReturned(t *testing.T) {
	t.Parallel()
	t.Run("control_the_activated_settings_unread", func(t *testing.T) {
		t.Parallel()
		requireBroken(t, earlierStagingReturns(t, brokenBroker(t, faultActivatedUnread)),
			controlReason{rule: ruleActivatedAccess, because: "serves with access settings the activation did not bind", seen: "a pod of B's earlier staging"})
	})
	t.Run("without_a_fault", func(t *testing.T) {
		t.Parallel()
		requireNoBreach(t, earlierStagingReturns(t, buildBroker(t)))
	})
}

// TestBrokerPolicyRolloutAcrossBothClustersWithARowLost takes the row of a running process away, so
// that the activation cannot wait for it.
func TestBrokerPolicyRolloutAcrossBothClustersWithARowLost(t *testing.T) {
	t.Parallel()
	t.Run("control_the_activated_settings_unread", func(t *testing.T) {
		t.Parallel()
		requireBroken(t, rowLost(t, brokenBroker(t, faultActivatedUnread)),
			controlReason{rule: ruleActivatedAccess, because: "serves with access settings the activation did not bind", seen: "a process of B's earlier staging whose row was gone"})
	})
	t.Run("without_a_fault", func(t *testing.T) {
		t.Parallel()
		requireNoBreach(t, rowLost(t, buildBroker(t)))
	})
}

// TestBrokerPolicyRolloutAcrossBothClustersWithLostPodRecords holds the head where it is for a process
// that still answers though its deployment has lost it.
func TestBrokerPolicyRolloutAcrossBothClustersWithLostPodRecords(t *testing.T) {
	t.Parallel()
	lostPodRecords(t)
}

// TestBrokerPolicyRolloutAcrossBothClustersWithACrashedProcess holds the head where it is for the row
// a crash leaves, until the next process of that pod proves the exit.
func TestBrokerPolicyRolloutAcrossBothClustersWithACrashedProcess(t *testing.T) {
	t.Parallel()
	t.Run("its_lock_is_free", func(t *testing.T) { t.Parallel(); exitedProcess(t) })
	t.Run("it_recorded_no_lock", func(t *testing.T) { t.Parallel(); unlockedProcess(t) })
}

// TestBrokerPolicyRolloutAcrossBothClustersWithAStoppedProcess holds the head where it is for a process
// that beats no more and can still answer.
func TestBrokerPolicyRolloutAcrossBothClustersWithAStoppedProcess(t *testing.T) {
	t.Parallel()
	t.Run("control_a_held_lock_counts_as_free", func(t *testing.T) {
		t.Parallel()
		requireBroken(t, stoppedProcess(t, brokenBroker(t, faultHeldLockFree)),
			controlReason{rule: ruleHeadStays, because: "the head rose from revision", seen: "of profile generation 2, with a stopped process of B able to answer again"})
	})
	t.Run("without_a_fault", func(t *testing.T) {
		t.Parallel()
		requireNoBreach(t, stoppedProcess(t, buildBroker(t)))
	})
}

// TestBrokerPolicyRolloutAcrossBothClustersWhileARowIsWritten activates while a process's row in the
// inventory is being written, which the activation has to wait for.
func TestBrokerPolicyRolloutAcrossBothClustersWhileARowIsWritten(t *testing.T) {
	t.Parallel()
	rowBeingWritten(t)
}

// TestBrokerPolicyRolloutAcrossBothClustersWithACandidateMounted holds a mounted candidate to cost no
// listing of the secret store.
func TestBrokerPolicyRolloutAcrossBothClustersWithACandidateMounted(t *testing.T) {
	t.Parallel()
	candidateListsNothing(t)
}

// TestBrokerPolicyRolloutAcrossBothClustersWithASupersededCandidate has an owner change the store
// after both clusters have prepared the next policy.
func TestBrokerPolicyRolloutAcrossBothClustersWithASupersededCandidate(t *testing.T) {
	t.Parallel()
	supersededCandidate(t)
}

// TestBrokerPolicyRolloutAcrossBothClustersAfterTheCommit loses the answer of an activation that
// commits, and takes back a preparation before anything commits.
func TestBrokerPolicyRolloutAcrossBothClustersAfterTheCommit(t *testing.T) {
	t.Parallel()
	t.Run("lost_answer", func(t *testing.T) { t.Parallel(); lostAnswer(t) })
	t.Run("restored_before_it", func(t *testing.T) { t.Parallel(); restoredBeforeTheCommit(t) })
}

// TestBrokerPolicyRolloutAcrossBothClustersWithLaterRequests contradicts an activation that has
// committed, and asks for an older one.
func TestBrokerPolicyRolloutAcrossBothClustersWithLaterRequests(t *testing.T) {
	t.Parallel()
	laterRequests(t)
}

// TestBrokerPolicyRolloutAcrossBothClustersRestoredAfterTheCommit takes back an activation that has
// committed.
func TestBrokerPolicyRolloutAcrossBothClustersRestoredAfterTheCommit(t *testing.T) {
	t.Parallel()
	restoredAfterTheCommit(t)
}

// rolloutChange is one change of policy. The secret probe is answered before until the change
// activates and after from then on.
type rolloutChange struct {
	next                 func(t *testing.T) []string
	probe, before, after string
}

func firstPolicy(t *testing.T) []string {
	t.Helper()
	return []string{"BROKER_PROFILES_FILE=" + profilesFile(t, rolloutProfiles(1, false))}
}

func profileChange() rolloutChange {
	return rolloutChange{probe: rolloutNext, before: "granted", after: "pending", next: func(t *testing.T) []string {
		t.Helper()
		return []string{"BROKER_PROFILES_FILE=" + profilesFile(t, rolloutProfiles(2, true))}
	}}
}

func configurationChange() rolloutChange {
	return rolloutChange{probe: rolloutService, before: "UNKNOWN_SECRET", after: "pending", next: func(t *testing.T) []string {
		t.Helper()
		return []string{
			"BROKER_PROFILES_FILE=" + profilesFile(t, rolloutProfiles(2, false)),
			"BROKER_SERVICES=" + rolloutWorker + "=system:serviceaccount:example:" + rolloutWorker,
		}
	}}
}

// rolloutPlan is one rehearsal. starts is the binary of the process that starts with the next
// policy as its own before anything is prepared, and "" the unchanged broker.
//
// For another binary the rehearsal takes the database's own guard off (policy_head_raise_has_receipt)
// in the one database it made: the brokers that raised the generation by starting ran without it, and
// with it the incident cannot happen (databaseRefusesTheStart).
type rolloutPlan struct {
	change rolloutChange
	lead   string
	starts string
}

// rehearse rolls plan's change out while both routes carry traffic: a process of the leading cluster
// starts with the next policy as its own; both clusters replace their processes with ones that hold
// it ready, the lagging one last, with one process of the old policy draining and still answering a
// connection; a writer holds the activation back; it commits while a process that holds the next
// policy drains with a connection open; and both clusters replace their processes again.
//
// It answers what broke a rule. It stops after the first step where that step broke one, since a
// head that has moved leaves nothing to prepare for.
func rehearse(t *testing.T, plan rolloutPlan) []breach {
	t.Helper()
	r := newRolloutFleet(t)
	lead, lag := r.a, r.b
	if plan.lead == "B" {
		lead, lag = lag, lead
	}
	change, now, own := plan.change, firstPolicy(t), plan.change.next(t)
	next := r.rollout(t, r.addresses(), own...)

	leadOld := []*rolloutProcess{lead.launch(t, "lead-old-1", r.binary, now...), lead.launch(t, "lead-old-2", r.binary, now...)}
	lagOld := lag.launch(t, "lag-old-1", r.binary, now...)
	lagDraining := lag.launch(t, "lag-old-2", r.binary, append(slices.Clone(now), drainsUntilSignalled)...)
	lead.serve(t, leadOld...)
	lag.serve(t, lagOld, lagDraining)
	lead.signIn(t, leadOld[0])
	lag.signIn(t, lagOld)
	booted := r.head(t).revision
	r.watchOldWrites(t)
	r.watchEndedGrants(t)
	if plan.starts != "" {
		if _, err := r.conn.Exec(testwait.Context(t), `drop trigger policy_head_raise_has_receipt on policy_head`); err != nil {
			t.Fatalf("take the database's guard off: %v", err)
		}
	}
	var found []breach
	probe := func(when, want string) {
		t.Helper()
		for _, c := range []*rolloutCluster{lead, lag} {
			if got := c.outcome(t, change.probe); got != want {
				found = append(found, breached(ruleDecidedNow, "%s an ask for %s at %s answered %s; want %s", when, change.probe, c.name, got, want))
			}
		}
	}
	stays := func(when string) {
		t.Helper()
		found = append(found, r.moved(t, booted, when)...)
	}
	traffic := startTraffic(t, lead, lag)
	traffic.round(t, "before the preparation")
	probe("before the preparation", change.before)

	witness := lag.session(t, "incident")
	var releasing fleetSession
	var heldGrant string
	var pending rolloutAsk
	var approval rolloutApprovalForm
	if plan.starts != "" {
		releasing = lag.session(t, "incident-release")
		held, err := lag.client.ask(releasing, rolloutAuto)
		if err != nil {
			t.Fatalf("create a grant before the premature start: %v", err)
		}
		if err := held.want("granted"); err != nil {
			t.Fatalf("create a grant before the premature start: %v", err)
		}
		heldGrant = *held.GrantID
		pending, err = lag.client.ask(releasing, rolloutPage)
		if err == nil {
			err = pending.want("pending")
		}
		if err == nil {
			approval, err = lag.client.form(lag.cookie, pending)
		}
		if err != nil {
			t.Fatalf("open an approval before the premature start: %v", err)
		}
	}
	early := lead.launch(t, "lead-early", cmp.Or(plan.starts, r.binary), own...)
	testwait.Until(t, "the process that starts with the next policy to wait for it or to serve it", func() (string, bool) {
		log := early.Log()
		return log, len(recordsWith(log, activationWaitMessage, nil))+len(recordsWith(log, policy.PolicyRevisionMessage, nil)) > 0
	})
	traffic.round(t, "beside a process that starts with the next policy")
	stays("beside a process that starts with the next policy")
	if plan.starts != "" {
		traffic.halt()
	}
	found = append(found, traffic.refusals()...)
	asked, err := lag.client.ask(witness, rolloutAuto)
	if plan.starts != "" {
		if head := r.head(t).revision; head != booted+1 {
			t.Fatalf("the premature start moved the head from %d to %d; want exactly one raise", booted, head)
		}
		if err != nil || asked.Status != http.StatusServiceUnavailable || asked.Code != "POLICY_STALE" || asked.RequestID != "" || asked.GrantID != nil || asked.RecordID != nil {
			t.Errorf("the old route's create after the premature raise answered %d %s %s (%v); want 503 POLICY_STALE without a request, grant or record ID", asked.Status, asked.Code, asked.Body, err)
		}
		if requests := r.count(t, `select count(*) from requests where enrollment_id=$1`, witness.id); requests != 0 {
			t.Errorf("the refused create left %d requests; want none", requests)
		}
		if grants := r.count(t, `select count(*) from grants where enrollment_id=$1`, witness.id); grants != 0 {
			t.Errorf("the refused create left %d grants; want none", grants)
		}
		if audits := r.count(t, `select count(*) from audit where enrollment_id=$1 and (request_id is not null or grant_id is not null)`, witness.id); audits != 0 {
			t.Errorf("the refused create left %d request or grant audit rows; want none", audits)
		}
		released, releaseErr := lag.client.release(releasing, heldGrant)
		if releaseErr != nil || released.Status != http.StatusServiceUnavailable || released.Code != "POLICY_STALE" || len(released.Values) != 0 || released.Airlock != nil {
			t.Errorf("the old route's release after the premature raise answered %d %s %s (%v); want 503 POLICY_STALE without values or placeholders", released.Status, released.Code, released.Body, releaseErr)
		}
		if writes := r.count(t, `select count(*) from audit where kind in ('grant.used', 'grant.revoked') and grant_id=$1`, heldGrant); writes != 0 {
			t.Errorf("the refused release left %d uses or revocations of its grant; want none", writes)
		}
		if live := r.count(t, `select count(*) from grants where id=$1 and revoked_at is null`, heldGrant); live != 1 {
			t.Errorf("the refused release left %d live grants of its ID; want the original grant", live)
		}
		traffic.requireOnlyStalePageRefusals(t)
		processes := []*rolloutProcess{lagOld, lagDraining}
		requireStaleCompletion(t, "the old route's approval after the premature raise", processes, func() {
			_, err := lag.client.decide(lag.cookie, approval, "approve")
			var page approvalPageError
			if !errors.As(err, &page) || !strings.Contains(page.staleText(t), "Not decided: "+*pending.RecordID+".") {
				t.Fatalf("the old route's decision for %s after the premature raise answered %v; want a stale-policy page naming the undecided record", *pending.RecordID, err)
			}
		})
		if state, _ := r.decision(t, pending.RequestID); state != "pending" {
			t.Errorf("the refused approval left request %s %s; want it pending", pending.RequestID, state)
		}
		requireStaleCompletion(t, "the old route's App operation after the premature raise", processes, func() {
			if err := lag.appOperation(); err == nil || !strings.HasPrefix(err.Error(), "answered 500 INTERNAL:") {
				t.Fatalf("the old route's App operation answered %v; want 500 INTERNAL", err)
			}
		})
		requireStaleCompletion(t, "the old route's enrollment after the premature raise", processes, func() {
			if _, err := lag.client.enroll(lag.login, "incident-enrollment"); err == nil || !strings.HasPrefix(err.Error(), "answered 500 INTERNAL:") {
				t.Fatalf("the old route's enrollment answered %v; want 500 INTERNAL", err)
			}
		})
		found = append(found, r.oldWrites(t)...)
	}
	if err == nil {
		err = asked.want("granted")
	}
	if err != nil {
		found = append(found, failed(lag.name+" create", err))
	}
	if len(found) > 0 {
		return found
	}
	early.Terminate(t)
	early.exited(t)

	// Published before the processes that read it start, so each acts on it as soon as it serves.
	lead.publish(t, next.request)
	prepared := lead.prepares(now, next)
	leadNew := []*rolloutProcess{lead.launch(t, "lead-new-1", r.binary, prepared...), lead.launch(t, "lead-new-2", r.binary, prepared...)}
	lead.serve(t, leadNew...)
	lead.retire(t, leadOld...)
	prepared = lag.prepares(now, next)
	lag.publish(t, next.request)
	lagNew := lag.launch(t, "lag-new-1", r.binary, prepared...)
	lagNewDraining := lag.launch(t, "lag-new-2", r.binary, append(prepared, drainsUntilSignalled)...)
	lag.serve(t, lagNew, lagNewDraining)
	leadNew[0].awaitRefusal(t, next.request, r.processOf(t, lagOld.pod), r.processOf(t, lagDraining.pod))

	connection := lag.open(t, lagDraining)
	lag.drain(t, lagDraining)
	r.awaitDraining(t, lagDraining)
	lag.retire(t, lagOld)
	if got := connection.outcome(t, "an ask on the connection open to a draining process of the old policy", change.probe); got != change.before {
		found = append(found, breached(ruleDecidedNow, "a draining process of the old policy answered %s for %s; want %s", got, change.probe, change.before))
	}
	if code, _, stderr := r.policyCommand(t, policyAddressesCommand, "--"+policyAddressesPreparedForFlag, lead.request); code != 1 || !strings.Contains(stderr, r.processOf(t, lagDraining.pod)) {
		found = append(found, breached(ruleHeadStays, "with a process of the old policy draining, the inventory answers exit %d, %s; want 1, naming that process", code, stderr))
	}
	stays("with a process of the old policy draining")

	activators := r.watchActivators(t, append(slices.Clone(leadNew), lagNew)...)
	writer := r.holdWriter(t, lead, rolloutAuto)
	connection = lag.open(t, lagNewDraining)
	lag.drain(t, lagNewDraining)
	r.awaitDraining(t, lagNewDraining)
	lagDraining.Terminate(t)
	lagDraining.exited(t)
	// Any process may now activate: each reads a request that has been there since it started. Nothing
	// from here to the commit pauses the traffic.
	r.look(t)
	activators.await(t, writer.lock)
	traffic.round(t, "while the activation is under way")
	activators.await(t, writer.lock)
	stays("while a writer holds the head")
	wrote, err := writer.resume(t)
	if err == nil {
		err = wrote.want("granted")
	}
	if err != nil {
		found = append(found, failed("the writer that held the head", err))
	} else if _, under := r.decision(t, wrote.RequestID); under != booted {
		found = append(found, breached(ruleDecidedNow, "the writer that held the head at revision %d wrote under %d", booted, under))
	}
	activated := r.awaitMove(t, booted)

	if got := connection.outcome(t, "an ask on the connection open to a draining process that held the next policy", change.probe); got != change.after {
		found = append(found, breached(ruleDecidedNow, "a draining process that held the next policy answered %s for %s after the activation; want %s", got, change.probe, change.after))
	}
	probe("after the activation", change.after)
	traffic.round(t, "after the activation")
	for _, p := range append(slices.Clone(leadNew), lagNew, lagNewDraining) {
		p.AwaitRecord(t, policy.CandidateAdoptedMessage, map[string]any{"revision": int(activated)})
	}
	lagNewDraining.Terminate(t)
	lagNewDraining.exited(t)

	leadLast, lagLast := lead.launch(t, "lead-last", r.binary, own...), lag.launch(t, "lag-last", r.binary, own...)
	lead.serve(t, leadLast)
	lag.serve(t, lagLast)
	lead.retire(t, leadNew...)
	lag.retire(t, lagNew)
	traffic.round(t, "after the last process that began under the old policy stopped")
	traffic.halt()

	return slices.Concat(found, traffic.verdict(), traffic.across(t, r.committed(t, next.request)), traffic.onceEach(t, r),
		r.oldWrites(t), r.endedLate(t), r.activatedOnce(t, next.request, booted))
}

// activatedOnce holds the database to one receipt, request's, and one revision past booted.
func (r *rolloutFleet) activatedOnce(t *testing.T, request policyrev.ActivationRequest, booted int64) []breach {
	t.Helper()
	receipts := r.count(t, `select count(*) from policy_activations where profile_generation::text = $1`, request.ProfileGeneration)
	own := r.count(t, `select count(*) from policy_activations a join policy_head h on h.revision = a.revision where a.request_id = $1`, request.ID)
	raised := r.count(t, `select count(*) from policy_revisions where revision > $1`, booted)
	if receipts != 1 || own != 1 || raised != 1 {
		return []breach{breached(ruleOneEffect, "request %s left %d receipts of its generation, %d of them its own at the head, and %d revisions past %d; want one of each", request.ID, receipts, own, raised, booted)}
	}
	return nil
}

// staleEvidence has B's process record that it holds the next policy, crash, and start again without
// it, as a restart under the old mounts does. A's process, of the binary activates, then starts and
// acts on the request: the row the crash left is no evidence for the process that answers now.
func staleEvidence(t *testing.T, activates string) []breach {
	t.Helper()
	r := newRolloutFleet(t)
	change, now := profileChange(), firstPolicy(t)
	next := r.rollout(t, r.addresses(), change.next(t)...)
	b := r.b.launch(t, "b-1", r.binary, r.b.prepares(now, next)...)
	r.b.serve(t, b)
	booted := r.head(t).revision
	r.awaitPrepared(t, b, next.request)
	r.b.route.remove(b)
	b.kill(t)
	restarted := r.b.launch(t, "b-1-restarted", r.binary, now...)
	r.b.serve(t, restarted)
	r.b.signIn(t, restarted)
	witness, evidence := r.b.session(t, "after-the-restart"), r.processOf(t, b.pod)
	if empty := r.count(t, `select count(*) from policy_replicas where pod=$1 and profile_generation=1 and prepared_snapshot_digest=''`, restarted.pod); empty != 1 {
		t.Fatalf("the restarted process is recorded %d times on the old policy with no candidate; want once, or this case shows nothing", empty)
	}

	r.a.publish(t, next.request)
	a := r.a.launch(t, "a-1", activates, r.a.prepares(now, next)...)
	r.a.serve(t, a)
	// The table can be locked against a's first try, which then waits for no process in particular.
	unprepared := r.processOf(t, restarted.pod)
	testwait.Until(t, "A's process to commit the activation, or to wait for B's restarted process", func() (string, bool) {
		log := a.Log()
		return log, len(recordsWith(log, policyActivationCommittedMessage, nil)) > 0 ||
			slices.ContainsFunc(recordsWith(log, policyActivationWaitingMessage, nil), func(line map[string]any) bool {
				why, _ := line["error"].(string)
				return strings.Contains(why, unprepared)
			})
	})
	found := r.moved(t, booted, "with B's restarted process holding no candidate")
	asked, err := r.b.client.ask(witness, rolloutAuto)
	if err == nil {
		err = asked.want("granted")
	}
	if err != nil {
		found = append(found, failed("B create", err))
	}
	if len(found) == 0 {
		a.awaitRefusal(t, next.request, unprepared)
		if process := r.processOf(t, b.pod); process != evidence {
			t.Errorf("the row of the crashed process went from %s to %s; want it still there, since nothing proved its exit", evidence, process)
		}
	}
	return found
}

// pairedAccounts is an access setting that a later staging takes away: two accounts that take each
// other's session names. No digest of the policy covers it.
const pairedAccounts = "BROKER_SESSION_ACCOUNT_PAIRS=system:serviceaccount:example-ns:example-worker=system:serviceaccount:example-next:example-worker"

// earlierStaging has two processes of B hold the next policy: one that an earlier staging started with
// pairedAccounts, and one of a later staging that took them away. A's process, of the binary activates, then
// acts on the request. The activation waits for B's older process, by name, also while it drains, and
// commits once that one has exited.
//
// It answers what broke a rule, and stops where the head moved too early.
func earlierStaging(t *testing.T, activates string) []breach {
	t.Helper()
	r := newRolloutFleet(t)
	change, now := profileChange(), firstPolicy(t)
	next := r.rollout(t, r.addresses(), change.next(t)...)
	older := r.b.launch(t, "b-older", r.binary, append(r.b.prepares(now, next), pairedAccounts, drainsUntilSignalled)...)
	newer := r.b.launch(t, "b-newer", r.binary, r.b.prepares(now, next)...)
	r.b.serve(t, older, newer)
	r.awaitPrepared(t, older, next.request)
	r.awaitPrepared(t, newer, next.request)
	booted, process := r.head(t).revision, r.processOf(t, older.pod)
	peer := r.processOf(t, newer.pod)
	disagreed := r.count(t, `select count(*) from policy_replicas older join policy_replicas newer
		on older.serves = newer.serves and older.prepared_snapshot_digest = newer.prepared_snapshot_digest
		where older.process = $1 and newer.process = $2 and older.access_digest <> newer.access_digest`, process, peer)
	if disagreed != 1 {
		t.Fatalf("B's processes %s and %s do not show the same candidate with different access settings", process, peer)
	}

	r.a.publish(t, next.request)
	a := r.a.launch(t, "a-1", activates, r.a.prepares(now, next)...)
	r.a.serve(t, a)
	// The table can be locked against a's first try, which then waits for no process in particular.
	testwait.Until(t, "A's process to commit the activation, or to wait for B's older process", func() (string, bool) {
		log := a.Log()
		return log, len(recordsWith(log, policyActivationCommittedMessage, nil)) > 0 ||
			slices.ContainsFunc(recordsWith(log, policyActivationWaitingMessage, nil), func(line map[string]any) bool {
				why, _ := line["error"].(string)
				return strings.Contains(why, process)
			})
	})
	if found := r.moved(t, booted, "with a process of B's earlier staging able to answer"); len(found) > 0 {
		return found
	}
	a.awaitRefusal(t, next.request, process, peer)

	r.b.route.remove(older)
	older.Terminate(t)
	r.awaitDraining(t, older)
	again := askedAgain(next.request)
	r.a.publish(t, again)
	a.awaitRefusal(t, again, process, peer)
	if found := r.moved(t, booted, "with a process of B's earlier staging draining"); len(found) > 0 {
		return found
	}
	older.Terminate(t)
	older.exited(t)
	r.look(t)
	r.awaitMove(t, booted)
	return r.activatedOnce(t, again, booted)
}

// earlierStagingReturns: the activation has committed, and B's deployment still gives its pods that
// policy as their candidate. A pod of the last staging starts and serves. So does one of the apply that
// follows, which has the policy as its own and pairedAccounts as a setting of its own. A pod of an
// earlier staging, with pairedAccounts too and of the binary returns, must not serve.
//
// It answers what broke a rule.
func earlierStagingReturns(t *testing.T, returns string) []breach {
	t.Helper()
	r := preparedFleet(t)
	r.publish(t, r.next.request)
	r.activates(t, r.next.request)
	restarted := r.b.launch(t, "b-restarted", r.binary, r.b.prepares(r.now, r.next)...)
	applied := r.b.launch(t, "b-applied", r.binary, append(slices.Clone(r.own), pairedAccounts)...)
	r.b.serve(t, restarted, applied)
	earlier := r.b.launch(t, "b-earlier", returns, append(r.b.prepares(r.now, r.next), pairedAccounts)...)
	return r.staysOut(t, earlier, "a pod of B's earlier staging")
}

// rowLost: B's second process is of an earlier staging, with pairedAccounts, and of the binary loses. It
// stands still while its row is deleted, so the activation, which would wait for it, commits without it.
// B's other process loses its row too. That one has the settings the activation bound, so it registers
// again, as the same process, and B goes on serving. The first one is let go on, its next beat finds no
// row, and it must not serve.
//
// It answers what broke a rule.
func rowLost(t *testing.T, loses string) []breach {
	t.Helper()
	r := preparedFleet(t)
	earlier := r.b.launch(t, "b-earlier", loses, append(r.b.prepares(r.now, r.next), pairedAccounts)...)
	r.b.serve(t, earlier)
	r.b.route.remove(earlier)
	r.awaitPrepared(t, earlier, r.next.request)
	goOn := r.stop(t, earlier)
	r.loseRow(t, earlier)
	r.publish(t, r.next.request)
	r.activates(t, r.next.request)

	process := r.processOf(t, r.atB.pod)
	r.loseRow(t, r.atB)
	r.atB.AwaitRecord(t, replicaRejoinedMessage, map[string]any{"process": process})
	if again := r.processOf(t, r.atB.pod); again != process {
		t.Errorf("B's process registered again as %s; want %s still", again, process)
	}
	r.b.requireServes(t, "once B's process has registered again")
	r.decides(t, "once B's process has registered again", r.change.after)

	goOn()
	return r.staysOut(t, earlier, "a process of B's earlier staging whose row was gone")
}

// pausedPlan is one run of pausedOperations: the binaries of the two processes, and whether an
// owner's change to the store commits a second revision of the new generation before they resume.
type pausedPlan struct {
	creates, releases string
	ownersChange      bool
}

// pausedOperations commits an activation while two operations are paused. A create at A's process
// has loaded the policy again to reach a later revision, which spends the one load it may make, and
// waits before its writing transaction. A release at B's process has minted a token and waits before
// its last check of the head. Both must be answered under the policy in force as they resume.
//
// A's process is behind the head because the store changed and changed back, each time committed by
// another process, while A's has loaded it once. The candidates of both still match, since the store
// holds what it did.
func pausedOperations(t *testing.T, plan pausedPlan) []breach {
	t.Helper()
	r := newRolloutFleet(t)
	secrets, now, own := rolloutSecrets(), firstPolicy(t), profileChange().next(t)
	next := r.rollout(t, r.addresses(), own...)

	a := r.a.launch(t, "a-1", plan.creates, r.a.prepares(now, next)...)
	r.a.serve(t, a)
	r.awaitPrepared(t, a, next.request)
	r.a.signIn(t, a)
	creator := r.a.session(t, "paused-create")
	first := r.head(t).revision
	changed := slices.Clone(secrets)
	changed[0].tags = map[string]string{policy.TagMaxGrant: "1h"}
	r.write(t, changed...)
	passing := r.a.launch(t, "a-passing", r.binary, now...)
	r.fleet.serving(t, passing.fleetProcess, r.a.url)
	r.awaitMove(t, first)
	passing.Terminate(t)
	passing.exited(t)
	r.write(t, secrets...)
	b := r.b.launch(t, "b-1", plan.releases, r.b.prepares(now, next)...)
	r.b.serve(t, b)
	r.b.signIn(t, b)
	booted := r.head(t).revision
	if same := r.count(t, `select count(distinct snapshot_digest) from policy_revisions where revision in ($1, $2)`, first, booted); booted == first || same != 1 {
		t.Fatalf("the head went from revision %d to %d, which hold %d snapshots; want a later revision of the first one's snapshot", first, booted, same)
	}
	if served := gauge(t, a.fleetProcess, "broker_policy_revision"); served != float64(first) {
		t.Fatalf("A's process serves revision %v; want %d, behind the head at %d", served, first, booted)
	}
	r.watchOldWrites(t)
	r.watchEndedGrants(t)

	releaser := r.b.session(t, "paused-release")
	asked, err := r.b.client.ask(releaser, rolloutApp, rolloutKept)
	if err == nil {
		err = asked.want("granted")
	}
	if err != nil {
		t.Fatalf("the ask whose grant is released %v", err)
	}
	release := r.holdRelease(t, r.b.client, releaser, asked)
	minted := r.upstreams.github.minted()
	if len(minted) != 1 {
		t.Fatalf("the paused release minted %d tokens; want one", len(minted))
	}

	loads := listings(t, a.fleetProcess)
	head := r.lock(t, `select 1 from policy_head where singleton for update`)
	create := holdBehind(t, r, head, "a create of "+rolloutNext+" at A", func() (rolloutAsk, error) { return r.a.client.ask(creator, rolloutNext) })
	reads := r.lock(t, `lock table requests in access exclusive mode`)
	letGo(t, head)
	testwait.Until(t, "the create to have loaded the policy once and to look for a grant again before its write", func() (string, bool) {
		loaded, looking := listings(t, a.fleetProcess)-loads, r.waitingOf(t, reads, a.pod, looksForGrant)
		return fmt.Sprintf("%d loads, %d looking", loaded, looking), loaded == 1 && looking > 0
	})

	r.a.publish(t, next.request)
	r.b.publish(t, next.request)
	inForce := r.awaitMove(t, booted)
	if plan.ownersChange {
		// A process that starts commits what the store holds now before it reads a request, so the
		// lock on requests does not hold this one back.
		r.write(t, changed...)
		r.b.launch(t, "b-later", r.binary, own...)
		inForce = r.awaitMove(t, inForce)
	}
	letGo(t, reads)
	created, createErr := create.answered(t)
	released, releaseErr := release.resume(t)

	var found []breach
	if createErr == nil {
		createErr = created.want("pending")
	}
	if createErr != nil {
		found = append(found, failed("the paused create", createErr))
	} else {
		if state, under := r.decision(t, created.RequestID); state != "pending" || under != inForce {
			found = append(found, breached(ruleDecidedNow, "the paused create wrote a %s request under revision %d; want a pending one under %d", state, under, inForce))
		}
		if n := r.count(t, `select count(*) from requests where enrollment_id=$1`, creator.id); n != 1 {
			found = append(found, breached(ruleOneEffect, "the paused create left %d requests; want one", n))
		}
	}
	switch {
	case releaseErr != nil:
		found = append(found, failed("the paused release", releaseErr))
	case released.Status != http.StatusOK || released.Values[rolloutApp] == "" || released.Airlock == nil:
		found = append(found, breached(ruleNoRefusal, "the paused release %v", refusal(released.Status, released.Code, released.Body)))
	default:
		if strings.Contains(released.Values[rolloutApp], minted[0]) {
			found = append(found, breached(ruleDecidedNow, "the paused release handed out the token minted under revision %d", booted))
		}
		used := r.count(t, `select count(*) from audit where kind='grant.used' and grant_id=$1`, *asked.GrantID)
		under := r.count(t, `select count(*) from audit where kind='grant.used' and grant_id=$1 and detail->>'policy_revision'=$2`, *asked.GrantID, strconv.FormatInt(inForce, 10))
		if used != 1 || under != 1 {
			found = append(found, breached(ruleOneEffect, "the paused release is recorded %d times, %d under revision %d; want once, under it", used, under, inForce))
		}
	}
	// A give-back runs beside the answer, and none can come from a process that has exited.
	r.b.drain(t, b)
	unreturned := func() (left int) {
		for _, token := range r.upstreams.github.minted() {
			if !strings.Contains(released.Values[rolloutApp], token) && !r.upstreams.github.revoked(token) {
				left++
			}
		}
		return left
	}
	testwait.Until(t, "each token the paused release handed to nobody to be revoked, or its broker to exit", func() (string, bool) {
		select {
		case <-b.Exited:
			return "exited", true
		default:
			return b.Log(), unreturned() == 0
		}
	})
	if left := unreturned(); left != 0 {
		found = append(found, breached(ruleMintReturned, "%d of the %d tokens the paused release minted, which nobody holds, was never revoked", left, len(r.upstreams.github.minted())))
	}
	return slices.Concat(found, r.oldWrites(t), r.endedLate(t))
}

// writerFinishesFirst: a create that holds the head's share lock when the activation comes writes
// under the revision it read, the activation waits for it, and other requests go on meanwhile.
func writerFinishesFirst(t *testing.T) {
	r := preparedFleet(t)
	activators := r.watchActivators(t, r.atA, r.atB)
	writer := r.holdWriter(t, r.a, r.change.probe)
	r.publish(t, r.next.request)
	activators.await(t, writer.lock)
	r.a.requireServes(t, "while the activation waits for a writer")
	r.b.requireServes(t, "while the activation waits for a writer")
	activators.await(t, writer.lock)
	requireNoBreach(t, r.moved(t, r.booted, "while a writer held it"))
	wrote, err := writer.resume(t)
	if err == nil {
		err = wrote.want(r.change.before)
	}
	if err != nil {
		t.Fatalf("the writer that held the head %v; want it %s, as the policy it read decides", err, r.change.before)
	}
	activated := r.activates(t, r.next.request)
	if _, under := r.decision(t, wrote.RequestID); under != r.booted {
		t.Errorf("the writer wrote under revision %d; want %d, with the activation at %d after it", under, r.booted, activated)
	}
}

// preparedRollout is a fleet of one process in each cluster, atA and atB, that serves the policy of
// now and holds next ready, which a process serves as its own with the settings own. Nothing is
// published yet, and the head is at booted.
type preparedRollout struct {
	*rolloutFleet
	change   rolloutChange
	now, own []string
	next     *rollout
	atA, atB *rolloutProcess
	booted   int64
}

func preparedFleet(t *testing.T) *preparedRollout {
	t.Helper()
	return prepareFleet(t, newRolloutFleet(t))
}

// prepareFleet starts B's process with the settings onB too.
func prepareFleet(t *testing.T, fleet *rolloutFleet, onB ...string) *preparedRollout {
	t.Helper()
	change := profileChange()
	r := &preparedRollout{rolloutFleet: fleet, change: change, now: firstPolicy(t), own: change.next(t)}
	r.next = r.rollout(t, r.addresses(), r.own...)
	r.atA, r.atB = r.a.launch(t, "a-1", r.binary, r.a.prepares(r.now, r.next)...), r.b.launch(t, "b-1", r.binary, append(r.b.prepares(r.now, r.next), onB...)...)
	r.a.serve(t, r.atA)
	r.b.serve(t, r.atB)
	r.a.signIn(t, r.atA)
	r.b.signIn(t, r.atB)
	r.watchOldWrites(t)
	r.watchEndedGrants(t)
	r.booted = r.head(t).revision
	return r
}

func (r *preparedRollout) publish(t *testing.T, request policyrev.ActivationRequest) {
	t.Helper()
	r.a.publish(t, request)
	r.b.publish(t, request)
}

// decides holds each cluster's route to answer an ask for the secret the change is about with want.
func (r *preparedRollout) decides(t *testing.T, when, want string) {
	t.Helper()
	for _, c := range []*rolloutCluster{r.a, r.b} {
		if got := c.outcome(t, r.change.probe); got != want {
			t.Errorf("%s, an ask for %s at %s answered %s; want %s", when, r.change.probe, c.name, got, want)
		}
	}
}

// unmoved holds the head to be where it was, and both routes to serve the policy of now.
func (r *preparedRollout) unmoved(t *testing.T, when string) {
	t.Helper()
	requireNoBreach(t, r.moved(t, r.booted, when))
	r.a.requireServes(t, when)
	r.b.requireServes(t, when)
	r.decides(t, when, r.change.before)
}

// activates waits for request to commit, and holds both routes to the next policy and the database
// to that one activation.
func (r *preparedRollout) activates(t *testing.T, request policyrev.ActivationRequest) (activated int64) {
	t.Helper()
	r.look(t)
	activated = r.awaitMove(t, r.booted)
	r.decides(t, "after the activation", r.change.after)
	requireNoBreach(t, slices.Concat(r.oldWrites(t), r.endedLate(t), r.activatedOnce(t, request, r.booted)))
	return activated
}

// changedReviewScope: ada opens a request at each cluster, the next policy adds a host to what the
// secret reaches, and her decision of what she read is refused as a changed scope and records
// nothing. She reads the request again and decides that.
func changedReviewScope(t *testing.T) {
	r := preparedFleet(t)
	type review struct {
		cluster  *rolloutCluster
		decision string
		asked    rolloutAsk
		form     rolloutApprovalForm
	}
	reviews := []*review{{cluster: r.a, decision: "approve"}, {cluster: r.b, decision: "deny"}}
	for _, v := range reviews {
		var err error
		if v.asked, err = v.cluster.client.ask(v.cluster.session(t, "review"), rolloutScope); err == nil {
			err = v.asked.want("pending")
		}
		if err == nil {
			v.form, err = v.cluster.client.form(v.cluster.cookie, v.asked)
		}
		if err != nil {
			t.Fatalf("open the request to %s at %s: %v", v.decision, v.cluster.name, err)
		}
	}
	r.publish(t, r.next.request)
	activated := r.awaitMove(t, r.booted)
	for _, v := range reviews {
		recordID := *v.asked.RecordID
		page, err := v.cluster.client.decide(v.cluster.cookie, v.form, v.decision)
		if err == nil {
			err = page.want(rolloutScope, "still pending; it was not decided: the request changed after the page was made.", true)
		}
		if err != nil {
			t.Errorf("the decision to %s what was read before the activation: %v", v.decision, err)
		}
		state, _ := r.decision(t, v.asked.RequestID)
		decisions := r.count(t, `select count(*) from credential_request_events where record_id=$1 and event in ('approved', 'denied')`, recordID)
		if grant := r.grantOf(t, v.asked.RequestID); state != "pending" || decisions != 0 || grant != "" {
			t.Errorf("the refused decision to %s left the request %s with %d decisions and grant %q; want it pending with none", v.decision, state, decisions, grant)
		}
		form, err := v.cluster.client.form(v.cluster.cookie, v.asked)
		if err != nil {
			t.Fatalf("read the new scope for %s: %v", v.decision, err)
		}
		page, err = v.cluster.client.decide(v.cluster.cookie, form, v.decision)
		if err == nil {
			err = page.wantDecision(rolloutScope, v.decision)
		}
		if err != nil {
			t.Fatalf("the decision to %s the scope read again: %v", v.decision, err)
		}
		if _, under := r.decision(t, v.asked.RequestID); under != activated {
			t.Errorf("the decision to %s is recorded under revision %d; want %d", v.decision, under, activated)
		}
	}
	requireNoBreach(t, slices.Concat(r.oldWrites(t), r.endedLate(t)))
}

// shiftableClock gives the fleet's brokers a database clock the test can move, answering the move:
// the store reads the time by an unqualified clock_timestamp(), and the brokers' connections find
// this fleet's own function of that name before PostgreSQL's. A process's own clock is not moved.
func (r *rolloutFleet) shiftableClock(t *testing.T) func(ahead string) {
	t.Helper()
	ctx := t.Context()
	if _, err := r.conn.Exec(ctx, `create table rollout_clock (ahead interval not null);
		insert into rollout_clock values ('0');
		create function clock_timestamp() returns timestamptz language sql volatile
			as 'select pg_catalog.clock_timestamp() + ahead from rollout_clock'`); err != nil {
		t.Fatalf("make a clock to move: %v", err)
	}
	address, err := url.Parse(r.databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	query := address.Query()
	query.Set("search_path", query.Get("search_path")+",pg_catalog")
	address.RawQuery = query.Encode()
	r.env = append(r.env, "BROKER_DATABASE_URL="+address.String())
	return func(ahead string) {
		t.Helper()
		if _, err := r.conn.Exec(ctx, `update rollout_clock set ahead = $1::text::interval`, ahead); err != nil {
			t.Fatalf("move the database's clock %s: %v", ahead, err)
		}
	}
}

// missingAndWrongCandidates: a replacement whose candidate cannot load, which serves without one, a
// request that names another candidate, and a replacement that arrives without the candidate each
// leave the head where it is and both routes serving. With both replacements gone, the candidate
// activates.
func missingAndWrongCandidates(t *testing.T) {
	r := preparedFleet(t)
	broken := r.b.launch(t, "b-broken", r.binary, append(r.b.prepares(r.now, r.next), "BROKER_CANDIDATE_PROFILES_FILE="+profilesFile(t, `{"generation": 2, "profiles": [`))...)
	r.b.serve(t, broken)
	broken.AwaitRecord(t, candidateUnusableMessage, nil)

	wrong := r.next.request
	wrong.ID, wrong.ProfileFileDigest = wrong.ID+"-wrong", strings.Repeat("0", len(wrong.ProfileFileDigest))
	r.publish(t, wrong)
	for _, p := range []*rolloutProcess{r.atA, r.atB} {
		p.AwaitRecord(t, policyActivationUnpreparedMessage, map[string]any{"request_id": wrong.ID})
	}
	r.unmoved(t, "with a request for another candidate")

	late := r.b.launch(t, "b-late", r.binary, r.now...)
	r.b.serve(t, late)
	r.publish(t, r.next.request)
	r.atA.awaitRefusal(t, r.next.request, r.processOf(t, broken.pod), r.processOf(t, late.pod))
	r.unmoved(t, "beside two replacements that hold no candidate")
	r.b.retire(t, broken, late)
	r.activates(t, r.next.request)
}

// staleValidation: a candidate validated longer ago than an activation allows leaves the head where
// it is and both routes serving. By a clock that says it is fresh, the same request activates it.
func staleValidation(t *testing.T) {
	fleet := newRolloutFleet(t)
	move := fleet.shiftableClock(t)
	r := prepareFleet(t, fleet)
	move("11 minutes")
	r.publish(t, r.next.request)
	r.atA.awaitRefusal(t, r.next.request, policyrev.ErrActivationStale.Error())
	r.unmoved(t, "with a candidate validated more than ten minutes ago")
	move("0")
	r.activates(t, r.next.request)
}

// rowBeingWritten: B's process is writing its row in the inventory, in a transaction that stays open,
// when the activation comes. The activation cannot count the rows until that ends, and it does not
// wait for it with the head held, so every operation at both addresses is answered meanwhile. Once the
// write ends the activation commits.
func rowBeingWritten(t *testing.T) {
	r := preparedFleet(t)
	r.awaitPrepared(t, r.atA, r.next.request)
	r.awaitPrepared(t, r.atB, r.next.request)
	traffic := startTraffic(t, r.a, r.b)
	traffic.round(t, "before the activation is asked for")

	write := r.lock(t, `update policy_replicas set seen_at = seen_at where pod = $1`, r.atB.pod)
	r.publish(t, r.next.request)
	testwait.Until(t, "A's process to try the activation", func() (string, bool) {
		log := r.atA.Log()
		return log, r.waitingOf(t, write, r.atA.pod, "lock table policy_replicas") > 0 ||
			len(recordsWith(log, policyActivationWaitingMessage, map[string]any{"request_id": r.next.request.ID})) > 0
	})
	traffic.round(t, "while a process writes its row")
	// An attempt that waited for the row would hold every operation back until activationTimeout, which
	// is twice replicaBeat.
	requireNoBreach(t, append(r.moved(t, r.booted, "while a process writes its row"), traffic.heldBack(replicaBeat)...))
	r.atA.awaitRefusal(t, r.next.request)
	if ready, _, waiting, err := r.openStore(t).PolicyPreparedFor(testwait.Context(t), r.next.request); err != nil || !ready {
		t.Fatalf("while the replica write holds the lock, readiness = %t, %v, %v; want the same candidate ready on both routes", ready, waiting, err)
	}
	letGo(t, write)

	r.activates(t, r.next.request)
	traffic.round(t, "after the activation")
	traffic.halt()
	requireNoBreach(t, slices.Concat(traffic.verdict(), traffic.heldBack(replicaBeat), traffic.across(t, r.committed(t, r.next.request)),
		traffic.onceEach(t, r.rolloutFleet), r.oldWrites(t), r.endedLate(t)))
}

// candidateListsNothing: a process that holds a candidate beside the policy it serves lists the secret
// store as often as one that holds none, though it prepares the candidate as it starts and again at
// each later validation of the head. No reload of its own period, five minutes, falls in this test.
func candidateListsNothing(t *testing.T) {
	r := newRolloutFleet(t)
	now := firstPolicy(t)
	next := r.rollout(t, r.addresses(), profileChange().next(t)...)
	// The first start commits the policy, so the three after it start over the same head.
	first := r.a.launch(t, "a-first", r.binary, now...)
	r.a.serve(t, first)
	without := r.a.launch(t, "a-without", r.binary, now...)
	a, b := r.a.launch(t, "a-1", r.binary, r.a.prepares(now, next)...), r.b.launch(t, "b-1", r.binary, r.b.prepares(now, next)...)
	r.a.serve(t, without, a)
	r.b.serve(t, b)
	r.awaitPrepared(t, a, next.request)
	r.awaitPrepared(t, b, next.request)
	testwait.Until(t, "both candidates to be prepared from the head's last validation", func() (int, bool) {
		prepared := r.count(t, `select count(*) from policy_replicas p join policy_head h on p.prepared_at = h.validated_at where p.pod = any($1)`, []string{a.pod, b.pod})
		return prepared, prepared == 2
	})
	want := listings(t, without.fleetProcess)
	if want == 0 {
		t.Fatal("UNKNOWN: a process with no candidate counts no listing though it has started, so there is nothing to compare with")
	}
	for _, p := range []*rolloutProcess{a, b} {
		if got := listings(t, p.fleetProcess); got != want {
			t.Errorf("%s, which holds a candidate, has listed the secret store %d times; want %d, as a process that holds none has", p.pod, got, want)
		}
	}
}

// supersededCandidate: an owner puts a secret to a person after both processes have prepared the next
// policy, and the head moves to that change. What they hold was prepared from the revision before, so
// the activation waits until each has loaded the change and prepared the next policy from it. The
// change holds after the switch, and each process has listed the secret store once for it: the load
// that reached the change, and nothing for the candidate.
func supersededCandidate(t *testing.T) {
	r := preparedFleet(t)
	r.awaitPrepared(t, r.atA, r.next.request)
	r.awaitPrepared(t, r.atB, r.next.request)
	listedA, listedB := listings(t, r.atA.fleetProcess), listings(t, r.atB.fleetProcess)
	changed := rolloutSecrets()
	for i := range changed {
		if changed[i].name == rolloutDropped {
			changed[i].tier = policy.TierHuman
		}
	}
	r.write(t, changed...)
	passing := r.a.launch(t, "a-passing", r.binary, r.now...)
	r.fleet.serving(t, passing.fleetProcess, r.a.url)
	owners := r.awaitMove(t, r.booted)
	passing.Terminate(t)
	passing.exited(t)
	decides := func(c *rolloutCluster, when string) {
		t.Helper()
		if got := c.outcome(t, rolloutDropped); got != "pending" {
			t.Errorf("%s, an ask for %s at %s answered %s; want it pending, as its owner has put it to a person", when, rolloutDropped, c.name, got)
		}
	}

	r.publish(t, r.next.request)
	r.atA.awaitRefusal(t, r.next.request, policyrev.ErrHeadMoved.Error())
	requireNoBreach(t, r.moved(t, owners, "with both candidates prepared from the revision before the owner's change"))

	// This ask is behind the head, so A's process loads the change to answer it.
	decides(r.a, "before the activation")
	processA, processB := r.processOf(t, r.atA.pod), r.processOf(t, r.atB.pod)
	snapshots := testwait.Until(t, "A's process alone to have prepared the next policy from the owner's change", func() ([2]string, bool) {
		var digests [2]string
		if err := r.conn.QueryRow(testwait.Context(t), `select a.prepared_snapshot_digest, b.prepared_snapshot_digest
			from policy_replicas a cross join policy_replicas b where a.process = $1 and b.process = $2`, processA, processB).
			Scan(&digests[0], &digests[1]); err != nil {
			t.Fatalf("read the prepared snapshots of %s and %s: %v", processA, processB, err)
		}
		return digests, digests[0] != "" && digests[1] != "" && digests[0] != digests[1]
	})
	again := askedAgain(r.next.request)
	r.publish(t, again)
	r.atA.awaitRefusal(t, again, processA, processB, snapshots[0], snapshots[1])
	requireNoBreach(t, r.moved(t, owners, "with B's candidate prepared from the revision before the owner's change"))

	decides(r.b, "before the activation")
	// The activation can commit at a beat before this sees the two agree.
	testwait.Until(t, "B's process to have prepared the next policy from the owner's change too", func() (int, bool) {
		agreed := r.count(t, `select count(*) from policy_replicas a join policy_replicas b on a.prepared_snapshot_digest = b.prepared_snapshot_digest
			where a.pod = $1 and b.pod = $2 and a.prepared_snapshot_digest <> ''`, r.atA.pod, r.atB.pod)
		return agreed, agreed == 1 || r.head(t).revision != owners
	})
	r.look(t)
	r.awaitMove(t, owners)
	r.decides(t, "after the activation", r.change.after)
	decides(r.a, "after the activation")
	decides(r.b, "after the activation")
	for _, listed := range []struct {
		by     *rolloutProcess
		before int
	}{{r.atA, listedA}, {r.atB, listedB}} {
		if n := listings(t, listed.by.fleetProcess) - listed.before; n != 1 {
			t.Errorf("%s listed the secret store %d times since the owner's change; want once, to reach it", listed.by.pod, n)
		}
	}
	requireNoBreach(t, slices.Concat(r.oldWrites(t), r.endedLate(t), r.activatedOnce(t, again, owners)))
}

// lostPodRecords: the deployment has lost its record of a process of the old policy, which still
// answers, a release in flight and a connection open. It is not taken for stopped: the activation
// names it, an operator cannot take its address off, its two requests finish under the old policy, and
// the head moves only once it has drained and exited.
func lostPodRecords(t *testing.T) {
	r := preparedFleet(t)
	lost := r.b.launch(t, "b-lost", r.binary, append(slices.Clone(r.now), drainsUntilSignalled)...)
	r.b.serve(t, lost)
	lostProcess := r.processOf(t, lost.pod)

	connection, inFlight := r.b.open(t, lost), r.b.open(t, lost)
	asked, err := inFlight.ask(inFlight.session, rolloutNext)
	if err == nil {
		err = asked.want("granted")
	}
	if err != nil {
		t.Fatalf("the ask whose grant is released %v", err)
	}
	release := r.holdRelease(t, inFlight.rolloutClient, inFlight.session, asked)
	r.b.route.remove(lost)

	r.publish(t, r.next.request)
	r.atA.awaitRefusal(t, r.next.request, lostProcess)
	if code, _, stderr := r.policyCommand(t, policyAddressesCommand, "--"+policyAddressesRetireFlag, r.b.url); code != 1 {
		t.Fatalf("retiring address %s while both processes can answer = exit %d, %s; want 1", r.b.url, code, stderr)
	}
	if address := r.count(t, `select count(*) from policy_addresses where serves=$1`, r.b.url); address != 1 {
		t.Fatalf("the refused retirement left %d registrations of address %s; want one", address, r.b.url)
	}
	var total, expected int
	if err := r.conn.QueryRow(testwait.Context(t), `select count(*), count(*) filter (where process in ($2, $3))
		from policy_replicas where serves=$1`, r.b.url, lostProcess, r.processOf(t, r.atB.pod)).Scan(&total, &expected); err != nil {
		t.Fatalf("read the registered processes of %s: %v", r.b.url, err)
	}
	if total != 2 || expected != 2 {
		t.Fatalf("the refused retirement left %d processes at %s, including %d of B's two processes; want both and no others", total, r.b.url, expected)
	}
	if got := connection.outcome(t, "an ask on the open connection while its process is being retired", r.change.probe); got != r.change.before {
		t.Errorf("a process whose pod record is gone answered %s for %s; want %s", got, r.change.probe, r.change.before)
	}
	released, err := release.resume(t)
	if err != nil || released.Status != http.StatusOK || released.Airlock == nil {
		t.Errorf("the release in flight = %v, %d %s; want 200", err, released.Status, released.Body)
	}
	if under := r.count(t, `select count(*) from audit where kind='grant.used' and grant_id=$1 and detail->>'policy_revision'=$2`, *asked.GrantID, strconv.FormatInt(r.booted, 10)); under != 1 {
		t.Errorf("the release in flight is recorded %d times under revision %d; want once", under, r.booted)
	}

	lost.Terminate(t)
	r.awaitDraining(t, lost)
	again := askedAgain(r.next.request)
	r.publish(t, again)
	r.atA.awaitRefusal(t, again, lostProcess)
	if got := connection.outcome(t, "an ask on the open connection of a draining process", rolloutAuto); got != "granted" {
		t.Errorf("the draining process answered %s for %s; want it granted", got, rolloutAuto)
	}
	requireNoBreach(t, r.moved(t, r.booted, "while a process of the old policy still answered"))
	lost.Terminate(t)
	lost.exited(t)
	r.activates(t, again)
	r.b.retire(t, r.atB)
	if code, _, stderr := r.policyCommand(t, policyAddressesCommand, "--"+policyAddressesRetireFlag, r.b.url); code != 0 {
		t.Fatalf("retiring address %s after its last process exits = exit %d, %s; want 0", r.b.url, code, stderr)
	}
	if address := r.count(t, `select count(*) from policy_addresses where serves=$1`, r.b.url); address != 0 {
		t.Fatalf("the successful retirement left %d registrations of address %s; want none", address, r.b.url)
	}
}

// crash ends B's process as a crash does, once its row holds the next policy, and answers the process.
// The row it leaves is silent, which is then the one thing an activation can wait for.
func (r *preparedRollout) crash(t *testing.T) (process string) {
	t.Helper()
	r.awaitPrepared(t, r.atB, r.next.request)
	process = r.processOf(t, r.atB.pod)
	r.b.route.remove(r.atB)
	r.atB.kill(t)
	r.silence(t, process)
	return process
}

func (r *preparedRollout) rowsOf(t *testing.T, process string) int {
	t.Helper()
	return r.count(t, `select count(*) from policy_replicas where process = $1`, process)
}

func (r *preparedRollout) requireSilent(t *testing.T, process string) {
	t.Helper()
	if silent := r.count(t, `select count(*) from policy_replicas where process=$1 and seen_at + live_for < clock_timestamp()`, process); silent != 1 {
		t.Fatalf("process %s has %d rows past their live window; want one", process, silent)
	}
}

// exitedProcess: B's process crashes, and the activation waits for the row it left, by name. The next
// process of that pod finds the crashed one's lock free and takes the row off, and the activation
// commits.
func exitedProcess(t *testing.T) {
	r := preparedFleet(t)
	crashed := r.crash(t)
	r.publish(t, r.next.request)
	r.atA.awaitRefusal(t, r.next.request, crashed)
	r.requireSilent(t, crashed)
	requireNoBreach(t, r.moved(t, r.booted, "with the row of a crashed process left"))

	next := r.b.launch(t, r.atB.pod, r.binary, r.b.prepares(r.now, r.next)...)
	r.b.serve(t, next)
	next.AwaitRecord(t, replicaExitedMessage, map[string]any{"process": crashed, "pod": next.pod})
	if rows := r.rowsOf(t, crashed); rows != 0 {
		t.Errorf("the crashed process has %d rows once its exit is proved; want none", rows)
	}
	r.activates(t, r.next.request)
}

// unlockedProcess: B's process runs without BROKER_PROCESS_LOCK_DIR, as one of an image from before the
// lock does, and crashes. The next process of that pod has the setting and finds no lock to ask, so the
// row stays, the activation waits for it, and both routes serve the old policy.
func unlockedProcess(t *testing.T) {
	r := prepareFleet(t, newRolloutFleet(t), "BROKER_PROCESS_LOCK_DIR=")
	crashed := r.crash(t)
	next := r.b.launch(t, r.atB.pod, r.binary, r.b.prepares(r.now, r.next)...)
	r.b.serve(t, next)
	next.AwaitRecord(t, replicaUnprovedMessage, map[string]any{"process": crashed, "pod": next.pod, "lock_held": false})
	r.publish(t, r.next.request)
	r.atA.awaitRefusal(t, r.next.request, crashed)
	r.unmoved(t, "with the row of a crashed process that recorded no lock")
	r.requireSilent(t, crashed)
}

// stoppedProcess: B's process stands still, a connection open, for so long that its row is silent, and
// a process of the binary successor starts in its pod. The old one holds its lock, so its row stays and
// the activation waits for it. Let go on, it answers on the connection it had, which is why the row had
// to stay, and its next beat has the activation count it and commit.
//
// It answers what broke a rule, and stops where the successor took the row off.
func stoppedProcess(t *testing.T, successor string) []breach {
	t.Helper()
	r := preparedFleet(t)
	stopped := r.atB
	r.awaitPrepared(t, stopped, r.next.request)
	process := r.processOf(t, stopped.pod)
	connection := r.b.open(t, stopped)
	r.b.route.remove(stopped)
	goOn := r.stop(t, stopped)
	r.silence(t, process)

	next := r.b.launch(t, stopped.pod, successor, r.b.prepares(r.now, r.next)...)
	r.b.serve(t, next)
	left := map[string]any{"process": process, "pod": stopped.pod}
	log := testwait.Until(t, "the next process of the pod to judge the row the stopped one left", func() (string, bool) {
		log := next.Log()
		return log, len(recordsWith(log, replicaUnprovedMessage, left))+len(recordsWith(log, replicaExitedMessage, left)) > 0
	})
	r.publish(t, r.next.request)
	const when = "with a stopped process of B able to answer again"
	if len(recordsWith(log, replicaExitedMessage, left)) > 0 {
		// Nothing else keeps the head where it is.
		r.awaitMove(t, r.booted)
		return r.moved(t, r.booted, when)
	}
	next.AwaitRecord(t, replicaUnprovedMessage, map[string]any{"process": process, "lock_held": true})
	r.atA.awaitRefusal(t, r.next.request, process)
	r.requireSilent(t, process)
	if found := r.moved(t, r.booted, when); len(found) > 0 {
		return found
	}

	goOn()
	if got := connection.outcome(t, "an ask on the connection open to the process that was stopped", rolloutAuto); got != "granted" {
		t.Errorf("the process that was stopped answered %s for %s; want it granted", got, rolloutAuto)
	}
	testwait.Until(t, "the process that was stopped to beat again", func() (bool, bool) {
		beats := r.count(t, `select count(*) from policy_replicas where process = $1 and seen_at + live_for >= clock_timestamp()`, process) == 1
		return beats, beats
	})
	r.activates(t, r.next.request)
	if bound := r.count(t, `select count(*) from policy_activations a, jsonb_array_elements(a.processes) p where a.request_id = $1 and p->>'process' = $2`, r.next.request.ID, process); bound != 1 {
		t.Errorf("the receipt names the process that was stopped %d times; want once, since the activation waited until it held the next policy", bound)
	}
	if got := connection.outcome(t, "an ask after the activation on the connection open to the process that was stopped", r.change.probe); got != r.change.after {
		t.Errorf("the process that was stopped answered %s for %s after the activation; want %s", got, r.change.probe, r.change.after)
	}
	return nil
}

// lostAnswer: the activation commits and its answer is lost. The process finds the receipt, commits
// nothing more, and logs it as one that had already committed. The identical request, put to the store
// again, answers that receipt.
func lostAnswer(t *testing.T) {
	r := newRolloutFleet(t)
	database := newLossyDatabase(t, r.databaseURL)
	now := firstPolicy(t)
	next := r.rollout(t, r.addresses(), profileChange().next(t)...)
	a := r.a.launch(t, "a-1", r.binary, append(r.a.prepares(now, next), "BROKER_DATABASE_URL="+database.url)...)
	b := r.b.launch(t, "b-1", r.binary, r.b.prepares(now, next)...)
	r.a.serve(t, a)
	r.b.serve(t, b)
	booted := r.head(t).revision
	r.a.publish(t, next.request)
	testwait.Receive(t, "the commit whose answer is lost", database.lost)
	activated := r.head(t).revision
	if activated == booted {
		t.Fatalf("the head is still at revision %d once the lost commit had landed", booted)
	}
	line := a.AwaitRecord(t, policyActivationFoundMessage, map[string]any{"request_id": next.request.ID})
	receipt := map[string]any{"revision": int(activated), "generation": next.request.ProfileGeneration, "profile_file": next.request.ProfileFileDigest,
		"configuration": next.request.ConfigurationDigest, "apply_commit": next.request.Apply.Commit, "apply_attempt": next.request.Apply.Attempt}
	if !carries(line, receipt) {
		t.Errorf("the line of the activation found is %v; want the receipt, %v", line, receipt)
	}
	for _, p := range []*rolloutProcess{a, b} {
		if lines := recordsWith(p.Log(), policyActivationCommittedMessage, nil); len(lines) != 0 {
			t.Errorf("%s logged %v; want no process to say it committed, since the one that did never learned it", p.pod, lines)
		}
	}
	// The process finds the head already at the policy it asked for, and only reads the receipt. No
	// broker asks the store to activate the same request twice, so the test does, on the same database.
	repeated, committed, err := r.openStore(t).ActivatePolicy(testwait.Context(t), next.request, r.candidateOf(t, next.request))
	if err != nil || committed || repeated.Revision != activated || repeated.Request.ID != next.request.ID {
		t.Errorf("the identical request put to the store again = the receipt of %q at revision %d, committed %t, %v; want that of %q at %d, found and not committed",
			repeated.Request.ID, repeated.Revision, committed, err, next.request.ID, activated)
	}
	requireNoBreach(t, r.activatedOnce(t, next.request, booted))
	if code, stdout, stderr := r.policyCommand(t, policyActivationCommand, "--"+policyActivationRequestFileFlag, r.a.request); code != 0 || !strings.Contains(stdout, `"revision":"`+strconv.FormatInt(activated, 10)+`"`) {
		t.Errorf("reading the receipt = exit %d, %s%s; want 0 with revision %d", code, stdout, stderr, activated)
	}
}

// laterRequests: once a request has committed, one under its id for the next generation is refused
// against its receipt. Once that generation is active, the first request activates nothing, and the
// store refuses a request of the first generation that never committed as older than the policy.
func laterRequests(t *testing.T) {
	r := preparedFleet(t)
	r.a.publish(t, r.next.request)
	activated := r.awaitMove(t, r.booted)
	last := r.rollout(t, r.addresses(), "BROKER_PROFILES_FILE="+profilesFile(t, rolloutProfiles(3, false)))
	// A process is done with an id once it has seen it commit, so the conflicting request is there
	// before the processes that read it start.
	conflicting := last.request
	conflicting.ID = r.next.request.ID
	r.a.publish(t, conflicting)
	a, b := r.a.launch(t, "a-3", r.binary, r.a.prepares(r.own, last)...), r.b.launch(t, "b-3", r.binary, r.b.prepares(r.own, last)...)
	r.a.serve(t, a)
	r.b.serve(t, b)
	r.a.retire(t, r.atA)
	r.b.retire(t, r.atB)
	a.AwaitRecord(t, policyActivationRefusedMessage, map[string]any{"request_id": conflicting.ID})
	st := r.openStore(t)
	ctx := testwait.Context(t)
	if _, committed, err := st.ActivatePolicy(ctx, conflicting, r.candidateOf(t, conflicting)); committed || !errors.Is(err, policyrev.ErrActivationRequest) {
		t.Errorf("the conflicting request put to the store = committed %t, %v; want %v", committed, err, policyrev.ErrActivationRequest)
	}
	if receipt, found, err := st.ReadPolicyActivation(ctx, conflicting.ID); err != nil || !found || receipt.Revision != activated {
		t.Errorf("the receipt of %s after the conflicting request = %+v, %t, %v; want the original receipt at revision %d", conflicting.ID, receipt, found, err, activated)
	}
	requireNoBreach(t, r.moved(t, activated, "with a conflicting request"))

	r.a.publish(t, last.request)
	raised := r.awaitMove(t, activated)
	r.b.publish(t, r.next.request)
	b.AwaitRecord(t, policyActivationUnpreparedMessage, map[string]any{"request_id": r.next.request.ID})
	requireNoBreach(t, r.moved(t, raised, "with the request of an earlier generation"))
	// No process prepares a generation the head has passed, so no broker puts an older request to the
	// store. The test puts one there itself, on the same database, under an id that has no receipt.
	older := askedAgain(r.next.request)
	if _, committed, err := st.ActivatePolicy(ctx, older, r.candidateOf(t, older)); committed || !errors.Is(err, policyrev.ErrActivationSuperseded) {
		t.Errorf("an older request put to the store = committed %t, %v; want it refused: %v", committed, err, policyrev.ErrActivationSuperseded)
	}
	requireNoBreach(t, r.moved(t, raised, "with an older request put to the store"))
	requireNoBreach(t, r.activatedOnce(t, last.request, activated))
}

// refusesStart holds a broker of env to fail its start at c and to leave no row, which would block an
// activation.
func (r *preparedRollout) refusesStart(t *testing.T, c *rolloutCluster, pod, binary, what string, env []string) *rolloutProcess {
	t.Helper()
	p := c.launch(t, pod, binary, env...)
	if err := p.AwaitExit(t); err == nil {
		t.Fatalf("%s exited 0; want its start refused:\n%s", what, p.Log())
	}
	if rows := r.count(t, `select count(*) from policy_replicas where pod=$1`, pod); rows != 0 {
		t.Errorf("%s left %d rows; want none", what, rows)
	}
	return p
}

// databaseRefusesTheStart: the database itself refuses the generation that a broker of the binary
// starts raises by starting. That start fails, and both clusters go on under the old policy.
func databaseRefusesTheStart(t *testing.T, starts string) {
	r := preparedFleet(t)
	early := r.refusesStart(t, r.a, "a-early", starts, "a process that raises the generation by starting", r.own)
	if !strings.Contains(early.Log(), "SQLSTATE 23514") {
		t.Errorf("the start did not report a PostgreSQL check violation:\n%s", early.Log())
	}
	r.unmoved(t, "beside a process whose start the database refused")

	if _, err := r.conn.Exec(testwait.Context(t), `drop trigger policy_head_raise_has_receipt on policy_head`); err != nil {
		t.Fatalf("take the database's guard off: %v", err)
	}
	r.a.launch(t, early.pod, starts, r.own...)
	raised := r.awaitMove(t, r.booted)
	if rows := r.count(t, `select count(*) from policy_revisions r where revision=$1 and profile_generation::text=$2
		and not exists (select from policy_activations a where a.revision=r.revision)`, raised, r.next.request.ProfileGeneration); rows != 1 {
		t.Fatalf("without the guard, revision %d does not hold generation %s without a receipt", raised, r.next.request.ProfileGeneration)
	}
}

// restoredBeforeTheCommit: a process with the mounts of before the preparation serves the active
// policy, and one with other content at the same generation does not start.
func restoredBeforeTheCommit(t *testing.T) {
	r := preparedFleet(t)
	restored := r.b.launch(t, "b-restored", r.binary, r.now...)
	r.b.serve(t, restored)
	r.b.route.remove(r.atB)
	r.unmoved(t, "with only a process of the restored mounts behind B's route")
	r.refusesStart(t, r.b, "b-other-content", r.binary, "a process of other content at the active generation", []string{"BROKER_PROFILES_FILE=" + profilesFile(t, rolloutProfiles(1, true))})
	r.unmoved(t, "beside a process of other content at the active generation")
}

// restoredAfterTheCommit: a process that holds the old policy alone does not start, and one that still
// mounts the old policy beside the new serves the new. The old content comes back only as a higher
// generation, through the same steps.
func restoredAfterTheCommit(t *testing.T) {
	r := preparedFleet(t)
	r.publish(t, r.next.request)
	activated := r.awaitMove(t, r.booted)
	r.refusesStart(t, r.b, "b-downgraded", r.binary, "a process that holds the old policy alone", r.now)
	unapplied := r.b.launch(t, "b-unapplied", r.binary, r.b.prepares(r.now, r.next)...)
	r.b.serve(t, unapplied)
	r.b.retire(t, r.atB)
	if got := r.b.outcome(t, r.change.probe); got != r.change.after {
		t.Errorf("a process that starts after the activation with both policies mounted answered %s for %s; want %s", got, r.change.probe, r.change.after)
	}

	// a's process acts on the request as soon as it serves.
	back := r.rollout(t, r.addresses(), "BROKER_PROFILES_FILE="+profilesFile(t, rolloutProfiles(3, false)))
	r.a.publish(t, back.request)
	a, b := r.a.launch(t, "a-3", r.binary, r.a.prepares(r.own, back)...), r.b.launch(t, "b-3", r.binary, r.b.prepares(r.own, back)...)
	r.a.serve(t, a)
	r.b.serve(t, b)
	a.awaitRefusal(t, back.request, r.processOf(t, unapplied.pod))
	requireNoBreach(t, r.moved(t, activated, "before every process held the earlier policy again"))
	r.a.retire(t, r.atA)
	r.b.retire(t, unapplied)
	r.awaitMove(t, activated)
	r.decides(t, "once the earlier policy is back", r.change.before)
	requireNoBreach(t, r.activatedOnce(t, back.request, activated))
}
