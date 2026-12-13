package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// bootIntakeRig is the bus rig (busRig) whose daemon a test can boot with its settle held
// (startDaemonHeldAtSettle), to read what the consumers do while the settle has not ended.

type bootIntakeRig struct {
	*busRig
	held *heldDaemon
}

func newBootIntakeRig(t *testing.T) *bootIntakeRig {
	t.Helper()
	return &bootIntakeRig{busRig: newBusRig(t)}
}

// stopForRestart stops the running daemon and readies the next boot on the same store and stream,
// with fresh ports and a fresh runtime, as busRig.restart does before it boots.
func (r *bootIntakeRig) stopForRestart() {
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.rt, r.built = fake.NewRuntime(), &built{}
	r.rt.InPod = true
}

// bootHeld boots the daemon over the rig's store with every settle step held.
func (r *bootIntakeRig) bootHeld(tune ...func(*overrides)) {
	r.t.Helper()
	o := r.bootOverrides()
	for _, change := range tune {
		change(&o)
	}
	r.held = startDaemonHeldAtSettle(r.t, r.cfg, o, slog.New(slog.NewJSONHandler(r.logs, nil)))
	r.d = r.held.d
}

// acknowledgedDuringSettle waits until the daemon's durable consumer of kind consumer (dispatch,
// github or wake) acknowledged the stream's message seq, and fails the test where the settle had
// been let go or the daemon had started by then.
func (r *bootIntakeRig) acknowledgedDuringSettle(consumer string, seq uint64, what string) {
	r.t.Helper()
	name := "legion-go-" + r.cfg.Project + "-" + consumer
	stream, err := r.js.Stream(r.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatal(err)
	}
	testwait.Eventually(r.t, what+" while the settle is held", func() bool {
		durable, err := stream.Consumer(r.t.Context(), name)
		return err == nil && durable.CachedInfo().AckFloor.Stream >= seq
	})
	r.held.requireHeld(r.t, what)
}

// Duplicate delivery (c-boot-faults): an event the stopped daemon applied, delivered again as a new
// stream message under the same event id, as a lost acknowledgement leaves it, applies no second
// time while the settle is held. The count is of applies whose handlers run (dropConsumedEvent,
// asked once at each such apply), so an idempotent handler cannot hide a second apply.
func TestAnEventTheStoppedDaemonAppliedIsAppliedOnceWhileTheSettleIsHeld(t *testing.T) {
	t.Parallel()
	r := newBootIntakeRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Implementing))
	token, err := claim.NewToken(r.project, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.AdmitClaim(t.Context(), supervise.Claim{Token: token, Project: r.project, Tree: key, Issue: key,
		Role: claim.RoleImplementer, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	event := r.issueUpdated(key, "in_progress", 2).with(map[string]any{"title": "a title a person changed", "changed": []string{"title"}})
	r.store(event)
	var applies atomic.Int64
	count := func(o *overrides) {
		o.dropConsumedEvent = func(fact intake.Fact) bool {
			if issue, ok := fact.(intake.DispatchIssue); ok && issue.Key == key && issue.Seq == event.Seq {
				applies.Add(1)
			}
			return false
		}
	}
	r.boot(count)
	r.applied(event)
	if got := applies.Load(); got != 1 {
		t.Fatalf("the first daemon applied dispatch-%d %d times, want once", event.ID, got)
	}

	r.stopForRestart()
	if _, err := r.st.Pool().Exec(t.Context(), `insert into claim_launches (claim, generation) values ($1, 1)
		on conflict (claim, generation) do nothing`, string(token)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(t.Context(), `delete from processed_events where source = $1 and event_id = $2`,
		terminalSource, launchEventID(token, 1)); err != nil {
		t.Fatal(err)
	}
	r.bootHeld(count)
	seq := r.publish(event)
	r.acknowledgedDuringSettle("dispatch", seq, "the second delivery of an event the stopped daemon applied acknowledged")
	var marks int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`,
		intake.DispatchEventID(event.ID)).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	if got := applies.Load(); got != 1 || marks != 1 {
		t.Fatalf("dispatch-%d applied %d times with %d processed marks once its second delivery was acknowledged, want one apply and one mark",
			event.ID, got, marks)
	}
	r.held.letGo(t)
	if got := applies.Load(); got != 1 {
		t.Fatalf("dispatch-%d applied %d times once the settle ended, want once", event.ID, got)
	}
}

func (r *bootIntakeRig) countSQL(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(r.t.Context(), query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *bootIntakeRig) execSQL(query string, args ...any) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(r.t.Context(), query, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *bootIntakeRig) launchesOf(token claim.Token) int {
	n := 0
	for _, method := range []string{"Spawn", "Resume"} {
		for _, call := range r.rt.CallsOf(method) {
			if call.Spec.Claim == token {
				n++
			}
		}
	}
	return n
}
func (r *bootIntakeRig) seedLiveClaim(key string, role claim.Role, generation uint64) (supervise.Claim, string) {
	r.t.Helper()
	token, err := claim.NewToken(r.project, key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	bootToken := "live-" + randomSuffix(r.t)
	c := supervise.Claim{Token: token, Project: r.project, Tree: key, Issue: key, Role: role,
		Generation: generation, ServingGeneration: 1, State: supervise.StateReady,
		Session: "ses_" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl",
		PluginContract: api.DaemonAPIVersion(), BootTokenHash: supervise.HashBootToken(bootToken),
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:" + randomSuffix(r.t),
			Tmux: &runtime.TmuxLocator{Window: "@" + string(token), Pane: "%" + string(token)}}}
	if _, err := r.st.AdmitClaim(r.t.Context(), c); err != nil {
		r.t.Fatal(err)
	}
	writePrompt(r.t, r.cfg, token)
	return c, bootToken
}

func (r *bootIntakeRig) unmarkLaunches(c supervise.Claim, generations int) {
	r.t.Helper()
	for generation := 1; generation <= generations; generation++ {
		r.execSQL(`insert into claim_launches (claim, generation, role_profile, confirmed_at) values ($1, $2, $3, now())
			on conflict (claim, generation) do update set role_profile = excluded.role_profile, confirmed_at = excluded.confirmed_at`,
			string(c.Token), generation, c.LaunchProfile)
		r.execSQL(`delete from processed_events where source = $1 and event_id = $2`, terminalSource, launchEventID(c.Token, uint64(generation)))
	}
}

// dropLeftoverStarts deletes the start rows the first boot queued for key and stopped before
// running, such as the phase task its terminal replay gives a ready worker (readyWorkerTask): run
// after the restart, such a row resumes a released claim by rule, and the test could not tell that
// launch from the effect of the event it delivers.
func (r *bootIntakeRig) dropLeftoverStarts(key string) {
	r.t.Helper()
	r.execSQL(`delete from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, key)
}

func (r *bootIntakeRig) publishWake(id string, payload map[string]any) uint64 {
	r.t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		r.t.Fatal(err)
	}
	const subject = "notifications.legion.wake"
	return r.publishEnvelope(subject, map[string]any{"event_id": id, "source": "envoy", "source_event_id": id,
		"topic": subject, "dedupe_key": id, "issued_at": time.Now().UnixMilli(), "payload_summary": id,
		"payload": string(raw), "trace_id": id})
}

func (r *bootIntakeRig) publishRoleWake(c supervise.Claim, id string, at time.Time) uint64 {
	return r.publishWake(id, map[string]any{"kind": "role_message", "role": string(c.Token), "at": at.UnixMilli()})
}

func TestTwoEventsOfOneIssueApplyInTheirOrderWhileTheSettleIsHeld(t *testing.T) {
	t.Parallel()
	r := newBootIntakeRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Implementing))
	c, _ := r.seedLiveClaim(key, claim.RoleImplementer, 3)
	r.boot()
	r.stopForRestart()
	r.unmarkLaunches(c, 3)
	r.bootHeld()
	first := r.issueUpdated(key, "backlog", 2)
	second := r.issueUpdated(key, "backlog", 3).with(map[string]any{"title": "the title after the stop", "changed": []string{"title"}})
	r.store(first)
	r.store(second)
	r.publish(first)
	seq := r.publish(second)
	r.acknowledgedDuringSettle("dispatch", seq, "both ordered events of the replay-held claim acknowledged")
	var firstAt, secondAt time.Time
	for i, target := range []*time.Time{&firstAt, &secondAt} {
		id := []int64{first.ID, second.ID}[i]
		if err := r.st.Pool().QueryRow(t.Context(), `select processed_at from processed_events where source = 'dispatch' and event_id = $1`,
			intake.DispatchEventID(id)).Scan(target); err != nil {
			t.Fatal(err)
		}
	}
	if !firstAt.Before(secondAt) {
		t.Fatalf("the first event committed at %s, the second at %s; want the stop before the title change", firstAt, secondAt)
	}
	got := r.recorded(key)
	if got.LastDispatchSeq != 3 || got.Title != "the title after the stop" || got.Status != "backlog" {
		t.Fatalf("the two ordered events left %+v, want backlog and the changed title at sequence 3", got)
	}
	if n := r.countSQL(`select count(*) from outbox where issue = $1 and kind = 'supervise'`, key); n == 0 {
		t.Fatal("the first event queued no supervision effect for its replay-held claim")
	}
	r.held.letGo(t)
	testwait.Eventually(t, "the first event's stop to reach its restored claim after settle", func() bool {
		held, found, err := r.st.ReadClaim(t.Context(), c.Token)
		return err == nil && found && held.State != supervise.StateReady
	})
}

func (r *bootIntakeRig) markRelease(c supervise.Claim) {
	r.t.Helper()
	r.execSQL(`insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ($1, $2, 1, 18, 20, 22, 0, $3, '{}'::text[], now())`, r.project, c.Issue, string(c.Role))
}

func (r *bootIntakeRig) finishRelease(c supervise.Claim) {
	r.t.Helper()
	if _, _, err := r.st.RecordPodRelease(r.t.Context(), store.PodRelease{Project: r.project, Issue: c.Issue, Generation: 1,
		Roles: []string{string(c.Role)}, At: time.Now().UTC()}); err != nil {
		r.t.Fatal(err)
	}
	r.execSQL(`update claims set state = 'suspended', suspended_by = 'released', locator = null where token = $1`, string(c.Token))
	r.execSQL(`delete from issue_releases where project = $1 and issue = $2`, r.project, c.Issue)
}

func TestAFactForAClaimWhoseReplayIsHeldTakesEffectOnceAcrossASecondStop(t *testing.T) {
	t.Parallel()
	r := newBootIntakeRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Implementing))
	c, _ := r.seedLiveClaim(key, claim.RoleImplementer, 3)
	r.boot()
	r.stopForRestart()
	r.dropLeftoverStarts(key)
	r.unmarkLaunches(c, 3)
	r.markRelease(c)
	r.bootHeld()
	id := r.cfg.Project + "-release-report"
	r.publishRoleWake(c, id, time.Now().UTC())
	next := r.publishWake(id+"-next", map[string]any{"kind": "listener_ready", "at": time.Now().UnixMilli()})
	r.acknowledgedDuringSettle("wake", next, "the release-blocked wake and its following event acknowledged")
	if rows := r.countSQL(`select count(*) from outbox where kind = 'listener_wake_apply' and issue = $1`, key); rows != 1 {
		t.Fatalf("durable deferred listener effects = %d, want one before the second stop", rows)
	}
	if marks := r.countSQL(`select count(*) from processed_events where source = 'envoy' and event_id = $1`, id); marks != 1 {
		t.Fatalf("original listener fact marks = %d, want one before the second stop", marks)
	}
	r.stopForRestart()
	r.finishRelease(c)
	hellos := r.helloEveryLaunch(c.Token)
	r.boot()
	testwait.Eventually(t, "the accepted wake's one resume after another daemon stop", func() bool {
		return r.launchesOf(c.Token) > 0
	})
	hello := testwait.Receive(t, "the resumed claim's real hello", hellos)
	if hello.err != nil {
		t.Fatal(hello.err)
	}
	sh := newTestShim(t, hello.conn)
	sh.lines = hello.reader
	readyClaim(t, r.d, r.rt, c.Token)
	prompt := sh.prompt()
	if !strings.Contains(prompt.Message, string(c.Token)) {
		t.Fatalf("the resumed claim received %q, want the listener wake's task", prompt.Message)
	}
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	testwait.Eventually(t, "the accepted listener effect and its start to finish", func() bool {
		return r.countSQL(`select count(*) from outbox where issue = $1 and
			(kind = 'listener_wake_apply' or kind = 'supervise' and payload->>'op' = 'start')`, key) == 0
	})
	if n := r.launchesOf(c.Token); n != 1 {
		t.Fatalf("launches after the second stop = %d, want one", n)
	}
	if n := r.countSQL(`select count(*) from pod_resumes where issue = $1 and kind = 'role_message'`, key); n != 1 {
		t.Fatalf("accepted wake resumes = %d, want one", n)
	}
	if got := r.d.claim(c.Token); got.Pending == nil {
		t.Fatal("the resumed claim holds no task, want the accepted wake's task")
	}
}

func (r *bootIntakeRig) queueStart(c supervise.Claim) int64 {
	r.t.Helper()
	var id int64
	r.seed("the unrun start left by the stopped daemon", func(ctx context.Context, tx pgx.Tx) error {
		row := mustOutboxRow(r.t, c.Issue, record.SuperviseRequest{Op: "start", Tree: c.Tree, Claim: c.Token,
			Role: c.Role, Generation: c.ServingGeneration}, time.Now().UTC())
		var err error
		id, err = r.records.EnqueueID(ctx, tx, row)
		return err
	})
	return id
}

func TestAWakeForAClaimTheBootStartsYieldsOneLaunch(t *testing.T) {
	t.Parallel()
	r := newBootIntakeRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Implementing))
	c, _ := r.seedLiveClaim(key, claim.RoleImplementer, 3)
	r.boot()
	r.stopForRestart()
	r.unmarkLaunches(c, 3)
	r.execSQL(`update claims set state = 'suspended', suspended_by = 'released', locator = null where token = $1`, string(c.Token))
	r.queueStart(c)
	r.cfg.WorkerBootTimeout = time.Second
	hellos := r.helloEveryLaunch(c.Token)
	r.bootHeld(func(o *overrides) { o.clock = nil })
	id := r.cfg.Project + "-wake-beside-unrun-start"
	seq := r.publishRoleWake(c, id, time.Now().UTC())
	r.acknowledgedDuringSettle("wake", seq, "the wake for a claim whose start the boot owes acknowledged")
	reached, _ := r.held.hold.reachedAt(settleCatchUps)
	// The settle stays held past the three-second registration deadline a start run during it would
	// arm, so a launch made before the settle ends shows as a second generation.
	timer := time.NewTimer(time.Until(reached.Add(10 * time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal("the test ended inside the ten seconds the settle is held")
	}
	r.held.requireHeld(t, "the ten seconds of the held settle ended")
	if n := r.launchesOf(c.Token); n != 0 {
		t.Fatalf("%d launches of %s ran while the settle was held, want none", n, c.Token)
	}
	released := time.Now()
	r.held.letGo(t)
	testwait.Eventually(t, "the launch of "+string(c.Token)+" once the settle ended", func() bool {
		return r.launchesOf(c.Token) != 0
	})
	hello := testwait.Receive(t, "the one launch's real hello acknowledged after settle", hellos)
	if hello.err != nil || hello.at.Before(released) {
		t.Fatalf("hello acknowledged at %s, settle released at %s: %v", hello.at, released, hello.err)
	}
	launch := lastLaunch(t, r.rt, c.Token)
	readyClaim(t, r.d, r.rt, c.Token)
	testwait.Eventually(t, "the start rows of "+key+" to drain", func() bool {
		return r.countSQL(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, key) == 0
	})
	if n := r.launchesOf(c.Token); n != 1 || launch.Generation != c.Generation+1 {
		t.Fatalf("%d launches of %s, the last at generation %d; want one at generation %d", n, c.Token, launch.Generation, c.Generation+1)
	}
}

func (r *bootIntakeRig) seedOpenImplementerRun(c supervise.Claim) {
	r.t.Helper()
	place := record.StepPlace{Task: "default", Kind: "step", Place: 2}
	r.seed("the kept open step and its generation-bounded start totals", func(ctx context.Context, tx pgx.Tx) error {
		at := time.Now().UTC().Add(-time.Minute)
		_, err := r.records.RaiseStepStarts(ctx, tx, c.Issue, place, func(starts int64) record.StepRecord {
			return record.StepRecord{ID: workflow.StepID(c.Issue, 1, place, starts), Task: place.Task, Kind: place.Kind, Step: place.Place,
				Role: string(c.Role), Type: "implementation", Agent: string(c.Token), Generation: 1, StartedAt: &at}
		})
		if err != nil {
			return err
		}
		return r.records.KeepStartTotals(ctx, tx, c.Issue, place, record.StartTotals{Generation: c.Generation, Live: true, FromZero: c.Generation})
	})
}

func (r *bootIntakeRig) openImplementerStart(key string) record.StepStart {
	r.t.Helper()
	var start record.StepStart
	r.seed("reading the implementer's open run", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		start, err = r.records.StepStarts(ctx, tx, key, record.StepPlace{Task: "default", Kind: "step", Place: 2})
		return err
	})
	return start
}

func TestAReplayedLaunchLeavesTheNewerFactOfItsClaimStanding(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"stop", "resume", "review"} {
		t.Run(variant, func(t *testing.T) {
			r := newBootIntakeRig(t)
			key := r.key(1)
			at := phase.Implementing
			if variant == "review" {
				at = phase.Reviewing
			}
			r.seedRoot(r.rootAt(key, at))
			c, _ := r.seedLiveClaim(key, claim.RoleImplementer, 3)
			r.seedOpenImplementerRun(c)
			var reviewer supervise.Claim
			if variant == "review" {
				reviewer, _ = r.seedLiveClaim(key, claim.RoleReviewer, 3)
				r.seed("the current pull request and reviewer's entry", func(ctx context.Context, tx pgx.Tx) error {
					if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: liveRepo, Number: 42,
						Branch: claim.IssueBranch(key), Base: "main", HeadSHA: repositoriesGitHubHead, State: record.PullRequestOpen}); err != nil {
						return err
					}
					return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewer.Token, Entry: 1})
				})
			}
			r.boot()
			r.stopForRestart()
			r.dropLeftoverStarts(key)
			r.unmarkLaunches(c, 3)
			r.execSQL(`update claim_launches set role_profile = case when generation < 2 then 'profile-a' else 'profile-b' end where claim = $1`, string(c.Token))
			if variant == "resume" {
				r.execSQL(`update claims set state = 'suspended', suspended_by = 'released', locator = null where token = $1`, string(c.Token))
			}
			r.bootHeld()
			var id, source string
			switch variant {
			case "stop":
				event := r.issueUpdated(key, "backlog", 2)
				r.store(event)
				id, source = intake.DispatchEventID(event.ID), "dispatch"
				r.acknowledgedDuringSettle("dispatch", r.publish(event), "the newer stop acknowledged before launch replay")
			case "resume":
				id, source = r.cfg.Project+"-newer-resume", "envoy"
				r.acknowledgedDuringSettle("wake", r.publishRoleWake(c, id, time.Now().UTC()), "the newer resume acknowledged before launch replay")
				if n := r.countSQL(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, key); n != 1 {
					t.Fatalf("the newer wake queued %d starts, want one before launch replay", n)
				}
			case "review":
				id, source = r.cfg.Project+"-newer-review", "github"
				payload, err := json.Marshal(map[string]string{"kind": "review", "repo": liveRepo, "number": "42", "action": "submitted",
					"state": "changes_requested", "commit_id": repositoriesGitHubHead, "head_sha": repositoriesGitHubHead,
					"author": reviewAppLogin, "body": "Please fix the implementation." + legionEntryFooter(reviewer.Session, repositoriesGitHubHead, 1),
					"body_truncated": "false", "review_id": "1001", "submitted_at": time.Now().UTC().Format(time.RFC3339)})
				if err != nil {
					t.Fatal(err)
				}
				subject := r.githubSubjectPrefix() + ".pr.42.review"
				seq := r.publishEnvelope(subject, map[string]any{"event_id": id, "source": source, "source_event_id": id, "topic": subject,
					"dedupe_key": id, "issued_at": time.Now().UnixMilli(), "payload_summary": id, "payload": string(payload), "trace_id": id})
				r.acknowledgedDuringSettle("github", seq, "the newer changes-requested review acknowledged before launch replay")
				if got := r.recorded(key).Phase; got != phase.Implementing {
					t.Fatalf("the newer review left phase %s, want implementing before launch replay", got)
				}
			}
			before := r.openImplementerStart(key)
			r.held.letGo(t)
			testwait.Eventually(t, "every held launch row to receive its replay mark", func() bool {
				return r.countSQL(`select count(*) from processed_events where source = $1 and event_id = any($2::text[])`,
					terminalSource, []string{launchEventID(c.Token, 1), launchEventID(c.Token, 2), launchEventID(c.Token, 3)}) == 3
			})
			if n := r.countSQL(`select count(*) from processed_events where source = $1 and event_id = $2`, source, id); n != 1 {
				t.Fatalf("the newer %s fact has %d marks, want one", variant, n)
			}
			switch variant {
			case "stop":
				if got := r.recorded(key); got.Status != "backlog" || r.openImplementerStart(key).Run == record.RunOpen {
					t.Fatalf("launch replay overturned the stop: issue %+v, run %+v", got, r.openImplementerStart(key))
				}
			case "resume":
				testwait.Eventually(t, "the newer wake's launch after replay", func() bool {
					return r.launchesOf(c.Token) != 0
				})
			case "review":
				after := r.openImplementerStart(key)
				if after.Run != record.RunOpen || after.Starts != before.Starts || after.StartTotals == nil || after.StartTotals.Generation != c.Generation {
					t.Fatalf("replay replaced the review's open run: before %+v, after %+v; want the same run at launch %d", before, after, c.Generation)
				}
				if got := r.recorded(key).Phase; got != phase.Implementing {
					t.Fatalf("launch replay overturned the review's implementing phase: %s", got)
				}
			}
			if n := r.launchesOf(c.Token); n > 1 {
				t.Fatalf("the newer %s fact and old launch replay started %d generations, want at most one", variant, n)
			}
		})
	}
}

func TestTheRootOwedAtTheStopIsAdmittedByTheBootsRankReadWhileTheSettleIsHeld(t *testing.T) {
	t.Parallel()
	r := newBootIntakeRig(t)
	r.cfg.AdmissionCap = 1
	holder, waiting := r.key(1), r.key(2)
	r.seedRoot(r.rootAt(holder, phase.Implementing))
	r.seed("the occupied admission slot", func(ctx context.Context, tx pgx.Tx) error {
		return r.admit(ctx, tx, holder)
	})
	r.board.place(waiting, "todo", "", true)
	r.boot(func(o *overrides) { o.owedRest = time.Hour })
	arrived := r.issueUpdated(waiting, "todo", 1)
	r.store(arrived)
	r.applied(arrived)
	testwait.Eventually(t, "the root waiting behind the occupied slot before the stop", func() bool {
		return r.countSQL(`select count(*) from issues where key = $1`, waiting) == 1 &&
			r.countSQL(`select count(*) from slots where issue = $1`, waiting) == 0
	})
	move := r.issueUpdated(holder, "done", 2)
	r.store(move)
	r.applied(move)
	r.stopForRestart()
	r.board.place(holder, "done", "", true)
	r.logs = &syncBuffer{}
	r.bootHeld()
	testwait.Eventually(t, "the root owed at the stop admitted while the settle remains held", func() bool {
		return r.countSQL(`select count(*) from slots where issue = $1`, waiting) == 1
	})
	r.held.requireHeld(t, "the root owed at the stop admitted")
	var admittedBy string
	for _, line := range loggedMessages(t, r.logs.String(), "admission: pass") {
		if n, _ := line["admitted"].(float64); n > 0 {
			admittedBy = fmt.Sprint(line["fact"])
			break
		}
	}
	if admittedBy != "intake.RankDecisionRead" && admittedBy != "intake.DaemonBooted" {
		t.Fatalf("the root owed at the stop was admitted by %q, want RankDecisionRead or DaemonBooted", admittedBy)
	}
}

func TestAReplayedFailureAfterAWakeQueuedTheArchitectsStartQueuesNoSecondStart(t *testing.T) {
	t.Parallel()
	r := newBootIntakeRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Accepting))
	c, _ := r.seedLiveClaim(key, claim.RoleArchitect, 3)
	r.boot()
	r.stopForRestart()
	r.execSQL(`update claims set state = 'failed', locator = null where token = $1`, string(c.Token))
	c.State, c.Locator = supervise.StateFailed, nil
	r.execSQL(`delete from processed_events where source = $1 and event_id = $2`, terminalSource, terminalEventID(c, c.State))
	r.bootHeld(func(o *overrides) {
		o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindSupervise }
	})
	r.execSQL(`delete from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, key)
	// The failure snapshot was taken before the hold; this fixture completes a release before
	// that old failure's turn, so the listener observes the released target first.
	r.execSQL(`update claims set state = 'suspended', suspended_by = 'released' where token = $1`, string(c.Token))
	id := r.cfg.Project + "-architect-wake"
	r.acknowledgedDuringSettle("wake", r.publishRoleWake(c, id, time.Now().UTC()), "the wake for the architect whose failure replay is held acknowledged")
	starts := func() int {
		return r.countSQL(`select count(*) from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start' and payload->>'role' = 'architect'`, key)
	}
	if n := starts(); n != 1 {
		t.Fatalf("the wake queued %d architect starts before the failed snapshot's replay, want one", n)
	}
	r.held.letGo(t)
	testwait.Eventually(t, "the failed architect's stored terminal fact replayed", func() bool {
		return r.processedAs(terminalSource, terminalEventID(c, c.State))
	})
	if n := starts(); n != 1 {
		t.Fatalf("the replayed failure left %d architect starts beside the wake's one start, want one", n)
	}
}

func TestAWakeInAReleaseIsAcknowledgedDuringTheSettleAndTakesEffectOnceAfterAnotherStop(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{
		"release_completes", "release_cancels_with_resume", "release_cancels_live", "original_report_expires",
		"duplicate_report", "second_stop_after_acceptance", "effect_commits_finish_fails", "newer_run",
		"newer_session", "newer_stop", "newer_review", "reversed_due_reports",
	} {
		t.Run(scenario, func(t *testing.T) {
			r := newBootIntakeRig(t)
			key := r.key(1)
			r.seedRoot(r.rootAt(key, phase.Implementing))
			c, _ := r.seedLiveClaim(key, claim.RoleImplementer, 3)
			r.boot()
			r.stopForRestart()
			r.dropLeftoverStarts(key)
			r.unmarkLaunches(c, 3)
			r.markRelease(c)
			var finishFailed atomic.Bool
			tune := func(o *overrides) {
				o.outboxSweep = 10 * time.Millisecond
				if scenario == "effect_commits_finish_fails" {
					o.failOutboxFinish = func(row record.OutboxRow) error {
						if string(row.Kind) == "listener_wake_apply" && finishFailed.CompareAndSwap(false, true) {
							return fmt.Errorf("the accepted wake's effect committed but its row finish did not")
						}
						return nil
					}
				}
			}
			r.bootHeld(tune)
			id := r.cfg.Project + "-" + scenario
			at := time.Now().UTC().Truncate(time.Millisecond)
			wake := map[string]any{"kind": "role_message", "role": string(c.Token), "at": at.UnixMilli()}
			if scenario == "newer_session" {
				wake = map[string]any{"kind": "agent_message", "session": c.Session, "at": at.UnixMilli()}
			}
			r.publishWake(id, wake)
			if scenario == "duplicate_report" {
				r.publishWake(id, wake)
			}
			if scenario == "reversed_due_reports" {
				r.publishRoleWake(c, id+"-second", at.Add(time.Millisecond))
			}
			nextID := id + "-following"
			next := r.publishWake(nextID, map[string]any{"kind": "listener_ready", "at": time.Now().UnixMilli()})
			r.acknowledgedDuringSettle("wake", next, "the release-held listener report and its following event accepted")
			expectedRows := 1
			if scenario == "reversed_due_reports" {
				expectedRows = 2
			}
			if n := r.countSQL(`select count(*) from outbox where issue = $1 and kind = 'listener_wake_apply'`, key); n != expectedRows {
				t.Fatalf("accepted wake rows = %d, want %d", n, expectedRows)
			}
			if n := r.countSQL(`select count(*) from processed_events where source = 'envoy' and event_id = $1`, id); n != 1 {
				t.Fatalf("original report's processed marks = %d, want one", n)
			}
			var originalAt, followingAt time.Time
			for i, mark := range []*time.Time{&originalAt, &followingAt} {
				event := []string{id, nextID}[i]
				if err := r.st.Pool().QueryRow(t.Context(), `select processed_at from processed_events where source = 'envoy' and event_id = $1`, event).Scan(mark); err != nil {
					t.Fatal(err)
				}
			}
			if !originalAt.Before(followingAt) {
				t.Fatalf("source acceptance at %s did not precede the following report at %s", originalAt, followingAt)
			}
			if n := r.launchesOf(c.Token); n != 0 {
				t.Fatalf("%d launches ran before settle/reconcile completed, want none", n)
			}
			r.stopForRestart()
			validResume := true
			switch scenario {
			case "release_cancels_with_resume":
				r.execSQL(`update claims set state = 'suspended', suspended_by = 'released', locator = null where token = $1`, string(c.Token))
				r.queueStart(c)
				r.execSQL(`delete from issue_releases where issue = $1`, key)
			case "release_cancels_live":
				validResume = false
				r.execSQL(`delete from issue_releases where issue = $1`, key)
			case "original_report_expires":
				validResume = false
				old := at.Add(-16 * time.Minute).Format(time.RFC3339Nano)
				r.execSQL(`update outbox set payload = jsonb_set(payload, '{at}', to_jsonb($2::text)) where kind = 'listener_wake_apply' and issue = $1`, key, old)
			case "newer_run":
				validResume = false
				r.execSQL(`update issues set generation = generation + 1 where key = $1`, key)
				r.finishRelease(c)
			case "newer_session":
				validResume = false
				r.execSQL(`update claims set session = 'ses_replacement' where token = $1`, string(c.Token))
				r.finishRelease(c)
			case "newer_stop":
				validResume = false
				r.finishRelease(c)
				r.execSQL(`update claims set suspended_by = 'operator' where token = $1`, string(c.Token))
			case "newer_review":
				validResume = false
				r.execSQL(`update issues set phase = 'reviewing' where key = $1`, key)
				r.finishRelease(c)
			case "reversed_due_reports":
				r.execSQL(`update outbox set next_at = case when id = (select min(id) from outbox where issue = $1 and kind = 'listener_wake_apply')
					then now() + interval '30 seconds' else now() end where issue = $1 and kind = 'listener_wake_apply'`, key)
				r.finishRelease(c)
			default:
				r.finishRelease(c)
			}
			r.bootHeld(tune)
			r.held.letGo(t)
			if scenario == "reversed_due_reports" {
				// The later row's executor has had a turn; its synthetic fact cannot pass the
				// earlier row merely because that row's next_at was later.
				testwait.Eventually(t, "the reverse-due later report durably waiting for the lower-id report", func() bool {
					return r.countSQL(`select count(*) from outbox where id = (select max(id) from outbox where issue = $1 and kind = 'listener_wake_apply')
						and lease_until is null and next_at > now()`, key) == 1
				})
				if n := r.countSQL(`select count(*) from processed_events where source = 'outbox' and event_id like $1`, "listener-wake:"+key+":%"); n != 0 {
					t.Fatalf("%d deferred effects passed the earlier report before it was due", n)
				}
				r.execSQL(`update outbox set next_at = now() where issue = $1 and kind = 'listener_wake_apply'`, key)
			}
			if scenario == "effect_commits_finish_fails" {
				testwait.Eventually(t, "the injected finish refusal after the effect committed", finishFailed.Load)
				r.execSQL(`update outbox set next_at = now(), lease_until = null where issue = $1 and kind = 'listener_wake_apply'`, key)
			}
			testwait.Eventually(t, "every accepted listener effect finished after settle", func() bool {
				return r.countSQL(`select count(*) from outbox where issue = $1 and kind = 'listener_wake_apply'`, key) == 0
			})
			launches := r.launchesOf(c.Token)
			if validResume {
				testwait.Eventually(t, "the valid accepted listener effect's single resume", func() bool {
					return r.launchesOf(c.Token) != 0
				})
				launches = r.launchesOf(c.Token)
				if launches != 1 {
					t.Fatalf("valid accepted effects launched %d processes, want one", launches)
				}
			} else if launches != 0 {
				t.Fatalf("an obsolete, expired or already-live target caused %d replacement launches", launches)
			}
			if n := r.countSQL(`select count(*) from pod_resumes where issue = $1`, key); n > 1 {
				t.Fatalf("accepted listener reports took %d resumes, want at most one", n)
			}
		})
	}
}

func TestTheSettleRunsBesideTheConsumersAndHoldsHellosAndRelaunchesForIt(t *testing.T) {
	t.Parallel()
	r := newBootIntakeRig(t)
	var claims []supervise.Claim
	var terminalIDs []string
	var launchIDs []string
	var helloToken string
	for i := 1; i <= 200; i++ {
		key := r.key(i)
		if _, err := r.st.OpenTreeLifecycle(t.Context(), r.project, key, treelifecycle.AuthorityOperator); err != nil {
			t.Fatal(err)
		}
		c, bootToken := r.seedLiveClaim(key, claim.RoleImplementer, 5)
		switch {
		case i == 1:
			helloToken = bootToken
		case i <= 20 && i%2 == 0:
			c.State = supervise.StateFailed
			r.execSQL(`update claims set state = 'failed' where token = $1`, string(c.Token))
		case i > 20:
			c.State, c.SuspendedBy, c.Locator = supervise.StateSuspended, supervise.SuspendedByOperator, nil
			r.execSQL(`update claims set state = 'suspended', suspended_by = 'operator', locator = null where token = $1`, string(c.Token))
		}
		if i <= 20 {
			terminalIDs = append(terminalIDs, terminalEventID(c, c.State))
		}
		claims = append(claims, c)
		for generation := uint64(1); generation <= 5; generation++ {
			launchIDs = append(launchIDs, launchEventID(c.Token, generation))
		}
	}
	r.execSQL(`insert into claim_launches (claim, generation) select c.token, g from claims c cross join generate_series(1,5) g
		where c.project = $1 on conflict (claim, generation) do nothing`, r.project)
	r.execSQL(`delete from processed_events where source = $1 and (event_id like 'launch-started:%' or event_id = any($2::text[]))`,
		terminalSource, terminalIDs)
	var heldCatchUps []int64
	for n := 1; n <= 5; n++ {
		key := r.key(n)
		var id int64
		r.seed("a held catch-up", func(ctx context.Context, tx pgx.Tx) error {
			row := mustOutboxRow(t, key, record.Notice{Kind: "catch-up", Role: claim.RoleArchitect,
				Reason: "the tree of " + key, PacedAt: record.CatchUpHeldAt, PacedFrom: time.Now().UTC(),
				CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}, record.CatchUpHeldAt)
			var err error
			id, err = r.records.EnqueueID(ctx, tx, row)
			return err
		})
		heldCatchUps = append(heldCatchUps, id)
	}
	key := r.key(1001)
	if _, err := r.st.OpenTreeLifecycle(t.Context(), r.project, key, treelifecycle.AuthorityOperator); err != nil {
		t.Fatal(err)
	}
	// The relaunch reads an unrecorded issue's repository from Dispatch (unrecordedRepository); an
	// issue with no legion label stays out of the boot's listing, so no record adopts it.
	r.board.place(key, "in_progress", "", false)
	token, err := claim.NewToken(r.project, key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.AdmitClaim(t.Context(), supervise.Claim{Token: token, Project: r.project, Tree: key, Issue: key,
		Role: claim.RolePlanner, State: supervise.StateLaunching, Generation: 1,
		BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t))}); err != nil {
		t.Fatal(err)
	}
	writePrompt(t, r.cfg, token)
	repoIssue, unrelated := r.key(9000), r.key(9001)
	r.seedRoot(r.rootAt(repoIssue, phase.Implementing))
	r.seedRoot(r.rootAt(unrelated, phase.Implementing))
	republish := newRefusedRepositoryUpdate(t, "orbit/gadgets")
	var sup *supervisor
	var firstFact atomic.Bool
	missingMachines := make(chan []claim.Token, 1)
	r.bootHeld(func(o *overrides) {
		o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindNotice }
		o.supervising = func(s *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			sup = s
		}
		o.dropConsumedEvent = func(intake.Fact) bool {
			if firstFact.CompareAndSwap(false, true) {
				var missing []claim.Token
				for _, c := range claims {
					if _, found := sup.Machine(c.Token); !found {
						missing = append(missing, c.Token)
					}
				}
				missingMachines <- missing
			}
			return false
		}
	}, republish.tune)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	helloConn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", strings.TrimPrefix(address, "unix://"))
	if err != nil {
		t.Fatal(err)
	}
	defer helloConn.Close()
	if err := shimwire.NewWriter(helloConn).WriteFrame(shimwire.Hello2{BootToken: helloToken}); err != nil {
		t.Fatal(err)
	}
	type helloAnswer struct {
		at  time.Time
		err error
	}
	hello := make(chan helloAnswer, 1)
	go func() {
		line, err := bufio.NewReader(helloConn).ReadBytes('\n')
		if err == nil {
			var frame shimwire.Frame
			frame, err = shimwire.Decode(line)
			if err == nil && frame.FrameType() != shimwire.TypeHelloAck {
				err = fmt.Errorf("hello answered with %T", frame)
			}
		}
		hello <- helloAnswer{time.Now(), err}
	}()
	r.moveOntoRefusedRepository(repoIssue, republish)
	if missing := testwait.Receive(t, "the restored machines observed at the first consumed fixture fact", missingMachines); len(missing) != 0 {
		t.Fatalf("the first consumed fixture fact found no restored machines for %v", missing)
	}
	testwait.Receive(t, "the refused filter update's republish retry held", republish.retrying)
	push := r.pauseAndPublishRepositoryPush(repoIssue, republish)
	other := r.issueUpdated(unrelated, "in_progress", 2).with(map[string]any{"title": "a title a person changed", "changed": []string{"title"}})
	r.store(other)
	r.acknowledgedDuringSettle("dispatch", r.publish(other), "unrelated Dispatch intake acknowledged while subscription repair is held")
	r.listenerReadyDuringSettle()
	push.recoverDuringSettle()
	for _, step := range []settleStep{settleCatchUps, settleLaunches, settleTerminal} {
		testwait.Receive(t, fmt.Sprintf("settle step %d held", step), r.held.hold.reached(step))
		wakeID := fmt.Sprintf("%s-settle-%d", r.cfg.Project, step)
		wakeSeq := r.publishWake(wakeID, map[string]any{"kind": "listener_ready", "at": time.Now().UnixMilli()})
		stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, fmt.Sprintf("the unrelated wake acknowledged while settle step %d is held", step), func() bool {
			durable, err := stream.Consumer(t.Context(), "legion-go-"+r.cfg.Project+"-wake")
			return err == nil && durable.CachedInfo().AckFloor.Stream >= wakeSeq
		})
		if r.held.served() {
			t.Fatalf("Ready arrived while settle step %d remained held", step)
		}
		select {
		case answer := <-hello:
			t.Fatalf("the hello was acknowledged at %s before terminal replay ended: %v", answer.at, answer.err)
		default:
		}
		if r.launchesOf(token) != 0 {
			t.Fatal("the unfinished claim relaunched before every replay ended")
		}
		if step == settleTerminal {
			break
		}
		r.held.hold.letStep(step)
	}
	terminalReleased := time.Now()
	r.held.letGo(t)
	answer := testwait.Receive(t, "the real hello acknowledged after every replay", hello)
	if answer.err != nil || answer.at.Before(terminalReleased) {
		t.Fatalf("hello acknowledged at %s, terminal replay released at %s: %v", answer.at, terminalReleased, answer.err)
	}
	consumersAt, found := r.held.stageAt("consumers")
	heldAt, _ := r.held.hold.reachedAt(settleCatchUps)
	if !found || consumersAt.After(heldAt) {
		t.Fatalf("consumers stage at %s, first settle hold at %s; want consumers started first", consumersAt, heldAt)
	}
	t.Logf("consumers at %s, hello acknowledged at %s, final replay released at %s", consumersAt, answer.at, terminalReleased)
	testwait.Eventually(t, "all 1,000 launch facts replayed", func() bool {
		return r.countSQL(`select count(*) from processed_events where source = $1 and event_id = any($2::text[])`,
			terminalSource, launchIDs) == 1000
	})
	if n := r.countSQL(`select count(*) from processed_events where source = $1 and event_id = any($2::text[])`, terminalSource, terminalIDs); n != 20 {
		t.Fatalf("terminal replay marks = %d, want 20", n)
	}
	if n := r.countSQL(`select count(*) from outbox where id = any($1::bigint[]) and next_at = $2`, heldCatchUps, record.CatchUpHeldAt); n != 0 {
		t.Fatalf("%d catch-up rows were never restored", n)
	}
	testwait.Eventually(t, "the one unfinished launch to relaunch after replay and reconcile", func() bool {
		return r.launchesOf(token) == 1
	})
	if launch := lastLaunch(t, r.rt, token); launch.Generation != 2 {
		t.Fatalf("the unfinished claim relaunched at generation %d, want 2", launch.Generation)
	}
	for _, c := range claims {
		held, found, err := r.st.ReadClaim(t.Context(), c.Token)
		if err != nil || !found || held.Generation != c.Generation {
			t.Fatalf("settle changed %s's generation from %d to %d (found %t): %v", c.Token, c.Generation, held.Generation, found, err)
		}
	}
	if calls := r.rt.CallsOf("ReconcileOrphans"); len(calls) == 0 || calls[0].Grace != 0 {
		t.Fatal("the boot had not completed its orphan reconcile before the hello and relaunch")
	}
	t.Log("No GitHub read moved off the boot path; this holds only the JetStream subscription repair. Consumer preparation reads run beside the settle.")
}

type bootHello struct {
	conn   net.Conn
	reader *bufio.Reader
	at     time.Time
	err    error
}

func (r *bootIntakeRig) helloEveryLaunch(token claim.Token) <-chan bootHello {
	r.t.Helper()
	hellos := make(chan bootHello, 64)
	ctx := r.t.Context()
	sayHello := func(context.Context) error {
		spec := lastLaunch(r.t, r.rt, token)
		r.built.mu.Lock()
		address := r.built.address
		r.built.mu.Unlock()
		go func() {
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", strings.TrimPrefix(address, "unix://"))
			var reader *bufio.Reader
			if err == nil {
				context.AfterFunc(ctx, func() { conn.Close() })
				reader = bufio.NewReader(conn)
				err = shimwire.NewWriter(conn).WriteFrame(shimwire.Hello2{BootToken: spec.BootToken})
				if err == nil {
					var line []byte
					line, err = reader.ReadBytes('\n')
					if err == nil {
						var frame shimwire.Frame
						frame, err = shimwire.Decode(line)
						if err == nil && frame.FrameType() != shimwire.TypeHelloAck {
							err = fmt.Errorf("hello answered with %T", frame)
						}
					}
				}
			}
			select {
			case hellos <- bootHello{conn: conn, reader: reader, at: time.Now(), err: err}:
			case <-ctx.Done():
			}
		}()
		return nil
	}
	r.rt.OnSpawn, r.rt.OnResume = sayHello, sayHello
	return hellos
}
