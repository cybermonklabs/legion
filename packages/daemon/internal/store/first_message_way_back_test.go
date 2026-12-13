package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// firstMessageWayBackSQL is the procedure's executable artifact, shared with operators.
const firstMessageWayBackSQL = "first_message_way_back.sql"

// superviseRequestBeforeTheFirstMessage is record.SuperviseRequest as the release before this one
// declares it: every field of this release's shape but FirstMessage, built from this release's
// type so that it holds every other field as this release does. That release decodes a supervise
// row strictly (record.DecodeOutboxPayload, DisallowUnknownFields), so a row this shape refuses is
// a row it fails at every attempt.
func superviseRequestBeforeTheFirstMessage(t *testing.T) reflect.Type {
	t.Helper()
	this := reflect.TypeFor[record.SuperviseRequest]()
	fields := make([]reflect.StructField, 0, this.NumField())
	dropped := false
	for i := range this.NumField() {
		field := this.Field(i)
		if field.Anonymous {
			t.Fatalf("record.SuperviseRequest embeds %s; this copy of its shape takes named fields only", field.Type)
		}
		if field.Name == "FirstMessage" {
			dropped = true
			continue
		}
		fields = append(fields, field)
	}
	if !dropped {
		t.Fatal("record.SuperviseRequest has no FirstMessage field to leave out")
	}
	return reflect.StructOf(fields)
}

// The way back of the release that starts a role on its first message takes the firstMessage key
// off each queued supervise start of the project that rolls back, and nothing else. The release
// before refuses such a start at every attempt before the way back; after it, that release's
// strict decode takes it, and its validation, which is this release's without the first-message
// rule (record's validateOutboxPayload), reads the start it was queued as, unmarked. A start of
// the same project that carries no mark, and a marked start of another project, whose daemon stays
// on this release and still holds its role's phase starts behind it, keep their payloads byte for
// byte. The second run changes no row. The block is the SQL artifact beside this file, run for
// LEGION as an operator runs it.
//
// What this cannot show is the earlier daemon running: its binary is not here, so its decode is
// the shape above (superviseRequestBeforeTheFirstMessage) and this release's validation.
func TestTheFirstMessageWayBackLeavesStartsTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	insert := func(project, issue string, marked bool) (record.OutboxRow, record.SuperviseRequest) {
		t.Helper()
		token, err := claim.NewToken(project, issue, claim.RoleReviewer)
		if err != nil {
			t.Fatalf("token for %s: %v", issue, err)
		}
		start := record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleReviewer, Claim: token,
			Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), FirstMessage: marked}
		row, err := record.NewOutboxRow(issue, start, at)
		if err != nil {
			t.Fatalf("build start for %s: %v", issue, err)
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, $4, '') returning id`, string(row.Kind), row.Issue, row.Payload, row.NextAt).Scan(&row.ID); err != nil {
			t.Fatalf("insert start for %s: %v", issue, err)
		}
		return row, start
	}
	marked, want := insert("legion", "LEGION-1", true)
	unmarked, _ := insert("legion", "LEGION-2", false)
	other, _ := insert("other", "OTHER-1", true)

	read := func(row record.OutboxRow) record.OutboxRow {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `select kind, issue, payload from outbox where id = $1`, row.ID).
			Scan(&row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("read start %d: %v", row.ID, err)
		}
		return row
	}
	before := superviseRequestBeforeTheFirstMessage(t)
	decodeBefore := func(row record.OutboxRow) (record.SuperviseRequest, error) {
		decoder := json.NewDecoder(bytes.NewReader(row.Payload))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(reflect.New(before).Interface()); err != nil {
			return record.SuperviseRequest{}, err
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return record.SuperviseRequest{}, err
		}
		start, ok := payload.(record.SuperviseRequest)
		if !ok {
			return record.SuperviseRequest{}, fmt.Errorf("decoded %T, want a supervise request", payload)
		}
		return start, nil
	}
	// The control: the release before refuses the marked start by its unknown key, and takes the
	// unmarked one, so this test sees the row the way back exists for.
	if _, err := decodeBefore(read(marked)); err == nil || !strings.Contains(err.Error(), `unknown field "firstMessage"`) {
		t.Fatalf("decode the marked start before the way back: %v; want the unknown field firstMessage refused", err)
	}
	if _, err := decodeBefore(read(unmarked)); err != nil {
		t.Fatalf("decode the unmarked start before the way back: %v", err)
	}
	unmarkedBefore := read(unmarked)
	otherBefore := read(other)

	statement := procedureSQL(t, firstMessageWayBackSQL, "LEGION")
	want.FirstMessage = false
	for i, wantChanges := range []int64{1, 0} {
		run := i + 1
		tag, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Fatalf("run %d of the first-message way back: %v", run, err)
		}
		if tag.RowsAffected() != wantChanges {
			t.Errorf("run %d changed %d rows, want %d", run, tag.RowsAffected(), wantChanges)
		}
		got, err := decodeBefore(read(marked))
		if err != nil {
			t.Fatalf("decode the marked start after run %d: %v", run, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("run %d: start = %+v, want %+v", run, got, want)
		}
		for _, kept := range []record.OutboxRow{unmarkedBefore, otherBefore} {
			if after := read(kept); after.Kind != kept.Kind || after.Issue != kept.Issue ||
				!bytes.Equal(after.Payload, kept.Payload) {
				t.Errorf("run %d: the start for %s changed: before %s, after %s", run, kept.Issue, kept.Payload, after.Payload)
			}
		}
	}
}
