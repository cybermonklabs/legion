// Package raises keeps the daemon's messages to agents out of the outbox. A message to an agent is
// one of the outbox kinds Kinds lists. The transaction that raises one writes a row of
// message_raises, its identity: its issue, its kind, the word of what it is about (SubKind), whom
// it is for (Role, Claim) and the ids of the records it names (Refs), never its words. The words
// go to the database's book once that transaction commits (pg.OnCommit), so a transaction that
// rolls back leaves neither. The book is the daemon's carrier in memory: it holds each raise's
// words and the state its lane reads (when it is due, its attempts, its last error, whether a run
// holds it), one book for each database the process writes, so the daemon and every transaction on
// its database reach one book however they hand the pool over, and the daemons of a test process,
// each on a database of its own, each keep their own.
//
// Nothing of the book is stored. A daemon that stops abruptly loses the words of the raises it held;
// their identity rows stay, and the next boot carries each as the daemon's boot says
// (internal/daemon's recoverRaises). A raise's id is taken from the outbox's own sequence, so no
// raise has the id of an outbox row.
//
// Both internal/record and internal/store raise messages, and internal/record cannot import
// internal/store (internal/store's tests import internal/record), so the raise is a package of its
// own that both import.
package raises

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// kinds is the outbox kinds a daemon message to an agent carries, as internal/record spells them
// (record.OutboxKindNotice and the rest, which TestTheRaiseKindsAreTheRecordsMessageKinds holds to
// this list).
var kinds = []string{"notice", "controller_notice", "role_message", "phase_ended", "hook_prompt",
	"update_ask", "merge_queue_removal", "merge_forward", "cap_prompt"}

// Kinds is every outbox kind a raise carries, in a fixed order.
func Kinds() []string { return slices.Clone(kinds) }

// IsMessage is whether kind is one a raise carries rather than an outbox row.
func IsMessage(kind string) bool { return slices.Contains(kinds, kind) }

// Entry is one raise as the book holds it: its identity, its words and its lane's state. SubKind
// is its identity row's sub_kind (Identity.SubKind), so a reader asks the book which raises of a
// kind and word it holds without decoding their words. Payload is nil, and Lost true, for a raise
// whose words this process never had, one an earlier process committed and lost at its abrupt
// stop. NextAt is when it is due, Attempts how many of its runs ended unfinished and LastError the
// error the last of them ended on, Running whether a run holds it now. HeldByPause is the pause
// whose resume found it held (record's MarkPauseHeldRows), which a start of its role wakes it
// under.
type Entry struct {
	ID          int64
	Kind        string
	SubKind     string
	Issue       string
	Payload     json.RawMessage
	CreatedAt   time.Time
	NextAt      time.Time
	Attempts    int
	LastError   string
	Running     bool
	Lost        bool
	HeldByPause int64
}

// Book is one database's raises in memory, by id. Its methods are safe from any goroutine; a wake
// runs outside its lock.
type Book struct {
	mu      sync.Mutex
	entries map[int64]*Entry
	wake    func(issue, kind string)
	// boundary is the last id the outbox's sequence had handed out before this process raised its
	// first message (bound): every raise above it is this process's own, so its words are in the
	// book or on their way there from a commit, and every raise at or below it is an earlier
	// process's, whose words are lost.
	boundary int64
	bounded  bool
	// pending is each raise a transaction wrote and has not committed, by id: its words reach
	// entries at that commit (Insert's pg.OnCommit), and until then only that transaction reads its
	// row, so a reader in it (Held) finds the raise here, as an entry no run holds and no attempt
	// ran. A transaction that rolls back leaves its raises here until its connection writes a raise
	// in another transaction (hold), which drops them; no reader is handed their ids meanwhile,
	// since their rows never committed.
	pending map[int64]pendingRaise
	// observers is each function Observe registered, by the number it was registered under. It is
	// a seam for tests that read what was raised: a raise's finish or drop takes its words out of
	// the book, often before such a test reads it, and an observer is told each entry Put gives.
	observers    map[uint64]func(Entry)
	nextObserver uint64
}

// pendingRaise is a raise a transaction wrote and has not committed: the connection and the
// transaction (its pg_current_xact_id) that wrote it, and the entry its commit gives the book.
type pendingRaise struct {
	conn  *pgx.Conn
	xact  string
	entry Entry
}

// database names one database a process writes: its server's address and its name.
type database struct {
	host     string
	port     uint16
	database string
}

// books is each database's book.
var books sync.Map

func bookOf(cfg *pgx.ConnConfig) *Book {
	if cfg == nil {
		return nil
	}
	key := database{host: cfg.Host, port: cfg.Port, database: cfg.Database}
	if book, ok := books.Load(key); ok {
		return book.(*Book)
	}
	book, _ := books.LoadOrStore(key, &Book{entries: map[int64]*Entry{}, pending: map[int64]pendingRaise{}})
	return book.(*Book)
}

// Pool is what BookOf reads a pool's database from: the daemon's store pool, its Postgres layer
// and a test's pgx pool each answer it.
type Pool interface {
	Config() *pgxpool.Config
}

// BookOf is the book of pool's database, made empty on first use.
func BookOf(pool Pool) *Book {
	cfg := pool.Config()
	if cfg == nil {
		return nil
	}
	return bookOf(cfg.ConnConfig)
}

// Of is the book of tx's database, and nil for a transaction with no connection behind it.
func Of(tx pgx.Tx) *Book {
	if tx == nil {
		return nil
	}
	conn := tx.Conn()
	if conn == nil {
		return nil
	}
	return bookOf(conn.Config())
}

// SetWake sets what the book calls when a raise comes due: its issue and kind, as the outbox's
// lanes name a lane. nil calls nothing.
func (b *Book) SetWake(wake func(issue, kind string)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.wake = wake
}

func (b *Book) woken(issue, kind string) {
	b.mu.Lock()
	wake := b.wake
	b.mu.Unlock()
	if wake != nil {
		wake(issue, kind)
	}
}

// Put holds e, replacing any entry of its id, tells each observer (Observe), and wakes its lane.
func (b *Book) Put(e Entry) {
	b.mu.Lock()
	held := e
	b.entries[e.ID] = &held
	delete(b.pending, e.ID)
	observers := make([]func(Entry), 0, len(b.observers))
	for _, observe := range b.observers {
		observers = append(observers, observe)
	}
	b.mu.Unlock()
	for _, observe := range observers {
		told := e
		told.Payload = slices.Clone(e.Payload)
		observe(told)
	}
	b.woken(e.Issue, e.Kind)
}

// Observe has fn told a copy of each entry Put gives the book from now on, outside the book's
// lock, until stop is called. It is a seam for tests that read what was raised, the words of a
// raise that a finish or a drop took out of the book before the test read it among them.
func (b *Book) Observe(fn func(Entry)) (stop func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.observers == nil {
		b.observers = map[uint64]func(Entry){}
	}
	b.nextObserver++
	key := b.nextObserver
	b.observers[key] = fn
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.observers, key)
	}
}

// hold keeps e pending for the transaction xact on conn until that transaction commits (Insert),
// and drops the raises an earlier transaction of conn left pending, which can only have rolled
// back: one that committed gave its raises to entries at its commit.
func (b *Book) hold(conn *pgx.Conn, xact string, e Entry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, p := range b.pending {
		if p.conn == conn && p.xact != xact {
			delete(b.pending, id)
		}
	}
	b.pending[e.ID] = pendingRaise{conn: conn, xact: xact, entry: e}
}

// heldOn is the entry of id the book holds, or, for a raise the transaction open on conn wrote and
// has not committed, the entry its commit gives the book.
func (b *Book) heldOn(conn *pgx.Conn, id int64) (Entry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.entries[id]; ok {
		return *e, true
	}
	if p, ok := b.pending[id]; ok && conn != nil && p.conn == conn {
		return p.entry, true
	}
	return Entry{}, false
}

// heldOnWhere is every entry keep keeps among those the book holds and those the transaction open
// on conn wrote and has not committed (heldOn), by id.
func (b *Book) heldOnWhere(conn *pgx.Conn, keep func(Entry) bool) []Entry {
	b.mu.Lock()
	var held []Entry
	for _, e := range b.entries {
		if keep(*e) {
			held = append(held, *e)
		}
	}
	for id, p := range b.pending {
		if _, committed := b.entries[id]; !committed && conn != nil && p.conn == conn && keep(p.entry) {
			held = append(held, p.entry)
		}
	}
	b.mu.Unlock()
	slices.SortFunc(held, func(x, y Entry) int { return cmpID(x.ID, y.ID) })
	return held
}

// Get is the entry of id and whether the book holds one.
func (b *Book) Get(id int64) (Entry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[id]
	if !ok {
		return Entry{}, false
	}
	return *e, true
}

// Has is whether the book holds a raise of id.
func (b *Book) Has(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.entries[id]
	return ok
}

// Entries is every entry keep keeps (every entry for nil), by NextAt then id.
func (b *Book) Entries(keep func(Entry) bool) []Entry {
	b.mu.Lock()
	var held []Entry
	for _, e := range b.entries {
		if keep == nil || keep(*e) {
			held = append(held, *e)
		}
	}
	b.mu.Unlock()
	slices.SortFunc(held, func(x, y Entry) int {
		if c := x.NextAt.Compare(y.NextAt); c != 0 {
			return c
		}
		return cmpID(x.ID, y.ID)
	})
	return held
}

func cmpID(x, y int64) int {
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

// Claim marks id's entry held by a run and answers it, where the book holds it and no run holds it
// already.
func (b *Book) Claim(id int64) (Entry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[id]
	if !ok || e.Running {
		return Entry{}, false
	}
	e.Running = true
	return *e, true
}

// Unclaim lets id's entry go from the run that held it, as it was.
func (b *Book) Unclaim(id int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.entries[id]; ok {
		e.Running = false
	}
}

// Retry ends the run of id's entry unfinished: one attempt more, due again at nextAt, with lastErr
// its last error. It wakes the entry's lane, which arms its timer for the new due moment.
func (b *Book) Retry(id int64, nextAt time.Time, lastErr string) {
	b.mu.Lock()
	e, ok := b.entries[id]
	var issue, kind string
	if ok {
		e.Attempts++
		e.NextAt, e.LastError, e.Running = nextAt, lastErr, false
		issue, kind = e.Issue, e.Kind
	}
	b.mu.Unlock()
	if ok {
		b.woken(issue, kind)
	}
}

// Forget drops the entries of ids.
func (b *Book) Forget(ids ...int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range ids {
		delete(b.entries, id)
	}
}

// Expedite makes id's entry due at at where it is due later, waking its lane, and answers whether
// it moved it.
func (b *Book) Expedite(id int64, at time.Time) bool {
	b.mu.Lock()
	e, ok := b.entries[id]
	moved := ok && e.NextAt.After(at)
	var issue, kind string
	if moved {
		e.NextAt = at
		issue, kind = e.Issue, e.Kind
	}
	b.mu.Unlock()
	if moved {
		b.woken(issue, kind)
	}
	return moved
}

// Amend changes id's entry by change, under the book's lock, and wakes its lane; it answers
// whether the book holds the entry.
func (b *Book) Amend(id int64, change func(*Entry)) bool {
	b.mu.Lock()
	e, ok := b.entries[id]
	var issue, kind string
	if ok {
		change(e)
		issue, kind = e.Issue, e.Kind
	}
	b.mu.Unlock()
	if ok {
		b.woken(issue, kind)
	}
	return ok
}

// boundarySQL is the last id the outbox's sequence handed out, the one before its first where it
// has handed out none.
const boundarySQL = `select case when is_called then last_value else last_value - 1 end from outbox_id_seq`

// bound reads the book's boundary in tx where it has none yet, before this process's first raise
// takes its id.
func (b *Book) bound(ctx context.Context, tx pgx.Tx) error {
	b.mu.Lock()
	bounded := b.bounded
	b.mu.Unlock()
	if bounded {
		return nil
	}
	var last int64
	if err := tx.QueryRow(ctx, boundarySQL).Scan(&last); err != nil {
		return fmt.Errorf("read the last id the outbox's sequence handed out: %w", err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.bounded {
		b.boundary, b.bounded = last, true
	}
	return nil
}

// Boundary is the last id an earlier process can have raised (Book.boundary), read now on pool
// where this process has raised nothing yet.
func (b *Book) Boundary(ctx context.Context, pool pg.BeginPool) (int64, error) {
	if err := pg.TransactRaw(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return b.bound(ctx, tx)
	}); err != nil {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.boundary, nil
}

// insertSQL writes one raise's identity, created_at its $7 or the column's own now() where $7 is
// null, and answers the transaction that wrote it (pg_current_xact_id, the top-level transaction's
// even under a savepoint).
const insertSQL = `insert into message_raises (issue, kind, sub_kind, role, claim, refs, created_at)
	values ($1, $2, $3, $4, $5, $6, coalesce($7::timestamptz, now())) returning id, created_at, pg_current_xact_id()::text`

// Insert raises a message of kind to issue in tx: it writes the identity of payload, the words,
// and hands the words to the book of tx's database once tx commits, due at nextAt (at once where
// nextAt is zero). Until then the book holds the raise pending for tx, so a reader in tx finds it
// (Held). It answers the raise's id and created_at, createdAt where it is not zero. A transaction
// no TransactRaw scopes has no commit to wait for, so its raise reaches no book: it is written,
// and the next boot carries it as a raise whose words were lost.
func Insert(ctx context.Context, tx pgx.Tx, kind, issue string, payload []byte, nextAt, createdAt time.Time) (int64, time.Time, error) {
	if !IsMessage(kind) {
		return 0, time.Time{}, fmt.Errorf("raise a %s message of %s: %s is no message kind", kind, issue, kind)
	}
	identity, err := IdentityOf(kind, payload)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("raise a %s message of %s: %w", kind, issue, err)
	}
	refs, err := json.Marshal(identity.Refs)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("raise a %s message of %s: encode its record ids: %w", kind, issue, err)
	}
	var book *Book
	if pg.CommitScoped(ctx) {
		book = Of(tx)
	}
	if book != nil {
		if err := book.bound(ctx, tx); err != nil {
			return 0, time.Time{}, fmt.Errorf("raise a %s message of %s: %w", kind, issue, err)
		}
	}
	var created *time.Time
	if !createdAt.IsZero() {
		created = &createdAt
	}
	var id int64
	var at time.Time
	var xact string
	if err := tx.QueryRow(ctx, insertSQL, issue, kind, identity.SubKind, identity.Role, identity.Claim, string(refs), created).Scan(&id, &at, &xact); err != nil {
		return 0, time.Time{}, fmt.Errorf("raise a %s message of %s: %w", kind, issue, err)
	}
	if nextAt.IsZero() {
		nextAt = at
	}
	if book != nil {
		entry := Entry{ID: id, Kind: kind, SubKind: identity.SubKind, Issue: issue, Payload: slices.Clone(json.RawMessage(payload)), CreatedAt: at.UTC(), NextAt: nextAt.UTC()}
		book.hold(tx.Conn(), xact, entry)
		pg.OnCommit(ctx, func() { book.Put(entry) })
	}
	return id, at, nil
}

// Finish deletes the identity of raise id in tx and drops its words from the book once tx commits,
// answering whether tx deleted it: false is a raise another transaction finished or dropped first.
func Finish(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	tag, err := tx.Exec(ctx, `delete from message_raises where id = $1`, id)
	if err != nil {
		return false, fmt.Errorf("finish raise %d: %w", id, err)
	}
	ForgetOnCommit(ctx, tx, id)
	return tag.RowsAffected() > 0, nil
}

// ForgetOnCommit drops ids from the book of tx's database once ctx's transaction commits: the
// raises a statement of tx deleted.
func ForgetOnCommit(ctx context.Context, tx pgx.Tx, ids ...int64) {
	if len(ids) == 0 || !pg.CommitScoped(ctx) {
		return
	}
	book := Of(tx)
	if book == nil {
		return
	}
	ids = slices.Clone(ids)
	pg.OnCommit(ctx, func() { book.Forget(ids...) })
}

// ExpediteOnCommit makes raise id due at at, where it is due later, once ctx's transaction commits,
// and answers whether the book holds it due later now, a raise tx wrote and has not committed among
// them (Held).
func ExpediteOnCommit(ctx context.Context, tx pgx.Tx, id int64, at time.Time) bool {
	e, ok := Held(tx, id)
	if !ok || !e.NextAt.After(at) {
		return false
	}
	book := Of(tx)
	if pg.CommitScoped(ctx) {
		pg.OnCommit(ctx, func() { book.Expedite(id, at) })
	}
	return true
}

// RetryOnCommit ends raise id's run unfinished (Book.Retry) once ctx's transaction commits.
func RetryOnCommit(ctx context.Context, tx pgx.Tx, id int64, nextAt time.Time, lastErr string) {
	book := Of(tx)
	if book == nil {
		return
	}
	if !pg.CommitScoped(ctx) {
		book.Retry(id, nextAt, lastErr)
		return
	}
	pg.OnCommit(ctx, func() { book.Retry(id, nextAt, lastErr) })
}

// AmendOnCommit changes raise id's entry by change once ctx's transaction commits.
func AmendOnCommit(ctx context.Context, tx pgx.Tx, id int64, change func(*Entry)) {
	book := Of(tx)
	if book == nil || !pg.CommitScoped(ctx) {
		return
	}
	pg.OnCommit(ctx, func() { book.Amend(id, change) })
}

// Held is the book's entry of raise id, as tx's database's book holds it, or, for a raise tx wrote
// and has not committed, the entry its commit gives the book: one no run holds and no attempt ran.
func Held(tx pgx.Tx, id int64) (Entry, bool) {
	book := Of(tx)
	if book == nil {
		return Entry{}, false
	}
	return book.heldOn(tx.Conn(), id)
}

// HeldWhere is every entry keep keeps, by id, of those tx's database's book holds and those tx
// wrote and has not committed (Held): a reader asks the book which raises it should lock rather
// than reading and locking every identity row of a kind.
func HeldWhere(tx pgx.Tx, keep func(Entry) bool) []Entry {
	book := Of(tx)
	if book == nil {
		return nil
	}
	return book.heldOnWhere(tx.Conn(), keep)
}
