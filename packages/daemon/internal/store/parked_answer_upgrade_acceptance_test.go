package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAcceptanceUpgradeRemovesLegacyAnswerFromCarriedAndShimNews(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, 20261225012813)
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const ask = "dispatch://LEGION-301/ask/ask-1"
	const original = "While nobody in LEGION-301's tree could hear it, a person decided on the tree: " + ask + " (ask-answered by user:alice). Read each before you continue."
	const normal = "Start with the current spec."
	const legacy = `{"decisions":[{"ref":"` + ask + `","decision":"ask-answered","actor":"user:alice"}]}`
	item := record.DeliveryNewsItem{Issue: "LEGION-301", Step: record.DesignStepSpec, Artifact: "spec-301", To: 3, Generation: 2, TreeGeneration: 2}
	encodeNews := func(task string) []byte {
		t.Helper()
		data, err := json.Marshal(record.DeliveryNews{Task: task, Items: []record.DeliveryNewsItem{item}})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	ordinary, copied := encodeNews(normal), encodeNews(original+"\n\n"+normal)
	fixtures := []struct {
		key, task, kept  string
		design, carried  []byte
		wantReceiptTask  string
		confirmed        bool
		unrelatedReceipt bool
	}{
		{key: "LEGION-301", task: original + "\n\n" + normal, kept: legacy, design: copied, carried: copied,
			wantReceiptTask: original + "\n\n" + normal, confirmed: true},
		{key: "LEGION-302", task: normal, kept: "{}", design: ordinary, carried: copied,
			wantReceiptTask: original + "\n\n" + normal, confirmed: false},
		{key: "LEGION-303", task: normal, kept: "{}", design: ordinary, carried: ordinary,
			wantReceiptTask: normal, confirmed: true, unrelatedReceipt: true},
	}
	for i, fixture := range fixtures {
		token := "legion-legion-" + strings.ToLower(fixture.key) + "-architect"
		delivery := fmt.Sprintf("outbox:%d", i+7)
		shim, err := shimRecordColumn(supervise.Delivery{ID: delivery,
			ShimRecord: supervise.ShimRecord{Generation: 2, News: fixture.carried, Known: true}})
		if err != nil {
			t.Fatal(err)
		}
		exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			($1, $1, 'LEGION', 'A root back from the backlog', 'admitted', 2, 'in_progress', 'A', 1)`, fixture.key)
		exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $2, 'architect', 2, 'ses-architect', '', 'idle', 0, 0, 0, 0)`, token, fixture.key)
		exec(`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, confirmed_at, generation, kept_decisions,
			design_news, carried_news, shim_record) values
			($1, $2, $3, now(), case when $8::boolean then now() end, 2, $4::jsonb, $5::jsonb, $6::jsonb, $7::jsonb)`,
			token, delivery, fixture.task, fixture.kept, fixture.design, fixture.carried, shim, fixture.confirmed)
	}

	newsTask := func(data []byte) string {
		t.Helper()
		var received record.DeliveryNews
		if err := json.Unmarshal(data, &received); err != nil {
			t.Fatal(err)
		}
		if len(received.Items) != 1 || received.Items[0] != item {
			t.Fatalf("the ordinary spec news changed: %+v", received.Items)
		}
		return received.Task
	}
	check := func(after bool) {
		t.Helper()
		for i, fixture := range fixtures {
			token := "legion-legion-" + strings.ToLower(fixture.key) + "-architect"
			delivery := fmt.Sprintf("outbox:%d", i+7)
			var task string
			var confirmed bool
			var storedDesign, storedCarried, storedShim []byte
			if err := st.Pool().QueryRow(ctx, `select task, design_news, carried_news, shim_record, confirmed_at is not null
				from pending_task_deliveries where claim_token = $1 and delivery_id = $2`, token, delivery).Scan(
				&task, &storedDesign, &storedCarried, &storedShim, &confirmed); err != nil {
				t.Fatal(err)
			}
			stored, err := shimRecordOf(storedShim, delivery)
			if err != nil || !stored.Known || stored.Generation != 2 || confirmed != fixture.confirmed {
				t.Fatalf("%s confirmed = %t, want %t; shim receipt = %+v (%v)", fixture.key, confirmed, fixture.confirmed, stored, err)
			}
			wantTask, wantReceipt := fixture.task, fixture.wantReceiptTask
			if after {
				wantTask, wantReceipt = normal, normal
			}
			if design := newsTask(storedDesign); task != wantTask || design != wantTask {
				t.Errorf("%s task and design news after=%t: %q and %q, want %q", fixture.key, after, task, design, wantTask)
			}
			for _, field := range []struct{ name, task string }{
				{"carried_news.task", newsTask(storedCarried)},
				{"shim_record.news task", newsTask(stored.News)},
			} {
				if field.task != wantReceipt {
					t.Errorf("%s %s after=%t: %q, want %q", fixture.key, field.name, after, field.task, wantReceipt)
				}
			}
			if fixture.unrelatedReceipt && !bytes.Equal(stored.News, ordinary) {
				t.Errorf("%s unrelated shim bytes changed after=%t", fixture.key, after)
			}
		}
	}
	check(false)
	migrateThrough(t, st, parkedAnswerCopiesRetiredVersion)
	check(true)
}
