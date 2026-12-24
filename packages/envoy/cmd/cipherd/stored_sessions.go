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

// utcText is the SQL text of a timestamp column as an RFC 3339 UTC time.
func utcText(column string) string {
	return fmt.Sprintf(`to_char(%s at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')`, column)
}

func liveText(column string) string {
	return fmt.Sprintf(`case when %s <= now() then 'ended' else 'live' end`, column)
}

// Each column a session name is stored in, and row, the SQL text that describes one row holding
// a name: its key where the key is not the name itself, whether it is still live, and its time.
// The text names no session.
var storedSessionColumns = []struct{ table, column, row string }{
	{"enrollments", "session_id", `'id=' || id || ' ' || case when revoked_at is not null then 'revoked' when lease_expires_at <= now() then 'lease ended' else 'live' end || ' created=' || ` + utcText("created_at")},
	{"requests", "session_id", `'id=' || id || ' ' || state || ' created=' || ` + utcText("created_at")},
	{"oauth_session_bindings", "session", liveText("expires_at") + ` || ' expires=' || ` + utcText("expires_at")},
	{"oauth_pod_sessions", "session", `'pod_uid=' || pod_uid || ' ' || ` + liveText("expires_at") + ` || ' expires=' || ` + utcText("expires_at")},
	{"pod_session_registrars", "session_name", `'registered=' || ` + utcText("registered_at")},
	{"result_grants", "session", `'id=' || id || ' ' || ` + liveText("expires_at") + ` || ' created=' || ` + utcText("created_at")},
	{"approve_grants", "session", `'id=' || id || ' ' || ` + liveText("expires_at") + ` || ' created=' || ` + utcText("created_at")},
}

const (
	unusableStoredSessionsMessage = "broker: stored session names the session rule refuses"
	unusableStoredSessionMessage  = "broker: a stored session name the session rule refuses"
	// At most this many refused names get a line of their own, and this many rows each.
	maxDescribedUnusableSessions = 50
	maxUnusableSessionRows       = 10
)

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

// Read each distinct non-empty name once per column. The same invalid name in two columns
// requires two storage fixes, so it counts twice. Only the first maxDescribedUnusableSessions
// refused names are described; the returned count covers all of them.
func readUnusableStoredSessions(ctx context.Context, db *pgxpool.Pool) (int, []unusableStoredSession, error) {
	count := 0
	var described []unusableStoredSession
	for _, c := range storedSessionColumns {
		rows, err := db.Query(ctx, fmt.Sprintf(`select distinct %[2]s from %[1]s where %[2]s is not null and %[2]s <> ''`, c.table, c.column))
		if err != nil {
			return 0, nil, fmt.Errorf("read %s.%s: %w", c.table, c.column, err)
		}
		var refused []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return 0, nil, fmt.Errorf("read %s.%s: %w", c.table, c.column, err)
			}
			if !exchange.ValidStoredSession(name) {
				refused = append(refused, name)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, nil, fmt.Errorf("read %s.%s: %w", c.table, c.column, err)
		}
		count += len(refused)
		for _, name := range refused {
			if len(described) == maxDescribedUnusableSessions {
				break
			}
			d, err := describeUnusableStoredSession(ctx, db, c.table, c.column, c.row, name)
			if err != nil {
				return 0, nil, err
			}
			described = append(described, d)
		}
	}
	return count, described, nil
}

func describeUnusableStoredSession(ctx context.Context, db *pgxpool.Pool, table, column, row, name string) (unusableStoredSession, error) {
	sum := sha256.Sum256([]byte(name))
	d := unusableStoredSession{
		table: table, column: column, reason: unusableSessionReason(name),
		sha256: hex.EncodeToString(sum[:])[:12], bytes: len(name), runes: utf8.RuneCountInString(name),
	}
	if err := db.QueryRow(ctx, fmt.Sprintf(`select count(*) from %s where %s = $1`, table, column), name).Scan(&d.count); err != nil {
		return d, fmt.Errorf("count the rows of %s.%s that hold a refused name: %w", table, column, err)
	}
	rows, err := db.Query(ctx, fmt.Sprintf(`select %s from %s where %s = $1 order by 1 limit %d`, row, table, column, maxUnusableSessionRows), name)
	if err != nil {
		return d, fmt.Errorf("read the rows of %s.%s that hold a refused name: %w", table, column, err)
	}
	defer rows.Close()
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return d, fmt.Errorf("read the rows of %s.%s that hold a refused name: %w", table, column, err)
		}
		d.rows = append(d.rows, text)
	}
	if err := rows.Err(); err != nil {
		return d, fmt.Errorf("read the rows of %s.%s that hold a refused name: %w", table, column, err)
	}
	return d, nil
}

// A slow or failed census must not delay broker startup or publish a zero it did not read.
func logUnusableStoredSessions(ctx context.Context, db *pgxpool.Pool, registry *metrics.Registry, log *slog.Logger) {
	var value atomic.Int64
	value.Store(-1)
	registry.NewOptionalGaugeFunc("broker_unusable_stored_session_names",
		"Stored session names the session rule (exchange.ValidStoredSession) refuses, counted once at start; no sample until counted.",
		func() (int64, bool) {
			n := value.Load()
			return n, n >= 0
		})
	go func() {
		reading, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		n, described, err := readUnusableStoredSessions(reading, db)
		if err != nil {
			log.Warn("broker: the stored session names the session rule refuses could not be counted", "error", err)
			return
		}
		log.Info(unusableStoredSessionsMessage, "count", n)
		for _, d := range described {
			log.Info(unusableStoredSessionMessage, "table", d.table, "column", d.column, "reason", d.reason,
				"bytes", d.bytes, "runes", d.runes, "sha256", d.sha256, "rows", d.count, "examples", d.rows)
		}
		value.Store(int64(n))
	}()
}
