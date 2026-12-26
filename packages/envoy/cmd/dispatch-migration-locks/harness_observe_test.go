package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	pollInterval      = 10 * time.Millisecond
	proofPollInterval = 50 * time.Millisecond
)

const queryPrefixLength = 256

type observerScope struct {
	Excluded []int32
}

func intArraySQL(values []int32) string {
	if len(values) == 0 {
		return "'{}'::pg_catalog.int4[]"
	}
	texts := make([]string, len(values))
	for i, value := range values {
		texts[i] = strconv.Itoa(int(value))
	}
	return "array[" + strings.Join(texts, ",") + "]::pg_catalog.int4[]"
}

func observerSQL(scope observerScope, probes []int32, droppedOID uint32) string {
	pids := intArraySQL(probes)
	targetState := ""
	if droppedOID != 0 {
		targetState = fmt.Sprintf(`, 'drop_target_state',
			case when l.locktype OPERATOR(pg_catalog.=) 'relation'::pg_catalog.text and l.relation OPERATOR(pg_catalog.=) %d::pg_catalog.oid and l.mode OPERATOR(pg_catalog.=) 'AccessExclusiveLock'::pg_catalog.text
				then coalesce((select case when i.indislive then 'live'::pg_catalog.text else 'dead'::pg_catalog.text end
					from pg_catalog.pg_index i where i.indexrelid OPERATOR(pg_catalog.=) l.relation), 'absent'::pg_catalog.text) end`, droppedOID)
	}
	return fmt.Sprintf(`with locks as materialized (
	select l.pid, l.locktype, l.database, l.relation, l.classid, l.objid, l.objsubid, l.virtualxid,
		l.virtualtransaction, l.mode, l.granted, l.waitstart
	from pg_catalog.pg_locks l
),
migration as (
	select a.pid, a.xact_start, a.query_start, pg_catalog.left(a.query, %d) as query, a.state
	from pg_catalog.pg_stat_activity a
	where a.datid OPERATOR(pg_catalog.=) (select d.oid from pg_catalog.pg_database d where d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database())
		and a.backend_type OPERATOR(pg_catalog.=) 'client backend'::pg_catalog.text
		and a.pid OPERATOR(pg_catalog.<>) pg_catalog.pg_backend_pid()
		and not (a.pid OPERATOR(pg_catalog.=) any(%s))
		and not (a.pid OPERATOR(pg_catalog.=) any(%s))
)
select pg_catalog.statement_timestamp(),
	coalesce((select pg_catalog.json_agg(m order by m.pid) from migration m), '[]'::pg_catalog.json),
	coalesce((select pg_catalog.json_agg(pg_catalog.json_build_object('pid', l.pid, 'transaction', l.virtualtransaction,
			'virtualxid', l.virtualxid,
			'locktype', l.locktype, 'relation', l.relation::pg_catalog.int8, 'mode', l.mode, 'granted', l.granted,
			'waitstart', l.waitstart%s) order by l.pid, l.virtualtransaction, l.locktype, l.relation, l.mode, l.virtualxid)
		from locks l join migration m on m.pid OPERATOR(pg_catalog.=) l.pid
		where (l.locktype OPERATOR(pg_catalog.=) 'virtualxid'::pg_catalog.text and l.granted)
			or (l.locktype OPERATOR(pg_catalog.=) 'relation'::pg_catalog.text and l.relation OPERATOR(pg_catalog.>=) 16384::pg_catalog.oid
				and l.database OPERATOR(pg_catalog.=) (select d.oid from pg_catalog.pg_database d where d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database()))
			or not l.granted), '[]'::pg_catalog.json),
	coalesce((select pg_catalog.json_agg(distinct l.pid) from locks l where l.pid OPERATOR(pg_catalog.=) any(%s) and not l.granted), '[]'::pg_catalog.json),
	pg_catalog.clock_timestamp()`,
		queryPrefixLength, intArraySQL(scope.Excluded), pids, targetState, pids)
}

type backendState struct {
	PID          int32      `json:"pid"`
	BackendStart *time.Time `json:"backend_start,omitempty"`
	XactStart    *time.Time `json:"xact_start"`
	QueryStart   *time.Time `json:"query_start"`
	Query        string     `json:"query"`
	State        string     `json:"state"`
}

type dropTargetState string

const (
	dropTargetLive   dropTargetState = "live"
	dropTargetDead   dropTargetState = "dead"
	dropTargetAbsent dropTargetState = "absent"
)

type lockRow struct {
	PID         int32      `json:"pid"`
	Transaction string     `json:"transaction"`
	VirtualXID  string     `json:"virtualxid"`
	LockType    string     `json:"locktype"`
	Relation    uint32     `json:"relation"`
	Mode        string     `json:"mode"`
	Granted     bool       `json:"granted"`
	WaitStart   *time.Time `json:"waitstart"`

	DropTargetState dropTargetState `json:"drop_target_state"`
}

type observation struct {
	Start         time.Time      `json:"start"`
	End           time.Time      `json:"end"`
	Backends      []backendState `json:"backends"`
	Locks         []lockRow      `json:"locks"`
	WaitingProbes []int32        `json:"waiting_probes"`
	Client        time.Time      `json:"-"`
}

func decodeObservation(start, end time.Time, backends, locks, probes []byte) (observation, error) {
	o := observation{Start: start, End: end}
	if err := json.Unmarshal(backends, &o.Backends); err != nil {
		return observation{}, fmt.Errorf("decode the observed backends: %w", err)
	}
	if err := json.Unmarshal(locks, &o.Locks); err != nil {
		return observation{}, fmt.Errorf("decode the observed locks: %w", err)
	}
	if err := json.Unmarshal(probes, &o.WaitingProbes); err != nil {
		return observation{}, fmt.Errorf("decode the waiting probes: %w", err)
	}
	return o, nil
}

func observe(ctx context.Context, conn *pgx.Conn, scope observerScope, probes []int32, droppedOID uint32) (observation, error) {
	var start, end time.Time
	var backends, locks, waiting []byte
	if err := conn.QueryRow(ctx, observerSQL(scope, probes, droppedOID), pgx.QueryExecModeSimpleProtocol).Scan(&start, &backends, &locks, &waiting, &end); err != nil {
		return observation{}, fmt.Errorf("observe the runner's locks: %w", err)
	}
	o, err := decodeObservation(start, end, backends, locks, waiting)
	o.Client = time.Now()
	return o, err
}

func unconfirmedDropHold(o observation, droppedOID uint32) bool {
	return droppedOID != 0 && slices.ContainsFunc(o.Locks, func(row lockRow) bool {
		return row.LockType == "relation" && row.Relation == droppedOID && row.Mode == "AccessExclusiveLock" &&
			row.DropTargetState != dropTargetDead && row.DropTargetState != dropTargetAbsent
	})
}

const (
	auditTable         = "dispatch_migration_locks_audit"
	auditFunction      = "dispatch_migration_locks_audit"
	indexAuditFunction = "dispatch_migration_locks_index_audit"
	dropAuditFunction  = "dispatch_migration_locks_drop_audit"
)

const dropHoldAudit = "drop hold"

const auditIdentityValuesSQL = `(pg_catalog.extract('epoch'::pg_catalog.text, pg_catalog.pg_postmaster_start_time()) OPERATOR(pg_catalog.*) 1000000::pg_catalog.numeric)::pg_catalog.int8,
	(select d.oid from pg_catalog.pg_database d where d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database()),
	(select (pg_catalog.extract('epoch'::pg_catalog.text, a.backend_start) OPERATOR(pg_catalog.*) 1000000::pg_catalog.numeric)::pg_catalog.int8
		from pg_catalog.pg_stat_activity a where a.pid OPERATOR(pg_catalog.=) pg_catalog.pg_backend_pid())`

func auditSQL(index bool, droppedOID uint32) string {
	sql := `create table public.` + auditTable + ` (at pg_catalog.timestamptz not null, pid pg_catalog.int4 not null, transaction pg_catalog.text not null,
		xact_start pg_catalog.timestamptz, version pg_catalog.int8, relation pg_catalog.oid, mode pg_catalog.text, granted pg_catalog.bool, locktype pg_catalog.text, object pg_catalog.text,
		server_start_microseconds pg_catalog.int8 not null, database_oid pg_catalog.oid not null, backend_start_microseconds pg_catalog.int8 not null);
	create function public.` + auditFunction + `() returns pg_catalog.trigger language plpgsql set search_path=pg_catalog,pg_temp as $audit$
	begin
		insert into public.` + auditTable + ` (at, pid, transaction, xact_start, version, relation, mode, granted, locktype,
			server_start_microseconds, database_oid, backend_start_microseconds)
		select clock_timestamp(), l.pid, l.virtualtransaction,
			(select a.xact_start from pg_stat_activity a where a.pid = pg_backend_pid()), new.version,
			l.relation, l.mode, l.granted, l.locktype, ` + auditIdentityValuesSQL + `
		from pg_locks l
		where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.relation >= 16384
			and l.database = (select oid from pg_database where datname = current_database());
		return null;
	end $audit$;
	create constraint trigger ` + auditFunction + ` after insert on public.` + versionTable + `
		deferrable initially deferred for each row execute function public.` + auditFunction + `();
	alter table public.` + versionTable + ` enable always trigger ` + auditFunction + `;`
	if index {
		sql += `
	create function public.` + indexAuditFunction + `() returns pg_catalog.event_trigger language plpgsql set search_path=pg_catalog,pg_temp as $audit$
	begin
		insert into public.` + auditTable + ` (at, pid, transaction, relation, mode, granted, locktype, object,
			server_start_microseconds, database_oid, backend_start_microseconds)
		select clock_timestamp(), pg_backend_pid(),
			coalesce((select l.virtualtransaction from pg_locks l where l.pid = pg_backend_pid() and l.locktype = 'virtualxid' and l.granted limit 1), ''),
			i.indrelid, 'IndexTarget', true, 'index target', regexp_replace(d.objid::regclass::text, '^public[.]', ''), ` + auditIdentityValuesSQL + `
		from pg_event_trigger_ddl_commands() d join pg_index i on i.indexrelid = d.objid
		where d.classid = 'pg_class'::regclass;
	end $audit$;
	create event trigger ` + indexAuditFunction + ` on ddl_command_end when tag in ('CREATE INDEX')
		execute function public.` + indexAuditFunction + `();
	alter event trigger ` + indexAuditFunction + ` enable always;`
	}
	if droppedOID != 0 {
		sql += `
	create function public.` + dropAuditFunction + `() returns pg_catalog.event_trigger language plpgsql set search_path=pg_catalog,pg_temp as $audit$
	begin
		insert into public.` + auditTable + ` (at, pid, transaction, relation, mode, granted, locktype, object,
			server_start_microseconds, database_oid, backend_start_microseconds)
		select clock_timestamp(), l.pid, coalesce(l.virtualtransaction, ''), l.relation, l.mode, l.granted,
			'` + dropHoldAudit + `', d.object_identity, ` + auditIdentityValuesSQL + `
		from pg_event_trigger_dropped_objects() d
		join pg_locks l on l.locktype = 'relation' and l.relation = d.objid
			and l.database = (select oid from pg_database where datname = current_database())
		where d.classid = 'pg_class'::regclass and d.objid = ` + strconv.FormatUint(uint64(droppedOID), 10) + `::oid
			and l.pid = pg_backend_pid();
	end $audit$;
	create event trigger ` + dropAuditFunction + ` on sql_drop when tag in ('DROP INDEX')
		execute function public.` + dropAuditFunction + `();
	alter event trigger ` + dropAuditFunction + ` enable always;`
	}
	return sql
}

type auditRow struct {
	At                 time.Time  `json:"at"`
	PID                int32      `json:"pid"`
	Transaction        string     `json:"transaction"`
	XactStart          *time.Time `json:"xact_start"`
	Version            int64      `json:"version"`
	Relation           uint32     `json:"relation"`
	Mode               string     `json:"mode"`
	Granted            bool       `json:"granted"`
	LockType           string     `json:"locktype"`
	Object             string     `json:"object"`
	ServerStartMicros  int64      `json:"server_start_microseconds,omitempty"`
	DatabaseOID        uint32     `json:"database_oid,omitempty"`
	BackendStartMicros int64      `json:"backend_start_microseconds,omitempty"`
}

func readAudit(ctx context.Context, conn *pgx.Conn) ([]auditRow, error) {
	rows, err := conn.Query(ctx, `select at, pid, transaction, xact_start, coalesce(version, 0), coalesce(relation, 0),
		coalesce(mode, ''), coalesce(granted, false), coalesce(locktype, ''), coalesce(object, ''),
		server_start_microseconds, database_oid, backend_start_microseconds
		from public.`+auditTable+` order by at, pid, relation, mode`)
	if err != nil {
		return nil, fmt.Errorf("read the lock audit: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (auditRow, error) {
		var a auditRow
		err := row.Scan(&a.At, &a.PID, &a.Transaction, &a.XactStart, &a.Version, &a.Relation, &a.Mode, &a.Granted, &a.LockType, &a.Object,
			&a.ServerStartMicros, &a.DatabaseOID, &a.BackendStartMicros)
		return a, err
	})
}

type reducedLock struct {
	Relation    uint32
	LockType    string
	Mode        string
	Granted     bool
	WaitStart   *time.Time
	WaitSeenEnd *time.Time
	GrantAfter  time.Time
	GrantBy     time.Time
	Hold        time.Duration
	Source      string

	Unresolved        bool
	DropHoldConfirmed bool
}

type reducedTransaction struct {
	PID                 int32
	Transaction         string
	FileSent            *time.Time
	XactStart           *time.Time
	End                 time.Time
	EndObserved         bool
	Committed           bool
	Locks               []reducedLock
	Incarnation         incarnationKey
	EndState            evidenceState
	UnresolvedReads     []int
	UnresolvedReasons   map[int]unresolvedReason
	ObservedThrough     time.Time
	ObservationFailures []string
}

type transactionKey struct {
	pid         int32
	transaction string
}

func clearedTransaction(tx string) bool {
	return tx == "" || strings.HasSuffix(tx, "/0")
}

func liveVirtualTransactions(locks []lockRow) map[int32]string {
	var found map[int32]string
	var ambiguous []int32
	for _, row := range locks {
		if row.LockType != "virtualxid" || !row.Granted || row.Mode != "ExclusiveLock" || clearedTransaction(row.VirtualXID) {
			continue
		}
		if known, ok := found[row.PID]; ok && known != row.VirtualXID {
			ambiguous = append(ambiguous, row.PID)
		}
		if found == nil {
			found = map[int32]string{}
		}
		found[row.PID] = row.VirtualXID
	}
	if found == nil {
		return nil
	}
	for _, row := range locks {
		if vxid, ok := found[row.PID]; ok && !clearedTransaction(row.Transaction) && row.Transaction != vxid {
			ambiguous = append(ambiguous, row.PID)
		}
	}
	for _, pid := range ambiguous {
		delete(found, pid)
	}
	return found
}

func observedTransactionID(row lockRow, live map[int32]string) string {
	slot, cleared := strings.CutSuffix(row.Transaction, "/0")
	if !cleared || slot == "" {
		return row.Transaction
	}
	vxid, ok := live[row.PID]
	if !ok {
		return row.Transaction
	}
	vxidSlot, lxid, hasSlash := strings.Cut(vxid, "/")
	if !hasSlash || vxidSlot != slot || lxid == "" {
		return row.Transaction
	}
	return vxid
}

func (o observation) transactionIDs() []string {
	if len(o.Locks) == 0 {
		return nil
	}
	live := liveVirtualTransactions(o.Locks)
	ids := make([]string, len(o.Locks))
	for i, row := range o.Locks {
		ids[i] = observedTransactionID(row, live)
	}
	return ids
}

func resolvedTransactionKey(row lockRow, txID string, aliases map[int]transactionKey, rowIndex int) transactionKey {
	if identity, ok := aliases[rowIndex]; ok {
		return identity
	}
	return transactionKey{row.PID, txID}
}

type transactionIdentity struct {
	key        transactionKey
	start      time.Time
	held       map[lockKey]bool
	continuous bool
	ambiguous  bool
}

type transactionIdentities map[int32]transactionIdentity

func (previous transactionIdentities) read(o observation) map[int]transactionKey {
	return previous.readResolved(o, o.transactionIDs())
}

func (previous transactionIdentities) readResolved(o observation, txIDs []string) map[int]transactionKey {
	if len(o.Locks) == 0 {
		clear(previous)
		return nil
	}
	current := map[int32]transactionIdentity{}
	for _, b := range o.Backends {
		if b.XactStart != nil {
			current[b.PID] = transactionIdentity{start: *b.XactStart}
		}
	}
	for i, row := range o.Locks {
		tx := txIDs[i]
		id, ok := current[row.PID]
		if !ok || clearedTransaction(tx) {
			continue
		}
		key := transactionKey{row.PID, tx}
		if id.key.transaction != "" && id.key != key {
			id.ambiguous = true
		}
		id.key = key
		current[row.PID] = id
	}
	for pid, id := range current {
		if last, ok := previous[pid]; ok && !last.ambiguous && !id.ambiguous && id.start.Equal(last.start) &&
			(id.key.transaction == "" || id.key == last.key) {
			id.key, id.held, id.continuous = last.key, last.held, true
			current[pid] = id
		}
	}
	for i, row := range o.Locks {
		id := current[row.PID]
		if id.ambiguous || id.key.transaction == "" || !row.Granted || clearedTransaction(txIDs[i]) {
			continue
		}
		if id.held == nil {
			id.held = map[lockKey]bool{}
		}
		id.held[lockKey{row.Relation, row.LockType, row.Mode}] = true
		current[row.PID] = id
	}
	var aliases map[int]transactionKey
	clear(previous)
	for i, row := range o.Locks {
		id := current[row.PID]
		if id.ambiguous || id.key.transaction == "" {
			continue
		}
		if tx := txIDs[i]; clearedTransaction(tx) {
			slot, cleared := strings.CutSuffix(tx, "/0")
			previousSlot, _, _ := strings.Cut(id.key.transaction, "/")
			if !id.continuous || !cleared || slot != previousSlot || row.DropTargetState != "" ||
				(row.LockType == "relation" && row.Mode == "AccessExclusiveLock") ||
				!row.Granted || !id.held[lockKey{row.Relation, row.LockType, row.Mode}] {
				continue
			}
			if aliases == nil {
				aliases = map[int]transactionKey{}
			}
			aliases[i] = id.key
		}
		previous[row.PID] = id
	}
	return aliases
}

type lockKey struct {
	relation uint32
	locktype string
	mode     string
}

func reduceTimeline(observations []qualifiedRead, audit []auditRow, sqlPrefix string, obligations ...obligationRecord) []reducedTransaction {
	polls := slices.Clone(observations)
	slices.SortStableFunc(polls, func(a, b qualifiedRead) int { return a.raw.Start.Compare(b.raw.Start) })
	sampled := sampledApplyingIncarnations(polls)
	type lockTrack struct {
		firstGranted             int
		waitStart                *time.Time
		lastWaiting              int
		waitSeenEnd              *time.Time
		sampledDead              bool
		unconfirmedClearedSample bool
	}
	type txTrack struct {
		polls               []int
		fileSent            *time.Time
		xactStart           *time.Time
		ended               int
		unresolvedReads     []int
		unresolvedReasons   map[int]unresolvedReason
		locks               map[lockKey]*lockTrack
		order               []lockKey
		startConflict       bool
		observationFailures []string
	}
	tracks := map[applyingTxKey]*txTrack{}
	var order []applyingTxKey
	for i, read := range polls {
		p := read.raw
		seen := map[applyingTxKey]map[lockKey]lockRow{}
		for _, qualified := range read.applyingRows() {
			key, row := qualified.Key, qualified.Row
			if seen[key] == nil {
				seen[key] = map[lockKey]lockRow{}
			}
			if row.LockType == "virtualxid" && row.Granted {
				continue
			}
			seen[key][lockKey{row.Relation, row.LockType, row.Mode}] = row
		}
		keys := slices.SortedFunc(maps.Keys(seen), func(a, b applyingTxKey) int {
			return cmp.Or(compareIncarnations(a.incarnation, b.incarnation), strings.Compare(a.transaction, b.transaction))
		})
		for _, key := range keys {
			rows := seen[key]
			tx := tracks[key]
			if tx == nil {
				tx = &txTrack{ended: -1, locks: map[lockKey]*lockTrack{}, unresolvedReasons: map[int]unresolvedReason{}}
				tracks[key] = tx
				order = append(order, key)
			}
			tx.polls = append(tx.polls, i)
			if b, ok := read.activity[key.incarnation]; ok {
				if b.XactStart != nil && tx.xactStart == nil {
					tx.xactStart = b.XactStart
				}
				if b.QueryStart != nil && tx.fileSent == nil && b.Query != "" && sqlPrefix != "" &&
					strings.HasPrefix(sqlPrefix, b.Query[:min(len(b.Query), len(sqlPrefix))]) &&
					(b.XactStart == nil || !b.QueryStart.Before(*b.XactStart)) {
					tx.fileSent = b.QueryStart
				}
			}
			for lk, row := range rows {
				l := tx.locks[lk]
				if l == nil {
					l = &lockTrack{firstGranted: -1, lastWaiting: -1}
					tx.locks[lk] = l
					tx.order = append(tx.order, lk)
				}
				sampleConfirms := row.Granted && (row.DropTargetState == dropTargetDead || row.DropTargetState == dropTargetAbsent)
				l.sampledDead = l.sampledDead || sampleConfirms
				if clearedTransaction(key.transaction) && !sampleConfirms {
					l.unconfirmedClearedSample = true
				}
				if row.Granted {
					if l.firstGranted < 0 {
						l.firstGranted = i
					}
				} else {
					l.lastWaiting = i
					if l.waitStart == nil && row.WaitStart != nil {
						l.waitStart = row.WaitStart
					}
				}
			}
		}
		for key, tx := range tracks {
			if conflict, exists := read.startConflicts[key]; exists {
				tx.startConflict = true
				if len(tx.observationFailures) == 0 {
					tx.observationFailures = append(tx.observationFailures, fmt.Sprintf("admitted transaction-start conflict for child %s backend %d/%d transaction %s at read %d",
						key.incarnation.Child, key.incarnation.PID, key.incarnation.BackendStartMicros, key.transaction, conflict.readID))
				}
			}
			evidence := stateForTransaction(read, key)
			if tx.ended >= 0 {
				continue
			}
			switch evidence.state {
			case resolvedAbsent:
				tx.ended = i
			case unresolved:
				tx.unresolvedReads = append(tx.unresolvedReads, read.readID)
				tx.unresolvedReasons[read.readID] = evidence.reason
			}
			if tx.startConflict {
				continue
			}
			for lk, l := range tx.locks {
				if l.lastWaiting < 0 || l.lastWaiting >= i || l.waitSeenEnd != nil {
					continue
				}
				lockEvidence := stateForLock(read, key, lk)
				row, sampled := seen[key][lk]
				if lockEvidence.state == resolvedAbsent || lockEvidence.state == resolvedPresent && sampled && row.Granted {
					end := p.End
					l.waitSeenEnd = &end
				}
			}
		}
	}
	settled := map[applyingTxKey][]obligationRecord{}
	for _, record := range obligations {
		if record.Settlement == nil {
			continue
		}
		key := record.Key.transaction
		if tracks[key] == nil && settled[key] == nil {
			order = append(order, key)
		}
		settled[key] = append(settled[key], record)
	}
	hasFixture := slices.ContainsFunc(polls, func(read qualifiedRead) bool { return read.fixture })
	sampledByIdentity := make(map[backendIdentity][]incarnationKey, len(sampled))
	for key := range sampled {
		sampledByIdentity[key.backendIdentity] = append(sampledByIdentity[key.backendIdentity], key)
	}
	auditKey := func(row auditRow) applyingTxKey {
		if hasFixture {
			return applyingTxKey{incarnation: incarnationKey{backendIdentity: backendIdentity{PID: row.PID}}, transaction: row.Transaction}
		}
		for key := range settled {
			if key.incarnation.backendIdentity == row.identity() && key.transaction == row.Transaction {
				return key
			}
		}
		incarnation := incarnationKey{backendIdentity: row.identity()}
		if matches := sampledByIdentity[row.identity()]; len(matches) == 1 {
			incarnation = matches[0]
		}
		return applyingTxKey{incarnation: incarnation, transaction: row.Transaction}
	}
	audited := map[applyingTxKey][]auditRow{}
	witnessed := map[applyingTxKey][]auditRow{}
	for _, row := range audit {
		key := auditKey(row)
		if tx := tracks[key]; key.incarnation.Run != "" && tx != nil && tx.xactStart != nil && row.XactStart != nil && !tx.xactStart.Equal(*row.XactStart) {
			if row.LockType == "relation" {
				tx.startConflict = true
				tx.observationFailures = append(tx.observationFailures, fmt.Sprintf("admitted transaction-start conflict for child %s backend %d/%d transaction %s: excluded audit relation %d/%s at %s with start %s; admitted start %s",
					key.incarnation.Child, key.incarnation.PID, key.incarnation.BackendStartMicros, key.transaction, row.Relation, row.Mode, clockText(row.At), clockText(*row.XactStart), clockText(*tx.xactStart)))
			}
			continue
		}
		switch row.LockType {
		case "relation":
			if audited[key] == nil && tracks[key] == nil && settled[key] == nil {
				order = append(order, key)
			}
			audited[key] = append(audited[key], row)
		case dropHoldAudit:
			if !clearedTransaction(row.Transaction) {
				witnessed[key] = append(witnessed[key], row)
			}
		}
	}
	var result []reducedTransaction
	for _, key := range order {
		tx := tracks[key]
		r := reducedTransaction{PID: key.incarnation.PID, Transaction: key.transaction, Incarnation: key.incarnation, EndState: unresolved}
		if len(polls) > 0 {
			r.ObservedThrough = polls[len(polls)-1].raw.End
		}
		if tx != nil {
			r.FileSent, r.XactStart = tx.fileSent, tx.xactStart
			r.UnresolvedReads, r.UnresolvedReasons = slices.Clone(tx.unresolvedReads), maps.Clone(tx.unresolvedReasons)
			r.ObservationFailures = slices.Clone(tx.observationFailures)
			if tx.ended >= 0 {
				r.End, r.EndObserved, r.EndState = polls[tx.ended].raw.End, true, resolvedAbsent
			} else if len(polls) > 0 && polls[len(polls)-1].fixture {
				r.End = polls[len(polls)-1].raw.End
			}
		}
		rows := audited[key]
		if len(rows) > 0 {
			r.Committed = true
			if r.XactStart == nil {
				r.XactStart = rows[0].XactStart
			}
			if tx == nil {
				end := endAfterStarted(polls, key, rows[0].XactStart, rows[0].At)
				r.End, r.EndState, r.EndObserved = end.At, end.State, end.State == resolvedAbsent
				r.UnresolvedReads = end.UnresolvedReads
				r.UnresolvedReasons = map[int]unresolvedReason{}
				for _, read := range polls {
					if slices.Contains(r.UnresolvedReads, read.readID) {
						r.UnresolvedReasons[read.readID] = stateForAuditTransaction(read, key, rows[0].XactStart).reason
					}
				}
				if !r.EndObserved && len(polls) > 0 && polls[len(polls)-1].fixture {
					r.End = polls[len(polls)-1].raw.End
				}
			}
		}
		for _, record := range settled[key] {
			if record.Settlement.TransactionEnded && record.Settlement.Upper.After(r.End) {
				r.End, r.EndObserved, r.EndState = record.Settlement.Upper, true, resolvedAbsent
			}
			if r.UnresolvedReasons == nil {
				r.UnresolvedReasons = map[int]unresolvedReason{}
			}
			for _, id := range record.Obligation.ReadIDs {
				if !slices.Contains(r.UnresolvedReads, id) {
					r.UnresolvedReads = append(r.UnresolvedReads, id)
					r.UnresolvedReasons[id] = reasonTransactionAfterReadStart
				}
			}
		}
		dropAudited := func(lk lockKey) bool {
			return slices.ContainsFunc(witnessed[key], func(row auditRow) bool {
				return row.Granted && lockKey{row.Relation, "relation", row.Mode} == lk
			})
		}
		lowerBefore := func(g int, at time.Time) time.Time {
			var lower time.Time
			if tx != nil {
				for _, i := range tx.polls {
					if (g >= 0 && i < g) || (g < 0 && polls[i].raw.Start.Before(at)) {
						lower = polls[i].raw.Start
					}
				}
			}
			if r.FileSent != nil && r.FileSent.After(lower) && !r.FileSent.After(at) {
				lower = *r.FileSent
			}
			if lower.IsZero() && r.XactStart != nil {
				lower = *r.XactStart
			}
			if lower.IsZero() {
				lower = at
			}
			return lower
		}
		if tx != nil {
			for _, lk := range tx.order {
				l := tx.locks[lk]
				reduced := reducedLock{Relation: lk.relation, LockType: lk.locktype, Mode: lk.mode, WaitStart: l.waitStart, WaitSeenEnd: l.waitSeenEnd, Source: "observations", Unresolved: !r.EndObserved && !polls[0].fixture}
				reduced.DropHoldConfirmed = (l.sampledDead && !l.unconfirmedClearedSample) || dropAudited(lk)
				if l.firstGranted >= 0 {
					reduced.Granted = true
					reduced.GrantBy = polls[l.firstGranted].raw.End
					reduced.GrantAfter = lowerBefore(l.firstGranted, reduced.GrantBy)
					if !r.End.IsZero() {
						reduced.Hold = r.End.Sub(reduced.GrantAfter)
					}
				} else if i := slices.IndexFunc(rows, func(row auditRow) bool {
					return row.Granted && lockKey{row.Relation, row.LockType, row.Mode} == lk
				}); i >= 0 {
					reduced.Granted = true
					reduced.GrantBy = rows[i].At
					reduced.GrantAfter = lowerBefore(-1, rows[i].At)
					if !r.End.IsZero() {
						reduced.Hold = r.End.Sub(reduced.GrantAfter)
					}
					reduced.Source = "observations and commit audit"
				}
				r.Locks = append(r.Locks, reduced)
			}
		}
		for _, row := range rows {
			lk := lockKey{row.Relation, row.LockType, row.Mode}
			if tx != nil && tx.locks[lk] != nil {
				continue
			}
			if slices.ContainsFunc(r.Locks, func(l reducedLock) bool {
				return l.Relation == lk.relation && l.Mode == lk.mode && l.LockType == lk.locktype
			}) {
				continue
			}
			reduced := reducedLock{Relation: row.Relation, LockType: row.LockType, Mode: row.Mode, Granted: row.Granted, GrantBy: row.At, Source: "commit audit", Unresolved: !r.EndObserved && (len(polls) == 0 || !polls[0].fixture)}
			if row.Granted {
				reduced.GrantAfter = lowerBefore(-1, row.At)
				if !r.End.IsZero() {
					reduced.Hold = r.End.Sub(reduced.GrantAfter)
				}
			}
			r.Locks = append(r.Locks, reduced)
		}
		for _, record := range settled[key] {
			lk, bounds := record.Key.lock, record.Settlement
			i := slices.IndexFunc(r.Locks, func(l reducedLock) bool { return lockKey{l.Relation, l.LockType, l.Mode} == lk })
			if i < 0 {
				i = len(r.Locks)
				r.Locks = append(r.Locks, reducedLock{Relation: lk.relation, LockType: lk.locktype, Mode: lk.mode, Source: "withheld read"})
			} else {
				r.Locks[i].Source += " and withheld read"
			}
			lock := &r.Locks[i]
			lock.DropHoldConfirmed = lock.DropHoldConfirmed || dropAudited(lk)
			if !record.Key.granted {
				lock.WaitStart, lock.WaitSeenEnd = bounds.WaitStart, &bounds.Upper
				continue
			}
			if !lock.Granted || bounds.Lower.Before(lock.GrantAfter) {
				lock.GrantAfter = bounds.Lower
			}
			if !lock.Granted || bounds.FirstEnd.Before(lock.GrantBy) {
				lock.GrantBy = bounds.FirstEnd
			}
			lock.Granted, lock.Hold = true, r.End.Sub(lock.GrantAfter)
		}
		if tx != nil && tx.startConflict {
			for i := range r.Locks {
				r.Locks[i].Unresolved = true
				r.Locks[i].WaitSeenEnd = nil
				r.Locks[i].DropHoldConfirmed = false
			}
		}
		slices.SortStableFunc(r.Locks, func(a, b reducedLock) int {
			return cmp.Or(cmp.Compare(a.Relation, b.Relation), strings.Compare(a.LockType, b.LockType), cmp.Compare(lockModeRank[a.Mode], lockModeRank[b.Mode]))
		})
		result = append(result, r)
	}
	return result
}

func nameTransactions(run string, reduced []reducedTransaction, cat catalog, audit map[uint32]bool, requestsVersionTable map[string]bool, droppedOID uint32) []observedTransaction {
	var named []observedTransaction
	for _, r := range reduced {
		tx := observedTransaction{Run: run, PID: r.PID, Transaction: r.Transaction, End: r.End, Committed: r.Committed,
			Incarnation: r.Incarnation, EndObserved: r.EndObserved, EndState: r.EndState, UnresolvedReads: r.UnresolvedReads, ObservedThrough: r.ObservedThrough,
			ObservationFailures: slices.Clone(r.ObservationFailures)}
		for _, l := range r.Locks {
			lock := observedLock{Mode: l.Mode, Granted: l.Granted, WaitStart: l.WaitStart, WaitSeenEnd: l.WaitSeenEnd,
				GrantAfter: l.GrantAfter, GrantBy: l.GrantBy, Hold: l.Hold, Source: l.Source, Unresolved: l.Unresolved}
			if l.LockType != "relation" {
				lock.Object = l.LockType + " wait"
				if l.Granted {
					continue
				}
				tx.Locks = append(tx.Locks, lock)
				continue
			}
			if audit[l.Relation] {
				continue
			}
			owner, ok := cat.owner(l.Relation)
			if !ok {
				continue
			}
			self := cat.byOID[l.Relation]
			if l.Relation == droppedOID && self.Kind == "i" && l.Mode == "AccessExclusiveLock" && l.DropHoldConfirmed {
				owner = self
			}
			if owner.isVersionTable() && !requestsVersionTable[l.Mode] {
				continue
			}
			lock.Relation = owner.Name
			if self.Name != owner.Name {
				lock.Object = self.Name
			}
			tx.Locks = append(tx.Locks, lock)
		}
		named = append(named, tx)
	}
	return named
}
