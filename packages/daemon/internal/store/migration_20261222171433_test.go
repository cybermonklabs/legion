package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// deliveryPluginContractFloorRelease names the release whose way back the header of
// 20261222171433_delivery_plugin_contract_floor carries, as a failure to read that block names it.
const deliveryPluginContractFloorRelease = "the release that holds work to its minimum plugin contract"

// The field that release added to the outbox payloads the release before decodes strictly
// (record.DecodeOutboxPayload's DisallowUnknownFields): the minimum plugin contract of a start
// (record.SuperviseRequest.MinPluginContract).
var minPluginContractFields = []string{"MinPluginContract"}

// The way back of 20261222171433 is its block alone: the last paragraph of the header, after the
// blank "--" line that ends the prose above it (migrations.WayBack). Without that line the paragraph
// starts with the prose, and PostgreSQL refuses the whole block before it runs one statement of it.
func TestThePluginContractFloorWayBackIsItsBlockAlone(t *testing.T) {
	t.Parallel()
	block := wayBackOf(t, deliveryPluginContractFloorVersion, deliveryPluginContractFloorRelease)
	if first, _, _ := strings.Cut(block, "\n"); first != "begin;" {
		t.Fatalf("the way back of %s begins %q, want %q: a line of prose before the block is SQL that PostgreSQL refuses\n%s",
			deliveryPluginContractFloorRelease, first, "begin;", block)
	}
}

// The way back of 20261222171433 leaves every queued row in a shape the release before decodes.
// That release refuses a row that carries a key it does not know, at every attempt, for good. The
// way back takes minPluginContract off each queued supervise start. Every other key of each row
// stays, and so does every row that carries no such key: a start with no minimum and a
// provider-errors controller notice keep their bytes. The way back drops
// pending_task_deliveries.plugin_contract_floor and deletes the version row, and a second run
// changes nothing. The roll forward then applies this migration again, and no other.
//
// The control is the release before's strict decode of the start as this release queues it
// (decodeWithout): it refuses it by its new key, so this test sees the row the way back exists
// for. What this cannot show is the earlier daemon running: its binary is not here, so its decode
// is this release's type without the field.
func TestThePluginContractFloorWayBackLeavesRowsTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	const (
		issue      = "LEGION-208"
		overloaded = "three turns in a row ended in the provider's 529 overloaded"
	)
	encoded := func(what string, notice record.ControllerNotice) string {
		t.Helper()
		row, err := record.NewOutboxRow(issue, notice, time.Now())
		if err != nil {
			t.Fatalf("encode the %s as this release queues it: %v", what, err)
		}
		return string(row.Payload)
	}
	before := encoded("provider-errors notice", record.ControllerNotice{Kind: record.ProviderErrorsNotice,
		Role: claim.RoleImplementer, Reason: overloaded})
	const (
		floored   = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"phase":"implementing","task":"Report the look's id.","minPluginContract":300}`
		unfloored = `{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing","task":"Test the change."}`
	)

	if err := decodeWithout([]byte(floored), record.SuperviseRequest{}, minPluginContractFields); err == nil ||
		!strings.Contains(err.Error(), `unknown field "minPluginContract"`) {
		t.Fatalf("the release before decoding the start %s = %v, want the strict decode's refusal of minPluginContract", floored, err)
	}

	rows := []struct {
		name    string
		kind    record.OutboxKind
		payload string
		id      int64
	}{
		{name: "before", kind: record.OutboxKindControllerNotice, payload: before},
		{name: "floored", kind: record.OutboxKindSupervise, payload: floored},
		{name: "unfloored", kind: record.OutboxKindSupervise, payload: unfloored},
	}
	for i := range rows {
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, $2, $3, 0, now(), '', '') returning id`, string(rows[i].kind), issue, rows[i].payload).Scan(&rows[i].id); err != nil {
			t.Fatalf("queue the %s row: %v", rows[i].name, err)
		}
	}
	read := func(name string) record.OutboxRow {
		t.Helper()
		for _, row := range rows {
			if row.name != name {
				continue
			}
			var payload []byte
			if err := store.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, row.id).Scan(&payload); err != nil {
				t.Fatalf("read the %s row: %v", name, err)
			}
			return record.OutboxRow{ID: row.id, Kind: row.kind, Issue: issue, Payload: payload}
		}
		t.Fatalf("no row is named %s", name)
		return record.OutboxRow{}
	}
	text := func(name string) string {
		t.Helper()
		for _, row := range rows {
			if row.name == name {
				got := rowsAsText(t, store, `select payload::text from outbox where id = $1`, row.id)
				if len(got) != 1 {
					t.Fatalf("the %s row reads %v, want one payload", name, got)
				}
				return got[0]
			}
		}
		t.Fatalf("no row is named %s", name)
		return ""
	}
	beforeText, unflooredText := text("before"), text("unfloored")

	block := wayBackOf(t, deliveryPluginContractFloorVersion, deliveryPluginContractFloorRelease)
	for run := 1; run <= 2; run++ {
		if err := runWayBack(t, store, block); err != nil {
			t.Fatalf("way back run %d: %v", run, err)
		}
		if got := rowsAsText(t, store, `select count(*)::text from information_schema.columns
			where table_name = 'pending_task_deliveries' and column_name = 'plugin_contract_floor'`); !reflect.DeepEqual(got, []string{"0"}) {
			t.Fatalf("pending_task_deliveries.plugin_contract_floor after way back run %d: %v columns, want none", run, got)
		}
		if got := timesRecorded(t, store, deliveryPluginContractFloorVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", run, got)
		}

		start := read("floored")
		if err := decodeWithout(start.Payload, record.SuperviseRequest{}, minPluginContractFields); err != nil {
			t.Fatalf("the release before decoding the start after way back run %d = %v, want it decoded: %s", run, err, start.Payload)
		}
		keptAllBut(t, "the start with a minimum", floored, start.Payload, "minPluginContract")

		if got := text("before"); got != beforeText {
			t.Fatalf("the notice the release before wrote after way back run %d = %s, want it as it was: %s", run, got, beforeText)
		}
		if got := text("unfloored"); got != unflooredText {
			t.Fatalf("the start with no minimum after way back run %d = %s, want it as it was: %s", run, got, unflooredText)
		}
	}

	if applied := migrateThrough(t, store, deliveryPluginContractFloorVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want one: this one, the one version row the way back deleted", applied)
	}
	if got := timesRecorded(t, store, deliveryPluginContractFloorVersion); got != 1 {
		t.Fatalf("the version rows of the migration after the roll forward = %d, want the one the way back re-armed", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from information_schema.columns
		where table_name = 'pending_task_deliveries' and column_name = 'plugin_contract_floor'`); !reflect.DeepEqual(got, []string{"1"}) {
		t.Fatalf("pending_task_deliveries.plugin_contract_floor after the roll forward: %v columns, want the one the migration adds", got)
	}
}
