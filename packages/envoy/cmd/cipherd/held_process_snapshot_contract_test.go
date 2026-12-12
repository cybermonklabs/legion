//go:build heldreadsprocess

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func heldContractDataRow(t *testing.T, id string, formats []int16, judging bool, record *string, deadline *time.Time) []byte {
	t.Helper()
	values := make([][]byte, 27)
	for column := range values {
		values[column] = []byte("unretained-private-column")
	}
	parsed := uuid.MustParse(id)
	format, _ := heldPGFormat(formats, len(values), 0)
	if format == 1 {
		values[0] = parsed[:]
	} else {
		values[0] = []byte(id)
	}
	values[1] = []byte("pending")
	values[7] = nil
	if record != nil {
		values[7] = []byte(*record)
	}
	format, _ = heldPGFormat(formats, len(values), 10)
	if format == 1 {
		values[10] = []byte{0}
		if judging {
			values[10][0] = 1
		}
	} else {
		values[10] = []byte("f")
		if judging {
			values[10] = []byte("t")
		}
	}
	values[11] = nil
	if deadline != nil {
		format, _ = heldPGFormat(formats, len(values), 11)
		stamp := pgtype.Timestamptz{Time: *deadline, Valid: true}
		codec := pgtype.TimestamptzCodec{}
		var err error
		values[11], err = codec.PlanEncode(nil, pgtype.TimestamptzOID, format, stamp).Encode(stamp, nil)
		if err != nil {
			t.Fatal("cannot encode the synthetic finite timestamp")
		}
	}
	raw, err := (&pgproto3.DataRow{Values: values}).Encode(nil)
	if err != nil {
		t.Fatal("cannot encode the synthetic DataRow")
	}
	return raw[5:]
}

func TestHeldStatusSnapshotFormatsAndPrivacy(t *testing.T) {
	t.Parallel()
	id, record := uuid.NewString(), "synthetic-record"
	deadline := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	mixed := make([]int16, 27)
	mixed[0], mixed[7], mixed[11] = 1, 1, 1 // Text bool, binary UUID/timestamptz.
	for _, test := range []struct {
		name    string
		formats []int16
		record  *string
		until   *time.Time
		judging bool
	}{
		{"default-text", nil, &record, &deadline, true},
		{"one-text", []int16{0}, &record, &deadline, true},
		{"one-binary", []int16{1}, &record, &deadline, true},
		{"per-column", mixed, &record, &deadline, true},
		{"null-record-and-deadline", []int16{1}, nil, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload := heldContractDataRow(t, id, test.formats, test.judging, test.record, test.until)
			statement := heldPGStatement{heldPGClass: heldClassify(heldStatusQuery), id: id, resultFormats: test.formats}
			if !statement.status {
				t.Fatal("the exact Status projection was not recognized")
			}
			statement.observeStatus(payload)
			snapshot := statement.statusSnapshot
			if statement.snapshotUnknown != "" || snapshot == nil || snapshot.ID != id || snapshot.State != "pending" ||
				snapshot.Judging != test.judging || !reflect.DeepEqual(snapshot.Record, test.record) || !heldTimesEqual(snapshot.JudgeUntil, test.until) {
				t.Fatalf("wrong whitelisted snapshot: %+v (%s)", snapshot, statement.snapshotUnknown)
			}
			// Destroy the source frame: neither the snapshot nor safe evidence may
			// alias a DataRow or retain the skipped private-column marker.
			clear(payload)
			safe, err := json.Marshal(heldPGRead{ID: id, Status: snapshot})
			if err != nil || strings.Contains(string(safe), "unretained-private-column") || snapshot.ID != id ||
				!reflect.DeepEqual(snapshot.Record, test.record) || !heldTimesEqual(snapshot.JudgeUntil, test.until) {
				t.Fatal("safe evidence retained private bytes or aliases the transient DataRow")
			}
		})
	}
	for _, query := range []string{
		heldStatusNormalized,
		"\n\t" + strings.ReplaceAll(heldStatusNormalized, " ", " \n\t") + "\t\n",
		strings.ReplaceAll(heldStatusNormalized, " ", "\u2003"),
	} {
		if !heldIsStatusQuery(query) {
			t.Fatal("whitespace normalization rejected the exact Status projection")
		}
	}
	for _, query := range []string{
		heldStatusNormalized[:len(heldStatusNormalized)-1],
		strings.Replace(heldStatusQuery, "r.id, r.state", "r.state, r.id", 1),
		strings.Replace(heldStatusQuery, "r.judge_until > now()", "r.judge_until > clock_timestamp()", 1),
		heldStatusQuery + "; select 1",
	} {
		if heldIsStatusQuery(query) {
			t.Fatal("a different projection or multi-statement query was accepted as Status")
		}
	}
}

func TestHeldStatusSnapshotRejectsAmbiguousEvidence(t *testing.T) {
	t.Parallel()
	id, record := uuid.NewString(), "synthetic-record"
	deadline := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, fault := range []string{"uuid", "formats-count", "formats-code", "column-count", "truncated", "trailing", "null-bit", "bad-bit", "infinite-deadline", "held-without-deadline", "multiple-rows"} {
		t.Run(fault, func(t *testing.T) {
			formats := []int16{0}
			payload := heldContractDataRow(t, id, formats, true, &record, &deadline)
			bound := id
			var row pgproto3.DataRow
			if row.Decode(payload) != nil {
				t.Fatal("cannot decode the contract DataRow")
			}
			switch fault {
			case "uuid":
				bound = uuid.NewString()
			case "formats-count":
				formats = []int16{0, 0}
			case "formats-code":
				formats = make([]int16, 27)
				formats[26] = 2 // Even an ignored column must have a valid format.
			case "column-count":
				row.Values = row.Values[:26]
			case "null-bit":
				row.Values[10] = nil
			case "bad-bit":
				row.Values[10] = []byte("false")
			case "infinite-deadline":
				row.Values[11] = []byte("infinity")
			case "held-without-deadline":
				row.Values[11] = nil
			}
			raw, err := row.Encode(nil)
			if err != nil {
				t.Fatal("cannot encode the changed contract row")
			}
			payload = raw[5:]
			if fault == "truncated" {
				payload = payload[:len(payload)-1]
			} else if fault == "trailing" {
				payload = append(payload, 0)
			}
			statement := heldPGStatement{id: bound, resultFormats: formats}
			statement.observeStatus(payload)
			if fault == "multiple-rows" {
				statement.observeStatus(payload)
			}
			if statement.snapshotUnknown == "" || statement.statusSnapshot != nil {
				t.Fatal("ambiguous evidence became a guessed Status snapshot")
			}
		})
	}
	for _, formats := range [][]int16{nil, {0}, {1}} {
		parameter := []byte(id)
		if len(formats) == 1 && formats[0] == 1 {
			parsed := uuid.MustParse(id)
			parameter = parsed[:]
		}
		bind := pgproto3.Bind{Parameters: [][]byte{parameter}, ParameterFormatCodes: formats}
		if got, ok := heldStatusBoundID(&bind); !ok || got != id {
			t.Fatal("a valid bound UUID format was not recognized")
		}
		bind.Parameters = append(bind.Parameters, []byte("unretained-private-parameter"))
		if _, ok := heldStatusBoundID(&bind); ok {
			t.Fatal("Status with an extra bound parameter was accepted")
		}
	}
	for _, format := range []int16{0, 1} {
		bind := pgproto3.Bind{Parameters: [][]byte{[]byte("not-a-uuid")}, ParameterFormatCodes: []int16{format}}
		if got, ok := heldStatusBoundID(&bind); ok || got != "" {
			t.Fatal("an invalid bound UUID returned a value instead of empty/false")
		}
	}
}

func TestHeldStatusSnapshotBindsFinalExecution(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	began := time.Now()
	deadline := time.Now().Add(time.Minute).Truncate(time.Microsecond)
	held := &heldStatusSnapshot{ID: id, State: "pending", Judging: true, JudgeUntil: &deadline}
	unheld := &heldStatusSnapshot{ID: id, State: "pending", JudgeUntil: &deadline}
	rows := []heldPGRead{
		{ID: id, PID: 1, At: began.Add(time.Millisecond), Done: began.Add(2 * time.Millisecond), Status: held},
		{ID: id, PID: 1, At: began.Add(5 * time.Second), Done: began.Add(5001 * time.Millisecond), Status: held},
		{ID: id, PID: 1, At: began.Add(6 * time.Second), Done: began.Add(6001 * time.Millisecond), Status: unheld},
	}
	completed := began.Add(6100 * time.Millisecond)
	selected, unknown := heldAnsweredReads(rows, id, began, completed)
	if unknown != "" || len(selected) != 3 || selected[2].Status != unheld || selected[0].Status != held {
		t.Fatal("the answer was not bound to its final successful immutable Status execution")
	}
	for _, fault := range []string{"missing", "inflight-final", "failed-final", "not-status", "uuid", "overlap", "after-body", "unknown-snapshot"} {
		t.Run(fault, func(t *testing.T) {
			changed := append([]heldPGRead(nil), rows...)
			switch fault {
			case "missing":
				changed = nil
			case "inflight-final":
				changed[2].Done = time.Time{}
			case "failed-final":
				changed[2].Failed = true
			case "not-status":
				changed[2].Status = nil
			case "uuid":
				changed[2].ID = uuid.NewString()
			case "overlap":
				changed[2].At = changed[1].At
			case "after-body":
				changed[2].Done = completed.Add(time.Millisecond)
			case "unknown-snapshot":
				changed[2].SnapshotUnknown = "unrecognized result format"
			}
			if _, unknown := heldAnsweredReads(changed, id, began, completed); unknown == "" {
				t.Fatal("an ambiguous final execution was replaced with an earlier successful snapshot")
			}
		})
	}
}

func TestHeldStatusSecretReadPreservesBudgetFailure(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	began := time.Now()
	deadline := began.Add(time.Minute).Truncate(time.Microsecond)
	first := &heldStatusSnapshot{ID: id, State: "pending", Judging: true, JudgeUntil: &deadline}
	final := &heldStatusSnapshot{ID: id, State: "pending", JudgeUntil: &deadline}
	proxy := &heldPGProxy{reads: map[string][]*heldPGRead{id: {
		{ID: id, PID: 1, At: began.Add(time.Millisecond), Done: began.Add(2 * time.Millisecond), Status: first},
		{ID: id, PID: 1, At: began.Add(3 * time.Millisecond), Done: began.Add(4 * time.Millisecond), Secret: true},
		{ID: id, PID: 1, At: began.Add(5 * time.Millisecond), Done: began.Add(6 * time.Millisecond), Status: final},
	}}}
	completed := began.Add(7 * time.Millisecond)
	rows, requestOnly := heldProofReadRows(t, proxy, id)
	selected, unknown := heldAnsweredReads(rows, id, began, completed)
	if unknown != "" || len(selected) != 2 || selected[0].Status != first || selected[1].Status != final {
		t.Fatal("a complete secret read hid the final successful Status snapshot")
	}
	if len(rows) != 3 || !rows[1].Secret || heldReadCounts(proxy, []string{id})[id] != 3 {
		t.Fatal("Status selection removed the secret read from the independent trace/count")
	}
	const wait = 10
	if len(rows) > wait/5+2 {
		t.Fatal("the fixture must satisfy the count bound to isolate the secret-read failure")
	}
	budgetOK := requestOnly && len(rows) <= wait/5+2
	if requestOnly || budgetOK {
		t.Fatal("a complete secret read passed the existing request-only/budget condition")
	}
	for _, fault := range []string{"incomplete", "failed", "overlap", "ambiguous"} {
		t.Run(fault, func(t *testing.T) {
			changed := append([]heldPGRead(nil), rows...)
			switch fault {
			case "incomplete":
				changed[2].Done = time.Time{}
			case "failed":
				changed[2].Failed = true
			case "overlap":
				changed[2].At = changed[0].At
			case "ambiguous":
				changed[2].SnapshotUnknown = "unrecognized final Status result"
			}
			if _, unknown := heldAnsweredReads(changed, id, began, completed); unknown == "" {
				t.Fatal("a secret read caused ambiguous final Status evidence to be skipped")
			}
		})
	}
}

func TestHeldStatusResponseUsesObservedJudgeBit(t *testing.T) {
	t.Parallel()
	id, record, public := uuid.NewString(), "synthetic-record", "https://broker.example"
	deadline := time.Now().Add(time.Minute).Truncate(time.Microsecond)
	stored := heldStored{ID: id, State: "pending", Record: &record, JudgeUntil: &deadline, Lifetime: 60}
	for _, judging := range []bool{false, true} {
		snapshot := &heldStatusSnapshot{ID: id, State: stored.State, Record: &record, Judging: judging, JudgeUntil: &deadline}
		answer := heldAnswer{Complete: true, Status: http.StatusOK, State: stored.State, RecordID: &record, Lifetime: 60, JudgeDeciding: judging}
		if !judging {
			answer.ApproveURL = public + "/approve/" + record
		}
		if !heldMatchesStored(answer, stored, snapshot, public) {
			t.Fatal("the actual snapshot's judge bit was not accepted")
		}
		// Make the public bit and public URL agree with each other but disagree
		// with the real snapshot. A self-comparison would accept both faults.
		answer.JudgeDeciding = !judging
		answer.ApproveURL = ""
		if judging {
			answer.ApproveURL = public + "/approve/" + record
		}
		if heldMatchesStored(answer, stored, snapshot, public) {
			t.Fatal("a mismatched public judge bit/URL passed against the actual Status snapshot")
		}
		answer.JudgeDeciding = judging
		answer.ApproveURL = public + "/approve/different-synthetic-record"
		if heldMatchesStored(answer, stored, snapshot, public) {
			t.Fatal("an approval URL differing from the actual snapshot's derived URL was accepted")
		}
	}
	// The independent stable-field assertions are still part of the matcher.
	by, detail, grant, approver := "synthetic-actor", "synthetic-detail", "synthetic-grant", "ada@example.com"
	at := deadline.Add(-time.Minute)
	stored.State, stored.By, stored.Detail, stored.Grant, stored.Approver, stored.DecidedAt = "granted", &by, &detail, &grant, &approver, &at
	snapshot := &heldStatusSnapshot{ID: id, State: stored.State, Record: &record, JudgeUntil: &deadline}
	answer := heldAnswer{Complete: true, Status: http.StatusOK, State: stored.State, RecordID: &record,
		GrantID: &grant, Approver: &approver, Lifetime: 60, DecidedAt: &at, Detail: &detail}
	answer.Decision = &struct {
		By string    `json:"by"`
		At time.Time `json:"at"`
	}{By: by, At: at}
	if !heldMatchesStored(answer, stored, snapshot, public) {
		t.Fatal("the coherent terminal answer did not match its independent stored fields")
	}
	for _, field := range []string{"id", "state", "grant", "record", "approver", "lifetime", "decided-at", "detail", "decision-by", "decision-at", "missing-decision", "unexpected-decision", "judge-until"} {
		t.Run(field, func(t *testing.T) {
			changed := stored
			changedAnswer := answer
			other := "different-synthetic-value"
			otherTime := at.Add(time.Second)
			switch field {
			case "id":
				changed.ID = uuid.NewString()
			case "state":
				changed.State = "denied"
			case "grant":
				changed.Grant = &other
			case "record":
				changed.Record = &other
			case "approver":
				changed.Approver = &other
			case "lifetime":
				changed.Lifetime++
			case "decided-at":
				changed.DecidedAt = &otherTime
			case "detail":
				changed.Detail = &other
			case "decision-by":
				changed.By = &other
			case "decision-at":
				decision := *answer.Decision
				decision.At = otherTime
				changedAnswer.Decision = &decision
			case "missing-decision":
				changedAnswer.Decision = nil
			case "unexpected-decision":
				changed.By = nil
			case "judge-until":
				changed.JudgeUntil = &otherTime
			}
			if heldMatchesStored(changedAnswer, changed, snapshot, public) {
				t.Fatalf("independent stored %s comparison was lost", field)
			}
		})
	}
}

func TestHeldStatusObserverCachedPreparedSnapshots(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	databaseURL := storetest.URL(t, "sslmode=disable")
	direct, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal("cannot connect to the owned Status fixture")
	}
	t.Cleanup(func() { _ = direct.Close(context.Background()) })
	enrollment, _ := ciphertest.InsertSession(t, direct, "ada@example.com")
	id, record := uuid.NewString(), "synthetic-held-status-record"
	heldSQL(t, ctx, direct, `insert into credential_requests (id,body,kind,approver,enrollment_id,expires_at)
		values ($1,'unretained-private-body','agent_secret','ada@example.com',$2,now()+interval '1 hour')`, record, enrollment)
	heldSQL(t, ctx, direct, `insert into requests (id,enrollment_id,reason,state,rules_version,lifetime_seconds,record_id,pending_expires_at,judge_until)
		values ($1,$2,'unretained-private-reason','pending','synthetic',60,$3,now()+interval '1 hour',now()+interval '10 minutes')`, id, enrollment, record)
	proxy := heldDatabaseProxy(t, ctx, databaseURL)
	for _, mode := range []string{"cache_statement", "exec"} {
		t.Run(mode, func(t *testing.T) {
			parsed, err := url.Parse(proxy.url)
			if err != nil {
				t.Fatal("cannot configure the owned Status observer")
			}
			query := parsed.Query()
			query.Set("pool_max_conns", "1")
			query.Set("default_query_exec_mode", mode)
			parsed.RawQuery = query.Encode()
			st, err := store.Open(ctx, parsed.String())
			if err != nil {
				t.Fatal("cannot open the observed real Machine.Status store")
			}
			defer st.Close()
			machine := &requests.Machine{Store: st}
			offset := len(proxy.count(id))
			var first *heldStatusSnapshot
			for _, judging := range []bool{true, false, false} {
				if judging {
					heldSQL(t, ctx, direct, `update requests set judge_until=clock_timestamp()+interval '10 minutes' where id=$1`, id)
				} else {
					heldSQL(t, ctx, direct, `update requests set judge_until=null where id=$1`, id)
				}
				status, err := machine.Status(ctx, id)
				if err != nil {
					t.Fatal("the actual product Status execution failed")
				}
				rows := proxy.count(id)
				if len(rows) <= offset {
					t.Fatal("the observer missed the actual product Status execution")
				}
				last := rows[len(rows)-1]
				if last.Failed || last.Done.IsZero() || last.Status == nil || last.SnapshotUnknown != "" ||
					last.Status.ID != status.ID || last.Status.State != status.State || last.Status.Judging != judging ||
					last.Status.Judging != status.JudgeDeciding || !reflect.DeepEqual(last.Status.Record, status.RecordID) ||
					!heldTimesEqual(last.Status.JudgeUntil, status.JudgeUntil) {
					t.Fatal("the observer did not retain the exact successful product Status result")
				}
				if first == nil {
					first = last.Status
				}
			}
			if len(proxy.count(id))-offset != 3 || first == nil || !first.Judging || first.JudgeUntil == nil {
				t.Fatal("cached executions were missed or overwrote an earlier immutable Status snapshot")
			}
		})
	}
	t.Run("ambiguous-final-bind", func(t *testing.T) {
		observed, err := pgx.Connect(ctx, proxy.url)
		if err != nil {
			t.Fatal("cannot connect through the owned Status observer")
		}
		t.Cleanup(func() { _ = observed.Close(context.Background()) })
		const statement = "held-status-ambiguous-bind"
		if _, err := observed.PgConn().Prepare(ctx, statement, heldStatusQuery, nil); err != nil {
			t.Fatal("cannot prepare the actual Status projection")
		}
		for _, test := range []struct {
			name   string
			format int16
		}{{"text", 0}, {"binary", 1}} {
			t.Run(test.name, func(t *testing.T) {
				parameter := []byte(id)
				if test.format == 1 {
					parsed := uuid.MustParse(id)
					parameter = parsed[:]
				}
				formats := []int16{test.format}
				offset := len(proxy.count(id))
				began := time.Now()
				if _, err := observed.PgConn().ExecPrepared(ctx, statement, [][]byte{parameter}, formats, nil).Close(); err != nil {
					t.Fatal("the initial actual Status execution failed")
				}
				rows := proxy.count(id)[offset:]
				if selected, unknown := heldAnsweredReads(rows, id, began, time.Now()); unknown != "" || len(selected) != 1 {
					t.Fatal("the initial Status execution did not establish a successful snapshot")
				}
				// Strict validation rejects this Bind, but its first UUID must
				// still attribute the final execution to the measured request.
				if _, err := observed.PgConn().ExecPrepared(ctx, statement,
					[][]byte{parameter, []byte("unretained-private-parameter")}, formats, nil).Close(); err == nil {
					t.Fatal("PostgreSQL accepted an extra parameter for the actual Status query")
				}
				completed := time.Now()
				rows = proxy.count(id)[offset:]
				if _, unknown := heldAnsweredReads(rows, id, began, completed); unknown == "" {
					t.Fatal("the ambiguous final Bind disappeared and exposed an earlier successful snapshot")
				}
				if len(rows) != 2 || rows[1].ID != id || rows[1].Status != nil || rows[1].SnapshotUnknown == "" {
					t.Fatal("the ambiguous final execution lost its request attribution or strict Bind rejection")
				}
			})
		}
	})
}
