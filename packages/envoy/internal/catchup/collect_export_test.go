package catchup

import (
	"context"
	"errors"
	"math"
	"reflect"
	"runtime"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RefusalOf is the refusal the service answered in place of err's operation, when it refused it.
func RefusalOf(err error) (*listenerwire.CatchupRefusal, bool) {
	var refused *refusedError
	if !errors.As(err, &refused) {
		return nil, false
	}
	return refused.refusal, true
}

// CollectorForTest is a replica's collection at a test's ages.
type CollectorForTest struct{ collector collector }

// CollectionPassForTest is one collection pass, run step by step: Scan or ScanContext is its first
// step, and Prove, Fallback, Collect and DeleteHeads are the second to the fifth. Each step answers
// why it left each context it left to the next pass, nil when it left none.
type CollectionPassForTest struct {
	pass *collectionPass
	mark *collectionPassMark
}

// collectionPassMark names one pass, or one run of passes, in the context its work runs under.
type collectionPassMark struct{ _ bool }

type collectionPassKey struct{}

func (m *collectionPassMark) on(ctx context.Context) context.Context {
	return context.WithValue(ctx, collectionPassKey{}, m)
}

// CollectionPassOf names the pass of a CollectorForTest that work under ctx belongs to, every step
// of one pass and every pass of one Run alike, and is nil for any other work of the replica.
func CollectionPassOf(ctx context.Context) any { return ctx.Value(collectionPassKey{}) }

// passSteps are the second to the fifth step of a pass, in R7's order.
var passSteps = [...]func(*collectionPass, context.Context) error{
	(*collectionPass).prove, (*collectionPass).fallback, (*collectionPass).collect, (*collectionPass).deleteHeads,
}

// waitingStep is the step of R7 whose code makes the landing wait that calls it, read from the
// call stack, so a wait moved to another step cannot keep its old number: 0 where no step of
// passSteps is on the stack.
func waitingStep() int {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		for i, step := range passSteps {
			name := runtime.FuncForPC(reflect.ValueOf(step).Pointer()).Name()
			if frame.Function == name || strings.HasPrefix(frame.Function, name+".") {
				return i + 2
			}
		}
		if !more {
			return 0
		}
	}
}

// armedFor is the time left to the deadline of wait, a landing wait's own context.
func armedFor(wait context.Context) time.Duration {
	deadline, bounded := wait.Deadline()
	if !bounded {
		return math.MaxInt64
	}
	return time.Until(deadline)
}

// NewCollectorForTest is the collection of s at ages.
func NewCollectorForTest(s *Service, ages CollectionAges) *CollectorForTest {
	return &CollectorForTest{collector: ages.over(s.collector())}
}

// Pass runs one collection pass.
func (c *CollectorForTest) Pass(ctx context.Context) error {
	return c.collector.pass(new(collectionPassMark).on(ctx))
}

// Run runs passes until ctx ends.
func (c *CollectorForTest) Run(ctx context.Context) error {
	return c.collector.run(new(collectionPassMark).on(ctx))
}

// Scan is the first step of a pass over the whole bucket, which creates the generation key.
func (c *CollectorForTest) Scan(ctx context.Context) (*CollectionPassForTest, error) {
	mark := new(collectionPassMark)
	p, err := c.collector.scan(mark.on(ctx))
	if err != nil {
		return nil, err
	}
	return &CollectionPassForTest{pass: p, mark: mark}, nil
}

// ScanContext is the first step of a pass of context cid of session sid alone, on the replica's
// connections.
func (c *CollectorForTest) ScanContext(ctx context.Context, sid, cid string) (*CollectionPassForTest, error) {
	s := c.collector.s
	mark := new(collectionPassMark)
	p, err := c.collector.scanContext(mark.on(ctx), s.store, s.pinned, sid, cid)
	if err != nil {
		return nil, err
	}
	return &CollectionPassForTest{pass: p, mark: mark}, nil
}

// Prove is the second step.
func (p *CollectionPassForTest) Prove(ctx context.Context) error {
	return p.pass.prove(p.mark.on(ctx))
}

// Fallback is the third step.
func (p *CollectionPassForTest) Fallback(ctx context.Context) error {
	return p.pass.fallback(p.mark.on(ctx))
}

// Collect is the fourth step.
func (p *CollectionPassForTest) Collect(ctx context.Context) error {
	return p.pass.collect(p.mark.on(ctx))
}

// DeleteHeads is the fifth step.
func (p *CollectionPassForTest) DeleteHeads(ctx context.Context) error {
	return p.pass.deleteHeads(p.mark.on(ctx))
}

func CollectionFollowForTest(ctx context.Context, s *Service, sid, cid, change string, topics []string) (native.ContextCommitAnswer, error) {
	return s.changeTopics(ctx, sid, cid, listenerwire.CatchupChangeFollow, change, topics, false)
}

func CollectionLandingWaitForTest(err error) bool { return errors.Is(err, errLandingWait) }

func SetCollectorDeletesForTest(c *CollectorForTest, deleting func(context.Context, string)) {
	c.collector.collectorDeletes = deleting
}

func SetCollectorSlotWritingForTest(c *CollectorForTest, writing func(context.Context, string)) {
	c.collector.slotWriting = writing
}

// RecordCollectionForTest writes the collection record of one key on the head of context cid of
// session sid, as the fourth step's record does, on s's pinned connection, and answers its
// revision.
func RecordCollectionForTest(ctx context.Context, s *Service, sid, cid string) (uint64, error) {
	conn, err := s.pinned()
	if err != nil {
		return 0, err
	}
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return 0, err
	}
	p := &collectionPass{c: s.collector(), scanConn: s.store, attempt: s.pinned}
	recorded, err := p.record(ctx, conn, h, 1)
	return recorded.revision, err
}

// RetirementDueAtForTest is whether the retirement decision finds due the head of context cid of
// session sid, taken as holding, at revision and under no registration pair, the retirement whose
// identity is origin's at revision.
func RetirementDueAtForTest(ctx context.Context, s *Service, sid, cid string, revision uint64, origin string) (bool, error) {
	conn, err := s.pinned()
	if err != nil {
		return false, err
	}
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return false, err
	}
	value := *h.value
	value.Change.Identity.Origin = origin
	value.Change.Identity.Revision = &revision
	h.value, h.revision = &value, revision
	value.Registration.ContextRetirementPair = nil
	p := &collectionPass{c: s.collector(), scanConn: s.store, attempt: s.pinned}
	if err := p.readNotifications(ctx); err != nil {
		return false, err
	}
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return false, err
	}
	dated, err := p.dateRetirement(ctx, conn, &collection{sid: sid, cid: cid, h: h}, bucket)
	return dated.due, err
}

// CountedFaultsKeptForTest is how many retirements s remembers having counted a store fault for.
func CountedFaultsKeptForTest(s *Service) int { return len(s.collections.counted()) }

func SetCollectorClockForTest(c *CollectorForTest, now func() time.Time) {
	c.collector.monotonic = now
}

func HeadBeforeForTest(ctx context.Context, s *Service, sid, cid string, seq uint64) (bool, error) {
	conn, err := s.pinned()
	if err != nil {
		return false, err
	}
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return false, err
	}
	return s.headBefore(ctx, conn, h, seq)
}

func SessionContextsForTest(ctx context.Context, s *Service, sid string, anchor uint64) error {
	conn, err := s.pinned()
	if err != nil {
		return err
	}
	_, err = s.sessionContexts(ctx, conn, sid, anchor)
	return err
}
