//go:build multiprocess

package main

import (
	"encoding/binary"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// closedStatement is one statement of a builder's statement-level record (pgrelay), as the
// closed-set judgments read it. Version names the closed file a build, cleanup or version record
// belongs to; UnnamedRecord is a version-table insert whose file the record cannot name; Granted is
// a mixed-key try's answer, nil when none came.
type closedStatement struct {
	Conn          int       `json:"conn"`
	PID           uint32    `json:"pid"`
	SQL           string    `json:"sql"`
	Start         time.Time `json:"start"`
	End           time.Time `json:"end"`
	Code          string    `json:"sqlstate,omitempty"`
	Version       int       `json:"closed_version,omitempty"`
	Change        bool      `json:"build_cleanup_or_version_record,omitempty"`
	Build         bool      `json:"build,omitempty"`
	Committed     bool      `json:"version_record_commit,omitempty"`
	UnnamedRecord bool      `json:"version_insert_file_unknown,omitempty"`
	MixedTry      bool      `json:"try_8330002,omitempty"`
	MixedHold     bool      `json:"blocking_lock_8330002,omitempty"`
	MixedOther    bool      `json:"other_lock_8330002,omitempty"`
	Granted       *bool     `json:"granted,omitempty"`
	Unlock        bool      `json:"unlock_8330002,omitempty"`
	Recorded61    bool      `json:"read_0061_recorded,omitempty"`
}

func (s closedStatement) refused() bool { return s.MixedTry && s.Granted != nil && !*s.Granted }

// mixedAttempt is an idle try or a blocking lock of 8330002; closedMixedAttempts also counts
// MixedOther, the key's other lock forms.
func (s closedStatement) mixedAttempt() bool { return s.MixedTry || s.MixedHold }

func closedStatements(r *pgrelay.Relay, indexes []closedIndex) []closedStatement {
	return classifyClosedStatements(r.Statements(), indexes)
}

// classifyClosedStatements reads a statement record connection by connection. A version-table
// insert's bound version, which closedCapture keeps, names its file; an insert with no kept version
// is an UnnamedRecord. Every insert pgmigrate.Record sends binds its version, so the predecessor's
// and head's inserts are each named. The insert's COMMIT is its file's record, and a ROLLBACK ends
// it. The predecessor sends its mixed-key try and unlock with the key bound as $1, which the record
// does not keep: they are its only statements of that text.
func classifyClosedStatements(sent []pgrelay.Statement, indexes []closedIndex) []closedStatement {
	var result []closedStatement
	closed := map[int]bool{}
	for _, index := range indexes {
		closed[index.Version] = true
	}
	recording := map[int]int{}
	for _, s := range sent {
		q := closedSQL(s.SQL)
		o := closedStatement{Conn: s.Conn, PID: s.PID, SQL: s.SQL, Start: s.Start, End: s.End, Code: s.Code}
		build, cleanup := strings.Contains(q, "create index concurrently"), strings.Contains(q, "drop index concurrently")
		for _, index := range indexes {
			if (build || cleanup) && strings.Contains(q, index.index) {
				o.Version, o.Change, o.Build = index.Version, true, build
			}
		}
		switch {
		case versionInsert.MatchString(q):
			version, named := boundVersion(s)
			if !named {
				o.UnnamedRecord = true
				break
			}
			recording[s.Conn] = version
			if closed[version] {
				o.Version, o.Change = version, true
			}
		case q == "commit":
			if version, ok := recording[s.Conn]; ok && closed[version] {
				o.Version, o.Committed = version, s.Code == ""
			}
			delete(recording, s.Conn)
		case q == "rollback":
			delete(recording, s.Conn)
		}
		o.MixedTry = q == "select pg_try_advisory_lock(8330002)" || q == "select pg_try_advisory_lock($1)"
		o.MixedHold = q == "select pg_advisory_lock(8330002)"
		o.Unlock = q == "select pg_advisory_unlock(8330002)" || q == "select pg_advisory_unlock($1)"
		o.MixedOther = !o.MixedTry && !o.MixedHold && strings.Contains(q, "advisory") && strings.Contains(q, "(8330002") && !strings.Contains(q, "unlock")
		if o.MixedTry && s.Code == "" && !s.End.IsZero() && len(s.Heads) == 1 {
			if value, ok := firstColumn(s.Heads[0]); ok && len(value) == 1 {
				granted := value[0] == 't' || value[0] == 1
				o.Granted = &granted
			}
		}
		if strings.HasPrefix(q, "select version") && strings.Contains(q, "from broker_schema_migrations") && s.Code == "" {
			for _, head := range s.Heads {
				o.Recorded61 = o.Recorded61 || versionColumn(head, s.Formats) == 61
			}
		}
		result = append(result, o)
	}
	return result
}

// closedSQL is a statement's text as the closed-set judgments match it: lower case, unquoted, its
// whitespace one space.
func closedSQL(sql string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(sql), `"`, "")), " ")
}

// versionInsert matches a closedSQL insert into the version table, schema-qualified or not.
var versionInsert = regexp.MustCompile(`insert into (\w+\.)?broker_schema_migrations\b`)

// versionTableInsert reports whether sql inserts into the version table.
func versionTableInsert(sql string) bool { return versionInsert.MatchString(closedSQL(sql)) }

// boundVersion reads a version-table insert's first bound parameter, its version, in its Bind's
// format; false when the record kept none.
func boundVersion(s pgrelay.Statement) (int, bool) {
	if len(s.Parameters) == 0 || s.Parameters[0].Value == nil {
		return 0, false
	}
	version, ok := decodeInteger(s.Parameters[0].Value, s.Parameters[0].Format == 1)
	return int(version), ok
}

// decodeInteger reads an integer column or parameter: an int4 or int8 in binary, or decimal text.
func decodeInteger(value []byte, binaryFormat bool) (int64, bool) {
	if !binaryFormat {
		n, err := strconv.ParseInt(string(value), 10, 64)
		return n, err == nil
	}
	switch len(value) {
	case 8:
		return int64(binary.BigEndian.Uint64(value)), true
	case 4:
		return int64(int32(binary.BigEndian.Uint32(value))), true
	}
	return 0, false
}

// firstColumn is the first column of a DataRow payload's head: its column count, then that column's
// length and bytes. A NULL or a column the head cut short answers false.
func firstColumn(head []byte) ([]byte, bool) {
	if len(head) < 6 || binary.BigEndian.Uint16(head) == 0 {
		return nil, false
	}
	n := int32(binary.BigEndian.Uint32(head[2:6]))
	if n < 0 || int(n) > len(head)-6 {
		return nil, false
	}
	return head[6 : 6+n], true
}

// versionColumn reads a version-table row's first column in the format its Bind asked for, -1 when
// it cannot.
func versionColumn(head []byte, formats []int16) int64 {
	value, ok := firstColumn(head)
	if !ok {
		return -1
	}
	version, ok := decodeInteger(value, len(formats) > 0 && formats[0] == 1)
	if !ok {
		return -1
	}
	return version
}

// closedBuildWindow is a record's first CREATE INDEX CONCURRENTLY of version, from its start to its
// answer (zero while it runs), and that file's committed version record.
func closedBuildWindow(statements []closedStatement, version int) (start, end, record time.Time) {
	for _, s := range statements {
		if s.Version != version {
			continue
		}
		if s.Build && start.IsZero() {
			start, end = s.Start, s.End
		}
		if s.Committed && record.IsZero() {
			record = s.End
		}
	}
	return start, end, record
}

// closedChanges counts version's build, cleanup and version-record statements that start in
// [from, until); a zero until has no end.
func closedChanges(statements []closedStatement, version int, from, until time.Time) int {
	n := 0
	for _, s := range statements {
		if s.Version == version && s.Change && !s.Start.Before(from) && (until.IsZero() || s.Start.Before(until)) {
			n++
		}
	}
	return n
}

// closedUnnamedRecords counts the version-table inserts of unknown file that start in
// [from, until); a zero until has no end. Any of them can be a 0061 record.
func closedUnnamedRecords(statements []closedStatement, from, until time.Time) int {
	n := 0
	for _, s := range statements {
		if s.UnnamedRecord && !s.Start.Before(from) && (until.IsZero() || s.Start.Before(until)) {
			n++
		}
	}
	return n
}

// closedRefused counts refused tries that start at or after from and are answered by until.
func closedRefused(statements []closedStatement, from, until time.Time) int {
	n := 0
	for _, s := range statements {
		if s.refused() && !s.Start.Before(from) && (until.IsZero() || !s.End.After(until)) {
			n++
		}
	}
	return n
}

// closedMixedAttempts counts the statements that take or ask for 8330002, in any lock form.
func closedMixedAttempts(statements []closedStatement) int {
	n := 0
	for _, s := range statements {
		if s.mixedAttempt() || s.MixedOther {
			n++
		}
	}
	return n
}

// closedVersionTableStatements counts the statements that name the version table: a boot's
// record without one is no record of its migration run.
func closedVersionTableStatements(statements []closedStatement) int {
	n := 0
	for _, s := range statements {
		if strings.Contains(closedSQL(s.SQL), "broker_schema_migrations") {
			n++
		}
	}
	return n
}

// closedMixedHold is the hold of 8330002 around version's build on that build's connection: from
// the granted try before the build to the unlock after it, zero where either is missing.
func closedMixedHold(statements []closedStatement, version int) (acquired, released time.Time) {
	conn, build := 0, time.Time{}
	for _, s := range statements {
		if s.Version == version && s.Build {
			conn, build = s.Conn, s.Start
			break
		}
	}
	if build.IsZero() {
		return time.Time{}, time.Time{}
	}
	for _, s := range statements {
		if s.Conn != conn {
			continue
		}
		if s.MixedTry && s.Granted != nil && *s.Granted && s.Start.Before(build) {
			acquired = s.Start
		}
		if s.Unlock && s.Start.After(build) && released.IsZero() {
			released = s.End
		}
	}
	if acquired.IsZero() {
		return time.Time{}, time.Time{}
	}
	return acquired, released
}

// closedRecheckCauses judges closed-set-recheck from explicit migrate's and the head boot's
// statement records alone. absent holds the causes that only withhold a PASS (withAbsent).
func closedRecheckCauses(explicit, boot []closedStatement, completed bool) (failed, unknown, absent []string, summary map[string]any) {
	acquired, released := closedMixedHold(explicit, 61)
	_, _, record := closedBuildWindow(explicit, 61)
	refused := closedRefused(boot, acquired, released)
	during := closedChanges(boot, 61, acquired, released)
	unnamed := closedUnnamedRecords(boot, acquired, released)
	after := 0
	if !record.IsZero() {
		after = closedChanges(boot, 61, record, time.Time{})
		unnamed += closedUnnamedRecords(boot, record, time.Time{})
	}
	if during > 0 {
		failed = append(failed, "the head boot sends a 0061 build, cleanup or version statement while explicit migrate holds 8330002")
	}
	if after > 0 {
		failed = append(failed, "the head boot sends a 0061 build, cleanup or version statement after explicit migrate's version record")
	}
	if !record.IsZero() && !released.IsZero() && !record.Before(released) {
		failed = append(failed, "explicit migrate released 8330002 before its 0061 version record committed")
	}
	if acquired.IsZero() || released.IsZero() || record.IsZero() {
		unknown = append(unknown, "explicit migrate's record shows no complete 8330002 hold around a recorded 0061 build")
	}
	if refused == 0 {
		unknown = append(unknown, "the head boot's record shows no refused try of 8330002 while explicit migrate holds it")
	}
	if unnamed > 0 {
		absent = append(absent, "the head boot sends a version-table insert of unknown file while explicit migrate holds 8330002 or after its 0061 record")
	}
	if !completed {
		absent = append(absent, "the processes did not complete the observation")
	}
	return failed, unknown, absent, map[string]any{"explicit_holds_8330002_from": acquired, "explicit_releases_8330002_at": released, "explicit_0061_record_at": record,
		"boot_refused_tries_during_hold": refused, "boot_0061_statements_during_hold": during, "boot_0061_statements_after_record": after,
		"boot_version_inserts_of_unknown_file": unnamed}
}

// closedExclusionCauses judges one start order of closed-set-builder-exclusion: the second
// builder's 0061 statements while the first builder's 0061 build runs, and, once that build ends,
// whether the second finds 0061 recorded. found is the second builder's read of a 0061 record
// after the first recorded it, or nil where that order does not read it. absent holds the causes
// that only withhold a PASS (withAbsent).
func closedExclusionCauses(first, second []closedStatement, completed bool, found *bool) (failed, unknown, absent []string, summary map[string]any) {
	start, end, record := closedBuildWindow(first, 61)
	overlap, unnamed := 0, 0
	if !start.IsZero() {
		overlap = closedChanges(second, 61, start, end)
		unnamed = closedUnnamedRecords(second, start, end)
	}
	if overlap > 0 {
		failed = append(failed, "a builder sends a 0061 build, cleanup or version statement while the other builder's 0061 build is active")
	}
	if unnamed > 0 {
		absent = append(absent, "a builder sends a version-table insert of unknown file while the other builder's 0061 build is active")
	}
	if start.IsZero() || end.IsZero() {
		unknown = append(unknown, "the first builder's record shows no complete 0061 build")
	}
	if record.IsZero() || !completed {
		absent = append(absent, "the builders did not complete the recorded-file witness")
	} else if found != nil && !*found {
		absent = append(absent, "the second builder's record shows no read of the recorded 0061")
	}
	return failed, unknown, absent, map[string]any{"first_0061_build_start": start, "first_0061_build_end": end, "first_0061_record": record, "second_0061_statements_during_build": overlap,
		"second_version_inserts_of_unknown_file_during_build": unnamed}
}

func awaitClosedProgress(t *testing.T, db *pgx.Conn, exited <-chan struct{}, app, index string) closedSession {
	t.Helper()
	return testwait.Until(t, "a progress row for "+app+"'s held "+index, func() (closedSession, bool) {
		s := readClosedSession(t, db, app, index)
		var progress bool
		if s.Build {
			if err := db.QueryRow(testwait.Context(t), "select exists(select from pg_stat_progress_create_index where pid=$1)", s.PID).Scan(&progress); err != nil {
				t.Fatal(err)
			}
		}
		if progress {
			return s, true
		}
		select {
		case <-exited:
			return s, true
		default:
			return s, false
		}
	})
}

// awaitClosedAttempt waits for the second refused try of 8330002 in r's record, a 0061 statement
// there, a wait on that key that waiting reports, or exited.
func awaitClosedAttempt(t *testing.T, exited <-chan struct{}, r *pgrelay.Relay, indexes []closedIndex, waiting func() bool) {
	t.Helper()
	testwait.Until(t, "a refused try of 8330002, a wait on it or a competing 0061 statement", func() (bool, bool) {
		statements := closedStatements(r, indexes)
		if closedRefused(statements, time.Time{}, time.Time{}) >= 2 || closedChanges(statements, 61, time.Time{}, time.Time{}) > 0 || waiting() {
			return true, true
		}
		select {
		case <-exited:
			return false, true
		default:
			return false, false
		}
	})
}

// closedHealth waits for p's listening line and its first /healthz 200, and answers when that
// answer came, zero when p exited first.
func closedHealth(t *testing.T, p *brokerProcess) time.Time {
	t.Helper()
	ctx := testwait.Context(t)
	if listenedWithin(ctx, p) && healthWithin(ctx, p.Addr) {
		return time.Now()
	}
	return time.Time{}
}

func stopClosedBoot(t *testing.T, p *brokerProcess) {
	t.Helper()
	select {
	case <-p.Exited:
	default:
		p.Terminate(t)
	}
	p.WaitExit(t, "the closed-set serving boot")
}

func TestClosedStatementsReadEachBuildersOwnClosedSetWork(t *testing.T) {
	t.Parallel()
	at := time.Unix(2000, 0)
	tick := func(ms int) time.Time { return at.Add(time.Duration(ms) * time.Millisecond) }
	indexes := []closedIndex{
		{Migration: pgmigrate.Migration{Version: 61}, index: "oauth_access_tokens_signin"},
		{Migration: pgmigrate.Migration{Version: 62}, index: "launcher_credentials_thumbprint"},
	}
	row := func(value []byte) [][]byte { return [][]byte{pgrelay.EncodeDataRow([][]byte{value})} }
	sent := []pgrelay.Statement{
		{Conn: 1, SQL: "select pg_try_advisory_lock($1)", Start: tick(0), End: tick(1), Heads: row([]byte("f"))},
		{Conn: 2, SQL: "select pg_try_advisory_lock(8330002)", Start: tick(2), End: tick(3), Formats: []int16{1}, Heads: row([]byte{1})},
		{Conn: 2, SQL: "-- pgmigrate:non-transactional\ncreate index concurrently if not exists oauth_access_tokens_signin on oauth_access_tokens (person_id)", Start: tick(4), End: tick(40)},
		{Conn: 2, SQL: `insert into "broker_schema_migrations" (version, name, checksum, applied_checksum) values ($1::bigint, $2, $3, $4)`, Start: tick(41), End: tick(42),
			Parameters: []pgrelay.Parameter{{Format: 1, Value: binary.BigEndian.AppendUint64(nil, 61)}}},
		{Conn: 2, SQL: "commit", Start: tick(43), End: tick(44)},
		{Conn: 2, SQL: "select pg_advisory_unlock(8330002)", Start: tick(45), End: tick(46)},
		{Conn: 2, SQL: "create table if not exists broker_schema_migrations (version bigint primary key)", Start: tick(47), End: tick(48)},
		{Conn: 2, SQL: `insert into "broker_schema_migrations" (version, name, checksum, applied_checksum) values ($1::bigint, $2, $3, $4)`, Start: tick(49), End: tick(50),
			Parameters: []pgrelay.Parameter{{Format: 1, Value: binary.BigEndian.AppendUint64(nil, 20261205000000)}}},
		{Conn: 2, SQL: "commit", Start: tick(51), End: tick(52)},
		{Conn: 1, SQL: `select version, name, checksum, applied_checksum from "broker_schema_migrations" order by version`, Start: tick(53), End: tick(54), Heads: row([]byte("61"))},
		{Conn: 1, SQL: `drop index concurrently if exists "public"."oauth_access_tokens_signin"`, Start: tick(55), End: tick(56)},
		{Conn: 3, SQL: "select pg_advisory_lock(8330002)", Start: tick(57)},
		{Conn: 4, SQL: `insert into "public"."broker_schema_migrations" (version, name) values ($1::bigint, $2) on conflict do nothing`, Start: tick(58), End: tick(59)},
		{Conn: 5, SQL: "create index concurrently if not exists maintenance_probe_index on maintenance_probe_source (id)", Start: tick(60), End: tick(61)},
		{Conn: 5, SQL: `insert into "broker_schema_migrations" (version, name, checksum, applied_checksum) values ($1::bigint, $2, $3, $4)`, Start: tick(62), End: tick(63),
			Parameters: []pgrelay.Parameter{{Format: 0, Value: []byte("20261206000001")}}},
		{Conn: 5, SQL: "commit", Start: tick(64), End: tick(65)},
		{Conn: 6, SQL: "select pg_advisory_xact_lock(8330002)", Start: tick(66), End: tick(67)},
		{Conn: 6, SQL: "select pg_advisory_unlock(8330002)", Start: tick(68), End: tick(69)},
		{Conn: 7, SQL: "create table if not exists broker_schema_migrations (version bigint primary key)", Start: tick(70), End: tick(71)},
		{Conn: 7, SQL: `insert into "broker_schema_migrations" (version, name, checksum, applied_checksum) values ($1::int4, $2, $3, $4)`, Start: tick(72), End: tick(73),
			Parameters: []pgrelay.Parameter{{Format: 1, Value: binary.BigEndian.AppendUint32(nil, 62)}}},
		{Conn: 7, SQL: "commit", Start: tick(74), End: tick(75)},
		{Conn: 8, SQL: `insert into "broker_schema_migrations" (version, name, checksum, applied_checksum) values ($1::bigint, $2, $3, $4)`, Start: tick(76), End: tick(77),
			Parameters: []pgrelay.Parameter{{Format: 0, Value: []byte("61")}}},
		{Conn: 8, SQL: "commit", Start: tick(78), End: tick(79)},
		{Conn: 9, SQL: "create index concurrently if not exists launcher_credentials_thumbprint on launcher_credentials (key_thumbprint)", Start: tick(80), End: tick(81)},
		{Conn: 9, SQL: `insert into "broker_schema_migrations" (version, name, checksum, applied_checksum) values ($1::bigint, $2, $3, $4)`, Start: tick(82), End: tick(83)},
		{Conn: 9, SQL: "commit", Start: tick(84), End: tick(85)},
	}
	got := classifyClosedStatements(sent, indexes)
	if !got[0].refused() || got[1].refused() || got[1].Granted == nil || !*got[1].Granted {
		t.Errorf("the predecessor's text 'f' try must read refused and head's binary true try granted; got %+v and %+v", got[0], got[1])
	}
	if !got[2].Build || got[2].Version != 61 || !got[3].Change || got[3].Version != 61 || !got[4].Committed || got[4].Version != 61 || !got[5].Unlock {
		t.Errorf("the 0061 build, its version insert, its commit and the unlock are misread: %+v", got[2:6])
	}
	if got[7].Change || got[8].Committed || got[7].UnnamedRecord || got[3].UnnamedRecord {
		t.Errorf("a transactional step's insert binding a timestamped version is no closed-set record: %+v", got[7:9])
	}
	if !got[12].UnnamedRecord {
		t.Errorf("a version-table insert whose record kept no version has a file the record cannot name: %+v", got[12])
	}
	if got[14].UnnamedRecord || got[14].Change || got[15].Committed || got[15].Version != 0 {
		t.Errorf("an insert binding a timestamped version in text is no closed-set record: %+v", got[14:16])
	}
	if got[19].Version != 62 || !got[19].Change || !got[20].Committed || got[20].Version != 62 {
		t.Errorf("an insert binding 0062's version as a binary int4 is a 0062 record: %+v", got[19:21])
	}
	if got[21].Version != 61 || !got[21].Change || got[21].UnnamedRecord || !got[22].Committed || got[22].Version != 61 {
		t.Errorf("an insert binding 0061's version is a 0061 record on any connection: %+v", got[21:23])
	}
	if !got[23].Build || got[23].Version != 62 || !got[24].UnnamedRecord || got[24].Change || got[25].Committed {
		t.Errorf("an insert with no kept version after a closed build is of unknown file, not that build's record: %+v", got[23:26])
	}
	if !got[16].MixedOther || got[17].MixedOther || closedMixedAttempts(got[16:18]) != 1 {
		t.Errorf("a transaction-level lock of 8330002 is a take of that key, and its unlock is none: %+v", got[16:])
	}
	if closedVersionTableStatements(got[9:10]) != 1 || closedVersionTableStatements(got[10:12]) != 0 {
		t.Errorf("a read of the version table is a version-table statement, and a cleanup or a lock is none")
	}
	if !got[9].Recorded61 || got[10].Version != 61 || !got[10].Change || got[10].Build {
		t.Errorf("a read of the recorded 0061 and its cleanup are misread: %+v", got[9:11])
	}
	if !got[11].MixedHold || !got[11].mixedAttempt() {
		t.Errorf("a blocking 8330002 lock is an attempt of that key: %+v", got[11])
	}
	if start, end, record := closedBuildWindow(got, 61); !start.Equal(tick(4)) || !end.Equal(tick(40)) || !record.Equal(tick(44)) {
		t.Errorf("0061's build window = %v..%v recorded %v", start, end, record)
	}
	if acquired, released := closedMixedHold(got, 61); !acquired.Equal(tick(2)) || !released.Equal(tick(46)) {
		t.Errorf("0061's mixed-key hold = %v..%v", acquired, released)
	}
}

func TestClosedRecheckIsDecidedByTheBootsStatementRecord(t *testing.T) {
	t.Parallel()
	at := time.Unix(3000, 0)
	tick := func(ms int) time.Time { return at.Add(time.Duration(ms) * time.Millisecond) }
	granted, refused := true, false
	explicit := []closedStatement{
		{Conn: 1, MixedTry: true, Granted: &granted, Start: tick(0), End: tick(1)},
		{Conn: 1, Version: 61, Change: true, Build: true, Start: tick(2), End: tick(100)},
		{Conn: 1, Version: 61, Change: true, Start: tick(101), End: tick(102)},
		{Conn: 1, Version: 61, Committed: true, Start: tick(103), End: tick(104)},
		{Conn: 1, Unlock: true, Start: tick(105), End: tick(106)},
	}
	wait := closedStatement{Conn: 2, MixedTry: true, Granted: &refused, Start: tick(50), End: tick(51)}
	for _, c := range []struct {
		name     string
		explicit []closedStatement
		boot     []closedStatement
		done     bool
		want     auditStatus
	}{
		{"waits and skips", explicit, []closedStatement{wait}, true, auditPass},
		{"rebuilds after the record", explicit, []closedStatement{wait, {Conn: 2, Version: 61, Change: true, Build: true, Start: tick(120)}}, true, auditFail},
		{"rebuilds after the record and exits nonzero", explicit, []closedStatement{wait, {Conn: 2, Version: 61, Change: true, Build: true, Start: tick(120)}}, false, auditFail},
		{"builds during the hold", explicit, []closedStatement{wait, {Conn: 2, Version: 61, Change: true, Build: true, Start: tick(60)}}, true, auditFail},
		{"builds during the hold beside a version insert of unknown file", explicit, []closedStatement{wait, {Conn: 2, Version: 61, Change: true, Build: true, Start: tick(60)}, {Conn: 3, UnnamedRecord: true, Start: tick(70)}}, true, auditFail},
		{"no refused try", explicit, nil, true, auditUnknown},
		{"explicit releases before recording", []closedStatement{explicit[0], explicit[1], {Conn: 1, Unlock: true, Start: tick(101), End: tick(102)}, {Conn: 1, Version: 61, Committed: true, Start: tick(103), End: tick(104)}}, []closedStatement{wait}, true, auditFail},
		{"process failure alone", explicit, []closedStatement{wait}, false, auditUnknown},
		{"version insert of unknown file during the hold", explicit, []closedStatement{wait, {Conn: 2, UnnamedRecord: true, Start: tick(60)}}, true, auditUnknown},
		{"version insert of unknown file after the record", explicit, []closedStatement{wait, {Conn: 2, UnnamedRecord: true, Start: tick(120)}}, true, auditUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			failed, unknown, absent, _ := closedRecheckCauses(c.explicit, c.boot, c.done)
			if got := raceVerdict(failed, withAbsent(failed, unknown, absent)); got != c.want {
				t.Errorf("closed-set-recheck = %s, want %s; failed %q unknown %q absent %q", got, c.want, failed, unknown, absent)
			}
		})
	}
}

func TestClosedExclusionIsDecidedByTheSecondBuildersStatementRecord(t *testing.T) {
	t.Parallel()
	at := time.Unix(4000, 0)
	tick := func(ms int) time.Time { return at.Add(time.Duration(ms) * time.Millisecond) }
	first := []closedStatement{
		{Conn: 1, Version: 61, Change: true, Build: true, Start: tick(0), End: tick(100)},
		{Conn: 1, Version: 61, Committed: true, Start: tick(101), End: tick(102)},
	}
	yes, no := true, false
	for _, c := range []struct {
		name   string
		second []closedStatement
		done   bool
		found  *bool
		want   auditStatus
	}{
		{"waits then finds 0061 recorded", nil, true, &yes, auditPass},
		{"boot-first order reads nothing it needs", nil, true, nil, auditPass},
		{"never reads the record", nil, true, &no, auditUnknown},
		{"builds beside the first", []closedStatement{{Version: 61, Change: true, Build: true, Start: tick(50)}}, false, &no, auditFail},
		{"builds beside the first and a version insert of unknown file", []closedStatement{{Version: 61, Change: true, Build: true, Start: tick(50)}, {UnnamedRecord: true, Start: tick(60)}}, true, &yes, auditFail},
		{"cleans up beside the first", []closedStatement{{Version: 61, Change: true, Start: tick(50)}}, true, &yes, auditFail},
		{"builds after the first build", []closedStatement{{Version: 61, Change: true, Build: true, Start: tick(150)}}, true, &yes, auditPass},
		{"process failure alone", nil, false, &yes, auditUnknown},
		{"version insert of unknown file beside the first", []closedStatement{{UnnamedRecord: true, Start: tick(50)}}, true, &yes, auditUnknown},
		{"version insert of unknown file after the first build", []closedStatement{{UnnamedRecord: true, Start: tick(150)}}, true, &yes, auditPass},
	} {
		t.Run(c.name, func(t *testing.T) {
			failed, unknown, absent, _ := closedExclusionCauses(first, c.second, c.done, c.found)
			if got := raceVerdict(failed, withAbsent(failed, unknown, absent)); got != c.want {
				t.Errorf("closed-set-builder-exclusion = %s, want %s; failed %q unknown %q absent %q", got, c.want, failed, unknown, absent)
			}
		})
	}
}
