package pgplan

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Scan is what one scan of the relation may read: the index it reads through, the key columns its
// index condition must hold an equality on (`col = ...` or `col = ANY (...)`, an expression key
// written as it is, `md5(session)`, or a pair of row comparisons that pins it, equalityOn), a
// column whose range the condition must hold beside them where it is named (the operator's page,
// `token >`), and the most rows of the relation one such scan reads, its loops summed.
type Scan struct {
	Index string
	Key   []string
	Range string
	Rows  int64
}

// Bound is what a plan row holds a statement to, in each plan form: each scan of the relation is
// one of Scans, matched by its index, with an equality on that scan's key and no lossy bitmap; no
// scan of the relation is sequential unless SeqRows is set, the bound of a boot read of the whole
// table, which may read SeqRows rows in one sequential scan; and RowsRead and HeapRowsFetched are
// each at most the sum, over the plan's scans of the relation, of the rows its matched Scan names,
// plus Allowance, the old versions of the key's claims that writes earlier in the same
// transaction left (Meter.NonHOTWrites).
type Bound struct {
	Scans     []Scan
	SeqRows   int64
	Allowance int64
}

// OutboxExcessRowsLimit is the maximum outbox rows a plan may read beyond those it returns
// (INFRA-8926 Verification v9, item 5). 28 is twice the largest measured excess.
const OutboxExcessRowsLimit int64 = 28

// OutboxBlockGrowthLimit bounds a grown plan's whole-plan shared blocks (INFRA-8926 Verification
// v9, item 6). It gives each plan form its own base, eight blocks, and 25% slack while scaling in
// proportion to its outbox-derived returned rows. Negative counts are invalid evidence.
func OutboxBlockGrowthLimit(baseBlocks, baseReturned, grownReturned int64) (float64, error) {
	if baseBlocks < 0 || baseReturned < 0 || grownReturned < 0 {
		return 0, fmt.Errorf("negative block or returned-row count")
	}
	ratio := max(1.0, float64(grownReturned)/float64(max(int64(1), baseReturned)))
	return 8 + 1.25*float64(baseBlocks)*ratio, nil
}

// OutboxGrowth is one statement's outbox rows read, the outbox-derived rows it returns (its
// answers) and its whole-plan shared blocks, measured at one fixture size.
type OutboxGrowth struct {
	Read, Returned, Blocks int64
}

// RequireOutboxGrowth holds a statement's base and grown measurements to the two rules the
// architect approved for INFRA-8926 Verification v9: outbox rows read beyond those returned stay
// within OutboxExcessRowsLimit at both sizes (v9 item 5), and the grown plan's whole-plan shared
// blocks stay within OutboxBlockGrowthLimit (v9 item 6). name labels any failure. It reports
// whether both rules held, so a control can hold a check to failing.
func RequireOutboxGrowth(t testing.TB, name string, base, grown OutboxGrowth) bool {
	t.Helper()
	held := true
	for _, m := range []struct {
		label string
		at    OutboxGrowth
	}{{"base", base}, {"grown", grown}} {
		switch {
		case m.at.Read < 0 || m.at.Returned < 0:
			t.Errorf("%s %s: negative read %d or returned %d", name, m.label, m.at.Read, m.at.Returned)
			held = false
		case m.at.Returned > m.at.Read:
			t.Errorf("%s %s: outbox answers %d exceed reads %d", name, m.label, m.at.Returned, m.at.Read)
			held = false
		default:
			if excess := m.at.Read - m.at.Returned; excess > OutboxExcessRowsLimit {
				t.Errorf("%s %s: outbox rows read beyond returned = %d, above the limit %d", name, m.label, excess, OutboxExcessRowsLimit)
				held = false
			}
		}
	}
	limit, err := OutboxBlockGrowthLimit(base.Blocks, base.Returned, grown.Returned)
	if err != nil {
		t.Errorf("%s: invalid block evidence: %v", name, err)
		return false
	}
	if grown.Blocks < 0 || float64(grown.Blocks) > limit {
		t.Errorf("%s: whole-plan shared blocks grew to %d, above the limit %.2f", name, grown.Blocks, limit)
		held = false
	}
	return held
}

// Require holds each measurement of statement to bound, failing t for each breach, naming the
// statement and its plan form. subject names the store call under test.
func Require(t testing.TB, subject string, statement *Statement, relation string, bound Bound) {
	t.Helper()
	for _, failure := range Breaches(t, statement, relation, bound) {
		t.Errorf("%s: %s", subject, failure)
	}
}

// Breaches is each way statement's measurements break bound, as Require reports them, so a test
// can hold a check to failing a control.
func Breaches(t testing.TB, statement *Statement, relation string, bound Bound) []string {
	t.Helper()
	var failures []string
	if len(statement.Measured) == 0 {
		return []string{fmt.Sprintf("no plan form of\n%s\nwas measured", statement.SQL)}
	}
	for _, measured := range statement.Measured {
		failures = append(failures, breachesOf(t, statement, measured, relation, bound)...)
	}
	return failures
}

func breachesOf(t testing.TB, statement *Statement, measured Measurement, relation string, bound Bound) []string {
	t.Helper()
	var failures []string
	fail := func(format string, args ...any) {
		failures = append(failures, fmt.Sprintf("the %s plan of\n%s\n", measured.Form, statement.SQL)+fmt.Sprintf(format, args...)+"\n"+Outline(t, measured.Plan))
	}
	var allowed int64
	for _, seq := range SeqScans(t, measured.Plan, relation) {
		if bound.SeqRows == 0 {
			fail("scans %s whole: %s", relation, seq)
			continue
		}
		allowed += bound.SeqRows
	}
	for _, scan := range IndexScans(t, measured.Plan, relation) {
		matched, ok := scanOf(bound, scan.Index)
		if !ok {
			fail("reads %s through %s, which its row does not name", relation, scan)
			continue
		}
		if !scan.HasIndexCond {
			fail("reads %s with no index condition: %s", scan.Index, scan)
			continue
		}
		for _, column := range matched.Key {
			if !equalityOn(scan.IndexCond, column) {
				fail("reads %s with no equality on %s: %s", scan.Index, column, scan)
			}
		}
		if matched.Range != "" && !rangeOn(scan.IndexCond, matched.Range) {
			fail("reads %s with no range on %s: %s", scan.Index, matched.Range, scan)
		}
		allowed += matched.Rows
	}
	for _, lossy := range LossyScans(t, measured.Plan, relation) {
		fail("reads %s through a lossy bitmap (%v lossy blocks, %v rows removed by recheck a loop): %s",
			relation, lossy.LossyBlocks, lossy.RowsRemovedByIndexRecheck, lossy)
	}
	allowed += bound.Allowance
	if measured.RowsRead > allowed {
		fail("read %d rows of %s, more than the %d its scans' keys hold", measured.RowsRead, relation, allowed)
	}
	if measured.HeapRowsFetched > allowed {
		fail("fetched %d heap rows of %s, more than the %d its scans' keys hold", measured.HeapRowsFetched, relation, allowed)
	}
	return failures
}

func scanOf(bound Bound, index string) (Scan, bool) {
	for _, scan := range bound.Scans {
		if scan.Index == index {
			return scan, true
		}
	}
	return Scan{}, false
}

// equalityOn reports whether cond, an index condition as the plan writes it, holds an equality
// on column: `column = ...` or `column = ANY (...)`, the column qualified or not and optionally
// cast, and an expression key such as md5(session) the same, its column qualified or not; or a
// pair of row comparisons that pins column, `ROW(column, b) >= ROW(x, y)` and
// `ROW(column, b) <= ROW(x, y)` with the same rows, which is column = x and b = y.
func equalityOn(cond, column string) bool {
	var pattern string
	if open := strings.IndexByte(column, '('); open > 0 && strings.HasSuffix(column, ")") {
		function, inner := column[:open], column[open+1:len(column)-1]
		pattern = `\b` + regexp.QuoteMeta(function) + `\(\(?(?:\w+\.)?` + regexp.QuoteMeta(inner) + `\)?\)\s*=[^=]`
	} else {
		pattern = `(?:^|[^\w.])(?:\w+\.)?` + regexp.QuoteMeta(column) + `\)?(?:::\w+)?\)?\s*=[^=]`
	}
	return regexp.MustCompile(pattern).MatchString(cond) || rowPinned(cond, column)
}

// rowComparison is one `ROW(columns) operator ROW(values)` of an index condition, each row's list as
// the plan writes it.
type rowComparison struct {
	columns, operator, values string
}

// rowPinned reports whether cond holds a `>=` and a `<=` row comparison with the same columns and
// the same values, column among those columns, qualified or not.
func rowPinned(cond, column string) bool {
	comparisons := rowComparisons(cond)
	for _, lower := range comparisons {
		if lower.operator != ">=" || !slices.ContainsFunc(strings.Split(lower.columns, ","), func(c string) bool {
			c = strings.TrimSpace(c)
			return c == column || strings.HasSuffix(c, "."+column)
		}) {
			continue
		}
		if slices.Contains(comparisons, rowComparison{lower.columns, "<=", lower.values}) {
			return true
		}
	}
	return false
}

// rowComparisons is each `ROW(...) op ROW(...)` of cond, reading each row to its closing
// parenthesis outside quotes.
func rowComparisons(cond string) []rowComparison {
	var found []rowComparison
	for at := 0; ; {
		start := strings.Index(cond[at:], "ROW(")
		if start < 0 {
			return found
		}
		at += start
		columns, rest, ok := rowList(cond[at:])
		if !ok {
			return found
		}
		next := strings.TrimLeft(rest, " ")
		operator, _, _ := strings.Cut(next, " ")
		values, _, ok := rowList(strings.TrimLeft(strings.TrimPrefix(next, operator), " "))
		if ok && (operator == ">=" || operator == "<=" || operator == ">" || operator == "<") {
			found = append(found, rowComparison{columns, operator, values})
		}
		at += len("ROW(")
	}
}

// rowList reads `ROW(list)` at the start of s and returns list and what follows it.
func rowList(s string) (list, rest string, ok bool) {
	if !strings.HasPrefix(s, "ROW(") {
		return "", "", false
	}
	depth, quoted := 0, false
	for i := len("ROW"); i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return s[len("ROW("):i], s[i+1:], true
			}
		}
	}
	return "", "", false
}

// rangeOn reports whether cond, an index condition as the plan writes it, holds a range on column:
// `column > ...`, `>=`, `<` or `<=`, the column qualified or not, and cast or not
// (`(token)::text > ...`).
func rangeOn(cond, column string) bool {
	pattern := `(?:^|[^\w.])(?:\w+\.)?` + regexp.QuoteMeta(column) + `\)?(?:::\w+)?\s*(?:>=?|<=|<[^>=])`
	return regexp.MustCompile(pattern).MatchString(cond)
}

// Outline is plan's nodes, one a line, each indented under its parent: what a failure prints of a
// plan rather than its whole JSON.
func Outline(t testing.TB, plan []byte) string {
	t.Helper()
	nodes, err := nodesOf(plan)
	if err != nil {
		return err.Error()
	}
	depth := make([]int, len(nodes))
	var lines []string
	for i, node := range nodes {
		if node.Parent >= 0 {
			depth[i] = depth[node.Parent] + 1
		}
		line := strings.Repeat("  ", depth[i]) + node.String()
		if node.Loops > 0 {
			line += fmt.Sprintf(" [loops %v, rows %v]", node.Loops, node.Rows)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
