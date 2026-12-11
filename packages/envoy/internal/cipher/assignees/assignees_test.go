package assignees

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// testIssue is the issue every read here asks for.
const testIssue = "ACME-7"

// read is one request the stand-in Dispatch was sent: its method, path, bearer and User-Agent.
type read struct{ method, path, authorization, userAgent string }

// dispatchStandIn answers GET /api/v1/issues/{key} with issue, as JSON, under status, and records
// every request it is sent.
type dispatchStandIn struct {
	server *httptest.Server
	mu     sync.Mutex
	issue  map[string]any
	status int
	reads  []read
}

func newDispatch(t *testing.T) *dispatchStandIn {
	t.Helper()
	d := &dispatchStandIn{issue: map[string]any{"key": testIssue, "title": "The broker's model judge", "status": "doing"}, status: http.StatusOK}
	d.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.reads = append(d.reads, read{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), r.UserAgent()})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(d.status)
		_ = json.NewEncoder(w).Encode(d.issue)
	}))
	t.Cleanup(d.server.Close)
	return d
}

// got is every request the stand-in was sent, and forgets them.
func (d *dispatchStandIn) got() []read {
	d.mu.Lock()
	defer d.mu.Unlock()
	reads := d.reads
	d.reads = nil
	return reads
}

// set answers the next reads with issue's assignee and status.
func (d *dispatchStandIn) set(assignee any, status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.issue["assignee"], d.status = assignee, status
}

// newReader is the reader pointed at the stand-in, with a token file holding token.
func newReader(t *testing.T, d *dispatchStandIn, token string) Reader {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Reader{BaseURL: d.server.URL, Account: ciphertoken.NewAccountToken("BROKER_JUDGE_DISPATCH_TOKEN_FILE", path), HTTP: d.server.Client(), Commit: "0123abcd"}
}

// TestAssigneeReadsTheIssueAlone: the broker asks Dispatch whose issue a Legion pod's claim names
// in one GET of the issue, with the projected token, naming itself and its build, and reads
// nothing else. The answer is the issue's assignee, and an issue nobody is assigned to answers "".
// A 404 is ErrNoIssue and any other refusal a failure of the read.
func TestAssigneeReadsTheIssueAlone(t *testing.T) {
	t.Parallel()
	stand := newDispatch(t)
	reader := newReader(t, stand, "projected-token")
	stand.set("ada@example.com", http.StatusOK)
	if got, err := reader.Assignee(t.Context(), testIssue); err != nil || got != "ada@example.com" {
		t.Fatalf("Assignee = %q, %v; want ada@example.com", got, err)
	}
	if reads, want := stand.got(), []read{{http.MethodGet, "/api/v1/issues/" + testIssue, "Bearer projected-token", "envoy-broker-assignees/0123abcd"}}; !slices.Equal(reads, want) {
		t.Fatalf("Dispatch got %+v; want exactly %+v", reads, want)
	}

	stand.set(nil, http.StatusOK)
	if got, err := reader.Assignee(t.Context(), testIssue); err != nil || got != "" {
		t.Fatalf("Assignee of an unassigned issue = %q, %v; want \"\"", got, err)
	}
	stand.set(nil, http.StatusNotFound)
	if _, err := reader.Assignee(t.Context(), testIssue); !errors.Is(err, ErrNoIssue) {
		t.Fatalf("Assignee of an issue Dispatch does not hold = %v; want ErrNoIssue", err)
	}
	stand.set(nil, http.StatusInternalServerError)
	if _, err := reader.Assignee(t.Context(), testIssue); err == nil || errors.Is(err, ErrNoIssue) {
		t.Fatalf("Assignee with Dispatch answering 500 = %v; want a failure of the read", err)
	}
}

// TestAnAssigneeOfAnotherShapeFailsTheRead: an assignee Dispatch answers in another shape than a
// string or null fails the read, rather than naming nobody. The judge's own read of the issue
// (judge.Dispatch.Issue) reads no assignee, so the same answer leaves it as it is
// (judge's TestTheJudgesIssueReadDoesNotReadTheAssignee).
func TestAnAssigneeOfAnotherShapeFailsTheRead(t *testing.T) {
	t.Parallel()
	stand := newDispatch(t)
	stand.set(map[string]any{"login": "ada@example.com"}, http.StatusOK)
	if got, err := newReader(t, stand, "projected-token").Assignee(t.Context(), testIssue); err == nil {
		t.Fatalf("Assignee with an assignee that is no string = %q, nil; want a failure of the read", got)
	}
}

// TestAssigneeRefusesAnUnreadableToken: a token file that is absent makes no call at all, so
// Dispatch is never sent an empty bearer.
func TestAssigneeRefusesAnUnreadableToken(t *testing.T) {
	t.Parallel()
	stand := newDispatch(t)
	reader := Reader{BaseURL: stand.server.URL, Account: ciphertoken.NewAccountToken("BROKER_JUDGE_DISPATCH_TOKEN_FILE", filepath.Join(t.TempDir(), "absent")), HTTP: stand.server.Client()}
	if _, err := reader.Assignee(t.Context(), testIssue); err == nil {
		t.Fatal("Assignee read an issue with no token file; want a refusal")
	}
	if reads := stand.got(); len(reads) != 0 {
		t.Fatalf("Dispatch got %+v with no token to present; want nothing", reads)
	}
}
