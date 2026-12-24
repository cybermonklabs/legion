//go:build natslive

package catchup_test

import (
	"context"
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
			c := newClosingSendCase(t, path, func(ctx context.Context, msg bus.SubjectWrite) {
				if armed.CompareAndSwap(true, false) {
					held <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
			})
			if path.name != "stored_read" {
				first := path.start(c, c.n)
				if got := c.content(first); len(got) == 0 {
					t.Fatalf("public first page sent no copies")
				}
				if got := c.content(first); len(got) >= len(c.copies) {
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
					if !first.answer.Result.BoundEnded {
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
			testwait.Receive(t, "the content send before hand-over", held)
			c.pass(native.ProjectVisibilityPrivate, 11)
			close(release)
			c.requireClosed(testwait.Receive(t, "read after closing while its send waited", result))
		})
	}
}

func TestClosingWithholdsEveryPathOfAPrivateProject(t *testing.T) {
	for _, path := range closingPaths {
		t.Run(path.name, func(t *testing.T) {
			c := newClosingSendCase(t, path, nil)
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

func TestARefusalBeforeTheInheritedSentBoundWaitsAndThenSucceeds(t *testing.T) {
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
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil {
		t.Fatalf("refusal before bound answered %+v, want unavailable", answer)
	}
	if progress := r.predecessorProgress(rigSession, cid, pred); progress.SentThrough != 0 {
		t.Fatalf("bound raised before sends completed: %+v", progress)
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
	if got := n.refuseCopy(four); got.Result != nil || got.Refusal == nil || got.Refusal.Code != listenerwire.CatchupRefusalUnavailable {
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
