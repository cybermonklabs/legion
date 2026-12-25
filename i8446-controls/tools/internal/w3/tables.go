package w3

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

type Record map[string]string

type Table struct {
	Header []string
	Rows   []Record
}

func ReadTable(name string) (Table, error) {
	f, err := os.Open(name)
	if err != nil {
		return Table{}, err
	}
	defer f.Close()
	rd := csv.NewReader(f)
	rd.Comma = '\t'
	rd.FieldsPerRecord = -1
	// The controls' manifest is plain TSV, whose recorded texts quote the logs they match.
	rd.LazyQuotes = true
	header, err := rd.Read()
	if err != nil {
		return Table{}, fmt.Errorf("%s: %w", name, err)
	}
	seen := map[string]bool{}
	for _, v := range header {
		if v == "" || seen[v] {
			return Table{}, fmt.Errorf("%s: empty or duplicate column %q", name, v)
		}
		seen[v] = true
	}
	out := Table{Header: header}
	for n := 2; ; n++ {
		values, err := rd.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, fmt.Errorf("%s:%d: %w", name, n, err)
		}
		if len(values) != len(header) {
			return out, fmt.Errorf("%s:%d: %d fields, want %d", name, n, len(values), len(header))
		}
		row := Record{}
		for i, v := range values {
			row[header[i]] = v
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

func WriteTable(name string, t Table) error {
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	w.Comma = '\t'
	if err = w.Write(t.Header); err == nil {
		for _, r := range t.Rows {
			values := make([]string, len(t.Header))
			for i, k := range t.Header {
				values[i] = r[k]
			}
			if err = w.Write(values); err != nil {
				break
			}
		}
	}
	w.Flush()
	if err == nil {
		err = w.Error()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func Encode(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func Fields(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ";") {
		if v = strings.TrimSpace(v); v != "" && v != "-" {
			out = append(out, v)
		}
	}
	return out
}

var ItemHeader = []string{"id", "pr", "file", "declaration", "kind", "ordinal", "hunk", "global_hunk", "old_line", "new_line", "label", "row", "table", "text", "before", "after", "deleted", "check", "group", "end", "symbol", "mode", "adapt_commit", "reason", "test", "plant", "control", "link", "main_commit", "main_symbol", "run"}

func ItemRecord(it Item) Record {
	return Record{
		"id": it.ID, "pr": it.PR, "file": it.File, "declaration": it.Decl, "kind": it.Kind,
		"ordinal": strconv.Itoa(it.Ordinal), "hunk": strconv.Itoa(it.Hunk), "global_hunk": strconv.Itoa(it.GlobalHunk),
		"old_line": strconv.Itoa(it.OldLine), "new_line": strconv.Itoa(it.NewLine), "label": it.Label, "row": it.Row,
		"table": it.Table, "text": it.Text, "before": it.Before, "after": it.After,
		"deleted": strconv.FormatBool(it.Deleted), "check": strconv.FormatBool(it.Check),
	}
}

// Citation is a file:line reference of the ledger. Pin is "named" for a commit the ledger names,
// "head" for an at-this-head claim, "base" for the merge-base role, "main" for a claim about main
// with no commit, and empty for none. Text is the cited lines as recorded at CarriedFrom; an
// artifact citation names a member of the artifact in File instead.
type Citation struct {
	File        string `json:"file"`
	Start       int    `json:"start,omitempty"`
	End         int    `json:"end,omitempty"`
	Pin         string `json:"pin,omitempty"`
	Commit      string `json:"commit,omitempty"`
	AtHead      bool   `json:"at_head,omitempty"`
	Text        string `json:"text,omitempty"`
	CarriedFrom string `json:"carried_from,omitempty"`
	Symbol      string `json:"symbol,omitempty"`
	EndSymbol   string `json:"end_symbol,omitempty"`
	Artifact    string `json:"artifact,omitempty"`
}

func Citations(row Record) ([]Citation, error) {
	if strings.TrimSpace(row["citations"]) == "" {
		return nil, nil
	}
	var c []Citation
	err := json.Unmarshal([]byte(row["citations"]), &c)
	return c, err
}

var RowsHeader = []string{"id", "document", "pinned_key", "test", "end", "evidence", "owed", "wait", "fix_prs", "fix_commits", "state_document", "state_key", "cell_text", "removed_assertions", "removed_assertions_derived", "control", "base_role", "base_commit", "citations", "ledger_text"}

// CarriedSeparate is the end column of found-rows-2-md 24 while its separate pull request of this
// issue, open or merged, carries it (spec v34, "Found-rows-2-md 24 in a separate pull request").
const CarriedSeparate = "carried by its separate pull request"

// RuledEvidenceAfterMerge is INFRA-8086's ruling that spec v38 cites: at #10646's final head a row a
// fix on main ends passes when the ledger names the fixing pull request and its merge commit on
// main, and the evidence comment with R2's three facts comes after this issue's pull requests merge.
const RuledEvidenceAfterMerge = "dispatch://INFRA-8086/comment/368564bc-2146-433b-bcdc-5d3383e927e8"

// Ruling8530 is the architect's ruling on #8530's merge, which most hunk groups and review findings
// of #5701 and #5734 cite; after its link once, the ledger names it Ruling8530Name.
const Ruling8530 = "dispatch://INFRA-8446/comment/2309c541-66ea-492e-befb-9108551e2c3c"
const Ruling8530Name = "ruling 2309c541"

// waitText says what a row's owed evidence waits for, under each wait rows.tsv may name.
var waitText = map[string]string{
	"evidence-after-merge": "the evidence comment on this issue with R2's three facts, after this issue's pull requests merge",
	"fix-at-cause-copy":    "the tester's forced `c-fix-at-cause` result at the final head",
	"deletion-after-merge": "the deletion comment on INFRA-7852 that f8665765 asks for, after this pull request merges",
	"run-after-merge":      "one run after the merge that passes with the fix, and the end comment on INFRA-7852 (flake-rules-md sections 5 and 7)",
}

var FindingsHeader = []string{"id", "pr", "kind", "fix_commit", "commit_role", "reason", "repeats", "link", "citations", "ledger_text"}

func indexRecords(t Table) map[string]Record {
	m := map[string]Record{}
	for _, row := range t.Rows {
		m[row["id"]] = row
	}
	return m
}
