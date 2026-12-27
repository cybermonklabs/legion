package api

import (
	"container/list"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// queuedLiveRowCacheBytes is the least the cache of the queued items' live rows may hold, and its
// bound where the process's memory is not known; a server holds a share of its memory between this
// and memorybudget.Ceiling (memorybudget.Share, register), which at a 24 GiB limit is the ceiling,
// 1 GiB. The bound is on bytes, as queuedLiveRowBytes counts them, rather than on entries, because
// an item's lexemes run from a comment's few dozen to a long document's thousands. The queued items
// of a queue of 90,000 rows of the load's mix, twice the backlog the near-copy gate must read
// within its bound, took 55.3 MB, so even this floor holds them.
const queuedLiveRowCacheBytes = 256 << 20

// queuedLiveRowEntryOverhead is what an entry costs beyond the bytes of its strings: its two
// structs, its list element, its slots in the two maps that index it, and the allocations its short
// strings are rounded up to. It is a round number above the 441 bytes an entry took beyond those
// bytes in the heap of 20,000 entries on linux/amd64, measured with a key whose fields took 16
// bytes more than this one's.
const queuedLiveRowEntryOverhead = 448

// queuedLiveRowCacheLogEvery is the least time between two lines that log the cache's evictions,
// so that a cache past its limit on every pick logs a line a minute rather than one a pick.
const queuedLiveRowCacheLogEvery = time.Minute

// queuedLiveRowCache holds, for this process, what a pick reads of each queued item's live row
// (queuedLiveRow), so that a pick rebuilds from the item's sources only the items whose source rows
// were written since a pick of this process last read them (read). Every pick reads through it:
// the near-copy gate's and the related-item check's (readRelatedTermCounts). A nil cache keeps
// nothing, and every pick through it rebuilds every queued item of its project.
//
// An entry is kept under the versions of the rows of the item's source that its words, issue and
// node are made of, as the pick's snapshot reads them (store.SearchItemQueuedVersionsSQL), so what
// a pick takes from an entry is what its snapshot would rebuild: a committed write of any of those
// rows gives the row a new version, whether or not the worker has taken the item's queue rows and
// whether or not the worker then writes search_items. Whether the item still has a row, its
// project and the read's filter are read live by every pick in its read of the keys, and every
// test of the reader and of the excluded owner in its set statement (relatedTermSetSQL), so no
// reader is told of a row it may not read, whatever the cache holds.
//
// Several picks run at once: each reads its keys and rebuilds its misses outside the lock, and
// takes the lock to look its keys up and to keep what it rebuilt. No kept row is changed, so a pick
// counts the rows it read after it has let the lock go. An entry leaves when a pick of its project
// reads no key of its item (no longer queued, gone, or of another project now), when a pick keeps a
// row of its item under other versions, and, least recently read first, while the cache holds more
// than its limit; a pick counts every row it read, kept or evicted, and the next pick rebuilds what
// was evicted.
type queuedLiveRowCache struct {
	// limit is the most bytes the cache holds, as queuedLiveRowBytes counts them.
	limit int64

	mu sync.Mutex
	// entries indexes each entry's element of recent by its item.
	entries map[store.SearchItemKey]*list.Element
	// projects holds the items of each project's entries, which a pick of the project drops where
	// it reads no key of them.
	projects map[string]map[store.SearchItemKey]struct{}
	// recent holds the entries, the most recently read first.
	recent list.List
	// bytes is the sum of the entries' bytes.
	bytes int64
	// hits, misses and evictions count the keys a pick read from an entry, those it rebuilt, and
	// the entries evicted past the limit.
	hits, misses, evictions int64
	// unlogged is how many of evictions no line has logged yet, and loggedAt when the last line was.
	unlogged int64
	loggedAt time.Time
}

// newQueuedLiveRowCache is a cache that holds at most limit bytes.
func newQueuedLiveRowCache(limit int64) *queuedLiveRowCache {
	return &queuedLiveRowCache{
		limit:    limit,
		entries:  map[store.SearchItemKey]*list.Element{},
		projects: map[string]map[store.SearchItemKey]struct{}{},
	}
}

// queuedLiveRow is what a pick reads of a queued item's live row (store.SearchItemQueuedLiveRowsSQL):
// its item, its issue ("" for none), the node refs.VisibleEnd reads for it, and its lexemes, each
// followed by a NUL, which no lexeme holds since no Postgres text does; no lexeme is a row that holds
// no word. One string rather than a slice of them saves each lexeme a string header, 16 bytes, which
// is more than most lexemes are long.
type queuedLiveRow struct {
	item                       store.SearchItemKey
	issueKey, nodeKind, nodeID string
	lexemes                    string
}

// queuedLiveRowKey is what an entry is kept under: the item, and the versions of the rows its
// words, issue and node are made of, as one snapshot reads them (relatedTermQueuedKeysSQL).
type queuedLiveRowKey struct {
	item     store.SearchItemKey
	versions string
}

// queuedLiveRowEntry is one entry: its key, the project of its item when it was last read, its row,
// and its bytes (queuedLiveRowBytes).
type queuedLiveRowEntry struct {
	key     queuedLiveRowKey
	project string
	row     *queuedLiveRow
	bytes   int64
}

// queuedLiveRowBytes is what an entry of key and row costs, as the limit counts it. Its lexemes count
// an eighth more: the heap rounds an allocation up to its size class, by up to an eighth of a small
// one, and a document's lexemes run to kilobytes.
func queuedLiveRowBytes(key queuedLiveRowKey, row *queuedLiveRow) int64 {
	return queuedLiveRowEntryOverhead + int64(len(key.item.Kind)+len(key.item.ID)+len(key.versions)+
		len(row.issueKey)+len(row.nodeKind)+len(row.nodeID)+len(row.lexemes)+len(row.lexemes)/8)
}

// queuedLiveRowCacheSize is what the cache holds, its entries and their bytes as the limit counts
// them, and what it has done: the keys a pick read from an entry, those it rebuilt, and the entries
// it evicted past its limit.
type queuedLiveRowCacheSize struct {
	entries                        int
	bytes, hits, misses, evictions int64
}

// size answers what the cache holds and has done.
func (c *queuedLiveRowCache) size() queuedLiveRowCacheSize {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sizeHeld()
}

// sizeHeld is size, under the lock.
func (c *queuedLiveRowCache) sizeHeld() queuedLiveRowCacheSize {
	return queuedLiveRowCacheSize{entries: len(c.entries), bytes: c.bytes, hits: c.hits, misses: c.misses, evictions: c.evictions}
}

// relatedTermQueuedKeysSQL reads, on the row whose kind is null, whether the kept counts answer for
// the project $1, which they do once the search_items fill is done and the project is off the
// not-filled list (store.SearchWordCountsListedSQL); and, where they do, on each other row the key
// of each queued item that would have a row of the project were the worker to take it now: its
// kind, its id and the versions of the rows its words, issue and node are made of
// (store.SearchItemQueuedVersionsSQL).
//
// Which project a queued item is of is known from its live source rows alone: a comment's, an
// ask's and a message's from its issue's or document's row, which moves without queueing them. So
// every queued item of every project is probed by its key, as the rebuild probes it, and no word is
// made of it.
var relatedTermQueuedKeysSQL = `
with kept as materialized (
  select coalesce((select f.done from search_items_fill f), false) and not ` + store.SearchWordCountsListedSQL + ` as answers
),
queued as materialized (
  select distinct q.kind, q.item_id as id from search_items_queue q where (select k.answers from kept k)
)
select null::text, null::text, null::text, k.answers from kept k
union all
select l.kind, l.id, l.versions, null::boolean
  from (` + store.SearchItemQueuedVersionsSQL("queued", "$1") + `
       ) as l`

// relatedTermQueuedRowsSQL rebuilds the live row of each item $1 (kinds) and $2 (ids) of the project
// $3 as the worker would write it now (store.SearchItemQueuedLiveRowsSQL): its kind and id, its issue
// (empty for none), its node, and its words as an array.
var relatedTermQueuedRowsSQL = `
with missed as materialized (
  select m.kind, m.id from unnest($1::text[], $2::text[]) as m (kind, id)
)
select s.kind, s.id, coalesce(s.issue_key, ''), s.node_kind, s.node_id, tsvector_to_array(s.words)
  from (` + store.SearchItemQueuedLiveRowsSQL("missed", "$3") + `
       ) as s`

// readRelatedTermQueuedKeys reads relatedTermQueuedKeysSQL on tx: whether the kept counts answer for
// project, and where they do, the key of each queued item of project.
func readRelatedTermQueuedKeys(ctx context.Context, tx pgx.Tx, project string) ([]queuedLiveRowKey, bool, error) {
	rows, err := tx.Query(ctx, relatedTermQueuedKeysSQL, project)
	if err != nil {
		return nil, false, fmt.Errorf("read the keys of the queued items of %s: %w", project, err)
	}
	defer rows.Close()
	var keys []queuedLiveRowKey
	kept := false
	for rows.Next() {
		var kind, id, versions *string
		var answers *bool
		if err := rows.Scan(&kind, &id, &versions, &answers); err != nil {
			return nil, false, fmt.Errorf("read the keys of the queued items of %s: %w", project, err)
		}
		if kind == nil {
			kept = answers != nil && *answers
			continue
		}
		keys = append(keys, queuedLiveRowKey{item: store.SearchItemKey{Kind: *kind, ID: *id}, versions: *versions})
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("read the keys of the queued items of %s: %w", project, err)
	}
	return keys, kept, nil
}

// read answers the live row of the item of each of keys, which tx's snapshot read for project
// (readRelatedTermQueuedKeys), as the worker would write it in that snapshot: from its entry where
// the entry's versions are the key's, and rebuilt on tx otherwise. It keeps the rows it rebuilt,
// drops the entries of project whose items keys does not name, evicts past the limit, and logs
// its evictions to log.
func (c *queuedLiveRowCache) read(
	ctx context.Context, tx pgx.Tx, project string, keys []queuedLiveRowKey, log *slog.Logger,
) ([]*queuedLiveRow, error) {
	rows := make([]*queuedLiveRow, len(keys))
	missed := c.lookUp(project, keys, rows)
	if len(missed) > 0 {
		if err := rebuildQueuedLiveRows(ctx, tx, project, keys, missed, rows); err != nil {
			return nil, err
		}
	}
	c.keep(project, keys, missed, rows, log)
	return rows, nil
}

// lookUp sets the place in rows of each of keys whose entry holds its versions to that entry's row,
// files the entry under project, and answers the places of the others.
func (c *queuedLiveRowCache) lookUp(project string, keys []queuedLiveRowKey, rows []*queuedLiveRow) []int {
	missed := make([]int, 0, len(keys))
	if c == nil {
		for at := range keys {
			missed = append(missed, at)
		}
		return missed
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for at, key := range keys {
		if element, held := c.entries[key.item]; held {
			if entry := element.Value.(*queuedLiveRowEntry); entry.key.versions == key.versions {
				c.recent.MoveToFront(element)
				c.file(entry, project)
				rows[at] = entry.row
				continue
			}
		}
		missed = append(missed, at)
	}
	c.hits += int64(len(keys) - len(missed))
	c.misses += int64(len(missed))
	return missed
}

// rebuildQueuedLiveRows reads on tx the live row of the item of each of keys at missed
// (relatedTermQueuedRowsSQL) into rows, at the same place.
func rebuildQueuedLiveRows(ctx context.Context, tx pgx.Tx, project string, keys []queuedLiveRowKey, missed []int, rows []*queuedLiveRow) error {
	kinds, ids := make([]string, len(missed)), make([]string, len(missed))
	places := make(map[store.SearchItemKey]int, len(missed))
	for index, at := range missed {
		kinds[index], ids[index] = keys[at].item.Kind, keys[at].item.ID
		places[keys[at].item] = at
	}
	// Unnamed, as the set statement goes (readRelatedTermCounts), so that Postgres plans it for its
	// arrays on every run: a connection's prepared statement may run a generic plan from its sixth
	// run, which knows neither how many items a pick misses nor which.
	read, err := tx.Query(ctx, relatedTermQueuedRowsSQL, pgx.QueryExecModeCacheDescribe, kinds, ids, project)
	if err != nil {
		return fmt.Errorf("rebuild %d queued items of %s: %w", len(missed), project, err)
	}
	defer read.Close()
	for read.Next() {
		var item store.SearchItemKey
		var row queuedLiveRow
		var lexemes []string
		if err := read.Scan(&item.Kind, &item.ID, &row.issueKey, &row.nodeKind, &row.nodeID, &lexemes); err != nil {
			return fmt.Errorf("rebuild a queued item of %s: %w", project, err)
		}
		at, asked := places[item]
		if !asked {
			return fmt.Errorf("the rebuild of %d queued items of %s answered %s %s, which it was not asked for", len(missed), project, item.Kind, item.ID)
		}
		row.item, row.lexemes = keys[at].item, joinLexemes(lexemes)
		rows[at] = &row
	}
	if err := read.Err(); err != nil {
		return fmt.Errorf("rebuild %d queued items of %s: %w", len(missed), project, err)
	}
	for _, at := range missed {
		if rows[at] == nil {
			return fmt.Errorf("the rebuild of %d queued items of %s answered no row of %s %s, whose key the same snapshot read",
				len(missed), project, keys[at].item.Kind, keys[at].item.ID)
		}
	}
	return nil
}

// joinLexemes is lexemes as a queuedLiveRow holds them: each followed by a NUL.
func joinLexemes(lexemes []string) string {
	size := 0
	for _, lexeme := range lexemes {
		size += len(lexeme) + 1
	}
	var joined strings.Builder
	joined.Grow(size)
	for _, lexeme := range lexemes {
		joined.WriteString(lexeme)
		joined.WriteByte(0)
	}
	return joined.String()
}

// keep stores the row at each place of missed under its key, drops the entries of project whose items
// keys does not name, evicts the least recently read entries while the cache holds more than its
// limit, and logs the evictions to log, at most once a queuedLiveRowCacheLogEvery.
func (c *queuedLiveRowCache) keep(project string, keys []queuedLiveRowKey, missed []int, rows []*queuedLiveRow, log *slog.Logger) {
	if c == nil {
		return
	}
	read := make(map[store.SearchItemKey]struct{}, len(keys))
	for _, key := range keys {
		read[key.item] = struct{}{}
	}
	c.mu.Lock()
	for _, at := range missed {
		if element, held := c.entries[keys[at].item]; held {
			c.remove(element)
		}
		entry := &queuedLiveRowEntry{key: keys[at], row: rows[at], bytes: queuedLiveRowBytes(keys[at], rows[at])}
		c.entries[entry.key.item] = c.recent.PushFront(entry)
		c.file(entry, project)
		c.bytes += entry.bytes
	}
	for item := range c.projects[project] {
		if _, queued := read[item]; !queued {
			c.remove(c.entries[item])
		}
	}
	evicted := int64(0)
	for c.bytes > c.limit {
		c.remove(c.recent.Back())
		evicted++
	}
	c.evictions += evicted
	c.unlogged += evicted
	unlogged, size := int64(0), queuedLiveRowCacheSize{}
	if now := time.Now(); c.unlogged > 0 && now.Sub(c.loggedAt) >= queuedLiveRowCacheLogEvery {
		unlogged, size, c.unlogged, c.loggedAt = c.unlogged, c.sizeHeld(), 0, now
	}
	c.mu.Unlock()
	if unlogged > 0 {
		log.Info("dispatch: the queued items' live row cache evicted entries past its limit, which the picks that read them rebuild",
			"evicted", unlogged, "evictions", size.evictions, "entries", size.entries, "bytes", size.bytes, "limit", c.limit)
	}
}

// file files entry's item under project, and out of the project it was filed under, if another.
func (c *queuedLiveRowCache) file(entry *queuedLiveRowEntry, project string) {
	if entry.project == project {
		return
	}
	if entry.project != "" {
		c.unfile(entry)
	}
	entry.project = project
	items := c.projects[project]
	if items == nil {
		items = map[store.SearchItemKey]struct{}{}
		c.projects[project] = items
	}
	items[entry.key.item] = struct{}{}
}

// unfile takes entry's item out of the project it is filed under.
func (c *queuedLiveRowCache) unfile(entry *queuedLiveRowEntry) {
	items := c.projects[entry.project]
	delete(items, entry.key.item)
	if len(items) == 0 {
		delete(c.projects, entry.project)
	}
}

// remove takes element's entry out of the cache.
func (c *queuedLiveRowCache) remove(element *list.Element) {
	entry := c.recent.Remove(element).(*queuedLiveRowEntry)
	delete(c.entries, entry.key.item)
	c.unfile(entry)
	c.bytes -= entry.bytes
}
