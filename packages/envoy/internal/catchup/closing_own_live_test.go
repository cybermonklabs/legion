//go:build natslive

package catchup_test

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type ownCase struct {
	*indexCase
	n    *client
	logs *logLines
}

func newOwnCase(t *testing.T, clocks ...*catchuptest.RunClock) *ownCase {
	t.Helper()
	logs := &logLines{}
	passes := &passesApplied{}
	config := passes.config("a", logs)
	if len(clocks) > 0 {
		config.hooks.WaitClock = clocks[0]
	}
	rc := newReadCaseWith(t, config)
	ic := &indexCase{readCase: rc, passes: passes, subject: contracts.GithubSubject("acme", "site_io", "push.branch.main"), key: must(native.RepositoryAuthoritySubject("acme", "site_io"))}
	ic.event = rc.r.writer.Notification(ic.subject, repositoryEvent(t, ic.subject, "acme/site_io"))
	return &ownCase{indexCase: ic, n: ic.readerN(), logs: logs}
}

func (l *logLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func (r *rig) publicContext(sid string, projects ...string) string {
	r.t.Helper()
	cid := must(native.ContextID(sid, native.NewContextAuthority(native.ProjectScopePublic, false, projects, "", 0)))
	r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID: sid, ContextID: cid, Kind: listenerwire.CatchupContextRegistration,
		Change: newChangeID(), Scope: native.ProjectScopePublic, Projects: projects, Topics: []string{},
		MailboxStreamID: r.writer.MailboxIdentity(), TailSeq: r.writer.MailboxTail(), TailAt: time.Now(),
	})
	return cid
}

func (oc *ownCase) copy(subject string, data []byte) uint64 {
	oc.t.Helper()
	return oc.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: oc.n.ctx, OriginSubject: subject, Data: data})
}

func (oc *ownCase) attempt(mergedRead bool) (listenerwire.CatchupCatchupAnswer, []delivery) {
	oc.t.Helper()
	oc.r.idle(oc.n.ctx)
	id := newRequestID()
	request := own(id, 0)
	if mergedRead {
		request = merged(id, oc.r.writer.MailboxIdentity(), 0)
	}
	oc.n.send(request)
	answer, at := oc.n.answerOf(id)
	return answer, oc.n.framesOf(id, at)
}

func requireWithheld(t *testing.T, frames []delivery, want ...uint64) {
	t.Helper()
	var got []uint64
	for _, d := range frames {
		got = append(got, d.frame.Sequence)
		if d.frame.Item.Type != native.ItemTypeGap || d.frame.Item.Gap == nil || d.frame.Item.Gap.Kind != native.GapKindWithheld || len(d.msg.Data) != 0 {
			t.Fatalf("copy %d was not a bodyless withheld item: %+v, body %q", d.frame.Sequence, d.frame.Item, d.msg.Data)
		}
		for key := range d.msg.Header {
			if strings.HasPrefix(key, "Envoy-Origin-") || key == native.HeaderSessionContexts || key == native.HeaderPublicationDigest || key == native.HeaderMailboxPredecessor {
				t.Errorf("withheld item retained copy header %s", key)
			}
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("withheld sequences %v, want %v", got, want)
	}
}

func closingOwnWithheldItems(t *testing.T) {
	oc := newOwnCase(t)
	oc.set(closingP)
	oc.pass(0, line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPublic, 10))
	p := oc.copy(contracts.AgentSubject(closingP, rigSession), []byte("private body"))
	g := oc.copy(oc.subject, repositoryEvent(t, oc.subject, "acme/site_io"))
	oc.pass(0, line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPrivate, 11))
	for reconnect := range 2 {
		answer, frames := oc.attempt(true)
		result := resultOf(t, "merged private own copies", answer.RequestID, answer)
		if len(frames) != 0 || result.TailSeq < g {
			t.Fatalf("merged read sent %d frames or failed to account for %d: %+v", len(frames), g, result)
		}
		answer, frames = oc.attempt(false)
		resultOf(t, "private own copies", answer.RequestID, answer)
		requireWithheld(t, frames, p, g)
		if reconnect == 0 {
			oc.n.conn.Close()
			oc.n = oc.r.client(1, oc.n.ctx)
		}
	}
	got := oc.n.catchUp(0)
	if got.cursor != g {
		t.Fatalf("withheld items left the position at %d, want %d", got.cursor, g)
	}
}

func TestAnOwnMailboxCopyOfUnknownVisibilityWaits(t *testing.T) {
	for _, row := range []string{"stale", "no_line", "lower_revision"} {
		t.Run(row, func(t *testing.T) {
			run := catchuptest.NewRunClock()
			oc := newOwnCase(t, run)
			const w = "PROJW"
			oc.set(w)
			oc.pass(0, line(w, native.ProjectVisibilityPublic, 10))
			p := oc.copy(contracts.AgentSubject(w, rigSession), []byte("public"))
			g := oc.copy(oc.subject, repositoryEvent(t, oc.subject, "acme/site_io"))
			record := listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(w, native.ProjectVisibilityPublic, 11)}}
			cause := "stale"
			switch row {
			case "stale":
				newest := oc.r.writer.Notification(alphaTopic, []byte("newest"))
				record.CoveredSeq, record.CoveredAt = 1, oc.storedAt(newest).Add(-61*time.Second)
			case "no_line":
				record.Projects = []listenerwire.CatchupPassProject{{Project: w, Outcome: listenerwire.CatchupPassFailed}}
				cause = "no_line"
			case "lower_revision":
				record.Projects = []listenerwire.CatchupPassProject{line(w, native.ProjectVisibilityPublic, 9)}
			}
			oc.copyAlone(record)
			for _, mergedRead := range []bool{true, false} {
				answer, frames := oc.attempt(mergedRead)
				refusedUnavailable(t, row, answer.RequestID, answer)
				if len(frames) != 0 {
					t.Fatalf("undecided read sent copies: %+v", frames)
				}
			}
			for range 26 {
				run.Step(t, 30*time.Second)
				answer, _ := oc.attempt(false)
				refusedUnavailable(t, "own visibility gauge", answer.RequestID, answer)
			}
			requireWaitGauge(t, oc.a, "own", cause, 780)
			if !strings.Contains(oc.logs.String(), `"cause":"`+cause+`"`) || !strings.Contains(oc.logs.String(), w) || !strings.Contains(oc.logs.String(), oc.n.ctx) {
				t.Fatalf("wait log lacks project, context or cause %s: %s", cause, oc.logs.String())
			}
			fresh := line(w, native.ProjectVisibilityPublic, 11)
			fresh.Outcome = listenerwire.CatchupPassFailed
			newest := oc.r.writer.Notification(alphaTopic, []byte("Cipher still failed"))
			newestAt := oc.storedAt(newest)
			for _, ago := range []time.Duration{121 * time.Second, 61 * time.Second, 0} {
				oc.copyAlone(listenerwire.CatchupPassRecord{CoveredSeq: 1, CoveredAt: newestAt.Add(-ago), Projects: []listenerwire.CatchupPassProject{fresh}})
			}
			oc.clock.set(newestAt.Add(121 * time.Second))
			oc.requireNewest(newest)
			if !oc.clock.now().After(newestAt.Add(60 * time.Second)) {
				t.Fatal("the service clock is not more than 60 seconds past stored coverage")
			}
			for _, mergedRead := range []bool{true, false} {
				answer, frames := oc.attempt(mergedRead)
				resultOf(t, "fresh visibility despite failed Cipher read", answer.RequestID, answer)
				var got []uint64
				for _, d := range frames {
					got = append(got, d.frame.Sequence)
				}
				if !slices.Equal(got, []uint64{p, g}) {
					t.Errorf("service clock %s, stored coverage %s", oc.clock.now(), newestAt)
					t.Fatalf("fresh read sent %v, want %v", got, []uint64{p, g})
				}
			}
			oc.pass(0)
			answer, frames := oc.attempt(false)
			resultOf(t, "a deciding copy with no line for W", answer.RequestID, answer)
			requireWithheld(t, frames, p, g)
		})
	}
}

// Case (s) on the running replica, before its sending connection's renewal: P's direct copy in N's
// own mailbox goes out while a copy names P public, which N's token does not list. ENVOY_NOTIFICATIONS
// is then held full, so its newest message stays the one the copy covers, and the copy ages out of
// ENVOY_CONTROL. On the sending connection the replica held before the age-out, N's merged read and
// its own-mailbox read send nothing and answer unavailable, and the wait's gauge and log line carry
// cause control_empty. A new copy that names P public sends P's copy again.
func TestARunningReplicaWaitsOnceItsNewestCopyAgedOut(t *testing.T) {
	oc := newOwnCase(t)
	oc.pass(0, line(closingP, native.ProjectVisibilityPublic, 10))
	p := oc.copy(contracts.AgentSubject(closingP, rigSession), []byte("P's copy"))
	sends := func(when string) {
		t.Helper()
		for _, mergedRead := range []bool{true, false} {
			answer, frames := oc.attempt(mergedRead)
			resultOf(t, when, answer.RequestID, answer)
			if len(frames) != 1 || frames[0].frame.Sequence != p || frames[0].frame.Item.Type != native.ItemTypeCopy {
				t.Fatalf("%s, a read (merged %t) sent %+v, want P's copy %d alone", when, mergedRead, frames, p)
			}
		}
	}
	sends("while the copy naming P public stands")
	sender := catchup.SendingClientForTest(oc.a.service)
	free := limitStream(t, oc.r, bus.Stream)
	ageOutControl(t, oc.r, oc.r.writer.LastCopy())
	for _, mergedRead := range []bool{true, false} {
		answer, frames := oc.attempt(mergedRead)
		if len(frames) != 0 {
			t.Fatalf("a read (merged %t) sent %d frames of P, whose visibility only an aged-out copy named", mergedRead, len(frames))
		}
		refusedUnavailable(t, "the read with no copy", answer.RequestID, answer)
	}
	if _, present := waitGauge(t, oc.a, "own", "control_empty"); !present {
		t.Error("the wait gauge shows no own-mailbox wait under cause control_empty")
	}
	if !strings.Contains(oc.logs.String(), `"cause":"control_empty"`) {
		t.Error("no wait logged the cause control_empty")
	}
	if sender == nil || catchup.SendingClientForTest(oc.a.service) != sender || !catchup.ConfirmationSenderUsableForTest(oc.a.service, sender) {
		t.Fatal("the replica's sending connection changed or ended across the reads, so they show nothing of the time before its renewal")
	}
	free()
	oc.pass(0, line(closingP, native.ProjectVisibilityPublic, 11))
	sends("once a new copy names P public")
}

func ownRepositoryCases(t *testing.T, mergeState bool) {
	oc := newOwnCase(t)
	oc.set(closingListed)
	oc.pass(0, line(closingListed, native.ProjectVisibilityPublic, 1))
	subject := oc.subject
	if mergeState {
		subject = must(native.MergeStateSubject("acme", "site_io", "7", rigSession))
	}
	var seqs []uint64
	for _, payload := range []string{`{"repo":"acme/site_io"}`, `{"repo":"acme/site.io"}`, `{}`, `{"repo":"acme/site.io","Repo":"acme/site_io"}`, `{"repo":"acme/site_io","__proto__":{}}`} {
		seqs = append(seqs, oc.copy(subject, githubEvent(t, subject, payload)))
	}
	for _, mergedRead := range []bool{true, false} {
		before := githubWithheld(t, oc.a.service, "not_in_project")
		answer, frames := oc.attempt(mergedRead)
		resultOf(t, "event repository decision", answer.RequestID, answer)
		if len(frames) == 0 || frames[0].frame.Sequence != seqs[0] || frames[0].frame.Item.Type != native.ItemTypeCopy {
			t.Fatalf("permitted event missing: %+v", frames)
		}
		if mergedRead {
			if len(frames) != 1 {
				t.Fatalf("merged read leaked withheld events: %+v", frames)
			}
		} else {
			requireWithheld(t, frames[1:], seqs[1:]...)
		}
		if got := githubWithheld(t, oc.a.service, "not_in_project") - before; got != 2 {
			t.Errorf("not_in_project increased by %d, want 2", got)
		}
	}
	for _, reason := range []string{"ambiguous_key", "prototype_key"} {
		if got := githubWithheld(t, oc.a.service, reason); got != 2 {
			t.Errorf("%s counted %d, want 2", reason, got)
		}
	}
}

func TestTheOwnMailboxGitHubCopyFollowsTheEventsRepository(t *testing.T) {
	ownRepositoryCases(t, false)
}
func TestAnOwnMergeStateCopyIsJudgedByItsPayloadsRepo(t *testing.T) {
	oc := newOwnCase(t)
	oc.r.writer.AuthorityRecord("acme", "docs.io", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "docs.io", Projects: []string{closingListed}}}})
	oc.r.writer.AuthorityRecord("acme", "tools.io", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "tools.io", Projects: []string{closingP}}}})
	oc.pass(0, line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPrivate, 10))
	docs := must(native.MergeStateSubject("acme", "docs.io", "7", rigSession))
	tools := must(native.MergeStateSubject("acme", "tools.io", "8", rigSession))
	sent := oc.copy(docs, repositoryEvent(t, docs, "acme/docs.io"))
	unlisted := oc.copy(docs, repositoryEvent(t, docs, "acme/docs_io"))
	private := oc.copy(tools, repositoryEvent(t, tools, "acme/tools.io"))
	for _, mergedRead := range []bool{true, false} {
		before := githubWithheld(t, oc.a.service, "not_in_project")
		answer, frames := oc.attempt(mergedRead)
		resultOf(t, "own merge-state payload", answer.RequestID, answer)
		if len(frames) == 0 || frames[0].frame.Sequence != sent || frames[0].frame.Item.Type != native.ItemTypeCopy {
			t.Fatalf("own merge-state read withheld permitted dotted repository: %+v", frames)
		}
		if mergedRead {
			if len(frames) != 1 {
				t.Fatalf("merged read sent private or unlisted merge-state copy: %+v", frames)
			}
		} else {
			requireWithheld(t, frames[1:], unlisted, private)
		}
		if got := githubWithheld(t, oc.a.service, "not_in_project") - before; got != 2 {
			t.Fatalf("merge-state withholds counted %d, want 2", got)
		}
	}
}

func TestTheSetInForceIsTheOneTheAppliedPassRecordsIndexNames(t *testing.T) {
	for _, listed := range []bool{true, false} {
		t.Run(fmt.Sprint(listed), func(t *testing.T) {
			oc := newOwnCase(t)
			_, older, _, _ := oc.caseN()
			oc.answerNewestSetWith(older)
			if !listed {
				oc.pass(oc.index(), line(closingListed, native.ProjectVisibilityPublic, 1))
			}
			seq := oc.copy(oc.subject, repositoryEvent(t, oc.subject, "acme/site_io"))
			for _, mergedRead := range []bool{true, false} {
				answer, frames := oc.attempt(mergedRead)
				resultOf(t, "indexed own copy", answer.RequestID, answer)
				if mergedRead {
					if len(frames) != 0 {
						t.Fatalf("merged read sent private indexed event: %+v", frames)
					}
				} else {
					requireWithheld(t, frames, seq)
				}
			}
		})
	}
}

func TestAnOwnMailboxCopyWaitsAcrossARestoreOfNotifications(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("new_replica_%t", restart), func(t *testing.T) {
			run := catchuptest.NewRunClock()
			oc := newOwnCase(t, run)
			oc.set(closingListed)
			oc.pass(0, line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPublic, 10))
			seq := oc.copy(oc.subject, repositoryEvent(t, oc.subject, "acme/site_io"))
			projectCopy := oc.copy(contracts.AgentSubject(closingP, rigSession), []byte("P's project copy"))
			archive, err := testnats.SnapshotStream(testnats.Context(t), oc.r.operator, bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			oc.pass(0, line(closingP, native.ProjectVisibilityPrivate, 11))
			if restart {
				stopReplica(t, oc.a)
			}
			restoreNotificationsFrom(t, oc.r, archive, oc.r.writer.Head(rigSession, oc.n.ctx).Revision)
			if restart {
				oc.a = oc.r.start("c", 0, replicaConfig{hooks: catchup.Hooks{WaitClock: run}, logger: slog.New(slog.NewJSONHandler(oc.logs, nil))})
			}
			oldAt := time.Now().Add(-121 * time.Second)
			oc.r.writer.PassCopy(listenerwire.CatchupPassRecord{NotificationsStreamID: "before-restored-notifications", CoveredSeq: 1, CoveredAt: oldAt, Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 11)}})
			captured := oc.r.writer.Notification(alphaTopic, []byte("captured after restore"))
			if !oc.storedAt(captured).After(oldAt.Add(60 * time.Second)) {
				t.Fatal("captured message is not over 60 seconds after covered_at")
			}
			for step := range 2 {
				before := len(oc.logs.String())
				answer, frames := oc.attempt(false)
				refusedUnavailable(t, "restored own authority", answer.RequestID, answer)
				if len(frames) != 0 {
					t.Fatalf("restored read sent %d frames", len(frames))
				}
				if !strings.Contains(oc.logs.String()[before:], `"cause":"identity"`) {
					t.Fatalf("restore step %d lacks identity cause: %s", step, oc.logs.String()[before:])
				}
				run.Step(t, 30*time.Second)
				answer, _ = oc.attempt(false)
				refusedUnavailable(t, "restore overlap gauge", answer.RequestID, answer)
				requireWaitGauge(t, oc.a, "own", "identity", int64(step+1)*30)
				requireNoWaitGauge(t, oc.a, "own", "stale")
				if step == 0 {
					oc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 11)}})
				}
			}
			oc.set(closingP)
			oc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 11)}})
			answer, frames := oc.attempt(false)
			resultOf(t, "authority above restored floor", answer.RequestID, answer)
			requireWithheld(t, frames, seq, projectCopy)
		})
	}
}

func TestAnOwnMailboxCopyAtTheRestoredControlFloorWaits(t *testing.T) {
	oc := newOwnCase(t)
	oc.copy(contracts.AgentSubject(closingP, rigSession), []byte("private"))
	copySeq := oc.r.writer.PassCopy(listenerwire.CatchupPassRecord{ControlStreamID: "own-restored-control", Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 10)}})
	oc.r.writer.RestoreControl(listenerwire.CatchupRecoveryRecord{RecoveryID: "own-control-restore", PreviousStreamID: oc.r.writer.ControlIdentity(), StreamID: "own-restored-control", RestoredThrough: copySeq})
	answer, frames := oc.attempt(false)
	refusedUnavailable(t, "own copy at control floor", answer.RequestID, answer)
	if len(frames) != 0 || !strings.Contains(oc.logs.String(), `"cause":"identity"`) {
		t.Fatalf("control floor sent copies or lacked identity cause: frames %d, logs %s", len(frames), oc.logs.String())
	}
}
