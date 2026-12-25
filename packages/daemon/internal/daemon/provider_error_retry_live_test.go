//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	overloadedProvider = "overloaded"
	filteredProvider   = "filtered"
	malformedProvider  = "malformed"
)

const (
	testerEntry          = 1
	testerPlace          = 3
	providerRestartLimit = 1
)

const ladderSends = 6

const ladderWaitedOut = 3

const ladderDrivenSpan = 2 * time.Second

func ladderDriven(wait time.Duration) (time.Duration, bool) {
	if slices.Contains(ladderDelays[ladderWaitedOut:], wait) {
		return ladderDrivenSpan, true
	}
	return 0, false
}

const ladderTolerance = 45 * time.Second

type providerErrorLive struct {
	liveAgentProof
	clock                    *ladderClock
	ladder, refused, failing string
	stands                   map[string]*providerStandin
	seeded                   []seededIssue
	ladderTask               string
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestAProviderErrorKeepsTheTaskAndTheOperatorRetriesWhatItLeavesLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newProviderErrorLive(t)
	r.notices.holds(string(r.token(r.ladder, claim.RoleArchitect)), "ses-provider-errors-architect")
	r.step("step1-a-529-keeps-the-task-and-walks-the-30-60-120-ladder", r.ladderWalks)
	r.step("step2-the-sixth-turn-is-recorded-without-a-notice", r.outageStaysOnTheIssue)
	r.step("step3-a-content-filter-carries-no-status-and-the-task-goes-again", r.refusalGoesAgain)
	r.step("step4-a-400-fails-the-claim-without-holding-the-issue", r.cannotClearFails)
	r.step("step5-the-operator-stops-retries-and-reads-the-claims", r.operatorDrivesTheClaims)
}

func newProviderErrorLive(t *testing.T) *providerErrorLive {
	t.Helper()
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Skipf("%s is unset, so there is no Oh My Pi for a pane to run; scripts/e2e/provider-error-retry.sh requires it", liveOmpPathEnv)
	}
	proof := newLiveProof(t, "scripts/e2e/provider-error-retry.sh")
	proof.cfg.LaunchFailureLimit = providerRestartLimit
	r := &providerErrorLive{
		liveAgentProof: liveAgentProof{liveProof: proof, omp: omp},
		clock:          &ladderClock{},
		ladder:         proof.cfg.Project + "-1", refused: proof.cfg.Project + "-2", failing: proof.cfg.Project + "-3",
		stands: map[string]*providerStandin{},
	}
	r.seeded = []seededIssue{
		{key: r.ladder, title: "the issue whose provider is overloaded", phase: phase.Planning,
			role: claim.RolePlanner, provider: overloadedProvider, marker: "LADDER-" + randomSuffix(t)},
		{key: r.refused, title: "the issue whose turn a content filter refuses", phase: phase.Implementing,
			role: claim.RoleImplementer, provider: filteredProvider, marker: "WARM-IMPLEMENTER-" + randomSuffix(t)},
		{key: r.failing, title: "the issue whose provider request is malformed", phase: phase.Testing,
			role: claim.RoleTester, provider: malformedProvider, marker: "WARM-TESTER-" + randomSuffix(t)},
	}
	for i, seeded := range r.seeded {
		r.seeded[i].task = "Say the word " + seeded.marker + " and nothing else."
	}
	r.ladderTask = r.seededFor(r.ladder).task
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	r.note("Oh My Pi %s at %s (the pod's build, which is the fleet's pin and not this branch's fetch)",
		strings.TrimSpace(string(version)), omp)

	root := proofCheckoutRoot(t)
	work := t.TempDir()
	r.legion = buildProofLegion(t, root, work)
	home := filepath.Join(work, "omp-home")
	profile := "legion-provider-error-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, root, work, home, profile, omp)
	for _, name := range []string{overloadedProvider, filteredProvider, malformedProvider} {
		r.stands[name] = newProviderStandin(t, name)
	}
	r.writeOmpProfile(home, profile)
	overlays := r.writeOverlays(work)

	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, home, profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	r.rt.overlays = func(token claim.Token) []string { return overlays[token] }

	r.seed()
	watchProviderErrorWrites(&r.liveAgentProof)
	r.daemon = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, r.overrides(), slog.New(r.daemon))
	r.registerController()
	return r
}

func (r *providerErrorLive) registerController() {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret",
		api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("the controller's boot secret = %d %s, want 200", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatalf("decode the controller's boot secret %s: %v", body, err)
	}
	session := "ses_controller_" + randomSuffix(t)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false); status != http.StatusOK {
		t.Fatalf("register the controller = %d %s, want 200", status, body)
	}
	r.notices.holds(string(claim.ControllerToken(r.project)), session)
	r.note("the project's controller is registered as %s and holds its role, so a notice for it is published rather than kept waiting", session)
}

func (r *providerErrorLive) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	o.clock, o.workflowTokens = r.clock, &workflowTokenRecorder{}
	return o
}

func (r *providerErrorLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	for _, seeded := range r.issues() {
		r.board.show(seeded.key, "in_progress")
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, seeded := range r.issues() {
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: seeded.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: seeded.key,
				Project: r.cfg.Project, Title: seeded.title, Phase: seeded.phase, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			}, seeded.phase); err != nil {
				return err
			}
			if seeded.key == r.failing {
				if _, err := recordtest.SeedEntry(ctx, tx, r.records, seeded.key, seeded.role, record.RunEntry{
					Entry: testerEntry, Task: seeded.task, Given: seeded.task, From: phase.Implementing,
				}, time.Time{}); err != nil {
					return err
				}
			}
		}
		return r.admit(ctx, tx, r.ladder, r.refused, r.failing)
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, seeded := range r.issues() {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, seeded.key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", seeded.key, err)
		}
		token := r.token(seeded.key, seeded.role)
		var entry int64
		if seeded.key == r.failing {
			entry = testerEntry
		}
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: r.project, Tree: seeded.key, Issue: seeded.key, Role: seeded.role,
			Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1, GivenEntry: entry,
		}); err != nil {
			t.Fatalf("record the unfinished launch of %s: %v", token, err)
		}
		if err := r.st.PutDelivery(ctx, token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: seeded.task, Generation: 1,
			Phase: seeded.phase, Entry: entry, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the task %s's start left pending: %v", token, err)
		}
		writePrompt(t, r.cfg, token)
	}
	r.note("seeded %s (%s, %s), %s (%s, %s) and %s (%s, %s), each with its worker mid-launch holding the task "+
		"its phase's start left pending, which is the state admission's repair of a slotted worker passes over",
		r.ladder, phase.Planning, overloadedProvider, r.refused, phase.Implementing, filteredProvider,
		r.failing, phase.Testing, malformedProvider)
}

type seededIssue struct {
	key      string
	title    string
	phase    phase.Phase
	role     claim.Role
	provider string
	task     string
	marker   string
}

func (r *providerErrorLive) issues() []seededIssue { return r.seeded }

func (r *providerErrorLive) seededFor(key string) seededIssue {
	r.t.Helper()
	for _, seeded := range r.issues() {
		if seeded.key == key {
			return seeded
		}
	}
	r.t.Fatalf("this proof seeds no issue %s", key)
	return seededIssue{}
}

func (r *providerErrorLive) token(key string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *providerErrorLive) ladderWalks() {
	t := r.t
	token := r.token(r.ladder, claim.RolePlanner)
	r.awaitReady(token)
	marker, task := r.seededFor(r.ladder).marker, r.ladderTask
	sent := []time.Time{r.awaitFirstSend(token, task)}
	r.note("the daemon held the task %q for %s from the moment it booted and sent it at %s",
		task, token, sent[0].Format(time.RFC3339))

	for attempt := 1; attempt < ladderSends; attempt++ {
		delay := ladderDelays[attempt-1]
		within := delay + ladderTolerance
		if driven, ok := ladderDriven(delay); ok {
			within = driven + ladderTolerance
		}
		resent := r.awaitLog("the ladder's send "+strconv.Itoa(attempt+1), within+time.Minute, func(record loggedRecord) bool {
			return record.Message == "supervise: the wait after a provider error is over; the task goes again" &&
				record.at.After(sent[attempt-1])
		})
		armed := r.lastLog(func(record loggedRecord) bool {
			return record.Message == "supervise: this provider error can clear; the task goes to the same session again after a wait" &&
				record.Attrs["attempt"] == float64(attempt)
		})
		if armed == nil {
			t.Fatalf("the daemon armed no wait for send %d of the ladder", attempt+1)
		}
		if wait, want := armed.Attrs["wait"], delay.String(); wait != want {
			t.Fatalf("the ladder armed %v before send %d, want %s", wait, attempt+1, want)
		}
		gap := resent.at.Sub(sent[attempt-1])
		sent = append(sent, resent.at)
		if driven, ok := ladderDriven(delay); ok {
			r.note("send %d came %s after send %d; its %s wait was driven on the daemon's clock to %s",
				attempt+1, gap.Round(time.Second), attempt, delay, driven)
			continue
		}
		if gap < delay || gap > delay+ladderTolerance {
			t.Fatalf("send %d of the ladder came %s after send %d, want between %s and %s",
				attempt+1, gap.Round(time.Millisecond), attempt, delay, delay+ladderTolerance)
		}
		r.note("send %d came %s after send %d, and the daemon had armed %s (cause %q)",
			attempt+1, gap.Round(time.Second), attempt, delay, armed.Attrs["cause"])
	}

	errors := r.logs(func(record loggedRecord) bool {
		return record.Message == providerErroredMessage &&
			record.Attrs["httpStatus"] == float64(529)
	})
	if len(errors) < ladderSends-1 {
		t.Fatalf("the daemon read %d turns ending in a 529, want at least %d", len(errors), ladderSends-1)
	}
	r.note("every turn ended in a 529 the pane reported retryable=%v on model %v",
		errors[0].Attrs["retryable"], errors[0].Attrs["model"])

	held := r.claim(token)
	if held.Pending == nil || held.Pending.Task != task {
		t.Fatalf("%s holds pending %+v, want the task it was given", token, held.Pending)
	}
	if held.State == string(supervise.StateFailed) {
		t.Fatalf("%s failed while the ladder ran: %+v", token, held)
	}
	if issue := r.issue(r.ladder); issue.Phase == phase.Held {
		t.Fatalf("%s was held while the ladder ran: %+v", r.ladder, issue)
	}
	r.note("%s is %s, still holding its task (%d re-sends counted on the delivery), and %s is %s",
		token, held.State, ladderSends-1, r.ladder, r.issue(r.ladder).Phase)
	r.await("the overloaded stand-in to receive every send carrying the task", paneReady, func() bool {
		return r.stands[overloadedProvider].requestsHolding(marker) >= ladderSends
	})
	r.note("the overloaded stand-in answered 529 to %d requests, %d of them carrying the task itself",
		r.stands[overloadedProvider].count(), r.stands[overloadedProvider].requestsHolding(marker))
}

func (r *providerErrorLive) outageStaysOnTheIssue() {
	awaitStoredProviderErrors(&r.liveAgentProof, r.token(r.ladder, claim.RolePlanner), ladderSends)
	if issue := r.issue(r.ladder); issue.Phase == phase.Held {
		r.t.Fatalf("%s was held by the run of provider errors: %+v", r.ladder, issue)
	}
	r.note("%s is still %s; the claim records the failed turns without a hold", r.ladder, r.issue(r.ladder).Phase)
}

func awaitStoredProviderErrors(p *liveAgentProof, token claim.Token, count int) {
	p.t.Helper()
	p.await(fmt.Sprintf("%s's stored provider error count to reach %d", token, count), time.Minute, func() bool {
		held, found, err := p.st.ReadClaim(p.t.Context(), token)
		return err == nil && found && held.ProviderErrorRun >= count
	})
}

func watchProviderErrorWrites(p *liveAgentProof) {
	p.t.Helper()
	audit := pgx.Identifier{"proof_provider_outbox_" + p.cfg.Project}.Sanitize()
	fn := pgx.Identifier{"proof_provider_record_" + p.cfg.Project}.Sanitize()
	trigger := pgx.Identifier{"proof_provider_audit_" + p.cfg.Project}.Sanitize()
	pool := p.st.Pool()
	if _, err := pool.Exec(p.t.Context(), fmt.Sprintf(`
		create table %s (issue text not null, kind text not null);
		create function %s() returns trigger language plpgsql as $body$
		begin
			insert into %s values (new.issue, new.kind);
			return new;
		end;
		$body$;
		create trigger %s after insert on outbox for each row
		when (new.payload->>'kind' = 'provider-errors') execute function %s();
	`, audit, fn, audit, trigger, fn)); err != nil {
		p.t.Fatalf("install provider notice outbox observer: %v", err)
	}
	p.t.Cleanup(func() {
		defer func() {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(`drop trigger %s on outbox; drop function %s(); drop table %s`, trigger, fn, audit)); err != nil {
				p.t.Errorf("remove provider notice outbox observer: %v", err)
			}
		}()
		var queued int
		if err := pool.QueryRow(context.Background(), fmt.Sprintf(`select count(*) from %s
			where issue = $1 or split_part(issue, '-', 1) = $1`, audit), p.cfg.Project).Scan(&queued); err != nil || queued != 0 {
			p.t.Errorf("provider notice rows committed for %s = %d, error %v; want none", p.cfg.Project, queued, err)
		}
		for _, published := range p.notices.acceptedOn(notify.RoleTopicPrefix + string(claim.ControllerToken(p.project))) {
			if strings.HasPrefix(published.Message, "provider-errors on ") {
				p.t.Errorf("the controller received a provider-error notice: %+v", published)
			}
		}
	})
}

func (r *providerErrorLive) refusalGoesAgain() {
	t := r.t
	token := r.token(r.refused, claim.RoleImplementer)
	r.awaitReady(token)
	r.awaitWarmedUp(r.refused)
	r.stands[filteredProvider].arm()
	marker := "FILTERED-" + randomSuffix(t)
	task := "Say the word " + marker + " and nothing else."
	from := r.daemon.count()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		t.Fatalf("deliver the refused task = %d %s, want 200", status, body)
	}
	errored := r.awaitLogFrom("the turn a content filter ended", from, 4*time.Minute, func(record loggedRecord) bool {
		return record.Message == providerErroredMessage &&
			record.Attrs["claim"] == string(token)
	})
	if errored.Attrs["retryable"] != false || errored.Attrs["httpStatus"] != float64(0) {
		t.Fatalf("the refused turn was reported retryable=%v httpStatus=%v, want a plain refusal",
			errored.Attrs["retryable"], errored.Attrs["httpStatus"])
	}
	armed := r.awaitLogFrom("the refusal's wait", from, time.Minute, func(record loggedRecord) bool {
		return record.Message == "supervise: this provider error can clear; the task goes to the same session again after a wait" &&
			record.Attrs["claim"] == string(token)
	})
	if armed.Attrs["wait"] != ladderDelays[0].String() {
		t.Fatalf("the refusal armed %v, want %s", armed.Attrs["wait"], ladderDelays[0])
	}
	cause, _ := armed.Attrs["cause"].(string)
	if cause != "a provider error" {
		t.Fatalf("the refusal's cause is %q, want the words an error with no status gives", cause)
	}
	r.note("the content filter ended the turn with no HTTP status and the daemon armed %v: %q",
		armed.Attrs["wait"], cause)
	started := r.daemon.firstAfter(from, func(record loggedRecord) bool {
		return record.Message == "supervise: a turn started" && record.Attrs["claim"] == string(token) &&
			record.Attrs["delivery"] == errored.Attrs["delivery"]
	})
	if started == nil {
		t.Fatalf("the daemon recorded no start of the turn of delivery %v that the content filter ended",
			errored.Attrs["delivery"])
	}
	sent := started.at

	again := r.awaitLogFrom("the refused task sent again", from, ladderDelays[0]+ladderTolerance+time.Minute, func(record loggedRecord) bool {
		return record.Message == "supervise: the wait after a provider error is over; the task goes again" &&
			record.Attrs["claim"] == string(token)
	})
	gap := again.at.Sub(sent)
	if gap < ladderDelays[0] {
		t.Fatalf("the refused task went again %s after it was first sent, want at least %s", gap.Round(time.Millisecond), ladderDelays[0])
	}
	held := r.claim(token)
	if held.Pending == nil || held.Pending.Task != task {
		t.Fatalf("%s holds pending %+v, want the task it was given", token, held.Pending)
	}
	issue := r.issue(r.refused)
	if issue.Phase != phase.Implementing {
		t.Fatalf("%s is %s, want it still implementing and held for nobody", r.refused, issue.Phase)
	}
	if notices := r.architectNotices(r.refused, "held"); len(notices) != 0 {
		t.Fatalf("%s's architect was told %d held notices, want none", r.refused, len(notices))
	}
	r.note("the task went again %s after the first send, %s still holds it, %s is %s and its architect was told nothing",
		gap.Round(time.Second), token, r.refused, issue.Phase)
}

func (r *providerErrorLive) cannotClearFails() {
	t := r.t
	token := r.token(r.failing, claim.RoleTester)
	r.awaitReady(token)
	r.awaitWarmedUp(r.failing)
	r.requireTesterEntry(token)
	launches := len(r.rt.LaunchesOf(token))
	r.stands[malformedProvider].arm()
	marker := "MALFORMED-" + randomSuffix(t)
	task := "Say the word " + marker + " and nothing else."
	from := r.daemon.count()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		t.Fatalf("deliver the malformed task = %d %s, want 200", status, body)
	}
	errored := r.awaitLogFrom("the turn a malformed request ended", from, 4*time.Minute, func(record loggedRecord) bool {
		return record.Message == providerErroredMessage &&
			record.Attrs["claim"] == string(token)
	})
	if errored.Attrs["retryable"] != false || errored.Attrs["httpStatus"] != float64(400) {
		t.Fatalf("the malformed turn was reported retryable=%v httpStatus=%v, want retryable=false and 400",
			errored.Attrs["retryable"], errored.Attrs["httpStatus"])
	}
	var failed api.OperatorClaim
	r.await("the claim to fail", 4*time.Minute, func() bool {
		failed = r.claim(token)
		return failed.State == string(supervise.StateFailed)
	})
	if failed.Failure == nil || failed.Failure.Cause != supervise.CauseProviderError ||
		failed.Pending == nil || failed.Pending.ID != errored.Attrs["delivery"] || failed.Pending.Task != task {
		t.Fatalf("%s failed with %+v and pending %+v, want the provider failure and its same delivery %v", token,
			failed.Failure, failed.Pending, errored.Attrs["delivery"])
	}
	r.note("the turn ended in HTTP 400 and %s is %s, keeping delivery %s", token, failed.State, failed.Pending.ID)

	topic := notify.RoleTopicPrefix + string(r.token(r.failing, claim.RoleArchitect))
	var died, stopped []record.Notice
	r.await("the architect's worker-died and worker-restarts-stopped notices", 2*time.Minute, func() bool {
		died, stopped = nil, nil
		for _, published := range r.notices.acceptedOn(topic) {
			var notice record.Notice
			if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
				t.Fatalf("decode the architect's notice %q: %v", published.Payload, err)
			}
			switch notice.Kind {
			case "held":
				t.Fatalf("the tester's failure sent a held notice: %+v", notice)
			case "worker-died":
				died = append(died, notice)
			case "worker-restarts-stopped":
				stopped = append(stopped, notice)
			}
		}
		return len(died) > 0 && len(stopped) > 0
	})
	if len(died) != 1 || died[0].Role != claim.RoleTester || died[0].Phase != phase.Testing ||
		died[0].Failure == nil || died[0].Failure.Cause != string(supervise.CauseProviderError) ||
		died[0].Failure.Detail != failed.Failure.Detail {
		t.Fatalf("the architect got worker-died %+v, want one for the tester in testing with failure %+v", died, failed.Failure)
	}
	wantStop := fmt.Sprintf("task default of %s, the claim %s at run %d of the step at place %d, ended at least %d times",
		r.failing, token, testerEntry, testerPlace, providerRestartLimit)
	if len(stopped) != 1 || stopped[0].Role != claim.RoleTester || stopped[0].Phase != phase.Testing ||
		!strings.Contains(stopped[0].Reason, wantStop) {
		t.Fatalf("the architect got worker-restarts-stopped %+v, want one for testing naming %q", stopped, wantStop)
	}
	if got := len(r.rt.LaunchesOf(token)); got != launches || r.claim(token).State != string(supervise.StateFailed) {
		t.Fatalf("%s did not stay failed without another launch: had %d launches, now %d", token, launches, got)
	}
	r.requireTesterEntry(token)
	r.note("%s stayed in testing with no hold; its architect received worker-died (%s) and worker-restarts-stopped: %s",
		r.failing, died[0].Failure.Cause, stopped[0].Reason)
}

func (r *providerErrorLive) requireTesterEntry(token claim.Token) {
	r.t.Helper()
	issue := r.issue(r.failing)
	if issue.Phase != phase.Testing || issue.Generation != 1 || issue.HeldFrom != "" || issue.HoldReason != "" {
		r.t.Fatalf("%s: phase %s, generation %d, held from %q for %q; want testing at generation 1 without a hold",
			r.failing, issue.Phase, issue.Generation, issue.HeldFrom, issue.HoldReason)
	}
	if len(issue.Tasks) != 1 {
		r.t.Fatalf("%s has %d tasks, want one", r.failing, len(issue.Tasks))
	}
	if task := issue.Tasks[0]; task.ID != "default" || task.State != string(record.TaskRunning) ||
		task.Phase != string(phase.Testing) || task.Position != testerPlace || task.PhaseEntry != testerEntry ||
		task.Claim != token {
		r.t.Fatalf("%s has task %+v, want default running at testing place %d, entry %d, on %s",
			r.failing, task, testerPlace, testerEntry, token)
	}
}

func (r *providerErrorLive) operatorDrivesTheClaims() {
	t := r.t
	planner := r.token(r.ladder, claim.RolePlanner)
	before := r.claim(planner)
	r.note("`legion claims stop` on %s, which is %s in session %s", planner, before.State, before.Session)
	r.note("%s", r.legionClaims("stop", "--claim", string(planner)))
	r.await(string(planner)+" to retire", 2*time.Minute, func() bool {
		return r.claim(planner).State == string(supervise.StateRetired)
	})
	r.note("`legion claims list` now reads:\n%s", indentOutput(r.legionClaims("list")))

	r.note("%s", r.legionClaims("retry", "--claim", string(planner), "--fresh-session"))
	r.awaitFreshSession(planner, before.Session)
	var sent string
	r.await("the task "+string(planner)+"'s new session was sent", 2*time.Minute, func() bool {
		if pending := r.claim(planner).Pending; pending != nil {
			sent = pending.Task
		}
		return sent != ""
	})
	if sent != r.ladderTask {
		t.Fatalf("the planner's fresh session was sent %q, want the task its ladder kept, %q", sent, r.ladderTask)
	}
	r.note("the planner's fresh session was sent the task its ladder kept: %q", sent)

	failing := r.token(r.failing, claim.RoleTester)
	stale := r.claim(failing)
	if stale.State != string(supervise.StateFailed) {
		t.Fatalf("%s was %s before the retry, want it still failed at the restart limit", failing, stale.State)
	}
	stand := r.stands[malformedProvider]
	entryTask := r.seededFor(r.failing).task
	sends := stand.requestsHolding(entryTask)
	stand.disarm()
	r.note("`legion claims retry --fresh-session` on %s, which is %s in session %s", failing, stale.State, stale.Session)
	r.note("%s", r.legionClaims("retry", "--claim", string(failing), "--fresh-session"))
	r.awaitFreshSession(failing, stale.Session)
	r.await("the tester's new session to take the stored testing task", 2*time.Minute, func() bool {
		return stand.requestsHolding(entryTask) > sends
	})
	r.requireTesterEntry(failing)
	r.note("%s stayed in testing and the tester's fresh session received entry %d's stored task: %q",
		r.failing, testerEntry, entryTask)
	r.note("`legion claims list` at the end reads:\n%s", indentOutput(r.legionClaims("list")))
}

func (r *providerErrorLive) awaitFreshSession(token claim.Token, old string) {
	t := r.t
	t.Helper()
	var now api.OperatorClaim
	r.await(string(token)+" to run in a session of its own", paneReady, func() bool {
		now = r.claim(token)
		return now.Session != "" && now.Session != old &&
			(now.State == string(supervise.StateReady) || now.State == string(supervise.StateIdle) ||
				now.State == string(supervise.StateWorking))
	})
	launches := r.rt.LaunchesOf(token)
	last := launches[len(launches)-1]
	if last.ResumeSessionFile != "" {
		t.Fatalf("the retry of %s resumed %s, and --fresh-session asked for a new session", token, last.ResumeSessionFile)
	}
	r.note("%s was relaunched with no session to resume and registered %s (was %s)", token, now.Session, old)
}

func (r *providerErrorLive) awaitFirstSend(token claim.Token, task string) time.Time {
	r.t.Helper()
	var at time.Time
	r.await(string(token)+" to be sent the task its start left pending", paneReady, func() bool {
		held := r.claim(token)
		if held.Pending == nil || held.Pending.Task != task || held.Pending.DeliveredAt == nil {
			return false
		}
		at = *held.Pending.DeliveredAt
		return true
	})
	return at
}

func (r *providerErrorLive) awaitWarmedUp(issue string) {
	r.t.Helper()
	seeded := r.seededFor(issue)
	token := r.token(seeded.key, seeded.role)
	r.await(string(token)+" to answer the warm-up task its start left pending", paneReady, func() bool {
		held := r.claim(token)
		return held.Pending == nil && held.State != string(supervise.StateWorking)
	})
	if got := r.stands[seeded.provider].requestsHolding(seeded.marker); got == 0 {
		r.t.Fatalf("the %s stand-in answered no request carrying %s's warm-up task", seeded.provider, token)
	}
	r.note("%s answered the warm-up task its start left pending (%q) and holds nothing, so what it is given next is this step's",
		token, seeded.task)
}

func (r *providerErrorLive) writeOmpProfile(home, profile string) {
	t := r.t
	t.Helper()
	agent := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	var models, enabled strings.Builder
	models.WriteString("# Written by packages/daemon/internal/daemon/provider_error_retry_live_test.go.\nproviders:\n")
	for _, name := range []string{overloadedProvider, filteredProvider, malformedProvider} {
		api := "anthropic-messages"
		base := r.stands[name].url
		if name == filteredProvider {
			api, base = "openai-completions", base+"/v1"
		}
		fmt.Fprintf(&models, "  %s:\n    baseUrl: %s\n    api: %s\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n", name, base, api, name+"-model", name)
		fmt.Fprintf(&enabled, "  - %s\n", standinModel(name))
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), models.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/provider_error_retry_live_test.go.\n"+
			"enabledModels:\n"+enabled.String()+
			"startup:\n  setupWizard: false\n")
}

func (r *providerErrorLive) writeOverlays(work string) map[claim.Token][]string {
	t := r.t
	t.Helper()
	dir := filepath.Join(work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator, "# The operator's pane overlay (runtime.tmux.pi_config_files).\nretry:\n  enabled: false\n")
	overlays := map[claim.Token][]string{}
	for _, seeded := range r.issues() {
		path := filepath.Join(dir, string(seeded.role)+".yml")
		writeRoleOverlay(t, path, standinModel(seeded.provider))
		overlays[r.token(seeded.key, seeded.role)] = []string{operator, path}
	}
	return overlays
}

type providerStandin struct {
	*modelStandin

	mu    sync.Mutex
	armed bool
}

func newProviderStandin(t *testing.T, name string) *providerStandin {
	t.Helper()
	s := &providerStandin{modelStandin: &modelStandin{name: name}, armed: name == overloadedProvider}
	s.serve(t, s)
	return s
}

func (s *providerStandin) arm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = true
}

func (s *providerStandin) disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = false
}

func (s *providerStandin) refusing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.armed
}

func (s *providerStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if _, ok := s.take(w, req); !ok {
		return
	}
	if !s.refusing() {
		s.warmAnswer(w, req)
		return
	}
	switch s.name {
	case overloadedProvider:
		writeOverloaded(w)
	case malformedProvider:
		writeInvalidRequest(w, `{"type":"invalid_request_error","message":"messages: unexpected role"}`)
	case filteredProvider:
		s.streamContentFilter(w)
	}
}

func (s *providerStandin) warmAnswer(w http.ResponseWriter, req *http.Request) {
	if s.name == filteredProvider {
		s.streamCompletion(w, "stop")
		return
	}
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	streamAnthropicText(w, s.name, "WARMED")
}

func (s *providerStandin) streamContentFilter(w http.ResponseWriter) {
	s.streamCompletion(w, "content_filter")
}

func (s *providerStandin) streamCompletion(w http.ResponseWriter, finish string) {
	modelfake.WriteTurn(w, modelfake.Chat, filteredProvider+standinModelID, modelfake.Turn{Text: "I can start on that", Stop: finish})
}

type ladderClock struct {
	supervise.RealClock
}

func (c *ladderClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	if driven, ok := ladderDriven(d); ok {
		d = driven
	}
	return c.RealClock.AfterFunc(d, f)
}
