package api

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/clock"
)

// A request that ends while its read of a fill's record runs must not leave the next request a
// not-done answer that no read gave: a search answered not done on a filled deployment reads
// every slice exactly.
func TestAFillReadWhoseRequestEndsStillAnswersTheNextRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var record fillRecordRead
		release := make(chan struct{})
		read := func(ctx context.Context) (bool, error) {
			<-release
			if err := ctx.Err(); err != nil {
				return false, err
			}
			return true, nil
		}
		first, end := context.WithCancel(t.Context())
		answered := make(chan bool, 1)
		go func() { answered <- record.done(first, clock.Real(), read, "read the fill's record") }()
		synctest.Wait()
		end()
		close(release)
		<-answered
		synctest.Wait()
		if !record.done(t.Context(), clock.Real(), read, "read the fill's record") {
			t.Fatal("the request after one that ended during its read of the record answered not done, though the record says done")
		}
	})
}

// Requests that arrive while another request reads a fill's record take that read's answer, not a
// not-done answer of their own.
func TestRequestsThatArriveDuringAFillReadTakeItsAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var record fillRecordRead
		release := make(chan struct{})
		read := func(context.Context) (bool, error) {
			<-release
			return true, nil
		}
		answers := make(chan bool, 2)
		for range 2 {
			go func() { answers <- record.done(t.Context(), clock.Real(), read, "read the fill's record") }()
		}
		synctest.Wait()
		close(release)
		for range 2 {
			if !<-answers {
				t.Fatal("a request that arrived while another read the record answered not done, though that read answered done")
			}
		}
	})
}
