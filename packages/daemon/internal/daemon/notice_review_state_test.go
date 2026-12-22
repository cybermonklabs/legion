package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALegacyParkedRequestAlreadyRaisedWaitsForItsTakeAfterApproval(t *testing.T) {
	t.Parallel()
	r := newCoreRig(t, false, true)
	const issue = "LEGION-1"
	architectClaimOn(t, r.sup, issue, supervise.StateWorking, "ses_owner")
	r.runner.gatedSteps = config.DesignGateRootIssues.Steps()
	gate := record.DesignGate{Issue: issue, Step: record.DesignStepSpec, ArtifactID: "artifact-1", LatestVersion: 3}
	put := func() {
		t.Helper()
		if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.PutGate(ctx, tx, gate)
		}); err != nil {
			t.Fatal(err)
		}
	}
	put()
	id := r.queue(issue, record.ControllerNotice{Kind: record.ParkedDecisionNotice, Role: claim.RoleArchitect,
		Root: issue, Decision: record.DecisionDesignChangesRequested, Ref: "dispatch://LEGION-1/spec",
		Actor: "user:alice", Reason: "Name the rollback.", Version: 3, Artifact: "artifact-1", Review: record.EventMark{Seq: 8, At: r.clock}})
	r.run()
	topic := architectTopic(t, issue)
	published := r.toldOnce(topic, "parked-decision")
	if _, held := r.nextAt(id); !held {
		t.Fatal("Envoy stored the request, but the row already ended before the take")
	}
	approved := 3
	gate.ApprovedVersion = &approved
	gate.ApprovedMark = record.EventMark{Seq: 9, At: r.clock.Add(time.Second)}
	put()
	r.after(time.Minute)
	if _, held := r.nextAt(id); !held {
		t.Fatal("a later approval removed an already raised request before Envoy's take or expiry")
	}
	r.toldOnce(topic, "parked-decision")
	r.report(intake.NoticeReportTaken, topic, published.key)
	if _, held := r.nextAt(id); held {
		t.Fatal("the taken request still has an outbox row")
	}
	r.notOnItsIssue(issue)
	r.untold(controllerRoleTopic)
}

func TestANumberedRoleNoticeRecognizesOnlyItsOwnQueuedStart(t *testing.T) {
	t.Parallel()
	for _, ownStart := range []bool{false, true} {
		name := "the role's first agent has a start"
		if ownStart {
			name = "the numbered agent has a start"
		}
		t.Run(name, func(t *testing.T) {
			r := newCoreRig(t, false, false)
			const issue = "LEGION-1"
			token := mustClaimToken(t, issue, claim.Role(claim.NumberedAgentName(claim.RoleImplementer, 2)))
			start := record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer,
				Generation: readIssue(t, r.pool, issue).Generation}
			if ownStart {
				start.Claim = token
			}
			enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue, start, r.clock.Add(time.Hour)))
			topic := notify.RoleTopicPrefix + string(token)
			r.listener.unhold(topic)
			id := r.queue(issue, record.RoleMessage{Role: string(token), Body: "Only the numbered implementer should see this."})
			r.run()
			_, held := r.nextAt(id)
			posts := r.dispatch.postsOn(issue)
			_, alerts := r.alerts.state()
			if ownStart {
				if !held || len(r.listener.to(topic)) != 1 || len(posts) != 0 || len(alerts) != 0 {
					t.Errorf("its own queued start: held=%t sends=%d posts=%v alerts=%v; want one kept publish and no fallback", held, len(r.listener.to(topic)), posts, alerts)
				}
			} else if held || len(r.listener.to(topic)) != 0 || len(posts) != 1 || len(alerts) != 1 {
				t.Errorf("another claim's queued start: held=%t sends=%d posts=%v alerts=%v; want exactly one issue post and one alert", held, len(r.listener.to(topic)), posts, alerts)
			}
		})
	}
}
