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
	namedBefore      = regexp.MustCompile(`(?i)(\b(from|join|into|update|with|recursive)\s+(only\s+)?|\binto\s+[A-Za-z0-9_.⟨⟩]+\s*\(\s*|\bconflict\s*\(\s*)$`)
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
		case rebuilds[s.pos].template != "":
			res.Rules = append(res.Rules, "rebuild")
		default:
			for name, tables := range completions(s, sch) {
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
// a fragment naming the alias of the statement it is sent in, rebuilt by hand from its source at
// the tested main. template is the text rendered at its position, which must match, so a changed
// statement fails the census rather than keeping a stale rebuild; sql is each statement the code
// sends there; sites is how those read each table, by the classifier's rules.
type rebuild struct {
	template string
	sql      []string
	sites    []site
}

// rebuilds are the statements the census reads by hand, each by its own comment, among them
// refs/prefix.go's reads of the items an id prefix names (ResolvePrefix). Each of those reads
// its prefix as uuidRange's range (refs/prefix.go:624-650): the ids whose text starts with the
// prefix, lowercased, which the sql writes as starts_with and the site as a Prefix column. A scope
// (an issue key, a document) only narrows a read, so each rebuild leaves its filter out, but keeps
// the read of the artifact whose ref_key a document scope names.
// andVisible and andReads add access fragments the census reads where they are rendered:
// andReads's clause (access.OwnedRowClause, access.MessageClause, access.DocumentClause) reads
// the joins of the statement it is sent in, and any table of its own where access writes it. A
// fragment a statement's local is assigned is rebuilt on its own, where it classifies unless it is
// inlined (renderedStatements), and the statement's rebuild holds its reads too.
var rebuilds = map[string]rebuild{
	// The document scope of an ask or comment prefix: the artifact whose ref_key the scope names,
	// which is a document's ref_key a held artifacts row (api/id_prefix.go:321) or the text carries.
	"internal/dispatch/refs/prefix.go:286": {
		template: `and item.artifact_id = (select id from artifacts where ref_key = ⟨args.param(scope.Document)⟩)`,
		sql:      []string{`select id from artifacts where ref_key = $1`},
		sites:    []site{{Table: "artifacts", Rule: "keyed", Keys: []string{"ref_key"}}},
	},
	// itemPrefixCandidates: the asks or comments (table, prefix.go:271-274) whose id the prefix
	// starts, each with its issue and document by its own keys, and the artifact whose ref_key a
	// document scope names (:286). Its visibility clause (access.OwnedRowClause) reads the issue's
	// and the document's columns these joins give.
	"internal/dispatch/refs/prefix.go:291": {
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
	"internal/dispatch/refs/prefix.go:335": {
		template: `select m.id, m.issue_key, m.body, ⟨ItemMessage.postMarkColumns("m")⟩ from messages m where m.id >= ⟨args.param(lower)⟩::uuid and m.id <= ⟨args.param(upper)⟩::uuid`,
		sql:      []string{`select m.id, m.issue_key, m.body from messages m where starts_with(m.id::text, lower($1)) order by m.id limit 21`},
		sites:    []site{{Table: "messages", Rule: "keyed", Prefix: []string{"id"}}},
	},
	// A direct message candidate's thread: up reads each candidate and then each message it replies
	// to, by id; thread reads each reply to a message held, by in_reply_to.
	"internal/dispatch/refs/prefix.go:346": {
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
	"internal/dispatch/refs/prefix.go:361": {
		template: `coalesce((select r.target from root r where r.candidate = c.id) = ⟨args.param("session:" + viewer.Session)⟩, false) or exists ( select 1 from thread t join messages m on m.id = t.node where t.candidate = c.id and m.author->>'kind' = 'session' and m.author->>'id' = ⟨args.param(viewer.Session)⟩ )`,
		sql:      []string{`select exists (select 1 from messages m where m.id = $1 and m.author->>'kind' = 'session' and m.author->>'id' = $2)`},
		sites:    []site{{Table: "messages", Rule: "keyed", Keys: []string{"id"}}},
	},
	// messagePrefixCandidates: the messages whose id the prefix starts (candidates, :335), held to
	// the viewer where access.MessageClause is written; a direct message candidate's thread
	// (threads, :346): up reads each candidate and then each message it replies to, by id, and
	// thread reads each reply to a message held, by in_reply_to; whether the viewer's session wrote
	// a message of the thread, by its id (inConversation, :361); and each candidate's issue by its
	// key.
	"internal/dispatch/refs/prefix.go:367": {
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
	// holds (CurrentFarEndSQL, :226-235), keyed by the node's id, the walk's start or the far end of
	// a tuple a step read, which the closure carries to its fixpoint. A start the closure cannot
	// reach reads the table whole (walkStartParams, renderedStatements).
	"internal/dispatch/refs/reasoning_nodes.go:132": {
		template: "with recursive ⟨name⟩ (⟨columns⟩) as ( select (⟨kindExpr⟩)::text, (⟨idExpr⟩)::text⟨start⟩ union select placed.to_kind, placed.to_id⟨step⟩ from ⟨name⟩ cross join lateral ( ⟨CurrentFarEndSQL(storedKindSQL(name + `.kind`), name + `.id`, graphstore.TuplePartOf)⟩ ) placed where ⟨graphstore.AddressKindSQL(name + `.kind`, name + `.id`)⟩ in (⟨store.QuoteLiterals(standingKinds)⟩) )",
		sql:      []string{`select newest.to_kind, newest.to_id from (select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted from graph_tuples t where t.from_id = $1 and t.kind = 'part_of' order by t.to_kind, t.to_id, t.seq desc) newest where newest.asserted`},
		sites:    []site{{Table: "graph_tuples", Rule: "keyed", Keys: []string{"from_id"}}},
	},
	// StaleSQL: the walk (:132), the lens at its foot by its id, which a tuple the walk read names,
	// and the document of the foot's address by its ref_key, the part of the address before '#',
	// which the closure adds for every owner#block value.
	"internal/dispatch/refs/reasoning_nodes.go:178": {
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
	// refs/item_blocks.go:44-50's three): the conflict it meets on the kind's block-mention table,
	// whose key holds the item ($1), so keyed by the item's column, a superset of the rows the
	// target meets; and each mention's own refs row by its from_id, the item.
	"internal/dispatch/refs/item_blocks.go:1359": {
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
	"internal/dispatch/refs/prefix.go:443": {
		template: `select ⟨documentColumns("a")⟩, a.name from artifacts a where a.id >= ⟨low⟩::uuid and a.id <= ⟨high⟩::uuid⟨scoped⟩⟨visible⟩ order by a.id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
		sql:      []string{`select a.id::text, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.kind, a.is_primary, a.name from artifacts a where starts_with(a.id::text, lower($1)) order by a.id limit 21`},
		sites:    []site{{Table: "artifacts", Rule: "keyed", Prefix: []string{"id"}}},
	},
	// blockPrefixCandidates at a pinned version: the document the scope's ref_key names, the texts
	// of its blocks whose id the prefix starts, and its indexed version.
	"internal/dispatch/refs/prefix.go:501": {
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
	"internal/dispatch/refs/prefix.go:517": {
		template: `select d.block_id, d.excerpt, ⟨documentColumns("a")⟩ from document_blocks d join artifacts a on a.id = d.artifact_id where a.ref_key = ⟨document⟩ and starts_with(lower(d.block_id), ⟨written⟩)⟨visible⟩ order by d.block_id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
		sql:      []string{`select d.block_id, d.excerpt, a.id::text from document_blocks d join artifacts a on a.id = d.artifact_id where a.ref_key = $1 and starts_with(lower(d.block_id), $2) order by d.block_id limit 21`},
		sites: []site{
			{Table: "artifacts", Rule: "keyed", Keys: []string{"ref_key"}},
			{Table: "document_blocks", Rule: "keyed", Keys: []string{"artifact_id"}, Prefix: []string{"block_id"}},
		},
	},
	// IssueComponentChainOn's comp_chain reads chain, a walk the statement it is sent in defines
	// (refs.IssueChainTerm), and every caller names one: api/issue_queries.go:439's subjects_chain,
	// through issueComponentsTermsOn and issueComponentsTermsAtCutOn (api/issue_components.go:315,
	// :319, passed as values at api/issue_queries.go:448, :456, :459), and
	// graphcensus/issue_resolved.go:44's census_chain. It reads no table; the walk's reads are held
	// where the walk is written.
	"internal/dispatch/refs/issues.go:405": {
		template: `comp_chain as ( select c.start, c.project_key, c.key, c.parent_key, c.depth from ⟨chain⟩ c where c.in_project )`,
	},
	// searchBM25ConditionFirst's scan reads name, the condition_<kind> CTE the read's WITH defines
	// (:600, kind each of searchIndexedKinds), and ordered, a body scan each caller writes
	// (searchBM25BodyScan, searchBM25RescoredScan), under answered, the gate over the
	// condition_candidates CTE (:607, searchBM25ConditionGate). It reads no table; the tables the
	// CTEs, the scans and the gate read are held where each is written.
	"internal/dispatch/api/search_bm25.go:608": {
		template: `(select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score from ⟨name⟩ matched where ⟨answered⟩) union all (select ordered.kind, ordered.id, ordered.written_at, ordered.item, ordered.name, ordered.body, ordered.score from ⟨ordered⟩ ordered where not (⟨answered⟩))`,
	},
}

// rebuilt is the sites of s where rebuilds holds its position, and false otherwise; a rebuild whose
// template is not s's text fails the census (drift).
func rebuilt(s statement) ([]site, bool) {
	r, ok := rebuilds[s.pos]
	if !ok {
		return nil, false
	}
	fail(r.drift(s))
	out := make([]site, len(r.sites))
	for i, st := range r.sites {
		st.Pos = s.pos
		out[i] = st
	}
	return out, true
}

// drift is the error naming s's position where s's text is not the one r was rebuilt from, so a
// changed source fails the census rather than keeping a stale rebuild; nil where it is.
func (r rebuild) drift(s statement) error {
	if got := strings.Join(strings.Fields(s.text), " "); got != r.template {
		return fmt.Errorf("the statement at %s is not the one its rebuild was made from: %q", s.pos, got)
	}
	return nil
}

// unusedRebuilds is the error naming each rebuild that no statement of stmts takes, and nil where
// each is taken. A statement that moves off its rebuild's line is classified as any other is, and
// its rebuild would stand unread. A walk's unreached start takes none, as classify reads it whole
// before it looks for a rebuild.
func unusedRebuilds(stmts []statement) error {
	taken := map[string]bool{}
	for _, s := range stmts {
		if !s.walkUnreached {
			taken[s.pos] = true
		}
	}
	var unused []string
	for pos := range rebuilds {
		if !taken[pos] {
			unused = append(unused, pos)
		}
	}
	if len(unused) == 0 {
		return nil
	}
	slices.Sort(unused)
	return fmt.Errorf("no statement is rendered at the position of the rebuild at %s: move the rebuild to its statement's line, or remove it where the code no longer sends that statement", strings.Join(unused, ", "))
}

// unnamedRelations is the error naming, by position, each name a statement of stmts reads as a
// table that is neither a table nor a view of the migrations (unknown, by statement, as classify
// gives it) and none of these, which hold none of the rows of Dispatch's database a request reads;
// nil where there is none. Each is read in the texts of every statement of stmts and in literals,
// every string literal of the module (a WITH list's fragment one function writes is read where
// another fragment of the same statement names it, and the census renders only the functions a
// route reaches):
//   - a common table expression a text defines (cteDefinition), its query's parenthesis after a
//     part or a verb of a format where the code writes it there, whose reads are the defining
//     text's sites;
//   - a name a run-time part completes that completes no table or view (classify writes it with
//     …), where a text defines a common table expression that starts with it or that a part
//     completes after it (cteStart), as the meaning arms name each kind's meaning_<kind>;
//   - a name a text hands, as a string literal, to a part the census leaves unread, the call that
//     writes the common table expression of that name, as refs.standingWalkSQL does;
//   - the alias a text writes after a part (⟨part⟩ name), or a literal begins with after the space
//     the code writes it after (` part on …`), which a text reads as the table only where the census
//     renders the part before it empty, a text no run sends;
//   - the census's own stand-ins for a part it cannot read (census_unread_N, census_outer:
//     unreadParts, parseText), whose reads unreadStatements and completions rule;
//   - a PostgreSQL system catalog: pg_catalog's, which every search path reads before its own
//     schemas, and information_schema's;
//   - a relation of the events database, the store telemetry's Reader reads, a ClickHouse database,
//     not Dispatch's;
//   - broker_schema_migrations, the broker's migration runner's table (cipher/store's
//     versionTable), which pgmigrate's statements read on the broker's database, the census reading
//     them with each store's table as their callers pass it.
func unnamedRelations(stmts []statement, literals []string, unknown map[statement][]string) error {
	texts := slices.Clone(literals)
	for _, s := range stmts {
		texts = append(texts, s.text)
		texts = append(texts, strings.Split(s.variants, variantSep)...)
		texts = append(texts, strings.Split(s.own, variantSep)...)
	}
	all := strings.Join(texts, "\n")
	defined, started := map[string]bool{}, map[string]bool{}
	for _, m := range cteDefinition.FindAllStringSubmatch(all, -1) {
		defined[strings.ToLower(m[1])] = true
	}
	for _, m := range cteStart.FindAllStringSubmatch(all, -1) {
		started[strings.ToLower(m[1])] = true
	}
	var failed []string
	for _, s := range stmts {
		for _, name := range unknown[s] {
			schema, bare, qualified := strings.Cut(name, ".")
			if !qualified {
				schema, bare = "", name
			}
			bare, completed := strings.CutSuffix(bare, "…")
			word := regexp.QuoteMeta(bare)
			switch {
			case !completed && defined[bare],
				completed && (started[bare] || slices.ContainsFunc(slices.Collect(maps.Keys(defined)), func(d string) bool { return strings.HasPrefix(d, bare) })),
				strings.Contains(bare, "census_unread_"), bare == "census_outer",
				schema == "pg_catalog", schema == "information_schema", schema == "" && strings.HasPrefix(bare, "pg_"),
				schema == "events",
				schema == "" && bare == "broker_schema_migrations",
				regexp.MustCompile("⟨[^⟩]*[`\"']" + word + "[`\"'][^⟩]*⟩").MatchString(all),
				regexp.MustCompile(`(?i)⟨[^⟩]*⟩\s+(?:as\s+)?` + word + `\b`).MatchString(all),
				slices.ContainsFunc(literals, regexp.MustCompile(`(?i)^\s+(?:as\s+)?`+word+`\b`).MatchString):
				continue
			}
			failed = append(failed, s.pos+": "+name)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	slices.Sort(failed)
	return fmt.Errorf("these statements read as a table a name that no migration creates as a table or a view, so the census cannot name the rows they read: give the census the relation, or a reason it holds none of Dispatch's rows (unnamedRelations):\n\t%s", strings.Join(slices.Compact(failed), "\n\t"))
}

// moduleLiterals is each string literal of pkgs' source, unquoted.
func moduleLiterals(pkgs []*packages.Package) []string {
	var out []string
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if text, err := strconv.Unquote(lit.Value); err == nil {
						out = append(out, text)
					}
				}
				return true
			})
		}
	}
	return out
}

// cteDefinition is a common table expression a text defines: its name, before AS and its query's
// parenthesis, its column list and MATERIALIZED between them, and between AS and the parenthesis a
// part or a format's verb, or after MATERIALIZED a part, which the code writes there; cteStart is
// one whose name a part completes, by the name's start before the part.
var (
	cteDefinition = regexp.MustCompile(`(?i)(?:^|[\s,(])([a-z_][a-z0-9_]*)\s*(?:\([^)]*\)\s*)?as\s+(?:(?:(?:not\s+)?materialized\s+)?(?:(?:⟨[^⟩]*⟩|%(?:\[\d+\])?[a-z])\s*)?\(|(?:not\s+)?materialized\s+⟨)`)
	cteStart      = regexp.MustCompile(`(?i)(?:^|[\s,(])([a-z_][a-z0-9_]*)⟨[^⟩]*⟩[a-z0-9_]*\s*(?:\([^)]*\)\s*)?as\s+(?:(?:not\s+)?materialized\s+)?\(`)
)

// unreadStatements is the error naming, by position, text and reason, each statement of stmts that
// has no rebuild and of whose last reading a text reads a table whose name the census cannot read
// (readsUnreadTable), whatever tables the others name: no site can hold such a read, so the census
// fails rather than hold it short. A text that does not parse holds the tables it names whole
// instead (unparsedTexts). nil where there is none.
func unreadStatements(stmts []statement) error {
	var unread []string
	for _, s := range stmts {
		if s.inlined || s.walkUnreached || rebuilds[s.pos].template != "" || !readsUnreadTable(s) {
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

// statement is one SQL string expression: its position, its text as render reads it (which a
// rebuild's template matches), its variants as the renderer reads it, the texts it can take, of
// those the ones that parse, its own texts, its variants read with every module call left unread
// (renderScope.ownText), and the texts of its last reading, the wider one's where the census read
// it again and each part rule text in place of the texts that rule read again (reading), each
// joined by variantSep. inlined marks a value assigned to a local variable that another statement
// of the function renders in its place; walkUnreached, a call that passes a part_of walk a start
// the closure cannot reach, its text the call's. read is each field, parameter and part its
// variants read, with the texts each gives, as JSON; and why is why a table of it is left unread
// (whyUnread).
type statement struct {
	pos           string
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
	rend := &renderer{globals: globals, globalExprs: moduleGlobals(modulePkgs), funcs: moduleFuncs(modulePkgs), structs: structs, varStructs: varStructs, calls: calls, escapes: escapes}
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
	layers := statementsOf(reach(layerRoots))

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
				ids = append(ids, list.add(st, review{st, s.text, strings.Split(s.variants, variantSep), rebuilds[s.pos].sql, parseError(s)}))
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
	c.Routes, members, outsideMuxes, err = routeReads(routes, decl.roots, muxes, values.functions, reach, sitesOf)
	fail(err)
	fail(values.err())
	routesAt, err := cut.completeRoutes(c.Routes, atCut, members)
	fail(err)
	c.Sites = list.sites
	reviews := list.reviews
	stmts := slices.Collect(maps.Keys(classified))
	fail(unusedRebuilds(stmts))
	fail(unreadStatements(stmts))
	fail(unnamedRelations(stmts, moduleLiterals(modulePkgs), unknown))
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
	fmt.Fprintf(os.Stderr, "muxes no route reads, served only by code outside every route's walk: %d: %s\n", len(outsideMuxes), strings.Join(outsideMuxes, "; "))
	fmt.Fprintf(os.Stderr, "routes %d, sites %d, base %s\n", len(c.Routes), len(c.Sites), c.BaseCommit)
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
// declaration names beside it (extra, by route), and the routes each serves through each mux field
// its walk reads (servedMuxes). A field of muxes no route reads that a function of program reads
// serves no route, as only code outside every route's walk serves its routes: outside names each
// such field and the functions that read it. It fails naming a route of extra no route is, and a
// field of muxes no function of program reads, whose readers the census cannot see.
func routeReads(routes []routegraph.Route, extra map[string][]*ssa.Function, muxes map[*types.Var][]string, program []*ssa.Function, reach func([]*ssa.Function) []*ssa.Function, sitesOf func([]*ssa.Function) []int) (map[string][]int, map[string][]string, []string, error) {
	sites := map[string][]int{}
	members := map[string][]string{}
	read := map[*types.Var]bool{}
	type walked struct {
		ids    []int
		served []*types.Var
	}
	byRoots := map[string]walked{}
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
			return nil, nil, nil, fmt.Errorf("a declaration names the functions of %s, but no route the census holds is %s", name, name)
		}
	}
	var unread, outside []string
	for _, field := range slices.SortedFunc(maps.Keys(muxes), func(a, b *types.Var) int { return strings.Compare(a.Name(), b.Name()) }) {
		if read[field] {
			continue
		}
		var by []string
		for _, fn := range program {
			if readsField([]*ssa.Function{fn}, field) {
				by = append(by, fn.String())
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
		return nil, nil, nil, fmt.Errorf("no function the census holds reads the server's %s, which holds a mux of routes (routeMuxes), so the census cannot tell which routes serve them", strings.Join(unread, ", "))
	}
	return sites, members, outside, nil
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

// censusSchema is the tables and views the census can name: those the migrations in dir leave
// (schemaOf), and the migration runner's own table (migrationVersionsTable), which B's statements
// read like any table: the store's health check reads its newest version, and a document step's
// catch-up, a post's history read at a cut and the comments, messages and projects shadows the
// time a migration applied.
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

// initCallees is each module function called in the initializer of a module global fn reads: a
// statement fn sends from that global runs those functions' text, which the census reads where it
// is written, so they count among fn's successors.
func initCallees(prog *ssa.Program, fn *ssa.Function, globals map[types.Object]globalSource) []*ssa.Function {
	var next []*ssa.Function
	seen := map[types.Object]bool{}
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			for _, op := range instr.Operands(nil) {
				if op == nil || *op == nil {
					continue
				}
				g, ok := (*op).(*ssa.Global)
				if !ok || seen[g.Object()] {
					continue
				}
				seen[g.Object()] = true
				src, ok := globals[g.Object()]
				if !ok {
					continue
				}
				ast.Inspect(src.expr, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						if callee := calleeOf(src.info, call); callee != nil {
							if f := prog.FuncValue(callee); f != nil {
								next = append(next, f)
							}
						}
					}
					return true
				})
			}
		}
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

func looksSQL(s string) bool {
	return len(s) >= 12 && sqlVerb.MatchString(s) && sqlClause.MatchString(s)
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
// set's texts.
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
	choices     map[ast.Node][]choiceKey
	expanded    map[*ast.CompositeLit][]structLiteral
	expanding   map[*ast.CompositeLit]bool
	bound       map[boundKey]map[types.Object][]string
	siteBound   map[boundKey][]map[types.Object][]string
	binding     map[boundKey]bool
	reassigns   map[reassignKey]bool
	unbound     map[unboundKey]string
	trace       map[string][]string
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
// them (b).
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
		if !looksSQL(text) {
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
		wide := rebuilds[pos].template == "" && readsUnreadTable(statement{text: text, reading: strings.Join(reading, variantSep)})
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
		s := statement{pos: pos, text: text, variants: strings.Join(variants, variantSep), parsed: strings.Join(parsed, variantSep), own: strings.Join(own, variantSep), reading: strings.Join(reading, variantSep)}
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
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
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
			out = append(out, statement{pos: rel(call.Pos()), text: render(info, call, r.globals), walkUnreached: true})
		}
		return true
	})
	return out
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
type classifier struct {
	schema  migrated
	refs    []*tableRef
	scopes  map[uintptr]*scope
	cteUses map[string]int
	pushes  bool
}

// classify is the sites of statement s: none for a value another statement renders in its place
// (inlined), whose reads that statement's sites hold, though a rebuild at its position is held to
// its text (drift); graph_tuples whole for a walk start the closure cannot reach (walkUnreached);
// those of its rebuild where it has one (rebuilds); and otherwise the union of each parsing text's
// (classifyTree), read whole and unclassified each schema table whose name, or the name of a view
// that reads it (baseTables), stands as a word of the SQL of a text of its reading that does not
// parse (unparsedTexts), whatever a parsing text reads of it, each table a name completed at run
// time can complete to, read whole (completions), and, read whole and unclassified, each table
// that none of them reads and that one of s's own texts (its calls left unread, as their callees'
// statements read their tables where they are written) mentions, itself or through a view, where
// it does not parse, or in a ⟨part⟩ where it does. unknown is each name a parsing text reads as a
// table that is no table or view of sch and that no completion reads, a name a run-time part
// completes to none of them written with a trailing … (unnamedRelations).
func classify(s statement, sch migrated) (out []site, unknown []string) {
	if s.inlined {
		if r, ok := rebuilds[s.pos]; ok {
			fail(r.drift(s))
		}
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
		code, _ := sqlCode(placeholder.ReplaceAllString(text, " "))
		for _, word := range nameWord.FindAllString(strings.ToLower(code), -1) {
			for _, t := range sch.named(word) {
				sited[t] = true
				add(site{Table: t, Pos: s.pos, Rule: "whole-unclassified"})
			}
		}
	}
	for _, text := range append([]string{s.text}, strings.Split(s.own, variantSep)...) {
		unread := text
		if parsed[text] || parseText(text) != nil {
			unread = strings.Join(placeholder.FindAllString(text, -1), " ")
		}
		for _, m := range mentionedRE.FindAllStringSubmatch(strings.ToLower(unread), -1) {
			for _, t := range sch.named(m[1]) {
				if !sited[t] {
					add(site{Table: t, Pos: s.pos, Rule: "whole-unclassified"})
				}
			}
		}
	}
	completed := completions(s, sch)
	for _, tables := range completed {
		for _, t := range tables {
			sited[t] = true
			add(site{Table: t, Pos: s.pos, Rule: "whole"})
		}
	}
	var names []string
	for _, name := range slices.Compact(slices.Sorted(slices.Values(unknown))) {
		switch tables, ok := completed["completed "+name+"…"]; {
		case !ok:
			names = append(names, name)
		case len(tables) == 0:
			names = append(names, name+"…")
		}
	}
	return out, names
}

// named is the tables a read of name reads: the table name, or each table the view name's
// definition reads (baseTables); none for any other name.
func (sch migrated) named(name string) []string {
	if sch.tables[name] != nil {
		return []string{name}
	}
	return sch.baseTables(name)
}

// baseTables is each table the definition of the view name reads, through each view it reads.
func (sch migrated) baseTables(name string) []string {
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch tv := v.(type) {
		case map[string]any:
			if rel, _ := tv["relname"].(string); rel != "" {
				if sch.tables[rel] != nil {
					out = append(out, rel)
				} else if def := sch.views[rel]; def != nil {
					walk(def)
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
	walk(sch.views[name])
	return slices.Compact(slices.Sorted(slices.Values(out)))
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
// (its start, and the name characters after the part), or that ends a text, which the code can
// complete when it writes the next.
var completedName = regexp.MustCompile(`(?i)(\b(?:from|join|into|update|using)\s+|,\s*)(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)(?:(⟨[^⟩]*⟩)([a-z0-9_]*)|$)`)

// completions is, by "completed" and each name completed at run time in a text of s (completedName),
// with … where the run-time part stands, the schema tables it can complete to: those whose names
// start with its start and end with what follows the part, and those each view so named reads
// (baseTables). A name that ends a text is one only where it is no schema table or view and no
// common table expression the text defines, since a text that ends a complete name is read as
// that name.
func completions(s statement, sch migrated) map[string][]string {
	out := map[string][]string{}
	texts := append([]string{s.text}, strings.Split(s.variants, variantSep)...)
	texts = append(texts, strings.Split(s.own, variantSep)...)
	for _, text := range slices.Compact(slices.Sorted(slices.Values(texts))) {
		for _, loc := range completedName.FindAllStringSubmatchIndex(text, -1) {
			if text[loc[2]] == ',' && !fromListComma(text[:loc[2]]) {
				continue
			}
			start, part, end := strings.ToLower(text[loc[4]:loc[5]]), "", ""
			if loc[6] >= 0 {
				part, end = text[loc[6]:loc[7]], strings.ToLower(text[loc[8]:loc[9]])
			}
			if part == "" {
				defines := regexp.MustCompile(`(?i)(?:^|[\s,(])` + regexp.QuoteMeta(start) + `\s*(?:\([^)]*\)\s*)?as\s+(?:(?:not\s+)?materialized\s+)?\(`)
				if sch.tables[start] != nil || sch.views[start] != nil || defines.MatchString(text) {
					continue
				}
			}
			name := "completed " + start + "…" + end
			for _, t := range append(slices.Collect(maps.Keys(sch.tables)), slices.Collect(maps.Keys(sch.views))...) {
				if strings.HasPrefix(t, start) && strings.HasSuffix(t, end) && len(t) >= len(start)+len(end) {
					out[name] = append(out[name], sch.named(t)...)
				}
			}
			out[name] = slices.Compact(slices.Sorted(slices.Values(out[name])))
		}
	}
	return out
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
// that names the place or a comma that continues a FROM list (fromListComma), with the name
// characters that follow it, and its source.
var unreadTablePart = regexp.MustCompile(`(?i)(\b(?:from|join|into|update|using)\s+|,\s*)(?:only\s+)?(?:public\.)?\$?(⟨([^⟩]*)⟩\w*)`)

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

func (c *classifier) walk(v any, sc *scope) {
	if kind, body, ok := node(v); ok {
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
			// The definition's names were resolved where the view was created, not among this
			// statement's common table expressions, so its query is walked in no scope of the
			// statement's.
			c.walk(copyTree(def), nil)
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

// migrated is what the migrations leave: each table with its columns, and each view, plain or
// materialized, with the query its definition runs, a SelectStmt parse node.
type migrated struct {
	tables map[string]map[string]bool
	views  map[string]any
}

// schemaOf is the tables and views the migrations leave, read in file order: a table created,
// its columns added, renamed and dropped, and the table renamed and dropped; a view created,
// replaced (CREATE OR REPLACE VIEW), renamed and dropped. A baseline (pgmigrate's, a file whose
// first line is baselineMarker) builds for an empty database what the files it covers build,
// which stay beside it, so the census reads those files and not the baseline, whose tables would
// put back the columns of its cut over what the files that sort before it and it does not cover
// add; it fails naming a covered file the directory does not hold.
func schemaOf(dir string) (migrated, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		return migrated{}, err
	}
	sort.Strings(files)
	tables := map[string]map[string]bool{}
	views := map[string]any{}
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
		tree, err := parseJSON(string(raw))
		if err != nil {
			fmt.Fprintf(os.Stderr, "migration %s does not parse: %v\n", filepath.Base(f), err)
			continue
		}
		root, _ := tree.(map[string]any)
		for _, st := range list(root["stmts"]) {
			raw, _ := st.(map[string]any)
			kind, body, ok := node(raw["stmt"])
			if !ok {
				continue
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
				tables[relname()] = cols
			case "ViewStmt":
				view, _ := body["view"].(map[string]any)
				if name, _ := view["relname"].(string); name != "" {
					views[name] = body["query"]
				}
			case "CreateTableAsStmt":
				into, _ := body["into"].(map[string]any)
				rel, _ := into["rel"].(map[string]any)
				if name, _ := rel["relname"].(string); name != "" && body["objtype"] == "OBJECT_MATVIEW" {
					views[name] = body["query"]
				}
			case "AlterTableStmt":
				table := relname()
				for _, cmd := range list(body["cmds"]) {
					_, b, ok := node(cmd)
					if !ok || tables[table] == nil {
						continue
					}
					switch b["subtype"] {
					case "AT_AddColumn":
						if _, def, ok := node(b["def"]); ok {
							if name, _ := def["colname"].(string); name != "" {
								tables[table][name] = true
							}
						}
					case "AT_DropColumn":
						if name, _ := b["name"].(string); name != "" {
							delete(tables[table], name)
						}
					}
				}
			case "RenameStmt":
				table := relname()
				switch body["renameType"] {
				case "OBJECT_TABLE", "OBJECT_VIEW", "OBJECT_MATVIEW":
					newName, _ := body["newname"].(string)
					if newName != "" && tables[table] != nil {
						tables[newName] = tables[table]
						delete(tables, table)
					}
					if newName != "" && views[table] != nil {
						views[newName] = views[table]
						delete(views, table)
					}
				case "OBJECT_COLUMN":
					oldName, _ := body["subname"].(string)
					newName, _ := body["newname"].(string)
					if tables[table] != nil && oldName != "" && newName != "" {
						delete(tables[table], oldName)
						tables[table][newName] = true
					}
				}
			case "DropStmt":
				for _, obj := range list(body["objects"]) {
					_, l, ok := node(obj)
					names := svals(list(l["items"]))
					if !ok || len(names) == 0 {
						continue
					}
					switch body["removeType"] {
					case "OBJECT_TABLE":
						delete(tables, names[len(names)-1])
					case "OBJECT_VIEW", "OBJECT_MATVIEW":
						delete(views, names[len(names)-1])
					}
				}
			}
		}
	}
	return migrated{tables: tables, views: views}, nil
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
