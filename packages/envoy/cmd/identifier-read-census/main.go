// Command identifier-read-census writes cmd/dispatch/testdata/identifier-refusals/mixed-build-reads.json,
// the reads of B's code that mixed-build's prior-state check holds its two databases to
// (famMiscReadCensus). Run it at the root of packages/envoy in a checkout of the tested main:
//
//	go run ./cmd/identifier-read-census -out cmd/dispatch/testdata/identifier-refusals/mixed-build-reads.json [-review <file>]
//
// It loads the module's internal packages from source, dependencies by their declarations alone,
// builds SSA and walks from each route's handler, and from the route layers every handler runs in:
// static calls, functions referenced as values, and calls on interfaces the module declares, to every
// module type that implements them, never entering another route's handler. Each string expression
// of a reached function whose text reads as SQL is rendered from its source, every part it cannot
// read as a parameter, and also as each text it can take, local variables and module functions
// read through (renderer); each text is parsed with Postgres's parser. Each table a text reads
// (FROM, JOIN, the rows an UPDATE or DELETE changes, the conflict an INSERT meets) is a site: keyed
// by the columns, or JSON members, the top-level AND chain of its WHERE or join condition sets equal
// to a parameter or to another table's column, with the constants it sets others to; matched by
// those constants alone; for an ON CONFLICT with no target, a conflict site naming each inserted
// value, which the harness meets on every unique index the catalog names; and otherwise a
// whole-table read. Each table no parsing text reads that a text that does not parse, or a part of
// one the census could not read, mentions is a whole-table read the census could not classify. A
// route's sites are its handler's and the layers'.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"google.golang.org/protobuf/encoding/protojson"
)

const modulePath = "github.com/sjawhar/envoy"

var (
	sqlVerb     = regexp.MustCompile(`(?i)\b(select|insert|update|delete)\b`)
	sqlClause   = regexp.MustCompile(`(?i)\b(from|into|set|join)\b`)
	verbRE      = regexp.MustCompile(`%[-+# 0-9.*]*[a-zA-Z%]`)
	placeholder = regexp.MustCompile(`⟨[^⟩]*⟩`)
	unreadPart  = regexp.MustCompile(`\$?⟨[^⟩]*⟩`)
	// namedBefore, subqueryBefore, aliasListBefore, inBefore and setBefore end the text before an
	// unread part that names a table or column, that opens a subquery's parentheses, that is first
	// in the column list of an alias, that is IN's list or a VALUES row, and that is an UPDATE's SET
	// list; columnListAfter starts the text after one that ends the column list of a common table
	// expression, nameAfter after one that is an alias written before its column, and suffixAfter
	// after one that is the start of a name; lastWord is the word a text ends in.
	namedBefore     = regexp.MustCompile(`(?i)(\b(from|join|into|update|with|recursive)\s+(only\s+)?|\binto\s+[A-Za-z0-9_.⟨⟩]+\s*\(\s*|\bconflict\s*\(\s*)$`)
	subqueryBefore  = regexp.MustCompile(`(?i)\b(from|join|lateral|exists|as|materialized)\s*\(\s*$`)
	aliasListBefore = regexp.MustCompile(`(?i)\bas\s+[A-Za-z_][A-Za-z0-9_]*\s*\(\s*$`)
	columnListAfter = regexp.MustCompile(`(?i)^\s*\)\s*as\s+(not\s+)?(materialized\s+)?\(`)
	inBefore        = regexp.MustCompile(`(?i)\b(in|values)\s*$`)
	setBefore       = regexp.MustCompile(`(?i)\bset\s*$`)
	nameAfter       = regexp.MustCompile(`^[A-Za-z]`)
	suffixAfter     = regexp.MustCompile(`^_`)
	lastWord        = regexp.MustCompile(`[A-Za-z0-9_]+$`)
	// cteDefAfter starts the text after an unread part that a common table expression's definition
	// follows, perhaps past further unread parts of the list, and nameDefAfter after one that is the
	// name of such a definition; withBefore ends the text before one that is first in a WITH list,
	// endedCTEBefore before one that follows an ended definition or another unread part of the list,
	// and selectAfter starts the text after one the statement's SELECT follows; caseBefore and
	// armsEndAfter mark one that is a CASE's WHEN arms.
	cteDefAfter    = regexp.MustCompile(`(?i)^\s*(,\s*\$?⟨[^⟩]*⟩\s*)*,?\s*[A-Za-z_][A-Za-z0-9_]*\s*(\([^()]*\))?\s+as\s+(not\s+)?(materialized\s+)?\(`)
	nameDefAfter   = regexp.MustCompile(`(?i)^\s*(\([^()]*\)\s*)?as\s+(not\s+)?(materialized\s+)?\(`)
	withBefore     = regexp.MustCompile(`(?i)\bwith\s+(recursive\s+)?$`)
	endedCTEBefore = regexp.MustCompile(`[)⟩]\s*,\s*$`)
	selectAfter    = regexp.MustCompile(`(?i)^\s*select\b`)
	caseBefore     = regexp.MustCompile(`(?i)\bcase\s*$`)
	armsEndAfter   = regexp.MustCompile(`(?i)^\s*(else|end)\b`)
	mentionedRE    = regexp.MustCompile(`(?i)\b(?:from|join|update|into)\s+(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)`)
	migrationsAt   = filepath.Join("internal", "dispatch", "store", "migrations")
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
}

type review struct {
	site
	SQL        string   `json:"sql"`
	Variants   []string `json:"variants,omitempty"`
	Rebuilt    []string `json:"rebuilt,omitempty"`
	ParseError string   `json:"parse_error,omitempty"`
}

// rebuild is a statement the census renders only in part (⟨...⟩ marks a part it cannot read), or
// a fragment naming the alias of the statement it is sent in, rebuilt by hand from its source at B
// 7e7470c1. template is the text rendered at its position, which must match, so a changed
// statement fails the census rather than keeping a stale rebuild; sql is each statement the code
// sends there; sites is how those read each table, by the classifier's rules.
type rebuild struct {
	template string
	sql      []string
	sites    []site
}

// rebuilds are the statements the census reads by hand, each by its own comment, among them
// refs/prefix.go's reads of the items an id prefix names (ResolvePrefix). Each of those reads
// its prefix as uuidRange's range (refs/prefix.go:619-651): the ids whose text starts with the
// prefix, lowercased, which the sql writes as starts_with and the site as a Prefix column. A scope
// (an issue key, a document) only narrows a read, so each rebuild leaves its filter out, but keeps
// the read of the artifact whose ref_key a document scope names.
// andVisible and andReads add access fragments the census reads where they are rendered, but for
// the project each candidate is read by (itemProject, messageProject, refs/prefix.go:398-400). A
// fragment a statement's local is assigned is rebuilt on its own, where it classifies unless it is
// inlined (renderedStatements), and the statement's rebuild holds its reads too.
var rebuilds = map[string]rebuild{
	// The document scope of an ask or comment prefix: the artifact whose ref_key the scope names,
	// which is a document's ref_key a held artifacts row (api/id_prefix.go:325) or the text carries.
	"internal/dispatch/refs/prefix.go:285": {
		template: `and item.artifact_id = (select id from artifacts where ref_key = ⟨args.param(scope.Document)⟩)`,
		sql:      []string{`select id from artifacts where ref_key = $1`},
		sites:    []site{{Table: "artifacts", Rule: "keyed", Keys: []string{"ref_key"}}},
	},
	// itemProject, the project of an ask or comment candidate, read inside the statement at :288 by
	// the candidate's own issue_key and artifact_id.
	"internal/dispatch/refs/prefix.go:287": {
		template: `coalesce((select item_issue.project_key from issues item_issue where item_issue.key = item.issue_key), (select item_document.project_key from artifacts item_document where item_document.id = item.artifact_id))`,
		sql:      []string{`select coalesce((select item_issue.project_key from issues item_issue where item_issue.key = item.issue_key), (select item_document.project_key from artifacts item_document where item_document.id = item.artifact_id)) from asks item`},
		sites:    []site{{Table: "issues", Rule: "keyed", Keys: []string{"key"}}, {Table: "artifacts", Rule: "keyed", Keys: []string{"id"}}},
	},
	// itemPrefixCandidates: the asks or comments (table, prefix.go:270-273) whose id the prefix
	// starts, each with its issue and document by its own keys, the artifact whose ref_key a
	// document scope names (:285) and each candidate's project (itemProject, :287).
	"internal/dispatch/refs/prefix.go:288": {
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
	"internal/dispatch/refs/prefix.go:332": {
		template: `select m.id, m.issue_key, m.body, ⟨ItemMessage.postMarkColumns("m")⟩ from messages m where m.id >= ⟨args.param(lower)⟩::uuid and m.id <= ⟨args.param(upper)⟩::uuid`,
		sql:      []string{`select m.id, m.issue_key, m.body from messages m where starts_with(m.id::text, lower($1)) order by m.id limit 21`},
		sites:    []site{{Table: "messages", Rule: "keyed", Prefix: []string{"id"}}},
	},
	// messageProject, a message candidate's project, read inside :332's candidates by its issue_key.
	"internal/dispatch/refs/prefix.go:338": {
		template: `(select message_issue.project_key from issues message_issue where message_issue.key = m.issue_key)`,
		sql:      []string{`select (select message_issue.project_key from issues message_issue where message_issue.key = m.issue_key) from messages m`},
		sites:    []site{{Table: "issues", Rule: "keyed", Keys: []string{"key"}}},
	},
	// A direct message candidate's thread: up reads each candidate and then each message it replies
	// to, by id; thread reads each reply to a message held, by in_reply_to.
	"internal/dispatch/refs/prefix.go:342": {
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
	"internal/dispatch/refs/prefix.go:357": {
		template: `coalesce((select r.target from root r where r.candidate = c.id) = ⟨args.param("session:" + viewer.Session)⟩, false) or exists ( select 1 from thread t join messages m on m.id = t.node where t.candidate = c.id and m.author->>'kind' = 'session' and m.author->>'id' = ⟨args.param(viewer.Session)⟩ )`,
		sql:      []string{`select exists (select 1 from messages m where m.id = $1 and m.author->>'kind' = 'session' and m.author->>'id' = $2)`},
		sites:    []site{{Table: "messages", Rule: "keyed", Keys: []string{"id"}}},
	},
	// messagePrefixCandidates: the messages whose id the prefix starts (candidates, :332), each with
	// its project (messageProject, :338); a direct message candidate's thread (threads, :342): up
	// reads each candidate and then each message it replies to, by id, and thread reads each reply
	// to a message held, by in_reply_to; whether the viewer's session wrote a message of the thread,
	// by its id (inConversation, :357); and each candidate's issue by its key.
	"internal/dispatch/refs/prefix.go:363": {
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
	"internal/dispatch/refs/item_blocks.go:1271": {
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
	"internal/dispatch/refs/prefix.go:447": {
		template: `select ⟨documentColumns("a")⟩, a.name from artifacts a where a.id >= ⟨low⟩::uuid and a.id <= ⟨high⟩::uuid⟨scoped⟩⟨visible⟩ order by a.id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
		sql:      []string{`select a.id::text, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.kind, a.is_primary, a.name from artifacts a where starts_with(a.id::text, lower($1)) order by a.id limit 21`},
		sites:    []site{{Table: "artifacts", Rule: "keyed", Prefix: []string{"id"}}},
	},
	// blockPrefixCandidates at a pinned version: the document the scope's ref_key names, the texts
	// of its blocks whose id the prefix starts, and its indexed version.
	"internal/dispatch/refs/prefix.go:503": {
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

type route struct {
	method, pattern, versions string
	roots                     []*ssa.Function
}

// statement is one SQL string expression: its position, its text as render reads it (which a
// rebuild's template matches), its variants as the renderer reads it, the texts it can take, of
// those the ones that parse, and its own texts, its variants read with every module call left
// unread (renderScope.ownText), each joined by variantSep. inlined marks a value assigned to a
// local variable that another statement of the function renders in its place; walkUnreached, a
// call that passes a part_of walk a start the closure cannot reach, its text the call's.
type statement struct {
	pos           string
	text          string
	variants      string
	parsed        string
	own           string
	inlined       bool
	walkUnreached bool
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
	columns, err := schemaColumns(filepath.Join(moduleDir, migrationsAt))
	fail(err)

	fset := token.NewFileSet()
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedDeps | packages.NeedTypes | packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo,
		Fset: fset,
		ParseFile: func(fset *token.FileSet, filename string, src []byte) (*ast.File, error) {
			f, err := parser.ParseFile(fset, filename, src, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil || strings.HasPrefix(filename, moduleDir+string(filepath.Separator)) {
				return f, err
			}
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok {
					fn.Body = nil
				}
			}
			return f, nil
		},
	}
	pkgs, err := packages.Load(cfg, "./internal/...")
	fail(err)
	// Dependencies keep their declarations alone, so ssautil would count every module package
	// ill-typed through them and build none: each module package is built from its own syntax, and
	// every other package from its types.
	prog := ssa.NewProgram(fset, ssa.InstantiateGenerics)
	infos := map[*types.Package]*types.Info{}
	var modulePkgs []*packages.Package
	var apiPkg *packages.Package
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		if p.Types == nil {
			return
		}
		if strings.HasPrefix(p.PkgPath, modulePath) && p.TypesInfo != nil {
			for _, e := range p.Errors {
				fmt.Fprintf(os.Stderr, "load %s: %v\n", p.PkgPath, e)
			}
			prog.CreatePackage(p.Types, p.Syntax, p.TypesInfo, true)
			infos[p.Types] = p.TypesInfo
			modulePkgs = append(modulePkgs, p)
			if p.PkgPath == modulePath+"/internal/dispatch/api" {
				apiPkg = p
			}
			return
		}
		prog.CreatePackage(p.Types, nil, nil, true)
	})
	prog.Build()
	if apiPkg == nil {
		fail(errors.New("package internal/dispatch/api not loaded"))
	}
	moduleTypes := collectModuleTypes(prog)
	globals := renderGlobals(modulePkgs)
	rend := &renderer{globals: globals, globalExprs: moduleGlobals(modulePkgs), funcs: moduleFuncs(modulePkgs)}
	rend.walks = rend.walkStartParams()
	routes := collectRoutes(prog, apiPkg)
	handlers := map[*ssa.Function]bool{}
	for _, r := range routes {
		for _, f := range r.roots {
			handlers[f] = true
		}
	}
	rel := func(pos token.Pos) string {
		p := prog.Fset.Position(pos)
		name, err := filepath.Rel(moduleDir, p.Filename)
		if err != nil {
			name = p.Filename
		}
		return name + ":" + strconv.Itoa(p.Line)
	}
	statementsFrom := func(roots []*ssa.Function) []statement {
		seen := map[*ssa.Function]bool{}
		var order []*ssa.Function
		for _, r := range roots {
			if !seen[r] {
				seen[r] = true
				order = append(order, r)
			}
		}
		for i := 0; i < len(order); i++ {
			for _, next := range append(successors(prog, order[i], moduleTypes), initCallees(prog, order[i], rend.globalExprs)...) {
				if seen[next] || handlers[next] && !slices.Contains(roots, next) || !walkable(next) {
					continue
				}
				seen[next] = true
				order = append(order, next)
			}
		}
		var stmts []statement
		done := map[statement]bool{}
		for _, fn := range order {
			for _, s := range renderedStatements(fn, infos, rend, rel) {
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
		if f := serverMethod(prog, apiPkg, name); f != nil {
			layerRoots = append(layerRoots, f)
		}
	}
	layers := statementsFrom(layerRoots)

	c := census{BaseCommit: strings.TrimSpace(string(head)), Routes: map[string][]int{}}
	index := map[string]int{}
	id := siteID
	classified := map[statement][]site{}
	var reviews []review
	siteIDs := func(stmts []statement) []int {
		var ids []int
		for _, s := range stmts {
			sites, ok := classified[s]
			if !ok {
				sites = classify(s, columns)
				if !s.inlined && !s.walkUnreached && rebuilds[s.pos].template == "" && readsUnreadTable(s) {
					fmt.Fprintf(os.Stderr, "unread table at %s: %s\n", s.pos, strings.Join(strings.Fields(s.text), " "))
				}
				classified[s] = sites
				for _, st := range sites {
					if _, held := index[id(st)]; !held {
						index[id(st)] = len(c.Sites)
						c.Sites = append(c.Sites, st)
						reviews = append(reviews, review{st, s.text, strings.Split(s.variants, variantSep), rebuilds[s.pos].sql, parseError(s)})
					}
				}
			}
			for _, st := range sites {
				ids = append(ids, index[id(st)])
			}
		}
		return ids
	}
	layerIDs := siteIDs(layers)
	for _, r := range routes {
		ids := append(siteIDs(statementsFrom(r.roots)), layerIDs...)
		slices.Sort(ids)
		ids = slices.Compact(ids)
		for _, p := range fullPatterns(r) {
			c.Routes[r.method+" "+p] = ids
		}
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
	fmt.Fprintf(os.Stderr, "routes %d, sites %d, base %s\n", len(c.Routes), len(c.Sites), c.BaseCommit)
}

func fullPatterns(r route) []string {
	switch {
	case strings.HasPrefix(r.pattern, "/api/"):
		return []string{r.pattern}
	case r.versions == "onlyV2":
		return []string{"/api/v2" + r.pattern}
	}
	return []string{"/api/v1" + r.pattern, "/api/v2" + r.pattern}
}

func walkable(fn *ssa.Function) bool {
	if fn.Synthetic != "" {
		return true
	}
	p := fn.Pkg
	if p == nil && fn.Origin() != nil {
		p = fn.Origin().Pkg
	}
	return p != nil && strings.HasPrefix(p.Pkg.Path(), modulePath)
}

func successors(prog *ssa.Program, fn *ssa.Function, moduleTypes []types.Type) []*ssa.Function {
	var next []*ssa.Function
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			if call, ok := instr.(ssa.CallInstruction); ok {
				c := call.Common()
				if callee := c.StaticCallee(); callee != nil {
					next = append(next, callee)
				} else if c.IsInvoke() {
					next = append(next, implementations(prog, c, moduleTypes)...)
				}
			}
			for _, op := range instr.Operands(nil) {
				if op == nil || *op == nil {
					continue
				}
				if f, ok := (*op).(*ssa.Function); ok {
					next = append(next, f)
				}
			}
		}
	}
	return append(next, fn.AnonFuncs...)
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

func implementations(prog *ssa.Program, c *ssa.CallCommon, moduleTypes []types.Type) []*ssa.Function {
	named, ok := types.Unalias(c.Value.Type()).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || !strings.HasPrefix(named.Obj().Pkg().Path(), modulePath) {
		return nil
	}
	iface, ok := named.Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	var out []*ssa.Function
	for _, t := range moduleTypes {
		if !types.Implements(t, iface) {
			continue
		}
		if sel := prog.MethodSets.MethodSet(t).Lookup(c.Method.Pkg(), c.Method.Name()); sel != nil {
			if f := prog.MethodValue(sel); f != nil {
				out = append(out, f)
			}
		}
	}
	return out
}

func collectModuleTypes(prog *ssa.Program) []types.Type {
	var out []types.Type
	for _, p := range prog.AllPackages() {
		if !strings.HasPrefix(p.Pkg.Path(), modulePath) {
			continue
		}
		for _, m := range p.Members {
			t, ok := m.(*ssa.Type)
			if !ok {
				continue
			}
			named, ok := t.Type().(*types.Named)
			if !ok || named.TypeParams().Len() > 0 {
				continue
			}
			if _, isIface := named.Underlying().(*types.Interface); isIface {
				continue
			}
			out = append(out, named, types.NewPointer(named))
		}
	}
	return out
}

func serverMethod(prog *ssa.Program, apiPkg *packages.Package, name string) *ssa.Function {
	obj := apiPkg.Types.Scope().Lookup("server")
	if obj == nil {
		return nil
	}
	if sel := prog.MethodSets.MethodSet(types.NewPointer(obj.Type())).Lookup(apiPkg.Types, name); sel != nil {
		return prog.MethodValue(sel)
	}
	return nil
}

func collectRoutes(prog *ssa.Program, apiPkg *packages.Package) []route {
	var out []route
	info := apiPkg.TypesInfo
	for i, f := range apiPkg.Syntax {
		if !strings.HasPrefix(filepath.Base(apiPkg.CompiledGoFiles[i]), "route_") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			named, ok := types.Unalias(info.TypeOf(lit)).(*types.Named)
			if !ok || named.Obj().Name() != "routeDecl" && named.Obj().Name() != "routeRow" {
				return true
			}
			var r route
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
				case "Method":
					r.method = constString(info, kv.Value)
				case "Pattern":
					r.pattern = constString(info, kv.Value)
				case "Versions":
					if id, ok := kv.Value.(*ast.Ident); ok {
						r.versions = id.Name
					}
				case "Handler":
					r.roots = handlerRoots(prog, info, kv.Value)
				}
			}
			if r.method != "" && r.pattern != "" && len(r.roots) > 0 {
				out = append(out, r)
			}
			return true
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].method+out[i].pattern < out[j].method+out[j].pattern })
	return out
}

func constString(info *types.Info, e ast.Expr) string {
	if tv, ok := info.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value)
	}
	return ""
}

func handlerRoots(prog *ssa.Program, info *types.Info, e ast.Expr) []*ssa.Function {
	var obj types.Object
	switch v := e.(type) {
	case *ast.ParenExpr:
		return handlerRoots(prog, info, v.X)
	case *ast.CallExpr:
		return handlerRoots(prog, info, v.Fun)
	case *ast.SelectorExpr:
		if sel, ok := info.Selections[v]; ok {
			obj = sel.Obj()
		} else {
			obj = info.Uses[v.Sel]
		}
	case *ast.Ident:
		obj = info.Uses[v]
	}
	if fn, ok := obj.(*types.Func); ok {
		if f := prog.FuncValue(fn); f != nil {
			return []*ssa.Function{f}
		}
	}
	return nil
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
					format, args, i := render(info, v.Args[0], globals), v.Args[1:], 0
					return verbRE.ReplaceAllStringFunc(format, func(m string) string {
						if m == "%%" {
							return "%"
						}
						if i < len(args) {
							i++
							return render(info, args[i-1], globals)
						}
						return m
					})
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
// local variable of the enclosing function as each value its assignments give it (a value, alone
// and with what += appends to it), each module global as each text its initializer can take
// (global), each field of a local struct a module function returns (field), and each call of a
// module function as each value its return statements give, its parameters bound to the call's
// arguments, but for opaque's. A part it cannot read, or one of more than maxVariants texts, is
// render's reading of it. walks is, by module function, its parameter that is a part_of walk's
// start (walkStartParams).
type renderer struct {
	globals     map[types.Object]string
	globalExprs map[types.Object]globalSource
	funcs       map[*types.Func]funcSource
	walks       map[*types.Func]int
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

const maxVariants = 32

// renderScope is where an expression is read: its package's types, the body whose assignments give
// its local variables their values, the values an inlined call binds its parameters to, the
// composite literal each struct local is read as (structChoices), how deep the inlining is, the
// variables being read, each of which a value that names it reads no further, and ownText, which
// leaves every module call unread: a call's reads are those of the callee's statements, which the
// census reads where they are written.
type renderScope struct {
	info     *types.Info
	body     ast.Node
	env      map[types.Object][]string
	chosen   map[types.Object]structLiteral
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
			return vals
		}
		if local, ok := obj.(*types.Var); ok && !local.IsField() && local.Pkg() != nil && local.Parent() != local.Pkg().Scope() && !sc.visiting[obj] && sc.body != nil {
			if vals := r.assigned(sc, local); vals != nil {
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

// assigned is each value local takes in sc.body: each value an = or := or var gives it (an unset
// var's ""), alone, with each value one += appends, and with every += in order; nil where any
// assignment is of a kind it cannot read (several values from one call, a range, an address taken)
// or it has no value.
func (r *renderer) assigned(sc renderScope, local *types.Var) []string {
	var bases, appends []ast.Expr
	empty, unreadable := false, false
	is := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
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
					unreadable = true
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
	if unreadable || len(bases) == 0 && !empty {
		return nil
	}
	sc.visiting[local] = true
	defer delete(sc.visiting, local)
	var starts []string
	if empty {
		starts = append(starts, "")
	}
	for _, b := range bases {
		starts = append(starts, r.alts(sc, b)...)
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

// field is the text sel, a field of a struct local, holds in the composite literal the local is
// read as (sc.chosen, structChoices); nil for a local read as none, or a field the literal does
// not name.
func (r *renderer) field(sc renderScope, sel *ast.SelectorExpr) []string {
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil
	}
	chosen, ok := sc.chosen[sc.info.Uses[id]]
	if !ok {
		return nil
	}
	for _, elt := range chosen.lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == sel.Sel.Name {
				return r.alts(chosen.scope, kv.Value)
			}
		}
	}
	return nil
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

// structChoices is sc once with each choice of a composite literal for every struct local of
// sc.body whose field the body reads (structLiterals), each local's fields read from the one
// literal chosen, so the fields of one value are never mixed; sc alone where the body reads none,
// or past maxVariants choices.
func (r *renderer) structChoices(sc renderScope) []renderScope {
	choices := []renderScope{sc}
	seen := map[types.Object]bool{}
	ast.Inspect(sc.body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		local, ok := sc.info.Uses[id].(*types.Var)
		if !ok || seen[local] || local.IsField() || local.Pkg() == nil || local.Parent() == nil || local.Parent() == local.Pkg().Scope() {
			return true
		}
		seen[local] = true
		lits := r.structLiterals(sc, local)
		if len(lits) == 0 || len(choices)*len(lits) > maxVariants {
			return true
		}
		next := make([]renderScope, 0, len(choices)*len(lits))
		for _, c := range choices {
			for _, lit := range lits {
				chosen := maps.Clone(c.chosen)
				if chosen == nil {
					chosen = map[types.Object]structLiteral{}
				}
				chosen[local] = lit
				c.chosen = chosen
				next = append(next, c)
			}
		}
		choices = next
		return true
	})
	return choices
}

// call is each text a call can give: fmt.Sprintf's and strings.Join's of a literal list, and a
// module function's or method's, or a function literal's that a local variable of sc.body is
// given once, each value its return statements give with its parameters and receiver bound to the
// call's; nil for any other call, or past maxVariants.
func (r *renderer) call(sc renderScope, v *ast.CallExpr) []string {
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
			if sc.ownText || sc.depth >= 3 || sig == nil || sig.Results().Len() == 0 || !isString(sig.Results().At(0).Type()) {
				return nil
			}
			return r.inlined(sc, sc.info, lit.Type.Params, v.Args, maps.Clone(sc.env), lit.Body, sig.Results().Len())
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
		var out []string
		for _, format := range r.alts(sc, v.Args[0]) {
			texts := []string{""}
			args, rest := v.Args[1:], format
			for {
				loc := verbRE.FindStringIndex(rest)
				if loc == nil {
					break
				}
				part := []string{rest[:loc[0]]}
				switch verb := rest[loc[0]:loc[1]]; {
				case verb == "%%":
					part[0] += "%"
				case len(args) > 0:
					var ok bool
					if part, ok = product(part, r.alts(sc, args[0])); !ok {
						return nil
					}
					args = args[1:]
				default:
					part[0] += verb
				}
				var ok bool
				if texts, ok = product(texts, part); !ok {
					return nil
				}
				rest = rest[loc[1]:]
			}
			for i := range texts {
				texts[i] += rest
			}
			out = append(out, texts...)
		}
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
	}
	if sc.ownText {
		return nil
	}
	src, ok := r.funcs[callee.Origin()]
	sig, _ := callee.Type().(*types.Signature)
	if !ok || sc.depth >= 3 || sig == nil || sig.Results().Len() == 0 || !isString(sig.Results().At(0).Type()) {
		return nil
	}
	env := map[types.Object][]string{}
	if recv != nil && src.decl.Recv != nil && len(src.decl.Recv.List) == 1 && len(src.decl.Recv.List[0].Names) == 1 {
		env[src.info.Defs[src.decl.Recv.List[0].Names[0]]] = r.alts(sc, recv)
	}
	return r.inlined(sc, src.info, src.decl.Type.Params, v.Args, env, src.decl.Body, sig.Results().Len())
}

// inlined is each value the return statements of body, a function's whose parameters are params
// in info, give as their first result, each parameter but a variadic one bound to the texts of its
// argument in args beside env's bindings; nil where a return statement gives other than results
// values, or past maxVariants.
func (r *renderer) inlined(sc renderScope, info *types.Info, params *ast.FieldList, args []ast.Expr, env map[types.Object][]string, body *ast.BlockStmt, results int) []string {
	if env == nil {
		env = map[types.Object][]string{}
	}
	i := 0
	for _, field := range params.List {
		for _, name := range field.Names {
			if _, variadic := field.Type.(*ast.Ellipsis); !variadic && i < len(args) {
				env[info.Defs[name]] = r.alts(sc, args[i])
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
		inner := renderScope{info: info, body: body, env: env, depth: sc.depth + 1, visiting: map[types.Object]bool{}}
		ast.Inspect(body, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			ret, ok := n.(*ast.ReturnStmt)
			if !ok {
				return true
			}
			if len(ret.Results) != results {
				unreadable = true
				return true
			}
			out = append(out, r.alts(inner, ret.Results[0])...)
			return true
		})
	}
	out = slices.Compact(slices.Sorted(slices.Values(out)))
	if unreadable || len(out) == 0 || len(out) > maxVariants {
		return nil
	}
	return out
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
	switch s := src.Syntax().(type) {
	case *ast.FuncDecl:
		body, ftype = s.Body, s.Type
	case *ast.FuncLit:
		body, ftype = s.Body, s.Type
	}
	if body == nil {
		return nil
	}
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
		for _, choice := range choices {
			variants = append(variants, r.alts(choice, e)...)
			choice.ownText = true
			own = append(own, r.alts(choice, e)...)
		}
		variants = slices.Compact(slices.Sorted(slices.Values(variants)))
		own = slices.Compact(slices.Sorted(slices.Values(own)))
		var parsed []string
		for _, t := range slices.Compact(slices.Sorted(slices.Values(append([]string{text}, variants...)))) {
			if parseText(t) != nil {
				parsed = append(parsed, t)
			}
		}
		if assignedValue[e] {
			fragments = append(fragments, len(out))
		}
		out = append(out, statement{pos: rel(e.Pos()), text: text, variants: strings.Join(variants, variantSep), parsed: strings.Join(parsed, variantSep), own: strings.Join(own, variantSep)})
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

// tableRef is one table a statement reads, under one alias, and the columns or JSON members
// (column.member) its constraints set equal to a parameter or another table's column.
type tableRef struct {
	table    string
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
// parse node, the scope it reads in (scopes).
type classifier struct {
	columns map[string]map[string]bool
	refs    []*tableRef
	scopes  map[uintptr]*scope
}

// classify is the sites of statement s: none for a value another statement renders in its place
// (inlined), whose reads that statement's sites hold; graph_tuples whole for a walk start the
// closure cannot reach (walkUnreached); those of its rebuild where it has one (rebuilds); and
// otherwise the union of each parsing text's (classifyTree) and, read whole and unclassified, each
// table that none of them reads and that one of s's own texts (its calls left unread, as their
// callees' statements read their tables where they are written) mentions where it does not parse,
// or in a ⟨part⟩ where it does.
func classify(s statement, columns map[string]map[string]bool) []site {
	if s.inlined {
		return nil
	}
	if s.walkUnreached {
		return []site{{Table: "graph_tuples", Pos: s.pos, Rule: "whole"}}
	}
	if sites, ok := rebuilt(s); ok {
		return sites
	}
	var out []site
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
			for _, st := range classifyTree(s.pos, parseText(text), columns) {
				sited[st.Table] = true
				add(st)
			}
		}
	}
	for _, text := range append([]string{s.text}, strings.Split(s.own, variantSep)...) {
		unread := text
		if parsed[text] || parseText(text) != nil {
			unread = strings.Join(placeholder.FindAllString(text, -1), " ")
		}
		for _, m := range mentionedRE.FindAllStringSubmatch(strings.ToLower(unread), -1) {
			if t := m[1]; columns[t] != nil && !sited[t] {
				add(site{Table: t, Pos: s.pos, Rule: "whole-unclassified"})
			}
		}
	}
	return out
}

// parseText is the parse tree of one text of a statement, its unread parts stood in for as in a
// statement and then as in a fragment of a WITH list (unreadParts), read whole or as a fragment of
// a statement: the body of a SELECT or of its WHERE, a predicate an AND or OR continues, a list of
// common table expressions or the rest of one, a join to the statement's own tables
// (census_outer), or the arms of a CASE; nil where it parses as none.
func parseText(statementText string) any {
	for _, fragment := range []bool{false, true} {
		text := unreadParts(statementText, fragment)
		for _, candidate := range []string{
			text,
			"SELECT " + text,
			"SELECT 1 WHERE " + text,
			"SELECT 1 WHERE true " + text,
			"WITH " + text + " SELECT 1",
			"WITH census_outer AS (SELECT 1)" + text + " SELECT 1",
			"SELECT 1 FROM census_outer " + text,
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
		case suffixAfter.MatchString(after):
			stand = name
		case strings.HasSuffix(before, ".") || strings.HasPrefix(after, "."):
			stand = name
		case defines && (strings.HasSuffix(strings.TrimSpace(before), "(") || first && !fragment):
			stand = "with " + cte
		case withBefore.MatchString(before) && !nameDefAfter.MatchString(after), cteDefAfter.MatchString(after),
			endedCTEBefore.MatchString(before) && (selectAfter.MatchString(after) || fragment && rest == ""),
			first && fragment && defines:
			stand = cte
		case caseBefore.MatchString(before) && armsEndAfter.MatchString(after):
			stand = " when null then null "
		case namedBefore.MatchString(before):
			stand = name
		case nameAfter.MatchString(after):
			stand = name + "."
		case subqueryBefore.MatchString(before) && strings.HasPrefix(rest, ")"):
			stand = "select 1"
		case aliasListBefore.MatchString(before), columnListAfter.MatchString(after):
			stand = name
		case inBefore.MatchString(before):
			stand = "(" + stand + ")"
		case setBefore.MatchString(before):
			stand = name + " = null"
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

// appended reports whether an unread part that follows before is appended to a finished operand,
// a fragment the code renders on its own (a further condition, a join, a clause) rather than an
// operand: before ends in a closing parenthesis, a quote, another unread part, or a word that is
// not a keyword an operand follows.
func appended(before string) bool {
	trimmed := strings.TrimRight(before, " \t\r\n")
	switch {
	case trimmed == "":
		return false
	case strings.HasSuffix(trimmed, ")"), strings.HasSuffix(trimmed, "'"), strings.HasSuffix(trimmed, "⟩"):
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

// unreadTable is a text that reads a table whose name the census could not read.
var unreadTable = regexp.MustCompile(`(?i)\b(from|join|into|update)\s+(only\s+)?\$?⟨`)

// readsUnreadTable reports whether every text of s that parses, or its own text where none does,
// reads a table whose name the census could not read, so its sites cannot name every table it
// reads; main reports each such statement that has no rebuild.
func readsUnreadTable(s statement) bool {
	texts := []string{s.text}
	if s.parsed != "" {
		texts = strings.Split(s.parsed, variantSep)
	}
	return !slices.ContainsFunc(texts, func(t string) bool { return !unreadTable.MatchString(t) })
}

// classifyTree is the sites of one parsed text of the statement at pos: each table it reads, keyed,
// matched, a conflict or whole.
func classifyTree(pos string, tree any, columns map[string]map[string]bool) []site {
	c := &classifier{columns: columns}
	c.walk(tree, nil)
	var out []site
	seen := map[string]bool{}
	for _, ref := range c.refs {
		if c.columns[ref.table] == nil {
			continue
		}
		real := func(k string) bool {
			col, _, _ := strings.Cut(k, ".")
			return c.columns[ref.table][col]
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
	return out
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
	if keyable == nil {
		keyable = refSet(sc.refs)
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
		if sc.cte(table) {
			sc.aliases[alias] = nil
			if sc.cteAlias == nil {
				sc.cteAlias = map[string]string{}
			}
			sc.cteAlias[alias] = table
			return nil
		}
		ref := &tableRef{table: table, keys: map[string]bool{}}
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
		if member == "" {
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
			if c.columns[ref.table][col] {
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
// constants; a row expression on both sides pairs its members in order.
func (c *classifier) equality(body map[string]any, sc *scope, keyable map[*tableRef]bool) {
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
				for _, col := range c.column(side[0], sc) {
					if !keyable[col.ref] {
						continue
					}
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
			for _, col := range c.column(p[0], sc) {
				if !keyable[col.ref] || len(items) == 0 {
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

// schemaColumns is each table's columns as the migrations leave them, read in file order: created,
// added, renamed and dropped, and tables renamed and dropped.
func schemaColumns(dir string) (map[string]map[string]bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	tables := map[string]map[string]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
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
				case "OBJECT_TABLE":
					if newName, _ := body["newname"].(string); newName != "" && tables[table] != nil {
						tables[newName] = tables[table]
						delete(tables, table)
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
				if body["removeType"] != "OBJECT_TABLE" {
					continue
				}
				for _, obj := range list(body["objects"]) {
					if _, l, ok := node(obj); ok {
						names := svals(list(l["items"]))
						if len(names) > 0 {
							delete(tables, names[len(names)-1])
						}
					}
				}
			}
		}
	}
	return tables, nil
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
