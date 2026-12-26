package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

type obligationRead struct {
	ReadID   int
	RowIndex int
	Reason   unresolvedReason
	Hidden   unresolvedReason
}

type obligationBounds struct {
	Lower            time.Time  `json:"lower"`
	LowerReadID      int        `json:"lower_read_id,omitempty"`
	FirstEnd         time.Time  `json:"first_end"`
	Upper            time.Time  `json:"upper"`
	UpperReadID      int        `json:"upper_read_id"`
	WaitStart        *time.Time `json:"waitstart"`
	TransactionEnded bool       `json:"transaction_ended"`
}

type obligationRecord struct {
	Key        obligationKey
	Obligation evidenceObligation
	Settlement *obligationBounds
}

func (key obligationKey) String() string {
	tx := key.transaction
	return fmt.Sprintf("child %s backend %d/%d transaction %s lock %d/%s/%s contention=%t granted=%t",
		tx.incarnation.Child, tx.incarnation.PID, tx.incarnation.BackendStartMicros, tx.transaction, key.lock.relation, key.lock.locktype, key.lock.mode, key.contention, key.granted)
}

func (key obligationKey) strongRelationLock() bool {
	return key.lock.locktype == "relation" && shareOrStronger(key.lock.mode)
}

func (key obligationKey) waitEnded(read qualifiedRead) bool {
	evidence := stateForLock(read, key.transaction, key.lock)
	return evidence.state == resolvedAbsent || evidence.state == resolvedPresent && read.raw.Locks[evidence.rowIndexes[0]].Granted
}

func boundObligation(reads []qualifiedRead, key obligationKey, obligation evidenceObligation) *obligationBounds {
	if key.contention || clearedTransaction(key.transaction.transaction) {
		return nil
	}
	bounds := &obligationBounds{Lower: time.UnixMicro(key.transaction.incarnation.BackendStartMicros).UTC()}
	first, last := len(reads), 0
	for _, recorded := range obligation.Reads {
		i := slices.IndexFunc(reads, func(read qualifiedRead) bool { return read.readID == recorded.ReadID })
		if i < 0 || recorded.Reason != reasonTransactionAfterReadStart || recorded.Hidden != reasonNone {
			return nil
		}
		first, last = min(first, i), max(last, i)
		if bounds.WaitStart == nil {
			bounds.WaitStart = reads[i].raw.Locks[recorded.RowIndex].WaitStart
		}
	}
	bounds.FirstEnd = reads[first].raw.End
	for _, read := range reads[:first] {
		if sampledApplyingIncarnations([]qualifiedRead{read})[key.transaction.incarnation] {
			bounds.Lower, bounds.LowerReadID = read.raw.Start, read.readID
		}
	}
	for _, read := range reads[last+1:] {
		ended := stateForTransaction(read, key.transaction).state == resolvedAbsent
		if ended || !key.strongRelationLock() && key.waitEnded(read) {
			bounds.Upper, bounds.UpperReadID, bounds.TransactionEnded = read.raw.End, read.readID, ended
			break
		}
	}
	if span := bounds.Upper.Sub(bounds.Lower); bounds.Upper.IsZero() || span < 0 || span > holdBound {
		return nil
	}
	return bounds
}

func (w *watched) settleObligations(collector *ownershipCollector, policy releasePolicy) {
	for _, key := range slices.SortedFunc(maps.Keys(collector.obligations), func(a, b obligationKey) int { return strings.Compare(a.String(), b.String()) }) {
		record := obligationRecord{Key: key, Obligation: collector.obligations[key]}
		releaseUnproved := !key.granted && policy == releaseAfterWait && w.waitAt.IsZero()
		if !releaseUnproved {
			record.Settlement = boundObligation(w.reads, key, record.Obligation)
		}
		if record.Settlement != nil {
			collector.settled[key] = true
			w.notes = append(w.notes, record.note())
		}
		w.obligations = append(w.obligations, record)
	}
}

func (record obligationRecord) note() string {
	key, bounds := record.Key, record.Settlement
	withheld := "the probes that a granted lock starts"
	if !key.granted {
		withheld = "the probes queued behind a wait and the wait clock, and these bounds prove no holder release"
	}
	basis := "it blocks no table read or row write, so a probe has nothing to measure"
	if key.strongRelationLock() {
		basis = fmt.Sprintf("its transaction ended inside the bounds, so no probe could have waited past %s behind it", holdBound)
	}
	from := "the backend's start"
	if bounds.LowerReadID != 0 {
		from = fmt.Sprintf("read %d", bounds.LowerReadID)
	}
	return fmt.Sprintf("%s: settled %s, seen only in reads %v, which withheld %s; bounds [%s, %s] from %s to read %d span %s: %s",
		key.transaction.incarnation.Run, key, record.Obligation.ReadIDs, withheld, clockText(bounds.Lower), clockText(bounds.Upper), from, bounds.UpperReadID, bounds.Upper.Sub(bounds.Lower), basis)
}

func (record obligationRecord) MarshalJSON() ([]byte, error) {
	type readEntry struct {
		ReadID          int    `json:"read_id"`
		RowIndex        int    `json:"row_index"`
		Condition       string `json:"condition"`
		HiddenCondition string `json:"hidden_condition,omitempty"`
	}
	reads := make([]readEntry, len(record.Obligation.Reads))
	for i, read := range record.Obligation.Reads {
		reads[i] = readEntry{read.ReadID, read.RowIndex, read.Reason.String(), read.Hidden.String()}
	}
	key := record.Key
	return json.Marshal(struct {
		Incarnation incarnationKey    `json:"incarnation"`
		Transaction string            `json:"transaction"`
		Relation    uint32            `json:"relation"`
		LockType    string            `json:"locktype"`
		Mode        string            `json:"mode"`
		Contention  bool              `json:"contention"`
		Granted     bool              `json:"granted"`
		Reads       []readEntry       `json:"reads"`
		Settlement  *obligationBounds `json:"settlement"`
	}{key.transaction.incarnation, key.transaction.transaction, key.lock.relation, key.lock.locktype, key.lock.mode, key.contention, key.granted, reads, record.Settlement})
}
