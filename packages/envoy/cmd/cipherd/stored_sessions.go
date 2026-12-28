package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/metrics"
)

// utcText is the SQL text of a timestamp column as an RFC 3339 UTC time, `infinity` for an
// unbounded one (to_char gives none) and `-` for none.
func utcText(column string) string {
	return fmt.Sprintf(`coalesce(to_char(%[1]s at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), %[1]s::text, '-')`, column)
}

// Each column a session name is stored in, and row, the SQL text that describes one row holding
// a name: its key where the key is not the name itself, and the stored facts a cleanup reads
// (state and times). It reports what the row holds and judges no liveness, and names no session.
var storedSessionColumns = []storedSessionColumn{
	{"enrollments", "session_id", `concat('id=', id, ' revoked=', ` + utcText("revoked_at") + `, ' lease_expires=', ` + utcText("lease_expires_at") + `, ' created=', ` + utcText("created_at") + `)`},
	{"requests", "session_id", `concat('id=', id, ' state=', state, ' created=', ` + utcText("created_at") + `)`},
	{"oauth_session_bindings", "session", `concat('expires=', ` + utcText("expires_at") + `)`},
	{"oauth_pod_sessions", "session", `concat('pod_uid=', pod_uid, ' expires=', ` + utcText("expires_at") + `)`},
	{"pod_session_registrars", "session_name", `concat('registered=', ` + utcText("registered_at") + `)`},
	{"result_grants", "session", `concat('id=', id, ' expires=', ` + utcText("expires_at") + `, ' created=', ` + utcText("created_at") + `)`},
	{"approve_grants", "session", `concat('id=', id, ' credential=', credential_id, ' expires=', ` + utcText("expires_at") + `, ' created=', ` + utcText("created_at") + `)`},
}

// The columns of the same kind in the NATS login's database (internal/cipher/logindb).
var loginStoredSessionColumns = []storedSessionColumn{
	{"session_paths", "session", `concat('path=', path, ' used=', ` + utcText("used_at") + `)`},
	{"session_path_changes", "session", `concat('place=', place, ' transfer=', transfer, ' at=', ` + utcText("at") + `)`},
	{"session_lists", "session", `concat('ends=', ` + utcText("ends_at") + `)`},
	{"session_path_refusals", "session", `concat('transfer=', transfer, ' to=', to_path, ' error=', error, ' at=', ` + utcText("at") + `)`},
}

const (
	unusableStoredSessionsMessage = "broker: stored session names the session rule refuses"
	unusableStoredSessionMessage  = "broker: a stored session name the session rule refuses"
	// At most this many refused names get a line of their own, and this many rows each.
	maxDescribedUnusableSessions = 50
	maxUnusableSessionRows       = 10
)

// sessionDigestSQL is the SQL text of a stored name's SHA-256 in hex, which equals sessionDigest
// of the same name: the database holds text as UTF-8. The census finds a refused name's rows by
// it, so no query sends a refused name back to the database, whose logs can print parameters.
const sessionDigestSQL = `encode(sha256(convert_to(%s, 'UTF8')), 'hex')`

func sessionDigest(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])
}

type storedSessionColumn struct{ table, column, row string }

// storedSessions is the columns of one database.
type storedSessions struct {
	db      *pgxpool.Pool
	columns []storedSessionColumn
}

func everyStoredSession(broker *pgxpool.Pool, login *loginDatabase) []storedSessions {
	return []storedSessions{{broker, storedSessionColumns}, {login.Pool, loginStoredSessionColumns}}
}

// refusedStoredSession is one distinct refused name in one column, kept only to describe it.
type refusedStoredSession struct {
	db *pgxpool.Pool
	storedSessionColumn
	name string
}

// unusableStoredSession describes one distinct refused name in one column without the name: its
// SHA-256, its length, why the rule refuses it, and the rows that hold it.
type unusableStoredSession struct {
	table, column, reason, sha256 string
	bytes, runes, count           int
	rows                          []string
}

// unusableSessionReason says which part of the session rule (exchange.ValidStoredSession) the
// name fails. The census reads no empty name.
func unusableSessionReason(name string) string {
	switch {
	case len(name) > exchange.MaxSessionBytes:
		return fmt.Sprintf("more than %d bytes", exchange.MaxSessionBytes)
	case !utf8.ValidString(name):
		return "not UTF-8"
	case strings.ContainsAny(name, "*>"):
		return "holds * or >"
	}
	for _, r := range name {
		if unicode.IsSpace(r) {
			return "holds white space"
		}
		if !unicode.IsPrint(r) {
			return "holds a character that does not print"
		}
	}
	if name == oauthwire.PersonPodSessionPrefix {
		return "a person's pod prefix alone"
	}
	return "refused by the session rule"
}

// Count each distinct non-empty name once per column. The same invalid name in two columns
// requires two storage fixes, so it counts twice. The first maxDescribedUnusableSessions refused
// names are kept to be described; the count covers all of them.
func countUnusableStoredSessions(ctx context.Context, stored storedSessions) (int, []refusedStoredSession, error) {
	count := 0
	var kept []refusedStoredSession
	for _, c := range stored.columns {
		rows, err := stored.db.Query(ctx, fmt.Sprintf(`select distinct %[2]s from %[1]s where %[2]s is not null and %[2]s <> ''`, c.table, c.column))
		if err != nil {
			return 0, nil, fmt.Errorf("read %s.%s: %w", c.table, c.column, err)
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return 0, nil, fmt.Errorf("read %s.%s: %w", c.table, c.column, err)
			}
			if exchange.ValidStoredSession(name) {
				continue
			}
			count++
			if len(kept) < maxDescribedUnusableSessions {
				kept = append(kept, refusedStoredSession{db: stored.db, storedSessionColumn: c, name: name})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, nil, fmt.Errorf("read %s.%s: %w", c.table, c.column, err)
		}
	}
	return count, kept, nil
}

// describeUnusableStoredSession reads, in one query, how many rows of the column hold the name and
// up to maxUnusableSessionRows of them, found by the name's SHA-256.
func describeUnusableStoredSession(ctx context.Context, r refusedStoredSession) (unusableStoredSession, error) {
	digest := sessionDigest(r.name)
	d := unusableStoredSession{
		table: r.table, column: r.column, reason: unusableSessionReason(r.name),
		sha256: digest[:12], bytes: len(r.name), runes: utf8.RuneCountInString(r.name),
	}
	query := fmt.Sprintf(`select count(*) over (), %s from %s where `+sessionDigestSQL+` = $1 order by 2 limit %d`,
		r.row, r.table, r.column, maxUnusableSessionRows)
	rows, err := r.db.Query(ctx, query, digest)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var text string
		if err := rows.Scan(&d.count, &text); err != nil {
			return d, err
		}
		d.rows = append(d.rows, text)
	}
	return d, rows.Err()
}

// A slow or failed census must not delay broker startup or publish a zero it did not read. The
// count and the gauge come first; a name that cannot be described gets a warning of its own and
// leaves the count standing. It waits for the login's database, so the count covers both.
func logUnusableStoredSessions(ctx context.Context, broker *pgxpool.Pool, login *loginDatabase, registry *metrics.Registry, log *slog.Logger) {
	var value atomic.Int64
	value.Store(-1)
	registry.NewOptionalGaugeFunc("broker_unusable_stored_session_names",
		"Stored session names the session rule (exchange.ValidStoredSession) refuses, counted once at start; no sample until counted.",
		func() (int64, bool) {
			n := value.Load()
			return n, n >= 0
		})
	go func() {
		select {
		case <-login.ready:
		case <-ctx.Done():
			return
		}
		reading, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		n := 0
		var refused []refusedStoredSession
		for _, stored := range everyStoredSession(broker, login) {
			counted, names, err := countUnusableStoredSessions(reading, stored)
			if err != nil {
				log.Warn("broker: the stored session names the session rule refuses could not be counted", "error", err)
				return
			}
			n += counted
			refused = append(refused, names...)
		}
		refused = refused[:min(len(refused), maxDescribedUnusableSessions)]
		log.Info(unusableStoredSessionsMessage, "count", n)
		value.Store(int64(n))
		for _, r := range refused {
			d, err := describeUnusableStoredSession(reading, r)
			if err != nil {
				log.Warn("broker: a stored session name the session rule refuses could not be described",
					"table", d.table, "column", d.column, "sha256", d.sha256, "error", err)
				continue
			}
			log.Info(unusableStoredSessionMessage, "table", d.table, "column", d.column, "reason", d.reason,
				"bytes", d.bytes, "runes", d.runes, "sha256", d.sha256, "rows", d.count, "examples", d.rows)
		}
	}()
}
