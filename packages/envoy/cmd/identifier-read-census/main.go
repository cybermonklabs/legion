// Command identifier-read-census writes cmd/dispatch/testdata/identifier-refusals/mixed-build-reads.json,
// the reads of B's code that mixed-build's prior-state check holds its two databases to
// (famMiscReadCensus). Run it at the root of packages/envoy in a checkout of the tested main:
//
//	go run ./cmd/identifier-read-census -out cmd/dispatch/testdata/identifier-refusals/mixed-build-reads.json [-review <file>]
//
// It loads the module's internal packages and cmd/dispatch from source, dependencies by their
// declarations alone, builds SSA and walks from each route's handler, from each function its
// declaration gives the route layers to call, a keyed write's replay among them (routeColumnRoots,
// flows.attribute), and from the route layers every handler runs in: static calls, functions
// referenced as values, each function the value a call calls can be, which the program stores
// where the call loads it, and each module method an interface call can run on, whoever declares
// the interface, another route's handler among them (flows, walkRoute). Each string expression of
// a reached function whose text reads as SQL is rendered from its source, every part it cannot
// read as a parameter, and also as each text it can take, local variables and module functions
// read through (renderer); each text is parsed with Postgres's parser. Each table a text reads
// (FROM, JOIN, the rows an UPDATE or DELETE changes, the conflict an INSERT meets) is a site: keyed
// by the columns, or JSON members, the top-level AND chain of its WHERE or join condition sets equal
// to a parameter or to another table's column, with the constants it sets others to; matched by
// those constants alone; for an ON CONFLICT with no target, a conflict site naming each inserted
// value, which the harness meets on every unique index the catalog names; and otherwise a
// whole-table read. Each schema table whose name stands as a word of the SQL of a text of a
// statement's reading that does not parse is a whole-table read the census could not classify
// (unparsedTexts), as is each table no parsing text reads that a part of one the census could not
// read, or a statement's own text that does not parse, mentions; and each schema table a name
// completed at run time can complete to is a whole-table read (completions). A route's sites are,
// at each path it is mounted at, its walk's and the layers' (routeReads). A route whose read class
// answers as_of (routesAtCut) runs its handler at a cut, where the store binds each statement to
// the cut (asof.Bind), the shadow of each shadowed table it names in front of it: each of its reads
// of such a table is read again as a statement the census writes, the table read by the read's own
// keys and constants and bound as the store binds it, whose sites are the route's too
// (shadowSites). In that statement a filter on a column of a common table expression it reads once
// keys the read that column copies row for row (cteBase, classifyRead). A route that serves other
// routes through a mux of their layers holds each member's sites, those it reads at a cut among
// them (routeMuxes, completeRoutes). A statement a text of which still reads a table whose name the
// census could not read is read again by its function's parameters, each call path and struct
// value apart, and by its parts (bodyStatements), and the census fails naming each statement a
// text of whose last reading it then still cannot read, that no rebuild holds (unreadStatements).
package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/sjawhar/envoy/cmd/internal/routegraph"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const modulePath = routegraph.ModulePath

// serverTags are the build tags the harness builds every Dispatch server it starts with (the tags
// each build_dispatch_bin call passes in scripts/e2e/dispatch-identifier-refusals.sh, and
// cmd/dispatch's serverTag), so the census loads the files of the program the harness runs.
const serverTags = "testhooks"

// serverPath is the Dispatch command, the server the harness runs.
const serverPath = modulePath + "/cmd/dispatch"

// serverLoad is how the census loads the module at dir: with the tags the harness builds each
// server with (serverTags), and for linux, the platform CI runs the harness on, whatever platform
// the census runs on, so it loads the files a build constraint keeps in the server CI runs and no
// other. errors takes each module package's load errors.
func serverLoad(dir string, errors io.Writer) routegraph.LoadConfig {
	return routegraph.LoadConfig{Dir: dir, BuildFlags: []string{"-tags=" + serverTags}, Env: append(os.Environ(), "GOOS=linux"), Errors: errors}
}

var (
	sqlVerb     = regexp.MustCompile(`(?i)\b(select|insert|update|delete)\b`)
	sqlClause   = regexp.MustCompile(`(?i)\b(from|into|set|join)\b`)
	verbRE      = regexp.MustCompile(`%(?:\[([0-9]+)\])?[-+# 0-9.*]*[a-zA-Z%]`)
	placeholder = regexp.MustCompile(`⟨[^⟩]*⟩`)
	unreadPart  = regexp.MustCompile(`\$?⟨[^⟩]*⟩`)
	// namedBefore, subqueryBefore, aliasListBefore, inBefore and setBefore end the text before an
	// unread part that names a table or column, that opens a subquery's parentheses, that is first
	// in the column list of an alias, that is IN's list or a VALUES row, and that is an UPDATE's SET
	// list, and distinctOnBefore before one that starts the select list after DISTINCT ON's
	// expressions; columnListAfter starts the text after one that ends the column list of a common
	// table expression, nameAfter after one that is an alias written before its column, and
	// suffixAfter after one that is the start of a name; lastWord is the word a text ends in.
	namedBefore      = regexp.MustCompile(`(?i)(\b(from|join|into|update|with|recursive|copy)\s+(only\s+)?|\binto\s+[A-Za-z0-9_.⟨⟩]+\s*\(\s*|\bconflict\s*\(\s*)$`)
	subqueryBefore   = regexp.MustCompile(`(?i)\b(from|join|lateral|exists|as|materialized)\s*\(\s*$`)
	aliasListBefore  = regexp.MustCompile(`(?i)\bas\s+[A-Za-z_][A-Za-z0-9_]*\s*\(\s*$`)
	columnListAfter  = regexp.MustCompile(`(?i)^\s*\)\s*as\s+(not\s+)?(materialized\s+)?\(`)
	inBefore         = regexp.MustCompile(`(?i)\b(in|values)\s*$`)
	setBefore        = regexp.MustCompile(`(?i)\bset\s*$`)
	distinctOnBefore = regexp.MustCompile(`(?i)\bdistinct\s+on\s*\([^()]*\)\s*$`)
	nameAfter        = regexp.MustCompile(`^[A-Za-z]`)
	suffixAfter      = regexp.MustCompile(`^_`)
	lastWord         = regexp.MustCompile(`[A-Za-z0-9_]+$`)
	// cteDefAfter starts the text after an unread part that a common table expression's definition
	// follows, perhaps past further unread parts of the list, and nameDefAfter after one that is the
	// name of such a definition; withBefore ends the text before one that is first in a WITH list,
	// endedCTEBefore before one that follows an ended definition or another unread part of the list,
	// and selectAfter starts the text after one the statement's SELECT follows; caseBefore and
	// armsEndAfter mark one that is a CASE's WHEN arms.
	cteDefAfter    = regexp.MustCompile(`(?i)^\s*(,?\s*\$?⟨[^⟩]*⟩\s*)*,?\s*[A-Za-z_][A-Za-z0-9_]*\s*(\([^()]*\))?\s+as\s+(not\s+)?(materialized\s+)?\(`)
	nameDefAfter   = regexp.MustCompile(`(?i)^\s*(\([^()]*\)\s*)?as\s+(not\s+)?(materialized\s+)?\(`)
	withBefore     = regexp.MustCompile(`(?i)\bwith\s+(recursive\s+)?$`)
	endedCTEBefore = regexp.MustCompile(`[)⟩]\s*,\s*$`)
	selectAfter    = regexp.MustCompile(`(?i)^(\s*\$?⟨[^⟩]*⟩)*\s*select\b`)
	// materializedBefore ends the text before an unread part that is a common table expression's
	// body written after AS [NOT] MATERIALIZED, setOpBefore before one that is an arm of a UNION,
	// EXCEPT or INTERSECT; clauseAfter starts the text after one that a clause of its query
	// follows, and joinAfter after one that a join follows.
	materializedBefore = regexp.MustCompile(`(?i)\bas\s+(not\s+)?materialized\s*$`)
	setOpBefore        = regexp.MustCompile(`(?i)\b(union|except|intersect)(\s+all)?\s*$`)
	clauseAfter        = regexp.MustCompile(`(?i)^\s*(order\s+by|group\s+by|limit|offset|union|except|intersect|where|having|from|fetch)\b`)
	joinAfter          = regexp.MustCompile(`(?i)^\s*((cross|left|right|full|inner)\s+(outer\s+)?)?join\b`)
	caseBefore         = regexp.MustCompile(`(?i)\bcase\s*$`)
	armsEndAfter       = regexp.MustCompile(`(?i)^\s*(else|end)\b`)
	mentionedRE        = regexp.MustCompile(`(?i)\b(?:from|join|update|into)\s+(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)`)
	nameWord           = regexp.MustCompile(`[a-z_][a-z0-9_]*`)
	// formatVerb is a verb of a fmt format string: a text that holds one is formatted, and the call
	// that formats it sends its result in its place.
	formatVerb   = regexp.MustCompile(`%(?:\[[0-9]+\])?[-+# 0-9.]*[sdvqgw](?:[^A-Za-z0-9_]|$)`)
	migrationsAt = filepath.Join("internal", "dispatch", "store", "migrations")
)

// site is one table one statement reads: its rule, keyed (by Keys and Prefix, with Match), matched
// (by Match), conflict (by Inserted) or a whole-table read. A Prefix column is read where its value
// starts with a value the request carries, as an id prefix's range reads it.
type site struct {
	Table    string                   `json:"table"`
	Pos      string                   `json:"pos"`
	Rule     string                   `json:"rule"`
	Keys     []string                 `json:"keys,omitempty"`
	Prefix   []string                 `json:"prefix,omitempty"`
	Match    map[string][]string      `json:"match,omitempty"`
	Inserted map[string]insertedValue `json:"inserted,omitempty"`
}

// insertedValue is what an INSERT puts into one column: a bound value (a parameter or another
// table's column), constants, or a value of any other kind.
type insertedValue struct {
	Bound   bool     `json:"bound,omitempty"`
	Const   []string `json:"const,omitempty"`
	Unknown bool     `json:"unknown,omitempty"`
}

type census struct {
	BaseCommit string           `json:"base_commit"`
	Sites      []site           `json:"sites"`
	Routes     map[string][]int `json:"routes"`
	Statements []resolution     `json:"statements"`
}

// resolution is how the census read the tables of the statements at one position, so a reader can
// hold the set it read against the code: by a rebuild, by the field rule (a struct field read as
// each composite literal of its type gives it), by the parameter rule (a parameter read as each
// text the calls of its function pass), by the part rule (each part of a text that reads a table
// the census cannot name read as each text it takes alone, partTexts), by the completion rule (a
// name a part completes read as each schema table it can complete to, completions), by the walk
// rule (a walk start the closure cannot reach, which reads graph_tuples whole), by the unparsed
// rule (texts that do not parse, each schema table they name held whole, unparsedTexts: how many,
// and the parser's error on the first), by the shadow rule (a read of a shadowed table, by a route
// that reads at a cut, read as the shadow the store binds in front of it, shadowSites: Shadows
// names those tables), or by the classifier alone; the tables its sites name; and, by field
// (Type.field, or variable.field), by parameter (function(parameter)), by part ("part" and its
// source) and by completed name ("completed" and the name, … where the part stands), the texts
// each rule read. A field, parameter or part whose texts hold one the census cannot read is no
// closed set: its texts are under unread, and its rule is not named. A value read in its place by
// another statement (inlined) has none.
type resolution struct {
	Pos           string              `json:"pos"`
	Rules         []string            `json:"rules"`
	Tables        []string            `json:"tables,omitempty"`
	Texts         map[string][]string `json:"texts,omitempty"`
	Unread        map[string][]string `json:"unread,omitempty"`
	UnparsedTexts int                 `json:"unparsed_texts,omitempty"`
	Unparsed      string              `json:"unparsed,omitempty"`
	Shadows       []string            `json:"shadows,omitempty"`
}

// resolutions is the resolution of each position stmts hold, each statement's sites as classified
// names them, in position order.
func resolutions(stmts []statement, classified map[statement][]site, sch migrated) []resolution {
	byPos := map[string]*resolution{}
	for _, s := range stmts {
		if s.inlined {
			continue
		}
		res := byPos[s.pos]
		if res == nil {
			res = &resolution{Pos: s.pos, Texts: map[string][]string{}, Unread: map[string][]string{}}
			byPos[s.pos] = res
		}
		read := map[string][]string{}
		if s.read != "" {
			fail(json.Unmarshal([]byte(s.read), &read))
		}
		for name, texts := range read {
			res.Texts[name] = slices.Compact(slices.Sorted(slices.Values(append(res.Texts[name], texts...))))
		}
		switch {
		case s.walkUnreached:
			res.Rules = append(res.Rules, "walk")
		case hasRebuild(s):
			res.Rules = append(res.Rules, "rebuild")
		default:
			completed, _ := completions(s, sch)
			for name, tables := range completed {
				res.Rules = append(res.Rules, "completed")
				res.Texts[name] = tables
			}
			if texts := s.unparsedTexts(); len(texts) > 0 {
				res.Rules = append(res.Rules, "unparsed")
				res.UnparsedTexts += len(texts)
				if res.Unparsed == "" {
					res.Unparsed = parserError(texts[0])
				}
			}
		}
		for _, st := range classified[s] {
			res.Tables = append(res.Tables, st.Table)
		}
	}
	out := make([]resolution, 0, len(byPos))
	for _, res := range byPos {
		for name, texts := range res.Texts {
			rule := "field"
			switch {
			case strings.HasPrefix(name, "completed "):
				continue
			case strings.HasPrefix(name, "part "):
				rule = "part"
			case strings.HasSuffix(name, ")"):
				rule = "parameter"
			}
			if slices.ContainsFunc(texts, placeholder.MatchString) {
				res.Unread[name] = texts
				delete(res.Texts, name)
				continue
			}
			res.Rules = append(res.Rules, rule)
		}
		if len(res.Rules) == 0 {
			res.Rules = []string{"classifier"}
		}
		res.Rules = slices.Compact(slices.Sorted(slices.Values(res.Rules)))
		res.Tables = slices.Compact(slices.Sorted(slices.Values(res.Tables)))
		if len(res.Texts) == 0 {
			res.Texts = nil
		}
		if len(res.Unread) == 0 {
			res.Unread = nil
		}
		out = append(out, *res)
	}
	slices.SortFunc(out, func(a, b resolution) int { return strings.Compare(a.Pos, b.Pos) })
	return out
}

type review struct {
	site
	SQL        string   `json:"sql"`
	Variants   []string `json:"variants,omitempty"`
	Rebuilt    []string `json:"rebuilt,omitempty"`
	ParseError string   `json:"parse_error,omitempty"`
}

// rebuild is a statement the census renders only in part (⟨...⟩ marks a part it cannot read), or
// a fragment naming the alias of the statement it is sent in, rebuilt by hand from its source. file
// is its source file and template the text the census renders for it, its whitespace run together,
// by which the census finds the statement wherever the file puts it (rebuildOf), so a changed
// statement takes no rebuild and leaves its rebuild unused (unusedRebuilds) rather than keeping a
// stale one; sql is each statement the code sends there; sites is how those read each table, by
// the classifier's rules.
type rebuild struct {
	file     string
	template string
	sql      []string
	sites    []site
}

// rebuilds are the statements the census reads by hand, each by its own comment, among them
// refs/prefix.go's reads of the items an id prefix names (ResolvePrefix). Each of those reads
// its prefix as uuidRange's range: the ids whose text starts with the prefix, lowercased, which
// the sql writes as starts_with and the site as a Prefix column. A scope (an issue key, a
// document) only narrows a read, so each rebuild leaves its filter out, but keeps the read of the
// artifact whose ref_key a document scope names.
// andVisible and andReads add access fragments the census reads where they are rendered:
// andReads's clause (access.OwnedRowClause, access.MessageClause, access.DocumentClause) reads
// the joins of the statement it is sent in, and any table of its own where access writes it. A
// fragment a statement's local is assigned is rebuilt on its own, where it classifies unless it is
// inlined (renderedStatements), and the statement's rebuild holds its reads too.
var rebuilds = []rebuild{
	// The document scope of an ask or comment prefix: the artifact whose ref_key the scope names,
	// which is a document's ref_key a held artifacts row (api's documentRefKey) or the text carries.
	{
		file:     "internal/dispatch/refs/prefix.go",
		template: `and item.artifact_id = (select id from artifacts where ref_key = ⟨args.param(scope.Document)⟩)`,
		sql:      []string{`select id from artifacts where ref_key = $1`},
		sites:    []site{{Table: "artifacts", Rule: "keyed", Keys: []string{"ref_key"}}},
	},
	// itemPrefixCandidates: the asks or comments (table, the kind's item table) whose id the prefix
	// starts, each with its issue and document by its own keys, and the artifact whose ref_key a
	// document scope names (the document scope above). Its visibility clause
	// (access.OwnedRowClause) reads the issue's and the document's columns these joins give.
	{
		file:     "internal/dispatch/refs/prefix.go",
		template: `select item.id::text, item.issue_key, coalesce(issue.project_key, doc.project_key, ''), coalesce(doc.slug, ''), item.⟨column⟩, ⟨ItemKind(kind).postMarkColumns("item")⟩ from ⟨table⟩ item left join issues issue on issue.key = item.issue_key left join artifacts doc on doc.id = item.artifact_id where item.id >= ⟨low⟩::uuid and item.id <= ⟨high⟩::uuid⟨scoped⟩⟨visible⟩ order by item.id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
		sql: []string{
			`select item.id::text, item.issue_key, coalesce(issue.project_key, doc.project_key, ''), coalesce(doc.slug, ''), item.question from asks item left join issues issue on issue.key = item.issue_key left join artifacts doc on doc.id = item.artifact_id where starts_with(item.id::text, lower($1)) order by item.id limit 21`,
			`select item.id::text, item.issue_key, coalesce(issue.project_key, doc.project_key, ''), coalesce(doc.slug, ''), item.body from comments item left join issues issue on issue.key = item.issue_key left join artifacts doc on doc.id = item.artifact_id where starts_with(item.id::text, lower($1)) order by item.id limit 21`,
			`select id from artifacts where ref_key = $1`,
		},
		sites: []site{
			{Table: "asks", Rule: "keyed", Prefix: []string{"id"}},
			{Table: "comments", Rule: "keyed", Prefix: []string{"id"}},
			{Table: "issues", Rule: "keyed", Keys: []string{"key"}},
			{Table: "artifacts", Rule: "keyed", Keys: []string{"id"}},
			{Table: "artifacts", Rule: "keyed", Keys: []string{"ref_key"}},
		},
	},
	// messagePrefixCandidates' candidates: the messages whose id the prefix starts.
	{
		file:     "internal/dispatch/refs/prefix.go",
		template: `select m.id, m.issue_key, m.body, ⟨ItemMessage.postMarkColumns("m")⟩ from messages m where m.id >= ⟨args.param(lower)⟩::uuid and m.id <= ⟨args.param(upper)⟩::uuid`,
		sql:      []string{`select m.id, m.issue_key, m.body from messages m where starts_with(m.id::text, lower($1)) order by m.id limit 21`},
		sites:    []site{{Table: "messages", Rule: "keyed", Prefix: []string{"id"}}},
	},
	// A direct message candidate's thread: up reads each candidate and then each message it replies
	// to, by id; thread reads each reply to a message held, by in_reply_to.
	{
		file:     "internal/dispatch/refs/prefix.go",
		template: `, up as ( select c.id as candidate, m.id as node, m.target, m.in_reply_to from candidates c join messages m on m.id = c.id where c.issue_key is null union all select u.candidate, m.id, m.target, m.in_reply_to from up u join messages m on m.id = u.in_reply_to ), root as (select candidate, node, target from up where in_reply_to is null), thread as ( select candidate, node from root union all select t.candidate, m.id from thread t join messages m on m.in_reply_to = t.node )`,
		sql: []string{
			`select m.id, m.target, m.in_reply_to from messages m where m.id = $1`,
			`select m.id from messages m where m.in_reply_to = $1`,
		},
		sites: []site{
			{Table: "messages", Rule: "keyed", Keys: []string{"id"}},
			{Table: "messages", Rule: "keyed", Keys: []string{"in_reply_to"}},
		},
	},
	// inConversation: whether a message of a candidate's thread, by its id, was written by the
	// viewer's session.
	{
		file:     "internal/dispatch/refs/prefix.go",
		template: `coalesce((select r.target from root r where r.candidate = c.id) = ⟨args.param("session:" + viewer.Session)⟩, false) or exists ( select 1 from thread t join messages m on m.id = t.node where t.candidate = c.id and m.author->>'kind' = 'session' and m.author->>'id' = ⟨args.param(viewer.Session)⟩ )`,
		sql:      []string{`select exists (select 1 from messages m where m.id = $1 and m.author->>'kind' = 'session' and m.author->>'id' = $2)`},
		sites:    []site{{Table: "messages", Rule: "keyed", Keys: []string{"id"}}},
	},
	// messagePrefixCandidates: the messages whose id the prefix starts (its candidates, above), held
	// to the viewer where access.MessageClause is written; a direct message candidate's thread (its
	// threads, above): up reads each candidate and then each message it replies to, by id, and
	// thread reads each reply to a message held, by in_reply_to; whether the viewer's session wrote
	// a message of the thread, by its id (inConversation, above); and each candidate's issue by its
	// key.
	{
		file:     "internal/dispatch/refs/prefix.go",
		template: `with recursive candidates as (⟨candidates⟩)⟨threads⟩ select c.id::text, c.issue_key, coalesce(i.project_key, ''), c.body, c.edited_at, c.deleted_at, c.deleted_by, ⟨inConversation⟩ from candidates c left join issues i on i.key = c.issue_key order by c.id`,
		sql: []string{
			`select m.id::text, m.issue_key, coalesce(i.project_key, ''), m.body from messages m left join issues i on i.key = m.issue_key where starts_with(m.id::text, lower($1)) order by m.id`,
			`select m.id, m.target, m.in_reply_to from messages m where m.id = $1`,
			`select m.id from messages m where m.in_reply_to = $1`,
		},
		sites: []site{
			{Table: "messages", Rule: "keyed", Prefix: []string{"id"}},
			{Table: "messages", Rule: "keyed", Keys: []string{"id"}},
			{Table: "messages", Rule: "keyed", Keys: []string{"in_reply_to"}},
			{Table: "issues", Rule: "keyed", Keys: []string{"key"}},
		},
	},
	// standingWalkSQL's part_of walk: each step reads the current part_of tuple out of a node it
	// holds (CurrentFarEndSQL), keyed by the node's id, the walk's start or the far end of a tuple
	// a step read, which the closure carries to its fixpoint. A start the closure cannot reach reads
	// the table whole (walkStartParams, renderedStatements).
	{
		file:     "internal/dispatch/refs/reasoning_nodes.go",
		template: "with recursive ⟨name⟩ (⟨columns⟩) as ( select (⟨kindExpr⟩)::text, (⟨idExpr⟩)::text⟨start⟩ union select placed.to_kind, placed.to_id⟨step⟩ from ⟨name⟩ cross join lateral ( ⟨CurrentFarEndSQL(storedKindSQL(name + `.kind`), name + `.id`, graphstore.TuplePartOf)⟩ ) placed where ⟨graphstore.AddressKindSQL(name + `.kind`, name + `.id`)⟩ in (⟨store.QuoteLiterals(standingKinds)⟩) )",
		sql:      []string{`select newest.to_kind, newest.to_id from (select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted from graph_tuples t where t.from_id = $1 and t.kind = 'part_of' order by t.to_kind, t.to_id, t.seq desc) newest where newest.asserted`},
		sites:    []site{{Table: "graph_tuples", Rule: "keyed", Keys: []string{"from_id"}}},
	},
	// StaleSQL: the walk (standingWalkSQL's, above), the lens at its foot by its id, which a tuple
	// the walk read names, and the document of the foot's address by its ref_key, the part of the
	// address before '#', which the closure adds for every owner#block value.
	{
		file:     "internal/dispatch/refs/reasoning_nodes.go",
		template: "exists (⟨standingWalkSQL(`stale_walk`, kindExpr, idExpr, &below)⟩ select 1 from stale_walk stale_foot cross join lateral ( select stale_lens.attributes->>'artifact_id' as recorded from graph_nodes stale_lens where stale_lens.kind = 'lens' and stale_lens.id = stale_foot.below offset 0 ) stale_lens where ⟨foot⟩ not in (⟨store.QuoteLiterals(standingKinds)⟩) and stale_lens.recorded is not null and (select stale_row.id::text from artifacts stale_row where stale_row.ref_key = split_part(stale_foot.id, '#', 1)) is distinct from stale_lens.recorded)",
		sql: []string{
			`select stale_lens.attributes->>'artifact_id' from graph_nodes stale_lens where stale_lens.kind = 'lens' and stale_lens.id = $1`,
			`select stale_row.id::text from artifacts stale_row where stale_row.ref_key = $1`,
		},
		sites: []site{
			{Table: "graph_tuples", Rule: "keyed", Keys: []string{"from_id"}},
			{Table: "graph_nodes", Rule: "keyed", Keys: []string{"id"}, Match: map[string][]string{"kind": {"lens"}}},
			{Table: "artifacts", Rule: "keyed", Keys: []string{"ref_key"}},
		},
	},
	// queueBlockRefs' insert of an item's block mentions (tables, the receiver's itemTables, one of
	// the three ItemKind.tables gives): the conflict it meets on the kind's block-mention table,
	// whose key holds the item ($1), so keyed by the item's column, a superset of the rows the
	// target meets; and each mention's own refs row by its from_id, the item.
	{
		file:     "internal/dispatch/refs/item_blocks.go",
		template: `insert into ⟨tables.refs⟩ (⟨tables.item⟩, block_id, from_node, to_kind, to_id, kind, created_at, source_seq) select $1::uuid, p.block_id, $6::text || '/' || $1::uuid::text || '#' || p.block_id, p.to_kind, p.to_id, p.kind, coalesce(case when $8::boolean then r.created_at end, $7::timestamptz), case when $8::boolean then r.source_seq end from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id) left join refs r on r.from_kind = $6 and r.from_id = $1::uuid::text and r.to_kind = p.to_kind and r.to_id = p.to_id on conflict (⟨tables.item⟩, block_id, to_kind, to_id, kind) do nothing`,
		sql: []string{
			`select 1 from comment_block_refs where comment_id = $1`,
			`select 1 from message_block_refs where message_id = $1`,
			`select 1 from ask_block_refs where ask_id = $1`,
			`select r.created_at, r.source_seq from refs r where r.from_id = $1::uuid::text`,
		},
		sites: []site{
			{Table: "comment_block_refs", Rule: "keyed", Keys: []string{"comment_id"}},
			{Table: "message_block_refs", Rule: "keyed", Keys: []string{"message_id"}},
			{Table: "ask_block_refs", Rule: "keyed", Keys: []string{"ask_id"}},
			{Table: "refs", Rule: "keyed", Keys: []string{"from_id"}},
		},
	},
	// artifactPrefixCandidates: the documents whose id the prefix starts.
	{
		file:     "internal/dispatch/refs/prefix.go",
		template: `select ⟨documentColumns("a")⟩, a.name from artifacts a where a.id >= ⟨low⟩::uuid and a.id <= ⟨high⟩::uuid⟨scoped⟩⟨visible⟩ order by a.id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
		sql:      []string{`select a.id::text, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.kind, a.is_primary, a.name from artifacts a where starts_with(a.id::text, lower($1)) order by a.id limit 21`},
		sites:    []site{{Table: "artifacts", Rule: "keyed", Prefix: []string{"id"}}},
	},
	// blockPrefixCandidates at a pinned version: the document the scope's ref_key names, the texts
	// of its blocks whose id the prefix starts, and its indexed version.
	{
		file:     "internal/dispatch/refs/prefix.go",
		template: `select t.block_id, t.text, ⟨documentColumns("a")⟩ from artifacts a cross join lateral ( select distinct on (b.block_id) b.block_id, b.text from document_block_texts b where b.artifact_id = a.id and b.version <= ⟨version⟩ and starts_with(lower(b.block_id), ⟨written⟩) order by b.block_id, b.version desc ) t where a.ref_key = ⟨document⟩ and t.text is not null and exists (select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = ⟨version⟩)⟨visible⟩ order by t.block_id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
		sql:      []string{`select t.block_id, t.text, a.id::text from artifacts a cross join lateral (select distinct on (b.block_id) b.block_id, b.text from document_block_texts b where b.artifact_id = a.id and b.version <= $3 and starts_with(lower(b.block_id), $2) order by b.block_id, b.version desc) t where a.ref_key = $1 and t.text is not null and exists (select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = $3) order by t.block_id limit 21`},
		sites: []site{
			{Table: "artifacts", Rule: "keyed", Keys: []string{"ref_key"}},
			{Table: "document_block_texts", Rule: "keyed", Keys: []string{"artifact_id"}, Prefix: []string{"block_id"}},
			{Table: "document_indexed_versions", Rule: "keyed", Keys: []string{"artifact_id"}},
		},
	},
	// blockPrefixCandidates at the latest version: the document the scope's ref_key names and its
	// blocks whose id the prefix starts.
	{
		file:     "internal/dispatch/refs/prefix.go",
		template: `select d.block_id, d.excerpt, ⟨documentColumns("a")⟩ from document_blocks d join artifacts a on a.id = d.artifact_id where a.ref_key = ⟨document⟩ and starts_with(lower(d.block_id), ⟨written⟩)⟨visible⟩ order by d.block_id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
		sql:      []string{`select d.block_id, d.excerpt, a.id::text from document_blocks d join artifacts a on a.id = d.artifact_id where a.ref_key = $1 and starts_with(lower(d.block_id), $2) order by d.block_id limit 21`},
		sites: []site{
			{Table: "artifacts", Rule: "keyed", Keys: []string{"ref_key"}},
			{Table: "document_blocks", Rule: "keyed", Keys: []string{"artifact_id"}, Prefix: []string{"block_id"}},
		},
	},
	// IssueComponentChainOn's comp_chain reads chain, a walk the statement it is sent in defines
	// (refs.IssueChainTerm), and every caller names one: api's issue reads' subjects_chain, through
	// issueComponentsTermsOn and issueComponentsTermsAtCutOn, passed as values, and graphcensus's
	// resolved-issue read's census_chain. It reads no table; the walk's reads are held where the
	// walk is written.
	{
		file:     "internal/dispatch/refs/issues.go",
		template: `comp_chain as ( select c.start, c.project_key, c.key, c.parent_key, c.depth from ⟨chain⟩ c where c.in_project )`,
	},
	// searchBM25ConditionFirst's scan reads name, the condition_<kind> CTE the read's WITH defines
	// (kind each of searchIndexedKinds), and ordered, a body scan each caller writes
	// (searchBM25BodyScan, searchBM25RescoredScan), under answered, the gate over the
	// condition_candidates CTE (searchBM25ConditionGate). It reads no table; the tables the CTEs,
	// the scans and the gate read are held where each is written.
	{
		file:     "internal/dispatch/api/search_bm25.go",
		template: `(select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score from ⟨name⟩ matched where ⟨answered⟩) union all (select ordered.kind, ordered.id, ordered.written_at, ordered.item, ordered.name, ordered.body, ordered.score from ⟨ordered⟩ ordered where not (⟨answered⟩))`,
	},
}

// rebuildOf is the rebuild of s: the one whose file is s's and whose template is s's text, its
// whitespace run together; false where none is.
func rebuildOf(s statement) (rebuild, bool) {
	file := s.pos[:max(0, strings.LastIndex(s.pos, ":"))]
	text := strings.Join(strings.Fields(s.text), " ")
	for _, r := range rebuilds {
		if r.file == file && r.template == text {
			return r, true
		}
	}
	return rebuild{}, false
}

// hasRebuild reports whether s has a rebuild (rebuildOf).
func hasRebuild(s statement) bool {
	_, ok := rebuildOf(s)
	return ok
}

// rebuildSQL is each statement the code sends where s has a rebuild (rebuildOf).
func rebuildSQL(s statement) []string {
	r, _ := rebuildOf(s)
	return r.sql
}

// rebuilt is the sites of s where it has a rebuild (rebuildOf), at s's position, and false
// otherwise.
func rebuilt(s statement) ([]site, bool) {
	r, ok := rebuildOf(s)
	if !ok {
		return nil, false
	}
	out := make([]site, len(r.sites))
	for i, st := range r.sites {
		st.Pos = s.pos
		out[i] = st
	}
	return out, true
}

// unusedRebuilds is the error naming each rebuild that no statement of stmts takes (rebuildOf), and
// nil where each is taken. A statement whose text changed is classified as any other is, and its
// rebuild would stand unread. A walk's unreached start takes none, as classify reads it whole
// before it looks for a rebuild; an inlined fragment's takes its rebuild where its text is the
// rebuild's.
func unusedRebuilds(stmts []statement) error {
	taken := map[string]bool{}
	for _, s := range stmts {
		if r, ok := rebuildOf(s); ok && !s.walkUnreached {
			taken[r.file+"\x00"+r.template] = true
		}
	}
	var unused []string
	for _, r := range rebuilds {
		if !taken[r.file+"\x00"+r.template] {
			unused = append(unused, fmt.Sprintf("%s: %q", r.file, r.template))
		}
	}
	if len(unused) == 0 {
		return nil
	}
	slices.Sort(unused)
	return fmt.Errorf("no statement of these rebuilds' files renders the text its rebuild was made from: rebuild it from the statement the code now sends, or remove it where the code sends none:\n\t%s", strings.Join(unused, "\n\t"))
}

// unnamedRelations is the error naming, by position, each name a statement of stmts reads as a
// table that is neither a table nor a view of the migrations (unknown, by statement, as classify
// gives it) and none of these, which hold none of the rows of Dispatch's database a request reads,
// and each function, trigger or view whose reads the census cannot hold (classify writes each with
// why); nil where there is none. walksAt is the walks of the census that reach the function at a
// position (walkCover), and a definition is a text that defines the name as a common table
// expression (cteDefinition, or startsCTE for a completed name): a statement's text, or a module
// string literal's string expression, whose code is its function's or, for a literal in a global's
// initializer, the code of each function that reads that global (moduleLiteral.users):
//   - an unqualified name the statement's own texts (its text, variants, own texts and reading)
//     define;
//   - an unqualified name, or a name a run-time part completes (start…end, as classify writes one
//     that completes no table or view), that a definition defines where every walk that reaches the
//     statement's function reaches a definition's code: each route that holds the statement then
//     holds the definition's reads, as a WITH list's fragment one function writes is read where
//     another fragment of the statement names it;
//   - an unqualified name each of whose writings in the statement's texts lies within a module
//     literal written there verbatim (its carriers), where every walk that reaches the code of each
//     carrier reaches a definition's code: the name is sent only where a carrier's code runs, and
//     each route that runs it holds the definition's reads (carried);
//   - an unqualified name some module text defines, which no module text uses as a relation but
//     where that same text defines it, so it can never name a relation of Dispatch's database
//     (moduleDefines);
//   - an unqualified name its own texts hand, as a string literal, to a part the census leaves
//     unread, the call that writes the common table expression of that name, as
//     refs.standingWalkSQL does, a call of the statement's own function;
//   - an alias its own texts write after a part (⟨part⟩ name, or public.⟨part⟩ name for one
//     qualified with public), or that a module literal written verbatim in its texts begins with
//     after the space the code writes it after (` part on …`), which a text reads as the table only
//     where the census renders the part before it empty, a text no run sends;
//   - the census's own stand-ins for a part it cannot read, each as a whole name: census_unread_N,
//     unqualified or in public, and census_outer (unreadParts, parseText); a whole stand-in read as
//     a table is a part where a table is named, public.⟨part⟩ among them, which unreadStatements
//     fails naming, and classify maps one within a name to the completion it stands in;
//   - a PostgreSQL system catalog: pg_catalog's, and an unqualified pg_ name, which every search
//     path reads before its own schemas, and information_schema's;
//   - a relation of the events database, the store telemetry's Reader reads, a ClickHouse database,
//     not Dispatch's;
//   - an unqualified broker_schema_migrations, the broker's migration runner's table (cipher/store's
//     versionTable), which pgmigrate's statements read on the broker's database, the census reading
//     them with each store's table as their callers pass it;
//   - every name of a statement whose text reaches no database call (reachOf, as dbReach shows it),
//     whatever the text looks like, a route's description in prose or a log line among them: no
//     database is handed the text, so no request reads rows through it;
//   - in a statement whose text dbReach can neither show reaches a database call nor show reaches
//     none, a name a text that does not parse writes after FROM or JOIN where SQL cannot go on as
//     the text does after the relation and any alias (unfollowed, as unparsedRelations marks it):
//     Postgres parses no such text, so no request reads rows through it;
//   - every name of such a statement a reviewed entry names (reviewed, undecidedTexts) by its
//     position and its exact rendered text, with the reason a reviewer found no request runs it.
//     A text dbReach shows reaches a database call is SQL whatever it looks like, and each of its
//     names, as each other name of an undecided text, is held to the reasons above. An entry that
//     covers a text dbReach shows reaches a database call fails, and so does one no undecided
//     statement matches, its text changed, its position gone or its text decided.
func unnamedRelations(stmts []statement, literals []moduleLiteral, unknown map[statement][]string, walksAt func(place string) []uint64, reachOf func(statement) reach, reviewed []undecidedText) error {
	// Each common table expression a statement's texts or a literal's expression defines, by name,
	// and each one whose start a part completes, by its start and end, with the walks that reach the
	// code of the text that defines it.
	defs, starts := map[string][]uint64{}, map[[2]string][]uint64{}
	index := func(texts []string, walks []uint64) {
		if walks == nil {
			return
		}
		for _, text := range texts {
			for _, m := range cteDefinition.FindAllStringSubmatch(text, -1) {
				name := strings.ToLower(m[1])
				defs[name] = union(defs[name], walks)
			}
			for _, m := range cteStart.FindAllStringSubmatch(text, -1) {
				k := [2]string{strings.ToLower(m[1]), strings.ToLower(m[2])}
				starts[k] = union(starts[k], walks)
			}
		}
	}
	for _, o := range stmts {
		index(o.texts(), walksAt(o.where()))
	}
	byWord := map[string][]moduleLiteral{}
	moduleDefined, usedElsewhere := map[string]bool{}, map[string]bool{}
	for _, l := range literals {
		var walks []uint64
		for _, u := range l.users {
			walks = union(walks, walksAt(u))
		}
		index([]string{l.enclosing}, walks)
		for _, w := range slices.Compact(slices.Sorted(slices.Values(identWord.FindAllString(strings.ToLower(l.text), -1)))) {
			byWord[w] = append(byWord[w], l)
		}
		here := map[string]bool{}
		for _, m := range cteDefinition.FindAllStringSubmatch(l.enclosing, -1) {
			here[strings.ToLower(m[1])] = true
			moduleDefined[strings.ToLower(m[1])] = true
		}
		for _, name := range append(relationsIn(l.text), relationsIn(l.enclosing)...) {
			if !here[name] {
				usedElsewhere[name] = true
			}
		}
	}
	definedBy := func(name string) []uint64 { return defs[name] }
	completedBy := func(start, end string) []uint64 {
		var out []uint64
		for name, walks := range defs {
			if completes(name, start, end) {
				out = union(out, walks)
			}
		}
		for k, walks := range starts {
			if k[0] == start && (end == "" || k[1] == end) {
				out = union(out, walks)
			}
		}
		return out
	}
	moduleDefines := func(name string) bool { return moduleDefined[name] && !usedElsewhere[name] }
	var failed, uncalled, covering []string
	used := make([]bool, len(reviewed))
	open := map[string]string{}
	for _, s := range stmts {
		if len(unknown[s]) == 0 {
			continue
		}
		reached := reachOf(s)
		if reached == reachesNone {
			continue
		}
		if i := slices.IndexFunc(reviewed, func(e undecidedText) bool { return e.pos == s.pos && e.text == s.text }); i >= 0 {
			if reached == reachesUnknown {
				used[i] = true
				continue
			}
			covering = append(covering, s.pos)
		}
		own := s.texts()
		walks := walksAt(s.where())
		carried := func(name string) bool {
			held := literalCarriers(own, byWord[name], name)
			if len(held) == 0 {
				return false
			}
			defs := definedBy(name)
			for _, l := range held {
				for _, u := range l.users {
					if !subset(walksAt(u), defs) {
						return false
					}
				}
			}
			return true
		}
		for _, name := range unknown[s] {
			name, prose := strings.CutSuffix(name, unfollowed)
			if prose && reached == reachesUnknown {
				continue
			}
			if strings.Contains(name, " ") {
				uncalled = append(uncalled, s.pos+": "+name)
				if reached == reachesUnknown {
					open[s.pos] = s.text
				}
				continue
			}
			schema, bare, qualified := strings.Cut(name, ".")
			if !qualified {
				schema, bare = "", name
			}
			start, end, completed := strings.Cut(bare, "…")
			alias := !completed || end == ""
			word := regexp.QuoteMeta(start)
			switch {
			case schema == "pg_catalog", schema == "information_schema", schema == "events":
				continue
			case schema == "public" && (standIn.MatchString(bare) || slices.ContainsFunc(own, regexp.MustCompile(`(?i)public\s*\.\s*⟨[^⟩]*⟩\s+(?:as\s+)?`+regexp.QuoteMeta(bare)+`\b`).MatchString)):
				continue
			case schema != "":
			case standIn.MatchString(bare), bare == "census_outer", bare == "broker_schema_migrations", strings.HasPrefix(bare, "pg_"):
				continue
			case !completed && definesCTE(bare, own),
				!completed && walks != nil && subset(walks, definedBy(bare)),
				!completed && carried(bare),
				!completed && moduleDefines(bare),
				completed && startsCTE(start, end, own),
				completed && walks != nil && subset(walks, completedBy(start, end)),
				alias && slices.ContainsFunc(own, regexp.MustCompile("⟨[^⟩]*[`\"']"+word+"[`\"'][^⟩]*⟩").MatchString),
				alias && slices.ContainsFunc(own, regexp.MustCompile(`(?i)⟨[^⟩]*⟩\s+(?:as\s+)?`+word+`\b`).MatchString),
				alias && aliasLiteral(own, byWord[start], start):
				continue
			}
			failed = append(failed, s.pos+": "+name)
			if reached == reachesUnknown {
				open[s.pos] = s.text
			}
		}
	}
	var errs []error
	if len(failed) > 0 {
		slices.Sort(failed)
		errs = append(errs, fmt.Errorf("these statements read as a table a name that no migration creates as a table or a view, so the census cannot name the rows they read: give the census the relation, or a reason it holds none of Dispatch's rows (unnamedRelations):\n\t%s", strings.Join(slices.Compact(failed), "\n\t")))
	}
	if len(uncalled) > 0 {
		slices.Sort(uncalled)
		errs = append(errs, fmt.Errorf("these statements call a function, write a table whose trigger or foreign key runs one, or read a view, whose reads the census cannot hold, so it cannot name the rows they read (unnamedRelations, migrated.calls):\n\t%s", strings.Join(slices.Compact(uncalled), "\n\t")))
	}
	if len(open) > 0 {
		var texts []string
		for _, pos := range slices.Sorted(maps.Keys(open)) {
			texts = append(texts, fmt.Sprintf("%s: %q", pos, open[pos]))
		}
		errs = append(errs, fmt.Errorf("the census can neither show these statements' texts reach a database call nor show they reach none, so a name above in one passes only by a reviewed entry of its position and this text, with the reason no request runs it as SQL (undecidedTexts):\n\t%s", strings.Join(texts, "\n\t")))
	}
	if len(covering) > 0 {
		slices.Sort(covering)
		errs = append(errs, fmt.Errorf("these reviewed entries name a text the census shows reaches a database call, which is SQL whatever it looks like, so no entry passes it: remove each (undecidedTexts):\n\t%s", strings.Join(covering, "\n\t")))
	}
	var stale []string
	for i, e := range reviewed {
		if !used[i] && !slices.Contains(covering, e.pos) {
			stale = append(stale, e.pos)
		}
	}
	if len(stale) > 0 {
		slices.Sort(stale)
		errs = append(errs, fmt.Errorf("no statement the census can neither show reaches a database call nor show reaches none renders these reviewed entries' texts at their positions: the text changed, the position is gone or the census now decides it; rewrite or remove each (undecidedTexts):\n\t%s", strings.Join(stale, "\n\t")))
	}
	return errors.Join(errs...)
}

// undecidedText is a reviewed statement the census can neither show reaches a database call nor
// show reaches none, holding a name SQL can follow: the tested main it was read at, its position
// there, the text the census renders for it, exactly, and why no request runs that text as SQL.
type undecidedText struct {
	base, pos, text, why string
}

// reviewedText is a text a reviewer read, why no request runs it as SQL, and each tested main and
// position there the census renders it at.
type reviewedText struct {
	at        []reviewedPlace
	text, why string
}

// reviewedPlace is a position, "file:line", at a tested main.
type reviewedPlace struct {
	base, pos string
}

// reviewedAt is each statement of list read at base: a position and a text are a commit's own, so
// the positions of another tested main neither pass a name nor fail as gone.
func reviewedAt(list []reviewedText, base string) []undecidedText {
	var out []undecidedText
	for _, r := range list {
		for _, p := range r.at {
			if p.base == base {
				out = append(out, undecidedText{base: p.base, pos: p.pos, text: r.text, why: r.why})
			}
		}
	}
	return out
}

// The tested mains the census was taken at whose undecided statements undecidedTexts reads.
const (
	reviewedB2 = "298a7f84cee49e726c8f0e7f85faaa7d3b083517"
	reviewedB3 = "d00d0711341df8d9c0551ca3261a506646c8ac75"
)

// undecidedTexts are the reviewed undecided statements of the tested mains the census is taken at.
var undecidedTexts = []reviewedText{
	{
		at:   []reviewedPlace{{reviewedB2, "internal/dispatch/api/openapi_document.go:107"}, {reviewedB3, "internal/dispatch/api/openapi_document.go:90"}},
		text: "Generated from the /api/v2 rows of Dispatch's route declarations (one file per route in internal/dispatch/api) and the query, body and answer types each row declares, by `envoy-dispatch openapi`. Edit those, never this document: it is committed so a client's types can be rendered from it, and `envoy-dispatch openapi --check` refuses a tree where it is stale. Each operation of a /api/v2 row lists the refusal codes it can answer with their statuses (x-refusal-codes): its row's own and those of the layers the server runs it behind, but the router's origin, host and forwarded-address guards in front of every route (ORIGIN_REFUSED, HOST_MISMATCH, FORWARDED_FOR_INVALID), the test hooks (SLOW_WRITE_CUT_OFF) and a server built with no store (DATABASE_UNAVAILABLE). The delivery and Legion rows of the INFRA-979 tree are the exception: they keep their /api/v1 shape, so their operations list no x-refusal-codes, a query key they do not declare is not refused, and their PUT and DELETE take no Idempotency-Key. components.x-refusal-codes lists every code /api/v2 can answer, once; every object a Go struct answers declares each member it can hold and, unless its type writes its own JSON (such as AskApproval), no other.",
		why:  "the OpenAPI document's description, which spec.Info.WithDescription stores in swaggest's openapi31.Info field (openapi_document.go:107 at 298a7f84, :90 at d00d0711) of the document the OpenAPI encoder writes out; no database call takes it",
	},
	{
		at:   []reviewedPlace{{reviewedB2, "internal/dispatch/api/route_api_v2_comments_{id}_body+get.go:14"}, {reviewedB3, "internal/dispatch/api/route_api_v2_comments_{id}_body+get.go:14"}},
		text: "Read a comment's body, the singleton under the comment that the dashboard editor reads and saves: id, the comment's id; body, the text it stores; indexed, whether its blocks are indexed from that body (false, with no blocks, while the comment is owed a block index); and blocks, its current blocks in body order, each its id, from and to, UTF-16 code units into body, and text, the body's from to to. All are read in one statement, and the answer holds no embedding state, graph node, ref or changed time, which GET /api/v2/comments/{id}?include=blocks answers. It carries a strong ETag of the whole answer, \"<revision>-<digest>\": the comment's revision it was read at, then the hex SHA-256 of the id, the body, indexed and each block's id, from and to. The tag is one for every content coding, PUT /api/v2/comments/{id}/body takes it in If-Match, and an If-None-Match naming it answers 304 with no body. An edit and a delete each change it, and so does a change of indexed or of the blocks while the revision stands, as when rebuild-refs owes the comment its block index and the index that settles it gives the blocks back. A deleted comment's body is empty. The read writes nothing. An id written short - 8 characters or more of the hex digits and hyphens an id starts with - names the one comment that carries it (409 ID_AMBIGUOUS where two or more do). 404 COMMENT_NOT_FOUND for an id no comment has. A process of a build that has no body route answers this method 404 NO_ROUTE.",
		why:  routeDescription,
	},
	{
		at:   []reviewedPlace{{reviewedB2, "internal/dispatch/docs/deleted_socket.go:116"}, {reviewedB3, "internal/dispatch/docs/deleted_socket.go:60"}},
		text: "dispatch: refuse a document socket whose room is behind the document's deletes or holds an update the store never will; the page connects again to a room loaded from the store",
		why:  loggerMessage,
	},
	{
		at:   []reviewedPlace{{reviewedB2, "internal/dispatch/docs/settlement.go:506"}, {reviewedB3, "internal/dispatch/docs/settlement.go:254"}},
		text: "dispatch: document settlement ended on a room update the store will never hold: its document's delete or its issue's close refused it, or ygo logged it unobserved; the room closes and the document settles from the store",
		why:  loggerMessage,
	},
	{
		at:   []reviewedPlace{{reviewedB2, "internal/dispatch/docs/settlement.go:511"}, {reviewedB3, "internal/dispatch/docs/settlement.go:259"}},
		text: "dispatch: document settlement ended on a room update its closed issue refused; the room closes and the document settles from the store",
		why:  loggerMessage,
	},
	{
		at:   []reviewedPlace{{reviewedB3, "internal/dispatch/api/route_api_v2_issues_{key}+patch.go:15"}},
		text: "Change an issue, a bearer naming its session in actor: title (over ⟨contracts.IssueTitleMax⟩ characters is 400 CAP_EXCEEDED), status, priority, labels (or labels_add, which adds to the labels the issue holds when the write commits rather than replacing them; not with labels), route, parent, needs, blocked_by, advances (with advances_revision, the revision the read gave, for a whole-set write), rank, assignee (the email of a person who has signed in, or null; anyone may reassign), external_links, repo, due_date (YYYY-MM-DD, 0001-01-01 to 9999-12-31, or null to clear; a day in the past is taken; any other value is 400 DUE_DATE_INPUT; refused 409 ISSUE_CLOSED on a closed issue and 400 STATUS_CHANGE_INPUT beside status-change options) or components; design_gates, the whole set of documents its design-gate steps record, step one of decisions, criteria and spec, artifact_id the document that step's gate recorded and holds whether the deployment's gate holds the issue's tree on that step (left out or null, stored as null, which the superseded_approval advice answers by the project's gated_steps), or [] for none; a design_gates write of any set appends no event and notifies nobody; and refuse_open_foreign_children, true beside a status of retro or done, which the Legion daemon's acceptance writes send: while a child of another project is open (any status but done and icebox), the write changes nothing and is 409 FOREIGN_CHILD_OPEN, naming in issues, in key order, each such child but one of a private project that the request's credential, naming one project, does not name, so issues can be empty. A design_gates step named twice, or an empty artifact_id, and refuse_open_foreign_children beside any other status, are 400 INVALID_ISSUE. needs_add and needs_remove are each a list of issue keys (at most ⟨contracts.MaxIssueBlockers⟩) whose blocked-by links the write adds or removes when it commits, keeping every other link the issue holds. Neither goes with a non-null needs or blocked_by, and a key in both, or a write that would leave the issue more than ⟨contracts.MaxIssueBlockers⟩ links, is 400 BLOCKED_BY_INPUT. Only an added key is checked: a key no issue holds or that the request's credential does not see, and the issue itself, are 400 BLOCKED_BY_INPUT, and a key that would make the issue wait on itself is 409 ISSUE_CYCLE; a removed key is not checked. A closed issue refuses both (409 ISSUE_CLOSED), and so do status-change options (400 STATUS_CHANGE_INPUT). A write of either alone that changes no link appends no event. The answer to a write that carries either holds needs_change {added, removed}: the keys the write added and the keys it removed, each sorted, [] when none, also when the write changed nothing. The answer to any other write has no needs_change. Closing the issue (status done) withdraws the open asks it holds, each recorded resolved with resolution kind withdrawn naming the closer, and releases its claim; reopening it opens those asks again. expected_sequence makes the write conditional: 409 ISSUE_CHANGED when the issue's last event is no longer that sequence. A parent that would make the issue its own ancestor, and a parent or dependency in needs or blocked_by that would make it wait on itself, are 409 ISSUE_CYCLE. In a project that DISPATCH_PARENT_STATUS_RULE_PROJECTS lists, a close while an issue below is open, and a move of an open issue under a closed issue that is, or has above it, a closed issue of such a project, are 409 PARENT_STATUS_CONFLICT; a reopen moves each closed issue above it of such a project to in_progress in the same write. In a listed project or below an issue of a listed project, only a person or the child's project controller can request new work by reopening a closed child. Other requests receive 403 STATUS_WRITE_NOT_PERMITTED. The issue's proven Legion daemon can use a status-only PATCH with expected_sequence to restore the status that preceded its own current acceptance close. It cannot reopen other closes. When a person has since closed an ancestor, the undo writes nothing and answers 200 with the issue as it stands, so the person's close stays. In projects the parent-status rule lists, a status change on a child Legion runs needs a person (a person's own credential, not a person's pod token), the child's proven project controller, or (while it is still unstarted and unpaused) a proven architect above it in its Legion tree setting it to todo. The daemon keeps lifecycle writes for children already in Todo or in flight, not moves to backlog, icebox or triage. A move of a Legion root to backlog also needs a person or its proven controller. A refusal is 403 STATUS_WRITE_NOT_PERMITTED. An event for an actual transition by a proven project status controller carries status_role: controller. Removing the legion label (case-insensitive) needs a person (a person's own credential, not a person's pod token) or the issue's proven project controller, or the entire patch is refused with 403 LEGION_LABEL_NOT_PERMITTED. Without status-change options, answers the issue with advice; a patch that changes nothing appends no event. needs or blocked_by replaces the issue's dependency list; [] clears it. A non-null needs takes precedence unless both names carry identical JSON bytes, which are read and refused as blocked_by. Equal decoded lists with different whitespace or escape bytes select needs. Invalid selected needs is 400 NEEDS_INPUT. A null under either name is taken as absent: a null needs leaves blocked_by to decide, and with both null or absent the list stays as it is. With include_children, unlink_children, include_parent or dry_run true, send status and optionally expected_sequence and actor; an option sent as false asks for nothing and is taken as absent. Legacy include_parent true keeps the resuming status-change form across server builds but does not add an ancestor move. The server checks the plan, then changes each affected issue in a separate transaction, keeping the sequence fence and the progress of a keyed attempt. A dry run returns the plan without writing. A refusal of the status change carries the changes that committed before it, but one answered before the options are read carries no changed. Dispatch checks permission for each planned status change before writing anything and checks again under each step's locks. When the request's credential names one project, the status-change form leaves out each issue of a private project that the credential does not name, and each issue that it reaches only through such an issue (a descendant below it): it does not move or unlink those issues, and neither its answer nor its dry run names them, and the issues of a 409 PARENT_STATUS_CONFLICT leave out such an issue, so they can be empty. A priority of 0 needs the p0 scope or the project's registered controller on its own broker credential when the write makes the issue's own priority 0. Without either, the write is 403 OAUTH_SCOPE_REQUIRED naming p0, under a WWW-Authenticate challenge for p0, before the refusals that read the issue (409 ISSUE_CHANGED and 409 ISSUE_CLOSED among them), and writes no field of the issue and no event of it. An issue with no priority of its own takes the priority of the nearest issue above it that has one (resolved_priority). A move under a parent that changes the issue from non-P0 to inherited P0 needs the p0 scope unless the written project's registered controller uses its own broker credential. A clear of the issue's own priority (priority null) needs the p0 scope when the issue goes from non-P0 to inherited P0, unless the written project's registered controller uses its own broker credential. Non-P0 means a resolved priority of 1 to 3 or none. Each descendant that takes its priority through the issue also becomes P0. The controller's credential must prove the registered session, and Dispatch binds a controller for P0 only when its project's daemon, running under dispatch_token_broker with controller_p0 on, publishes it. Without either authority, Dispatch refuses such a move or clear at the same step as setting priority 0. It returns 403 OAUTH_SCOPE_REQUIRED with a WWW-Authenticate challenge for p0 and writes no issue field or event. The check reads the whole chain above the issue as the write leaves it, its issues of projects the credential cannot see included. A move that leaves each resolved priority as it was needs no scope, as a move of an issue that keeps a priority of its own does, and a move that sets no parent (parent null) needs no p0 either, since a detach only turns a priority that the issue took from above into none; nor does unlink_children, since a child it makes a root keeps its own priority and a child with none then takes none. For a close that names priority 0, clears the issue's own priority or names a parent, from a credential without p0, the write checks the issue's priorities and controller authority before it settles the issue's documents. If the priority or controller changes after that read, a close can settle the documents and then be refused. A write that keeps priority 0 on an issue that holds it, lowers it or sets 1 to 3 needs no scope; a priority that an issue above the issue has is none of its own. rank is {before, after}: the issues this one lands directly before and after in the one board order across every project (rank in byte order, then creation time, then key), each an issue of any project the caller may see; a move naming one lands directly next to it. A neighbour no issue holds, and one of another project the caller may not see, are 400 RANK_INPUT 'rank neighbor does not exist'; the issue itself is 'rank neighbor must name another issue'; and an after that does not come before before is 'rank neighbors are not ordered'. A move between two neighbours of one rank gives each issue of that rank from before on a new rank that keeps every issue's place, each with an issue.updated naming the moved issue as its cause; while a process of an earlier release still serves, that move is 409 RANK_CONTENDED, and so is any move whose place changed three times under it; neither changes anything. 404 ISSUE_NOT_FOUND.",
		why:  routeDescription,
	},
}

// The reasons undecidedTexts gives, with the code each cites at each tested main.
const (
	routeDescription = "a route declaration's Description (routeRow.Description, api/routes_versions.go:376 at 298a7f84, :186 at d00d0711), read into the route index (api/routes_table.go:813 and api/v2_index.go:75 at 298a7f84, :447 and :53 at d00d0711) and the OpenAPI operation's description (api/openapi.go:862 at 298a7f84, :646 at d00d0711), text a reader reads; no database call takes it"
	loggerMessage    = "a *slog.Logger message: docs.Service.log (docs/service.go:766 at 298a7f84, :281 at d00d0711) returns logTo's logger (docs/service.go:779 at 298a7f84, :288 at d00d0711), Deps.Logger or slog.Default(), whose Info hands it to the logger's handler as a log record; no database call takes it"
)

// where is s's full position (place), or its position where it has none.
func (s statement) where() string {
	if s.place != "" {
		return s.place
	}
	return s.pos
}

// literalCarriers is the module literals each writing of name in texts lies within, each such literal
// written verbatim in the text; none where a writing of name lies within no literal, or texts
// write none. A literal whose text a format's verbs change is written in no text verbatim, so a
// writing it alone carries leaves the name to the other reasons.
func literalCarriers(texts []string, literals []moduleLiteral, name string) []moduleLiteral {
	word := regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(` + regexp.QuoteMeta(name) + `)(?:[^a-z0-9_]|$)`)
	var holding []moduleLiteral
	for _, l := range literals {
		if l.text != "" && word.MatchString(l.text) {
			holding = append(holding, l)
		}
	}
	var out []moduleLiteral
	taken := map[int]bool{}
	writings := 0
	for _, text := range texts {
		for _, m := range word.FindAllStringSubmatchIndex(text, -1) {
			writings++
			found := false
			for i, l := range holding {
				for at := 0; at <= len(text); {
					k := strings.Index(text[at:], l.text)
					if k < 0 {
						break
					}
					k += at
					if k <= m[2] && m[3] <= k+len(l.text) {
						found = true
						if !taken[i] {
							taken[i] = true
							out = append(out, l)
						}
					}
					at = k + 1
				}
			}
			if !found {
				return nil
			}
		}
	}
	if writings == 0 {
		return nil
	}
	return out
}

// aliasLiteral reports whether a module literal that begins with alias after the space the code
// writes it after (` alias on …`) is written verbatim in one of texts.
func aliasLiteral(texts []string, literals []moduleLiteral, alias string) bool {
	begins := regexp.MustCompile(`(?i)^\s+(?:as\s+)?` + regexp.QuoteMeta(alias) + `\b`)
	return slices.ContainsFunc(literals, func(l moduleLiteral) bool {
		return begins.MatchString(l.text) && slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(t, l.text) })
	})
}

// relationAt is a name written where a relation is named: after FROM, JOIN, UPDATE, INTO, USING,
// TABLE, COPY or TRUNCATE, schema-qualified with public or not, or after a comma; identWord is a
// word of a text that can be a name.
var (
	relationAt = regexp.MustCompile(`(?i)(\b(?:from|join|update|into|using|table|copy|truncate)\s+(?:only\s+)?(?:public\.)?|,\s*)([a-z_][a-z0-9_]*)`)
	identWord  = regexp.MustCompile(`[a-z0-9_]+`)
)

// relationsIn is each name text writes where a relation is named (relationAt), lowercased, a name
// after a comma only where the comma continues a FROM list (fromListComma).
func relationsIn(text string) []string {
	var out []string
	for _, loc := range relationAt.FindAllStringSubmatchIndex(text, -1) {
		if text[loc[2]] != ',' || fromListComma(text[:loc[2]]) {
			out = append(out, strings.ToLower(text[loc[4]:loc[5]]))
		}
	}
	return out
}

// completes reports whether name is one that a run-time part, with start before it and end after
// it, can complete to: name starts with start and ends with end, the two apart.
func completes(name, start, end string) bool {
	return strings.HasPrefix(name, start) && strings.HasSuffix(name, end) && len(name) >= len(start)+len(end)
}

// union is the walks of a and b; subset reports whether each walk of a is one of b.
func union(a, b []uint64) []uint64 {
	out := make([]uint64, max(len(a), len(b)))
	for i := range out {
		if i < len(a) {
			out[i] |= a[i]
		}
		if i < len(b) {
			out[i] |= b[i]
		}
	}
	return out
}

func subset(a, b []uint64) bool {
	for i, w := range a {
		var o uint64
		if i < len(b) {
			o = b[i]
		}
		if w&^o != 0 {
			return false
		}
	}
	return true
}

// texts is each text of s: its own text, its variants, its own texts and its last reading.
func (s statement) texts() []string {
	out := []string{s.text}
	for _, joined := range []string{s.variants, s.own, s.reading} {
		if joined != "" {
			out = append(out, strings.Split(joined, variantSep)...)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(out)))
}

// definesCTE reports whether a text of texts defines a common table expression named name
// (cteDefinition).
func definesCTE(name string, texts []string) bool {
	return slices.ContainsFunc(texts, func(text string) bool {
		return slices.ContainsFunc(cteDefinition.FindAllStringSubmatch(text, -1), func(m []string) bool { return strings.ToLower(m[1]) == name })
	})
}

// startsCTE reports whether a text of texts defines a common table expression a name a run-time
// part completes, start…end, can name: one whose name it completes to (cteDefinition, completes),
// or one whose start a part completes, the same end after the part where end is written
// (cteStart).
func startsCTE(start, end string, texts []string) bool {
	return slices.ContainsFunc(texts, func(text string) bool {
		return slices.ContainsFunc(cteDefinition.FindAllStringSubmatch(text, -1), func(m []string) bool {
			return completes(strings.ToLower(m[1]), start, end)
		}) || slices.ContainsFunc(cteStart.FindAllStringSubmatch(text, -1), func(m []string) bool {
			return strings.ToLower(m[1]) == start && (end == "" || strings.ToLower(m[2]) == end)
		})
	})
}

// moduleLiteral is a string literal of the module's source: its full position, its text unquoted,
// the text of the outermost string expression it is written in, as render reads it (enclosing),
// and the positions of the code that sends it: its own, in a function, or each read of the global
// whose initializer it is written in, through each global another initializer reads it into.
type moduleLiteral struct {
	place, text, enclosing string
	users                  []string
}

// moduleLiterals is each string literal of pkgs' source that stands in a string expression, with
// that expression's outermost string expression as render reads it (globals as renderGlobals
// renders them), named by its full position (place), with the code that sends it (users); a
// function literal's body within such an expression is read as code of its own, since what it
// returns is no part of the expression's text.
func moduleLiterals(pkgs []*packages.Package, globals map[types.Object]string, place func(token.Pos) string) []moduleLiteral {
	reads := map[types.Object][]string{}
	within := map[types.Object][]types.Object{}
	for _, p := range pkgs {
		type spec struct {
			from, to token.Pos
			objs     []types.Object
		}
		var specs []spec
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				if gen, ok := decl.(*ast.GenDecl); ok {
					for _, s := range gen.Specs {
						if vs, ok := s.(*ast.ValueSpec); ok {
							var objs []types.Object
							for _, name := range vs.Names {
								if obj := p.TypesInfo.Defs[name]; obj != nil {
									objs = append(objs, obj)
								}
							}
							specs = append(specs, spec{vs.Pos(), vs.End(), objs})
						}
					}
				}
			}
		}
		slices.SortFunc(specs, func(a, b spec) int { return cmp.Compare(a.from, b.from) })
		for id, obj := range p.TypesInfo.Uses {
			switch obj.(type) {
			case *types.Var, *types.Const:
			default:
				continue
			}
			if obj.Pkg() == nil || obj.Parent() != obj.Pkg().Scope() {
				continue
			}
			i := sort.Search(len(specs), func(i int) bool { return specs[i].from > id.Pos() }) - 1
			if i >= 0 && id.Pos() < specs[i].to {
				within[obj] = append(within[obj], specs[i].objs...)
				continue
			}
			reads[obj] = append(reads[obj], place(id.Pos()))
		}
	}
	memo := map[types.Object][]string{}
	var usersOf func(obj types.Object, seen map[types.Object]bool) []string
	usersOf = func(obj types.Object, seen map[types.Object]bool) []string {
		if u, ok := memo[obj]; ok {
			return u
		}
		if seen[obj] {
			return nil
		}
		seen[obj] = true
		out := slices.Clone(reads[obj])
		for _, owner := range within[obj] {
			out = append(out, usersOf(owner, seen)...)
		}
		out = slices.Compact(slices.Sorted(slices.Values(out)))
		memo[obj] = out
		return out
	}
	var out []moduleLiteral
	for _, p := range pkgs {
		info := p.TypesInfo
		var outer func(n ast.Node, users func(token.Pos) []string)
		outer = func(n ast.Node, users func(token.Pos) []string) {
			ast.Inspect(n, func(m ast.Node) bool {
				e, ok := m.(ast.Expr)
				if !ok {
					return true
				}
				if lit, ok := e.(*ast.FuncLit); ok {
					outer(lit.Body, func(pos token.Pos) []string { return []string{place(pos)} })
					return false
				}
				if tv, ok := info.Types[e]; !ok || tv.Type == nil || !isString(tv.Type) {
					return true
				}
				enclosing := render(info, e, globals)
				ast.Inspect(e, func(m ast.Node) bool {
					switch v := m.(type) {
					case *ast.FuncLit:
						outer(v.Body, func(pos token.Pos) []string { return []string{place(pos)} })
						return false
					case *ast.BasicLit:
						if text, err := strconv.Unquote(v.Value); err == nil && v.Kind == token.STRING {
							out = append(out, moduleLiteral{place: place(v.Pos()), text: text, enclosing: enclosing, users: users(v.Pos())})
						}
					}
					return true
				})
				return false
			})
		}
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok {
					outer(decl, func(pos token.Pos) []string { return []string{place(pos)} })
					continue
				}
				for _, spec := range gen.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					var objs []types.Object
					for _, name := range vs.Names {
						if obj := info.Defs[name]; obj != nil {
							objs = append(objs, obj)
						}
					}
					users := func(token.Pos) []string {
						var u []string
						for _, obj := range objs {
							u = append(u, usersOf(obj, map[types.Object]bool{})...)
						}
						return slices.Compact(slices.Sorted(slices.Values(u)))
					}
					for _, v := range vs.Values {
						outer(v, users)
					}
				}
			}
		}
	}
	return out
}

// walkCover is, for each function of the program, by its source's file, which of the census's
// walks reach it (coveredFunc), the walks being those routeReads gives, by index; every walk
// reaches a function the route layers' walk reaches, since every route holds the layers' sites
// (sitesOf). A function no walk reaches is held too, so a position in it, a closure's among them,
// is never taken for its enclosing function's. at caches each position's function.
type walkCover struct {
	funcs map[string][]*coveredFunc
	at    map[string]*coveredFunc
}

// coveredFunc is one function's source span, from its first line and column to its last, and the
// walks that reach it, a bit each.
type coveredFunc struct {
	from, to [2]int
	walks    []uint64
}

func newWalkCover(walks [][]*ssa.Function, layers, program []*ssa.Function, fset *token.FileSet, position func(token.Pos) string) *walkCover {
	c := &walkCover{funcs: map[string][]*coveredFunc{}, at: map[string]*coveredFunc{}}
	words := (len(walks) + 63) / 64
	byExtent := map[[2]token.Pos]*coveredFunc{}
	covered := func(fn *ssa.Function) *coveredFunc {
		src := fn
		if src.Syntax() == nil && fn.Origin() != nil {
			src = fn.Origin()
		}
		syn := src.Syntax()
		if syn == nil {
			return nil
		}
		key := [2]token.Pos{syn.Pos(), syn.End()}
		if cf := byExtent[key]; cf != nil {
			return cf
		}
		at := position(syn.Pos())
		file := at[:strings.LastIndex(at, ":")]
		from, to := fset.Position(syn.Pos()), fset.Position(syn.End())
		cf := &coveredFunc{from: [2]int{from.Line, from.Column}, to: [2]int{to.Line, to.Column}, walks: make([]uint64, words)}
		byExtent[key] = cf
		c.funcs[file] = append(c.funcs[file], cf)
		return cf
	}
	for i, w := range walks {
		for _, fn := range w {
			if cf := covered(fn); cf != nil {
				cf.walks[i/64] |= 1 << (i % 64)
			}
		}
	}
	for _, fn := range program {
		covered(fn)
	}
	for _, fn := range layers {
		if cf := covered(fn); cf != nil {
			for i := range walks {
				cf.walks[i/64] |= 1 << (i % 64)
			}
		}
	}
	return c
}

// function is the innermost function the walks reach whose source span holds place, a
// "file:line:column" position, or, where place names no column, whose span holds its line; nil
// where none does.
func (c *walkCover) function(place string) *coveredFunc {
	if cf, ok := c.at[place]; ok {
		return cf
	}
	file, line, column := place, 0, -1
	if i := strings.LastIndex(file, ":"); i >= 0 {
		n, _ := strconv.Atoi(file[i+1:])
		file, line = file[:i], n
		if j := strings.LastIndex(file, ":"); j >= 0 {
			if l, err := strconv.Atoi(file[j+1:]); err == nil {
				file, line, column = file[:j], l, n
			}
		}
	}
	before := func(a, b [2]int) bool { return a[0] < b[0] || a[0] == b[0] && a[1] <= b[1] }
	var best *coveredFunc
	for _, cf := range c.funcs[file] {
		holds := cf.from[0] <= line && line <= cf.to[0]
		if column >= 0 {
			holds = before(cf.from, [2]int{line, column}) && before([2]int{line, column}, cf.to)
		}
		if holds && (best == nil || before(best.from, cf.from) && before(cf.to, best.to)) {
			best = cf
		}
	}
	c.at[place] = best
	return best
}

// walksAt is the walks that reach the function at place (function); nil where none does.
func (c *walkCover) walksAt(place string) []uint64 {
	if cf := c.function(place); cf != nil && slices.ContainsFunc(cf.walks, func(w uint64) bool { return w != 0 }) {
		return cf.walks
	}
	return nil
}

// dbReach shows what a statement's text reaches (reach): a database call, where it finds the text
// handed to a function of a database package or of a package that imports one (importsDB), or to a
// method of an interface a database package declares, or the module declares over a database
// package's types (implementers); no database call, where it follows the text everywhere it can go
// and finds none; and neither, where it finds no database call but stops following the text
// somewhere. It follows the text through the source of pkgs, the module's packages it loaded with
// their syntax: through concatenation, conversion, a variable, a struct field (each read of it), a
// slice, array or map that holds it, a module function's parameter, a function's results (each
// call of it), and a call outside pkgs to a package that imports no database package, through its
// results, its receiver and each argument that can hold the text after the call (holder), a
// method's receiver it takes the address of among them. It stops at a function value, a method of
// an interface a module type implements, or that a database package's type implements though
// neither such a package nor the module declares it, the results of a method an interface can
// call, a channel, a variable or field of a package outside pkgs, a package whose imports it did
// not load, and past reachBudget steps, and keeps, for each statement, where it found the database
// call or first stopped, and why (reasons), which the census's failure names. Reflection that
// encodes a whole struct (encoding/json, fmt) hands on the struct's encoding, not the text, and a
// call outside pkgs that keeps the text in its own package's state gives it back by no call the
// census follows: neither is followed.
type dbReach struct {
	fset        *token.FileSet
	pkgs        []*packages.Package
	rel         func(filename string) string
	files       map[string]reachFile
	byTok       map[*token.File]reachFile
	inModule    map[string]bool
	deps        map[string]*packages.Package
	uses        map[types.Object][]*ast.Ident
	parents     map[*ast.File]map[ast.Node]ast.Node
	dbMemo      map[string]importReach
	ifaces      map[string]map[string]bool
	impls       map[*types.Interface][2]bool
	dbTypes     []types.Type
	moduleTypes []types.Type
	whys        map[string]string
}

// reach is what dbReach shows of a statement's text.
type reach int

const (
	// reachesNone is a text dbReach followed everywhere it can go, to no database call.
	reachesNone reach = iota
	// reachesUnknown is a text dbReach found no database call for but stopped following somewhere.
	reachesUnknown
	// reachesDB is a text dbReach found handed to a database call.
	reachesDB
)

// reachFile is one file of pkgs and its package.
type reachFile struct {
	file *ast.File
	pkg  *packages.Package
}

const reachBudget = 200000

// newDBReach is the dbReach of pkgs, each file named by rel as statements' positions name it.
func newDBReach(pkgs []*packages.Package, fset *token.FileSet, rel func(filename string) string) *dbReach {
	r := &dbReach{fset: fset, pkgs: pkgs, rel: rel, files: map[string]reachFile{}, byTok: map[*token.File]reachFile{}, inModule: map[string]bool{},
		deps: map[string]*packages.Package{}, parents: map[*ast.File]map[ast.Node]ast.Node{}, dbMemo: map[string]importReach{}, ifaces: map[string]map[string]bool{},
		impls: map[*types.Interface][2]bool{}, whys: map[string]string{}}
	packages.Visit(pkgs, nil, func(p *packages.Package) { r.deps[p.PkgPath] = p })
	for _, p := range pkgs {
		r.inModule[p.PkgPath] = true
		for _, f := range p.Syntax {
			rf := reachFile{f, p}
			r.byTok[fset.File(f.Pos())] = rf
			r.files[rel(fset.Position(f.Pos()).Filename)] = rf
		}
	}
	return r
}

// isDBPackage reports whether the package of path talks to a database.
func isDBPackage(path string) bool {
	return path == "database/sql" || strings.HasPrefix(path, "database/sql/") || strings.HasPrefix(path, "github.com/jackc/") || strings.HasPrefix(path, "github.com/lib/pq")
}

// importsDB reports whether the package of path is a database package or imports one, through any
// number of others, with the database package it imports or the import the census did not load,
// which counts as one, and whether the census knows: a package of the standard library imports none
// but database/sql's own, and any other is known by the import graph the census loaded. An import
// is followed by the path of the package it loads, not as the source writes it, which differs for
// a package the standard library vendors (net/http's golang.org/x/net/http/httpguts), and in the
// order of those paths, so via is the same at every run. The import of database/sql/driver by a
// package of driverValues is no database package's.
func (r *dbReach) importsDB(path string) (reaches, known bool, via string) {
	if isDBPackage(path) {
		return true, true, path
	}
	if v, ok := r.dbMemo[path]; ok {
		return v.reaches, true, v.via
	}
	p := r.deps[path]
	if p == nil {
		return false, !strings.Contains(strings.SplitN(path, "/", 2)[0], "."), path
	}
	var v importReach
	for _, imp := range slices.SortedFunc(maps.Values(p.Imports), func(a, b *packages.Package) int { return strings.Compare(a.PkgPath, b.PkgPath) }) {
		if imp.PkgPath == "database/sql/driver" && driverValues[path] != "" {
			continue
		}
		if d, known, through := r.importsDB(imp.PkgPath); d || !known {
			v = importReach{reaches: true, via: through}
			break
		}
	}
	r.dbMemo[path] = v
	return v.reaches, true, v.via
}

// importReach is what importsDB answers of a package it loaded.
type importReach struct {
	reaches bool
	via     string
}

// driverValues are the reviewed packages outside the module that import database/sql/driver only
// for the Valuer and Scanner a value implements, each with the reason it runs no statement: that
// package declares the interfaces a driver implements and opens no connection, so code importing it
// runs a statement only on a driver's connection it holds. Any other package that imports it counts
// as importing a database package.
var driverValues = map[string]string{
	"github.com/google/uuid": "v1.6.0 names driver.Value only as the result of UUID.Value (sql.go:57) and NullUUID.Value (null.go:52); its package state is the name spaces, the node ID, the clock sequence and the random pool (hash.go:14, node.go:11, time.go:25, uuid.go:39), and no function takes or keeps a connection",
}

// implementers reports, of iface, whether a type of a database package implements it, so a call of
// its method can be a database call, and whether a type of pkgs does, so it can run module code a
// call of an interface's method leaves unfollowed. A generic type counts where its method set holds
// each of iface's methods by name, whatever its type arguments.
func (r *dbReach) implementers(iface *types.Interface) (db, module bool) {
	if v, ok := r.impls[iface]; ok {
		return v[0], v[1]
	}
	if r.dbTypes == nil && r.moduleTypes == nil {
		for path, p := range r.deps {
			switch {
			case isDBPackage(path) && p.Types != nil:
				for _, name := range p.Types.Scope().Names() {
					if tn, ok := p.Types.Scope().Lookup(name).(*types.TypeName); ok {
						r.dbTypes = append(r.dbTypes, tn.Type())
					}
				}
			case r.inModule[path] && p.TypesInfo != nil:
				for _, o := range p.TypesInfo.Defs {
					if tn, ok := o.(*types.TypeName); ok && !tn.IsAlias() && !types.IsInterface(tn.Type()) {
						r.moduleTypes = append(r.moduleTypes, tn.Type())
					}
				}
			}
		}
	}
	implements := func(t types.Type) bool {
		if named, ok := t.(*types.Named); ok && named.TypeParams().Len() > 0 {
			set := types.NewMethodSet(types.NewPointer(t))
			for i := range iface.NumMethods() {
				if set.Lookup(iface.Method(i).Pkg(), iface.Method(i).Name()) == nil {
					return false
				}
			}
			return true
		}
		return types.Implements(t, iface) || !types.IsInterface(t) && types.Implements(types.NewPointer(t), iface)
	}
	db, module = slices.ContainsFunc(r.dbTypes, implements), slices.ContainsFunc(r.moduleTypes, implements)
	r.impls[iface] = [2]bool{db, module}
	return db, module
}

// reaches is what dbReach shows of the text of s, the outermost string expression at its full
// position: unknown where the census finds no such expression there.
func (r *dbReach) reaches(s statement) reach {
	e, rf, ok := r.exprAt(s.where())
	if !ok {
		r.whys[s.where()] = "no string expression starts there"
		return reachesUnknown
	}
	t := &reachRun{r: r, exprs: map[ast.Expr]bool{}, objs: map[types.Object]bool{}, rets: map[funcResult]bool{}}
	switch {
	case t.expr(e, rf):
		r.whys[s.where()] = t.found
		return reachesDB
	case t.why != "":
		r.whys[s.where()] = t.why
		return reachesUnknown
	}
	return reachesNone
}

// reasons is, for each statement whose text reaches found to reach a database call or could not
// rule one out, where the census found the call or first stopped following the text, and why,
// sorted.
func (r *dbReach) reasons() []string {
	var out []string
	for place, why := range r.whys {
		out = append(out, place+": "+why)
	}
	slices.Sort(out)
	return out
}

// exprAt is the outermost string expression of pkgs that starts at place, a "file:line:column".
func (r *dbReach) exprAt(place string) (ast.Expr, reachFile, bool) {
	i := strings.LastIndex(place, ":")
	if i < 0 {
		return nil, reachFile{}, false
	}
	j := strings.LastIndex(place[:i], ":")
	if j < 0 {
		return nil, reachFile{}, false
	}
	line, errLine := strconv.Atoi(place[j+1 : i])
	column, errColumn := strconv.Atoi(place[i+1:])
	rf, ok := r.files[place[:j]]
	if errLine != nil || errColumn != nil || !ok {
		return nil, reachFile{}, false
	}
	tf := r.fset.File(rf.file.Pos())
	if line < 1 || line > tf.LineCount() || column < 1 {
		return nil, reachFile{}, false
	}
	pos := tf.LineStart(line) + token.Pos(column-1)
	var found ast.Expr
	ast.Inspect(rf.file, func(n ast.Node) bool {
		if found != nil || n == nil || n.Pos() > pos || n.End() <= pos {
			return false
		}
		if e, ok := n.(ast.Expr); ok && n.Pos() == pos {
			if tv, ok := rf.pkg.TypesInfo.Types[e]; ok && tv.Type != nil && isString(tv.Type) {
				found = e
				return false
			}
		}
		return true
	})
	return found, rf, found != nil
}

// parent is the node of rf's file that holds n.
func (r *dbReach) parent(rf reachFile, n ast.Node) ast.Node {
	m := r.parents[rf.file]
	if m == nil {
		m = map[ast.Node]ast.Node{}
		var stack []ast.Node
		ast.Inspect(rf.file, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if len(stack) > 0 {
				m[n] = stack[len(stack)-1]
			}
			stack = append(stack, n)
			return true
		})
		r.parents[rf.file] = m
	}
	return m[n]
}

// fileAt is the file of pkgs that holds pos.
func (r *dbReach) fileAt(pos token.Pos) (reachFile, bool) {
	rf, ok := r.byTok[r.fset.File(pos)]
	return rf, ok
}

// usesOf is each identifier of pkgs that uses o, or an instance of it, in source order: by file
// name, then offset. A token.Pos would order files as the file set added them, which go/packages
// leaves to the goroutines that parse them, so a run's first reach would change from run to run.
func (r *dbReach) usesOf(o types.Object) []*ast.Ident {
	if r.uses == nil {
		r.uses = map[types.Object][]*ast.Ident{}
		for _, p := range r.pkgs {
			for id, used := range p.TypesInfo.Uses {
				r.uses[originOf(used)] = append(r.uses[originOf(used)], id)
			}
		}
		at := func(id *ast.Ident) (string, int) {
			f := r.fset.File(id.Pos())
			return f.Name(), f.Offset(id.Pos())
		}
		for _, ids := range r.uses {
			slices.SortFunc(ids, func(a, b *ast.Ident) int {
				af, ao := at(a)
				bf, bo := at(b)
				return cmp.Or(strings.Compare(af, bf), cmp.Compare(ao, bo))
			})
		}
	}
	return r.uses[originOf(o)]
}

// originOf is the generic object an instance of o is made from, o itself where it is none.
func originOf(o types.Object) types.Object {
	switch o := o.(type) {
	case *types.Func:
		return o.Origin()
	case *types.Var:
		return o.Origin()
	}
	return o
}

// funcDecl is the declaration of f in pkgs, with a body.
func (r *dbReach) funcDecl(f *types.Func) (*ast.FuncDecl, reachFile, bool) {
	rf, ok := r.fileAt(f.Pos())
	if !ok {
		return nil, rf, false
	}
	for _, d := range rf.file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Pos() == f.Pos() {
			return fd, rf, fd.Body != nil
		}
	}
	return nil, rf, false
}

// interfaceMethods is the name of each method an interface of the package of path declares, the
// only interfaces an unexported method can satisfy.
func (r *dbReach) interfaceMethods(path string) map[string]bool {
	if m, ok := r.ifaces[path]; ok {
		return m
	}
	m := map[string]bool{}
	if p := r.deps[path]; p != nil && p.TypesInfo != nil {
		add := func(t types.Type) {
			if it, ok := t.Underlying().(*types.Interface); ok {
				for i := range it.NumMethods() {
					m[it.Method(i).Name()] = true
				}
			}
		}
		for _, tv := range p.TypesInfo.Types {
			if tv.Type != nil {
				add(tv.Type)
			}
		}
		for _, o := range p.TypesInfo.Defs {
			if tn, ok := o.(*types.TypeName); ok {
				add(tn.Type())
			}
		}
	}
	r.ifaces[path] = m
	return m
}

// paramIdent is the identifier of the i-th parameter params declares, the last for an argument of
// a variadic signature past it; nil where it has none, and false where no parameter takes it.
func paramIdent(params *ast.FieldList, i int, variadic bool) (*ast.Ident, bool) {
	var names []*ast.Ident
	for _, field := range params.List {
		if len(field.Names) == 0 {
			names = append(names, nil)
		}
		names = append(names, field.Names...)
	}
	if i >= len(names) && !variadic || len(names) == 0 {
		return nil, false
	}
	return names[min(i, len(names)-1)], true
}

// reachRun is one run of dbReach.reaches: each expression, object and function result it has
// followed, its steps, the variables, fields and parameters it is following the text through
// (via), where and why it found the text handed to a database call, and where and why it first
// stopped following the text.
type reachRun struct {
	r     *dbReach
	exprs map[ast.Expr]bool
	objs  map[types.Object]bool
	rets  map[funcResult]bool
	steps int
	via   []string
	found string
	why   string
}

func (t *reachRun) spent() bool {
	t.steps++
	return t.steps > reachBudget
}

// at is pos as "file:line: why".
func (t *reachRun) at(pos token.Pos, why string) string {
	p := t.r.fset.Position(pos)
	return fmt.Sprintf("%s:%d: %s", t.r.rel(p.Filename), p.Line, why)
}

// stop gives up following the text at pos, keeping the first place the run gave up and why: this
// way finds no database call, and the run goes on along every other, so a database call any of
// them finds still decides.
func (t *reachRun) stop(pos token.Pos, why string) bool {
	if t.why == "" {
		t.why = t.at(pos, why)
	}
	return false
}

// reached answers that the text reaches a database call, at pos, and keeps where and why, with
// the variables, fields and parameters the text went through to it, so a reviewer can follow it.
func (t *reachRun) reached(pos token.Pos, why string) bool {
	t.found = t.at(pos, why)
	if len(t.via) > 0 {
		t.found += " (through " + strings.Join(t.via, ", ") + ")"
	}
	return true
}

// expr reports whether e, an expression of rf that holds the text, can hand it to a database call,
// by what holds e.
func (t *reachRun) expr(e ast.Expr, rf reachFile) bool {
	if t.exprs[e] {
		return false
	}
	t.exprs[e] = true
	if t.spent() {
		return t.stop(e.Pos(), "past the census's step budget")
	}
	info := rf.pkg.TypesInfo
	switch p := t.r.parent(rf, e).(type) {
	case *ast.ParenExpr, *ast.StarExpr, *ast.SliceExpr, *ast.TypeAssertExpr:
		return t.expr(p.(ast.Expr), rf)
	case *ast.UnaryExpr:
		return p.Op == token.AND && t.expr(p, rf)
	case *ast.BinaryExpr:
		return p.Op == token.ADD && t.expr(p, rf)
	case *ast.IndexExpr:
		return p.X == e && t.expr(p, rf)
	case *ast.IndexListExpr:
		return p.X == e && t.expr(p, rf)
	case *ast.SelectorExpr:
		if call, ok := t.r.parent(rf, p).(*ast.CallExpr); ok && call.Fun == p {
			return t.call(call, -1, rf)
		}
		if sel := info.Selections[p]; sel == nil || sel.Kind() != types.FieldVal {
			return t.stop(p.Pos(), "a selector the census cannot follow")
		}
		return false
	case *ast.CallExpr:
		i := slices.Index(p.Args, e)
		if i < 0 {
			return t.stop(p.Pos(), "a call of the value")
		}
		return t.call(p, i, rf)
	case *ast.KeyValueExpr:
		if p.Value != e {
			return false
		}
		lit, ok := t.r.parent(rf, p).(*ast.CompositeLit)
		if !ok {
			return t.stop(p.Pos(), "a key-value pair outside a composite literal")
		}
		if key, ok := p.Key.(*ast.Ident); ok {
			if field, ok := info.Uses[key].(*types.Var); ok && field.IsField() {
				return t.obj(field)
			}
		}
		return t.expr(lit, rf)
	case *ast.CompositeLit:
		if tv := info.TypeOf(p); tv != nil {
			if st, ok := tv.Underlying().(*types.Struct); ok {
				i := slices.Index(p.Elts, e)
				if i < 0 || i >= st.NumFields() {
					return t.stop(p.Pos(), "a struct literal's element the census cannot place")
				}
				return t.obj(st.Field(i))
			}
		}
		return t.expr(p, rf)
	case *ast.AssignStmt:
		i := slices.Index(p.Rhs, e)
		if i < 0 {
			return false
		}
		if len(p.Lhs) == len(p.Rhs) {
			return t.target(p.Lhs[i], rf)
		}
		return slices.ContainsFunc(p.Lhs, func(l ast.Expr) bool { return t.target(l, rf) })
	case *ast.ValueSpec:
		i := slices.Index(p.Values, e)
		if i < 0 {
			return t.stop(p.Pos(), "a declaration's type")
		}
		names := p.Names
		if len(p.Names) == len(p.Values) {
			names = names[i : i+1]
		}
		return slices.ContainsFunc(names, func(n *ast.Ident) bool { return n.Name != "_" && t.obj(info.Defs[n]) })
	case *ast.ReturnStmt:
		return t.returned(p, e, rf)
	case *ast.RangeStmt:
		if p.X != e {
			return false
		}
		return slices.ContainsFunc([]ast.Expr{p.Key, p.Value}, func(v ast.Expr) bool { return v != nil && t.target(v, rf) })
	case *ast.ExprStmt, *ast.IfStmt, *ast.SwitchStmt, *ast.CaseClause, *ast.IncDecStmt, *ast.ForStmt:
		return false
	}
	return t.stop(e.Pos(), fmt.Sprintf("an expression held by %T", t.r.parent(rf, e)))
}

// target reports whether a write of the text to lhs, an expression of rf, can hand it to a
// database call: the variable or field written, or the slice, array, map or pointer written into.
func (t *reachRun) target(lhs ast.Expr, rf reachFile) bool {
	info := rf.pkg.TypesInfo
	switch x := ast.Unparen(lhs).(type) {
	case *ast.Ident:
		return x.Name != "_" && t.obj(info.ObjectOf(x))
	case *ast.SelectorExpr:
		if sel := info.Selections[x]; sel != nil {
			if sel.Kind() != types.FieldVal {
				return t.stop(x.Pos(), "a write to a selector the census cannot follow")
			}
			return t.obj(sel.Obj())
		}
		return t.obj(info.Uses[x.Sel])
	case *ast.IndexExpr:
		return t.target(x.X, rf)
	case *ast.StarExpr:
		return t.target(x.X, rf)
	}
	return t.stop(lhs.Pos(), fmt.Sprintf("a write to %T", ast.Unparen(lhs)))
}

// holdsNoText reports whether a value of t, a boolean or a number, can hold no text: a name SQL
// reads is a string, which no such value holds whole.
func holdsNoText(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&(types.IsBoolean|types.IsNumeric) != 0
}

// obj reports whether o, a variable or field of pkgs that holds the text, can hand it to a database
// call, by each read of it; one of a boolean or numeric type holds no text (holdsNoText).
func (t *reachRun) obj(o types.Object) bool {
	v, ok := o.(*types.Var)
	if ok && holdsNoText(v.Type()) {
		return false
	}
	if !ok || v.Pkg() == nil || !t.r.inModule[v.Pkg().Path()] {
		pos := token.NoPos
		if o != nil {
			pos = o.Pos()
		}
		return t.stop(pos, fmt.Sprintf("%v, of a package the census did not load with its source", o))
	}
	v = v.Origin()
	if t.objs[v] {
		return false
	}
	t.objs[v] = true
	if t.spent() {
		return t.stop(v.Pos(), "past the census's step budget")
	}
	at := t.r.fset.Position(v.Pos())
	t.via = append(t.via, fmt.Sprintf("%s at %s:%d", v.Name(), t.r.rel(at.Filename), at.Line))
	defer func() { t.via = t.via[:len(t.via)-1] }()
	for _, id := range t.r.usesOf(v) {
		rf, ok := t.r.fileAt(id.Pos())
		if !ok {
			return t.stop(id.Pos(), "a use of "+v.Name()+" outside the files the census loaded")
		}
		var e ast.Expr = id
		switch p := t.r.parent(rf, id).(type) {
		case *ast.SelectorExpr:
			if p.Sel == id {
				e = p
			} else if v.IsField() {
				return t.stop(id.Pos(), "a read of field "+v.Name()+" the census cannot follow")
			}
		case *ast.KeyValueExpr:
			if v.IsField() && p.Key == id {
				continue
			}
			if v.IsField() {
				return t.stop(id.Pos(), "a read of field "+v.Name()+" the census cannot follow")
			}
		default:
			if v.IsField() {
				return t.stop(id.Pos(), "a read of field "+v.Name()+" the census cannot follow")
			}
		}
		if assign, ok := t.r.parent(rf, e).(*ast.AssignStmt); ok && slices.Contains(assign.Lhs, e) {
			continue
		}
		if t.expr(e, rf) {
			return true
		}
	}
	return false
}

// call reports whether a call of rf that takes the text as its i-th argument, or as its receiver
// where i is -1, can hand it to a database call.
func (t *reachRun) call(call *ast.CallExpr, i int, rf reachFile) bool {
	info := rf.pkg.TypesInfo
	fun := ast.Unparen(call.Fun)
	if tv, ok := info.Types[fun]; ok && tv.IsType() {
		return t.expr(call, rf)
	}
	if id, ok := fun.(*ast.Ident); ok {
		if b, ok := info.Uses[id].(*types.Builtin); ok {
			switch b.Name() {
			case "append", "min", "max":
				return t.expr(call, rf)
			case "copy":
				return i == 1 && t.target(call.Args[0], rf)
			case "len", "cap", "print", "println", "delete", "close", "clear", "panic":
				return false
			}
			return t.stop(call.Pos(), "a call of builtin "+b.Name())
		}
	}
	if lit, ok := fun.(*ast.FuncLit); ok {
		param, ok := paramIdent(lit.Type.Params, i, info.TypeOf(lit).(*types.Signature).Variadic())
		if i < 0 || !ok {
			return t.stop(call.Pos(), "a function literal's call the census cannot place the text in")
		}
		return param != nil && param.Name != "_" && t.obj(info.Defs[param])
	}
	switch x := fun.(type) {
	case *ast.IndexExpr:
		fun = x.X
	case *ast.IndexListExpr:
		fun = x.X
	}
	var f *types.Func
	switch x := fun.(type) {
	case *ast.Ident:
		f, _ = info.Uses[x].(*types.Func)
	case *ast.SelectorExpr:
		f, _ = info.Uses[x.Sel].(*types.Func)
	}
	if f == nil {
		return t.stop(call.Pos(), "a call of a function value")
	}
	f = f.Origin()
	path := ""
	if f.Pkg() != nil {
		path = f.Pkg().Path()
	}
	sig := f.Type().(*types.Signature)
	if recv := sig.Recv(); recv != nil && types.IsInterface(recv.Type()) {
		// An interface a database package declares, or one the module declares over a database
		// package's types, is a database call; one a package of neither declares, such as io.Writer,
		// a database package's type implements only by the way, so its call can run any implementer.
		db, module := t.r.implementers(recv.Type().Underlying().(*types.Interface))
		switch {
		case isDBPackage(path), db && t.r.inModule[path]:
			if bindParameter(sig, call, i, info) {
				return false
			}
			return t.reached(call.Pos(), "a call of interface method "+f.FullName()+", which a database package declares or the module declares over a database package's types")
		case module:
			t.stop(call.Pos(), "a call of interface method "+f.FullName()+", which module types implement")
		case db:
			t.stop(call.Pos(), "a call of interface method "+f.FullName()+", which a database package's type implements, though neither a database package nor the module declares it")
		}
		return t.outside(call, fun, sig, i, rf)
	}
	if t.r.inModule[path] {
		decl, drf, ok := t.r.funcDecl(f)
		if !ok {
			return t.stop(call.Pos(), "a call of "+f.FullName()+", whose body the census did not load")
		}
		var param *ast.Ident
		if i < 0 {
			if decl.Recv == nil || len(decl.Recv.List) == 0 || len(decl.Recv.List[0].Names) == 0 {
				return false
			}
			param = decl.Recv.List[0].Names[0]
		} else if param, ok = paramIdent(decl.Type.Params, i, sig.Variadic()); !ok {
			return t.stop(call.Pos(), "an argument no parameter of "+f.FullName()+" takes")
		}
		return param != nil && param.Name != "_" && t.obj(drf.pkg.TypesInfo.Defs[param])
	}
	switch reaches, known, via := t.r.importsDB(path); {
	case reaches && isDBPackage(path) && bindParameter(sig, call, i, info):
		return false
	case reaches && via == path:
		return t.reached(call.Pos(), "a call of "+f.FullName()+", whose package is a database package")
	case reaches && isDBPackage(via):
		return t.reached(call.Pos(), "a call of "+f.FullName()+", whose package imports the database package "+via)
	case reaches:
		return t.reached(call.Pos(), "a call of "+f.FullName()+", whose package imports "+via+", whose imports the census did not load")
	case !known:
		t.stop(call.Pos(), "a call of "+f.FullName()+", whose package's imports the census did not load")
	}
	return t.outside(call, fun, sig, i, rf)
}

// bindParameter reports whether the text, the i-th argument of call, a database call of sig, goes
// to it as no part of the statement's SQL: in its context.Context parameter, which pgx and
// database/sql read for cancellation, a deadline and their own keys' values, never for SQL, so a
// text a context carries reaches no statement that way; or in its variadic ...any parameter with a
// static type of no methods, which pgx and database/sql send as a value, never as SQL. A value
// with methods can be one that writes the SQL (pgx's QueryRewriter), so it stays the call's SQL.
func bindParameter(sig *types.Signature, call *ast.CallExpr, i int, info *types.Info) bool {
	params := sig.Params()
	if i >= 0 && (i < params.Len()-1 || i == params.Len()-1 && !sig.Variadic()) && isContext(params.At(i).Type()) {
		return true
	}
	if i < 0 || !sig.Variadic() || i < params.Len()-1 {
		return false
	}
	if iface, ok := params.At(params.Len() - 1).Type().(*types.Slice).Elem().Underlying().(*types.Interface); !ok || !iface.Empty() {
		return false
	}
	arg := info.TypeOf(call.Args[i])
	return arg != nil && types.NewMethodSet(arg).Len() == 0 && types.NewMethodSet(types.NewPointer(arg)).Len() == 0
}

// isContext reports whether t is the standard library's context.Context.
func isContext(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "context" && n.Obj().Name() == "Context"
}

// outside reports whether a call of rf whose body the census does not follow, of sig through fun,
// that takes the text as its i-th argument, or as its receiver where i is -1, can hand it to a
// database call: through its results, its receiver, the variable whose address a method with a
// pointer receiver takes among them, and each other argument that can hold the text after it.
func (t *reachRun) outside(call *ast.CallExpr, fun ast.Expr, sig *types.Signature, i int, rf reachFile) bool {
	if t.expr(call, rf) {
		return true
	}
	if sel, ok := fun.(*ast.SelectorExpr); ok && i >= 0 && sig.Recv() != nil && (t.holder(sel.X, rf) || addressed(sig, rf.pkg.TypesInfo.TypeOf(sel.X)) && t.target(sel.X, rf)) {
		return true
	}
	for j, a := range call.Args {
		if j != i && t.holder(a, rf) {
			return true
		}
	}
	return false
}

// addressed reports whether a call of a method of sig on a value of type x takes the value's
// address, as a call of a method with a pointer receiver on a variable does, so the method can keep
// what it is handed in the variable.
func addressed(sig *types.Signature, x types.Type) bool {
	_, byPointer := sig.Recv().Type().(*types.Pointer)
	if x == nil {
		return byPointer
	}
	_, onPointer := x.Underlying().(*types.Pointer)
	return byPointer && !onPointer
}

// holder reports whether a, an expression of rf handed to a call outside pkgs beside the text,
// can hold the text after the call and hand it to a database call: a pointer, slice, map, channel
// or interface, and an address taken, followed as written; a function literal's parameters, which
// the callee can hand the text; any other function value, which the census cannot follow.
func (t *reachRun) holder(a ast.Expr, rf reachFile) bool {
	info := rf.pkg.TypesInfo
	a = ast.Unparen(a)
	if u, ok := a.(*ast.UnaryExpr); ok && u.Op == token.AND {
		return t.target(u.X, rf)
	}
	if lit, ok := a.(*ast.FuncLit); ok {
		for _, field := range lit.Type.Params.List {
			for _, n := range field.Names {
				if n.Name != "_" && t.obj(info.Defs[n]) {
					return true
				}
			}
		}
		return false
	}
	tv, ok := info.Types[a]
	if !ok || tv.Type == nil || tv.IsType() || tv.Value != nil {
		return false
	}
	switch tv.Type.Underlying().(type) {
	case *types.Pointer, *types.Slice, *types.Map, *types.Chan, *types.Interface:
		if _, fresh := a.(*ast.CompositeLit); fresh {
			return false
		}
		return t.target(a, rf)
	case *types.Signature:
		return t.stop(a.Pos(), "a function value handed to a call outside the module")
	}
	return false
}

// returned reports whether a return statement of rf that returns the text as e can hand it to a
// database call: through each call of the function it returns from, by the result e is of those
// the statement lists.
func (t *reachRun) returned(ret *ast.ReturnStmt, e ast.Expr, rf reachFile) bool {
	result := -1
	if len(ret.Results) > 1 {
		result = slices.Index(ret.Results, e)
	}
	var n ast.Node = ret
	for {
		n = t.r.parent(rf, n)
		switch fn := n.(type) {
		case nil:
			return t.stop(ret.Pos(), "a return outside a function")
		case *ast.FuncLit:
			call, ok := t.r.parent(rf, fn).(*ast.CallExpr)
			if !ok || call.Fun != fn {
				return t.stop(fn.Pos(), "the results of a function literal used as a value")
			}
			return t.expr(call, rf)
		case *ast.FuncDecl:
			f, ok := rf.pkg.TypesInfo.Defs[fn.Name].(*types.Func)
			if !ok {
				return t.stop(fn.Pos(), "a function the census cannot name")
			}
			return t.results(f, result)
		}
	}
}

// funcResult is one result of a function, by its index, or all of them where the index is -1.
type funcResult struct {
	f      *types.Func
	result int
}

// results reports whether the results of f, a function of pkgs that returns the text as its
// result-th result (each of them where result is -1), can hand it to a database call, by each call
// of f: where a call's results are assigned or declared each to its own variable, only that
// result's variable holds the text. True where f is used as a value, or is a method an interface
// can call, whose calls the census cannot see.
func (t *reachRun) results(f *types.Func, result int) bool {
	f = f.Origin()
	if t.rets[funcResult{f, result}] {
		return false
	}
	t.rets[funcResult{f, result}] = true
	if t.spent() {
		return t.stop(f.Pos(), "past the census's step budget")
	}
	if f.Type().(*types.Signature).Recv() != nil && (f.Exported() || t.r.interfaceMethods(f.Pkg().Path())[f.Name()]) {
		return t.stop(f.Pos(), "the results of "+f.FullName()+", a method an interface can call")
	}
	for _, id := range t.r.usesOf(f) {
		rf, ok := t.r.fileAt(id.Pos())
		if !ok {
			return t.stop(id.Pos(), "a use of "+f.FullName()+" outside the files the census loaded")
		}
		var node ast.Expr = id
		if sel, ok := t.r.parent(rf, id).(*ast.SelectorExpr); ok && sel.Sel == id {
			node = sel
		}
		call, ok := t.r.parent(rf, node).(*ast.CallExpr)
		if !ok || call.Fun != node {
			return t.stop(id.Pos(), "a use of "+f.FullName()+" as a value")
		}
		if result >= 0 {
			switch p := t.r.parent(rf, call).(type) {
			case *ast.AssignStmt:
				if len(p.Rhs) == 1 && len(p.Lhs) > result {
					if t.target(p.Lhs[result], rf) {
						return true
					}
					continue
				}
			case *ast.ValueSpec:
				if len(p.Values) == 1 && len(p.Names) > result {
					if name := p.Names[result]; name.Name != "_" && t.obj(rf.pkg.TypesInfo.Defs[name]) {
						return true
					}
					continue
				}
			}
		}
		if t.expr(call, rf) {
			return true
		}
	}
	return false
}

// cteDefinition is a common table expression a text defines: its name, before AS and its query's
// parenthesis, its column list (parts the census cannot read among its columns) and MATERIALIZED
// between them, and between AS and the parenthesis a part or a format's verb, or after
// MATERIALIZED a part, which the code writes there; cteStart is one whose name a part completes, by
// the name's start before the part, which may be none, and its end after it.
var (
	cteDefinition = regexp.MustCompile(`(?i)(?:^|[\s,(])([a-z_][a-z0-9_]*)\s*(?:\((?:[^()⟨]|⟨[^⟩]*⟩)*\)\s*)?as\s+(?:(?:(?:not\s+)?materialized\s+)?(?:(?:⟨[^⟩]*⟩|%(?:\[\d+\])?[a-z])\s*)?\(|(?:not\s+)?materialized\s+⟨)`)
	cteStart      = regexp.MustCompile(`(?i)(?:^|[\s,(])([a-z_][a-z0-9_]*)?⟨[^⟩]*⟩([a-z0-9_]*)\s*(?:\((?:[^()⟨]|⟨[^⟩]*⟩)*\)\s*)?as\s+(?:(?:not\s+)?materialized\s+)?\(`)
)

// unreadStatements is the error naming, by position, text and reason, each statement of stmts that
// has no rebuild and of whose last reading a text reads a table whose name the census cannot read
// (readsUnreadTable), whatever tables the others name: no site can hold such a read, so the census
// fails rather than hold it short. A text that does not parse holds the tables it names whole
// instead (unparsedTexts). nil where there is none.
func unreadStatements(stmts []statement) error {
	var unread []string
	for _, s := range stmts {
		if s.inlined || s.walkUnreached || hasRebuild(s) || !readsUnreadTable(s) {
			continue
		}
		why := s.why
		line := s.pos + ": " + strings.Join(strings.Fields(s.text), " ")
		if why != "" {
			line += "\n\t" + why
		}
		unread = append(unread, line)
	}
	if len(unread) == 0 {
		return nil
	}
	slices.Sort(unread)
	unread = slices.Compact(unread)
	return fmt.Errorf("the census cannot read the table of %d statements: give each the set of tables its code can name, or a rebuild:\n%s", len(unread), strings.Join(unread, "\n"))
}

// statement is one SQL string expression: its position, its full position (file, line and column,
// place), its text as render reads it (which a rebuild's template matches), its variants as the
// renderer reads it, the texts it can take, of those the ones that parse, its own texts, its
// variants read with every module call left unread (renderScope.ownText), and the texts of its
// last reading, the wider one's where the census read it again and each part rule text in place
// of the texts that rule read again (reading), each joined by variantSep. inlined marks a value
// assigned to a local variable that another statement of the function renders in its place;
// walkUnreached, a call that passes a part_of walk a start the closure cannot reach, its text the
// call's. read is each field, parameter and part its variants read, with the texts each gives, as
// JSON; and why is why a table of it is left unread (whyUnread).
type statement struct {
	pos           string
	place         string
	text          string
	variants      string
	parsed        string
	own           string
	reading       string
	inlined       bool
	walkUnreached bool
	read          string
	why           string
}

// unparsedTexts is each text of s's last reading (readingTexts) that does not parse but a format
// string, whose call sends its result in its place: the census cannot classify its reads, so it
// holds whole each schema table whose name stands as a word of the text's SQL, wherever it stands,
// but in a string literal, a comment (sqlCode) or a part it could not read (classify), records it
// (resolutions) and counts it.
func (s statement) unparsedTexts() []string {
	if s.inlined || s.walkUnreached {
		return nil
	}
	parsed := strings.Split(s.parsed, variantSep)
	return slices.DeleteFunc(s.readingTexts(), func(t string) bool {
		return slices.Contains(parsed, t) || formatVerb.MatchString(t)
	})
}

// parserError is the parser's error on text, its unread parts stood in for (unreadParts).
func parserError(text string) string {
	if _, err := parseJSON(unreadParts(text, false)); err != nil {
		return err.Error()
	}
	return ""
}

const variantSep = "\x1e"

func main() {
	out := flag.String("out", "", "the census file to write")
	reviewOut := flag.String("review", "", "a JSON-lines file of every site with its statement, for review")
	flag.Parse()
	if *out == "" {
		fail(errors.New("-out is required"))
	}
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	fail(err)
	moduleDir, err := filepath.Abs(".")
	fail(err)
	loaded, err := routegraph.Load(serverLoad(moduleDir, os.Stderr), "./internal/...", "./cmd/dispatch")
	fail(err)
	prog, infos, modulePkgs, apiPkg := loaded.SSA, loaded.Infos, loaded.Packages, loaded.API
	if apiPkg == nil {
		fail(errors.New("package internal/dispatch/api not loaded"))
	}
	sch, err := censusSchema(filepath.Join(moduleDir, migrationsAt), modulePkgs)
	fail(err)
	moduleTypes := routegraph.ModuleTypes(prog)
	globals := renderGlobals(modulePkgs)
	structs, varStructs := moduleStructs(modulePkgs)
	var opened []string
	for tn, src := range structs {
		if strings.HasPrefix(src.takenBy, "the instance of ") {
			opened = append(opened, tn.Pkg().Name()+"."+tn.Name()+" by "+strings.TrimPrefix(src.takenBy, "the instance of "))
		}
	}
	slices.Sort(opened)
	fmt.Fprintf(os.Stderr, "struct types a generic instance opens first: %d: %s\n", len(opened), strings.Join(opened, "; "))
	calls, escapes := moduleCalls(modulePkgs)
	rend := &renderer{globals: globals, globalExprs: moduleGlobals(modulePkgs), funcs: moduleFuncs(modulePkgs), structs: structs, varStructs: varStructs, calls: calls, escapes: escapes, called: sch.called}
	rend.walks = rend.walkStartParams()
	routes := routegraph.Routes(prog, apiPkg)
	held := map[string]bool{}
	for _, r := range routes {
		for _, p := range r.FullPatterns() {
			held[r.Method+" "+p] = true
		}
	}
	decl, err := routeColumnRoots(prog, apiPkg, held)
	fail(err)
	rel := func(pos token.Pos) string {
		p := prog.Fset.Position(pos)
		name, err := filepath.Rel(moduleDir, p.Filename)
		if err != nil {
			name = p.Filename
		}
		return name + ":" + strconv.Itoa(p.Line)
	}
	rend.position = rel
	place := func(pos token.Pos) string {
		return rel(pos) + ":" + strconv.Itoa(prog.Fset.Position(pos).Column)
	}
	rend.place = place
	complete := slices.ContainsFunc(modulePkgs, func(p *packages.Package) bool {
		return p.Name == "main" && p.PkgPath == serverPath
	})
	values := newFlows(prog, complete, rel)
	fail(values.attribute(decl, func(roots []*ssa.Function) []*ssa.Function {
		return walkRoute(roots, func(fn *ssa.Function) []*ssa.Function { return routegraph.Successors(prog, fn, moduleTypes) })
	}))
	successors := map[*ssa.Function][]*ssa.Function{}
	reach := func(roots []*ssa.Function) []*ssa.Function {
		return walkRoute(roots, func(fn *ssa.Function) []*ssa.Function {
			next, ok := successors[fn]
			if !ok {
				next = append(values.successors(fn), initCallees(prog, fn, rend.globalExprs)...)
				successors[fn] = next
			}
			return next
		})
	}
	rendered := map[*ssa.Function][]statement{}
	statementsOf := func(order []*ssa.Function) []statement {
		var stmts []statement
		done := map[statement]bool{}
		for _, fn := range order {
			fnStmts, ok := rendered[fn]
			if !ok {
				fnStmts = renderedStatements(fn, infos, rend, rel)
				rendered[fn] = fnStmts
			}
			for _, s := range fnStmts {
				if !done[s] {
					done[s] = true
					stmts = append(stmts, s)
				}
			}
		}
		return stmts
	}

	var layerRoots []*ssa.Function
	for _, name := range []string{"routeLayers", "routeHandler", "ServeHTTP"} {
		if f := routegraph.ServerMethod(prog, apiPkg, name); f != nil {
			layerRoots = append(layerRoots, f)
		}
	}
	layerReach := reach(layerRoots)
	layers := statementsOf(layerReach)

	c := census{BaseCommit: strings.TrimSpace(string(head)), Routes: map[string][]int{}}
	list := &siteList{index: map[string]int{}}
	classified := map[statement][]site{}
	unknown := map[statement][]string{}
	siteIDs := func(stmts []statement) []int {
		var ids []int
		for _, s := range stmts {
			sites, ok := classified[s]
			if !ok {
				sites, unknown[s] = classify(s, sch)
				classified[s] = sites
			}
			for _, st := range sites {
				ids = append(ids, list.add(st, review{st, s.text, strings.Split(s.variants, variantSep), rebuildSQL(s), parseError(s)}))
			}
		}
		return ids
	}
	layerIDs := siteIDs(layers)
	atCut, err := routesAtCut(apiPkg)
	fail(err)
	var names []string
	for _, r := range routes {
		for _, p := range r.FullPatterns() {
			names = append(names, r.Method+" "+p)
		}
	}
	muxes, err := routeMuxes(apiPkg, names)
	fail(err)
	cut := newCutReads(list, func(st site) ([]site, string, error) { return shadowSites(st, sch) })
	sitesOf := func(reached []*ssa.Function) []int {
		ids := append(siteIDs(statementsOf(reached)), layerIDs...)
		slices.Sort(ids)
		return slices.Compact(ids)
	}
	var members map[string][]string
	var outsideMuxes []string
	var walks [][]*ssa.Function
	c.Routes, members, outsideMuxes, walks, err = routeReads(routes, decl.roots, muxes, values.functions, reach, sitesOf)
	fail(err)
	fail(values.err())
	routesAt, err := cut.completeRoutes(c.Routes, atCut, members)
	fail(err)
	c.Sites = list.sites
	reviews := list.reviews
	stmts := slices.Collect(maps.Keys(classified))
	fail(unusedRebuilds(stmts))
	fail(unreadStatements(stmts))
	cover := newWalkCover(walks, layerReach, values.functions, prog.Fset, rel)
	databases := newDBReach(modulePkgs, prog.Fset, func(filename string) string {
		name, err := filepath.Rel(moduleDir, filename)
		if err != nil {
			return filename
		}
		return name
	})
	if err := unnamedRelations(stmts, moduleLiterals(modulePkgs, globals, place), unknown, cover.walksAt, databases.reaches, reviewedAt(undecidedTexts, c.BaseCommit)); err != nil {
		fail(fmt.Errorf("%w\nwhere the census found each such text's database call, or first stopped following a text it found none for (dbReach):\n\t%s", err, strings.Join(databases.reasons(), "\n\t")))
	}
	c.Statements = resolutions(stmts, classified, sch)
	for i, res := range c.Statements {
		if tables := cut.shadowsAt[res.Pos]; len(tables) > 0 {
			c.Statements[i].Rules = slices.Compact(slices.Sorted(slices.Values(append(res.Rules, "shadow"))))
			c.Statements[i].Shadows = slices.Compact(slices.Sorted(slices.Values(tables)))
			c.Statements[i].Tables = slices.Compact(slices.Sorted(slices.Values(append(res.Tables, cut.tables[res.Pos]...))))
		}
	}
	// Sites are listed in siteID order, not walk order, so the file's bytes depend only on what the
	// census found.
	order := make([]int, len(c.Sites))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int { return strings.Compare(siteID(c.Sites[a]), siteID(c.Sites[b])) })
	moved := make([]int, len(order))
	sites, sorted := make([]site, len(order)), make([]review, len(order))
	for to, from := range order {
		moved[from] = to
		sites[to], sorted[to] = c.Sites[from], reviews[from]
	}
	c.Sites, reviews = sites, sorted
	for name, ids := range c.Routes {
		renumbered := make([]int, len(ids))
		for i, from := range ids {
			renumbered[i] = moved[from]
		}
		slices.Sort(renumbered)
		c.Routes[name] = renumbered
	}
	raw, err := json.MarshalIndent(c, "", " ")
	fail(err)
	fail(os.WriteFile(*out, append(raw, '\n'), 0o644))
	if *reviewOut != "" {
		f, err := os.Create(*reviewOut)
		fail(err)
		w := bufio.NewWriter(f)
		enc := json.NewEncoder(w)
		for _, r := range reviews {
			fail(enc.Encode(r))
		}
		fail(w.Flush())
		fail(f.Close())
	}
	unparsed, at := 0, []string{}
	for _, res := range c.Statements {
		if res.UnparsedTexts > 0 {
			unparsed += res.UnparsedTexts
			at = append(at, fmt.Sprintf("%s: %d texts, %s", res.Pos, res.UnparsedTexts, res.Unparsed))
		}
	}
	fmt.Fprintf(os.Stderr, "texts that do not parse, each schema table they name held whole: %d at %d positions\n\t%s\n", unparsed, len(at), strings.Join(at, "\n\t"))
	fmt.Fprintf(os.Stderr, "routes that read at a cut: %d, each read of a shadowed table read as its shadow at %d positions\n", routesAt, len(cut.shadowsAt))
	served := slices.Sorted(maps.Keys(members))
	fmt.Fprintf(os.Stderr, "routes that serve other routes through a mux, each holding their reads: %d: %s\n", len(served), strings.Join(served, ", "))
	fmt.Fprintf(os.Stderr, "muxes no route reads, served only by code outside every route's walk, which uses each only to serve a request: %d: %s\n", len(outsideMuxes), strings.Join(outsideMuxes, "; "))
	called := calledBy(stmts, sch)
	fmt.Fprintf(os.Stderr, "functions the migrations leave: %d, tables with triggers: %d; functions a text of a statement a route holds calls, each held as the tables its body reads: %d: %s\n", len(sch.functions), len(sch.triggers), len(called), strings.Join(called, ", "))
	for _, name := range slices.Sorted(maps.Keys(sch.calls)) {
		fmt.Fprintf(os.Stderr, "\tcall %s: %s\n", name, strings.Join(sch.calls[name].tables, " "))
	}
	for _, table := range slices.Sorted(maps.Keys(sch.fired)) {
		for _, event := range triggerEvents {
			if r, ok := sch.fired[table][event]; ok {
				fmt.Fprintf(os.Stderr, "\twrite %s %d: %s\n", table, event, strings.Join(r.tables, " "))
			}
		}
	}
	fmt.Fprintf(os.Stderr, "routes %d, sites %d, base %s\n", len(c.Routes), len(c.Sites), c.BaseCommit)
}

// calledBy is each function the migrations leave that a text of stmts calls (migrated.called).
func calledBy(stmts []statement, sch migrated) []string {
	set := map[string]bool{}
	if sch.called != nil {
		for _, s := range stmts {
			for _, text := range s.texts() {
				for _, m := range sch.called.FindAllStringSubmatch(text, -1) {
					set[strings.ToLower(m[1])] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// siteList is the census's sites, each once by its identity (siteID), with the review of each.
type siteList struct {
	sites   []site
	reviews []review
	index   map[string]int
}

// add is st's place in l, where it is added, reviewed as r, if l holds no such site.
func (l *siteList) add(st site, r review) int {
	id := siteID(st)
	if at, held := l.index[id]; held {
		return at
	}
	l.index[id] = len(l.sites)
	l.sites = append(l.sites, st)
	l.reviews = append(l.reviews, r)
	return l.index[id]
}

// cutReads reads a route that reads at a cut: each of its sites of a shadowed table, but a
// conflict's (an INSERT, which asof.Bind refuses at a cut), is read again as that table's shadow
// (read, shadowSites), and the sites the shadow reads are the route's too. derived holds them by
// the site they are read for, shadowsAt the shadowed tables at each position, and tables the
// tables their shadows read there.
type cutReads struct {
	list      *siteList
	shadowed  map[string]bool
	read      func(site) ([]site, string, error)
	derived   map[int][]int
	shadowsAt map[string][]string
	tables    map[string][]string
}

func newCutReads(list *siteList, read func(site) ([]site, string, error)) *cutReads {
	r := &cutReads{list: list, shadowed: map[string]bool{}, read: read, derived: map[int][]int{}, shadowsAt: map[string][]string{}, tables: map[string][]string{}}
	for _, table := range asof.ShadowedTables() {
		r.shadowed[table] = true
	}
	return r
}

// expand is ids, places of the list's sites, with the places of what each reads at a cut.
func (r *cutReads) expand(ids []int) ([]int, error) {
	out := slices.Clone(ids)
	for _, from := range ids {
		st := r.list.sites[from]
		if !r.shadowed[st.Table] || st.Rule == "conflict" {
			continue
		}
		derived, done := r.derived[from]
		if !done {
			sites, bound, err := r.read(st)
			if err != nil {
				return nil, err
			}
			for _, d := range sites {
				derived = append(derived, r.list.add(d, review{site: d, SQL: bound}))
				r.tables[st.Pos] = append(r.tables[st.Pos], d.Table)
			}
			r.derived[from] = derived
			r.shadowsAt[st.Pos] = append(r.shadowsAt[st.Pos], st.Table)
		}
		out = append(out, derived...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// completeRoutes completes routes, each route's site places by name: a route that reads at a cut
// (atCut) holds what its reads read there (expand), and a route that serves other routes through a
// mux (members, by the route; routeMuxes) holds each member's reads, at the present and, for a
// member that reads at a cut, there too. It is how many routes read at a cut, and fails naming a
// member that routes does not hold.
func (r *cutReads) completeRoutes(routes map[string][]int, atCut map[string]bool, members map[string][]string) (int, error) {
	readAtCut := 0
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		if !atCut[name] {
			continue
		}
		ids, err := r.expand(routes[name])
		if err != nil {
			return 0, err
		}
		routes[name] = ids
		readAtCut++
	}
	complete := map[string][]int{}
	for name, served := range members {
		ids, ok := routes[name]
		if !ok {
			return 0, fmt.Errorf("%s serves other routes through a mux, but the census holds no route %s", name, name)
		}
		ids = slices.Clone(ids)
		for _, member := range served {
			held, ok := routes[member]
			if !ok {
				return 0, fmt.Errorf("%s serves %s through a mux, a route the census does not hold", name, member)
			}
			if members[member] != nil {
				return 0, fmt.Errorf("%s serves %s through a mux, which itself serves other routes through one: the census reads one mux deep", name, member)
			}
			ids = append(ids, held...)
		}
		slices.Sort(ids)
		complete[name] = slices.Compact(ids)
	}
	maps.Copy(routes, complete)
	return readAtCut, nil
}

// routeMuxes is, for each field of api's server that holds a mux of other routes, the routes it
// serves ("<method> <pattern>"), of names, the routes the census holds. A function of api that uses
// the server's routeLayers or routeHandler builds such a mux, but routeHandler itself and the
// router: a mount of routeHandler in a mux the function's caller gives it, of each row of a range
// over the server's route table (routes), called in the range or given to a variable the function
// writes nowhere else (writes), that stands in the function's body, the mount a statement of the
// range's body that no condition holds and no statement before it can skip (routerMounts). A
// builder ranges over one package variable that lists the routes it mounts, and its result is
// stored in one field of the server. The router may also mount the row's handler, given to a
// variable once, in a mux a local variable holds, stored in one field of the server, under a
// condition on the row the census reads (rowFilter): that field serves each route of names the
// condition admits. A route whose walk reads such a field serves those routes (readsField), each
// through its own layers, so it reads what they read. It fails naming a builder or a mount it
// cannot read so, and where api declares no server, or the server no routeLayers or routeHandler.
func routeMuxes(api *packages.Package, names []string) (map[*types.Var][]string, error) {
	out := map[*types.Var][]string{}
	server, ok := api.Types.Scope().Lookup("server").(*types.TypeName)
	if !ok {
		return nil, fmt.Errorf("%s declares no server, whose routeLayers mount a route's layers", api.PkgPath)
	}
	mounts := map[types.Object]bool{}
	methods := types.NewMethodSet(types.NewPointer(server.Type()))
	for _, name := range []string{"routeLayers", "routeHandler"} {
		sel := methods.Lookup(api.Types, name)
		if sel == nil {
			return nil, fmt.Errorf("%s's server has no method %s, which the census reads a mux of routes by", api.PkgPath, name)
		}
		mounts[sel.Obj()] = true
	}
	var table types.Object
	if sel := methods.Lookup(api.Types, "routes"); sel != nil {
		table = sel.Obj()
	}
	isTable := func(e ast.Expr) bool {
		call, ok := ast.Unparen(e).(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		return ok && table != nil && api.TypesInfo.Uses[sel.Sel] == table
	}
	info := api.TypesInfo
	lists := map[types.Object][]string{}
	var decls []*ast.FuncDecl
	funcs := map[types.Object]*ast.FuncDecl{}
	for _, f := range api.Syntax {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				decls = append(decls, d)
				funcs[info.Defs[d.Name]] = d
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok || len(vs.Values) != len(vs.Names) {
						continue
					}
					for i, name := range vs.Names {
						lit, ok := vs.Values[i].(*ast.CompositeLit)
						if !ok {
							continue
						}
						var names []string
						for _, elt := range lit.Elts {
							if tv := info.Types[elt]; tv.Value != nil && tv.Value.Kind() == constant.String {
								names = append(names, constant.StringVal(tv.Value))
							}
						}
						if len(names) == len(lit.Elts) && len(names) > 0 {
							lists[info.Defs[name]] = names
						}
					}
				}
			}
		}
	}
	var failed []string
	for _, fd := range decls {
		if fd.Recv != nil && fd.Name.Name == "routeHandler" || fd.Body == nil {
			continue
		}
		params := map[types.Object]bool{}
		for _, field := range fd.Type.Params.List {
			for _, name := range field.Names {
				params[info.Defs[name]] = true
			}
		}
		tables := map[types.Object]bool{}
		written := writes(info, fd.Body)
		router := map[*ast.SelectorExpr]bool{}
		var conditional []conditionalMount
		for _, stmt := range fd.Body.List {
			switch v := stmt.(type) {
			case *ast.AssignStmt:
				if id, ok := v.Lhs[0].(*ast.Ident); ok && len(v.Lhs) == 1 && len(v.Rhs) == 1 && isTable(v.Rhs[0]) && written[info.ObjectOf(id)] == 1 {
					tables[info.ObjectOf(id)] = true
				}
			case *ast.RangeStmt:
				id, isIdent := ast.Unparen(v.X).(*ast.Ident)
				if row, ok := v.Value.(*ast.Ident); ok && (isTable(v.X) || isIdent && tables[info.Uses[id]]) {
					mounted, under := routerMounts(info, v.Body.List, info.ObjectOf(row), params, mounts)
					for _, mount := range mounted {
						router[mount] = true
					}
					conditional = append(conditional, under...)
				}
			}
		}
		for _, cm := range conditional {
			var fields []*types.Var
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				as, ok := n.(*ast.AssignStmt)
				if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
					return true
				}
				target, isSel := as.Lhs[0].(*ast.SelectorExpr)
				if id, ok := ast.Unparen(as.Rhs[0]).(*ast.Ident); ok && isSel && info.Uses[id] == cm.mux {
					if s := info.Selections[target]; s != nil && s.Kind() == types.FieldVal {
						fields = append(fields, s.Obj().(*types.Var))
					}
				}
				return true
			})
			admits, err := rowFilter(info, cm.cond, cm.row, funcs)
			if err != nil || len(fields) != 1 {
				failed = append(failed, fmt.Sprintf("%s at %s: its mount in %s, stored in %d fields of the server, under a condition the census reads as %v", fd.Name.Name, api.Fset.Position(cm.at), cm.mux.Name(), len(fields), err))
				continue
			}
			for _, name := range names {
				method, pattern, _ := strings.Cut(name, " ")
				if admits(method, pattern) {
					out[fields[0]] = append(out[fields[0]], name)
				}
			}
		}
		builds := false
		var listed [][]string
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.SelectorExpr:
				if mounts[info.Uses[v.Sel]] && !router[v] {
					builds = true
				}
			case *ast.RangeStmt:
				if id, ok := ast.Unparen(v.X).(*ast.Ident); ok && lists[info.Uses[id]] != nil {
					listed = append(listed, lists[info.Uses[id]])
				}
			}
			return true
		})
		if !builds {
			continue
		}
		builder := info.Defs[fd.Name]
		var fields []*types.Var
		for _, decl := range decls {
			if decl.Body == nil {
				continue
			}
			ast.Inspect(decl.Body, func(n ast.Node) bool {
				as, ok := n.(*ast.AssignStmt)
				if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
					return true
				}
				call, ok := ast.Unparen(as.Rhs[0]).(*ast.CallExpr)
				target, isSel := as.Lhs[0].(*ast.SelectorExpr)
				if !ok || !isSel {
					return true
				}
				if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && info.Uses[id] == builder {
					if s := info.Selections[target]; s != nil && s.Kind() == types.FieldVal {
						fields = append(fields, s.Obj().(*types.Var))
					}
				}
				return true
			})
		}
		if len(listed) != 1 || len(fields) != 1 {
			failed = append(failed, fmt.Sprintf("%s at %s: it ranges over %d package lists of route names and is stored in %d fields of the server", fd.Name.Name, api.Fset.Position(fd.Pos()), len(listed), len(fields)))
			continue
		}
		out[fields[0]] = listed[0]
	}
	if len(failed) > 0 {
		return nil, fmt.Errorf("the census cannot tell which routes these functions serve through a mux of their layers (routeLayers), so it cannot hold their reads for the routes that serve them: mount the routes of one package list of names, or the router's rows under a condition on the row it reads, and store the mux in one field of the server (routeMuxes):\n\t%s", strings.Join(failed, "\n\t"))
	}
	return out, nil
}

// writes counts each variable body writes: assigns or declares with a value, steps, takes the
// address of, or writes an element or a field of.
func writes(info *types.Info, body ast.Node) map[types.Object]int {
	out := map[types.Object]int{}
	target := func(e ast.Expr) {
		for {
			switch x := ast.Unparen(e).(type) {
			case *ast.Ident:
				if obj := info.ObjectOf(x); obj != nil {
					out[obj]++
				}
				return
			case *ast.IndexExpr:
				e = x.X
			case *ast.SelectorExpr:
				e = x.X
			case *ast.StarExpr:
				e = x.X
			default:
				return
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				target(lhs)
			}
		case *ast.IncDecStmt:
			target(n.X)
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				for _, e := range []ast.Expr{n.Key, n.Value} {
					if e != nil {
						target(e)
					}
				}
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				target(n.X)
			}
		case *ast.ValueSpec:
			if len(n.Values) > 0 {
				for _, name := range n.Names {
					target(name)
				}
			}
		}
		return true
	})
	return out
}

// conditionalMount is a mount of the row of a range over the route table, in a mux a local variable
// of the function holds (mux), under a condition on the row (cond) (routerMounts).
type conditionalMount struct {
	mux, row types.Object
	cond     ast.Expr
	at       token.Pos
}

// routerMounts is the routeHandler selector of each statement of body, a range's body over the
// route table whose row is row, that mounts that row in a mux a parameter of the function holds
// (params): a call on the parameter one argument of which is routeHandler(row), or a variable a
// statement of body gives it once, standing as a statement of body itself, with no statement
// before it that can leave the iteration (a break, a continue, a goto or a return), and none in
// body that writes row, so it mounts every row; and each mount of that variable, in an if
// statement of body alone, in a mux a local variable holds, under the if's condition. A variable
// used otherwise mounts nothing the census reads.
func routerMounts(info *types.Info, body []ast.Stmt, row types.Object, params, mounts map[types.Object]bool) ([]*ast.SelectorExpr, []conditionalMount) {
	for _, stmt := range body {
		if writes(info, stmt)[row] > 0 {
			return nil, nil
		}
	}
	handler := func(e ast.Expr) *ast.SelectorExpr {
		inner, ok := ast.Unparen(e).(*ast.CallExpr)
		if !ok || len(inner.Args) != 1 {
			return nil
		}
		id, isIdent := ast.Unparen(inner.Args[0]).(*ast.Ident)
		mount, ok := ast.Unparen(inner.Fun).(*ast.SelectorExpr)
		if ok && isIdent && info.Uses[id] == row && info.Uses[mount.Sel] != nil && info.Uses[mount.Sel].Name() == "routeHandler" && mounts[info.Uses[mount.Sel]] {
			return mount
		}
		return nil
	}
	written := writes(info, &ast.BlockStmt{List: body})
	bound := map[types.Object]*ast.SelectorExpr{}
	// mountIn is the variable whose value a call statement mounts the row's handler on, the
	// handler's selector, and the variable the handler is given to, nil where it is the call.
	mountIn := func(stmt ast.Stmt) (types.Object, *ast.SelectorExpr, types.Object) {
		es, ok := stmt.(*ast.ExprStmt)
		if !ok {
			return nil, nil, nil
		}
		call, ok := ast.Unparen(es.X).(*ast.CallExpr)
		if !ok {
			return nil, nil, nil
		}
		on, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			return nil, nil, nil
		}
		recv, ok := ast.Unparen(on.X).(*ast.Ident)
		if !ok {
			return nil, nil, nil
		}
		for _, arg := range call.Args {
			if mount := handler(arg); mount != nil {
				return info.Uses[recv], mount, nil
			}
			if id, ok := ast.Unparen(arg).(*ast.Ident); ok && bound[info.Uses[id]] != nil {
				return info.Uses[recv], bound[info.Uses[id]], info.Uses[id]
			}
		}
		return nil, nil, nil
	}
	type mounted struct {
		mount *ast.SelectorExpr
		via   types.Object
	}
	var out []mounted
	var under []conditionalMount
	var underVia []types.Object
	mountedVia := map[types.Object]int{}
	for _, stmt := range body {
		if as, ok := stmt.(*ast.AssignStmt); ok && as.Tok == token.DEFINE && len(as.Lhs) == 1 && len(as.Rhs) == 1 {
			if id, ok := as.Lhs[0].(*ast.Ident); ok && written[info.Defs[id]] == 1 {
				if mount := handler(as.Rhs[0]); mount != nil {
					bound[info.Defs[id]] = mount
					continue
				}
			}
		}
		if recv, mount, via := mountIn(stmt); mount != nil && params[recv] {
			out = append(out, mounted{mount, via})
			mountedVia[via]++
		} else if ifs, ok := stmt.(*ast.IfStmt); ok && ifs.Init == nil && ifs.Else == nil && len(ifs.Body.List) == 1 {
			if recv, _, via := mountIn(ifs.Body.List[0]); via != nil && recv != nil && !params[recv] {
				under = append(under, conditionalMount{recv, row, ifs.Cond, ifs.Pos()})
				underVia = append(underVia, via)
				mountedVia[via]++
				continue
			}
		}
		leaves := false
		ast.Inspect(stmt, func(n ast.Node) bool {
			switch n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.BranchStmt, *ast.ReturnStmt:
				leaves = true
			}
			return !leaves
		})
		if leaves {
			break
		}
	}
	uses := map[types.Object]int{}
	ast.Inspect(&ast.BlockStmt{List: body}, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && bound[info.Uses[id]] != nil {
			uses[info.Uses[id]]++
		}
		return true
	})
	kept := func(via types.Object) bool { return via == nil || uses[via] == mountedVia[via] }
	var routers []*ast.SelectorExpr
	routed := map[types.Object]bool{}
	for _, m := range out {
		if kept(m.via) {
			routers = append(routers, m.mount)
			routed[m.via] = true
		}
	}
	var conditional []conditionalMount
	for i, cm := range under {
		if kept(underVia[i]) && routed[underVia[i]] {
			conditional = append(conditional, cm)
		}
	}
	return routers, conditional
}

// rowFilter is the condition cond on row, a row of the route table, as a test of a route's method
// and pattern: conjunctions, disjunctions and negations of a comparison of the row's Method or
// Pattern with a constant, and of a call, on one of them, of a function of api (funcs) that
// answers a constant by a switch over its parameter's constant cases. It fails naming any other
// condition.
func rowFilter(info *types.Info, cond ast.Expr, row types.Object, funcs map[types.Object]*ast.FuncDecl) (func(method, pattern string) bool, error) {
	field := func(e ast.Expr) (func(method, pattern string) string, bool) {
		sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
		if !ok {
			return nil, false
		}
		if id, ok := ast.Unparen(sel.X).(*ast.Ident); !ok || info.Uses[id] != row {
			return nil, false
		}
		switch sel.Sel.Name {
		case "Method":
			return func(method, _ string) string { return method }, true
		case "Pattern":
			return func(_, pattern string) string { return pattern }, true
		}
		return nil, false
	}
	constString := func(e ast.Expr) (string, bool) {
		if tv := info.Types[e]; tv.Value != nil && tv.Value.Kind() == constant.String {
			return constant.StringVal(tv.Value), true
		}
		return "", false
	}
	unread := fmt.Errorf("a condition the census cannot read: %s", types.ExprString(cond))
	switch e := ast.Unparen(cond).(type) {
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND, token.LOR:
			x, err := rowFilter(info, e.X, row, funcs)
			if err != nil {
				return nil, err
			}
			y, err := rowFilter(info, e.Y, row, funcs)
			if err != nil {
				return nil, err
			}
			if e.Op == token.LAND {
				return func(m, p string) bool { return x(m, p) && y(m, p) }, nil
			}
			return func(m, p string) bool { return x(m, p) || y(m, p) }, nil
		case token.EQL, token.NEQ:
			for _, side := range [2][2]ast.Expr{{e.X, e.Y}, {e.Y, e.X}} {
				of, ok := field(side[0])
				value, isConst := constString(side[1])
				if ok && isConst {
					equal := e.Op == token.EQL
					return func(m, p string) bool { return (of(m, p) == value) == equal }, nil
				}
			}
		}
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			x, err := rowFilter(info, e.X, row, funcs)
			if err != nil {
				return nil, err
			}
			return func(m, p string) bool { return !x(m, p) }, nil
		}
	case *ast.CallExpr:
		id, ok := ast.Unparen(e.Fun).(*ast.Ident)
		if !ok || len(e.Args) != 1 {
			break
		}
		of, ok := field(e.Args[0])
		answer, err := switchAnswer(info, funcs[info.Uses[id]])
		if ok && err == nil {
			return func(m, p string) bool { return answer(of(m, p)) }, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, unread
}

// switchAnswer is what fd, a function of one string parameter, answers for each value of it: the
// constant its body returns, by a switch over the parameter whose cases are constants and whose
// clauses each return a constant, and a constant return after the switch or a default clause. It
// fails naming any other function.
func switchAnswer(info *types.Info, fd *ast.FuncDecl) (func(string) bool, error) {
	if fd == nil || fd.Body == nil || fd.Recv != nil || len(fd.Type.Params.List) != 1 || len(fd.Type.Params.List[0].Names) != 1 {
		return nil, fmt.Errorf("a call of a function the census cannot read as a switch over its one parameter")
	}
	param := info.Defs[fd.Type.Params.List[0].Names[0]]
	refused := fmt.Errorf("%s, a function the census cannot read as a switch over its one parameter whose clauses return constants", fd.Name.Name)
	returned := func(stmts []ast.Stmt) (bool, bool) {
		if len(stmts) != 1 {
			return false, false
		}
		ret, ok := stmts[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return false, false
		}
		tv := info.Types[ret.Results[0]]
		if tv.Value == nil || tv.Value.Kind() != constant.Bool {
			return false, false
		}
		return constant.BoolVal(tv.Value), true
	}
	type clause struct {
		cases  []string
		answer bool
	}
	var clauses []clause
	var otherwise *bool
	for i, stmt := range fd.Body.List {
		switch s := stmt.(type) {
		case *ast.SwitchStmt:
			tag, ok := ast.Unparen(s.Tag).(*ast.Ident)
			if !ok || s.Init != nil || info.Uses[tag] != param || i != 0 {
				return nil, refused
			}
			for _, c := range s.Body.List {
				cc := c.(*ast.CaseClause)
				answer, ok := returned(cc.Body)
				if !ok {
					return nil, refused
				}
				if cc.List == nil {
					otherwise = &answer
					continue
				}
				var cases []string
				for _, e := range cc.List {
					tv := info.Types[e]
					if tv.Value == nil || tv.Value.Kind() != constant.String {
						return nil, refused
					}
					cases = append(cases, constant.StringVal(tv.Value))
				}
				clauses = append(clauses, clause{cases, answer})
			}
		case *ast.ReturnStmt:
			answer, ok := returned([]ast.Stmt{s})
			if !ok || i != len(fd.Body.List)-1 || otherwise != nil {
				return nil, refused
			}
			otherwise = &answer
		default:
			return nil, refused
		}
	}
	if otherwise == nil {
		return nil, refused
	}
	return func(value string) bool {
		for _, c := range clauses {
			if slices.Contains(c.cases, value) {
				return c.answer
			}
		}
		return *otherwise
	}, nil
}

// walkRoute is each function a route reaches from roots, its handler, the functions its
// declaration gives the route layers (routeColumnRoots, flows.attribute) or the route layers: each
// successor (flows.successors) of one it reaches, but a function of another module
// (routegraph.Walkable). It enters another route's handler as any function, so that handler's
// reads are held on this route too, an over-read where the route names it and never runs it.
func walkRoute(roots []*ssa.Function, successors func(*ssa.Function) []*ssa.Function) []*ssa.Function {
	seen := map[*ssa.Function]bool{}
	var order []*ssa.Function
	for _, r := range roots {
		if !seen[r] {
			seen[r] = true
			order = append(order, r)
		}
	}
	for i := 0; i < len(order); i++ {
		for _, next := range successors(order[i]) {
			if !seen[next] && routegraph.Walkable(next) {
				seen[next] = true
				order = append(order, next)
			}
		}
	}
	return order
}

// servedMuxes is each field of muxes (routeMuxes) a function of reached reads (readsField), by the
// fields' names: a route whose walk is reached serves its routes through a mux of their layers.
func servedMuxes(reached []*ssa.Function, muxes map[*types.Var][]string) []*types.Var {
	var out []*types.Var
	for _, field := range slices.SortedFunc(maps.Keys(muxes), func(a, b *types.Var) int { return strings.Compare(a.Name(), b.Name()) }) {
		if readsField(reached, field) {
			out = append(out, field)
		}
	}
	return out
}

// routeReads is each route's sites ("<method> <path>", at each path it is mounted at), those
// sitesOf gives the functions its walk (reach) reaches from its handler and from the functions its
// declaration names beside it (extra, by route), the routes each serves through each mux field its
// walk reads (servedMuxes), and each walk it made, the functions it reached, once for the routes
// whose roots are the same. A field of muxes no route reads serves no route where each function of
// program that reads it uses the mux only to serve a request (servesOnly): only code outside every
// route's walk then serves the mux's routes, and it hands the mux to no route; outside names each
// such field and the functions that read it. It fails naming a route of extra no route is, a field
// of muxes no function of program reads, whose readers the census cannot see, and a field no route
// reads that a function uses otherwise, since a route can then serve the mux through what that
// function hands on.
func routeReads(routes []routegraph.Route, extra map[string][]*ssa.Function, muxes map[*types.Var][]string, program []*ssa.Function, reach func([]*ssa.Function) []*ssa.Function, sitesOf func([]*ssa.Function) []int) (map[string][]int, map[string][]string, []string, [][]*ssa.Function, error) {
	sites := map[string][]int{}
	members := map[string][]string{}
	read := map[*types.Var]bool{}
	type walked struct {
		ids    []int
		served []*types.Var
	}
	byRoots := map[string]walked{}
	var walks [][]*ssa.Function
	for _, r := range routes {
		for _, p := range r.FullPatterns() {
			name := r.Method + " " + p
			roots := append(slices.Clone(r.Roots), extra[name]...)
			var key strings.Builder
			for _, fn := range roots {
				fmt.Fprintf(&key, "%p ", fn)
			}
			w, ok := byRoots[key.String()]
			if !ok {
				reached := reach(roots)
				walks = append(walks, reached)
				w = walked{sitesOf(reached), servedMuxes(reached, muxes)}
				byRoots[key.String()] = w
			}
			sites[name] = w.ids
			for _, field := range w.served {
				read[field] = true
				members[name] = append(members[name], muxes[field]...)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(extra)) {
		if _, ok := sites[name]; !ok {
			return nil, nil, nil, nil, fmt.Errorf("a declaration names the functions of %s, but no route the census holds is %s", name, name)
		}
	}
	var unread, outside, handed []string
	for _, field := range slices.SortedFunc(maps.Keys(muxes), func(a, b *types.Var) int { return strings.Compare(a.Name(), b.Name()) }) {
		if read[field] {
			continue
		}
		var by []string
		for _, fn := range program {
			if !readsField([]*ssa.Function{fn}, field) {
				continue
			}
			by = append(by, fn.String())
			if !servesOnly(fn, field) {
				handed = append(handed, field.Name()+" (by "+fn.String()+")")
			}
		}
		if len(by) == 0 {
			unread = append(unread, field.Name())
			continue
		}
		slices.Sort(by)
		outside = append(outside, field.Name()+" (read by "+strings.Join(by, ", ")+")")
	}
	if len(unread) > 0 {
		return nil, nil, nil, nil, fmt.Errorf("no function the census holds reads the server's %s, which holds a mux of routes (routeMuxes), so the census cannot tell which routes serve them", strings.Join(unread, ", "))
	}
	if len(handed) > 0 {
		slices.Sort(handed)
		return nil, nil, nil, nil, fmt.Errorf("no route reads the server's mux of routes %s, but a function outside every route's walk uses it other than to serve a request with it (servesOnly), so a route can serve its routes through what that function hands on, and the census cannot tell which", strings.Join(handed, ", "))
	}
	return sites, members, outside, walks, nil
}

// servesOnly reports whether fn uses each value it loads from field, a field of api's server, only
// as the receiver of a call of ServeHTTP, so it serves a request with the mux where it reads it and
// hands the mux on to no other code.
func servesOnly(fn *ssa.Function, field *types.Var) bool {
	receiverOnly := func(v ssa.Value) bool {
		for _, r := range *v.Referrers() {
			if _, debug := r.(*ssa.DebugRef); debug {
				continue
			}
			call, ok := r.(ssa.CallInstruction)
			if !ok {
				return false
			}
			c := call.Common()
			switch {
			case c.IsInvoke() && c.Value == v && c.Method.Name() == "ServeHTTP" && !slices.Contains(c.Args, v):
			case !c.IsInvoke() && c.StaticCallee() != nil && c.StaticCallee().Name() == "ServeHTTP" && c.Signature().Recv() != nil &&
				len(c.Args) > 0 && c.Args[0] == v && !slices.Contains(c.Args[1:], v):
			default:
				return false
			}
		}
		return true
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			switch v := instr.(type) {
			case *ssa.FieldAddr:
				p, ok := v.X.Type().Underlying().(*types.Pointer)
				if !ok {
					continue
				}
				if st, ok := p.Elem().Underlying().(*types.Struct); !ok || st.Field(v.Field) != field {
					continue
				}
				for _, r := range *v.Referrers() {
					switch u := r.(type) {
					case *ssa.Store:
						if u.Addr != v {
							return false
						}
					case *ssa.UnOp:
						if u.Op != token.MUL || !receiverOnly(u) {
							return false
						}
					case *ssa.DebugRef:
					default:
						if !receiverOnly(v) {
							return false
						}
					}
				}
			case *ssa.Field:
				if st, ok := v.X.Type().Underlying().(*types.Struct); ok && st.Field(v.Field) == field && !receiverOnly(v) {
					return false
				}
			}
		}
	}
	return true
}

// routeNameRE is a route's name as a key of a map of api writes it: "<METHOD> <path>".
var routeNameRE = regexp.MustCompile(`^[A-Z]+ /\S*$`)

// declarations is what the route declarations of api give the route layers, for each route
// ("<method> <path>"): the functions its declaration names (roots), those of its columns but its
// handler (given), and the extent of each declaration and table entry with its routes (extents).
type declarations struct {
	roots   map[string][]*ssa.Function
	given   map[string][]*ssa.Function
	extents []extent
}

// extent is the source of one route declaration or table entry, and the routes it declares.
type extent struct {
	start, end token.Pos
	routes     []string
}

// add makes fns roots of route, each once.
func (d *declarations) add(route string, fns []*ssa.Function) {
	for _, fn := range fns {
		if !slices.Contains(d.roots[route], fn) {
			d.roots[route] = append(d.roots[route], fn)
		}
	}
}

// routeColumnRoots is, for each route ("<method> <path>") of held, the functions its declaration
// names in each column (a routeDecl or routeRow literal of a route file, as routegraph.Routes reads
// them), its handler among them, and in an entry of a map literal of api keyed by its name, as the
// keyed tables of /api/v1 are (columnReader). The route layers call these columns, a keyed write's
// replay, reread and refusal among them, so their reads are the route's; what a column holds
// through a value the census does not name here, flows.attribute reads from the program. It fails
// naming each column or entry that holds a function it cannot name, and each entry keyed by a route
// held does not hold.
func routeColumnRoots(prog *ssa.Program, api *packages.Package, held map[string]bool) (*declarations, error) {
	c := newColumnReader(prog, api)
	info := api.TypesInfo
	d := &declarations{roots: map[string][]*ssa.Function{}, given: map[string][]*ssa.Function{}}
	var failed []string
	read := func(where, column, name string, e ast.Expr) {
		if !holdsFunc(info.TypeOf(e)) {
			return
		}
		fns, unread := c.funcs(e, map[types.Object]bool{})
		for _, u := range unread {
			failed = append(failed, fmt.Sprintf("%s of %s at %s: %s", where, name, api.Fset.Position(u.Pos()), types.ExprString(u)))
		}
		d.add(name, fns)
		if column != "Handler" {
			for _, fn := range fns {
				if !slices.Contains(d.given[name], fn) {
					d.given[name] = append(d.given[name], fn)
				}
			}
		}
	}
	for i, f := range api.Syntax {
		routeFile := strings.HasPrefix(filepath.Base(api.CompiledGoFiles[i]), "route_")
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			named, _ := types.Unalias(info.TypeOf(lit)).(*types.Named)
			_, isMap := info.TypeOf(lit).Underlying().(*types.Map)
			switch {
			case named != nil && (named.Obj().Name() == "routeDecl" || named.Obj().Name() == "routeRow"):
				if !routeFile {
					return true
				}
				var route routegraph.Route
				var columns []*ast.KeyValueExpr
				for _, elt := range lit.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, ok := kv.Key.(*ast.Ident)
					if !ok {
						continue
					}
					switch key.Name {
					case "Method", "Pattern":
						if tv := info.Types[kv.Value]; tv.Value != nil && tv.Value.Kind() == constant.String {
							if key.Name == "Method" {
								route.Method = constant.StringVal(tv.Value)
							} else {
								route.Pattern = constant.StringVal(tv.Value)
							}
						}
					case "Versions":
						if id, ok := kv.Value.(*ast.Ident); ok {
							route.Versions = id.Name
						}
					default:
						columns = append(columns, kv)
					}
				}
				if route.Method == "" || route.Pattern == "" {
					return true
				}
				var names []string
				for _, p := range route.FullPatterns() {
					name := route.Method + " " + p
					if !held[name] {
						failed = append(failed, fmt.Sprintf("%s, declared at %s, a route the census does not hold", name, api.Fset.Position(lit.Pos())))
						continue
					}
					names = append(names, name)
					for _, kv := range columns {
						column := kv.Key.(*ast.Ident).Name
						read("the column "+column, column, name, kv.Value)
					}
				}
				d.extents = append(d.extents, extent{lit.Pos(), lit.End(), names})
			case isMap:
				for _, elt := range lit.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					tv := info.Types[kv.Key]
					if tv.Value == nil || tv.Value.Kind() != constant.String || !routeNameRE.MatchString(constant.StringVal(tv.Value)) || !holdsFunc(info.TypeOf(kv.Value)) {
						continue
					}
					name := constant.StringVal(tv.Value)
					if !held[name] {
						failed = append(failed, fmt.Sprintf("the entry at %s of %s, a route the census does not hold", api.Fset.Position(kv.Pos()), name))
						continue
					}
					read(fmt.Sprintf("the entry at %s", api.Fset.Position(kv.Pos())), "", name, kv.Value)
					d.extents = append(d.extents, extent{kv.Pos(), kv.End(), []string{name}})
				}
			}
			return true
		})
	}
	if len(failed) > 0 {
		return nil, fmt.Errorf("the census cannot name every function a route's declaration or a table keyed by its name gives the route layers to call, so it cannot hold that function's reads on the route: name a function, a method or a function literal there, or a variable given one (routeColumnRoots):\n\t%s", strings.Join(failed, "\n\t"))
	}
	return d, nil
}

// columnReader reads the functions an expression of api names (funcs).
type columnReader struct {
	prog *ssa.Program
	info *types.Info
	// callees is the static callee of each call of api's functions, by its Lparen, a generic
	// function's instance among them.
	callees map[token.Pos]*ssa.Function
	lits    map[*ast.FuncLit]*ssa.Function
	// defs is each value a variable of api is given: its initializer and the right-hand side of
	// each assignment to it alone.
	defs map[types.Object][]ast.Expr
}

func newColumnReader(prog *ssa.Program, api *packages.Package) *columnReader {
	c := &columnReader{prog: prog, info: api.TypesInfo, callees: map[token.Pos]*ssa.Function{}, lits: map[*ast.FuncLit]*ssa.Function{}, defs: map[types.Object][]ast.Expr{}}
	seen := map[*ssa.Function]bool{}
	var visit func(fn *ssa.Function)
	visit = func(fn *ssa.Function) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		if lit, ok := fn.Syntax().(*ast.FuncLit); ok {
			c.lits[lit] = fn
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				if call, ok := instr.(ssa.CallInstruction); ok {
					if callee := call.Common().StaticCallee(); callee != nil {
						c.callees[call.Common().Pos()] = callee
					}
				}
			}
		}
		for _, anon := range fn.AnonFuncs {
			visit(anon)
		}
	}
	if pkg := prog.Package(api.Types); pkg != nil {
		for _, name := range slices.Sorted(maps.Keys(pkg.Members)) {
			switch m := pkg.Members[name].(type) {
			case *ssa.Function:
				visit(m)
			case *ssa.Type:
				if named, ok := m.Type().(*types.Named); ok && named.TypeParams().Len() > 0 {
					continue
				}
				for _, t := range []types.Type{m.Type(), types.NewPointer(m.Type())} {
					set := prog.MethodSets.MethodSet(t)
					for i := range set.Len() {
						visit(prog.MethodValue(set.At(i)))
					}
				}
			}
		}
	}
	for _, f := range api.Syntax {
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.AssignStmt:
				if len(v.Lhs) == len(v.Rhs) {
					for i, lhs := range v.Lhs {
						if id, ok := lhs.(*ast.Ident); ok {
							if obj := c.info.ObjectOf(id); obj != nil {
								c.defs[obj] = append(c.defs[obj], v.Rhs[i])
							}
						}
					}
				}
			case *ast.ValueSpec:
				if len(v.Values) == len(v.Names) {
					for i, name := range v.Names {
						if obj := c.info.Defs[name]; obj != nil {
							c.defs[obj] = append(c.defs[obj], v.Values[i])
						}
					}
				}
			}
			return true
		})
	}
	return c
}

// funcs is each function e names: a function or a method, as a value or a method expression; a
// function literal; the function a call calls (callees), with those its arguments that hold a
// function name; those the elements of a composite literal that hold a function name; and a
// variable's, through each value it is given. nil names none. unread is each part of e that holds
// a function the census cannot name: a field, a parameter, a call of a function value.
func (c *columnReader) funcs(e ast.Expr, following map[types.Object]bool) (out []*ssa.Function, unread []ast.Expr) {
	join := func(fns []*ssa.Function, u []ast.Expr) {
		out = append(out, fns...)
		unread = append(unread, u...)
	}
	switch v := e.(type) {
	case *ast.ParenExpr:
		return c.funcs(v.X, following)
	case *ast.FuncLit:
		if fn := c.lits[v]; fn != nil {
			return []*ssa.Function{fn}, nil
		}
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return c.funcs(v.X, following)
		}
	case *ast.CompositeLit:
		for _, elt := range v.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				elt = kv.Value
			}
			if holdsFunc(c.info.TypeOf(elt)) {
				join(c.funcs(elt, following))
			}
		}
		return out, unread
	case *ast.CallExpr:
		if c.info.Types[v.Fun].IsType() && len(v.Args) == 1 {
			return c.funcs(v.Args[0], following)
		}
		callee := c.callees[v.Lparen]
		if callee == nil {
			break
		}
		out = append(out, callee)
		for _, arg := range v.Args {
			if holdsFunc(c.info.TypeOf(arg)) {
				join(c.funcs(arg, following))
			}
		}
		return out, unread
	case *ast.SelectorExpr:
		if sel := c.info.Selections[v]; sel != nil {
			if sel.Kind() == types.FieldVal {
				break
			}
			if fn := c.prog.FuncValue(sel.Obj().(*types.Func)); fn != nil {
				return []*ssa.Function{fn}, nil
			}
			break
		}
		return c.object(v, c.info.Uses[v.Sel], following)
	case *ast.Ident:
		return c.object(v, c.info.Uses[v], following)
	}
	return nil, []ast.Expr{e}
}

// object is the functions obj, the object e names, names: a function, or a variable through each
// value it is given (funcs); nil names none.
func (c *columnReader) object(e ast.Expr, obj types.Object, following map[types.Object]bool) (out []*ssa.Function, unread []ast.Expr) {
	switch o := obj.(type) {
	case *types.Nil:
		return nil, nil
	case *types.Func:
		if fn := c.prog.FuncValue(o); fn != nil {
			return []*ssa.Function{fn}, nil
		}
	case *types.Var:
		if following[o] {
			return nil, nil
		}
		values := c.defs[o]
		if len(values) == 0 {
			break
		}
		following[o] = true
		for _, value := range values {
			fns, u := c.funcs(value, following)
			out = append(out, fns...)
			unread = append(unread, u...)
		}
		return out, unread
	}
	return nil, []ast.Expr{e}
}

// holdsFunc reports whether a value of t holds a function: t is a function type, or a struct,
// array, slice or map type one of whose fields, elements or keys holds one. A pointer or an
// interface refers to a value elsewhere, which columnReader does not follow: flows.attribute reads
// what a declaration stores through one.
func holdsFunc(t types.Type) bool {
	return holdsFuncIn(t, map[types.Type]bool{})
}

func holdsFuncIn(t types.Type, seen map[types.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	switch u := t.Underlying().(type) {
	case *types.Signature:
		return true
	case *types.Struct:
		for i := range u.NumFields() {
			if holdsFuncIn(u.Field(i).Type(), seen) {
				return true
			}
		}
	case *types.Slice:
		return holdsFuncIn(u.Elem(), seen)
	case *types.Array:
		return holdsFuncIn(u.Elem(), seen)
	case *types.Map:
		return holdsFuncIn(u.Key(), seen) || holdsFuncIn(u.Elem(), seen)
	}
	return false
}

// handsFunc reports whether a value of t can hand code of another module a function: t carries
// one (carriesFunc), an interface value among them, or t is a pointer to, or a slice, array,
// channel, map or struct of, values that can.
func handsFunc(t types.Type) bool {
	return handsFuncIn(t, map[types.Type]bool{})
}

func handsFuncIn(t types.Type, seen map[types.Type]bool) bool {
	if carriesFunc(t) {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return handsFuncIn(u.Elem(), seen)
	case *types.Slice:
		return handsFuncIn(u.Elem(), seen)
	case *types.Array:
		return handsFuncIn(u.Elem(), seen)
	case *types.Chan:
		return handsFuncIn(u.Elem(), seen)
	case *types.Map:
		return handsFuncIn(u.Key(), seen) || handsFuncIn(u.Elem(), seen)
	case *types.Struct:
		for i := range u.NumFields() {
			if handsFuncIn(u.Field(i).Type(), seen) {
				return true
			}
		}
	}
	return false
}

// flows is where each function value of the program comes from, so that the walk enters every
// function a call can run where the call names none (callees): the writers of each struct field,
// element type, global and local variable that holds a function or an interface value, a store
// through a pointer parameter at each address its function's calls pass among them, and the
// module types each interface method can run on. A writer inside a route's declaration gives its
// routes alone (attribute, perRoute). With complete, prog holds the server's whole program, its
// main package and every package that one imports, built with the tags the harness builds the
// server with, so a field, element type or global no code of prog writes is nil wherever the
// program runs, as a hook only a test sets is; a store through an address the census cannot place
// in a slot (unplaced) fails each read of a slot of its type instead.
type flows struct {
	prog     *ssa.Program
	complete bool
	position func(token.Pos) string
	writers  []writer
	bySlot   map[string][]int
	byMethod map[string][]types.Type
	impls    map[string][]*ssa.Function
	perRoute map[ssa.Instruction]bool
	// calls, closures, asValue, dynamic, ranges, stdlib, thirdlib and boxed are where a function's
	// parameters and free variables come from: each call that names it (StaticCallee), each
	// MakeClosure of it, whether the program also uses it as a value, each call through a value by
	// its signature (signatureKey), each sync.Map Range it is handed to, each call of the standard
	// library it is handed to (the call of a standard-library function, or the call that gave the
	// function value it is handed to), each call of a third-party package it is handed to (handOn),
	// and each value of a function type with methods the program converts to an interface, by its
	// type, a receiver an invoke passes, foreignBoxed naming those of another module's types in
	// order; invokes is every interface method call, and invokers each one a method runs for.
	calls        map[*ssa.Function][]*ssa.CallCommon
	closures     map[*ssa.Function][]*ssa.MakeClosure
	asValue      map[*ssa.Function]bool
	dynamic      map[string][]*ssa.CallCommon
	ranges       map[*ssa.Function][]*ssa.CallCommon
	stdlib       map[*ssa.Function][]*ssa.CallCommon
	thirdlib     map[*ssa.Function][]thirdCall
	boxed        map[string][]ssa.Value
	foreignBoxed []string
	// handed is, for each third-party package (thirdParty), each value that can carry a function
	// (handsFunc), or whose methods its code can call, the program hands it: an argument of a call
	// of its function, of a function it returns or of an invoke of its interface, a receiver among
	// them, or a value stored into a field of its type, whose type's slots hold what the program
	// stores into it. global is those it hands the package's own state, not a value's: an argument
	// of a call of a function that is no method, of a function such a call returns, and a value
	// stored into a field of a global of the package; held is, for each interface the package
	// declares, the arguments of the program's invokes of it. exchanged is each type of the values
	// that can carry a function that a function of the package that is no method takes or gives
	// (fillers).
	handed    map[string][]handedValue
	global    map[string][]handedValue
	held      map[string][]handedValue
	exchanged map[string][]types.Type
	filled    map[string][]string
	// standard is each call of a standard-library function that hands it a function, third each
	// call of a third-party package that hands it one, and through each call through a value that
	// hands it a value that can carry one (handOn).
	standard []*ssa.CallCommon
	third    []*ssa.CallCommon
	through  []*ssa.CallCommon
	invokes  []*ssa.CallCommon
	invokers map[*ssa.Function][]*ssa.CallCommon
	unplaced []unplacedStore
	// memo is each value's resolution; active the depth of each one still resolving, partial what
	// it has resolved so far, and lowest the least depth of an active resolution one has read since
	// it began (resolve).
	memo    map[resolveKey]valueFuncs
	active  map[resolveKey]int
	partial map[resolveKey]valueFuncs
	depth   int
	lowest  int
	// unresolved is each call site the walk met whose functions the census cannot account for,
	// with why.
	unresolved map[string][]string
	// functions is each module function of prog the index visits, every function a walk can reach.
	functions []*ssa.Function
}

// resolveKey is one resolution: of v, leaving out the writers that give their routes alone (skip),
// as a value a store writes (stored), without what a closure's bindings can be (bare), or as what
// a value handed to a third-party package can carry (inside); or, where global is set, of each
// function the program hands the third-party package global's own state (globalFuncs).
type resolveKey struct {
	v                          ssa.Value
	skip, stored, bare, inside bool
	global                     string
}

// thirdCall is a call of a third-party package's code a function is handed to: the call, the
// package, and whether the call is of a function that is no method (thirdPartyCall).
type thirdCall struct {
	call   *ssa.CallCommon
	pkg    string
	global bool
}

// unplacedStore is a store the census cannot place in a slot: of a value of typ through an address,
// or into a sync/atomic or sync.Map value (holder, its slot's prefix).
type unplacedStore struct {
	at     string
	typ    types.Type
	holder string
}

// writer is one instruction that stores value into slot.
type writer struct {
	slot  string
	instr ssa.Instruction
	value ssa.Value
}

// handedValue is a value the program hands a third-party package, and where; methods is set where
// the package's code can call the value's methods, as a type parameter's constraint names them.
type handedValue struct {
	v       ssa.Value
	at      token.Pos
	methods bool
}

// valueFuncs is the functions a value can be, why the census cannot name the rest, and each call
// of another module's function, one with no body, whose result it can be (made).
type valueFuncs struct {
	fns  []*ssa.Function
	why  []string
	made []madeCall
}

// madeCall is a call of a function with no body, and that function.
type madeCall struct {
	call   *ssa.CallCommon
	callee *ssa.Function
}

// newFlows indexes every function of the module in prog: each package member, each method of a
// module type and of each instance of a generic one that the program converts to an interface, and
// each function one of them calls, names or declares. A store through an address other than a
// field, an element, a global or a local variable is placed once every writer is indexed (placed),
// and so is each function another module's code is handed through a value (handOn).
func newFlows(prog *ssa.Program, complete bool, position func(token.Pos) string) *flows {
	f := &flows{
		prog: prog, complete: complete, position: position, bySlot: map[string][]int{}, byMethod: map[string][]types.Type{},
		impls: map[string][]*ssa.Function{}, perRoute: map[ssa.Instruction]bool{},
		calls: map[*ssa.Function][]*ssa.CallCommon{}, closures: map[*ssa.Function][]*ssa.MakeClosure{},
		asValue: map[*ssa.Function]bool{}, dynamic: map[string][]*ssa.CallCommon{}, ranges: map[*ssa.Function][]*ssa.CallCommon{},
		stdlib: map[*ssa.Function][]*ssa.CallCommon{}, thirdlib: map[*ssa.Function][]thirdCall{}, boxed: map[string][]ssa.Value{},
		handed: map[string][]handedValue{}, global: map[string][]handedValue{}, held: map[string][]handedValue{},
		exchanged: map[string][]types.Type{}, filled: map[string][]string{},
		invokers: map[*ssa.Function][]*ssa.CallCommon{},
		memo:     map[resolveKey]valueFuncs{}, active: map[resolveKey]int{}, partial: map[resolveKey]valueFuncs{},
		lowest: math.MaxInt, unresolved: map[string][]string{},
	}
	program := serverPackages(prog, complete)
	inModule := func(t types.Type) bool {
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		named, ok := types.Unalias(t).(*types.Named)
		if !ok || named.Obj().Pkg() == nil || !strings.HasPrefix(named.Obj().Pkg().Path(), routegraph.ModulePath) ||
			program != nil && !program[named.Obj().Pkg().Path()] {
			return false
		}
		_, iface := named.Underlying().(*types.Interface)
		return !iface
	}
	var pkgs []*ssa.Package
	for _, p := range prog.AllPackages() {
		if strings.HasPrefix(p.Pkg.Path(), routegraph.ModulePath) && (program == nil || program[p.Pkg.Path()]) {
			pkgs = append(pkgs, p)
		}
	}
	slices.SortFunc(pkgs, func(a, b *ssa.Package) int { return strings.Compare(a.Pkg.Path(), b.Pkg.Path()) })
	var typs []types.Type
	var queue []*ssa.Function
	seen := map[*ssa.Function]bool{}
	visit := func(fn *ssa.Function) {
		if fn != nil && !seen[fn] && routegraph.Walkable(fn) {
			seen[fn] = true
			queue = append(queue, fn)
		}
	}
	for _, p := range pkgs {
		for _, name := range slices.Sorted(maps.Keys(p.Members)) {
			switch m := p.Members[name].(type) {
			case *ssa.Function:
				visit(m)
			case *ssa.Type:
				if named, ok := m.Type().(*types.Named); ok && named.TypeParams().Len() == 0 && inModule(named) {
					typs = append(typs, named, types.NewPointer(named))
				}
			}
		}
	}
	runtime := prog.RuntimeTypes()
	slices.SortFunc(runtime, func(a, b types.Type) int { return strings.Compare(types.TypeString(a, nil), types.TypeString(b, nil)) })
	for _, t := range runtime {
		if inModule(t) && !slices.ContainsFunc(typs, func(u types.Type) bool { return types.Identical(t, u) }) {
			typs = append(typs, t)
		}
	}
	for _, t := range typs {
		set := prog.MethodSets.MethodSet(t)
		for i := range set.Len() {
			f.byMethod[set.At(i).Obj().Name()] = append(f.byMethod[set.At(i).Obj().Name()], t)
			visit(prog.MethodValue(set.At(i)))
		}
	}
	var through []*ssa.Store
	var held, contexts []ssa.CallInstruction
	for i := 0; i < len(queue); i++ {
		fn := queue[i]
		for _, anon := range fn.AnonFuncs {
			visit(anon)
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				f.uses(instr, visit)
				switch v := instr.(type) {
				case *ssa.Store:
					if writable(v.Val) && !simpleAddress(v.Addr) {
						through = append(through, v)
						continue
					}
				case ssa.CallInstruction:
					if value, _ := heldStore(v.Common()); value != nil && carriesFunc(value.Type()) {
						held = append(held, v)
					} else if c := v.Common(); len(c.Args) == 3 && isFunc(c.StaticCallee(), "context", "WithValue") {
						contexts = append(contexts, v)
					}
				}
				f.index(instr)
			}
		}
	}
	for _, store := range through {
		slots, ok := f.placed(store.Addr, map[ssa.Value]bool{})
		if !ok {
			f.unplaced = append(f.unplaced, unplacedStore{at: position(store.Pos()), typ: store.Val.Type()})
		}
		for _, slot := range slots {
			f.add(slot, store, store.Val)
		}
	}
	for _, call := range held {
		value, holder := heldStore(call.Common())
		slots, ok := f.heldSlots(holder, call.Common())
		if !ok {
			f.unplaced = append(f.unplaced, unplacedStore{at: position(call.Pos()), holder: holder})
		}
		for _, slot := range slots {
			f.add(slot, call, value)
		}
	}
	for _, call := range contexts {
		keys, ok := f.contextKeys(call.Common().Args[1])
		if !ok {
			f.unplaced = append(f.unplaced, unplacedStore{at: position(call.Pos()), holder: "context"})
		}
		for _, key := range keys {
			f.add(key, call, call.Common().Args[2])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(f.boxed)) {
		if !declaredInModule(f.boxed[key][0].Type()) {
			f.foreignBoxed = append(f.foreignBoxed, key)
		}
	}
	f.functions = queue
	f.handOn()
	return f
}

// handOn records each function another module's code is handed, once every writer is indexed: for
// each call of a standard-library function (standard) or of a third-party package's code (third),
// each function of the argument's type an argument can be; for each call through a value a call of
// another module's function of the value's type gave (through), each function of the argument's
// type an argument can be, and, where that function is a third-party package's, each value an
// argument is, as one handed to the package, and to its own state where that function is no
// method. What it records widens what the census resolves, so it records again, from no
// resolution, until nothing grows, and the walk resolves afresh.
func (f *flows) handOn() {
	for grew := true; grew; {
		grew = false
		f.memo = map[resolveKey]valueFuncs{}
		passTo := func(arg ssa.Value, record func(*ssa.Function) bool) {
			sig, ok := pointee(arg.Type()).Underlying().(*types.Signature)
			if !ok {
				return
			}
			for _, fn := range f.resolution(resolveKey{v: arg, stored: true, bare: true}).fns {
				if types.Identical(fn.Signature, sig) && record(fn) {
					grew = true
				}
			}
		}
		standard := func(c *ssa.CallCommon) func(*ssa.Function) bool {
			return func(fn *ssa.Function) bool {
				if slices.Contains(f.stdlib[fn], c) {
					return false
				}
				f.stdlib[fn] = append(f.stdlib[fn], c)
				return true
			}
		}
		third := func(tc thirdCall) func(*ssa.Function) bool {
			return func(fn *ssa.Function) bool {
				if slices.Contains(f.thirdlib[fn], tc) {
					return false
				}
				f.thirdlib[fn] = append(f.thirdlib[fn], tc)
				return true
			}
		}
		hand := func(to map[string][]handedValue, pkg string, h handedValue) {
			if !slices.Contains(to[pkg], h) {
				to[pkg] = append(to[pkg], h)
				grew = true
			}
		}
		for _, c := range f.standard {
			for _, arg := range c.Args {
				passTo(arg, standard(c))
			}
		}
		for _, c := range f.third {
			pkg, global := thirdPartyCall(c)
			for _, arg := range c.Args {
				passTo(arg, third(thirdCall{c, pkg, global}))
			}
		}
		for _, c := range f.through {
			for _, m := range f.resolution(resolveKey{v: c.Value, stored: true}).made {
				if !gives(m.call, c.Value.Type()) {
					continue
				}
				pkg, global := thirdPartyCall(m.call)
				for _, arg := range c.Args {
					switch {
					case pkg != "":
						passTo(arg, third(thirdCall{c, pkg, global}))
						if h := (handedValue{v: arg, at: c.Pos()}); handsFunc(arg.Type()) {
							hand(f.handed, pkg, h)
							if global {
								hand(f.global, pkg, h)
							}
						}
					case inStandardLibrary(m.callee):
						passTo(arg, standard(m.call))
					}
				}
			}
		}
	}
	f.memo = map[resolveKey]valueFuncs{}
}

// gives reports whether a result of the call c is of a function type with t's underlying type,
// so that a value of type t can be what c returns.
func gives(c *ssa.CallCommon, t types.Type) bool {
	results := c.Signature().Results()
	for i := range results.Len() {
		if types.Identical(results.At(i).Type().Underlying(), t.Underlying()) {
			return true
		}
	}
	return false
}

// serverPackages is, where complete and prog holds the Dispatch command (serverPath), the path of
// that package and of each package it imports, and they in turn: the server's program, outside
// which no code runs in it, so no other package's type is a value it holds; nil, every package,
// where prog does not hold the command.
func serverPackages(prog *ssa.Program, complete bool) map[string]bool {
	main := prog.ImportedPackage(serverPath)
	if !complete || main == nil {
		return nil
	}
	out := map[string]bool{}
	var add func(*types.Package)
	add = func(p *types.Package) {
		if !out[p.Path()] {
			out[p.Path()] = true
			for _, q := range p.Imports() {
				add(q)
			}
		}
	}
	add(main.Pkg)
	return out
}

// uses records where instr uses each function it calls or names, and visits each: a call that
// names it, a MakeClosure of it, a sync.Map Range it is handed to, and any other use as a value;
// each call through a value, each call of the standard library or of a third-party package that
// hands it a function, each value of a function type with methods it converts to an interface,
// and each value it hands a third-party package that can carry a function (handsFunc) or whose
// methods the package's code can call (constrained): an argument of a call of its function or of
// an invoke of its interface, or a value stored into a field of its type; the package's own state
// among them where the function is no method or the field is a global's (global), and the
// interface's where it is an invoke (held); and the types of the values a function of such a
// package that is no method takes or gives (exchange).
func (f *flows) uses(instr ssa.Instruction, visit func(*ssa.Function)) {
	hand := func(pkg string, at token.Pos, callee *ssa.Function, to []map[string][]handedValue, key string, vs ...ssa.Value) {
		if pkg == "" {
			return
		}
		for i, v := range vs {
			methods := callee != nil && constrained(callee, i) && declaredInModule(pointee(v.Type()))
			if handsFunc(v.Type()) || methods {
				f.handed[pkg] = append(f.handed[pkg], handedValue{v, at, methods})
				for _, m := range to {
					m[key] = append(m[key], handedValue{v, at, methods})
				}
			}
		}
	}
	passing := func(args []ssa.Value, can func(types.Type) bool) bool {
		return slices.ContainsFunc(args, func(arg ssa.Value) bool { return can(arg.Type()) })
	}
	call, isCall := instr.(ssa.CallInstruction)
	if isCall {
		c := call.Common()
		_, builtin := c.Value.(*ssa.Builtin)
		switch callee := c.StaticCallee(); {
		case callee != nil:
			visit(callee)
			f.calls[callee] = append(f.calls[callee], c)
			if callee.Blocks == nil {
				pkg, global := thirdPartyCall(c)
				var to []map[string][]handedValue
				if global {
					to = append(to, f.global)
					f.exchange(pkg, callee.Signature)
				}
				hand(pkg, c.Pos(), callee, to, pkg, c.Args...)
				if holder, _ := heldMethod(c); holder == "" && inStandardLibrary(callee) && passing(c.Args, passes) {
					f.standard = append(f.standard, c)
				}
				if pkg != "" && passing(c.Args, passes) {
					f.third = append(f.third, c)
				}
			}
		case c.IsInvoke():
			f.invokes = append(f.invokes, c)
			if pkg, _ := thirdPartyCall(c); pkg != "" {
				hand(pkg, c.Pos(), nil, []map[string][]handedValue{f.held}, types.TypeString(c.Value.Type(), nil), c.Args...)
				if passing(c.Args, passes) {
					f.third = append(f.third, c)
				}
			}
		case !builtin:
			key := signatureKey(c.Signature())
			f.dynamic[key] = append(f.dynamic[key], c)
			if passing(c.Args, handsFunc) {
				f.through = append(f.through, c)
			}
		}
	}
	switch v := instr.(type) {
	case *ssa.MakeInterface:
		if passes(v.X.Type()) {
			key := types.TypeString(v.X.Type(), nil)
			f.boxed[key] = append(f.boxed[key], v.X)
		}
	case *ssa.Store:
		if a, ok := v.Addr.(*ssa.FieldAddr); ok {
			if named, ok := types.Unalias(pointee(a.X.Type())).(*types.Named); ok && named.Obj().Pkg() != nil {
				pkg := thirdPartyPath(named.Obj().Pkg().Path())
				var to []map[string][]handedValue
				if _, global := a.X.(*ssa.Global); global {
					to = append(to, f.global)
				}
				hand(pkg, v.Pos(), nil, to, pkg, v.Val)
			}
		}
	}
	for _, op := range instr.Operands(nil) {
		if op == nil {
			continue
		}
		g, ok := (*op).(*ssa.Function)
		if !ok {
			continue
		}
		visit(g)
		mc, isClosure := instr.(*ssa.MakeClosure)
		switch {
		case isCall && op == &call.Common().Value:
		case isCall && rangeArgument(call.Common(), op):
			f.ranges[g] = append(f.ranges[g], call.Common())
		case isClosure && op == &mc.Fn:
			f.closures[g] = append(f.closures[g], mc)
			for _, r := range *mc.Referrers() {
				if _, ok := r.(*ssa.DebugRef); ok {
					continue
				}
				if c, ok := r.(ssa.CallInstruction); ok {
					if c := c.Common(); c.Value == mc {
						continue
					} else if len(c.Args) == 2 && c.Args[1] == mc && rangeArgument(c, &c.Args[1]) {
						f.ranges[g] = append(f.ranges[g], c)
						continue
					}
				}
				f.asValue[g] = true
			}
		default:
			f.asValue[g] = true
		}
	}
}

// rangeArgument reports whether op is the function c hands a sync.Map's Range.
func rangeArgument(c *ssa.CallCommon, op *ssa.Value) bool {
	holder, name := heldMethod(c)
	return holder == "syncmap" && name == "Range" && len(c.Args) == 2 && op == &c.Args[1]
}

// constrained reports whether argument i of a call of fn is of a type parameter of the generic
// function fn instantiates whose constraint names methods, which fn's code can call on the value.
func constrained(fn *ssa.Function, i int) bool {
	o := fn.Origin()
	if o == nil {
		return false
	}
	if o.Signature.Recv() != nil {
		i--
	}
	if i < 0 || i >= o.Signature.Params().Len() {
		return false
	}
	tp, ok := o.Signature.Params().At(i).Type().(*types.TypeParam)
	if !ok {
		return false
	}
	iface, ok := tp.Constraint().Underlying().(*types.Interface)
	return ok && iface.NumMethods() > 0
}

// exchange records the type of each parameter and result of sig, a function of the third-party
// package pkg the program calls, whose values can carry a function (fillers).
func (f *flows) exchange(pkg string, sig *types.Signature) {
	if pkg == "" {
		return
	}
	for _, tuple := range []*types.Tuple{sig.Params(), sig.Results()} {
		for i := range tuple.Len() {
			t := tuple.At(i).Type()
			if handsFunc(t) && !slices.ContainsFunc(f.exchanged[pkg], func(u types.Type) bool { return types.Identical(t, u) }) {
				f.exchanged[pkg] = append(f.exchanged[pkg], t)
			}
		}
	}
}

// fillers is each third-party package the program exchanges a value with whose type holds a list
// of elements of type elem (holdsElems): that package's code can fill such a list with what the
// program hands it.
func (f *flows) fillers(elem types.Type) []string {
	key := types.TypeString(elem, nil)
	if out, ok := f.filled[key]; ok {
		return out
	}
	var out []string
	for _, pkg := range slices.Sorted(maps.Keys(f.exchanged)) {
		if slices.ContainsFunc(f.exchanged[pkg], func(t types.Type) bool { return holdsElems(t, elem, map[types.Type]bool{}) }) {
			out = append(out, pkg)
		}
	}
	f.filled[key] = out
	return out
}

// holdsElems reports whether a value of t holds a map, slice, array or channel of elements of type
// elem: t is one, or a pointer to, a list of, or a struct with an exported field that holds, one.
func holdsElems(t, elem types.Type, seen map[types.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return holdsElems(u.Elem(), elem, seen)
	case *types.Slice, *types.Array, *types.Map, *types.Chan:
		e := elemType(t)
		return types.Identical(e, elem) || holdsElems(e, elem, seen)
	case *types.Struct:
		for i := range u.NumFields() {
			if u.Field(i).Exported() && holdsElems(u.Field(i).Type(), elem, seen) {
				return true
			}
		}
	}
	return false
}

// simpleAddress reports whether a is a field, an element, a global or a local variable, which
// index places in a slot at once.
func simpleAddress(a ssa.Value) bool {
	switch a.(type) {
	case *ssa.FieldAddr, *ssa.IndexAddr, *ssa.Global, *ssa.Alloc:
		return true
	}
	return false
}

// placed is each slot the address a can name: a field, an element, a global or a local variable,
// each one an edge of a phi names, each one the program's calls pass for a parameter (arguments),
// each one a closure binds for a free variable, and each one a pointer a load reads is stored as
// (writers); ok is false where some address is one the census cannot place.
func (f *flows) placed(a ssa.Value, seen map[ssa.Value]bool) (slots []string, ok bool) {
	if seen[a] {
		return nil, true
	}
	seen[a] = true
	more := func(as ...ssa.Value) {
		for _, a := range as {
			s, placed := f.placed(a, seen)
			slots, ok = append(slots, s...), ok && placed
		}
	}
	switch a := a.(type) {
	case *ssa.FieldAddr:
		return []string{fieldSlot(pointee(a.X.Type()), a.Field)}, true
	case *ssa.IndexAddr:
		slot := elemSlot(a.X.Type())
		return []string{slot}, slot != ""
	case *ssa.Global:
		return []string{globalSlot(a)}, true
	case *ssa.Alloc:
		return []string{allocSlot(a)}, true
	case *ssa.FreeVar:
		ok = true
		fn := a.Parent()
		i := slices.Index(fn.FreeVars, a)
		for _, mc := range f.closures[fn] {
			more(mc.Bindings[i])
		}
		return slots, ok
	case *ssa.Phi:
		ok = true
		more(a.Edges...)
		return slots, ok
	case *ssa.Parameter:
		ok = true
		more(f.arguments(a)...)
		return slots, ok
	case *ssa.UnOp:
		if a.Op != token.MUL {
			return nil, false
		}
		from, placed := f.placed(a.X, seen)
		ok = placed
		for _, slot := range from {
			for _, i := range f.bySlot[slot] {
				more(f.writers[i].value)
			}
		}
		return slots, ok
	}
	return nil, false
}

// ownElements is each value the program stores into an element of the list v, where v is the
// slice of a local array, as a variadic call's list or a literal is, a nil list, as a variadic
// call's with no argument in the list is, which holds none, or a parameter each call of whose
// function passes such a list (arguments): the array is used for nothing but stores into its
// elements, loads of them and that one slice, and the list itself only for loads of its elements
// and calls that write none (onlyRead), so nothing else can be an element. ok is false for any
// other list, whose elements are read by their type (typed).
func (f *flows) ownElements(v ssa.Value, seen map[ssa.Value]bool) (elems []ssa.Value, ok bool) {
	if seen[v] {
		return nil, true
	}
	seen[v] = true
	switch v := v.(type) {
	case *ssa.Const:
		return nil, true
	case *ssa.Slice:
		arr, isLocal := v.X.(*ssa.Alloc)
		if !isLocal || !f.onlyRead(v, map[ssa.Value]bool{}) {
			return nil, false
		}
		for _, ref := range *arr.Referrers() {
			switch ref := ref.(type) {
			case *ssa.Slice:
				if ref != v {
					return nil, false
				}
			case *ssa.IndexAddr:
				for _, use := range *ref.Referrers() {
					switch use := use.(type) {
					case *ssa.Store:
						if use.Addr != ref {
							return nil, false
						}
						elems = append(elems, use.Val)
					case *ssa.UnOp:
						if use.Op != token.MUL {
							return nil, false
						}
					default:
						return nil, false
					}
				}
			default:
				return nil, false
			}
		}
		return elems, true
	case *ssa.Parameter:
		args := f.arguments(v)
		if len(args) == 0 || !f.onlyRead(v, map[ssa.Value]bool{}) {
			return nil, false
		}
		for _, arg := range args {
			own, ok := f.ownElements(arg, seen)
			if !ok {
				return nil, false
			}
			elems = append(elems, own...)
		}
		return elems, true
	}
	return nil, false
}

// onlyRead reports whether every use of the list v reads its elements and writes none: a load of
// an element, len or cap, a call of another module's code, which holds no module function it was
// not handed, and a call of each module function it can run whose parameter it is passed as is
// itself only read.
func (f *flows) onlyRead(v ssa.Value, seen map[ssa.Value]bool) bool {
	if seen[v] {
		return true
	}
	seen[v] = true
	for _, ref := range *v.Referrers() {
		switch ref := ref.(type) {
		case *ssa.DebugRef:
		case *ssa.IndexAddr:
			for _, use := range *ref.Referrers() {
				if load, ok := use.(*ssa.UnOp); !ok || load.Op != token.MUL {
					return false
				}
			}
		case ssa.CallInstruction:
			c := ref.Common()
			if b, ok := c.Value.(*ssa.Builtin); ok {
				if b.Name() != "len" && b.Name() != "cap" {
					return false
				}
				continue
			}
			callees, why := f.callees(c)
			if len(why) > 0 {
				return false
			}
			for i, arg := range c.Args {
				if arg != v {
					continue
				}
				if c.IsInvoke() {
					i++
				}
				for _, callee := range callees {
					if callee.Blocks != nil && (i >= len(callee.Params) || !f.onlyRead(callee.Params[i], seen)) {
						return false
					}
				}
			}
		default:
			return false
		}
	}
	return true
}

// index records instr as a writer where it stores a function, an interface value, the address of
// a variable that holds one, or the address of a value heldMethod reads (holderAddress) into a
// field, an element, a key of a map, a global or a local variable, a channel's element a send or a
// select's send writes among them. newFlows places the rest once it has indexed these: a store
// through any other address, into a sync/atomic Pointer or Value or a sync.Map, or as a context's
// value (context.WithValue) under its key's type.
func (f *flows) index(instr ssa.Instruction) {
	switch v := instr.(type) {
	case *ssa.Store:
		if !writable(v.Val) {
			return
		}
		switch a := v.Addr.(type) {
		case *ssa.FieldAddr:
			f.add(fieldSlot(pointee(a.X.Type()), a.Field), instr, v.Val)
		case *ssa.IndexAddr:
			if slot := elemSlot(a.X.Type()); slot != "" {
				f.add(slot, instr, v.Val)
			}
		case *ssa.Global:
			f.add(globalSlot(a), instr, v.Val)
		case *ssa.Alloc:
			f.add(allocSlot(a), instr, v.Val)
		}
	case *ssa.MapUpdate:
		if writable(v.Value) {
			f.add(elemSlot(v.Map.Type()), instr, v.Value)
		}
		if writable(v.Key) {
			f.add(keySlot(v.Map.Type()), instr, v.Key)
		}
	case *ssa.Send:
		if writable(v.X) {
			f.add(elemSlot(v.Chan.Type()), instr, v.X)
		}
	case *ssa.Select:
		for _, state := range v.States {
			if state.Dir == types.SendOnly && writable(state.Send) {
				f.add(elemSlot(state.Chan.Type()), instr, state.Send)
			}
		}
	}
}

// writable reports whether a store of v is one index records: v can be a function, an interface
// value, the address of a variable that holds an interface value, or the address of a value
// heldMethod reads.
func writable(v ssa.Value) bool {
	return carriesFunc(v.Type()) || addressOfInterface(v.Type()) || holderAddress(v.Type())
}

// addressOfInterface reports whether t is a pointer to an interface type.
func addressOfInterface(t types.Type) bool {
	_, ok := t.Underlying().(*types.Pointer)
	return ok && types.IsInterface(pointee(t))
}

func (f *flows) add(slot string, instr ssa.Instruction, value ssa.Value) {
	f.bySlot[slot] = append(f.bySlot[slot], len(f.writers))
	f.writers = append(f.writers, writer{slot, instr, value})
}

// heldMethod is the method c calls of a sync/atomic Pointer or Value ("atomic") or of a sync.Map
// ("syncmap"), and its name: what Store, Swap and CompareAndSwap give, and LoadOrStore too, Load
// and Swap return, and LoadOrStore, LoadAndDelete and Range give back; "" for any other call.
func heldMethod(c *ssa.CallCommon) (holder, name string) {
	callee := c.StaticCallee()
	if callee == nil || len(c.Args) == 0 || callee.Signature.Recv() == nil {
		return "", ""
	}
	name = callee.Name()
	if o := callee.Origin(); o != nil {
		name = o.Name()
	}
	if holder = holderOf(pointee(callee.Signature.Recv().Type())); holder == "" {
		return "", ""
	}
	return holder, name
}

// holderOf is "atomic" where t is a sync/atomic Pointer or Value, "syncmap" where it is a
// sync.Map, and "" otherwise.
func holderOf(t types.Type) string {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	switch path, typ := named.Obj().Pkg().Path(), named.Obj().Name(); {
	case path == "sync/atomic" && (typ == "Pointer" || typ == "Value"):
		return "atomic"
	case path == "sync" && typ == "Map":
		return "syncmap"
	}
	return ""
}

// holderAddress reports whether t is a pointer to a value heldMethod reads, which a variable that
// holds it gives a call of one of its methods (heldSlots, placed).
func holderAddress(t types.Type) bool {
	_, ok := t.Underlying().(*types.Pointer)
	return ok && holderOf(pointee(t)) != ""
}

// heldStore is the value c stores into the value whose method it calls (heldMethod), and its
// holder; nil where c stores nothing.
func heldStore(c *ssa.CallCommon) (ssa.Value, string) {
	switch holder, name := heldMethod(c); {
	case holder == "atomic" && (name == "Store" || name == "Swap" || name == "CompareAndSwap"),
		holder == "syncmap" && (name == "Store" || name == "LoadOrStore" || name == "Swap" || name == "CompareAndSwap"):
		return c.Args[len(c.Args)-1], holder
	}
	return nil, ""
}

// heldSlots is the slot of each value whose method c calls (heldMethod) can be, by the field,
// global or variable that holds it (placed), after holder; ok is false where the census cannot
// place one.
func (f *flows) heldSlots(holder string, c *ssa.CallCommon) (slots []string, ok bool) {
	placed, ok := f.placed(c.Args[0], map[ssa.Value]bool{})
	for _, slot := range placed {
		slots = append(slots, holder+" "+slot)
	}
	return slots, ok
}

// isFunc reports whether fn is a function of package pkg named one of names, or an instance of
// one.
func isFunc(fn *ssa.Function, pkg string, names ...string) bool {
	if fn == nil || fn.Signature.Recv() != nil {
		return false
	}
	if o := fn.Origin(); o != nil {
		fn = o
	}
	obj := fn.Object()
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == pkg && slices.Contains(names, obj.Name())
}

// inStandardLibrary reports whether fn is a function of the standard library, whose function
// result runs its own code and calls a module function only where the module handed it one, each
// entered where it was handed: a context's cancel function starts what context.AfterFunc was
// handed, and an iterator (strings.SplitSeq, maps.Keys) calls the body a range over it hands it.
func inStandardLibrary(fn *ssa.Function) bool {
	path := packagePath(fn)
	first, _, _ := strings.Cut(path, "/")
	return path != "" && !strings.Contains(first, ".")
}

// thirdParty is the path of fn's package where it is neither the module's nor the standard
// library's (thirdPartyPath), and "" otherwise. Such a package's code, in a call of its function
// and in a function it returns, runs its own code and what the program hands that package
// (handed).
func thirdParty(fn *ssa.Function) string {
	return thirdPartyPath(packagePath(fn))
}

// thirdPartyPath is path where it is a package neither of the module nor of the standard library,
// and "" otherwise.
func thirdPartyPath(path string) string {
	if first, _, _ := strings.Cut(path, "/"); !strings.Contains(first, ".") || strings.HasPrefix(path, routegraph.ModulePath) {
		return ""
	}
	return path
}

// packagePath is the path of the package that declares fn, or of the function it instantiates.
func packagePath(fn *ssa.Function) string {
	if o := fn.Origin(); o != nil {
		fn = o
	}
	if obj := fn.Object(); obj != nil && obj.Pkg() != nil {
		return obj.Pkg().Path()
	}
	return ""
}

// isContextValue reports whether c invokes a context.Context's Value.
func isContextValue(c *ssa.CallCommon) bool {
	named, ok := types.Unalias(c.Value.Type()).(*types.Named)
	return c.IsInvoke() && c.Method.Name() == "Value" && ok && named.Obj().Pkg() != nil &&
		named.Obj().Pkg().Path() == "context" && named.Obj().Name() == "Context"
}

// contextKeys is the slot of the context values stored under each type key can have: the type of
// a value converted to the interface, through each value the program's calls pass for a parameter
// (arguments) and each edge of a phi; ok is false where the census cannot type one.
func (f *flows) contextKeys(key ssa.Value) (slots []string, ok bool) {
	ok = true
	seen := map[ssa.Value]bool{}
	var walk func(ssa.Value)
	walk = func(key ssa.Value) {
		if seen[key] {
			return
		}
		seen[key] = true
		switch k := key.(type) {
		case *ssa.MakeInterface:
			if slot := "context " + types.TypeString(k.X.Type(), nil); !slices.Contains(slots, slot) {
				slots = append(slots, slot)
			}
		case *ssa.ChangeInterface:
			walk(k.X)
		case *ssa.Phi:
			for _, e := range k.Edges {
				walk(e)
			}
		case *ssa.Parameter:
			for _, arg := range f.arguments(k) {
				walk(arg)
			}
		default:
			ok = false
		}
	}
	walk(key)
	return slots, ok
}

// declaredInModule reports whether t is a type the module declares.
func declaredInModule(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && strings.HasPrefix(named.Obj().Pkg().Path(), routegraph.ModulePath)
}

// arguments is each value the program's calls pass for p: at each call that names p's function,
// at each invoke of an interface method that function implements (invokersOf), the receiver of
// such an invoke being each value of its function type the program converts to an interface
// (boxed), and, where the program also uses the function as a value, at each call through a value
// of its signature (dynamic). Another module's code calls a function only where the module handed
// it one, and passes it what passed reads.
func (f *flows) arguments(p *ssa.Parameter) []ssa.Value {
	fn := p.Parent()
	i := slices.Index(fn.Params, p)
	var args []ssa.Value
	for _, c := range f.calls[fn] {
		if i < len(c.Args) {
			args = append(args, c.Args[i])
		}
	}
	if fn.Signature.Recv() != nil {
		if invokers := f.invokersOf(fn); i > 0 {
			for _, c := range invokers {
				args = append(args, c.Args[i-1])
			}
		} else if len(invokers) > 0 {
			args = append(args, f.boxed[types.TypeString(p.Type(), nil)]...)
		}
	}
	if f.asValue[fn] {
		for _, c := range f.dynamic[signatureKey(fn.Signature)] {
			if i < len(c.Args) {
				args = append(args, c.Args[i])
			}
		}
	}
	return args
}

// isReceiver reports whether p is its method's receiver, which an invoke passes as the value its
// interface holds.
func isReceiver(p *ssa.Parameter) bool {
	fn := p.Parent()
	return fn.Signature.Recv() != nil && len(fn.Params) > 0 && fn.Params[0] == p
}

// signatureKey is a function type's parameter and result types, whatever its parameters' names.
func signatureKey(sig *types.Signature) string {
	var b strings.Builder
	for _, tuple := range []*types.Tuple{sig.Params(), sig.Results()} {
		for i := range tuple.Len() {
			b.WriteString(types.TypeString(tuple.At(i).Type(), nil) + ",")
		}
		b.WriteString(";")
	}
	if sig.Variadic() {
		b.WriteString("...")
	}
	return b.String()
}

// invokersOf is each invoke of an interface method that runs fn (implementations).
func (f *flows) invokersOf(fn *ssa.Function) []*ssa.CallCommon {
	if out, ok := f.invokers[fn]; ok {
		return out
	}
	var out []*ssa.CallCommon
	for _, c := range f.invokes {
		if c.Method.Name() == fn.Name() && slices.Contains(f.implementations(c), fn) {
			out = append(out, c)
		}
	}
	f.invokers[fn] = out
	return out
}

// carriesFunc reports whether a value of t can be a function the program calls: t is a function
// type, a pointer to one, or an interface, which a type assertion can turn back into one.
func carriesFunc(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Signature, *types.Interface:
		return true
	case *types.Pointer:
		_, ok := u.Elem().Underlying().(*types.Signature)
		return ok
	}
	return false
}

func pointee(t types.Type) types.Type {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

func fieldSlot(structType types.Type, field int) string {
	return "field " + types.TypeString(structType, nil) + "#" + strconv.Itoa(field)
}

// elemSlot is the slot of every element of every map, slice, array or channel whose elements are of
// the element type of container.
func elemSlot(container types.Type) string {
	if elem := elemType(container); elem != nil {
		return "elem " + types.TypeString(elem, nil)
	}
	return ""
}

// keySlot is the slot of every key of every map whose keys are of the key type of m.
func keySlot(m types.Type) string {
	return "key " + types.TypeString(pointee(m).Underlying().(*types.Map).Key(), nil)
}

// elemType is the type of the elements of container, a map, a slice, an array, a pointer to one
// or a channel; nil for any other type.
func elemType(container types.Type) types.Type {
	switch u := pointee(container).Underlying().(type) {
	case *types.Map:
		return u.Elem()
	case *types.Slice:
		return u.Elem()
	case *types.Array:
		return u.Elem()
	case *types.Chan:
		return u.Elem()
	}
	return nil
}

func globalSlot(g *ssa.Global) string {
	return "global " + g.Pkg.Pkg.Path() + "." + g.Name()
}

func allocSlot(a *ssa.Alloc) string {
	return fmt.Sprintf("alloc %p", a)
}

// isShadowDefinition reports whether field i of structType is the Definition of asof's shadow:
// the function that writes the statement the store binds in front of a statement at a cut
// (asof.Bind). The census writes that statement itself for each route that reads at a cut and
// classifies it (shadowSites), so a call through the field runs nothing the walk must enter.
func isShadowDefinition(structType types.Type, i int) bool {
	named, ok := types.Unalias(structType).(*types.Named)
	st, isStruct := structType.Underlying().(*types.Struct)
	return ok && isStruct && named.Obj().Name() == "shadow" && named.Obj().Pkg() != nil &&
		named.Obj().Pkg().Path() == modulePath+"/internal/dispatch/asof" && st.Field(i).Name() == "Definition"
}

// owned reports whether a slot of type t in a type of pkg is the module's own and holds a
// function: no package of another module writes it, so in a program the census does not hold
// whole (complete), a slot no code of the program writes is one it cannot account for. A slot of
// an interface type holds a function only through a type assertion, and one of another module's
// type is that module's to write.
func owned(pkg *types.Package, t types.Type) bool {
	return (pkg == nil || strings.HasPrefix(pkg.Path(), routegraph.ModulePath)) && passes(t)
}

// addressTaken reports whether code other than a load, a store into it and a closure that binds
// it uses the variable a, which can then be written through its address where the census does
// not index the write.
func addressTaken(a *ssa.Alloc) bool {
	return slices.ContainsFunc(*a.Referrers(), func(r ssa.Instruction) bool {
		switch r := r.(type) {
		case *ssa.UnOp, *ssa.MakeClosure, *ssa.DebugRef:
			return false
		case *ssa.Store:
			return r.Addr != a
		}
		return true
	})
}

// slotName names a slot to a reader of the census's failure.
func slotName(slot string) string {
	if strings.HasPrefix(slot, "alloc ") {
		return "a local variable"
	}
	return slot
}

// attribute makes the functions each writer inside a route's declaration stores (extents) roots of
// that declaration's routes, whatever the route layers then call them through, and so does a writer
// of the same slot in a function the declaration's own columns reach (given, reach): such a writer
// gives its routes alone, so a call the walk resolves leaves it out (perRoute). A writer in a
// function literal of the declaration runs when that function does, so it is the program's. It
// fails naming a writer whose functions the census cannot account for.
func (f *flows) attribute(d *declarations, reach func([]*ssa.Function) []*ssa.Function) error {
	extents := slices.Clone(d.extents)
	slices.SortFunc(extents, func(a, b extent) int { return cmp.Compare(a.start, b.start) })
	within := func(pos token.Pos) []string {
		i := sort.Search(len(extents), func(i int) bool { return extents[i].start > pos }) - 1
		if !pos.IsValid() || i < 0 || pos >= extents[i].end {
			return nil
		}
		return extents[i].routes
	}
	owners := map[*ssa.Function][]string{}
	for _, name := range slices.Sorted(maps.Keys(d.given)) {
		for _, fn := range reach(d.given[name]) {
			owners[fn] = append(owners[fn], name)
		}
	}
	declared := func(w writer) []string {
		routes := within(w.instr.Pos())
		if routes != nil && within(w.instr.Parent().Pos()) != nil {
			return nil
		}
		return routes
	}
	routeSlots := map[string]bool{}
	routesOf := make([][]string, len(f.writers))
	for i, w := range f.writers {
		if routesOf[i] = declared(w); routesOf[i] != nil && passes(w.value.Type()) {
			routeSlots[w.slot] = true
		}
	}
	for i, w := range f.writers {
		if routesOf[i] == nil && routeSlots[w.slot] && passes(w.value.Type()) {
			routesOf[i] = owners[w.instr.Parent()]
		}
		if len(routesOf[i]) > 0 {
			f.perRoute[w.instr] = true
		}
	}
	var failed []string
	for i, w := range f.writers {
		if !f.perRoute[w.instr] {
			continue
		}
		fns, why := f.resolve(w.value, false, true)
		for _, y := range why {
			failed = append(failed, fmt.Sprintf("%s: %s", f.position(w.instr.Pos()), y))
		}
		for _, route := range routesOf[i] {
			d.add(route, fns)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the census cannot account for every function a route's declaration stores for the route layers to call, so it cannot hold those functions' reads on the route (flows.attribute):\n\t%s", strings.Join(failed, "\n\t"))
	}
	return nil
}

// callees is each function c can run: the function it names, each module method an interface
// method it invokes runs on (implementations), or each function the value it calls can be
// (resolve), with why the census cannot name the rest.
func (f *flows) callees(c *ssa.CallCommon) ([]*ssa.Function, []string) {
	if callee := c.StaticCallee(); callee != nil {
		return []*ssa.Function{callee}, nil
	}
	if c.IsInvoke() {
		return f.implementations(c), nil
	}
	if _, ok := c.Value.(*ssa.Builtin); ok {
		return nil, nil
	}
	return f.resolve(c.Value, true, false)
}

// implementations is the method each module type, or instance of a generic one, that implements
// the interface c invokes runs for c's method, whoever declares the interface.
func (f *flows) implementations(c *ssa.CallCommon) []*ssa.Function {
	return f.implementers(c.Value.Type(), c.Method)
}

// implementers is the method each module type, or instance of a generic one, that implements the
// interface iface runs for method.
func (f *flows) implementers(iface types.Type, method *types.Func) []*ssa.Function {
	key := types.TypeString(iface, nil) + "." + method.Name()
	if fns, ok := f.impls[key]; ok {
		return fns
	}
	under, _ := iface.Underlying().(*types.Interface)
	var out []*ssa.Function
	for _, t := range f.byMethod[method.Name()] {
		if under == nil || !types.Implements(t, under) {
			continue
		}
		if sel := f.prog.MethodSets.MethodSet(t).Lookup(method.Pkg(), method.Name()); sel != nil {
			if fn := f.prog.MethodValue(sel); fn != nil && !slices.Contains(out, fn) {
				out = append(out, fn)
			}
		}
	}
	f.impls[key] = out
	return out
}

// resolve is each function v can be: a function or closure it is, and each one stored into a
// field, element type, global or local variable it is loaded from, returned by a call it is the
// result of, converted to or from an interface, or given by a range over a map or a select's
// receive (an element of the map or the channel); skip leaves out the writers that give their
// routes alone (perRoute). A parameter or a free variable the code calls or passes on adds none,
// as it is resolved where it is passed or bound (successors); one a store writes (stored, and
// each writer's value) or an interface holds, a free variable that holds an interface, and a
// method's receiver, is each value the program's calls pass for it (arguments) or its closures
// bind, and a closure a store writes is also each function its bindings can be. A parameter of a
// function the program hands the standard library is also each element of each slice, array, map
// or channel that call is handed, as an iterator's yield takes one, and one of a function the
// program hands a third-party package's call what that call's receiver and arguments carry and,
// where it calls a function that is no method, what the program hands the package's own state
// (passed). A function a call of a standard-library function returns (inStandardLibrary) is each
// function the call hands it, as sync.OnceFunc's, OnceValue's and OnceValues's is, and that
// library's own code; one a third-party package's function returns (thirdParty) is that package's
// own code and each function any value the program hands the package can carry (handed, inside),
// and one a field of the package's type or a list it can fill (fillers) holds is what the program
// hands the package's own state. A context's Value is each value context.WithValue stores under
// its key's type, and a sync.Map's what its stores give. why names each slot no code of the
// program writes, each store into a slot of its type the census cannot place, and each value it
// cannot trace: any other function another module's function gives, a parameter the standard
// library passes from no list it was handed, a field of a standard-library type only that library
// writes, a value handed to a third-party package that the census cannot follow, and any
// interface another module's code gives, among them.
func (f *flows) resolve(v ssa.Value, skip, stored bool) ([]*ssa.Function, []string) {
	r := f.resolution(resolveKey{v: v, skip: skip, stored: stored})
	return r.fns, r.why
}

// globalFuncs is each function the third-party package pkg's own state can run of the module's:
// each one a value the program hands that state can carry (global, inside), with why the census
// cannot name the rest; skip as for resolve.
func (f *flows) globalFuncs(pkg string, skip bool) ([]*ssa.Function, []string) {
	r := f.resolution(resolveKey{skip: skip, global: pkg})
	return r.fns, r.why
}

// resolution is the resolution key names (values). One it re-enters while still resolving it
// reads what it has so far, and it resolves again until that stops growing.
func (f *flows) resolution(key resolveKey) valueFuncs {
	if r, ok := f.memo[key]; ok {
		return r
	}
	if d, ok := f.active[key]; ok {
		f.lowest = min(f.lowest, d)
		return f.partial[key]
	}
	d := f.depth
	f.depth++
	f.active[key] = d
	outer := f.lowest
	var r valueFuncs
	for {
		f.lowest = math.MaxInt
		r = f.values(key)
		before := f.partial[key]
		f.partial[key] = r
		if f.lowest != d || len(r.fns) == len(before.fns) && len(r.why) == len(before.why) && len(r.made) == len(before.made) {
			break
		}
	}
	f.depth--
	delete(f.active, key)
	delete(f.partial, key)
	if f.lowest >= d {
		f.memo[key] = r
		f.lowest = outer
	} else {
		f.lowest = min(outer, f.lowest)
	}
	return r
}

// addressOf keys the resolution of a value as an address in values' seen, apart from its
// resolution as a value, writtenValue its resolution as a value a store writes, insideOf the
// reading of the functions a value handed to a third-party package can carry, and typedOf that of
// the slots of a type, by its name.
type (
	addressOf    struct{ ssa.Value }
	writtenValue struct{ ssa.Value }
	insideOf     struct{ ssa.Value }
	typedOf      struct{ string }
)

// values is one pass of resolution over key.
func (f *flows) values(key resolveKey) valueFuncs {
	skip, bare := key.skip, key.bare
	var r valueFuncs
	seen := map[any]bool{}
	written := 0
	if key.stored {
		written = 1
	}
	var value, address func(ssa.Value)
	// inside is each function a value handed to a third-party package can carry: a function it is;
	// for a module type's value an interface holds, each of its methods and what the value holds;
	// for any other value of an interface with methods, each module method it can run
	// (implemented); for any other empty interface value, what the conversion, parameter, free
	// variable, call, holder or slot that gives it gives, why naming any other; for a pointer
	// to a variable that holds a function or an interface value, what that variable holds (placed);
	// for a list the program builds and only reads, what it stores into that list (ownElements);
	// and for any other value, what its type's slots hold (typed).
	var inside func(ssa.Value, token.Pos)
	// typed is each function a value of a type can hold, through the slots the program writes into:
	// each field of a struct the module can write, each element of a slice, array, map or channel,
	// each key of a map, what a pointer points to, and, for a pointer to an interface variable, what
	// each variable the program stores such a pointer as holds; why names a pointer to such a
	// pointer, whose variable the census cannot name.
	var typed func(types.Type, token.Pos)
	// A value the census cannot trace fails it where the value is a function, or an interface, whose
	// functions the census resolves where a type assertion asks for one or where the program hands
	// it to a third-party package.
	untraced := func(why string, t types.Type) {
		if passes(t) || types.IsInterface(t) {
			r.why = append(r.why, why)
		}
	}
	unplaced := func(t types.Type, holder string) {
		for _, u := range f.unplaced {
			if holder != "" && u.holder == holder || t != nil && u.typ != nil && types.Identical(t, u.typ) {
				r.why = append(r.why, fmt.Sprintf("a store at %s, which the census cannot place in a slot", u.at))
			}
		}
	}
	slots := func(keys []string, own bool) {
		var ids []int
		fresh := false
		for _, key := range keys {
			if !seen[key] {
				seen[key], fresh = true, true
				ids = append(ids, f.bySlot[key]...)
			}
		}
		if fresh && len(ids) == 0 && own {
			r.why = append(r.why, slotName(keys[0])+", which no code of the program writes")
		}
		for _, i := range ids {
			w := f.writers[i]
			if skip && f.perRoute[w.instr] {
				continue
			}
			// A function's store into its own local variable, a parameter a closure captures among
			// them, holds a value of that call, which the walk resolves where the call is made.
			if store, ok := w.instr.(*ssa.Store); ok {
				if _, local := store.Addr.(*ssa.Alloc); local {
					value(w.value)
					continue
				}
			}
			written++
			value(w.value)
			written--
		}
	}
	held := func(holder string, c *ssa.CallCommon) {
		unplaced(nil, holder)
		keys, ok := f.heldSlots(holder, c)
		if !ok {
			r.why = append(r.why, fmt.Sprintf("a %s value at %s the census cannot place", holder, f.position(c.Pos())))
		}
		slots(keys, false)
	}
	// methods is each method of a value of the module type t, or a pointer to one, which another
	// module's code can call once it holds the value.
	methods := func(t types.Type) {
		if !declaredInModule(pointee(t)) {
			return
		}
		set := f.prog.MethodSets.MethodSet(t)
		for i := range set.Len() {
			value(f.prog.MethodValue(set.At(i)))
		}
	}
	// carried is each function the values hs a third-party package is handed can carry, each read
	// for the functions it can carry (inside), and for its methods where the package's code can
	// call them: handedTo of those the program hands the package pkg (handed), and globalTo of
	// those it hands the package's own state (global).
	carried := func(hs []handedValue) {
		written++
		for _, h := range hs {
			if h.methods {
				methods(h.v.Type())
			}
			inside(h.v, h.at)
		}
		written--
	}
	handedTo := func(pkg string) { carried(f.handed[pkg]) }
	globalTo := func(pkg string) { carried(f.global[pkg]) }
	// callCarries is what the receiver and the arguments of the call c of a third-party package's
	// code carry but the functions it is handed, which the walk enters at the call; madeBy is what
	// a value such a call gives can carry: that, and, where it calls a function that is no method,
	// what the program hands the package's own state.
	callCarries := func(c *ssa.CallCommon, at token.Pos) {
		written++
		if c.IsInvoke() {
			inside(c.Value, at)
		}
		for _, arg := range c.Args {
			if handsFunc(arg.Type()) && !passes(arg.Type()) {
				inside(arg, at)
			}
		}
		written--
	}
	madeBy := func(c *ssa.CallCommon, at token.Pos) {
		callCarries(c, at)
		if pkg, global := thirdPartyCall(c); global {
			globalTo(pkg)
		}
	}
	// field is what field i of structType holds: what the program writes there, and, for a type
	// of a third-party package, what that package's own state can write, each function the program
	// hands it; why names a field of a standard-library type no code of the program writes, which
	// only that library's code fills.
	field := func(structType types.Type, i int) {
		st, ok := structType.Underlying().(*types.Struct)
		if !ok || isShadowDefinition(structType, i) {
			return
		}
		var pkg *types.Package
		if named, ok := types.Unalias(structType).(*types.Named); ok {
			pkg = named.Obj().Pkg()
		}
		key := fieldSlot(structType, i)
		unplaced(st.Field(i).Type(), "")
		slots([]string{key}, !f.complete && owned(pkg, st.Field(i).Type()))
		switch {
		case pkg == nil || strings.HasPrefix(pkg.Path(), routegraph.ModulePath):
		case thirdPartyPath(pkg.Path()) != "":
			globalTo(pkg.Path())
		case len(f.bySlot[key]) == 0:
			untraced(fmt.Sprintf("%s, a field of a standard-library type no code of the program writes, which only that library's code fills", key), st.Field(i).Type())
		}
	}
	// elem is what an element of container holds: what the program writes into an element of its
	// type, and what the own state of each third-party package that can fill such a list (fillers)
	// is handed.
	elem := func(container types.Type) {
		key := elemSlot(container)
		if key == "" {
			untraced("an element of a value that is no map, slice, array or channel", container)
			return
		}
		unplaced(elemType(container), "")
		slots([]string{key}, !f.complete && owned(nil, elemType(container)))
		for _, pkg := range f.fillers(elemType(container)) {
			globalTo(pkg)
		}
	}
	// mapKey is what a key of the map m holds: what the program writes as a key of a map of its
	// type.
	mapKey := func(m types.Type) {
		unplaced(pointee(m).Underlying().(*types.Map).Key(), "")
		slots([]string{keySlot(m)}, false)
	}
	param := func(p *ssa.Parameter, each func(ssa.Value)) {
		for _, arg := range f.arguments(p) {
			each(arg)
		}
		if fn := p.Parent(); len(fn.Params) == 2 && fn.Params[1] == p {
			for _, c := range f.ranges[fn] {
				held("syncmap", c)
			}
		}
	}
	bound := func(fv *ssa.FreeVar, each func(ssa.Value)) {
		fn := fv.Parent()
		i := slices.Index(fn.FreeVars, fv)
		for _, mc := range f.closures[fn] {
			each(mc.Bindings[i])
		}
	}
	// passed is each value another module's code passes for p, where the program hands p's
	// function to it: for the standard library (stdlib), an element of each slice, array, map or
	// channel that call of the standard library is handed, a key of each map among them, as an
	// iterator's yield and a sort's comparison take theirs, while an iterator it is handed takes
	// the library's own yield; for a call of a third-party package's code (thirdlib), what that
	// call's receiver and arguments carry, and, where it calls a function that is no method, what
	// the program hands the package's own state.
	passed := func(p *ssa.Parameter) {
		for _, c := range f.stdlib[p.Parent()] {
			if isYield(p) {
				break
			}
			read := false
			for _, arg := range c.Args {
				if elemType(arg.Type()) != nil {
					read = true
					elem(arg.Type())
				}
				if _, ok := pointee(arg.Type()).Underlying().(*types.Map); ok {
					mapKey(arg.Type())
				}
			}
			if !read {
				untraced(fmt.Sprintf("parameter %s of %s, which the standard library passes from the call at %s, which hands it no slice, array, map or channel", p.Name(), p.Parent().Name(), f.position(c.Pos())), p.Type())
			}
		}
		for _, tc := range f.thirdlib[p.Parent()] {
			callCarries(tc.call, tc.call.Pos())
			if tc.global {
				globalTo(tc.pkg)
			}
		}
	}
	returns := func(c *ssa.CallCommon, index int) {
		switch holder, name := heldMethod(c); {
		case holder == "atomic" && (name == "Load" || name == "Swap"),
			holder == "syncmap" && index == 0 && (name == "Load" || name == "LoadOrStore" || name == "LoadAndDelete" || name == "Swap"):
			held(holder, c)
			return
		}
		contextValue := isContextValue(c)
		if contextValue {
			keys, ok := f.contextKeys(c.Args[0])
			if !ok {
				r.why = append(r.why, fmt.Sprintf("the key of a context's Value at %s, whose type the census cannot read", f.position(c.Pos())))
			}
			unplaced(nil, "context")
			slots(keys, false)
			return
		}
		result := c.Signature().Results().At(index).Type()
		callees, why := f.callees(c)
		r.why = append(r.why, why...)
		for _, callee := range callees {
			if callee.Blocks == nil {
				if m := (madeCall{c, callee}); !slices.Contains(r.made, m) {
					r.made = append(r.made, m)
				}
				handed := false
				for _, arg := range c.Args {
					if passes(arg.Type()) {
						handed = true
						value(arg)
					}
				}
				switch pkg := thirdParty(callee); {
				case types.IsInterface(result):
					r.why = append(r.why, fmt.Sprintf("result %d of %s at %s, an interface a function of another module gives, which the census does not read", index, callee.String(), f.position(c.Pos())))
				case !passes(result) || pkg == "" && (handed || inStandardLibrary(callee)):
				case pkg != "":
					handedTo(pkg)
				default:
					r.why = append(r.why, fmt.Sprintf("result %d of %s at %s, a function a function of another module gives, which the census does not read", index, callee.String(), f.position(c.Pos())))
				}
				continue
			}
			for _, b := range callee.Blocks {
				if ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
					value(ret.Results[index])
				}
			}
		}
		if c.IsInvoke() && types.IsInterface(result) && !declaredInModule(c.Value.Type()) {
			r.why = append(r.why, fmt.Sprintf("result %d of %s's %s at %s, an interface another module declares, whose implementations the census does not read", index, types.TypeString(c.Value.Type(), nil), c.Method.Name(), f.position(c.Pos())))
		}
	}
	address = func(a ssa.Value) {
		if seen[addressOf{a}] {
			return
		}
		seen[addressOf{a}] = true
		switch a := a.(type) {
		case *ssa.FieldAddr:
			field(pointee(a.X.Type()), a.Field)
		case *ssa.IndexAddr:
			elem(a.X.Type())
		case *ssa.Global:
			if strings.HasPrefix(a.Pkg.Pkg.Path(), routegraph.ModulePath) {
				unplaced(pointee(a.Type()), "")
				slots([]string{globalSlot(a)}, !f.complete && passes(pointee(a.Type())))
			}
		case *ssa.Alloc:
			unplaced(pointee(a.Type()), "")
			slots([]string{allocSlot(a)}, passes(pointee(a.Type())) && addressTaken(a))
		case *ssa.Call:
			if b, ok := a.Call.Value.(*ssa.Builtin); ok && b.Name() == "ssa:wrapnilchk" {
				address(a.Call.Args[0])
			} else if holder, name := heldMethod(a.Common()); holder == "atomic" && (name == "Load" || name == "Swap") {
				held(holder, a.Common())
			} else {
				untraced(fmt.Sprintf("a load through %s, a pointer a call returns, which the census cannot trace", a.Name()), pointee(a.Type()))
			}
		case *ssa.Parameter:
			if written > 0 || isReceiver(a) {
				param(a, address)
			}
		case *ssa.FreeVar:
			if written > 0 || types.IsInterface(pointee(a.Type())) {
				bound(a, address)
			}
		case *ssa.Phi:
			for _, e := range a.Edges {
				address(e)
			}
		default:
			untraced(fmt.Sprintf("a load through %s, a %T the census cannot trace", a.Name(), a), pointee(a.Type()))
		}
	}
	value = func(v ssa.Value) {
		var key any = v
		if written > 0 {
			key = writtenValue{v}
		}
		if v == nil || seen[key] {
			return
		}
		seen[key] = true
		if _, tuple := v.Type().(*types.Tuple); !tuple && !carriesFunc(v.Type()) {
			return
		}
		switch v := v.(type) {
		case *ssa.Function:
			if !slices.Contains(r.fns, v) {
				r.fns = append(r.fns, v)
			}
		case *ssa.MakeClosure:
			value(v.Fn)
			// A closure a store writes runs where the code that made it does not, so what its
			// bindings can be is resolved with it.
			if written > 0 && !bare {
				for _, b := range v.Bindings {
					if passes(b.Type()) {
						value(b)
					}
				}
			}
		case *ssa.Const, *ssa.Builtin:
		case *ssa.Parameter:
			if written > 0 || types.IsInterface(v.Type()) || isReceiver(v) {
				param(v, value)
			}
			passed(v)
		case *ssa.FreeVar:
			if written > 0 || types.IsInterface(v.Type()) {
				bound(v, value)
			}
		case *ssa.Phi:
			for _, e := range v.Edges {
				value(e)
			}
		case *ssa.ChangeType:
			value(v.X)
		case *ssa.ChangeInterface:
			value(v.X)
		case *ssa.MakeInterface:
			value(v.X)
		case *ssa.TypeAssert:
			value(v.X)
		case *ssa.Extract:
			switch t := v.Tuple.(type) {
			case *ssa.Call:
				returns(t.Common(), v.Index)
			case *ssa.Next:
				if r := t.Iter.(*ssa.Range); v.Index == 2 {
					elem(r.X.Type())
				} else {
					mapKey(r.X.Type())
				}
			case *ssa.Select:
				received := v.Index - 2
				for _, state := range t.States {
					if state.Dir != types.RecvOnly {
						continue
					}
					if received == 0 {
						elem(state.Chan.Type())
					}
					received--
				}
			default:
				// The other tuples are comma-ok forms, whose second value is a bool.
				value(t)
			}
		case *ssa.Call:
			returns(v.Common(), 0)
		case *ssa.UnOp:
			// A load and a receive are the only operators whose value can be a function.
			if v.Op == token.ARROW {
				elem(v.X.Type())
			} else {
				address(v.X)
			}
		case *ssa.Field:
			field(v.X.Type(), v.Field)
		case *ssa.Lookup:
			elem(v.X.Type())
		case *ssa.Index:
			elem(v.X.Type())
		case *ssa.Alloc, *ssa.Global, *ssa.FieldAddr, *ssa.IndexAddr:
			address(v)
		default:
			untraced(fmt.Sprintf("%s, a %T the census cannot trace", v.Name(), v), v.Type())
		}
	}
	read := func(slot string, held types.Type, at token.Pos) {
		unplaced(held, "")
		for _, i := range f.bySlot[slot] {
			if w := f.writers[i]; !skip || !f.perRoute[w.instr] {
				inside(w.value, at)
			}
		}
	}
	typed = func(t types.Type, at token.Pos) {
		key := typedOf{types.TypeString(t, nil)}
		if seen[key] {
			return
		}
		seen[key] = true
		hold := func(slot string, held types.Type) {
			if carriesFunc(held) || addressOfInterface(held) {
				read(slot, held, at)
			} else {
				typed(held, at)
			}
		}
		switch u := t.Underlying().(type) {
		case *types.Pointer:
			if carriesFunc(u.Elem()) || addressOfInterface(u.Elem()) {
				r.why = append(r.why, fmt.Sprintf("a %s, handed to a third-party package at %s, whose variable the census cannot name", types.TypeString(t, nil), f.position(at)))
				return
			}
			typed(u.Elem(), at)
		case *types.Slice, *types.Array, *types.Chan:
			hold(elemSlot(t), elemType(t))
		case *types.Map:
			hold(keySlot(t), u.Key())
			hold(elemSlot(t), elemType(t))
		case *types.Struct:
			named, isNamed := types.Unalias(t).(*types.Named)
			foreign := isNamed && !declaredInModule(named)
			for i := range u.NumFields() {
				if !foreign || u.Field(i).Exported() {
					hold(fieldSlot(t, i), u.Field(i).Type())
				}
			}
		}
	}
	// implemented is what a value of the interface t another module's code is handed can run, for
	// each of its methods: the method of each module type that implements t, and each function a
	// value of another module's function type that implements t can be, of those the program
	// converts to an interface (boxed).
	implemented := func(t types.Type) {
		iface := t.Underlying().(*types.Interface)
		for i := range iface.NumMethods() {
			for _, fn := range f.implementers(t, iface.Method(i)) {
				value(fn)
			}
		}
		for _, key := range f.foreignBoxed {
			if vs := f.boxed[key]; types.Implements(vs[0].Type(), iface) {
				for _, v := range vs {
					value(v)
				}
			}
		}
	}
	// readHeld is what the values whose method c calls hold, for holder (heldSlots), or what a
	// context's Value stores under its key's type (contextKeys).
	readHeld := func(holder string, c *ssa.CallCommon, held types.Type, at token.Pos) {
		var keys []string
		var ok bool
		if holder == "context" {
			keys, ok = f.contextKeys(c.Args[0])
		} else {
			keys, ok = f.heldSlots(holder, c)
		}
		if !ok {
			r.why = append(r.why, fmt.Sprintf("a %s value at %s the census cannot place", holder, f.position(c.Pos())))
		}
		unplaced(nil, holder)
		for _, key := range keys {
			read(key, held, at)
		}
	}
	inside = func(v ssa.Value, at token.Pos) {
		if v == nil || seen[insideOf{v}] {
			return
		}
		seen[insideOf{v}] = true
		t := v.Type()
		if passes(t) {
			value(v)
			return
		}
		if !types.IsInterface(t) {
			if p, ok := t.Underlying().(*types.Pointer); ok && carriesFunc(p.Elem()) {
				slots, placed := f.placed(v, map[ssa.Value]bool{})
				if !placed {
					r.why = append(r.why, fmt.Sprintf("%s, handed to a third-party package at %s, a pointer the census cannot place", v.Name(), f.position(at)))
				}
				for _, slot := range slots {
					read(slot, p.Elem(), at)
				}
				return
			}
			if _, list := t.Underlying().(*types.Slice); list {
				if elems, own := f.ownElements(v, map[ssa.Value]bool{}); own {
					for _, e := range elems {
						inside(e, at)
					}
					return
				}
			}
			typed(t, at)
			return
		}
		if mi, ok := v.(*ssa.MakeInterface); ok {
			methods(mi.X.Type())
			inside(mi.X, at)
			return
		}
		if t.Underlying().(*types.Interface).NumMethods() > 0 {
			implemented(t)
			return
		}
		unread := func(what string) {
			r.why = append(r.why, fmt.Sprintf("%s, an empty interface value handed to a third-party package at %s, %s the census cannot follow", v.Name(), f.position(at), what))
		}
		// result is the empty interface value at index of what c returns: what the callee's return
		// statements give, what a standard-library function is handed, what a sync/atomic or
		// sync.Map value or a context holds, and, for a third-party function, or an interface
		// another module declares whose value a third-party package's function gave, what the
		// program hands that package.
		result := func(c *ssa.CallCommon, index int) {
			if holder, _ := heldMethod(c); holder != "" {
				readHeld(holder, c, t, at)
				return
			}
			if isContextValue(c) {
				readHeld("context", c, t, at)
				return
			}
			callees, why := f.callees(c)
			r.why = append(r.why, why...)
			for _, callee := range callees {
				switch pkg := thirdParty(callee); {
				case callee.Blocks != nil:
					for _, b := range callee.Blocks {
						if ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
							inside(ret.Results[index], at)
						}
					}
				case pkg != "":
					madeBy(c, at)
				case inStandardLibrary(callee):
					for _, arg := range c.Args {
						inside(arg, at)
					}
				default:
					unread("the result of " + callee.String() + ", which")
				}
			}
			if c.IsInvoke() && !declaredInModule(c.Value.Type()) {
				gave := false
				for _, m := range f.resolution(resolveKey{v: c.Value, skip: skip}).made {
					if pkg, _ := thirdPartyCall(m.call); pkg != "" {
						gave = true
						madeBy(m.call, at)
					}
				}
				if gave {
					carried(f.held[types.TypeString(c.Value.Type(), nil)])
				} else {
					unread(fmt.Sprintf("result %d of %s's %s, an interface another module declares, whose implementations", index, types.TypeString(c.Value.Type(), nil), c.Method.Name()))
				}
			}
		}
		switch v := v.(type) {
		case *ssa.Const:
		case *ssa.ChangeInterface:
			inside(v.X, at)
		case *ssa.ChangeType:
			inside(v.X, at)
		case *ssa.TypeAssert:
			inside(v.X, at)
		case *ssa.Parameter:
			for _, arg := range f.arguments(v) {
				inside(arg, at)
			}
			if fn := v.Parent(); len(fn.Params) == 2 && fn.Params[1] == v {
				for _, c := range f.ranges[fn] {
					readHeld("syncmap", c, t, at)
				}
			}
		case *ssa.FreeVar:
			bound(v, func(b ssa.Value) { inside(b, at) })
		case *ssa.Phi:
			for _, e := range v.Edges {
				inside(e, at)
			}
		case *ssa.UnOp:
			// A load and a receive are the only operators whose value can be an interface value.
			if v.Op == token.ARROW {
				read(elemSlot(v.X.Type()), t, at)
			} else {
				inside(v.X, at)
			}
		case *ssa.Field:
			read(fieldSlot(v.X.Type(), v.Field), t, at)
		case *ssa.Lookup:
			read(elemSlot(v.X.Type()), t, at)
		case *ssa.Index:
			read(elemSlot(v.X.Type()), t, at)
		case *ssa.Call:
			result(v.Common(), 0)
		case *ssa.Extract:
			switch tuple := v.Tuple.(type) {
			case *ssa.Call:
				result(tuple.Common(), v.Index)
			case *ssa.Next:
				if rng := tuple.Iter.(*ssa.Range); v.Index == 2 {
					read(elemSlot(rng.X.Type()), t, at)
				} else {
					read(keySlot(rng.X.Type()), t, at)
				}
			case *ssa.Select:
				received := v.Index - 2
				for _, state := range tuple.States {
					if state.Dir != types.RecvOnly {
						continue
					}
					if received == 0 {
						read(elemSlot(state.Chan.Type()), t, at)
					}
					received--
				}
			case *ssa.TypeAssert:
				inside(tuple.X, at)
			case *ssa.Lookup:
				read(elemSlot(tuple.X.Type()), t, at)
			case *ssa.UnOp:
				read(elemSlot(tuple.X.Type()), t, at)
			}
		default:
			unread(fmt.Sprintf("a %T that", v))
		}
	}
	switch {
	case key.global != "":
		globalTo(key.global)
	case key.inside:
		written++
		inside(key.v, key.v.Pos())
		written--
	default:
		value(key.v)
	}
	slices.Sort(r.why)
	r.why = slices.Compact(r.why)
	return r
}

// passes reports whether an argument or a binding of type t hands the callee or the closure a
// function it can call: t is a function type or a pointer to one.
func passes(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Signature:
		return true
	case *types.Pointer:
		_, ok := u.Elem().Underlying().(*types.Signature)
		return ok
	}
	return false
}

// isYield reports whether p is the yield of an iterator, a function whose one parameter p is a
// function that returns a bool and which returns nothing, as iter.Seq and iter.Seq2 are: the
// standard library that is handed the iterator passes its own yield, which runs no module code.
func isYield(p *ssa.Parameter) bool {
	sig := p.Parent().Signature
	if sig.Recv() != nil || sig.Params().Len() != 1 || sig.Results().Len() != 0 || p.Parent().Params[len(p.Parent().Params)-1] != p {
		return false
	}
	yield, ok := p.Type().Underlying().(*types.Signature)
	if !ok || yield.Results().Len() != 1 {
		return false
	}
	b, ok := yield.Results().At(0).Type().Underlying().(*types.Basic)
	return ok && b.Kind() == types.Bool
}

// successors is each function fn's code can run: each function a call can run (callees), each
// function a call's argument or a closure's binding can be (resolve), so that a function's call of
// its own parameter or free variable runs what each caller in the walk passes, each function a
// call of a third-party package's code can run (thirdPartyCall): what its receiver and arguments
// carry (inside), as the hooks the program stores into an exported field of a value whose method
// it calls, and, where it calls a function that is no method, what the program hands the
// package's own state (globalFuncs); and each function fn names and each closure it declares. It
// records each call site whose functions the census cannot account for in unresolved.
func (f *flows) successors(fn *ssa.Function) []*ssa.Function {
	var next []*ssa.Function
	record := func(pos token.Pos, why []string) {
		if len(why) == 0 {
			return
		}
		site := f.position(pos)
		if !pos.IsValid() {
			site = fn.String()
		}
		for _, y := range why {
			if !slices.Contains(f.unresolved[site], y) {
				f.unresolved[site] = append(f.unresolved[site], y)
			}
		}
	}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			switch v := instr.(type) {
			case ssa.CallInstruction:
				c := v.Common()
				callees, why := f.callees(c)
				next = append(next, callees...)
				record(c.Pos(), why)
				if pkg, global := thirdPartyCall(c); pkg != "" {
					carried := slices.Clone(c.Args)
					if c.IsInvoke() {
						carried = append(carried, c.Value)
					}
					for _, v := range carried {
						if handsFunc(v.Type()) {
							r := f.resolution(resolveKey{v: v, skip: true, inside: true})
							next = append(next, r.fns...)
							record(c.Pos(), r.why)
						}
					}
					if global {
						fns, why := f.globalFuncs(pkg, true)
						next = append(next, fns...)
						record(c.Pos(), why)
					}
				}
				for _, arg := range c.Args {
					if passes(arg.Type()) {
						fns, why := f.resolve(arg, true, false)
						next = append(next, fns...)
						record(c.Pos(), why)
					}
				}
			case *ssa.MakeClosure:
				for _, binding := range v.Bindings {
					if passes(binding.Type()) {
						fns, why := f.resolve(binding, true, false)
						next = append(next, fns...)
						record(v.Pos(), why)
					}
				}
			}
			for _, op := range instr.Operands(nil) {
				if op != nil {
					if g, ok := (*op).(*ssa.Function); ok {
						next = append(next, g)
					}
				}
			}
		}
	}
	return append(next, fn.AnonFuncs...)
}

// thirdPartyCall is the third-party package whose code c runs where it calls a function of that
// package or invokes an interface it declares, and "" otherwise; global is whether it calls a
// function that is no method, which can run what the package's own state holds.
func thirdPartyCall(c *ssa.CallCommon) (pkg string, global bool) {
	if callee := c.StaticCallee(); callee != nil {
		if callee.Blocks != nil {
			return "", false
		}
		return thirdParty(callee), callee.Signature.Recv() == nil
	}
	if named, ok := types.Unalias(c.Value.Type()).(*types.Named); c.IsInvoke() && ok && named.Obj().Pkg() != nil {
		return thirdPartyPath(named.Obj().Pkg().Path()), false
	}
	return "", false
}

// err is the census's failure naming each call site in unresolved.
func (f *flows) err() error {
	if len(f.unresolved) == 0 {
		return nil
	}
	var lines []string
	for _, site := range slices.Sorted(maps.Keys(f.unresolved)) {
		lines = append(lines, site+": "+strings.Join(f.unresolved[site], "; "))
	}
	return fmt.Errorf("the census cannot account for every function these calls a route reaches can run, so it cannot hold those functions' reads: give each value it calls a writer in the program (flows):\n\t%s", strings.Join(lines, "\n\t"))
}

// readsField reports whether a function of fns reads field, a field of api's server, other than
// by storing into it.
func readsField(fns []*ssa.Function, field *types.Var) bool {
	for _, fn := range fns {
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				switch v := instr.(type) {
				case *ssa.FieldAddr:
					p, ok := v.X.Type().Underlying().(*types.Pointer)
					if !ok {
						continue
					}
					st, ok := p.Elem().Underlying().(*types.Struct)
					if ok && st.Field(v.Field) == field && slices.ContainsFunc(*v.Referrers(), func(r ssa.Instruction) bool {
						store, ok := r.(*ssa.Store)
						return !ok || store.Addr != v
					}) {
						return true
					}
				case *ssa.Field:
					if st, ok := v.X.Type().Underlying().(*types.Struct); ok && st.Field(v.Field) == field {
						return true
					}
				}
			}
		}
	}
	return false
}

// asOfAnswersKind is the as_of kind of a read class (api's readEntry.AsOf) on which the as_of gate
// runs a route's handler at a cut, whether the request names as_of or its read-only token carries
// a cut (api's asOfGate, answers := route.Read.AsOf == asOfAnswers, then serveAtCut). Only under
// that cut does the store bind each statement it sends to the cut (store.Pool, asof.Bind).
const asOfAnswersKind = "asOfAnswers"

// routesAtCut is each route ("<method> <path>", at each path it is mounted at) that a route file of
// api declares, a routeDecl or a routeRow literal as routegraph.Routes reads them, whose read class
// (its Read) can hold the kind asOfAnswersKind: its handler can run at a cut (readClass). It fails
// naming a route whose class it cannot read.
func routesAtCut(api *packages.Package) (map[string]bool, error) {
	answers, ok := api.Types.Scope().Lookup(asOfAnswersKind).(*types.Const)
	if !ok {
		return nil, fmt.Errorf("%s declares no as_of kind %s, the kind on which its as_of gate reads at a cut", api.PkgPath, asOfAnswersKind)
	}
	r := readClass{info: api.TypesInfo, funcs: map[*types.Func]*ast.FuncDecl{}, vars: map[types.Object]ast.Expr{}}
	kind := answers.Type()
	switch b, _ := kind.Underlying().(*types.Basic); {
	case b != nil && b.Info()&types.IsInteger != 0:
		r.domain = []constant.Value{constant.MakeInt64(0)}
	case b != nil && b.Info()&types.IsString != 0:
		r.domain = []constant.Value{constant.MakeString("")}
	default:
		return nil, fmt.Errorf("the as_of kind %s is of type %s, neither an integer nor a string", asOfAnswersKind, kind)
	}
	scope := api.Types.Scope()
	for _, name := range scope.Names() {
		if c, ok := scope.Lookup(name).(*types.Const); ok && types.Identical(c.Type(), kind) {
			r.domain = append(r.domain, c.Val())
		}
	}
	for _, f := range api.Syntax {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if fn, ok := api.TypesInfo.Defs[d.Name].(*types.Func); ok && d.Body != nil {
					r.funcs[fn] = d
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok && len(vs.Values) == len(vs.Names) {
						for i, name := range vs.Names {
							r.vars[api.TypesInfo.Defs[name]] = vs.Values[i]
						}
					}
				}
			}
		}
	}
	out := map[string]bool{}
	var failed []string
	for i, f := range api.Syntax {
		if !strings.HasPrefix(filepath.Base(api.CompiledGoFiles[i]), "route_") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			named, ok := types.Unalias(api.TypesInfo.TypeOf(lit)).(*types.Named)
			if !ok || named.Obj().Name() != "routeDecl" && named.Obj().Name() != "routeRow" {
				return true
			}
			var route routegraph.Route
			var read ast.Expr
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				switch key.Name {
				case "Method", "Pattern":
					if tv := api.TypesInfo.Types[kv.Value]; tv.Value != nil && tv.Value.Kind() == constant.String {
						if key.Name == "Method" {
							route.Method = constant.StringVal(tv.Value)
						} else {
							route.Pattern = constant.StringVal(tv.Value)
						}
					}
				case "Versions":
					if id, ok := kv.Value.(*ast.Ident); ok {
						route.Versions = id.Name
					}
				case "Read":
					read = kv.Value
				}
			}
			if route.Method == "" || route.Pattern == "" || read == nil {
				return true
			}
			r.class = api.TypesInfo.TypeOf(read)
			kinds, err := r.expr(read, nil, 0)
			if err != nil {
				failed = append(failed, fmt.Sprintf("%s %s at %s: %v", route.Method, route.Pattern, api.Fset.Position(read.Pos()), err))
				return true
			}
			if slices.ContainsFunc(kinds, func(k constant.Value) bool { return constant.Compare(k, token.EQL, answers.Val()) }) {
				for _, p := range route.FullPatterns() {
					out[route.Method+" "+p] = true
				}
			}
			return true
		})
	}
	if len(failed) > 0 {
		return nil, fmt.Errorf("the census cannot read the read class of %d routes, so it cannot tell whether each reads at a cut: give it a read class it reads (readClass):\n\t%s", len(failed), strings.Join(failed, "\n\t"))
	}
	return out, nil
}

// readClass reads the as_of kinds a read class (api's readEntry, class) can hold, its AsOf field:
// a composite literal's, a package variable's initializer's, a field of a value it does not follow
// (such as the class of the route another route file declares) as any kind (domain), and a call
// of a function of api as each kind its return statements give, run once for each kind of each
// class argument: an if whose condition compares a class's AsOf with a kind takes the branch it
// decides, else both; an assignment sets a class's AsOf to a kind, or a class variable to each
// kind its value can hold. Any other read class, or statement in a function it runs, it cannot
// read.
type readClass struct {
	info   *types.Info
	funcs  map[*types.Func]*ast.FuncDecl
	vars   map[types.Object]ast.Expr
	domain []constant.Value
	class  types.Type
}

// readDepth bounds how deep readClass follows calls.
const readDepth = 8

func (r *readClass) expr(e ast.Expr, env map[types.Object]constant.Value, depth int) ([]constant.Value, error) {
	if depth > readDepth {
		return nil, fmt.Errorf("its calls nest past %d", readDepth)
	}
	switch v := e.(type) {
	case *ast.ParenExpr:
		return r.expr(v.X, env, depth)
	case *ast.CompositeLit:
		for _, elt := range v.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "AsOf" {
					if tv := r.info.Types[kv.Value]; tv.Value != nil {
						return []constant.Value{tv.Value}, nil
					}
					return nil, fmt.Errorf("its AsOf, %s, is no constant", types.ExprString(kv.Value))
				}
			}
		}
		return r.domain[:1], nil
	case *ast.Ident:
		obj := r.info.Uses[v]
		if kind, ok := env[obj]; ok {
			return []constant.Value{kind}, nil
		}
		if init, ok := r.vars[obj]; ok {
			return r.expr(init, nil, depth+1)
		}
	case *ast.SelectorExpr:
		if sel := r.info.Selections[v]; sel != nil && sel.Kind() == types.FieldVal {
			return r.domain, nil
		}
	case *ast.CallExpr:
		var callee *types.Func
		switch fun := ast.Unparen(v.Fun).(type) {
		case *ast.Ident:
			callee, _ = r.info.Uses[fun].(*types.Func)
		case *ast.SelectorExpr:
			callee, _ = r.info.Uses[fun.Sel].(*types.Func)
		}
		decl := r.funcs[callee]
		if decl == nil {
			return nil, fmt.Errorf("it calls %s, whose body it does not hold", types.ExprString(v.Fun))
		}
		envs := []map[types.Object]constant.Value{{}}
		i := 0
		for _, field := range decl.Type.Params.List {
			for _, name := range field.Names {
				param := r.info.Defs[name]
				if i < len(v.Args) && param != nil && types.Identical(param.Type(), r.class) {
					kinds, err := r.expr(v.Args[i], env, depth+1)
					if err != nil {
						return nil, err
					}
					var next []map[types.Object]constant.Value
					for _, e := range envs {
						for _, kind := range kinds {
							bound := maps.Clone(e)
							bound[param] = kind
							next = append(next, bound)
						}
					}
					envs = next
				}
				i++
			}
		}
		var out []constant.Value
		for _, e := range envs {
			kinds, err := r.block(decl.Body.List, e, depth+1)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", decl.Name.Name, err)
			}
			out = append(out, kinds...)
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s is no read class it reads", types.ExprString(e))
}

// block is each kind stmts, a function's statements from one on, can return under env.
func (r *readClass) block(stmts []ast.Stmt, env map[types.Object]constant.Value, depth int) ([]constant.Value, error) {
	env = maps.Clone(env)
	for i, st := range stmts {
		rest := stmts[i+1:]
		switch s := st.(type) {
		case *ast.ReturnStmt:
			if len(s.Results) != 1 {
				return nil, errors.New("a return gives no one read class")
			}
			return r.expr(s.Results[0], env, depth)
		case *ast.IfStmt:
			if s.Init != nil {
				return nil, errors.New("an if runs a statement first")
			}
			var elseList []ast.Stmt
			switch e := s.Else.(type) {
			case *ast.BlockStmt:
				elseList = e.List
			case *ast.IfStmt:
				elseList = []ast.Stmt{e}
			}
			var out []constant.Value
			decided := r.cond(s.Cond, env)
			for _, branch := range []struct {
				taken bool
				list  []ast.Stmt
			}{{decided != condFalse, s.Body.List}, {decided != condTrue, elseList}} {
				if !branch.taken {
					continue
				}
				kinds, err := r.block(append(slices.Clone(branch.list), rest...), env, depth)
				if err != nil {
					return nil, err
				}
				out = append(out, kinds...)
			}
			return out, nil
		case *ast.AssignStmt:
			for j, lhs := range s.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "AsOf" {
					id, _ := sel.X.(*ast.Ident)
					_, tracked := env[r.info.Uses[id]]
					if id == nil || !tracked || len(s.Rhs) != len(s.Lhs) || r.info.Types[s.Rhs[j]].Value == nil {
						return nil, fmt.Errorf("it sets %s to what it cannot read", types.ExprString(lhs))
					}
					env[r.info.Uses[id]] = r.info.Types[s.Rhs[j]].Value
					continue
				}
				id, ok := lhs.(*ast.Ident)
				if !ok || r.info.ObjectOf(id) == nil || !types.Identical(r.info.ObjectOf(id).Type(), r.class) {
					continue
				}
				if len(s.Lhs) != 1 || len(s.Rhs) != 1 {
					return nil, fmt.Errorf("it sets %s among other values", id.Name)
				}
				kinds, err := r.expr(s.Rhs[0], env, depth)
				if err != nil {
					return nil, err
				}
				var out []constant.Value
				for _, kind := range kinds {
					bound := maps.Clone(env)
					bound[r.info.ObjectOf(id)] = kind
					got, err := r.block(rest, bound, depth)
					if err != nil {
						return nil, err
					}
					out = append(out, got...)
				}
				return out, nil
			}
		default:
			return nil, fmt.Errorf("it runs %T, which it does not read", st)
		}
	}
	return nil, nil
}

const (
	condFalse = iota
	condTrue
	condUnknown
)

// cond is whether e holds under env: condTrue, condFalse, or condUnknown where it compares
// anything but a class's AsOf with a kind.
func (r *readClass) cond(e ast.Expr, env map[types.Object]constant.Value) int {
	switch v := e.(type) {
	case *ast.ParenExpr:
		return r.cond(v.X, env)
	case *ast.UnaryExpr:
		if c := r.cond(v.X, env); v.Op == token.NOT && c != condUnknown {
			return 1 - c
		}
	case *ast.BinaryExpr:
		switch v.Op {
		case token.LAND, token.LOR:
			l, rr := r.cond(v.X, env), r.cond(v.Y, env)
			short := condFalse
			if v.Op == token.LOR {
				short = condTrue
			}
			switch {
			case l == short || rr == short:
				return short
			case l == condUnknown || rr == condUnknown:
				return condUnknown
			}
			return 1 - short
		case token.EQL, token.NEQ:
			a, aok := r.value(v.X, env)
			b, bok := r.value(v.Y, env)
			if aok && bok {
				if constant.Compare(a, token.EQL, b) == (v.Op == token.EQL) {
					return condTrue
				}
				return condFalse
			}
		}
	}
	return condUnknown
}

// value is the kind e holds under env: a class's AsOf, or a constant.
func (r *readClass) value(e ast.Expr, env map[types.Object]constant.Value) (constant.Value, bool) {
	if sel, ok := ast.Unparen(e).(*ast.SelectorExpr); ok && sel.Sel.Name == "AsOf" {
		if id, ok := sel.X.(*ast.Ident); ok {
			kind, held := env[r.info.Uses[id]]
			return kind, held
		}
		return nil, false
	}
	tv := r.info.Types[e]
	return tv.Value, tv.Value != nil
}

// censusSchema is what the census can name: what the migrations in dir leave (schemaOf), and the
// migration runner's own table (migrationVersionsTable), which B's statements read like any table:
// the store's health check reads its newest version, and a document step's catch-up, a post's
// history read at a cut and the comments, messages and projects shadows the time a migration
// applied. A function's body that reads that table is read again with it (resolve).
func censusSchema(dir string, pkgs []*packages.Package) (migrated, error) {
	sch, err := schemaOf(dir)
	if err != nil {
		return migrated{}, err
	}
	name, versions, err := migrationVersionsTable(pkgs)
	if err != nil {
		return migrated{}, err
	}
	sch.tables[name] = versions
	sch.resolve()
	return sch, nil
}

// migrationVersionsTable is the table the migration runner records Dispatch's applied migrations in
// (store's versionTable), which no migration creates, and the columns its create statement in the
// store's source declares by name.
func migrationVersionsTable(pkgs []*packages.Package) (name string, columns map[string]bool, err error) {
	for _, p := range pkgs {
		if p.PkgPath != modulePath+"/internal/dispatch/store" {
			continue
		}
		c, ok := p.Types.Scope().Lookup("versionTable").(*types.Const)
		if !ok || c.Val().Kind() != constant.String {
			break
		}
		name = constant.StringVal(c.Val())
		create := regexp.MustCompile(`(?is)create table if not exists ` + regexp.QuoteMeta(name) + `\s*\((.*)`)
		for _, f := range p.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING || columns != nil {
					return columns == nil
				}
				text, err := strconv.Unquote(lit.Value)
				if m := create.FindStringSubmatch(text); err == nil && m != nil {
					columns = map[string]bool{}
					for _, def := range regexp.MustCompile(`(?m)^\s*([a-z_][a-z0-9_]*)\s+[a-z]`).FindAllStringSubmatch(m[1], -1) {
						columns[def[1]] = true
					}
				}
				return columns == nil
			})
		}
		if len(columns) == 0 {
			return "", nil, fmt.Errorf("internal/dispatch/store holds no create statement of %s whose columns the census can read", name)
		}
		return name, columns, nil
	}
	return "", nil, errors.New("internal/dispatch/store declares no versionTable, the table its migration runner records Dispatch's migrations in")
}

// shadowCut is the cut the census binds a read to: every cut gives the same tables, keys and
// constants, so one fixed cut keeps the census's bytes the same from run to run.
var shadowCut = asof.CutAt(time.Unix(0, 0))

// shadowSites is the sites of the read st holds of a shadowed table (asof.ShadowedTables) when a
// route reads at a cut. The store then sends each statement bound to the cut (asof.Bind), the
// table's shadow in front of it, so st's read is the shadow's: bound is a statement that reads the
// table as st does, by its keys, its prefix columns and its constants, bound as the store binds
// it, and the classifier carries those filters into the shadow's read of each table it copies a
// column of row for row (cteBase). A prefix column is filtered as a key and named a prefix again.
// sch is the tables and views the census can name, the migration runner's own table among them
// (migrationVersionsTable). It fails where bound does not parse, or names a table or view sch does
// not hold, which the classifier would drop.
func shadowSites(st site, sch migrated) (sites []site, bound string, err error) {
	var where []string
	n := 0
	member := func(key string) string {
		col, json, held := strings.Cut(key, ".")
		if held {
			return "t." + col + "->>'" + strings.ReplaceAll(json, "'", "''") + "'"
		}
		return "t." + col
	}
	for _, key := range append(slices.Clone(st.Keys), st.Prefix...) {
		n++
		where = append(where, member(key)+" = $"+strconv.Itoa(n))
	}
	for _, key := range slices.Sorted(maps.Keys(st.Match)) {
		var consts []string
		for _, k := range st.Match[key] {
			consts = append(consts, "'"+strings.ReplaceAll(k, "'", "''")+"'")
		}
		where = append(where, member(key)+" in ("+strings.Join(consts, ", ")+")")
	}
	sql := "select * from " + st.Table + " t"
	if len(where) > 0 {
		sql += " where " + strings.Join(where, " and ")
	}
	if bound, err = asof.Bind(sql, shadowCut); err != nil {
		return nil, sql, fmt.Errorf("%s: the read of %s at a cut: %w", st.Pos, st.Table, err)
	}
	tree, err := parseJSON(bound)
	if err != nil {
		return nil, bound, fmt.Errorf("%s: the read of %s at a cut does not parse: %w", st.Pos, st.Table, err)
	}
	read, unknown := classifyRead(st.Pos, tree, sch, true)
	if len(unknown) > 0 {
		return nil, bound, fmt.Errorf("%s: the shadow of %s reads %s, which no migration and no migration runner creates, so the census cannot name the rows it reads there", st.Pos, st.Table, strings.Join(unknown, ", "))
	}
	for _, s := range read {
		if s.Table == st.Table && s.Rule == "keyed" {
			for _, p := range st.Prefix {
				if at := slices.Index(s.Keys, p); at >= 0 {
					s.Keys = slices.Delete(slices.Clone(s.Keys), at, at+1)
					s.Prefix = append(s.Prefix, p)
				}
			}
			if len(s.Keys) == 0 {
				s.Keys = nil
			}
		}
		sites = append(sites, s)
	}
	return sites, bound, nil
}

// initCallees is each module function called in the initializer of a module global fn reads, or of
// a global such an initializer reads, through any number of them: a statement fn sends from that
// global runs those functions' text, which the census reads where it is written, so they count
// among fn's successors.
func initCallees(prog *ssa.Program, fn *ssa.Function, globals map[types.Object]globalSource) []*ssa.Function {
	var next []*ssa.Function
	seen := map[types.Object]bool{}
	var queue []types.Object
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			for _, op := range instr.Operands(nil) {
				if op == nil || *op == nil {
					continue
				}
				if g, ok := (*op).(*ssa.Global); ok && !seen[g.Object()] {
					seen[g.Object()] = true
					queue = append(queue, g.Object())
				}
			}
		}
	}
	for ; len(queue) > 0; queue = queue[1:] {
		src, ok := globals[queue[0]]
		if !ok {
			continue
		}
		ast.Inspect(src.expr, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if callee := calleeOf(src.info, n); callee != nil {
					if f := prog.FuncValue(callee); f != nil {
						next = append(next, f)
					}
				}
			case *ast.Ident:
				if o := src.info.Uses[n]; o != nil && !seen[o] {
					if _, global := globals[o]; global {
						seen[o] = true
						queue = append(queue, o)
					}
				}
			}
			return true
		})
	}
	return next
}

func renderGlobals(pkgs []*packages.Package) map[types.Object]string {
	out := map[types.Object]string{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.VAR && gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						if obj := p.TypesInfo.Defs[name]; obj != nil && i < len(vs.Values) && isString(obj.Type()) {
							out[obj] = render(p.TypesInfo, vs.Values[i], out)
						}
					}
				}
			}
		}
	}
	return out
}

// looksSQL reports whether s reads as SQL: a verb and a clause of a statement, or a call of a
// function the migrations leave (called, migrated.called; nil where the census reads none), as an
// access clause handed to another statement is, whose reads are the function's, held where its
// text is rendered.
func looksSQL(s string, called *regexp.Regexp) bool {
	return len(s) >= 12 && (sqlVerb.MatchString(s) && sqlClause.MatchString(s) || called != nil && called.MatchString(s))
}

func isString(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsString != 0
}

// sprintfText is format with each verb replaced by the text of the argument it formats, as
// fmt.Sprintf takes them: in order, or from the one an explicit index ([n]) names and on from
// there; %% is %, and a verb past the arguments stays as written.
func sprintfText(format string, args []string) string {
	next := 0
	return verbRE.ReplaceAllStringFunc(format, func(verb string) string {
		if verb == "%%" {
			return "%"
		}
		if index := verbRE.FindStringSubmatch(verb)[1]; index != "" {
			n, _ := strconv.Atoi(index)
			next = n - 1
		}
		if next < 0 || next >= len(args) {
			return verb
		}
		next++
		return args[next-1]
	})
}

// render is the text of a string expression: constants, concatenations, fmt.Sprintf and
// strings.Join of a literal list read through, a module global as renderGlobals rendered it, and
// every other part as ⟨its source⟩.
func render(info *types.Info, e ast.Expr, globals map[types.Object]string) string {
	if tv, ok := info.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value)
	}
	switch v := e.(type) {
	case *ast.ParenExpr:
		return render(info, v.X, globals)
	case *ast.BinaryExpr:
		if v.Op == token.ADD {
			return render(info, v.X, globals) + render(info, v.Y, globals)
		}
	case *ast.Ident:
		if s, ok := globals[info.Uses[v]]; ok {
			return s
		}
	case *ast.SelectorExpr:
		if s, ok := globals[info.Uses[v.Sel]]; ok {
			return s
		}
	case *ast.CallExpr:
		var callee *types.Func
		switch fun := v.Fun.(type) {
		case *ast.SelectorExpr:
			callee, _ = info.Uses[fun.Sel].(*types.Func)
		case *ast.Ident:
			callee, _ = info.Uses[fun].(*types.Func)
		}
		if callee != nil && callee.Pkg() != nil {
			switch callee.Pkg().Path() + "." + callee.Name() {
			case "fmt.Sprintf":
				if len(v.Args) > 0 {
					args := make([]string, len(v.Args)-1)
					for i, arg := range v.Args[1:] {
						args[i] = render(info, arg, globals)
					}
					return sprintfText(render(info, v.Args[0], globals), args)
				}
			case "strings.Join":
				if lit, ok := v.Args[0].(*ast.CompositeLit); ok && len(v.Args) == 2 {
					parts := make([]string, len(lit.Elts))
					for i, elt := range lit.Elts {
						parts[i] = render(info, elt, globals)
					}
					return strings.Join(parts, render(info, v.Args[1], globals))
				}
			}
		}
	}
	return "⟨" + types.ExprString(e) + "⟩"
}

// renderer reads a string expression as each text it can take: render's reading, and besides each
// local variable of the enclosing function, and a parameter a call binds that the body assigns, as
// each value its assignments give it (a value, alone and with what += appends to it, or the result
// a call of several gives it), each module global as each text its initializer can take (global),
// each field of a struct value as each composite literal it can be gives it (field, literalsOf),
// and each call of a module function as each value its return statements give, its parameters
// bound to the call's arguments, but for opaque's. A part it cannot read, or one of more than
// maxVariants texts, is render's reading of it. walks is, by module function, its parameter that
// is a part_of walk's start (walkStartParams); structs and varStructs are moduleStructs', calls and
// escapes moduleCalls'; position names a position as the census does. choices caches
// structChoices by body, bound paramTexts by function and siteBound its call paths kept apart
// (bindParams), reassigns written by body and parameter, binding holds each function being
// bound, and unbound is why each parameter paramTexts leaves out is left out; trace, while a
// statement is read, is each field (fieldName) and parameter it reads by a closed set, with that
// set's texts. called is a call of a function the migrations leave (migrated.called), which makes
// a text SQL (looksSQL), and place a position's file, line and column (statement.place).
type renderer struct {
	globals     map[types.Object]string
	globalExprs map[types.Object]globalSource
	funcs       map[*types.Func]funcSource
	walks       map[*types.Func]int
	structs     map[*types.TypeName]*structSource
	varStructs  map[types.Object]structLiteral
	calls       map[*types.Func][]callSite
	escapes     map[*types.Func]token.Pos
	position    func(token.Pos) string
	place       func(token.Pos) string
	choices     map[ast.Node][]choiceKey
	expanded    map[*ast.CompositeLit][]structLiteral
	expanding   map[*ast.CompositeLit]bool
	bound       map[boundKey]map[types.Object][]string
	siteBound   map[boundKey][]map[types.Object][]string
	binding     map[boundKey]bool
	reassigns   map[reassignKey]bool
	unbound     map[unboundKey]string
	trace       map[string][]string
	called      *regexp.Regexp
}

// placeOf is pos's file, line and column as r.place names them, or pos's position as rel names
// it where r has no place.
func (r *renderer) placeOf(pos token.Pos, rel func(token.Pos) string) string {
	if r.place != nil {
		return r.place(pos)
	}
	return rel(pos)
}

// structSource is every composite literal of one module struct type that names a field, each read
// in the function it is written in; the fields that hold another value somewhere, each by the
// first position that gives it one: a statement that assigns it or takes its address, or, for
// every field (""), a literal that names its fields by position; the first call or generic
// instance that a value of the type goes to by reference, or comes from, where the census cannot
// follow it (taken, takenBy naming the call or the instance, and why takenWhy), which can give
// every field another value; and whether some value of the type holds every field's zero value
// (zero): a literal that names none, a variable declared without a value, or new's.
type structSource struct {
	lits     []structLiteral
	open     map[string]token.Pos
	taken    token.Pos
	takenBy  string
	takenWhy string
	zero     bool
}

// openAt is the first position that gives field another value than a literal of the type does, a
// statement's, a literal's that names its fields by position, or a call's the census does not
// read (taken), and whether there is one.
func (s *structSource) openAt(field string) (token.Pos, bool) {
	if s == nil {
		return token.NoPos, false
	}
	if at, ok := s.open[field]; ok {
		return at, true
	}
	if at, ok := s.open[""]; ok {
		return at, true
	}
	return s.taken, s.taken.IsValid()
}

// moduleStructs is, by module struct type, its literals and its open fields (structSource), and,
// by package variable a composite literal initializes, that literal.
func moduleStructs(pkgs []*packages.Package) (map[*types.TypeName]*structSource, map[types.Object]structLiteral) {
	structs := map[*types.TypeName]*structSource{}
	vars := map[types.Object]structLiteral{}
	source := func(tn *types.TypeName) *structSource {
		if structs[tn] == nil {
			structs[tn] = &structSource{open: map[string]token.Pos{}}
		}
		return structs[tn]
	}
	external := externalFuncValues(pkgs)
	escapes := typeParamEscapes(pkgs, external)
	for _, p := range pkgs {
		info := p.TypesInfo
		open := func(tn *types.TypeName, field string, at token.Pos) {
			if _, held := source(tn).open[field]; !held {
				source(tn).open[field] = at
			}
		}
		openField := func(e ast.Expr) {
			sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
			if !ok {
				return
			}
			if s, ok := info.Selections[sel]; ok && s.Kind() == types.FieldVal {
				if tn := namedStruct(info.TypeOf(sel.X)); tn != nil {
					open(tn, sel.Sel.Name, sel.Pos())
				}
			}
		}
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				sc := renderScope{info: info, visiting: map[types.Object]bool{}}
				switch d := decl.(type) {
				case *ast.FuncDecl:
					sc.body = d.Body
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if vs, ok := spec.(*ast.ValueSpec); ok && len(vs.Values) == 0 && vs.Type != nil {
							if tn := namedStruct(info.TypeOf(vs.Type)); tn != nil {
								source(tn).zero = true
							}
						}
						vs, ok := spec.(*ast.ValueSpec)
						if !ok || d.Tok != token.VAR || len(vs.Values) != len(vs.Names) {
							continue
						}
						for i, name := range vs.Names {
							value := ast.Unparen(vs.Values[i])
							if u, ok := value.(*ast.UnaryExpr); ok && u.Op == token.AND {
								value = u.X
							}
							if lit, ok := value.(*ast.CompositeLit); ok && info.Defs[name] != nil {
								vars[info.Defs[name]] = structLiteral{lit, sc}
							}
						}
					}
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					switch v := n.(type) {
					case *ast.CompositeLit:
						tn := namedStruct(info.TypeOf(v))
						if tn == nil {
							return true
						}
						for _, elt := range v.Elts {
							if _, keyed := elt.(*ast.KeyValueExpr); !keyed {
								open(tn, "", elt.Pos())
							}
						}
						if len(v.Elts) > 0 {
							source(tn).lits = append(source(tn).lits, structLiteral{v, sc})
						} else {
							source(tn).zero = true
						}
					case *ast.DeclStmt:
						if gen, ok := v.Decl.(*ast.GenDecl); ok {
							for _, spec := range gen.Specs {
								if vs, ok := spec.(*ast.ValueSpec); ok && len(vs.Values) == 0 && vs.Type != nil {
									if tn := namedStruct(info.TypeOf(vs.Type)); tn != nil {
										source(tn).zero = true
									}
								}
							}
						}
					case *ast.CallExpr:
						if id, ok := ast.Unparen(v.Fun).(*ast.Ident); ok && id.Name == "new" && len(v.Args) == 1 {
							if _, builtin := info.Uses[id].(*types.Builtin); builtin {
								if tn := namedStruct(info.TypeOf(v.Args[0])); tn != nil {
									source(tn).zero = true
								}
							}
						}
						name, kind := calleeReading(info, v, external)
						take := func(by, why string) func(*types.TypeName) {
							return func(tn *types.TypeName) {
								if s := source(tn); !s.taken.IsValid() {
									s.taken, s.takenBy, s.takenWhy = v.Pos(), "the call of "+by, why
								}
							}
						}
						switch kind {
						case calleeUnread:
							for _, arg := range v.Args {
								structsReached(info.TypeOf(arg), false, map[types.Type]bool{}, take(name, "whose body the census does not read"))
							}
							structsReached(info.TypeOf(v), true, map[types.Type]bool{}, take(name, "whose body the census does not read"))
						case calleeModule:
							sig, _ := info.TypeOf(v.Fun).Underlying().(*types.Signature)
							for i, arg := range v.Args {
								if p := paramType(sig, i, v.Ellipsis.IsValid()); p != nil && isEmptyInterface(p) {
									structsReached(info.TypeOf(arg), false, map[types.Type]bool{}, take(name, "which takes it as "+p.String()+" and so can hand it to any call"))
								}
							}
						}
					case *ast.Ident:
						generic, params, ok := instanceOf(info, v)
						if !ok {
							return true
						}
						args := info.Instances[v].TypeArgs
						for i := range min(params.Len(), args.Len()) {
							e, ok := escapes[params.At(i)]
							if !ok {
								continue
							}
							structsReached(args.At(i), e.ref, map[types.Type]bool{}, func(tn *types.TypeName) {
								if s := source(tn); !s.taken.IsValid() {
									s.taken, s.takenBy, s.takenWhy = v.Pos(), "the instance of "+generic, "which hands its type parameter "+params.At(i).Obj().Name()+" to "+e.why
								}
							})
						}
					case *ast.AssignStmt:
						for _, lhs := range v.Lhs {
							openField(lhs)
						}
					case *ast.IncDecStmt:
						openField(v.X)
					case *ast.UnaryExpr:
						if v.Op == token.AND {
							openField(v.X)
						}
					}
					return true
				})
			}
		}
	}
	return structs, vars
}

// carriers are the standard-library packages whose functions hold, hand back, order, compare or
// print the values they are given and write no field of one, as their documentation states; fmt
// is one too but for its Scan functions, which write through the pointers they are given. errors
// is none, since errors.As sets its target.
var carriers = map[string]bool{
	"bytes": true, "cmp": true, "context": true, "iter": true, "log": true, "log/slog": true,
	"maps": true, "slices": true, "sort": true, "strconv": true, "strings": true, "sync": true,
	"sync/atomic": true, "time": true,
}

// calleeKind is how the census reads the body of the function a call calls: calleeModule, a
// function of the module, a method of an interface the module declares, whose implementations the
// census reads as its walk does, or a function value of a type no function of another module the
// module names as a value has (externalFuncValues); calleeUnread, a function of another module but
// a carrier, a method of an interface another module declares, or any other function value;
// calleeNone, a builtin, a conversion or a carrier.
type calleeKind int

const (
	calleeNone calleeKind = iota
	calleeModule
	calleeUnread
)

// calleeReading names the function call calls and how the census reads its body (calleeKind).
func calleeReading(info *types.Info, call *ast.CallExpr, external []*types.Signature) (string, calleeKind) {
	if tv, ok := info.Types[call.Fun]; ok && tv.IsType() {
		return "", calleeNone
	}
	fun := ast.Unparen(call.Fun)
	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = f.X
	case *ast.IndexListExpr:
		fun = f.X
	}
	var id *ast.Ident
	switch f := fun.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	}
	if id != nil {
		switch obj := info.Uses[id].(type) {
		case *types.Builtin:
			return "", calleeNone
		case *types.Func:
			inModule := func(p *types.Package) bool { return p != nil && strings.HasPrefix(p.Path(), modulePath) }
			if recv := obj.Type().(*types.Signature).Recv(); recv != nil && types.IsInterface(recv.Type()) {
				if named, ok := types.Unalias(recv.Type()).(*types.Named); ok && inModule(named.Obj().Pkg()) {
					return obj.FullName(), calleeModule
				}
				return "the interface method " + obj.FullName(), calleeUnread
			}
			switch {
			case inModule(obj.Pkg()):
				return obj.FullName(), calleeModule
			case obj.Pkg() != nil && (carriers[obj.Pkg().Path()] || obj.Pkg().Path() == "fmt" && !strings.Contains(strings.ToLower(obj.Name()), "scan")):
				return "", calleeNone
			}
			return obj.FullName(), calleeUnread
		}
	}
	if sig, ok := info.TypeOf(call.Fun).Underlying().(*types.Signature); ok && !slices.ContainsFunc(external, func(e *types.Signature) bool { return types.Identical(e, sig) }) {
		return "the function value " + types.ExprString(call.Fun), calleeModule
	}
	return "the function value " + types.ExprString(call.Fun), calleeUnread
}

// externalFuncValues is the signature of each function of another module, a carrier's but fmt's
// Scan functions among them, that the module names other than as a call: a function value whose
// type is none of these is one the module makes itself, a function or a literal whose body the
// census reads.
func externalFuncValues(pkgs []*packages.Package) []*types.Signature {
	var out []*types.Signature
	for _, p := range pkgs {
		called := map[*ast.Ident]bool{}
		for _, f := range p.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				fun := ast.Unparen(call.Fun)
				switch f := fun.(type) {
				case *ast.IndexExpr:
					fun = f.X
				case *ast.IndexListExpr:
					fun = f.X
				}
				switch f := fun.(type) {
				case *ast.Ident:
					called[f] = true
				case *ast.SelectorExpr:
					called[f.Sel] = true
				}
				return true
			})
		}
		for id, obj := range p.TypesInfo.Uses {
			fn, ok := obj.(*types.Func)
			if !ok || called[id] || fn.Pkg() == nil || strings.HasPrefix(fn.Pkg().Path(), modulePath) {
				continue
			}
			out = append(out, fn.Type().(*types.Signature))
		}
	}
	return out
}

// paramType is the type of the parameter of sig the call's argument at index takes, a variadic
// one's element where the call does not spread a slice into it; nil past the parameters.
func paramType(sig *types.Signature, index int, spread bool) types.Type {
	if sig == nil {
		return nil
	}
	params := sig.Params()
	switch {
	case sig.Variadic() && index >= params.Len()-1:
		last := params.At(params.Len() - 1).Type()
		if spread {
			return last
		}
		return last.(*types.Slice).Elem()
	case index < params.Len():
		return params.At(index).Type()
	}
	return nil
}

// isEmptyInterface reports whether t is an interface with no method, such as any, but not a type
// parameter: a value a call takes as one is handled by its dynamic type, so the call can hand it to
// any other. A value a type parameter takes is read by the instances of the generic code
// (typeParamEscapes).
func isEmptyInterface(t types.Type) bool {
	if _, ok := t.(*types.TypeParam); ok {
		return false
	}
	i, ok := t.Underlying().(*types.Interface)
	return ok && i.Empty()
}

// structsReached calls visit with each module struct type t reaches by reference: through a
// pointer, a slice, a map or a channel, or t itself where ref is true, and the field types of each
// struct it reaches so.
func structsReached(t types.Type, ref bool, seen map[types.Type]bool, visit func(*types.TypeName)) {
	typesReached(t, ref, seen, func(t types.Type, ref bool) {
		if tn := namedStruct(t); tn != nil && ref {
			visit(tn)
		}
	})
}

// typesReached calls visit with each named type and type parameter t reaches, and whether by
// reference, as structsReached reads them.
func typesReached(t types.Type, ref bool, seen map[types.Type]bool, visit func(types.Type, bool)) {
	if t == nil || seen[t] {
		return
	}
	seen[t] = true
	switch t := t.(type) {
	case *types.Tuple:
		for i := range t.Len() {
			typesReached(t.At(i).Type(), ref, seen, visit)
		}
	case *types.Pointer:
		typesReached(t.Elem(), true, seen, visit)
	case *types.Slice:
		typesReached(t.Elem(), true, seen, visit)
	case *types.Map:
		typesReached(t.Key(), true, seen, visit)
		typesReached(t.Elem(), true, seen, visit)
	case *types.Chan:
		typesReached(t.Elem(), true, seen, visit)
	case *types.Array:
		typesReached(t.Elem(), ref, seen, visit)
	case *types.Alias:
		typesReached(types.Unalias(t), ref, seen, visit)
	case *types.TypeParam:
		visit(t, ref)
	case *types.Named:
		visit(t, ref)
		typesReached(t.Underlying(), ref, seen, visit)
	case *types.Struct:
		for i := range t.NumFields() {
			typesReached(t.Field(i).Type(), ref, seen, visit)
		}
	}
}

// paramEscape is how a value of a type parameter reaches a call whose body the census does not
// read: ref where it does so by reference whatever type an instance gives the parameter (a pointer
// to the value, say), else only where that type is itself a reference; why names the way.
type paramEscape struct {
	ref bool
	why string
}

// typeParamEscapes is, by type parameter of a generic function or type of the module, how a value
// of it reaches a call whose body the census does not read, or a module function that takes it as
// an empty interface, as moduleStructs reads those calls: in the generic code itself, or through an
// instance of other generic code it makes with the parameter. A method's receiver type parameter
// stands for its type's.
func typeParamEscapes(pkgs []*packages.Package, external []*types.Signature) map[*types.TypeParam]paramEscape {
	recv := map[*types.TypeParam]*types.TypeParam{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv == nil {
					continue
				}
				fn, ok := p.TypesInfo.Defs[fd.Name].(*types.Func)
				if !ok {
					continue
				}
				sig := fn.Type().(*types.Signature)
				t := types.Unalias(sig.Recv().Type())
				if ptr, ok := t.(*types.Pointer); ok {
					t = types.Unalias(ptr.Elem())
				}
				named, ok := t.(*types.Named)
				if !ok {
					continue
				}
				for i := range sig.RecvTypeParams().Len() {
					recv[sig.RecvTypeParams().At(i)] = named.Origin().TypeParams().At(i)
				}
			}
		}
	}
	key := func(tp *types.TypeParam) *types.TypeParam {
		if of, ok := recv[tp]; ok {
			return of
		}
		return tp
	}
	out := map[*types.TypeParam]paramEscape{}
	for changed := true; changed; {
		changed = false
		reach := func(t types.Type, ref bool, why string) {
			typesReached(t, ref, map[types.Type]bool{}, func(t types.Type, ref bool) {
				tp, ok := t.(*types.TypeParam)
				if !ok {
					return
				}
				tp = key(tp)
				e, held := out[tp]
				if held && (e.ref || !ref) {
					return
				}
				if !held {
					e.why = why
				}
				e.ref = e.ref || ref
				out[tp] = e
				changed = true
			})
		}
		for _, p := range pkgs {
			info := p.TypesInfo
			for _, f := range p.Syntax {
				ast.Inspect(f, func(n ast.Node) bool {
					switch v := n.(type) {
					case *ast.CallExpr:
						name, kind := calleeReading(info, v, external)
						switch kind {
						case calleeUnread:
							why := "the call of " + name + ", whose body the census does not read"
							for _, arg := range v.Args {
								reach(info.TypeOf(arg), false, why)
							}
							reach(info.TypeOf(v), true, why)
						case calleeModule:
							sig, _ := info.TypeOf(v.Fun).Underlying().(*types.Signature)
							for i, arg := range v.Args {
								if p := paramType(sig, i, v.Ellipsis.IsValid()); p != nil && isEmptyInterface(p) {
									reach(info.TypeOf(arg), false, "the call of "+name+", which takes it as "+p.String()+" and so can hand it to any call")
								}
							}
						}
					case *ast.Ident:
						generic, params, ok := instanceOf(info, v)
						if !ok {
							return true
						}
						args := info.Instances[v].TypeArgs
						for i := range min(params.Len(), args.Len()) {
							if e, ok := out[key(params.At(i))]; ok {
								reach(args.At(i), e.ref, "the instance of "+generic+", which hands its type parameter "+params.At(i).Obj().Name()+" to "+e.why)
							}
						}
					}
					return true
				})
			}
		}
	}
	return out
}

// instanceOf is the name and the type parameters of the generic function or type id makes an
// instance of, and false where id makes none.
func instanceOf(info *types.Info, id *ast.Ident) (string, *types.TypeParamList, bool) {
	if _, ok := info.Instances[id]; !ok {
		return "", nil, false
	}
	switch obj := info.Uses[id].(type) {
	case *types.Func:
		return obj.Origin().FullName(), obj.Origin().Type().(*types.Signature).TypeParams(), true
	case *types.TypeName:
		if named, ok := types.Unalias(obj.Type()).(*types.Named); ok && obj.Pkg() != nil {
			return obj.Pkg().Path() + "." + obj.Name(), named.Origin().TypeParams(), true
		}
	}
	return "", nil, false
}

// namedStruct is the module struct type t is, or points to; nil for any other type.
func namedStruct(t types.Type) *types.TypeName {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := t.(*types.Named)
	if !ok {
		return nil
	}
	if _, ok := n.Underlying().(*types.Struct); !ok || n.Obj().Pkg() == nil || !strings.HasPrefix(n.Obj().Pkg().Path(), modulePath) {
		return nil
	}
	return n.Origin().Obj()
}

// globalSource is a module global's initializer and its package's types.
type globalSource struct {
	info *types.Info
	expr ast.Expr
}

// moduleGlobals is the initializer of each string global of pkgs.
func moduleGlobals(pkgs []*packages.Package) map[types.Object]globalSource {
	out := map[types.Object]globalSource{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.VAR {
					continue
				}
				for _, spec := range gen.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok && len(vs.Values) == len(vs.Names) {
						for i, name := range vs.Names {
							if obj := p.TypesInfo.Defs[name]; obj != nil && isString(obj.Type()) {
								out[obj] = globalSource{p.TypesInfo, vs.Values[i]}
							}
						}
					}
				}
			}
		}
	}
	return out
}

// global is each text the initializer of obj, a module global, can take; nil for any other object
// or a global being read.
func (r *renderer) global(sc renderScope, obj types.Object) []string {
	src, ok := r.globalExprs[obj]
	if !ok || sc.visiting[obj] {
		return nil
	}
	sc.visiting[obj] = true
	defer delete(sc.visiting, obj)
	return r.alts(renderScope{info: src.info, depth: sc.depth, visiting: sc.visiting, ownText: sc.ownText}, src.expr)
}

// opaque are the module functions whose text the renderer never reads into a caller's: each has a
// rebuild a caller's reading would undo, its walk keyed through the closure (StaleSQL,
// standingWalkSQL), or the prior-state check evaluates it in place of its rows (PersonClause,
// famMiscPersonClausePos). Its own statement is read where it is written.
var opaque = map[string]bool{
	modulePath + "/internal/dispatch/refs.standingWalkSQL": true,
	modulePath + "/internal/dispatch/refs.StaleSQL":        true,
	modulePath + "/internal/dispatch/access.PersonClause":  true,
}

type funcSource struct {
	info *types.Info
	decl *ast.FuncDecl
}

func moduleFuncs(pkgs []*packages.Package) map[*types.Func]funcSource {
	out := map[*types.Func]funcSource{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
					if fn, ok := p.TypesInfo.Defs[fd.Name].(*types.Func); ok {
						out[fn] = funcSource{p.TypesInfo, fd}
					}
				}
			}
		}
	}
	return out
}

// callSite is one call of a module function: its package's types, the call, and the body of the
// function it is written in and that function, both nil for a package variable's initializer.
type callSite struct {
	info *types.Info
	call *ast.CallExpr
	body ast.Node
	in   *types.Func
}

// moduleCalls is, by module function, each call of it, and, by function an expression names other
// than as the function a call calls, the first such position: such a function has no calls here,
// since what calls it then cannot all be read.
func moduleCalls(pkgs []*packages.Package) (map[*types.Func][]callSite, map[*types.Func]token.Pos) {
	calls := map[*types.Func][]callSite{}
	escapes := map[*types.Func]token.Pos{}
	for _, p := range pkgs {
		info := p.TypesInfo
		for _, f := range p.Syntax {
			for _, decl := range f.Decls {
				site := callSite{info: info}
				if fd, ok := decl.(*ast.FuncDecl); ok {
					site.body = fd.Body
					site.in, _ = info.Defs[fd.Name].(*types.Func)
				}
				called := map[*ast.Ident]bool{}
				ast.Inspect(decl, func(n ast.Node) bool {
					switch v := n.(type) {
					case *ast.CallExpr:
						var id *ast.Ident
						switch fun := ast.Unparen(v.Fun).(type) {
						case *ast.Ident:
							id = fun
						case *ast.SelectorExpr:
							id = fun.Sel
						}
						if fn, ok := info.Uses[id].(*types.Func); ok && id != nil {
							called[id] = true
							at := site
							at.call = v
							calls[fn.Origin()] = append(calls[fn.Origin()], at)
						}
					case *ast.Ident:
						if fn, ok := info.Uses[v].(*types.Func); ok && !called[v] {
							if _, held := escapes[fn.Origin()]; !held {
								escapes[fn.Origin()] = v.Pos()
							}
						}
					}
					return true
				})
			}
		}
	}
	for fn := range escapes {
		delete(calls, fn)
	}
	return calls, escapes
}

// at names pos as the census names a position, or "" where the renderer is given no way to.
func (r *renderer) at(pos token.Pos) string {
	if r.position == nil {
		return ""
	}
	return r.position(pos)
}

// callerDepth is how many calls up paramTexts reads a parameter's texts: a caller that passes on
// its own parameter is bound by its callers in turn.
const callerDepth = 3

// paramTexts is, by string parameter of fn, a function with no receiver, the texts every call of
// it passes there (bindParams); none for a method, or a function something names other than as a
// call, or that nothing calls, since its calls then cannot all be read.
func (r *renderer) paramTexts(fn *types.Func, depth int) map[types.Object][]string {
	src, ok := r.funcs[fn]
	if fn == nil || !ok || depth == 0 {
		return nil
	}
	sites := r.calls[fn]
	whole := ""
	switch escaped, named := r.escapes[fn]; {
	case src.decl.Recv != nil:
		whole = "the census does not read the calls of a method"
	case named:
		whole = fmt.Sprintf("%s names %s other than as a call, so its calls cannot all be read", r.at(escaped), fn.Name())
	case len(sites) == 0:
		whole = "nothing in the module calls " + fn.Name()
	}
	return r.bindParams(boundKey{fn: fn, depth: depth}, fn.Name(), src.info, src.decl.Type.Params, sites, whole, depth)
}

// literalTexts is, by string parameter of lit, a function literal written in body, the body of in
// (nil where in is itself a function literal), the texts each call of the one local variable body
// gives lit passes there (bindParams); none where lit is given to no local, or the local is given
// another value or named other than as a call, since its calls then cannot all be read.
func (r *renderer) literalTexts(lit *ast.FuncLit, info *types.Info, body ast.Node, in *types.Func, name string, depth int) map[types.Object][]string {
	var local types.Object
	assigned := 0
	ast.Inspect(body, func(n ast.Node) bool {
		if s, ok := n.(*ast.AssignStmt); ok {
			for i, rhs := range s.Rhs {
				if rhs == lit && len(s.Lhs) == len(s.Rhs) {
					if id, ok := s.Lhs[i].(*ast.Ident); ok {
						local = info.ObjectOf(id)
					}
				}
			}
		}
		return true
	})
	var sites []callSite
	escaped := token.NoPos
	if local != nil {
		called := map[*ast.Ident]bool{}
		ast.Inspect(body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range v.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && info.ObjectOf(id) == local {
						called[id] = true
						assigned++
					}
				}
			case *ast.CallExpr:
				if id, ok := ast.Unparen(v.Fun).(*ast.Ident); ok && info.Uses[id] == local {
					called[id] = true
					sites = append(sites, callSite{info: info, call: v, body: body, in: in})
				}
			case *ast.Ident:
				if info.Uses[v] == local && !called[v] && escaped == token.NoPos {
					escaped = v.Pos()
				}
			}
			return true
		})
	}
	whole := ""
	switch {
	case local == nil || assigned != 1:
		whole = "the census reads the calls of a function literal only through the one local variable it is given"
	case escaped != token.NoPos:
		whole = fmt.Sprintf("%s names %s other than as a call, so its calls cannot all be read", r.at(escaped), local.Name())
	case len(sites) == 0:
		whole = "nothing calls " + local.Name()
	}
	return r.bindParams(boundKey{lit: lit, depth: depth}, name, info, lit.Type.Params, sites, whole, depth)
}

// bindParams is, by string parameter of the function key names, name as a reader finds it, the
// texts every call of it, each of sites, passes there, each read where the call is written with
// that function's own parameters so bound (paramTexts), depth calls up. It leaves a parameter
// out, saying why in r.unbound, where whole says why none can be read, or a call passes a text the
// census cannot read (a runtime value, or a parameter of a caller more than depth calls up), passes
// it in a list, or the calls pass more than maxVariants texts. It also keeps, in r.siteBound, the
// texts of each call path apart: each call, read once with each such keeping of its caller's and
// each choice of the struct values its body reads (structChoices), binds its arguments together,
// so a statement read with each is read only with texts one path and one value pass.
func (r *renderer) bindParams(key boundKey, name string, info *types.Info, params *ast.FieldList, sites []callSite, whole string, depth int) map[types.Object][]string {
	if bound, ok := r.bound[key]; ok {
		return bound
	}
	if r.binding == nil {
		r.binding, r.bound, r.unbound = map[boundKey]bool{}, map[boundKey]map[types.Object][]string{}, map[unboundKey]string{}
		r.siteBound = map[boundKey][]map[types.Object][]string{}
	}
	inProgress := key
	inProgress.depth = 0
	if r.binding[inProgress] {
		return nil
	}
	strs := stringParams(info, params)
	if whole != "" {
		for _, p := range strs {
			r.unbound[unboundKey{p.obj, depth}] = fmt.Sprintf("parameter %s of %s: %s", p.obj.Name(), name, whole)
		}
		r.bound[key] = nil
		return nil
	}
	r.binding[inProgress] = true
	defer delete(r.binding, inProgress)
	why := map[types.Object]string{}
	var paths []map[types.Object][]string
	for _, site := range sites {
		callers := r.siteEnvs(site.in, depth-1)
		if callers == nil {
			callers = []map[types.Object][]string{r.paramTexts(site.in, depth-1)}
		}
		for _, env := range callers {
			sc := renderScope{info: site.info, body: site.body, env: env, visiting: map[types.Object]bool{}}
			for _, choice := range r.structChoices(sc) {
				path, runs := map[types.Object][]string{}, true
				for _, p := range strs {
					if why[p.obj] != "" {
						continue
					}
					if p.index >= len(site.call.Args) || site.call.Ellipsis != token.NoPos {
						why[p.obj] = "the call at " + r.at(site.call.Pos()) + " passes it in a list"
						continue
					}
					given := r.alts(choice, site.call.Args[p.index])
					if unread := slices.IndexFunc(given, opensTable); unread >= 0 {
						if r.neverRuns(site.in) {
							runs = false
							continue
						}
						why[p.obj] = fmt.Sprintf("the call at %s passes %q", r.at(site.call.Pos()), given[unread]) + r.callerWhy(site.in, given[unread], depth-1)
						continue
					}
					path[p.obj] = slices.Compact(slices.Sorted(slices.Values(given)))
				}
				if runs {
					paths = append(paths, path)
				}
			}
		}
	}
	out := map[types.Object][]string{}
	for _, p := range strs {
		var texts []string
		for _, path := range paths {
			texts = append(texts, path[p.obj]...)
		}
		texts = slices.Compact(slices.Sorted(slices.Values(texts)))
		if why[p.obj] == "" && len(texts) > maxVariants {
			why[p.obj] = fmt.Sprintf("its calls pass more than %d texts", maxVariants)
		}
		if why[p.obj] != "" {
			r.unbound[unboundKey{p.obj, depth}] = fmt.Sprintf("parameter %s of %s: %s", p.obj.Name(), name, why[p.obj])
			continue
		}
		out[p.obj] = texts
	}
	seen := map[string]bool{}
	var kept []map[types.Object][]string
	for _, path := range paths {
		for obj := range path {
			if _, bound := out[obj]; !bound {
				delete(path, obj)
			}
		}
		var parts []string
		for _, p := range strs {
			parts = append(parts, fmt.Sprintf("%q", path[p.obj]))
		}
		if k := strings.Join(parts, ";"); !seen[k] {
			seen[k] = true
			kept = append(kept, path)
		}
	}
	if len(kept) <= maxVariants {
		r.siteBound[key] = kept
	}
	r.bound[key] = out
	return out
}

// neverRuns reports whether fn is a module function, no method and neither main nor init, that
// nothing in the module calls or names, so no call written in it runs: bindParams leaves out a
// text such a call passes that it cannot read, and the call's path with it, where any other would
// leave the parameter unread.
func (r *renderer) neverRuns(fn *types.Func) bool {
	if fn == nil || fn.Name() == "main" || fn.Name() == "init" {
		return false
	}
	src, ok := r.funcs[fn]
	_, named := r.escapes[fn]
	return ok && src.decl.Recv == nil && !named && len(r.calls[fn]) == 0
}

// siteEnvs is fn's call paths as bindParams keeps them apart, depth calls up; nil where it keeps
// none: for a function whose calls cannot all be read, at depth 0, or past maxVariants paths.
func (r *renderer) siteEnvs(fn *types.Func, depth int) []map[types.Object][]string {
	if fn == nil || depth == 0 {
		return nil
	}
	r.paramTexts(fn, depth)
	return r.siteBound[boundKey{fn: fn, depth: depth}]
}

// boundKey is a function, by its object or its literal, and the depth bindParams reads its calls
// to; unboundKey a parameter and that depth.
type (
	boundKey struct {
		fn    *types.Func
		lit   *ast.FuncLit
		depth int
	}
	unboundKey struct {
		obj   types.Object
		depth int
	}
)

// callerWhy is why text, which a call written in caller passes, holds a part the census cannot
// read where that part is one of caller's parameters: one more than callerDepth calls up, or one
// bindParams left out for the reason it gives; "" for any other part.
func (r *renderer) callerWhy(caller *types.Func, text string, depth int) string {
	src, ok := r.funcs[caller]
	if caller == nil || !ok {
		return ""
	}
	for _, p := range stringParams(src.info, src.decl.Type.Params) {
		if !strings.Contains(text, "⟨"+p.obj.Name()+"⟩") {
			continue
		}
		if depth == 0 {
			return fmt.Sprintf(", the text of parameter %s of %s, which the census reads no further than %d calls up", p.obj.Name(), caller.Name(), callerDepth)
		}
		if why, ok := r.unbound[unboundKey{p.obj, depth}]; ok {
			return "; " + why
		}
	}
	return ""
}

// stringParam is a parameter of string type of a function and its index among the parameters.
type stringParam struct {
	obj   types.Object
	index int
}

// stringParams is each parameter of params, read with info, that is of string type and not
// variadic.
func stringParams(info *types.Info, params *ast.FieldList) []stringParam {
	var out []stringParam
	index := 0
	for _, field := range params.List {
		for _, name := range field.Names {
			obj := info.Defs[name]
			if _, variadic := field.Type.(*ast.Ellipsis); !variadic && obj != nil && isString(obj.Type()) {
				out = append(out, stringParam{obj, index})
			}
			index++
		}
	}
	return out
}

// walkEntry is standingWalkSQL, every part_of walk's statement, and the index of its idExpr, the
// walk's start address.
const (
	walkEntry   = modulePath + "/internal/dispatch/refs.standingWalkSQL"
	walkEntryAt = 2
)

// reachableStart is a walk start the closure reaches: a parameter, or a column of a row the
// statement reads (alias.column, the alias or the column perhaps a caller's), which the row's read
// holds.
var reachableStart = regexp.MustCompile(`(?i)^\(*\s*(\$\d+|([a-z_][a-z0-9_]*|⟨[^⟩]*⟩)\.([a-z_][a-z0-9_]*|⟨[^⟩]*⟩))\s*\)*(::[a-z]+)*$`)

// forwardedRE is a text that is one unread name, through parentheses and casts alone.
var forwardedRE = regexp.MustCompile(`^\(*\s*⟨([A-Za-z_][A-Za-z0-9_]*)⟩\s*\)*(::[a-z]+)*$`)

// forwardedParam is the index, among params (paramIndex), of the parameter that arg, an argument
// a function passes, is in every text it can take; false where it is anything else. A parameter's
// own text is its unread name.
func (r *renderer) forwardedParam(sc renderScope, params map[string]int, arg ast.Expr) (int, bool) {
	at := -1
	for _, text := range r.alts(sc, arg) {
		m := forwardedRE.FindStringSubmatch(strings.TrimSpace(text))
		if m == nil {
			return 0, false
		}
		i, held := params[m[1]]
		if !held || at >= 0 && at != i {
			return 0, false
		}
		at = i
	}
	return at, at >= 0
}

// paramIndex is, by name, the index of each parameter of a function of type ft.
func paramIndex(ft *ast.FuncType) map[string]int {
	out := map[string]int{}
	i := 0
	for _, field := range ft.Params.List {
		for _, name := range field.Names {
			out[name.Name] = i
			i++
		}
	}
	return out
}

// calleeOf is the module or library function call names, its generic origin; nil for a call of a
// function value.
func calleeOf(info *types.Info, call *ast.CallExpr) *types.Func {
	var fn *types.Func
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		fn, _ = info.Uses[fun.Sel].(*types.Func)
	case *ast.Ident:
		fn, _ = info.Uses[fun].(*types.Func)
	}
	if fn == nil {
		return nil
	}
	return fn.Origin()
}

// walkStartParams is, by module function, its parameter that is the start address of a part_of
// walk: walkEntry's, and each a function passes on as one (forwardedParam), to a fixpoint. Where
// a call passes anything else, renderedStatements judges the start there.
func (r *renderer) walkStartParams() map[*types.Func]int {
	out := map[*types.Func]int{}
	for fn := range r.funcs {
		if fn.Pkg().Path()+"."+fn.Name() == walkEntry {
			out[fn] = walkEntryAt
		}
	}
	for grew := true; grew; {
		grew = false
		for fn, src := range r.funcs {
			if _, held := out[fn]; held {
				continue
			}
			params := paramIndex(src.decl.Type)
			sc := renderScope{info: src.info, body: src.decl.Body, visiting: map[types.Object]bool{}}
			ast.Inspect(src.decl.Body, func(n ast.Node) bool {
				if _, held := out[fn]; held {
					return false
				}
				if _, lit := n.(*ast.FuncLit); lit {
					return false
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				at, walks := out[calleeOf(src.info, call)]
				if !walks || at >= len(call.Args) {
					return true
				}
				if i, forwarded := r.forwardedParam(sc, params, call.Args[at]); forwarded {
					out[fn], grew = i, true
				}
				return true
			})
		}
	}
	return out
}

// maxVariants is how many texts the renderer reads a part as: narrowVariants, or wideVariants while
// it reads again a statement that reads a table it cannot name, before the census fails naming it,
// which is also how many texts that statement is read again as at most.
var maxVariants = narrowVariants

const (
	narrowVariants = 32
	wideVariants   = 4096
)

// opensTable reports whether text, which a call passes for a parameter, holds a part the census
// cannot read where a table is named: after FROM, JOIN, INTO, UPDATE, USING or a comma that
// continues a FROM list (unreadTableParts), or first in the text, which names a table where the
// text is a from-list.
func opensTable(text string) bool {
	return len(unreadTableParts(text)) > 0 || leadingUnread.MatchString(text)
}

var leadingUnread = regexp.MustCompile(`^[\s(]*\$?⟨`)

// renderScope is where an expression is read: its package's types, the body whose assignments give
// its local variables their values, the values an inlined call binds its parameters to, the
// composite literal each struct value is read as, by its source (structChoices), how deep the
// inlining is, the variables and fields being read, each of which a value that names it reads no
// further, and ownText, which leaves every module call unread: a call's reads are those of the
// callee's statements, which the census reads where they are written.
type renderScope struct {
	info     *types.Info
	body     ast.Node
	env      map[types.Object][]string
	chosen   map[string]structLiteral
	depth    int
	visiting map[types.Object]bool
	ownText  bool
}

// structLiteral is a composite literal a module function returns and the scope its fields are read
// in.
type structLiteral struct {
	lit   *ast.CompositeLit
	scope renderScope
}

func (r *renderer) alts(sc renderScope, e ast.Expr) []string {
	if tv, ok := sc.info.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return []string{constant.StringVal(tv.Value)}
	}
	switch v := e.(type) {
	case *ast.ParenExpr:
		return r.alts(sc, v.X)
	case *ast.BinaryExpr:
		if v.Op == token.ADD {
			if out, ok := product(r.alts(sc, v.X), r.alts(sc, v.Y)); ok {
				return out
			}
		}
	case *ast.Ident:
		obj := sc.info.Uses[v]
		if vals := r.global(sc, obj); vals != nil {
			return vals
		}
		if s, ok := r.globals[obj]; ok {
			return []string{s}
		}
		if vals, ok := sc.env[obj]; ok {
			param, isVar := obj.(*types.Var)
			if !isVar || sc.visiting[obj] || sc.body == nil || !r.written(sc, param) {
				return vals
			}
			if given := r.assigned(sc, param, vals); given != nil {
				return given
			}
			break
		}
		if local, ok := obj.(*types.Var); ok && !local.IsField() && local.Pkg() != nil && local.Parent() != local.Pkg().Scope() && !sc.visiting[obj] && sc.body != nil {
			if vals := r.assigned(sc, local, nil); vals != nil {
				return vals
			}
		}
	case *ast.SelectorExpr:
		if vals := r.global(sc, sc.info.Uses[v.Sel]); vals != nil {
			return vals
		}
		if s, ok := r.globals[sc.info.Uses[v.Sel]]; ok {
			return []string{s}
		}
		if vals := r.field(sc, v); vals != nil {
			return vals
		}
	case *ast.CallExpr:
		if tv, ok := sc.info.Types[v.Fun]; ok && tv.IsType() && len(v.Args) == 1 && isString(tv.Type) && isString(sc.info.TypeOf(v.Args[0])) {
			return r.alts(sc, v.Args[0])
		}
		if vals := r.call(sc, v); vals != nil {
			return vals
		}
	}
	return []string{render(sc.info, e, r.globals)}
}

// product is each text of left followed by each of right, and false past maxVariants.
func product(left, right []string) ([]string, bool) {
	if len(left)*len(right) > maxVariants {
		return nil, false
	}
	out := make([]string, 0, len(left)*len(right))
	for _, l := range left {
		for _, r := range right {
			out = append(out, l+r)
		}
	}
	return out, true
}

// assigned is each value local takes in sc.body: given, a parameter's texts as its calls bind it,
// and each value an = or := or var gives it (an unset var's ""), or the one result of a call that
// gives several, alone, with each value one += appends, and with every += in order; nil where any
// assignment is of a kind it cannot read (several values from anything but one call, a range, an
// address taken) or it has no value.
func (r *renderer) assigned(sc renderScope, local *types.Var, given []string) []string {
	var bases, appends []ast.Expr
	type callResult struct {
		call  *ast.CallExpr
		index int
	}
	var results []callResult
	empty, unreadable := false, false
	is := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && sc.info.ObjectOf(id) == local
	}
	ast.Inspect(sc.body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				if !is(lhs) {
					continue
				}
				if len(s.Lhs) != len(s.Rhs) {
					if call, ok := s.Rhs[0].(*ast.CallExpr); ok && len(s.Rhs) == 1 && s.Tok != token.ADD_ASSIGN {
						results = append(results, callResult{call, i})
					} else {
						unreadable = true
					}
					continue
				}
				rhs := s.Rhs[i]
				switch s.Tok {
				case token.DEFINE, token.ASSIGN:
					if b, ok := rhs.(*ast.BinaryExpr); ok && b.Op == token.ADD && is(b.X) {
						appends = append(appends, b.Y)
					} else {
						bases = append(bases, rhs)
					}
				case token.ADD_ASSIGN:
					appends = append(appends, rhs)
				default:
					unreadable = true
				}
			}
		case *ast.ValueSpec:
			for i, name := range s.Names {
				if sc.info.Defs[name] != local {
					continue
				}
				switch {
				case len(s.Values) == 0:
					empty = true
				case len(s.Values) == len(s.Names):
					bases = append(bases, s.Values[i])
				default:
					unreadable = true
				}
			}
		case *ast.RangeStmt:
			if s.Key != nil && is(s.Key) || s.Value != nil && is(s.Value) {
				unreadable = true
			}
		case *ast.UnaryExpr:
			if s.Op == token.AND && is(s.X) {
				unreadable = true
			}
		}
		return true
	})
	if unreadable || len(bases) == 0 && len(results) == 0 && !empty && given == nil {
		return nil
	}
	sc.visiting[local] = true
	defer delete(sc.visiting, local)
	starts := slices.Clone(given)
	if empty {
		starts = append(starts, "")
	}
	for _, b := range bases {
		starts = append(starts, r.alts(sc, b)...)
	}
	for _, res := range results {
		vals := r.callResult(sc, res.call, res.index)
		if vals == nil {
			return nil
		}
		starts = append(starts, vals...)
	}
	out := slices.Clone(starts)
	all := []string{""}
	for _, a := range appends {
		vals := r.alts(sc, a)
		one, ok := product(starts, vals)
		if !ok {
			return nil
		}
		out = append(out, one...)
		if all, ok = product(all, vals); !ok {
			return nil
		}
	}
	if len(appends) > 1 {
		every, ok := product(starts, all)
		if !ok {
			return nil
		}
		out = append(out, every...)
	}
	out = slices.Compact(slices.Sorted(slices.Values(out)))
	if len(out) > maxVariants {
		return nil
	}
	return out
}

// written reports whether sc.body writes param, a parameter its calls bind: assigns it, ranges
// into it or takes its address. Such a parameter is read as a local variable is (assigned), with
// the texts its calls bind as its first value, and stays unread where assigned cannot read a
// write.
func (r *renderer) written(sc renderScope, param *types.Var) bool {
	key := reassignKey{sc.body, param}
	if held, ok := r.reassigns[key]; ok {
		return held
	}
	is := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && sc.info.ObjectOf(id) == param
	}
	held := false
	ast.Inspect(sc.body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			held = held || slices.ContainsFunc(s.Lhs, is)
		case *ast.RangeStmt:
			held = held || s.Key != nil && is(s.Key) || s.Value != nil && is(s.Value)
		case *ast.UnaryExpr:
			held = held || s.Op == token.AND && is(s.X)
		}
		return !held
	})
	if r.reassigns == nil {
		r.reassigns = map[reassignKey]bool{}
	}
	r.reassigns[key] = held
	return held
}

// reassignKey is a parameter and the body written reads it in.
type reassignKey struct {
	body  ast.Node
	param *types.Var
}

// field is each text sel, a field of a struct value, holds in the composite literals the value can
// be: the one sc.chosen holds for the value (structChoices), or else each of literalsOf, and also,
// for a string field, "" where a literal names no such field or, read over every literal of the
// type, some value of it is zero (structSource.zero); nil where it holds no text, past maxVariants,
// or while the field is being read. A statement being read (renderer.trace) records each field it
// reads so, by fieldName, with its texts.
func (r *renderer) field(sc renderScope, sel *ast.SelectorExpr) []string {
	if s, ok := sc.info.Selections[sel]; !ok || s.Kind() != types.FieldVal {
		return nil
	}
	obj := sc.info.Uses[sel.Sel]
	if sc.visiting[obj] {
		return nil
	}
	if _, open := r.structs[namedStruct(sc.info.TypeOf(sel.X))].openAt(sel.Sel.Name); open {
		return nil
	}
	lits := r.literalsOf(sc, sel.X, sel.Sel.Name)
	chosen, isChosen := sc.chosen[types.ExprString(sel.X)]
	if isChosen {
		lits = []structLiteral{chosen}
	}
	sc.visiting[obj] = true
	defer delete(sc.visiting, obj)
	text := isString(obj.Type())
	var out []string
	for _, lit := range lits {
		named := false
		for _, elt := range lit.lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == sel.Sel.Name {
					named = true
					in := lit.scope
					in.depth, in.visiting, in.ownText = sc.depth, sc.visiting, sc.ownText
					out = append(out, r.alts(in, kv.Value)...)
				}
			}
		}
		if !named && text {
			out = append(out, "")
		}
	}
	if src := r.structs[namedStruct(sc.info.TypeOf(sel.X))]; text && !isChosen && src != nil && src.zero && !r.isVarStruct(sc, sel.X) {
		out = append(out, "")
	}
	out = slices.Compact(slices.Sorted(slices.Values(out)))
	if len(out) == 0 || len(out) > maxVariants {
		return nil
	}
	if r.trace != nil {
		name := r.fieldName(sc, sel)
		r.trace[name] = slices.Compact(slices.Sorted(slices.Values(append(r.trace[name], out...))))
	}
	return out
}

// isVarStruct reports whether x names a package variable a composite literal initializes.
func (r *renderer) isVarStruct(sc renderScope, x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	_, ok = r.varStructs[sc.info.Uses[id]]
	return ok
}

// fieldName names the field sel reads as a reader finds it in the code: the package variable and
// its field, or the struct type and its field.
func (r *renderer) fieldName(sc renderScope, sel *ast.SelectorExpr) string {
	if id, ok := sel.X.(*ast.Ident); ok {
		if _, ok := r.varStructs[sc.info.Uses[id]]; ok {
			return id.Name + "." + sel.Sel.Name
		}
	}
	if tn := namedStruct(sc.info.TypeOf(sel.X)); tn != nil {
		return tn.Name() + "." + sel.Sel.Name
	}
	return types.ExprString(sel)
}

// literalsOf is each composite literal the struct value x can be where its field is read: the
// literal a package variable is initialized with, those the module function whose call gives a
// local its value returns (structLiterals), or else every literal of its type (moduleStructs);
// nil where the type's field holds another value somewhere, or every field does.
func (r *renderer) literalsOf(sc renderScope, x ast.Expr, field string) []structLiteral {
	var lits []structLiteral
	if id, ok := x.(*ast.Ident); ok {
		obj := sc.info.Uses[id]
		if lit, ok := r.varStructs[obj]; ok {
			lits = []structLiteral{lit}
		} else if local, ok := obj.(*types.Var); ok && !local.IsField() && local.Pkg() != nil && local.Parent() != nil && local.Parent() != local.Pkg().Scope() && sc.body != nil {
			lits = r.structLiterals(sc, local)
		}
	}
	if lits == nil {
		src := r.structs[namedStruct(sc.info.TypeOf(x))]
		if _, open := src.openAt(field); src == nil || open {
			return nil
		}
		lits = src.lits
	}
	var out []structLiteral
	for _, lit := range lits {
		out = append(out, r.instances(lit)...)
	}
	return out
}

// instances is lit once with each choice of a composite literal for every struct value its field
// values read a field of (literalsOf), so two fields a value takes from one struct agree with each
// other; lit alone where its values read none, while lit is being expanded, or past maxVariants
// choices.
func (r *renderer) instances(lit structLiteral) []structLiteral {
	if out, ok := r.expanded[lit.lit]; ok {
		return out
	}
	if r.expanding[lit.lit] {
		return []structLiteral{lit}
	}
	if r.expanded == nil {
		r.expanded, r.expanding = map[*ast.CompositeLit][]structLiteral{}, map[*ast.CompositeLit]bool{}
	}
	r.expanding[lit.lit] = true
	defer delete(r.expanding, lit.lit)
	sets := []map[string]structLiteral{maps.Clone(lit.scope.chosen)}
	if sets[0] == nil {
		sets[0] = map[string]structLiteral{}
	}
	seen := map[string]bool{}
	for _, elt := range lit.lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		ast.Inspect(kv.Value, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if s, ok := lit.scope.info.Selections[sel]; !ok || s.Kind() != types.FieldVal {
				return true
			}
			key := types.ExprString(sel.X)
			if seen[key] {
				return true
			}
			seen[key] = true
			sets = chooseEach(sets, key, r.literalsOf(lit.scope, sel.X, ""))
			return true
		})
	}
	out := make([]structLiteral, len(sets))
	for i, chosen := range sets {
		out[i] = lit
		out[i].scope.chosen = chosen
	}
	r.expanded[lit.lit] = out
	return out
}

// chooseEach is each of sets with key chosen as each of lits, where lits holds more than one and
// the choices stay within maxVariants; sets as it is otherwise.
func chooseEach(sets []map[string]structLiteral, key string, lits []structLiteral) []map[string]structLiteral {
	if len(lits) < 2 || len(sets)*len(lits) > maxVariants {
		return sets
	}
	next := make([]map[string]structLiteral, 0, len(sets)*len(lits))
	for _, set := range sets {
		for _, lit := range lits {
			chosen := maps.Clone(set)
			chosen[key] = lit
			next = append(next, chosen)
		}
	}
	return next
}

// boundLiteral is the one composite literal the struct value x is where sc holds it: the one
// sc.chosen holds for it, or the one literalsOf finds.
func (r *renderer) boundLiteral(sc renderScope, x ast.Expr) (structLiteral, bool) {
	if namedStruct(sc.info.TypeOf(x)) == nil {
		return structLiteral{}, false
	}
	if lit, ok := sc.chosen[types.ExprString(x)]; ok {
		return lit, true
	}
	if lits := r.literalsOf(sc, x, ""); len(lits) == 1 {
		return lits[0], true
	}
	return structLiteral{}, false
}

// structLiterals is each composite literal, naming a field, that the module function whose call
// gives local its value in sc.body returns as its first result; nil where local is given no such
// call's value or a return statement gives anything else.
func (r *renderer) structLiterals(sc renderScope, local *types.Var) []structLiteral {
	var call *ast.CallExpr
	ast.Inspect(sc.body, func(n ast.Node) bool {
		s, ok := n.(*ast.AssignStmt)
		if !ok || len(s.Rhs) != 1 || len(s.Lhs) == 0 {
			return true
		}
		if lhs, ok := s.Lhs[0].(*ast.Ident); ok && sc.info.ObjectOf(lhs) == local {
			call, _ = s.Rhs[0].(*ast.CallExpr)
		}
		return true
	})
	if call == nil {
		return nil
	}
	src, ok := r.funcs[calleeOf(sc.info, call)]
	if !ok {
		return nil
	}
	inner := renderScope{info: src.info, body: src.decl.Body, depth: sc.depth + 1, visiting: map[types.Object]bool{}}
	var out []structLiteral
	readable := true
	ast.Inspect(src.decl.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || len(ret.Results) == 0 {
			return true
		}
		lit, ok := ret.Results[0].(*ast.CompositeLit)
		switch {
		case !ok:
			readable = false
		case len(lit.Elts) > 0:
			out = append(out, structLiteral{lit, inner})
		}
		return true
	})
	if !readable {
		return nil
	}
	return out
}

// structChoices is sc once with each choice of a composite literal for every struct value of
// sc.body that the body reads a field of and that can be more than one (literalsOf), each value,
// by its source, read from the one literal chosen, so the fields of one value are never mixed; sc
// alone where the body reads none. The values with the fewest literals are chosen first, so the
// choices that maxVariants leaves out are of the values that can be the most.
func (r *renderer) structChoices(sc renderScope) []renderScope {
	if sc.body == nil {
		return []renderScope{sc}
	}
	if r.choices == nil {
		r.choices = map[ast.Node][]choiceKey{}
	}
	keys, cached := r.choices[sc.body]
	if !cached {
		seen := map[string]bool{}
		ast.Inspect(sc.body, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if s, ok := sc.info.Selections[sel]; !ok || s.Kind() != types.FieldVal {
				return true
			}
			key := types.ExprString(sel.X)
			if seen[key] {
				return true
			}
			seen[key] = true
			if lits := r.literalsOf(renderScope{info: sc.info, body: sc.body, visiting: map[types.Object]bool{}}, sel.X, ""); len(lits) > 1 {
				keys = append(keys, choiceKey{key, lits})
			}
			return true
		})
		slices.SortStableFunc(keys, func(a, b choiceKey) int { return len(a.lits) - len(b.lits) })
		r.choices[sc.body] = keys
	}
	sets := []map[string]structLiteral{maps.Clone(sc.chosen)}
	if sets[0] == nil {
		sets[0] = map[string]structLiteral{}
	}
	for _, k := range keys {
		if _, bound := sc.chosen[k.key]; !bound {
			sets = chooseEach(sets, k.key, k.lits)
		}
	}
	out := make([]renderScope, len(sets))
	for i, chosen := range sets {
		out[i] = sc
		out[i].chosen = chosen
	}
	return out
}

// choiceKey is a struct value a body reads a field of, by its source, and the literals it can be.
type choiceKey struct {
	key  string
	lits []structLiteral
}

// call is each text a call can give: fmt.Sprintf's and strings.Join's of a literal list, pgx's
// Identifier.Sanitize of a literal whose every part it reads (sanitized), and a module function's
// or method's, or a function literal's that a local variable of sc.body is given once, each value
// its return statements give with its parameters and receiver bound to the call's; nil for any
// other call, or past maxVariants.
func (r *renderer) call(sc renderScope, v *ast.CallExpr) []string {
	return r.callResult(sc, v, 0)
}

// sanitized is part as pgx's Identifier.Sanitize writes one part of a name (pgx/v5 conn.go,
// Identifier.Sanitize): its NUL bytes dropped, each double quote doubled, within double quotes.
func sanitized(part string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(part, "\x00", ""), `"`, `""`) + `"`
}

// callResult is call's reading of the result at index result, for a call that gives several.
func (r *renderer) callResult(sc renderScope, v *ast.CallExpr, result int) []string {
	var callee *types.Func
	var recv ast.Expr
	switch fun := v.Fun.(type) {
	case *ast.SelectorExpr:
		callee, _ = sc.info.Uses[fun.Sel].(*types.Func)
		if sel, ok := sc.info.Selections[fun]; ok && sel.Kind() == types.MethodVal {
			recv = fun.X
		}
	case *ast.Ident:
		callee, _ = sc.info.Uses[fun].(*types.Func)
		if lit := funcLitOf(sc, fun); callee == nil && lit != nil {
			sig, _ := sc.info.TypeOf(lit).(*types.Signature)
			if sc.ownText || sc.depth >= 3 || sig == nil || sig.Results().Len() <= result || !isString(sig.Results().At(result).Type()) {
				return nil
			}
			return r.inlined(sc, sc.info, lit.Type.Params, v.Args, maps.Clone(sc.env), nil, lit.Body, sig.Results().Len(), result)
		}
	}
	if callee == nil || callee.Pkg() == nil || opaque[callee.Pkg().Path()+"."+callee.Name()] {
		return nil
	}
	switch callee.Pkg().Path() + "." + callee.Name() {
	case "fmt.Sprintf":
		if len(v.Args) == 0 {
			return nil
		}
		choices := [][]string{nil}
		for _, arg := range v.Args[1:] {
			alts := r.alts(sc, arg)
			if len(alts) == 0 || len(choices)*len(alts) > maxVariants {
				return nil
			}
			var next [][]string
			for _, choice := range choices {
				for _, alt := range alts {
					next = append(next, append(slices.Clone(choice), alt))
				}
			}
			choices = next
		}
		var out []string
		for _, format := range r.alts(sc, v.Args[0]) {
			for _, choice := range choices {
				out = append(out, sprintfText(format, choice))
			}
		}
		out = slices.Compact(slices.Sorted(slices.Values(out)))
		if len(out) > maxVariants {
			return nil
		}
		return out
	case "strings.Join":
		lit, ok := v.Args[0].(*ast.CompositeLit)
		if !ok || len(v.Args) != 2 {
			return nil
		}
		seps := r.alts(sc, v.Args[1])
		if len(seps) != 1 {
			return nil
		}
		texts := []string{""}
		for i, elt := range lit.Elts {
			part := r.alts(sc, elt)
			if i > 0 {
				part, _ = product([]string{seps[0]}, part)
			}
			if texts, ok = product(texts, part); !ok {
				return nil
			}
		}
		return texts
	case "github.com/jackc/pgx/v5.Sanitize":
		lit, ok := ast.Unparen(recv).(*ast.CompositeLit)
		if !ok {
			return nil
		}
		texts := []string{""}
		for i, elt := range lit.Elts {
			var part []string
			for _, text := range r.alts(sc, elt) {
				if strings.Contains(text, "⟨") {
					return nil
				}
				part = append(part, sanitized(text))
			}
			if i > 0 {
				part, _ = product([]string{"."}, part)
			}
			if texts, ok = product(texts, part); !ok {
				return nil
			}
		}
		return texts
	}
	if sc.ownText {
		return nil
	}
	src, ok := r.funcs[callee.Origin()]
	sig, _ := callee.Type().(*types.Signature)
	if !ok || sc.depth >= 3 || sig == nil || sig.Results().Len() <= result || !isString(sig.Results().At(result).Type()) {
		return nil
	}
	env := map[types.Object][]string{}
	chosen := map[string]structLiteral{}
	if recv != nil && src.decl.Recv != nil && len(src.decl.Recv.List) == 1 && len(src.decl.Recv.List[0].Names) == 1 {
		name := src.decl.Recv.List[0].Names[0]
		env[src.info.Defs[name]] = r.alts(sc, recv)
		if lit, ok := r.boundLiteral(sc, recv); ok {
			chosen[name.Name] = lit
		}
	}
	return r.inlined(sc, src.info, src.decl.Type.Params, v.Args, env, chosen, src.decl.Body, sig.Results().Len(), result)
}

// inlined is each value the return statements of body, a function's whose parameters are params
// in info, give as their result at index result, or the result at that index of the call a
// return statement gives alone, each parameter but a variadic one bound to the texts of its
// argument in args beside env's bindings, a struct parameter to the literal its argument is where
// the caller holds one (boundLiteral) beside chosen's, and each other struct value the body reads
// under each choice of its literal (structChoices); nil where a return statement gives other than
// results values, or past maxVariants.
func (r *renderer) inlined(sc renderScope, info *types.Info, params *ast.FieldList, args []ast.Expr, env map[types.Object][]string, chosen map[string]structLiteral, body *ast.BlockStmt, results, result int) []string {
	if env == nil {
		env = map[types.Object][]string{}
	}
	if chosen == nil {
		chosen = map[string]structLiteral{}
	}
	i := 0
	for _, field := range params.List {
		for _, name := range field.Names {
			if _, variadic := field.Type.(*ast.Ellipsis); !variadic && i < len(args) {
				env[info.Defs[name]] = r.alts(sc, args[i])
				if lit, ok := r.boundLiteral(sc, args[i]); ok {
					chosen[name.Name] = lit
				}
			}
			i++
		}
	}
	envs := []map[types.Object][]string{env}
	if bound := paramChoices(env); bound != nil {
		envs = bound
	}
	var out []string
	unreadable := false
	for _, env := range envs {
		for _, inner := range r.structChoices(renderScope{info: info, body: body, env: env, chosen: chosen, depth: sc.depth + 1, visiting: map[types.Object]bool{}}) {
			ast.Inspect(body, func(n ast.Node) bool {
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				ret, ok := n.(*ast.ReturnStmt)
				if !ok {
					return true
				}
				if call, ok := soleCall(ret); ok && results > 1 {
					given := r.callResult(inner, call, result)
					if given == nil {
						unreadable = true
					}
					out = append(out, given...)
					return true
				}
				if len(ret.Results) != results {
					unreadable = true
					return true
				}
				out = append(out, r.alts(inner, ret.Results[result])...)
				return true
			})
		}
	}
	out = slices.Compact(slices.Sorted(slices.Values(out)))
	if unreadable || len(out) == 0 || len(out) > maxVariants {
		return nil
	}
	return out
}

// soleCall is the call a return statement gives as its one result.
func soleCall(ret *ast.ReturnStmt) (*ast.CallExpr, bool) {
	if len(ret.Results) != 1 {
		return nil, false
	}
	call, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr)
	return call, ok
}

// funcLitOf is the function literal that id, a local variable of sc.body, is given, where its one
// assignment there gives it one; nil otherwise.
func funcLitOf(sc renderScope, id *ast.Ident) *ast.FuncLit {
	local, ok := sc.info.Uses[id].(*types.Var)
	if !ok || local.IsField() || sc.body == nil {
		return nil
	}
	var lit *ast.FuncLit
	assignments := 0
	ast.Inspect(sc.body, func(n ast.Node) bool {
		s, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range s.Lhs {
			if name, ok := lhs.(*ast.Ident); ok && sc.info.ObjectOf(name) == local {
				assignments++
				if len(s.Rhs) == len(s.Lhs) {
					lit, _ = s.Rhs[i].(*ast.FuncLit)
				}
			}
		}
		return true
	})
	if assignments != 1 {
		return nil
	}
	return lit
}

// paramChoices is env, the texts a call binds each parameter to, as each choice of one text for
// every parameter, so a parameter the callee reads twice is one text in both places; nil where env
// binds every parameter to one text already, or past maxVariants choices.
func paramChoices(env map[types.Object][]string) []map[types.Object][]string {
	choices := []map[types.Object][]string{{}}
	many := false
	for obj, texts := range env {
		many = many || len(texts) > 1
		if len(choices)*len(texts) > maxVariants {
			return nil
		}
		next := make([]map[types.Object][]string, 0, len(choices)*len(texts))
		for _, c := range choices {
			for _, text := range texts {
				one := maps.Clone(c)
				one[obj] = []string{text}
				next = append(next, one)
			}
		}
		choices = next
	}
	if !many {
		return nil
	}
	return choices
}

// renderedStatements is each outermost string expression of fn's own body whose text, as render
// reads it, reads as SQL; fn's closures are functions of their own. A value assigned to a local
// variable is marked inlined where each of its variants is in a text of another statement that
// parses, which classifies in its place. Each call that passes a part_of walk a start the closure
// cannot reach (reachableStart), rather than passing on fn's own parameter, is a statement too,
// which reads the walk's table whole (walkUnreached).
func renderedStatements(fn *ssa.Function, infos map[*types.Package]*types.Info, r *renderer, rel func(token.Pos) string) []statement {
	src := fn
	if src.Syntax() == nil && fn.Origin() != nil {
		src = fn.Origin()
	}
	if src.Pkg == nil || infos[src.Pkg.Pkg] == nil {
		return nil
	}
	info := infos[src.Pkg.Pkg]
	var body *ast.BlockStmt
	var ftype *ast.FuncType
	b := binder{bind: func() map[types.Object][]string { return nil }}
	switch s := src.Syntax().(type) {
	case *ast.FuncDecl:
		body, ftype = s.Body, s.Type
		if obj, ok := src.Object().(*types.Func); ok {
			b.name, b.bind = obj.Name(), func() map[types.Object][]string { return r.paramTexts(obj, callerDepth) }
			b.paths = func() []map[types.Object][]string { return r.siteBound[boundKey{fn: obj, depth: callerDepth}] }
		}
	case *ast.FuncLit:
		body, ftype = s.Body, s.Type
		var outer ast.Node
		if parent := src.Parent(); parent != nil {
			switch p := parent.Syntax().(type) {
			case *ast.FuncDecl:
				outer = p.Body
			case *ast.FuncLit:
				outer = p.Body
			}
			in, _ := parent.Object().(*types.Func)
			name := "the function literal at " + rel(s.Pos())
			b.name = name
			if outer != nil {
				b.bind = func() map[types.Object][]string { return r.literalTexts(s, info, outer, in, name, callerDepth) }
				b.paths = func() []map[types.Object][]string { return r.siteBound[boundKey{lit: s, depth: callerDepth}] }
			}
		}
	}
	if body == nil {
		return nil
	}
	b.params = ftype.Params
	return r.bodyStatements(info, body, ftype, b, rel)
}

// binder is how the string parameters of the function a body belongs to are bound: its name as a
// reader finds it, its parameters, bind, the texts every call of it passes each (paramTexts,
// literalTexts), and paths, once bind has run, those texts by call path (bindParams).
type binder struct {
	name   string
	params *ast.FieldList
	bind   func() map[types.Object][]string
	paths  func() []map[types.Object][]string
}

// bodyStatements is renderedStatements of the function whose body and type are body and ftype,
// read with its package's info. A statement that reads a table whose name the census cannot read
// is read again with the function's string parameters bound to the texts every call of it passes
// them (b). Each call of a CopyFrom method is a statement too, the COPY it sends (copyFrom).
func (r *renderer) bodyStatements(info *types.Info, body *ast.BlockStmt, ftype *ast.FuncType, b binder, rel func(token.Pos) string) []statement {
	assignedValue, target := map[ast.Expr]bool{}, map[ast.Expr]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range s.Lhs {
				target[lhs] = true
			}
			if len(s.Lhs) == len(s.Rhs) {
				for _, rhs := range s.Rhs {
					assignedValue[rhs] = true
				}
			}
		case *ast.ValueSpec:
			for _, v := range s.Values {
				assignedValue[v] = true
			}
		}
		return true
	})
	sc := renderScope{info: info, body: body, visiting: map[types.Object]bool{}}
	choices := r.structChoices(sc)
	var out []statement
	var fragments []int
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		e, ok := n.(ast.Expr)
		if !ok || target[e] {
			return true
		}
		if tv, ok := info.Types[e]; !ok || tv.Type == nil || !isString(tv.Type) {
			return true
		}
		text := render(info, e, r.globals)
		if !looksSQL(text, r.called) {
			return true
		}
		var variants, own []string
		r.trace = map[string][]string{}
		for _, choice := range choices {
			variants = append(variants, r.alts(choice, e)...)
		}
		read := r.trace
		r.trace = nil
		for _, choice := range choices {
			choice.ownText = true
			own = append(own, r.alts(choice, e)...)
		}
		variants = slices.Compact(slices.Sorted(slices.Values(variants)))
		own = slices.Compact(slices.Sorted(slices.Values(own)))
		var parsed []string
		parse := func() {
			parsed = parsed[:0]
			for _, t := range slices.Compact(slices.Sorted(slices.Values(append([]string{text}, variants...)))) {
				if parseText(t) != nil {
					parsed = append(parsed, t)
				}
			}
		}
		parse()
		pos := rel(e.Pos())
		reading := slices.Clone(variants)
		wide := !hasRebuild(statement{pos: pos, text: text}) && readsUnreadTable(statement{text: text, reading: strings.Join(reading, variantSep)})
		if wide {
			maxVariants = wideVariants
			bound := b.bind()
			named := strings.Join(append([]string{text}, variants...), variantSep)
			for param, texts := range bound {
				if strings.Contains(named, "⟨"+param.Name()+"⟩") {
					read[b.name+"("+param.Name()+")"] = texts
				}
			}
			var envs []map[types.Object][]string
			if b.paths != nil {
				for _, path := range b.paths() {
					if each := paramChoices(path); each != nil {
						envs = append(envs, each...)
					} else {
						envs = append(envs, path)
					}
				}
			}
			if envs == nil {
				envs = []map[types.Object][]string{bound}
				if each := paramChoices(bound); each != nil {
					envs = each
				}
			}
			r.trace = read
			var again []string
		reading:
			for _, env := range envs {
				for _, choice := range r.structChoices(sc) {
					choice.env = env
					again = append(again, r.alts(choice, e)...)
					if len(again) > wideVariants {
						again = nil
						break reading
					}
				}
			}
			r.trace = nil
			if again != nil {
				reading = slices.Compact(slices.Sorted(slices.Values(again)))
			}
			variants = slices.Compact(slices.Sorted(slices.Values(append(variants, again...))))
			parse()
		}
		s := statement{pos: pos, place: r.placeOf(e.Pos(), rel), text: text, variants: strings.Join(variants, variantSep), parsed: strings.Join(parsed, variantSep), own: strings.Join(own, variantSep), reading: strings.Join(reading, variantSep)}
		if wide && readsUnreadTable(s) {
			if parts, replaced := r.partTexts(renderScope{info: info, body: body, env: b.bind(), visiting: map[types.Object]bool{}}, e, s, read); parts != nil {
				variants = slices.Compact(slices.Sorted(slices.Values(append(variants, parts...))))
				reading = slices.DeleteFunc(reading, func(t string) bool { return slices.Contains(replaced, t) })
				reading = slices.Compact(slices.Sorted(slices.Values(append(reading, parts...))))
				parse()
				s.variants, s.parsed, s.reading = strings.Join(variants, variantSep), strings.Join(parsed, variantSep), strings.Join(reading, variantSep)
			}
		}
		if len(read) > 0 {
			raw, err := json.Marshal(read)
			fail(err)
			s.read = string(raw)
		}
		if wide && readsUnreadTable(s) {
			s.why = r.whyUnread(info, b, body, e, s)
		}
		maxVariants = narrowVariants
		if assignedValue[e] {
			fragments = append(fragments, len(out))
		}
		out = append(out, s)
		return false
	})
	for _, i := range fragments {
		own := strings.Split(out[i].variants, variantSep)
		out[i].inlined = slices.ContainsFunc(out, func(o statement) bool {
			return o.pos != out[i].pos && !slices.ContainsFunc(own, func(v string) bool { return !strings.Contains(o.parsed, v) })
		})
	}
	params := paramIndex(ftype)
	called := map[ast.Expr]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		called[call.Fun] = true
		if text, ok := copyFrom(info, call, ftype, b.name); ok {
			s := statement{pos: rel(call.Pos()), place: r.placeOf(call.Pos(), rel), text: text}
			if parseText(text) != nil {
				s.parsed = text
			}
			out = append(out, s)
			return true
		}
		at, walks := r.walks[calleeOf(info, call)]
		if !walks || at >= len(call.Args) {
			return true
		}
		if _, forwarded := r.forwardedParam(sc, params, call.Args[at]); forwarded {
			return true
		}
		if slices.ContainsFunc(r.alts(sc, call.Args[at]), func(start string) bool { return !reachableStart.MatchString(strings.TrimSpace(start)) }) {
			out = append(out, statement{pos: rel(call.Pos()), place: r.placeOf(call.Pos(), rel), text: render(info, call, r.globals), walkUnreached: true})
		}
		return true
	})
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if sel, ok := n.(*ast.SelectorExpr); ok && !called[sel] && copyFromValue(info, sel) {
			text := "copy ⟨" + types.ExprString(sel) + "⟩ from stdin"
			out = append(out, statement{pos: rel(sel.Pos()), place: r.placeOf(sel.Pos(), rel), text: text, parsed: text})
		}
		return true
	})
	return out
}

// identifierType is pgx's Identifier, the table name a CopyFrom call takes.
const identifierType = "github.com/jackc/pgx/v5.Identifier"

// copyFrom is the statement call, a call of a CopyFrom method of pgx or of the module's that takes
// a table's pgx.Identifier, sends: a COPY of that table FROM STDIN, which writes the table, so it
// fires its insert triggers (writtenTables), and reads none of its rows, as a plain INSERT reads
// none. The table is its first argument of that type, named as Identifier.Sanitize names it where
// the argument is a literal of constant parts, and a part the census cannot read otherwise, which
// unreadStatements fails naming. A call in a function named CopyFrom (fname, ftype) that passes on
// its own Identifier parameter sends none of its own: each call of that function is a call of a
// CopyFrom method, read where it is written, and a method value of it fails naming it
// (copyFromValue).
func copyFrom(info *types.Info, call *ast.CallExpr, ftype *ast.FuncType, fname string) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "CopyFrom" {
		return "", false
	}
	at := slices.IndexFunc(call.Args, func(a ast.Expr) bool {
		tv, ok := info.Types[ast.Unparen(a)]
		return ok && tv.Type != nil && types.TypeString(tv.Type, nil) == identifierType
	})
	if at < 0 {
		return "", false
	}
	arg := ast.Unparen(call.Args[at])
	if id, ok := arg.(*ast.Ident); ok && fname == "CopyFrom" && ftype.Params != nil {
		for _, field := range ftype.Params.List {
			for _, name := range field.Names {
				if info.Defs[name] != nil && info.Defs[name] == info.Uses[id] {
					return "", false
				}
			}
		}
	}
	table := "⟨" + types.ExprString(arg) + "⟩"
	if lit, ok := arg.(*ast.CompositeLit); ok {
		var parts []string
		for _, elt := range lit.Elts {
			tv := info.Types[elt]
			if tv.Value == nil || tv.Value.Kind() != constant.String {
				parts = nil
				break
			}
			parts = append(parts, sanitized(constant.StringVal(tv.Value)))
		}
		if parts != nil {
			table = strings.Join(parts, ".")
		}
	}
	return "copy " + table + " from stdin", true
}

// copyFromValue reports whether sel, a selector no call calls, is a CopyFrom method value that
// takes a pgx.Identifier: whatever calls it later sends a COPY of a table the census cannot name
// where it is written, so the census reads it as one whose table it cannot read, and fails naming
// it (unreadStatements).
func copyFromValue(info *types.Info, sel *ast.SelectorExpr) bool {
	if sel.Sel.Name != "CopyFrom" {
		return false
	}
	tv, ok := info.Types[sel]
	if !ok || tv.Type == nil {
		return false
	}
	sig, ok := tv.Type.Underlying().(*types.Signature)
	if !ok {
		return false
	}
	for i := range sig.Params().Len() {
		if types.TypeString(sig.Params().At(i).Type(), nil) == identifierType {
			return true
		}
	}
	return false
}

// tableRef is one table a statement reads, under one alias, the schema the statement names it in
// ("" where it names none), and the columns or JSON members (column.member) its constraints set
// equal to a parameter or another table's column.
type tableRef struct {
	table    string
	schema   string
	keys     map[string]bool
	match    map[string][]string
	inserted map[string]insertedValue
}

// scope is the tables, subqueries and functions one SELECT (or the statement around it) reads, by
// alias, with each common table expression it defines, by name, and the aliases that read one.
type scope struct {
	aliases  map[string]*tableRef
	refs     []*tableRef
	ctes     map[string]map[string]any
	cteAlias map[string]string
	parent   *scope
}

func (s *scope) cte(name string) bool {
	return s.cteDef(name) != nil
}

// cteDef is the definition of the common table expression name, in s or a scope around it.
func (s *scope) cteDef(name string) map[string]any {
	for ; s != nil; s = s.parent {
		if def := s.ctes[name]; def != nil {
			return def
		}
	}
	return nil
}

// names reports whether s or a scope around it names alias: a table, a subquery or a function read
// under it, or a common table expression of that name.
func (s *scope) names(alias string) bool {
	for ; s != nil; s = s.parent {
		if _, held := s.aliases[alias]; held || s.ctes[alias] != nil {
			return true
		}
	}
	return false
}

// cteOf is the common table expression alias reads, in s or a scope around it; "" for an alias of
// anything else.
func (s *scope) cteOf(alias string) string {
	for ; s != nil; s = s.parent {
		if _, held := s.aliases[alias]; held {
			return s.cteAlias[alias]
		}
	}
	return ""
}

// classifier holds the tables one statement reads (refs) and, by the address of each SELECT's
// parse node, the scope it reads in (scopes); a read of a view is a read of its definition's query.
// unread is why it cannot hold a read of a function's body or a trigger's (migrated.calls, fired).
type classifier struct {
	schema  migrated
	refs    []*tableRef
	scopes  map[uintptr]*scope
	cteUses map[string]int
	pushes  bool
	unread  []string
}

// classify is the sites of statement s: none for a value another statement renders in its place
// (inlined), whose reads that statement's sites hold; graph_tuples whole for a walk start the
// closure cannot reach (walkUnreached); those of its rebuild where it has one (rebuildOf); and
// otherwise the union of each parsing text's
// (classifyTree), read whole and unclassified each schema table whose name, or the name of a view
// that reads it (named), stands as a word of the SQL of a text of its reading that does not parse
// (unparsedTexts), whatever a parsing text reads of it, and each table a function such a text calls
// reads (callsIn), each table a name completed at run time can complete to, read whole
// (completions), and, read whole and unclassified, each table that none of them reads and that one
// of s's own texts (its calls left unread, as their callees' statements read their tables where
// they are written) mentions, itself or through a view, where it does not parse, or in a ⟨part⟩
// where it does. unknown is each name a parsing text reads as a table that is no table or view of
// sch and that no completion reads, a name a run-time part completes to none of them written with
// … where the part stands, each name a text that does not parse reads where FROM or JOIN names a
// relation that is none of them (unparsedRelations), for unnamedRelations to fail naming or pass by
// its reasons, and each function, trigger or view whose reads the census cannot hold, with why.
func classify(s statement, sch migrated) (out []site, unknown []string) {
	if s.inlined {
		return nil, nil
	}
	if s.walkUnreached {
		return []site{{Table: "graph_tuples", Pos: s.pos, Rule: "whole"}}, nil
	}
	if sites, ok := rebuilt(s); ok {
		return sites, nil
	}
	seen, sited, parsed := map[string]bool{}, map[string]bool{}, map[string]bool{}
	add := func(st site) {
		if id := siteID(st); !seen[id] {
			seen[id] = true
			out = append(out, st)
		}
	}
	if s.parsed != "" {
		for _, text := range strings.Split(s.parsed, variantSep) {
			parsed[text] = true
			sites, names := classifyTree(s.pos, parseText(text), sch)
			for _, st := range sites {
				sited[st.Table] = true
				add(st)
			}
			unknown = append(unknown, names...)
		}
	}
	for _, text := range s.unparsedTexts() {
		code, _ := sqlCode(placeholder.ReplaceAllString(text, "\x00"))
		code = strings.ToLower(code)
		held := sch.callsIn(code)
		for _, word := range nameWord.FindAllString(code, -1) {
			r := sch.named(word)
			held.tables = append(held.tables, r.tables...)
			held.unread = append(held.unread, r.unread...)
		}
		for _, t := range held.tables {
			sited[t] = true
			add(site{Table: t, Pos: s.pos, Rule: "whole-unclassified"})
		}
		unknown = append(unknown, held.unread...)
		unknown = append(unknown, unparsedRelations(text, code, sch)...)
	}
	for _, text := range append([]string{s.text}, strings.Split(s.own, variantSep)...) {
		unread := text
		if parsed[text] || parseText(text) != nil {
			unread = strings.Join(placeholder.FindAllString(text, -1), " ")
		}
		for _, m := range mentionedRE.FindAllStringSubmatch(strings.ToLower(unread), -1) {
			r := sch.named(m[1])
			for _, t := range r.tables {
				if !sited[t] {
					add(site{Table: t, Pos: s.pos, Rule: "whole-unclassified"})
				}
			}
			unknown = append(unknown, r.unread...)
		}
	}
	completed, unread := completions(s, sch)
	unknown = append(unknown, unread...)
	for _, tables := range completed {
		for _, t := range tables {
			sited[t] = true
			add(site{Table: t, Pos: s.pos, Rule: "whole"})
		}
	}
	var names []string
	for _, name := range slices.Compact(slices.Sorted(slices.Values(unknown))) {
		if strings.Contains(name, "census_unread_") && !standIn.MatchString(strings.TrimPrefix(name, "public.")) {
			if key, ok := completionOf(name, completed); ok {
				if len(completed[key]) == 0 {
					names = append(names, strings.TrimPrefix(key, "completed "))
				}
				continue
			}
			names = append(names, name)
			continue
		}
		switch tables, ok := completed["completed "+name+"…"]; {
		case !ok:
			names = append(names, name)
		case len(tables) == 0:
			names = append(names, name+"…")
		}
	}
	return out, names
}

// standIn is the whole of a name unreadParts stands in for a part the census cannot read.
var standIn = regexp.MustCompile(`^census_unread_[0-9]+$`)

// completionOf is the completion of completed (by "completed " and its start…end, completions)
// that name, a name a parsing text of a statement reads as a table, stands for: name holds, between
// the completion's start and end, the stand-in unreadParts writes for the part that completes it
// (census_unread_N, followed by a dot where a letter follows the part); false where none does.
func completionOf(name string, completed map[string][]string) (string, bool) {
	for _, key := range slices.Sorted(maps.Keys(completed)) {
		start, end, _ := strings.Cut(strings.TrimPrefix(key, "completed "), "…")
		if regexp.MustCompile(`^(?:public\.)?` + regexp.QuoteMeta(start) + `census_unread_[0-9]+\.?` + regexp.QuoteMeta(end) + `$`).MatchString(name) {
			return key, true
		}
	}
	return "", false
}

// named is what a read of name reads, a word of a text the census cannot parse or a name a part
// mentions: the table name, a materialized view's own rows among them, and what a read of the view
// name reads (migrated.viewed): each table its definition reads, through each view it reads and
// each function it calls; nothing for any other name.
func (sch migrated) named(name string) reads {
	var r reads
	if sch.tables[name] != nil {
		r.tables = append(r.tables, name)
	}
	if v, ok := sch.viewed[name]; ok {
		r.tables = append(r.tables, v.tables...)
		r.unread = append(r.unread, v.unread...)
	}
	return r
}

// fromWord is a name a text writes where FROM or JOIN names a relation, schema-qualified or not.
var fromWord = regexp.MustCompile(`\b(from|join)\s+(?:only\s+)?(?:([a-z_][a-z0-9_]*)\s*\.\s*)?([a-z_][a-z0-9_]*)`)

// relationEnd is how SQL goes on after a relation FROM or JOIN names, past a star for its
// descendant tables and an alias, a whole word: the text ends, or a part, a comma, a parenthesis,
// a semicolon or a word that goes on with a FROM list or a statement follows. A text that goes on
// otherwise is no statement Postgres parses there, as a sentence of prose is not.
var relationEnd = regexp.MustCompile(`^\s*(?:\*\s*)?(?:(?:as\s+)?[a-z_][a-z0-9_]*\b\s*)?(?:$|[,();\x00]|(?:where|join|inner|left|right|full|cross|natural|on|using|group|order|limit|offset|union|except|intersect|for|returning|window|having|fetch|tablesample|with|when|then|else|end|select|values|set|do|into)\b)`)

// unfollowed marks a name unparsedRelations gives that SQL cannot follow as the text does after it
// (relationEnd), for unnamedRelations to pass where the census cannot tell whether the text
// reaches a database call.
const unfollowed = "#unfollowed"

// unparsedRelations is each name text, a text of a statement that does not parse, reads where FROM
// or JOIN names a relation that is no table or view of sch, no common table expression text
// defines (cteDefinition) and no system catalog's, schema-qualified where text qualifies it, read
// in code, text's SQL as sqlCode gives it, lowercased, each part the census could not read a NUL,
// and marked unfollowed where SQL cannot go on as the text does after it. A name a part completes
// is the completion rule's (completions), a name a parenthesis follows is a function's, whose
// reads are its call's (callsIn), and the FROM of IS DISTINCT FROM or of a function's arguments
// names no relation (argumentFrom).
func unparsedRelations(text, code string, sch migrated) []string {
	defined := map[string]bool{}
	for _, m := range cteDefinition.FindAllStringSubmatch(text, -1) {
		defined[strings.ToLower(m[1])] = true
	}
	var out []string
	for _, loc := range fromWord.FindAllStringSubmatchIndex(code, -1) {
		after := code[loc[1]:]
		schema, name := "", code[loc[6]:loc[7]]
		if loc[4] >= 0 {
			schema = code[loc[4]:loc[5]]
		}
		written := name
		if schema != "" {
			written = schema + "." + name
		}
		switch {
		case code[loc[2]:loc[3]] == "from" && argumentFrom(code[:loc[0]]),
			strings.HasPrefix(after, "\x00"),
			strings.HasPrefix(strings.TrimLeft(after, " \t\r\n"), "("),
			schema == "" && (name == "lateral" || name == "rows"),
			schema == "pg_catalog", schema == "information_schema", schema == "" && strings.HasPrefix(name, "pg_"),
			(schema == "" || schema == "public") && (sch.tables[name] != nil || sch.views[name] != nil),
			schema == "" && defined[name]:
		case !relationEnd.MatchString(after):
			out = append(out, written+unfollowed)
		default:
			out = append(out, written)
		}
	}
	return out
}

// argumentFrom reports whether a FROM that follows before names no relation: IS [NOT] DISTINCT
// FROM's, or one among the arguments of EXTRACT, SUBSTRING, TRIM, OVERLAY or POSITION.
func argumentFrom(before string) bool {
	if lastWord.FindString(strings.TrimRight(before, " \t\r\n")) == "distinct" {
		return true
	}
	depth := 0
	for i := len(before) - 1; i >= 0; i-- {
		switch before[i] {
		case ')':
			depth++
		case '(':
			if depth > 0 {
				depth--
				continue
			}
			switch lastWord.FindString(strings.TrimRight(before[:i], " \t\r\n")) {
			case "extract", "substring", "trim", "overlay", "position":
				return true
			}
			return false
		}
	}
	return false
}

// copyTree is a copy of the parse tree v that shares no map or list with it, so a classifier that
// keys a scope by the address of its SELECT reads each copy on its own.
func copyTree(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, x := range tv {
			out[k] = copyTree(x)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, x := range tv {
			out[i] = copyTree(x)
		}
		return out
	}
	return v
}

// completedName is a name written where a table is named, after a word that names the place or a
// comma that continues a FROM list (fromListComma), that a part the census cannot read completes
// (its start, which may be none, as a schema prefix's part leaves it, and the name characters after
// the part), or that ends a text, which the code can complete when it writes the next.
var completedName = regexp.MustCompile(`(?i)(\b(?:from|join|into|update|using|copy)\s+|,\s*)(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)?(?:(⟨[^⟩]*⟩)([a-z0-9_]*)|$)`)

// completions is, by "completed" and each name completed at run time in a text of s (completedName),
// with … where the run-time part stands, the schema tables it can complete to: those whose names
// start with its start and end with what follows the part, and what each view so named reads
// (named); and why the census cannot hold the reads of such a view. A name that ends a text is one
// only where it is no schema table or view and no common table expression the text defines, since
// a text that ends a complete name is read as that name; a part with neither a start nor an end is
// a table part, which unreadStatements fails naming.
func completions(s statement, sch migrated) (map[string][]string, []string) {
	out := map[string][]string{}
	var unread []string
	texts := append([]string{s.text}, strings.Split(s.variants, variantSep)...)
	texts = append(texts, strings.Split(s.own, variantSep)...)
	texts = append(texts, s.readingTexts()...)
	for _, text := range slices.Compact(slices.Sorted(slices.Values(texts))) {
		for _, loc := range completedName.FindAllStringSubmatchIndex(text, -1) {
			if text[loc[2]] == ',' && !fromListComma(text[:loc[2]]) {
				continue
			}
			start, part, end := "", "", ""
			if loc[4] >= 0 {
				start = strings.ToLower(text[loc[4]:loc[5]])
			}
			if loc[6] >= 0 {
				part, end = text[loc[6]:loc[7]], strings.ToLower(text[loc[8]:loc[9]])
			}
			if start == "" && end == "" {
				continue
			}
			if part == "" {
				defines := regexp.MustCompile(`(?i)(?:^|[\s,(])` + regexp.QuoteMeta(start) + `\s*(?:\([^)]*\)\s*)?as\s+(?:(?:not\s+)?materialized\s+)?\(`)
				if sch.tables[start] != nil || sch.views[start] != nil || defines.MatchString(text) {
					continue
				}
			}
			name := "completed " + start + "…" + end
			for _, t := range append(slices.Collect(maps.Keys(sch.tables)), slices.Collect(maps.Keys(sch.views))...) {
				if completes(t, start, end) {
					r := sch.named(t)
					out[name] = append(out[name], r.tables...)
					unread = append(unread, r.unread...)
				}
			}
			out[name] = slices.Compact(slices.Sorted(slices.Values(out[name])))
		}
	}
	return out, unread
}

// parseText is the parse tree of one text of a statement, its unread parts stood in for as in a
// statement and then as in a fragment of a WITH list (unreadParts), read whole or as a fragment of
// a statement: the body of a SELECT or of its WHERE, a predicate an AND or OR continues, closed
// where the text leaves its parentheses open for the code to close, a list of common table
// expressions or the rest of one, the comma that continues the list after it included, a WITH
// list whose SELECT the code appends, a FROM list or a join to the statement's own tables
// (census_outer), or the arms of a CASE; nil where it parses as none.
func parseText(statementText string) any {
	for _, fragment := range []bool{false, true} {
		text := unreadParts(statementText, fragment)
		listed := strings.TrimRight(text, " \t\r\n,")
		closed := text + strings.Repeat(")", max(0, strings.Count(text, "(")-strings.Count(text, ")")))
		for _, candidate := range []string{
			text,
			"SELECT " + text,
			"SELECT 1 WHERE " + closed,
			"SELECT 1 WHERE true " + closed,
			"WITH " + listed + " SELECT 1",
			"WITH census_outer AS (SELECT 1)" + listed + " SELECT 1",
			listed + " SELECT 1",
			"SELECT 1 FROM " + text,
			"SELECT 1 FROM census_outer " + text,
			"SELECT 1 FROM census_outer, " + text,
			"SELECT CASE " + text + " END",
		} {
			if t, err := parseJSON(candidate); err == nil {
				return t
			}
		}
	}
	return nil
}

// parseError is, for a statement none of whose texts parses, the parser's error on its own text
// with its unread parts stood in for (unreadParts), and on its first variant, for reading why the
// census left it unclassified; "" for a statement a text of which parses.
func parseError(s statement) string {
	if s.parsed != "" || s.inlined || s.walkUnreached {
		return ""
	}
	var out []string
	for _, text := range []string{s.text, strings.Split(s.variants, variantSep)[0]} {
		if _, err := parseJSON(unreadParts(text, false)); err != nil {
			out = append(out, err.Error())
		}
	}
	return strings.Join(out, "; ")
}

// unreadParts is text with each ⟨part⟩ the census could not read, and a $ written before one (a
// placeholder's number), replaced by what can stand in its place: the start of a name where a
// suffix follows it, a table or column name beside a dot, a common table expression's definition
// where one stands in a WITH list (after WITH, before another definition, after one the list ended
// and before the statement's SELECT, or, with the WITH, first in parentheses or in the text and
// before a definition or SELECT), WHEN arms where a CASE's arms stand, a name where one is named
// (after FROM, JOIN, INTO, UPDATE or WITH [RECURSIVE], or first in an INSERT's column list or a
// conflict target), an alias and its dot where a name follows it at once, a subquery where it is
// alone in the parentheses of FROM, JOIN, LATERAL, EXISTS or a common table expression's AS [NOT]
// MATERIALIZED, a name where it is first in the column list of an alias or last in that of a
// common table expression, a list after IN or a row after VALUES, one assignment where it is an
// UPDATE's SET list (the rows an UPDATE changes are its WHERE's, whatever it sets), nothing where
// it follows a finished operand (appended), and otherwise a parameter. A fragment text is read as
// part of a WITH list: one first in it takes no WITH, and one that ends it after a definition the
// list ended is a definition too. A part's reads are those of the code that renders it, which the
// census reads there.
func unreadParts(text string, fragment bool) string {
	var b strings.Builder
	last, n := 0, 900
	for _, loc := range unreadPart.FindAllStringIndex(text, -1) {
		before, after := text[max(0, loc[0]-48):loc[0]], text[loc[1]:]
		rest := strings.TrimSpace(after)
		n++
		name := "census_unread_" + strconv.Itoa(n)
		stand := "$" + strconv.Itoa(n)
		cte := name + " as (select 1)"
		if rest != "" && !strings.HasPrefix(rest, ",") && !selectAfter.MatchString(after) {
			cte += ","
		}
		first := strings.TrimSpace(text[:loc[0]]) == ""
		defines := cteDefAfter.MatchString(after) || selectAfter.MatchString(after)
		switch {
		case quoted(text[:loc[0]]):
			stand = name
		case suffixAfter.MatchString(after):
			stand = name
		case strings.HasSuffix(before, ".") || strings.HasPrefix(after, "."):
			stand = name
		case materializedBefore.MatchString(before):
			stand = "(select 1)"
		case setOpBefore.MatchString(before):
			stand = " select 1 "
		case defines && (strings.HasSuffix(strings.TrimSpace(before), "(") || first && !fragment):
			stand = "with " + cte
		case withBefore.MatchString(before) && !nameDefAfter.MatchString(after), cteDefAfter.MatchString(after),
			endedCTEBefore.MatchString(before) && (selectAfter.MatchString(after) || fragment && rest == ""),
			first && fragment && defines:
			stand = cte
		case armsEndAfter.MatchString(after) && (caseBefore.MatchString(before) || caseOperandBefore(text[:loc[0]])):
			stand = " when null then null "
		case namedBefore.MatchString(before):
			stand = name
		case nameAfter.MatchString(after):
			stand = name + "."
		case subqueryBefore.MatchString(before) && (strings.HasPrefix(rest, ")") || clauseAfter.MatchString(after)):
			stand = "select 1"
		case aliasListBefore.MatchString(before), columnListAfter.MatchString(after), first && joinAfter.MatchString(after):
			stand = name
		case inBefore.MatchString(before):
			stand = "(" + stand + ")"
		case setBefore.MatchString(before):
			stand = name + " = null"
		case distinctOnBefore.MatchString(before):
		case appended(before):
			stand = ""
		}
		b.WriteString(text[last:loc[0]])
		b.WriteString(stand)
		last = loc[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

// caseOperandBefore reports whether before ends in the operand of a simple CASE, where its WHEN
// arms stand next: read back over the operand, at its own depth of parentheses and past each CASE
// it holds, the CASE comes before any WHEN, THEN, ELSE or clause.
func caseOperandBefore(before string) bool {
	s := strings.ToLower(placeholder.ReplaceAllString(before, " "))
	depth, nested := 0, 0
	for i := len(s) - 1; i >= 0; i-- {
		switch c := s[i]; {
		case c == '\'':
			open := strings.LastIndexByte(s[:i], '\'')
			if open < 0 {
				return false
			}
			i = open
		case c == ')':
			depth++
		case c == '(':
			if depth == 0 {
				return false
			}
			depth--
		case isWordByte(c):
			start := i
			for start > 0 && isWordByte(s[start-1]) {
				start--
			}
			word := s[start : i+1]
			i = start
			if depth > 0 {
				continue
			}
			switch word {
			case "end":
				nested++
			case "case":
				if nested == 0 {
					return true
				}
				nested--
			case "when", "then", "else", "select", "from", "where", "on":
				if nested == 0 {
					return false
				}
			}
		}
	}
	return false
}

// appended reports whether an unread part that follows before is appended to a finished operand,
// a fragment the code renders on its own (a further condition, a join, a clause) rather than an
// operand: before ends in a closing parenthesis, a quote or a quoted name, another unread part, or
// a word that is not a keyword an operand follows.
func appended(before string) bool {
	trimmed := strings.TrimRight(before, " \t\r\n")
	switch {
	case trimmed == "":
		return false
	case strings.HasSuffix(trimmed, ")"), strings.HasSuffix(trimmed, "'"), strings.HasSuffix(trimmed, `"`), strings.HasSuffix(trimmed, "⟩"):
		return true
	}
	word := lastWord.FindString(trimmed)
	return word != "" && !operandBefore[strings.ToLower(word)]
}

// operandBefore are the keywords an operand follows.
var operandBefore = map[string]bool{
	"select": true, "where": true, "and": true, "or": true, "not": true, "on": true, "by": true,
	"when": true, "then": true, "else": true, "case": true, "is": true, "set": true, "values": true,
	"returning": true, "limit": true, "offset": true, "distinct": true, "all": true, "any": true,
	"like": true, "ilike": true, "between": true, "having": true, "as": true, "using": true,
	"in": true, "exists": true, "lateral": true, "array": true, "interval": true, "return": true,
	"from": true, "join": true, "into": true, "update": true, "with": true, "recursive": true,
}

// unreadTablePart is a part the census could not read written where a table is named, after a word
// that names the place (a COPY's among them, copyFrom) or a comma that continues a FROM list
// (fromListComma), with the name characters that follow it, and its source.
var unreadTablePart = regexp.MustCompile(`(?i)(\b(?:from|join|into|update|using|copy)\s+|,\s*)(?:only\s+)?(?:public\.)?\$?(⟨([^⟩]*)⟩\w*)`)

// unreadTableParts is the source of each part of text the census could not read where a table is
// named, but of a name text itself defines as a common table expression, and of the target of an
// INSERT with no ON CONFLICT (plainInsertTarget), which read no table.
func unreadTableParts(text string) []string {
	var out []string
	for _, loc := range unreadTablePart.FindAllStringSubmatchIndex(text, -1) {
		if text[loc[2]] == ',' && !fromListComma(text[:loc[2]]) {
			continue
		}
		named := text[loc[4]:loc[5]]
		defines := regexp.MustCompile(`(?i)(?:^|[\s,(])` + regexp.QuoteMeta(named) + `\s*(?:\([^)]*\)\s*)?as\s+(?:(?:not\s+)?materialized\s+)?\(`)
		if !defines.MatchString(text) && !plainInsertTarget(text, loc[2], loc[1]) {
			out = append(out, text[loc[6]:loc[7]])
		}
	}
	return out
}

// plainInsertTarget reports whether the table part of text that ends at end, after the INTO that
// starts at into, is the target of an INSERT with no ON CONFLICT, which reads none of its target's
// rows, as a plain INSERT reads no row (classifier.insert): the word before INTO is INSERT, and no
// ON CONFLICT follows at the INSERT's own depth of parentheses before its statement ends, past
// each quoted literal and unread part.
func plainInsertTarget(text string, into, end int) bool {
	if !insertBefore.MatchString(text[:into]) {
		return false
	}
	s := strings.ToLower(placeholder.ReplaceAllString(text[end:], " "))
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'':
			closing := strings.IndexByte(s[i+1:], '\'')
			if closing < 0 {
				return false
			}
			i += closing + 1
		case c == '(':
			depth++
		case c == ')' && depth == 0, c == ';' && depth == 0:
			return true
		case c == ')':
			depth--
		case depth == 0 && (i == 0 || !isWordByte(s[i-1])) && onConflict.MatchString(s[i:]):
			return false
		}
	}
	return true
}

var (
	insertBefore = regexp.MustCompile(`(?i)\binsert\s+$`)
	onConflict   = regexp.MustCompile(`^on\s+conflict\b`)
)

// fromListComma reports whether a comma that follows before continues a FROM list or the USING
// list of a DELETE or a MERGE: read back over the comma's own depth of parentheses and past each
// quoted literal and unread part, its clause is FROM, JOIN, USING or the ON of a join, not that of
// DISTINCT ON.
func fromListComma(before string) bool {
	s := strings.ToLower(placeholder.ReplaceAllString(before, " "))
	depth := 0
	for i := len(s) - 1; i >= 0; i-- {
		switch c := s[i]; {
		case c == '\'':
			open := strings.LastIndexByte(s[:i], '\'')
			if open < 0 {
				return false
			}
			i = open
		case c == ')':
			depth++
		case c == '(':
			if depth == 0 {
				return false
			}
			depth--
		case isWordByte(c):
			start := i
			for start > 0 && isWordByte(s[start-1]) {
				start--
			}
			word := s[start : i+1]
			i = start
			if depth > 0 {
				continue
			}
			switch word {
			case "from", "join", "using":
				return true
			case "on":
				return lastWord.FindString(strings.TrimRight(s[:start], " \t\r\n")) != "distinct"
			case "select", "where", "group", "having", "order", "by", "limit", "offset", "fetch", "set",
				"values", "returning", "window", "into", "with", "union", "intersect", "except":
				return false
			}
		}
	}
	return false
}

// partTexts is s read by the part rule, where a text of s's last reading (readingTexts) reads a
// table the census cannot name: each such text (replaced) with each such part that is an
// expression of e as each text the part takes alone, every part read from the same struct choice
// (structChoices), and every other part as that text holds it, again for each part those texts
// then hold where a table is named (a part after a table part that takes ""), up to partRounds
// times; and each text that names a table, or a part where one is named, of each that each other
// part of those texts that is an expression of e takes alone, so the tables a part such as a join
// names are read too. A part that is no expression of e stays unread. read records each part's
// texts by "part" and its source, an other part's that name a table. nil past wideVariants texts
// of either kind.
func (r *renderer) partTexts(sc renderScope, e ast.Expr, s statement, read map[string][]string) (texts, replaced []string) {
	bases := slices.DeleteFunc(s.readingTexts(), func(t string) bool { return len(unreadTableParts(t)) == 0 })
	var parts, others []string
	for _, t := range bases {
		parts = append(parts, unreadTableParts(t)...)
		for _, m := range placeholder.FindAllString(t, -1) {
			others = append(others, strings.TrimSuffix(strings.TrimPrefix(m, "⟨"), "⟩"))
		}
	}
	others = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(others))), func(o string) bool {
		return slices.Contains(parts, o) || partExpr(e, o) == nil
	})
	var out []string
	extra := map[string]bool{}
	for _, choice := range r.structChoices(sc) {
		for _, other := range others {
			for _, t := range r.alts(choice, partExpr(e, other)) {
				if !mentionedRE.MatchString(strings.ToLower(t)) && len(unreadTableParts(t)) == 0 {
					continue
				}
				extra[t] = true
				read["part "+other] = append(read["part "+other], t)
			}
			read["part "+other] = slices.Compact(slices.Sorted(slices.Values(read["part "+other])))
			if len(read["part "+other]) == 0 {
				delete(read, "part "+other)
			}
		}
		if len(extra) > wideVariants {
			return nil, nil
		}
		texts := bases
		done := map[string]bool{}
		for range partRounds {
			var round []string
			for _, t := range texts {
				round = append(round, slices.DeleteFunc(unreadTableParts(t), func(p string) bool { return done[p] })...)
			}
			if len(round) == 0 {
				break
			}
			for _, part := range slices.Compact(slices.Sorted(slices.Values(round))) {
				done[part] = true
				x := partExpr(e, part)
				if x == nil {
					continue
				}
				given := slices.Compact(slices.Sorted(slices.Values(r.alts(choice, x))))
				read["part "+part] = slices.Compact(slices.Sorted(slices.Values(append(read["part "+part], given...))))
				placeholder := "⟨" + part + "⟩"
				var next []string
				for _, t := range texts {
					if !strings.Contains(t, placeholder) {
						next = append(next, t)
						continue
					}
					for _, g := range given {
						next = append(next, strings.ReplaceAll(t, placeholder, g))
					}
				}
				if texts = slices.Compact(slices.Sorted(slices.Values(next))); len(texts) > wideVariants {
					return nil, nil
				}
			}
		}
		if out = slices.Compact(slices.Sorted(slices.Values(append(out, texts...)))); len(out) > wideVariants {
			return nil, nil
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(append(out, slices.Collect(maps.Keys(extra))...)))), bases
}

// partRounds is how many times the part rule reads again the parts its own texts hold where a
// table is named.
const partRounds = 3

// partExpr is the expression of e whose source is part, the first one Inspect reaches; nil where
// none is.
func partExpr(e ast.Expr, part string) ast.Expr {
	var x ast.Expr
	ast.Inspect(e, func(n ast.Node) bool {
		if v, ok := n.(ast.Expr); ok && x == nil && types.ExprString(v) == part {
			x = v
		}
		return x == nil
	})
	return x
}

// whyUnread is why each part of e, the statement s of fn's body, that names a table the census
// cannot read is left unread (partWhy): the parts the texts of its last reading hold.
func (r *renderer) whyUnread(info *types.Info, b binder, body ast.Node, e ast.Expr, s statement) string {
	read := s.readingTexts()
	parts := map[string]bool{}
	for _, t := range read {
		for _, part := range unreadTableParts(t) {
			parts[part] = true
		}
	}
	var why []string
	for part := range parts {
		why = append(why, r.partWhy(info, b, body, e, s, part))
	}
	return strings.Join(slices.Compact(slices.Sorted(slices.Values(why))), "; ")
}

// partWhy is why part, the source of a part of e, the statement s, that names a table, is left
// unread: where the part alone takes texts that name its table, the texts of s that read one of them
// parse none, or with s's other parts they number past maxVariants; otherwise the field and why
// the census cannot read it (fieldWhy); the parameter and why paramTexts leaves it out; the local
// and the parameters its value holds; or the part itself where it is none of those.
func (r *renderer) partWhy(info *types.Info, b binder, body ast.Node, e ast.Expr, s statement, part string) string {
	x := partExpr(e, part)
	if x == nil {
		return part + ": the census cannot read it"
	}
	sc := renderScope{info: info, body: body, env: b.bind(), visiting: map[types.Object]bool{}}
	var texts []string
	for _, choice := range r.structChoices(sc) {
		texts = append(texts, r.alts(choice, x)...)
	}
	texts = slices.Compact(slices.Sorted(slices.Values(texts)))
	if len(texts) > 0 && !slices.ContainsFunc(texts, opensTable) {
		placeholder := "⟨" + part + "⟩"
		if slices.ContainsFunc(strings.Split(s.variants, variantSep), func(v string) bool { return !strings.Contains(v, placeholder) }) {
			return fmt.Sprintf("%s: it takes %d texts, and no text of the statement that reads one of them parses", part, len(texts))
		}
		return fmt.Sprintf("%s: it takes %d texts, and with the statement's other parts its texts number more than %d", part, len(texts), maxVariants)
	}
	switch v := x.(type) {
	case *ast.SelectorExpr:
		if s, ok := info.Selections[v]; ok && s.Kind() == types.FieldVal {
			return r.fieldWhy(info, v)
		}
	case *ast.Ident:
		local, ok := info.Uses[v].(*types.Var)
		if !ok {
			break
		}
		isParam := false
		for _, field := range b.params.List {
			for _, name := range field.Names {
				isParam = isParam || info.Defs[name] == local
			}
		}
		if isParam {
			if why, ok := r.unbound[unboundKey{local, callerDepth}]; ok {
				return why
			}
			return fmt.Sprintf("parameter %s of %s: the census cannot read the texts its calls pass", part, b.name)
		}
		var held []string
		ast.Inspect(body, func(n ast.Node) bool {
			s, ok := n.(*ast.AssignStmt)
			if !ok || !slices.ContainsFunc(s.Lhs, func(l ast.Expr) bool { id, ok := l.(*ast.Ident); return ok && info.ObjectOf(id) == local }) {
				return true
			}
			for _, rhs := range s.Rhs {
				ast.Inspect(rhs, func(n ast.Node) bool {
					if id, ok := n.(*ast.Ident); ok {
						if p, ok := info.Uses[id].(*types.Var); ok {
							if why, ok := r.unbound[unboundKey{p, callerDepth}]; ok {
								held = append(held, why)
							}
						}
					}
					return true
				})
			}
			return true
		})
		if len(held) > 0 {
			return fmt.Sprintf("local %s holds a parameter the census cannot read: %s", part, strings.Join(slices.Compact(slices.Sorted(slices.Values(held))), "; "))
		}
		return fmt.Sprintf("local %s: an assignment gives it a value the census cannot read", part)
	case *ast.CallExpr:
		return fmt.Sprintf("the call %s gives a text the census cannot read", part)
	}
	return part + ": the census cannot read it"
}

// fieldWhy is why the census cannot read the field sel names as a closed set: a statement assigns
// it, a literal of its type names fields by position, no literal names it, a literal gives it a
// value the census cannot read, its literals give it more than maxVariants texts, or it is read
// while one of its own values is.
func (r *renderer) fieldWhy(info *types.Info, sel *ast.SelectorExpr) string {
	name := r.fieldName(renderScope{info: info}, sel)
	tn := namedStruct(info.TypeOf(sel.X))
	if tn == nil {
		return fmt.Sprintf("field %s of a value of type %s, which is no struct type of the module", name, info.TypeOf(sel.X))
	}
	src := r.structs[tn]
	if src != nil {
		if at, ok := src.open[sel.Sel.Name]; ok {
			return fmt.Sprintf("field %s is assigned at %s, so the literals of %s are not all its values", name, r.at(at), tn.Name())
		}
		if at, ok := src.open[""]; ok {
			return fmt.Sprintf("field %s: a literal of %s at %s names its fields by position", name, tn.Name(), r.at(at))
		}
		if src.taken.IsValid() {
			return fmt.Sprintf("field %s: a value of %s goes by reference to, or comes from, %s at %s, %s, so the literals of %s are not all its values", name, tn.Name(), src.takenBy, r.at(src.taken), src.takenWhy, tn.Name())
		}
	}
	named := src != nil && slices.ContainsFunc(src.lits, func(l structLiteral) bool {
		return slices.ContainsFunc(l.lit.Elts, func(elt ast.Expr) bool {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				return false
			}
			key, ok := kv.Key.(*ast.Ident)
			return ok && key.Name == sel.Sel.Name
		})
	})
	if !named {
		return fmt.Sprintf("field %s: no composite literal of %s names it", name, tn.Name())
	}
	var texts []string
	for _, l := range src.lits {
		for _, elt := range l.lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if key, ok := kv.Key.(*ast.Ident); !ok || key.Name != sel.Sel.Name {
				continue
			}
			in := l.scope
			in.visiting = map[types.Object]bool{}
			given := r.alts(in, kv.Value)
			if unread := slices.IndexFunc(given, opensTable); unread >= 0 {
				return fmt.Sprintf("field %s: the literal of %s at %s gives it %q, which the census cannot read", name, tn.Name(), r.at(kv.Pos()), given[unread])
			}
			texts = append(texts, given...)
		}
	}
	if n := len(slices.Compact(slices.Sorted(slices.Values(texts)))); n > maxVariants {
		return fmt.Sprintf("field %s: the literals of %s give it %d texts, more than %d", name, tn.Name(), n, maxVariants)
	}
	return fmt.Sprintf("field %s is read while one of its own values is being read", name)
}

// readsUnreadTable reports whether a text of s's last reading (readingTexts) reads a table whose
// name the census could not read, so its sites cannot name every table it reads; unreadStatements
// fails the census naming each such statement that has no rebuild.
func readsUnreadTable(s statement) bool {
	return slices.ContainsFunc(s.readingTexts(), func(t string) bool { return len(unreadTableParts(t)) > 0 })
}

// readingTexts is the texts of s's last reading (reading), its variants where it has none, or its
// own text where it has neither.
func (s statement) readingTexts() []string {
	for _, texts := range []string{s.reading, s.variants} {
		if texts != "" {
			return strings.Split(texts, variantSep)
		}
	}
	return []string{s.text}
}

// classifyTree is the sites of one parsed text of the statement at pos: each table it reads, keyed,
// matched, a conflict or whole, a view's read being its definition's; and each name it reads as a
// table that is neither a table nor a view of the migrations, schema-qualified where the text
// qualifies it (unknown).
func classifyTree(pos string, tree any, sch migrated) (sites []site, unknown []string) {
	return classifyRead(pos, tree, sch, false)
}

// classifyRead is classifyTree, and where whole is true, tree being a whole statement the census
// writes itself (shadowSites), each filter of the statement on a column of a common table
// expression keys the read that column copies (cteBase). A text of B's code is read as a fragment
// of its statement where it does not parse whole (parseText), and a read of the expression outside
// the fragment can take rows past the filter, so B's own texts push none.
func classifyRead(pos string, tree any, sch migrated, whole bool) (out []site, unknown []string) {
	c := &classifier{schema: sch, cteUses: map[string]int{}, pushes: whole}
	var count func(v any)
	count = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			if name, _ := tv["relname"].(string); name != "" && tv["schemaname"] == nil {
				c.cteUses[name]++
			}
			for _, x := range tv {
				count(x)
			}
		case []any:
			for _, x := range tv {
				count(x)
			}
		}
	}
	count(tree)
	c.walk(tree, nil)
	seen := map[string]bool{}
	for _, ref := range c.refs {
		columns := c.schema.tables[ref.table]
		if columns == nil {
			name := ref.table
			if ref.schema != "" {
				name = ref.schema + "." + name
			}
			unknown = append(unknown, name)
			continue
		}
		real := func(k string) bool {
			col, _, _ := strings.Cut(k, ".")
			return columns[col]
		}
		var keys []string
		for k := range ref.keys {
			if real(k) {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		var match map[string][]string
		for k, consts := range ref.match {
			if real(k) {
				if match == nil {
					match = map[string][]string{}
				}
				match[k] = consts
			}
		}
		st := site{Table: ref.table, Pos: pos, Rule: "whole"}
		switch {
		case len(keys) > 0:
			st.Rule, st.Keys, st.Match = "keyed", keys, match
		case match != nil:
			st.Rule, st.Match = "matched", match
		case ref.inserted != nil && !slices.ContainsFunc(slices.Collect(maps.Keys(ref.inserted)), func(k string) bool { return !real(k) }):
			st.Rule, st.Inserted = "conflict", ref.inserted
		}
		id := siteID(st)
		if !seen[id] {
			seen[id] = true
			out = append(out, st)
		}
	}
	unknown = append(unknown, c.unread...)
	return out, slices.Compact(slices.Sorted(slices.Values(unknown)))
}

func parseJSON(sql string) (tree any, err error) {
	defer func() {
		if r := recover(); r != nil {
			fail(fmt.Errorf("the parser panicked on %q: %v", sql, r))
		}
	}()
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	raw, err := protojson.Marshal(parsed)
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(raw, &tree)
	return tree, err
}

func node(v any) (string, map[string]any, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return "", nil, false
	}
	for k, body := range m {
		if b, ok := body.(map[string]any); ok {
			return k, b, true
		}
	}
	return "", nil, false
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

// walk adds the reads of v, a node of the parse tree of a statement read in sc, to c: each call of
// a function the migrations leave reads each table its body reads (call), and each write of a
// table each table the triggers it fires read (fire), both held whole.
func (c *classifier) walk(v any, sc *scope) {
	if kind, body, ok := node(v); ok {
		if kind == "FuncCall" {
			c.call(body)
		}
		for _, w := range writtenTables(kind, body) {
			c.hold(c.schema.fire(w))
		}
		switch kind {
		case "SelectStmt":
			c.selectStmt(body, sc)
			return
		case "UpdateStmt", "DeleteStmt":
			inner := &scope{aliases: map[string]*tableRef{}, parent: sc}
			c.withClause(body, inner)
			c.from(body["relation"], inner)
			var quals []qual
			for _, f := range list(body["fromClause"]) {
				quals = append(quals, c.from(f, inner)...)
			}
			for _, f := range list(body["usingClause"]) {
				quals = append(quals, c.from(f, inner)...)
			}
			quals = append(quals, qual{expr: body["whereClause"]})
			for _, q := range quals {
				c.walk(q.expr, inner)
				c.filter(q.expr, inner, q.keyable)
			}
			for _, k := range []string{"targetList", "returningList"} {
				c.walk(body[k], inner)
			}
			return
		case "InsertStmt":
			c.insert(body, sc)
			return
		case "MergeStmt":
			inner := &scope{aliases: map[string]*tableRef{}, parent: sc}
			c.withClause(body, inner)
			c.from(body["relation"], inner)
			c.from(body["sourceRelation"], inner)
			for _, k := range []string{"joinCondition", "mergeWhenClauses", "returningList"} {
				c.walk(body[k], inner)
			}
			return
		case "CopyStmt":
			inner := &scope{aliases: map[string]*tableRef{}, parent: sc}
			if from, _ := body["is_from"].(bool); !from && body["relation"] != nil {
				c.from(body["relation"], inner)
			}
			c.walk(body["query"], inner)
			return
		case "SubLink":
			c.selectOf(body["subselect"], sc)
			c.walk(body["testexpr"], sc)
			return
		}
		for _, x := range v.(map[string]any) {
			c.walk(x, sc)
		}
		return
	}
	switch tv := v.(type) {
	case map[string]any:
		for _, x := range tv {
			c.walk(x, sc)
		}
	case []any:
		for _, x := range tv {
			c.walk(x, sc)
		}
	}
}

// call holds what a call of a function the migrations leave reads (migrated.calls), where body,
// a FuncCall, names one in public.
func (c *classifier) call(body map[string]any) {
	if name, ok := publicName(svals(list(body["funcname"]))); ok {
		if r, ok := c.schema.calls[name]; ok {
			c.hold(r)
		}
	}
}

// hold adds each table of r to c's reads, whole, and keeps why the census cannot hold the rest.
func (c *classifier) hold(r reads) {
	for _, t := range r.tables {
		c.refs = append(c.refs, &tableRef{table: t, keys: map[string]bool{}})
	}
	c.unread = append(c.unread, r.unread...)
}

// qual is a filter a statement applies, its WHERE or a join's condition, and keyable, the tables
// whose rows it filters (nil for every table of its own scope): an outer join's condition filters
// only the rows of its nullable side.
type qual struct {
	expr    any
	keyable map[*tableRef]bool
}

// filter keys the tables keyable allows, by default those sc itself reads, never an outer query's,
// by the equalities expr, a filter, requires: each conjunct of its top-level AND chain that sets a
// column equal to a parameter or another table's column (equality), or an IN subquery whose single
// column a bound value meets. An equality under OR, NOT, CASE or any other expression does not
// restrict which rows are read, so it keys nothing.
func (c *classifier) filter(expr any, sc *scope, keyable map[*tableRef]bool) {
	kind, body, ok := node(expr)
	if !ok {
		return
	}
	switch kind {
	case "BoolExpr":
		if op, _ := body["boolop"].(string); op == "AND_EXPR" {
			for _, arg := range list(body["args"]) {
				c.filter(arg, sc, keyable)
			}
		}
	case "A_Expr":
		c.equality(body, sc, keyable)
	case "SubLink":
		if t, _ := body["subLinkType"].(string); t != "ANY_SUBLINK" {
			return
		}
		if inner := c.subselectScope(body["subselect"], sc); inner != nil {
			if target := c.singleTarget(body["subselect"], inner); target != nil && c.bound(body["testexpr"], sc, target) {
				target.ref.keys[target.key] = true
			}
		}
	}
}

// insert adds the sites of an INSERT: its source's, and the rows its ON CONFLICT can meet. With a
// conflict target, the target's columns key the read where the value inserted into each is bound
// (a parameter or another table's column), and a constant inserted into one matches that constant;
// with no target, the read is a conflict site that names the value inserted into each column, and
// the check meets it on every unique index the catalog names (famMiscReadSite). A value of any other
// kind leaves a whole-table read. A plain INSERT reads no row.
func (c *classifier) insert(body map[string]any, sc *scope) {
	inner := &scope{aliases: map[string]*tableRef{}, parent: sc}
	c.withClause(body, inner)
	source := c.selectOf(body["selectStmt"], inner)
	if conflict, ok := body["onConflictClause"].(map[string]any); ok {
		rel, _ := body["relation"].(map[string]any)
		if table, _ := rel["relname"].(string); table != "" {
			ref := &tableRef{table: table, keys: map[string]bool{}}
			values := c.insertedValues(body, source, ref)
			infer, inferred := conflict["infer"].(map[string]any)
			switch {
			case !inferred:
				ref.inserted = values
			case values != nil:
				c.conflictTarget(ref, infer, values)
			}
			c.refs = append(c.refs, ref)
			c.walk(conflict["whereClause"], inner)
			c.walk(conflict["targetList"], inner)
		}
	}
	c.walk(body["returningList"], inner)
}

// conflictTarget keys ref by the columns of infer, an ON CONFLICT target, each bound in values, and
// matches each a constant was inserted into; a target column with any other value, or an index
// expression, leaves ref a whole-table read.
func (c *classifier) conflictTarget(ref *tableRef, infer map[string]any, values map[string]insertedValue) {
	keys, match := map[string]bool{}, map[string][]string{}
	for _, e := range list(infer["indexElems"]) {
		_, elem, ok := node(e)
		name, _ := elem["name"].(string)
		v, held := values[name]
		switch {
		case !ok || name == "" || !held || v.Unknown || v.Bound && len(v.Const) > 0:
			return
		case v.Bound:
			keys[name] = true
		default:
			match[name] = v.Const
		}
	}
	ref.keys = keys
	if len(match) > 0 {
		ref.match = match
	}
}

// insertedValues is, by column, the values an INSERT (body) puts into it across its VALUES rows or
// its SELECT's targets: bound (a parameter or a column of a table its source, the scope of its
// SELECT, reads), constants, or unknown; nil where its columns or rows cannot be read.
func (c *classifier) insertedValues(body map[string]any, source *scope, ref *tableRef) map[string]insertedValue {
	at := map[string]int{}
	for i, col := range list(body["cols"]) {
		if _, target, ok := node(col); ok {
			if name, _ := target["name"].(string); name != "" {
				at[name] = i
			}
		}
	}
	_, sel, ok := node(body["selectStmt"])
	if !ok || source == nil || len(at) == 0 {
		return nil
	}
	var rows [][]any
	if values := list(sel["valuesLists"]); len(values) > 0 {
		for _, v := range values {
			_, l, ok := node(v)
			if !ok {
				return nil
			}
			rows = append(rows, list(l["items"]))
		}
	} else {
		var row []any
		for _, t := range list(sel["targetList"]) {
			_, rt, ok := node(t)
			if !ok {
				return nil
			}
			row = append(row, rt["val"])
		}
		rows = append(rows, row)
	}
	self := &colRef{ref: ref}
	out := make(map[string]insertedValue, len(at))
	for col, i := range at {
		var v insertedValue
		for _, row := range rows {
			if i >= len(row) {
				v.Unknown = true
			} else if k, ok := sqlConst(row[i]); ok {
				if !slices.Contains(v.Const, k) {
					v.Const = append(v.Const, k)
				}
			} else if c.bound(row[i], source, self) {
				v.Bound = true
			} else {
				v.Unknown = true
			}
		}
		out[col] = v
	}
	return out
}

// sqlConst is the text of v, a constant (A_Const, through any cast): a string as itself, a number
// as its digits and a boolean as true or false, as a row's JSON scalar reads; NULL is none.
func sqlConst(v any) (string, bool) {
	kind, body, ok := node(unwrap(v))
	if !ok || kind != "A_Const" {
		return "", false
	}
	if isNull, _ := body["isnull"].(bool); isNull {
		return "", false
	}
	for k, inner := range body {
		m, ok := inner.(map[string]any)
		if !ok {
			continue
		}
		switch k {
		case "sval":
			s, _ := m["sval"].(string)
			if standsUnread(s) {
				return "", false
			}
			return s, true
		case "ival":
			n, _ := m["ival"].(float64)
			return strconv.FormatInt(int64(n), 10), true
		case "fval":
			s, _ := m["fval"].(string)
			return s, true
		case "boolval":
			b, _ := m["boolval"].(bool)
			return strconv.FormatBool(b), true
		}
	}
	return "", false
}

// standsUnread reports whether a literal holds a part the census cannot read (unreadParts): it
// names no value B writes, so it is neither a constant a site filters by nor a JSON member it keys.
func standsUnread(literal string) bool {
	return strings.Contains(literal, "census_unread_")
}

// quoted reports whether a part that follows before stands inside a quoted literal: before, outside
// the parts the census could not read, leaves a single-quoted string open (sqlCode).
func quoted(before string) bool {
	_, open := sqlCode(placeholder.ReplaceAllString(before, ""))
	return open
}

// sqlCode is s with each single-quoted string (the backslash escapes of one written E'...' among
// them), dollar-quoted string and comment a space and each double-quoted name its name between
// spaces, so the words left are the SQL's own. A quote, a comment or a dollar quote s does not
// close is no literal to it: the rest of s stays as it is written, since the text the code sends
// can close it, so no word after it is dropped; open reports whether s ends inside a single-quoted
// string.
func sqlCode(s string) (code string, open bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		rest := s[i:]
		switch {
		case s[i] == '\'':
			escapes := i > 0 && (s[i-1] == 'E' || s[i-1] == 'e') && (i == 1 || !isWordByte(s[i-2]))
			j := i + 1
			for ; j < len(s) && s[j] != '\''; j++ {
				if escapes && s[j] == '\\' {
					j++
				}
			}
			if j >= len(s) {
				b.WriteString(rest)
				return b.String(), true
			}
			b.WriteByte(' ')
			i = j
		case s[i] == '"':
			end := strings.IndexByte(rest[1:], '"')
			if end < 0 {
				b.WriteString(rest)
				return b.String(), false
			}
			b.WriteString(" " + rest[1:end+1] + " ")
			i += end + 1
		case strings.HasPrefix(rest, "--"):
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				b.WriteString(rest)
				return b.String(), false
			}
			b.WriteByte(' ')
			i += end
		case strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest[2:], "*/")
			if end < 0 {
				b.WriteString(rest)
				return b.String(), false
			}
			b.WriteByte(' ')
			i += end + 3
		case s[i] == '$' && (i == 0 || !isWordByte(s[i-1])) && dollarTag.MatchString(rest):
			tag := dollarTag.FindString(rest)
			end := strings.Index(rest[len(tag):], tag)
			if end < 0 {
				b.WriteString(rest)
				return b.String(), false
			}
			b.WriteByte(' ')
			i += len(tag) + end + len(tag) - 1
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String(), false
}

// dollarTag opens or closes a dollar-quoted string: $$ or $tag$.
var dollarTag = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)

// isWordByte reports whether b can be part of a SQL name.
func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func (c *classifier) withClause(body map[string]any, sc *scope) {
	with, ok := body["withClause"].(map[string]any)
	if !ok {
		return
	}
	for _, cte := range list(with["ctes"]) {
		if _, b, ok := node(cte); ok {
			if name, _ := b["ctename"].(string); name != "" {
				if sc.ctes == nil {
					sc.ctes = map[string]map[string]any{}
				}
				sc.ctes[name] = b
			}
			c.walk(b["ctequery"], sc)
		}
	}
}

func (c *classifier) selectOf(v any, sc *scope) *scope {
	if kind, body, ok := node(v); ok && kind == "SelectStmt" {
		return c.selectStmt(body, sc)
	}
	c.walk(v, sc)
	return nil
}

// subselectScope is the scope of v, a subquery selectStmt has walked already, so a filter can
// resolve the subquery's single column.
func (c *classifier) subselectScope(v any, sc *scope) *scope {
	kind, body, ok := node(v)
	if !ok || kind != "SelectStmt" {
		return nil
	}
	return c.scopes[reflect.ValueOf(body).Pointer()]
}

func (c *classifier) selectStmt(body map[string]any, sc *scope) *scope {
	inner := &scope{aliases: map[string]*tableRef{}, parent: sc}
	if c.scopes == nil {
		c.scopes = map[uintptr]*scope{}
	}
	c.scopes[reflect.ValueOf(body).Pointer()] = inner
	c.withClause(body, inner)
	for _, arm := range []string{"larg", "rarg"} {
		if b, ok := body[arm].(map[string]any); ok {
			if kind, wrapped, ok := node(b); ok && kind == "SelectStmt" {
				b = wrapped
			}
			c.selectStmt(b, inner)
		}
	}
	var quals []qual
	for _, f := range list(body["fromClause"]) {
		quals = append(quals, c.from(f, inner)...)
	}
	quals = append(quals, qual{expr: body["whereClause"]})
	for _, q := range quals {
		c.walk(q.expr, inner)
		c.filter(q.expr, inner, q.keyable)
	}
	for _, k := range []string{"targetList", "groupClause", "havingClause", "sortClause", "valuesLists", "distinctClause"} {
		c.walk(body[k], inner)
	}
	return inner
}

// from adds a from-list item to sc and answers the join conditions it holds, which are applied
// once every item is in scope, each with the tables its join lets it filter.
func (c *classifier) from(v any, sc *scope) []qual {
	kind, body, ok := node(v)
	if !ok {
		if m, isMap := v.(map[string]any); isMap && m["relname"] != nil {
			kind, body, ok = "RangeVar", m, true
		}
	}
	if !ok {
		return nil
	}
	switch kind {
	case "RangeVar":
		table, _ := body["relname"].(string)
		alias := table
		if a, ok := body["alias"].(map[string]any); ok {
			if name, _ := a["aliasname"].(string); name != "" {
				alias = name
			}
		}
		schema, _ := body["schemaname"].(string)
		if schema == "" && sc.cte(table) {
			sc.aliases[alias] = nil
			if sc.cteAlias == nil {
				sc.cteAlias = map[string]string{}
			}
			sc.cteAlias[alias] = table
			return nil
		}
		if def := c.schema.views[table]; def != nil && (schema == "" || schema == "public") {
			// The definition's names were bound where the view was created, and follow each rename
			// since (renameRelation), not this statement's common table expressions, so its query is
			// walked in no scope of the statement's. A materialized view's rows are a snapshot of
			// their own, read whole beside what its definition reads.
			c.walk(copyTree(def), nil)
			if c.schema.tables[table] != nil {
				c.hold(reads{tables: []string{table}})
			}
			sc.aliases[alias] = nil
			return nil
		}
		ref := &tableRef{table: table, schema: schema, keys: map[string]bool{}}
		sc.aliases[alias] = ref
		sc.refs = append(sc.refs, ref)
		c.refs = append(c.refs, ref)
	case "JoinExpr":
		before := len(sc.refs)
		quals := c.from(body["larg"], sc)
		middle := len(sc.refs)
		quals = append(quals, c.from(body["rarg"], sc)...)
		var keyable map[*tableRef]bool
		switch body["jointype"] {
		case "JOIN_LEFT":
			keyable = refSet(sc.refs[middle:])
		case "JOIN_RIGHT":
			keyable = refSet(sc.refs[before:middle])
		case "JOIN_FULL":
			keyable = map[*tableRef]bool{}
		}
		return append(quals, qual{expr: body["quals"], keyable: keyable})
	case "RangeSubselect", "RangeFunction":
		c.walk(body["subquery"], sc)
		c.walk(body["functions"], sc)
		if a, ok := body["alias"].(map[string]any); ok {
			if name, _ := a["aliasname"].(string); name != "" {
				sc.aliases[name] = nil
			}
		}
	default:
		c.walk(v, sc)
	}
	return nil
}

func refSet(refs []*tableRef) map[*tableRef]bool {
	out := make(map[*tableRef]bool, len(refs))
	for _, r := range refs {
		out[r] = true
	}
	return out
}

// colRef is a column, or a member of a JSON column, of a table one scope reads.
type colRef struct {
	ref *tableRef
	key string
}

func unwrap(v any) any {
	for {
		kind, body, ok := node(v)
		if !ok || kind != "TypeCast" {
			return v
		}
		v = body["arg"]
	}
}

// svals is the text of each String node of fields, and * for any other node.
func svals(fields []any) []string {
	var out []string
	for _, f := range fields {
		if _, b, ok := node(f); ok {
			if s, ok := b["sval"].(string); ok {
				out = append(out, s)
				continue
			}
		}
		out = append(out, "*")
	}
	return out
}

// column resolves v, a ColumnRef or a JSON member of one, to the tables in scope it can name.
func (c *classifier) column(v any, sc *scope) []colRef {
	v = unwrap(v)
	kind, body, ok := node(v)
	if !ok {
		return nil
	}
	member := ""
	if kind == "A_Expr" {
		op := svals(list(body["name"]))
		if len(op) != 1 || op[0] != "->>" && op[0] != "->" {
			return nil
		}
		if _, k, ok := node(unwrap(body["rexpr"])); ok {
			if sv, ok := k["sval"].(map[string]any); ok {
				member, _ = sv["sval"].(string)
			}
		}
		if member == "" || standsUnread(member) {
			return nil
		}
		kind, body, ok = node(unwrap(body["lexpr"]))
		if !ok {
			return nil
		}
	}
	if kind != "ColumnRef" {
		return nil
	}
	fields := svals(list(body["fields"]))
	if len(fields) == 0 || fields[len(fields)-1] == "*" {
		return nil
	}
	col := fields[len(fields)-1]
	key := col
	if member != "" {
		key = col + "." + member
	}
	if len(fields) >= 2 {
		alias := fields[len(fields)-2]
		for s := sc; s != nil; s = s.parent {
			if ref, held := s.aliases[alias]; held {
				if ref == nil {
					return nil
				}
				return []colRef{{ref, key}}
			}
		}
		return nil
	}
	for s := sc; s != nil; s = s.parent {
		var out []colRef
		for _, ref := range s.refs {
			if c.schema.tables[ref.table][col] {
				out = append(out, colRef{ref, key})
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func isParam(v any) bool {
	kind, _, ok := node(unwrap(v))
	return ok && kind == "ParamRef"
}

// bound reports whether v, the other side of an equality with target, is a parameter, a column of
// a table other than target's, or a COALESCE of such values, whose result is one of them. A column
// of an alias no scope names is one of the statement a fragment is sent in (parseText's
// fragments), a table other than any the fragment reads. A column of a common table expression
// that copies a column of rows the closure selects (cteColumnCopied), and a subquery whose one
// target is a column of a table its own read keys, give values of rows the closure holds, which it
// carries to its fixpoint, so they bind as a walk's steps do; copied from a read the census holds
// whole, or computed, they bind nothing.
func (c *classifier) bound(v any, sc *scope, target *colRef) bool {
	if isParam(v) {
		return true
	}
	kind, body, ok := node(unwrap(v))
	switch {
	case ok && kind == "CoalesceExpr":
		args := list(body["args"])
		for _, arg := range args {
			if !c.bound(arg, sc, target) {
				return false
			}
		}
		return len(args) > 0
	case ok && kind == "ColumnRef":
		if fields := svals(list(body["fields"])); len(fields) >= 2 {
			alias := fields[len(fields)-2]
			if !sc.names(alias) {
				return true
			}
			if name := sc.cteOf(alias); name != "" && c.cteColumnCopied(name, fields[len(fields)-1], sc, target.ref, map[string]bool{}) {
				return true
			}
		}
	case ok && kind == "SubLink":
		if t, _ := body["subLinkType"].(string); t == "EXPR_SUBLINK" {
			if inner := c.subselectScope(body["subselect"], sc); inner != nil {
				if one := c.singleTarget(body["subselect"], inner); one != nil && one.ref != target.ref && len(one.ref.keys) > 0 {
					return true
				}
			}
		}
	}
	for _, other := range c.column(v, sc) {
		if other.ref != target.ref {
			return true
		}
	}
	return false
}

// cteColumnCopied reports whether column col of the common table expression name, defined in sc or
// a scope around it, holds in each arm of its query a parameter or a column of a table that arm
// reads keyed (or of target, the read whose key the column is being judged for, as a recursive
// arm's step is), or such a column of a common table expression; a recursive reference to a column
// being judged counts as copied, its rows being the arms' own.
func (c *classifier) cteColumnCopied(name, col string, sc *scope, target *tableRef, judging map[string]bool) bool {
	if judging[name+"."+col] {
		return true
	}
	judging[name+"."+col] = true
	def := sc.cteDef(name)
	if def == nil {
		return false
	}
	_, query, ok := node(def["ctequery"])
	if !ok {
		return false
	}
	arms := setArms(query)
	at := -1
	for i, alias := range svals(list(def["aliascolnames"])) {
		if alias == col {
			at = i
		}
	}
	if at < 0 && len(arms) > 0 {
		for i, t := range list(arms[0]["targetList"]) {
			if _, rt, ok := node(t); ok && targetName(rt) == col {
				at = i
			}
		}
	}
	if at < 0 {
		return false
	}
	for _, arm := range arms {
		armScope := c.scopes[reflect.ValueOf(arm).Pointer()]
		targets := list(arm["targetList"])
		if armScope == nil || at >= len(targets) {
			return false
		}
		_, rt, ok := node(targets[at])
		if !ok {
			return false
		}
		val := unwrap(rt["val"])
		if isParam(val) {
			continue
		}
		if cols := c.column(val, armScope); len(cols) == 1 && cols[0].ref != nil {
			if len(cols[0].ref.keys) == 0 && cols[0].ref != target {
				return false
			}
			continue
		}
		kind, ref, ok := node(val)
		if !ok || kind != "ColumnRef" {
			return false
		}
		fields := svals(list(ref["fields"]))
		if len(fields) < 2 {
			return false
		}
		other := armScope.cteOf(fields[len(fields)-2])
		if other == "" || !c.cteColumnCopied(other, fields[len(fields)-1], armScope, target, judging) {
			return false
		}
	}
	return len(arms) > 0
}

// cteBase is the column of a table read that v, a column of a common table expression or a JSON
// member of one, copies row for row in each arm of the expression's query that does: the arm's
// target of that name is that read's column, or the arm selects * of one read alone, and the arm
// keeps each row of its own (rowLocal). Where the statement reads the expression once (cteUses),
// in sc itself, a filter of sc on v passes only rows of that read whose column passes it, whether
// or not PostgreSQL inlines the expression, so it keys that read as a filter on the column itself
// does; read twice, the other read can take rows past the filter. A recursive expression keys
// none: its walk reads rows past the filter; nor does an expression any set operation of which,
// at its top or nested in an arm, limits or offsets its own rows, which it takes whatever their
// column holds (setOpLimits).
func (c *classifier) cteBase(v any, sc *scope) []colRef {
	kind, body, ok := node(unwrap(v))
	member := ""
	if ok && kind == "A_Expr" {
		if op := svals(list(body["name"])); len(op) != 1 || op[0] != "->>" && op[0] != "->" {
			return nil
		}
		if _, k, ok := node(unwrap(body["rexpr"])); ok {
			if sv, ok := k["sval"].(map[string]any); ok {
				member, _ = sv["sval"].(string)
			}
		}
		if member == "" || standsUnread(member) {
			return nil
		}
		kind, body, ok = node(unwrap(body["lexpr"]))
	}
	if !ok || kind != "ColumnRef" {
		return nil
	}
	fields := svals(list(body["fields"]))
	var name string
	switch len(fields) {
	case 1:
		if len(sc.aliases) == 1 && len(sc.cteAlias) == 1 {
			for _, cte := range sc.cteAlias {
				name = cte
			}
		}
	case 2:
		name = sc.cteAlias[fields[0]]
	default:
		return nil
	}
	col := fields[len(fields)-1]
	def := sc.cteDef(name)
	if def == nil || def["cterecursive"] == true || c.cteUses[name] != 1 {
		return nil
	}
	qkind, query, ok := node(def["ctequery"])
	if !ok || qkind != "SelectStmt" || setOpLimits(query) {
		return nil
	}
	arms := setArms(query)
	at := slices.Index(svals(list(def["aliascolnames"])), col)
	if at < 0 {
		for i, t := range list(arms[0]["targetList"]) {
			if _, rt, ok := node(t); ok && targetName(rt) == col {
				at = i
			}
		}
	}
	var out []colRef
	for _, arm := range arms {
		armScope := c.scopes[reflect.ValueOf(arm).Pointer()]
		targets := list(arm["targetList"])
		if armScope == nil || !rowLocal(arm) || at >= len(targets) || at < 0 && len(targets) != 1 {
			continue
		}
		var copied *colRef
		switch _, rt, _ := node(targets[max(at, 0)]); {
		case at >= 0 && at < len(targets):
			if cols := c.column(rt["val"], armScope); len(cols) == 1 && cols[0].ref != nil && !strings.Contains(cols[0].key, ".") {
				copied = &cols[0]
			}
		case len(arms) == 1:
			_, star, _ := node(unwrap(rt["val"]))
			parts := svals(list(star["fields"]))
			if len(parts) == 0 || parts[len(parts)-1] != "*" {
				break
			}
			var from *tableRef
			switch alias := parts[:len(parts)-1]; {
			case len(alias) == 1:
				from = armScope.aliases[alias[0]]
			case len(armScope.refs) == 1 && len(armScope.aliases) == 1:
				from = armScope.refs[0]
			}
			if from != nil && c.schema.tables[from.table][col] {
				copied = &colRef{from, col}
			}
		}
		if copied != nil {
			if member != "" {
				copied.key += "." + member
			}
			out = append(out, *copied)
		}
	}
	return out
}

// rowLocal reports whether each row a SELECT gives comes from one row of what it reads, its other
// rows apart: it groups none, filters no groups, takes no distinct rows, limits and offsets none,
// and computes and names no window.
func rowLocal(arm map[string]any) bool {
	for _, k := range []string{"groupClause", "havingClause", "distinctClause", "limitCount", "limitOffset", "windowClause"} {
		if arm[k] != nil {
			return false
		}
	}
	window := false
	var find func(v any)
	find = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			if kind, body, ok := node(tv); ok && kind == "FuncCall" && body["over"] != nil {
				window = true
			}
			for _, x := range tv {
				find(x)
			}
		case []any:
			for _, x := range tv {
				find(x)
			}
		}
	}
	find(arm["targetList"])
	return !window
}

// setOpLimits reports whether query, or a set operation nested in its arms, is a set operation
// that limits or offsets its own rows.
func setOpLimits(query map[string]any) bool {
	if query["larg"] == nil {
		return false
	}
	if query["limitCount"] != nil || query["limitOffset"] != nil {
		return true
	}
	for _, arm := range []string{"larg", "rarg"} {
		b, ok := query[arm].(map[string]any)
		if !ok {
			continue
		}
		if kind, wrapped, ok := node(b); ok && kind == "SelectStmt" {
			b = wrapped
		}
		if setOpLimits(b) {
			return true
		}
	}
	return false
}

// setArms is each SELECT a set operation's query is made of, in order, or query itself.
func setArms(query map[string]any) []map[string]any {
	var out []map[string]any
	for _, arm := range []string{"larg", "rarg"} {
		b, ok := query[arm].(map[string]any)
		if !ok {
			continue
		}
		if kind, wrapped, ok := node(b); ok && kind == "SelectStmt" {
			b = wrapped
		}
		out = append(out, setArms(b)...)
	}
	if len(out) == 0 {
		out = []map[string]any{query}
	}
	return out
}

// targetName is the name a SELECT's target answers as: its alias, or the column it names.
func targetName(rt map[string]any) string {
	if name, _ := rt["name"].(string); name != "" {
		return name
	}
	if kind, ref, ok := node(unwrap(rt["val"])); ok && kind == "ColumnRef" {
		if fields := svals(list(ref["fields"])); len(fields) > 0 {
			return fields[len(fields)-1]
		}
	}
	return ""
}

func (c *classifier) singleTarget(v any, sc *scope) *colRef {
	_, body, ok := node(v)
	if !ok {
		return nil
	}
	targets := list(body["targetList"])
	if len(targets) != 1 {
		return nil
	}
	_, rt, ok := node(targets[0])
	if !ok {
		return nil
	}
	cols := c.column(rt["val"], sc)
	if len(cols) != 1 {
		return nil
	}
	return &cols[0]
}

// equality keys each column of a table keyable holds that an = (or IN, or = ANY) of body sets equal
// to a bound value, and matches each one an = or IN sets equal to constants alone to those
// constants; a row expression on both sides pairs its members in order. Where keyable is nil, the
// filter is the statement's own (its WHERE or an inner join's condition), and in a statement whose
// filters push (classifyRead) it keys too the read a column of a common table expression copies
// row for row (cteBase).
func (c *classifier) equality(body map[string]any, sc *scope, keyable map[*tableRef]bool) {
	pushable := keyable == nil && c.pushes
	if keyable == nil {
		keyable = refSet(sc.refs)
	}
	filtered := func(v any) []colRef {
		var out []colRef
		for _, col := range c.column(v, sc) {
			if keyable[col.ref] {
				out = append(out, col)
			}
		}
		if pushable {
			out = append(out, c.cteBase(v, sc)...)
		}
		return out
	}
	kind, _ := body["kind"].(string)
	op := svals(list(body["name"]))
	if len(op) != 1 || op[0] != "=" {
		return
	}
	pairs := [][2]any{{body["lexpr"], body["rexpr"]}}
	if _, l, ok := node(unwrap(body["lexpr"])); ok && kind == "AEXPR_OP" {
		if _, r, ok := node(unwrap(body["rexpr"])); ok {
			la, ra := list(l["args"]), list(r["args"])
			if len(la) > 0 && len(la) == len(ra) {
				pairs = pairs[:0]
				for i := range la {
					pairs = append(pairs, [2]any{la[i], ra[i]})
				}
			}
		}
	}
	match := func(col colRef, consts []string) {
		if col.ref.match == nil {
			col.ref.match = map[string][]string{}
		}
		for _, k := range consts {
			if !slices.Contains(col.ref.match[col.key], k) {
				col.ref.match[col.key] = append(col.ref.match[col.key], k)
			}
		}
	}
	for _, p := range pairs {
		switch kind {
		case "AEXPR_OP", "AEXPR_OP_ANY":
			for _, side := range [2][2]any{{p[0], p[1]}, {p[1], p[0]}} {
				for _, col := range filtered(side[0]) {
					if c.bound(side[1], sc, &col) {
						col.ref.keys[col.key] = true
					} else if k, ok := sqlConst(side[1]); ok && kind == "AEXPR_OP" {
						match(col, []string{k})
					}
				}
			}
		case "AEXPR_IN":
			items := list(p[1])
			if _, l, ok := node(p[1]); ok {
				items = list(l["items"])
			}
			for _, col := range filtered(p[0]) {
				if len(items) == 0 {
					continue
				}
				bound, consts := true, []string{}
				for _, item := range items {
					bound = bound && c.bound(item, sc, &col)
					if k, ok := sqlConst(item); ok {
						consts = append(consts, k)
					}
				}
				switch {
				case bound:
					col.ref.keys[col.key] = true
				case len(consts) == len(items):
					match(col, consts)
				}
			}
		}
	}
}

// siteID is st's identity among the census's sites: its whole JSON.
func siteID(st site) string {
	raw, err := json.Marshal(st)
	fail(err)
	return string(raw)
}

// migrated is what the migrations leave: each table with its columns, a materialized view among
// them with none, since its rows are a snapshot of its own, whose columns key no read the census
// knows; each view, plain or materialized, with the query its definition runs, a SelectStmt parse
// node; each function the migrations create in public, by name, with each of its overloads; and
// each table's triggers, by table and name. Once resolve has run, calls is what a call of each
// function reads, fired what a write of each table reads through the triggers it fires, by the
// write's trigger event, viewed what a read of each view reads (reads), and called a call of one
// of those functions as SQL writes it: its name, in public or unqualified, and its parenthesis.
type migrated struct {
	tables    map[string]map[string]bool
	views     map[string]any
	functions map[string][]*sqlFunction
	triggers  map[string]map[string]sqlTrigger
	calls     map[string]reads
	fired     map[string]map[int]reads
	viewed    map[string]reads
	called    *regexp.Regexp
}

// sqlFunction is one overload of a function the migrations leave: its argument types, the parse
// tree of each statement and expression its body runs, whether the body was bound where the
// function was created (a BEGIN ATOMIC or RETURN body, whose names a later rename of a relation
// follows, as a view's do), and why the census cannot read the body ("" where it can).
type sqlFunction struct {
	signature string
	body      []any
	atomic    bool
	unread    string
}

// sqlTrigger is one trigger on a table: the function it runs, the events it fires on (the trigger
// event bits), its WHEN condition's parse tree and the names its REFERENCING clause gives the
// write's transition tables, the old and new rows of the table, which its function reads as such.
type sqlTrigger struct {
	function    string
	events      int
	when        any
	transitions []string
}

// The trigger events a write fires, the bits of a trigger's events as Postgres's parser writes
// them (CreateTrigStmt's events, pg_trigger's tgtype).
const (
	onInsert   = 1 << 2
	onDelete   = 1 << 3
	onUpdate   = 1 << 4
	onTruncate = 1 << 5
)

var triggerEvents = []int{onInsert, onDelete, onUpdate, onTruncate}

// reads is what a call of a function, a write that fires a table's triggers or a read of a view
// reads: each table, held whole, and why the census cannot read the rest, each naming the
// function, trigger or view and the reason, for unnamedRelations to fail naming.
type reads struct {
	tables []string
	unread []string
}

// schemaOf is what the migrations leave, read in file order (apply): a table created, its columns
// added, renamed and dropped, and the table renamed and dropped; a view, plain or materialized,
// created, replaced (CREATE OR REPLACE VIEW), renamed and dropped; a function created, replaced,
// renamed and dropped; a trigger created, replaced, renamed and dropped; and what each statement
// of a DO block leaves. A baseline (pgmigrate's, a file whose first line is baselineMarker) builds
// for an empty database what the files it covers build, which stay beside it, so the census reads
// those files and not the baseline, whose tables would put back the columns of its cut over what
// the files that sort before it and it does not cover add; it fails naming a covered file the
// directory does not hold, and each file whose statements it cannot read.
func schemaOf(dir string) (migrated, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		return migrated{}, err
	}
	sort.Strings(files)
	sch := migrated{tables: map[string]map[string]bool{}, views: map[string]any{}, functions: map[string][]*sqlFunction{}, triggers: map[string]map[string]sqlTrigger{}}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return migrated{}, err
		}
		if covers, ok := baselineCovers(string(raw)); ok {
			for _, name := range covers {
				if !slices.Contains(files, filepath.Join(dir, name)) {
					return migrated{}, fmt.Errorf("the baseline %s covers %s, which the migrations do not hold, so the census cannot read the columns it builds (schemaOf)", filepath.Base(f), name)
				}
			}
			continue
		}
		if err := sch.apply(string(raw), filepath.Base(f)); err != nil {
			return migrated{}, err
		}
	}
	sch.resolve()
	return sch, nil
}

// apply reads sql, the migration file file, into sch statement by statement. It fails naming file
// where sql does not parse: a file the census skipped would leave an older definition of each
// view, function and trigger it replaces, and none of the tables it creates.
func (sch migrated) apply(sql, file string) error {
	tree, err := parseJSON(sql)
	if err != nil {
		return fmt.Errorf("the migration %s does not parse, so the census cannot read what it leaves (schemaOf): %w", file, err)
	}
	root, _ := tree.(map[string]any)
	for _, raw := range list(root["stmts"]) {
		st, _ := raw.(map[string]any)
		if err := sch.applyStatement(st["stmt"], statementSource(sql, st), file); err != nil {
			return err
		}
	}
	return nil
}

// statementSource is the text of st, one statement of the parse of sql, by its location and
// length, a length of 0 running to the end of sql.
func statementSource(sql string, st map[string]any) string {
	at, _ := st["stmt_location"].(float64)
	n, _ := st["stmt_len"].(float64)
	start, end := min(int(at), len(sql)), len(sql)
	if n > 0 {
		end = min(start+int(n), len(sql))
	}
	return sql[start:end]
}

// applyStatement reads one statement of the migration file, v as Postgres's parser gives it and
// text as written, into sch. A rename of a relation is followed in each stored definition bound
// where it was made (renameRelation), and a DROP ... CASCADE drops each such definition that names
// the relation (dropRelation). It fails naming file where the census cannot read what the
// statement leaves: a DO block it cannot read (doBlock), a function created outside public
// (createFunction), a relation or function moved to another schema, a prepared statement run, a
// rename a stored definition cannot follow, or a call, run as the migration runs, of a function
// that changes the schema or whose body the census cannot read (changer); a view's, a function's
// or a trigger's own calls run only once it is read, called or fired.
func (sch migrated) applyStatement(v any, text, file string) error {
	kind, body, ok := node(v)
	if !ok {
		return nil
	}
	switch kind {
	case "ViewStmt", "CreateFunctionStmt", "CreateTrigStmt", "DoStmt":
	default:
		if name := sch.changer(v); name != "" {
			return fmt.Errorf("the migration %s calls %s, whose body changes the schema or is one the census cannot read, so it cannot tell what the call leaves (schemaOf): %s", file, name, strings.Join(strings.Fields(text), " "))
		}
	}
	relname := func() string {
		rel, _ := body["relation"].(map[string]any)
		name, _ := rel["relname"].(string)
		return name
	}
	switch kind {
	case "CreateStmt":
		cols := map[string]bool{}
		for _, e := range list(body["tableElts"]) {
			if k, def, ok := node(e); ok && k == "ColumnDef" {
				if name, _ := def["colname"].(string); name != "" {
					cols[name] = true
				}
			}
		}
		sch.tables[relname()] = cols
	case "ViewStmt":
		view, _ := body["view"].(map[string]any)
		if name, _ := view["relname"].(string); name != "" {
			sch.views[name] = body["query"]
		}
	case "CreateTableAsStmt":
		into, _ := body["into"].(map[string]any)
		rel, _ := into["rel"].(map[string]any)
		if name, _ := rel["relname"].(string); name != "" && body["objtype"] == "OBJECT_MATVIEW" {
			sch.views[name] = body["query"]
			sch.tables[name] = map[string]bool{}
		}
	case "AlterTableStmt":
		table := relname()
		for _, cmd := range list(body["cmds"]) {
			_, b, ok := node(cmd)
			if !ok || sch.tables[table] == nil {
				continue
			}
			switch b["subtype"] {
			case "AT_AddColumn":
				if _, def, ok := node(b["def"]); ok {
					if name, _ := def["colname"].(string); name != "" {
						sch.tables[table][name] = true
					}
				}
			case "AT_DropColumn":
				if name, _ := b["name"].(string); name != "" {
					delete(sch.tables[table], name)
				}
			}
		}
	case "RenameStmt":
		newName, _ := body["newname"].(string)
		if newName == "" {
			break
		}
		switch body["renameType"] {
		case "OBJECT_TABLE", "OBJECT_VIEW", "OBJECT_MATVIEW":
			return sch.renameRelation(relname(), newName, file)
		case "OBJECT_COLUMN":
			table := relname()
			if oldName, _ := body["subname"].(string); sch.tables[table] != nil && oldName != "" {
				delete(sch.tables[table], oldName)
				sch.tables[table][newName] = true
			}
		case "OBJECT_FUNCTION":
			if name, sig, all := functionObject(body["object"]); name != "" {
				var moved []*sqlFunction
				sch.functions[name] = slices.DeleteFunc(sch.functions[name], func(fn *sqlFunction) bool {
					if all || fn.signature == sig {
						moved = append(moved, fn)
						return true
					}
					return false
				})
				if len(sch.functions[name]) == 0 {
					delete(sch.functions, name)
				}
				for _, fn := range moved {
					sch.addFunction(newName, fn)
				}
			}
		case "OBJECT_TRIGGER":
			table := relname()
			if old, _ := body["subname"].(string); sch.triggers[table] != nil {
				if t, ok := sch.triggers[table][old]; ok {
					delete(sch.triggers[table], old)
					sch.triggers[table][newName] = t
				}
			}
		}
	case "DropStmt":
		cascade := body["behavior"] == "DROP_CASCADE"
		for _, obj := range list(body["objects"]) {
			switch body["removeType"] {
			case "OBJECT_TABLE", "OBJECT_VIEW", "OBJECT_MATVIEW":
				if names := objectNames(obj); len(names) > 0 {
					sch.dropRelation(names[len(names)-1], cascade)
				}
			case "OBJECT_FUNCTION":
				if name, sig, all := functionObject(obj); name != "" {
					sch.dropFunction(name, sig, all, cascade)
				}
			case "OBJECT_TRIGGER":
				if names := objectNames(obj); len(names) >= 2 {
					delete(sch.triggers[names[len(names)-2]], names[len(names)-1])
				}
			}
		}
	case "CreateFunctionStmt":
		return sch.createFunction(body, text, file)
	case "CreateTrigStmt":
		sch.createTrigger(body)
	case "DoStmt":
		return sch.doBlock(text, file)
	case "AlterObjectSchemaStmt":
		return fmt.Errorf("the migration %s moves a relation or a function to the schema %v, where the census does not read Dispatch's relations and functions (schemaOf): %s", file, body["newschema"], strings.Join(strings.Fields(text), " "))
	case "ExecuteStmt":
		return fmt.Errorf("the migration %s runs a prepared statement, whose statement the census does not read (schemaOf): %s", file, strings.Join(strings.Fields(text), " "))
	}
	return nil
}

// objectNames is the name parts of obj, an object a DROP names as a list of names: a relation's,
// or a trigger's after its table's.
func objectNames(obj any) []string {
	_, l, ok := node(obj)
	if !ok {
		return nil
	}
	return svals(list(l["items"]))
}

// functionObject is the function obj, an object with arguments a DROP or ALTER FUNCTION names,
// names: its name, in public, its argument types (typeList), and all where it names no argument
// list, which names every overload; "" for a function of another schema.
func functionObject(obj any) (name, signature string, all bool) {
	_, o, ok := node(obj)
	if !ok {
		return "", "", false
	}
	name, ok = publicName(svals(list(o["objname"])))
	if !ok {
		return "", "", false
	}
	all, _ = o["args_unspecified"].(bool)
	return name, typeList(list(o["objargs"])), all
}

// publicName is the name names, the parts of a qualified name, gives an object of public, where
// the migrations leave Dispatch's relations and functions: one part, or public's and one; false
// for another schema's.
func publicName(names []string) (string, bool) {
	switch {
	case len(names) == 1:
		return names[0], true
	case len(names) == 2 && names[0] == "public":
		return names[1], true
	}
	return "", false
}

// publicRelation is the name of the relation rel, a RangeVar, names in public; "" for another
// schema's.
func publicRelation(rel any) string {
	m, _ := rel.(map[string]any)
	if kind, b, ok := node(m); ok && kind == "RangeVar" {
		m = b
	}
	name, _ := m["relname"].(string)
	if schema, _ := m["schemaname"].(string); schema != "" && schema != "public" {
		return ""
	}
	return name
}

// typeList is a function's argument types as a CREATE FUNCTION's parameters, or a DROP or ALTER
// FUNCTION's argument list, write them, each by the last part of its type's name with [] for each
// array bound, so both read the same overload alike.
func typeList(args []any) string {
	var out []string
	for _, t := range args {
		tn, _ := t.(map[string]any)
		if kind, b, ok := node(t); ok && kind == "TypeName" {
			tn = b
		}
		name := ""
		if names := svals(list(tn["names"])); len(names) > 0 {
			name = strings.ToLower(names[len(names)-1])
		}
		out = append(out, name+strings.Repeat("[]", len(list(tn["arrayBounds"]))))
	}
	return strings.Join(out, ", ")
}

// renameRelation renames the table, view or materialized view old to name, with its triggers, and
// follows the rename in each stored definition that names old, a view's or a BEGIN ATOMIC body's,
// since Postgres binds those to the relation itself where they are made; a function body written
// as a string binds its names each time it runs, so it reads the relations of those names the
// migrations leave. It fails naming a stored definition that also defines a common table
// expression named old, whose reads of old the census cannot tell from the expression's.
func (sch migrated) renameRelation(old, name, file string) error {
	if sch.tables[old] == nil && sch.views[old] == nil {
		return nil
	}
	for _, view := range slices.Sorted(maps.Keys(sch.views)) {
		if !renameIn(sch.views[view], old, name) {
			return fmt.Errorf("the migration %s renames %s to %s, which the view %s reads, but that view also defines a common table expression %s, so the census cannot tell which of its names the rename follows (schemaOf)", file, old, name, view, old)
		}
	}
	for _, fname := range slices.Sorted(maps.Keys(sch.functions)) {
		for _, fn := range sch.functions[fname] {
			for _, tree := range fn.body {
				if fn.atomic && !renameIn(tree, old, name) {
					return fmt.Errorf("the migration %s renames %s to %s, which the function %s(%s) reads, but its body also defines a common table expression %s, so the census cannot tell which of its names the rename follows (schemaOf)", file, old, name, fname, fn.signature, old)
				}
			}
		}
	}
	if cols, ok := sch.tables[old]; ok {
		sch.tables[name] = cols
		delete(sch.tables, old)
	}
	if def, ok := sch.views[old]; ok {
		sch.views[name] = def
		delete(sch.views, old)
	}
	if t, ok := sch.triggers[old]; ok {
		sch.triggers[name] = t
		delete(sch.triggers, old)
	}
	return nil
}

// renameIn names name in tree, a stored definition, each relation it names old in public, and
// reports false, changing nothing, where tree also defines a common table expression named old.
func renameIn(tree any, old, name string) bool {
	if !relationIn(tree, old) {
		return true
	}
	if ctesOf(tree)[old] {
		return false
	}
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			if rel, _ := tv["relname"].(string); rel == old && publicRelation(tv) == old {
				tv["relname"] = name
			}
			for _, x := range tv {
				walk(x)
			}
		case []any:
			for _, x := range tv {
				walk(x)
			}
		}
	}
	walk(tree)
	return true
}

// relationIn reports whether tree names the relation name of public.
func relationIn(tree any, name string) bool {
	found := false
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			if rel, _ := tv["relname"].(string); rel == name && publicRelation(tv) == name {
				found = true
			}
			for _, x := range tv {
				walk(x)
			}
		case []any:
			for _, x := range tv {
				walk(x)
			}
		}
	}
	walk(tree)
	return found
}

// ctesOf is the name of each common table expression tree defines.
func ctesOf(tree any) map[string]bool {
	out := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			if name, _ := tv["ctename"].(string); name != "" {
				out[name] = true
			}
			for _, x := range tv {
				walk(x)
			}
		case []any:
			for _, x := range tv {
				walk(x)
			}
		}
	}
	walk(tree)
	return out
}

// dropRelation drops the table, view or materialized view name with its triggers, and, where the
// drop cascades, each view and BEGIN ATOMIC function whose stored definition names it, as Postgres
// drops each object bound to the relation.
func (sch migrated) dropRelation(name string, cascade bool) {
	delete(sch.tables, name)
	delete(sch.views, name)
	delete(sch.triggers, name)
	if !cascade {
		return
	}
	for _, view := range slices.Sorted(maps.Keys(sch.views)) {
		if def := sch.views[view]; def != nil && relationIn(def, name) {
			sch.dropRelation(view, true)
		}
	}
	for _, fname := range slices.Sorted(maps.Keys(sch.functions)) {
		kept := slices.DeleteFunc(sch.functions[fname], func(fn *sqlFunction) bool {
			return fn.atomic && slices.ContainsFunc(fn.body, func(tree any) bool { return relationIn(tree, name) })
		})
		if len(kept) == 0 {
			sch.dropFunction(fname, "", true, true)
			continue
		}
		sch.functions[fname] = kept
	}
}

// dropFunction drops the overload of name whose argument types are signature, or every overload
// where all, and, where the drop cascades and leaves none, each trigger that runs it. A DROP whose
// argument types the census reads as no overload's leaves them all: a call reads every overload's
// tables, so one kept is read wider, never short.
func (sch migrated) dropFunction(name, signature string, all, cascade bool) {
	kept := slices.DeleteFunc(sch.functions[name], func(fn *sqlFunction) bool { return all || fn.signature == signature })
	if len(kept) > 0 {
		sch.functions[name] = kept
		return
	}
	delete(sch.functions, name)
	if !cascade {
		return
	}
	for _, triggers := range sch.triggers {
		maps.DeleteFunc(triggers, func(_ string, t sqlTrigger) bool { return t.function == name })
	}
}

// addFunction adds fn as an overload of name, in place of one of the same argument types, as a
// CREATE OR REPLACE FUNCTION replaces it.
func (sch migrated) addFunction(name string, fn *sqlFunction) {
	overloads := slices.DeleteFunc(sch.functions[name], func(o *sqlFunction) bool { return o.signature == fn.signature })
	sch.functions[name] = append(overloads, fn)
}

// createFunction reads a CREATE [OR REPLACE] FUNCTION, body as the parser gives it and text as
// written, into sch. Its body is read as Postgres runs it: a BEGIN ATOMIC or RETURN body from the
// statement's own parse, a LANGUAGE sql body by parsing its string, and a plpgsql body by
// PL/pgSQL's parser (plpgsqlBody). The census cannot read a body in any other language, one that
// does not parse, or a plpgsql body that runs a statement it writes at run time (EXECUTE), so a
// call of such a function fails naming it (resolve, unnamedRelations). It fails naming file where
// the function is created outside public, where no statement of Dispatch's calls it by a name the
// census reads.
func (sch migrated) createFunction(body map[string]any, text, file string) error {
	names := svals(list(body["funcname"]))
	name, ok := publicName(names)
	if !ok {
		return fmt.Errorf("the migration %s creates the function %s outside public, where the census does not read Dispatch's functions (schemaOf)", file, strings.Join(names, "."))
	}
	var params []any
	for _, p := range list(body["parameters"]) {
		if _, fp, ok := node(p); ok && fp["mode"] != "FUNC_PARAM_OUT" && fp["mode"] != "FUNC_PARAM_TABLE" {
			params = append(params, fp["argType"])
		}
	}
	fn := &sqlFunction{signature: typeList(params)}
	language, as := "", []string(nil)
	for _, o := range list(body["options"]) {
		_, opt, ok := node(o)
		if !ok {
			continue
		}
		switch opt["defname"] {
		case "language":
			if _, s, ok := node(opt["arg"]); ok {
				language, _ = s["sval"].(string)
			}
		case "as":
			if _, l, ok := node(opt["arg"]); ok {
				as = svals(list(l["items"]))
			}
		}
	}
	switch {
	case body["sql_body"] != nil:
		fn.body, fn.atomic = []any{body["sql_body"]}, true
	case language == "sql" && len(as) == 1:
		tree, err := parseJSON(as[0])
		if err != nil {
			fn.unread = "has a body that does not parse: " + err.Error()
			break
		}
		root, _ := tree.(map[string]any)
		for _, st := range list(root["stmts"]) {
			m, _ := st.(map[string]any)
			fn.body = append(fn.body, m["stmt"])
		}
	case language == "plpgsql":
		code, unread := plpgsqlBody(text)
		fn.unread = unread
		for _, st := range code {
			if st.dynamic && fn.unread == "" {
				fn.unread = "runs a statement it writes at run time: EXECUTE " + strings.Join(strings.Fields(st.text), " ")
			}
			fn.body = append(fn.body, st.tree)
		}
	default:
		fn.unread = "has a body written in " + cmp.Or(language, "no language it names") + ", which the census does not read"
	}
	sch.addFunction(name, fn)
	return nil
}

// createTrigger reads a CREATE [OR REPLACE] TRIGGER into sch: the trigger of its name on its table
// runs its function, named with its schema where that is not public, on its events, under its WHEN
// condition, with the transition tables its REFERENCING clause names.
func (sch migrated) createTrigger(body map[string]any) {
	table := publicRelation(body["relation"])
	name, _ := body["trigname"].(string)
	names := svals(list(body["funcname"]))
	if table == "" || name == "" || len(names) == 0 {
		return
	}
	function, ok := publicName(names)
	if !ok {
		function = strings.Join(names, ".")
	}
	events, _ := body["events"].(float64)
	var transitions []string
	for _, rel := range list(body["transitionRels"]) {
		if _, b, ok := node(rel); ok {
			if n, _ := b["name"].(string); n != "" {
				transitions = append(transitions, n)
			}
		}
	}
	if sch.triggers[table] == nil {
		sch.triggers[table] = map[string]sqlTrigger{}
	}
	sch.triggers[table][name] = sqlTrigger{function: function, events: int(events), when: body["whenClause"], transitions: transitions}
}

// doBlock reads a DO block, text, into sch: each statement its PL/pgSQL code runs, as a statement
// of the migration's own, and each it writes at run time (EXECUTE), as the statement its format
// string writes (formatStatement), in the order the code gives them. It fails naming file where
// the census cannot read the code, a statement written at run time is no format string's or does
// not parse, or one names by a format argument a relation, column, function or trigger
// (formatNamed): a statement the census cannot read could create, change or drop any of them; and
// where an expression of the code calls a function that changes the schema (changer).
func (sch migrated) doBlock(text, file string) error {
	code, unread := plpgsqlBody(text)
	if unread != "" {
		return fmt.Errorf("the migration %s runs a DO block whose code the census cannot read, so it cannot tell what the block leaves (schemaOf): %s", file, unread)
	}
	for _, st := range code {
		if name := sch.changer(st.tree); name != "" {
			return fmt.Errorf("the migration %s calls %s in a DO block, whose body changes the schema or is one the census cannot read, so it cannot tell what the call leaves (schemaOf): %s", file, name, strings.Join(strings.Fields(st.text), " "))
		}
		stmt := st.text
		if st.dynamic {
			var ok bool
			if stmt, ok = formatStatement(st.text); !ok {
				return fmt.Errorf("the migration %s runs, in a DO block, a statement it writes at run time from %s, which is no format string the census reads, so it cannot tell what that statement leaves (schemaOf)", file, strings.Join(strings.Fields(st.text), " "))
			}
		}
		tree, err := parseJSON(stmt)
		if err != nil {
			if !st.dynamic {
				continue
			}
			return fmt.Errorf("the migration %s runs, in a DO block, the statement %q, which does not parse, so the census cannot tell what it leaves (schemaOf): %w", file, stmt, err)
		}
		root, _ := tree.(map[string]any)
		for _, raw := range list(root["stmts"]) {
			m, _ := raw.(map[string]any)
			if st.dynamic && formatNamed(m["stmt"]) {
				return fmt.Errorf("the migration %s runs, in a DO block, %q, which names by an argument of its format a relation, a column, a function or a trigger, so the census cannot tell what it leaves (schemaOf)", file, stmt)
			}
			if err := sch.applyStatement(m["stmt"], statementSource(stmt, m), file); err != nil {
				return err
			}
		}
	}
	return nil
}

// formatStand is what stands for each argument of a format string a DO block runs (formatStatement),
// a name no migration gives a relation, column, function or trigger, and formatSpec is one of the
// format's specifiers.
const formatStand = "census_format"

var formatSpec = regexp.MustCompile(`%(?:\d+\$)?-?(?:\d+|\*(?:\d+\$)?)?[sIL%]`)

// formatStatement is the statement q, a dynamic EXECUTE's expression, writes: a string literal, or
// format's result of a literal format string, each of its specifiers but %% stood in for by
// formatStand; false for any other expression.
func formatStatement(q string) (string, bool) {
	tree, err := parseJSON("SELECT " + q)
	if err != nil {
		return "", false
	}
	root, _ := tree.(map[string]any)
	stmts := list(root["stmts"])
	if len(stmts) != 1 {
		return "", false
	}
	st, _ := stmts[0].(map[string]any)
	_, sel, _ := node(st["stmt"])
	targets := list(sel["targetList"])
	if len(targets) != 1 {
		return "", false
	}
	_, rt, _ := node(targets[0])
	val := unwrap(rt["val"])
	if s, ok := stringConst(val); ok {
		return s, true
	}
	kind, call, ok := node(val)
	if !ok || kind != "FuncCall" {
		return "", false
	}
	if name := svals(list(call["funcname"])); !slices.Equal(name, []string{"format"}) && !slices.Equal(name, []string{"pg_catalog", "format"}) {
		return "", false
	}
	args := list(call["args"])
	if len(args) == 0 {
		return "", false
	}
	format, ok := stringConst(unwrap(args[0]))
	if !ok {
		return "", false
	}
	return formatSpec.ReplaceAllStringFunc(format, func(spec string) string {
		if spec == "%%" {
			return "%"
		}
		return formatStand
	}), true
}

// stringConst is the text of v where it is a string constant.
func stringConst(v any) (string, bool) {
	kind, body, ok := node(v)
	if !ok || kind != "A_Const" {
		return "", false
	}
	sval, ok := body["sval"].(map[string]any)
	if !ok {
		return "", false
	}
	s, ok := sval["sval"].(string)
	return s, ok
}

// formatNamed reports whether v, a statement a DO block writes at run time, names by a format
// argument (formatStand) a relation, a column, a function or a trigger. key is the field a value
// stands in, a node's wrapper (String, RangeVar, ...) passing its field on.
func formatNamed(v any) bool {
	named := false
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch tv := v.(type) {
		case map[string]any:
			for k, x := range tv {
				if s, ok := x.(string); ok && strings.Contains(s, formatStand) {
					switch k {
					case "relname", "schemaname", "colname", "newname", "subname", "trigname", "ctename":
						named = true
					case "sval":
						if key == "funcname" || key == "objname" || key == "items" {
							named = true
						}
					}
				}
				if k != "" && k[0] >= 'A' && k[0] <= 'Z' {
					walk(key, x)
				} else {
					walk(k, x)
				}
			}
		case []any:
			for _, x := range tv {
				walk(key, x)
			}
		}
	}
	walk("", v)
	return named
}

// plStatement is one statement or expression PL/pgSQL code runs: its text, its parse tree, and
// whether it is a statement the code writes at run time (EXECUTE), its text then the expression
// that writes it.
type plStatement struct {
	text    string
	tree    any
	dynamic bool
}

// plpgsqlBody is each statement and expression the PL/pgSQL code of text, a CREATE FUNCTION or a
// DO statement, runs, in the order PL/pgSQL's parser (pg_query's) gives them, each parsed as
// plpgsqlTree reads it, and why the census cannot read the code ("" where it can): the parser
// refuses it, or one of them does not parse.
func plpgsqlBody(text string) (code []plStatement, unread string) {
	raw, err := parsePlPgSQL(text)
	if err != nil {
		return nil, "PL/pgSQL's parser refuses its body: " + err.Error()
	}
	var fns any
	if err := json.Unmarshal([]byte(raw), &fns); err != nil {
		return nil, "PL/pgSQL's parser gives no JSON the census reads: " + err.Error()
	}
	var walk func(key string, v any, inDynamic bool)
	walk = func(key string, v any, inDynamic bool) {
		switch tv := v.(type) {
		case map[string]any:
			if e, ok := tv["PLpgSQL_expr"].(map[string]any); ok {
				q, _ := e["query"].(string)
				mode, _ := e["parseMode"].(float64)
				tree, err := plpgsqlTree(q, int(mode))
				if err != nil && unread == "" {
					unread = fmt.Sprintf("has a statement or expression %q that does not parse: %v", strings.Join(strings.Fields(q), " "), err)
				}
				code = append(code, plStatement{text: q, tree: tree, dynamic: key == "dynquery" || inDynamic && key == "query"})
				return
			}
			dynamic := key == "PLpgSQL_stmt_dynexecute" || key == "PLpgSQL_stmt_dynfors"
			for _, k := range slices.Sorted(maps.Keys(tv)) {
				walk(k, tv[k], dynamic)
			}
		case []any:
			for _, x := range tv {
				walk("", x, false)
			}
		}
	}
	walk("", fns, false)
	return code, unread
}

// plpgsqlTree is the parse tree of q, a statement or expression of PL/pgSQL code, by the parse
// mode PL/pgSQL's parser gives it (Postgres's RawParseMode): a statement as written (0), an
// expression as a SELECT of it (2), an assignment as a SELECT of the value it assigns (3 to 5).
func plpgsqlTree(q string, mode int) (any, error) {
	switch mode {
	case 0:
		return parseJSON(q)
	case 2:
		return parseJSON("SELECT " + q)
	case 3, 4, 5:
		return parseJSON("SELECT " + assignedValue(q))
	}
	return nil, fmt.Errorf("no parse mode %d the census reads", mode)
}

// assignedValue is the value a PL/pgSQL assignment assigns: what follows its target's := or =,
// outside parentheses, brackets and quotes.
func assignedValue(q string) string {
	depth := 0
	for i := 0; i < len(q); i++ {
		switch c := q[i]; {
		case c == '\'' || c == '"':
			if end := strings.IndexByte(q[i+1:], c); end >= 0 {
				i += end + 1
			}
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			depth--
		case depth == 0 && strings.HasPrefix(q[i:], ":="):
			return q[i+2:]
		case depth == 0 && c == '=':
			return q[i+1:]
		}
	}
	return q
}

func parsePlPgSQL(text string) (out string, err error) {
	defer func() {
		if r := recover(); r != nil {
			fail(fmt.Errorf("PL/pgSQL's parser panicked on %q: %v", text, r))
		}
	}()
	return pgquery.ParsePlPgSqlToJSON(text)
}

// tableWrite is a table a statement writes, in public, and the trigger events the write fires.
type tableWrite struct {
	table  string
	events int
}

// writtenTables is each table the statement node kind, body writes, with the trigger events the
// write fires: an INSERT's target its insert triggers, and its update triggers too where an ON
// CONFLICT DO UPDATE can update; an UPDATE's its update triggers, a DELETE's its delete triggers, a
// MERGE's all three, a TRUNCATE's tables their truncate triggers and a COPY FROM's target its insert
// triggers. A table of another schema fires no trigger the census reads: the migrations create
// every trigger in public.
func writtenTables(kind string, body map[string]any) []tableWrite {
	write := func(rel any, events int) []tableWrite {
		if table := publicRelation(rel); table != "" {
			return []tableWrite{{table, events}}
		}
		return nil
	}
	switch kind {
	case "InsertStmt":
		events := onInsert
		if conflict, _ := body["onConflictClause"].(map[string]any); conflict["action"] == "ONCONFLICT_UPDATE" {
			events |= onUpdate
		}
		return write(body["relation"], events)
	case "UpdateStmt":
		return write(body["relation"], onUpdate)
	case "DeleteStmt":
		return write(body["relation"], onDelete)
	case "MergeStmt":
		return write(body["relation"], onInsert|onUpdate|onDelete)
	case "TruncateStmt":
		var out []tableWrite
		for _, rel := range list(body["relations"]) {
			out = append(out, write(rel, onTruncate)...)
		}
		return out
	case "CopyStmt":
		if from, _ := body["is_from"].(bool); from {
			return write(body["relation"], onInsert)
		}
	}
	return nil
}

// treeRead is what one parse tree reads by itself: each table it names, a materialized view's own
// rows among them; each view it names; each function the migrations leave that it calls; each table
// it writes with the trigger events the write fires; and each name it reads as a relation that is
// none of those, no common table expression it defines, no temporary table its function creates and
// no system catalog's (unknown). A locking clause's names are the FROM list's, so read there.
type treeRead struct {
	tables, views, calls []string
	writes               []tableWrite
	unknown              []string
}

// treeReads is what v, a parse tree of a statement or expression, reads (treeRead); local is each
// temporary table the function v is a statement of creates.
func (sch migrated) treeReads(v any, local map[string]bool) treeRead {
	var r treeRead
	ctes := ctesOf(v)
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			if kind, body, ok := node(tv); ok {
				if kind == "LockingClause" {
					return
				}
				if kind == "FuncCall" {
					if name, ok := publicName(svals(list(body["funcname"]))); ok && sch.functions[name] != nil {
						r.calls = append(r.calls, name)
					}
				}
				r.writes = append(r.writes, writtenTables(kind, body)...)
			}
			if name, _ := tv["relname"].(string); name != "" {
				schema, _ := tv["schemaname"].(string)
				switch {
				case schema == "pg_catalog", schema == "information_schema", schema == "pg_temp", schema == "" && strings.HasPrefix(name, "pg_"):
				case schema != "" && schema != "public":
					r.unknown = append(r.unknown, schema+"."+name)
				case sch.tables[name] != nil || sch.views[name] != nil:
					if sch.tables[name] != nil {
						r.tables = append(r.tables, name)
					}
					if sch.views[name] != nil {
						r.views = append(r.views, name)
					}
				case schema == "" && (ctes[name] || local[name]):
				default:
					r.unknown = append(r.unknown, name)
				}
			}
			for _, x := range tv {
				walk(x)
			}
		case []any:
			for _, x := range tv {
				walk(x)
			}
		}
	}
	walk(v)
	return r
}

// temporaryTables is each temporary table the statements body create.
func temporaryTables(body []any) map[string]bool {
	out := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			if kind, b, ok := node(tv); ok && (kind == "CreateStmt" || kind == "CreateTableAsStmt") {
				rel, _ := b["relation"].(map[string]any)
				if into, ok := b["into"].(map[string]any); ok {
					rel, _ = into["rel"].(map[string]any)
				}
				if name, _ := rel["relname"].(string); name != "" && rel["relpersistence"] == "t" {
					out[name] = true
				}
			}
			for _, x := range tv {
				walk(x)
			}
		case []any:
			for _, x := range tv {
				walk(x)
			}
		}
	}
	walk(body)
	return out
}

// readNode is what one function, one view, or one write of a table with one trigger event, reads
// itself, and what it runs or reads next: the functions it calls, the views it reads and the writes
// it makes, a write's being its triggers'.
type readNode struct {
	tables, unread, next []string
}

func callNode(name string) string { return "call " + name }

func viewNode(name string) string { return "view " + name }

func writeNode(table string, event int) string { return "write " + table + " " + strconv.Itoa(event) }

// add puts what r, read in the code of who, reads into n.
func (n *readNode) add(r treeRead, who string) {
	n.tables = append(n.tables, r.tables...)
	for _, name := range r.calls {
		n.next = append(n.next, callNode(name))
	}
	for _, name := range r.views {
		n.next = append(n.next, viewNode(name))
	}
	for _, w := range r.writes {
		for _, event := range triggerEvents {
			if w.events&event != 0 {
				n.next = append(n.next, writeNode(w.table, event))
			}
		}
	}
	for _, name := range r.unknown {
		n.unread = append(n.unread, who+" reads "+name+", which no migration creates as a table or a view")
	}
}

// resolve fills calls, fired and viewed. A call of a function reads each table its body reads, and
// what each function it calls, each view it reads and each write it makes reads, a transition
// table of a trigger that runs it being the trigger's table, held whole; a read of a view what its
// definition reads so; and a write of a table, for each trigger on the table whose events hold the
// write's, what its WHEN condition and its function read; each to any depth (closure).
func (sch *migrated) resolve() {
	transitional := map[string]map[string][]string{}
	for table, triggers := range sch.triggers {
		for _, t := range triggers {
			for _, name := range t.transitions {
				if transitional[t.function] == nil {
					transitional[t.function] = map[string][]string{}
				}
				transitional[t.function][name] = append(transitional[t.function][name], table)
			}
		}
	}
	g := map[string]readNode{}
	for name, overloads := range sch.functions {
		var n readNode
		for _, fn := range overloads {
			who := name + "(" + fn.signature + ")"
			if fn.unread != "" {
				n.unread = append(n.unread, who+" "+fn.unread)
				continue
			}
			local := temporaryTables(fn.body)
			for _, tree := range fn.body {
				r := sch.treeReads(tree, local)
				for rel, tables := range transitional[name] {
					if slices.Contains(r.tables, rel) || slices.Contains(r.views, rel) || slices.Contains(r.unknown, rel) {
						r.tables = append(r.tables, tables...)
					}
				}
				r.unknown = slices.DeleteFunc(r.unknown, func(rel string) bool { return transitional[name][rel] != nil })
				n.add(r, who)
			}
		}
		g[callNode(name)] = n
	}
	for name, def := range sch.views {
		var n readNode
		n.add(sch.treeReads(def, nil), "the view "+name)
		g[viewNode(name)] = n
	}
	for table, triggers := range sch.triggers {
		for _, event := range triggerEvents {
			var n readNode
			for _, tname := range slices.Sorted(maps.Keys(triggers)) {
				t := triggers[tname]
				if t.events&event == 0 {
					continue
				}
				who := "the trigger " + tname + " on " + table
				n.add(sch.treeReads(t.when, nil), who)
				if sch.functions[t.function] == nil {
					n.unread = append(n.unread, who+" runs "+t.function+", which no migration creates")
					continue
				}
				n.next = append(n.next, callNode(t.function))
			}
			g[writeNode(table, event)] = n
		}
	}
	closure := func(start string) reads {
		var r reads
		seen := map[string]bool{start: true}
		for queue := []string{start}; len(queue) > 0; queue = queue[1:] {
			n := g[queue[0]]
			r.tables = append(r.tables, n.tables...)
			r.unread = append(r.unread, n.unread...)
			for _, next := range n.next {
				if !seen[next] {
					seen[next] = true
					queue = append(queue, next)
				}
			}
		}
		r.tables = slices.Compact(slices.Sorted(slices.Values(r.tables)))
		r.unread = slices.Compact(slices.Sorted(slices.Values(r.unread)))
		return r
	}
	sch.calls, sch.fired, sch.viewed = map[string]reads{}, map[string]map[int]reads{}, map[string]reads{}
	for name := range sch.functions {
		sch.calls[name] = closure(callNode(name))
	}
	for name := range sch.views {
		sch.viewed[name] = closure(viewNode(name))
	}
	for table := range sch.triggers {
		for _, event := range triggerEvents {
			if r := closure(writeNode(table, event)); len(r.tables) > 0 || len(r.unread) > 0 {
				if sch.fired[table] == nil {
					sch.fired[table] = map[int]reads{}
				}
				sch.fired[table][event] = r
			}
		}
	}
	if len(sch.calls) > 0 {
		var names []string
		for _, name := range slices.Sorted(maps.Keys(sch.calls)) {
			names = append(names, regexp.QuoteMeta(name))
		}
		sch.called = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_.$])(?:public\s*\.\s*)?(` + strings.Join(names, "|") + `)\s*\(`)
	}
}

// callsIn is what the calls code, the SQL of a text that does not parse (sqlCode), lowercased,
// makes of functions the migrations leave read (migrated.called, migrated.calls).
func (sch migrated) callsIn(code string) reads {
	var r reads
	if sch.called == nil {
		return r
	}
	for _, m := range sch.called.FindAllStringSubmatch(code, -1) {
		called := sch.calls[strings.ToLower(m[1])]
		r.tables = append(r.tables, called.tables...)
		r.unread = append(r.unread, called.unread...)
	}
	return r
}

// changer is the first function, by name, that v, a statement a migration runs, calls, itself or
// through the functions it calls, whose body creates, changes or drops a relation, a function or a
// trigger, or that the census cannot read; "" where v calls none. The census reads what a
// migration's own statements leave, not what a function they call does.
func (sch migrated) changer(v any) string {
	seen := map[string]bool{}
	var visit func(v any) string
	visit = func(v any) string {
		for _, name := range slices.Sorted(slices.Values(sch.treeReads(v, nil).calls)) {
			if seen[name] {
				continue
			}
			seen[name] = true
			for _, fn := range sch.functions[name] {
				if fn.unread != "" || slices.ContainsFunc(fn.body, changesSchema) {
					return name
				}
				for _, tree := range fn.body {
					if found := visit(tree); found != "" {
						return found
					}
				}
			}
		}
		return ""
	}
	return visit(v)
}

// changesSchema reports whether tree holds a statement that creates, changes or drops a relation,
// a function or a trigger.
func changesSchema(tree any) bool {
	found := false
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			if kind, _, ok := node(tv); ok {
				switch kind {
				case "CreateStmt", "CreateTableAsStmt", "ViewStmt", "AlterTableStmt", "RenameStmt", "DropStmt",
					"CreateFunctionStmt", "CreateTrigStmt", "AlterObjectSchemaStmt", "DoStmt":
					found = true
				}
			}
			for _, x := range tv {
				walk(x)
			}
		case []any:
			for _, x := range tv {
				walk(x)
			}
		}
	}
	walk(tree)
	return found
}

// fire is what a write of table w makes its triggers read, for each of its events (migrated.fired).
func (sch migrated) fire(w tableWrite) reads {
	var r reads
	for _, event := range triggerEvents {
		if w.events&event != 0 {
			fired := sch.fired[w.table][event]
			r.tables = append(r.tables, fired.tables...)
			r.unread = append(r.unread, fired.unread...)
		}
	}
	return r
}

// baselineMarker is the first line of a baseline, and coversRE a line of its header that names a
// file it covers (pgmigrate's baselineMarker and coversForm).
const baselineMarker = "-- pgmigrate:baseline"

var coversRE = regexp.MustCompile(`^-- pgmigrate:covers (\S+\.up\.sql) `)

// baselineCovers is each file the baseline sql covers, and whether sql is a baseline.
func baselineCovers(sql string) ([]string, bool) {
	lines := strings.Split(sql, "\n")
	if strings.TrimSuffix(lines[0], "\r") != baselineMarker {
		return nil, false
	}
	var covers []string
	for _, line := range lines[1:] {
		if !strings.HasPrefix(line, "-- pgmigrate:") {
			break
		}
		if m := coversRE.FindStringSubmatch(strings.TrimSuffix(line, "\r")); m != nil {
			covers = append(covers, m[1])
		}
	}
	return covers, true
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
