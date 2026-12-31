package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type diagFront struct {
	next  http.Handler
	start time.Time
	mu    sync.Mutex
	seen  []string
}

type diagStatus struct {
	http.ResponseWriter
	code int
}

func (s *diagStatus) WriteHeader(code int) {
	s.code = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *diagStatus) Flush() {
	if flusher, ok := s.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (s *diagStatus) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func diagWrap(t *testing.T, next http.Handler) (*diagFront, string) {
	front := &diagFront{next: next, start: time.Now()}
	server := httptest.NewServer(front)
	t.Cleanup(server.Close)
	return front, server.URL
}

func (f *diagFront) note(line string) {
	f.mu.Lock()
	f.seen = append(f.seen, fmt.Sprintf("+%s %s", time.Since(f.start).Round(time.Millisecond), line))
	f.mu.Unlock()
}

func (f *diagFront) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	f.note(fmt.Sprintf("begin %s %s?%s", req.Method, req.URL.Path, req.URL.RawQuery))
	status := &diagStatus{ResponseWriter: w, code: http.StatusOK}
	f.next.ServeHTTP(status, req)
	f.note(fmt.Sprintf("end %s %s -> %d", req.Method, req.URL.Path, status.code))
}

func (f *diagFront) lines() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seen) == 0 {
		return "UNKNOWN: the front saw no Dispatch request\n"
	}
	return strings.Join(f.seen, "\n") + "\n"
}

func diagStream(t *testing.T, r *flowLive) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		return "UNKNOWN: read the stream: " + err.Error() + "\n"
	}
	var out strings.Builder
	state := stream.CachedInfo().State
	fmt.Fprintf(&out, "stream: msgs %d, first %d, last %d\n", state.Msgs, state.FirstSeq, state.LastSeq)
	lister := stream.ListConsumers(ctx)
	listed := 0
	for info := range lister.Info() {
		listed++
		fmt.Fprintf(&out, "consumer %s: policy %v, created %s, delivered stream %d, ack floor %d, ack pending %d, redelivered %d, pending %d, waiting %d\n",
			info.Name, info.Config.DeliverPolicy, info.Created.Format(time.RFC3339Nano), info.Delivered.Stream, info.AckFloor.Stream,
			info.NumAckPending, info.NumRedelivered, info.NumPending, info.NumWaiting)
	}
	if err := lister.Err(); err != nil {
		fmt.Fprintf(&out, "UNKNOWN: list the consumers: %v\n", err)
	}
	if listed == 0 {
		out.WriteString("UNKNOWN: the list named no consumer\n")
	}
	return out.String()
}

func diagStore(r *flowLive, key string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type read struct {
		issue *record.Issue
		rank  record.RankState
	}
	got, err := store.ReadOnly(ctx, r.st.Pool(), "diag read the issue and the rank state", func(ctx context.Context, tx pgx.Tx) (read, error) {
		var got read
		var err error
		if got.issue, err = r.records.Issue(ctx, tx, key); err != nil {
			return got, err
		}
		got.rank, err = record.NewStore().RankState(ctx, tx, r.cfg.Project)
		return got, err
	})
	if err != nil {
		return "UNKNOWN: read the store: " + err.Error() + "\n"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s in the store: %+v\n", key, got.issue)
	fmt.Fprintf(&out, "rank unread: %+v\n", got.rank.Unread)
	fmt.Fprintf(&out, "rank decision: %+v\n", got.rank.Decision)
	return out.String()
}

var diagHook func(*flowLive)

func TestFlowFirstAdmissionDiag3(t *testing.T) {
	key, bound := "FP-1", 60*time.Second
	if os.Getenv("DIAG_CONTROL") != "" {
		key, bound = "FP-2", 5*time.Second
	}
	began := time.Now()
	url := workflowNATS(t)
	var front *diagFront
	diagHook = func(r *flowLive) {
		front, r.cfg.DispatchURL = diagWrap(t, r.board)
	}
	r := newFlowLive(t, url, "FP", "", &waveClock{now: time.Now().UTC().Add(-3 * time.Minute)})
	diagHook = nil
	booted := time.Since(began)
	front.note("the test moves FP-1 to todo")
	r.move(1, "todo")
	moved := time.Since(began)
	deadline := time.Now().Add(bound)
	for !holdsSlot(r.d.state(), key) {
		if time.Now().After(deadline) {
			body, _ := json.Marshal(r.d.state())
			t.Fatalf("DIAG FAIL: %s held no slot %s after FP-1's move; booted +%s, moved +%s\nstate %s\n%s%sDispatch requests and test moves:\n%sthe daemon's log:\n%s",
				key, bound, booted.Round(time.Millisecond), moved.Round(time.Millisecond), body, diagStore(r, key), diagStream(t, r),
				front.lines(), r.d.logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	held := time.Since(began)
	t.Logf("DIAG ok: %s held a slot at +%s, %s after its move at +%s; booted +%s",
		key, held.Round(time.Millisecond), (held - moved).Round(time.Millisecond), moved.Round(time.Millisecond), booted.Round(time.Millisecond))
	if os.Getenv("DIAG_SHOWLOG") != "" {
		t.Logf("DIAG passing timeline:\n%s%sDispatch requests and test moves:\n%sthe daemon's log:\n%s", diagStore(r, key), diagStream(t, r), front.lines(), r.d.logs.String())
	}
}
