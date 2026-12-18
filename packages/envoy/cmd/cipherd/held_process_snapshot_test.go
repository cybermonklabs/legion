//go:build heldreadsprocess

package main

import (
	"encoding/binary"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
)

// This is the exact Machine.Status projection, including its private visibility
// columns. A changed projection is UNKNOWN until this observer is updated. Only
// the five whitelisted fields below survive the DataRow callback; none of the
// other columns, SQL text or parameter bodies is retained in an observation.
const heldStatusQuery = `select r.id, r.state, r.enrollment_id, r.lifetime_seconds, r.decided_at, r.decided_by, r.decision_detail, r.record_id, cr.approver,
	(select g.id::text from grants g where g.request_id=r.id and g.revoked_at is null limit 1), r.state='pending' and coalesce(r.judge_until > now(), false), r.judge_until, cur.owner,
	coalesce(cr.kind, ''), cr.approver, coalesce(r.enrollment_id::text, ''), coalesce(r.reason, ''),
	coalesce((select array_agg(rs.name order by rs.name) from request_secrets rs where rs.request_id = r.id), '{}'),
	coalesce(enr.kind, ''), enr.operator, enr.subject, coalesce(enr.projects, '{}'),
	coalesce(cur.kind, ''), cur.operator, cur.subject, coalesce(cur.projects, '{}'), c.service
	from requests r left join credential_requests cr on cr.id = r.record_id
	left join enrollments enr on enr.id = cr.enrollment_id
	left join enrollments cur on cur.id = r.enrollment_id
	left join launcher_credentials c on c.id = cur.launcher_credential_id where r.id = $1`

var heldStatusNormalized = strings.Join(strings.Fields(heldStatusQuery), " ")

func heldIsStatusQuery(sql string) bool {
	if len(sql) < len(heldStatusNormalized) {
		return false
	}
	return strings.Join(strings.Fields(sql), " ") == heldStatusNormalized
}

type heldStatusSnapshot struct {
	ID         string     `json:"request_id"`
	State      string     `json:"state"`
	Record     *string    `json:"record_id"`
	Judging    bool       `json:"judge_deciding"`
	JudgeUntil *time.Time `json:"judge_until"`
}

// PostgreSQL permits zero formats (all text), one (all columns), or one per
// column. A cached prepared execution need not send another RowDescription:
// Parse fixes the exact projection and each Bind supplies its own result formats.
func heldPGFormat(formats []int16, count, column int) (int16, bool) {
	var code int16
	switch len(formats) {
	case 0:
	case 1:
		code = formats[0]
	case count:
		code = formats[column]
	default:
		return 0, false
	}
	return code, code == 0 || code == 1
}

func heldPGUUID(value []byte, format int16) (string, bool) {
	var id uuid.UUID
	var err error
	if format == 1 {
		id, err = uuid.FromBytes(value)
	} else if format == 0 {
		id, err = uuid.Parse(string(value))
	} else {
		return "", false
	}
	if err != nil {
		return "", false
	}
	return id.String(), true
}

func heldStatusBoundID(message *pgproto3.Bind) (string, bool) {
	if len(message.Parameters) != 1 {
		return "", false
	}
	format, ok := heldPGFormat(message.ParameterFormatCodes, 1, 0)
	if !ok {
		return "", false
	}
	return heldPGUUID(message.Parameters[0], format)
}

func (statement *heldPGStatement) observeStatus(payload []byte) {
	statement.statusRows++
	if statement.snapshotUnknown != "" {
		return
	}
	if statement.statusRows != 1 {
		statement.statusSnapshot = nil
		statement.snapshotUnknown = "Status execution returned multiple rows"
		return
	}
	statement.statusSnapshot, statement.snapshotUnknown = heldDecodeStatus(payload, statement.id, statement.resultFormats)
}

func heldDecodeStatus(payload []byte, boundID string, formats []int16) (*heldStatusSnapshot, string) {
	const columns = 27
	if len(payload) < 2 || binary.BigEndian.Uint16(payload[:2]) != columns {
		return nil, "Status DataRow has a different projection"
	}
	var values [columns][]byte
	payload = payload[2:]
	for column := range columns {
		if _, ok := heldPGFormat(formats, columns, column); !ok {
			return nil, "Status Bind has invalid result formats"
		}
		if len(payload) < 4 {
			return nil, "Status DataRow is incomplete"
		}
		n := int32(binary.BigEndian.Uint32(payload[:4]))
		payload = payload[4:]
		if n == -1 {
			continue
		}
		if n < 0 || int64(n) > int64(len(payload)) {
			return nil, "Status DataRow has an invalid column length"
		}
		values[column], payload = payload[:int(n)], payload[int(n):]
	}
	if len(payload) != 0 {
		return nil, "Status DataRow has trailing bytes"
	}
	format, _ := heldPGFormat(formats, columns, 0)
	id, ok := heldPGUUID(values[0], format)
	if !ok || boundID == "" || id != boundID {
		return nil, "Status row UUID differs from its bound request UUID"
	}
	state := string(values[1]) // PostgreSQL text has the same bytes in both formats.
	switch state {
	case "pending", "granted", "denied", "cancelled", "expired":
	default:
		return nil, "Status row has an unrecognized state"
	}
	status := &heldStatusSnapshot{ID: id, State: state}
	if values[7] != nil {
		if len(values[7]) == 0 || !utf8.Valid(values[7]) {
			return nil, "Status row has an invalid record ID"
		}
		record := string(values[7])
		status.Record = &record
	}
	format, _ = heldPGFormat(formats, columns, 10)
	bit := values[10]
	if format == 1 && len(bit) == 1 && (bit[0] == 0 || bit[0] == 1) {
		status.Judging = bit[0] == 1
	} else if format == 0 && (string(bit) == "t" || string(bit) == "f") {
		status.Judging = string(bit) == "t"
	} else {
		return nil, "Status row has an invalid database judge bit"
	}
	if values[11] != nil {
		format, _ = heldPGFormat(formats, columns, 11)
		var stamp pgtype.Timestamptz
		codec := pgtype.TimestamptzCodec{}
		plan := codec.PlanScan(nil, pgtype.TimestamptzOID, format, &stamp)
		if plan == nil || plan.Scan(values[11], &stamp) != nil || !stamp.Valid || stamp.InfinityModifier != pgtype.Finite {
			return nil, "Status row has an invalid finite judge deadline"
		}
		status.JudgeUntil = &stamp.Time
	}
	if status.Judging && (status.State != "pending" || status.JudgeUntil == nil) {
		return nil, "Status row has an inconsistent database judge bit"
	}
	return status, ""
}

// Each measured GET is isolated by request ID and is sequential on its receiver.
// Do not substitute an older successful read for an incomplete/ambiguous final
// execution, or a later read for the snapshot that produced this complete body.
func heldAnsweredReads(rows []heldPGRead, id string, began, completed time.Time) ([]heldPGRead, string) {
	if began.IsZero() || completed.Before(began) {
		return nil, "held GET has no ordered client interval"
	}
	var selected []heldPGRead
	for _, row := range rows {
		if row.At.Before(began) || row.At.After(completed) {
			continue
		}
		if row.ID != id || row.PID == 0 || row.Failed || row.Done.IsZero() || row.Done.Before(row.At) || row.Done.After(completed) {
			return nil, "held GET has an incomplete or unattributed request-row execution"
		}
		if row.Secret {
			// Complete secret reads remain in the independent trace/count/budget
			// checks, but cannot supply a Status snapshot for the answer.
			continue
		}
		if row.Status == nil || row.Status.ID != id || row.SnapshotUnknown != "" {
			return nil, "held GET lacks its exact successful Status snapshot"
		}
		if len(selected) != 0 && row.At.Before(selected[len(selected)-1].Done) {
			return nil, "held GET request-row executions overlap"
		}
		selected = append(selected, row)
	}
	if len(selected) == 0 {
		return nil, "held GET has no Status execution before its recorded completion"
	}
	return selected, ""
}

func heldResponseReads(t *testing.T, proxy *heldPGProxy, id string, began time.Time, answer heldAnswer) []heldPGRead {
	t.Helper()
	rows, unknown := heldAnsweredReads(proxy.count(id), id, began, answer.At)
	if unknown != "" {
		t.Fatal("UNKNOWN: " + unknown)
	}
	return rows
}

func heldMatchesStatus(answer heldAnswer, snapshot *heldStatusSnapshot, public string) bool {
	if snapshot == nil || !answer.Complete || answer.Status != http.StatusOK || answer.State != snapshot.State ||
		!reflect.DeepEqual(answer.RecordID, snapshot.Record) || answer.JudgeDeciding != snapshot.Judging {
		return false
	}
	wantURL := ""
	if snapshot.State == "pending" && !snapshot.Judging && snapshot.Record != nil {
		wantURL = public + "/approve/" + *snapshot.Record
	}
	return answer.ApproveURL == wantURL
}
