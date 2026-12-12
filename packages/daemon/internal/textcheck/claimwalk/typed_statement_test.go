package claimwalk

import (
	"slices"
	"testing"
)

// typedStatement models the actual typed statement: its unexported text and arguments are data,
// the constructor writes them, and a typed transaction passes them to the driver.
const typedStatement = `
type statement struct {
	sql string
	args []any
}

func write(sql string, args ...any) statement { return statement{sql: sql, args: args} }

type typed struct{ raw querier }

func (t *typed) exec(ctx any, s statement) { t.raw.Exec(ctx, s.sql, s.args...) }
`

func TestATypedStatementIsReadWhereItsTextIsGiven(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       []string
		marker     string
	}{
		{
			name: "a typed statement no code builds",
			body: typedStatement,
			want: []string{},
		},
		{
			name: "a statement a caller builds and gives",
			body: typedStatement + `
func held(ctx any, tx querier) {
	(&typed{raw: tx}).exec(ctx, write("select token from claims where issue = $1"))
}
`,
			want: []string{". held 1\tselect token from claims where issue = $1"},
		},
		{
			name:   "a statement a caller builds from unreadable text",
			marker: "write(string(input))",
			body: typedStatement + `
func held(ctx any, tx querier, input []byte) {
	(&typed{raw: tx}).exec(ctx, write(string(input)))
}
`,
		},
		{
			name: "a field whose address escapes",
			body: typedStatement + `
func expose(s *statement) *string { return &s.sql }
`,
		},
		{
			name: "an exported field with an outside writer",
			body: `
type statement struct { SQL string; args []any }
func write(sql string, args ...any) statement { return statement{SQL: sql, args: args} }
type typed struct{ raw querier }
func (t *typed) exec(ctx any, s statement) { t.raw.Exec(ctx, s.SQL, s.args...) }
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := tc.marker
			if marker == "" {
				marker = "t.raw.Exec"
			}
			listed, at, err := walkCollection(t, tc.body, marker)
			if tc.want == nil {
				if !refusedAtSend(err, at) {
					t.Fatalf("the walk must refuse the send at %s; it listed %q: %v", at, listed, err)
				}
				return
			}
			if err != nil || !slices.Equal(listed, tc.want) {
				t.Fatalf("the walk listed %q: %v; the program sends %q", listed, err, tc.want)
			}
		})
	}
}

func TestABatchReadsEachQueuedStatementText(t *testing.T) {
	t.Parallel()
	core := `
type statement struct { sql string; args []any }
func write(sql string, args ...any) statement { return statement{sql: sql, args: args} }
type pending struct{}
func (*pending) Queue(sql string, args ...any) {}
type batch struct{ pending pending }
func (b *batch) queue(s statement) { b.pending.Queue(s.sql, s.args...) }
`
	if listed, _, err := walkCollection(t, core, "b.pending.Queue"); err != nil || len(listed) != 0 {
		t.Fatalf("an unused batch queued no statements, but the walk listed %q: %v", listed, err)
	}
	body := core + `
func held() {
	var b batch
	b.queue(write("select token from claims where issue = $1"))
	b.queue(write("delete from claims where issue = $1"))
}
`
	listed, _, err := walkCollection(t, body, "b.pending.Queue")
	want := []string{". held 1\tselect token from claims where issue = $1", ". held 2\tdelete from claims where issue = $1"}
	if err != nil || !slices.Equal(listed, want) {
		t.Fatalf("the walk listed %q: %v; the batch queues %q", listed, err, want)
	}
}
