package catchup

import (
	"context"
	"errors"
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
type CollectionPassForTest struct{ pass *collectionPass }

// CollectionAges are the ages a test's collection judges keys by, each zero for R7's: SkipWindow
// takes the place of the fallback sync's skip window of an hour, to which S is added, PassHour of
// the hour a pass runs within, and Every of the time between the starts of two passes.
type CollectionAges struct {
	Refresh, Delete, Every, SkipWindow, PassHour time.Duration
	MarkerTTL                                    string
}

// over is c at each age a sets.
func (a CollectionAges) over(c collector) collector {
	if a.Refresh > 0 {
		c.refreshAge = a.Refresh
	}
	if a.Delete > 0 {
		c.deleteAge = a.Delete
	}
	if a.Every > 0 {
		c.every = a.Every
	}
	if a.MarkerTTL != "" {
		c.markerTTL = a.MarkerTTL
	}
	if a.SkipWindow > 0 {
		c.skipWindow = a.SkipWindow
	}
	if a.PassHour > 0 {
		c.passHour = a.PassHour
	}
	return c
}

// NewCollectorForTest is the collection of s at ages.
func NewCollectorForTest(s *Service, ages CollectionAges) *CollectorForTest {
	return &CollectorForTest{collector: ages.over(s.collector())}
}

// Pass runs one collection pass.
func (c *CollectorForTest) Pass(ctx context.Context) error { return c.collector.pass(ctx) }

// Run runs passes until ctx ends.
func (c *CollectorForTest) Run(ctx context.Context) error { return c.collector.run(ctx) }

// Scan is the first step of a pass over the whole bucket, which creates the generation key.
func (c *CollectorForTest) Scan(ctx context.Context) (*CollectionPassForTest, error) {
	p, err := c.collector.scan(ctx)
	if err != nil {
		return nil, err
	}
	return &CollectionPassForTest{pass: p}, nil
}

// ScanContext is the first step of a pass of context cid of session sid alone, on the replica's
// connections.
func (c *CollectorForTest) ScanContext(ctx context.Context, sid, cid string) (*CollectionPassForTest, error) {
	s := c.collector.s
	p, err := c.collector.scanContext(ctx, s.store, s.pinned, sid, cid)
	if err != nil {
		return nil, err
	}
	return &CollectionPassForTest{pass: p}, nil
}

// Prove is the second step.
func (p *CollectionPassForTest) Prove(ctx context.Context) error { return p.pass.prove(ctx) }

// Fallback is the third step.
func (p *CollectionPassForTest) Fallback(ctx context.Context) error { return p.pass.fallback(ctx) }

// Collect is the fourth step.
func (p *CollectionPassForTest) Collect(ctx context.Context) error { return p.pass.collect(ctx) }

// DeleteHeads is the fifth step.
func (p *CollectionPassForTest) DeleteHeads(ctx context.Context) error {
	return p.pass.deleteHeads(ctx)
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

func RetirementPassedAtForTest(ctx context.Context, s *Service, sid, cid string, revision uint64, origin string, now time.Time) (bool, error) {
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
	h.value, h.revision, h.at = &value, revision, now.Add(-time.Hour)
	value.Registration.ContextRetirementPair = nil
	p := &collectionPass{c: s.collector(), scanConn: s.store, attempt: s.pinned}
	return p.retirementPassed(ctx, conn, &collection{sid: sid, cid: cid, h: h}, now)
}

func SetCollectorClockForTest(c *CollectorForTest, now func() time.Time) {
	c.collector.monotonic = now
}

func HeadBeforeForTest(ctx context.Context, s *Service, sid, cid string, seq uint64) (bool, error) {
	conn, err := s.pinned()
	if err != nil {
		return false, err
	}
	return s.headBefore(ctx, conn, head{sid: sid, cid: cid}, seq)
}

func SessionContextsForTest(ctx context.Context, s *Service, sid string, anchor uint64) error {
	conn, err := s.pinned()
	if err != nil {
		return err
	}
	_, err = s.sessionContexts(ctx, conn, sid, anchor)
	return err
}
