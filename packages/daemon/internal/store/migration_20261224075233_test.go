package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const noticePromptBudgetsRemovedVersion = 20261224075233

func TestTheNoticeMigrationStripsThePromptBudgetsFromQueuedFailureRecords(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, noticePromptBudgetsRemovedVersion-1)
	insert := `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, 'LEGION-208', $2::jsonb, 0, now(), '') returning id`
	queue := func(kind record.OutboxKind, payload string) int64 {
		t.Helper()
		var id int64
		if err := st.Pool().QueryRow(ctx, insert, string(kind), payload).Scan(&id); err != nil {
			t.Fatalf("queue the %s row %s: %v", kind, payload, err)
		}
		return id
	}
	decode := func(id int64, kind record.OutboxKind) (record.OutboxPayload, error) {
		t.Helper()
		var payload []byte
		if err := st.Pool().QueryRow(ctx, "select payload from outbox where id = $1", id).Scan(&payload); err != nil {
			t.Fatalf("read row %d: %v", id, err)
		}
		return record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: kind, Issue: "LEGION-208", Payload: payload})
	}
	died := queue(record.OutboxKindNotice, `{"kind":"worker-died","role":"implementer","phase":"implementing","failure":{"cause":"died",
		"detail":"deaths with work outstanding ran out","launchFailures":{"count":1,"limit":3},"deaths":{"count":3,"limit":3},
		"promptFailures":{"count":0,"limit":3},"promptRetires":{"count":0,"limit":2},"death":"the pod was evicted"}}`)
	held := queue(record.OutboxKindControllerNotice, `{"kind":"held","role":"planner","phase":"planning","reason":"escalated","failure":{"cause":"launch_refused",
		"launchFailures":{"count":3,"limit":3},"deaths":{"count":0,"limit":3},"promptFailures":{"count":0,"limit":3},"promptRetires":{"count":0,"limit":2}}}`)
	plain := queue(record.OutboxKindNotice, `{"kind":"worker-died","role":"tester","phase":"testing","failure":{"cause":"launch_refused",
		"launchFailures":{"count":3,"limit":3},"deaths":{"count":0,"limit":3},"startFailure":"pane launch failed"}}`)
	for _, row := range []struct {
		id   int64
		kind record.OutboxKind
	}{{died, record.OutboxKindNotice}, {held, record.OutboxKindControllerNotice}} {
		before, err := decode(row.id, row.kind)
		if err == nil || !strings.Contains(err.Error(), `unknown field "promptRetires"`) && !strings.Contains(err.Error(), `unknown field "promptFailures"`) {
			t.Fatalf("the %s row %d carrying the prompt budgets decoded as %#v, %v before the migration, want the refusal that names the field: it is the row the migration exists for",
				row.kind, row.id, before, err)
		}
		t.Logf("before the migration the %s row %d carrying the prompt budgets is refused: %v", row.kind, row.id, err)
	}
	wants := []struct {
		id      int64
		kind    record.OutboxKind
		payload record.OutboxPayload
	}{
		{died, record.OutboxKindNotice, record.Notice{Kind: "worker-died", Role: claim.RoleImplementer, Phase: phase.Implementing,
			Failure: &record.NoticeFailure{Cause: "died", Detail: "deaths with work outstanding ran out",
				LaunchFailures: record.FailureBudget{Count: 1, Limit: 3}, Deaths: record.FailureBudget{Count: 3, Limit: 3},
				Death: "the pod was evicted"}}},
		{held, record.OutboxKindControllerNotice, record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning,
			Reason: "escalated", Failure: &record.NoticeFailure{Cause: "launch_refused",
				LaunchFailures: record.FailureBudget{Count: 3, Limit: 3}, Deaths: record.FailureBudget{Limit: 3}}}},
		{plain, record.OutboxKindNotice, record.Notice{Kind: "worker-died", Role: claim.RoleTester, Phase: phase.Testing,
			Failure: &record.NoticeFailure{Cause: "launch_refused",
				LaunchFailures: record.FailureBudget{Count: 3, Limit: 3}, Deaths: record.FailureBudget{Limit: 3},
				StartFailure: "pane launch failed"}}},
	}
	assertDecoded := func(when string) {
		t.Helper()
		for _, want := range wants {
			got, err := decode(want.id, want.kind)
			if err != nil {
				t.Fatalf("decode the %s row %d %s: %v", want.kind, want.id, when, err)
			}
			if !reflect.DeepEqual(got, want.payload) {
				t.Fatalf("the %s row %d decodes %s as %#v, want %#v", want.kind, want.id, when, got, want.payload)
			}
		}
	}
	const rows = `select id::text || ':' || payload::text from outbox where issue = 'LEGION-208' order by id`
	plainBefore := rowsAsText(t, st, `select payload::text from outbox where id = $1`, plain)

	migrateThrough(t, st, noticePromptBudgetsRemovedVersion)
	assertDecoded("after the migration")
	if got := rowsAsText(t, st, `select payload::text from outbox where id = $1`, plain); !slices.Equal(got, plainBefore) {
		t.Fatalf("the row written without the prompt budgets reads %v after the migration, want it untouched at %v", got, plainBefore)
	}
	migrated := rowsAsText(t, st, rows)

	if _, err := st.Pool().Exec(ctx, wayBackOf(t, noticePromptBudgetsRemovedVersion, "the release that keeps the prompt budgets in a notice's failure record")); err != nil {
		t.Fatalf("run the way back of %d: %v", noticePromptBudgetsRemovedVersion, err)
	}
	migrateThrough(t, st, noticePromptBudgetsRemovedVersion)
	assertDecoded("after the way back and the migration again")
	if got := rowsAsText(t, st, rows); !slices.Equal(got, migrated) {
		t.Fatalf("the outbox reads %v after the migration ran again, want the rows its first run left, %v", got, migrated)
	}
}
