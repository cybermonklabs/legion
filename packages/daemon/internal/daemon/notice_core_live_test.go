//go:build e2e

package daemon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	liveNoticeKind        = "pull-request-missing"
	liveNoticeIssueBudget = 120 * time.Second
	liveNoticeTakeBudget  = 3 * time.Minute
	liveNoticeShortKeep   = 2 * time.Minute
	liveNoticeSweepBudget = 5 * time.Minute
)

// TestANoticeItsRecipientCannotTakeReachesItsIssuePageAndOneAlertLive inserts only the original
// outbox rows. The daemon's real outbox and report consumer carry them through the listener and
// Dispatch. The negative control sends moveOn's notice to the controller instead: the no-publish
// and no-controller checks must see a request under the original row's dedupe key.
func TestANoticeItsRecipientCannotTakeReachesItsIssuePageAndOneAlertLive(t *testing.T) {
	// Not parallel: it sets LEGION_ALERT_TOPIC for the whole process with t.Setenv (startNoticeCoreLive), and it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	p := startNoticeCoreLive(t)
	var absent liveNotice
	p.step("an-absent-architect-gets-no-publish", func() {
		p.holder(p.controller)
		p.requireAbsent(p.absentIssue)
		absent = p.raise(p.absentIssue, false)
		p.noPublish(absent, absent.raised.Add(liveNoticeIssueBudget))
	})
	p.step("its-issue-page-holds-the-message", func() {
		p.issueMessage(absent, absent.raised, absent.raised.Add(liveNoticeIssueBudget))
	})
	p.step("one-alert-per-notice", func() {
		p.oneAlert(absent)
	})
	p.step("a-suspended-architect-the-same", func() {
		token := p.token(p.suspendedIssue, claim.RoleArchitect)
		if held := p.claim(token); held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByOperator) {
			p.fails("operator-suspension", "%s is %s by %s, want suspension by the operator", token, held.State, held.SuspendedBy)
		}
		n := p.raise(p.suspendedIssue, false)
		deadline := n.raised.Add(liveNoticeIssueBudget)
		p.noPublish(n, deadline)
		p.issueMessage(n, n.raised, deadline)
		p.oneAlert(n)
	})
	p.step("a-running-architect-takes-it-once", func() {
		held := p.holder(p.architect)
		n := p.raise(p.runningIssue, false)
		answer := p.awaitPublish(n, http.StatusOK, false)
		p.taken(n, held, rigEventID([]byte(answer.answer)))
	})
	p.step("a-lost-answer-holds-and-is-not-sent-again", func() {
		held := p.holder(p.architect)
		resume := p.withholdRole(held.Session)
		defer resume()
		n := p.raise(p.runningIssue, true)
		answer := p.awaitPublish(n, http.StatusAccepted, true)
		copy := p.keptOnce(n, answer)
		p.heldAcrossRetry(n)
		p.oneKeptLog(n, rigEventID(copy.data))
		p.noFallback(n)
		if got := len(p.reports(n)); got != 0 {
			p.fails("before-release", "row %d has %d reports while its role has no listener holder", n.id, got)
		}
		resume()
		p.taken(n, held, rigEventID(copy.data))
	})
	p.step("a-dead-letter-moves-it-on", func() {
		p.d.stop()
		p.boot(liveNoticeShortKeep)
		held := p.holder(p.architect)
		resume := p.withholdRole(held.Session)
		defer resume()
		n := p.raise(p.runningIssue, false)
		answer := p.awaitPublish(n, http.StatusAccepted, false)
		copy := p.keptOnce(n, answer)
		keep, err := time.ParseDuration(answer.keepFor)
		if err != nil || keep < time.Minute || keep > liveNoticeShortKeep {
			p.fails("short-keep", "row %d keep_for = %q, want between one minute and %s", n.id, answer.keepFor, liveNoticeShortKeep)
		}
		var kept struct {
			Until int64 `json:"kept_until"`
		}
		if err := json.Unmarshal([]byte(answer.answer), &kept); err != nil || kept.Until <= 0 {
			p.fails("short-keep", "listener did not report a kept deadline for row %d: %s (%v)", n.id, answer.answer, err)
		}
		expires := time.UnixMilli(kept.Until)
		p.noFallback(n)
		deadline := copy.at.Add(liveNoticeShortKeep + liveNoticeSweepBudget)
		report := p.awaitReport(n, "envoy.dead-letter.", rigEventID(copy.data), deadline)
		if report.issued().Before(expires) || report.stored.After(deadline) {
			p.fails("dead-letter-clock", "row %d: stored at %s with keep %s, expires at %s, dead letter stored at %s (deadline %s)", n.id, copy.at, keep, expires, report.stored, deadline)
		}
		p.issueMessage(n, report.issued(), report.stored.Add(liveNoticeIssueBudget))
		p.oneAlert(n)
		p.onlyPublish(n, http.StatusAccepted, false)
		if got := rigCards(held.SessionFile, n.marker); len(got) != 0 {
			p.fails("no-take", "expired row %d reached session %s: %q", n.id, held.Session, got)
		}
	})
	p.step("the-controller-got-nothing", func() {
		p.noController()
	})
}

type liveNotice struct {
	id            int64
	issue, marker string
	raised        time.Time
	createdAt     time.Time
}

func (n liveNotice) key() string { return record.OutboxPublishKey(n.id, n.createdAt) }

func liveNoticeAlertKey(project string, id int64, createdAt time.Time) string {
	return fmt.Sprintf("legion/%s/outbox/%d/%d", project, id, createdAt.UnixMicro())
}

type noticeCoreLive struct {
	*rig
	pub                                       *rigPublishes
	alerts                                    *pubsubStandin
	alertRoute                                *alertline.Route
	absentIssue, suspendedIssue, runningIssue string
	architect, controller                     claim.Token
	rows                                      []liveNotice
}

func startNoticeCoreLive(t *testing.T) *noticeCoreLive {
	t.Helper()
	broker := sharedScratchBroker()
	front, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = front.Close() })
	opts := rigOptions{script: "scripts/e2e/notice-core-rig.sh", model: rigModelStandin, dispatch: true,
		headListener: true, frontListener: front,
		listenerEnv: broker.listenerEnv("http://" + front.Addr().String())}
	if binary := os.Getenv("NOTICE_CORE_RIG_LISTENER_BINARY"); binary != "" {
		revision := os.Getenv("NOTICE_CORE_RIG_LISTENER_REVISION")
		if _, err := hex.DecodeString(revision); err != nil || len(revision) != 40 {
			t.Fatal("NOTICE_CORE_RIG_LISTENER_REVISION must name the prebuilt listener's full commit")
		}
		checkRigListenerBuild(t, binary, revision)
		opts.headListener, opts.listenerBinary = false, binary
	} else if os.Getenv("NOTICE_CORE_RIG_LISTENER_REVISION") != "" {
		t.Fatal("NOTICE_CORE_RIG_LISTENER_REVISION requires NOTICE_CORE_RIG_LISTENER_BINARY")
	}
	r := startRig(t, opts)
	if r.listener == nil {
		t.Fatal("the notice proof needs a receipt-capable listener")
	}
	t.Cleanup(func() {
		writeProofFile(t, filepath.Join(r.evidence, "notice-listener.log"), r.listener.Output())
	})
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile = r.scratch.base, r.rt.dispatchTokenFile
	r.cfg.DispatchTokenBroker = true
	// The daemon trades its machine credential; the local panes still use the rig's bearer.
	r.rt.environment = append(r.rt.environment, "ENVOY_TOKEN_FILE="+r.cfg.EnvoyTokenFile)
	useScratchBrokerListener(&r.cfg)
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon

	p := &noticeCoreLive{rig: r, pub: r.front.recordPublishes(), alerts: &pubsubStandin{}, controller: claim.ControllerToken(r.project)}
	const topic = "projects/scratch-project/topics/notice-core-rig"
	mux := http.NewServeMux()
	mux.Handle("POST /v1/"+topic+":publish", p.alerts)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Setenv(alertline.TopicVariable, topic)
	p.alertRoute, err = alertRouteFromEnvironment(t.Context(), slog.New(r.daemon), r.cfg.Project, option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	// Standard boot builds its ambient route before applying the fixture override. Leave it
	// without a topic so it cannot try to open an authenticated cloud client.
	t.Setenv(alertline.TopicVariable, "")

	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Notice core live rig"}, nil)
	p.absentIssue = p.scratchIssue("Architect absent")
	p.suspendedIssue = p.scratchIssue("Architect suspended by the operator")
	p.runningIssue = p.scratchIssue("Architect running")
	p.architect = r.token(p.runningIssue, claim.RoleArchitect)
	p.seedUnavailable()
	r.seed(rigSeed{issue: p.runningIssue, phase: phase.Merging, role: claim.RoleArchitect, task: rigSmokeTask})
	p.boot(0)
	return p
}

func (p *noticeCoreLive) boot(keep time.Duration) {
	p.rig.bootWith(func(o *overrides) {
		o.noticeAlerts = p.alertRoute
		o.noticeKeep = keep
	})
}

func (p *noticeCoreLive) scratchIssue(title string) string {
	key := firstMessageIssue(p.t, p.rig, title, false)
	dispatchCall(p.t, p.scratch.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "in_progress"}, nil)
	return key
}

func (p *noticeCoreLive) seedUnavailable() {
	ctx := p.t.Context()
	keys := []string{p.absentIssue, p.suspendedIssue}
	if err := store.Transact(ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range keys {
			if _, err := seedIssueAt(ctx, tx, p.records, record.Issue{Key: key, Tree: key,
				Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: p.cfg.Project,
				Phase: phase.Merging, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "U", LastDispatchSeq: 1, HandedOver: true}, phase.Merging); err != nil {
				return err
			}
		}
		return p.admit(ctx, tx, keys...)
	}); err != nil {
		p.t.Fatalf("seed unavailable architects' issues: %v", err)
	}
	for _, key := range keys {
		if _, err := p.st.OpenTreeLifecycle(ctx, p.project, key, treelifecycle.AuthorityWorkflow); err != nil {
			p.t.Fatalf("open %s's lifecycle: %v", key, err)
		}
	}
	token := p.token(p.suspendedIssue, claim.RoleArchitect)
	if _, err := p.st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: p.project, Tree: p.suspendedIssue, Issue: p.suspendedIssue,
		Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByOperator, Session: "ses_notice_core_suspended",
		BootTokenHash: supervise.HashBootToken(randomSuffix(p.t))}); err != nil {
		p.t.Fatalf("record the operator-suspended architect: %v", err)
	}
}

func (p *noticeCoreLive) requireAbsent(key string) {
	token := p.token(key, claim.RoleArchitect)
	if held, ok := p.heldClaim(token); ok {
		p.fails("absent", "%s already has a %s claim", token, held.State)
	}
	if err := store.Transact(p.t.Context(), p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := p.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("%s is missing from the daemon", key)
		}
		run, err := p.records.RoleRun(ctx, tx, token, *issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		if why, pending := workflow.ArchitectStartPending(*issue, 0, run); pending {
			return fmt.Errorf("%s %s", token, why)
		}
		return nil
	}); err != nil {
		p.fails("no-start", "want an absent architect with no queued start: %v", err)
	}
}

func (p *noticeCoreLive) raise(issue string, drop bool) liveNotice {
	n := liveNotice{issue: issue, marker: "RIG-NOTICE-" + randomSuffix(p.t), raised: time.Now().UTC()}
	row, err := record.NewOutboxRow(issue, record.Notice{Kind: liveNoticeKind, Role: claim.RoleArchitect, Reason: n.marker}, n.raised)
	if err == nil {
		err = store.Transact(p.t.Context(), p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if n.id, err = p.records.EnqueueID(ctx, tx, row); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `select created_at from outbox where id = $1`, n.id).Scan(&n.createdAt); err != nil {
				return err
			}
			if drop {
				p.pub.dropNextAccepted(n.key())
			}
			return nil
		})
	}
	if err != nil || n.id == 0 {
		p.fails("raise", "enqueue %s notice on %s: row %d, %v", liveNoticeKind, issue, n.id, err)
	}
	p.rows = append(p.rows, n)
	p.note("raised %s row %d on %s at %s (key %s, marker %s)", liveNoticeKind, n.id, issue, n.raised.Format(time.RFC3339Nano), n.key(), n.marker)
	return n
}

func (p *noticeCoreLive) holder(token claim.Token) api.OperatorClaim {
	session := p.registered("registration", token)
	var held api.OperatorClaim
	var owner, state string
	var err error
	if !testwait.Holds(time.Minute, time.Second, func() bool {
		held, _ = p.heldClaim(token)
		owner, state, err = p.roleHolder(token)
		return held.Session == session && held.SessionFile != "" && owner == session && state == notify.StateLive &&
			(held.State == string(supervise.StateReady) || held.State == string(supervise.StateIdle) || held.State == string(supervise.StateWorking))
	}) {
		p.fails("live-holder", "%s daemon=%s/%s; listener=%s/%s (%v), want the live session %s", token, held.Session, held.State, owner, state, err, session)
	}
	return held
}

// withholdRole uses the listener's real removal route. The daemon's own architect claim keeps
// running, but a heartbeat cannot reclaim its Envoy role before the kept copy is observed.
func (p *noticeCoreLive) withholdRole(session string) func() {
	p.front.blockRole(p.architect)
	resume := func() { p.front.unblockRole(p.architect) }
	p.t.Cleanup(resume)
	ctx, cancel := context.WithTimeout(p.t.Context(), 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, p.listenerURL+"/v1/interests/"+url.PathEscape(session), nil)
	if err != nil {
		p.fails("release-envoy-role", "build request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+p.listenerToken)
	response, err := rigListenerClient.Do(request)
	if err != nil {
		p.fails("release-envoy-role", "remove %s's interests: %v", session, err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		p.fails("release-envoy-role", "remove %s's interests: HTTP %d, want 204", session, response.StatusCode)
	}
	if !testwait.Holds(15*time.Second, 250*time.Millisecond, func() bool {
		holder, _, err := p.roleHolder(p.architect)
		return err == nil && holder == ""
	}) {
		p.fails("release-envoy-role", "listener still has a holder of %s (daemon claim is %s)", p.architect, session)
	}
	return resume
}

func (p *noticeCoreLive) rowLeft(n liveNotice) bool {
	var exists bool
	if err := p.st.Pool().QueryRow(p.t.Context(), `select exists (select 1 from outbox where id = $1)`, n.id).Scan(&exists); err != nil {
		p.fails("read-row", "read outbox row %d: %v", n.id, err)
	}
	return !exists
}

func (p *noticeCoreLive) noPublish(n liveNotice, until time.Time) {
	if !testwait.Holds(time.Until(until), 250*time.Millisecond, func() bool { return len(p.pub.of(n.key())) != 0 || p.rowLeft(n) }) {
		p.fails("no-publish", "row %d neither settled nor reached the listener before %s", n.id, until)
	}
	if attempts := p.pub.of(n.key()); len(attempts) != 0 {
		p.fails("no-publish", "unavailable architect's row %d reached %s: HTTP %d", n.id, attempts[0].topic, attempts[0].status)
	}
	p.note("row %d ended with no publish", n.id)
}

type liveNoticeMessage struct {
	ID        string    `json:"id"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

func (p *noticeCoreLive) issueMessages(n liveNotice) []liveNoticeMessage {
	if n.id == 0 {
		p.fails("row", "no raised notice was available for this check")
	}
	var threads []struct {
		Message liveNoticeMessage `json:"message"`
	}
	dispatchCall(p.t, p.scratch.base, http.MethodGet, "/api/v1/issues/"+n.issue+"/messages", nil, &threads)
	var found []liveNoticeMessage
	for _, thread := range threads {
		if strings.Contains(thread.Message.Body, n.marker) {
			found = append(found, thread.Message)
		}
	}
	return found
}

func (p *noticeCoreLive) issueMessage(n liveNotice, after, until time.Time) {
	var found []liveNoticeMessage
	if !testwait.Holds(time.Until(until), 500*time.Millisecond, func() bool {
		found = p.issueMessages(n)
		return len(found) > 0
	}) {
		p.fails("issue-message", "%s's message list has no post of row %d by %s", n.issue, n.id, until)
	}
	want := fmt.Sprintf("Legion could not give this notice to the architect of %s, so it is written here.", n.issue)
	if len(found) != 1 || found[0].ID == "" || !strings.HasPrefix(found[0].Body, want) ||
		found[0].CreatedAt.Before(after.Truncate(time.Millisecond)) || found[0].CreatedAt.After(until) {
		p.fails("issue-message", "row %d's Dispatch posts = %+v, want one with lead-in %q and time in [%s, %s]", n.id, found, want, after, until)
	}
	p.note("Dispatch issue %s message %s at %s: %s", n.issue, found[0].ID, found[0].CreatedAt.Format(time.RFC3339Nano), found[0].Body)
}

func (p *noticeCoreLive) alertMessages(n liveNotice) []map[string]string {
	_, messages := p.alerts.state()
	key := liveNoticeAlertKey(p.cfg.Project, n.id, n.createdAt)
	var found []map[string]string
	for _, message := range messages {
		if message["key"] == key || strings.Contains(message["instructions"], n.marker) {
			found = append(found, message)
		}
	}
	return found
}

func (p *noticeCoreLive) oneAlert(n liveNotice) {
	if n.id == 0 {
		p.fails("row", "no raised notice was available for this check")
	}
	if !testwait.Holds(liveNoticeIssueBudget, 250*time.Millisecond, func() bool { return p.rowLeft(n) }) {
		p.fails("row-ended", "row %d did not finish both fallback effects", n.id)
	}
	found := p.alertMessages(n)
	key := liveNoticeAlertKey(p.cfg.Project, n.id, n.createdAt)
	if len(found) != 1 || found[0]["key"] != key || found[0]["once_id"] != key || !strings.Contains(found[0]["summary"], liveNoticeKind+" on "+n.issue) ||
		!strings.Contains(found[0]["instructions"], n.marker) {
		p.fails("one-alert", "topic got %+v for row %d, want one notification keyed %q with kind %s, issue %s and the notice's reason", found, n.id, key, liveNoticeKind, n.issue)
	}
	if got := p.issueMessages(n); len(got) != 1 {
		p.fails("issue-once", "row %d has %d issue posts after settlement", n.id, len(got))
	}
	p.note("deployment topic got %+v", found[0])
}

func (p *noticeCoreLive) noFallback(n liveNotice) {
	if posts, alerts := p.issueMessages(n), p.alertMessages(n); len(posts) != 0 || len(alerts) != 0 {
		p.fails("no-fallback", "row %d has %d issue posts and %d alerts", n.id, len(posts), len(alerts))
	}
}

func (p *noticeCoreLive) awaitPublish(n liveNotice, status int, dropped bool) rigPublish {
	if !testwait.Holds(time.Until(n.raised.Add(liveNoticeTakeBudget)), 250*time.Millisecond, func() bool { return len(p.pub.of(n.key())) != 0 }) {
		p.fails("publish", "no publish of row %d reached the listener", n.id)
	}
	return p.onlyPublish(n, status, dropped)
}

func (p *noticeCoreLive) onlyPublish(n liveNotice, status int, dropped bool) rigPublish {
	seen := p.pub.of(n.key())
	if len(seen) != 1 {
		p.fails("one-publish", "row %d reached the listener %d times, want one: %+v", n.id, len(seen), seen)
	}
	answer := seen[0]
	wanted := notify.RoleTopicPrefix + string(p.architect)
	if (answer.topic != wanted && answer.topic != notify.RoleTopicPrefix+p.cfg.Project+"."+string(p.architect)) ||
		answer.status != status || answer.dropped != dropped || rigEventID([]byte(answer.answer)) == "" {
		p.fails("publish-answer", "row %d: %+v, want a real HTTP %d acceptance for %s, answer dropped=%t", n.id, answer, wanted, dropped)
	}
	p.note("listener accepted row %d on %s at %s: HTTP %d, keep_for=%s, answer dropped=%t: %s", n.id, answer.topic, answer.at.Format(time.RFC3339Nano), answer.status, answer.keepFor, answer.dropped, answer.answer)
	return answer
}

func (p *noticeCoreLive) keptOnce(n liveNotice, answer rigPublish) storedMessage {
	var found []storedMessage
	event := rigEventID([]byte(answer.answer))
	for _, name := range []string{string(p.architect), p.cfg.Project + "." + string(p.architect)} {
		for _, msg := range p.nats.storedOn("notifications.envoy.kept.for.*.role." + name) {
			var envelope struct {
				Key string `json:"dedupe_key"`
			}
			if err := json.Unmarshal(msg.data, &envelope); err != nil {
				p.fails("kept-wire", "decode kept copy at JetStream sequence %d: %v", msg.seq, err)
			}
			if envelope.Key == n.key() {
				found = append(found, msg)
			}
		}
	}
	if len(found) != 1 || rigEventID(found[0].data) != event || !strings.Contains(string(found[0].data), n.marker) {
		p.fails("kept-once", "JetStream held %d kept copies of row %d's event %s, want one with its marker", len(found), n.id, event)
	}
	p.note("listener stored row %d once (JetStream %d at %s): %s", n.id, found[0].seq, found[0].at.Format(time.RFC3339Nano), found[0].data)
	return found[0]
}

func (p *noticeCoreLive) oneKeptLog(n liveNotice, event string) {
	var lines []map[string]any
	if !testwait.Holds(5*time.Second, 250*time.Millisecond, func() bool {
		lines = nil
		for _, line := range loggedMessages(p.t, p.listener.Output(), "listener publish role send") {
			if line["dedupe_key"] == n.key() {
				lines = append(lines, line)
			}
		}
		return len(lines) > 0
	}) || len(lines) != 1 || lines[0]["reason"] != "kept" || lines[0]["event_id"] != event {
		p.fails("listener-kept-once", "listener recorded %v under row %d's key, want one kept result for %s", lines, n.id, event)
	}
	p.note("listener recorded one kept publish under %s: %+v", n.key(), lines[0])
}

func (p *noticeCoreLive) heldAcrossRetry(n liveNotice) {
	var attempts int
	if !testwait.Holds(time.Minute, 250*time.Millisecond, func() bool {
		if len(p.pub.of(n.key())) != 1 {
			p.fails("no-republish", "row %d was published again before any take", n.id)
		}
		var state []byte
		err := p.st.Pool().QueryRow(p.t.Context(), `select state from core_obligation_tables where project = $1 and core = 'notice'`, p.cfg.Project).Scan(&state)
		if err != nil {
			p.fails("held-state", "read notice core state: %v", err)
		}
		var run noticeRun
		if err := json.Unmarshal(state, &run); err != nil {
			p.fails("held-state", "decode notice core state: %v", err)
		}
		x, held := heldNotice(run.State, record.NoticeID(n.id))
		if err := p.st.Pool().QueryRow(p.t.Context(), `select attempts from outbox where id = $1`, n.id).Scan(&attempts); err != nil {
			p.fails("held-row", "row %d must wait for an actual take, read attempts: %v", n.id, err)
		}
		return held && !x.Awaiting && x.Attempts == 1 && attempts >= 2
	}) {
		p.fails("held-across-retry", "row %d did not remain held through its next outbox attempt (attempts %d)", n.id, attempts)
	}
	p.note("row %d remained held after a second outbox attempt and no second publish", n.id)
}

type liveNoticeReport struct {
	EventID         string `json:"event_id"`
	Source          string `json:"source"`
	SourceEventID   string `json:"source_event_id"`
	SourceDedupeKey string `json:"source_dedupe_key"`
	Topic           string `json:"topic"`
	DedupeKey       string `json:"dedupe_key"`
	Payload         string `json:"payload"`
	IssuedAt        int64  `json:"issued_at"`
	stored          time.Time
	raw             json.RawMessage
}

func (r liveNoticeReport) issued() time.Time { return time.UnixMilli(r.IssuedAt).UTC() }

func (p *noticeCoreLive) reports(n liveNotice) []liveNoticeReport {
	subject := "notifications.legion." + p.cfg.Project + ".reports"
	var found []liveNoticeReport
	for _, msg := range p.nats.storedOn(subject) {
		var report liveNoticeReport
		if err := json.Unmarshal(msg.data, &report); err != nil {
			p.fails("report-wire", "decode %s at stream sequence %d: %v", subject, msg.seq, err)
		}
		if report.SourceDedupeKey == n.key() {
			report.stored = msg.at
			report.raw = msg.data
			found = append(found, report)
		}
	}
	return found
}

func (p *noticeCoreLive) awaitReport(n liveNotice, prefix, event string, until time.Time) liveNoticeReport {
	var reports []liveNoticeReport
	if !testwait.Holds(time.Until(until), time.Second, func() bool { reports = p.reports(n); return len(reports) > 0 }) {
		p.fails("real-report", "no %s report on notifications.legion.%s.reports for %s by %s", prefix, p.cfg.Project, n.key(), until)
	}
	report := reports[0]
	role := string(p.architect) + "."
	if len(reports) != 1 || report.Source != "envoy" || report.Topic != "notifications.legion."+p.cfg.Project+".reports" ||
		report.EventID == "" || event == "" || report.SourceEventID != event || report.IssuedAt <= 0 || report.stored.After(until) ||
		(!strings.HasPrefix(report.DedupeKey, prefix+role) && !strings.HasPrefix(report.DedupeKey, prefix+p.cfg.Project+"."+role)) {
		p.fails("real-report", "row %d: reports %+v, want exactly one %s report for original Envoy event %s and role %s", n.id, reports, prefix, event, p.architect)
	}
	if !testwait.Holds(time.Minute, 250*time.Millisecond, func() bool {
		var processed bool
		if err := p.st.Pool().QueryRow(p.t.Context(), `select exists (select 1 from processed_events where source = 'envoy' and event_id = $1)`, report.EventID).Scan(&processed); err != nil {
			p.fails("report-consumer", "check report %s in intake table: %v", report.EventID, err)
		}
		return processed
	}) {
		p.fails("report-consumer", "daemon did not consume scoped report %s for row %d", report.EventID, n.id)
	}
	writeProofFile(p.t, filepath.Join(p.evidence, fmt.Sprintf("notice-report-%d.json", n.id)), string(report.raw)+"\n")
	p.note("daemon consumed %s for row %d (stored at %s): %s, original event %s", report.Topic, n.id, report.stored.Format(time.RFC3339Nano), report.DedupeKey, report.SourceEventID)
	return report
}

func (p *noticeCoreLive) taken(n liveNotice, held api.OperatorClaim, event string) {
	report := p.awaitReport(n, "envoy.receipt.", event, time.Now().Add(liveNoticeTakeBudget))
	if !strings.Contains(report.Payload, "Session "+held.Session+", which holds role ") {
		p.fails("receipt-holder", "row %d's receipt does not name the architect's session %s: %q", n.id, held.Session, report.Payload)
	}
	var cards []string
	if !testwait.Holds(time.Minute, 250*time.Millisecond, func() bool {
		cards = rigCards(held.SessionFile, n.marker)
		return len(cards) > 0 && p.rowLeft(n)
	}) || len(cards) != 1 || p.claim(p.architect).Session != held.Session {
		p.fails("taken-once", "row %d: session %s transcript has %d matching cards, row ended=%t; want one card and the row ended", n.id, held.Session, len(cards), p.rowLeft(n))
	}
	p.note("session %s took row %d once: %s", held.Session, n.id, cards[0])
	answer := p.pub.of(n.key())[0]
	p.onlyPublish(n, answer.status, answer.dropped)
	p.noFallback(n)
}

func (p *noticeCoreLive) noController() {
	if len(p.rows) == 0 {
		p.fails("no-probes", "no notice rows were raised")
	}
	held := p.holder(p.controller)
	copies := p.nats.storedOn("notifications.agent." + held.Session)
	var wrong []string
	for _, n := range p.rows {
		for _, attempt := range p.pub.of(n.key()) {
			if strings.HasSuffix(attempt.topic, string(p.controller)) {
				wrong = append(wrong, n.key()+" on "+attempt.topic)
			}
		}
		for _, copy := range copies {
			if strings.Contains(string(copy.data), n.marker) {
				wrong = append(wrong, n.key()+" stored for "+held.Session)
			}
		}
	}
	if len(wrong) != 0 {
		p.fails("controller-copy", "the live controller got notices: %v", wrong)
	}
	p.note("no controller publish or stored copy of the %d raised notices", len(p.rows))
	if len(p.rows) != 5 {
		p.fails("probe-count", "%d notice rows reached the proof, want five", len(p.rows))
	}
}
