//go:build multiprocess

package main

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// exportActionBound is how long the storage-failure case waits for a restarted exporter to reach
// the storage or database action the case armed. The exporter's first round runs when the broker
// starts and a failed round runs again at the next 60-second tick; in the passing CI runs the
// whole case took 33 to 62 s, so five minutes covers several rounds, and the bound keeps a stuck
// arm from spending the child's whole time.
const exportActionBound = 5 * time.Minute

// exportNetworkProperties are the properties the storage-failure case judges. A stall at its
// failed index create or at its held upload leaves each of them still owed; at the
// compare-and-set crash and the lost create answer, replay-reconciles alone is.
var exportNetworkProperties = []string{"release-availability", "no-source-during-output", "work-pool-release", "page-bound-before-connection", "replay-reconciles"}

// exportStallReadBound is the longest each database read of stallEvidence may take. Each ends by
// then, or at r.ctx's end when that is sooner, so the four reads spend at most 20 s, and never what
// is left of the child's deadline before its margin, which the later cases need. A read its bound
// cuts records <key>_read_failed, as any failed read does.
const exportStallReadBound = 5 * time.Second

// exportAwaitAction receives values from ch until keep accepts one, or accepts the first when keep
// is nil. All values share exportActionBound, or what is left of the child's deadline less
// testwait.Margin when that is sooner. At the bound it checks for ready values once more. It never
// fails r.t: a stall is its caller's to record. keep releases any hold it rejects.
func exportAwaitAction[T any](r *exportRig, ch <-chan T, keep func(T) bool) (T, bool) {
	bound := time.NewTimer(testwait.Bounded(r.t, exportActionBound, testwait.Margin))
	defer bound.Stop()
	for passed := false; ; {
		var value T
		if passed {
			// Take a value that came beside the timer, without waiting again after a rejection.
			select {
			case value = <-ch:
			default:
				var zero T
				return zero, false
			}
		} else {
			select {
			case value = <-ch:
			case <-bound.C:
				passed = true
				continue
			}
		}
		if keep == nil || keep(value) {
			return value, true
		}
	}
}

// actionStalled records each of owed UNKNOWN in exporter-action-stalled when broker 0's exporter,
// started at since with the storage stand at its from'th call, did not reach what within
// exportActionBound, with stallEvidence over rows, the rows the case appended and expects, beside
// it; then it crashes broker 0. The caller releases what it armed for the wait.
func (r *exportRig) actionStalled(what string, owed []string, since time.Time, from int, rows []audit.Cursor) {
	evidence := r.stallEvidence(0, since, from, rows)
	evidence["waited_for"] = what
	for _, property := range owed {
		r.x.unknownWith(property, "exporter-action-stalled", "the restarted exporter reaches "+what+" within five minutes", "the restarted exporter did not reach "+what+" before the action or binary-deadline bound", evidence)
	}
	r.stop(0, true)
}

// stallEvidence is what the exporter of broker slot did since since: whether the broker still runs
// and logged its export on, how many times it logged each audit message and the class of each
// failed round, its relay's source transactions from since by kind and how many are still open,
// and the storage stand's calls from storageFrom by method, object class and status (0 for a call
// still unanswered). Beside that it reads, on r.db and each within exportStallReadBound, the
// snapshot horizon and how many of rows sit below its xmin, the server's transaction ID holders,
// its ungranted lock requests by kind and relation, and the slot's broker backends in the rig's
// database. Every value is a count, a duration, a boolean, a constant log message, a class name or
// a catalog name: no query text, row body, log field but the message, error text, key or token. A
// read that fails records <key>_read_failed and none of its error, and the other keys are still
// recorded.
func (r *exportRig) stallEvidence(slot int, since time.Time, storageFrom int, rows []audit.Cursor) map[string]any {
	evidence := map[string]any{"waited_seconds": time.Since(since).Seconds()}
	log, running := "", false
	if b := r.brokers[slot]; b != nil {
		log = b.p.Log()
		select {
		case <-b.p.Exited:
		default:
			running = true
		}
	}
	messages := map[string]int{}
	for line := range strings.Lines(log) {
		if record, ok := logRecord(line); ok {
			if message, _ := record["message"].(string); strings.HasPrefix(message, "audit ") {
				messages[message]++
			}
		}
	}
	evidence["broker_running"] = running
	evidence["export_on_logged"] = messages["audit export on"] > 0
	evidence["log_messages"] = messages
	evidence["failed_round_classes"] = auditFailedRoundClasses(log, 0)
	kinds, open := map[string]int{}, 0
	for _, tx := range r.relays[slot].Transactions() {
		if tx.Begin.Before(since) {
			continue
		}
		kind := sourceKindOf(tx)
		if kind == "" {
			kind = "other"
		}
		kinds[kind]++
		if tx.End.IsZero() {
			open++
		}
	}
	evidence["source_transactions"] = map[string]any{"kinds": kinds, "open": open}
	calls := map[string]int{}
	for _, call := range r.storage.callsSince(storageFrom) {
		calls[call.Method+" "+exportStorageClass(call.Key)+" "+strconv.Itoa(call.Status)]++
	}
	evidence["storage_calls"] = calls
	xids := make([]string, len(rows))
	for i, c := range rows {
		xids[i] = strconv.FormatUint(c.XactID, 10)
	}
	var xmin, xmax string
	var below int
	ctx, cancel := context.WithTimeout(r.ctx, exportStallReadBound)
	err := r.db.QueryRow(ctx, `select pg_snapshot_xmin(s)::text, pg_snapshot_xmax(s)::text,
		(select count(*) from unnest($1::text[]::xid8[]) x where x < pg_snapshot_xmin(s))
		from pg_current_snapshot() s`, xids).Scan(&xmin, &xmax, &below)
	cancel()
	if err != nil {
		evidence["snapshot_read_failed"] = true
	} else {
		evidence["snapshot_xmin"], evidence["snapshot_xmax"], evidence["rows_below_xmin"] = xmin, xmax, below
	}
	r.stallRows(evidence, "xid_holders", `select backend_type, coalesce(application_name, '') as application_name,
		coalesce(state, '') as state, coalesce(wait_event_type, '') as wait_event_type, coalesce(wait_event, '') as wait_event,
		floor(extract(epoch from now() - xact_start))::bigint as xact_age_seconds,
		coalesce(datname = current_database(), false) as this_database
		from pg_stat_activity where backend_xid is not null and pid <> pg_backend_pid()
		order by xact_start nulls last limit 20`)
	r.stallRows(evidence, "waiting_locks", `select locktype, mode, coalesce(relation::regclass::text, '') as relation, count(*) as count
		from pg_locks where not granted group by 1, 2, 3 order by 4 desc, 1, 2, 3 limit 20`)
	// The first keyword alone, letters only, so no word of the statement after it is kept.
	r.stallRows(evidence, "exporter_backends", `select coalesce(state, '') as state, coalesce(wait_event_type, '') as wait_event_type,
		coalesce(wait_event, '') as wait_event, floor(extract(epoch from now() - xact_start))::bigint as xact_age_seconds,
		backend_xid is not null as holds_xid, coalesce(substring(lower(query) from '^\s*([a-z]+)'), '') as first_keyword
		from pg_stat_activity where datname = current_database() and application_name = $1 order by backend_start`,
		"audit-runtime-"+strconv.Itoa(slot))
	return evidence
}

// stallRows sets evidence[key] to the rows query reads on r.db within exportStallReadBound, each a
// map of its columns by name, or <key>_read_failed when the read fails, keeping none of the error.
func (r *exportRig) stallRows(evidence map[string]any, key, query string, args ...any) {
	ctx, cancel := context.WithTimeout(r.ctx, exportStallReadBound)
	defer cancel()
	// CollectRows closes rows and answers the error Query met, which pgx keeps in rows too.
	rows, _ := r.db.Query(ctx, query, args...)
	read, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		evidence[key+"_read_failed"] = true
		return
	}
	evidence[key] = read
}

// exportStorageClass is the class of the object key a storage call named, as exportObjectBounds
// counts objects: a batch index, a row manifest, a row fragment, or other, a listing among them.
func exportStorageClass(key string) string {
	switch {
	case strings.HasSuffix(key, ".ndjson"):
		return "index"
	case strings.HasSuffix(key, "manifest.json"):
		return "manifest"
	case strings.Contains(key, "/part-"):
		return "part"
	}
	return "other"
}
