//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // startRig uses fixtureenv.Live to isolate the environment.
func TestACloseReassessmentReachesItsRecipientLive(t *testing.T) {
	applyReady := make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
	r := startRig(t, rigOptions{script: "scripts/e2e/lib/live-rig.sh", model: rigModelStandin, dispatch: true,
		dispatchEnv: []string{"DISPATCH_EXACT_EDIT_OFFERS=on"},
		supervising: func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			applyReady <- apply
		},
	})
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile = r.scratch.base, r.rt.dispatchTokenFile
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.cfg.ControllerWakeInterval = 30 * time.Second
	key := scratchExactIssue(t, r.scratch, r.cfg.Project, nil).Key
	ask := scratchExactOffer(t, r.scratch.base, key)
	guard := closeRecoveryBasis(t, r.scratch, key, ask)
	architect, controller := r.token(key, claim.RoleArchitect), claim.ControllerToken(r.project)
	r.seed(rigSeed{issue: key, phase: phase.Admitted, role: claim.RoleArchitect, task: rigSmokeTask})
	held := &outboxHold{}
	r.bootWith(func(o *overrides) { o.holdOutbox = held.holds })
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	select {
	case apply = <-applyReady:
	case <-testwait.Context(t).Done():
		t.Fatal("the daemon did not expose the workflow's real intake path")
	}
	pool := r.st.Pool()
	client := closeRecoveryClient(r.scratch.base, r.scratch.token)
	var owner, recipient api.OperatorClaim
	architectMark := "REASSESSMENT-ARCHITECT-" + randomSuffix(t)
	controllerMark := "REASSESSMENT-CONTROLLER-" + randomSuffix(t)
	positive := false

	r.step("live_controller", func() {
		r.awaitReady(architect)
		owner = liveReassessmentRecipient(r, architect)
		recipient = liveReassessmentRecipient(r, controller)
		if owner.Session == recipient.Session || owner.SessionFile == recipient.SessionFile {
			r.fails("session", "the architect and controller must have distinct session transcripts")
		}
		enqueueReassessmentFixture(r.t, pool, r.records, key, record.RoleMessage{Role: string(architect), Body: architectMark})
		enqueueReassessmentFixture(r.t, pool, r.records, key, record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: controllerMark})
		r.await("the real architect's and controller's transcripts to receive their distinct markers", paneReady, func() bool {
			_, ownerCards, ownerErr := readReassessmentTranscript(owner.SessionFile, architectMark)
			_, controllerCards, controllerErr := readReassessmentTranscript(recipient.SessionFile, controllerMark)
			return ownerErr == nil && controllerErr == nil && ownerCards > 0 && controllerCards > 0
		})
		retainReassessmentTranscript(r, "architect-positive", owner.SessionFile, architectMark, 1)
		retainReassessmentTranscript(r, "controller-positive", recipient.SessionFile, controllerMark, 1)
		r.note("live positive: controller session %s read one card with %s; architect session %s read one card with %s",
			recipient.Session, controllerMark, owner.Session, architectMark)
		positive = true
	})

	r.step("stopped_architect", func() {
		if !positive {
			r.fails("live-control", "the real recipient controls did not pass")
		}
		if liveReassessmentRecipient(r, architect).Session != owner.Session {
			r.fails("live-custody", "the original architect stopped before the close fixture queued its suspend")
		}
		pane := r.rt.current(architect)
		if pane == nil {
			r.fails("live-custody", "the original architect has no real process")
		}
		select {
		case <-pane.done:
			r.fails("live-custody", "the original architect process had already ended")
		default:
		}
		held.hold(key, record.OutboxKindSupervise)
		held.hold(key, record.OutboxKindIssueSuspend)
		held.hold(key, record.OutboxKindNotice)
		defer held.release(key)
		ctx := r.t.Context()
		result, err := apply(ctx, "api", "close-reassessment-live-baseline", intake.CloseRoot{Issue: key, Reason: "Reassess the release as a person."})
		if err != nil || result.Refusal != nil {
			r.fails("queue-close", "the real workflow refused the architect's close: %+v, %v", result.Refusal, err)
		}
		suspend := closeReassessmentSuspendRow(r.t, pool, r.project, key, architect)
		var closeID int64
		var original record.StatusWrite
		if err := pool.QueryRow(ctx, `select id, payload from outbox where issue=$1 and kind='dispatch_status'`, key).Scan(&closeID, &original); err != nil {
			r.fails("queue-close", "read the workflow close: %v", err)
		}
		r.await("the real scratch Dispatch refusal to be held durably", time.Minute, func() bool {
			var saved record.ExactCloseWait
			return pool.QueryRow(ctx, `select payload->'exactClose' from outbox where id=$1`, closeID).Scan(&saved) == nil && saved.Guard == guard
		})
		held.releaseRow(suspend)
		r.await("the linger suspend row to end the live architect process", paneReady, func() bool {
			stored, found, err := r.st.ClaimOfProject(ctx, r.project, architect)
			if err != nil || !found || stored.State != supervise.StateSuspended || !recordOf(r.t, pool, r.records, key).Lingers() {
				return false
			}
			select {
			case <-pane.done:
				return true
			default:
				return false
			}
		})
		r.note("linger row %d suspended architect session %s and stopped PID %d", suspend, owner.Session, pane.pid)
		answerCloseRecoveryOffer(r.t, r.scratch, ask)
		var notice int64
		r.await("one pending retirement notice naming the exact ask", time.Minute, func() bool {
			return pool.QueryRow(ctx, `select id from outbox where issue=$1 and kind='notice' and payload->>'kind'='message-refused'
				and strpos(payload->>'reason',$2)>0`, key, ask).Scan(&notice) == nil && notice > 0
		})
		if closeReassessmentNoticeRow(r.t, pool, key, ask) != notice {
			r.fails("retirement-row", "the original ask's pending notice changed before the delivery pass")
		}
		retirement := fmt.Sprintf("Legion retired its close of %s held by dispatch://%s/ask/%s.", key, key, ask)
		var reason string
		if err := pool.QueryRow(ctx, `select payload->>'reason' from outbox where id=$1`, notice).Scan(&reason); err != nil ||
			!strings.HasPrefix(reason, retirement) {
			r.fails("retirement-row", "notice %d did not carry the expected retirement for ask %s: %v", notice, ask, err)
		}
		r.note("retirement notice %d belongs to close row %d and ask %s", notice, closeID, ask)
		held.releaseRow(notice)
		r.await("the exact retirement notice to leave the outbox", paneReady, func() bool {
			var exists bool
			return pool.QueryRow(ctx, `select exists(select 1 from outbox where id=$1)`, notice).Scan(&exists) == nil && !exists
		})
		const after = "REASSESSMENT-AFTER-RETIREMENT-"
		barrier := after + randomSuffix(r.t)
		enqueueReassessmentFixture(r.t, pool, r.records, key, record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: barrier})
		r.await("the same controller to read its post-retirement transcript marker", paneReady, func() bool {
			_, count, err := readReassessmentTranscript(recipient.SessionFile, barrier)
			return err == nil && count == 1
		})
		if liveReassessmentRecipient(r, controller).Session != recipient.Session {
			r.fails("working-controller", "the post-retirement marker did not reach the original controller session")
		}
		ownerData := retainReassessmentTranscript(r, "architect-stopped", owner.SessionFile, architectMark, 1)
		controllerData := retainReassessmentTranscript(r, "controller-after-retirement", recipient.SessionFile, controllerMark, 1)
		requireCloseReassessmentState(r.t, client, pool, r.records, key, closeID, original.Reason)
		if closeReassessmentSurvives(r.t, pool, key, ask, closeID) {
			return
		}
		if !closeReassessmentStopped(r.daemon, notice) {
			r.fails("stopped-delivery", "the baseline did not record the stopped-architect ending for notice %d", notice)
		}
		if countReassessmentCards(ownerData, retirement) != 0 || countReassessmentCards(controllerData, retirement) != 0 {
			r.fails("target-delivery", "retirement notice %d appeared in a recipient transcript", notice)
		}
		for _, session := range []string{owner.Session, recipient.Session} {
			for _, stored := range r.storedFor(session) {
				if bytes.Contains(stored.data, []byte(retirement)) {
					r.fails("target-stored", "the listener kept retirement notice %d for session %s without a transcript card", notice, session)
				}
			}
		}
		r.fails("missing-obligation", "baseline stopped architect lost its pending close reassessment: issue=%s ask=%s close=%d notice=%d controller=%s barrier=%s",
			key, ask, closeID, notice, recipient.Session, barrier)
	})
}

func liveReassessmentRecipient(r *rig, token claim.Token) api.OperatorClaim {
	r.t.Helper()
	var held api.OperatorClaim
	r.await("a live listener role and a real transcript for "+string(token), paneReady, func() bool {
		var ok bool
		held, ok = r.heldClaim(token)
		if !ok || held.Session == "" || !filepath.IsAbs(held.SessionFile) {
			return false
		}
		holder, state, err := r.roleHolder(token)
		return err == nil && holder == held.Session && state == notify.StateLive
	})
	return held
}

func readReassessmentTranscript(path, marker string) ([]byte, int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, 0, fmt.Errorf("empty transcript %s", path)
	}
	for index, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) > 0 && !json.Valid(line) {
			return nil, 0, fmt.Errorf("invalid transcript record %d in %s", index+1, path)
		}
	}
	return data, countReassessmentCards(data, marker), nil
}

func countReassessmentCards(data []byte, marker string) int {
	count := 0
	for _, card := range sessionsReadTranscript(data).envoy {
		if strings.Contains(card, marker) {
			count++
		}
	}
	return count
}

func retainReassessmentTranscript(r *rig, label, path, marker string, want int) []byte {
	r.t.Helper()
	data, count, err := readReassessmentTranscript(path, marker)
	if err != nil || count != want {
		r.fails("transcript-control", "%s contained %d copies of its known marker %s, want %d: %v", label, count, marker, want, err)
	}
	if err := os.WriteFile(filepath.Join(r.evidence, label+".jsonl"), data, 0o600); err != nil {
		r.fails("transcript-evidence", "retain %s: %v", label, err)
	}
	r.note("%s transcript %s read and preserved with marker %s", label, path, marker)
	return data
}

func closeReassessmentStopped(log *recordingLog, id int64) bool {
	return len(log.matching(func(entry loggedRecord) bool {
		return entry.Attrs["row"] == float64(id) && entry.Message == stoppedCloseReassessmentMessage
	})) == 1
}
