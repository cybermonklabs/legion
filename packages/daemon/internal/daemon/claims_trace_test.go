package daemon

//ci:reads packages/daemon/internal/store/testdata/claims-statement-texts.txt claimsInventory, which internal/daemon's claims-read tests use, compiles its matcher from the walk's statements through ../store/testdata
//ci:reads packages/daemon/internal/store/testdata/claims-statements.txt claimsInventory reads each statement's kind through ../store/testdata

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// claimsTrace is a pgx tracer that keeps each statement a pool sends, with its arguments, so a test
// can hold what the daemon reads of claims to the inventory of those reads
// (store/testdata/claims-statements.txt).
type claimsTrace struct {
	mu   sync.Mutex
	sent []tracedStatement
	// begun is the begin statement of the transaction open on each connection, by the PID of its
	// backend.
	begun map[uint32]string
}

// tracedStatement is one statement a traced pool sent.
type tracedStatement struct {
	SQL  string
	Args []any
	// PID is the backend of the connection the statement was sent on (pgconn.PgConn.PID).
	PID uint32
	// Begin is the begin statement of the transaction the statement was sent in, the last begin
	// sent on its connection before it (a begin is its own), and empty where the connection was
	// in no transaction. pgx sends a transaction's begin as a statement of its own
	// (pgx.Conn.BeginTx), so the tracer sees it.
	Begin string
}

func (c *claimsTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	pid := conn.PgConn().PID()
	if c.begun == nil {
		c.begun = map[uint32]string{}
	}
	// The connection's status is the server's as it answered the last statement: idle, it is in
	// no transaction, whatever begin it sent before.
	if conn.PgConn().TxStatus() == 'I' {
		delete(c.begun, pid)
	}
	if data.SQL == "begin" || strings.HasPrefix(data.SQL, "begin ") {
		c.begun[pid] = data.SQL
	}
	c.sent = append(c.sent, tracedStatement{SQL: data.SQL, Args: slices.Clone(data.Args), PID: pid, Begin: c.begun[pid]})
	return ctx
}

func (*claimsTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// mark is how many statements the trace holds: what a step sends is read from there (since).
func (c *claimsTrace) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sent)
}

// since is every statement sent from mark on, in the order sent.
func (c *claimsTrace) since(mark int) []tracedStatement {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sent[mark:])
}

// tracedStore is a store on dsn's database whose every statement trace sees.
func tracedStore(t *testing.T, dsn string, trace *claimsTrace) *store.Store {
	t.Helper()
	st, err := store.OpenTraced(context.Background(), dsn, trace)
	if err != nil {
		t.Fatalf("open the traced store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// claimsRead is one statement that reads claims, with the inventory lines it can be.
type claimsRead struct {
	tracedStatement
	lines []inventoryLine
}

// inventoryLine is one line of the inventory: the statement's key (package, function, order) and
// the read it is.
type inventoryLine struct {
	key, kind string
}

// is whether the read is the inventory line key.
func (r claimsRead) is(key string) bool {
	return slices.ContainsFunc(r.lines, func(line inventoryLine) bool { return line.key == key })
}

// ofKind is whether every line the read can be is of kind.
func (r claimsRead) ofKind(kind string) bool {
	return len(r.lines) > 0 && !slices.ContainsFunc(r.lines, func(line inventoryLine) bool { return line.kind != kind })
}

func (r claimsRead) String() string {
	keys := make([]string, 0, len(r.lines))
	for _, line := range r.lines {
		keys = append(keys, line.key+" ("+line.kind+")")
	}
	return fmt.Sprintf("%s with %v", strings.Join(keys, " or "), r.Args)
}

// claimsRelation is the walk's own pattern of a statement that names claims as a relation.
var claimsRelation = regexp.MustCompile(`(?is)(?:\bfrom|\bjoin|\busing|\bupdate|\binto|,)\s+claims\b`)

// claimsReads is each statement of sent that names claims, with its inventory lines. A statement
// that names claims and is no text of a line of the inventory, as the walk reads each text a
// statement can send, fails t: every statement the daemon sends of claims is a line
// (internal/textcheck's TestEveryStatementThatReadsClaimsIsInTheInventory).
func claimsReads(t *testing.T, sent []tracedStatement) []claimsRead {
	t.Helper()
	matcher, kinds := claimsInventory(t)
	var reads []claimsRead
	for _, statement := range sent {
		if !claimsRelation.MatchString(statement.SQL) {
			continue
		}
		read := claimsRead{tracedStatement: statement}
		for _, matched := range matcher.Match(statement.SQL) {
			if !read.is(matched.Key()) {
				read.lines = append(read.lines, inventoryLine{key: matched.Key(), kind: kinds[matched.Key()]})
			}
		}
		if len(read.lines) == 0 {
			t.Errorf("a statement of claims that is no line of the inventory was sent:\n%s", statement.SQL)
		}
		reads = append(reads, read)
	}
	return reads
}

// inventory is the matcher of the walk's statements of claims and the kinds the inventory gives
// them, read once for the test binary.
var inventory struct {
	once    sync.Once
	matcher *claimwalk.Matcher
	kinds   map[string]string
	err     error
}

// claimsStatementTexts is the walk's statements of claims in packages/daemon, a line for each text
// a statement can send (claimwalk.WriteStatements), which internal/textcheck's
// TestTheClaimsStatementTextsFileIsTheWalks holds to the walk of the source.
const claimsStatementTexts = "../store/testdata/claims-statement-texts.txt"

// claimsInventory is the matcher of every statement of claims the daemon's source sends, compiled
// from claimsStatementTexts as the walk's own Result compiles it, and each statement's kind by its
// key, from the inventory (claims-statements.txt).
func claimsInventory(t *testing.T) (*claimwalk.Matcher, map[string]string) {
	t.Helper()
	inventory.once.Do(func() {
		statements, err := readStatementTexts(claimsStatementTexts)
		if err != nil {
			inventory.err = err
			return
		}
		inventory.matcher = claimwalk.NewMatcher(statements)
		inventory.kinds, inventory.err = readInventoryKinds("../store/testdata/claims-statements.txt")
	})
	if inventory.err != nil {
		t.Fatalf("read the inventory of claims reads: %v", inventory.err)
	}
	return inventory.matcher, inventory.kinds
}

// readStatementTexts is each statement path holds, a line for each of its texts.
func readStatementTexts(path string) ([]claimwalk.Statement, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	statements, err := claimwalk.ReadStatements(file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return statements, nil
}

// readInventoryKinds is each inventory line's kind by its key.
func readInventoryKinds(path string) (map[string]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	kinds := map[string]string{}
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 5 {
			return nil, fmt.Errorf("%s: %q is not package, function, order, mark and kind", path, lines.Text())
		}
		kinds[strings.Join(fields[:3], " ")] = fields[4]
	}
	return kinds, lines.Err()
}

// projectReads is each read of reads of every claim of the project, a page of them or the boot's
// read of the whole database: what a path that answers one issue, one token or the live claims
// must never send.
func projectReads(reads []claimsRead) []claimsRead {
	return slices.DeleteFunc(slices.Clone(reads), func(read claimsRead) bool {
		return !slices.ContainsFunc(read.lines, func(line inventoryLine) bool {
			return line.kind == "project" || line.kind == "project-page" || line.kind == "boot-database"
		})
	})
}

// argNames is whether one of the read's arguments is value, as a string or a list of strings.
func (r claimsRead) argNames(value string) bool {
	return slices.Contains(r.stringArgs(), value)
}

// stringArgs is every string the read was sent with, each string of a list argument among them,
// a named string type (claim.Token) read as its string.
func (r claimsRead) stringArgs() []string {
	var strs []string
	for _, arg := range r.Args {
		v := reflect.ValueOf(arg)
		switch {
		case v.Kind() == reflect.String:
			strs = append(strs, v.String())
		case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.String:
			for i := range v.Len() {
				strs = append(strs, v.Index(i).String())
			}
		}
	}
	return strs
}
