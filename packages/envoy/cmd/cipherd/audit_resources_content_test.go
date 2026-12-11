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
	id      int64
	kind    int16
	segment int16
	ordinal int64
}

// resourceNativeKeyOf decodes a kept native DataRow head's identity and coordinates, never its
// payload.
func resourceNativeKeyOf(head []byte) (resourceNativeKey, bool) {
	c, _ := projectionPrefixColumns(head)
	if len(c) < 6 || len(c[2]) != 8 || len(c[3]) != 2 {
		return resourceNativeKey{}, false
	}
	k := resourceNativeKey{id: int64(binary.BigEndian.Uint64(c[2])), kind: int16(binary.BigEndian.Uint16(c[3])), segment: -1, ordinal: -1}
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

// resourceRunServedOpen reports whether a run transaction of txs answered audit row id's header,
// and whether that transaction then sent a FETCH after the last one that answered a native row of
// id: its cursor was reading later rows, its transaction still open, while id's projection ran.
func resourceRunServedOpen(txs []pgrelay.Transaction, id int64) (served, open bool) {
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
				if k, ok := resourceNativeKeyOf(h); ok && k.id == id {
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
func resourceObservedRewind(txs []pgrelay.Transaction) (int64, int64, time.Duration) {
	var largest, traversed int64
	var firstFetch time.Duration
	for _, tx := range txs {
		if sourceKindOf(tx) != "fill" {
			continue
		}
		type scalar struct {
			segment  int16
			sequence int64
		}
		seen := map[scalar]int64{}
		position := int64(0)
		for _, s := range tx.Statements {
			q := sourceSQL(s.SQL)
			if strings.HasPrefix(q, "move absolute ") {
				target, _ := strconv.ParseInt(strings.Fields(q)[2], 10, 64)
				d := target - position
				if d < 0 {
					d = -d
				}
				traversed += d
				position = target
			}
			if !strings.HasPrefix(q, "fetch ") {
				continue
			}
			if firstFetch == 0 && !s.End.IsZero() {
				firstFetch = s.End.Sub(s.Start)
			}
			position += int64(s.Rows)
			for _, h := range s.Heads {
				c, widths := projectionPrefixColumns(h)
				if len(c) < 13 || len(widths) < 14 || len(c[4]) != 2 || len(c[6]) != 8 || len(c[7]) != 8 || len(c[8]) != 8 || len(c[9]) != 2 {
					continue
				}
				piece := int64(binary.BigEndian.Uint64(c[7]))
				if piece < 0 || widths[13] < 1 {
					continue
				}
				key := scalar{int16(binary.BigEndian.Uint16(c[4])), int64(binary.BigEndian.Uint64(c[6]))}
				offset := int64(binary.BigEndian.Uint64(c[8]))
				if end, ok := seen[key]; ok && offset < end {
					largest = max(largest, end-offset)
				}
				seen[key] = max(seen[key], offset+int64(widths[13]))
			}
		}
	}
	return largest, traversed, firstFetch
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
