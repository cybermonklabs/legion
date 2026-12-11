//go:build multiprocess

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

func resourceRehashInline(body []byte, metadata map[string]string, position string) ([]byte, map[string]string, error) {
	needle := []byte(`"cursor":"` + position + `"`)
	at := bytes.Index(body, needle)
	if at < 0 {
		return nil, nil, errors.New("selected inline cursor absent")
	}
	rowRel := bytes.Index(body[at:], []byte(`","row":`))
	sizeRel := bytes.Index(body[at:], []byte(`"bytes":"`))
	shaRel := bytes.Index(body[at:], []byte(`"sha256":"`))
	if rowRel < 0 || sizeRel < 0 || shaRel < 0 {
		return nil, nil, errors.New("selected inline envelope absent")
	}
	sizeAt := at + sizeRel + len(`"bytes":"`)
	if len(body) < sizeAt+19 {
		return nil, nil, errors.New("short byte count")
	}
	size, e := strconv.ParseInt(string(body[sizeAt:sizeAt+19]), 10, 64)
	if e != nil {
		return nil, nil, e
	}
	rowAt := at + rowRel + len(`","row":`)
	if size < 1 || size > int64(len(body)-rowAt) {
		return nil, nil, errors.New("row exceeds index")
	}
	sum := sha256.Sum256(body[rowAt : rowAt+int(size)])
	shaAt := at + shaRel + len(`"sha256":"`)
	hex.Encode(body[shaAt:shaAt+64], sum[:])
	indexSum := sha256.Sum256(body)
	out := make(map[string]string, len(metadata))
	for k, v := range metadata {
		out[k] = v
	}
	out["sha256"] = hex.EncodeToString(indexSum[:])
	return body, out, nil
}

// projectionPrefixColumns decodes only complete leading values from a captured native DataRow
// head. A payload column can extend beyond that fixed prefix. It is never copied to evidence.
func projectionPrefixColumns(head []byte) ([][]byte, []int32) {
	if len(head) < 2 {
		return nil, nil
	}
	n := int(binary.BigEndian.Uint16(head))
	head = head[2:]
	cols := make([][]byte, 0, n)
	widths := make([]int32, 0, n)
	for range n {
		if len(head) < 4 {
			break
		}
		size := int32(binary.BigEndian.Uint32(head))
		head = head[4:]
		widths = append(widths, size)
		if size < 0 {
			cols = append(cols, nil)
			continue
		}
		if int64(len(head)) < int64(size) {
			break
		}
		cols = append(cols, head[:size:size])
		head = head[size:]
	}
	return cols, widths
}

// relayDiscoveredAuditID reports whether an export discovery keyset read on this relay answered
// audit id. It decodes only the id column of each captured row head, binary or text.
func relayDiscoveredAuditID(r *pgrelay.Relay, id int64) bool {
	for _, s := range r.Statements() {
		q := sourceSQL(s.SQL)
		column := -1
		switch {
		case strings.HasPrefix(q, "select xact_id::text, id, at from audit "):
			column = 1
		case strings.HasPrefix(q, "select id, at from audit "):
			column = 0
		}
		if column < 0 {
			continue
		}
		binaryID := len(s.Formats) == 1 && s.Formats[0] == 1 || len(s.Formats) > column && s.Formats[column] == 1
		for _, h := range s.Heads {
			cols, _ := projectionPrefixColumns(h)
			if len(cols) <= column || cols[column] == nil {
				continue
			}
			var got int64
			if binaryID && len(cols[column]) == 8 {
				got = int64(binary.BigEndian.Uint64(cols[column]))
			} else if v, err := strconv.ParseInt(string(cols[column]), 10, 64); err == nil {
				got = v
			} else {
				continue
			}
			if got == id {
				return true
			}
		}
	}
	return false
}

// resourceNativeKey is one native row a source query answered: its audit row, its record kind,
// and its segment and ordinal, -1 on the header.
type resourceNativeKey struct {
	row     resourceRowIdentity
	kind    int16
	segment int16
	ordinal int64
}

// resourceNativeKeyOf decodes a kept native DataRow head's identity and coordinates, never its
// payload.
func resourceNativeKeyOf(head []byte) (resourceNativeKey, bool) {
	c, _ := projectionPrefixColumns(head)
	row, valid := resourceNativeIdentity(c)
	if !valid || len(c) < 6 {
		return resourceNativeKey{}, false
	}
	k := resourceNativeKey{row: row, kind: int16(binary.BigEndian.Uint16(c[3])), segment: -1, ordinal: -1}
	switch {
	case c[4] == nil && c[5] == nil:
	case len(c[4]) == 2 && len(c[5]) == 8:
		k.segment, k.ordinal = int16(binary.BigEndian.Uint16(c[4])), int64(binary.BigEndian.Uint64(c[5]))
	default:
		return resourceNativeKey{}, false
	}
	return k, true
}

// resourceRunRead is what one relay's run transactions show of their selections: the DECLAREs
// beyond each one's first, MOVEs, statements outside a run's closed list, and the native rows
// their FETCHes answered, those answered again in the same transaction and those whose kept head
// was missing or did not decode. It holds counts only.
type resourceRunRead struct {
	Runs          int `json:"run_transactions"`
	ExtraDeclares int `json:"declares_beyond_one"`
	Moves         int `json:"moves"`
	Others        int `json:"other_statements"`
	Natives       int `json:"native_rows"`
	Repeats       int `json:"native_rows_answered_again"`
	Unread        int `json:"native_rows_not_decoded"`
}

// ok reports whether every run selected each of its rows once: runs were read, each declared one
// portal, none moved it or sent another statement, and every native row was decoded and answered
// once.
func (r resourceRunRead) ok() bool {
	return r.Runs > 0 && r.Natives > 0 && r.ExtraDeclares == 0 && r.Moves == 0 && r.Others == 0 && r.Repeats == 0 && r.Unread == 0
}

// resourceRunReads reads every run transaction of txs (resourceRunRead). A run's closed list is
// BEGIN, the transaction-local idle bound, its DECLARE, FETCH FORWARD of its own portal, its CLOSE
// and COMMIT or ROLLBACK.
func resourceRunReads(txs []pgrelay.Transaction) resourceRunRead {
	var out resourceRunRead
	for _, tx := range txs {
		if sourceKindOf(tx) != "run" {
			continue
		}
		out.Runs++
		declares := 0
		seen := map[resourceNativeKey]bool{}
		for _, s := range tx.Statements {
			q := sourceSQL(s.SQL)
			_, forward := exportAbsolute(q, "fetch forward ", " from "+auditRunCursor)
			switch {
			case strings.HasPrefix(q, "declare "):
				declares++
			case strings.HasPrefix(q, "move "):
				out.Moves++
			case forward:
				out.Natives += s.Rows
				out.Unread += max(0, s.Rows-len(s.Heads))
				for _, h := range s.Heads {
					k, ok := resourceNativeKeyOf(h)
					switch {
					case !ok:
						out.Unread++
					case seen[k]:
						out.Repeats++
					default:
						seen[k] = true
					}
				}
			case strings.HasPrefix(q, "begin ") || q == "commit" || q == "rollback" || q == "close "+auditRunCursor ||
				q == "select set_config('idle_in_transaction_session_timeout', '30s', true)":
			default:
				out.Others++
			}
		}
		out.ExtraDeclares += max(0, declares-1)
	}
	return out
}

// resourceRunServedOpen reports whether a run answered identity's header, and whether its
// cursor then read later rows while that row's projection ran.
func resourceRunServedOpen(txs []pgrelay.Transaction, identity audit.ProjectionIdentity) (served, open bool) {
	row := resourceIdentity(identity)
	for _, tx := range txs {
		if sourceKindOf(tx) != "run" {
			continue
		}
		last, header := -1, false
		var fetches []int
		for i, s := range tx.Statements {
			if _, forward := exportAbsolute(s.SQL, "fetch forward ", " from "+auditRunCursor); !forward {
				continue
			}
			fetches = append(fetches, i)
			for _, h := range s.Heads {
				if k, ok := resourceNativeKeyOf(h); ok && k.row == row {
					last = i
					header = header || k.segment == -1
				}
			}
		}
		if !header {
			continue
		}
		served = true
		open = open || len(fetches) > 0 && fetches[len(fetches)-1] > last
	}
	return served, open
}

// resourceFillMovesBack counts, over a relay's statements, each per-row portal's MOVE ABSOLUTE
// and those that move it below the highest native row that portal had already answered: a replay.
func resourceFillMovesBack(statements []pgrelay.Statement) (moves, back int) {
	position, highest := map[int]int64{}, map[int]int64{}
	for _, s := range statements {
		q := sourceSQL(s.SQL)
		switch {
		case strings.HasPrefix(q, "declare "+auditFillCursor+" "):
			position[s.Conn], highest[s.Conn] = 0, 0
		case q == "fetch absolute 1 from "+auditFillCursor:
			position[s.Conn], highest[s.Conn] = 1, max(highest[s.Conn], 1)
		case strings.HasPrefix(q, "fetch forward ") && strings.HasSuffix(q, " from "+auditFillCursor):
			position[s.Conn] += int64(s.Rows)
			highest[s.Conn] = max(highest[s.Conn], position[s.Conn])
		default:
			to, ok := exportAbsolute(q, "move absolute ", " in "+auditFillCursor)
			if !ok {
				continue
			}
			moves++
			if to < highest[s.Conn] {
				back++
			}
			position[s.Conn] = to
		}
	}
	return moves, back
}

// resourceRowReplays projects p's row once through the per-row path on the scenario database,
// through a relay of the driver's own, and reports whether that fill moved its portal back: the
// row's pure projection replays, as it does when a run serves the row from its buffer. The driver
// is the head's, whatever broker the run tests; the evidence keeps MOVE counts only.
func resourceRowReplays(t *testing.T, r *resourceRig, p auditPublished) (bool, map[string]any) {
	t.Helper()
	u, err := url.Parse(r.dsn)
	if err != nil {
		t.Fatal("scenario URL does not parse")
	}
	relay := pgrelay.Start(t, u.Host)
	through, err := relay.URL(r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(r.ctx, through)
	if err != nil {
		t.Fatal("open the scenario database for the replay oracle: ", err)
	}
	defer st.Close()
	exportPerRowProjection(t, r.ctx, st, p.Identity, make([]byte, 8<<20))
	moves, back := resourceFillMovesBack(relay.Statements())
	return back > 0, map[string]any{"per_row_moves": moves, "backward_moves": back}
}

// resourceRewindObservation is one scalar's backward reposition inside one native fill.
// The two payload positions and MOVE/FETCH ordinals are witnesses, not output labels.
type resourceRewindObservation struct {
	Row resourceRowIdentity `json:"row"`
	resourceFillKey
	Native       resourceNativeOperation `json:"native"`
	Segment      int16                   `json:"segment"`
	Sequence     int64                   `json:"sequence"`
	ScalarBytes  int64                   `json:"scalar_bytes"`
	FromOffset   int64                   `json:"from_payload_end"`
	ToOffset     int64                   `json:"to_payload_offset"`
	FromOrdinal  int64                   `json:"from_native_row"`
	ToOrdinal    int64                   `json:"to_native_row"`
	MoveOrdinal  int                     `json:"move_statement_ordinal"`
	FetchOrdinal int                     `json:"fetch_statement_ordinal"`
	MaxBackward  int64                   `json:"max_backward_payload_bytes"`
	Traversed    int64                   `json:"native_move_rows_traversed"`
	FirstFetchNS int64                   `json:"first_fetch_ns"`
}

func resourceObservedRewind(txs []pgrelay.Transaction, row resourceRowIdentity, attribution resourceAttribution) (resourceRewindObservation, bool) {
	out := resourceRewindObservation{Row: row, ScalarBytes: resourceMeasuredScalarBytes}
	type scalar struct {
		read     uint64
		segment  int16
		sequence int64
	}
	type descriptor struct {
		ordinal, length     int64
		pieceBytes          int32
		kind                int16
		boolean, conflicted bool
	}
	type fill struct {
		tx     *pgrelay.Transaction
		source *resourceSourceObservation
	}
	var fills []fill
	descriptors := map[scalar]descriptor{}
	associated := true
	// A continuation fill can start at a payload without fetching its descriptor again.
	// Bind descriptor metadata within the same row/read; payload positions below stay local
	// to one fill and its SCROLL portal. No descriptor or payload bytes enter the evidence.
	for ti := range txs {
		tx := &txs[ti]
		var source *resourceSourceObservation
		for i := range attribution.Sources {
			s := &attribution.Sources[i]
			if s.Kind == "fill" && s.Joined && s.Native.Conn == tx.Conn && s.Native.PID == tx.PID &&
				len(tx.Statements) > 0 && s.Native.BeginOrdinal == tx.Statements[0].Ordinal && len(s.Selected) == 1 && s.Selected[0] == row {
				source = s
				break
			}
		}
		if source == nil {
			continue
		}
		fills = append(fills, fill{tx, source})
		for _, s := range tx.Statements {
			q := sourceSQL(s.SQL)
			if !strings.HasPrefix(q, "fetch ") || !strings.HasSuffix(q, " from "+auditFillCursor) {
				continue
			}
			for _, h := range s.Heads {
				c, widths := projectionPrefixColumns(h)
				id, ok := resourceNativeIdentity(c)
				if !ok || id != row || int16(binary.BigEndian.Uint16(c[3])) != 1 {
					continue
				}
				if len(c) < 13 || len(widths) < 14 || len(c[4]) != 2 || len(c[5]) != 8 ||
					len(c[6]) != 8 || len(c[7]) != 8 || len(c[8]) != 8 || len(c[9]) != 2 ||
					len(c[10]) != 8 || len(c[11]) != 4 || len(c[12]) != 1 || c[12][0] > 1 {
					associated = false
					continue
				}
				if int64(binary.BigEndian.Uint64(c[7])) != -1 {
					continue
				}
				key := scalar{source.Read, int16(binary.BigEndian.Uint16(c[4])), int64(binary.BigEndian.Uint64(c[6]))}
				d := descriptor{
					ordinal:    int64(binary.BigEndian.Uint64(c[5])),
					length:     int64(binary.BigEndian.Uint64(c[10])),
					pieceBytes: int32(binary.BigEndian.Uint32(c[11])),
					kind:       int16(binary.BigEndian.Uint16(c[9])),
					boolean:    c[12][0] != 0,
				}
				scalarKind := d.kind == int16(audit.SpanKey) || d.kind == int16(audit.SpanString) || d.kind == int16(audit.SpanNumber)
				valid := key.segment >= 0 && key.segment <= int16(audit.SegmentFacts) && key.sequence >= 0 && d.ordinal >= key.sequence &&
					d.kind >= 0 && d.kind <= int16(audit.SpanEndSegment) && int64(binary.BigEndian.Uint64(c[8])) == 0 &&
					widths[13] == -1 && (!d.boolean || d.kind == int16(audit.SpanBoolean))
				valid = valid && (scalarKind && d.length >= 0 && d.pieceBytes > 0 && d.pieceBytes <= audit.MaxProjectionPayloadBytes ||
					!scalarKind && d.length == 0 && d.pieceBytes == 0)
				if prior, exists := descriptors[key]; !valid || exists && prior != d {
					d.conflicted, associated = true, false
				}
				descriptors[key] = d
			}
		}
	}
	joined := false
	for _, f := range fills {
		tx, source := f.tx, f.source
		type position struct{ end, ordinal int64 }
		seen := map[scalar]position{}
		nativePosition := int64(0)
		moveOrdinal := -1
		best := resourceRewindObservation{Row: row, resourceFillKey: source.resourceFillKey, Native: source.Native, ScalarBytes: resourceMeasuredScalarBytes, FirstFetchNS: source.FirstFetchNS}
		for _, move := range source.Moves {
			distance := move.To - move.From
			if distance < 0 {
				distance = -distance
			}
			best.Traversed += distance
		}
		for _, s := range tx.Statements {
			q := sourceSQL(s.SQL)
			if strings.HasPrefix(q, "move absolute ") {
				if target, ok := exportAbsolute(q, "move absolute ", " in "+auditFillCursor); ok {
					moveOrdinal = -1
					if target < nativePosition {
						moveOrdinal = s.Ordinal
					}
					nativePosition = target
					continue
				}
			}
			if !strings.HasPrefix(q, "fetch ") || !strings.HasSuffix(q, " from "+auditFillCursor) {
				continue
			}
			if q == "fetch absolute 1 from "+auditFillCursor {
				nativePosition = 0
			}
			for _, h := range s.Heads {
				nativePosition++
				c, widths := projectionPrefixColumns(h)
				id, ok := resourceNativeIdentity(c)
				if !ok || id != row || int16(binary.BigEndian.Uint16(c[3])) != 1 || len(c) < 13 || len(widths) < 14 ||
					len(c[4]) != 2 || len(c[5]) != 8 || len(c[6]) != 8 || len(c[7]) != 8 ||
					len(c[8]) != 8 || len(c[9]) != 2 || len(c[10]) != 8 || len(c[11]) != 4 || len(c[12]) != 1 {
					continue
				}
				piece := int64(binary.BigEndian.Uint64(c[7]))
				if piece < 0 {
					continue
				}
				key := scalar{source.Read, int16(binary.BigEndian.Uint16(c[4])), int64(binary.BigEndian.Uint64(c[6]))}
				d, exists := descriptors[key]
				offset := int64(binary.BigEndian.Uint64(c[8]))
				ordinal := int64(binary.BigEndian.Uint64(c[5]))
				if !exists || d.conflicted || d.pieceBytes <= 0 || d.length <= 0 || piece > (d.length-1)/int64(d.pieceBytes) ||
					ordinal <= piece || ordinal-piece-1 != d.ordinal || offset != piece*int64(d.pieceBytes) ||
					int16(binary.BigEndian.Uint16(c[9])) != d.kind || int64(binary.BigEndian.Uint64(c[10])) != 0 ||
					int32(binary.BigEndian.Uint32(c[11])) != 0 || c[12][0] != 0 ||
					int64(widths[13]) != min(int64(d.pieceBytes), d.length-offset) {
					associated = false
					continue
				}
				if d.length != resourceMeasuredScalarBytes || d.kind != int16(audit.SpanString) {
					continue
				}
				prior := seen[key]
				if moveOrdinal >= 0 && prior.end-offset > best.MaxBackward {
					best.Segment, best.Sequence = key.segment, key.sequence
					best.FromOffset, best.ToOffset = prior.end, offset
					best.FromOrdinal, best.ToOrdinal = prior.ordinal, nativePosition
					best.MoveOrdinal, best.FetchOrdinal = moveOrdinal, s.Ordinal
					best.MaxBackward = prior.end - offset
				}
				if offset+int64(widths[13]) > prior.end {
					seen[key] = position{offset + int64(widths[13]), nativePosition}
				}
			}
			moveOrdinal = -1
		}
		if !joined || best.MaxBackward > out.MaxBackward {
			out = best
		}
		joined = true
	}
	return out, joined && associated && len(attribution.Problems) == 0
}

func runResourceJudgedProof(t *testing.T, in auditInputs, e *auditEvidence, selected map[string]bool) {
	started := time.Now()
	x := &exportRun{in: in, e: e, selected: selected}
	r := newExportRig(t, x, "")
	fixture := newExportJudgedFixture(t)
	fixture.configure(r)
	r.start(0, false, true)
	if !r.release() {
		t.Fatal("judged resource warm CLI release failed")
	}
	// The row's source request is setup, made before the export brokers start.
	fixture.prepare(t, r)
	p, ref, _, obs := fixture.commit(t, r)
	if !obs.Complete {
		e.unknown("judged-large-reference", "writer-produced-row", "one committed store.AppendAudit row: 2000 prepared failed-call entries persisted in order, writer-stored facts equal to the source request's state, and an independent reference above 8 MiB", fmt.Sprintf("safe preconditions: %+v", obs))
		return
	}
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if strings.HasPrefix(sourceSQL(s.SQL), "update audit_export_cursor ") {
			return pgrelay.Steering{Hold: release}
		}
		return pgrelay.Steering{}
	})
	defer stop()
	second := newExportStorage(t)
	r.start(0, true, true)
	r.start(1, true, true, "BROKER_AUDIT_TEST_GCS_URL="+second.server.URL)
	complete := r.await(p.Cursor)
	once.Do(func() { close(release) })
	stores := []*exportStorage{r.storage, second}
	all := complete
	for i, storage := range stores {
		var row exportArchived
		found := auditWait(120*time.Second, func() bool { var ok bool; row, ok = exportFind(exportRecords(t, storage), p.Cursor); return ok })
		equal := false
		var size int64
		if found {
			w := &exportEqualWriter{reference: bytes.NewReader(ref.body)}
			err := exportReadRecord(storage, row, w)
			size = w.bytes
			equal = err == nil && w.equal && size == ref.Bytes
		}
		all = all && found && equal
		e.judge("judged-large-reference", "read-"+strconv.Itoa(i), found && equal, "every judged-call byte equals the independent complete reference under a separate 1GiB broker", map[string]any{"complete": found, "reference_equal": equal, "bytes": size, "expected_bytes": ref.Bytes, "sha256": hex.EncodeToString(ref.SHA256[:]), "preconditions": obs})
		if found {
			// The first store's row is verified by the rig's contained CLI, the second's by a
			// verifier container of its own reading that store.
			var code int
			var out []byte
			if i == 1 {
				result := runContained(t, containedOptions{Binary: in.broker, Env: []string{"BROKER_SECRETS_STORE=memory", "BROKER_AUDIT_TEST_GCS_URL=" + storage.server.URL}, Args: []string{"audit-export", "verify", "--bucket", "audit-runtime", "--index", row.Index, "--row-id", strconv.FormatInt(p.Identity.AuditID, 10)}, Name: "judged-verifier"})
				code, out = result.Exit, []byte(result.Output)
			} else {
				code, out = r.verify(row, true)
			}
			witnessed := exportWitnessMatches(out, row, auditReference{Bytes: ref.Bytes, SHA256: ref.SHA256})
			e.judge("judged-large-reference", "verifier-"+strconv.Itoa(i), code == 0 && witnessed, "independent verifier reconstructs actual judged content inside 1GiB", map[string]any{"exit": code, "witness_matches": witnessed})
		}
	}
	e.judge("judged-large-reference", "two-complete-source-reads", all, "both complete reads confirm the committed row and equal its independent reference", map[string]any{"both_complete": all, "failed_round_classes": r.failedRoundClasses()})
	r.stop(0, false)
	r.stop(1, false)
	r.assertPremise("resource-judged-all-source-transactions", started, nil, "fill", "run", "discovery", "sampler")
}
