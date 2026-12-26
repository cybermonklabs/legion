package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type ownershipRegistration struct {
	Connection uint64
	Purpose    connectionPurpose
	Connected  ownershipRecord
}

type ledgerBoundary struct {
	Size     int64
	Offset   int64
	Sequence uint64
	Pending  bool
	Registry map[incarnationKey]ownershipRegistration
}

type ownershipReader struct {
	file              *os.File
	run, child        string
	offset            int64
	sequence          uint64
	registry          map[incarnationKey]ownershipRegistration
	connections       map[uint64]incarnationKey
	serverStartMicros int64
	databaseOID       uint32
	err               error
}

func newOwnershipReader(file *os.File, run, child string) *ownershipReader {
	return &ownershipReader{file: file, run: run, child: child, registry: map[incarnationKey]ownershipRegistration{}, connections: map[uint64]incarnationKey{}}
}

func validBackendIdentity(identity backendIdentity) bool {
	return identity.ServerStartMicros != 0 && identity.DatabaseOID != 0 && identity.PID > 0 && identity.BackendStartMicros != 0
}

func (r *ownershipReader) accept(record ownershipRecord) error {
	if record.Version != ownershipFormatVersion || record.Sequence != r.sequence+1 {
		return fmt.Errorf("ownership ledger sequence/version mismatch at byte %d: sequence %d after %d, version %d", r.offset, record.Sequence, r.sequence, record.Version)
	}
	if record.Run != r.run || record.Child != r.child || r.run == "" || r.child == "" {
		return fmt.Errorf("ownership ledger invocation mismatch at sequence %d", record.Sequence)
	}
	if !validBackendIdentity(record.Identity) || record.Connection == 0 {
		return fmt.Errorf("ownership ledger has an incomplete connection identity at sequence %d", record.Sequence)
	}
	if r.serverStartMicros != 0 && (record.Identity.ServerStartMicros != r.serverStartMicros || record.Identity.DatabaseOID != r.databaseOID) {
		return fmt.Errorf("ownership ledger server/database scope changed at sequence %d", record.Sequence)
	}
	key := incarnationKey{Run: record.Run, Child: record.Child, backendIdentity: record.Identity}
	switch record.Kind {
	case "connected":
		if record.Purpose != purposeApplying && record.Purpose != purposeWatchOnly {
			return fmt.Errorf("ownership connected record has invalid purpose at sequence %d", record.Sequence)
		}
		if _, exists := r.connections[record.Connection]; exists || record.QueryStarted.IsZero() || record.QueryEnded.IsZero() || record.QueryEnded.Before(record.QueryStarted) || record.RawIdentity == "" {
			return fmt.Errorf("ownership connected record has invalid connection/query fields at sequence %d", record.Sequence)
		}
		if _, exists := r.registry[key]; exists {
			return fmt.Errorf("ownership incarnation was registered twice at sequence %d", record.Sequence)
		}
		r.registry[key] = ownershipRegistration{Connection: record.Connection, Purpose: record.Purpose, Connected: record}
		r.connections[record.Connection] = key
	case "watch-only":
		registered, exists := r.connections[record.Connection]
		previous := r.registry[registered]
		if !exists || registered != key || record.Purpose != purposeWatchOnly || previous.Purpose != purposeApplying {
			return fmt.Errorf("ownership watch marker has no matching applying connection at sequence %d", record.Sequence)
		}
		previous.Purpose = purposeWatchOnly
		r.registry[key] = previous
	default:
		return fmt.Errorf("ownership ledger has unknown event %q at sequence %d", record.Kind, record.Sequence)
	}
	r.serverStartMicros, r.databaseOID = record.Identity.ServerStartMicros, record.Identity.DatabaseOID
	r.sequence = record.Sequence
	return nil
}

func (r *ownershipReader) boundary(terminal bool) (boundary ledgerBoundary, err error) {
	if r.err != nil {
		return ledgerBoundary{}, r.err
	}
	defer func() {
		if err != nil {
			r.err = err
		}
	}()
	if r.file == nil {
		return boundary, fmt.Errorf("ownership ledger has no read descriptor")
	}
	info, err := r.file.Stat()
	if err != nil {
		return boundary, fmt.Errorf("stat the ownership ledger: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() < r.offset {
		return boundary, fmt.Errorf("ownership ledger is not an append-only regular file")
	}
	boundary.Size = info.Size()
	for r.offset < boundary.Size {
		data := make([]byte, min(boundary.Size-r.offset, int64(maxOwnershipPayload+9)))
		if _, err := r.file.ReadAt(data, r.offset); err != nil {
			return boundary, fmt.Errorf("read the ownership ledger through byte %d: %w", boundary.Size, err)
		}
		record, n, pending, err := decodeOwnershipFrame(data)
		if err != nil {
			return boundary, fmt.Errorf("decode the ownership ledger at byte %d: %w", r.offset, err)
		}
		if pending {
			boundary.Pending = true
			if terminal {
				return boundary, fmt.Errorf("terminal ownership ledger has an incomplete frame at byte %d of %d", r.offset, boundary.Size)
			}
			break
		}
		if n <= 0 || n > len(data) {
			return boundary, fmt.Errorf("ownership decoder consumed invalid frame length %d", n)
		}
		if err := r.accept(record); err != nil {
			return boundary, err
		}
		r.offset += int64(n)
	}
	boundary.Offset, boundary.Sequence = r.offset, r.sequence
	boundary.Registry = maps.Clone(r.registry)
	return boundary, nil
}

const identityCensusSQL = `with scope as materialized (
	select (pg_catalog.extract('epoch'::pg_catalog.text, pg_catalog.pg_postmaster_start_time()) OPERATOR(pg_catalog.*) 1000000::pg_catalog.numeric)::pg_catalog.int8 as server_start_microseconds,
		(select d.oid from pg_catalog.pg_database d where d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database()) as database_oid
)
select (pg_catalog.extract('epoch'::pg_catalog.text, pg_catalog.statement_timestamp()) OPERATOR(pg_catalog.*) 1000000::pg_catalog.numeric)::pg_catalog.int8,
	s.server_start_microseconds, s.database_oid,
	coalesce((select pg_catalog.json_agg(pg_catalog.json_build_object(
		'server_start_microseconds', s.server_start_microseconds, 'database_oid', a.datid::pg_catalog.int8, 'pid', a.pid,
		'backend_start_microseconds', (pg_catalog.extract('epoch'::pg_catalog.text, a.backend_start) OPERATOR(pg_catalog.*) 1000000::pg_catalog.numeric)::pg_catalog.int8) order by a.pid)
		from pg_catalog.pg_stat_activity a where a.datid OPERATOR(pg_catalog.=) s.database_oid
			and a.backend_type OPERATOR(pg_catalog.=) 'client backend'::pg_catalog.text), '[]'::pg_catalog.json),
	(pg_catalog.extract('epoch'::pg_catalog.text, pg_catalog.clock_timestamp()) OPERATOR(pg_catalog.*) 1000000::pg_catalog.numeric)::pg_catalog.int8
from scope s`

type identityCensus struct {
	Start             time.Time
	End               time.Time
	Issued            time.Time
	Client            time.Time
	ServerStartMicros int64
	DatabaseOID       uint32
	Backends          []backendIdentity
}

func readIdentityCensus(ctx context.Context, conn *pgx.Conn) (identityCensus, error) {
	var census identityCensus
	if conn == nil || conn.PgConn().TxStatus() != 'I' {
		return census, fmt.Errorf("identity census requires an idle autocommit observer")
	}
	census.Issued = time.Now()
	var raw []byte
	var start, end int64
	if err := conn.QueryRow(ctx, identityCensusSQL, pgx.QueryExecModeSimpleProtocol).Scan(&start, &census.ServerStartMicros, &census.DatabaseOID, &raw, &end); err != nil {
		return census, fmt.Errorf("observe the independent backend identity census: %w", err)
	}
	census.Client = time.Now()
	census.Start, census.End = time.UnixMicro(start).UTC(), time.UnixMicro(end).UTC()
	if err := json.Unmarshal(raw, &census.Backends); err != nil {
		return census, fmt.Errorf("decode the independent backend identity census: %w", err)
	}
	if conn.PgConn().TxStatus() != 'I' {
		return census, fmt.Errorf("identity census left the observer outside autocommit")
	}
	return census, nil
}

type evidenceState uint8

const (
	unresolved evidenceState = iota
	resolvedPresent
	resolvedAbsent
)

type unresolvedReason uint8

const (
	reasonNone unresolvedReason = iota
	reasonMissingRegistration
	reasonOneEdgeIdentity
	reasonConflictingIncarnation
	reasonIncoherentActivity
	reasonAmbiguousTransaction
	reasonPurposeTransition
	reasonIncompleteLedger
	reasonTransactionAfterReadStart
	reasonAdmittedStartConflict
)

func (reason unresolvedReason) String() string {
	switch reason {
	case reasonNone:
		return ""
	case reasonMissingRegistration:
		return "missing pre-read registration"
	case reasonOneEdgeIdentity:
		return "one-edge identity absence"
	case reasonConflictingIncarnation:
		return "conflicting backend incarnation"
	case reasonIncoherentActivity:
		return "missing or contradictory activity"
	case reasonAmbiguousTransaction:
		return "ambiguous transaction identity"
	case reasonPurposeTransition:
		return "purpose transition through the post-read boundary"
	case reasonIncompleteLedger:
		return "incomplete ledger boundary"
	case reasonTransactionAfterReadStart:
		return "activity transaction starts after observation start"
	case reasonAdmittedStartConflict:
		return "admitted transaction-start conflict"
	default:
		panic("unknown ownership evidence reason")
	}
}

type applyingTxKey struct {
	incarnation incarnationKey
	transaction string
}

type stateEvidence struct {
	state      evidenceState
	readID     int
	rowIndexes []int
	reason     unresolvedReason
}

type rawRowAttribution struct {
	RowIndex    int
	PID         int32
	Incarnation incarnationKey
	State       evidenceState
	Reason      unresolvedReason
}

type qualifiedRead struct {
	raw                    observation
	before, after          identityCensus
	ledgerStart, ledgerEnd ledgerBoundary
	incarnation            map[incarnationKey]stateEvidence
	purpose                map[incarnationKey]connectionPurpose
	transaction            map[applyingTxKey]stateEvidence
	locks                  map[applyingTxKey]map[lockKey]stateEvidence
	fixture                bool
	readID                 int
	rows                   []rawRowAttribution
	rowKeys                map[int]applyingTxKey
	activity               map[incarnationKey]backendState
	rawTransactions        map[incarnationKey]rawTransactionState
	startConflicts         map[applyingTxKey]stateEvidence
	readError              string
}

type qualifiedLockRow struct {
	Row      lockRow
	Key      applyingTxKey
	RowIndex int
}

func (read qualifiedRead) applyingRows() []qualifiedLockRow {
	if read.readError != "" {
		return nil
	}
	var result []qualifiedLockRow
	for i, row := range read.raw.Locks {
		key, ok := read.rowKeys[i]
		if !ok || read.purpose[key.incarnation] != purposeApplying || stateForTransaction(read, key).state != resolvedPresent {
			continue
		}
		if stateForLock(read, key, lockKey{row.Relation, row.LockType, row.Mode}).state == resolvedPresent {
			result = append(result, qualifiedLockRow{Row: row, Key: key, RowIndex: i})
		}
	}
	return result
}

type rawTransactionState struct {
	coherent      bool
	empty         bool
	current       string
	noCleared     bool
	endedActivity bool
	xactStart     *time.Time
	reason        unresolvedReason
	hidden        unresolvedReason
}

func stateForTransaction(read qualifiedRead, key applyingTxKey) stateEvidence {
	if evidence, ok := read.transaction[key]; ok {
		return evidence
	}
	if read.fixture {
		return stateEvidence{state: resolvedAbsent, readID: read.readID}
	}
	return stateEvidence{readID: read.readID, reason: reasonAmbiguousTransaction}
}

func stateForAuditTransaction(read qualifiedRead, key applyingTxKey, xactStart *time.Time) stateEvidence {
	if evidence, exists := read.transaction[key]; exists {
		raw := read.rawTransactions[key.incarnation]
		if evidence.state != resolvedPresent || xactStart == nil || raw.xactStart == nil || xactStart.Equal(*raw.xactStart) {
			return evidence
		}
		return stateEvidence{readID: read.readID, reason: reasonAdmittedStartConflict}
	}
	evidence := stateForTransaction(read, key)
	if read.fixture || evidence.state == resolvedAbsent {
		return evidence
	}
	backend, exists := read.incarnation[key.incarnation]
	if exists && backend.state == resolvedAbsent {
		return stateEvidence{state: resolvedAbsent, readID: read.readID}
	}
	if !exists || backend.state != resolvedPresent {
		return evidence
	}
	raw, exists := read.rawTransactions[key.incarnation]
	if !exists || !raw.coherent {
		reason := raw.reason
		if reason == reasonNone {
			reason = reasonIncoherentActivity
		}
		return stateEvidence{readID: read.readID, reason: reason}
	}
	changedStart := xactStart != nil && raw.xactStart != nil && !xactStart.Equal(*raw.xactStart)
	if raw.empty && (raw.endedActivity || changedStart) || raw.current != "" && raw.current != key.transaction && raw.noCleared {
		return stateEvidence{state: resolvedAbsent, readID: read.readID}
	}
	return stateEvidence{readID: read.readID, reason: reasonAmbiguousTransaction}
}

func stateForLock(read qualifiedRead, key applyingTxKey, lock lockKey) stateEvidence {
	if evidence, ok := read.locks[key][lock]; ok {
		return evidence
	}
	transaction := stateForTransaction(read, key)
	if transaction.state == resolvedAbsent {
		return transaction
	}
	if read.fixture && transaction.state == resolvedPresent {
		return stateEvidence{state: resolvedAbsent, readID: read.readID}
	}
	if transaction.state == resolvedPresent {
		return stateEvidence{readID: read.readID, reason: reasonAmbiguousTransaction}
	}
	return transaction
}

type evidenceObligation struct {
	ReadIDs []int
	Reason  unresolvedReason
	Reads   []obligationRead
}

type obligationKey struct {
	transaction applyingTxKey
	lock        lockKey
	contention  bool
	granted     bool
}

type ownershipCollector struct {
	reader            *ownershipReader
	run, child        string
	readID            int
	serverStartMicros int64
	databaseOID       uint32
	tracked           map[applyingTxKey]map[lockKey]bool
	starts            map[applyingTxKey]time.Time
	identities        map[incarnationKey]transactionIdentities
	known             map[incarnationKey]bool
	obligations       map[obligationKey]evidenceObligation
	witnessed         map[obligationKey]bool
	startConflicts    map[applyingTxKey]evidenceObligation
	settled           map[obligationKey]bool
	err               error
	censusForTest     func(context.Context, *pgx.Conn) (identityCensus, error)
	contentionForTest func(context.Context, *pgx.Conn, observerScope, []int32, []uint32) ([]retryContention, error)
}

func newOwnershipCollector(reader *ownershipReader, run, child string) *ownershipCollector {
	return &ownershipCollector{reader: reader, run: run, child: child, tracked: map[applyingTxKey]map[lockKey]bool{}, starts: map[applyingTxKey]time.Time{}, identities: map[incarnationKey]transactionIdentities{}, known: map[incarnationKey]bool{}, obligations: map[obligationKey]evidenceObligation{}, witnessed: map[obligationKey]bool{}, startConflicts: map[applyingTxKey]evidenceObligation{}, settled: map[obligationKey]bool{}}
}

func (collector *ownershipCollector) census(ctx context.Context, conn *pgx.Conn) (identityCensus, error) {
	read := readIdentityCensus
	if collector.censusForTest != nil {
		read = collector.censusForTest
	}
	census, err := read(ctx, conn)
	if err != nil {
		return census, err
	}
	if census.ServerStartMicros == 0 || census.DatabaseOID == 0 || census.Start.IsZero() || census.End.Before(census.Start) {
		return census, fmt.Errorf("independent identity census has incomplete scope or query bounds")
	}
	if collector.serverStartMicros != 0 && (collector.serverStartMicros != census.ServerStartMicros || collector.databaseOID != census.DatabaseOID) {
		return census, fmt.Errorf("independent identity census server/database scope changed")
	}
	seen := map[int32]bool{}
	for _, identity := range census.Backends {
		if !validBackendIdentity(identity) || identity.ServerStartMicros != census.ServerStartMicros || identity.DatabaseOID != census.DatabaseOID || seen[identity.PID] {
			return census, fmt.Errorf("independent identity census contains an invalid/conflicting scope or backend")
		}
		seen[identity.PID] = true
	}
	collector.serverStartMicros, collector.databaseOID = census.ServerStartMicros, census.DatabaseOID
	return census, nil
}

func probeIdentityPIDs(identities []backendIdentity) []int32 {
	pids := make([]int32, len(identities))
	for i, identity := range identities {
		pids[i] = identity.PID
	}
	return pids
}

func (collector *ownershipCollector) begin(ctx context.Context, conn *pgx.Conn) (qualifiedRead, error) {
	if collector.err != nil {
		return qualifiedRead{}, collector.err
	}
	collector.readID++
	read := qualifiedRead{readID: collector.readID, incarnation: map[incarnationKey]stateEvidence{}, purpose: map[incarnationKey]connectionPurpose{},
		transaction: map[applyingTxKey]stateEvidence{}, locks: map[applyingTxKey]map[lockKey]stateEvidence{}, rowKeys: map[int]applyingTxKey{}, activity: map[incarnationKey]backendState{}, rawTransactions: map[incarnationKey]rawTransactionState{}, startConflicts: map[applyingTxKey]stateEvidence{}}
	if collector.reader == nil || collector.reader.run != collector.run || collector.reader.child != collector.child {
		return read, fmt.Errorf("ownership collector has no matching child ledger")
	}
	var err error
	read.ledgerStart, err = collector.reader.boundary(false)
	if err == nil {
		read.before, err = collector.census(ctx, conn)
	}
	return read, err
}

func (collector *ownershipCollector) finish(ctx context.Context, conn *pgx.Conn, read *qualifiedRead, scope observerScope, probes []backendIdentity, contention bool) error {
	var err error
	read.after, err = collector.census(ctx, conn)
	if err != nil {
		return err
	}
	read.ledgerEnd, err = collector.reader.boundary(false)
	if err != nil {
		return err
	}
	return collector.reconcile(read, scope, probes, contention)
}

func (collector *ownershipCollector) read(ctx context.Context, conn *pgx.Conn, scope observerScope, probes []backendIdentity, droppedOID uint32,
	readObservation func(context.Context, *pgx.Conn, observerScope, []int32, uint32) (observation, error)) (read qualifiedRead, err error) {
	defer func() {
		if err != nil {
			collector.err, read.readError = err, err.Error()
		}
	}()
	read, err = collector.begin(ctx, conn)
	if err != nil {
		return read, err
	}
	if readObservation == nil {
		return read, fmt.Errorf("ownership collector has no observation query")
	}
	read.raw, err = readObservation(ctx, conn, scope, probeIdentityPIDs(probes), droppedOID)
	if err != nil {
		return read, err
	}
	err = collector.finish(ctx, conn, &read, scope, probes, false)
	return read, err
}

func identityByPID(census identityCensus) map[int32]backendIdentity {
	result := make(map[int32]backendIdentity, len(census.Backends))
	for _, identity := range census.Backends {
		result[identity.PID] = identity
	}
	return result
}

func (collector *ownershipCollector) reconcile(read *qualifiedRead, scope observerScope, probes []backendIdentity, contention bool) error {
	before, after := identityByPID(read.before), identityByPID(read.after)
	for _, boundary := range []ledgerBoundary{read.ledgerStart, read.ledgerEnd} {
		for key := range boundary.Registry {
			if key.ServerStartMicros != read.before.ServerStartMicros || key.DatabaseOID != read.before.DatabaseOID {
				return fmt.Errorf("ownership ledger and independent census scope disagree")
			}
			collector.known[key] = true
		}
	}
	for _, identities := range [][]backendIdentity{read.before.Backends, read.after.Backends, probes} {
		for _, identity := range identities {
			if !validBackendIdentity(identity) || identity.ServerStartMicros != read.before.ServerStartMicros || identity.DatabaseOID != read.before.DatabaseOID {
				return fmt.Errorf("registered probe or census identity has inconsistent scope")
			}
			collector.known[incarnationKey{Run: collector.run, Child: collector.child, backendIdentity: identity}] = true
		}
	}
	for key := range collector.tracked {
		collector.known[key.incarnation] = true
	}
	activity := map[int32][]backendState{}
	rows := map[int32][]int{}
	rowTx := map[int]applyingTxKey{}
	for _, backend := range read.raw.Backends {
		activity[backend.PID] = append(activity[backend.PID], backend)
	}
	for i, row := range read.raw.Locks {
		rows[row.PID] = append(rows[row.PID], i)
	}
	for key := range collector.known {
		purpose := purposeUnknown
		if registration, ok := read.ledgerStart.Registry[key]; ok {
			purpose = registration.Purpose
		}
		if slices.Contains(probes, key.backendIdentity) {
			if purpose != purposeUnknown {
				return fmt.Errorf("child-owned incarnation was also registered as a probe")
			}
			purpose = purposeProbe
		} else if slices.Contains(scope.Excluded, key.PID) && purpose == purposeUnknown {
			purpose = purposeExcluded
		}
		read.purpose[key] = purpose
		evidence := stateEvidence{readID: read.readID, rowIndexes: slices.Clone(rows[key.PID])}
		a, aOK := before[key.PID]
		b, bOK := after[key.PID]
		switch {
		case aOK && bOK && a == key.backendIdentity && b == key.backendIdentity:
			evidence.state = resolvedPresent
		case !aOK && !bOK && len(rows[key.PID]) == 0 && len(activity[key.PID]) == 0:
			evidence.state = resolvedAbsent
		case aOK && bOK && a != b || aOK && a != key.backendIdentity || bOK && b != key.backendIdentity:
			evidence.reason = reasonConflictingIncarnation
		default:
			evidence.reason = reasonOneEdgeIdentity
		}
		read.incarnation[key] = evidence
		if evidence.state != resolvedPresent {
			if !contention {
				collector.breakContinuity(key)
			}
			continue
		}
		if purpose == purposeProbe || purpose == purposeExcluded {
			if !contention {
				collector.breakContinuity(key)
			}
			continue
		}
		backends := activity[key.PID]
		if !contention && (len(backends) != 1 || backends[0].BackendStart != nil && backends[0].BackendStart.UnixMicro() != key.BackendStartMicros) {
			evidence.state, evidence.reason = unresolved, reasonIncoherentActivity
			read.incarnation[key] = evidence
			collector.breakContinuity(key)
			continue
		}
		var backend backendState
		if len(backends) == 1 {
			backend = backends[0]
			read.activity[key] = backend
		}
		local := observation{Start: read.raw.Start, End: read.raw.End, Backends: backends}
		for _, index := range rows[key.PID] {
			local.Locks = append(local.Locks, read.raw.Locks[index])
		}
		txIDs := local.transactionIDs()
		ambiguous := false
		current := ""
		for _, txID := range txIDs {
			if !clearedTransaction(txID) {
				if current != "" && current != txID {
					ambiguous = true
				}
				current = txID
			}
		}
		if !contention && len(local.Locks) > 0 && backend.XactStart == nil {
			ambiguous = true
		}
		type rawLockKey struct {
			transaction string
			lock        lockKey
		}
		seenRawLocks := map[rawLockKey]lockRow{}
		for i, row := range local.Locks {
			lk := rawLockKey{txIDs[i], lockKey{row.Relation, row.LockType, row.Mode}}
			if prior, exists := seenRawLocks[lk]; exists && !sameLockEvidence(prior, row) {
				ambiguous = true
				break
			}
			seenRawLocks[lk] = row
		}
		eligibility := collector.positiveReason(*read, key)
		transactionReason := reasonNone
		if !contention {
			if backend.XactStart != nil && backend.XactStart.After(read.raw.Start) {
				transactionReason = reasonTransactionAfterReadStart
			}
			txKey := applyingTxKey{incarnation: key, transaction: current}
			if _, conflicted := collector.startConflicts[txKey]; conflicted {
				transactionReason = reasonAdmittedStartConflict
			} else if previous, known := collector.starts[txKey]; transactionReason == reasonNone && !ambiguous && eligibility == reasonNone &&
				current != "" && backend.XactStart != nil && known && !previous.Equal(*backend.XactStart) {
				transactionReason = reasonAdmittedStartConflict
				collector.startConflicts[txKey] = evidenceObligation{ReadIDs: []int{read.readID}, Reason: reasonAdmittedStartConflict}
			}
			hidden := reasonNone
			if transactionReason == reasonTransactionAfterReadStart {
				previous, known := collector.starts[txKey]
				switch {
				case eligibility != reasonNone:
					hidden = eligibility
				case ambiguous || current == "" || !noClearedRows(txIDs):
					hidden = reasonAmbiguousTransaction
				case known && !previous.Equal(*backend.XactStart):
					hidden = reasonAdmittedStartConflict
				}
			}
			read.rawTransactions[key] = rawTransactionState{coherent: !ambiguous && transactionReason == reasonNone, empty: len(local.Locks) == 0, current: current, noCleared: noClearedRows(txIDs),
				endedActivity: backend.XactStart == nil || backend.State == "idle in transaction (aborted)", xactStart: backend.XactStart, reason: transactionReason, hidden: hidden}
		}
		var aliases map[int]transactionKey
		if !ambiguous && eligibility == reasonNone && transactionReason == reasonNone && !contention {
			previous := collector.identities[key]
			if previous == nil {
				previous = transactionIdentities{}
				collector.identities[key] = previous
			}
			aliases = previous.readResolved(local, txIDs)
			if len(aliases) > 0 {
				seenResolved := map[rawLockKey]lockRow{}
				for i, row := range local.Locks {
					tx := resolvedTransactionKey(row, txIDs[i], aliases, i)
					lk := rawLockKey{tx.transaction, lockKey{row.Relation, row.LockType, row.Mode}}
					if prior, exists := seenResolved[lk]; exists && !sameLockEvidence(prior, row) {
						ambiguous = true
						aliases = nil
						raw := read.rawTransactions[key]
						raw.coherent = false
						read.rawTransactions[key] = raw
						collector.breakContinuity(key)
						break
					}
					seenResolved[lk] = row
				}
			}
		} else if !contention {
			collector.breakContinuity(key)
		}
		resolvedRows := map[applyingTxKey][]int{}
		sampledLocks := map[applyingTxKey]map[lockKey]lockRow{}
		for i, index := range rows[key.PID] {
			tx := resolvedTransactionKey(local.Locks[i], txIDs[i], aliases, i)
			txKey := applyingTxKey{incarnation: key, transaction: tx.transaction}
			rowTx[index] = txKey
			rowEvidence := stateEvidence{state: resolvedPresent, readID: read.readID, rowIndexes: []int{index}}
			switch {
			case transactionReason != reasonNone:
				rowEvidence.state, rowEvidence.reason = unresolved, transactionReason
			case ambiguous || clearedTransaction(tx.transaction):
				rowEvidence.state, rowEvidence.reason = unresolved, reasonAmbiguousTransaction
			case eligibility != reasonNone:
				rowEvidence.state, rowEvidence.reason = unresolved, eligibility
			}
			resolvedRows[txKey] = append(resolvedRows[txKey], index)
			if collector.tracked[txKey] == nil {
				collector.tracked[txKey] = map[lockKey]bool{}
			}
			row := read.raw.Locks[index]
			lock := lockKey{row.Relation, row.LockType, row.Mode}
			collector.tracked[txKey][lock] = true
			if read.locks[txKey] == nil {
				read.locks[txKey] = map[lockKey]stateEvidence{}
			}
			if sampledLocks[txKey] == nil {
				sampledLocks[txKey] = map[lockKey]lockRow{}
			}
			prior, exists := sampledLocks[txKey][lock]
			if exists && !sameLockEvidence(prior, row) || read.locks[txKey][lock].reason == reasonAmbiguousTransaction {
				rowEvidence.state, rowEvidence.reason = unresolved, reasonAmbiguousTransaction
			}
			sampledLocks[txKey][lock] = row
			read.locks[txKey][lock] = rowEvidence
			read.rows = append(read.rows, rawRowAttribution{RowIndex: index, PID: key.PID, Incarnation: key, State: rowEvidence.state, Reason: rowEvidence.reason})
			if rowEvidence.state == resolvedPresent {
				read.rowKeys[index] = txKey
			}
		}
		for txKey, indexes := range resolvedRows {
			evidence := stateEvidence{state: resolvedPresent, readID: read.readID, rowIndexes: indexes}
			for _, index := range indexes {
				row := read.raw.Locks[index]
				if _, ok := read.rowKeys[index]; !ok || read.locks[txKey][lockKey{row.Relation, row.LockType, row.Mode}].state != resolvedPresent {
					evidence.state = unresolved
					evidence.reason = reasonAmbiguousTransaction
					if transactionReason != reasonNone {
						evidence.reason = transactionReason
					}
					if eligibility != reasonNone {
						evidence.reason = eligibility
					}
				}
			}
			read.transaction[txKey] = evidence
			if evidence.state == resolvedPresent && !contention && backend.XactStart != nil {
				if _, known := collector.starts[txKey]; !known {
					collector.starts[txKey] = *backend.XactStart
				}
			}
		}
		for tracked := range collector.tracked {
			if tracked.incarnation != key {
				continue
			}
			if _, exists := read.transaction[tracked]; exists {
				continue
			}
			state := stateEvidence{readID: read.readID, reason: reasonAmbiguousTransaction}
			if transactionReason != reasonNone {
				state.reason = transactionReason
			}
			start, knownStart := collector.starts[tracked]
			changedStart := knownStart && backend.XactStart != nil && !backend.XactStart.Equal(start)
			endedActivity := backend.XactStart == nil || backend.State == "idle in transaction (aborted)" || changedStart
			if !contention && !ambiguous && transactionReason == reasonNone && (len(local.Locks) == 0 && endedActivity || current != "" && current != tracked.transaction && noClearedRows(txIDs)) {
				state.state, state.reason = resolvedAbsent, reasonNone
			}
			read.transaction[tracked] = state
		}
	}
	for key, locks := range collector.tracked {
		if _, ok := read.transaction[key]; !ok {
			evidence := read.incarnation[key.incarnation]
			if evidence.state == resolvedPresent {
				evidence.state, evidence.reason = unresolved, reasonAmbiguousTransaction
			}
			read.transaction[key] = evidence
		}
		if read.locks[key] == nil {
			read.locks[key] = map[lockKey]stateEvidence{}
		}
		for lock := range locks {
			if _, exists := read.locks[key][lock]; !exists {
				evidence := stateForTransaction(*read, key)
				if evidence.state == resolvedPresent {
					evidence.state, evidence.rowIndexes = resolvedAbsent, nil
				}
				read.locks[key][lock] = evidence
			}
		}
	}
	attributed := map[int]bool{}
	for _, attribution := range read.rows {
		attributed[attribution.RowIndex] = true
	}
	for i, row := range read.raw.Locks {
		if attributed[i] {
			continue
		}
		attribution := rawRowAttribution{RowIndex: i, PID: row.PID, Reason: reasonOneEdgeIdentity}
		for key, evidence := range read.incarnation {
			if key.PID != row.PID || read.purpose[key] == purposeProbe || read.purpose[key] == purposeExcluded {
				continue
			}
			if a, aOK := before[row.PID]; aOK && a != key.backendIdentity {
				if b, bOK := after[row.PID]; bOK && b != key.backendIdentity {
					continue
				}
			}
			attribution.Incarnation = key
			attribution.Reason = evidence.reason
			if attribution.Reason == reasonNone {
				attribution.Reason = reasonIncoherentActivity
			}
			if _, registered := read.ledgerStart.Registry[key]; registered {
				break
			}
			if _, registered := read.ledgerEnd.Registry[key]; registered {
				break
			}
		}
		if attribution.Incarnation.Run != "" {
			key := applyingTxKey{incarnation: attribution.Incarnation, transaction: row.Transaction}
			lock := lockKey{row.Relation, row.LockType, row.Mode}
			evidence := stateEvidence{readID: read.readID, rowIndexes: []int{i}, reason: attribution.Reason}
			if collector.tracked[key] == nil {
				collector.tracked[key] = map[lockKey]bool{}
			}
			collector.tracked[key][lock] = true
			read.transaction[key] = evidence
			if read.locks[key] == nil {
				read.locks[key] = map[lockKey]stateEvidence{}
			}
			read.locks[key][lock] = evidence
		}
		read.rows = append(read.rows, attribution)
	}
	for i := range read.rows {
		attribution := &read.rows[i]
		key, ok := read.rowKeys[attribution.RowIndex]
		if !ok {
			key, ok = rowTx[attribution.RowIndex]
		}
		if !ok {
			continue
		}
		evidence := stateForTransaction(*read, key)
		if evidence.state != resolvedPresent {
			attribution.State, attribution.Reason = evidence.state, evidence.reason
			continue
		}
		row := read.raw.Locks[attribution.RowIndex]
		lockEvidence := stateForLock(*read, key, lockKey{row.Relation, row.LockType, row.Mode})
		if lockEvidence.state != resolvedPresent {
			attribution.State, attribution.Reason = lockEvidence.state, lockEvidence.reason
		}
	}
	if !contention {
		for key, conflict := range collector.startConflicts {
			read.startConflicts[key] = stateEvidence{readID: read.readID, reason: reasonAdmittedStartConflict}
			if !slices.Contains(conflict.ReadIDs, read.readID) && stateForTransaction(*read, key).state == unresolved {
				conflict.ReadIDs = append(conflict.ReadIDs, read.readID)
				collector.startConflicts[key] = conflict
			}
		}
	}
	collector.recordObligations(*read, contention)
	return nil
}

func sameLockEvidence(a, b lockRow) bool {
	if a.Granted != b.Granted || a.DropTargetState != b.DropTargetState || (a.WaitStart == nil) != (b.WaitStart == nil) {
		return false
	}
	return a.WaitStart == nil || a.WaitStart.Equal(*b.WaitStart)
}

func noClearedRows(txIDs []string) bool {
	return !slices.ContainsFunc(txIDs, clearedTransaction)
}

func (collector *ownershipCollector) breakContinuity(key incarnationKey) {
	for pid, previous := range collector.identities[key] {
		previous.continuous = false
		previous.ambiguous = true
		collector.identities[key][pid] = previous
	}
}

func (collector *ownershipCollector) positiveReason(read qualifiedRead, key incarnationKey) unresolvedReason {
	registration, exists := read.ledgerStart.Registry[key]
	if !exists {
		return reasonMissingRegistration
	}
	if read.ledgerStart.Pending || read.ledgerEnd.Pending {
		return reasonIncompleteLedger
	}
	after, exists := read.ledgerEnd.Registry[key]
	if !exists || registration.Purpose != after.Purpose {
		return reasonPurposeTransition
	}
	if registration.Purpose != purposeApplying {
		return reasonMissingRegistration
	}
	return reasonNone
}

func (collector *ownershipCollector) recordObligations(read qualifiedRead, contention bool) {
	for _, row := range read.applyingRows() {
		key := obligationKey{transaction: row.Key, lock: lockKey{row.Row.Relation, row.Row.LockType, row.Row.Mode}, contention: contention, granted: row.Row.Granted}
		delete(collector.obligations, key)
		collector.witnessed[key] = true
	}
	for _, attribution := range read.rows {
		if attribution.State != unresolved || attribution.Incarnation.Run == "" {
			continue
		}
		key := attribution.Incarnation
		registration, before := read.ledgerStart.Registry[key]
		if !before {
			registration, before = read.ledgerEnd.Registry[key]
		}
		if !before || registration.Purpose != purposeApplying {
			continue
		}
		row := read.raw.Locks[attribution.RowIndex]
		if row.Granted && (row.LockType == "virtualxid" || !shareOrStronger(row.Mode) && !contention) {
			continue
		}
		txKey := applyingTxKey{incarnation: key, transaction: row.Transaction}
		obligationKey := obligationKey{transaction: txKey, lock: lockKey{row.Relation, row.LockType, row.Mode}, contention: contention, granted: row.Granted}
		if collector.witnessed[obligationKey] {
			continue
		}
		obligation := collector.obligations[obligationKey]
		obligation.ReadIDs = append(obligation.ReadIDs, read.readID)
		obligation.Reads = append(obligation.Reads, obligationRead{ReadID: read.readID, RowIndex: attribution.RowIndex, Reason: attribution.Reason, Hidden: read.rawTransactions[key].hidden})
		obligation.Reason = attribution.Reason
		collector.obligations[obligationKey] = obligation
	}
}

func (collector *ownershipCollector) unresolvedObligations() []string {
	var failures []string
	for key, conflict := range collector.startConflicts {
		failures = append(failures, fmt.Sprintf("admitted transaction-start conflict for child %s backend %d/%d transaction %s at reads %v",
			key.incarnation.Child, key.incarnation.PID, key.incarnation.BackendStartMicros, key.transaction, conflict.ReadIDs))
	}
	for key, obligation := range collector.obligations {
		if collector.settled[key] {
			continue
		}
		failures = append(failures, fmt.Sprintf("unresolved applying evidence for %s at reads %v: %s", key, obligation.ReadIDs, obligation.Reason))
	}
	slices.Sort(failures)
	return failures
}

type qualifiedContention struct {
	raw []retryContention
	qualifiedRead
}

func (collector *ownershipCollector) contention(ctx context.Context, conn *pgx.Conn, scope observerScope, probes []backendIdentity, holders []uint32) (contention qualifiedContention, err error) {
	defer func() {
		if err != nil {
			collector.err, contention.readError = err, err.Error()
		}
	}()
	contention.qualifiedRead, err = collector.begin(ctx, conn)
	if err != nil {
		return contention, err
	}
	query := observeContention
	if collector.contentionForTest != nil {
		query = collector.contentionForTest
	}
	contention.raw, err = query(ctx, conn, scope, probeIdentityPIDs(probes), holders)
	if err != nil {
		return contention, err
	}
	for _, row := range contention.raw {
		contention.qualifiedRead.raw.Locks = append(contention.qualifiedRead.raw.Locks, lockRow{PID: row.PID, Transaction: row.Transaction, LockType: row.LockType, Relation: row.Relation, Mode: row.Mode})
	}
	err = collector.finish(ctx, conn, &contention.qualifiedRead, scope, probes, true)
	return contention, err
}

func (contention qualifiedContention) applyingRows() []retryContention {
	var result []retryContention
	for _, qualified := range contention.qualifiedRead.applyingRows() {
		row := contention.raw[qualified.RowIndex]
		row.Incarnation = qualified.Key.incarnation
		result = append(result, row)
	}
	return result
}

func sampledApplyingIncarnations(reads []qualifiedRead) map[incarnationKey]bool {
	result := map[incarnationKey]bool{}
	for _, read := range reads {
		if read.fixture || read.readError != "" {
			continue
		}
		for key, evidence := range read.incarnation {
			if evidence.state == resolvedPresent && read.purpose[key] == purposeApplying {
				registration, preRead := read.ledgerStart.Registry[key]
				after, postRead := read.ledgerEnd.Registry[key]
				if preRead && postRead && registration.Purpose == purposeApplying && after.Purpose == purposeApplying && !read.ledgerStart.Pending && !read.ledgerEnd.Pending {
					if _, coherent := read.activity[key]; coherent && read.rawTransactions[key].coherent {
						result[key] = true
					}
				}
			}
		}
	}
	return result
}

func sampledApplyingBackends(reads []qualifiedRead) map[incarnationKey]bool {
	result := map[incarnationKey]bool{}
	for _, read := range reads {
		if read.fixture || read.readError != "" {
			continue
		}
		for key, evidence := range read.incarnation {
			if evidence.state == resolvedPresent && read.purpose[key] == purposeApplying {
				registration, preRead := read.ledgerStart.Registry[key]
				after, postRead := read.ledgerEnd.Registry[key]
				if preRead && postRead && registration.Purpose == purposeApplying && after.Purpose == purposeApplying && !read.ledgerStart.Pending && !read.ledgerEnd.Pending {
					if _, observed := read.activity[key]; observed {
						result[key] = true
					}
				}
			}
		}
	}
	return result
}

func (row auditRow) identity() backendIdentity {
	return backendIdentity{ServerStartMicros: row.ServerStartMicros, DatabaseOID: row.DatabaseOID, PID: row.PID, BackendStartMicros: row.BackendStartMicros}
}

func matchingAuditCoverage(reads []qualifiedRead, audit []auditRow, run, child string, candidates []finalIdentityCandidate) error {
	sampled := sampledApplyingBackends(reads)
	for _, row := range audit {
		if row.LockType != "relation" || row.Version == 0 {
			continue
		}
		key := incarnationKey{Run: run, Child: child, backendIdentity: row.identity()}
		if !validBackendIdentity(key.backendIdentity) || !sampled[key] && !matchingFinalIdentityCandidate(candidates, key) {
			return fmt.Errorf("missing independent same-child version coverage for child %s backend %d/%d server %d database %d", child, row.PID, row.BackendStartMicros, row.ServerStartMicros, row.DatabaseOID)
		}
	}
	return nil
}

type endEvidence struct {
	State           evidenceState
	At              time.Time
	ReadID          int
	UnresolvedReads []int
}

func endAfter(reads []qualifiedRead, key applyingTxKey, at time.Time) endEvidence {
	return endAfterStarted(reads, key, nil, at)
}

func endAfterStarted(reads []qualifiedRead, key applyingTxKey, xactStart *time.Time, at time.Time) endEvidence {
	end := endEvidence{}
	for _, read := range reads {
		if !read.raw.Start.After(at) {
			continue
		}
		switch stateForAuditTransaction(read, key, xactStart).state {
		case resolvedPresent:
		case resolvedAbsent:
			end.State, end.At, end.ReadID = resolvedAbsent, read.raw.End, read.readID
			return end
		default:
			end.UnresolvedReads = append(end.UnresolvedReads, read.readID)
		}
	}
	return end
}

func fixtureObservations(observations []observation) []qualifiedRead {
	polls := slices.Clone(observations)
	slices.SortStableFunc(polls, func(a, b observation) int { return a.Start.Compare(b.Start) })
	result := make([]qualifiedRead, len(polls))
	identities := transactionIdentities{}
	tracked := map[applyingTxKey]map[lockKey]bool{}
	for i, raw := range polls {
		read := qualifiedRead{raw: raw, fixture: true, readID: i + 1, incarnation: map[incarnationKey]stateEvidence{}, purpose: map[incarnationKey]connectionPurpose{},
			transaction: map[applyingTxKey]stateEvidence{}, locks: map[applyingTxKey]map[lockKey]stateEvidence{}, rowKeys: map[int]applyingTxKey{}, activity: map[incarnationKey]backendState{}}
		txIDs := raw.transactionIDs()
		aliases := identities.readResolved(raw, txIDs)
		for index, row := range raw.Locks {
			legacy := resolvedTransactionKey(row, txIDs[index], aliases, index)
			incarnation := incarnationKey{backendIdentity: backendIdentity{PID: row.PID}}
			key := applyingTxKey{incarnation: incarnation, transaction: legacy.transaction}
			read.incarnation[incarnation] = stateEvidence{state: resolvedPresent, readID: read.readID}
			read.purpose[incarnation] = purposeApplying
			read.rowKeys[index] = key
			evidence := read.transaction[key]
			evidence.state, evidence.readID = resolvedPresent, read.readID
			evidence.rowIndexes = append(evidence.rowIndexes, index)
			read.transaction[key] = evidence
			if tracked[key] == nil {
				tracked[key] = map[lockKey]bool{}
			}
			lock := lockKey{row.Relation, row.LockType, row.Mode}
			tracked[key][lock] = true
			if read.locks[key] == nil {
				read.locks[key] = map[lockKey]stateEvidence{}
			}
			read.locks[key][lock] = stateEvidence{state: resolvedPresent, readID: read.readID, rowIndexes: []int{index}}
		}
		for _, backend := range raw.Backends {
			read.activity[incarnationKey{backendIdentity: backendIdentity{PID: backend.PID}}] = backend
		}
		for key, locks := range tracked {
			if _, present := read.transaction[key]; !present {
				read.transaction[key] = stateEvidence{state: resolvedAbsent, readID: read.readID}
			}
			if read.locks[key] == nil {
				read.locks[key] = map[lockKey]stateEvidence{}
			}
			for lock := range locks {
				if _, present := read.locks[key][lock]; !present {
					read.locks[key][lock] = stateEvidence{state: resolvedAbsent, readID: read.readID}
				}
			}
		}
		result[i] = read
	}
	return result
}

func (evidence stateEvidence) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		State      evidenceState    `json:"state"`
		ReadID     int              `json:"read_id"`
		RowIndexes []int            `json:"row_indexes"`
		Reason     unresolvedReason `json:"reason"`
		Condition  string           `json:"condition,omitempty"`
	}{evidence.state, evidence.readID, evidence.rowIndexes, evidence.reason, evidence.reason.String()})
}

func (boundary ledgerBoundary) MarshalJSON() ([]byte, error) {
	type entry struct {
		Incarnation  incarnationKey        `json:"incarnation"`
		Registration ownershipRegistration `json:"registration"`
	}
	registry := make([]entry, 0, len(boundary.Registry))
	for _, key := range slices.SortedFunc(maps.Keys(boundary.Registry), compareIncarnations) {
		registry = append(registry, entry{key, boundary.Registry[key]})
	}
	return json.Marshal(struct {
		Size     int64   `json:"size"`
		Offset   int64   `json:"offset"`
		Sequence uint64  `json:"sequence"`
		Pending  bool    `json:"pending"`
		Registry []entry `json:"registry"`
	}{boundary.Size, boundary.Offset, boundary.Sequence, boundary.Pending, registry})
}

func compareIncarnations(a, b incarnationKey) int {
	switch {
	case a.Run < b.Run:
		return -1
	case a.Run > b.Run:
		return 1
	case a.Child < b.Child:
		return -1
	case a.Child > b.Child:
		return 1
	case a.ServerStartMicros < b.ServerStartMicros:
		return -1
	case a.ServerStartMicros > b.ServerStartMicros:
		return 1
	case a.DatabaseOID < b.DatabaseOID:
		return -1
	case a.DatabaseOID > b.DatabaseOID:
		return 1
	case a.PID < b.PID:
		return -1
	case a.PID > b.PID:
		return 1
	case a.BackendStartMicros < b.BackendStartMicros:
		return -1
	case a.BackendStartMicros > b.BackendStartMicros:
		return 1
	default:
		return 0
	}
}

func (read qualifiedRead) MarshalJSON() ([]byte, error) {
	type backendEntry struct {
		Incarnation    incarnationKey    `json:"incarnation"`
		Purpose        connectionPurpose `json:"purpose"`
		Evidence       stateEvidence     `json:"evidence"`
		Activity       *backendState     `json:"activity,omitempty"`
		RawTransaction *struct {
			Coherent      bool             `json:"coherent"`
			Empty         bool             `json:"empty"`
			Current       string           `json:"current"`
			NoCleared     bool             `json:"no_cleared"`
			EndedActivity bool             `json:"ended_activity"`
			XactStart     *time.Time       `json:"xact_start"`
			Reason        unresolvedReason `json:"reason"`
		} `json:"raw_transaction,omitempty"`
	}
	type lockEntry struct {
		Relation uint32        `json:"relation"`
		LockType string        `json:"locktype"`
		Mode     string        `json:"mode"`
		Evidence stateEvidence `json:"evidence"`
	}
	type transactionEntry struct {
		Incarnation   incarnationKey `json:"incarnation"`
		Transaction   string         `json:"transaction"`
		Evidence      stateEvidence  `json:"evidence"`
		Locks         []lockEntry    `json:"locks"`
		StartConflict *stateEvidence `json:"start_conflict,omitempty"`
	}
	backends := make([]backendEntry, 0, len(read.incarnation))
	for _, key := range slices.SortedFunc(maps.Keys(read.incarnation), compareIncarnations) {
		entry := backendEntry{Incarnation: key, Purpose: read.purpose[key], Evidence: read.incarnation[key]}
		if activity, ok := read.activity[key]; ok {
			entry.Activity = &activity
		}
		if raw, exists := read.rawTransactions[key]; exists {
			entry.RawTransaction = &struct {
				Coherent      bool             `json:"coherent"`
				Empty         bool             `json:"empty"`
				Current       string           `json:"current"`
				NoCleared     bool             `json:"no_cleared"`
				EndedActivity bool             `json:"ended_activity"`
				XactStart     *time.Time       `json:"xact_start"`
				Reason        unresolvedReason `json:"reason"`
			}{raw.coherent, raw.empty, raw.current, raw.noCleared, raw.endedActivity, raw.xactStart, raw.reason}
		}
		backends = append(backends, entry)
	}
	keys := slices.SortedFunc(maps.Keys(read.transaction), func(a, b applyingTxKey) int {
		if compared := compareIncarnations(a.incarnation, b.incarnation); compared != 0 {
			return compared
		}
		return strings.Compare(a.transaction, b.transaction)
	})
	transactions := make([]transactionEntry, 0, len(keys))
	for _, key := range keys {
		entry := transactionEntry{Incarnation: key.incarnation, Transaction: key.transaction, Evidence: read.transaction[key]}
		if conflict, exists := read.startConflicts[key]; exists {
			entry.StartConflict = &conflict
		}
		lockKeys := slices.SortedFunc(maps.Keys(read.locks[key]), func(a, b lockKey) int {
			if a.relation < b.relation {
				return -1
			}
			if a.relation > b.relation {
				return 1
			}
			if compared := strings.Compare(a.locktype, b.locktype); compared != 0 {
				return compared
			}
			return strings.Compare(a.mode, b.mode)
		})
		for _, lock := range lockKeys {
			entry.Locks = append(entry.Locks, lockEntry{lock.relation, lock.locktype, lock.mode, read.locks[key][lock]})
		}
		transactions = append(transactions, entry)
	}
	return json.Marshal(struct {
		Format       string              `json:"format"`
		Fixture      bool                `json:"fixture"`
		ReadID       int                 `json:"read_id"`
		ReadError    string              `json:"read_error,omitempty"`
		Raw          observation         `json:"raw"`
		RawClient    time.Time           `json:"raw_client"`
		Before       identityCensus      `json:"before"`
		After        identityCensus      `json:"after"`
		LedgerStart  ledgerBoundary      `json:"ledger_start"`
		LedgerEnd    ledgerBoundary      `json:"ledger_end"`
		Incarnations []backendEntry      `json:"incarnations"`
		Transactions []transactionEntry  `json:"transactions"`
		Rows         []rawRowAttribution `json:"rows"`
	}{"dispatch-migration-locks-ownership-evidence-v1", read.fixture, read.readID, read.readError, read.raw, read.raw.Client, read.before, read.after,
		read.ledgerStart, read.ledgerEnd, backends, transactions, read.rows})
}

func (contention qualifiedContention) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Raw      []retryContention `json:"raw"`
		Envelope qualifiedRead     `json:"envelope"`
	}{contention.raw, contention.qualifiedRead})
}

func (attribution rawRowAttribution) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		RowIndex    int              `json:"row_index"`
		PID         int32            `json:"pid"`
		Incarnation incarnationKey   `json:"incarnation"`
		State       evidenceState    `json:"state"`
		Reason      unresolvedReason `json:"reason"`
		Condition   string           `json:"condition,omitempty"`
	}{attribution.RowIndex, attribution.PID, attribution.Incarnation, attribution.State, attribution.Reason, attribution.Reason.String()})
}
