package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	keptCloseComment = "Closed: another task carries this work."
	keptCloseFirst   = 501
	keptCloseCount   = 13
	keptCloseID      = int64(8034703645)
)

type keptCloses struct {
	mu    sync.Mutex
	asked map[int][]string
}

func (k *keptCloses) answer(w http.ResponseWriter, req *http.Request) bool {
	rest, ours := strings.CutPrefix(req.URL.Path, "/repos/"+liveRepo+"/")
	parts := strings.Split(rest, "/")
	if !ours || len(parts) < 2 {
		return false
	}
	number, err := strconv.Atoi(parts[1])
	if err != nil || number < keptCloseFirst || number >= keptCloseFirst+keptCloseCount {
		return false
	}
	k.mu.Lock()
	k.asked[number] = append(k.asked[number], req.Method+" "+strings.Join(append([]string{parts[0]}, parts[2:]...), "/"))
	k.mu.Unlock()
	answer := any(map[string]any{"number": number, "state": "open"})
	if len(parts) == 3 && parts[2] == "comments" {
		answer = []map[string]any{{"id": keptCloseID + int64(number), "body": keptCloseComment + ghbranch.CommentMarker(record.CloseCommentKey(liveRepo, number, keptCloseComment)[:16])}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
	return true
}

func (k *keptCloses) requests() map[int][]string {
	k.mu.Lock()
	defer k.mu.Unlock()
	asked := map[int][]string{}
	for number, requests := range k.asked {
		asked[number] = slices.Clone(requests)
	}
	return asked
}

func (k *keptCloses) seed(t *testing.T, rig *idleWakeRig, issues ...idleRigIssue) {
	t.Helper()
	ctx, attempted := context.Background(), time.Now().UTC().Add(-24*time.Hour).Truncate(time.Second)
	for i := range keptCloseCount {
		number, issue := keptCloseFirst+i, issues[i%len(issues)]
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := rig.records.AdmitCloseComment(ctx, tx, record.NewCloseComment(issue.key, liveRepo, number, keptCloseComment), attempted)
			return err
		}); err != nil {
			t.Fatalf("record the earlier send of the comment on #%d: %v", number, err)
		}
		enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key,
			record.TaskPullRequestsClose{Generation: 1, Numbers: []int{number}, Comment: keptCloseComment}, attempted))
	}
}

type keptCloseRow struct {
	ID       int64
	Issue    string
	Attempts int
	NextAt   time.Time
	Error    string
}

func keptCloseRows(t *testing.T, rig *idleWakeRig) []keptCloseRow {
	t.Helper()
	rows, err := rig.pool.Query(context.Background(), `select id, issue, attempts, next_at, last_error from outbox where kind = 'task_pull_requests_close' order by id`)
	if err != nil {
		t.Fatalf("read the kept closes: %v", err)
	}
	kept, err := pgx.CollectRows(rows, pgx.RowToStructByPos[keptCloseRow])
	if err != nil {
		t.Fatalf("read the kept closes: %v", err)
	}
	return kept
}

func (k *keptCloses) problems(t *testing.T, rig *idleWakeRig) []string {
	t.Helper()
	var problems []string
	rows, asked := keptCloseRows(t, rig), k.requests()
	if len(rows) != keptCloseCount {
		problems = append(problems, fmt.Sprintf("the outbox holds %d closes, want %d", len(rows), keptCloseCount))
	}
	for _, row := range rows {
		if row.Attempts != 1 || row.NextAt.Before(time.Now().AddDate(10, 0, 0)) || !strings.Contains(row.Error, "greater than maximum value for int4") {
			problems = append(problems, fmt.Sprintf("row %d of %s has %d attempts, is due at %s and keeps the error %q, want one attempt, no run for ten years and the int4 refusal",
				row.ID, row.Issue, row.Attempts, row.NextAt.UTC().Format(time.RFC3339), row.Error))
		}
	}
	for number := keptCloseFirst; number < keptCloseFirst+keptCloseCount; number++ {
		if want := []string{"GET pulls", "GET issues/comments"}; !slices.Equal(asked[number], want) {
			problems = append(problems, fmt.Sprintf("GitHub was asked %q about #%d, want %q once", asked[number], number, want))
		}
	}
	return problems
}

func (k *keptCloses) requireParked(t *testing.T, rig *idleWakeRig, when string) {
	t.Helper()
	var problems []string
	if !testwait.Holds(30*time.Second, idleRigPoll, func() bool {
		problems = k.problems(t, rig)
		return len(problems) == 0
	}) {
		t.Errorf("%s:\n%s", when, strings.Join(problems, "\n"))
		return
	}
	t.Logf("shown %s: %d closes stay queued after one attempt and two reads of GitHub each", when, keptCloseCount)
}
