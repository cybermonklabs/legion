package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const followedTopicWayBackExtract = "followed_topic_way_back_extract.txt"

// The way back rewrites a queued followed-topic start only for the project rolling back.
// The earlier release refuses that start before the rewrite. Afterward it decodes the start
// as an agent-message wake for the same claim, with the same task and detail. A finished start
// stays absent, an existing agent-message start stays intact, and a followed-topic start of
// another project keeps its kind and detail for that project's newer daemon. The second run
// updates no rows and leaves all four cases in the same state.
func TestTheFollowedTopicWayBackLeavesStartsTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	const finishLease = "finished-start-lease"
	insert := func(issue, wakeKind, detail, lease string) (record.OutboxRow, record.SuperviseRequest) {
		t.Helper()
		start := record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Generation: 1, Task: "Continue.", WakeKind: wakeKind, WakeDetail: detail}
		row, err := record.NewOutboxRow(issue, start, at)
		if err != nil {
			t.Fatalf("build start for %s: %v", issue, err)
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, $2, $3, 0, $4, '', $5) returning id`, string(row.Kind), row.Issue, row.Payload, row.NextAt, lease).Scan(&row.ID); err != nil {
			t.Fatalf("insert start for %s: %v", issue, err)
		}
		return row, start
	}
	followed, want := insert("LEGION-1", pods.WakeFollowedTopic, "notifications.team.example", "")
	finished, _ := insert("LEGION-2", pods.WakeFollowedTopic, "notifications.team.finished", finishLease)
	agent, _ := insert("LEGION-3", pods.WakeAgentMessage, "session-3", "")
	other, _ := insert("OTHER-1", pods.WakeFollowedTopic, "notifications.team.other", "")
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().FinishLeasedOutbox(ctx, tx, finished.ID, finishLease)
	}); err != nil {
		t.Fatalf("finish start for %s: %v", finished.Issue, err)
	}

	read := func(row record.OutboxRow) record.OutboxRow {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `select kind, issue, payload from outbox where id = $1`, row.ID).
			Scan(&row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("read start %d: %v", row.ID, err)
		}
		return row
	}
	// The earlier strict decoder differs for these starts only in which wake kinds it accepts.
	unknownWake := errors.New("the earlier release does not recognize followed_topic")
	decodeBefore := func(row record.OutboxRow) (record.SuperviseRequest, error) {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return record.SuperviseRequest{}, err
		}
		start, ok := payload.(record.SuperviseRequest)
		if !ok {
			return record.SuperviseRequest{}, fmt.Errorf("decoded %T, want a supervise request", payload)
		}
		if start.WakeKind == pods.WakeFollowedTopic {
			return record.SuperviseRequest{}, unknownWake
		}
		return start, nil
	}
	if _, err := decodeBefore(read(followed)); !errors.Is(err, unknownWake) {
		t.Fatalf("decode the followed-topic start before the way back: %v; want %v", err, unknownWake)
	}
	agentBefore := read(agent)
	otherBefore := read(other)

	sql, err := os.ReadFile(followedTopicWayBackExtract)
	if err != nil {
		t.Fatalf("read %s: %v", followedTopicWayBackExtract, err)
	}
	statement := strings.ReplaceAll(string(sql), rollingBackProject, "LEGION")
	want.WakeKind = pods.WakeAgentMessage
	for i, wantChanges := range []int64{1, 0} {
		run := i + 1
		tag, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Fatalf("run %d of the followed-topic way back: %v", run, err)
		}
		if tag.RowsAffected() != wantChanges {
			t.Errorf("run %d changed %d rows, want %d", run, tag.RowsAffected(), wantChanges)
		}
		got, err := decodeBefore(read(followed))
		if err != nil {
			t.Fatalf("decode the followed-topic start after run %d: %v", run, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("run %d: rewritten start = %+v, want %+v", run, got, want)
		}
		for _, before := range []record.OutboxRow{agentBefore, otherBefore} {
			if after := read(before); after.Kind != before.Kind || after.Issue != before.Issue ||
				!bytes.Equal(after.Payload, before.Payload) {
				t.Errorf("run %d: the start for %s changed: before %s, after %s", run, before.Issue, before.Payload, after.Payload)
			}
		}
		// The outbox deletes a finished row rather than retaining it with a completion flag.
		var id int64
		if err := st.Pool().QueryRow(ctx, `select id from outbox where issue = $1`, finished.Issue).Scan(&id); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("read the finished start after run %d: id %d, error %v; want no row", run, id, err)
		}
	}
}
