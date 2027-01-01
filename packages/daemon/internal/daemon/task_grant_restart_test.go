package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAGrantWhoseAnswerWasLostHoldsTheLastSlotAcrossARestart gives the only slot to a todo issue that
// reserves it and asks Dispatch for its grant; the answer never comes back. A second issue, ranked above the
// first, then comes to todo. The restarted daemon reads the reservation it saved and sends the same request
// again: the second issue gets no grant from the slot, whether Dispatch replays the grant it committed or
// refuses the request because the first issue became blocked. Only the refusal frees the slot for the
// second issue.
func TestAGrantWhoseAnswerWasLostHoldsTheLastSlotAcrossARestart(t *testing.T) {
	t.Parallel()
	t.Run("Dispatch replays the grant it committed", func(t *testing.T) {
		t.Parallel()
		testLostGrantAcrossRestart(t, false)
	})
	t.Run("Dispatch refuses the request after a blocker", func(t *testing.T) {
		t.Parallel()
		testLostGrantAcrossRestart(t, true)
	})
}

type sentGrant struct {
	issue, key string
	expected   int64
}

func testLostGrantAcrossRestart(t *testing.T, refused bool) {
	r := newBusRig(t)
	r.cfg.AdmissionCap = 1
	first, next := r.key(1), r.key(2)
	var mu sync.Mutex
	var grants []sentGrant
	sent := func(issue string) []sentGrant {
		mu.Lock()
		defer mu.Unlock()
		return slices.DeleteFunc(slices.Clone(grants), func(g sentGrant) bool { return g.issue != issue })
	}
	var restarted, committed atomic.Bool
	lost := make(chan struct{}, 1)
	var asked []string
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		mu.Lock()
		asked = append(asked, time.Now().UTC().Format("15:04:05.000")+" "+req.Method+" "+req.URL.RequestURI())
		mu.Unlock()
		for _, key := range []string{first, next} {
			if cutoverSnapshot(req, key) {
				writeGrantRaceSnapshot(t, r, w, key)
				return true
			}
		}
		if req.Method != http.MethodPatch || req.URL.Path != "/api/v2/issues/"+first && req.URL.Path != "/api/v2/issues/"+next {
			return false
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Errorf("read the status write: %v", err)
			return true
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var write struct {
			ExpectedSequence int64 `json:"expected_sequence"`
			CheckAdmission   bool  `json:"check_admission"`
		}
		if err := json.Unmarshal(body, &write); err != nil || !write.CheckAdmission {
			return false
		}
		issue := next
		if req.URL.Path == "/api/v2/issues/"+first {
			issue = first
		}
		key := req.Header.Get(dispatch.IdempotencyKeyHeader)
		mu.Lock()
		grants = append(grants, sentGrant{issue: issue, key: key, expected: write.ExpectedSequence})
		mu.Unlock()
		if issue == next {
			return false
		}
		if !restarted.Load() {
			if !refused && committed.CompareAndSwap(false, true) {
				commit := httptest.NewRecorder()
				r.board.ServeHTTP(commit, req)
				if commit.Code != http.StatusOK {
					t.Errorf("the board refused the first grant: %d %s", commit.Code, commit.Body)
				}
			}
			select {
			case lost <- struct{}{}:
			default:
			}
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("drop the answer to the grant of %s: %v", first, err)
				return true
			}
			_ = conn.Close()
			return true
		}
		w.Header().Set(dispatch.IdempotencyKeyHeader, key)
		if refused {
			answerRefusal(w, http.StatusConflict, "ISSUE_CHANGED", "the issue changed after its admission read")
			return true
		}
		// Dispatch answers a repeated key with the receipt of the write it committed, and commits nothing new.
		r.board.mu.Lock()
		answer := r.board.issueBody(first)
		r.board.mu.Unlock()
		answer["admission_checked"] = true
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("replay the grant of %s: %v", first, err)
		}
		return true
	})
	r.boot()

	skipped := os.Getenv("GRANTPROBE_SKIP_PUBLISH") == "1"
	todo := func(key, rank string) uint64 {
		r.board.show(key, "todo")
		r.board.sequence(key, rank, 2)
		changed := r.issueUpdated(key, "todo", 2)
		changed.Payload["rank"] = rank
		r.store(changed)
		if skipped && key == first {
			return 0
		}
		return r.publish(changed)
	}
	moved := time.Now()
	published := todo(first, "A1")
	select {
	case <-lost:
		t.Logf("GRANTPROBE refused=%t first grant request %s after the publish of stream message %d", refused, time.Since(moved), published)
	case <-time.After(taskCutoverObservation):
		t.Logf("GRANTPROBE refused=%t no grant request %s after the publish of stream message %d at %s", refused, time.Since(moved), published, moved.UTC().Format("15:04:05.000"))
		requests := func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(asked)
		}
		probeLostGrant(t, r, first, requests())
		long := 90 * time.Second
		if skipped {
			long = 5 * time.Second
		}
		select {
		case <-lost:
			t.Logf("GRANTPROBE refused=%t the grant request came late, %s after the publish", refused, time.Since(moved))
		case <-time.After(long):
			t.Logf("GRANTPROBE refused=%t the grant request never came, %s after the publish", refused, time.Since(moved))
		}
		probeLostGrant(t, r, first, requests())
		t.Fatal("the first issue's grant request did not come in time")
	}
	todo(next, "A0")
	testwait.Eventually(t, "the daemon to record "+next, func() bool {
		var known bool
		return r.st.Pool().QueryRow(t.Context(), `select exists(select from issues where key = $1)`, next).Scan(&known) == nil && known
	})
	if refused {
		r.board.block(first, []string{"OTHER-9"})
		r.board.sequence(first, "A1", 3)
	}

	held := func() (reserved, slotted []string) {
		t.Helper()
		if err := r.st.Pool().QueryRow(t.Context(), `select
			coalesce((select array_agg(issue order by issue) from admission_slot_reservations), '{}'),
			coalesce((select array_agg(issue order by issue) from slots), '{}')`).Scan(&reserved, &slotted); err != nil {
			t.Fatalf("read the reservations and slots: %v", err)
		}
		return reserved, slotted
	}
	var before []string
	r.restart(func() {
		restarted.Store(true)
		reserved, slotted := held()
		if !slices.Equal(reserved, []string{first}) || len(slotted) != 0 {
			t.Fatalf("while the grant's answer is lost the store reserves %v and slots %v, want only %s reserved", reserved, slotted, first)
		}
		before = reserved
	})
	spawned := func(key string) int {
		return len(slices.DeleteFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool {
			return call.Spec.Issue != key || call.Spec.Role != claim.RoleArchitect
		}))
	}
	winner, loser := first, next
	if refused {
		winner, loser = next, first
	}
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return spawned(winner) == 1 }) {
		reserved, slotted := held()
		t.Fatalf("no architect of %s after the restart: reserved %v, slots %v, grants of %s %+v, grants of %s %+v",
			winner, reserved, slotted, first, sent(first), next, sent(next))
	}
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool { return spawned(loser) != 0 || spawned(winner) > 1 }) {
		t.Fatalf("after the restart %s has %d architects and %s has %d, want one for %s alone", first, spawned(first), next, spawned(next), winner)
	}
	if reserved, slotted := held(); len(reserved) != 0 || !slices.Equal(slotted, []string{winner}) {
		t.Fatalf("after the restart the store reserves %v and slots %v, want %s alone in the only slot (before: %v)", reserved, slotted, winner, before)
	}

	firstGrants := sent(first)
	if len(firstGrants) < 2 {
		t.Fatalf("grants of %s = %+v, want the lost request and the one sent after the restart", first, firstGrants)
	}
	for _, g := range firstGrants {
		if g.key == "" || g.key != firstGrants[0].key || g.expected != 2 {
			t.Fatalf("grants of %s = %+v, want one request: the saved reservation's key at revision 2 every time", first, firstGrants)
		}
	}
	nextGrants := sent(next)
	keys := map[string]struct{}{}
	for _, g := range nextGrants {
		keys[g.key] = struct{}{}
	}
	if _, unkeyed := keys[""]; unkeyed || refused != (len(keys) == 1) {
		t.Fatalf("grants of %s = %+v, want requests under one reservation only after Dispatch refused %s's request = %t", next, nextGrants, first, refused)
	}
}

func writeGrantRaceSnapshot(t *testing.T, r *busRig, w http.ResponseWriter, key string) {
	t.Helper()
	r.board.mu.Lock()
	issue, revision := r.board.issues[key], r.board.lastSeq(key)
	r.board.mu.Unlock()
	open := issue.status == "todo" || issue.status == "in_progress"
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
		Issue: key, Project: r.cfg.Project, Revision: revision, Repository: new(liveRepo), Open: true, Status: issue.status,
		Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: open && len(issue.blockedBy) == 0, BlockedBy: issue.blockedBy},
	}); err != nil {
		t.Errorf("write workflow snapshot for %s: %v", key, err)
	}
}

func probeLostGrant(t *testing.T, r *busRig, issue string, requests []string) {
	t.Helper()
	t.Logf("PROBE bus: %s", probeBus(t, r))
	for _, one := range requests {
		t.Logf("PROBE board request: %s", one)
	}
	for name, query := range map[string]string{
		"the issue's row":  `select coalesce(jsonb_agg(to_jsonb(i)), '[]')::text from issues i where i.key = $1`,
		"processed events": `select coalesce(jsonb_agg(to_jsonb(p)), '[]')::text from processed_events p where $1 <> ''`,
		"intake failures": `select coalesce(jsonb_agg(to_jsonb(f) - 'payload' - 'headers' || jsonb_build_object('subject', convert_from(f.subject, 'UTF8'))), '[]')::text
			from intake_failures f where $1 <> ''`,
		"reservations": `select coalesce(jsonb_agg(to_jsonb(a)), '[]')::text from admission_slot_reservations a where $1 <> ''`,
		"database work": `select coalesce(jsonb_agg(jsonb_build_object('pid', pid, 'state', state, 'wait', wait_event_type || ':' || wait_event,
			'blocked_by', pg_blocking_pids(pid), 'since', now() - state_change, 'query', left(query, 300))), '[]')::text
			from pg_stat_activity where datname = current_database() and $1 <> ''`,
	} {
		var got string
		err := r.st.Pool().QueryRow(t.Context(), query, issue).Scan(&got)
		t.Logf("PROBE %s: %s (%v)", name, got, err)
	}
	stacks := make([]byte, 16<<20)
	stacks = stacks[:goruntime.Stack(stacks, true)]
	for _, one := range strings.Split(string(stacks), "\n\n") {
		if strings.Contains(one, "legion/daemon/internal/") && !strings.Contains(one, "probeLostGrant") {
			t.Logf("PROBE goroutine: %s", one)
		}
	}
}

func probeBus(t *testing.T, r *busRig) string {
	t.Helper()
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		return fmt.Sprintf("open the stream: %v", err)
	}
	consumer, err := stream.Consumer(t.Context(), "legion-go-"+r.cfg.Project+"-dispatch")
	if err != nil {
		return fmt.Sprintf("read the consumer: %v", err)
	}
	info := consumer.CachedInfo()
	return fmt.Sprintf("consumer %s: delivered %d (stream %d), acknowledgement floor %d (stream %d), ack pending %d, pending %d, redelivered %d, waiting %d; the stream's last message %d",
		info.Name, info.Delivered.Consumer, info.Delivered.Stream, info.AckFloor.Consumer, info.AckFloor.Stream,
		info.NumAckPending, info.NumPending, info.NumRedelivered, info.NumWaiting, stream.CachedInfo().State.LastSeq)
}
