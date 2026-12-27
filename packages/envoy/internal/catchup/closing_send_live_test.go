//go:build natslive

package catchup_test

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheClosingBetweenTwoPagesStopsTheNextPage(t *testing.T) {
	for _, path := range closingPaths {
		t.Run(path.name, func(t *testing.T) {
			held, release := make(chan struct{}, 1), make(chan struct{})
			var armed atomic.Bool
			c := newClosingSendCaseWithTail(t, path, catchup.Hooks{SendHeld: func(ctx context.Context, msg bus.SubjectWrite) {
				if armed.CompareAndSwap(true, false) {
					held <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
			}}, path.name == "own_mailbox")
			if path.name != "stored_read" {
				first := path.start(c, c.n)
				got := c.content(first)
				if len(got) == 0 {
					t.Fatalf("public first page sent no copies: %s", first)
				}
				if path.name == "own_mailbox" {
					copy := c.copies[0]
					if first.answer.Result == nil || len(got) != 1 || got[0] != copy || first.answer.Result.LastFrameSeq != copy || first.answer.Result.TailSeq != copy || first.answer.Result.BoundEnded {
						t.Fatalf("public own first page sent %v with answer %s, want only copy %d at its captured tail without bound_ended", got, first, copy)
					}
					for range 2 {
						seq := c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: c.n.ctx, OriginSubject: contracts.AgentSubject(closingP, rigSession), Data: []byte("P's later copy")})
						c.copies = append(c.copies, seq)
					}
				} else if len(got) >= len(c.copies) {
					t.Fatalf("fixture sent all %d copies in its first page", len(got))
				}
				if path.name == "inherited_read" {
					if first.inherited.Result == nil {
						t.Fatalf("public inherited first page refused: %+v", first.inherited)
					}
					progress := native.ProgressReport{}
					for _, covered := range first.inherited.Result.Covered {
						if covered.LastSeq != 0 {
							progress = append(progress, native.PredecessorSeq{Session: covered.Session, LastSeq: covered.LastSeq})
						}
					}
					path.start = func(c *closingSendCase, n *client) closingResult {
						answer, frames := n.inherit("", progress)
						return closingResult{inherited: &answer, frames: frames}
					}
				} else {
					if first.answer.Result == nil {
						t.Fatalf("public first page refused: %s", first)
					}
					if path.name == "merged_view" && !first.answer.Result.BoundEnded {
						t.Fatal("fixture did not span frame pages")
					}
					cursor := first.answer.Result.LastFrameSeq
					path.start = func(c *closingSendCase, n *client) closingResult {
						c.r.idle(n.ctx)
						id := newRequestID()
						request := own(id, cursor)
						if c.path.name == "merged_view" {
							request = merged(id, c.r.writer.MailboxIdentity(), cursor)
						}
						n.send(request)
						answer, at := n.answerOf(id)
						return closingResult{answer: &answer, frames: n.framesOf(id, at)}
					}
				}
			}
			armed.Store(true)
			result := make(chan closingResult, 1)
			go func() { result <- path.start(c, c.n) }()
			testwait.UntilBeforeAnswer(t, "the content send before hand-over", "the read", result, func() (bool, bool) {
				select {
				case <-held:
					return true, true
				default:
					return false, false
				}
			})
			c.pass(native.ProjectVisibilityPrivate, 11)
			close(release)
			closed := testwait.Receive(t, "read after closing while its send waited", result)
			c.requireClosed(closed)
			if path.name == "own_mailbox" {
				requireWithheld(t, closed.frames, c.copies[1:]...)
			}
		})
	}
}

func TestClosingWithholdsEveryPathOfAPrivateProject(t *testing.T) {
	for _, path := range closingPaths {
		t.Run(path.name, func(t *testing.T) {
			c := newClosingSendCase(t, path, nil)
			c.requireOpen(path.start(c, c.n))
			c.pass(native.ProjectVisibilityPrivate, 11)
			c.requireClosed(path.start(c, c.n))
			c.requireOpen(path.start(c, c.m))
			if path.name != "stored_read" {
				c.pass(native.ProjectVisibilityPublic, 10)
				c.requireWait(path.start(c, c.n))
			}
		})
	}
}

func TestClosingWithholdsTheOwnMailboxItemsOfAPrivateProject(t *testing.T) {
	closingOwnWithheldItems(t)
}

func TestReplaySendsNoFrameForAWithheldCopy(t *testing.T) {
	c := newClosingSendCase(t, closingPaths[0], nil)
	c.pass(native.ProjectVisibilityPrivate, 11)
	id := newRequestID()
	operator := c.r.cluster.Connect(t, 2, c.r.cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
	request := listenerwire.CatchupReplayRequest{RequestID: id, SessionID: rigSession, ContextID: c.n.ctx}
	msg, err := operator.RequestWithContext(testnats.Context(t), must(listenerwire.CatchupReplaySubject(replayOperator)), encode(t, request))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReplayAnswer](msg.Data)
	if err != nil || answer.Result == nil {
		t.Fatalf("replay answer %q (%v)", msg.Data, err)
	}
	if answer.Result.LastFrameSeq != 0 {
		t.Fatalf("withheld replay advanced chain to %d", answer.Result.LastFrameSeq)
	}
	for _, d := range c.n.framesOf(id, -1) {
		if d.frame.Item.Type == native.ItemTypeCopy || d.frame.Item.Type == native.ItemTypeGap {
			t.Fatalf("replay emitted withheld copy/item %+v", d.frame)
		}
	}
}

func TestAStoredReadRechecksEachEventsRepositoryBeforeItsAnswer(t *testing.T) {
	held, release := make(chan struct{}, 1), make(chan struct{})
	var armed atomic.Bool
	rc := newReadCase(t, catchup.Hooks{SendHeld: func(ctx context.Context, msg bus.SubjectWrite) {
		if armed.CompareAndSwap(true, false) {
			held <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}})
	n := rc.r.client(1, rc.r.publicContext(rigSession, closingListed))
	subject := "notifications.github.acme.a_b.push.branch.main"
	rc.r.writer.AuthorityRecord("acme", "a.b", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "a.b", Projects: []string{closingListed}}, {Owner: "acme", Repo: "a_b", Projects: []string{closingP}}}})
	first := rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a.b"))
	rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a_b"))
	rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPublic, 10)}})
	armed.Store(true)
	result := make(chan listenerwire.CatchupStoredReadAnswer, 1)
	go func() { result <- n.storedRead(readAfter(subject, rc.identity, 0, 10)) }()
	testwait.Receive(t, "stored mixed-repository answer", held)
	rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPrivate, 11)}})
	requireApplied(t, rc.a, rc.r.writer.ControlIdentity(), rc.r.writer.LastCopy())
	close(release)
	answer := testwait.Receive(t, "rechecked stored answer", result)
	page := pageOf(t, "rechecked mixed repository", answer)

	if len(page.Messages) != 1 || page.Messages[0].Seq != first {
		t.Fatalf("stored answer retained closed event: %+v", page.Messages)
	}
	if !strings.Contains(encoded(answer), "messages") {
		t.Fatal("no stored page")
	}
}
func TestAnInheritedCopyThatBecomesUndecidedBeforeSendRaisesNoBound(t *testing.T) {
	held, release := make(chan struct{}, 1), make(chan struct{})
	var armed atomic.Bool
	path := closingPaths[2]
	c := newClosingSendCase(t, path, func(ctx context.Context, msg bus.SubjectWrite) {
		if armed.CompareAndSwap(true, false) {
			held <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	})
	armed.Store(true)
	result := make(chan closingResult, 1)
	go func() { result <- path.start(c, c.n) }()
	testwait.Receive(t, "inherited copy before final decision", held)
	c.pass(native.ProjectVisibilityPublic, 9)
	close(release)
	c.requireWait(testwait.Receive(t, "inherited wait after lower revision", result))
	progress := c.r.predecessorProgress(rigSession, c.n.ctx, "ses_closing_sender")
	if progress.Progress != 0 || progress.SentThrough != 0 {
		t.Fatalf("undecided inherited copy advanced bound: %+v", progress)
	}
}

func TestAnInheritedGapItemBecomesACopyWhenItsFinalDecisionPermitsIt(t *testing.T) {
	held, release := make(chan struct{}, 1), make(chan struct{})
	var armed atomic.Bool
	chains := catchuptest.NewChains()
	const pred = "ses_closing_gap"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{chain: chains, hooks: catchup.Hooks{
		EvidenceStatus: func(_ context.Context, _ string, status bus.StreamStatus) (bus.StreamStatus, error) {
			status.ServerTime = time.Now().Add(80 * time.Hour)
			return status, nil
		},
		SendHeld: func(ctx context.Context, _ bus.SubjectWrite) {
			if armed.CompareAndSwap(true, false) {
				held <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		},
	}})
	n := r.client(1, r.publicContext(rigSession, closingListed))
	x := newContext()
	missing := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: x})
	body := []byte("newly public copy")
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: x, OriginSubject: contracts.AgentSubject(closingP, pred), Data: body, Predecessor: r.named(missing)})
	claimDelete(r, native.MailboxStream, missing)
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 10)}})
	requireApplied(t, a, r.writer.ControlIdentity(), r.writer.LastCopy())
	armed.Store(true)
	result := make(chan closingResult, 1)
	go func() {
		answer, frames := n.inherit("", nil)
		result <- closingResult{inherited: &answer, frames: frames}
	}()
	testwait.Receive(t, "selected inherited gap item", held)
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 11)}})
	requireApplied(t, a, r.writer.ControlIdentity(), r.writer.LastCopy())
	close(release)
	got := testwait.Receive(t, "newly permitted inherited copy", result)
	requireInherited(t, *got.inherited, got.frames, seq)
	if len(got.frames) != 1 || got.frames[0].frame.Item.Type != native.ItemTypeCopy || got.frames[0].frame.GapBefore == nil || string(got.frames[0].msg.Data) != string(body) {
		t.Fatalf("final decision kept obsolete gap item: %+v", got.frames)
	}
}

// A library refuses a copy only after the answer of the read that sent it, which comes after the
// read stored its sends. A refusal between the two finds no send in N's progress, so it is answered
// copy_not_found and records nothing, and the read still stores its sends over the progress that
// answer wrote.
func TestARefusalBeforeTheInheritedSentBoundRecordsNothingAndThenSucceeds(t *testing.T) {
	held, release := make(chan struct{}, 1), make(chan struct{})
	var armed atomic.Bool
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	const pred = "ses_refusal_race"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	r.start("a", 0, replicaConfig{chain: chains, hooks: catchup.Hooks{Framed: func(ctx context.Context, _ listenerwire.CatchupQueuedRequest, _ uint64) {
		if armed.CompareAndSwap(true, false) {
			held <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}}})
	cid, _ := r.registerContext(rigSession)
	n := r.client(1, cid)
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: newContext()})
	armed.Store(true)
	result := make(chan closingResult, 1)
	go func() {
		answer, frames := n.inherit("", nil)
		result <- closingResult{inherited: &answer, frames: frames}
	}()
	testwait.Receive(t, "frame before inherited bound", held)
	answer := n.refuseCopy(seq)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalCopyNotFound {
		t.Fatalf("refusal before bound answered %+v, want copy_not_found", answer)
	}
	if progress := r.predecessorProgress(rigSession, cid, pred); progress.SentThrough != 0 {
		t.Fatalf("bound raised before sends completed: %+v", progress)
	}
	if letters := r.messagesOn(must(native.DeadLetterSubject(rigSession, cid))); len(letters) != 0 {
		t.Fatalf("the refusal before the bound recorded %d dead letters, want none", len(letters))
	}
	close(release)
	sent := testwait.Receive(t, "inherited terminal after bound", result)
	requireInherited(t, *sent.inherited, sent.frames, seq)
	if accepted := n.refuseCopy(seq); accepted.Result == nil {
		t.Fatalf("refusal after bound not accepted: %+v", accepted)
	}
}

func TestAnInheritedEarlyStopRaisesOnlyEachPredecessorsActualSentBound(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	const p1, p2 = "ses_interleaved_p1", "ses_interleaved_p2"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), p1, p2)...)
	var second atomic.Uint64
	var a *replica
	a = r.start("a", 0, replicaConfig{chain: chains, hooks: catchup.Hooks{Framed: func(_ context.Context, _ listenerwire.CatchupQueuedRequest, seq uint64) {
		if seq == second.Load() {
			r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 9)}})
			requireApplied(t, a, r.writer.ControlIdentity(), r.writer.LastCopy())
		}
	}}})
	n := r.client(1, r.publicContext(rigSession, closingListed))
	x1, x2 := newContext(), newContext()
	first := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: p1, ContextID: x1, OriginSubject: contracts.AgentSubject(closingListed, p1)})
	two := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: p2, ContextID: x2, OriginSubject: contracts.AgentSubject(closingListed, p2)})
	second.Store(two)
	subject := must(native.MergeStateSubject("acme", "interleaved", "7", p1))
	r.writer.AuthorityRecord("acme", "interleaved", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "interleaved", Projects: []string{closingP}}}})
	three := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: p1, ContextID: x1, OriginSubject: subject, Data: repositoryEvent(t, subject, "acme/interleaved")})
	four := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: p2, ContextID: x2, OriginSubject: contracts.AgentSubject(closingListed, p2)})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 10)}})
	requireApplied(t, a, r.writer.ControlIdentity(), r.writer.LastCopy())
	answer, frames := n.inherit("", nil)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || len(frames) != 2 || frames[0].frame.Sequence != first || frames[1].frame.Sequence != two {
		t.Fatalf("early stop answered %+v with frames %+v", answer, frames)
	}
	for pred, want := range map[string]uint64{p1: first, p2: two} {
		if got := r.predecessorProgress(rigSession, n.ctx, pred); got.SentThrough != want {
			t.Fatalf("%s bound %+v, want %d", pred, got, want)
		}
	}
	n.tailProgress(native.ProgressReport{{Session: p1, LastSeq: three}, {Session: p2, LastSeq: four}})
	for pred, want := range map[string]uint64{p1: first, p2: two} {
		if got := r.predecessorProgress(rigSession, n.ctx, pred); got.Progress != want {
			t.Fatalf("%s report not capped: %+v, want %d", pred, got, want)
		}
	}
	if got := n.refuseCopy(four); got.Result != nil || got.Refusal == nil || got.Refusal.Code != listenerwire.CatchupRefusalCopyNotFound {
		t.Fatalf("unsent fourth copy accepted: %+v", got)
	}
}

func TestASelectedInheritedCopyExcludedAtSendDoesNotRaiseItsBound(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	const pred = "ses_closing_excluded"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	var first atomic.Uint64
	var a *replica
	a = r.start("a", 0, replicaConfig{chain: chains, hooks: catchup.Hooks{Framed: func(_ context.Context, _ listenerwire.CatchupQueuedRequest, seq uint64) {
		if seq == first.Load() {
			r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 11)}})
			requireApplied(t, a, r.writer.ControlIdentity(), r.writer.LastCopy())
		}
	}}})
	n := r.client(1, r.publicContext(rigSession, closingListed))
	x := newContext()
	sent := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: x, OriginSubject: contracts.AgentSubject(closingListed, pred)})
	first.Store(sent)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: x, OriginSubject: contracts.AgentSubject(closingP, pred)})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 10)}})
	requireApplied(t, a, r.writer.ControlIdentity(), r.writer.LastCopy())
	answer, frames := n.inherit("", nil)
	requireInherited(t, answer, frames, sent)
	if progress := r.predecessorProgress(rigSession, n.ctx, pred); progress.SentThrough != sent {
		t.Fatalf("excluded copy raised sent bound: %+v, want %d", progress, sent)
	}
}

// unsentCase is N's public context, which lists closingListed, with one gone predecessor whose
// copies of closingP, private until a test says otherwise, N inherits only while closingP is
// public, and whose copies of closingQ, which no pass record names, N never inherits. logs holds
// what the replica logged, and chainReads counts the pages it read of N's chain.
type unsentCase struct {
	t        *testing.T
	r        *rig
	a        *replica
	n        *client
	pred, x  string
	revision uint64
	logs     *predecessorLog
	chains   *catchuptest.Chains
	// chainReads is its own allocation: the replica's reads add to it from before the case exists.
	chainReads *atomic.Int64
}

func newUnsentCase(t *testing.T, pred string, hooks catchup.Hooks) *unsentCase {
	t.Helper()
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	chainReads := &atomic.Int64{}
	chains.BeforePage = func(context.Context, string, string) { chainReads.Add(1) }
	c := &unsentCase{t: t, r: r, pred: pred, x: newContext(), revision: 9, logs: &predecessorLog{}, chains: chains, chainReads: chainReads}
	c.a = r.start("a", 0, replicaConfig{chain: chains, hooks: hooks, logger: slog.New(c.logs)})
	c.n = r.client(1, r.publicContext(rigSession, closingListed))
	c.visibility(native.ProjectVisibilityPrivate)
	return c
}

// visibility gives closingP visibility at its next revision, applied.
func (c *unsentCase) visibility(visibility native.ProjectVisibility) {
	c.t.Helper()
	c.revision++
	c.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, visibility, c.revision)}})
	requireApplied(c.t, c.a, c.r.writer.ControlIdentity(), c.r.writer.LastCopy())
}

// copyOf stores a copy in P's mailbox from project's agent subject.
func (c *unsentCase) copyOf(project string) uint64 {
	c.t.Helper()
	return c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.pred, ContextID: c.x, OriginSubject: contracts.AgentSubject(project, c.pred)})
}

func (c *unsentCase) requireProgress(progress, sentThrough uint64, unsent ...listenerwire.CatchupUnsentRange) {
	c.t.Helper()
	want := listenerwire.CatchupPredecessorProgress{MailboxStreamID: c.r.writer.MailboxIdentity(), Progress: progress, SentThrough: sentThrough, Unsent: unsent}
	if got := c.r.predecessorProgress(rigSession, c.n.ctx, c.pred); !sameProgress(got, want) {
		c.t.Fatalf("the progress through %s holds %+v, want %+v", c.pred, got, want)
	}
}

// requireRefused fails unless N's refusal of seq is answered code, or recorded where code is "".
func (c *unsentCase) requireRefused(seq uint64, code listenerwire.CatchupRefusalCode) {
	c.t.Helper()
	got := c.n.refuseCopy(seq)
	if code == "" && got.Result == nil || code != "" && (got.Refusal == nil || got.Refusal.Code != code) {
		c.t.Fatalf("the refusal of %d was answered %+v, refusal %+v, want %q (recorded for none)", seq, got.Result, got.Refusal, code)
	}
}

func one(seq uint64) listenerwire.CatchupUnsentRange {
	return listenerwire.CatchupUnsentRange{First: seq, Last: seq}
}

// The read passes over P's copy of closingP while closingP is private and sends the copy after it,
// so sent_through passes the first copy. Once closingP is public that copy is eligible and at or
// below sent_through, and its refusal is still copy_not_found: the service never sent it.
func TestARefusalOfAPassedOverPredecessorCopyIsCopyNotFoundAfterItTurnsEligible(t *testing.T) {
	c := newUnsentCase(t, "ses_unsent_passed", catchup.Hooks{})
	skipped := c.copyOf(closingP)
	sent := c.copyOf(closingListed)
	answer, frames := c.n.inherit("", nil)
	requireInherited(t, answer, frames, sent)
	c.requireProgress(0, sent, one(skipped))
	c.visibility(native.ProjectVisibilityPublic)
	c.requireRefused(skipped, listenerwire.CatchupRefusalCopyNotFound)
	c.requireRefused(sent, "")
}

// A copy selected while closingP is public and withheld at its send, after closingP turns
// private, sits between two sent copies; once closingP is public again its refusal is
// copy_not_found.
func TestARefusalOfAPredecessorCopyWithheldAtItsSendIsCopyNotFound(t *testing.T) {
	var c *unsentCase
	var first atomic.Uint64
	c = newUnsentCase(t, "ses_unsent_withheld", catchup.Hooks{Framed: func(_ context.Context, _ listenerwire.CatchupQueuedRequest, seq uint64) {
		if seq == first.Load() {
			c.visibility(native.ProjectVisibilityPrivate)
		}
	}})
	c.visibility(native.ProjectVisibilityPublic)
	first.Store(c.copyOf(closingListed))
	withheld := c.copyOf(closingP)
	last := c.copyOf(closingListed)
	answer, frames := c.n.inherit("", nil)
	requireInherited(t, answer, frames, first.Load(), last)
	c.requireProgress(0, last, one(withheld))
	c.visibility(native.ProjectVisibilityPublic)
	c.requireRefused(withheld, listenerwire.CatchupRefusalCopyNotFound)
	c.requireRefused(last, "")
}

// A retention gap told before P's copy of private closingP sends a gap item in the copy's place,
// and a copy after it is sent; once closingP is public the refusal of the copy the item stood in
// for is copy_not_found.
func TestARefusalOfAPredecessorCopyAGapItemStoodInForIsCopyNotFound(t *testing.T) {
	const pred = "ses_unsent_gap_item"
	c := newUnsentCase(t, pred, catchup.Hooks{
		EvidenceStatus: func(_ context.Context, _ string, status bus.StreamStatus) (bus.StreamStatus, error) {
			status.ServerTime = time.Now().Add(80 * time.Hour)
			return status, nil
		},
	})
	missing := c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: c.x})
	stoodIn := c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: c.x, OriginSubject: contracts.AgentSubject(closingP, pred), Predecessor: c.r.named(missing)})
	claimDelete(c.r, native.MailboxStream, missing)
	after := c.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: c.x, OriginSubject: contracts.AgentSubject(closingListed, pred), Predecessor: c.r.named(stoodIn)})
	answer, frames := c.n.inherit("", nil)
	requireInherited(t, answer, frames, stoodIn, after)
	if frames[0].frame.Item.Type == native.ItemTypeCopy {
		t.Fatalf("the frame of %d carries the copy, want a gap item in its place: %+v", stoodIn, frames[0].frame)
	}
	c.requireProgress(0, after, listenerwire.CatchupUnsentRange{First: missing, Last: stoodIn})
	c.visibility(native.ProjectVisibilityPublic)
	c.requireRefused(stoodIn, listenerwire.CatchupRefusalCopyNotFound)
	c.requireRefused(after, "")
}

// A later read that sends a passed-over copy again takes it out of unsent, though sent_through
// does not rise, and N's refusal of it is then recorded.
func TestARefusalIsRecordedOnceALaterReadSendsThePassedOverCopy(t *testing.T) {
	c := newUnsentCase(t, "ses_unsent_sent_again", catchup.Hooks{})
	skipped := c.copyOf(closingP)
	sent := c.copyOf(closingListed)
	answer, frames := c.n.inherit("", nil)
	requireInherited(t, answer, frames, sent)
	c.visibility(native.ProjectVisibilityPublic)
	c.requireRefused(skipped, listenerwire.CatchupRefusalCopyNotFound)
	answer, frames = c.n.inherit("", nil)
	requireInherited(t, answer, frames, skipped, sent)
	c.requireRefused(skipped, "")
	c.requireProgress(0, sent)
}

// UnsentMax + 1 copies of private closingP, each between two copies N inherits, would need a range
// past the bound once the last inherited copy is sent: the read ends its page before it. N's
// progress through the last sent copy frees the ranges, and the next read sends the rest.
func TestAnInheritedReadEndsItsPageBeforeASeventeenthUnsentRange(t *testing.T) {
	c := newUnsentCase(t, "ses_unsent_seventeenth", catchup.Hooks{})
	var sent, skipped []uint64
	for range listenerwire.CatchupPredecessorProgressUnsentMax + 1 {
		sent = append(sent, c.copyOf(closingListed))
		skipped = append(skipped, c.copyOf(closingP))
	}
	sent = append(sent, c.copyOf(closingListed))
	answer, frames := c.n.inherit("", nil)
	requireInherited(t, answer, frames, sent[:len(sent)-1]...)
	var unsent []listenerwire.CatchupUnsentRange
	for _, seq := range skipped[:len(skipped)-1] {
		unsent = append(unsent, one(seq))
	}
	page := sent[len(sent)-2]
	c.requireProgress(0, page, unsent...)
	answer, frames = c.n.inherit("", native.ProgressReport{{Session: c.pred, LastSeq: page}})
	requireInherited(t, answer, frames, sent[len(sent)-1])
	c.requireProgress(page, sent[len(sent)-1], one(skipped[len(skipped)-1]))
}

// Each progress N reports drops the unsent ranges at or below it, and cuts a range it lands in.
func TestAProgressReportDropsTheUnsentRangesAtOrBelowIt(t *testing.T) {
	c := newUnsentCase(t, "ses_unsent_pruned", catchup.Hooks{})
	k1, k2 := c.copyOf(closingP), c.copyOf(closingP)
	s1 := c.copyOf(closingListed)
	k3 := c.copyOf(closingP)
	s2 := c.copyOf(closingListed)
	answer, frames := c.n.inherit("", nil)
	requireInherited(t, answer, frames, s1, s2)
	c.requireProgress(0, s2, listenerwire.CatchupUnsentRange{First: k1, Last: k2}, one(k3))
	c.n.tailProgress(native.ProgressReport{{Session: c.pred, LastSeq: k1}})
	c.requireProgress(k1, s2, listenerwire.CatchupUnsentRange{First: k1 + 1, Last: k2}, one(k3))
	c.n.tailProgress(native.ProgressReport{{Session: c.pred, LastSeq: s1}})
	c.requireProgress(s1, s2, one(k3))
	c.n.tailProgress(native.ProgressReport{{Session: c.pred, LastSeq: s2}})
	c.requireProgress(s2, s2)
}

// A retention gap told on a copy past the page's bytes is not lost: P's mailbox A holds a1, then its
// mailbox B holds b1, then A holds a2 naming a1, which aged out, and b1 and a2 each take three
// fifths of the page. Sending b1 alone would carry N's progress past the missing a1, so no later
// read would tell the gap: the read sends b1 and a2, the gap on a2's frame.
func TestAnInheritedPageKeepsTheCopyThatTellsAGapBelowACopyItSends(t *testing.T) {
	const pred = "ses_gap_past_bytes"
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	r.start("a", 0, replicaConfig{chain: chains, hooks: catchup.Hooks{
		EvidenceStatus: func(_ context.Context, _ string, status bus.StreamStatus) (bus.StreamStatus, error) {
			status.ServerTime = time.Now().Add(80 * time.Hour)
			return status, nil
		},
	}})
	cid, _ := r.registerContext(rigSession)
	n := r.client(1, cid)
	budget, err := native.StoredReadPageBudgetBytes(r.operator.MaxPayload())
	if err != nil {
		t.Fatalf("the page budget of the servers' max_payload: %v", err)
	}
	body := []byte(strings.Repeat("b", int(budget*3/5)))
	mailboxA, mailboxB := newContext(), newContext()
	a1 := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: mailboxA})
	b1 := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: mailboxB, Data: body})
	a2 := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: mailboxA, Data: body, Predecessor: r.named(a1)})
	claimDelete(r, native.MailboxStream, a1)
	answer, frames := n.inherit("", nil)
	requireInherited(t, answer, frames, b1, a2)
	if frames[1].frame.GapBefore == nil {
		t.Fatalf("the frame of %d tells no gap before it, want the gap of the missing %d: %+v", a2, a1, frames[1].frame)
	}
}
