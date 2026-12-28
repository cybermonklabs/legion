package cistore

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

func TestWithVerifyOnAQueuedSuiteHoldsAHeadOnlyIfItIsActionsOrOfNoApp(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	for _, tc := range []struct {
		name, app string
		want      int
	}{
		{"another App's queued suite", "5789269", 1},
		{"GitHub Actions' queued suite", actionsApp, 0},
		{"a queued suite the record names no App for", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn)
			putRecord(t, s, h, func(st *State) {
				heldBeforeTheChange(fake.Now())(st)
				st.Suites["6200"] = Suite{ID: "6200", AppID: tc.app, Status: "queued", ObservedAt: "2026-11-22T01:00:00Z"}
			})
			z, pub := testSummarizer(s, 0), &recPub{}
			now := fake.Now().UnixMilli()
			z.pass(t.Context(), pub, logging.New("test"), now)

			if tc.want == 0 {
				z.pass(t.Context(), pub, logging.New("test"), now)
				requests, err := writer.VerifyRequests(context.Background())
				if wait, held := waiting(z); held || err != nil || len(requests) != 0 || pub.count() != 0 {
					t.Fatalf("a head held by %s: wait %+v (held %v), verify requests %+v (%v), %d settlements; want none of them", tc.name, wait, held, requests, err, pub.count())
				}
				return
			}
			requested := asked(t, z)
			if pub.count() != 0 {
				t.Fatalf("a head beside %s published %d settlements before any answer", tc.name, pub.count())
			}
			answer(t, writer, requested, s)
			z.pass(t.Context(), pub, logging.New("test"), now)
			if pub.count() != 1 {
				t.Fatalf("a head beside %s published %d settlements on the answer to request %d, want 1", tc.name, pub.count(), requested)
			}
		})
	}
}
