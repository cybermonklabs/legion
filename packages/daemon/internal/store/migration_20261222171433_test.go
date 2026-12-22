package store

import (
	"context"
	"fmt"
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

// The fields that release added to the outbox payloads the release before decodes strictly
// (record.DecodeOutboxPayload's DisallowUnknownFields): the batch of a provider-errors controller
// notice (record.Notice.ProviderErrors) and the minimum plugin contract of a start
// (record.SuperviseRequest.MinPluginContract).
var (
	providerErrorBatchFields = []string{"ProviderErrors"}
	minPluginContractFields  = []string{"MinPluginContract"}
)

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
// way back takes minPluginContract off each queued supervise start and provider_errors off each
// provider-errors controller notice. A notice whose batch names one claim is that release's own
// notice of that claim once the key is off: its role, its claim and its reason are the member's. A
// batch of more than one claim keeps each member in its reason, as `<claim>: <reason>` after the
// batch's own sentence, so that release publishes one notice that still names every claim and
// why. Every other key of each row stays, and so does every row that carries neither key: a start
// with no minimum and a provider-errors notice the release before wrote itself keep their bytes.
// The way back drops pending_task_deliveries.plugin_contract_floor and deletes the version row,
// and a second run changes nothing. The roll forward then applies this migration again, and no
// other.
//
// The controls are the release before's strict decode of the batch and of the start as this
// release queued them (decodeWithout): it refuses each by its new key, so this test sees the rows
// the way back exists for. What this cannot show is the earlier daemon running: its binary is not
// here, so its decode is this release's type without the fields, and its validation is this
// release's (record.DecodeOutboxPayload), which reads a provider-errors controller notice as the
// release before does.
func TestThePluginContractFloorWayBackLeavesRowsTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	const (
		issue         = "LEGION-208"
		implementer   = claim.Token("legion-legion-legion-208-implementer")
		tester        = claim.Token("legion-legion-legion-209-tester")
		overloaded    = "three turns in a row ended in the provider's 529 overloaded"
		serverError   = "three turns in a row ended in the provider's 500"
		batchSentence = "These agents each reached the provider-error notice threshold during one reporting interval."
	)
	encoded := func(what string, notice record.ControllerNotice) string {
		t.Helper()
		row, err := record.NewOutboxRow(issue, notice, time.Now())
		if err != nil {
			t.Fatalf("encode the %s as this release queues it: %v", what, err)
		}
		return string(row.Payload)
	}
	batch := encoded("batch of two claims", record.ControllerNotice{Kind: record.ProviderErrorsNotice, Reason: batchSentence,
		ProviderErrors: []record.ProviderErrorMember{{Claim: implementer, Reason: overloaded}, {Claim: tester, Reason: serverError}}})
	single := encoded("batch of one claim", record.ControllerNotice{Kind: record.ProviderErrorsNotice, Role: claim.RoleImplementer,
		Reason: overloaded, ProviderErrors: []record.ProviderErrorMember{{Claim: implementer, Reason: overloaded}}})
	before := encoded("notice the release before wrote", record.ControllerNotice{Kind: record.ProviderErrorsNotice,
		Role: claim.RoleImplementer, Reason: overloaded})
	const (
		floored   = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"phase":"implementing","task":"Report the look's id.","minPluginContract":300}`
		unfloored = `{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing","task":"Test the change."}`
	)

	if err := decodeWithout([]byte(batch), record.ControllerNotice{}, providerErrorBatchFields); err == nil ||
		!strings.Contains(err.Error(), `unknown field "provider_errors"`) {
		t.Fatalf("the release before decoding the batch %s = %v, want the strict decode's refusal of provider_errors", batch, err)
	}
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
		{name: "batch", kind: record.OutboxKindControllerNotice, payload: batch},
		{name: "single", kind: record.OutboxKindControllerNotice, payload: single},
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

		folded := read("batch")
		if err := decodeWithout(folded.Payload, record.ControllerNotice{}, providerErrorBatchFields); err != nil {
			t.Fatalf("the release before decoding the batch after way back run %d = %v, want it decoded: %s", run, err, folded.Payload)
		}
		payload, err := record.DecodeOutboxPayload(folded)
		if err != nil {
			t.Fatalf("the release's validation of the batch after way back run %d = %v: %s", run, err, folded.Payload)
		}
		want := record.ControllerNotice{Kind: record.ProviderErrorsNotice,
			Reason: fmt.Sprintf("%s %s: %s; %s: %s", batchSentence, implementer, overloaded, tester, serverError)}
		if got, _ := payload.(record.ControllerNotice); !reflect.DeepEqual(got, want) {
			t.Fatalf("the batch after way back run %d = %+v, want %+v: one notice whose reason names each member and why", run, got, want)
		}

		kept := read("single")
		if err := decodeWithout(kept.Payload, record.ControllerNotice{}, providerErrorBatchFields); err != nil {
			t.Fatalf("the release before decoding the one-claim batch after way back run %d = %v, want it decoded: %s", run, err, kept.Payload)
		}
		if _, err := record.DecodeOutboxPayload(kept); err != nil {
			t.Fatalf("the release's validation of the one-claim batch after way back run %d = %v: %s", run, err, kept.Payload)
		}
		keptAllBut(t, "the one-claim batch", single, kept.Payload, "provider_errors")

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
