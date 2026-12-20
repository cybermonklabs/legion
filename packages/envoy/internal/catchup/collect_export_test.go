package catchup

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// CollectionAgesForTest are the ages a test collector judges keys by, each zero for R7's.
type CollectionAgesForTest struct {
	Refresh, Delete, Every time.Duration
	MarkerTTL              string
}

// CollectorForTest is a replica's collection at a test's ages.
type CollectorForTest struct{ collector collector }

// CollectionAttemptForTest is one collection attempt on one context, run step by step.
type CollectionAttemptForTest struct{ attempt *collection }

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
	return &CollectorForTest{collector: c}
}

// Pass runs one collection pass.
func (c *CollectorForTest) Pass(ctx context.Context) error { return c.collector.pass(ctx) }

// Run runs passes until ctx ends.
func (c *CollectorForTest) Run(ctx context.Context) error { return c.collector.run(ctx) }

// Read is step 1 of an attempt on context cid of session sid.
func (c *CollectorForTest) Read(ctx context.Context, sid, cid string) (*CollectionAttemptForTest, error) {
	a, err := c.collector.read(ctx, head{sid: sid, cid: cid})
	if err != nil {
		return nil, err
	}
	return &CollectionAttemptForTest{attempt: a}, nil
}

// Prepare is step 2.
func (a *CollectionAttemptForTest) Prepare(ctx context.Context, force bool) error {
	return a.attempt.prepare(ctx, force)
}

// Commit is step 3.
func (a *CollectionAttemptForTest) Commit(ctx context.Context) error { return a.attempt.commit(ctx) }

// Delete is step 4.
func (a *CollectionAttemptForTest) Delete(ctx context.Context) error { return a.attempt.remove(ctx) }

// CollectionConflictForTest reports whether err is a collection record another write came before.
func CollectionConflictForTest(err error) bool { return isCollectionConflict(err) }

func CollectionFollowForTest(ctx context.Context, s *Service, sid, cid, change string, topics []string) (native.ContextCommitAnswer, error) {
	return s.changeTopics(ctx, sid, cid, listenerwire.CatchupChangeFollow, change, topics)
}

func CollectionLandingWaitForTest(err error) bool { return errors.Is(err, errLandingWait) }

// MarkerChargeForTest is the charge the collector admits the head key deletion marker of context
// cid of session sid at, as a settling write of ENVOY_NOTIFICATIONS.
func MarkerChargeForTest(s *Service, sid, cid string) (uint64, error) {
	return s.collector().markerCharge(sid, cid)
}
