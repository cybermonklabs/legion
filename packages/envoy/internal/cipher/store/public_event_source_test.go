package store

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

var publicSourceSince = time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

// The projection harness's insert uses the real default time. This variant dates rows explicitly
// so the range, ties and half-open endpoints are independent of the test machine's clock.
func insertPublicSource(t *testing.T, h *projectionHarness, at time.Time, row sourceRow) audit.ProjectionIdentity {
	t.Helper()
	var id audit.ProjectionIdentity
	if err := h.admin.Pool.QueryRow(t.Context(), `insert into audit (at, kind, actor, enrollment_id, request_id, grant_id, detail, facts)
		values ($1, $2, $3, $4::text::uuid, $5::text::uuid, $6::text::uuid, $7::text::jsonb, $8::text::jsonb)
		returning source_generation, at, id`, at, row.kind, row.actor, row.enrollment, row.request, row.grant, row.detail, row.facts).
		Scan(&id.SourceGeneration, &id.At, &id.AuditID); err != nil {
		t.Fatal(err)
	}
	return id
}

func readPublicSource(t *testing.T, h *projectionHarness, q PublicEventQuery, window int) ([][]byte, []audit.ProjectionIdentity, int, error) {
	t.Helper()
	var events [][]byte
	var ids []audit.ProjectionIdentity
	selected, err := ReadPublicEvents(t.Context(), h.st, q, func(p *PublicEvent) (bool, error) {
		var out bytes.Buffer
		buf := make([]byte, window)
		for {
			n, done, err := p.Window(t.Context(), buf)
			if err != nil {
				return false, err
			}
			out.Write(buf[:n])
			if done {
				break
			}
		}
		events = append(events, out.Bytes())
		ids = append(ids, p.Identity())
		return true, nil
	})
	work, poolErr := h.st.WorkPool(t.Context())
	if poolErr != nil || work.Stat().AcquiredConns() != 0 {
		t.Fatalf("public operation retained a work connection: %v", poolErr)
	}
	if err != nil {
		return nil, nil, selected, err
	}
	return events, ids, selected, nil
}

// This is an independent byte reference, not another production codec: the existing typed
// reader supplies all values, ProjectDetail supplies raw, and the existing bounded test renderer
// supplies JSONB member order/escaping. Fixtures here use canonical facts names (no aliases).
func expectedPublicSource(t *testing.T, h *projectionHarness, id audit.ProjectionIdentity) []byte {
	t.Helper()
	events, err := ReadGrantLog(t.Context(), h.admin, GrantLogQuery{Since: id.At, Until: id.At.Add(time.Microsecond), Limit: MaxGrantLogPage})
	if err != nil {
		t.Fatal(err)
	}
	var event *GrantLogEvent
	for i := range events {
		if events[i].ID == id.AuditID {
			event = &events[i]
			break
		}
	}
	if event == nil {
		t.Fatal("the independent typed reader did not find the selected event")
	}
	event.At, event.FactsFrozenAt = event.At.UTC(), event.FactsFrozenAt.UTC()
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	out.WriteByte('{')
	write := func(name string) {
		raw, ok := members[name]
		if !ok {
			return
		}
		if out.Len() > 1 {
			out.WriteByte(',')
		}
		fmt.Fprintf(&out, "%q:", name)
		out.Write(canonical(t, raw))
		delete(members, name)
	}
	for _, name := range []string{"id", "at", "kind", "actor", "enrollment_id", "request_id", "grant_id", "source_generation"} {
		write(name)
	}
	facts := map[string]any{}
	for name := range members {
		if name != "facts_frozen_at" && name != "raw" {
			facts[name] = nil
		}
	}
	for _, name := range jsonbKeyOrder(facts) {
		write(name)
	}
	write("facts_frozen_at")
	write("raw")
	out.WriteByte('}')
	if len(members) != 0 {
		t.Fatal("the independent reference left event members unwritten")
	}
	return out.Bytes()
}

func TestPublicSourceSelectsBoundedRangeOnce(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	row := sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{"n":9007199254740993}`, facts: new(`{}`)}
	late := insertPublicSource(t, h, publicSourceSince.Add(3*time.Second), row)
	first := insertPublicSource(t, h, publicSourceSince, row)
	tie1 := insertPublicSource(t, h, publicSourceSince.Add(time.Second), row)
	tie2 := insertPublicSource(t, h, publicSourceSince.Add(time.Second), row)
	// These missing-facts rows must never be touched by an in-period selection.
	row.facts = nil
	insertPublicSource(t, h, publicSourceSince.Add(-time.Microsecond), row)
	insertPublicSource(t, h, publicSourceSince.Add(4*time.Second), row)

	work, err := h.st.WorkPool(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := work.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// A tiny fixture otherwise permits a sequential scan; use the actual range index when
	// counting heap accesses, as the scale proof does on its naturally indexed large fixture.
	_, err = conn.Exec(t.Context(), "set enable_seqscan = off")
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		after *audit.ProjectionIdentity
		limit int
		want  []audit.ProjectionIdentity
	}{
		{"first full page", nil, 2, []audit.ProjectionIdentity{first, tie1}},
		{"tie continuation", &tie1, 2, []audit.ProjectionIdentity{tie2, late}},
		{"limit one", nil, 1, []audit.ProjectionIdentity{first}},
		{"maximum effective limit", nil, MaxGrantLogPage, []audit.ProjectionIdentity{first, tie1, tie2, late}},
		{"empty completion", &late, 2, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := h.in(t)
			probes := h.probeFills(publicEventCursor)
			h.trace.mu.Lock()
			probe := h.trace.onStart
			h.trace.mu.Unlock()
			var reads, backfillScans []int64
			h.trace.setStart(func(ctx context.Context, conn *pgx.Conn, sql string) {
				probe(ctx, conn, sql)
				if !strings.HasPrefix(sql, "declare "+publicEventCursor+" ") && sql != "close "+publicEventCursor {
					return
				}
				var tuples, backfill int64
				if err := conn.QueryRow(context.WithValue(ctx, traceProbe{}, true), `select
					(select coalesce(sum(seq_tup_read + idx_tup_fetch), 0)::bigint
					 from pg_stat_xact_user_tables where relid = 'audit'::regclass),
					(select coalesce(sum(seq_scan + coalesce(idx_scan, 0)), 0)::bigint
					 from pg_stat_xact_user_tables where relid = 'audit_facts_backfill'::regclass)`,
					pgx.QueryExecModeSimpleProtocol).Scan(&tuples, &backfill); err != nil {
					t.Error(err)
				}
				reads = append(reads, tuples)
				backfillScans = append(backfillScans, backfill)
			})
			defer h.trace.setStart(nil)
			h.trace.reset()
			q := PublicEventQuery{Since: publicSourceSince, Until: publicSourceSince.Add(4 * time.Second), After: test.after, Limit: test.limit}
			_, got, selected, err := readPublicSource(t, h, q, 37)
			if err != nil || selected != len(test.want) || len(got) != len(test.want) {
				t.Fatalf("selected %d, events %+v, %v; want %+v", selected, got, err, test.want)
			}
			for i := range test.want {
				if !sameIdentity(got[i], test.want[i]) {
					t.Fatalf("event %d is %+v; want full identity %+v in that position", i, got[i], test.want[i])
				}
			}
			if len(reads) != 2 || reads[1]-reads[0] != int64(selected) {
				t.Fatalf("the transaction's audit tuple reads are %v; want exactly %d selected accesses and no lookahead/reselection", reads, selected)
			}
			if len(backfillScans) != 2 || backfillScans[1]-backfillScans[0] != 0 {
				t.Fatalf("inline-facts selection made backfill accesses: %v; want no backfill scan or index search", backfillScans)
			}
			if len(*probes) != 1 || (*probes)[0].xidAtStart || (*probes)[0].xidAtEnd || !(*probes)[0].ended ||
				(*probes)[0].idleAtStart != "30s" || (*probes)[0].idleAtEnd != "30s" || (*probes)[0].scansAtEnd-(*probes)[0].scansAtStart != 1 {
				t.Fatalf("the native lifecycle probe is %+v; want one bounded read-only scan, no xid, and the transaction's own 30s idle bound", *probes)
			}
			assertPublicSourceStatements(t, h, selected, test.limit)
		})
	}
}

func assertPublicSourceStatements(t *testing.T, h *projectionHarness, selected, limit int) {
	t.Helper()
	fills := h.trace.fills()
	if len(fills) != 1 {
		t.Fatalf("public operation made %d source transactions, want one", len(fills))
	}
	fill := fills[0]
	if len(fill) < 6 || fill[0].sql != fillBegin || fill[1].sql != boundIdleSource ||
		!strings.HasPrefix(fill[2].sql, "declare "+publicEventCursor+" scroll cursor without hold for ") ||
		fill[len(fill)-2].sql != "close "+publicEventCursor || fill[len(fill)-1].sql != "commit" {
		t.Fatalf("the public operation did not use the shared SCROLL lifecycle: %+v", fill)
	}
	selections, headers := 0, 0
	pid := fill[0].pid
	for i, statement := range fill {
		if statement.pid != pid || statement.err != nil {
			t.Fatalf("public statement %d ran on another backend or failed: %+v", i, statement)
		}
		selections += len(selectAudit.FindAllString(statement.sql, -1))
		if strings.HasPrefix(statement.sql, "fetch absolute ") {
			headers++
		} else if i > 2 && i < len(fill)-2 && !strings.HasPrefix(statement.sql, "move absolute ") && !strings.HasPrefix(statement.sql, "fetch forward ") {
			t.Fatalf("unexpected statement inside the public portal: %q", statement.sql)
		}
	}
	wantHeaders := selected
	if selected < limit {
		wantHeaders++ // The portal's EOF, not a selected lookahead audit row.
	}
	if selections != 1 || headers != wantHeaders {
		t.Fatalf("%d selections and %d header FETCHes; want one selection and %d one-time headers/EOF", selections, headers, wantHeaders)
	}
	if state := h.backendState(pid); state != "idle" {
		t.Fatalf("returned public backend is %q, want idle outside a transaction", state)
	}
}

func TestPublicSourceSelectsExactUnfinishedIdentity(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	row := sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{"x":"snow 雪"}`, facts: new(`{}`)}
	first := insertPublicSource(t, h, publicSourceSince, row)
	id := insertPublicSource(t, h, publicSourceSince.Add(time.Second), row)
	insertPublicSource(t, h, publicSourceSince.Add(2*time.Second), row)
	wrongGeneration, wrongTime, wrongID := id, id, id
	wrongGeneration.SourceGeneration = [16]byte(uuid.New())
	wrongTime.At = wrongTime.At.Add(time.Microsecond)
	wrongID.AuditID += 1000
	for _, test := range []struct {
		name string
		id   audit.ProjectionIdentity
		good bool
	}{
		{"exact", id, true}, {"wrong generation", wrongGeneration, false},
		{"wrong time", wrongTime, false}, {"wrong id", wrongID, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := h.in(t)
			h.trace.reset()
			q := PublicEventQuery{Since: publicSourceSince, Until: publicSourceSince.Add(3 * time.Second), Limit: MaxGrantLogPage,
				After: &first, Unfinished: &test.id}
			events, ids, selected, err := readPublicSource(t, h, q, 19)
			if !test.good {
				if !errors.Is(err, ErrAuditProjectionRowMissing) || selected != 0 || len(events) != 0 {
					t.Fatalf("inexact unfinished row: %d events, selected %d, %v", len(events), selected, err)
				}
				return
			}
			if err != nil || selected != 1 || len(ids) != 1 || !sameIdentity(ids[0], id) || !bytes.Equal(events[0], expectedPublicSource(t, h, id)) {
				t.Fatalf("exact unfinished row: identities %+v, selected %d, %v", ids, selected, err)
			}
			assertPublicSourceStatements(t, h, 1, 1)
		})
	}
	q := PublicEventQuery{Since: publicSourceSince, Until: id.At, Limit: 1, Unfinished: &id}
	if events, _, _, err := readPublicSource(t, h, q, 64); !errors.Is(err, ErrAuditProjectionRowMissing) || events != nil {
		t.Fatalf("an unfinished row at the excluded Until endpoint returned %d events, %v", len(events), err)
	}
}

func TestPublicSourceUsesFrozenFactsAndPublicBytes(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	token := "xo" + "xb-fixture-token"
	frozen := time.Date(2026, 1, 2, 5, 6, 7, 120_000_000, time.FixedZone("UTC+2", 2*3600))
	for i, test := range []struct {
		name     string
		facts    *string
		backfill *string
		kind     string
		detail   string
	}{
		{"inline", new(`{"session":{"kind":"pod","session_id":"s","runtime_id":"r"},"person":"p","state":"granted",` +
			`"secrets":[{"name":"B","decision":"approval"},null],"lifetime_seconds":60,"reason":"` + token + `"}`), nil, "request.created", `{"n":9007199254740993,"note":"` + token + `"}`},
		{"inline empty wins", new(`{}`), new(`{"person":"must-not-win"}`), "legacy.kind", `null`},
		{"JSON null wins", new(`null`), new(`{"person":"must-not-win"}`), "legacy.kind", `{"x":true}`},
		{"backfill", nil, new(`{"person":"frozen","secrets":[],"session":{"kind":"pod"},"detail":"` + token + `"}`), "legacy.kind", `{"n":12345678901234567890.125}`},
		{"command", new(`{}`), nil, "grant.used", `{"command":["git",null,"` + strings.Repeat("a", 300) + `"],"names":["A"]}`},
		{"typed defaults", new(`{"session":{"unknown":true},"secrets":[null,{"name":"A"}],"unknown":[1,2]}`), nil, "legacy.kind", `"note ` + token + `"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := h.in(t)
			at := publicSourceSince.Add(time.Duration(i) * time.Second)
			id := insertPublicSource(t, h, at, sourceRow{kind: test.kind, actor: "broker:test", detail: test.detail, facts: test.facts,
				enrollment: new(uuid.NewString()), request: new(uuid.NewString()), grant: new(uuid.NewString())})
			if test.backfill != nil {
				mustExec(t, h.admin.Pool, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
					values ($1, $2, $3, $4::text::jsonb, $5)`, uuid.UUID(id.SourceGeneration), id.AuditID, id.At, *test.backfill, frozen)
			}
			want := expectedPublicSource(t, h, id)
			q := PublicEventQuery{Since: at, Until: at.Add(time.Microsecond), Limit: 1}
			var backfillScans []int64
			h.trace.setStart(func(ctx context.Context, conn *pgx.Conn, sql string) {
				if !strings.HasPrefix(sql, "declare "+publicEventCursor+" ") && sql != "close "+publicEventCursor {
					return
				}
				var scans int64
				if err := conn.QueryRow(context.WithValue(ctx, traceProbe{}, true), `select coalesce(sum(seq_scan + coalesce(idx_scan, 0)), 0)::bigint
					from pg_stat_xact_user_tables where relid = 'audit_facts_backfill'::regclass`,
					pgx.QueryExecModeSimpleProtocol).Scan(&scans); err != nil {
					t.Error(err)
				}
				backfillScans = append(backfillScans, scans)
			})
			defer h.trace.setStart(nil)
			var previous []byte
			for _, size := range []int{1, 17, 1 << 20} {
				backfillScans = nil
				events, _, selected, err := readPublicSource(t, h, q, size)
				if err != nil || selected != 1 || len(events) != 1 || !bytes.Equal(events[0], want) {
					t.Fatalf("window %d: selected %d, %v, events %q; want exact typed-reference bytes %s", size, selected, err, events, want)
				}
				wantScans := int64(0)
				if test.facts == nil {
					wantScans = 1
				}
				if len(backfillScans) != 2 || backfillScans[1]-backfillScans[0] != wantScans {
					t.Fatalf("window %d: backfill access counters %v; want exactly %d SQL-NULL-only accesses", size, backfillScans, wantScans)
				}
				if previous != nil && !bytes.Equal(events[0], previous) {
					t.Fatal("a fresh native read changed frozen public bytes")
				}
				previous = events[0]
			}
			if bytes.Contains(previous, []byte(token)) || bytes.Contains(previous, []byte("must-not-win")) {
				t.Fatal("a frozen public event leaked caller text or used backfill over present inline facts")
			}
			if test.facts == nil && !bytes.Contains(previous, []byte(`"facts_frozen_at":"`+frozen.UTC().Format(time.RFC3339Nano)+`"`)) {
				t.Fatal("backfill provenance is absent or not its actual UTC shortest timestamp")
			}
		})
	}
	// Wrong generation and wrong at must not rescue missing facts, nor may a missing later
	// row publish an earlier source event. The same prefix with limit one remains readable.
	for i, mismatch := range []string{"absent", "generation", "time"} {
		t.Run("missing "+mismatch, func(t *testing.T) {
			at := publicSourceSince.Add(time.Duration(10+i) * time.Second)
			insertPublicSource(t, h, at, sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{}`, facts: new(`{}`)})
			id := insertPublicSource(t, h, at.Add(time.Microsecond), sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{}`})
			if mismatch != "absent" {
				generation, backfillAt := uuid.UUID(id.SourceGeneration), id.At
				if mismatch == "generation" {
					generation = uuid.New()
					rotation, err := RotateAuditGeneration(t.Context(), h.admin, generation)
					if err != nil || rotation.Result != Rotated || rotation.Generation != generation || rotation.Predecessor != uuid.UUID(id.SourceGeneration) {
						t.Fatalf("register a distinct backfill generation: %+v, %v", rotation, err)
					}
				} else {
					backfillAt = backfillAt.Add(time.Microsecond)
				}
				mustExec(t, h.admin.Pool, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
					values ($1, $2, $3, '{}'::jsonb, $4)`, generation, id.AuditID, backfillAt, frozen)
			}
			q := PublicEventQuery{Since: at, Until: at.Add(time.Second), Limit: 2}
			called := 0
			selected, err := ReadPublicEvents(t.Context(), h.st, q, func(*PublicEvent) (bool, error) { called++; return false, nil })
			if !errors.Is(err, ErrAuditFactsMissing) || called != 0 || selected != 0 {
				t.Fatalf("missing %s: %d callbacks, selected %d, %v", mismatch, called, selected, err)
			}
			q.Limit = 1
			if _, _, selected, err := readPublicSource(t, h, q, 31); err != nil || selected != 1 {
				t.Fatalf("the bounded prefix looked ahead at missing facts: selected %d, %v", selected, err)
			}
		})
	}
	for i, facts := range []string{`{"person":5}`, `{"lifetime_seconds":9223372036854775808}`, `{"secrets":[5]}`} {
		t.Run("typed decode error "+strconv.Itoa(i), func(t *testing.T) {
			at := publicSourceSince.Add(time.Duration(20+i) * time.Second)
			insertPublicSource(t, h, at, sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{}`, facts: &facts})
			q := PublicEventQuery{Since: at, Until: at.Add(time.Second), Limit: 1}
			selected, err := ReadPublicEvents(t.Context(), h.st, q, func(p *PublicEvent) (bool, error) {
				buf := bytes.Repeat([]byte{0xff}, 4096)
				n, done, err := p.Window(t.Context(), buf)
				var failure *audit.ProjectionError
				if !errors.As(err, &failure) || failure.Code != "facts" || n != 0 || done || !bytes.Equal(buf, make([]byte, len(buf))) {
					t.Fatalf("native typed-facts failure: %d bytes, done %t, %v", n, done, err)
				}
				return false, nil // A caller cannot suppress even a non-native codec failure.
			})
			if err == nil || selected != 0 {
				t.Fatal("a native public typed-facts error became successful output")
			}
		})
	}
}

func TestPublicSourceKeepsOnePortalAcrossWindows(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	long := strings.Repeat("a judged call's reason, ", 2000)
	token := "xo" + "xb-fixture-token"
	detail, err := json.Marshal(map[string]any{"calls": []any{map[string]any{"key": "k1", "reason": long + token}, nil},
		"reason": long + token + long, "piece": strings.Repeat("w", audit.MaxProjectionPayloadBytes+10)})
	if err != nil {
		t.Fatal(err)
	}
	first := insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "request.judged", actor: "judge:test", detail: string(detail), facts: new(`{}`)})
	second := insertPublicSource(t, h, publicSourceSince.Add(time.Second), sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(detail), facts: new(`{}`)})
	wantFirst, wantSecond := expectedPublicSource(t, h, first), expectedPublicSource(t, h, second)
	probes := h.probeFills(publicEventCursor)
	defer h.trace.setStart(nil)
	h.trace.reset()
	var saved *PublicEvent
	var savedSource audit.ProjectionSpanSource
	var arena []byte
	pids := map[uint32]bool{}
	q := PublicEventQuery{Since: publicSourceSince, Until: publicSourceSince.Add(3 * time.Second), Limit: 2}
	called, windows := 0, 0
	selected, err := ReadPublicEvents(t.Context(), h.st, q, func(p *PublicEvent) (bool, error) {
		called++
		if called == 2 {
			buf := bytes.Repeat([]byte{0xff}, 64)
			if n, done, err := saved.Window(t.Context(), buf); err == nil || n != 0 || done || !bytes.Equal(buf, make([]byte, len(buf))) {
				t.Fatal("the previous event read the later row through a retained source")
			}
			var spans [1]audit.ProjectionSpan
			if _, err := savedSource.ReadSpans(t.Context(), audit.SpanPosition{Segment: audit.SegmentKind}, spans[:]); err == nil {
				t.Fatal("a saved source read a later row")
			}
			buf = make([]byte, 73)
			n, done, err := p.Window(t.Context(), buf)
			if err != nil || done || n != len(buf) || !bytes.Equal(buf, wantSecond[:n]) {
				t.Fatalf("stop inside second row: %d bytes, done %t, %v", n, done, err)
			}
			windows += p.PureWindowCalls()
			return false, nil
		}
		saved, savedSource = p, &p.source
		buf := make([]byte, 32<<10)
		var out bytes.Buffer
		fills := 0
		for {
			n, done, err := p.Window(t.Context(), buf)
			if err != nil {
				return false, err
			}
			fills++
			out.Write(buf[:n])
			if done {
				break
			}
		}
		if !bytes.Equal(out.Bytes(), wantFirst) || p.PureWindowCalls() <= fills {
			t.Fatalf("%d caller windows, %d pure calls; want exact bytes and an early pure return inside a caller window", fills, p.PureWindowCalls())
		}
		windows += p.PureWindowCalls()
		// Reconstruction and classification use the same portal, not a new lookup.
		if err := p.Rewind(); err != nil {
			return false, err
		}
		var replay bytes.Buffer
		for {
			n, done, err := p.Window(t.Context(), buf)
			if err != nil {
				return false, err
			}
			replay.Write(buf[:n])
			if done {
				break
			}
		}
		if !bytes.Equal(replay.Bytes(), wantFirst) {
			t.Fatal("same-operation reconstruction changed public bytes")
		}
		arena = p.source.fill.data[:cap(p.source.fill.data)]
		// A later commit in this period cannot join this operation's materialized selection.
		insertPublicSource(t, h, publicSourceSince.Add(2*time.Second), sourceRow{kind: "legacy.kind", actor: "late", detail: `{}`, facts: new(`{}`)})
		return true, nil
	})
	if err != nil || called != 2 || selected != 2 || windows < 3 {
		t.Fatalf("operation: selected %d, callbacks %d, windows %d, %v", selected, called, windows, err)
	}
	assertPublicSourceStatements(t, h, 2, 2)
	if len(*probes) != 1 || !(*probes)[0].ended || (*probes)[0].xidAtStart || (*probes)[0].xidAtEnd ||
		(*probes)[0].idleAtStart != "30s" || (*probes)[0].idleAtEnd != "30s" || (*probes)[0].scansAtEnd-(*probes)[0].scansAtStart != 1 {
		t.Fatalf("shared public portal's lifecycle: %+v", *probes)
	}
	for _, fill := range h.trace.fills() {
		pids[fill[0].pid] = true
	}
	largest, rows := h.dataRows(pids)
	if rows == 0 || largest > maxAuditProjectionRowBytes || largest <= audit.MaxProjectionPayloadBytes {
		t.Fatalf("public relay saw %d DataRows, largest %d; want a full binary piece below 512 KiB", rows, largest)
	}
	requireProjectionWorkspaceCleared(t, arena)
	buf := bytes.Repeat([]byte{0xff}, 64)
	if _, _, err := saved.Window(t.Context(), buf); err == nil || saved.Rewind() == nil || !bytes.Equal(buf, make([]byte, len(buf))) {
		t.Fatal("a saved public projection survived its operation")
	}
	work, err := h.st.WorkPool(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := work.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var session string
	if err := conn.QueryRow(t.Context(), `select current_setting('idle_in_transaction_session_timeout')`).Scan(&session); err != nil || session != "0" {
		t.Fatalf("public transaction leaked its idle bound into the session: %q, %v", session, err)
	}
}

func TestPublicSourceErrorsPublishNoPartialWindow(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	scalar := rewindScalar()
	encoded, err := json.Marshal(scalar)
	if err != nil {
		t.Fatal(err)
	}
	id := insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded), facts: new(`{}`)})
	_, bases := h.header(id.AuditID)
	detail := bases[audit.SegmentDetail]
	q := PublicEventQuery{Since: publicSourceSince, Until: publicSourceSince.Add(time.Second), Limit: 1}
	for _, site := range []string{"header", "first span", "mid scalar", "rewind", "post rewind", "close", "commit"} {
		t.Run(site, func(t *testing.T) {
			h := h.in(t)
			position := int64(0)
			rewound := false
			var cut <-chan pgrelay.Cut
			var armErr, firstError error
			var saved *PublicEvent
			h.trace.reset()
			h.trace.setStart(func(_ context.Context, conn *pgx.Conn, sql string) {
				tracked := strings.ReplaceAll(sql, publicEventCursor, auditProjectionCursor)
				next := cursorAfter(position, tracked)
				back := moveTarget.MatchString(sql) && next == detail && position > detail+16
				fail := site == "header" && sql == "fetch absolute 1 from "+publicEventCursor ||
					site == "first span" && fetchCount.MatchString(sql) ||
					site == "mid scalar" && fetchCount.MatchString(sql) && position+1 == detail+16 ||
					site == "rewind" && back || site == "post rewind" && rewound && fetchCount.MatchString(sql) ||
					site == "close" && sql == "close "+publicEventCursor || site == "commit" && sql == "commit"
				if fail && cut == nil && armErr == nil {
					cut, armErr = h.relay.Arm(conn.PgConn().PID(), pgrelay.NextAnswer)
				}
				rewound = rewound || back
				position = next
			})
			defer h.trace.setStart(nil)
			buf := bytes.Repeat([]byte{0xff}, 16<<20)
			selected, err := ReadPublicEvents(t.Context(), h.st, q, func(p *PublicEvent) (bool, error) {
				saved = p
				n, done, err := p.Window(t.Context(), buf)
				if site == "close" || site == "commit" {
					if err != nil || !done || n == 0 {
						t.Fatalf("cleanup fixture failed before cleanup: %d, %t, %v", n, done, err)
					}
					return true, nil
				}
				firstError = err
				if err == nil || errors.Is(err, io.EOF) || n != 0 || done || !bytes.Equal(buf, make([]byte, len(buf))) {
					t.Fatalf("failed native public window: %d bytes, done %t, %v", n, done, err)
				}
				if _, _, again := p.Window(t.Context(), buf); again != firstError || p.Rewind() != firstError {
					t.Fatal("a subsequent window or rewind lost the first native error")
				}
				// Swallowing a callback's source error must still fail the whole operation.
				return false, nil
			})
			if armErr != nil || cut == nil {
				t.Fatalf("the %s native failure was not reached: %v", site, armErr)
			}
			testwait.Receive(t, "the public source's lost native answer", cut)
			if err == nil || errors.Is(err, io.EOF) || selected != 0 || firstError != nil && !errors.Is(err, firstError) {
				t.Fatalf("failed public operation: selected %d, %v; first native error %v", selected, err, firstError)
			}
			if site == "header" && saved != nil {
				t.Fatal("a failed header published a public source event")
			}
			work, poolErr := h.st.WorkPool(t.Context())
			if poolErr != nil || work.Stat().AcquiredConns() != 0 || work.Stat().TotalConns() != 0 {
				t.Fatalf("a lost public native connection survived in the work pool: %v", poolErr)
			}
			var nativeError error
			for _, fill := range h.trace.fills() {
				for _, statement := range fill {
					if statement.err != nil && nativeError == nil {
						nativeError = statement.err
					}
				}
			}
			if nativeError == nil || !errors.Is(err, nativeError) {
				t.Fatalf("returned %v instead of the failed native statement's %v", err, nativeError)
			}
		})
	}
	// A clean operation on a replacement connection still reconstructs the full public event.
	h.trace.setStart(nil)
	events, _, _, err := readPublicSource(t, h, q, 4<<20)
	if err != nil || len(events) != 1 || !bytes.Equal(events[0], expectedPublicSource(t, h, id)) {
		t.Fatalf("retry after native source failures: %d events, %v", len(events), err)
	}
}

func TestPublicSourceCancellationReleasesOperation(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{}`, facts: new(`{}`)})
	lock, err := h.admin.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	tx, err := lock.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), "lock table audit in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	watch, err := h.admin.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan error, 1)
	h.trace.reset()
	go func() {
		_, err := ReadPublicEvents(ctx, h.st, PublicEventQuery{Since: publicSourceSince, Until: publicSourceSince.Add(time.Second), Limit: 1},
			func(*PublicEvent) (bool, error) {
				return false, errors.New("a locked source must not publish an event")
			})
		returned <- err
	}()
	pid := waitingBehind(t, watch.Conn(), lock.Conn().PgConn().PID(), "%"+publicEventCursor+"%")
	cancelled := time.Now()
	cancel()
	err = testwait.Receive(t, "the cancelled locked public source", returned)
	var pgErr *pgconn.PgError
	if !errors.Is(err, context.Canceled) || !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("cancelled public source: %v; want native cancellation and context.Canceled", err)
	}
	if time.Since(cancelled) > pgmigrate.LockTimeout {
		t.Fatal("public native cancellation exceeded the shared cleanup bound")
	}
	fills := h.trace.fills()
	if len(fills) != 1 || fills[0][len(fills[0])-1].sql != "rollback" || fills[0][len(fills[0])-1].err != nil {
		t.Fatalf("public cancellation did not confirm ROLLBACK: %+v", fills)
	}
	work, err := h.st.WorkPool(t.Context())
	if err != nil || work.Stat().AcquiredConns() != 0 || work.Stat().TotalConns() != 1 || h.backendState(pid) != "idle" {
		t.Fatalf("confirmed public rollback did not release and retain an idle backend: %v", err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, count, err := readPublicSource(t, h, PublicEventQuery{Since: publicSourceSince, Until: publicSourceSince.Add(time.Second), Limit: 1}, 64); err != nil || count != 1 {
		t.Fatalf("public source after confirmed rollback: selected %d, %v", count, err)
	}
}

func TestPublicSourceKeepsSubmicrosecondPeriodBounds(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	for i := range 3 {
		insertPublicSource(t, h, publicSourceSince.Add(time.Duration(i)*time.Microsecond), sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{}`, facts: new(`{}`)})
	}
	for _, bounds := range [][2]time.Duration{{200, 1800}, {800, 900}, {-200, 1200}, {1001, 2999}} {
		q := PublicEventQuery{Since: publicSourceSince.Add(bounds[0]), Until: publicSourceSince.Add(bounds[1]), Limit: 10}
		_, ids, _, err := readPublicSource(t, h, q, 64)
		if err != nil {
			t.Fatal(err)
		}
		legacy, err := ReadGrantLog(t.Context(), h.admin, GrantLogQuery{Since: q.Since, Until: q.Until, Limit: 10})
		if err != nil || len(ids) != len(legacy) {
			t.Fatalf("sub-microsecond bounds %v: public %d, existing reader %d, %v", bounds, len(ids), len(legacy), err)
		}
		for i, id := range ids {
			if id.AuditID != legacy[i].ID {
				t.Fatalf("sub-microsecond bounds %v changed half-open filtering", bounds)
			}
		}
	}
}

func TestPublicSourceChecksNativeProvenance(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	id := insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{"x":true}`})
	frozen := publicSourceSince.Add(-time.Hour)
	mustExec(t, h.admin.Pool, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
		values ($1, $2, $3, '{}'::jsonb, $4)`, uuid.UUID(id.SourceGeneration), id.AuditID, id.At, frozen)
	q := PublicEventQuery{Since: publicSourceSince, Until: publicSourceSince.Add(time.Second), Limit: 1}
	_, err := ReadPublicEvents(t.Context(), h.st, q, func(p *PublicEvent) (bool, error) {
		f := p.source.fill
		var raw [][]byte
		if _, err := f.fetchRaw("fetch absolute 1 from "+publicEventCursor, func(_ int, values [][]byte) error {
			raw = make([][]byte, len(values))
			for i, value := range values {
				if value != nil {
					raw[i] = append([]byte{}, value...)
				}
			}
			return nil
		}); err != nil {
			return false, err
		}
		f.position = 1
		if _, err := decodePublicEventHeader(raw, 1); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"identity", "count", "count overflow", "header coordinates", "frozen width", "frozen infinity", "missing flag"} {
			t.Run(field, func(t *testing.T) {
				bad := append([][]byte(nil), raw...)
				switch field {
				case "identity":
					bad[0] = nil
				case "count":
					bad[14] = make([]byte, 8)
				case "count overflow":
					bad[14] = []byte{0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
				case "header coordinates":
					bad[5] = make([]byte, 8)
				case "frozen width":
					bad[auditProjectionColumns] = []byte{1}
				case "frozen infinity":
					bad[auditProjectionColumns] = []byte{0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
				case "missing flag":
					bad[auditProjectionColumns+1] = []byte{2}
				}
				if _, err := decodePublicEventHeader(bad, 1); err == nil {
					t.Fatal("accepted corrupt metadata copied from a real native public header")
				}
			})
		}
		for _, mutation := range []string{"changed freeze time", "absent freeze time", "missing facts"} {
			bad := append([][]byte(nil), raw...)
			if mutation == "changed freeze time" {
				bad[auditProjectionColumns] = make([]byte, 8)
				binary.BigEndian.PutUint64(bad[auditProjectionColumns], uint64(frozen.Add(time.Microsecond).UnixMicro()-postgresEpochMicros))
			} else if mutation == "absent freeze time" {
				bad[auditProjectionColumns] = nil
			} else {
				bad[auditProjectionColumns+1] = []byte{1}
			}
			if err := p.header.checkProvenance(bad); err == nil {
				t.Fatalf("accepted %s on a public span", mutation)
			}
		}
		var spans [auditProjectionFetchRows]audit.ProjectionSpan
		at := audit.SpanPosition{Segment: audit.SegmentDetail}
		n, err := p.source.ReadSpans(t.Context(), at, spans[:])
		if err != nil || n == 0 {
			t.Fatalf("read actual native public spans: %d, %v", n, err)
		}
		sent := f.sent
		if again, err := p.source.ReadSpans(t.Context(), at, spans[:]); err != nil || again != n || f.sent != sent {
			t.Fatalf("last-FETCH public reread sent another statement: %d spans, %v, statements %d -> %d", again, err, sent, f.sent)
		}
		for _, span := range spans[:n] {
			if len(span.Data) != cap(span.Data) || len(span.Data) > audit.MaxProjectionPayloadBytes {
				t.Fatal("a public source's borrowed payload exceeds its lifetime arena bounds")
			}
		}
		buf := make([]byte, 4096)
		_, done, err := p.Window(t.Context(), buf)
		if err != nil {
			return false, err
		}
		if !done {
			return false, errors.New("the bounded metadata fixture did not finish")
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPublicSourceRejectsInvalidQueriesAndSkippedEvents(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{-1, 0, MaxGrantLogPage + 1} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			// A nil Store proves rejection before acquiring a connection.
			_, err := ReadPublicEvents(t.Context(), nil, PublicEventQuery{Since: publicSourceSince, Until: publicSourceSince.Add(time.Second), Limit: limit},
				func(*PublicEvent) (bool, error) { t.Fatal("invalid query reached callback"); return false, nil })
			if !errors.Is(err, ErrGrantLogLimit) {
				t.Fatalf("invalid effective limit %d: %v", limit, err)
			}
		})
	}
	h := newProjectionHarness(t)
	insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{}`, facts: new(`{}`)})
	q := PublicEventQuery{Since: publicSourceSince, Until: publicSourceSince.Add(time.Second), Limit: 1}
	selected, err := ReadPublicEvents(t.Context(), h.st, q, func(*PublicEvent) (bool, error) { return true, nil })
	if err == nil || selected != 0 {
		t.Fatal("the public source silently advanced past an unread event")
	}
	callbackError := errors.New("fixture callback failed")
	selected, err = ReadPublicEvents(t.Context(), h.st, q, func(*PublicEvent) (bool, error) { return false, callbackError })
	if !errors.Is(err, callbackError) || selected != 0 {
		t.Fatal("the public source did not preserve its callback's error")
	}
	func() {
		defer func() {
			if recovered := recover(); recovered != "fixture panic" {
				t.Fatalf("the callback panic was not propagated: %v", recovered)
			}
		}()
		_, _ = ReadPublicEvents(t.Context(), h.st, q, func(*PublicEvent) (bool, error) { panic("fixture panic") })
	}()
	work, poolErr := h.st.WorkPool(t.Context())
	if poolErr != nil || work.Stat().AcquiredConns() != 0 {
		t.Fatalf("callback failure or panic retained a native public operation: %v", poolErr)
	}
	for _, fill := range h.trace.fills() {
		last := fill[len(fill)-1]
		if last.sql != "rollback" || last.err != nil || h.backendState(last.pid) != "idle" {
			t.Fatalf("an early callback exit did not confirm a rollback and idle session: %+v", last)
		}
	}
}
