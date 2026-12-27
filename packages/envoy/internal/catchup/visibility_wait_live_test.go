//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const waitW = "PROJW"
const waitZ = "PROJZ"

type visibilityWaitCase struct {
	t             *testing.T
	r             *rig
	run           *catchuptest.RunClock
	replicas      []*replica
	active        int
	n             *client
	path          string
	pred, subject string
	seq           uint64
	restoring     bool
}

func newVisibilityWaitCase(t *testing.T, path string, count int, z bool) *visibilityWaitCase {
	t.Helper()
	return newVisibilityWaitCaseWith(t, path, count, z, catchup.Hooks{})
}

func newVisibilityWaitCaseWith(t *testing.T, path string, count int, z bool, hooks catchup.Hooks) *visibilityWaitCase {
	t.Helper()
	r := newRig(t, rigConfig{sessions: []string{"ses_wait_second"}})
	v := &visibilityWaitCase{t: t, r: r, run: catchuptest.NewRunClock(), path: path, pred: "ses_wait_predecessor", active: 0}
	if path == "own_project" {
		v.path = "own"
	}
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), v.pred)...)
	hooks.WaitClock = v.run
	for i := range count {
		v.replicas = append(v.replicas, r.start(fmt.Sprintf("wait-%d", i), 0, replicaConfig{chain: chains, hooks: hooks}))
	}
	projects := []string{closingListed}
	if z {
		projects = append(projects, waitZ)
	}
	v.n = r.client(1, r.publicContext(rigSession, projects...))
	sid, ctx := rigSession, newContext()
	if v.path == "own" {
		ctx = v.n.ctx
	}
	if path == "inherited" {
		sid = v.pred
	}
	v.subject = must(native.MergeStateSubject("acme", "waiting", "7", sid))
	listed := []string{waitW}
	if z {
		listed = append(listed, waitZ)
	}
	r.writer.AuthorityRecord("acme", "waiting", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "waiting", Projects: listed}}})
	if path == "own_project" {
		v.subject = contracts.AgentSubject(waitW, sid)
	}
	v.seq = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: sid, ContextID: ctx, OriginSubject: v.subject, Data: repositoryEvent(t, v.subject, "acme/waiting")})
	v.pass(false, listenerwire.CatchupPassProject{Project: waitW, Outcome: listenerwire.CatchupPassFailed})
	v.only(0)
	return v
}

func (v *visibilityWaitCase) only(index int) {
	v.t.Helper()
	if v.active == index && len(v.replicas) == 1 {
		return
	}
	if !v.restoring {
		v.restoring = true
		v.t.Cleanup(v.restoreAll)
	}
	for i, p := range v.replicas {
		p.requireProxies(v.t)
		if i == index {
			p.proxy.Restore()
			p.pinned.Restore()
			p.answer.Restore()
		} else {
			p.proxy.Cut()
			p.pinned.Cut()
			p.answer.Cut()
		}
	}
	v.active = index
	chosen := v.replicas[index]
	awaitServing(v.t, v.r, chosen)
	endpoints := catchuptest.EndpointSubjects()
	testwait.Until(v.t, "only replica "+chosen.name+" to hold the endpoint subscriptions", func() (string, bool) {
		conn := catchup.AnswerClientForTest(chosen.service).Connection()
		cid, err := conn.GetClientID()
		if err != nil {
			return fmt.Sprintf("read replica %s's answering connection id: %v", chosen.name, err), false
		}
		held := make(map[string][]listedSubscription, len(endpoints))
		only := catchup.ServingForTest(chosen.service) && conn.IsConnected()
		for _, sub := range listedSubscriptions(v.t, v.r.cluster, chosen.member) {
			if slices.Contains(endpoints, sub.Subject) {
				held[sub.Subject] = append(held[sub.Subject], sub)
				only = only && sub.Cid == cid && sub.Queue == catchup.QueueGroup
			}
		}
		for _, subject := range endpoints {
			only = only && len(held[subject]) == 1
		}
		return fmt.Sprintf("replica %s answering connection %d, endpoint subscriptions %+v", chosen.name, cid, held), only
	})
}

func (v *visibilityWaitCase) restoreAll() {
	if v.t.Failed() {
		return
	}
	for _, p := range v.replicas {
		p.proxy.Restore()
		p.pinned.Restore()
		p.answer.Restore()
	}
	for _, p := range v.replicas {
		awaitServing(v.t, v.r, p)
	}
}

func (v *visibilityWaitCase) step(d time.Duration) { v.t.Helper(); v.run.Step(v.t, d) }
func (v *visibilityWaitCase) pass(stale bool, lines ...listenerwire.CatchupPassProject) {
	v.t.Helper()
	record := listenerwire.CatchupPassRecord{Projects: lines}
	if stale {
		at := v.r.writer.Notification(alphaTopic, []byte("newest while pass is stale"))
		record.CoveredSeq = 1
		record.CoveredAt = notificationTime(v.t, v.r, at).Add(-61 * time.Second)
	}
	v.r.writer.PassCopy(record)
	for i, p := range v.replicas {
		if i == v.active || len(v.replicas) == 1 {
			requireApplied(v.t, p, v.r.writer.ControlIdentity(), v.r.writer.LastCopy())
		}
	}
}

func (v *visibilityWaitCase) read(c *client, cursor uint64) ([]delivery, bool) {
	v.t.Helper()
	if v.path == "inherited" {
		var report native.ProgressReport
		if cursor != 0 {
			report = native.ProgressReport{{Session: v.pred, LastSeq: cursor}}
		}
		answer, frames := c.inherit("", report)
		if answer.Refusal != nil {
			if answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil {
				v.t.Fatalf("inherited wait answered %+v", answer)
			}
			return frames, true
		}
		if answer.Result == nil {
			v.t.Fatalf("inherited read has no result: %+v", answer)
		}
		return frames, false
	}
	v.r.idleOf(c.sid, c.ctx)
	id := newRequestID()
	request := merged(id, v.r.writer.MailboxIdentity(), cursor)
	if v.path == "own" {
		request = own(id, cursor)
	}
	c.send(request)
	answer, at := c.answerOf(id)
	frames := c.framesOf(id, at)
	if answer.Refusal != nil {
		refusedUnavailable(v.t, "visibility wait", id, answer)
		return frames, true
	}
	resultOf(v.t, "decided read", id, answer)
	return frames, false
}

func (v *visibilityWaitCase) waits(c *client) {
	v.t.Helper()
	frames, wait := v.read(c, 0)
	if !wait || len(frames) != 0 {
		v.t.Fatalf("undecided %s copy sent %d frames, wait=%t", v.path, len(frames), wait)
	}
	if v.path == "inherited" {
		p := v.r.predecessorProgress(c.sid, c.ctx, v.pred)
		if p.Progress >= v.seq || p.SentThrough >= v.seq {
			v.t.Fatalf("undecided inherited progress advanced: %+v", p)
		}
	}
	if letters := v.r.messagesOn(must(native.DeadLetterSubject(c.sid, c.ctx))); len(letters) != 0 {
		v.t.Fatalf("visibility wait stored %d dead letters", len(letters))
	}
}

func (v *visibilityWaitCase) retry(c *client, span time.Duration) {
	v.t.Helper()
	for left := span; left > 0; {
		step := min(30*time.Second, left)
		v.step(step)
		v.waits(c)
		left -= step
	}
}

func waitGauge(t *testing.T, p *replica, read, cause string) (int64, bool) {
	t.Helper()
	recorder := httptest.NewRecorder()
	p.service.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	sample := fmt.Sprintf("%s{read=%q,cause=%q}", catchup.VisibilityWaitSeries, read, cause)
	for line := range strings.Lines(recorder.Body.String()) {
		name, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && name == sample {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			return n, true
		}
	}
	return 0, false
}
func requireWaitGauge(t *testing.T, p *replica, read, cause string, want int64) {
	t.Helper()
	if got, ok := waitGauge(t, p, read, cause); !ok || got != want {
		t.Fatalf("%s/%s wait gauge %d present=%t, want %d", read, cause, got, ok, want)
	}
}
func requireNoWaitGauge(t *testing.T, p *replica, read, cause string) {
	t.Helper()
	if got, _ := waitGauge(t, p, read, cause); got != 0 {
		t.Fatalf("%s/%s wait gauge remains %d", read, cause, got)
	}
}

func TestAMergedReadWaitsBeforeAnUndecidedGitHubCopy(t *testing.T) {
	for _, row := range []string{"no_line", "stale", "w_and_z_no_line", "w_and_z_lower_revision"} {
		t.Run(row, func(t *testing.T) {
			z := strings.HasPrefix(row, "w_and_z")
			v := newVisibilityWaitCase(t, "merged", 1, z)
			if row == "stale" {
				v.pass(true, line(waitW, native.ProjectVisibilityPublic, 10))
			}
			if row == "w_and_z_lower_revision" {
				v.pass(false, line(waitW, native.ProjectVisibilityPublic, 10))
				v.pass(false, line(waitW, native.ProjectVisibilityPublic, 9))
			}
			if z {
				frames, wait := v.read(v.n, 0)
				if wait || len(frames) != 1 || frames[0].frame.Sequence != v.seq {
					t.Fatalf("permitted Z after W sent %+v, wait=%t", frames, wait)
				}
				return
			}
			v.waits(v.n)
			v.retry(v.n, 10*time.Minute)
			requireWaitGauge(t, v.replicas[0], "merged", row, 600)
		})
	}
}

func waitAcrossReplicas(t *testing.T, count int) {
	v := newVisibilityWaitCase(t, "merged", count, false)
	span := 40 * time.Minute
	if count == 3 {
		span = 45 * time.Minute
	}
	v.waits(v.n)
	for elapsed := 30 * time.Second; elapsed <= span; elapsed += 30 * time.Second {
		index := int((elapsed-time.Nanosecond)/(700*time.Second)) % count
		if index != v.active {
			v.only(index)
		}
		v.step(30 * time.Second)
		v.waits(v.n)
	}
	var largest int64
	for _, p := range v.replicas {
		value, _ := waitGauge(t, p, "merged", "no_line")
		largest = max(largest, value)
	}
	if largest <= 720 {
		t.Fatalf("%d replicas restarted wait: largest %d", count, largest)
	}
}

func TestAWaitKeepsItsStartAcrossTwoReplicas(t *testing.T) {
	waitAcrossReplicas(t, 2)
}

func TestAWaitKeepsItsStartAcrossThreeReplicas(t *testing.T) {
	waitAcrossReplicas(t, 3)
}

func TestAWaitKeepsItsStartAcrossHoursBetweenReads(t *testing.T) {
	v := newVisibilityWaitCase(t, "merged", 2, false)
	v.waits(v.n)
	v.step(900 * time.Second)
	requireNoWaitGauge(t, v.replicas[0], "merged", "no_line")
	v.step(2700 * time.Second)
	v.only(1)
	v.waits(v.n)
	v.step(time.Hour)
	requireNoWaitGauge(t, v.replicas[0], "merged", "no_line")
	v.only(0)
	v.waits(v.n)
	requireWaitGauge(t, v.replicas[0], "merged", "no_line", 7200)
	v.step(68 * time.Hour)
	v.waits(v.n)
	requireWaitGauge(t, v.replicas[0], "merged", "no_line", 252000)
}

func TestAWaitKeepsItsStartAcrossReplicasAndGaps(t *testing.T) {
	t.Run("cause_change", func(t *testing.T) {
		v := newVisibilityWaitCase(t, "merged", 1, false)
		v.pass(true, line(waitW, native.ProjectVisibilityPublic, 10))
		v.waits(v.n)
		v.retry(v.n, 8*time.Minute)
		v.pass(false, listenerwire.CatchupPassProject{Project: waitW, Outcome: listenerwire.CatchupPassFailed})
		v.retry(v.n, 8*time.Minute)
		requireWaitGauge(t, v.replicas[0], "merged", "no_line", 960)
	})
	t.Run("two_contexts", func(t *testing.T) {
		v := newVisibilityWaitCase(t, "merged", 1, false)
		v.waits(v.n)
		v.retry(v.n, time.Minute)
		v.step(40 * time.Second)
		other := v.r.clientOf(1, "ses_wait_second", v.r.publicContext("ses_wait_second", closingListed))
		subject := must(native.MergeStateSubject("acme", "waiting", "7", other.sid))
		v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: other.sid, ContextID: newContext(), OriginSubject: subject, Data: repositoryEvent(t, subject, "acme/waiting")})
		v.waits(other)
		v.retry(other, 800*time.Second)
		requireWaitGauge(t, v.replicas[0], "merged", "no_line", 800)
	})
}

func TestAWaitEndsAtItsEnds(t *testing.T) {
	t.Run("decidable_pause", func(t *testing.T) {
		v := newVisibilityWaitCase(t, "merged", 1, false)
		v.waits(v.n)
		v.step(30 * time.Second)
		v.pass(false, line(waitW, native.ProjectVisibilityPublic, 10))
		var got int64
		var present bool
		if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
			got, present = waitGauge(t, v.replicas[0], "merged", "no_line")
			return !present
		}) {
			t.Errorf("merged/no_line wait gauge %d present=%t after W became decidable at 30s, want no sample within 10s", got, present)
		}
		v.step(2960 * time.Second)
		v.pass(false, listenerwire.CatchupPassProject{Project: waitW, Outcome: listenerwire.CatchupPassFailed})
		v.step(10 * time.Second)
		v.waits(v.n)
		requireWaitGauge(t, v.replicas[0], "merged", "no_line", 0)
	})
	for _, path := range []string{"merged", "own"} {
		t.Run(map[string]string{"merged": "each_copy", "own": "own_project_copies"}[path], func(t *testing.T) {
			mode := path
			if path == "own" {
				mode = "own_project"
			}
			v := newVisibilityWaitCase(t, mode, 1, false)
			var next uint64
			if path == "own" {
				next = v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: v.n.sid, ContextID: v.n.ctx, OriginSubject: contracts.AgentSubject("PROJY", v.n.sid)})
			} else {
				subject := must(native.MergeStateSubject("acme", "nextwaiting", "9", v.n.sid))
				v.r.writer.AuthorityRecord("acme", "nextwaiting", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "nextwaiting", Projects: []string{"PROJY"}}}})
				next = v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: v.n.sid, ContextID: newContext(), OriginSubject: subject, Data: repositoryEvent(t, subject, "acme/nextwaiting")})
			}
			v.pass(false, listenerwire.CatchupPassProject{Project: waitW, Outcome: listenerwire.CatchupPassFailed}, listenerwire.CatchupPassProject{Project: "PROJY", Outcome: listenerwire.CatchupPassFailed})
			v.waits(v.n)
			v.retry(v.n, 60*time.Second)
			requireWaitGauge(t, v.replicas[0], path, "no_line", 60)
			v.step(540 * time.Second)
			v.pass(false, line(waitW, native.ProjectVisibilityPublic, 10), listenerwire.CatchupPassProject{Project: "PROJY", Outcome: listenerwire.CatchupPassFailed})
			frames, wait := v.read(v.n, 0)
			if !wait || !slices.ContainsFunc(frames, func(d delivery) bool { return d.frame.Sequence == v.seq }) {
				t.Fatalf("first decided copy not sent: frames %+v wait %t", frames, wait)
			}
			v.step(150 * time.Second)
			frames, wait = v.read(v.n, v.seq)
			if !wait || len(frames) != 0 {
				t.Fatalf("next undecided copy %d sent %+v", next, frames)
			}
			requireWaitGauge(t, v.replicas[0], path, "no_line", 150)
		})
	}
	t.Run("sent", func(t *testing.T) {
		v := newVisibilityWaitCase(t, "merged", 1, false)
		v.waits(v.n)
		v.retry(v.n, 13*time.Minute)
		v.pass(false, line(waitW, native.ProjectVisibilityPublic, 10))
		frames, wait := v.read(v.n, 0)
		if wait || len(frames) != 1 {
			t.Fatalf("decided copy sent %+v wait %t", frames, wait)
		}
		requireNoWaitGauge(t, v.replicas[0], "merged", "no_line")
	})
}

func TestAWaitEndsFifteenMinutesAfterItsLastRead(t *testing.T) {
	v := newVisibilityWaitCase(t, "merged", 1, false)
	v.waits(v.n)
	v.retry(v.n, 13*time.Minute)
	v.step(30 * time.Second)
	requireWaitGauge(t, v.replicas[0], "merged", "no_line", 780)
	v.step(870 * time.Second)
	requireNoWaitGauge(t, v.replicas[0], "merged", "no_line")
}

func TestAWaitEndsWhenAReadOnTheOtherReplicaPassesTheCopy(t *testing.T) {
	v := newVisibilityWaitCase(t, "merged", 2, false)
	v.waits(v.n)
	v.step(30 * time.Second)
	v.pass(false, line(waitW, native.ProjectVisibilityPublic, 10))
	v.step(30 * time.Second)
	v.only(1)
	frames, wait := v.read(v.n, 0)
	if wait || len(frames) != 1 {
		t.Fatalf("second replica sent %+v wait %t", frames, wait)
	}
	v.step(840 * time.Second)
	requireNoWaitGauge(t, v.replicas[0], "merged", "no_line")
}

func TestAWaitEndsAtTheFirstReadAfterTheOtherReplicaSendsTheCopy(t *testing.T) {
	v := newVisibilityWaitCase(t, "merged", 1, false)
	v.pass(false, line(waitW, native.ProjectVisibilityPublic, 10))
	v.pass(false, line(waitW, native.ProjectVisibilityPublic, 9))
	v.waits(v.n)
	v.retry(v.n, 13*time.Minute)
	p := v.r.start("late", 0, replicaConfig{hooks: catchup.Hooks{WaitClock: v.run}})
	v.replicas = append(v.replicas, p)
	v.only(1)
	frames, wait := v.read(v.n, 0)
	if wait || len(frames) != 1 {
		t.Fatalf("late replica sent %+v wait %t", frames, wait)
	}
	v.only(0)
	for range 40 {
		v.step(30 * time.Second)
		if frames, wait := v.read(v.n, v.seq); wait || len(frames) != 0 {
			t.Fatalf("read past copy sent %+v wait %t", frames, wait)
		}
		requireNoWaitGauge(t, v.replicas[0], "merged", "stale")
	}
}

func inheritedReadWaits(t *testing.T, rows ...string) {
	for _, row := range rows {
		t.Run(row, func(t *testing.T) {
			count := 1
			if row == "two_replicas" {
				count = 2
			}
			z := strings.HasPrefix(row, "w_and_z")
			v := newVisibilityWaitCase(t, "inherited", count, z)
			if row == "w_and_z_lower_revision" {
				v.pass(false, line(waitW, native.ProjectVisibilityPublic, 10))
				v.pass(false, line(waitW, native.ProjectVisibilityPublic, 9))
			}
			if z {
				frames, wait := v.read(v.n, 0)
				if wait || len(frames) != 1 || frames[0].frame.Sequence != v.seq {
					t.Fatalf("inherited Z after W sent %+v wait %t", frames, wait)
				}
				return
			}
			if row == "stale" || row == "no_line" {
				v.pass(true, line(waitW, native.ProjectVisibilityPublic, 10))
			}
			v.waits(v.n)
			if row == "two_replicas" {
				for elapsed := 30 * time.Second; elapsed <= 30*time.Minute; elapsed += 30 * time.Second {
					index := int((elapsed-time.Nanosecond)/(700*time.Second)) % count
					if index != v.active {
						v.only(index)
					}
					v.step(30 * time.Second)
					v.waits(v.n)
				}
				var largest int64
				for _, p := range v.replicas {
					value, _ := waitGauge(t, p, "inherited", "no_line")
					largest = max(largest, value)
				}
				if largest <= 720 {
					t.Fatalf("inherited replicas restarted wait: %d", largest)
				}
				return
			}
			v.retry(v.n, 6*time.Minute)
			cause := "no_line"
			if row == "stale" {
				cause = "stale"
			} else {
				v.pass(false, listenerwire.CatchupPassProject{Project: waitW, Outcome: listenerwire.CatchupPassFailed})
			}
			v.retry(v.n, 7*time.Minute)
			requireWaitGauge(t, v.replicas[0], "inherited", cause, 780)
			if row == "sent" {
				v.pass(false, line(waitW, native.ProjectVisibilityPublic, 11))
				frames, wait := v.read(v.n, 0)
				if wait || len(frames) != 1 {
					t.Fatalf("inherited decided copy sent %+v wait %t", frames, wait)
				}
				requireNoWaitGauge(t, v.replicas[0], "inherited", cause)
			}
			if row == "stops_reading" {
				v.step(30 * time.Second)
				requireWaitGauge(t, v.replicas[0], "inherited", cause, 780)
				v.step(870 * time.Second)
				requireNoWaitGauge(t, v.replicas[0], "inherited", cause)
			}
		})
	}
}

func TestAnInheritedReadWaitsBeforeAnUndecidedGitHubCopy(t *testing.T) {
	inheritedReadWaits(t, "no_line", "sent", "stops_reading", "stale")
}

func TestAnInheritedReadKeepsItsWaitAcrossTwoReplicas(t *testing.T) {
	inheritedReadWaits(t, "two_replicas")
}

func TestAnInheritedCopyListedUnderZIsSentPastAnUndecidedW(t *testing.T) {
	inheritedReadWaits(t, "w_and_z_no_line", "w_and_z_lower_revision")
}

func TestAPublicProjectsLowerRevisionLineMakesEachReadWait(t *testing.T) {
	for _, path := range []string{"own", "merged", "inherited"} {
		t.Run(path, func(t *testing.T) {
			v := newVisibilityWaitCase(t, path, 1, false)
			v.pass(false, line(waitW, native.ProjectVisibilityPublic, 10))
			v.pass(false, line(waitW, native.ProjectVisibilityPublic, 9))
			v.waits(v.n)
			v.retry(v.n, 30*time.Second)
			requireWaitGauge(t, v.replicas[0], path, "stale", 30)
		})
	}
}

// A merged read of the successor whose cursor is past an inherited read's undecided copy keeps
// that read's wait: the merged read reads only the successor's own mailboxes, never the
// predecessor's where the copy is, so while the two reads alternate the inherited wait keeps its
// start and passes 720 seconds.
func TestAMergedReadPastAnInheritedCopyKeepsTheInheritedWait(t *testing.T) {
	v := newVisibilityWaitCase(t, "inherited", 1, false)
	v.waits(v.n)
	for range 26 {
		v.step(30 * time.Second)
		v.r.idleOf(v.n.sid, v.n.ctx)
		id := newRequestID()
		v.n.send(merged(id, v.r.writer.MailboxIdentity(), v.seq))
		answer, _ := v.n.answerOf(id)
		resultOf(t, "the merged read past the inherited copy", id, answer)
		v.waits(v.n)
	}
	requireWaitGauge(t, v.replicas[0], "inherited", "no_line", 780)
}

// A stored read that applies a newer copy itself forgets no visibility wait: only the replica's
// follower of the copies does, after its own read. With the follower held at its read, another
// context's own read applies the copy that decides the merged wait's project and sends its own copy
// of that project, and the merged wait stands; at the follower's next read it is gone.
func TestOnlyTheFollowerOfTheCopiesForgetsADecidedWait(t *testing.T) {
	var holding atomic.Bool
	held, resume := make(chan struct{}), make(chan struct{})
	v := newVisibilityWaitCaseWith(t, "merged", 1, false, catchup.Hooks{PassReading: func(ctx context.Context) {
		if !holding.Load() {
			return
		}
		select {
		case held <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}})
	v.waits(v.n)
	v.retry(v.n, time.Minute)
	requireWaitGauge(t, v.replicas[0], "merged", "no_line", 60)
	holding.Store(true)
	testwait.Receive(t, "the follower of the copies at its read", held)
	v.r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(waitW, native.ProjectVisibilityPublic, 10)}})
	other := v.r.clientOf(1, "ses_wait_second", v.r.publicContext("ses_wait_second", closingListed))
	seq := v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: other.sid, ContextID: other.ctx, OriginSubject: contracts.AgentSubject(waitW, other.sid)})
	v.r.idleOf(other.sid, other.ctx)
	id := newRequestID()
	other.send(own(id, 0))
	answer, at := other.answerOf(id)
	frames := other.framesOf(id, at)
	resultOf(t, "the other context's read", id, answer)
	if len(frames) != 1 || frames[0].frame.Sequence != seq {
		t.Fatalf("the other context's read sent %+v, want its copy %d, which the newer copy decides", frames, seq)
	}
	requireWaitGauge(t, v.replicas[0], "merged", "no_line", 60)
	resume <- struct{}{}
	testwait.Receive(t, "the follower's next read", held)
	testwait.Until(t, "the follower's wait scan to end the decided wait", func() (int64, bool) {
		value, present := waitGauge(t, v.replicas[0], "merged", "no_line")
		return value, !present
	})
	holding.Store(false)
	resume <- struct{}{}
}
