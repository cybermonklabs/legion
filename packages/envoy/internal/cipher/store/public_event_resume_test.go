package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/testwait"
)

func publicReplayPrefix(t *testing.T, p *PublicEvent, offset, chunk int) []byte {
	t.Helper()
	var out bytes.Buffer
	buf := make([]byte, chunk)
	for out.Len() < offset {
		n, done, err := p.Window(t.Context(), buf[:min(len(buf), offset-out.Len())])
		if err != nil || done || n == 0 {
			t.Fatalf("prefix at %d/%d: %d bytes, done %t, %v", out.Len(), offset, n, done, err)
		}
		out.Write(buf[:n])
	}
	return out.Bytes()
}

func publicReplayTail(t *testing.T, p *PublicEvent, chunk int) []byte {
	t.Helper()
	var out bytes.Buffer
	buf := make([]byte, chunk)
	for {
		n, done, err := p.Window(t.Context(), buf)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(buf[:n])
		if done {
			return out.Bytes()
		}
	}
}

func publicReplayCheckpoint(t *testing.T, h *projectionHarness, c audit.PublicCursor, offset, chunk int) audit.PublicResume {
	t.Helper()
	var checkpoint audit.PublicResume
	_, err := ReadPublicCursor(t.Context(), h.st, c, 1, func(p *PublicEvent) (bool, error) {
		publicReplayPrefix(t, p, offset, chunk)
		var err error
		checkpoint, err = p.Checkpoint(t.Context(), int64((offset-1)/int(audit.PublicPartBytes)+1))
		return false, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return checkpoint
}

func TestPublicReplayReconstructsNativePositions(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	token := "xo" + "xb-fixture-token"
	facts, _ := json.Marshal(map[string]any{"reason": strings.Repeat("facts <雪> ", 200) + token, "secrets": []any{nil, map[string]string{"name": "A", "decision": "approval"}}})
	detail, _ := json.Marshal(map[string]any{"command": []any{"git", "a<雪>" + token, nil},
		"reason": strings.Repeat("safe raw text, ", 340000) + token})
	for _, backfill := range []bool{false, true} {
		t.Run(strconv.FormatBool(backfill), func(t *testing.T) {
			h := h.in(t)
			at := publicSourceSince
			if backfill {
				at = at.Add(time.Second)
			}
			row := sourceRow{kind: "grant.used", actor: "broker:test", detail: string(detail), facts: new(string(facts))}
			if backfill {
				row.facts = nil
			}
			id := insertPublicSource(t, h, at, row)
			if backfill {
				mustExec(t, h.admin.Pool, `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
					values ($1, $2, $3, $4::text::jsonb, $5)`, uuid.UUID(id.SourceGeneration), id.AuditID, id.At, string(facts), at.Add(-time.Hour))
			}
			want := expectedPublicSource(t, h, id)
			c := audit.PublicCursor{Since: at.Add(999 * time.Nanosecond), Until: at.Add(time.Second + 123*time.Nanosecond), PublicVersion: audit.PublicEventVersion1}
			// Facts, the special command branch, a redaction marker and a later native FETCH.
			cuts := []int{bytes.Index(want, []byte("facts ")) + 9, bytes.Index(want, []byte(`"command":[`)) + 19,
				bytes.Index(want, []byte("[redacted]")) + 3, len(want) - 300000}
			for _, offset := range cuts {
				if offset <= 0 || offset >= len(want) {
					t.Fatal("fixture lacks its checkpoint site")
				}
				r := publicReplayCheckpoint(t, h, c, offset, 113)
				if r.ByteOffset != int64(offset) || r.Position.OutputOffset != int64(offset) {
					t.Fatal("checkpoint lost output progress")
				}
				if offset == cuts[0] && (r.Position.Segment != audit.SegmentFacts || r.Position.Ordinal == 0 || r.Position.ScalarOffset == 0) {
					t.Fatal("facts progress used the outer facts walker instead of its actual scalar")
				}
				if offset == cuts[1] && (r.Position.Segment != audit.SegmentDetail || r.Position.Ordinal == 0 || r.Position.ScalarOffset == 0) {
					t.Fatal("command progress used a stale ordinary-scalar position")
				}
				c.Unfinished = &r
				text, err := audit.EncodePublicCursor(c)
				if err != nil {
					t.Fatal(err)
				}
				bound, err := audit.DecodePublicCursor(text, c.Since, c.Until)
				if err != nil {
					t.Fatal(err)
				}
				var previous []byte
				for _, chunk := range []int{997, 32 << 10} {
					probes := h.probeFills(publicEventCursor)
					h.trace.reset()
					var tail, arena []byte
					var saved *PublicEvent
					selected, err := ReadPublicCursor(t.Context(), h.st, bound, MaxGrantLogPage, func(p *PublicEvent) (bool, error) {
						saved = p
						// A second checkpoint must neither consume nor duplicate the lookahead byte.
						again, err := p.Checkpoint(t.Context(), r.NextPart)
						if err != nil || again != r {
							t.Fatalf("replayed checkpoint: %+v, %v", again, err)
						}
						tail = publicReplayTail(t, p, chunk)
						arena = p.source.fill.data[:cap(p.source.fill.data)]
						return true, nil
					})
					h.trace.setStart(nil)
					if err != nil || selected != 1 || !bytes.Equal(tail, want[offset:]) || previous != nil && !bytes.Equal(tail, previous) {
						t.Fatalf("offset %d chunk %d: selected %d, %v; retry/tail bytes differ", offset, chunk, selected, err)
					}
					previous = tail
					assertPublicSourceStatements(t, h, 1, 1)
					if len(*probes) != 1 || !(*probes)[0].ended || (*probes)[0].scansAtEnd-(*probes)[0].scansAtStart != 1 ||
						(*probes)[0].xidAtStart || (*probes)[0].xidAtEnd || (*probes)[0].idleAtStart != "30s" {
						t.Fatalf("resume did not retain the native operation's one selection/lifecycle: %+v", *probes)
					}
					requireProjectionWorkspaceCleared(t, arena)
					work, err := h.st.WorkPool(t.Context())
					if err != nil || work.Stat().AcquiredConns() != 0 || saved.projection != nil || saved.pending || saved.Resume(t.Context(), c.PublicVersion, r) == nil {
						t.Fatal("resume retained a source, tentative byte or work connection past the callback")
					}
				}
				c.Unfinished = nil
			}
		})
	}
}

func TestPublicReplayRejectsForgedPositionsAndCompletion(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	id := insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "grant.used", actor: "broker:test", detail: `{"command":["a<雪>","b"],"reason":"text"}`, facts: new(`{"reason":"frozen facts"}`)})
	want := expectedPublicSource(t, h, id)
	c := audit.PublicCursor{Since: id.At, Until: id.At.Add(time.Second), PublicVersion: audit.PublicEventVersion1}
	r := publicReplayCheckpoint(t, h, c, bytes.Index(want, []byte("frozen"))+3, 7)
	for _, name := range []string{"segment", "ordinal", "scalar", "output", "byte", "zero part", "completed", "past end", "identity", "generation", "time", "version"} {
		t.Run(name, func(t *testing.T) {
			bad, version := r, c.PublicVersion
			switch name {
			case "segment":
				bad.Position.Segment = audit.SegmentActor
			case "ordinal":
				bad.Position.Ordinal++
			case "scalar":
				bad.Position.ScalarOffset++
			case "output":
				bad.Position.OutputOffset++
			case "byte":
				bad.ByteOffset++
				bad.Position.OutputOffset++
			case "zero part":
				bad.NextPart = 0
			case "completed":
				bad.ByteOffset = int64(len(want))
				bad.Position.OutputOffset = bad.ByteOffset
			case "past end":
				bad.ByteOffset = int64(len(want) + 1)
				bad.Position.OutputOffset = bad.ByteOffset
			case "identity":
				bad.Identity.AuditID++
			case "generation":
				bad.Identity.SourceGeneration[0] ^= 1
			case "time":
				bad.Identity.At = bad.Identity.At.Add(time.Microsecond)
			case "version":
				version++
			}
			var first error
			selected, err := ReadPublicEvents(t.Context(), h.st, PublicEventQuery{Since: c.Since, Until: c.Until, Limit: 1, Unfinished: &id}, func(p *PublicEvent) (bool, error) {
				first = p.Resume(t.Context(), version, bad)
				var unsupported *audit.PublicVersionError
				if name == "version" {
					if !errors.As(first, &unsupported) {
						t.Fatal("wrong recipe outcome")
					}
				} else if !errors.Is(first, audit.ErrPublicCursorInvalid) {
					t.Fatalf("forgery: %v", first)
				}
				buf := bytes.Repeat([]byte{0xff}, 41)
				n, done, again := p.Window(t.Context(), buf)
				if n != 0 || done || again != first || !bytes.Equal(buf, make([]byte, len(buf))) || p.Rewind() != first || p.pending || p.projection != nil {
					t.Fatal("failed replay left usable output, state or advance")
				}
				return false, nil // Cannot swallow replay invalidity into success.
			})
			if selected != 0 || !errors.Is(err, first) {
				t.Fatalf("swallowed replay failure: %d, %v", selected, err)
			}
		})
	}
	// Exact-event selection also binds generation/time/id before replay or callback.
	for _, name := range []string{"generation", "time", "id"} {
		bad := r
		switch name {
		case "generation":
			bad.Identity.SourceGeneration[0] ^= 1
		case "time":
			bad.Identity.At = bad.Identity.At.Add(time.Microsecond)
		case "id":
			bad.Identity.AuditID += 1000
		}
		c.Unfinished = &bad
		selected, err := ReadPublicCursor(t.Context(), h.st, c, 1, func(*PublicEvent) (bool, error) { t.Fatal("wrong exact identity reached fill"); return false, nil })
		if selected != 0 || !errors.Is(err, audit.ErrPublicCursorInvalid) {
			t.Fatalf("wrong %s exact lookup: %d, %v", name, selected, err)
		}
	}
	c.Unfinished = nil
	_, err := ReadPublicCursor(t.Context(), h.st, c, 1, func(p *PublicEvent) (bool, error) {
		publicReplayTail(t, p, 11)
		checkpoint, err := p.Checkpoint(t.Context(), 1)
		if !errors.Is(err, audit.ErrPublicCursorInvalid) || checkpoint != (audit.PublicResume{}) {
			t.Fatal("completed event accepted as unfinished")
		}
		return false, nil
	})
	if !errors.Is(err, audit.ErrPublicCursorInvalid) {
		t.Fatal("completed checkpoint failure was swallowed")
	}
}

func TestPublicReplayNativeErrorsRemainSourceFailures(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	for index, candidate := range []string{
		"-----BEGIN " + "PRIVATE KEY-----\n" + strings.Repeat("A ", 2400000),
		"xo" + "xb-" + strings.Repeat("a", 4800000),
		rewindScalar(),
	} {
		raw, _ := json.Marshal("safe prefix " + candidate)
		id := insertPublicSource(t, h, publicSourceSince.Add(time.Duration(index)*time.Second), sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(raw), facts: new(`{}`)})
		want := expectedPublicSource(t, h, id)
		c := audit.PublicCursor{Since: id.At, Until: id.At.Add(time.Second), PublicVersion: audit.PublicEventVersion1}
		r := publicReplayCheckpoint(t, h, c, bytes.Index(want, []byte("[redacted]"))+3, 17)
		_, bases := h.header(id.AuditID)
		detail := bases[audit.SegmentDetail]
		sites := []string{"replay first fetch", "replay candidate boundary", "fill candidate boundary", "close", "commit"}
		if index == 2 {
			sites = append(sites, "replay rewind", "replay post rewind")
		}
		for _, site := range sites {
			t.Run(strconv.Itoa(index)+"/"+site, func(t *testing.T) {
				h := h.in(t)
				bound := c
				bound.Unfinished = &r
				if site == "fill candidate boundary" {
					before := publicReplayCheckpoint(t, h, c, 20, 7)
					bound.Unfinished = &before
				}
				if site == "replay rewind" || site == "replay post rewind" {
					afterMarker := publicReplayCheckpoint(t, h, c, bytes.Index(want, []byte("[redacted]"))+32, 17)
					bound.Unfinished = &afterMarker
				}
				position := int64(0)
				rewound := false
				var cut <-chan pgrelay.Cut
				var armErr, first error
				var arena []byte
				h.trace.reset()
				h.trace.setStart(func(_ context.Context, conn *pgx.Conn, sql string) {
					tracked := strings.ReplaceAll(sql, publicEventCursor, auditProjectionCursor)
					next := cursorAfter(position, tracked)
					back := moveTarget.MatchString(sql) && next == detail && position > detail+16
					fail := site == "replay first fetch" && fetchCount.MatchString(sql) ||
						(site == "replay candidate boundary" || site == "fill candidate boundary") && fetchCount.MatchString(sql) && position+1 >= detail+16 ||
						site == "close" && sql == "close "+publicEventCursor || site == "commit" && sql == "commit" ||
						site == "replay rewind" && back || site == "replay post rewind" && rewound && fetchCount.MatchString(sql)
					if fail && cut == nil && armErr == nil {
						cut, armErr = h.relay.Arm(conn.PgConn().PID(), pgrelay.NextAnswer)
					}
					rewound = rewound || back
					position = next
				})
				defer h.trace.setStart(nil)
				selected, err := ReadPublicEvents(t.Context(), h.st, PublicEventQuery{Since: c.Since, Until: c.Until, Limit: 1, Unfinished: &id}, func(p *PublicEvent) (bool, error) {
					first = p.Resume(t.Context(), bound.PublicVersion, *bound.Unfinished)
					if site == "close" || site == "commit" {
						if first != nil {
							return false, first
						}
						publicReplayTail(t, p, 4096)
						arena = p.source.fill.data[:cap(p.source.fill.data)]
						return true, nil
					}
					if site == "fill candidate boundary" {
						if first != nil {
							t.Fatal("fill error occurred during header replay")
						}
						buf := bytes.Repeat([]byte{0xff}, 4096)
						n, done, err := p.Window(t.Context(), buf)
						first = err
						if n != 0 || done || !bytes.Equal(buf, make([]byte, len(buf))) {
							t.Fatal("failed fill published a partial window")
						}
					}
					if first == nil || errors.Is(first, io.EOF) || errors.Is(first, audit.ErrPublicCursorInvalid) || first != p.source.fill.err {
						t.Fatalf("native candidate failure was relabeled: %v", first)
					}
					arena = p.source.fill.data[:cap(p.source.fill.data)]
					buf := bytes.Repeat([]byte{0xff}, 17)
					if n, done, again := p.Window(t.Context(), buf); n != 0 || done || again != first || !bytes.Equal(buf, make([]byte, len(buf))) || p.Rewind() != first {
						t.Fatal("source failure became EOF or usable replay")
					}
					return false, nil
				})
				if armErr != nil || cut == nil {
					t.Fatalf("native site not reached: %v", armErr)
				}
				testwait.Receive(t, "lost public replay native answer", cut)
				if err == nil || selected != 0 || first != nil && !errors.Is(err, first) || errors.Is(err, io.EOF) {
					t.Fatalf("source failure advanced: %d, %v", selected, err)
				}
				var native error
				for _, fill := range h.trace.fills() {
					for _, statement := range fill {
						if native == nil && statement.err != nil {
							native = statement.err
						}
					}
				}
				if native == nil || !errors.Is(err, native) || errors.Is(err, audit.ErrPublicCursorInvalid) {
					t.Fatalf("replay did not preserve its first native statement error: %v, native %v", err, native)
				}
				requireProjectionWorkspaceCleared(t, arena)
				work, poolErr := h.st.WorkPool(t.Context())
				if poolErr != nil || work.Stat().AcquiredConns() != 0 || work.Stat().TotalConns() != 0 {
					t.Fatal("failed replay retained its native connection")
				}
			})
		}
		// Replacement operations reconstruct exactly the same bytes after every failure.
		h.trace.setStart(nil)
		c.Unfinished = &r
		var tail []byte
		_, err := ReadPublicCursor(t.Context(), h.st, c, 1, func(p *PublicEvent) (bool, error) { tail = publicReplayTail(t, p, 8191); return true, nil })
		if err != nil || !bytes.Equal(tail, want[r.ByteOffset:]) {
			t.Fatalf("retry bytes after source errors: %v", err)
		}
	}
}

func TestPublicReplayKeepsClassificationInTheSelectedPortal(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	id := insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "grant.used", actor: "broker:test",
		detail: `{"command":["a<雪>","two"],"reason":"some text"}`, facts: new(`{"reason":"facts","secrets":[null]}`)})
	want := expectedPublicSource(t, h, id)
	c := audit.PublicCursor{Since: id.At, Until: id.At.Add(time.Second), PublicVersion: audit.PublicEventVersion1}
	for _, offset := range []int{1, bytes.Index(want, []byte(`"command":[`)) + 13, len(want) - 1} {
		r := publicReplayCheckpoint(t, h, c, offset, 3)
		probes := h.probeFills(publicEventCursor)
		h.trace.reset()
		selected, err := ReadPublicCursor(t.Context(), h.st, c, 1, func(p *PublicEvent) (bool, error) {
			// Classification exhausts this same public recipe before reconstruction.
			if got := publicReplayTail(t, p, 19); !bytes.Equal(got, want) {
				t.Fatal("classification did not use the actual public bytes")
			}
			if err := p.Resume(t.Context(), c.PublicVersion, r); err != nil {
				return false, err
			}
			if got := publicReplayTail(t, p, 1); !bytes.Equal(got, want[offset:]) {
				t.Fatal("same-portal reconstruction lost its last-byte lookahead or changed the recipe")
			}
			return true, nil
		})
		h.trace.setStart(nil)
		if err != nil || selected != 1 || len(*probes) != 1 || (*probes)[0].scansAtEnd-(*probes)[0].scansAtStart != 1 {
			t.Fatalf("classification/replay selected again: %d, %v, %+v", selected, err, *probes)
		}
		assertPublicSourceStatements(t, h, 1, 1)
	}
}

func TestPublicCursorTraversesCompletedAndUnfinishedStates(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	first := insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "legacy.kind", actor: "first", detail: `{}`, facts: new(`{}`)})
	second := insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "grant.used", actor: "second",
		detail: `{"command":["one","two"],"reason":"retained"}`, facts: new(`{"reason":"frozen"}`)})
	third := insertPublicSource(t, h, publicSourceSince.Add(time.Second), sourceRow{kind: "legacy.kind", actor: "third", detail: `null`, facts: new(`{}`)})
	c := audit.PublicCursor{Since: publicSourceSince, Until: publicSourceSince.Add(2 * time.Second), PublicVersion: audit.PublicEventVersion1}
	for _, id := range []audit.ProjectionIdentity{first, second, third} {
		want := expectedPublicSource(t, h, id)
		var prefix, tail []byte
		var resume audit.PublicResume
		selected, err := ReadPublicCursor(t.Context(), h.st, c, 1, func(p *PublicEvent) (bool, error) {
			if !sameIdentity(p.Identity(), id) {
				t.Fatal("cursor did not retain (at,id) order")
			}
			if id.AuditID == second.AuditID {
				prefix = publicReplayPrefix(t, p, 31, 7)
				var err error
				// These 31 bytes may come from two variable-sized nonempty parts.
				resume, err = p.Checkpoint(t.Context(), 2)
				return false, err
			}
			tail = publicReplayTail(t, p, 17)
			return true, nil
		})
		if err != nil || selected != 1 {
			t.Fatalf("state traversal: %d, %v", selected, err)
		}
		if id.AuditID == second.AuditID {
			c.Unfinished = &resume
			text, err := audit.EncodePublicCursor(c)
			if err != nil {
				t.Fatal(err)
			}
			c, err = audit.DecodePublicCursor(text, c.Since, c.Until)
			if err != nil {
				t.Fatal(err)
			}
			selected, err = ReadPublicCursor(t.Context(), h.st, c, 1, func(p *PublicEvent) (bool, error) {
				tail = publicReplayTail(t, p, 13)
				return true, nil
			})
			if err != nil || selected != 1 {
				t.Fatalf("unfinished traversal: %d, %v", selected, err)
			}
		}
		if !bytes.Equal(append(prefix, tail...), want) {
			t.Fatal("state traversal lost or duplicated event bytes")
		}
		completed := id
		c.After, c.Unfinished = &completed, nil
	}
	selected, err := ReadPublicCursor(t.Context(), h.st, c, 1, func(*PublicEvent) (bool, error) {
		t.Fatal("completed cursor repeated an event")
		return false, nil
	})
	if err != nil || selected != 0 {
		t.Fatalf("empty completion selection: %d, %v", selected, err)
	}
}

func TestPublicReplayCancellationPoisonsAndReleasesOperation(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	detail, _ := json.Marshal(strings.Repeat("safe text ", 500000))
	id := insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(detail), facts: new(`{}`)})
	c := audit.PublicCursor{Since: id.At, Until: id.At.Add(time.Second), PublicVersion: audit.PublicEventVersion1}
	r := publicReplayCheckpoint(t, h, c, 4<<20, 8191)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	armed := false
	h.trace.reset()
	h.trace.setStart(func(_ context.Context, _ *pgx.Conn, sql string) {
		if !armed && fetchCount.MatchString(sql) {
			armed = true
			cancel()
		}
	})
	defer h.trace.setStart(nil)
	c.Unfinished = &r
	called := false
	selected, err := ReadPublicCursor(ctx, h.st, c, 1, func(*PublicEvent) (bool, error) {
		called = true
		return false, nil
	})
	if !armed || called || selected != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled reconstruction reached output: armed %t, called %t, selected %d, %v", armed, called, selected, err)
	}
	work, poolErr := h.st.WorkPool(t.Context())
	if poolErr != nil || work.Stat().AcquiredConns() != 0 {
		t.Fatal("canceled reconstruction retained a work connection")
	}
}

func TestPublicReplayPreservesMissingIdentityCleanupError(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	id := insertPublicSource(t, h, publicSourceSince, sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `"text"`, facts: new(`{}`)})
	c := audit.PublicCursor{Since: id.At, Until: id.At.Add(time.Second), PublicVersion: audit.PublicEventVersion1}
	r := publicReplayCheckpoint(t, h, c, 20, 7)
	r.Identity.AuditID += 1000
	c.Unfinished = &r
	var cut <-chan pgrelay.Cut
	var armErr error
	h.trace.reset()
	h.trace.setStart(func(_ context.Context, conn *pgx.Conn, sql string) {
		if sql == "rollback" && cut == nil && armErr == nil {
			cut, armErr = h.relay.Arm(conn.PgConn().PID(), pgrelay.NextAnswer)
		}
	})
	defer h.trace.setStart(nil)
	selected, err := ReadPublicCursor(t.Context(), h.st, c, 1, func(*PublicEvent) (bool, error) {
		t.Fatal("missing identity reached the cursor callback")
		return false, nil
	})
	if armErr != nil || cut == nil {
		t.Fatalf("rollback failure not reached: %v", armErr)
	}
	testwait.Receive(t, "lost missing-identity rollback answer", cut)
	var native error
	for _, fill := range h.trace.fills() {
		for _, statement := range fill {
			if native == nil && statement.err != nil {
				native = statement.err
			}
		}
	}
	if selected != 0 || native == nil || !errors.Is(err, native) || errors.Is(err, audit.ErrPublicCursorInvalid) {
		t.Fatalf("identity mapping hid the native cleanup error: selected %d, %v; native %v", selected, err, native)
	}
	work, poolErr := h.st.WorkPool(t.Context())
	if poolErr != nil || work.Stat().AcquiredConns() != 0 || work.Stat().TotalConns() != 0 {
		t.Fatal("missing-identity cleanup retained its failed connection")
	}
}

func TestPublicCursorRejectsBeforeAcquiringSource(t *testing.T) {
	t.Parallel()
	c := audit.PublicCursor{Since: publicSourceSince, Until: publicSourceSince.Add(time.Second), PublicVersion: audit.PublicEventVersion1 + 1}
	_, err := ReadPublicCursor(t.Context(), nil, c, 1, func(*PublicEvent) (bool, error) {
		t.Fatal("unsupported recipe acquired a source")
		return false, nil
	})
	var version *audit.PublicVersionError
	if !errors.As(err, &version) {
		t.Fatal("unsupported recipe lost its typed outcome")
	}
	c.PublicVersion = audit.PublicEventVersion1
	c.Until = c.Since
	if _, err := ReadPublicCursor(t.Context(), nil, c, 1, func(*PublicEvent) (bool, error) { return false, nil }); !errors.Is(err, audit.ErrPublicCursorInvalid) {
		t.Fatal("invalid period reached source acquisition")
	}
	c.Until = c.Since.Add(time.Second)
	if _, err := ReadPublicCursor(t.Context(), nil, c, 1, nil); !errors.Is(err, audit.ErrPublicCursorInvalid) {
		t.Fatal("absent callback reached source acquisition")
	}
}
