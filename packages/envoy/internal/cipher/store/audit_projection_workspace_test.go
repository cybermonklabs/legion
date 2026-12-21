package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireProjectionWorkspaceCleared(t *testing.T, data []byte) {
	t.Helper()
	for i, b := range data[:cap(data)] {
		if b != 0 {
			t.Fatalf("projection workspace retains a byte at offset %d of capacity %d", i, cap(data))
		}
	}
}

// A projection retains one cleared arena, not a new allocation for every caller fill.
// A fill that emits only the envelope allocates none, and a tiny row needs no full-size arena.
func TestProjectionReusesClearedWorkspaceBetweenFills(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	tiny := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `"tiny"`})
	_, _, small := h.read(tiny, audit.Redactor{}, 0, 0, 4096)
	if cap(small.data) == 0 || cap(small.data) >= audit.MaxProjectionPayloadBytes {
		t.Fatalf("a tiny row retained capacity %d; want a lazily allocated small workspace", cap(small.data))
	}
	requireProjectionWorkspaceCleared(t, small.data)

	text := strings.Repeat("w", 2*audit.MaxProjectionPayloadBytes+17)
	encoded, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded)})
	columns := h.storedColumns(identity.AuditID)
	want := expectedRow(t, identity, columns, encoded, nil)
	p, err := NewAuditProjection(h.st, audit.ProjectionVersion1, identity, audit.Redactor{})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 100<<10)
	var got bytes.Buffer
	n, done, err := p.Window(t.Context(), buf[:1])
	if err != nil || done || n != 1 || p.data != nil {
		t.Fatalf("envelope-only fill: %d bytes, done %t, capacity %d, %v", n, done, cap(p.data), err)
	}
	got.Write(buf[:n])
	var arena []byte
	fills := 0
	work, err := h.st.WorkPool(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for !done {
		n, done, err = p.Window(t.Context(), buf)
		if err != nil {
			t.Fatal(err)
		}
		got.Write(buf[:n])
		if len(p.data) != 0 || cap(p.data) == 0 || cap(p.data) > maxAuditProjectionWindowBytes {
			t.Fatalf("fill returned workspace length %d, capacity %d", len(p.data), cap(p.data))
		}
		requireProjectionWorkspaceCleared(t, p.data)
		if arena == nil {
			arena = p.data[:cap(p.data)]
		} else if cap(p.data) != len(arena) || &p.data[:cap(p.data)][0] != &arena[0] {
			t.Fatal("a later fill replaced the sufficient workspace instead of reusing it")
		}
		if p.source.fill != nil || work.Stat().AcquiredConns() != 0 {
			t.Fatal("a returned fill retains its source operation or work connection")
		}
		fills++
	}
	if fills < 2 || !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("%d payload fills reconstructed %d bytes; want all %d independent bytes across fills", fills, got.Len(), len(want))
	}
}

// Growth must preserve earlier spans while clearing the discarded backing array's spare bytes.
// The last FETCH is smaller than the earlier one, on both success and a continuity failure.
func TestProjectionFillClearsCurrentAndDiscardedWorkspaces(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	text := strings.Repeat("a", audit.MaxProjectionPayloadBytes) + strings.Repeat("b", 17)
	encoded, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded)})
	for _, malformed := range []bool{false, true} {
		name := "smaller terminal batch"
		if malformed {
			name = "smaller failing batch"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			work, err := h.st.WorkPool(ctx)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := work.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			f := watchFill(ctx, conn, identity, 0)
			ended := false
			defer func() {
				if !ended {
					_ = f.end(context.Background(), false)
				}
			}()
			if err := f.open(); err != nil {
				t.Fatal(err)
			}
			old := bytes.Repeat([]byte{0xff}, audit.MaxProjectionPayloadBytes+8)
			f.data = old[:0]
			f.window[len(f.window)-1].Data = []byte("stale entry")
			var spans [auditProjectionFetchRows]audit.ProjectionSpan
			n, err := f.readSpans(ctx, audit.SpanPosition{Segment: audit.SegmentDetail}, spans[:])
			if err != nil || n != 4 {
				t.Fatalf("detail FETCH: %d spans, %v; want descriptor, two pieces and end", n, err)
			}
			if !bytes.Equal(spans[1].Data, []byte(text[:audit.MaxProjectionPayloadBytes])) ||
				!bytes.Equal(spans[2].Data, []byte(text[audit.MaxProjectionPayloadBytes:])) {
				t.Fatal("growth lost an earlier or later payload of the same FETCH")
			}
			for _, span := range spans[:n] {
				if len(span.Data) != cap(span.Data) {
					t.Fatal("a borrowed payload exposes spare arena capacity")
				}
			}
			for _, span := range f.window[n:] {
				if span.Data != nil {
					t.Fatal("a stale window entry retains a payload after a shorter FETCH")
				}
			}
			requireProjectionWorkspaceCleared(t, old)
			arena := f.data[:cap(f.data)]
			if len(arena) > maxAuditProjectionWindowBytes || len(arena) <= len(old) {
				t.Fatalf("growth retained capacity %d after %d; want bounded growth", len(arena), len(old))
			}

			if malformed {
				// The actual actor has three spans. Claiming four makes the FETCH fail on
				// the following segment, after copying the actor's smaller payload.
				f.counts[audit.SegmentActor]++
			}
			n, err = f.readSpans(ctx, audit.SpanPosition{Segment: audit.SegmentActor}, spans[:])
			if malformed && (err == nil || n != 0) || !malformed && (err != nil || n != 3) {
				t.Fatalf("smaller FETCH: %d spans, %v; malformed %t", n, err, malformed)
			}
			if len(f.data) != len("broker:test") || arena[audit.MaxProjectionPayloadBytes] != 'b' {
				t.Fatal("the smaller final batch did not leave the earlier batch's high-water bytes to clear")
			}
			cleanupStatements := 0
			h.trace.setStart(func(_ context.Context, _ *pgx.Conn, sql string) {
				if sql == "close "+auditProjectionCursor || sql == "commit" || sql == "rollback" {
					cleanupStatements++
					requireProjectionWorkspaceCleared(t, old)
					requireProjectionWorkspaceCleared(t, arena)
					if len(f.data) != 0 || f.windowSpans != 0 {
						t.Error("native cleanup started before the payload workspace was released")
					}
					for _, span := range f.window {
						if span.Data != nil {
							t.Error("native cleanup started with a borrowed window payload")
						}
					}
				}
			})
			defer h.trace.setStart(nil)
			err = f.end(ctx, !malformed)
			ended = true
			if err != nil {
				t.Fatal(err)
			}
			if cleanupStatements == 0 || cap(f.data) != len(arena) || work.Stat().AcquiredConns() != 0 {
				t.Fatal("end did not retain the cleared arena and release its native operation")
			}
			requireProjectionWorkspaceCleared(t, f.data)
		})
	}
}

// Fail after a large payload was copied, then require the cleared arena back on the projection.
// Lost CLOSE and COMMIT answers exercise cleanup errors, not just source failures.
func TestProjectionReturnsClearedWorkspaceAfterFailures(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	encoded, err := json.Marshal(strings.Repeat("w", audit.MaxProjectionPayloadBytes+17))
	if err != nil {
		t.Fatal(err)
	}
	identity := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded)})
	for _, site := range []string{"source", "cancel", "close", "commit"} {
		t.Run(site, func(t *testing.T) {
			p, err := NewAuditProjection(h.st, audit.ProjectionVersion1, identity, audit.Redactor{})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var arena []byte
			var cut <-chan pgrelay.Cut
			var armErr error
			h.trace.setStart(func(_ context.Context, conn *pgx.Conn, sql string) {
				f := p.source.fill
				if arena == nil && f != nil && f.windowAt.Segment == audit.SegmentDetail &&
					strings.HasPrefix(sql, "fetch forward ") && cap(f.data) > audit.MaxProjectionPayloadBytes {
					arena = f.data[:cap(f.data)]
					if p.data != nil {
						t.Error("projection and fill both own the active workspace")
					}
					if site == "cancel" {
						cancel()
					}
				}
				if arena == nil || cut != nil || armErr != nil || site == "cancel" {
					return
				}
				if site == "source" && strings.HasPrefix(sql, "fetch forward ") ||
					site == "close" && sql == "close "+auditProjectionCursor || site == "commit" && sql == "commit" {
					if site != "source" {
						requireProjectionWorkspaceCleared(t, arena)
					}
					cut, armErr = h.relay.Arm(conn.PgConn().PID(), pgrelay.NextAnswer)
				}
			})
			defer h.trace.setStart(nil)
			buf := bytes.Repeat([]byte{0xff}, 1<<20)
			n, done, err := p.Window(ctx, buf)
			if arena == nil || armErr != nil || site != "cancel" && cut == nil {
				t.Fatalf("failure site %s was not reached after the payload: %v", site, armErr)
			}
			if cut != nil {
				testwait.Receive(t, "the lost native answer", cut)
			}
			if err == nil || n != 0 || done || site == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("failed fill returned %d bytes, done %t, %v", n, done, err)
			}
			if len(p.data) != 0 || cap(p.data) != len(arena) || &p.data[:cap(p.data)][0] != &arena[0] || p.source.fill != nil {
				t.Fatal("failed fill did not return its workspace and release its source")
			}
			requireProjectionWorkspaceCleared(t, p.data)
			requireProjectionWorkspaceCleared(t, buf)
			work, workErr := h.st.WorkPool(t.Context())
			if workErr != nil || work.Stat().AcquiredConns() != 0 {
				t.Fatalf("failed fill retained a work connection: %v", workErr)
			}
		})
	}
}
