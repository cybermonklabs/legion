package podclient

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// unansweredChildEnv has TestASendTheBrokerNeverAnswersChild run (testwait.RunChild), sending
	// to the stand-in broker at the URL the variable holds.
	unansweredChildEnv = "PODCLIENT_UNANSWERED_CHILD"

	// unansweredChildGuard is the child's -timeout (testwait.RunChild), a hang guard only: what a
	// child whose send never ends runs into, never what decides the row. The child's send ends with
	// its testwait.Context, the margin (30 s) short of this deadline, 15 s in on the wall clock; the
	// child's whole run measured 15.00 s in an issue pod, so its setup before the send, a URL read
	// from the environment, takes none of that to speak of. A send that outlived its context by the
	// margin would meet the alarm, which fails the row.
	unansweredChildGuard = 45 * time.Second

	// unansweredPath is the request the child sends, which its failure names.
	unansweredPath = "/v1/requests/req-unanswered"
)

// A request the broker never answers fails the test that sent it by name, naming its path, before
// the test binary's deadline: the send carries the Pods' Context, here testwait.Context, which
// ends where the test's waits give up. The child (TestASendTheBrokerNeverAnswersChild) sends to a
// stand-in broker in this process that holds every request until its client goes, under a
// -timeout of unansweredChildGuard. A send that carried no context would hold the child to that
// -timeout, where go test's alarm prints `panic: test timed out` and no `--- FAIL:` line, so
// nothing names the test or the request that held it.
func TestASendTheBrokerNeverAnswersFailsByNameBeforeTheDeadline(t *testing.T) {
	t.Parallel()
	broker := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// The child's connection closes when its send gives up or the child ends, which ends this
		// request's context.
		<-r.Context().Done()
	}))
	t.Cleanup(broker.Close)
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], unansweredChildGuard, "^TestASendTheBrokerNeverAnswersChild$", unansweredChildEnv+"="+broker.URL)
	output := stdout + stderr
	if err == nil {
		t.Fatalf("the child was meant to fail; it passed:\n%s", output)
	}
	if strings.Contains(output, "panic: test timed out") {
		t.Fatalf("the child's GET %s to a broker that never answers ran to its -timeout (%s), whose alarm names no failed test:\n%s", unansweredPath, unansweredChildGuard, output)
	}
	failure := "GET " + unansweredPath + `: Get "` + broker.URL + unansweredPath + `": context deadline exceeded`
	if !strings.Contains(stdout, "--- FAIL: TestASendTheBrokerNeverAnswersChild (") || !strings.Contains(stdout, failure) {
		t.Fatalf("the child did not fail by name with %q:\n%s", failure, output)
	}
}

// TestASendTheBrokerNeverAnswersChild is the child of
// TestASendTheBrokerNeverAnswersFailsByNameBeforeTheDeadline: a Pods on testwait.Context reads a
// request's state from the stand-in broker its parent started, which never answers. It runs only
// when the parent re-executes this binary.
func TestASendTheBrokerNeverAnswersChild(t *testing.T) {
	t.Parallel()
	base := os.Getenv(unansweredChildEnv)
	if base == "" {
		t.Skip(unansweredChildEnv + " is not set: this test is the child of TestASendTheBrokerNeverAnswersFailsByNameBeforeTheDeadline")
	}
	status, _ := Pods{T: t, Base: base, Context: testwait.Context(t)}.send(http.MethodGet, unansweredPath, nil, nil)
	t.Fatalf("GET %s to a broker that never answers returned %d", unansweredPath, status)
}
