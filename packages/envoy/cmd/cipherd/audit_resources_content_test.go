//go:build multiprocess

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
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
func relaySelectedAuditID(r *pgrelay.Relay, id int64) bool {
	for _, s := range r.Statements() {
		if sourceSQL(s.SQL) != "fetch absolute 1 from audit_projection_v1" {
			continue
		}
		for _, h := range s.Heads {
			cols, _ := projectionPrefixColumns(h)
			if len(cols) > 2 && len(cols[2]) == 8 && int64(binary.BigEndian.Uint64(cols[2])) == id {
				return true
			}
		}
	}
	return false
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
	p, ref, _, obs := fixture.commit(t, r)
	if !obs.Complete {
		e.unknown("judged-large-reference", "real-2000-key-handover", "all actual signed-body, judge-run, call-inventory and >8MiB preconditions", fmt.Sprintf("safe preconditions: %+v", obs))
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
			code, out := r.verify(row, true)
			if i == 1 {
				result := runContained(t, containedOptions{Binary: in.broker, Env: []string{"BROKER_SECRETS_STORE=memory", "BROKER_AUDIT_TEST_GCS_URL=" + storage.server.URL}, Args: []string{"audit-export", "verify", "--bucket", "audit-runtime", "--index", row.Index, "--row-id", strconv.FormatInt(p.Identity.AuditID, 10)}, Name: "judged-verifier"})
				code, out = result.Exit, []byte(result.Output)
			}
			e.judge("judged-large-reference", "verifier-"+strconv.Itoa(i), code == 0 && exportWitnessMatches(out, row, auditReference{Bytes: ref.Bytes, SHA256: ref.SHA256}), "independent verifier reconstructs actual judged content inside 1GiB", map[string]any{"exit": code, "witness_matches": exportWitnessMatches(out, row, auditReference{Bytes: ref.Bytes, SHA256: ref.SHA256})})
		}
	}
	e.judge("judged-large-reference", "two-complete-source-reads", all, "both complete reads confirm the committed row and equal its independent reference", map[string]any{"both_complete": all})
	r.stop(0, false)
	r.stop(1, false)
	r.assertPremise("resource-judged-all-source-transactions", started, nil)
}
