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

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// pollInterval is how often the observer reads the runner's backend's locks.
const pollInterval = 10 * time.Millisecond

// queryPrefixLength is how much of each backend's query the observer reads, enough to tell the
// migration file's send from the runner's own statements.
const queryPrefixLength = 256

// observerSQL is the one statement each observation sends: on one connection of its own, in a
// transaction of its own, with the simple protocol. It reads statement_timestamp() first and
// clock_timestamp() last, which bracket the instant pg_locks and pg_stat_activity were read. It
// materializes pg_locks once so the migration filter, lock list and waiting-probe check read one
// snapshot of the lock table. It reads each backend of application that holds
// store.MigrationLockKey (the runner's, never its lock watch's or holders' diagnosis, which connect
// under the same name but never take the key), with its transaction's start and its query's; each
// such backend's relation locks in this database, its transaction's virtualxid lock row with its
// virtualxid target, which marks the transaction as open and preserves its live virtual transaction
// id while commit cleanup clears virtualtransaction to <slot>/0, and every lock it waits for; and
// which of probes, the probes' backends, wait for a lock (lockwaittest's predicate, read here for
// each pid, since a command imports no test support). For the admitted concurrent-drop target
// alone, its ACCESS EXCLUSIVE rows carry the index's catalog state as this statement's snapshot
// read it, a snapshot taken before the statement reads pg_locks: a granted row read dead or absent
// confirms its hold, and a live one can be a snapshot taken before the drop committed the index
// dead (unconfirmedDropHold), never a reading to excuse by a later lookup.
func observerSQL(application string, probes []int32, droppedOID uint32) string {
	pids := "'{}'::int[]"
	if len(probes) > 0 {
		texts := make([]string, len(probes))
		for i, pid := range probes {
			texts[i] = strconv.Itoa(int(pid))
		}
		pids = "array[" + strings.Join(texts, ",") + "]::int[]"
	}
	targetState := ""
	if droppedOID != 0 {
		targetState = fmt.Sprintf(`, 'drop_target_state',
			case when l.locktype = 'relation' and l.relation = %d::oid and l.mode = 'AccessExclusiveLock'
				then coalesce((select case when i.indislive then 'live' else 'dead' end
					from pg_index i where i.indexrelid = l.relation), 'absent') end`, droppedOID)
	}
	return fmt.Sprintf(`with locks as materialized (
	select l.pid, l.locktype, l.database, l.relation, l.classid, l.objid, l.objsubid, l.virtualxid,
		l.virtualtransaction, l.mode, l.granted, l.waitstart
	from pg_locks l
),
migration as (
	select a.pid, a.xact_start, a.query_start, left(a.query, %d) as query, a.state
	from pg_stat_activity a
	where a.application_name = '%s'
		and exists (select from locks k where k.pid = a.pid and k.locktype = 'advisory' and k.granted
			and k.classid = %d and k.objid = %d and k.objsubid = 1)
)
select statement_timestamp(),
	coalesce((select json_agg(m order by m.pid) from migration m), '[]'),
	coalesce((select json_agg(json_build_object('pid', l.pid, 'transaction', l.virtualtransaction,
			'virtualxid', l.virtualxid,
			'locktype', l.locktype, 'relation', l.relation::bigint, 'mode', l.mode, 'granted', l.granted,
			'waitstart', l.waitstart%s) order by l.pid, l.virtualtransaction, l.locktype, l.relation, l.mode, l.virtualxid)
		from locks l join migration m on m.pid = l.pid
		where (l.locktype = 'virtualxid' and l.granted)
			or (l.locktype = 'relation' and l.relation >= 16384
				and l.database = (select oid from pg_database where datname = current_database()))
			or not l.granted), '[]'),
	coalesce((select json_agg(distinct l.pid) from locks l where l.pid = any(%s) and not l.granted), '[]'),
	clock_timestamp()`,
		queryPrefixLength, strings.ReplaceAll(application, "'", "''"), store.MigrationLockKey>>32, store.MigrationLockKey&0xffffffff, targetState, pids)
}

// backendState is the runner's backend as one observation read it.
type backendState struct {
	PID        int32      `json:"pid"`
	XactStart  *time.Time `json:"xact_start"`
	QueryStart *time.Time `json:"query_start"`
	Query      string     `json:"query"`
	State      string     `json:"state"`
}

type dropTargetState string

const (
	dropTargetLive   dropTargetState = "live"
	dropTargetDead   dropTargetState = "dead"
	dropTargetAbsent dropTargetState = "absent"
)

// lockRow is one pg_locks row of the runner's backend.
type lockRow struct {
	PID         int32  `json:"pid"`
	Transaction string `json:"transaction"`
	// VirtualXID is the target of a virtualxid lock (pg_locks.virtualxid), empty on every other
	// row: the backend's own granted ExclusiveLock on it keeps the virtual transaction's id after
	// commit cleanup has cleared virtualtransaction to <slot>/0 (liveVirtualTransactions).
	VirtualXID string     `json:"virtualxid"`
	LockType   string     `json:"locktype"`
	Relation   uint32     `json:"relation"`
	Mode       string     `json:"mode"`
	Granted    bool       `json:"granted"`
	WaitStart  *time.Time `json:"waitstart"`

	// The zero value is unknown, including captures made without a concurrent-drop target.
	DropTargetState dropTargetState `json:"drop_target_state"`
}

// observation is one poll: the server's clock before and after its read, and what it read. Client
// is the observer's own clock when the answer arrived, which orders the poll among the probes.
type observation struct {
	Start         time.Time      `json:"start"`
	End           time.Time      `json:"end"`
	Backends      []backendState `json:"backends"`
	Locks         []lockRow      `json:"locks"`
	WaitingProbes []int32        `json:"waiting_probes"`
	Client        time.Time      `json:"-"`
}

// decodeObservation reads an observation from the observer statement's five columns.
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

// observe sends one observation on conn.
func observe(ctx context.Context, conn *pgx.Conn, application string, probes []int32, droppedOID uint32) (observation, error) {
	var start, end time.Time
	var backends, locks, waiting []byte
	if err := conn.QueryRow(ctx, observerSQL(application, probes, droppedOID), pgx.QueryExecModeSimpleProtocol).Scan(&start, &backends, &locks, &waiting, &end); err != nil {
		return observation{}, fmt.Errorf("observe the runner's locks: %w", err)
	}
	o, err := decodeObservation(start, end, backends, locks, waiting)
	o.Client = time.Now()
	return o, err
}

// unconfirmedDropHold says whether o read the admitted concurrent drop's exact target's ACCESS
// EXCLUSIVE with the index live or of unknown state, a reading that confirms no hold: its
// statement's snapshot can precede the drop's commit of the dead state that its pg_locks read
// follows. The watch then sends one more whole observation at once, whose own snapshot can
// confirm that same hold; it never reads the catalog in a statement of its own.
func unconfirmedDropHold(o observation, droppedOID uint32) bool {
	return droppedOID != 0 && slices.ContainsFunc(o.Locks, func(row lockRow) bool {
		return row.LockType == "relation" && row.Relation == droppedOID && row.Mode == "AccessExclusiveLock" &&
			row.DropTargetState != dropTargetDead && row.DropTargetState != dropTargetAbsent
	})
}

// auditTable, auditFunction, indexAuditFunction and dropAuditFunction are the objects auditSQL
// creates in a scenario's database. They are the job's own, so their locks are never the migration's.
const (
	auditTable         = "dispatch_migration_locks_audit"
	auditFunction      = "dispatch_migration_locks_audit"
	indexAuditFunction = "dispatch_migration_locks_index_audit"
	dropAuditFunction  = "dispatch_migration_locks_drop_audit"
)

// dropHoldAudit is the kind (auditRow.LockType) of a drop audit row: one lock that the admitted
// concurrent drop's own backend held on its exact target at sql_drop. It records no version, so it
// is never a commit audit row ("relation"), and a commit audit row is never one.
const dropHoldAudit = "drop hold"

// auditSQL installs the commit audit: a deferred constraint trigger on the version table whose
// function, at the commit of each transaction that records a migration, copies that backend's own
// relation locks from pg_locks, so a lock taken and released between two observations is still
// read. With index set it installs the event-trigger audit of a concurrent index build too, whose
// internal transactions record no version: at ddl_command_end of each CREATE INDEX it records the
// index's table and name (pgmigratetest.auditMigrationLocks reads a build's target the same way).
// With droppedOID, an admitted concurrent drop's existing target, it installs the drop audit: at
// sql_drop, which fires inside the drop's last transaction, it records each lock the drop's own
// backend holds on that exact index, with its pid and virtual transaction, as a dropHoldAudit row
// (pgmigratetest.auditMigrationLocks reads a drop's own locks at sql_drop the same way). It runs in
// the drop's transaction before its commit, so its time lies inside the hold the observations
// measure.
func auditSQL(index bool, droppedOID uint32) string {
	sql := `create table ` + auditTable + ` (at timestamptz not null, pid int not null, transaction text not null,
		xact_start timestamptz, version bigint, relation oid, mode text, granted boolean, locktype text, object text);
	create function ` + auditFunction + `() returns trigger language plpgsql as $audit$
	begin
		insert into ` + auditTable + ` (at, pid, transaction, xact_start, version, relation, mode, granted, locktype)
		select clock_timestamp(), l.pid, l.virtualtransaction,
			(select a.xact_start from pg_stat_activity a where a.pid = pg_backend_pid()), new.version,
			l.relation, l.mode, l.granted, l.locktype
		from pg_locks l
		where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.relation >= 16384
			and l.database = (select oid from pg_database where datname = current_database());
		return null;
	end $audit$;
	create constraint trigger ` + auditFunction + ` after insert on ` + versionTable + `
		deferrable initially deferred for each row execute function ` + auditFunction + `();`
	if index {
		sql += `
	create function ` + indexAuditFunction + `() returns event_trigger language plpgsql as $audit$
	begin
		insert into ` + auditTable + ` (at, pid, transaction, relation, mode, granted, locktype, object)
		select clock_timestamp(), pg_backend_pid(),
			coalesce((select l.virtualtransaction from pg_locks l where l.pid = pg_backend_pid() and l.locktype = 'virtualxid' and l.granted limit 1), ''),
			i.indrelid, 'IndexTarget', true, 'index target', d.objid::regclass::text
		from pg_event_trigger_ddl_commands() d join pg_index i on i.indexrelid = d.objid
		where d.classid = 'pg_class'::regclass;
	end $audit$;
	create event trigger ` + indexAuditFunction + ` on ddl_command_end when tag in ('CREATE INDEX')
		execute function ` + indexAuditFunction + `();`
	}
	if droppedOID != 0 {
		sql += `
	create function ` + dropAuditFunction + `() returns event_trigger language plpgsql as $audit$
	begin
		insert into ` + auditTable + ` (at, pid, transaction, relation, mode, granted, locktype, object)
		select clock_timestamp(), l.pid, coalesce(l.virtualtransaction, ''), l.relation, l.mode, l.granted,
			'` + dropHoldAudit + `', d.object_identity
		from pg_event_trigger_dropped_objects() d
		join pg_locks l on l.locktype = 'relation' and l.relation = d.objid
			and l.database = (select oid from pg_database where datname = current_database())
		where d.classid = 'pg_class'::regclass and d.objid = ` + strconv.FormatUint(uint64(droppedOID), 10) + `::oid
			and l.pid = pg_backend_pid();
	end $audit$;
	create event trigger ` + dropAuditFunction + ` on sql_drop when tag in ('DROP INDEX')
		execute function ` + dropAuditFunction + `();`
	}
	return sql
}

// auditRow is one row the commit audit, the index audit or the drop audit recorded.
type auditRow struct {
	At          time.Time  `json:"at"`
	PID         int32      `json:"pid"`
	Transaction string     `json:"transaction"`
	XactStart   *time.Time `json:"xact_start"`
	Version     int64      `json:"version"`
	Relation    uint32     `json:"relation"`
	Mode        string     `json:"mode"`
	Granted     bool       `json:"granted"`
	LockType    string     `json:"locktype"`
	Object      string     `json:"object"`
}

// readAudit reads what the audits recorded in a scenario's database.
func readAudit(ctx context.Context, conn *pgx.Conn) ([]auditRow, error) {
	rows, err := conn.Query(ctx, `select at, pid, transaction, xact_start, coalesce(version, 0), coalesce(relation, 0),
		coalesce(mode, ''), coalesce(granted, false), coalesce(locktype, ''), coalesce(object, '')
		from `+auditTable+` order by at, pid, relation, mode`)
	if err != nil {
		return nil, fmt.Errorf("read the lock audit: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (auditRow, error) {
		var a auditRow
		err := row.Scan(&a.At, &a.PID, &a.Transaction, &a.XactStart, &a.Version, &a.Relation, &a.Mode, &a.Granted, &a.LockType, &a.Object)
		return a, err
	})
}

// reducedLock is one lock of one transaction as the reducer reads it, by its relation's OID (0
// for a lock on no relation, such as a concurrent build's wait for a virtualxid).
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

	// DropHoldConfirmed says this hold, the lock of this pid's one virtual transaction in this
	// relation and mode, is confirmed: the drop audit recorded it granted (dropHoldAudit), or an
	// observation saw it granted with the drop's target dead or absent in the statement that read
	// it. A live or unknown observation of a confirmed non-cleared hold read a snapshot taken
	// before the dead state committed. Drop-target cleanup rows keep their raw identity and
	// must each qualify on their own. A waiting sample alone and the version commit audit
	// confirm nothing. nameTransactions reads this flag only on the admitted drop's exact
	// target's ACCESS EXCLUSIVE.
	DropHoldConfirmed bool
}

// reducedTransaction is one transaction of the runner's backend, by its pid and virtual
// transaction id, which a new attempt on a reused connection does not share: no two attempts'
// durations are ever merged.
type reducedTransaction struct {
	PID         int32
	Transaction string
	FileSent    *time.Time
	XactStart   *time.Time
	End         time.Time
	EndObserved bool
	Committed   bool
	Locks       []reducedLock
}

type transactionKey struct {
	pid         int32
	transaction string
}

// clearedTransaction names no live local transaction. During transaction cleanup PostgreSQL
// can clear the local xid before the last relation locks disappear.
func clearedTransaction(tx string) bool {
	return tx == "" || strings.HasSuffix(tx, "/0")
}

// liveVirtualTransactions maps each backend pid to its virtual transaction as one observation's
// single pg_locks read names it on the backend's own granted virtualxid ExclusiveLock: that lock's
// target (lockRow.VirtualXID). At commit, PostgreSQL clears the backend's local transaction id
// (ProcArrayEndTransaction), from which point pg_locks reads every row of that backend with
// virtualtransaction <slot>/0, before LockReleaseAll releases that lock
// (VirtualXactLockTableCleanup); until then its target still names the transaction those rows
// belong to. A pid is left out, ambiguous, where its granted virtualxid ExclusiveLock rows name
// two non-cleared targets, or where any of its rows names a non-cleared virtual transaction other
// than its target.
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

// observedTransactionID is the virtual transaction row belongs to, read from row's own
// observation (live, its liveVirtualTransactions): row's own virtualtransaction where that is not
// cleared, else its backend's live virtual transaction where that is in the same backend slot as
// row's <slot>/0, else row's raw cleared id, which keeps its raw track. It never changes row.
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

// transactionIDs is observedTransactionID of each of o's rows, by row index, read under one
// liveVirtualTransactions of o's own locks.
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

// resolvedTransactionKey is the transaction row, at rowIndex of its observation, belongs to: its
// alias from transactionIdentities.read where it has one, else its pid and txID, its
// observation's transactionIDs entry.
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

// transactionIdentities keeps only the preceding observation's identifiable transactions.
type transactionIdentities map[int32]transactionIdentity

// read returns aliases by row index for granted /0 cleanup locks the identified transaction
// already held, never for relation ACCESS EXCLUSIVE or drop-target rows. It reads each row under
// observedTransactionID first, so a <slot>/0 row that its own observation's virtualxid lock
// target names is that transaction's row, as a non-cleared row is, and needs no alias. For a row
// that stays cleared, the same pid's nonempty xact_start must continue without a gap and the
// backend slot must match. A mixed sample's single real identity may continue the preceding one,
// but a different identity or conflicting identities prevent aliases. Unmatched rows keep their
// raw identity and evidence; observations are never rewritten.
func (previous transactionIdentities) read(o observation) map[int]transactionKey {
	return previous.readResolved(o, o.transactionIDs())
}

// readResolved is read with txIDs, o.transactionIDs(), already resolved, so a caller that needs
// them for its own rows reads o's virtualxid lock targets once.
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
		if last, ok := previous[pid]; ok && !id.ambiguous && id.start.Equal(last.start) &&
			(id.key.transaction == "" || id.key == last.key) {
			id.key, id.held, id.continuous = last.key, last.held, true
			current[pid] = id
		}
	}
	// Read all valid granted rows before the cleanup rows: pg_locks can mix the two identities
	// while reading fast-path, virtualxid and main-table locks during transaction cleanup.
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

// reduceTimeline reads, from the observations of one run (in any order) and its audit rows, each
// transaction of the runner's backend and each lock it waited for or held:
//
//   - a granted lock's grant lies after the latest observation of its transaction that did not see
//     it granted, and after the migration file's send (the backend's query_start for the file's
//     text), whichever is later; with neither, after its transaction's start. It lies no later than
//     the end of the first observation that saw it granted, or the commit audit's read.
//   - its hold's upper bound runs from that lower end to the end of the first observation that no
//     longer saw its transaction: its commit or its rollback.
//   - a lock the commit audit read that no observation saw, granted and released between two of
//     them, is held from the lower end its transaction's observations give to its end, the same
//     upper bound.
//   - a request the observations saw waiting, and none saw granted because it was granted and
//     committed between two of them, is granted by the commit audit's read: its bracket runs from
//     the last observation that saw it waiting, and it keeps its wait.
//   - a request that waited records pg_locks' waitstart and the end of the first observation that
//     no longer saw it waiting.
//   - a /0 cleanup row whose own observation reads its backend's granted virtualxid ExclusiveLock
//     target, in the same backend slot and unambiguous (liveVirtualTransactions), is a row of that
//     target's virtual transaction (observedTransactionID), in its tracks, its end and its drop
//     confirmation alike; the observation itself is never rewritten.
//   - granted /0 cleanup rows that stay cleared, for locks an identified transaction already held,
//     continue it under transactionIdentities.read's continuous pid, backend slot and xact_start
//     evidence, including mixed samples of its real identity and cleanup. Its end includes that
//     cleanup; relation ACCESS EXCLUSIVE rows, drop-target rows, distinct real virtual
//     transactions and unmatched cleared evidence stay separate.
//   - a hold, one transaction's lock in one relation and mode, is confirmed (DropHoldConfirmed)
//     by a drop audit row of that pid, virtual transaction, relation and mode, granted, or by an
//     observation that saw it granted with the drop's target dead or absent. A drop audit row is
//     neither a lock nor a commit: it adds no transaction, lock or grant, and no commit audit row
//     confirms a hold. A cleared virtual transaction names no hold a drop audit row can confirm,
//     and every drop-target sample on that raw track must qualify on its own.
//
// sqlPrefix is the migration file's text, whose send starts its statements.
func reduceTimeline(observations []observation, audit []auditRow, sqlPrefix string) []reducedTransaction {
	polls := slices.Clone(observations)
	slices.SortStableFunc(polls, func(a, b observation) int { return a.Start.Compare(b.Start) })
	type lockTrack struct {
		firstGranted int
		waitStart    *time.Time
		lastWaiting  int
		waitSeenEnd  *time.Time

		// sampledDead says an observation saw this lock granted with the drop's target dead or
		// absent in the statement that read it.
		sampledDead bool

		// Drop-target cleanup rows keep their raw identity. Every sample in such a track
		// must qualify on its own; one dead reading cannot excuse another.
		unconfirmedClearedSample bool
	}
	type txTrack struct {
		polls     []int
		fileSent  *time.Time
		xactStart *time.Time
		ended     int
		locks     map[lockKey]*lockTrack
		order     []lockKey
	}
	tracks := map[transactionKey]*txTrack{}
	var order []transactionKey
	identities := transactionIdentities{}
	txIDsByPoll := make([][]string, len(polls))
	for i, p := range polls {
		backends := map[int32]backendState{}
		for _, b := range p.Backends {
			backends[b.PID] = b
		}
		seen := map[transactionKey]map[lockKey]lockRow{}
		txIDs := p.transactionIDs()
		txIDsByPoll[i] = txIDs
		aliases := identities.readResolved(p, txIDs)
		for rowIndex, row := range p.Locks {
			key := resolvedTransactionKey(row, txIDs[rowIndex], aliases, rowIndex)
			if seen[key] == nil {
				seen[key] = map[lockKey]lockRow{}
			}
			if row.LockType == "virtualxid" && row.Granted {
				continue
			}
			seen[key][lockKey{row.Relation, row.LockType, row.Mode}] = row
		}
		keys := slices.SortedFunc(maps.Keys(seen), func(a, b transactionKey) int {
			return cmp.Or(cmp.Compare(a.pid, b.pid), strings.Compare(a.transaction, b.transaction))
		})
		for _, key := range keys {
			rows := seen[key]
			tx := tracks[key]
			if tx == nil {
				tx = &txTrack{ended: -1, locks: map[lockKey]*lockTrack{}}
				tracks[key] = tx
				order = append(order, key)
			}
			tx.polls = append(tx.polls, i)
			if b, ok := backends[key.pid]; ok {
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
			for lk, l := range tx.locks {
				if _, waiting := rows[lk]; l.lastWaiting >= 0 && l.lastWaiting < i && l.waitSeenEnd == nil && (!waiting || rows[lk].Granted) {
					end := p.End
					l.waitSeenEnd = &end
				}
			}
		}
		for key, tx := range tracks {
			if _, present := seen[key]; !present && tx.ended < 0 {
				tx.ended = i
				for _, l := range tx.locks {
					if l.lastWaiting >= 0 && l.waitSeenEnd == nil {
						end := p.End
						l.waitSeenEnd = &end
					}
				}
			}
		}
	}
	// endAfter is the end of the first observation after at that no longer saw tx, or of the last
	// observation where none did.
	endAfter := func(key transactionKey, at time.Time) (time.Time, bool) {
		for i, p := range polls {
			if !p.Start.After(at) {
				continue
			}
			present := false
			for rowIndex, row := range p.Locks {
				if row.PID == key.pid && txIDsByPoll[i][rowIndex] == key.transaction {
					present = true
					break
				}
			}
			if !present {
				return p.End, true
			}
		}
		if len(polls) == 0 {
			return at, false
		}
		return polls[len(polls)-1].End, false
	}
	audited := map[transactionKey][]auditRow{}
	witnessed := map[transactionKey][]auditRow{}
	for _, row := range audit {
		key := transactionKey{row.PID, row.Transaction}
		switch row.LockType {
		case "relation":
			if audited[key] == nil && tracks[key] == nil {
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
		r := reducedTransaction{PID: key.pid, Transaction: key.transaction}
		if tx != nil {
			r.FileSent, r.XactStart = tx.fileSent, tx.xactStart
			if tx.ended >= 0 {
				r.End, r.EndObserved = polls[tx.ended].End, true
			} else {
				r.End = polls[len(polls)-1].End
			}
		}
		rows := audited[key]
		if len(rows) > 0 {
			r.Committed = true
			if r.XactStart == nil {
				r.XactStart = rows[0].XactStart
			}
			if tx == nil {
				r.End, r.EndObserved = endAfter(key, rows[0].At)
			}
		}
		// lowerBefore is the grant bracket's lower end for a lock first seen granted at poll g
		// (or, with g < 0, only by the audit): the latest observation of the transaction before
		// g, and the file's send, whichever is later, else the transaction's start.
		lowerBefore := func(g int, at time.Time) time.Time {
			var lower time.Time
			if tx != nil {
				for _, i := range tx.polls {
					if (g >= 0 && i < g) || (g < 0 && polls[i].Start.Before(at)) {
						lower = polls[i].Start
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
				reduced := reducedLock{Relation: lk.relation, LockType: lk.locktype, Mode: lk.mode, WaitStart: l.waitStart, WaitSeenEnd: l.waitSeenEnd, Source: "observations"}
				reduced.DropHoldConfirmed = (l.sampledDead && !l.unconfirmedClearedSample) || slices.ContainsFunc(witnessed[key], func(row auditRow) bool {
					return row.Granted && lockKey{row.Relation, "relation", row.Mode} == lk
				})
				if l.firstGranted >= 0 {
					reduced.Granted = true
					reduced.GrantBy = polls[l.firstGranted].End
					reduced.GrantAfter = lowerBefore(l.firstGranted, reduced.GrantBy)
					reduced.Hold = r.End.Sub(reduced.GrantAfter)
				} else if i := slices.IndexFunc(rows, func(row auditRow) bool {
					return row.Granted && lockKey{row.Relation, row.LockType, row.Mode} == lk
				}); i >= 0 {
					reduced.Granted = true
					reduced.GrantBy = rows[i].At
					reduced.GrantAfter = lowerBefore(-1, rows[i].At)
					reduced.Hold = r.End.Sub(reduced.GrantAfter)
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
			reduced := reducedLock{Relation: row.Relation, LockType: row.LockType, Mode: row.Mode, Granted: row.Granted, GrantBy: row.At, Source: "commit audit"}
			if row.Granted {
				reduced.GrantAfter = lowerBefore(-1, row.At)
				reduced.Hold = r.End.Sub(reduced.GrantAfter)
			}
			r.Locks = append(r.Locks, reduced)
		}
		slices.SortStableFunc(r.Locks, func(a, b reducedLock) int {
			return cmp.Or(cmp.Compare(a.Relation, b.Relation), strings.Compare(a.LockType, b.LockType), cmp.Compare(lockModeRank[a.Mode], lockModeRank[b.Mode]))
		})
		result = append(result, r)
	}
	return result
}

// nameTransactions names the reduced transactions' locks by the relations the rules read (an
// index, toast table or owned sequence by its table), and leaves out what is not the migration's:
// a relation the catalog does not hold (one this run made, which no old build holds), the job's own
// audit objects (audit), and the runner's bookkeeping, its locks on its version table, though never
// a mode the migration's own statements request there (requestsVersionTable), which stays the
// migration's. Only the admitted concurrent drop's own final ACCESS EXCLUSIVE stays named by its
// index, and only in a hold the reducer confirmed (reducedLock.DropHoldConfirmed): one that the
// drop audit recorded by its pid and virtual transaction, or that one observation saw granted with
// the index dead or absent. Every other hold of that lock, another transaction's beside it among
// them, and all other locks keep their table attribution.
func nameTransactions(run string, reduced []reducedTransaction, cat catalog, audit map[uint32]bool, requestsVersionTable map[string]bool, droppedOID uint32) []observedTransaction {
	var named []observedTransaction
	for _, r := range reduced {
		tx := observedTransaction{Run: run, PID: r.PID, Transaction: r.Transaction, End: r.End, Committed: r.Committed}
		for _, l := range r.Locks {
			lock := observedLock{Mode: l.Mode, Granted: l.Granted, WaitStart: l.WaitStart, WaitSeenEnd: l.WaitSeenEnd,
				GrantAfter: l.GrantAfter, GrantBy: l.GrantBy, Hold: l.Hold, Source: l.Source}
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
			if owner.Name == versionTable && !requestsVersionTable[l.Mode] {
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
