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

// CollectionAgesForTest are the ages a test collector judges keys by, each zero for R7's: SkipWindow
// takes the place of the fallback sync's skip window of an hour, to which S is added, and PassHour of
// the hour a pass runs within.
type CollectionAgesForTest struct {
	Refresh, Delete, Every, SkipWindow, PassHour time.Duration
	MarkerTTL                                    string
}

// CollectorForTest is a replica's collection at a test's ages.
type CollectorForTest struct{ collector collector }

// CollectionPassForTest is one collection pass, run step by step: Scan or ScanContext is its first
// step, and Prove, Fallback, Collect and DeleteHeads are the second to the fifth. Each step answers
// why it left each context it left to the next pass, nil when it left none.
type CollectionPassForTest struct{ pass *collectionPass }

// NewCollectorForTest is the collection of s at ages.
func NewCollectorForTest(s *Service, ages CollectionAgesForTest) *CollectorForTest {
	c := s.collector()
	if ages.Refresh > 0 {
		c.refreshAge = ages.Refresh
	}
	if ages.Delete > 0 {
		c.deleteAge = ages.Delete
	}
	if ages.Every > 0 {
		c.every = ages.Every
	}
	if ages.MarkerTTL != "" {
		c.markerTTL = ages.MarkerTTL
	}
	if ages.SkipWindow > 0 {
		c.skipWindow = ages.SkipWindow
	}
	if ages.PassHour > 0 {
		c.passHour = ages.PassHour
	}
	return &CollectorForTest{collector: c}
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

// CollectionConflictForTest reports whether err is a collection record another write came before.
func CollectionConflictForTest(err error) bool { return errors.Is(err, errHeadMoved) }

func CollectionFollowForTest(ctx context.Context, s *Service, sid, cid, change string, topics []string) (native.ContextCommitAnswer, error) {
	return s.changeTopics(ctx, sid, cid, listenerwire.CatchupChangeFollow, change, topics)
}

func CollectionLandingWaitForTest(err error) bool { return errors.Is(err, errLandingWait) }
