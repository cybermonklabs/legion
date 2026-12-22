package continuation

// HeaderStatement reads a continuation's row by its id, $1 (a uuid), together with the database's
// clock: it answers exactly one row, now() first, then the row's owner, route, path, filters,
// projects, total and expires_at, each null where no row has the id. So a later page judges the
// token's own expiry against the database's now() before any other check of the row, and a token
// whose row the sweep has deleted answers that its list has expired rather than that it names no
// list (dispatch://INFRA-7641/spec, "The order of the refusals").
const HeaderStatement = `select clock.now, c.owner, c.route, c.path, c.filters, c.projects, c.total, c.expires_at
  from (select now() as now) as clock
  left join issue_continuations c on c.id = $1`

// KeyRowsStatement reads the key rows a later page reads: the chunk and the keys of each row of
// the continuation $1 (a uuid) from the chunk $2 to the chunk $3, both included, in the order of
// chunk. It reads them by a range of the primary key (continuation_id, chunk), so a page of at
// most ChunkSize keys, which spans at most two chunks, reads at most two rows, whatever its place.
const KeyRowsStatement = `select chunk, keys
  from issue_continuation_keys
 where continuation_id = $1 and chunk between $2 and $3
 order by chunk`
