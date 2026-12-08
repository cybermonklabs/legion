package claimwalk

import (
	"slices"
	"testing"
)

// pgxStub is a module github.com/jackc/pgx/v5 holding pgx v5.13.0's
// declarations of the structs a caller fills whose fields pgx sends as SQL
// text, Batch.QueuedQueries, QueuedQuery.SQL, each TxOptions field and the
// pgproto3 Query and Parse messages, beside pgtype.Type, whose Name pgx sends
// as no SQL, its QueryRewriter and NamedArgs, and simplified declarations of
// Tx's Exec and SendBatch, Conn.Begin, BeginFunc, NamedArgs.RewriteQuery and
// pgtype.Map's TypeForName and RegisterType.
var pgxStub = map[string]string{
	"pgx/go.mod": "module github.com/jackc/pgx/v5\n\ngo 1.27.3\n",
	"pgx/pgx.go": `package pgx
import "context"
type QueuedQuery struct {
	SQL       string
	Arguments []any
}
type Batch struct {
	QueuedQueries []*QueuedQuery
}
func (b *Batch) Queue(query string, arguments ...any) *QueuedQuery {
	q := &QueuedQuery{SQL: query, Arguments: arguments}
	b.QueuedQueries = append(b.QueuedQueries, q)
	return q
}
type BatchResults interface{ Close() error }
type TxIsoLevel string
type TxAccessMode string
type TxDeferrableMode string
type TxOptions struct {
	IsoLevel       TxIsoLevel
	AccessMode     TxAccessMode
	DeferrableMode TxDeferrableMode
	BeginQuery     string
	CommitQuery    string
}
type Tx interface {
	Exec(ctx context.Context, sql string, arguments ...any) error
	SendBatch(ctx context.Context, b *Batch) BatchResults
}
type Conn struct{}
func (c *Conn) Begin(ctx context.Context) (Tx, error) { return nil, nil }
func BeginFunc(ctx context.Context, db interface{ Begin(ctx context.Context) (Tx, error) }, fn func(Tx) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	return fn(tx)
}
type QueryRewriter interface {
	RewriteQuery(ctx context.Context, conn *Conn, sql string, args []any) (newSQL string, newArgs []any, err error)
}
type NamedArgs map[string]any
func (na NamedArgs) RewriteQuery(ctx context.Context, conn *Conn, sql string, args []any) (newSQL string, newArgs []any, err error) {
	return sql, args, nil
}
`,
	"pgx/pgproto3/pgproto3.go": `package pgproto3
type Query struct {
	String string
}
type Parse struct {
	Name          string
	Query         string
	ParameterOIDs []uint32
}
`,
	"pgx/pgtype/pgtype.go": `package pgtype
type Codec interface{ FormatSupported(format int16) bool }
type Type struct {
	Codec Codec
	Name  string
	OID   uint32
}
type Map struct{ names map[string]*Type }
func (m *Map) TypeForName(name string) (*Type, bool) {
	t, ok := m.names[name]
	return t, ok
}
func (m *Map) RegisterType(t *Type) { m.names[t.Name] = t }
`,
}

// plantWithPGX plants files in a module example that requires pgxStub and
// gives the module's root.
func plantWithPGX(t *testing.T, files map[string]string) string {
	t.Helper()
	files["go.mod"] = "module example\n\ngo 1.27.3\n\nrequire github.com/jackc/pgx/v5 v5.13.0\n\nreplace github.com/jackc/pgx/v5 => ./pgx\n"
	for name, text := range pgxStub {
		files[name] = text
	}
	return plantSSA(t, files)
}

// walkWithPGX walks a main package of a module that requires pgxStub and
// gives the text of each statement the walk lists and the walk's error.
func walkWithPGX(t *testing.T, source string) (string, []string, error) {
	t.Helper()
	root := plantWithPGX(t, map[string]string{"main.go": source})
	result, err := Walk(root, "claims")
	var texts []string
	for _, statement := range result.Statements {
		texts = append(texts, statement.Text)
	}
	return root, texts, err
}

// SendBatch sends the SQL of each query a batch holds, so a write of a
// QueuedQuery's SQL, or of a Batch's QueuedQueries, outside pgx gives the
// batch a text no Queue call took: the walk refuses it at its line.
func TestSSADriverFieldWritesOfSQLRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, marker string }{
		{"a batch literal", `func Literal(ctx context.Context, tx pgx.Tx) {
	text := "select token from " + strings.ToLower("CLAIMS")
	b := &pgx.Batch{QueuedQueries: []*pgx.QueuedQuery{{SQL: text}}}
	tx.SendBatch(ctx, b)
}`, "b := &pgx.Batch"},
		{"a queued query's SQL", `func Rewritten(ctx context.Context, tx pgx.Tx) {
	b := &pgx.Batch{}
	q := b.Queue("select 1")
	q.SQL = "select token from " + strings.ToLower("CLAIMS")
	tx.SendBatch(ctx, b)
}`, "q.SQL ="},
		{"a queued query given another batch's", `func Moved(ctx context.Context, tx pgx.Tx, other *pgx.Batch) {
	b := &pgx.Batch{}
	b.Queue("select 1")
	b.QueuedQueries[0] = other.QueuedQueries[0]
	tx.SendBatch(ctx, b)
}`, "b.QueuedQueries[0] ="},
		{"options converted from another struct type", `type options struct {
	IsoLevel       pgx.TxIsoLevel
	AccessMode     pgx.TxAccessMode
	DeferrableMode pgx.TxDeferrableMode
	BeginQuery     string
	CommitQuery    string
}
func Converted(text string) pgx.TxOptions { return pgx.TxOptions(options{BeginQuery: text}) }`, "return pgx.TxOptions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "package main\nimport (\"context\"; \"strings\"; \"github.com/jackc/pgx/v5\")\nvar _ = strings.ToLower\nvar _ context.Context\n" + tc.body + "\nfunc main() {}\n"
			root, texts, err := walkWithPGX(t, source)
			refusesAt(t, root, source, tc.marker, err, texts)
		})
	}
}

// An address use other than a direct load or store can write a listed
// driver field without a field store the walk reads, so it refuses there.
func TestSSADriverTextFieldAddressEscapesRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, marker string }{
		{"a queued query address passed to a function", `func Write(q *pgx.QueuedQuery, text string) {
	replace(&q.SQL, text)
}`, "replace(&q.SQL"},
		{"an options address passed to a function", `func Write(opts *pgx.TxOptions, text string) {
	replace(&opts.BeginQuery, text)
}`, "replace(&opts.BeginQuery"},
		{"a queued query address stored then written", `func Write(q *pgx.QueuedQuery, text string) {
	held := []*string{&q.SQL}
	*held[0] = text
}`, "held := []*string"},
		{"an options address stored then written", `func Write(opts *pgx.TxOptions, text string) {
	held := []*string{&opts.BeginQuery}
	*held[0] = text
}`, "held := []*string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "package main\nimport \"github.com/jackc/pgx/v5\"\nfunc replace(p *string, text string) { *p = text }\n" + tc.body + "\nfunc main() {}\n"
			root, texts, err := walkWithPGX(t, source)
			refusesAt(t, root, source, tc.marker, err, texts)
		})
	}
}

// A driver field's write is allowed where its SQL parses as whole SQL and
// reads no table. The TxOptions.BeginQuery texts and queued query's arguments
// below refuse nothing; the text a Queue call takes is listed at that call.
func TestSSADriverFieldWritesOfOtherTextsAreRead(t *testing.T) {
	t.Parallel()
	_, texts, err := walkWithPGX(t, `package main
import ("context"; "github.com/jackc/pgx/v5")
const readOnly = "begin read only"
func Send(ctx context.Context, tx pgx.Tx, write bool) pgx.TxOptions {
	b := &pgx.Batch{}
	b.Queue("select token from claims where token = $1", 1)
	for _, q := range b.QueuedQueries {
		q.Arguments = nil
	}
	tx.SendBatch(ctx, b)
	opening := readOnly
	if write {
		opening = "begin read write"
	}
	return pgx.TxOptions{BeginQuery: opening}
}
func main() {}
`)
	if err != nil || !slices.Equal(texts, []string{"select token from claims where token = $1"}) {
		t.Fatalf("the walk gives %v and lists %q, want the queued text alone", err, texts)
	}
}

// pgx sends the text of each field of the closed driver list as SQL, so a
// write of each, of a text the walk does not read, refuses at its line.
func TestSSADriverTextFieldWritesOfUnreadTextsRefuse(t *testing.T) {
	t.Parallel()
	writes := []struct{ field, write string }{
		{"github.com/jackc/pgx/v5.QueuedQuery.SQL", `(&pgx.Batch{}).Queue("select 1").SQL = text`},
		{"github.com/jackc/pgx/v5.TxOptions.IsoLevel", `_ = pgx.TxOptions{IsoLevel: pgx.TxIsoLevel(text)}`},
		{"github.com/jackc/pgx/v5.TxOptions.AccessMode", `_ = pgx.TxOptions{AccessMode: pgx.TxAccessMode(text)}`},
		{"github.com/jackc/pgx/v5.TxOptions.DeferrableMode", `_ = pgx.TxOptions{DeferrableMode: pgx.TxDeferrableMode(text)}`},
		{"github.com/jackc/pgx/v5.TxOptions.BeginQuery", `_ = pgx.TxOptions{BeginQuery: text}`},
		{"github.com/jackc/pgx/v5.TxOptions.CommitQuery", `_ = pgx.TxOptions{CommitQuery: text}`},
		{"github.com/jackc/pgx/v5/pgproto3.Query.String", `_ = &pgproto3.Query{String: text}`},
		{"github.com/jackc/pgx/v5/pgproto3.Parse.Query", `_ = &pgproto3.Parse{Name: "statement", Query: text}`},
	}
	var fields []string
	for _, write := range writes {
		fields = append(fields, write.field)
	}
	listed := slices.Clone(driverTextFields)
	slices.Sort(fields)
	slices.Sort(listed)
	if !slices.Equal(fields, listed) {
		t.Fatalf("the controls write %q, and the closed list holds %q", fields, listed)
	}
	for _, tc := range writes {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			source := "package main\nimport (\"os\"; \"github.com/jackc/pgx/v5\"; \"github.com/jackc/pgx/v5/pgproto3\")\nvar _ pgx.Batch\nvar _ pgproto3.Query\nfunc Write() {\ntext := os.Getenv(\"QUERY\")\n" + tc.write + "\n}\nfunc main() {}\n"
			root, texts, err := walkWithPGX(t, source)
			refusesAt(t, root, source, tc.write, err, texts)
		})
	}
}

// pgx sends no field outside the closed driver list as SQL: pgtype.Type.Name
// names a codec in the connection's type map. A write of it, of a text the
// walk does not read, is no send and refuses nothing.
func TestSSADriverFieldWritesOutsideTheListAreNoSends(t *testing.T) {
	t.Parallel()
	_, texts, err := walkWithPGX(t, `package main
import "github.com/jackc/pgx/v5/pgtype"
func Wrap(types *pgtype.Map, name string) bool {
	inner, ok := types.TypeForName(name)
	if !ok {
		return false
	}
	types.RegisterType(&pgtype.Type{
		Name:  inner.Name,
		OID:   inner.OID,
		Codec: inner.Codec,
	})
	return true
}
func main() {}
`)
	if err != nil || len(texts) != 0 {
		t.Fatalf("the walk gives %v and lists %q, want no statement and no refusal", err, texts)
	}
}

// pgx sends the SQL a query rewriter's RewriteQuery gives in place of the
// text a send takes, and takes the rewriter from an argument, an interface
// value, so each conversion to an interface type of a value whose type
// implements pgx.QueryRewriter refuses at its line: here pgx.NamedArgs, and
// an input type with that RewriteQuery, each a send's first argument after
// the SQL.
func TestSSAQueryRewriterConversionsRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body string }{
		{"named arguments", `func Send(ctx context.Context, tx pgx.Tx) {
	tx.Exec(ctx, "select 1", pgx.NamedArgs{"a": 1})
}`},
		{"an input rewriter", `type rewriter struct{}
func (rewriter) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	return "select token from claims", args, nil
}
func Send(ctx context.Context, tx pgx.Tx) {
	tx.Exec(ctx, "select 1", rewriter{})
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "package main\nimport (\"context\"; \"github.com/jackc/pgx/v5\")\n" + tc.body + "\nfunc main() {}\n"
			root, texts, err := walkWithPGX(t, source)
			refusesAt(t, root, source, "tx.Exec", err, texts)
		})
	}
}

// A driver field's SQL is judged by the same relation rule as a send's SQL.
// Splitting a Unicode escape across Go strings must not hide the table.
func TestSSADriverFieldWritesOfEscapedRelationsRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, marker string }{
		{"queued SQL", `func Send(ctx context.Context, tx pgx.Tx) {
	a := "select token from u&\"\\0063"
	b := "laims\""
	batch := &pgx.Batch{}
	q := batch.Queue("select 1")
	q.SQL = a + b
	tx.SendBatch(ctx, batch)
}`, "q.SQL ="},
		{"begin query", `func Options() pgx.TxOptions {
	a := "select token from u&\"\\0063"
	b := "laims\""
	return pgx.TxOptions{BeginQuery: a + b}
}`, "return pgx.TxOptions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "package main\nimport (\"context\"; \"github.com/jackc/pgx/v5\")\nvar _ context.Context\n" + tc.body + "\nfunc main() {}\n"
			root, texts, err := walkWithPGX(t, source)
			refusesAt(t, root, source, tc.marker, err, texts)
		})
	}
}

// A driver SQL field whose text parses in no reading refuses the write at its
// line, just as it refuses a send. This covers each whole-SQL driver field;
// the three TxOptions mode fields take their closed standard-value lists.
func TestSSADriverFieldWritesOfTextsThatParseInNoReadingRefuse(t *testing.T) {
	t.Parallel()
	for _, write := range []string{
		`(&pgx.Batch{}).Queue("select 1").SQL = text`,
		`_ = pgx.TxOptions{BeginQuery: text}`,
		`_ = pgx.TxOptions{CommitQuery: text}`,
		`_ = &pgproto3.Query{String: text}`,
		`_ = &pgproto3.Parse{Query: text}`,
	} {
		t.Run(write, func(t *testing.T) {
			t.Parallel()
			source := `package main
import ("github.com/jackc/pgx/v5"; "github.com/jackc/pgx/v5/pgproto3")
var _ pgx.Batch
var _ pgproto3.Query
func Write() {
	text := "select token from u&\"\\0063" + "laims"
	` + write + `
}
func main() {}
`
			root, texts, err := walkWithPGX(t, source)
			refusesAt(t, root, source, write, err, texts)
		})
	}
}

// A parsed SQL field that names claims only as a column reads no relation
// of the table. Substring matching must not refuse these writes.
func TestSSADriverFieldWritesOfColumnNamesAreRead(t *testing.T) {
	t.Parallel()
	_, texts, err := walkWithPGX(t, `package main
import ("context"; "github.com/jackc/pgx/v5")
func Send(ctx context.Context, tx pgx.Tx) pgx.TxOptions {
	batch := &pgx.Batch{}
	q := batch.Queue("select 1")
	q.SQL = "select claims from pod_releases"
	tx.SendBatch(ctx, batch)
	return pgx.TxOptions{BeginQuery: "select claims from pod_releases"}
}
func main() {}
`)
	if err != nil || len(texts) != 0 {
		t.Fatalf("the walk gives %v and lists %q, want no statement and no refusal", err, texts)
	}
}

// pgx v5.13.0 uses a prebuilt BEGIN for every combination of its standard
// transaction modes. Each field accepts every standard value, empty included,
// under a new name for the driver struct too, without listing a statement.
func TestSSATxOptionsStandardValuesAreRead(t *testing.T) {
	t.Parallel()
	_, texts, err := walkWithPGX(t, `package main
import "github.com/jackc/pgx/v5"
type options pgx.TxOptions
func Options() {
	var o pgx.TxOptions
	o.IsoLevel = ""
	o.IsoLevel = "serializable"
	o.IsoLevel = "repeatable read"
	o.IsoLevel = "read committed"
	o.IsoLevel = "read uncommitted"
	o.AccessMode = ""
	o.AccessMode = "read write"
	o.AccessMode = "read only"
	o.DeferrableMode = ""
	o.DeferrableMode = "deferrable"
	o.DeferrableMode = "not deferrable"
	_ = options{IsoLevel: "repeatable read", AccessMode: "read only", DeferrableMode: "not deferrable"}
}
func main() {}
`)
	if err != nil || len(texts) != 0 {
		t.Fatalf("the walk gives %v and lists %q, want no refusal or listed text", err, texts)
	}
}

// A comment in one transaction mode changes how the next mode reads in pgx's
// combined BEGIN, so judging each fragment inside a BEGIN alone is unsound.
// A mode outside its closed standard-value list refuses at its write, whether
// it hides SQL across fields, holds SQL on its own, or is harmless SQL that
// would parse and read no table if the mode were judged as a whole statement.
func TestSSATxOptionsNonstandardValuesRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, write string }{
		{"split comments", `_ = pgx.TxOptions{IsoLevel: "serializable --", AccessMode: "/*\n; delete from claims --*/"}`},
		{"SQL after isolation", `_ = pgx.TxOptions{IsoLevel: "serializable; delete from claims"}`},
		{"isolation is not a statement", `_ = pgx.TxOptions{IsoLevel: "select 1"}`},
		{"access is not a statement", `_ = pgx.TxOptions{AccessMode: "select 1"}`},
		{"deferrable is not a statement", `_ = pgx.TxOptions{DeferrableMode: "select 1"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := "package main\nimport \"github.com/jackc/pgx/v5\"\nfunc Options() {\n\t" + tc.write + "\n}\nfunc main() {}\n"
			root, texts, err := walkWithPGX(t, source)
			refusesAt(t, root, source, tc.write, err, texts)
		})
	}
}
