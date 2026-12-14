package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// indexForm is how a request read keeps an index whose expressions, predicate or operator class
// call a function that is not leakproof, which PostgreSQL uses for no qual of a table under row
// security.
type indexForm string

const (
	// indexFormLeakproof (F1): the read compares the policy table's own column with a leakproof
	// operator and moves the function to the outer side or the parameter.
	indexFormLeakproof indexForm = "F1"
	// indexFormOwnerLookup (F2): the read takes its keys from rows the viewer reads under row
	// security, finds the rest through an owner-run function or an AsOwner step keyed by them,
	// and reads the rows it found under row security.
	indexFormOwnerLookup indexForm = "F2"
	// indexFormOwnerCandidates (F3): an owner-run function applies the full viewer rule itself and
	// answers keys and rank inputs only; the statement reads the rows by key under row security.
	indexFormOwnerCandidates indexForm = "F3"
	// indexFormKept: the read keeps the index under row security as it stands (the HNSW order, a
	// unique index arbitrating ON CONFLICT); its EXPLAIN shows it.
	indexFormKept indexForm = "kept as it stands"
	// indexFormOwnerRead: a rule of a write that reads through store.AsOwner, as the
	// owner, so it keeps the index as on main; it must be a rule TestOwnerReadsAreTheListedRules
	// holds, and it needs no EXPLAIN under the request role.
	indexFormOwnerRead indexForm = "an owner read of ownerReadRules"
	// indexFormSystem: the statement runs on the system store (the API's own work, a background
	// loop, the docs service's own work on its store), never under a viewer; it needs no EXPLAIN.
	// A docs read inside a write an API request joins (docs.Service.Join) runs on that request's
	// transaction, on the request store, instead.
	indexFormSystem indexForm = "system work"
)

// indexReader is one request read that uses an index of the inventory, by its package file and
// function, with its form and the EXPLAIN that shows it keeps the index under the request role.
type indexReader struct {
	at   string
	form indexForm
	// explain is nil until the work step that rewrites the read writes it; a reader that needs one
	// and has none fails, naming itself.
	explain *indexExplain
	// keptBy is, for a read of F1 that compares a table's typed column in place of the
	// expression the index keys, the index of the same table that serves it - the column's
	// primary key or typed index - which its EXPLAIN must name in place of the inventory's index,
	// and which must itself be no index of the inventory. Empty where the read keeps the
	// inventory's index itself, by key columns before the expression.
	keptBy string
}

// indexExplain is the EXPLAIN a reader's row runs under dispatch_app with viewer's settings, on
// a fixture large enough that the planner prefers the index, which the plan must name.
//
// A read of F3 reads the index in its owner-run candidate function, whose body no EXPLAIN of
// the statement shows (a Function Scan names the function alone), and so does a read of F2 that
// finds its rows through an owner-run lookup function: its plan under dispatch_app must call
// candidates, and the plan of that function's body, read from pg_proc and explained as the
// function runs it (lookupBodyExplained) - as its owner, under viewer's settings and under the
// function's own plan_cache_mode: its generic plan, which takes no argument, for a function that
// sets force_generic_plan, and else bound to candidateArguments - must name the index.
type indexExplain struct {
	// Canonical writes can be cloned, but planning controls and later mutations must stay in
	// each read's rollback transaction.
	fixture []string
	// statement and arguments are the read as the reader runs it.
	statement string
	arguments []any
	// record, set in place of statement, runs the reader itself on the EXPLAIN's transaction,
	// under the role and the viewer's settings, and the one statement it sent whose text holds
	// holding is the one explained, with the arguments it bound: the plan of the statement
	// production builds rather than of a copy the test keeps.
	record  func(ctx context.Context, q store.Queryer) error
	holding string
	// viewer is the viewer whose settings the EXPLAIN runs under.
	viewer model.Viewer
	// candidates and candidateArguments are a read of F3's candidate function, or the lookup
	// function of a read of F2 that reads through one, and what the read binds it to; both are
	// unset for every other read.
	candidates         string
	candidateArguments []any
	// keyedBy, where set, is every index that candidates' body may read this read's rows
	// through, each with the columns of the read's keys that its Index Cond must name: the read
	// keeps whichever of them the plan takes (requireReadKeyedBy), in place of the index its row
	// names.
	keyedBy map[string][]string
	// rereads names the original table reads of a decomposed docs read. Each must use its own
	// primary key with an Index Cond; another node's use of that index cannot satisfy it.
	rereads []planRead
	// options overrides FORMAT JSON where a check also needs output expressions and actual loops.
	options string
	// within and outside narrow the plan that requireIndexKept searches for a row's index to the
	// part of it the row's read is in, for a plan another part of which reads the same index:
	// within names the subplan, as the plan names it ("CTE <name>"), whose subtree alone is
	// searched, and outside the subplan whose subtree is passed over. The plan must hold each one
	// set; an empty one narrows nothing.
	within, outside string
	// reads, set for a statement of group I whose entry names the reads of base tables its plan
	// makes, is each of them (planRead): the statement is explained as the owner too, in the same
	// transaction over the same fixture (explainUnderRequestRole), and each named read under
	// dispatch_app is held to that read as the owner makes it (requireNamedReadsKept), in place
	// of the plan's use of any index anywhere.
	reads []planRead
}

// indexUse is what indexDisposition holds of one index: its group and every
// request read that uses it, or why none does.
type indexUse struct {
	group   string
	readers []indexReader
	// systemOnly is why no request read uses the index, set exactly where readers is empty.
	systemOnly string
}

// The fixture of groups C and F: project REFX and its issue REFX-1, with groupCRows rows of each
// table an index of those groups is on. Each item is named by a uuid of its kind's own prefix
// (groupCID), each reply and each component names the one before it, each document block link
// (block_refs) names the comment of its own number, and each post block link (comment_block_refs,
// message_block_refs, ask_block_refs) targets one of groupCBlockLinkTargets comments ending at
// groupCRead (four links from distinct items per target, including groupCRead itself). So a read
// keyed on one item's uuid or one component's address is a rare match in a table of many rows, and
// a target-plus-item probe narrows a four-row target bucket to one row. With one link per target,
// the typed index and the text-keyed index cost the same, and the plan would follow the indexes'
// physical state rather than the read.
const (
	groupCProject = "REFX"
	groupCIssue   = groupCProject + "-1"
	groupCRows    = 2000
	// groupCRead is the number of the items and the component every group C and F read is keyed on.
	groupCRead = groupCRows / 2
	// groupCBlockLinkTargets is the number of distinct target comments shared by groupCRows post
	// block links (4 links from distinct items per target across targets ending at groupCRead).
	groupCBlockLinkTargets = groupCRows / 4
)

// groupCID is the uuid of the n-th fixture item whose kind's prefix is kind: "a" an ask, "b" an
// artifact, "c" a comment, "e" a message.
func groupCID(kind string, n int) string {
	return fmt.Sprintf("00000000-0000-4000-%s000-%012d", kind, n)
}

var (
	// groupCViewer is open and sees REFX in a deployment that holds a private project, so no
	// policy takes its fast path; groupCActor is the person the reads act for.
	groupCViewer = model.Viewer{Open: true, Sees: []string{groupCProject}, AnyPrivate: true}
	groupCActor  = model.Actor{Kind: "user", ID: "alice"}
	// The items and the component the reads are keyed on.
	groupCAsk       = groupCID("a", groupCRead)
	groupCArtifact  = groupCID("b", groupCRead)
	groupCComment   = groupCID("c", groupCRead)
	groupCMessage   = groupCID("e", groupCRead)
	groupCResult    = groupCID("d", groupCRead)
	groupCComponent = fmt.Sprintf("%s/part-%d", groupCProject, groupCRead)
	// groupCFixture writes the rows and analyzes every table it wrote.
	groupCFixture = []string{
		`insert into projects (key, name, default_assignee) values ('` + groupCProject + `', 'Reference index', 'alice')`,
		fmt.Sprintf(`insert into issues (key, project_key, number, title, created_by, rank)
			select '%[1]s-' || n, '%[1]s', n, 'Reference survey ' || n, '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
		// Each document is on the issue of its own number, so attached_to's arm and a document read
		// by its issue are rare matches too.
		groupCRowsOf(`insert into artifacts (id, project_key, issue_key, slug, name, kind, created_by)
			select %[2]s, '%[1]s', '%[1]s-' || n, 'sheet-' || n, 'Sheet ' || n || '.md', 'doc', '{"kind":"user","id":"alice"}' from generate_series(1, %[3]d) n`, "b"),
		groupCRowsOf(`insert into asks (id, issue_key, author, question)
			select %[2]s, '%[1]s-1', '{"kind":"user","id":"alice"}', 'Question ' || n from generate_series(1, %[3]d) n`, "a"),
		groupCRowsOf(`insert into comments (id, issue_key, author, body, reply_to, answers, ask_id)
			select %[2]s, '%[1]s-1', '{"kind":"user","id":"alice"}', 'Remark ' || n, %[4]s, %[4]s, %[5]s from generate_series(1, %[3]d) n`, "c"),
		groupCRowsOf(`insert into messages (id, issue_key, author, body, in_reply_to)
			select %[2]s, '%[1]s-1', '{"kind":"user","id":"alice"}', 'Note ' || n, %[4]s from generate_series(1, %[3]d) n`, "e"),
		groupCRowsOf(`insert into ask_followers (ask_id, session_id) select %[2]s, 'agent-' || n from generate_series(1, %[3]d) n`, "a"),
		groupCRowsOf(`insert into comment_blocks (comment_id, block_id, node_id, type, text_sha256, excerpt, changed_revision, changed_at, position)
			select %[2]s, 'b1', 'comment/' || %[2]s || '#b1', 'paragraph', 'x', 'e', 1, now(), 0 from generate_series(1, %[3]d) n`, "c"),
		groupCRowsOf(`insert into message_blocks (message_id, block_id, node_id, type, text_sha256, excerpt, made_at, changed_at, position)
			select %[2]s, 'b1', 'message/' || %[2]s || '#b1', 'paragraph', 'x', 'e', now(), now(), 0 from generate_series(1, %[3]d) n`, "e"),
		groupCRowsOf(`insert into ask_blocks (ask_id, block_id, node_id, type, text_sha256, excerpt, changed_revision, changed_at, position)
			select %[2]s, 'b1', 'ask/' || %[2]s || '#b1', 'paragraph', 'x', 'e', 1, now(), 0 from generate_series(1, %[3]d) n`, "a"),
		groupCRowsOf(`insert into comment_block_refs (comment_id, block_id, from_node, kind, to_kind, to_id)
			select %[2]s, 'b1', 'comment/' || %[2]s || '#b1', 'mentions', 'comment', %[7]s from generate_series(1, %[3]d) n`, "c"),
		groupCRowsOf(`insert into message_block_refs (message_id, block_id, from_node, kind, to_kind, to_id)
			select %[2]s, 'b1', 'message/' || %[2]s || '#b1', 'mentions', 'comment', %[7]s from generate_series(1, %[3]d) n`, "e"),
		groupCRowsOf(`insert into ask_block_refs (ask_id, block_id, from_node, kind, to_kind, to_id)
			select %[2]s, 'b1', 'ask/' || %[2]s || '#b1', 'mentions', 'comment', %[7]s from generate_series(1, %[3]d) n`, "a"),
		groupCRowsOf(`insert into block_refs (artifact_id, block_id, from_node, kind, to_kind, to_id, created_version)
			select %[2]s, 'b1', '%[1]s/doc/sheet-' || n || '#b1', 'mentions', 'comment', %[6]s, 1 from generate_series(1, %[3]d) n`, "b"),
		`insert into architecture_sources (id, project_key, repo, branch, installation_id, created_by) values (7001, '` + groupCProject + `', 'org/repo', 'main', 1, '{"kind":"user","id":"alice"}')`,
		`insert into architecture_snapshots (project_key, commit, files) values ('` + groupCProject + `', 'c1', '[]')`,
		fmt.Sprintf(`insert into components (project_key, id, title, prose, snapshot_id, source_id, parent)
			select '%[1]s', 'part-' || n, 'Part ' || n, '', (select id from architecture_snapshots where project_key = '%[1]s'), 7001,
			       case when n > 1 then 'part-' || (n - 1) end
			from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
		fmt.Sprintf(`insert into component_depends (project_key, from_id, to_id) select '%[1]s', 'part-' || n, 'part-' || (n - 1) from generate_series(2, %[2]d) n`, groupCProject, groupCRows),
		`insert into issue_components (issue_key, mode) values ('` + groupCIssue + `', 'explicit')`,
		fmt.Sprintf(`insert into issue_component_members (issue_key, project_key, component_id) select '%[1]s-1', '%[1]s', 'part-' || n from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
		`analyze artifacts, asks, comments, messages, ask_followers, comment_blocks, message_blocks, ask_blocks, comment_block_refs,
			message_block_refs, ask_block_refs, block_refs, components, component_depends, issue_components, issue_component_members, refs, graph_tuples, graph_nodes`,
	}
)

// groupCRowsOf is statement, a write of groupCRows rows numbered n, with its words filled in: %[1]s
// the project, %[2]s the uuid of row n of kind, %[3]d the number of rows, %[4]s the uuid of the row
// before it of kind (null for the first), %[5]s the ask of number n, %[6]s the comment of number n
// as text, and %[7]s the shared target comment as text cycling evenly across groupCBlockLinkTargets
// targets ending at groupCRead (4 distinct items per target, including groupCRead itself).
func groupCRowsOf(statement, kind string) string {
	id := func(kind, n string) string {
		return `('00000000-0000-4000-` + kind + `000-' || lpad((` + n + `)::text, 12, '0'))::uuid`
	}
	blockLinkTarget := fmt.Sprintf(`'00000000-0000-4000-c000-' || lpad((%d + ((n - 1) %% %d))::text, 12, '0')`,
		groupCRead-groupCBlockLinkTargets+1, groupCBlockLinkTargets)
	return fmt.Sprintf(statement, groupCProject, id(kind, "n"), groupCRows,
		`case when n > 1 then `+id(kind, "n - 1")+` end`, id("a", "n"), `'00000000-0000-4000-c000-' || lpad(n::text, 12, '0')`,
		blockLinkTarget)
}

// groupCRecorded is the EXPLAIN of a read of groups C and F over groupCFixture: the statement read
// sends whose text holds holding.
func groupCRecorded(holding string, read func(ctx context.Context, q store.Queryer) error) *indexExplain {
	return &indexExplain{fixture: groupCFixture, viewer: groupCViewer, record: read, holding: holding}
}

// groupCEdges is the EXPLAIN of refs.Edges' read of the edges in direction of the node of kind
// whose id is id (readEdgeRows), the statement that reads graph_edge_links and the typed arms.
func groupCEdges(direction, kind, id string) *indexExplain {
	return groupCEdgesHolding("graph_edge_links", direction, kind, id)
}

// groupCEdgesHolding is groupCEdges for a node whose read is the statement holding holding.
func groupCEdgesHolding(holding, direction, kind, id string) *indexExplain {
	return groupCRecorded(holding, func(ctx context.Context, q store.Queryer) error {
		_, err := refs.Edges(ctx, q, groupCActor, refs.Query{Direction: direction, Kind: kind, ID: id})
		return err
	})
}

// groupCCounts is the EXPLAIN of refs.BacklinkCounts' count of the edges at the node of kind whose
// id is id.
func groupCCounts(kind, id string) *indexExplain {
	return groupCRecorded("count(*)::int", func(ctx context.Context, q store.Queryer) error {
		_, err := refs.BacklinkCounts(ctx, q, groupCActor, kind, []string{id}, nil)
		return err
	})
}

// groupCNode is the EXPLAIN of refs.Node's load of the node of kind whose id is id, the
// statement of its kind's loader, which holds holding.
func groupCNode(kind, id, holding string) *indexExplain {
	return groupCRecorded(holding, func(ctx context.Context, q store.Queryer) error {
		_, _, err := refs.Node(ctx, q, groupCActor, kind, id, false)
		return err
	})
}

// groupCShortID and groupCPrefix are the EXPLAINs of the reads of the items of kind that a short
// id of id names, within REFX-1 for an item of an issue: refs.ResolvePrefixes' batched read and
// refs.ResolvePrefix's read of one, each the statement that holds holding.
func groupCShortID(kind, id, holding string) *indexExplain {
	return groupCRecorded(holding, func(ctx context.Context, q store.Queryer) error {
		_, _, err := refs.ResolvePrefixes(ctx, q, &groupCActor, []refs.ShortID{{Kind: kind, Scope: groupCScope(kind), Prefix: id[:35]}}, text.Origins{})
		return err
	})
}

func groupCPrefix(kind, id, holding string) *indexExplain {
	return groupCRecorded(holding, func(ctx context.Context, q store.Queryer) error {
		_, err := refs.ResolvePrefix(ctx, q, groupCActor, kind, groupCScope(kind), id[:35], refs.Viewer{})
		if many := (*refs.ErrPrefixAmbiguous)(nil); errors.Is(err, pgx.ErrNoRows) || errors.As(err, &many) {
			return nil
		}
		return err
	})
}

// groupCScope is where a short id of kind is resolved: within REFX-1 for an item of an issue, and
// among every document for a document, none of which the fixture puts on an issue.
func groupCScope(kind string) refs.Scope {
	if kind == "artifact" {
		return refs.Scope{}
	}
	return refs.Scope{IssueKey: groupCIssue}
}

// groupCStatement is the EXPLAIN of statement, bound to arguments, over groupCFixture.
func groupCStatement(statement string, arguments ...any) *indexExplain {
	return &indexExplain{fixture: groupCFixture, viewer: groupCViewer, statement: statement, arguments: arguments}
}

// groupCPostMarks is postMarksStatement for the one post of kind whose id is id.
func groupCPostMarks(kind refs.ItemKind, id string) *indexExplain {
	statement, arguments, err := postMarksStatement(map[refs.ItemKind][]string{kind: {id}})
	if err != nil {
		panic(fmt.Sprintf("build the post marks statement of %s %s: %v", kind, id, err))
	}
	return groupCStatement(statement, arguments...)
}

// groupCResultFixture is groupCFixture with groupCRows recorded results, each of the check of the
// document and the issue of its own number, so a read of one result by its id is a rare match. A
// result read's EXPLAIN analyzes check_results after it (explainUnderRequestRole).
var groupCResultFixture = append(slices.Clone(groupCFixture),
	groupCRowsOf(`insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, actor)
		select %[2]s, '%[1]s-' || n, '%[1]s-' || n, ('00000000-0000-4000-b000-' || lpad(n::text, 12, '0'))::uuid, 'k1', 1,
			'x', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}' from generate_series(1, %[3]d) n`, "d"))

// groupCResultNode is the EXPLAIN of refs.Node's load of the recorded result groupCResult, opted
// in to result nodes (refs.WithResultNodes) as every read that answers one is, over
// groupCResultFixture: the result loader's statement.
var groupCResultNode = &indexExplain{fixture: groupCResultFixture, viewer: groupCViewer, holding: "from check_results r",
	record: func(ctx context.Context, q store.Queryer) error {
		_, _, err := refs.Node(refs.WithResultNodes(ctx), q, groupCActor, refs.ResultNodeKind, groupCResult, false)
		return err
	}}

// groupCResultIssue is the EXPLAIN of the issue a recorded result stands under (refs.StandingIssueSQL
// of groupCResult), whose walk ends at the result at once and reads its check's issue through the
// result arm of issueOfSQL, over groupCResultFixture.
var groupCResultIssue = &indexExplain{fixture: groupCResultFixture, viewer: groupCViewer,
	statement: "select " + refs.StandingIssueSQL(`'`+refs.ResultNodeKind+`'`, "$1::text"), arguments: []any{groupCResult}}

// The EXPLAINs of groups C and F, each shared by every index its read keeps. refs.Edges is read at
// an item's uuid (a comment, an ask, a message, a document), at a component and at a text end, an
// issue, whose key edgesAt compares as text with each arm's text end.
var (
	groupCInComment    = groupCEdges("in", "comment", groupCComment)
	groupCOutComment   = groupCEdges("out", "comment", groupCComment)
	groupCInAsk        = groupCEdges("in", "ask", groupCAsk)
	groupCOutAsk       = groupCEdges("out", "ask", groupCAsk)
	groupCInMessage    = groupCEdges("in", "message", groupCMessage)
	groupCOutMessage   = groupCEdges("out", "message", groupCMessage)
	groupCOutArtifact  = groupCEdges("out", "artifact", groupCArtifact)
	groupCInComponent  = groupCEdges("in", "component", groupCComponent)
	groupCOutComponent = groupCEdges("out", "component", groupCComponent)
	// An issue has no typed arm keyed at its end, so edgesAt reads graph_edges itself there.
	groupCInIssue      = groupCEdgesHolding("from graph_edges g", "in", "issue", groupCTextEnd)
	groupCCountComment = groupCCounts("comment", groupCComment)
	groupCCountAsk     = groupCCounts("ask", groupCAsk)
	groupCCountMessage = groupCCounts("message", groupCMessage)
	groupCCountPart    = groupCCounts("component", groupCComponent)
	groupCOutgoing     = groupCRecorded("document_ref", func(ctx context.Context, q store.Queryer) error {
		_, err := refs.Outgoing(ctx, q, groupCActor, groupCArtifact)
		return err
	})
	// groupCTextEnd is the issue the text-end read is keyed on, one of groupCRows.
	groupCTextEnd = fmt.Sprintf("%s-%d", groupCProject, groupCRead)
	// groupCAskEditRows writes an ask.edited event of each fixture ask, which refs.loadAskNodes'
	// edit lookup reads through events_ask_payload_id.
	groupCAskEditRows = fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
		select '%[1]s', n, 'ask.edited', '{"kind":"user","id":"alice"}',
		       jsonb_build_object('id', '00000000-0000-4000-a000-' || lpad(n::text, 12, '0'), 'edited_by', jsonb_build_object('kind', 'user', 'id', 'alice')), false
		from generate_series(1, %[2]d) n`, groupCIssue, groupCRows)
	// groupCPersonFixture is groupCFixture with an authored_by tuple of each fixture comment into
	// the person of its own number, so a person's page (personNodesQuery) reads one comment among
	// groupCRows by its id.
	groupCPersonFixture = append(slices.Clone(groupCFixture[:len(groupCFixture)-1]),
		groupCRowsOf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'comment', %[2]s::text, 'authored_by', 'person', 'user-' || n, now(), '{}'::jsonb, 0 from generate_series(1, %[3]d) n`, "c"),
		groupCFixture[len(groupCFixture)-1])
)

// groupCRestrictedViewer is groupCViewer's counterpart for a limited member, a restricted
// reader that is not open: no policy takes its fast path either, and each reads a project's rows
// only for a project it sees.
var groupCRestrictedViewer = model.Viewer{Person: "alice", Restricted: true, Sees: []string{groupCProject}, AnyPrivate: true}

const (
	// groupCIssueBulkNodes is the number of project-visible comment block nodes
	// groupCIssueLinksFixture adds past the fixture posts', and groupCIssueHiddenNodes the number
	// of hidden ones (visibility author, made by another person), which no link names: so
	// graph_nodes_hidden, which holds the hidden ones alone, is far smaller than graph_nodes'
	// primary key, and a read of it keyed by kind alone reads them all.
	groupCIssueBulkNodes   = 20000
	groupCIssueHiddenNodes = 3000
	// groupCHushedComment is the comment of groupCIssueLinksFixture's private project that cites
	// groupCTextEnd, which a viewer that does not see that project reads no link of.
	groupCHushedComment = "00000000-0000-4000-c000-000000009001"
)

// groupCIssueLinkTarget is the issue the n-th item of groupCIssueLinksFixture links to:
// groupCBlockLinkTargets issues ending at groupCTextEnd, four items for each, as the post block
// links of groupCFixture target comments. It holds no percent sign, so a statement that holds it
// is still a format string (groupCRowsOf).
var groupCIssueLinkTarget = fmt.Sprintf(`'%s-' || (%d + mod(n - 1, %d))`, groupCProject, groupCRead-groupCBlockLinkTargets+1, groupCBlockLinkTargets)

// groupCIssueLinksFixture is groupCFixture with groupCRows links of each kind of block link the
// issue count's arms read (refs/issue_backlink_counts.go), every fixture post and document citing
// an issue (groupCIssueLinkTarget) from block b1 and by a mention of its own in refs, which that
// block holds. Four other item mentions are not held, so the held-mention arm also evaluates its
// final source visibility test. Each comment's block has its node: every 100th is its author's
// alone. Unlinked nodes stand beside them, and private project HUSH holds a comment that cites
// groupCTextEnd too. The tables the arms read are analyzed.
var groupCIssueLinksFixture = append(slices.Clone(groupCFixture[:len(groupCFixture)-1]),
	groupCRowsOf(`insert into comment_block_refs (comment_id, block_id, from_node, kind, to_kind, to_id)
		select %[2]s, 'b1', 'comment/' || %[2]s || '#b1', 'mentions', 'issue', `+groupCIssueLinkTarget+` from generate_series(1, %[3]d) n`, "c"),
	groupCRowsOf(`insert into message_block_refs (message_id, block_id, from_node, kind, to_kind, to_id)
		select %[2]s, 'b1', 'message/' || %[2]s || '#b1', 'mentions', 'issue', `+groupCIssueLinkTarget+` from generate_series(1, %[3]d) n`, "e"),
	groupCRowsOf(`insert into ask_block_refs (ask_id, block_id, from_node, kind, to_kind, to_id)
		select %[2]s, 'b1', 'ask/' || %[2]s || '#b1', 'mentions', 'issue', `+groupCIssueLinkTarget+` from generate_series(1, %[3]d) n`, "a"),
	groupCRowsOf(`insert into block_refs (artifact_id, block_id, from_node, kind, to_kind, to_id, created_version)
		select %[2]s, 'b1', '%[1]s/doc/sheet-' || n || '#b1', 'mentions', 'issue', `+groupCIssueLinkTarget+`, 1 from generate_series(1, %[3]d) n`, "b"),
	fmt.Sprintf(`insert into refs (from_kind, from_id, to_kind, to_id, kind)
		select item.kind, '00000000-0000-4000-' || item.prefix || '000-' || lpad(n::text, 12, '0'), 'issue', %s, 'mentions'
		from (values ('comment', 'c'), ('ask', 'a'), ('message', 'e'), ('artifact', 'b')) item (kind, prefix), generate_series(1, %d) n`,
		groupCIssueLinkTarget, groupCRows),
	fmt.Sprintf(`insert into refs (from_kind, from_id, to_kind, to_id, kind)
		select item.kind, '00000000-0000-4000-' || item.prefix || '000-' || lpad('%d', 12, '0'), 'issue', '%s', 'mentions'
		from (values ('comment', 'c'), ('ask', 'a'), ('message', 'e'), ('artifact', 'b')) item (kind, prefix)`,
		groupCRead-1, groupCTextEnd),
	groupCRowsOf(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'comment_block', 'comment/' || %[2]s || '#b1', 'paragraph', case when n %% 100 = 0 then 'author' else 'project' end, 'live', now(),
		       case when n %% 1000 = 0 then '{"kind":"user","id":"alice"}'::jsonb else '{"kind":"user","id":"bob"}'::jsonb end, 0
		from generate_series(1, %[3]d) n`, "c"),
	fmt.Sprintf(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'comment_block', 'comment/%[1]s#bulk-' || n, 'paragraph', 'project', 'live', now(), '{}'::jsonb, 0 from generate_series(1, %[2]d) n
		union all
		select 'comment_block', 'comment/%[1]s#unrelated-' || n, 'paragraph', 'author', 'live', now(), '{"kind":"user","id":"bob"}'::jsonb, 0 from generate_series(1, %[3]d) n`,
		groupCComment, groupCIssueBulkNodes, groupCIssueHiddenNodes),
	`insert into projects (key, name, default_assignee, visibility) values ('HUSH', 'Hushed', 'alice', 'private')`,
	`insert into issues (key, project_key, number, title, created_by, rank) values ('HUSH-1', 'HUSH', 1, 'Hushed survey', '{"kind":"user","id":"alice"}', 'U')`,
	fmt.Sprintf(`insert into comments (id, issue_key, author, body) values ('%s', 'HUSH-1', '{"kind":"user","id":"alice"}', 'Hushed remark')`, groupCHushedComment),
	fmt.Sprintf(`insert into comment_blocks (comment_id, block_id, node_id, type, text_sha256, excerpt, changed_revision, changed_at, position)
		values ('%[1]s', 'b1', 'comment/%[1]s#b1', 'paragraph', 'x', 'e', 1, now(), 0)`, groupCHushedComment),
	fmt.Sprintf(`insert into comment_block_refs (comment_id, block_id, from_node, kind, to_kind, to_id)
		values ('%[1]s', 'b1', 'comment/%[1]s#b1', 'mentions', 'issue', '%[2]s')`, groupCHushedComment, groupCTextEnd),
	fmt.Sprintf(`insert into refs (from_kind, from_id, to_kind, to_id, kind)
		values ('comment', '%s', 'issue', '%s', 'mentions')`, groupCHushedComment, groupCTextEnd),
	groupCFixture[len(groupCFixture)-1])

// groupCIssueCounts is groupCCounts of the issue groupCTextEnd, over groupCIssueLinksFixture,
// read as viewer: the count whose two arms only an issue has (refs/issue_backlink_counts.go)
// are the reads of the groups C readers named by groupCIssueArmReaders, which none of
// groupCFixture's counts selects, since its links target comments, asks, messages and components.
func groupCIssueCounts(viewer model.Viewer) *indexExplain {
	counts := groupCCounts("issue", groupCTextEnd)
	counts.fixture, counts.viewer = groupCIssueLinksFixture, viewer
	return counts
}

// groupCCountIssue and groupCCountIssueRestricted are groupCIssueCounts under an open viewer and
// under a restricted member's.
var groupCCountIssue = groupCIssueCounts(groupCViewer)
var groupCCountIssueRestricted = groupCIssueCounts(groupCRestrictedViewer)

// groupCIssueArmReaders are the reads of index that one CTE of the issue count (groupCCountIssue,
// the statement of refs/issue_backlink_counts.go) makes, as a reader of the index at at: each
// under an open viewer and under a restricted member's, and each judged in its own CTE
// (judgedIn), so that another arm of the statement that reads the same index cannot answer for it.
// keptBy is the typed index that serves the read in place of the inventory's (indexReader), or
// empty where the read keeps the inventory's index itself.
func groupCIssueArmReaders(at, keptBy, cte string) []indexReader {
	var readers []indexReader
	for _, viewer := range []struct {
		who     string
		explain *indexExplain
	}{
		{"an open viewer", groupCCountIssue},
		{"a restricted member", groupCCountIssueRestricted},
	} {
		readers = append(readers, indexReader{at: at + " (" + cte + ", read by " + viewer.who + ")", form: indexFormLeakproof, keptBy: keptBy,
			explain: judgedIn(viewer.explain, cte, "")})
	}
	return readers
}

// groupCLinkReaders are the reads that keep an index of block links keyed on to_kind and to_id
// first: graph_edge_links' arm over its table, keyed by those two columns, which a text filter
// reaches as a leakproof texteq, at an item's uuid and graph_edges' arm over it at a text end, and
// the count's mention arm over it. keptBy is the typed index that serves those
// reads in place of the table's index, whose first two columns it shares and whose item column it
// holds as the uuid itself, so the planner takes it; it is empty for block_refs, which keeps one
// index of targets.
func groupCLinkReaders(table, keptBy string) []indexReader {
	return []indexReader{
		{at: "graph_edge_links' arm over " + table + ", read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: keptBy, explain: groupCInComment},
		{at: "graph_edges' arm over " + table + " at a text end, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: keptBy, explain: groupCInIssue},
		{at: "refs/backlink_counts.go mentionBacklinkArms, its arm over " + table, form: indexFormLeakproof, keptBy: keptBy, explain: groupCCountComment},
	}
}

// withReaders is readers followed by more.
func withReaders(readers []indexReader, more ...indexReader) []indexReader {
	return append(slices.Clone(readers), more...)
}

// withLookup is explain, a read of F2 that finds its rows through the owner-run lookup function,
// bound to arguments in the plan of that function's body.
func withLookup(explain *indexExplain, function string, arguments ...any) *indexExplain {
	lookup := *explain
	lookup.candidates, lookup.candidateArguments = function, arguments
	return &lookup
}

// judgedIn is explain with the part of its plan that requireIndexKept searches narrowed to the
// subtree of the subplan within and past the subtree of the subplan outside (indexExplain).
func judgedIn(explain *indexExplain, within, outside string) *indexExplain {
	judged := *explain
	judged.within, judged.outside = within, outside
	return &judged
}

// The fixture of groups D and E: groupCFixture's rows, and the rows a lookup of those groups reads
// by a key of one of them: each fixture ask's, comment's, message's and document's events, a
// follower of each ask and a move into backlog of each issue, groupCRows asks sessions wrote, as
// many replies on an ask by a person and messages a person sent to a session, and an anchor on a
// block of each document by the ask and the comment of its number. Each key a read is bound to -
// an item, a session or a person of groupCRead's number - is a rare match among groupCRows.
var (
	groupDSession = fmt.Sprintf("agent-%d", groupCRead)
	groupDPerson  = fmt.Sprintf("user-%d", groupCRead)
	// groupDDocument is the address of the document of groupCRead's number: its issue and its
	// slug, as artifacts' ref_key writes it.
	groupDDocument = fmt.Sprintf("%[1]s-%[2]d/sheet-%[2]d", groupCProject, groupCRead)
	groupDFixture  = append(slices.Clone(groupCFixture[:len(groupCFixture)-1]),
		groupCAskEditRows,
		groupCRowsOf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-1', 10000 + n, 'ask.opened', jsonb_build_object('kind', 'session', 'id', 'agent-' || n),
			       jsonb_build_object('id', %[2]s::text), false
			from generate_series(1, %[3]d) n`, "a"),
		groupCRowsOf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-1', 20000 + n, 'ask.answered', jsonb_build_object('kind', 'user', 'id', 'user-' || n),
			       jsonb_build_object('id', %[2]s::text, 'answer', jsonb_build_object('text', 'Yes', 'user', 'user-' || n, 'at', now())), false
			from generate_series(1, %[3]d) n`, "a"),
		groupCRowsOf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-1', 30000 + n, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', %[2]s::text), false
			from generate_series(1, %[3]d) n`, "c"),
		groupCRowsOf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-1', 40000 + n, 'message.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', %[2]s::text), false
			from generate_series(1, %[3]d) n`, "e"),
		// An edit of each comment, so that events_post_text_changes, which reads the rewrites of
		// every post by id, holds groupCRows of them, as production's does, and a comment's
		// rewrite read by its id is a rare match of events_comment_state.
		groupCRowsOf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-1', 70000 + n, 'comment.edited', '{"kind":"user","id":"alice"}', jsonb_build_object('id', %[2]s::text), false
			from generate_series(1, %[3]d) n`, "c"),
		groupCRowsOf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-1', 50000 + n, 'ask.follower_added', '{"kind":"user","id":"alice"}',
			       jsonb_build_object('ask_id', %[2]s::text, 'session_id', 'agent-' || n), false
			from generate_series(1, %[3]d) n`, "a"),
		groupCRowsOf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-' || n, 60001, 'artifact.renamed', '{"kind":"user","id":"alice"}',
			       jsonb_build_object('artifact', jsonb_build_object('id', %[2]s::text), 'previous_name', 'Old ' || n), false
			from generate_series(1, %[3]d) n`, "b"),
		fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-' || n, 60002, 'issue.updated', '{"kind":"user","id":"alice"}', '{"changed":["status"],"status":"backlog"}', false
			from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
		groupCRowsOf(`insert into asks (id, issue_key, author, question)
			select %[2]s, '%[1]s-1', jsonb_build_object('kind', 'session', 'id', 'agent-' || n), 'Session question ' || n
			from generate_series(1, %[3]d) n`, "d"),
		groupCRowsOf(`insert into comments (id, issue_key, author, body, ask_id)
			select %[2]s, '%[1]s-1', jsonb_build_object('kind', 'user', 'id', 'user-' || n), 'Reply ' || n, %[5]s
			from generate_series(1, %[3]d) n`, "f"),
		groupCRowsOf(`insert into messages (id, author, body, target)
			select %[2]s, jsonb_build_object('kind', 'user', 'id', 'user-' || n), 'Hello ' || n, 'session:agent-' || n
			from generate_series(1, %[3]d) n`, "9"),
		`update comments set anchor = jsonb_build_object('artifact_id', '00000000-0000-4000-b000-' || right(id::text, 12), 'block_id', 'b1')
			where id::text like '00000000-0000-4000-c000-%'`,
		`update asks set anchor = jsonb_build_object('artifact_id', '00000000-0000-4000-b000-' || right(id::text, 12), 'block_id', 'b1')
			where id::text like '00000000-0000-4000-a000-%'`,
		`analyze artifacts, asks, comments, messages, ask_followers, issues, events`)
)

// groupDStatement is the EXPLAIN of statement, bound to arguments, over groupDFixture, and
// groupDAtCut that of statement as the store sends it at groupACut.
func groupDStatement(statement string, arguments ...any) *indexExplain {
	return &indexExplain{fixture: groupDFixture, viewer: groupCViewer, statement: statement, arguments: arguments}
}

func groupDAtCut(statement string, arguments ...any) *indexExplain {
	return groupDStatement(inventoryAtCut(statement, groupACut), arguments...)
}

func groupDDeletionRead(column string) *indexExplain {
	explain := groupDAtCut(`select d.artifact_id, d.`+column+` from artifact_deletions d where d.artifact_id = $1::uuid`, groupCArtifact)
	explain.fixture = append(slices.Clone(groupDFixture),
		groupCRowsOf(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			select %[2]s, now(), '{"kind":"user","id":"alice"}', 1 from generate_series(1, %[3]d) n`, "b"),
		groupCRowsOf(`insert into events (issue_key, seq, type, actor, payload, created_at, notify)
			select '%[1]s-' || n, 61001, 'artifact.removed', '{"kind":"user","id":"alice"}',
				jsonb_build_object('artifact', jsonb_build_object('id', %[2]s::text)), '2001-01-01', false
			from generate_series(1, %[3]d) n`, "b"),
		groupCRowsOf(`insert into events (issue_key, seq, type, actor, payload, created_at, notify)
			select '%[1]s-' || n, 61002, 'artifact.restored', '{"kind":"user","id":"alice"}',
				jsonb_build_object('artifact', jsonb_build_object('id', %[2]s::text)), '2002-01-01', false
			from generate_series(1, %[3]d) n`, "b"),
		`analyze artifact_deletions, events`)
	return explain
}

// groupDOwnWords is the EXPLAIN of a read of F3 over groupDFixture: statement bound to arguments,
// whose candidate function candidates the read binds to candidateArguments.
func groupDOwnWords(statement string, arguments []any, candidates string, candidateArguments ...any) *indexExplain {
	explain := groupDStatement(statement, arguments...)
	explain.candidates, explain.candidateArguments = candidates, candidateArguments
	return explain
}

// groupDReceipts is how many message deliveries each fixture session reports in
// groupDFailedReceiptsFixture: the first failed, each other sent.
const groupDReceipts = 6

// groupDFailedReceiptsFixture is groupDFixture's rows and the message deliveries each fixture
// session reported on REFX-1: groupDReceipts message.delivery events that the session of its
// number wrote, the first with the state failed. So the failed deliveries of groupDSession are a
// rare match among those of groupCRows sessions. events_session_actor_created_at_idx keys every
// event a session wrote as events_session_failed_message_deliveries keys its failed deliveries,
// and holds several times the entries for each session.
var groupDFailedReceiptsFixture = append(slices.Clone(groupDFixture[:len(groupDFixture)-1]),
	fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
		select '%[1]s', 100000 + (n - 1) * %[3]d + s, 'message.delivery', jsonb_build_object('kind', 'session', 'id', 'agent-' || n),
		       jsonb_build_object('message_id', '00000000-0000-4000-e000-' || lpad(n::text, 12, '0'), 'attempt', s, 'delivery', 'steer',
		                          'session_id', 'agent-' || n, 'state', case when s = 1 then 'failed' else 'sent' end), false
		from generate_series(1, %[2]d) n cross join generate_series(1, %[3]d) s`, groupCIssue, groupCRows, groupDReceipts),
	groupDFixture[len(groupDFixture)-1])

// groupDFailedReceipts is the EXPLAIN of a read of a session's failed deliveries (F3) over
// groupDFailedReceiptsFixture: statement bound to arguments, the session, the window's start and,
// at a cut, the cut. The read binds its candidate function candidates to the same values, the
// window's start an hour earlier.
func groupDFailedReceipts(statement, candidates string, arguments ...any) *indexExplain {
	candidateArguments := slices.Clone(arguments)
	candidateArguments[1] = arguments[1].(time.Time).Add(-time.Hour)
	return &indexExplain{fixture: groupDFailedReceiptsFixture, viewer: groupCViewer, statement: statement, arguments: arguments,
		candidates: candidates, candidateArguments: candidateArguments}
}

// groupDAskList is the EXPLAIN of GET /api/v2/asks' count of the open asks of groupDSession.
func groupDAskList() *indexExplain {
	read := askV2Read{}
	read.where(askStateCondition("open", true))
	read.where(askAuthorSessionCondition(read.argument(groupDSession)))
	return groupDStatement(askListCountStatement(read), read.arguments...)
}

// The candidate reads of an issue at groupACut (api's issueCandidateChildren and
// issueBlocksStatementAtCut, through asof.IssuesNamingParent and asof.IssuesNamingBlocker):
// groupDFixture's rows and an issue.updated of each fixture issue but the first that names the
// issue of the number before it as its parent and in its blocked_by, so groupDIssueNamed, the issue
// of groupCRead's number, is named by one event among groupCRows.
var (
	groupDIssueNamed         = fmt.Sprintf("%s-%d", groupCProject, groupCRead)
	groupDIssueNamingFixture = append(slices.Clone(groupDFixture[:len(groupDFixture)-1]),
		fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-' || n, 60003, 'issue.updated', '{"kind":"user","id":"alice"}',
			       jsonb_build_object('parent', '%[1]s-' || (n - 1), 'blocked_by', jsonb_build_array('%[1]s-' || (n - 1))), false
			from generate_series(2, %[2]d) n`, groupCProject, groupCRows),
		groupDFixture[len(groupDFixture)-1])
)

// groupDCandidatesAtCut is the EXPLAIN of statement, an issue's read at a cut (its key $1, the cut
// $2, issueCutParameter), as the store sends it at groupACut for groupDIssueNamed, over
// groupDIssueNamingFixture, whose candidate function candidates the read binds to the same two.
func groupDCandidatesAtCut(statement, candidates string) *indexExplain {
	return &indexExplain{fixture: groupDIssueNamingFixture, viewer: groupCViewer,
		statement: inventoryAtCut(statement, groupACut), arguments: []any{groupDIssueNamed, groupACut},
		candidates: candidates, candidateArguments: []any{groupDIssueNamed, groupACut}}
}

// The reads of the asof shadows at groupACut, each of the fixture's rows of one table: the
// statements of asof's TestTheShadowsUseTheirIndexes.
const (
	groupDAsksRead      = `select a.id, a.state, a.handed_back_reply_id from asks a where a.issue_key = $1 order by a.created_at, a.id`
	groupDFollowersRead = `select f.session_id, f.since from ask_followers f where f.ask_id = $1::uuid`
	groupDCommentsRead  = `select c.id, c.body, c.resolved from comments c where c.issue_key = $1 order by c.created_at`
	groupDMessagesRead  = `select m.id, m.body, m.edited_at from messages m where m.issue_key = $1 order by m.created_at`
	groupDDocumentsRead = `select a.id, a.name from artifacts a where a.issue_key = $1 order by a.slug`
)

// The reads at groupACut through their own owner lookups: the state events of each visible ask
// (asof.AskEventsAtCut), and the comment arm's creation and unchanged tests over a visible
// comment's present row (asof.CommentCreatedAndUnchanged).
var (
	groupDCutLiteral       = asof.CutAt(groupACut).Literal()
	groupDAskEventsRead    = `select e.id, e.type from ` + asof.AskEventsAtCut("$1::text[]", groupDCutLiteral)
	groupDCommentUnchanged = `select s.created, s.unchanged from public.comments c
		cross join lateral (` + asof.CommentCreatedAndUnchanged("c", groupDCutLiteral) + `) s where c.id = $1::uuid`
)

// The EXPLAINs of groups D and E shared by more than one index: refs.Edges into the document
// groupDDocument, which reads graph_edges itself at a document's end, and refs.BacklinkCounts'
// count of its edges.
var (
	groupDInDocument    = &indexExplain{fixture: groupDFixture, viewer: groupCViewer, holding: "from graph_edges g", record: groupCEdgesHolding("from graph_edges g", "in", "artifact", groupDDocument).record}
	groupDCountDocument = &indexExplain{fixture: groupDFixture, viewer: groupCViewer, holding: "count(*)::int", record: groupCCounts("artifact", groupDDocument).record}
	groupDBlockAnchors  = withLookup(groupDStatement(blockReferencesQuery, groupCArtifact), "dispatch_document_block_anchors", groupCArtifact)

	// groupDHistoryFilters is every filter of a person's history at once (historyFilters.where):
	// the project and the root issue of the fixture, the person's own writes, and from the start of
	// the century through groupACut.
	groupDHistorySince   = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)
	groupDHistoryFilters = historyFilters{projects: []string{groupCProject}, root: groupCIssue, token: "no", since: &groupDHistorySince, until: &groupACut}
)

// groupDMyAnswers is the EXPLAIN of readMyAnswers' read of groupDPerson's first page under filters
// (myAnswersStatement), whose candidate function candidates the read binds to the person.
func groupDMyAnswers(filters historyFilters, candidates string) *indexExplain {
	statement, arguments := myAnswersStatement(groupDPerson, myAnswersDefaultLimit, 0, filters)
	return groupDOwnWords(statement, arguments, candidates, groupDPerson)
}

// groupDSessionsPerIssue is how many sessions write on each issue of groupDSessionWritesFixture,
// and so on how many issues each of its sessions writes.
const groupDSessionsPerIssue = 10

// The count of a session's writes on an issue since its newest event by a person
// (sessionWritesSinceHumanQuery, computeWriteAdvice), through its lookup (F2): groupCFixture's
// project and issues, a person's comment first on each issue and, after it, six writes on it of
// each of groupDSessionsPerIssue sessions, the session of the issue's own number and the ones
// after it, of the three types the count names: groupCRows times 1 + 6*groupDSessionsPerIssue
// events, 122,000, many sessions' writes on many issues. So groupDSession's writes on
// groupCTextEnd are six entries of events_issue_session_writes, and the person's comment on it one
// entry of events_issue_person_events among groupCRows.
//
// The number of events moves the walk's plan; the writes of one session do not. Every index of
// events on actor->>'id' is partial, the planner takes no statistics of an expression from a
// partial index (examine_variable in PostgreSQL's selfuncs.c), and no statistics object names the
// expression, so the planner prices actor->>'id' = $2, and actor->>'kind' = 'session', the
// predicate of events_session_actor_created_at_idx, at the default equality selectivity, 1/200
// each, whatever the fixture writes for the session. It takes that index to hold one 40,000th of
// the table's events under the session, three here, and charges heap pages for them, about 16 in
// all, against one entry of events_issue_session_writes under the issue and the session, its floor
// of one index page and one heap page, about 8.4. With 41,600 events both were priced at that
// floor, within a fraction of a unit of each other, and the lookup's plan took either.
var (
	groupDSessionWritesFixture = append(slices.Clone(groupCFixture[:2]),
		fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-' || n, 1, 'comment.created', '{"kind":"user","id":"alice"}', '{}', false
			from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
		fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select '%[1]s-' || n, 1 + w, (array['message.created', 'comment.created', 'ask.opened'])[1 + (w / %[3]d) %% 3],
			       jsonb_build_object('kind', 'session', 'id', 'agent-' || (1 + (n + w %% %[3]d - 1) %% %[2]d)), '{}', false
			from generate_series(1, %[2]d) n cross join generate_series(1, %[4]d) w`, groupCProject, groupCRows, groupDSessionsPerIssue, 6*groupDSessionsPerIssue),
		`analyze projects, issues, events`)
	// groupDSessionWrites is the EXPLAIN of the count of groupDSession's writes on groupCTextEnd,
	// over groupDSessionWritesFixture, whose lookup the count binds to the same two.
	groupDSessionWrites = withLookup(&indexExplain{fixture: groupDSessionWritesFixture, viewer: groupCViewer,
		statement: sessionWritesSinceHumanQuery, arguments: []any{groupCTextEnd, groupDSession}},
		sessionWritesSinceHumanLookup, groupCTextEnd, groupDSession)
	// groupDSessionWritesRead is the count as a reader of both indexes its lookup walks.
	groupDSessionWritesRead = indexReader{at: "api/write_advice.go var sessionWritesSinceHumanQuery (computeWriteAdvice), through dispatch_session_writes_since_person",
		form: indexFormOwnerLookup, explain: groupDSessionWrites}
)

// sessionWritesKeyedBy are the two indexes the count's lookup walks, each with the key columns its
// Index Cond must name: events_issue_person_events by the issue, and events_issue_session_writes
// by the issue and the session, whose key is the actor's id (actor->>'id').
var sessionWritesKeyedBy = map[string][]string{
	"events_issue_person_events":  {"issue_key"},
	"events_issue_session_writes": {"issue_key", "actor"},
}

// Docs uses these production statements on joined request transactions. The fixture gives each
// anchor a different document, so losing its expression index means reading the whole table.
var docsAnchorFixture = append(slices.Clone(groupCFixture),
	groupCRowsOf(`update asks set anchor = jsonb_build_object('artifact_id', ('00000000-0000-4000-b000-' || lpad(n::text, 12, '0')), 'mark_id', 'm', 'version', 1, 'quote', 'row')
		from generate_series(1, %[3]d) n where id = %[2]s`, "a"),
	groupCRowsOf(`update comments set anchor = jsonb_build_object('artifact_id', ('00000000-0000-4000-b000-' || lpad(n::text, 12, '0')), 'mark_id', 'm', 'version', 1, 'quote', 'row')
		from generate_series(1, %[3]d) n where id = %[2]s`, "c"),
	`analyze asks, comments`)

func docsAnchorReaders(table string) []indexReader {
	function, index := "dispatch_document_anchor_target_asks", "asks_anchor_artifact_id"
	validation, refresh := docs.TableAskAnchorsStatement, docs.OpenAnchoredAsksStatement
	if table == "comments" {
		function, index = "dispatch_document_anchored_comments", "comments_anchor_artifact"
		validation, refresh = docs.TableCommentAnchorsStatement, docs.OpenAnchoredCommentsStatement
	}
	var readers []indexReader
	for _, read := range []struct{ at, statement string }{
		{"docs/mutation.go checkTableAnchorRows " + table, validation},
		{"docs/edits.go rejectUnindexedTableMarks " + table, docs.TableAnchorRecordsStatement},
		{"docs/edits.go rejectLiveTableAnchors " + table, docs.ActiveTableAnchorsStatement},
		{"docs/anchor_refresh.go openAnchoredMarks " + table, refresh},
	} {
		arguments := []any{groupCArtifact}
		if strings.Contains(read.statement, "$2") {
			arguments = append(arguments, []string{"m"})
		}
		readers = append(readers, indexReader{at: read.at, form: indexFormOwnerLookup,
			explain: &indexExplain{fixture: docsAnchorFixture, viewer: groupCViewer,
				statement: read.statement, arguments: arguments,
				candidates: function, candidateArguments: []any{groupCArtifact},
				keyedBy: map[string][]string{index: {"anchor"}},
				rereads: []planRead{{what: read.at, relation: table, alias: table}}}})
	}
	// The sweep runs only on the system store, but shares the same lookup and exact-answer tests.
	return append(readers, indexReader{at: "docs/marks.go recordedMarkRefs " + table, form: indexFormSystem})
}

// Record the production approval read, including its queued-restoration path, without exposing a
// second SQL getter. A same-version move runs that path but queues no approval rewrite.
func docsApprovalRead(restored bool) *indexExplain {
	explain := &indexExplain{viewer: groupAViewer, holding: "order by a.created_at desc, a.id desc",
		fixture: groupAFixture(append(slices.Clone(groupADocumentRows), groupAApprovalAskRows,
			groupAPendingListMoved("asks_open_approval_documents"))...),
		candidates: "dispatch_open_approval_asks", candidateArguments: []any{[]string{groupADocument}},
		keyedBy: map[string][]string{"asks_open_approval_documents": {"jsonb_path_query_array"}},
		rereads: []planRead{{what: "docs' approval candidate re-read", relation: "asks", alias: "a"}}}
	if restored {
		explain.fixture = append(slices.Clone(explain.fixture),
			`insert into asks (id, artifact_id, author, question, kind, approval, state, resolution, created_at)
			 select '`+groupCAsk+`', artifact_id, author, question, kind, approval, 'resolved',
			        '{"kind":"withdrawn","reason":"closed","actor":{"kind":"user","id":"alice"},"at":"2026-01-01T00:00:00Z"}',
			        created_at + interval '1 hour' from asks where artifact_id = '`+groupADocument+`'`)
	}
	explain.record = func(ctx context.Context, q store.Queryer) error {
		tx := q.(pgx.Tx)
		if !restored {
			_, err := docs.OpenApprovalAskForDocuments(ctx, tx, []string{groupADocument})
			return err
		}
		ctx, _ = new(docs.Service).Join(ctx, tx)
		if err := docs.WriteRestoredAsks(ctx, tx, []model.Ask{{ID: groupCAsk}}, groupCActor, groupACut, make([]graphstore.Uncaused, 1)); err != nil {
			return err
		}
		return docs.MoveApprovalAsk(ctx, tx, nil, groupADocument, model.Version{Number: 1}, "", groupCActor, false, text.Origins{})
	}
	return explain
}

// indexDisposition is the reviewed map of every index the catalog of a freshly migrated database
// holds on a table of the classes P to R-repo (store.RowSecurityClasses) whose key expressions,
// predicate or operator-class operators call a function with proleakproof false, read from the
// catalog (TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole lists it), by its
// group (A to H, H holding every index no other group names).
var indexDisposition = map[string]indexUse{
	// A: text search, jsonb and array GIN, read by owner candidates under the viewer rule. The
	// related-item check's probe of unknown words reads every kind's index, as its keyword stage
	// does through search's own keyword arms, so both are readers of each; the duplicate picker
	// reads the issues' and the documents' (relatedTermsSQL, which the tests-first map named here,
	// reads issues by key and tests no vector).
	"issues_search": {group: "A", readers: withReaders(
		keywordCandidateReaders("dispatch_issue_matches", groupAFixture(groupAIssueRows(groupARows))),
		indexReader{at: "api/duplicates.go var duplicateScoreQuery", form: indexFormOwnerCandidates,
			explain: groupAExplain(groupAFixture(groupAIssueRows(groupARows)), duplicateScoreQuery, groupADuplicateArguments, "dispatch_issue_matches", groupAProject)},
	)},
	"comments_search": {group: "A", readers: keywordCandidateReaders("dispatch_comment_matches",
		groupAFixture(groupAIssueRows(1), groupAPostRows("comments", "body"), groupAPendingListMoved("comments_search")))},
	"asks_search": {group: "A", readers: keywordCandidateReaders("dispatch_ask_matches",
		groupAFixture(groupAIssueRows(1), groupAPostRows("asks", "question"), groupAPendingListMoved("asks_search")))},
	"messages_search": {group: "A", readers: keywordCandidateReaders("dispatch_issue_message_matches",
		groupAFixture(groupAIssueRows(1), groupAPostRows("messages", "body"), groupAPendingListMoved("messages_search")))},
	"document_search_vector": {group: "A", readers: withReaders(
		keywordCandidateReaders("dispatch_document_matches", groupADocumentFixture),
		// The arm of the documents whose newest version at the cut is their present one; the tests-first
		// map named it a reader of search_text_versions_search, which it does not read.
		indexReader{at: "api/search_as_of.go searchAsOfDocumentLegs", form: indexFormOwnerCandidates,
			explain: groupAExplain(groupADocumentFixture, groupASearchAtACut, groupASearchArguments, "dispatch_document_matches", "")},
		indexReader{at: "api/duplicates.go var duplicateScoreQuery", form: indexFormOwnerCandidates,
			explain: groupAExplain(groupADocumentFixture, duplicateScoreQuery, groupADuplicateArguments, "dispatch_document_matches", groupAProject)},
	)},
	"search_text_versions_search": {group: "A", readers: []indexReader{{at: "api/search_as_of.go searchAsOfVersions", form: indexFormOwnerCandidates,
		explain: &indexExplain{fixture: groupAFixture(groupATextVersionRows), statement: groupASearchAtACut, arguments: groupASearchArguments, viewer: groupAViewer,
			candidates: "dispatch_text_version_matches", candidateArguments: []any{groupAQuery, groupACut}}}}},
	"asks_open_approval_documents": {group: "A", readers: []indexReader{
		{at: "docs/approval_ask.go openApprovalAskAmong", form: indexFormOwnerCandidates, explain: docsApprovalRead(false)},
		{at: "docs/approval_ask.go openApprovalAskAmong with queued restores", form: indexFormOwnerCandidates, explain: docsApprovalRead(true)},
		{at: "api/reviews.go const openApprovalAsksStatement", form: indexFormOwnerCandidates,
			explain: &indexExplain{fixture: groupAFixture(append(slices.Clone(groupADocumentRows), groupAApprovalAskRows, groupAPendingListMoved("asks_open_approval_documents"))...),
				statement: openApprovalAsksStatement, arguments: []any{[]string{groupADocument}}, viewer: groupAViewer,
				candidates: "dispatch_open_approval_asks", candidateArguments: []any{[]string{groupADocument}}}},
	}},
	"events_person_words_destinations": {group: "A", readers: []indexReader{
		{at: "sessionanswers/sessionanswers.go destinationPredicate", form: indexFormOwnerCandidates,
			explain: &indexExplain{fixture: groupAFixture(groupAIssueRows(1), groupAEventRows, groupAEventsIndexesBuilt, groupAEventsAnalyzed), statement: sessionAnswersDestinationArm,
				arguments: []any{groupASince, groupATopic}, viewer: groupAViewer,
				candidates: "dispatch_person_words_to", candidateArguments: []any{groupATopic, groupASince}}},
		{at: "sessionanswers/sessionanswers.go destinationPredicate, at a cut", form: indexFormOwnerCandidates,
			explain: &indexExplain{fixture: groupAFixture(groupAIssueRows(1), groupAEventRows, groupAEventsIndexesBuilt, groupAEventsAnalyzed), statement: sessionAnswersDestinationArmAtCut,
				arguments: []any{groupASince, groupATopic, groupACut}, viewer: groupAViewer,
				candidates: "dispatch_person_words_to_at_cut", candidateArguments: []any{groupATopic, groupASince, groupACut}}},
		groupAFewWordsRead,
	}},

	// B: HNSW, whose order keeps the index under row security. A fixture of a few vectors is read
	// whole and sorted whatever the statement says, so each EXPLAIN runs with sequential scans and
	// sorts off, as search_index_test.go's plans of the same statements do: the claim is that row
	// security leaves the statement's order on the index, which a plan that could not use the index
	// would answer with a sequential scan whatever those settings say. Search's document and comment
	// arms walk embeddings_cosine, which the statements of the present leave out
	// (searchMeaningUnindexedKinds), so their reader is the meaning statement of a search at a cut
	// (TestASearchAtACutWalksEachArmThroughTheHNSWIndex); its issue, ask and message arms each walk
	// the index of its own kind's vectors (migrations 20261206023335 to 20261206023337,
	// searchMeaningArmIndexes), as does the related-item check's cross-project leg, which reads the
	// ask windows. The present-statement plans bind an empty BM25 answer: these fixtures hold
	// only embeddings, so the issue, ask and message meaning arms must still be planned when no
	// keyword candidate was found. The ranked word and empty conditions follow the meaning
	// arguments, then the four empty arrays, as searchBM25StatementArguments orders them.
	"embeddings_cosine": {group: "B", readers: []indexReader{
		{at: "api/search_as_of.go searchAsOfMeaningBody's document and comment arms, through server.runMeaningSearch at a cut", form: indexFormKept, explain: &indexExplain{
			fixture: groupAFixture(groupAEmbeddingRows, "set local enable_seqscan = off", "set local enable_sort = off"), statement: groupISearchAtACutStatement(true),
			arguments: searchMeaningQueryArguments(searchParameters{text: groupAWord, limit: searchDefaultLimit, viewer: groupAViewer}, queryVector(), groupAModel), viewer: groupAViewer}},
	}},
	"embeddings_cosine_issue": {group: "B", readers: []indexReader{
		{at: "api/search.go searchMeaningIssueArm, through server.runMeaningSearch", form: indexFormKept, explain: &indexExplain{
			fixture: groupAFixture(groupAEmbeddingRows, "set local enable_seqscan = off", "set local enable_sort = off"), statement: searchKinds(0).statements().meaningEvery,
			arguments: searchBM25StatementArguments(
				searchMeaningQueryArguments(searchParameters{text: groupAWord, limit: searchDefaultLimit, viewer: groupAViewer}, queryVector(), groupAModel),
				searchBM25Read{engine: searchEngine{ranked: groupAWord}}), viewer: groupAViewer}},
	}},
	"embeddings_cosine_ask_part": {group: "B", readers: []indexReader{
		{at: "api/search.go searchMeaningArms' ask arm, through server.runMeaningSearch", form: indexFormKept, explain: &indexExplain{
			fixture: groupAFixture(groupAEmbeddingRows, "set local enable_seqscan = off", "set local enable_sort = off"), statement: searchKinds(0).statements().meaningEvery,
			arguments: searchBM25StatementArguments(
				searchMeaningQueryArguments(searchParameters{text: groupAWord, limit: searchDefaultLimit, viewer: groupAViewer}, queryVector(), groupAModel),
				searchBM25Read{engine: searchEngine{ranked: groupAWord}}), viewer: groupAViewer}},
		{at: "api/related_other_projects.go server.relatedOtherProjects", form: indexFormKept, explain: &indexExplain{
			fixture: groupAFixture(groupAEmbeddingRows, "set local enable_seqscan = off", "set local enable_sort = off"), statement: relatedOtherProjectsSQL,
			arguments: relatedOtherProjectsArguments(queryVector(), "OTHER", groupAModel, groupAViewer), viewer: groupAViewer}},
	}},
	"embeddings_cosine_message_block": {group: "B", readers: []indexReader{
		{at: "api/search.go searchMeaningArms' message arm, through server.runMeaningSearch", form: indexFormKept, explain: &indexExplain{
			fixture: groupAFixture(groupAEmbeddingRows, "set local enable_seqscan = off", "set local enable_sort = off"), statement: searchKinds(0).statements().meaningEvery,
			arguments: searchBM25StatementArguments(
				searchMeaningQueryArguments(searchParameters{text: groupAWord, limit: searchDefaultLimit, viewer: groupAViewer}, queryVector(), groupAModel),
				searchBM25Read{engine: searchEngine{ranked: groupAWord}}), viewer: groupAViewer}},
	}},

	// C: uuid-to-text casts. Every read compares the table's typed column itself, the id read as a
	// canonical uuid on the outer side (form F1), so the column's primary key or typed index keeps
	// it under row security (keptBy) where the owner's read on main took the cast's expression
	// index; an index of block links keyed on to_kind and to_id before the cast keeps serving the
	// arms keyed by those two columns itself. The graph_edges view's arms are read keyed by the
	// typed column (refs/graph.go typedEdgeArms, edgesAt) beside graph_edge_links, since the view's
	// text columns give a filter on them no typed column to compare (migration 20261129152640).
	"artifacts_id_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's attached_to arm, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "artifacts_pkey", explain: groupCOutArtifact},
		{at: "refs/visibility.go artifactStoreAddress", form: indexFormLeakproof, keptBy: "artifacts_pkey", explain: groupCInComment},
		{at: "refs/graph.go loadArtifactNodes", form: indexFormLeakproof, keptBy: "artifacts_pkey", explain: groupCNode("artifact", groupCArtifact, "latest.authors")},
		// Outgoing reads its document by uuid through the primary key, and its mentions from
		// graph_edge_links, so it reads no arm over a cast.
		{at: "refs/refs.go Outgoing", form: indexFormLeakproof, keptBy: "artifacts_pkey", explain: groupCOutgoing},
		{at: "refs/target_prefixes.go artifactShortIDCandidates", form: indexFormLeakproof, keptBy: "artifacts_pkey", explain: groupCShortID("artifact", groupCArtifact, "hit.id")},
		{at: "refs/prefix.go artifactPrefixCandidates", form: indexFormLeakproof, keptBy: "artifacts_pkey", explain: groupCPrefix("artifact", groupCArtifact, "a.id >= ")},
		{at: "api/anchors.go var issueAnchorArtifactQuery", form: indexFormLeakproof, keptBy: "artifacts_issue_key",
			explain: groupCStatement(issueAnchorArtifactQuery, fmt.Sprintf("%s-%d", groupCProject, groupCRead), groupCArtifact)},
		{at: "api/write_advice.go movedApprovalArtifacts", form: indexFormLeakproof, keptBy: "artifacts_pkey",
			explain: groupCRecorded("where id = any($1::text[]::uuid[])", func(ctx context.Context, q store.Queryer) error {
				_, err := movedApprovalArtifacts(ctx, q, []model.AskApprovalDocument{{ArtifactID: groupCArtifact}})
				return err
			})},
	}},
	"asks_id_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's arms from an ask, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "asks_pkey", explain: groupCOutAsk},
		{at: "refs/graph.go loadAskNodes", form: indexFormLeakproof, keptBy: "asks_pkey", explain: groupCNode("ask", groupCAsk, "from asks k where")},
		{at: "api/events.go var askDocumentArtifactsQuery", form: indexFormLeakproof, keptBy: "asks_pkey",
			explain: groupCStatement(askDocumentArtifactsQuery, []string{groupCAsk})},
		{at: "refs/target_prefixes.go itemShortIDCandidates", form: indexFormLeakproof, keptBy: "asks_pkey", explain: groupCShortID("ask", groupCAsk, "p.low")},
		{at: "refs/prefix.go itemPrefixCandidates", form: indexFormLeakproof, keptBy: "asks_pkey", explain: groupCPrefix("ask", groupCAsk, "item.id >= ")},
		{at: "api/write_recipients.go var writeRecipientAskedOfQuery (addRecordedWriteRecipients)", form: indexFormSystem},
		// In a search that names no project and no date, the meaning ask arm reads its asks whole in
		// its item map (searchAsOfPostWindows), and the page reads each ask hit by its key
		// (searchAsOfShown, searchAsOfTexts). text_posts reads each matched ask by asks_pkey too,
		// which requireSearchAtACutPostsKeyed holds, so this row passes over it.
		{at: "api/search_as_of.go searchAsOfMeaningBody", form: indexFormLeakproof, keptBy: "asks_pkey", explain: judgedIn(groupISearchAtACut, "", "CTE text_posts")},
	}},
	"comments_id_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's arms from a comment, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "comments_pkey", explain: groupCOutComment},
		{at: "refs/graph.go readEdgeRows, the answers fold", form: indexFormLeakproof, keptBy: "comments_pkey", explain: groupCInComment},
		{at: "refs/graph.go loadCommentNodes", form: indexFormLeakproof, keptBy: "comments_pkey", explain: groupCNode("comment", groupCComment, "from comments c where")},
		{at: "api/events.go postMarksStatement", form: indexFormLeakproof, keptBy: "comments_pkey", explain: groupCPostMarks(refs.ItemComment, groupCComment)},
		{at: "refs/target_prefixes.go itemShortIDCandidates", form: indexFormLeakproof, keptBy: "comments_pkey", explain: groupCShortID("comment", groupCComment, "p.low")},
		{at: "refs/prefix.go itemPrefixCandidates", form: indexFormLeakproof, keptBy: "comments_pkey", explain: groupCPrefix("comment", groupCComment, "item.id >= ")},
		{at: "api/person_nodes.go var personNodesQuery", form: indexFormLeakproof, keptBy: "comments_pkey",
			explain: &indexExplain{fixture: groupCPersonFixture, viewer: groupCViewer, statement: personNodesQuery,
				arguments: []any{groupDPerson, refs.VisibilityArg(groupCActor), 50, 0, []string{}}}},
		// The meaning comment arm reads each window's comment by its key in its walk; the page and
		// text_posts read comments_pkey too, so this row searches the walk alone.
		{at: "api/search_as_of.go searchAsOfMeaningBody", form: indexFormLeakproof, keptBy: "comments_pkey", explain: judgedIn(groupISearchAtACut, "CTE meaning_comment_walk", "")},
	}},
	"comments_ask_id_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's replies_to arm at an ask, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "comments_ask_id", explain: groupCInAsk},
		{at: "refs/backlink_counts.go backlinkArms, an ask's replies_to", form: indexFormLeakproof, keptBy: "comments_ask_id", explain: groupCCountAsk},
	}},
	"comments_reply_to_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's replies_to arm at a comment, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "comments_reply_to", explain: groupCInComment},
		{at: "refs/backlink_counts.go backlinkArms, a comment's replies_to", form: indexFormLeakproof, keptBy: "comments_reply_to", explain: groupCCountComment},
	}},
	"comments_answers_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's answers arm, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "comments_answers", explain: groupCInComment},
		{at: "refs/backlink_counts.go backlinkArms, a comment's answers", form: indexFormLeakproof, keptBy: "comments_answers", explain: groupCCountComment},
	}},
	"messages_id_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's arms from a message, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "messages_pkey", explain: groupCOutMessage},
		{at: "refs/graph.go loadMessageNodes", form: indexFormLeakproof, keptBy: "messages_pkey", explain: groupCNode("message", groupCMessage, "from messages m")},
		{at: "api/events.go postMarksStatement", form: indexFormLeakproof, keptBy: "messages_pkey", explain: groupCPostMarks(refs.ItemMessage, groupCMessage)},
		{at: "refs/target_prefixes.go messageShortIDCandidates", form: indexFormLeakproof, keptBy: "messages_pkey", explain: groupCShortID("message", groupCMessage, "p.low")},
		{at: "refs/prefix.go messagePrefixCandidates", form: indexFormLeakproof, keptBy: "messages_pkey", explain: groupCPrefix("message", groupCMessage, "m.id >= ")},
		{at: "api/search_as_of.go searchAsOfMeaningBody, the message arm's updated_since filter", form: indexFormLeakproof, keptBy: "messages_pkey",
			explain: judgedIn(groupISearchAtACutSince, "CTE meaning_message_walk", "")},
	}},
	"messages_in_reply_to_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's replies_to arm at a message, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "messages_in_reply_to", explain: groupCInMessage},
		{at: "refs/backlink_counts.go backlinkArms, a message's replies_to", form: indexFormLeakproof, keptBy: "messages_in_reply_to", explain: groupCCountMessage},
	}},
	// main's index of a recorded result's id as text (migration 20261210232943): the result
	// loader and the result arm of the issue a reasoning node stands under compare check_results'
	// uuid column itself, so its primary key keeps each read.
	"check_results_id_text": {group: "C", readers: []indexReader{
		{at: "refs/result_nodes.go loadResultNodes", form: indexFormLeakproof, keptBy: "check_results_pkey", explain: groupCResultNode},
		{at: "refs/reasoning_nodes.go issueOfSQL, the result arm", form: indexFormLeakproof, keptBy: "check_results_pkey", explain: groupCResultIssue},
	}},
	"ask_followers_ask_id_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's followed_by arm, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "ask_followers_pkey", explain: groupCOutAsk},
	}},
	"ask_blocks_ask_id_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's part_of arm at an ask, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "ask_blocks_pkey", explain: groupCInAsk},
		{at: "refs/backlink_counts.go backlinkArms, an ask's parts", form: indexFormLeakproof, keptBy: "ask_blocks_pkey", explain: groupCCountAsk},
	}},
	"comment_blocks_comment_id_text": {group: "C", readers: withReaders([]indexReader{
		{at: "the graph_edges view's part_of arm at a comment, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "comment_blocks_pkey", explain: groupCInComment},
		{at: "refs/backlink_counts.go backlinkArms, a comment's blocks", form: indexFormLeakproof, keptBy: "comment_blocks_pkey", explain: groupCCountComment},
	}, groupCIssueArmReaders("refs/issue_backlink_counts.go issueCommentBlockArm, its current blocks", "comment_blocks_pkey", "CTE current_blocks")...)},
	"message_blocks_message_id_text": {group: "C", readers: []indexReader{
		{at: "the graph_edges view's part_of arm at a message, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "message_blocks_pkey", explain: groupCInMessage},
		{at: "refs/backlink_counts.go backlinkArms, a message's blocks", form: indexFormLeakproof, keptBy: "message_blocks_pkey", explain: groupCCountMessage},
	}},
	// heldByABlock's probe of an item's block links (refs/graph.go blockHolds) compares the item's
	// uuid column itself, through the typed index in place of the text one; its
	// probe of a document's block links (documentBlockHolds) reads block_refs_to_source through the
	// owner lookup dispatch_block_refs_by_source (F2), since block_refs keeps one index of targets.
	"ask_block_refs_to": {group: "C", readers: withReaders(withReaders(groupCLinkReaders("ask_block_refs", "ask_block_refs_to_ask_id"),
		indexReader{at: "refs/graph.go blockHolds, heldByABlock's probe of ask_block_refs", form: indexFormLeakproof, keptBy: "ask_block_refs_to_ask_id", explain: groupCInComment}),
		groupCIssueArmReaders("refs/issue_backlink_counts.go heldIssueMentionsArm, its held links of ask_block_refs", "ask_block_refs_to_ask_id", "CTE held")...)},
	"comment_block_refs_to": {group: "C", readers: withReaders(withReaders(withReaders(groupCLinkReaders("comment_block_refs", "comment_block_refs_to_comment_id"),
		indexReader{at: "refs/graph.go blockHolds, heldByABlock's probe of comment_block_refs", form: indexFormLeakproof, keptBy: "comment_block_refs_to_comment_id", explain: groupCInComment}),
		groupCIssueArmReaders("refs/issue_backlink_counts.go issueCommentBlockArm, its links", "comment_block_refs_to_comment_id", "CTE links")...),
		groupCIssueArmReaders("refs/issue_backlink_counts.go heldIssueMentionsArm, its held links of comment_block_refs", "comment_block_refs_to_comment_id", "CTE held")...)},
	"message_block_refs_to": {group: "C", readers: withReaders(withReaders(groupCLinkReaders("message_block_refs", "message_block_refs_to_message_id"),
		indexReader{at: "refs/graph.go blockHolds, heldByABlock's probe of message_block_refs", form: indexFormLeakproof, keptBy: "message_block_refs_to_message_id", explain: groupCInComment}),
		groupCIssueArmReaders("refs/issue_backlink_counts.go heldIssueMentionsArm, its held links of message_block_refs", "message_block_refs_to_message_id", "CTE held")...)},
	"block_refs_to_source": {group: "C", readers: withReaders(withReaders(groupCLinkReaders("block_refs", ""),
		indexReader{at: "refs/graph.go documentBlockHolds, heldByABlock's probe of block_refs", form: indexFormOwnerLookup,
			explain: withLookup(groupCInComment, "dispatch_block_refs_by_source", "comment", groupCComment, groupCArtifact)}),
		groupCIssueArmReaders("refs/issue_backlink_counts.go heldIssueMentionsArm, its held links of block_refs", "", "CTE held")...)},

	// D: event jsonb expressions, read by an owner lookup keyed by rows the viewer reads (F2), or by
	// a person's or a session's key no row gives, through a function that applies events' own rule
	// (F3). The reads at a past time (asof's shadows) are the statements of asof's
	// TestTheShadowsUseTheirIndexes, each named by the lookup it reads the index through.
	"events_ask_payload_id": {group: "D", readers: []indexReader{
		// Every read of an ask resolves each ask's opening event: the asks are read under row
		// security, and the lowest id of each one's events through an owner-run lookup function.
		{at: "events/identity.go const openedEventIDsStatement (OpenedEventIDs, QueueOpenedEventIDs)", form: indexFormOwnerLookup,
			explain: &indexExplain{fixture: groupDFixture, viewer: groupCViewer, holding: "dispatch_ask_opened_event_ids",
				record: func(ctx context.Context, q store.Queryer) error {
					_, err := events.OpenedEventIDs(ctx, q, []string{groupCAsk})
					return err
				},
				candidates: "dispatch_ask_opened_event_ids", candidateArguments: []any{[]string{groupCAsk}}}},
		// main's read of one ask resolves its opening event beside the ask's row (loadAsk), and a
		// transition checks that its ask has one before it locks the ask's owner
		// (loadAskOwnerForTransition): each gives the same lookup the id of the ask row it read
		// under row security.
		{at: "events/identity.go AskOpenedEventIDSQL (api/asks.go loadAsk)", form: indexFormOwnerLookup,
			explain: &indexExplain{fixture: groupDFixture, viewer: groupCViewer, holding: "dispatch_ask_opened_event_ids",
				record: func(ctx context.Context, q store.Queryer) error {
					_, err := (&server{}).loadAsk(ctx, q.(queryer), groupCAsk)
					return err
				},
				candidates: "dispatch_ask_opened_event_ids", candidateArguments: []any{[]string{groupCAsk}}}},
		{at: "events/identity.go const AskOpenedEventExistsSQL (api/ask_transitions.go const askOwnerForTransitionQuery, loadAskOwnerForTransition)", form: indexFormOwnerLookup,
			explain: withLookup(groupDStatement(askOwnerForTransitionQuery, groupCAsk), "dispatch_ask_opened_event_ids", []string{groupCAsk})},
		{at: "api/inbox_queries.go const askEditsStatement (loadAskEditsByAsk)", form: indexFormOwnerLookup,
			explain: withLookup(groupDStatement(askEditsStatement, []string{groupCAsk}), "dispatch_ask_edit_events", groupCAsk)},
		// An ask's rewrite reads its newest ask.edited beside its ask_rewrites row: the asks read
		// under row security give the lookup their ids, and each event it answers is read by key.
		{at: "api/text_rewrites.go const askRewritesStatement (queueAskRewrites, readAskRewrites)", form: indexFormOwnerLookup,
			explain: withLookup(groupDStatement(askRewritesStatement, []string{groupCAsk}, intervalOf(askRewriteBound())), "dispatch_ask_edit_events", groupCAsk)},
		{at: "api/text_rewrites.go const askEditsAndRewriteStatement (loadAskEditsAndRewrite)", form: indexFormOwnerLookup,
			explain: withLookup(groupDStatement(askEditsAndRewriteStatement, groupCAsk, intervalOf(askRewriteBound())), "dispatch_ask_edit_events", groupCAsk)},
		{at: "api/asks.go var askAnswersStatement (loadAskAnswersByAsk)", form: indexFormOwnerLookup,
			explain: withLookup(groupDStatement(askAnswersStatement, []string{groupCAsk}), "dispatch_ask_answered_events", []string{groupCAsk})},
		// The session answers read of group A's step: answer_events reads the ask.answered events
		// of the asks its own events name through an owner-run lookup function.
		{at: "sessionanswers/sessionanswers.go const presentAnswerEvents", form: indexFormOwnerLookup,
			explain: &indexExplain{fixture: groupAFixture(groupAIssueRows(1), groupAAnsweredEventRows), statement: sessionAnswersAnswerEvents,
				arguments: []any{[]string{groupAAsk}}, viewer: groupAViewer,
				candidates: "dispatch_ask_answered_events", candidateArguments: []any{[]string{groupAAsk}}}},
		// An ask node's last editor: its edit lateral reads the ids of the ask's ask.edited events
		// through an owner-run lookup function, then each event by its primary key.
		{at: "refs/graph.go loadAskNodes", form: indexFormOwnerLookup,
			explain: &indexExplain{fixture: append(slices.Clone(groupCFixture), groupCAskEditRows), viewer: groupCViewer, holding: "from asks k where",
				record: func(ctx context.Context, q store.Queryer) error {
					_, _, err := refs.Node(ctx, q, groupCActor, "ask", groupCAsk, false)
					return err
				},
				candidates: "dispatch_ask_edit_events", candidateArguments: []any{groupCAsk}}},
	}},
	"events_ask_state": {group: "D", readers: []indexReader{
		{at: "asof/shadows_asks.go askFollowersShadow, through dispatch_ask_opened_by_session_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDFollowersRead, groupCAsk), "dispatch_ask_opened_by_session_at", groupCAsk, groupACut)},
		{at: "asof/shadows_asks.go asksShadow, through dispatch_ask_state_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDAsksRead, groupCIssue), "dispatch_ask_state_at", groupCAsk, groupACut)},
		{at: "asof/shadows_asks.go asksShadow, through dispatch_ask_handed_back_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDAsksRead, groupCIssue), "dispatch_ask_handed_back_at", groupCAsk, groupACut)},
		{at: "asof/shadows_asks.go var AsksWordingUnknownStatement, through dispatch_ask_state_after", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(asof.AsksWordingUnknownStatement, []string{groupCAsk}, groupACut), "dispatch_ask_state_after", groupCAsk, groupASince)},
		{at: "asof/shadows_asks.go var AskAnchorBlocksNotGivenStatement, through dispatch_ask_state_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(asof.AskAnchorBlocksNotGivenStatement, []string{groupCAsk}, groupACut), "dispatch_ask_state_at", groupCAsk, groupACut)},
		{at: "asof/shadows_asks.go AskEventsAtCut, through dispatch_ask_events_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDAskEventsRead, []string{groupCAsk}), "dispatch_ask_events_at", groupCAsk, groupACut)},
	}},
	"events_comment_state": {group: "D", readers: []indexReader{
		{at: "asof/shadows_posts.go commentsShadow, through dispatch_comment_state_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDCommentsRead, groupCIssue), "dispatch_comment_state_at", groupCComment, groupACut)},
		{at: "asof/shadows_asks.go commentCreatedEvent, through dispatch_comment_created_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDCommentsRead, groupCIssue), "dispatch_comment_created_at", groupCComment, groupACut)},
		{at: "asof/shadows_posts.go var CommentAnchorsOrphanedNotGivenStatement, through dispatch_comment_state_after", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(asof.CommentAnchorsOrphanedNotGivenStatement, []string{groupCComment}, groupACut), "dispatch_comment_state_after", groupCComment, groupASince)},
		{at: "asof/shadows_posts.go var CommentAnchorBlocksNotGivenStatement, through dispatch_comment_state_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(asof.CommentAnchorBlocksNotGivenStatement, []string{groupCComment}, groupACut), "dispatch_comment_state_at", groupCComment, groupACut)},
		{at: "asof/shadows_posts.go var CommentBodiesNotGivenStatement, through dispatch_comment_rewrite_after", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(asof.CommentBodiesNotGivenStatement, []string{groupCComment}, groupACut), "dispatch_comment_rewrite_after", groupCComment, groupASince)},
		{at: "asof/shadows_posts.go CommentCreatedAndUnchanged, through dispatch_comment_unchanged_after", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDCommentUnchanged, groupCComment), "dispatch_comment_unchanged_after", groupCComment, groupACut)},
		{at: "asof/shadows_posts.go CommentCreatedAndUnchanged, through dispatch_comment_created_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDCommentUnchanged, groupCComment), "dispatch_comment_created_at", groupCComment, groupACut)},
	}},
	"events_message_state": {group: "D", readers: []indexReader{
		{at: "asof/shadows_posts.go messagesShadow, through dispatch_message_state_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDMessagesRead, groupCIssue), "dispatch_message_state_at", groupCMessage, groupACut)},
		{at: "api/write_recipients.go recoveredPostEventQuery, message arm (recoveredPostRecipients)", form: indexFormOwnerCandidates,
			explain: withLookup(groupDStatement(recoveredPostEventQuery, groupCMessage, groupCProject+"-1", (*string)(nil), "message.created"),
				"dispatch_post_created_event", groupCMessage, "message.created")},
	}},
	"events_ask_follower": {group: "D", readers: []indexReader{
		{at: "asof/shadows_asks.go askFollowersShadow, through dispatch_ask_follows_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDFollowersRead, groupCAsk), "dispatch_ask_follows_at", groupCAsk, groupACut)},
	}},
	// main's candidate reads of an issue at a cut (20261205233000, 20261205233001): each reads
	// the keys of the issues whose whole-issue events name the issue through an owner-run function
	// that applies events' policy to each (F3, 20261206113010), and the statement reads each
	// candidate by its key under row security.
	"events_issue_parent": {group: "D", readers: []indexReader{
		{at: "api/issue_queries.go issueCandidateChildren (issueChildrenStatementAtCut), through asof.IssuesNamingParent and dispatch_issues_naming_parent", form: indexFormOwnerCandidates,
			explain: groupDCandidatesAtCut(issueChildrenStatementAtCut, "dispatch_issues_naming_parent")},
		{at: "api/issue_queries.go issueCandidateChildren (issueProgressLateralAtCut, in issueRowStatementAtCut), through asof.IssuesNamingParent and dispatch_issues_naming_parent", form: indexFormOwnerCandidates,
			explain: groupDCandidatesAtCut(issueRowStatementAtCut, "dispatch_issues_naming_parent")},
	}},
	"events_issue_blocked_by": {group: "D", readers: []indexReader{
		{at: "api/issue_queries.go var issueBlocksStatementAtCut, through asof.IssuesNamingBlocker and dispatch_issues_naming_blocker", form: indexFormOwnerCandidates,
			explain: groupDCandidatesAtCut(issueBlocksStatementAtCut, "dispatch_issues_naming_blocker")},
	}},
	"events_artifact_renamed": {group: "D", readers: []indexReader{
		{at: "asof/shadows_documents.go artifactsShadow, through dispatch_artifact_renamed_after", form: indexFormOwnerLookup,
			explain: withLookup(groupDAtCut(groupDDocumentsRead, groupCTextEnd), "dispatch_artifact_renamed_after", groupCArtifact, groupASince)},
	}},
	"events_artifact_deleted": {group: "D", readers: []indexReader{
		{at: "asof/shadows_documents.go artifactDeletionsShadow delete_count, through dispatch_artifact_deletes_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDDeletionRead("delete_count"), "dispatch_artifact_deletes_at", groupCArtifact, groupACut)},
		{at: "asof/shadows_documents.go artifactDeletionsShadow lateral mark, through dispatch_artifact_deletion_at", form: indexFormOwnerLookup,
			explain: withLookup(groupDDeletionRead("deleted_at"), "dispatch_artifact_deletion_at", groupCArtifact, groupACut)},
	}},
	// The shadows use events_comment_state; keyed recovery uses the creation-only index.
	"events_comment_created_id": {group: "D", readers: []indexReader{
		{at: "api/write_recipients.go recoveredPostEventQuery, comment arm (recoveredPostRecipients)", form: indexFormOwnerCandidates,
			explain: withLookup(groupDStatement(recoveredPostEventQuery, groupCComment, groupCProject+"-1", (*string)(nil), "comment.created"),
				"dispatch_post_created_event", groupCComment, "comment.created")},
		{at: "graphcensus/backfill_comments.go and backfill_blocks.go", form: indexFormSystem},
	}},
	"events_artifact_version_number": {group: "D", readers: []indexReader{
		{at: "decisionread/decisions.go versionEventRead (Decisions shaped links)", form: indexFormOwnerLookup,
			explain: withLookup(&indexExplain{fixture: groupDFixture, viewer: groupCViewer,
				holding: "dispatch_document_version_event",
				record: func(ctx context.Context, q store.Queryer) error {
					_, err := decisionread.Decisions(ctx, q, groupCActor, []decisionread.Node{{Kind: refs.BlockNodeKind, ID: groupDDocument + "#b1"}})
					return err
				}}, "dispatch_document_version_event", groupCArtifact, 1)},
	}},
	"events_ask_answered_by_user": {group: "D", readers: []indexReader{
		// A person's reads of their own words.
		{at: "api/answers.go func myAnswersStatement (readMyAnswers)", form: indexFormOwnerCandidates,
			explain: groupDMyAnswers(historyFilters{}, "dispatch_person_answer_events")},
		{at: "api/answers.go func myAnswersStatement under every history filter (readMyAnswers)", form: indexFormOwnerCandidates,
			explain: groupDMyAnswers(groupDHistoryFilters, "dispatch_person_answer_events")},
	}},
	"events_session_actor_created_at_idx": {group: "D", readers: []indexReader{
		{at: "api/agents.go const agentLastActivityQuery", form: indexFormOwnerCandidates,
			explain: groupDOwnWords(agentLastActivityQuery, []any{[]string{groupDSession}}, "dispatch_session_last_event", groupDSession)},
		{at: "api/agents_known.go const knownSessionsStatement", form: indexFormOwnerCandidates,
			explain: groupDOwnWords(knownSessionsStatement, []any{[]string{groupDSession}}, "dispatch_session_last_event", groupDSession)},
	}},
	// The facts consumer's two filing indexes (20261211052323, 20261211052420) have
	// non-leakproof actor expressions, but neither has a request reader. The consumer receives
	// the system pool and its system-work context in startupState.startLateBackgroundLoops.
	"events_issue_created_by_session": {group: "D", systemOnly: "legion/metrics/population.go Population.readFiledIssues, through metrics.ReadIssues and legionfacts.computeProjectWork, reads each filed issue's session-authored issue.created on the system pool; no request reads through it"},
	"events_session_issue_created":    {group: "D", systemOnly: "legionfacts/feeds.go sessionIssues, through readEventPage in the facts consumer, reads the page's sessions' issue.created events on the system pool; its retitled-session arm reads issue_sessions_session, a plain (session_id, issue_key) index; no request reads through either arm"},
	// main's index of the failed message deliveries a session reported (20261203222218): the
	// session answers read that lists command outcomes reads them by the session, a key no row
	// gives, through an owner-run function that applies events' policy to each (F3,
	// 20261207104620), and reads each event it answers by its id under row security.
	"events_session_failed_message_deliveries": {group: "D", readers: []indexReader{
		{at: "sessionanswers/sessionanswers.go failedReceiptEvents (commandQuery's failed_receipt_ids)", form: indexFormOwnerCandidates,
			explain: groupDFailedReceipts(sessionAnswersFailedReceipts, "dispatch_session_failed_deliveries", groupDSession, groupASince)},
		{at: "sessionanswers/sessionanswers.go failedReceiptEvents, at a cut (commandCutQuery's failed_receipt_ids)", form: indexFormOwnerCandidates,
			explain: groupDFailedReceipts(sessionAnswersFailedReceiptsAtCut, "dispatch_session_failed_deliveries_at_cut", groupDSession, groupASince, groupACut)},
	}},
	"events_backlog_moves": {group: "D", readers: []indexReader{
		{at: "api/priority_queries.go backlogMoveLateral", form: indexFormOwnerLookup,
			explain: withLookup(groupDStatement(`select i.key, moved.created_at, moved.actor from issues i `+backlogMoveLateral("i", "")+` where i.key = $1`, groupCTextEnd),
				"dispatch_issue_backlog_move", groupCTextEnd)},
		{at: "api/issue_queries.go var issueMovedJoin (?moved=true)", form: indexFormOwnerLookup,
			explain: withLookup(groupDStatement(listingTextsV1.walk.unpaged, projectListingArguments(groupCProject, true)...), "dispatch_issue_backlog_move", groupCTextEnd)},
	}},
	// sessionanswers' destination arm over a window that holds few of a person's events, which its
	// candidate function reads through either index of a person's words under the read's keys
	// (groupAFewWordsRead, personWordsKeyedBy).
	"events_person_words_with_declines": {group: "D", readers: []indexReader{groupAFewWordsRead}},
	// main's two partial indexes of a session write's advice count (20261210003351,
	// 20261210003352): their predicates' ->> and the session's key, actor->>'id', are not
	// leakproof, so the count reads both through an owner lookup given the issue the write read under
	// row security and the caller's own session (F2, 20261210105051), and counts each event it
	// answers by its id under row security. The walk without the lookup fails the check of its keys
	// under row security (requireSessionWritesControlsFail).
	"events_issue_person_events":  {group: "D", readers: []indexReader{groupDSessionWritesRead}},
	"events_issue_session_writes": {group: "D", readers: []indexReader{groupDSessionWritesRead}},

	// E: author and anchor expressions on content tables. The anchored_to arms of graph_edges and
	// of the count read the asks and comments anchored to a document through an owner lookup keyed
	// by that document (F2, migration 20261129152640). The docs package's own reads run on the docs
	// service's store, the system store, where the service runs them itself; a docs read inside a
	// write an API request joins (docs.Service.Join, which hands the docs package the request's
	// transaction) runs on that transaction, on the request store.
	"asks_anchor_artifact": {group: "E", readers: []indexReader{
		{at: "the graph_edges view's anchored_to arm from an ask, read by refs/graph.go readEdgeRows", form: indexFormOwnerLookup,
			explain: withLookup(groupDInDocument, "dispatch_document_anchored_asks", groupCArtifact)},
		{at: "refs/backlink_counts.go backlinkArms, a document's anchored asks", form: indexFormOwnerLookup,
			explain: withLookup(groupDCountDocument, "dispatch_document_anchored_asks", groupCArtifact)},
		{at: "refs/scope.go const scopeSourcesQuery, read by the docs package's block index", form: indexFormSystem},
	}},
	"asks_anchor_artifact_id": {group: "E", readers: docsAnchorReaders("asks")},
	"asks_open_approvals":     {group: "E", systemOnly: "no read of this release keys it: asks_open_approval_documents serves the open request on a document (migration 20261102110100), and this index stays for the release before, which reads it"},
	"asks_session_author_created_at_id_idx": {group: "E", readers: []indexReader{
		{at: "api/agents.go const agentOpenAskCountsQuery", form: indexFormOwnerLookup,
			explain: withLookup(groupDStatement(agentOpenAskCountsQuery, []string{groupDSession}), "dispatch_session_asks", []string{groupDSession})},
		{at: "api/asks.go openAsksStatement (listOpenAsks)", form: indexFormOwnerLookup,
			explain: withLookup(groupDStatement(openAsksStatement(`statement_timestamp()`), groupDSession, (*time.Time)(nil), ""), "dispatch_session_asks", []string{groupDSession})},
		{at: "api/v2_asks.go askAuthorSessionCondition (listAsksV2)", form: indexFormOwnerLookup,
			explain: withLookup(groupDAskList(), "dispatch_session_asks", []string{groupDSession})},
	}},
	"comments_anchor_artifact": {group: "E", readers: withReaders(docsAnchorReaders("comments"),
		indexReader{at: "the graph_edges view's anchored_to arm from a comment, read by refs/graph.go readEdgeRows", form: indexFormOwnerLookup,
			explain: withLookup(groupDInDocument, "dispatch_document_anchored_comments", groupCArtifact)},
		indexReader{at: "refs/backlink_counts.go backlinkArms, a document's anchored comments", form: indexFormOwnerLookup,
			explain: withLookup(groupDCountDocument, "dispatch_document_anchored_comments", groupCArtifact)},
		indexReader{at: "refs/scope.go const scopeSourcesQuery, read by the docs package's block index", form: indexFormSystem})},
	"comments_ask_replies_by_user": {group: "E", readers: []indexReader{
		// A person's reads of their own words.
		{at: "api/answers.go func myAnswersStatement (readMyAnswers)", form: indexFormOwnerCandidates,
			explain: groupDMyAnswers(historyFilters{}, "dispatch_person_ask_replies")},
		{at: "api/answers.go func myAnswersStatement under every history filter (readMyAnswers)", form: indexFormOwnerCandidates,
			explain: groupDMyAnswers(groupDHistoryFilters, "dispatch_person_ask_replies")},
	}},
	"messages_direct_roots": {group: "E", readers: []indexReader{
		// A person's reads of their own words: the Inbox's own two states and the Agents page's
		// marks and counts.
		{at: "api/replies_agent.go const myAgentFoundRoots", form: indexFormOwnerCandidates,
			explain: groupDOwnWords(myAgentRowsQuery, []any{groupDPerson, groupDPerson, nil, 50}, "dispatch_person_direct_roots", groupDPerson, nil)},
		{at: "api/unread_replies.go const unreadDirectRepliesCTE", form: indexFormOwnerCandidates,
			explain: groupDOwnWords(userAgentStatesQuery, unreadDirectRepliesArgs(groupDPerson, nil), "dispatch_person_direct_roots", groupDPerson, nil)},
		{at: "api/own_dismiss.go var ownAgentReplyMarksRead", form: indexFormOwnerCandidates,
			explain: groupDOwnWords(ownAgentReplyMarksRead, []any{groupDPerson, groupDPerson, nil, groupCID("9", groupCRead)},
				"dispatch_person_direct_roots", groupDPerson, nil)},
	}},

	// F: project and id joined. Every read compares a component's project and id one by one
	// (form F1), through the table's primary key or the typed index a migration of its own builds
	// for it concurrently: components_project_parent (20261129162727),
	// component_depends_project_to (20261129162728) and issue_component_members_project_component
	// (20261129162729).
	"components_node": {group: "F", readers: []indexReader{
		{at: "the graph_edges view's part_of arm from a component, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "components_pkey", explain: groupCOutComponent},
		{at: "refs/graph.go loadComponentNodes", form: indexFormLeakproof, keptBy: "components_pkey", explain: groupCNode("component", groupCComponent, "addressed (project, id)")},
	}},
	"components_parent_node": {group: "F", readers: []indexReader{
		{at: "the graph_edges view's part_of arm at a component, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "components_project_parent", explain: groupCInComponent},
		{at: "refs/backlink_counts.go backlinkArms, a component's parts", form: indexFormLeakproof, keptBy: "components_project_parent", explain: groupCCountPart},
	}},
	"component_depends_from_node": {group: "F", readers: []indexReader{
		{at: "the graph_edges view's depends_on arm from a component, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "component_depends_pkey", explain: groupCOutComponent},
	}},
	"component_depends_to_node": {group: "F", readers: []indexReader{
		{at: "the graph_edges view's depends_on arm at a component, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "component_depends_project_to", explain: groupCInComponent},
		{at: "refs/backlink_counts.go backlinkArms, a component's dependants", form: indexFormLeakproof, keptBy: "component_depends_project_to", explain: groupCCountPart},
	}},
	"issue_component_members_node": {group: "F", readers: []indexReader{
		{at: "the graph_edges view's affects arm, read by refs/graph.go readEdgeRows", form: indexFormLeakproof, keptBy: "issue_component_members_project_component", explain: groupCInComponent},
		{at: "refs/backlink_counts.go backlinkArms, the issues a component affects", form: indexFormLeakproof, keptBy: "issue_component_members_project_component", explain: groupCCountPart},
	}},

	// G: lower-cased URLs and repositories. The results reads reach each on the request store, and
	// lower is not leakproof, so each reads its stored rows by the keys an owner lookup finds through
	// the index by the same comparison, applying the table's policy, given values of a row the
	// caller read (F2); a read-only caller's read lays the heads its request learned from GitHub
	// beside those rows, which no key names (TestAllPublicDeploymentUnchanged's
	// a_head_learned_only_from_github_stays_in_the_answer).
	"issue_external_links_url_lower": {group: "G", readers: []indexReader{
		// The request read is the attribution of a pull request a read-only caller's read learns
		// (resolveAttributionCandidates, on the request store's pool); ResolvedCandidates splices the
		// same sources over a stored row's columns and reads through a Queryer, so its statement is
		// the one recorded.
		{at: "delivery/attribution.go attributionCandidates", form: indexFormOwnerLookup,
			explain: withLookup(groupGRecorded("from unnest($1::text[], $2::int[])", func(ctx context.Context, q store.Queryer) error {
				_, err := delivery.NewAttributor().ResolvedCandidates(ctx, q, []delivery.PullRequestKey{{Repo: groupGRepo, Number: groupCRead}})
				return err
			}), "dispatch_issue_links_at_url", []string{groupGPullURL})},
	}},
	"pull_request_heads_repo_head": {group: "G", readers: []indexReader{
		{at: "delivery/pull_request_heads.go var headStoredAtQuery (HeadStoredAt)", form: indexFormOwnerLookup,
			explain: withLookup(groupGRecorded("bool_or(not attribution_complete", func(ctx context.Context, q store.Queryer) error {
				_, _, err := delivery.HeadStoredAt(ctx, q, groupGRepo, groupGHead, groupCTextEnd, delivery.HeadAnswers{})
				return err
			}), "dispatch_pull_request_heads_at_commit", groupGRepo, groupGHead)},
		{at: "delivery/linked_pull_requests.go const linkedHeadJoin (HeadsAttributedTo)", form: indexFormOwnerLookup,
			explain: withLookup(groupGRecorded("linked_pulls as materialized", func(ctx context.Context, q store.Queryer) error {
				_, err := delivery.NewAttributor().HeadsAttributedTo(ctx, q, groupCTextEnd, delivery.HeadAnswers{})
				return err
			}), "dispatch_pull_request_head_of", groupGRepo, groupCRead)},
		{at: "delivery/merge_holds.go var mergedPullRequestOfQuery (MergedPullRequestOf)", form: indexFormOwnerLookup,
			explain: withLookup(groupGRecorded("number = $2 and state = 'merged'", func(ctx context.Context, q store.Queryer) error {
				_, _, err := delivery.MergedPullRequestOf(ctx, q, groupGRepo, groupCRead, delivery.HeadAnswers{})
				return err
			}), "dispatch_pull_request_head_of", groupGRepo, groupCRead)},
		{at: "delivery/window_facts.go readWindowPullRequests heads (ReadWindow)", form: indexFormOwnerLookup,
			explain: withLookup(groupGWindowRecorded("dispatch_pull_request_heads_in_repo"), "dispatch_pull_request_heads_in_repo", groupGRepo)},
		{at: "delivery/window_facts.go readWindowPullRequests reviews (ReadWindow)", form: indexFormOwnerLookup,
			explain: withLookup(groupGWindowRecorded("dispatch_pull_request_head_of"), "dispatch_pull_request_head_of", groupGRepo, groupCRead)},
	}},
	"pull_request_heads_merged_head_ref": {group: "G", readers: []indexReader{
		{at: "delivery/merge_holds.go var landingQuery (LandingOf)", form: indexFormOwnerLookup,
			explain: withLookup(groupGRecorded("head_ref = $2", func(ctx context.Context, q store.Queryer) error {
				_, err := delivery.LandingOf(ctx, q, groupGRepo, groupGBranch, delivery.HeadAnswers{})
				return err
			}), "dispatch_pull_request_heads_merged_from", groupGRepo, groupGBranch)},
	}},
	// main's first deploy of a shipped pull request's repository (20261203080541), found by
	// dispatch_repository_first_deploy (F2, 20261206113007) given the repository of the deploy the
	// read joined under row security.
	"deploys_repository_deployed": {group: "G", readers: []indexReader{
		{at: "delivery/deploy_attribution.go const pullRequestShipColumns (ListPullRequestsInWindow and each read of a shipped pull request)", form: indexFormOwnerLookup,
			explain: withLookup(groupGShippedRecorded, "dispatch_repository_first_deploy", groupGRepo)},
	}},

	// H: the rest, every index the catalog holds that no other group names.
	// An owner's windows, found by dispatch_owner_windows (F2) given the document the read or the
	// write holds.
	"embeddings_window_owner": {group: "H", readers: []indexReader{
		{at: "refs/blocks.go const blockEmbeddingStatesStatement (BlockEmbeddingStates)", form: indexFormOwnerLookup,
			explain: withLookup(groupHWindows(&indexExplain{holding: "dispatch_owner_windows",
				record: func(ctx context.Context, q store.Queryer) error {
					_, err := refs.BlockEmbeddingStates(ctx, q, refs.DocumentWindowKind, groupCArtifact)
					return err
				}}), "dispatch_owner_windows", refs.DocumentWindowKind, groupCArtifact)},
		{at: "refs/blocks.go windowsStatement (WriteDocumentWindows)", form: indexFormOwnerLookup,
			explain: withLookup(groupHWindows(&indexExplain{holding: "dispatch_owner_windows",
				record: func(ctx context.Context, q store.Queryer) error {
					return refs.WriteDocumentWindows(ctx, q.(pgx.Tx), groupCArtifact, "# Sheet\n\nA line.\n", nil)
				}}), "dispatch_owner_windows", refs.DocumentWindowKind, groupCArtifact)},
		{at: "api/search.go searchOwnWindowLeg, the document counts and nearest-window read", form: indexFormOwnerLookup,
			explain: groupHOwnWindows(refs.DocumentWindowKind, groupCArtifact)},
		{at: "api/search.go searchOwnWindowLeg, the comment counts and nearest-window read", form: indexFormOwnerLookup,
			explain: groupHOwnWindows(refs.ItemComment.WindowKind(), refs.ItemComment.WindowOwnerKey(groupCComment))},
	}},
	"events_outbox_fresh": {group: "H", systemOnly: "the outbox reads it on its own system pool"},
	"events_outbox_owner": {group: "H", systemOnly: "the outbox reads it on its own system pool"},
	// main's partial index of the interaction nodes of the going POST that are not gone (migration
	// 20261122230407): its predicate calls ->> (jsonb_object_field_text), which is not leakproof.
	"graph_nodes_interaction_live": {group: "H", systemOnly: "the going sweep's read of the runs past the hour whose rows are gone (api/going.go goingRowlessRuns, from maintenancePass) and the graph census's backfill of gone runs (graphcensus/backfill.go, graphstore.RowlessRunSQL) read it, each on the system store; no request read binds its source literal"},
	"events_outbox_retry":          {group: "H", systemOnly: "the outbox reads it on its own system pool"},
	// The Legion facts consumer's partial index of an issue's status-bearing events: its predicate
	// calls textlike and ->>, neither leakproof.
	"events_issue_status_marks": {group: "H", systemOnly: "no request read keys it: the Legion facts consumer's read of the status marks of its trees' issues (legion/metrics/population.go readStatusMarks, which metrics.ReadIssues and metrics.ReadProject run from legionfacts.Run) reads it on the system pool"},
	"delivery_run_warnings_pkey": {group: "H", readers: []indexReader{
		{at: "api/delivery.go const firstToWarnStatement (firstToWarn)", form: indexFormKept,
			explain: &indexExplain{viewer: groupCViewer, statement: firstToWarnStatement, arguments: []any{"org/repo", int64(7), []string{"deploy"}, "apply"}}},
	}},
	// The coverage report's oldest lacking window, read through the first entry of each half's
	// index: the partial index's predicate is the probe's own test word for word, which the planner
	// proves under row security as it does for the owner, and the probe's index condition (kind,
	// dead and model) is leakproof, so the request role keeps both indexes as the statement stands,
	// the policy a filter of the one entry each probe reads.
	"embeddings_window_embedded_since": {group: "H", readers: []indexReader{
		{at: "embedqueue/coverage.go var coverageReadStatement, the oldest embedded window of another model", form: indexFormKept,
			explain: groupHCoverageProbe(`model = $1 and (`+groupHWindowEmbedded+`)`, groupHModel)},
	}},
	"embeddings_window_unembedded_since": {group: "H", readers: []indexReader{
		{at: "embedqueue/coverage.go var coverageReadStatement, the oldest unembedded window", form: indexFormKept,
			explain: groupHCoverageProbe(`(` + groupHWindowUnembedded + `)`)},
	}},
	// A document's block reference counts find the comments and asks anchored to its blocks
	// through dispatch_document_block_anchors (F2). The docs package's own reads run on the docs
	// service's store, the system store, where the service runs them itself, and on the request
	// store inside a write an API request joins (docs.Service.Join).
	"asks_anchor_block_id_idx": {group: "H", readers: []indexReader{
		{at: "api/artifacts.go const blockReferencesQuery (blockReferences)", form: indexFormOwnerLookup, explain: groupDBlockAnchors},
		{at: "docs/ask_authors.go, docs/copied_asks.go", form: indexFormSystem},
	}},
	"comments_anchor_block_id_idx": {group: "H", readers: []indexReader{
		{at: "api/artifacts.go const blockReferencesQuery (blockReferences)", form: indexFormOwnerLookup, explain: groupDBlockAnchors},
		{at: "the docs package's anchor reads on the docs service's own store", form: indexFormSystem},
	}},
	"asks_block_id_unique":           {group: "H", systemOnly: "arbitrates the block asks the docs package's settlement writes on the system store"},
	"doc_ask_block_authors_block":    {group: "H", systemOnly: "read and written by the docs package (docs/ask_authors.go) on the system store"},
	"block_refs_naming_no_node":      {group: "H", systemOnly: "read by the graph census's backfill (graphcensus/backfill_block_refs.go), a background job on the system store"},
	"document_blocks_naming_no_node": {group: "H", systemOnly: "read by the graph census's backfill and the docs package's block index roll, on the system store"},
	// The tables of GitHub's reads of a pull request (20261130131123 to 20261130131134): no
	// statement of the request packages names pull_request_reads_owed or pull_request_texts, so no
	// request read keys an index of either.
	"pull_request_reads_owed_repo_number":  {group: "H", systemOnly: "no request read keys it: no statement of the request packages reads pull_request_reads_owed, whose rows the triggers of pull_request_heads write by its primary key"},
	"pull_request_texts_keys":              {group: "H", systemOnly: "no statement of this release reads or writes pull_request_texts"},
	"pull_request_texts_messages_not_read": {group: "H", systemOnly: "no statement of this release reads or writes pull_request_texts"},
	// Indexes for the triggers and repair that keep copied row projects: each expression calls a
	// function that is not leakproof (jsonb_object_field_text, split_part), and no request read keys any of them.
	"workflow_nodes_issue":           {group: "H", systemOnly: "read only by the owner's trigger statement that sets again the copied project of the workflow nodes whose attributes name an issue, at an insert or a delete of that issue"},
	"priority_nodes_issue":           {group: "H", systemOnly: "read by no statement: workflowstore's TestTheTablesAreThePriorityShape requires priority_nodes to hold each index workflow_nodes holds, its whole definition with the table's prefix taken out, so it is workflow_nodes_issue's twin, and priority_nodes' copy is always empty"},
	"graph_tuples_from_block_owner":  {group: "H", systemOnly: "read only by graphstore's owner-run tuple repair after a write that fills a node's project, which finds the tuples from a block of the filled item by its owner address"},
	"graph_tuples_to_block_owner":    {group: "H", systemOnly: "read only by graphstore's owner-run tuple repair after a write that fills a node's project, which finds the tuples to a block of the filled item by its owner address"},
	"graph_nodes_rule_project_owner": {group: "H", systemOnly: "owner-run interval locking and item-block repair find dependent nodes by the scoped owner's address without exposing those keys"},
	"merge_bot_queue_reads_groups": {group: "H", readers: []indexReader{
		{at: "mergebot/mergebotstore/queue_entry_start.go Store.QueueEntryStart, first presence", form: indexFormOwnerCandidates,
			explain: mergeBotQueueIndexExplain("dispatch_merge_bot_queue_head_reads")},
		{at: "mergebot/mergebotstore/queue_entry_start.go Store.QueueEntryStart, predecessor presence", form: indexFormOwnerCandidates,
			explain: mergeBotQueueIndexExplain("dispatch_merge_bot_queue_head_reads")},
	}},
	"merge_bot_queue_reads_unnamed": {group: "H", readers: []indexReader{
		{at: "mergebot/mergebotstore/queue_entry_start.go Store.QueueEntryStart, ambiguity", form: indexFormOwnerCandidates,
			explain: mergeBotQueueIndexExplain("dispatch_merge_bot_queue_unnamed_reads")},
	}},
}

// The history has one rare matching head and one unnamed read among complete reads.
// The lookup must use its original JSON index as owner, and the outer request-role
// read must re-read each returned primary key under the repository policy.
func mergeBotQueueIndexExplain(function string) *indexExplain {
	arguments := []any{"acme/widgets"}
	parameters := "$1"
	if function == "dispatch_merge_bot_queue_head_reads" {
		arguments = append(arguments, 1000, "head1000")
		parameters += ", $2, $3"
	}
	return &indexExplain{
		viewer: groupCViewer,
		fixture: []string{
			`insert into merge_bot_queue_reads (repo, read_at, groups)
			 select 'acme/widgets', '2026-12-07'::timestamptz + n * interval '1 second',
			    jsonb_build_array(jsonb_build_object('entries', jsonb_build_array(
			        case when n = 1001 then '{}'::jsonb else
			            jsonb_build_object('number', n, 'head', 'head' || n::text) end)))
			 from generate_series(1, 2000) n`,
		},
		statement: "select q.read_at from public." + function + "(" + parameters + `) found
			join merge_bot_queue_reads q on q.repo = found.repo and q.read_at = found.read_at`,
		arguments:          arguments,
		candidates:         function,
		candidateArguments: arguments,
	}
}

// The fixture of group G: groupCRows stored pull request heads, each of a repository of its own
// number spelled as GitHub spells an owner (Org/Repo-<n>), merged from a branch of its own number
// and attributed to the issue of its number; an external link of each issue to its pull request;
// and a stored pull request of each, with its attribution inputs, so a read keyed on the
// repository, the commit, the branch or the URL of groupCRead's number is a rare match.
var (
	groupGRepo    = fmt.Sprintf("org/repo-%d", groupCRead)
	groupGHead    = fmt.Sprintf("sha-%d", groupCRead)
	groupGBranch  = fmt.Sprintf("branch-%d", groupCRead)
	groupGPullURL = fmt.Sprintf("https://github.com/%s/pull/%d", groupGRepo, groupCRead)
	groupGFixture = append(slices.Clone(groupCFixture[:2]),
		fmt.Sprintf(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			select 'Org/Repo-' || n, n, 'sha-' || n, 'branch-' || n, 'main', 'merged', '%[1]s-' || n from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
		fmt.Sprintf(`insert into issue_external_links (issue_key, url, kind)
			select '%[1]s-' || n, 'https://github.com/org/repo-' || n || '/pull/' || n, 'github_pull' from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
		fmt.Sprintf(`insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
				attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys)
			select 'org/repo-' || n, n, 'Change ' || n, 'https://github.com/org/repo-' || n || '/pull/' || n, 'alice', '{}', '{}', '{}', '{}', '{}', '{}'
			from generate_series(1, %[1]d) n`, groupCRows),
		`analyze issues, pull_request_heads, issue_external_links, delivery_pull_requests`)
)

// groupGRecorded is the EXPLAIN of the statement read sends whose text holds holding, over
// groupGFixture, under groupCViewer.
func groupGRecorded(holding string, read func(ctx context.Context, q store.Queryer) error) *indexExplain {
	return &indexExplain{fixture: groupGFixture, viewer: groupCViewer, record: read, holding: holding}
}

// ReadWindow's heads are open and have real review rows, unlike the merged-head fixture above.
func groupGWindowRecorded(holding string) *indexExplain {
	fixture := append(slices.Clone(groupGFixture),
		`update pull_request_heads set state = 'open'`,
		`insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
			select lower(repo), number, 'alice', number, 'APPROVED', head_sha, now(), true from pull_request_heads`,
		`analyze pull_request_heads, pull_request_reviews`)
	return &indexExplain{fixture: fixture, viewer: groupCViewer, holding: holding,
		record: func(ctx context.Context, q store.Queryer) error {
			_, err := delivery.ReadWindow(ctx, q, groupGRepo)
			return err
		}}
}

// groupGShippedRecorded is the EXPLAIN of the delivery timeline's read of the pull requests merged
// in a window, each with the deploy that shipped it (delivery.ListPullRequestsInWindow), over
// groupGFixture with a deploy of each fixture repository that shipped its stored pull request,
// under groupCViewer.
var groupGShippedRecorded = &indexExplain{viewer: groupCViewer, holding: "dispatch_repository_first_deploy",
	fixture: append(slices.Clone(groupGFixture),
		fmt.Sprintf(`insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
			select 'org/repo-' || n, 'app', substr(md5(n::text) || md5(n::text), 1, 40), now() - interval '1 hour', 'route', '', '{"kind":"user","id":"alice"}'
			from generate_series(1, %d) n`, groupCRows),
		`insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
			select d.repo, split_part(d.repo, '-', 2)::integer, d.commit_sha, d.id from deploys d`,
		`update delivery_pull_requests set merged_at = now() - interval '2 hours'`,
		`analyze deploys, pull_request_deploys, delivery_pull_requests`),
	record: func(ctx context.Context, q store.Queryer) error {
		_, err := delivery.ListPullRequestsInWindow(ctx, q, time.Now().Add(-3*time.Hour), time.Now())
		return err
	}}

// groupHWindows is explain over groupDFixture with a window of each fixture document of kind
// refs.DocumentWindowKind, under groupCViewer.
func groupHWindows(explain *indexExplain) *indexExplain {
	explain.viewer = groupCViewer
	explain.fixture = append(slices.Clone(groupDFixture), groupCRowsOf(`insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key)
		select '`+refs.DocumentWindowKind+`', %[2]s::text || '#w1', 'Sheet ' || n, 'h' || n, array['b1'], '%[1]s'
		from generate_series(1, %[3]d) n`, "b"), `analyze embeddings`)
	return explain
}

// groupHOwnWindows explains the present search's two counts and nearest-window probe for each
// keyword candidate, including the owner lookup's body over both kinds' windows.
func groupHOwnWindows(kind, owner string) *indexExplain {
	// Bind a body-list candidate of each own-window kind so that both owner lookups remain
	// reachable in the present meaning statement rather than planning an empty keyword list.
	explain := groupHWindows(&indexExplain{statement: searchKinds(0).statements().meaningEvery,
		arguments: searchBM25StatementArguments(
			searchMeaningQueryArguments(searchParameters{text: groupAWord, limit: searchDefaultLimit, viewer: groupCViewer}, queryVector(), groupAModel),
			searchBM25Read{
				lists:   []string{searchListKeyword, searchListKeyword},
				kinds:   []string{"document", "comment"},
				ids:     []string{groupCArtifact, groupCComment},
				written: []time.Time{groupASince, groupASince},
				engine:  searchEngine{ranked: groupAWord},
			})})
	explain.fixture = append(explain.fixture, groupCRowsOf(`insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key)
		select '`+refs.ItemComment.WindowKind()+`', 'comment/' || %[2]s::text || '#w1', 'Remark ' || n, 'h' || n, array['b1'], '%[1]s'
		from generate_series(1, %[3]d) n`, "c"), `analyze embeddings`)
	return withLookup(explain, "dispatch_owner_windows", kind, owner)
}

// The coverage report's window probes (embedqueue's coverageReadStatement), as it builds them for
// the document windows: groupHWindowItems is its windowItems, the test of a window row,
// groupHWindowEmbedded and groupHWindowUnembedded its windowEmbedded and windowUnembedded, the
// tests of each half, word for word, since each half's index predicate is the same text and the
// planner proves a predicate by comparing parsed expressions. groupHModel is the model of the
// fixture's embedded windows, another identity's than the report's.
const (
	groupHWindowItems      = `kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]'`
	groupHWindowEmbedded   = groupHWindowItems + ` and embedding is not null and embedded_hash = content_hash`
	groupHWindowUnembedded = groupHWindowItems + ` and (embedding is null or embedded_hash is distinct from content_hash)`
	groupHModel            = "groupH-other-model"
)

// groupHCoverageProbe is the EXPLAIN of one probe of the coverage report's oldest lacking document
// window, whose test after the kind and not dead is test, bound to arguments, under the settings
// the report runs under (embedqueue's coverageSettings), over groupCRows document windows of REFX
// waiting to be embedded and as many embedded under groupHModel.
func groupHCoverageProbe(test string, arguments ...any) *indexExplain {
	return &indexExplain{viewer: groupCViewer, arguments: arguments,
		statement: `select pending_since from embeddings where kind = '` + refs.DocumentWindowKind + `' and not dead and ` + test + ` order by pending_since limit 1`,
		fixture: []string{
			`insert into projects (key, name, default_assignee) values ('` + groupCProject + `', 'Reference index', 'alice')`,
			groupCRowsOf(`insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key, pending_since)
				select '`+refs.DocumentWindowKind+`', %[2]s::text || '#w1', 'Sheet ' || n, 'h' || n, array['b1'], '%[1]s', now() - n * interval '1 second'
				from generate_series(1, %[3]d) n`, "b"),
			fmt.Sprintf(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, covers, project_key, pending_since)
				select '%[1]s', '00000000-0000-4000-b000-' || lpad(n::text, 12, '0') || '#w2', 'Sheet ' || n, 'h' || n, 'h' || n, '%[2]s',
				       array_fill(0.01::real, array[%[3]d])::vector, array['b2'], '%[4]s', now() - n * interval '1 second'
				from generate_series(1, %[5]d) n`, refs.DocumentWindowKind, groupHModel, embed.Dimension, groupCProject, groupCRows),
			`set local enable_seqscan = off; set local enable_sort = off; set local max_parallel_workers_per_gather = 0; set local jit = off; set local work_mem = '128MB'`,
		}}
}

// The fixtures of groups A and B: one project, GINX, whose rows of the table an index is on are
// many and hold groupAWord in one row alone, so the planner weighs a rare match in a table of
// many rows, as production's searches do.
const (
	groupAProject = "GINX"
	groupAWord    = "quokka"
	// groupAQuery is groupAWord as a tsquery's text, what q.tsq and the related-item check's
	// lexemes make of it, which a candidate function is bound to.
	groupAQuery = "'" + groupAWord + "'"
	// groupARows is how many rows a fixture writes of the table an index is on.
	groupARows = 2000
	// groupAEvents is how many events groupAEventRows writes: on groupARows of them the planner
	// reads the window's events of a person through events_person_words_with_declines, by time
	// alone, and keeps the session's, the plan sessionanswers' comment names for a window that
	// holds few of a person's events, not the plan of production's window. The price of that read
	// by time grows with the events and that of a read of events_person_words_destinations does
	// not, so the first is the cheaper at groupARows events and the second at groupAEvents.
	groupAEvents = 10000
	// groupAFewEvents is the events of a window that holds few of a person's events, which the
	// planner reads through either index of personWordsKeyedBy under the read's keys.
	groupAFewEvents = 200
	// groupAAsk is the ask whose ask.answered event groupAAnsweredEventRows writes first.
	groupAAsk = "00000000-0000-4000-8000-000000000001"
	// groupADocument is the first document groupADocumentRows writes, the one holding groupAWord.
	groupADocument = "00000000-0000-4000-8000-000000000001"
	// groupATopic is the session topic groupAEventRows published its first event to.
	groupATopic = "agent.ginx-reader"
	// groupAModel is the embedder identity groupAEmbeddingRows' vectors carry.
	groupAModel = "ginx-test-model"
)

var (
	// groupAViewer is the viewer of every group A and B EXPLAIN: open and seeing GINX in a
	// deployment that holds a private project, so no policy takes its fast path.
	groupAViewer = model.Viewer{Open: true, Sees: []string{groupAProject}, AnyPrivate: true}
	// groupACut is the cut the reads at a past time are explained at, after every fixture row,
	// and groupASince the start of the session answers' window, before every fixture event.
	groupACut   = time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)
	groupASince = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)
	// groupASearchArguments bind search's keyword statement at a cut for groupAWord over every
	// project, as runKeywordSearch binds them.
	groupASearchArguments = searchQueryArguments(searchParameters{text: groupAWord, limit: searchDefaultLimit, viewer: groupAViewer})
	// groupASearchAtACut is search's keyword statement at groupACut as the store sends it.
	groupASearchAtACut = inventoryAtCut(searchAsOfQuery(store.TextVersions{Cut: groupACut}, false, searchKinds(0)), groupACut)
	// groupALaterVersionAtACut is groupASearchAtACut over groupALaterVersionRows, with the later
	// version of each version its words match read through dispatch_text_version_later_at
	// (store.TextVersions.Holds).
	groupALaterVersionAtACut = &indexExplain{fixture: groupAFixture(groupALaterVersionRows), statement: groupASearchAtACut,
		arguments: groupASearchArguments, viewer: groupAViewer, candidates: "dispatch_text_version_later_at"}
	// groupALaterVersionRows writes groupARows comments of GINX-1 into the keyword table, the
	// first holding groupAWord, each with groupALaterVersions versions a day apart, the newest a
	// day before now, as production's table holds each edit of an item. At a cut after every
	// version of an item, the plan made for the arguments' values prices the primary key and
	// search_text_versions_item_start alike; the lookup runs its generic plan, made for no cut,
	// which reads the item's index.
	groupALaterVersionRows = fmt.Sprintf(`insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'comment', '00000000-0000-4000-8000-' || lpad(n::text, 12, '0'), '%[1]s-1', '%[1]s', n * 10 + s, s,
		       now() - (%[4]d + 1 - s) * interval '1 day', v.body, 'event', to_tsvector('english', v.body)
		from generate_series(1, %[3]d) n cross join generate_series(1, %[4]d) s
		cross join lateral (select case when n = 1 then 'A %[2]s remark' else 'Routine remark ' || n end as body) v`,
		groupAProject, groupAWord, groupARows, groupALaterVersions)
	groupALaterVersions = 5
	// groupAProbeArguments bind relatedProbeSQL as probeRelatedCandidates binds it for GINX and
	// groupAWord, excluding nothing.
	groupAProbeArguments = []any{groupAProject, []string{groupAWord}, "", (*string)(nil)}
	// groupARelatedArguments bind relatedKeywordQuery as relatedSearch binds it for GINX and
	// groupAWord, the acting credential and then the caller's viewer last.
	groupARelatedArguments = []any{groupAQuery, groupAProject, suggestionSearchDepth, groupAWord, headlineOptions, 0,
		contracts.SearchKindDepth, searchFusionK, []string{groupAWord}, []float64{2.5}, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(groupAViewer)}
	// groupADuplicateArguments bind duplicateScoreQuery as the near-copy gate binds it for a new
	// issue of GINX titled with groupAWord.
	groupADuplicateArguments = []any{groupAProject, []string{groupAWord}, []float64{2.5}, []string{}, 0.5,
		"The " + groupAWord + " survey"}
)

// sessionAnswersDestinationArm is sessionanswers' destination arm as its query writes it
// (destinationPredicate, which this package cannot reach), $1 the window's start and $2 the
// session's topic: the events of the candidate function read by id under row security. That
// package's own plan test explains the read's whole text
// (TestTheAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex).
const sessionAnswersDestinationArm = `select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution
		from events e
		where e.id in (select found.id from dispatch_person_words_to($2::text, $1::timestamptz) found)`

// sessionAnswersDestinationArmAtCut is that arm as cutQuery writes it, $3 the cut, as the store
// sends it at groupACut: the events of the cut's candidate function, bounded by the cut too, read
// by id under row security in the events shadow. That package's
// TestTheCutAnswersReadBoundsPublicationEvidenceByTopicAndWindow explains the read's whole text.
var sessionAnswersDestinationArmAtCut = inventoryAtCut(`select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution
		from events e
		where e.id in (select found.id from dispatch_person_words_to_at_cut($2::text, $1::timestamptz, $3::timestamptz) found)
		  and e.published_at <= $3::timestamptz`, groupACut)

// sessionAnswersAnswerEvents is sessionanswers' answer_events as its query writes it
// (itemSources), $1 the ids of the asks the read's own events name: the events of the owner
// lookup read by id under row security.
const sessionAnswersAnswerEvents = `select e.payload->>'id' as id, e.actor, e.payload->'answer' as answer
		from events e
		where e.id in (select found.id from dispatch_ask_answered_events($1::text[]) found)`

// sessionAnswersFailedReceipts is sessionanswers' failed_receipt_ids as its command-capable query
// writes it (failedReceiptEvents, which this package cannot reach), $1 the session and $2 the
// window's start: the events of the candidate function read by id under row security. That
// package's own plan test explains the read's whole text
// (TestTheAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex).
const sessionAnswersFailedReceipts = `select distinct e.payload->>'message_id' as id
		from events e
		where e.id in (select found.id from dispatch_session_failed_deliveries($1::text, $2::timestamptz - interval '1 hour') found)`

// sessionAnswersFailedReceiptsAtCut is that arm as the command-capable cutQuery writes it, $3 the
// cut, as the store sends it at groupACut: the events of the cut's candidate function, bounded by
// the cut too, read by id under row security in the events shadow.
var sessionAnswersFailedReceiptsAtCut = inventoryAtCut(`select distinct e.payload->>'message_id' as id
		from events e
		where e.id in (select found.id from dispatch_session_failed_deliveries_at_cut($1::text, $2::timestamptz - interval '1 hour', $3::timestamptz) found)`, groupACut)

// keywordCandidateReaders are the related-item check's readers of one kind's GIN index: its
// probe of unknown words (relatedProbeSQL) and its keyword stage, whose arms
// relatedCoordinationRank ranks, each reading the kind's matches through candidates over fixture.
// The present search reads BM25 indexes of search_items instead.
func keywordCandidateReaders(candidates string, fixture []string) []indexReader {
	return []indexReader{
		{at: "api/related_terms.go const relatedProbeSQL", form: indexFormOwnerCandidates,
			explain: groupAExplain(fixture, relatedProbeSQL, groupAProbeArguments, candidates, groupAProject)},
		{at: "api/related_statements.go relatedCoordinationRank", form: indexFormOwnerCandidates,
			explain: groupAExplain(fixture, relatedKeywordQuery, groupARelatedArguments, candidates, groupAProject)},
	}
}

// groupAExplain is the EXPLAIN of a read of F3 over fixture: statement bound to arguments, whose
// candidate function candidates the read binds to groupAQuery and project.
func groupAExplain(fixture []string, statement string, arguments []any, candidates, project string) *indexExplain {
	return &indexExplain{fixture: fixture, statement: statement, arguments: arguments, viewer: groupAViewer,
		candidates: candidates, candidateArguments: []any{groupAQuery, project}}
}

// inventoryAtCut is statement as the store sends it at cut: with the shadow of each table it names
// (asof.Bind). It panics rather than fails a test, since the inventory's package-level EXPLAINs
// bind their statements before any test runs; boundAtCut (issue_as_of_candidates_test.go) is the
// form a test calls.
func inventoryAtCut(statement string, cut time.Time) string {
	bound, err := asof.Bind(statement, asof.CutAt(cut))
	if err != nil {
		panic(fmt.Sprintf("bind a statement of the index inventory at %s: %v", cut, err))
	}
	return bound
}

// groupAFixture is fixture after GINX's own row.
func groupAFixture(fixture ...string) []string {
	return append([]string{`insert into projects (key, name, default_assignee) values ('` + groupAProject + `', 'Gin index', 'alice')`}, fixture...)
}

// groupAPendingListMoved moves the pending list of the GIN index named index into the index, as
// autovacuum moves production's. An index with fastupdate on holds the entries of the rows a
// transaction writes in its pending list, which the planner prices as read whole on every scan,
// so a fixture written in the EXPLAIN's own transaction would weigh a list of every fixture row
// where production's index holds few; issues_search, search_text_versions_search and
// events_person_words_destinations keep none (fastupdate off).
func groupAPendingListMoved(index string) string {
	return `select gin_clean_pending_list('` + index + `'::regclass)`
}

// groupAIssueRows writes count issues of GINX, GINX-1 the one titled with groupAWord.
func groupAIssueRows(count int) string {
	return fmt.Sprintf(`insert into issues (key, project_key, number, title, created_by, rank)
		select '%[1]s-' || n, '%[1]s', n, case when n = 1 then 'The %[2]s survey' else 'Routine survey ' || n end,
		       '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series(1, %[3]d) n`, groupAProject, groupAWord, count)
}

// groupAPostRows writes groupARows rows of table (comments, asks or messages) on GINX-1, whose
// text column holds groupAWord in the first alone.
func groupAPostRows(table, column string) string {
	return fmt.Sprintf(`insert into %[1]s (issue_key, author, %[2]s)
		select '%[3]s-1', '{"kind":"user","id":"alice"}', case when n = 1 then 'A %[4]s remark' else 'Routine remark ' || n end
		from generate_series(1, %[5]d) n`, table, column, groupAProject, groupAWord, groupARows)
}

var (
	// groupADocumentRows writes groupARows documents of GINX with one version each, of which
	// groupADocument's alone holds groupAWord; document_search's trigger copies each version.
	groupADocumentRows = []string{
		fmt.Sprintf(`insert into artifacts (id, project_key, slug, name, kind, created_by)
			select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, '%[1]s', 'sheet-' || n, 'Sheet ' || n || '.md', 'doc',
			       '{"kind":"user","id":"alice"}'
			from generate_series(1, %[2]d) n`, groupAProject, groupARows),
		fmt.Sprintf(`insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, '# ' || a.name || chr(10) || chr(10)
			       || case when a.id = '%[1]s' then 'The %[2]s count.' else 'Routine survey notes, ' || a.slug || '.' end || chr(10), '[]'
			from artifacts a where a.project_key = '%[3]s'`, groupADocument, groupAWord, groupAProject),
		// The candidate functions' plans join artifacts to document_search, and the EXPLAIN
		// analyzes the index's own table alone (document_search), so the fixture analyzes the two
		// it writes as well: otherwise the planner prices artifacts from whatever statistics the
		// database last took of it, and where those say it held next to nothing, it reads
		// artifacts first by its key and never asks the GIN index.
		`analyze artifacts, artifact_versions`,
	}
	// groupADocumentFixture is the documents' fixture of document_search_vector's readers.
	groupADocumentFixture = groupAFixture(append(slices.Clone(groupADocumentRows), groupAPendingListMoved("document_search_vector"))...)
	// groupAApprovalAskRows writes an open approval request on each document of GINX, naming it.
	groupAApprovalAskRows = fmt.Sprintf(`insert into asks (artifact_id, author, question, kind, approval)
		select a.id, '{"kind":"session","id":"planner"}', 'Approve ' || a.name || '?', 'approval',
		       jsonb_build_object('artifact_id', a.id::text, 'name', a.name, 'version', 1, 'requested_version', 1,
		         'documents', jsonb_build_array(jsonb_build_object('artifact_id', a.id::text, 'name', a.name, 'version', 1, 'requested_version', 1)))
		from artifacts a where a.project_key = '%s'`, groupAProject)
	// groupATextVersionRows writes groupARows versions of comments of GINX in the keyword table, the
	// first holding groupAWord.
	groupATextVersionRows = fmt.Sprintf(`insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'comment', '00000000-0000-4000-8000-' || lpad(n::text, 12, '0'), '%[1]s-1', '%[1]s', n, 1, now() - interval '1 hour', v.body, 'event',
		       to_tsvector('english', v.body)
		from generate_series(1, %[3]d) n
		cross join lateral (select case when n = 1 then 'A %[2]s remark' else 'Routine remark ' || n end as body) v`, groupAProject, groupAWord, groupARows)
	// groupAEventRows writes groupAEvents comments' events of a person on GINX-1, each published to
	// a session topic of its own, the first to groupATopic.
	groupAEventRows = groupAPersonEventRows(groupAEvents)
	// groupAEventsIndexesBuilt builds every index of events again after groupAEventRows, inside the
	// EXPLAIN's own transaction, so the planner prices events_person_words_destinations on
	// statistics of the fixture's rows alone. The planner prices a GIN index from the statistics its
	// metapage holds (its pages, entry pages, data pages and entries), which only a vacuum and a
	// build of the index write, never an analyze, and it trusts them, scaled by the index's growth,
	// while the index has grown less than 4 times since they were written. The subtests before this
	// one write events in rolled-back transactions, many of them of few keys (no destinations, one
	// created_at a transaction), and an autovacuum of events after them records an index of many
	// data pages and few entries. groupAEventRows grows that index less than 4 times, so the
	// planner trusts it, prices the window's range on created_at (a partial match of btree_gin,
	// which it counts as 100 entries) as a read of every data page, and plans the bodies of
	// dispatch_person_words_to and dispatch_person_words_to_at_cut through
	// events_person_words_with_declines. A build indexes the live rows alone, here the fixture's,
	// since the earlier subtests' rows rolled back, and writes their statistics.
	groupAEventsIndexesBuilt = `reindex table events`
	// groupAEventsAnalyzed reads the events table's statistics again after groupAEventRows, inside
	// the EXPLAIN's own transaction, so the planner weighs the table's rows and columns on the
	// fixture's, not on whatever an earlier subtest or an autovacuum left in the shared database's
	// statistics. It writes no statistics a GIN index's price reads (groupAEventsIndexesBuilt).
	groupAEventsAnalyzed = `analyze events`
	// groupAAnsweredEventRows writes groupARows ask.answered events on GINX-1, each answering an
	// ask of its own, the first groupAAsk.
	groupAAnsweredEventRows = fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
		select '%[1]s-1', n, 'ask.answered', '{"kind":"user","id":"alice"}',
		       jsonb_build_object('id', '00000000-0000-4000-8000-' || lpad(n::text, 12, '0'), 'answer', jsonb_build_object('text', 'Yes', 'user', 'alice')), false
		from generate_series(1, %[2]d) n`, groupAProject, groupARows)
	// groupAEmbeddingRows writes a few issue vectors of groupAModel.
	groupAEmbeddingRows = fmt.Sprintf(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
		select 'issue', '%[1]s-' || n, 'Routine survey ' || n, 'h' || n, 'h' || n, '%[2]s', array_fill(0.01::real, array[%[3]d])::vector
		from generate_series(1, 20) n`, groupAProject, groupAModel, embed.Dimension)
)

// groupAPersonEventRows writes count comments' events of a person on GINX-1, each published to a
// session topic of its own, the first to groupATopic.
func groupAPersonEventRows(count int) string {
	return fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at, published_destinations)
		select '%[1]s-1', n, 'comment.created', '{"kind":"user","id":"alice"}', '{}', false, now() - interval '1 hour', now(),
		       array[case when n = 1 then '%[2]s' else 'agent.ginx-other-' || n end]
		from generate_series(1, %[3]d) n`, groupAProject, groupATopic, count)
}

// groupAFewWordsRead is sessionanswers' destination arm over a window that holds few of a
// person's events (groupAFewEvents), whose candidate function, dispatch_person_words_to, reads
// them through either index of personWordsKeyedBy under the read's keys: the planner prices the
// two near each other on so few events, and which one it takes moves with the statistics the
// database holds. indexDisposition names it as a reader of both.
var groupAFewWordsRead = indexReader{at: "sessionanswers/sessionanswers.go destinationPredicate, over a window of few of a person's events", form: indexFormOwnerCandidates,
	explain: &indexExplain{fixture: groupAFixture(groupAIssueRows(1), groupAPersonEventRows(groupAFewEvents)), statement: sessionAnswersDestinationArm,
		arguments: []any{groupASince, groupATopic}, viewer: groupAViewer,
		candidates: "dispatch_person_words_to", candidateArguments: []any{groupATopic, groupASince}, keyedBy: personWordsKeyedBy}}

// personWordsKeyedBy are the two indexes that serve dispatch_person_words_to's read of a person's
// events in a window under the read's keys, each with the key columns its Index Cond must name:
// events_person_words_with_declines, whose predicate is a person's events of the five types, by
// the window's start (created_at); and events_person_words_destinations (20261125131000), of the
// same events, by the containment of the session's topic (published_destinations) and the
// window's start.
var personWordsKeyedBy = map[string][]string{
	"events_person_words_with_declines": {"created_at"},
	"events_person_words_destinations":  {"published_destinations", "created_at"},
}

// requireReadKeyedBy fails t unless plan reads its rows only through the indexes of keyedBy, each
// read with every key column keyedBy names for its index in its Index Cond: a Seq Scan, a read
// through another index, and a read of one of them with a key left to a Filter each fail it,
// naming subject and printing planJSON. It answers the first keyed read, and nil where it failed.
func requireReadKeyedBy(t testing.TB, plan indexPlanNode, keyedBy map[string][]string, subject, planJSON string) *indexPlanNode {
	t.Helper()
	var keyed *indexPlanNode
	failed := false
	indexes := slices.Sorted(maps.Keys(keyedBy))
	plan.find(func(node indexPlanNode) bool {
		switch {
		case node.NodeType == "Seq Scan":
			t.Errorf("%s reads %s by a Seq Scan, through none of %v under its keys:\n%s", subject, node.RelationName, indexes, planJSON)
			failed = true
		case node.IndexName == "":
		default:
			columns, ok := keyedBy[node.IndexName]
			if !ok {
				t.Errorf("%s reads %s, none of %v:\n%s", subject, node, indexes, planJSON)
				failed = true
				return false
			}
			for _, column := range columns {
				if !regexp.MustCompile(`\b` + regexp.QuoteMeta(column) + `\b`).MatchString(node.IndexCond) {
					t.Errorf("%s reads %s with its key %s outside its Index Cond, as a Filter:\n%s", subject, node, column, planJSON)
					failed = true
				}
			}
			if keyed == nil {
				keyed = &node
			}
		}
		return false
	})
	if failed {
		return nil
	}
	if keyed == nil {
		t.Errorf("%s reads through none of %v:\n%s", subject, indexes, planJSON)
	}
	return keyed
}

// requirePersonWordsControlsFail holds requireReadKeyedBy to refusing two plans of
// groupAFewWordsRead's corpus, each in the EXPLAIN's own transaction, which it rolls back: the
// body of dispatch_person_words_to read as the request role, under events' row security, which
// leaves the topic's containment to a Filter, with its window's start written as an expression no
// index keys, so that key is a Filter too, and sequential scans off, so that the plan reads an
// index of personWordsKeyedBy with its keys as Filters; and the body as the function runs it with
// both indexes of personWordsKeyedBy dropped, which leaves the read no index under its keys.
func requirePersonWordsControlsFail(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	explain := groupAFewWordsRead.explain
	ctx := context.Background()
	tx, rollback := database.begin(t, append(slices.Clone(explain.fixture), "analyze events"), explain.viewer)
	defer rollback()
	var body string
	if err := tx.QueryRow(ctx, `select p.prosrc from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = $1`,
		explain.candidates).Scan(&body); err != nil {
		t.Fatalf("read the body of %s: %v", explain.candidates, err)
	}
	const windowStart = "e.created_at >= $2"
	if !strings.Contains(body, windowStart) {
		t.Fatalf("the body of %s holds no %q to move to a Filter:\n%s", explain.candidates, windowStart, body)
	}
	refused := func(subject string, plan indexPlanNode, planJSON string) {
		t.Helper()
		explaintest.RequireControlFails(t, subject, "the control", "a read under its keys from a read with a key as a Filter or through no index of the read",
			json.RawMessage(planJSON), func(tb testing.TB) { requireReadKeyedBy(tb, plan, personWordsKeyedBy, subject, planJSON) })
	}
	setLocalRole(t, tx, store.RequestRole)
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}
	plan, planJSON := explainedPlan(t, tx, strings.Replace(body, windowStart, "e.created_at + interval '0 seconds' >= $2", 1), explain.candidateArguments, "")
	if plan.find(func(node indexPlanNode) bool { _, ok := personWordsKeyedBy[node.IndexName]; return ok }) == nil {
		t.Fatalf("the read of a person's words with its keys as Filters reads no index of %v, so it shows no key as a Filter:\n%s", slices.Sorted(maps.Keys(personWordsKeyedBy)), planJSON)
	}
	refused("the read of a person's words under the request role with its keys as Filters", plan, planJSON)
	setLocalRole(t, tx, "none")
	if _, err := tx.Exec(ctx, "set local enable_seqscan = default"); err != nil {
		t.Fatalf("restore sequential scans: %v", err)
	}
	if _, err := tx.Exec(ctx, "drop index events_person_words_with_declines, events_person_words_destinations"); err != nil {
		t.Fatalf("drop the indexes of a person's words in the controls' transaction: %v", err)
	}
	plan, planJSON = decodedIndexPlan(t, lookupBodyExplained(t, tx, explain.candidates, explain.candidateArguments))
	refused("the read of a person's words with both its indexes dropped", plan, planJSON)
}

// requireSessionWritesControlsFail holds requireReadKeyedBy, over groupDSessionWritesFixture, to
// passing the walk of the count's lookup as the lookup runs it, as its owner, keyed by the issue
// and the session, and to refusing the planted control: the same walk run by the count's statement
// itself, without the lookup, under events' row security. There actor->>'id', the session's key of
// events_issue_session_writes, is not leakproof, so the planner reads that index by the issue alone
// and leaves the session to a Filter, or reads events another way, and the walk reads every
// session's writes on the issue after the person's event, past the cap. Both are explained in one
// transaction of the request store under the fixture's viewer, which is rolled back.
func requireSessionWritesControlsFail(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	explain := groupDSessionWrites
	ctx := context.Background()
	tx, rollback := database.begin(t, append(slices.Clone(explain.fixture), "analyze events"), explain.viewer)
	defer rollback()
	var body string
	if err := tx.QueryRow(ctx, `select p.prosrc from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = $1`,
		explain.candidates).Scan(&body); err != nil {
		t.Fatalf("read the body of %s: %v", explain.candidates, err)
	}
	walk, walkJSON := decodedIndexPlan(t, lookupBodyExplained(t, tx, explain.candidates, explain.candidateArguments))
	subject := "the walk of " + explain.candidates + " as its owner runs it"
	if keyed := requireReadKeyedBy(t, walk, sessionWritesKeyedBy, subject, walkJSON); keyed != nil {
		t.Logf("%s keeps its keys: %s", subject, keyed)
	}
	setLocalRole(t, tx, store.RequestRole)
	control := "the walk of " + explain.candidates + " run by the count's statement itself, without the lookup, under row security"
	plan, planJSON := explainedPlan(t, tx, "select count(*) from ("+body+") writes", explain.candidateArguments, "")
	explaintest.RequireControlFails(t, control, "the control", "a walk keyed by the issue and the session from one that leaves the session to a Filter under row security",
		json.RawMessage(planJSON), func(tb testing.TB) { requireReadKeyedBy(tb, plan, sessionWritesKeyedBy, control, planJSON) })
}

// plainIndexCondition is what plainIndexConditions holds of one statement of group I: its form,
// and the EXPLAIN that shows it keeps the plain index under the request role.
type plainIndexCondition struct {
	form indexForm
	// explain is the EXPLAIN of a statement that keeps a plain index, nil for an owner read and
	// for system work.
	explain *indexExplain
	why     string
}

// groupIYourOpenAsks is the EXPLAIN of computeWriteAdvice's read of a session's open asks on an
// issue (yourOpenAsksStatement): an ask a session of its own number wrote on each of groupCRows
// issues, read for the issue and the session of groupCRead's number.
var groupIYourOpenAsks = &indexExplain{viewer: groupCViewer, statement: yourOpenAsksStatement,
	arguments: []any{groupCTextEnd, groupDSession, []string{}, adviceOpenAskLimit, []string{}},
	fixture: append(slices.Clone(groupCFixture[:2]),
		fmt.Sprintf(`insert into asks (issue_key, author, question)
			select '%[1]s-' || n, jsonb_build_object('kind', 'session', 'id', 'agent-' || n), 'Question ' || n from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
		`analyze issues, asks`)}

// groupIAskRewrites is the EXPLAIN of the read of the rewrites of asks (askRewritesStatement,
// through queueAskRewrites and readAskRewrites) for the ask of groupCRead's number, over
// groupDFixture, which holds an ask.edited of each fixture ask.
var groupIAskRewrites = groupDStatement(askRewritesStatement, []string{groupCAsk}, intervalOf(askRewriteBound()))

// planRead is one read of a base table that a statement of group I names in its plan
// (indexExplain.reads), by the identity EXPLAIN gives it: the relation it scans; the alias the plan
// prints for it, which EXPLAIN makes unique across the whole plan, numbering a repeated alias (m,
// m_1, m_2) in the order of the plan's range table; and the CTE whose plan holds it, as the plan
// names it ("CTE <name>"), empty for the statement's own plan. PostgreSQL folds a WITH query that
// is not recursive, calls no volatile function and is referenced once into the query that
// references it (the documentation of WITH queries, "Common Table Expression Materialization"),
// so the read of such a CTE is in the plan of the query it is folded into. what says which read of
// the statement it is.
type planRead struct {
	what, relation, alias, cte string
	// sameAsOwner holds the read under dispatch_app to the read the owner makes: the same node
	// through the same indexes, or the same full read where the owner reads its table whole. Unset,
	// the owner must read it through an index with an Index Cond, which its fixture is sized for,
	// and dispatch_app must read it through each such index with an Index Cond too.
	sameAsOwner bool
}

// groupIThreadReplies is how many replies groupIUserAgentStatesFixture writes under each fixture
// person's direct message, and groupIPersonRows how many read marks, Clears and pins it writes of
// each fixture person.
const (
	groupIThreadReplies = 20
	groupIPersonRows    = 10
)

// groupIUserAgentStatesFixture is groupDFixture, in which each fixture person sent a direct message
// to the session of its own number (a root dispatch_person_direct_roots answers), with a thread of
// groupIThreadReplies replies by that session under each such message, each reply answering the
// one before it and the first the message itself; groupIPersonRows read marks, Clears and pins of
// each fixture person, the first of each for that session; and a read by id of the first half of
// each thread's replies. So each read of groupIUserAgentStatesReads finds rows of the person of
// groupCRead's number, a few of the many its table holds - messages holds 44,000 rows, and each of
// user_agent_read, user_agent_state, user_agent_pin and user_agent_reply_read 20,000 - and a read
// that no index serves reads them all.
var groupIUserAgentStatesFixture = append(slices.Clone(groupDFixture[:len(groupDFixture)-1]),
	fmt.Sprintf(`insert into messages (id, author, body, target, in_reply_to)
		select ('00000000-0000-4000-7000-' || lpad((n * 100 + j)::text, 12, '0'))::uuid,
		       jsonb_build_object('kind', 'session', 'id', 'agent-' || n), 'Answer ' || j, 'session:agent-' || n,
		       case when j = 1 then ('00000000-0000-4000-9000-' || lpad(n::text, 12, '0'))::uuid
		            else ('00000000-0000-4000-7000-' || lpad((n * 100 + j - 1)::text, 12, '0'))::uuid end
		from generate_series(1, %[1]d) n cross join generate_series(1, %[2]d) j`, groupCRows, groupIThreadReplies),
	fmt.Sprintf(`insert into user_agent_read (login, session_id, read_through)
		select 'user-' || n, case when g = 1 then 'agent-' || n else 'agent-' || n || '-' || g end, now() - interval '1 hour'
		from generate_series(1, %[1]d) n cross join generate_series(1, %[2]d) g`, groupCRows, groupIPersonRows),
	fmt.Sprintf(`insert into user_agent_state (login, session_id, cleared_before)
		select 'user-' || n, case when g = 1 then 'agent-' || n else 'agent-' || n || '-' || g end, now() - interval '2 hours'
		from generate_series(1, %[1]d) n cross join generate_series(1, %[2]d) g`, groupCRows, groupIPersonRows),
	fmt.Sprintf(`insert into user_agent_pin (login, session_id, pinned_at)
		select 'user-' || n, case when g = 1 then 'agent-' || n else 'agent-' || n || '-' || g end, now() - interval '1 day'
		from generate_series(1, %[1]d) n cross join generate_series(1, %[2]d) g`, groupCRows, groupIPersonRows),
	fmt.Sprintf(`insert into user_agent_reply_read (login, session_id, reply_id)
		select 'user-' || n, 'agent-' || n, ('00000000-0000-4000-7000-' || lpad((n * 100 + j)::text, 12, '0'))::uuid
		from generate_series(1, %[1]d) n cross join generate_series(1, %[2]d) j`, groupCRows, groupIThreadReplies/2),
	groupDFixture[len(groupDFixture)-1],
	`analyze user_agent_read, user_agent_state, user_agent_pin, user_agent_reply_read`)

// groupIUserAgentStatesReads are the reads of base tables under userAgentStatesQuery's CTEs, each
// as EXPLAIN names it. direct_thread is recursive and the statement reads direct_marks twice, so
// each is a CTE plan of its own; direct_roots, unread_direct_replies, unread and pinned are each
// read once, so PostgreSQL folds each into the query that reads it: direct_roots into
// direct_thread's first arm, unread_direct_replies into unread, and unread and pinned into the
// statement. The plan's range table lists direct_thread's first arm's own messages m first, then
// direct_roots' m, which the folding appends to that arm (m_1), then the recursive arm's (m_2).
// unread reads no base table, direct_roots' read of dispatch_person_direct_roots is the read of F3
// that indexDisposition's messages_direct_roots row holds, and the full join's coalesce, which is
// never a probe, is no read.
var groupIUserAgentStatesReads = []planRead{
	{what: "direct_roots' read of each root dispatch_person_direct_roots answers, by its id (m.id = found.id)",
		relation: "messages", alias: "m_1", cte: "CTE direct_thread"},
	{what: "direct_thread's read of each root's replies (m.in_reply_to = direct_roots.root_id)",
		relation: "messages", alias: "m", cte: "CTE direct_thread"},
	{what: "direct_thread's recursive read of each reply's replies (m.in_reply_to = direct_thread.id)",
		relation: "messages", alias: "m_2", cte: "CTE direct_thread"},
	{what: "direct_marks' read of the person's read marks (login = $1)",
		relation: "user_agent_read", alias: "user_agent_read", cte: "CTE direct_marks"},
	{what: "direct_marks' read of the person's Clears (login = $2)",
		relation: "user_agent_state", alias: "user_agent_state", cte: "CTE direct_marks"},
	{what: "unread_direct_replies' read of the replies the person read by id (login = $1 and reply_id = direct_thread.id)",
		relation: "user_agent_reply_read", alias: "user_agent_reply_read"},
	{what: "pinned's read of the person's pins (login = $1)",
		relation: "user_agent_pin", alias: "user_agent_pin"},
}

// groupIUserAgentStates is the EXPLAIN of loadUserAgentStates' read of a person's per-session
// state (userAgentStatesQuery) for the person of groupCRead's number, over
// groupIUserAgentStatesFixture, as the owner and under dispatch_app, each read of a base table
// under the statement's CTEs named (groupIUserAgentStatesReads).
var groupIUserAgentStates = &indexExplain{fixture: groupIUserAgentStatesFixture, viewer: groupCViewer,
	statement: userAgentStatesQuery, arguments: unreadDirectRepliesArgs(groupDPerson, nil), reads: groupIUserAgentStatesReads}

// groupIPendingSubscriptionRemovalFixture is groupDFixture with three subscription.remove_requested
// events on each fixture issue, each pending as its request writes it: the first and the second of
// the session of the issue's number, the first answered by a subscription.removed that names it
// (request_event_id) and the second answered by none, and a third of another session, answered.
// So e, the read of the pending request by its owner, finds on the issue of groupCRead's number the
// second request of the session of that number, among 28,000 events, and completed, the read of
// the subscription.removed events in its not exists, reads 4,000 of them, by an expression no index
// keys.
var groupIPendingSubscriptionRemovalFixture = append(slices.Clone(groupDFixture[:len(groupDFixture)-1]),
	fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
		select '%[1]s-' || n, 80000 + r, 'subscription.remove_requested', '{"kind":"user","id":"alice"}',
		       jsonb_build_object('session_id', case when r < 3 then 'agent-' || n else 'agent-' || n || '-other' end,
		                          'topics', jsonb_build_array('issue'), 'pending', true), false
		from generate_series(1, %[2]d) n cross join generate_series(1, 3) r`, groupCProject, groupCRows),
	`insert into events (issue_key, seq, type, actor, payload, notify)
		select r.issue_key, r.seq + 10000, 'subscription.removed', r.actor,
		       jsonb_build_object('session_id', r.payload ->> 'session_id', 'topics', r.payload -> 'topics', 'pending', false, 'request_event_id', r.id), false
		from events r where r.type = 'subscription.remove_requested' and r.seq <> 80002`,
	groupDFixture[len(groupDFixture)-1])

// groupIPendingSubscriptionRemoval is the EXPLAIN of pendingSubscriptionRemoval's read of the
// subscription removal the session of groupCRead's number has pending on the issue of that number,
// the statement the read sends, over groupIPendingSubscriptionRemovalFixture, as the owner and
// under dispatch_app, each of its two reads of events named: e, the pending request, which its own
// owner predicate keys, and completed, the subscription.removed events of its not exists, which
// no index keys by (payload ->> 'request_event_id')::bigint, the expression it is compared on, and
// which is held to the read the owner makes of it.
var groupIPendingSubscriptionRemoval = &indexExplain{fixture: groupIPendingSubscriptionRemovalFixture, viewer: groupCViewer, holding: "subscription.remove_requested",
	record: func(ctx context.Context, q store.Queryer) error {
		batches, ok := q.(queryer)
		if !ok {
			return fmt.Errorf("the recorded transaction %T sends no batch", q)
		}
		_, err := (&server{}).pendingSubscriptionRemoval(ctx, batches, issueOwner(groupCTextEnd), groupDSession, nil)
		return err
	},
	reads: []planRead{
		{what: "the read of the pending subscription.remove_requested event by its owner (e.issue_key = $1)",
			relation: "events", alias: "e"},
		{what: "the not exists' read of the subscription.removed events ((completed.payload ->> 'request_event_id')::bigint = e.id)",
			relation: "events", alias: "completed", sameAsOwner: true},
	}}

// groupISearchAtACut is the EXPLAIN of search's meaning statement at groupACut as the store sends
// it (searchAsOfMeaningQuery, bound by asof.Bind) for groupAWord over every project, reading each
// post kind whole, over groupISearchAtACutFixture. Its window tests (searchAsOfMeaningBody)
// compared a version's id and a graph node's with `c.id::text`, `k.id::text` and `m.id::text`, the
// three conditions of group I the search found there, until F1 had each test compare the window's
// own item and item_text (searchAsOfWindows). Hidden nodes are now read in hashed sets once per
// statement, and ask/message item maps scan their posts once. requireSearchAtACutWindowTestsKeyed
// checks those shared reads separately from every window's keyed lookups, and
// requireSearchAtACutPostsKeyed holds its keyword legs' read of each matched post to the post's
// key. The page, the meaning arms and text_posts each read the posts' primary keys, so each row of
// indexDisposition that reads this plan searches only the part of it its read is in (judgedIn).
var groupISearchAtACut = &indexExplain{viewer: groupCViewer, fixture: groupISearchAtACutFixture,
	statement: groupISearchAtACutStatement(false),
	arguments: searchMeaningQueryArguments(searchParameters{text: groupAWord, limit: searchDefaultLimit, viewer: groupCViewer}, queryVector(), groupAModel)}

// groupISearchAtACutSince is groupISearchAtACut for a search that narrows by updated_since
// (groupASince, before every fixture row), which reads each post kind whole too. The message arm
// at the cut reads a message by its key only in that filter: its edited_at at the cut, from the
// messages shadow by the window's item (searchAsOfPostFilters, searchAsOfEditedAt), since its item
// map reads every message of its scope once (searchAsOfPostWindows). The meaning statement inlines
// q (searchQOpener), so in the plan for a search with no date filter the planner folds the filter
// to true (searchAsOfWrittenSince) and drops that read with it, and no message is read by a key.
// In this search's plan the keyword legs read messages_pkey too, text_posts for each matched
// message and the keyword message arm's own updated_since filter (searchAsOfPostArms) for its
// edited_at at the cut, so the filter's row searches the meaning arm's walk alone
// (CTE meaning_message_walk), which holds the arm's item map and its filter.
var groupISearchAtACutSince = &indexExplain{viewer: groupCViewer, fixture: groupISearchAtACutFixture,
	statement: groupISearchAtACutStatement(false),
	arguments: searchMeaningQueryArguments(searchParameters{text: groupAWord, since: &groupASince, limit: searchDefaultLimit, viewer: groupCViewer}, queryVector(), groupAModel)}

// groupISearchAtACutStatement is search's meaning statement at groupACut as the store sends it,
// for a search that ranks each post kind first (ranksFirst) or for one that reads them whole.
func groupISearchAtACutStatement(ranksFirst bool) string {
	return inventoryAtCut(searchAsOfMeaningQuery(store.TextVersions{Cut: groupACut}, ranksFirst, searchKinds(0)), groupACut)
}

// groupISearchAtACutFixture is REFX with groupCRows issues, documents, asks, comments and
// messages (groupCFixture's first rows), each post moved to the issue of its own number, a version
// of each document, a version at the cut of each issue, ask, comment and message in the keyword
// table, a graph node of each, an issue.created event of each issue, which the message arm's
// test that a window's issue exists at the cut reads (asof.IssueAtCut), and twenty windows of
// each meaning arm's kind embedded before the cut with groupAModel: every table a window test
// reads (searchAsOfWindows) holds many rows, so a test keyed on one item is a rare match, as
// production's are, and a read no key serves is a read of every row. A post of each issue, as
// production's posts spread over its issues, rather than every post on REFX-1, the issue whose
// key sorts first: there the planner read a post's issue by a merge join over issues_pkey with no
// Index Cond, which stops at the first key.
var groupISearchAtACutFixture = append(slices.Clone(groupCFixture[:6]),
	`update asks set issue_key = '`+groupCProject+`-' || right(id::text, 12)::int`,
	`update comments set issue_key = '`+groupCProject+`-' || right(id::text, 12)::int`,
	`update messages set issue_key = '`+groupCProject+`-' || right(id::text, 12)::int`,
	fmt.Sprintf(`insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, 1, '# ' || a.name, '[]' from artifacts a where a.project_key = '%s'`, groupCProject),
	fmt.Sprintf(`insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'issue', '%[1]s-' || n, '%[1]s-' || n, '%[1]s', n, 1, now() - interval '1 hour', 'Reference survey ' || n, 'event',
		       to_tsvector('english', 'Reference survey ' || n)
		from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
	groupCRowsOf(`insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'ask', %[2]s::text, '%[1]s-' || n, '%[1]s', n, 1, now() - interval '1 hour', 'Question ' || n, 'event', to_tsvector('english', 'Question ' || n)
		from generate_series(1, %[3]d) n`, "a"),
	groupCRowsOf(`insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'comment', %[2]s::text, '%[1]s-' || n, '%[1]s', n, 1, now() - interval '1 hour', 'Remark ' || n, 'event', to_tsvector('english', 'Remark ' || n)
		from generate_series(1, %[3]d) n`, "c"),
	groupCRowsOf(`insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'message', %[2]s::text, '%[1]s-' || n, '%[1]s', n, 1, now() - interval '1 hour', 'Note ' || n, 'event', to_tsvector('english', 'Note ' || n)
		from generate_series(1, %[3]d) n`, "e"),
	fmt.Sprintf(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'issue', i.key, 'issue', 'project', 'live', now(), '{}'::jsonb, 0 from issues i where i.project_key = '%[1]s'
		union all
		select 'artifact', a.ref_key, 'artifact', 'project', 'live', now(), '{}'::jsonb, 0 from artifacts a where a.project_key = '%[1]s'
		union all
		select 'ask', k.id::text, 'ask', 'project', 'live', now(), '{}'::jsonb, 0 from asks k
		union all
		select 'comment', c.id::text, 'comment', 'project', 'live', now(), '{}'::jsonb, 0 from comments c
		union all
		select 'message', m.id::text, 'message', 'project', 'live', now(), '{}'::jsonb, 0 from messages m
		on conflict (kind, id) do nothing`, groupCProject),
	fmt.Sprintf(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select w.kind, w.id, 'Window ' || n, 'h' || n, 'h' || n, '%[2]s', array_fill(0.01::real, array[%[3]d])::vector,
		       now() - interval '1 hour', array['b1'], '%[1]s'
		from generate_series(1, 20) n
		cross join lateral (values
			('issue', '%[1]s-' || n),
			('%[4]s', '00000000-0000-4000-b000-' || lpad(n::text, 12, '0') || '#b1'),
			('comment_block', 'comment/00000000-0000-4000-c000-' || lpad(n::text, 12, '0') || '#b1'),
			('ask_part', 'ask/00000000-0000-4000-a000-' || lpad(n::text, 12, '0') || '#q'),
			('message_block', 'message/00000000-0000-4000-e000-' || lpad(n::text, 12, '0') || '#b1')) w(kind, id)
		on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
			embedded_hash = excluded.embedded_hash, model = excluded.model, embedding = excluded.embedding,
			embedded_at = excluded.embedded_at, covers = excluded.covers, project_key = excluded.project_key`,
		groupCProject, groupAModel, embed.Dimension, refs.DocumentWindowKind),
	fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
		select i.key, 1, 'issue.created', '{"kind":"user","id":"alice"}', jsonb_build_object('key', i.key, 'title', i.title, 'status', i.status), false
		from issues i where i.project_key = '%s'`, groupCProject),
	`analyze projects, issues, artifacts, artifact_versions, asks, comments, messages, search_text_versions, graph_nodes, embeddings, events`)

// groupISearchAtACutDeletedFixture is groupISearchAtACutFixture with each comment and message of
// an even number marked deleted, groupCRows/2 of each table, so comments_deleted and
// messages_deleted, which hold the deleted posts alone, hold as many rows. The anti-join of a
// search at a cut that ranks first (searchAsOfBoundedPosts, CTE text_standing) can then probe such
// an index by a matched post's key, where its condition compares the key with a plain column, for
// less than reading the whole index, each row of it under the table's policy. Over an empty index
// the planner may read it whole whatever the condition, which leaves the condition's form unseen.
var groupISearchAtACutDeletedFixture = append(slices.Clone(groupISearchAtACutFixture),
	`update comments set deleted_at = now() - interval '1 hour', deleted_by = '{"kind":"user","id":"alice"}' where right(id::text, 12)::int % 2 = 0`,
	`update messages set deleted_at = now() - interval '1 hour', deleted_by = '{"kind":"user","id":"alice"}' where right(id::text, 12)::int % 2 = 0`,
	`analyze comments, messages`)

// plainIndexConditions is group I: every statement of the request
// packages' SQL whose condition applies like, ilike, ~, @>, ?, ?|, ?&, ->>, a cast to text or a
// concatenation of a column to a column a plain index of a table with a policy keys on, or compares
// such a column with a function PostgreSQL holds leaky (split_part, lower, substr, concat, format
// and the rest of functionOfAnotherColumn's list) of another relation's column, keyed
// "<package>/<file> <function> #<ordinal>" (a package-level statement's function is "var <name>" or
// "const <name>"). Each takes F1 or F2, or keeps a plain index of its table as it stands through
// another condition, with an EXPLAIN in production's collation, or says why it needs none. A
// statement rewritten by F1 or F2 leaves the list, since the search no longer finds it: the reads
// of refs/graph.go, refs/visibility.go, refs/closure.go, api/anchors.go, api/events.go,
// api/person_nodes.go, api/write_advice.go movedApprovalArtifacts and api/search_as_of.go
// searchAsOfMeaningBody that compared a uuid cast to text hold their EXPLAINs in indexDisposition's
// group C (and the window tests of searchAsOfMeaningBody their keys on every table too,
// requireSearchAtACutWindowTestsKeyed), and refs/graph.go loadAskNodes' edit lookup, which compared
// `e.payload->>'id'` with the ask's id, reads events_ask_payload_id through an owner lookup (F2,
// group D).
//
// F1 moves the function off the indexed column, but that alone does not keep the index: a key
// compared in a join's condition with a leaky function of another relation's column -
// `a.ref_key = split_part(x.id, '#', 1)` - is held leaky as a whole under row security, so the
// planner tests it in a filter after the table's policy, over a sequential scan or a hash join of
// every row. The function stands behind `offset 0` instead, in a sub-select of its own that the
// read joins by two columns - `(select split_part(x.id, '#', 1) as ref_key offset 0) addressed
// join artifacts a on a.ref_key = addressed.ref_key`, correlated or as a join's left side - which
// plans as an Index Cond on the key; so does a function of parameters alone, which reads no row's
// column. A cast of another relation's column (`a.id = x.id::uuid`, `t.from_id = (x.id)::text`),
// and a `case ... then x.id::uuid end` of one, are held leaky the same way in a join and keep the
// key behind `offset 0`: `left join lateral (select case ... end as id offset 0) addressed on true
// left join artifacts a on a.id = addressed.id` plans an Index Cond on artifacts_pkey, where the
// case in the join's own condition plans no index path at all (castOfAnotherRelationsColumn).
// CI's plans show both for a cast and a case of another relation's column in computedKeyReads'
// join rows - api/ask_rows.go askRowFrom, asof/shadows_asks.go AsksWordingUnknownStatement and the
// anchor refresh's two reads, docs/anchor_refresh.go: each read keeps its Index Cond behind
// `offset 0`, and its control, the same comparison in the join's own condition, reads its table by
// a Seq Scan.
//
// A key compared in a join with any other expression of another relation's column that applies a
// leaky function - ->> or a cast of its jsonb, store.CastableUUID or store.CanonicalUUID built by
// a Go call next to the literal, a guarded cast in parentheses, coalesce
// (expressionOfAnotherRelationsColumn, builtComparison) - is held leaky the same way, and so is
// each such expression written on the left of the key (expressionOnTheLeft,
// builtComparisonOnTheLeft). The search finds such a comparison in a correlated or a lateral
// sub-select's own condition as well (witnesses A and H), and states no plan of it there: no rule
// here says whether that form keeps its index or loses it. Each such read on the request store is
// fixed or kept. A fixed read computes the expression apart from the compared table's condition,
// in a column of a sub-select behind `offset 0`, joined on that column (computedKeyReads' join
// rows), or in a scalar sub-select of its own, `(select <expr>)`, which PostgreSQL answers as a
// parameter of the read. A kept read compares the key with the expression as it stands: CI's plan
// of that statement reads the table by the key with that comparison as its Index Cond, a row of
// computedKeyReads holds it there, and that row's control, the same comparison in a join of the
// table at the expression's own level, must fail the row. The kept reads are api/search_as_of.go
// searchAsOfShown's lateral probes of an ask hit and a comment hit, whose entries below name their
// measurement, and store/text_versions.go TextVersions.SQL's correlated reads of a comment's and a
// message's delete mark, in package store, outside the request packages this search reads, which
// CI job 149335203952 measured too (textVersionsDeletedAtRead). searchAsOfPosts' joins compare
// text_matched's uid, the cast that CTE computes. A statement on the request store whose such
// comparison probes no table's key - a full join, which PostgreSQL runs as no probe of an index,
// or an anti-join over an expression of its inner relation's own column that no index keys - keeps
// the plain indexes of its reads as they stand: its EXPLAIN names each read of a base table in its
// plan (indexExplain.reads), and each read must take under dispatch_app the index it takes as the
// owner, in the same transaction over the same fixture, or, where the read is the anti-join's
// inner side, the same node and index as the owner, a full read where the owner reads it whole.
var plainIndexConditions = map[string]plainIndexCondition{
	"api/write_advice.go var yourOpenAsksStatement #1": {form: indexFormKept, explain: groupIYourOpenAsks,
		why: "id::text = any($5) filters the issue's asks, which asks_issue_key reads by issue_key = $1, a leakproof texteq"},
	"api/write_advice.go var yourOpenAsksStatement #2": {form: indexFormKept, explain: groupIYourOpenAsks,
		why: "id::text <> all($3) filters the issue's asks, which asks_issue_key reads by issue_key = $1, a leakproof texteq"},
	"api/text_rewrites.go const askRewritesStatement #1": {form: indexFormKept, explain: groupIAskRewrites,
		why: "e.ask_id = k.id::text joins each ask to newest, its newest ask.edited read from the statement's materialized edits, which no index keys; the asks are read by asks_pkey through id = any($1::uuid[]), a leakproof uuid_eq, and their edits through dispatch_ask_edit_events and events_pkey (events_ask_payload_id, group D)"},
	"refs/excerpts.go var staleExcerptDocumentsQuery #1":               {form: indexFormSystem, why: "the stale-excerpt walk's list of the documents it owes (refs.MarkStaleExcerpts), which only the excerpt reconciliation's first pass of each process runs, in batches on the system store (docs/reference_excerpts.go markStaleExcerpts); no request reads through it"},
	"refs/excerpts.go var driftedExcerptsAtQuery #1":                   {form: indexFormSystem, why: "the reference-excerpt reconciliation's list of the documents that owe excerpts (refs.DriftedExcerptsAt), which docs/reference_excerpts.go reads on the docs service's system store (s.store.Pool), as it reads staleExcerptDocumentsQuery; no request reads through it"},
	"refs/excerpts.go var driftedExcerptsAtQuery #2":                   {form: indexFormSystem, why: "the reference-excerpt reconciliation's list of the documents that owe excerpts (refs.DriftedExcerptsAt), which docs/reference_excerpts.go reads on the docs service's system store (s.store.Pool), as it reads staleExcerptDocumentsQuery; no request reads through it"},
	"refs/excerpts.go var driftedExcerptsAtQuery #3":                   {form: indexFormSystem, why: "the reference-excerpt reconciliation's list of the documents that owe excerpts (refs.DriftedExcerptsAt), which docs/reference_excerpts.go reads on the docs service's system store (s.store.Pool), as it reads staleExcerptDocumentsQuery; no request reads through it"},
	"refs/rebuild.go sweepOrphans #1":                                  {form: indexFormSystem, why: "the reference rebuild's orphan sweep, a background drain on the system store"},
	"refs/rebuild.go sweepOrphans #2":                                  {form: indexFormSystem, why: "the reference rebuild's orphan sweep, a background drain on the system store"},
	"refs/rebuild.go sweepOrphans #3":                                  {form: indexFormSystem, why: "the reference rebuild's orphan sweep, a background drain on the system store"},
	"refs/rebuild.go sweepOrphans #4":                                  {form: indexFormSystem, why: "the reference rebuild's orphan sweep, a background drain on the system store"},
	"refs/rebuild.go sweepOrphans #5":                                  {form: indexFormSystem, why: "the reference rebuild's orphan sweep, a background drain on the system store"},
	"refs/rebuild.go sweepOrphans #6":                                  {form: indexFormSystem, why: "the reference rebuild's orphan sweep, a background drain on the system store"},
	"refs/rebuild.go sweepOrphans #7":                                  {form: indexFormSystem, why: "the reference rebuild's orphan sweep, a background drain on the system store"},
	"refs/rebuild.go sweepOrphans #8":                                  {form: indexFormSystem, why: "the reference rebuild's orphan sweep, a background drain on the system store"},
	"graphstore/project_repair.go const tupleProjectRepairRows #1":     {form: indexFormOwnerRead, why: "the copy-only tuple repair runs inside QueueSwitchedToOwner in queueTupleProjectRepair"},
	"graphstore/project_repair.go const tupleProjectRepairRows #2":     {form: indexFormOwnerRead, why: "the copy-only tuple repair runs inside QueueSwitchedToOwner in queueTupleProjectRepair"},
	"graphstore/project_repair.go const tupleProjectRepairRows #3":     {form: indexFormOwnerRead, why: "the copy-only tuple repair runs inside QueueSwitchedToOwner in queueTupleProjectRepair"},
	"graphstore/project_repair.go const tupleProjectRepairRows #4":     {form: indexFormOwnerRead, why: "the copy-only tuple repair runs inside QueueSwitchedToOwner in queueTupleProjectRepair"},
	"graphstore/project_repair.go scopedGraphNodesLock #1":             {form: indexFormOwnerRead, why: "queueScopedGraphNodesLock queues the lock-only dependent-node discovery inside QueueSwitchedToOwner"},
	"graphstore/project_repair.go scopedGraphNodesLock #2":             {form: indexFormOwnerRead, why: "queueScopedGraphNodesLock queues the lock-only dependent-node discovery inside QueueSwitchedToOwner"},
	"graphstore/project_repair.go const blockNodeProjectRepairRows #1": {form: indexFormOwnerRead, why: "the scope fill's copy-only item-block repair runs inside QueueSwitchedToOwner in FillScopes"},
	"graphstore/project_repair.go const blockNodeProjectRepairRows #2": {form: indexFormOwnerRead, why: "the scope fill's copy-only item-block repair runs inside QueueSwitchedToOwner in FillScopes"},
	"api/suggestion_outcomes.go const suggestionActedOnByCitation #1":  {form: indexFormSystem, why: "the suggestion outcome sweep, a background loop cmd/dispatch marks as system work"},
	"api/suggestion_outcomes.go const suggestionActedOnByCitation #2":  {form: indexFormSystem, why: "the suggestion outcome sweep, a background loop cmd/dispatch marks as system work"},
	"api/suggestion_outcomes.go const suggestionActedOnByCitation #3":  {form: indexFormSystem, why: "the suggestion outcome sweep, a background loop cmd/dispatch marks as system work"},
	"api/suggestion_outcomes.go const suggestionActedOnByCitation #4":  {form: indexFormSystem, why: "the suggestion outcome sweep, a background loop cmd/dispatch marks as system work"},
	"access/session_projects_fill.go FillSessionProjects #1": {form: indexFormSystem,
		why: "the start fill of session_projects, which only cmd/dispatch's fillSessionProjects runs, once per database while session_projects_filled holds no row, in a transaction on the system pool; no request reads through it"},
	"api/delivery_sweep.go var owedKeyedSend #1": {form: indexFormSystem,
		why: "the delivery sweep's read of the keyed sends with no attempt (owedKeyedSendsQuery), which server.resumeOwedDeliveries runs on the request store's pool under the context api/server.go's ResumeDeliveries marks as system work (store.WithSystemWork), so the pool runs it on the system pool; no request reads through it"},
	"refs/comment_nodes.go const CommentStoreJoins #1": {form: indexFormSystem,
		why: "the joins of the comments the store holds a node for, which refs.CommentsNamingNoNode reads for the block-index tick in a transaction of the docs service's system store (docs/block_index_roll.go readEventsAfterCursor, s.store.Pool), and graphcensus's backfill and census read on the system store; no request reads through it"},
	"api/related_terms.go const searchTermItemsSQL #1": {form: indexFormSystem,
		why: "the search term statistics' full count of a project (searchTermStatsRebuild, through refreshSearchTermStats), which only the leased refresh (RunSearchTermStatsRefresh, RefreshEverySearchTermStats) and the related-item check's background refresh (ensureSearchTermStats, on the server's lifetime context) run, each under store.WithSystemWork, so the request store runs it on the system pool; no request reads through it"},
	"api/related_terms.go const searchTermQueuedItemSQL #1": {form: indexFormSystem,
		why: "the search term statistics' step over a project's queued items (searchTermStatsStep, through refreshSearchTermStats), which only the leased refresh (RunSearchTermStatsRefresh, RefreshEverySearchTermStats) and the related-item check's background refresh (ensureSearchTermStats, on the server's lifetime context) run, each under store.WithSystemWork, so the request store runs it on the system pool; no request reads through it"},
	"api/related_terms.go const searchTermStatsStep #1": {form: indexFormSystem,
		why: "the search term statistics' step over a project's queued items, through refreshSearchTermStats, which only the leased refresh (RunSearchTermStatsRefresh, RefreshEverySearchTermStats) and the related-item check's background refresh (ensureSearchTermStats, on the server's lifetime context) run, each under store.WithSystemWork, so the request store runs it on the system pool; no request reads through it"},
	"api/suggestion_outcomes.go const suggestionActedOnByDirectUpdate #1": {form: indexFormSystem, why: "the suggestion outcome sweep, a background loop cmd/dispatch marks as system work"},
	"api/suggestion_outcomes.go const suggestionActedOnByDirectUpdate #2": {form: indexFormSystem, why: "the suggestion outcome sweep, a background loop cmd/dispatch marks as system work"},
	"api/suggestion_outcomes.go const suggestionOverridden #1":            {form: indexFormSystem, why: "the suggestion outcome sweep, a background loop cmd/dispatch marks as system work"},
	"api/suggestion_outcomes.go const suggestionOverridden #2":            {form: indexFormSystem, why: "the suggestion outcome sweep, a background loop cmd/dispatch marks as system work"},
	"api/suggestion_outcomes.go const suggestionOverridden #3":            {form: indexFormSystem, why: "the suggestion outcome sweep, a background loop cmd/dispatch marks as system work"},
	"api/suggestion_outcomes.go const suggestionOverridden #4":            {form: indexFormSystem, why: "the suggestion outcome sweep, a background loop cmd/dispatch marks as system work"},
	"api/state.go const userAgentStatesQuery #1": {form: indexFormKept, explain: groupIUserAgentStates,
		why: "pinned.session_id = coalesce(direct_marks.session_id, unread.session_id) is the condition of a full join of three of the statement's own relations, pinned, direct_marks and unread, which PostgreSQL runs as a hash or a merge join, never as a probe of an index by the other side's value, so the comparison keeps or loses no index; each read of a base table under the statement's CTEs (groupIUserAgentStatesReads) takes under dispatch_app the index it takes as the owner"},
	"api/subscribers.go server.pendingSubscriptionRemoval #1": {form: indexFormKept, explain: groupIPendingSubscriptionRemoval,
		why: "(completed.payload ->> 'request_event_id')::bigint = e.id is the not exists' condition over completed's own column, and no index keys (payload ->> 'request_event_id')::bigint: no migration names request_event_id, so the owner, as on main, reads completed by no index on that expression, and row security takes none from it; completed's read under dispatch_app is held to the owner's, the same node and index or the same full read, and e, the pending subscription.remove_requested event, which the statement reads by its owner (e.issue_key or e.artifact_id = $1), keeps under dispatch_app the index it takes as the owner"},
	"api/search_as_of.go var searchAsOfShown #1": {form: indexFormKept, explain: groupISearchAtACut,
		why: "kept by its measurement, not by its form: k.id = store.CanonicalUUID(r.id) is the condition of the page's lateral probe of an ask hit (shown_ask), and CI job 149335203952, on PostgreSQL 18.6, explained search's meaning statement at a cut with that comparison as dispatch_app and read the probe's asks by asks_pkey with it as the Index Cond (id = CASE WHEN (l.id ~ <the uuid pattern>) THEN (l.id)::uuid ELSE NULL::uuid END), in the statement's own plan; computedKeyReads' row \"api/search_as_of.go var searchAsOfShown, its lateral probe of an ask hit (shown_ask)\" holds the probe there, and its control, asks joined at the page's own level on the same comparison, must fail that row"},
	"api/search_as_of.go var searchAsOfShown #2": {form: indexFormKept, explain: groupISearchAtACut,
		why: "kept by its measurement, not by its form: c.id = store.CanonicalUUID(r.id) is the condition of the page's lateral probe of a comment hit (shown_comment), and CI job 149335203952, on PostgreSQL 18.6, explained search's meaning statement at a cut with that comparison as dispatch_app and read the probe's comments by comments_pkey with it as the Index Cond (id = CASE WHEN (l.id ~ <the uuid pattern>) THEN (l.id)::uuid ELSE NULL::uuid END), in the statement's own plan; computedKeyReads' row \"api/search_as_of.go var searchAsOfShown, its lateral probe of a comment hit (shown_comment)\" holds the probe there, and its control, comments joined at the page's own level on the same comparison, must fail that row"},
	"asks/invalid.go PlanInvalidReasons #1": {form: indexFormSystem,
		why: "the settlement's plan of its asks' invalid reasons (docs/settlement_ask_facts.go, asks.PlanInvalidReasons on st.tx), its only caller, in the settlement's transaction, which docs.Service begins on its own store (settlement.go, s.store.Pool), the system store cmd/dispatch builds the document service on (newDocumentService's docs.Deps{Store: database}); no request reads through it"},
	"delivery/window_reconcile.go const parkableLinkReads #1": {form: indexFormSystem,
		why: "the merge window's reconcile (delivery.WindowReconcile.parkLinkReads, in a transaction it begins on r.pool), which reads on the pool cmd/dispatch builds it on, the system store's (delivery.NewWindowReconcile(database.Pool, ...) in startGitHubLoops); no request reads through it"},
	"delivery/window_reconcile.go WindowReconcile.readLinkedHeads #1": {form: indexFormSystem,
		why: "the merge window's reconcile of the pull requests an issue link changed, on r.pool, the pool cmd/dispatch builds delivery.WindowReconcile on, the system store's (delivery.NewWindowReconcile(database.Pool, ...) in startGitHubLoops); no request reads through it"},
	"delivery/window_reconcile.go WindowReconcile.readLinkedHeads #2": {form: indexFormSystem,
		why: "the merge window's reconcile of the pull requests an issue link changed, on r.pool, the pool cmd/dispatch builds delivery.WindowReconcile on, the system store's (delivery.NewWindowReconcile(database.Pool, ...) in startGitHubLoops); no request reads through it"},
	"delivery/window_reconcile.go const windowRetainedCheckArms #1": {form: indexFormSystem,
		why: "the merge window's reconcile of the pull requests it keeps in check mode (delivery.WindowReconcile.readRetained), on r.pool, the pool cmd/dispatch builds delivery.WindowReconcile on, the system store's (delivery.NewWindowReconcile(database.Pool, ...) in startGitHubLoops); no request reads through it"},
	"delivery/window_reconcile.go WindowReconcile.writePull #1": {form: indexFormSystem,
		why: "the merge window's write of one pull request's facts, in a transaction it begins on r.pool, the pool cmd/dispatch builds delivery.WindowReconcile on, the system store's (delivery.NewWindowReconcile(database.Pool, ...) in startGitHubLoops); no request reads through it"},
	"docs/conditional_edit_queue.go const conditionalEditQueueOthers #1": {form: indexFormSystem,
		why: "a conditional edit's admission to the document's queue across processes (docs.Service.admitConditionalEdit), in a transaction it begins on the docs service's own store (s.store.Pool), the system store cmd/dispatch builds the document service on (newDocumentService's docs.Deps{Store: database}), apart from the request's transaction; no request reads through it"},
	"docs/conditional_edit_queue.go const conditionalEditQueueOthers #2": {form: indexFormSystem,
		why: "a conditional edit's admission to the document's queue across processes (docs.Service.admitConditionalEdit), in a transaction it begins on the docs service's own store (s.store.Pool), the system store cmd/dispatch builds the document service on (newDocumentService's docs.Deps{Store: database}), apart from the request's transaction; no request reads through it"},
	"docs/decided_wording.go const decidedWordingEdits #1": {form: indexFormSystem,
		why: "the restoration of decided asks' wordings (docs.Service.restoreWordings), which the boot runs in a transaction RestoreDecidedWordings begins on the docs service's own store (s.store.Pool) and a settlement runs in its own (reconcileAskBlocks, whose transaction settlement.go begins on s.store.Pool), each on the system store; no request reads through it"},
	"docs/decided_wording.go const decidedWordingEdits #2": {form: indexFormSystem,
		why: "the restoration of decided asks' wordings (docs.Service.restoreWordings), which the boot runs in a transaction RestoreDecidedWordings begins on the docs service's own store (s.store.Pool) and a settlement runs in its own (reconcileAskBlocks, whose transaction settlement.go begins on s.store.Pool), each on the system store; no request reads through it"},
	"docs/decided_wording.go const decidedWordingEdits #3": {form: indexFormSystem,
		why: "the restoration of decided asks' wordings (docs.Service.restoreWordings), which the boot runs in a transaction RestoreDecidedWordings begins on the docs service's own store (s.store.Pool) and a settlement runs in its own (reconcileAskBlocks, whose transaction settlement.go begins on s.store.Pool), each on the system store; no request reads through it"},
	"docs/decision_convert.go issueRestore.sectionKeeps #1": {form: indexFormSystem,
		why: "the decisions step's restore of an issue (docs.DecisionStep.restoreIssue), whose transaction it begins on the step's store (s.database.Pool), the system store cmd/dispatch builds the step on (docs.NewDecisionStep(database, ...)); no request reads through it"},
	"docs/decision_convert.go issueRestore.sectionKeeps #2": {form: indexFormSystem,
		why: "the decisions step's restore of an issue (docs.DecisionStep.restoreIssue), whose transaction it begins on the step's store (s.database.Pool), the system store cmd/dispatch builds the step on (docs.NewDecisionStep(database, ...)); no request reads through it"},
	"docs/decision_step.go var decisionStepOwedMoved #1": {form: indexFormSystem,
		why: "the decisions step's read of whether an event since its count can move it, which it runs on its store (s.database.Pool), the system store cmd/dispatch builds the step on (docs.NewDecisionStep(database, ...)), where requests read through startup.requests; no request reads through it"},
	"docs/service.go Service.roomsOwingSettlement #1": {form: indexFormSystem,
		why: "the shutdown's read of the rooms that still owe a settlement (docs.Service.Shutdown, reportShutdownSettlements), on the docs service's own store (s.store.Pool), the system store; no request reads through it"},
}

// The priorities read uses these plain indexes, which the sensitive-index catalog does not list.
// Most fixture issues are not in flight. Each stored member has its own priority, so one id is selective.
// The stored reads find a priority's rows by priority_id = any($1), the first key column of two
// indexes of priority_members: its primary key and priority_members_order (migration
// 20261206095645), the index a page of one priority's issues reads. On this fixture the plan under
// dispatch_app reads priority_members_order.
var priorityFieldsIndexFixture = append(slices.Clone(groupCFixture[:2]),
	fmt.Sprintf(`update issues set status = 'in_progress' where project_key = '%s' and number = %d`, groupCProject, groupCRows),
	fmt.Sprintf(`insert into priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
			last_seq, last_event_at, last_event_at_seq)
		select 'priority-index-' || i.number, i.key, true, false, i.project_key, i.status, i.closed_at, i.claimed_by is not null,
		       i.last_seq, i.last_event_at, i.last_event_at_seq
		from issues i where i.project_key = '%s' and i.number < %d`, groupCProject, groupCRows),
	`analyze projects, issues, priority_members, events, asks`)

// requirePriorityFieldsReadsKeepTheirIndexes is the plain-index inventory of the stored-fields reads and their walking alternatives.
func requirePriorityFieldsReadsKeepTheirIndexes(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	fast := model.Viewer{Open: true, Sees: []string{groupCProject}}
	for _, read := range []struct {
		index, table, at, statement string
		viewer                      model.Viewer
	}{
		{"priority_members_order", "priority_members", "api/priority_queries.go var priorityReadQuery", priorityReadQuery, fast},
		{"priority_members_order", "priority_members", "api/priority_queries.go var prioritySummaryQuery", prioritySummaryQuery, fast},
		{"issues_in_flight_projects", "issues", "api/priority_queries.go var priorityReadQuery", priorityReadQuery, fast},
		{"issues_in_flight_projects", "issues", "api/priority_queries.go var prioritySummaryQuery", prioritySummaryQuery, fast},
		{"issues_in_flight_projects", "issues", "api/priority_queries.go var priorityReadWalkQuery", priorityReadWalkQuery, groupCViewer},
		{"issues_in_flight_projects", "issues", "api/priority_queries.go var prioritySummaryWalkQuery", prioritySummaryWalkQuery, groupCViewer},
	} {
		t.Run(read.index+"/"+read.at, func(t *testing.T) {
			requireIndexKept(t, database, read.index, sensitiveIndex{table: read.table}, read.at, indexFormKept,
				&indexExplain{fixture: priorityFieldsIndexFixture, statement: read.statement,
					arguments: []any{[]string{"priority-index-1"}, []string{}}, viewer: read.viewer}, "")
		})
	}
}

// requestSQLPackages are the packages, under internal/dispatch, whose SQL a request runs on the
// request store: the api package and the packages its handlers read through on s.deps.Store or
// its transaction. docs is one: a write an API request joins (s.deps.Docs.Join, as the upload
// does) runs the docs package's reads on the request's transaction. So are events (the request's
// transaction appends through s.deps.Events.Append and reads thread logins through
// events.ThreadLogins) and asks (api's ask followers read through asks.Followers on
// s.deps.Store.Pool). itemblocks, which the handlers call too, holds no SQL.
var requestSQLPackages = []string{"api", "refs", "delivery", "legion", "sessionanswers", "asof", "graphstore", "access", "embedqueue", "decisionread", "docs", "events", "asks", "mergebot/mergebotstore"}

// productionCollation is the collation of production's Dispatch database, which a pattern
// condition's index use depends on: datcollate en_US.UTF8 under the libc provider, read from
// production through the deployment's read login on 2026-11-28 (select datcollate,
// datlocprovider from pg_database where datname = current_database()). A group I EXPLAIN runs
// only on a database of that collation, or on one under the ICU locale productionICUStandIn,
// which stands in for it where the server has no en_US.UTF8 libc locale (the pod's has C, C.utf8
// and POSIX alone): like en_US.UTF8 it is no C collation, so a pattern condition keeps a plain
// btree index only under text_pattern_ops or starts_with, as it does in production.
const (
	productionCollation  = "en_US.UTF8"
	productionICUStandIn = "en-US"
)

// indexInventorySQL lists every index of a table of schema public whose key expressions,
// predicate or operator-class operators call a function that is not leakproof, with the calls:
// the functions and operators the expression trees name (funcid, opfuncid), a cast through text
// (CoerceViaIO, whose type output and input functions are not leakproof), and the operators of
// each key's operator class over its own input type (for btree and hash, the operators of that
// type alone, the ones a comparison of the column with its own type uses).
const indexInventorySQL = `
	with indexes as (
		select t.relname as table_name, i.relname as index_name,
		       coalesce(x.indexprs::text, '') as expressions, coalesce(x.indpred::text, '') as predicate,
		       x.indclass::oid[] as opclasses
		from pg_index x
		join pg_class t on t.oid = x.indrelid
		join pg_class i on i.oid = x.indexrelid
		where t.relnamespace = 'public'::regnamespace and t.relkind in ('r', 'p')
	), calls as (
		select index_name, (m)[1]::oid as function, 'key expression' as part
		from indexes, regexp_matches(expressions, ':(?:funcid|opfuncid) (\d+)', 'g') m
		union all
		select index_name, (m)[1]::oid, 'predicate'
		from indexes, regexp_matches(predicate, ':(?:funcid|opfuncid) (\d+)', 'g') m
		union all
		select index_name, o.oprcode::oid, 'operator class ' || oc.opcname
		from indexes
		cross join lateral unnest(indexes.opclasses) as k(opclass)
		join pg_opclass oc on oc.oid = k.opclass
		join pg_am am on am.oid = oc.opcmethod
		join pg_amop a on a.amopfamily = oc.opcfamily and a.amoplefttype = oc.opcintype
			and (am.amname not in ('btree', 'hash') or a.amoprighttype = oc.opcintype)
		join pg_operator o on o.oid = a.amopopr
	), leaky as (
		select index_name, p.proname || ' (' || part || ')' as call
		from calls join pg_proc p on p.oid = calls.function
		where not p.proleakproof
		union all
		select index_name, 'a cast through text, CoerceViaIO (key expression)' from indexes where expressions like '%{COERCEVIAIO %'
		union all
		select index_name, 'a cast through text, CoerceViaIO (predicate)' from indexes where predicate like '%{COERCEVIAIO %'
	)
	select indexes.table_name, indexes.index_name, string_agg(distinct leaky.call, ', ' order by leaky.call)
	from leaky join indexes using (index_name)
	group by indexes.table_name, indexes.index_name
	order by indexes.table_name, indexes.index_name`

// plainIndexColumnsSQL is every column a plain key of an index of a table of schema public names.
const plainIndexColumnsSQL = `
	select distinct t.relname, a.attname
	from pg_index x
	join pg_class t on t.oid = x.indrelid
	join lateral unnest(x.indkey::int2[]) as k(attnum) on k.attnum > 0
	join pg_attribute a on a.attrelid = t.oid and a.attnum = k.attnum
	where t.relnamespace = 'public'::regnamespace and t.relkind in ('r', 'p')`

// sensitiveIndex is one index of the inventory: its table and the calls that make it one.
type sensitiveIndex struct {
	table, calls string
}

// TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole: the catalog of a
// freshly migrated database lists every index of a table with request-role row security whose key
// expressions, predicate or operator-class operators call a function with proleakproof false.
// Class X tables grant the request role nothing and are excluded: only owner-run functions read
// them as their owner, where row security does not apply. Their index proof is the
// class_X_BM25_candidates_counts_and_keyed_probes body-plan subtest.
// Each is held to indexDisposition, one subtest an index: an index the map does not hold fails,
// and so does an entry the catalog does not list; each request read that uses the index runs its
// EXPLAIN under dispatch_app with a viewer set, on its fixture, and must use the index, and a
// reader with no EXPLAIN fails naming itself; an index no request read uses says why. A subtest
// holds group I (plainIndexConditions) to a search of the request packages' SQL, and each read an
// entry of it names (indexExplain.reads) under dispatch_app to that read as the owner makes it
// (requireNamedReadsKept), one holds the owner lookup of a keyword version's later version at a
// cut to search_text_versions_item_start (groupALaterVersionAtACut), a plain index that the table's
// policy takes from the request role, since it holds no project_key, one holds the keyword legs
// of a search at a cut to reading each matched post by its key, and that check to refusing a
// control that compares each post's key with the guarded cast of its matched id
// (requireSearchAtACutPostsKeyed), one holds the anti-join of a search at a cut that ranks first
// to probing the deleted posts by their key, and that check to refusing a control that compares
// their key with the guarded cast of the matched version's id (requireSearchAtACutDeletedPostsKeyed),
// one holds each read that compares a table's key with an expression of another relation's
// column, computed apart or kept by its measurement, to reading the table by that key, and that
// check to refusing a control that compares the key with the expression itself in a join
// (requireComputedKeysKeepTheirIndexes), one holds
// the check of a read of a person's words under its keys to refusing two plans that read them
// without their keys (requirePersonWordsControlsFail), one holds the check of the walk of a
// session write's advice count under its keys to refusing that walk run without its lookup under
// row security (requireSessionWritesControlsFail), and one holds the two arms only an issue's
// count has (refs/issue_backlink_counts.go) to reading their block links, current blocks, held
// mentions and hidden nodes through the indexes that key them, under an open viewer and under a
// restricted member's, and that check to refusing the count with its hidden nodes read by kind
// alone, and main's count (requireIssueCountArmsKeepTheirIndexes).
func TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	database := newIndexReadDatabase(t)
	ctx := t.Context()
	inventory := map[string]sensitiveIndex{}
	rows, err := database.Pool.Query(ctx, indexInventorySQL)
	if err != nil {
		t.Fatalf("read the index inventory: %v", err)
	}
	listed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([3]string, error) {
		var index [3]string
		return index, row.Scan(&index[0], &index[1], &index[2])
	})
	if err != nil {
		t.Fatalf("read the index inventory: %v", err)
	}
	groups := map[string]int{}
	for _, index := range listed {
		class, ok := store.RowSecurityClasses[index[0]]
		if !ok || class.Class == store.RowSecurityNone || class.Class == store.RowSecurityNoPrivilege {
			continue
		}
		inventory[index[1]] = sensitiveIndex{table: index[0], calls: index[2]}
		groups[indexDisposition[index[1]].group]++
	}
	t.Logf("the catalog lists %d indexes of tables with request-role row security that call a function that is not leakproof, by group %v", len(inventory), groups)
	for _, name := range slices.Sorted(maps.Keys(inventory)) {
		index := inventory[name]
		t.Run(name, func(t *testing.T) {
			use, ok := indexDisposition[name]
			if !ok {
				t.Fatalf("%s on %s calls %s, and indexDisposition does not hold it: name its request readers with their forms and EXPLAINs, or why no request read uses it", name, index.table, index.calls)
			}
			switch {
			case len(use.readers) == 0 && use.systemOnly == "":
				t.Fatalf("indexDisposition holds %s (group %s) with no reader and no reason no request read uses it", name, use.group)
			case len(use.readers) > 0 && use.systemOnly != "":
				t.Fatalf("indexDisposition holds %s (group %s) with readers and as system-only (%s) at once", name, use.group, use.systemOnly)
			}
			for _, reader := range use.readers {
				if reader.keptBy != "" {
					requireKeptByTypedIndex(t, database.Store, inventory, name, index, reader)
				}
				requireIndexKept(t, database, name, index, reader.at, reader.form, reader.explain, reader.keptBy)
			}
		})
	}
	for _, name := range slices.Sorted(maps.Keys(indexDisposition)) {
		if _, ok := inventory[name]; !ok {
			t.Errorf("indexDisposition holds %s (group %s), which the catalog does not list among the indexes of tables with a policy that call a function that is not leakproof", name, indexDisposition[name].group)
		}
	}
	t.Run("group_I_plain_index_conditions", func(t *testing.T) {
		columns := plainIndexColumns(t, database.Store)
		sources := sourcetest.ModuleSources(t)
		constants, err := sourcetest.StringConstants(sources)
		if err != nil {
			t.Fatalf("read string constants for owner repair index proof: %v", err)
		}
		provedRepair := provedOwnerIndexReads(t, sources, constants)
		found := map[string]string{}
		for _, condition := range plainIndexConditionSites(t, columns) {
			found[condition.key] = condition.text
			disposition, ok := plainIndexConditions[condition.key]
			if !ok {
				t.Errorf("%s (line %d: %q) applies an operator that is not leakproof to an indexed column of a table with a policy, and plainIndexConditions does not hold it", condition.key, condition.line, condition.text)
				continue
			}
			if disposition.form == indexFormOwnerRead {
				if !ownerReadIndexSite(condition.key, condition.literal, provedRepair) {
					t.Errorf("%s is recorded as an owner read (indexFormOwnerRead), and neither ownerReadRules nor the canonical owner-repair proof holds it", condition.key)
				}
				continue
			}
			requireIndexKept(t, database, "", sensitiveIndex{}, condition.key, disposition.form, disposition.explain, "")
		}
		for _, key := range slices.Sorted(maps.Keys(plainIndexConditions)) {
			if _, ok := found[key]; !ok {
				t.Errorf("plainIndexConditions holds %s, which the search of the request packages' SQL does not find", key)
			}
		}
		t.Logf("the search of the request packages' SQL found %d conditions of group I", len(found))
	})
	t.Run("class_X_BM25_candidates_counts_and_keyed_probes", func(t *testing.T) {
		// The owner-only projection has no policy and therefore is outside indexInventorySQL.
		// Explain its actual typed renderer, not a copied query or an outer Function Scan.
		fixture := newDocumentSearchFixture(t)
		for _, statement := range fixture.statements(t) {
			if statement.present == nil {
				continue
			}
			plan := requestPlanWithoutSeqScans(t, fixture.database, statement.statement, statement.arguments...)
			requirePresentSearchReads(t, t.Context(), fixture.database, statement.name,
				*statement.present, plan, "set local enable_seqscan = off")
			for _, relation := range []string{"issues", "artifacts", "comments", "asks", "messages"} {
				if explaintest.SeqScansRelation(t, plan, relation) {
					t.Errorf("%s re-reads %s without an index:\n%s", statement.name, relation, explaintest.Outline(t, plan))
				}
				for _, scan := range explaintest.IndexScans(t, plan) {
					if scan.Relation == relation && scan.Cond == "" {
						t.Errorf("%s re-reads %s through %s without a key:\n%s",
							statement.name, relation, scan.Index, explaintest.Outline(t, plan))
					}
				}
			}
		}
		tx, err := fixture.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		plan := explaintest.OnePlan(t, lookupBodyExplained(t, tx, "dispatch_bm25_item_matches",
			[]any{"issue", fixture.issueKey, documentSearchWord, "", true}))
		reads := searchItemsReads(t, plan)
		if len(reads) == 0 {
			t.Fatalf("the keyed owner probe reads no search_items row:\n%s", explaintest.Outline(t, plan))
		}
		for _, read := range reads {
			if read.Index != "search_items_pkey" || !strings.Contains(read.IndexCond, "kind") || !strings.Contains(read.IndexCond, "id") {
				t.Errorf("the keyed owner probe reads %s under %q, want search_items_pkey keyed by kind and id:\n%s",
					read.Index, read.IndexCond, explaintest.Outline(t, plan))
			}
		}
	})
	t.Run("project_rank_orders_at_a_cut_uses_the_project_settings_lookup", func(t *testing.T) {
		// This plain index is outside the sensitive-index inventory. Main added a settings
		// shadow for the new table; it has the same F2 disposition as the projects shadow:
		// visible project rows first, then their events through the owner lookup.
		explain := withLookup(groupDAtCut(`select r.project_key, r.rank_order from project_rank_orders r order by r.project_key`),
			"dispatch_project_settings_at", groupCProject, groupACut, groupACut)
		requireIndexKept(t, database, "events_project_setting", sensitiveIndex{table: "events"},
			"asof/shadows_settings.go projectRankOrdersShadow", indexFormOwnerLookup, explain, "")
	})
	t.Run("inbox_counts_keep_the_open_ask_index", func(t *testing.T) {
		for _, read := range []struct {
			name, statement, project string
		}{
			{"api/inbox_counts.go inboxCountRowsOfCaller (getAsksWaitingCount)", inboxCountRowsOfCaller, ""},
			{"api/inbox_counts.go inboxCountRowsOfCaller (getProjectAsksWaitingCount)", inboxCountRowsOfCaller, groupCProject},
			{"api/inbox_counts.go inboxCountRowsOfSessions (getSessionAskCounts)", inboxCountRowsOfSessions, ""},
		} {
			t.Run(read.name, func(t *testing.T) {
				explain := groupDStatement(read.statement, read.project, "alice")
				// A session-only index covers every open ask when all session asks stay open.
				// Leave one open among both author kinds so asks_open has a selective predicate.
				explain.fixture = append(slices.Clone(explain.fixture),
					`update asks set state = 'answered', answer = jsonb_build_object('text', 'Done', 'user', 'alice', 'at', now()) where author->>'id' <> '`+groupDSession+`'`,
					"analyze asks", "set local enable_seqscan = off")
				requireIndexKept(t, database, "asks_open", sensitiveIndex{table: "asks"}, read.name, indexFormKept, explain, "")
			})
		}
	})
	t.Run("a_graph_read_while_one_project_is_private", func(t *testing.T) {
		requireGraphReadsKeepTheirIndexesWhileAProjectIsPrivate(t, database)
	})
	t.Run("the_issue_counts_own_arms_keep_their_indexes_under_each_viewer", func(t *testing.T) {
		requireIssueCountArmsKeepTheirIndexes(t, database)
	})
	t.Run("graph_edge_links_are_graph_edges_own_arms", func(t *testing.T) {
		requireGraphEdgeLinksAreGraphEdgesArms(t, database.Store)
	})
	t.Run("graph_edge_links_reads_keep_an_index_on_every_arm", func(t *testing.T) {
		requireGraphEdgeLinksReadsKeyed(t, database)
	})
	t.Run("a_search_at_a_cut_keys_every_window_test", func(t *testing.T) {
		requireSearchAtACutWindowTestsKeyed(t, database)
	})
	t.Run("a_search_at_a_cut_reads_each_matched_post_by_its_key", func(t *testing.T) {
		requireSearchAtACutPostsKeyed(t, database)
	})
	t.Run("a_search_at_a_cut_reads_each_deleted_post_by_its_key", func(t *testing.T) {
		requireSearchAtACutDeletedPostsKeyed(t, database)
	})
	t.Run("a_key_compared_with_an_expression_computed_apart_keeps_its_index", func(t *testing.T) {
		requireComputedKeysKeepTheirIndexes(t, database)
	})
	t.Run("a_search_at_a_cut_reads_each_later_version_through_its_item_index", func(t *testing.T) {
		requireIndexKept(t, database, "search_text_versions_item_start", sensitiveIndex{table: "search_text_versions"},
			"api/search_as_of.go searchAsOfVersions, through store.TextVersions.Holds and dispatch_text_version_later_at",
			indexFormOwnerLookup, groupALaterVersionAtACut, "")
	})
	t.Run("the_priorities_stored_fields_reads_keep_their_indexes", func(t *testing.T) {
		requirePriorityFieldsReadsKeepTheirIndexes(t, database)
	})
	t.Run("a_read_of_a_persons_words_with_a_key_as_a_filter_or_its_indexes_dropped_fails_its_check", func(t *testing.T) {
		requirePersonWordsControlsFail(t, database)
	})
	t.Run("a_count_of_a_sessions_writes_walked_without_its_lookup_fails_its_check", func(t *testing.T) {
		requireSessionWritesControlsFail(t, database)
	})
	t.Run("docs_index_reads_without_their_owner_lookup_fail_their_checks", func(t *testing.T) {
		requireDocsIndexControlsFail(t, database)
	})
}

// The bm25 read and the keyword statement of the present read around each set of missing search
// indexes main's tests exercise, each index missing alone and every prefix of the build order
// (store.SearchIndexes, the order a deploy gets them back in), as dispatch_app under a viewer on
// the request store, on a database whose catalog holds exactly that set missing. Each answers:
// pg_textsearch refuses a statement whose planner reads by a bm25 index other than the one it
// names (SQLSTATE 42809), and a scan naming a missing index fails. The statements the owner
// renderer writes for the read and for its count name none of the missing indexes. A reader who
// reads every row and a restricted one each search, since only the first takes the score scan over
// every kind. The fully built set is the read TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole
// holds to its indexes.
func TestEachReadAroundMissingSearchIndexesRunsUnderTheRequestRoleNamingNoMissingIndex(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXQ")
	ctx := context.Background()
	indexes := store.SearchIndexes()
	every := store.SearchIndexSet(1)<<len(indexes) - 1
	var sets []store.SearchIndexSet
	for at := range indexes {
		sets = append(sets, store.SearchIndexSet(1)<<at)
	}
	for step := range len(indexes) + 1 {
		sets = append(sets, every&^(store.SearchIndexSet(1)<<step-1))
	}
	comments, ok := parseSearchKinds([]string{"comment"})
	if !ok {
		t.Fatal("comment kind is not accepted")
	}
	viewers := []model.Viewer{everyProjectViewer, {Person: "alice", Restricted: true, Sees: []string{w.project}}}
	for _, missing := range sets {
		for _, index := range indexes {
			if !missing.Has(index.Name) {
				buildSearchIndex(t, w.database, index)
				continue
			}
			if _, err := w.database.Pool.Exec(ctx, "drop index if exists "+index.Name); err != nil {
				t.Fatalf("drop %s: %v", index.Name, err)
			}
		}
		if read, err := w.database.MissingSearchIndexes(ctx); err != nil || read != missing {
			t.Fatalf("the catalog reads %v missing, %v; want %v", read.Names(), err, missing.Names())
		}
		for _, viewer := range viewers {
			for _, q := range []string{"orrery", "the -ferry"} {
				for _, kinds := range []searchKinds{0, comments} {
					parameters := searchParameters{text: q, kinds: kinds, project: w.project, limit: searchDefaultLimit,
						who: model.Actor{Kind: "user", ID: "alice"}, viewer: viewer, missingIndexes: missing}
					name := fmt.Sprintf("missing %v, q=%q, kinds %d, restricted %t", missing.Names(), q, kinds, viewer.Restricted)
					for _, countOnly := range []bool{false, true} {
						rendered := bm25RenderedSQL(t, ctx, w.database, parameters, countOnly)
						for _, absent := range missing.Names() {
							if regexp.MustCompile(`\b` + regexp.QuoteMeta(absent) + `\b`).MatchString(rendered) {
								t.Errorf("%s: the renderer's statement (count %t) names %s, which is missing:\n%s", name, countOnly, absent, rendered)
							}
						}
					}
					if _, err := w.served.runKeywordSearch(store.WithViewer(ctx, viewer), parameters, searchStatementBound); err != nil {
						t.Errorf("%s: the read and its statement as dispatch_app answered %v; want an answer", name, err)
					}
				}
			}
		}
	}
}

// requireGraphEdgeLinksReadsKeyed holds each reader of graph_edge_links and the typed arms (groups
// C and F) to an index on every arm it reads, under dispatch_app with
// groupCViewer, over graphReadsFixture: refs.Edges, through refs.edgesAt, keyed at an item's uuid
// (a comment), at a component and at a text end (an issue, whose read is graph_edges itself), out
// of the node and into it, and refs.Outgoing, which reads graph_edge_links in a statement of its
// own keyed at its document's uuid as text, the from end of the view's arms. Each plan reads no
// table the fixture fills (graphReadsFilled) by a sequential scan, and each index scan of it carries
// an Index Cond: the typed index or the primary key of each arm, the three component indexes
// and graph_nodes' primary key of each visibility lookup among them. A table the
// fixture writes one row of, or none (architecture_snapshots, issue_components), is read whole
// as the planner should read a table of one page.
func requireGraphEdgeLinksReadsKeyed(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	for _, read := range []struct {
		what    string
		explain *indexExplain
	}{
		{"refs.Edges into a comment, keyed at its uuid", groupCInComment},
		{"refs.Edges out of a comment, keyed at its uuid", groupCOutComment},
		{"refs.Edges into an ask, keyed at its uuid", groupCInAsk},
		{"refs.Edges out of an ask, keyed at its uuid", groupCOutAsk},
		{"refs.Edges into a component", groupCInComponent},
		{"refs.Edges out of a component", groupCOutComponent},
		{"refs.Edges into an issue, keyed at a text end", groupCInIssue},
		{"refs.Edges out of an issue, keyed at a text end", groupCEdgesHolding("from graph_edges g", "out", "issue", groupCTextEnd)},
		{"refs.Edges into a document, keyed at its ref_key", groupCEdgesHolding("from graph_edges g", "in", "artifact", fmt.Sprintf("%s-%d/sheet-%d", groupCProject, groupCRead, groupCRead))},
		{"refs.Edges into a session, keyed at its id", groupCEdgesHolding("from graph_edges g", "in", "session", fmt.Sprintf("agent-%d", groupCRead))},
		{"refs.Outgoing of a document, keyed at its uuid as text", groupCOutgoing},
	} {
		explain := *read.explain
		explain.fixture = graphReadsFixture
		explained := explainUnderRequestRole(t, database, "", &explain)
		var unkeyed []string
		var walk func(node indexPlanNode)
		walk = func(node indexPlanNode) {
			switch {
			case node.NodeType == "Seq Scan" && slices.Contains(graphReadsFilled, node.RelationName):
				unkeyed = append(unkeyed, "Seq Scan on "+node.RelationName)
			case strings.Contains(node.NodeType, "Index") && node.IndexName != "" && node.IndexCond == "":
				unkeyed = append(unkeyed, node.String())
			}
			for _, child := range node.Plans {
				walk(child)
			}
		}
		walk(explained.plan)
		if len(unkeyed) > 0 {
			t.Errorf("%s: the plan under dispatch_app reads %s with no index key:\n%s", read.what, strings.Join(unkeyed, ", "), explained.planJSON)
			continue
		}
		t.Logf("%s keeps an index on every arm it reads", read.what)
	}
}

// requireIssueCountArmsKeepTheirIndexes holds the count of an issue's backlinks
// (refs.BacklinkCounts, over groupCIssueLinksFixture) to keying the reads of its two arms only an
// issue has (refs/issue_backlink_counts.go) under dispatch_app, for an open viewer and for a
// restricted member (requireIssueCountArmsKeyed), and holds that check to refusing two controls
// it must tell from the count: the count with the source restriction of its hidden-node set taken
// out, whose set is then every hidden node of the kind, and main's count before the issue-only
// arms, whose per-link probes read graph_nodes by its primary key and no CTE of the arms.
func requireIssueCountArmsKeepTheirIndexes(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	for _, viewer := range []struct {
		who     string
		explain *indexExplain
	}{
		{"an open viewer", groupCCountIssue},
		{"a restricted member", groupCCountIssueRestricted},
	} {
		subject := "the count of an issue's backlinks, read by " + viewer.who
		requireIssueCountArmsKeyed(t, subject, explainUnderRequestRole(t, database, "", viewer.explain))
		t.Logf("%s keys the reads of its comment-block and held-mention arms, and reads its hidden-node set through %s", subject, hiddenNodesIndex)
	}

	const sourceRestriction = `and hidden.id = any(array(select from_node from links))`
	unrestricted := groupCRecorded("count(*)::int", func(ctx context.Context, q store.Queryer) error {
		rewritten := refs.WithCountStatement(ctx, func(statement, _ string, _ []string, _ bool) string {
			if held := strings.Count(statement, sourceRestriction); held != 1 {
				t.Fatalf("the issue count holds %d copies of %q, want the one source restriction of its hidden-node set", held, sourceRestriction)
			}
			return strings.Replace(statement, sourceRestriction, "", 1)
		})
		_, err := refs.BacklinkCounts(rewritten, q, groupCActor, "issue", []string{groupCTextEnd}, nil)
		return err
	})
	unrestricted.fixture = groupCIssueLinksFixture
	explained := explainUnderRequestRole(t, database, "", unrestricted)
	explaintest.RequireControlFails(t, "the count with its hidden-node set read with no source restriction", "the control",
		"a read of the sources' nodes by their ids from a read of every hidden node of the kind", json.RawMessage(explained.planJSON),
		func(tb testing.TB) {
			requireHiddenSourcesKeyed(tb, "the count with its hidden-node set read with no source restriction", explained.plan, explained.planJSON)
		})

	atMain := groupCRecorded("count(*)::int", func(ctx context.Context, q store.Queryer) error {
		_, err := refs.BacklinkCounts(refs.WithCountStatement(ctx, refstest.Main1c54deaeStatement(t)), q, groupCActor, "issue", []string{groupCTextEnd}, nil)
		return err
	})
	atMain.fixture = groupCIssueLinksFixture
	explained = explainUnderRequestRole(t, database, "", atMain)
	explaintest.RequireControlFails(t, "main's count of an issue's backlinks", "the control",
		"the reads of the issue-only arms from the per-link probes that main's count makes", json.RawMessage(explained.planJSON),
		func(tb testing.TB) { requireIssueCountArmsKeyed(tb, "main's count of an issue's backlinks", explained) })
}

// requireIssueCountArmsKeyed holds explained, the plan of the issue count under dispatch_app, to
// each read of its two arms only an issue has (refs/issue_backlink_counts.go) keyed by the index
// that serves it, in its own CTE: the comment-block arm's links through the typed index of
// comment_block_refs, led by the target (to_kind, to_id), and its current blocks through
// comment_blocks' key by comment; the held-mention arm's mentions of refs through refs_to, and its
// held links in each of the four tables of block links through that table's index led by the
// target; and the comment-block arm's hidden nodes (requireHiddenSourcesKeyed).
func requireIssueCountArmsKeyed(t testing.TB, subject string, explained explainedRead) {
	t.Helper()
	plan, planJSON := explained.plan, explained.planJSON
	cte := func(name string) *indexPlanNode {
		return plan.find(func(node indexPlanNode) bool { return node.SubplanName == "CTE "+name })
	}
	requireKeyedRead(t, subject, cte("links"), "the links CTE of the comment-block arm", "comment_block_refs_to_comment_id", planJSON, "to_kind", "to_id")
	requireKeyedRead(t, subject, cte("current_blocks"), "the current_blocks CTE of the comment-block arm", "comment_blocks_pkey", planJSON, "comment_id")
	requireKeyedRead(t, subject, cte("candidates"), "the candidates CTE of the held-mention arm", "refs_to", planJSON, "to_kind", "to_id")
	for _, index := range []string{"block_refs_to_source", "comment_block_refs_to_comment_id", "ask_block_refs_to_ask_id", "message_block_refs_to_message_id"} {
		requireKeyedRead(t, subject, cte("held"), "the held CTE of the held-mention arm", index, planJSON, "to_kind", "to_id")
	}
	requireHiddenSourcesKeyed(t, subject, plan, planJSON)
}

// requireHiddenSourcesKeyed holds plan to reading the hidden nodes of the comment-block arm's
// sources through graph_nodes_hidden (hiddenNodesIndex) by kind and by id, the ids of the arm's
// links: the SubPlan that holds the read of that index must key both, and read graph_nodes by no
// Seq Scan. A read by kind alone reads every hidden node of the kind.
func requireHiddenSourcesKeyed(t testing.TB, subject string, plan indexPlanNode, planJSON string) {
	t.Helper()
	hidden := plan.find(func(node indexPlanNode) bool {
		return strings.HasPrefix(node.SubplanName, "SubPlan ") &&
			node.find(func(inner indexPlanNode) bool { return inner.IndexName == hiddenNodesIndex }) != nil
	})
	requireKeyedRead(t, subject, hidden, "the set of hidden source nodes of the comment-block arm", hiddenNodesIndex, planJSON, "kind", "id")
	if hidden == nil {
		return
	}
	if scan := hidden.find(func(node indexPlanNode) bool {
		return node.NodeType == "Seq Scan" && node.RelationName == "graph_nodes"
	}); scan != nil {
		t.Errorf("%s: the set of hidden source nodes reads graph_nodes by a Seq Scan:\n%s", subject, planJSON)
	}
}

// requireKeyedRead fails t unless part, a part of a plan that name says, reads through index with
// every one of columns in the Index Cond of that read, and not as a Filter. A nil part is a plan
// that holds no such part.
func requireKeyedRead(t testing.TB, subject string, part *indexPlanNode, name, index, planJSON string, columns ...string) {
	t.Helper()
	if part == nil {
		t.Errorf("%s: the plan holds no part for %s:\n%s", subject, name, planJSON)
		return
	}
	used := part.find(func(node indexPlanNode) bool { return node.IndexName == index })
	if used == nil {
		t.Errorf("%s: %s does not read through %s:\n%s", subject, name, index, planJSON)
		return
	}
	requireReadKeyedBy(t, *used, map[string][]string{index: columns}, subject+": "+name, planJSON)
}

// searchAtACutKindFirst are the tables a window test reads whose keys lead with the item's kind
// (graph_nodes_pkey, search_text_versions_pkey and search_text_versions_item_start), so a read of
// one by the kind alone has an Index Cond and still reads every row of that kind.
var searchAtACutKindFirst = []string{"graph_nodes", "search_text_versions"}

// searchAtACutMarkedFixture is groupISearchAtACutFixture with a deleted mark on each of its
// documents and no artifact.removed event, so artifact_deletions holds groupCRows rows while its
// shadow still answers every document live at the cut. The document arm's test probes that shadow
// for each window it checks, and over an empty table a plan reads it whole whatever the test's key.
var searchAtACutMarkedFixture = append(slices.Clone(groupISearchAtACutFixture),
	groupCRowsOf(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select %[2]s, now(), '{"kind":"user","id":"alice"}', 1 from generate_series(1, %[3]d) n`, "b"),
	`analyze artifact_deletions`)

// requireSearchAtACutWindowTestsKeyed holds each window test of search's meaning statement at a
// cut (searchAsOfWindows) to a key on every table it reads, under dispatch_app with groupCViewer,
// over searchAtACutMarkedFixture, for a search that ranks each post kind first and for one that
// reads them whole (form F1). A window test is a non-hashed SubPlan of a Subquery Scan
// whose own subquery reads embeddings through no Subquery Scan of its own: five a statement.
// Every per-window table read but projects and the fill's mark must be keyed on the item, not its kind alone.
// session_projects_filled is the one row that marks the session projects' fill, and
// access.SessionClause's probe of it names no column of the row it tests, so Postgres runs that
// probe as an InitPlan at most once a statement (TestTheFillMarkerIsReadOncePerStatement): the
// check lets a Seq Scan of it that is itself an InitPlan run in at most one loop, and fails a read
// of it once per window or per row.
// Shared hidden-node sets must be hashed, use graph_nodes_hidden and run at most once.
// Each materialized ask/message item map may scan its post table once, never once per window;
// its version lookups must still be keyed. ANALYZE measures those once-only reads under dispatch_app.
// A failing check writes both analyzed plans to TEST_UNDECLARED_OUTPUTS_DIR when set.
func requireSearchAtACutWindowTestsKeyed(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	catalog := newPlanIndexCatalog(database.Store)
	for _, ranksFirst := range []bool{true, false} {
		explain := *groupISearchAtACut
		explain.fixture = searchAtACutMarkedFixture
		explain.statement = groupISearchAtACutStatement(ranksFirst)
		explain.options = "analyze, verbose, format json"
		explained := explainUnderRequestRole(t, database, "", &explain)
		defer func() {
			if t.Failed() {
				planCorpusReads{plan: []byte(explained.planJSON)}.writePlan(t,
					fmt.Sprintf("searchAtACutWindowTests-ranks-first-%t", ranksFirst), "request", "default", "with-access")
			}
		}()
		plan := explaintest.OnePlan(t, []byte(explained.planJSON))
		nodes := explaintest.Nodes(t, plan)
		children := explaintest.Children(nodes)
		// A hashed SubPlan is uncorrelated. VERBOSE shows its reference in the expression
		// that consumes it; matching the closing parenthesis keeps SubPlan 1 distinct from 10.
		hiddenSets := map[int]bool{}
		for at, node := range nodes {
			if !strings.HasPrefix(node.SubplanName, "SubPlan ") {
				continue
			}
			reference := "hashed " + node.SubplanName + ")"
			for _, parent := range nodes {
				if strings.Contains(parent.Filter, reference) || slices.ContainsFunc(parent.Output, func(output string) bool {
					return strings.Contains(output, reference)
				}) {
					hiddenSets[at] = true
					break
				}
			}
		}
		inHiddenSet := func(at int) bool {
			for ancestor := at; ancestor >= 0; ancestor = nodes[ancestor].Parent {
				if hiddenSets[ancestor] {
					return true
				}
			}
			return false
		}
		inItemMap := func(at int) bool {
			for ancestor := at; ancestor >= 0; ancestor = nodes[ancestor].Parent {
				if nodes[ancestor].SubplanName == "CTE item_tests" {
					return true
				}
			}
			return false
		}
		// ownID is the text with which the Index Cond of the scan at position at compares the id
		// column of the relation the scan reads, `(<alias>.id = `: VERBOSE qualifies each column
		// with the alias of its relation, where a plan explained without VERBOSE writes `(id = `.
		// A Bitmap Index Scan names no alias; the columns it compares are its Bitmap Heap Scan's.
		ownID := func(at int) string {
			alias := nodes[at].Alias
			for above := nodes[at].Parent; alias == "" && above >= 0; above = nodes[above].Parent {
				if nodes[above].Type == "Bitmap Heap Scan" {
					alias = nodes[above].Alias
				}
			}
			return "(" + alias + ".id = "
		}
		hiddenReads := 0
		for at, scan := range nodes {
			if scan.Relation != "graph_nodes" || !inHiddenSet(at) {
				continue
			}
			hiddenReads++
			if scan.Index != hiddenNodesIndex || !strings.Contains(scan.IndexCond, "kind = ") || scan.Loops > 1 {
				t.Errorf("ranks first %t: a shared hidden-node set reads %s with Index Cond %q in %.0f loops, want %s keyed by kind once",
					ranksFirst, scan, scan.IndexCond, scan.Loops, hiddenNodesIndex)
			}
		}
		if hiddenReads == 0 {
			t.Errorf("ranks first %t: the plan under dispatch_app reads no shared hidden-node set", ranksFirst)
		}
		// walks reports whether the subquery at root is a walk's inner level: it reads embeddings,
		// and no Subquery Scan stands in it, as one does in the subquery of a level above the walk.
		walks := func(root int) bool {
			embeddings := false
			for _, at := range explaintest.Subtree(nodes, root) {
				if nodes[at].Type == "Subquery Scan" {
					return false
				}
				embeddings = embeddings || nodes[at].Relation == "embeddings"
			}
			return embeddings
		}
		tests := 0
		var unkeyed, keyed []string
		for at, node := range nodes {
			if node.Type != "Subquery Scan" {
				continue
			}
			walked := false
			var checks []int
			for _, child := range children[at] {
				switch {
				case strings.HasPrefix(nodes[child].SubplanName, "SubPlan") && !hiddenSets[child]:
					checks = append(checks, child)
				case walks(child):
					walked = true
				}
			}
			if !walked {
				continue
			}
			for _, check := range checks {
				tests++
				for _, inside := range explaintest.Subtree(nodes, check) {
					scan := nodes[inside]
					indexed := slices.Contains(searchIndexScanTypes, scan.Type)
					if scan.Type != "Seq Scan" && !indexed {
						continue
					}
					table := scan.Relation
					if indexed && table == "" {
						table, _ = catalog.of(t, scan.Index)
					}
					if inHiddenSet(inside) && table == "graph_nodes" {
						continue // Its index, key and actual loops were checked above.
					}
					if inItemMap(inside) && (table == "asks" || table == "messages") && scan.Loops <= 1 {
						continue // These are whole-post maps, not per-window table scans.
					}
					// session_projects_filled is the one row that marks the session projects' fill.
					// access.SessionClause probes it with an exists that names no column of the row it
					// tests, so the probe is uncorrelated: the scan is an InitPlan of its own, and
					// Postgres runs it at most once a statement, however many windows and rows test it
					// (TestTheFillMarkerIsReadOncePerStatement). That one probe is no per-window read.
					// A scan of it as a SubPlan, as a join's input or in more than one loop reads it per
					// window or per row, and fails below as unkeyed.
					if scan.Type == "Seq Scan" && table == "session_projects_filled" &&
						strings.HasPrefix(scan.SubplanName, "InitPlan ") && scan.Loops <= 1 {
						keyed = append(keyed, fmt.Sprintf("%s as %s in %.0f loops in %s, the statement's one probe of the fill's mark",
							scan, scan.SubplanName, scan.Loops, nodes[check].SubplanName))
						continue
					}
					read := fmt.Sprintf("%s (Index Cond: %s) in %s", scan, scan.IndexCond, nodes[check].SubplanName)
					switch {
					case scan.Type == "Seq Scan" && table != "projects":
					case indexed && scan.IndexCond == "":
					case indexed && slices.Contains(searchAtACutKindFirst, table) && !strings.Contains(scan.IndexCond, ownID(inside)):
					default:
						keyed = append(keyed, read)
						continue
					}
					unkeyed = append(unkeyed, read)
				}
			}
		}
		if tests != 5 {
			t.Errorf("ranks first %t: the plan under dispatch_app holds %d window tests, SubPlans of a walk over embeddings; want the five arms':\n%s",
				ranksFirst, tests, explaintest.Outline(t, plan))
			continue
		}
		if len(unkeyed) > 0 {
			t.Errorf("ranks first %t: a window test under dispatch_app reads with no key on the item:\n  %s\n%s",
				ranksFirst, strings.Join(unkeyed, "\n  "), explaintest.Outline(t, plan))
			continue
		}
		t.Logf("ranks first %t: the five window tests read every table but projects and the fill's mark by a key:\n  %s", ranksFirst, strings.Join(keyed, "\n  "))
	}
}

// searchAtACutPostTables are the tables of the posts that the keyword legs of a search at a cut
// read by their keys: each matched comment, ask and message (searchAsOfPosts,
// searchAsOfBoundedPosts).
var searchAtACutPostTables = []string{"comments", "asks", "messages"}

// requireSearchAtACutPostsKeyed holds the keyword legs of search's meaning statement at a cut
// (groupISearchAtACutStatement), for a search that ranks each post kind first and for one that
// reads them whole, to reading each matched post by its key (searchAtACutPostReadProblems), under
// dispatch_app with groupCViewer, over groupISearchAtACutFixture, which spreads groupCRows
// comments, asks and messages over as many issues, so a read that no key serves reads every row
// of each. Other nodes of the same plan read each post table's primary key (searchAsOfShown and
// the meaning arms), so a check that asks only whether the plan uses that index does not see
// these reads (indexDisposition's searchAsOfMeaningBody rows).
//
// A control of each form compares each post's primary key with the guarded cast itself
// (store.CanonicalUUID) of the id the arm joins on, text_matched's id or text_candidates' id as
// text, in place of a uuid computed before the join, and the check must fail each: the cast's ~
// and its cast to uuid are not leakproof, so under row security the join keeps no index of the
// post's key, and the plan reads the post table another way, with a Seq Scan where the planner
// is free to choose. The four plans are explained in one transaction of the request store under
// the fixture's viewer, after one write of the fixture, and the transaction is rolled back.
func requireSearchAtACutPostsKeyed(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	explain := groupISearchAtACut
	tx, rollback := database.begin(t, explain.fixture, explain.viewer)
	defer rollback()
	setLocalRole(t, tx, store.RequestRole)
	catalog := newPlanIndexCatalog(database.Store)
	for _, form := range []struct {
		ranksFirst bool
		// key is the column each post arm compares a post's primary key with, and matched the id
		// whose guarded cast the control compares it with instead.
		key, matched string
	}{
		{ranksFirst: false, key: "v.uid", matched: "v.id"},
		{ranksFirst: true, key: "w.id", matched: "w.id::text"},
	} {
		what := fmt.Sprintf("search's meaning statement at a cut (groupISearchAtACutStatement), ranks first %t", form.ranksFirst)
		statement := groupISearchAtACutStatement(form.ranksFirst)
		control := statement
		for _, post := range []struct{ table, alias string }{{"comments", "c"}, {"asks", "k"}, {"messages", "m"}} {
			join := "join public." + post.table + " " + post.alias + " on " + post.alias + ".id = "
			if held := strings.Count(statement, join+form.key); held != 1 {
				t.Fatalf("%s holds %d of %q, want 1: the control plants on it", what, held, join+form.key)
			}
			control = strings.Replace(control, join+form.key, join+store.CanonicalUUID(form.matched), 1)
		}
		_, planJSON := explainedPlan(t, tx, statement, explain.arguments, "")
		plan := explaintest.OnePlan(t, []byte(planJSON))
		keyed, problems := searchAtACutPostReadProblems(t, catalog, plan, what)
		if len(problems) > 0 {
			t.Errorf("under dispatch_app the keyword legs read a post table with no key on the post:\n  %s\n%s",
				strings.Join(problems, "\n  "), explaintest.Outline(t, plan))
		} else {
			t.Logf("%s: the keyword legs read each post by its key:\n  %s", what, strings.Join(keyed, "\n  "))
		}
		subject := what + ", with each post's primary key compared with store.CanonicalUUID(" + form.matched + ")"
		_, controlJSON := explainedPlan(t, tx, control, explain.arguments, "")
		controlPlan := explaintest.OnePlan(t, []byte(controlJSON))
		_, refused := searchAtACutPostReadProblems(t, catalog, controlPlan, subject)
		explaintest.RequireControlFails(t, subject, "the control", "a post read by its primary key from a read of the post's table that no key serves",
			controlPlan, func(tb testing.TB) {
				for _, problem := range refused {
					tb.Errorf("%s", problem)
				}
			})
	}
}

// searchAtACutPostReadProblems reads each read of a post table (searchAtACutPostTables) that the
// keyword legs of plan, a search statement at a cut, make, and answers those a key serves and a
// phrase naming what for each read no key serves:
//
//   - In CTE text_posts, which reads each matched post's present row (searchAsOfPosts,
//     searchAsOfBoundedPosts), every read of a post table is a scan of the table's primary key
//     with an Index Cond, and the CTE reads each of the three tables so.
//   - In CTE text_standing, whose anti-join leaves out the posts a delete has marked
//     (searchAsOfBoundedPosts), a read of a post table is a scan of the table's index of the
//     deleted posts (comments_deleted, messages_deleted), which holds those posts alone, with an
//     Index Cond or without one, or a scan of its primary key with an Index Cond. This holds only
//     that no Seq Scan reads a post table there: requireSearchAtACutDeletedPostsKeyed holds the
//     anti-join to probing the deleted posts by their key.
//
// A Seq Scan of a post table in either reads every post of the table. A Bitmap Heap Scan is
// judged by the Bitmap Index Scans under it, which name the index it reads.
func searchAtACutPostReadProblems(t *testing.T, catalog *planIndexCatalog, plan json.RawMessage, what string) (keyed, problems []string) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	posts := false
	byKey := map[string]bool{}
	for at, cte := range nodes {
		if cte.SubplanName != "CTE text_posts" && cte.SubplanName != "CTE text_standing" {
			continue
		}
		posts = posts || cte.SubplanName == "CTE text_posts"
		for _, inside := range explaintest.Subtree(nodes, at) {
			scan := nodes[inside]
			indexed := slices.Contains(searchIndexScanTypes, scan.Type)
			if scan.Type != "Seq Scan" && !indexed {
				continue
			}
			table := scan.Relation
			if indexed && table == "" {
				table, _ = catalog.of(t, scan.Index)
			}
			if !slices.Contains(searchAtACutPostTables, table) {
				continue
			}
			read := fmt.Sprintf("%s (Index Cond: %s) in %s", scan, scan.IndexCond, cte.SubplanName)
			switch {
			case indexed && scan.Index == table+"_pkey" && scan.IndexCond != "":
				if cte.SubplanName == "CTE text_posts" {
					byKey[table] = true
				}
			case indexed && scan.Index == table+"_deleted" && cte.SubplanName == "CTE text_standing":
			default:
				problems = append(problems, what+": "+read)
				continue
			}
			keyed = append(keyed, read)
		}
	}
	if !posts {
		return keyed, append(problems, what+": the plan holds no CTE text_posts, the keyword legs' read of each matched post")
	}
	for _, table := range searchAtACutPostTables {
		if !byKey[table] {
			problems = append(problems, what+": CTE text_posts reads "+table+" by its primary key with an Index Cond nowhere")
		}
	}
	return keyed, problems
}

// requireSearchAtACutDeletedPostsKeyed holds the anti-join of search's meaning statement at a cut
// for a search that ranks each post kind first (groupISearchAtACutStatement(true); CTE
// text_standing, searchAsOfBoundedPosts), which leaves out the matched versions of the comments
// and messages a delete has marked, to probing each of the two tables by the matched post's key
// (deletedPostReadProblems), under dispatch_app with groupCViewer, over
// groupISearchAtACutDeletedFixture. The anti-join compares the deleted post's key with
// text_matched's uid, a column that CTE computes, so under row security its condition is
// leakproof and the planner can probe the post's primary key or its index of the deleted posts by
// the key. searchAtACutPostReadProblems accepts any read of that index in CTE text_standing, with
// an Index Cond or without one, so this is the check that holds the comparison's form.
//
// A control compares each deleted post's key with the guarded cast of the matched version's id
// itself (store.CanonicalUUID of v.id), as the anti-join compared it before, and the check must
// fail it: the cast's ~ and its cast to uuid are not leakproof, so under row security the
// comparison waits behind the table's policy, and the plan reads the deleted posts with no Index
// Cond on their key. Both plans are explained in one transaction of the request store under the
// fixture's viewer, after one write of the fixture, and the transaction is rolled back.
func requireSearchAtACutDeletedPostsKeyed(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	tx, rollback := database.begin(t, groupISearchAtACutDeletedFixture, groupISearchAtACut.viewer)
	defer rollback()
	setLocalRole(t, tx, store.RequestRole)
	catalog := newPlanIndexCatalog(database.Store)
	what := "search's meaning statement at a cut (groupISearchAtACutStatement), ranks first true"
	statement := groupISearchAtACutStatement(true)
	control := statement
	for _, table := range searchAtACutDeletedPostTables {
		antiJoin := "public." + table + " d where d.id = "
		if held := strings.Count(statement, antiJoin+"v.uid"); held != 1 {
			t.Fatalf("%s holds %d of %q, want 1: the control plants on it", what, held, antiJoin+"v.uid")
		}
		control = strings.Replace(control, antiJoin+"v.uid", antiJoin+store.CanonicalUUID("v.id"), 1)
	}
	_, planJSON := explainedPlan(t, tx, statement, groupISearchAtACut.arguments, "")
	plan := explaintest.OnePlan(t, []byte(planJSON))
	keyed, problems := deletedPostReadProblems(t, catalog, plan, what)
	if len(problems) > 0 {
		t.Errorf("under dispatch_app the anti-join reads the deleted posts with no key on the post:\n  %s\n%s",
			strings.Join(problems, "\n  "), explaintest.Outline(t, plan))
	} else {
		t.Logf("%s: the anti-join reads each deleted post by its key:\n  %s", what, strings.Join(keyed, "\n  "))
	}
	subject := what + ", with each deleted post's key compared with store.CanonicalUUID(v.id)"
	_, controlJSON := explainedPlan(t, tx, control, groupISearchAtACut.arguments, "")
	controlPlan := explaintest.OnePlan(t, []byte(controlJSON))
	_, refused := deletedPostReadProblems(t, catalog, controlPlan, subject)
	explaintest.RequireControlFails(t, subject, "the control", "a deleted post read by its key from a read of the deleted posts that no key serves",
		controlPlan, func(tb testing.TB) {
			for _, problem := range refused {
				tb.Errorf("%s", problem)
			}
		})
}

// searchAtACutDeletedPostTables are the tables whose deleted posts the anti-join of a search at a
// cut that ranks first leaves out (searchAsOfBoundedPosts): comments and messages, the two posts
// a delete marks.
var searchAtACutDeletedPostTables = []string{"comments", "messages"}

// deletedPostReadProblems reads each read of a table of searchAtACutDeletedPostTables in CTE
// text_standing of plan, a search statement at a cut that ranks first, and answers those that are
// a scan of the table's primary key or of its index of the deleted posts (comments_deleted,
// messages_deleted), each keyed on id alone, with an Index Cond, and a phrase naming what for each
// other read - a Seq Scan, a scan of either index with no Index Cond, which reads every deleted
// post, or a scan of another index - and for a table CTE text_standing reads so nowhere. A Bitmap
// Heap Scan is judged by the Bitmap Index Scans under it, which name the index it reads.
func deletedPostReadProblems(t *testing.T, catalog *planIndexCatalog, plan json.RawMessage, what string) (keyed, problems []string) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	standing := false
	byKey := map[string]bool{}
	for at, cte := range nodes {
		if cte.SubplanName != "CTE text_standing" {
			continue
		}
		standing = true
		for _, inside := range explaintest.Subtree(nodes, at) {
			scan := nodes[inside]
			indexed := slices.Contains(searchIndexScanTypes, scan.Type)
			if scan.Type != "Seq Scan" && !indexed {
				continue
			}
			table := scan.Relation
			if indexed && table == "" {
				table, _ = catalog.of(t, scan.Index)
			}
			if !slices.Contains(searchAtACutDeletedPostTables, table) {
				continue
			}
			read := fmt.Sprintf("%s (Index Cond: %s) in %s", scan, scan.IndexCond, cte.SubplanName)
			if !indexed || (scan.Index != table+"_pkey" && scan.Index != table+"_deleted") || scan.IndexCond == "" {
				problems = append(problems, what+": "+read)
				continue
			}
			byKey[table] = true
			keyed = append(keyed, read)
		}
	}
	if !standing {
		return keyed, append(problems, what+": the plan holds no CTE text_standing, the anti-join of the deleted posts")
	}
	for _, table := range searchAtACutDeletedPostTables {
		if !byKey[table] {
			problems = append(problems, what+": CTE text_standing reads "+table+" by its primary key or its index of the deleted posts with an Index Cond nowhere")
		}
	}
	return keyed, problems
}

// computedKeyRead is one request read that compares a table's key with an expression of another
// relation's column, the comparison group I's search finds where the key is compared with the
// expression itself (expressionOfAnotherRelationsColumn, builtComparison), or the coalesce
// witness. A fixed read computes the expression apart from the table's condition (form F1), in a
// column of a sub-select behind `offset 0`, which the read joins on. A kept read compares the key
// with the expression of an outer row's column in its own lateral or correlated sub-select, and
// keeps it by its measurement alone (shownRead, textVersionsDeletedAtRead). explain is the read
// over a fixture that holds groupCRows rows of table, aliases the read's aliases of table that
// compare the key, index the table's index of that key, and fixed the text of the read's statement
// that its control replaces with old: one change that compares the key with the expression itself
// in a join of the table at the expression's own query level.
//
// topLevel, set in place of aliases, judges each read of table that the statement's own plan
// makes, under no subplan - no CTE's, InitPlan's or SubPlan's (underASubplan) - for a read at a cut
// whose table the cut's shadow (asof.Bind) reads under the shadow's own alias, which EXPLAIN
// renames where the statement reads the shadow more than once, and which runs in no subplan while
// the table's other reads in the statement each run in one.
type computedKeyRead struct {
	at           string
	explain      *indexExplain
	table, index string
	aliases      []string
	topLevel     bool
	fixed, old   string
}

// askRowFromJoiningTheExpressions is askRowFrom with the anchor's and the approval request's
// documents joined on the guarded cast and the cast of the ask's jsonb themselves: the control's
// form of its joins.
var askRowFromJoiningTheExpressions = `from asks a
	left join artifacts ba on ba.id = a.block_artifact_id
	left join artifacts aa on aa.id = ` + store.CastableUUID(`a.anchor->>'artifact_id'`) + `
	left join artifacts pa on pa.id = (a.approval->>'artifact_id')::uuid`

// anchorRefreshRead is the computedKeyRead of the anchor refresh's read statement
// (docs.AnchorRefreshedAsksStatement, docs.AnchorRefreshedCommentsStatement) of the row of groupCID
// kind and number groupCRead, whose table's alias is row: its join of artifacts aa on its anchor's
// document, computed apart, and that join on store.CastableUUID itself.
func anchorRefreshRead(at, statement, row, kind string) computedKeyRead {
	cast := store.CastableUUID(row + `.anchor->>'artifact_id'`)
	return computedKeyRead{at: at, explain: groupCStatement(statement, []string{groupCID(kind, groupCRead)}),
		table: "artifacts", index: "artifacts_pkey", aliases: []string{"aa"},
		fixed: "\n\t\tcross join lateral (select " + cast + " as id offset 0) anchor_artifact\n\t\tleft join artifacts aa on aa.id = anchor_artifact.id",
		old:   "\n\t\tleft join artifacts aa on aa.id = " + cast}
}

// shownRead is the computedKeyRead of searchAsOfShown's lateral probe of a hit of kind, at, in
// search's meaning statement at a cut (groupISearchAtACut), a kept read: its read of table, which
// the probe aliases alias, by table's primary key with an Index Cond, the probe comparing the key
// with store.CanonicalUUID of the hit's id, r.id, in its own condition. columns is the probe's
// select list and joins what it joins after table, as searchAsOfShown writes them. Its control
// takes the probe out of its lateral sub-select and joins table at the page's own level on the
// same condition, `left join <table> <alias> on r.kind = '<kind>' and <alias>.id = <the cast of
// r.id>`, then joins and selects as the probe did, so the key is compared with an expression of
// r's column in a join at r's level: the form whose controls in computedKeyReads' join rows read
// their tables with no Index Cond. The page is no subplan of its own: page and ranked_page are
// each read once, so PostgreSQL plans them inside the statement's own plan, where each probe, and
// its control's join, is the only read of its table. The statement's other reads of asks and
// comments each run in a subplan: text_posts' and the meaning arms' in their CTEs, and
// searchAsOfTexts' read of an ask hit's text in a SubPlan. So each row judges the reads of its
// table in no subplan (topLevel).
func shownRead(at, kind, table, alias, columns, joins string) computedKeyRead {
	condition := "r.kind = '" + kind + "' and " + alias + ".id = " + store.CanonicalUUID("r.id")
	lateral, shown := "\n    left join lateral (\n      "+columns, "\n    ) shown_"+kind+" on true"
	return computedKeyRead{at: at, explain: groupISearchAtACut, table: table, index: table + "_pkey", topLevel: true,
		fixed: lateral + "\n        from " + table + " " + alias + joins + "\n       where " + condition + "\n      offset 0" + shown,
		old:   "\n    left join " + table + " " + alias + " on " + condition + joins + lateral + shown}
}

// shownAskColumns and shownAskJoins are the select list of searchAsOfShown's probe of an ask hit
// and the joins after its asks, as searchAsOfShown writes them, for shownRead.
var shownAskColumns = `select case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
             coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `) as artifact_id,
             ` + askBlockNodeSQL + ` as block_id,
             p.key as owner_project, a.slug as owner_slug, a.name as owner_name`

const shownAskJoins = "\n        " + searchAsOfAskDocument + "\n        left join artifacts a on a.id = k_document.id\n        left join projects p on p.key = a.project_key"

// textVersionsDeletedAtRead is the computedKeyRead of the keyword relation's read of the delete
// mark of a version of kind (store.TextVersions.SQL's deleted_at) from table, aliased alias there,
// a kept read: by its primary key with an Index Cond, the read comparing the key with the
// version's guarded cast in its own correlated sub-select, which CI job 149335203952, on
// PostgreSQL 18.6, planned under dispatch_app as an Index Cond on table's primary key. Its control
// reads the delete mark from table left joined at the version's own level on the same comparison,
// `left join public.<table> <alias> on v.kind = '<kind>' and <alias>.id = <the guarded cast of
// v.id>`, in place of the sub-select: so fixed runs from the sub-select to the relation's from
// clause, and old keeps the text between them, the other kind's read among it. It explains a read
// of the relation at groupACut for the deleted_at of the version of kind whose id is id, over
// groupISearchAtACutFixture, which holds a version at the cut of each fixture comment and message
// and groupCRows rows of each table. api's search at a cut reads the relation
// (searchAsOfVersions) and none of its statements reads deleted_at, so no plan of theirs holds
// this read; this one reads the column of the relation's contract, as a reader of the relation
// may.
func textVersionsDeletedAtRead(kind, table, alias, id string) computedKeyRead {
	guarded := "case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end"
	versions := store.TextVersions{Cut: groupACut}.SQL()
	read := "(select " + alias + ".deleted_at from public." + table + " " + alias + "\n                                where " + alias + ".id = " + guarded + ")"
	const from = "\n   from public.search_text_versions v"
	fixed := read
	if start, end := strings.Index(versions, read), strings.Index(versions, from); start >= 0 && end > start {
		fixed = versions[start : end+len(from)]
	}
	return computedKeyRead{at: "store/text_versions.go TextVersions.SQL, its read of a " + kind + "'s delete mark, read by api/search_as_of.go searchAsOfVersions",
		explain: &indexExplain{viewer: groupCViewer, fixture: groupISearchAtACutFixture, arguments: []any{id},
			statement: `select v.deleted_at from ` + versions + ` v where v.kind = '` + kind + `' and v.id = $1`},
		table: table, index: table + "_pkey", aliases: []string{alias},
		fixed: fixed,
		old:   alias + ".deleted_at" + fixed[len(read):] + "\n   left join public." + table + " " + alias + " on v.kind = '" + kind + "' and " + alias + ".id = " + guarded}
}

// coalesceWitnessJoin is the coalesce witness's join of an ask's document, its own or its block's,
// on coalesce of the ask's two columns computed in a column of its own behind `offset 0`.
const coalesceWitnessJoin = "\n\tcross join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) owning\n\tleft join artifacts a on a.id = owning.id"

// coalesceWitness is the coalesce witness: a read no request makes, planted to measure under
// dispatch_app how a key compared with coalesce of another relation's columns reads, the
// comparison group I's search finds (expressionOfAnotherRelationsColumn, expressionOnTheLeft). It
// reads the document of the ask of groupCAsk over groupCFixture, joining artifacts on coalesce
// computed apart behind `offset 0`, which must read artifacts by artifacts_pkey with an Index
// Cond; its control joins on coalesce itself, which must not: contain_leaked_vars_walker
// (src/backend/optimizer/util/clauses.c) lists no CoalesceExpr among the nodes it passes, so its
// default holds the comparison leaky, and under row security the comparison waits behind
// artifacts' policy, as a cast and a case of another relation's column in a join wait in the
// controls of computedKeyReads' join rows.
var coalesceWitness = computedKeyRead{at: "the coalesce witness, a planted read of an ask's document on coalesce(k.artifact_id, k.block_artifact_id)",
	explain: groupCStatement("select k.id, a.ref_key from asks k"+coalesceWitnessJoin+"\n\twhere k.id = any($1::uuid[])", []string{groupCAsk}),
	table:   "artifacts", index: "artifacts_pkey", aliases: []string{"a"},
	fixed: coalesceWitnessJoin,
	old:   "\n\tleft join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)"}

var groupIDocumentMarksFixture = append(slices.Clone(groupCFixture),
	groupCRowsOf(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select %[2]s, now(), '{"kind":"user","id":"alice"}', 1 from generate_series(1, %[3]d) n`, "b"),
	`update asks set block_artifact_id = '`+groupCArtifact+`', block_id = 'marked_q' where id = '`+groupCAsk+`'`,
	`analyze asks, artifact_deletions`)

var groupILiveDocumentRead = &indexExplain{
	fixture: groupIDocumentMarksFixture, viewer: groupCViewer, arguments: []any{[]string{groupCAsk}},
	statement: `select a.id from asks a where a.id = any($1::uuid[]) and ` + askOfLiveDocument,
}

var groupIDecisionReadings = &indexExplain{
	fixture: groupIDocumentMarksFixture, viewer: groupCViewer,
	statement: decisionEntriesRead(), arguments: []any{groupCIssue, refs.VisibilityArg(groupCActor), entryFactKinds, pmdoc.WaitingTypes()},
}

// computedKeyReads are the request reads that compare a table's key with an expression of another
// relation's column - the fixed reads, which compute it apart, and the kept reads of shownRead and
// textVersionsDeletedAtRead - and the coalesce witness. askRowFrom's row explains a document's ask
// list (listArtifactAsksQueryAll) of groupCArtifact, which no fixture ask is on, so the read is of
// few asks and each join a probe of artifacts' 2,000 rows. askRowFrom's,
// AsksWordingUnknownStatement's and the anchor refresh's rows are computedKeyReads' join rows:
// fixed reads whose controls CI's plans show reading their tables by a Seq Scan.
var computedKeyReads = []computedKeyRead{
	{at: "api/ask_rows.go var askRowFrom, read by api/asks.go var listArtifactAsksQueryAll", explain: groupCStatement(listArtifactAsksQueryAll, groupCArtifact),
		table: "artifacts", index: "artifacts_pkey", aliases: []string{"aa", "pa"}, fixed: askRowFrom, old: askRowFromJoiningTheExpressions},
	{at: "asof/shadows_asks.go var AsksWordingUnknownStatement", explain: groupDAtCut(asof.AsksWordingUnknownStatement, []string{groupCAsk}, groupACut),
		table: "asks", index: "asks_pkey", aliases: []string{"r"},
		fixed: "\n\tcross join lateral (select case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end as uuid offset 0) a_id\n\tjoin public.asks r on r.id = a_id.uuid",
		old:   "\n\tjoin public.asks r on r.id = (case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)"},
	anchorRefreshRead("docs/anchor_refresh.go var AnchorRefreshedAsksStatement", docs.AnchorRefreshedAsksStatement, "a", "a"),
	anchorRefreshRead("docs/anchor_refresh.go var AnchorRefreshedCommentsStatement", docs.AnchorRefreshedCommentsStatement, "c", "c"),
	{at: "api/issue_ask_lifecycle.go const askOfLiveDocument", explain: groupILiveDocumentRead,
		table: "artifact_deletions", index: "artifact_deletions_pkey", aliases: []string{"d"},
		fixed: "from (select coalesce(a.block_artifact_id,\n\t\t\tcase when a.kind = 'approval' then (a.approval->>'artifact_id')::uuid end) as id offset 0) document_address\n\t\tjoin artifact_deletions d on d.artifact_id = document_address.id\n\t\twhere d.deleted_at is not null",
		old:   "from artifact_deletions d\n\t\twhere d.deleted_at is not null and d.artifact_id = coalesce(a.block_artifact_id,\n\t\t\tcase when a.kind = 'approval' then (a.approval->>'artifact_id')::uuid end)"},
	{at: "api/decision_entries.go decisionEntriesRead, its reading's document delete mark", explain: groupIDecisionReadings,
		table: "artifacts", index: "artifacts_ref_key_key", aliases: []string{"reading_document"},
		fixed: "from (select split_part(r.id, '#', 1) as ref_key offset 0) reading_address\n\t\t                          join artifacts reading_document on reading_document.ref_key = reading_address.ref_key\n\t\t                          join artifact_deletions reading_deletion on reading_deletion.artifact_id = reading_document.id\n\t\t                          where reading_deletion.deleted_at is not null",
		old:   "from artifacts reading_document\n\t\t                          join artifact_deletions reading_deletion on reading_deletion.artifact_id = reading_document.id\n\t\t                          where reading_document.ref_key = split_part(r.id, '#', 1) and reading_deletion.deleted_at is not null"},
	shownRead("api/search_as_of.go var searchAsOfShown, its lateral probe of an ask hit (shown_ask)", "ask", "asks", "k", shownAskColumns, shownAskJoins),
	shownRead("api/search_as_of.go var searchAsOfShown, its lateral probe of a comment hit (shown_comment)", "comment", "comments", "c",
		"select coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid) as artifact_id", ""),
	textVersionsDeletedAtRead("comment", "comments", "c", groupCComment),
	textVersionsDeletedAtRead("message", "messages", "m", groupCMessage),
	coalesceWitness,
}

// requireComputedKeysKeepTheirIndexes holds each read of computedKeyReads to reading its table, as
// each alias that compares the key, or in the statement's own plan for a read of topLevel, by the
// key's index with an Index Cond (computedKeyReadProblems), under dispatch_app with the read's
// viewer, over its fixture. A control of each makes one change to the read's statement (fixed
// replaced by old) that compares the key with the expression itself in a join of the table at the
// expression's own query level, and the check must fail it. Under row security PostgreSQL tests
// such a join's condition after the table's policy, since the expression's functions, and
// coalesce, are not leakproof, and the plan reads the table another way, with a Seq Scan where the
// planner is free to choose: CI's plans of the controls of computedKeyReads' join rows read their
// tables so. That measures those joins and no other form: a kept read's own row is all that holds
// its comparison, in its lateral or correlated sub-select, to the key, and its plan says nothing
// of another such comparison. Each read's plan and its control's are explained in one transaction
// of the request store under the read's viewer, after one write of its fixture, and the
// transaction is rolled back.
func requireComputedKeysKeepTheirIndexes(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	catalog := newPlanIndexCatalog(database.Store)
	for _, read := range computedKeyReads {
		t.Run(read.at, func(t *testing.T) {
			explain := read.explain
			if held := strings.Count(explain.statement, read.fixed); held != 1 {
				t.Fatalf("%s holds %d of the text its control replaces, want 1: the control plants on it", read.at, held)
			}
			tx, rollback := database.begin(t, explain.fixture, explain.viewer)
			defer rollback()
			setLocalRole(t, tx, store.RequestRole)
			_, planJSON := explainedPlan(t, tx, explain.statement, explain.arguments, "")
			plan := explaintest.OnePlan(t, []byte(planJSON))
			keyed, problems := computedKeyReadProblems(t, catalog, plan, read, read.at)
			if len(problems) > 0 {
				t.Errorf("under dispatch_app the read takes %s by no Index Cond on its key:\n  %s\n%s",
					read.table, strings.Join(problems, "\n  "), explaintest.Outline(t, plan))
			} else {
				t.Logf("%s reads %s by its key:\n  %s", read.at, read.table, strings.Join(keyed, "\n  "))
			}
			subject := read.at + ", with " + read.table + "' key compared with the expression itself in a join"
			_, controlJSON := explainedPlan(t, tx, strings.Replace(explain.statement, read.fixed, read.old, 1), explain.arguments, "")
			controlPlan := explaintest.OnePlan(t, []byte(controlJSON))
			_, refused := computedKeyReadProblems(t, catalog, controlPlan, read, subject)
			explaintest.RequireControlFails(t, subject, "the control", "a read of "+read.table+" by "+read.index+" from one that no key serves",
				controlPlan, func(tb testing.TB) {
					for _, problem := range refused {
						tb.Errorf("%s", problem)
					}
				})
		})
	}
}

// computedKeyReadProblems reads each read of read's table under one of read's aliases in plan, or
// for a read of topLevel each read of the table in no subplan (underASubplan), and answers those
// that are a scan of read's index with an Index Cond and a phrase naming what for each other: a
// Seq Scan, which reads every row, or a scan of an index with no Index Cond, which reads the whole
// index, or of another index. An alias, or for a read of topLevel the statement's own plan, that
// reads the table by the index with an Index Cond nowhere is a problem too. A Bitmap Index Scan
// names no relation and no alias: its table is its index's (planIndexCatalog), and its alias the
// Bitmap Heap Scan's above it. Other reads of the table, a table's policy among them, are not
// judged.
func computedKeyReadProblems(t *testing.T, catalog *planIndexCatalog, plan json.RawMessage, read computedKeyRead, what string) (keyed, problems []string) {
	t.Helper()
	const ownPlan = "the statement's own plan"
	nodes := explaintest.Nodes(t, plan)
	byKey := map[string]bool{}
	for at, scan := range nodes {
		indexed := slices.Contains(searchIndexScanTypes, scan.Type)
		if scan.Type != "Seq Scan" && !indexed {
			continue
		}
		table := scan.Relation
		if indexed && table == "" {
			table, _ = catalog.of(t, scan.Index)
		}
		alias := scan.Alias
		for above := scan.Parent; alias == "" && above >= 0; above = nodes[above].Parent {
			if nodes[above].Type == "Bitmap Heap Scan" {
				alias = nodes[above].Alias
			}
		}
		if table != read.table {
			continue
		}
		part := alias
		switch {
		case read.topLevel:
			if underASubplan(nodes, at) {
				continue
			}
			part = ownPlan
		case !slices.Contains(read.aliases, alias):
			continue
		}
		described := fmt.Sprintf("%s as %s (Index Cond: %s)", scan, alias, scan.IndexCond)
		if !indexed || scan.Index != read.index || scan.IndexCond == "" {
			problems = append(problems, what+": "+described)
			continue
		}
		byKey[part] = true
		keyed = append(keyed, described)
	}
	if read.topLevel {
		if !byKey[ownPlan] {
			problems = append(problems, what+": "+ownPlan+" reads "+read.table+" by "+read.index+" with an Index Cond nowhere")
		}
		return keyed, problems
	}
	for _, alias := range read.aliases {
		if !byKey[alias] {
			problems = append(problems, what+": the plan reads "+read.table+" as "+alias+" by "+read.index+" with an Index Cond nowhere")
		}
	}
	return keyed, problems
}

// underASubplan reports whether the node at position at of nodes, explaintest.Nodes' answer, runs
// in a subplan of the statement: it, or a node above it, begins one - a CTE's, an InitPlan's or a
// SubPlan's - which the plan names in its Subplan Name.
func underASubplan(nodes []explaintest.Node, at int) bool {
	for ; at >= 0; at = nodes[at].Parent {
		if nodes[at].SubplanName != "" {
			return true
		}
	}
	return false
}

// requireNamedReadsKept holds each read of reads, which the statement of group I at names in its
// plan (indexExplain.reads), to that read as the owner makes it: ownerJSON is the plan of the
// statement as the owner, explained in the transaction and over the fixture of requestJSON, its
// plan under dispatch_app (explainUnderRequestRole). Each plan must make the read in one scan of
// its relation under its alias, in the CTE it names (namedReadIn), so a read missing from either
// plan fails and no other node of the plan stands in for it. A read of sameAsOwner must be the
// same node through the same indexes under dispatch_app as under the owner, a full read where the
// owner reads its table whole. Any other read the owner must make through an index with an Index
// Cond, which shows its fixture large enough for a lost index to show, and dispatch_app through
// each such index with an Index Cond too.
func requireNamedReadsKept(t *testing.T, at string, form indexForm, reads []planRead, ownerJSON, requestJSON string) {
	t.Helper()
	ownerPlan, requestPlan := explaintest.OnePlan(t, []byte(ownerJSON)), explaintest.OnePlan(t, []byte(requestJSON))
	ownerNodes, requestNodes := explaintest.Nodes(t, ownerPlan), explaintest.Nodes(t, requestPlan)
	var kept, problems []string
	for _, read := range reads {
		named := fmt.Sprintf("%s, %s as %s", read.what, read.relation, read.alias)
		asOwner, problem := namedReadIn(t, ownerPlan, ownerNodes, read)
		if problem != "" {
			problems = append(problems, named+": the plan as the owner "+problem)
			continue
		}
		underRole, problem := namedReadIn(t, requestPlan, requestNodes, read)
		if problem != "" {
			problems = append(problems, named+": the plan under dispatch_app "+problem)
			continue
		}
		compared := fmt.Sprintf("%s: as the owner %s, under dispatch_app %s", named, asOwner, underRole)
		var lost []string
		for _, index := range asOwner.keyed() {
			if !slices.Contains(underRole.keyed(), index) {
				lost = append(lost, index)
			}
		}
		switch {
		case read.sameAsOwner && asOwner.taken() != underRole.taken():
			problems = append(problems, compared+": not the same node through the same indexes")
		case read.sameAsOwner:
			kept = append(kept, compared)
		case len(asOwner.keyed()) == 0:
			problems = append(problems, compared+": as the owner it reads through no index with an Index Cond, so its fixture shows no index the read could lose")
		case len(lost) > 0:
			problems = append(problems, compared+": it loses "+strings.Join(lost, ", "))
		default:
			kept = append(kept, compared)
		}
	}
	if len(kept) > 0 {
		t.Logf("%s (%s): each of these named reads takes under dispatch_app what it takes as the owner:\n  %s", at, form, strings.Join(kept, "\n  "))
	}
	if len(problems) > 0 {
		t.Errorf("%s (%s): a named read is missing from a plan, or does not take under dispatch_app what it takes as the owner:\n  %s\nthe plan as the owner:\n%s\nthe plan under dispatch_app:\n%s",
			at, form, strings.Join(problems, "\n  "), explaintest.Outline(t, ownerPlan), explaintest.Outline(t, requestPlan))
		t.Logf("%s (%s): the plan as the owner:\n%s\nthe plan under dispatch_app:\n%s", at, form, ownerJSON, requestJSON)
	}
}

// namedRead is a planRead as one plan makes it: its scan, and each node that reads an index for
// it - an index scan itself, or each Bitmap Index Scan a bitmap heap scan's bitmap is built from
// (explaintest.BitmapHeapScans) - none for a full read.
type namedRead struct {
	scan    explaintest.Node
	indexes []explaintest.Node
}

// keyed is each index r reads through with an Index Cond.
func (r namedRead) keyed() []string {
	var keyed []string
	for _, index := range r.indexes {
		if index.IndexCond != "" {
			keyed = append(keyed, index.Index)
		}
	}
	return keyed
}

// taken is r's node and the indexes it reads through, one read with no Index Cond marked so: what
// two plans of one read share where they make the same read.
func (r namedRead) taken() string {
	var indexes []string
	for _, index := range r.indexes {
		if index.IndexCond == "" {
			indexes = append(indexes, index.Index+" with no Index Cond")
			continue
		}
		indexes = append(indexes, index.Index)
	}
	if len(indexes) == 0 {
		return r.scan.Type
	}
	slices.Sort(indexes)
	return r.scan.Type + " through " + strings.Join(indexes, ", ")
}

// String is r as a failure and the log cite it: its node, and each index with its Index Cond.
func (r namedRead) String() string {
	text := r.scan.Type
	for _, index := range r.indexes {
		text += fmt.Sprintf(" through %s (Index Cond: %s)", index.Index, index.IndexCond)
	}
	return text
}

// namedReadIn is read as plan, whose nodes are nodes (explaintest.Nodes), makes it, and a problem
// where nodes hold no scan of read's relation under read's alias, more than one, or the one in
// another part of the plan than the CTE read names (cteOf).
func namedReadIn(t testing.TB, plan json.RawMessage, nodes []explaintest.Node, read planRead) (namedRead, string) {
	t.Helper()
	var scans []int
	for at, node := range nodes {
		if node.Relation == read.relation && node.Alias == read.alias {
			scans = append(scans, at)
		}
	}
	if len(scans) != 1 {
		return namedRead{}, fmt.Sprintf("holds %d scans of %s as %s, want one", len(scans), read.relation, read.alias)
	}
	if in := cteOf(nodes, scans[0]); in != read.cte {
		return namedRead{}, fmt.Sprintf("reads %s as %s in %s, not in %s", read.relation, read.alias, planPart(in), planPart(read.cte))
	}
	made := namedRead{scan: nodes[scans[0]]}
	switch made.scan.Type {
	case "Index Scan", "Index Only Scan":
		made.indexes = []explaintest.Node{made.scan}
	case "Bitmap Heap Scan":
		for _, heap := range explaintest.BitmapHeapScans(t, plan, read.relation) {
			if heap.Scan.Alias == read.alias {
				made.indexes = heap.BitmapIndexScans
			}
		}
	}
	return made, ""
}

// cteOf is the CTE whose plan holds the node at position at of nodes, explaintest.Nodes' answer,
// as the plan names it ("CTE <name>"): the nearest node at or above it that begins a CTE's plan.
// It is empty where the statement's own plan holds the node.
func cteOf(nodes []explaintest.Node, at int) string {
	for ; at >= 0; at = nodes[at].Parent {
		if strings.HasPrefix(nodes[at].SubplanName, "CTE ") {
			return nodes[at].SubplanName
		}
	}
	return ""
}

// planPart names the part of a plan whose CTE cteOf answers as cte.
func planPart(cte string) string {
	if cte == "" {
		return "the statement's own plan"
	}
	return cte
}

// graphReadsFixture is privateGraphFixture with groupCRows mentions from documents to comments and
// as many to issues, each document n mentioning comment n and issue n, so refs, the arm of
// graph_edge_links every node kind meets, holds rows to weigh; with each comment n written on
// document n and replying to block b1 of comment n, and every issue n but the first a child of
// issue n/2 (rounded down), so the partial indexes the arms out of a comment and out of an issue
// may read (comments_artifact_id, comments_replies_to_block, issues_parent_key) hold every row
// rather than none, which an empty index's read costs nothing to whatever condition it is read by.
// The parents are many, as production's are: an inbound read compares the far end with its id as a
// value read once before the read (refs.readEdgeRows), which the planner sizes by the column's
// distinct values: the fewer parents parent_key holds, the more rows of issues the planner sizes a
// read into one issue by parent_key at, up to every row, where it scans issues whole. Here the
// issues hold groupCRows/2 parents, groupCTextEnd has one child, issue groupCRows, and each issue's
// chain to the first halves its number at each link, so the tree is about log2(groupCRows) links
// deep, within the depth no write may pass (refs.IssueDepthCap).
// graphReadsFilled is every table it writes groupCRows rows of or more.
var (
	graphReadsFixture = append(slices.Clone(privateGraphFixture[:len(privateGraphFixture)-1]),
		fmt.Sprintf(`insert into refs (from_kind, from_id, to_kind, to_id, kind)
			select 'artifact', '00000000-0000-4000-b000-' || lpad(n::text, 12, '0'), 'comment', '00000000-0000-4000-c000-' || lpad(n::text, 12, '0'), 'mentions'
			from generate_series(1, %[2]d) n
			union all
			select 'artifact', '00000000-0000-4000-b000-' || lpad(n::text, 12, '0'), 'issue', '%[1]s-' || n, 'mentions'
			from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
		`update comments set issue_key = null, artifact_id = ('00000000-0000-4000-b000-' || right(id::text, 12))::uuid,
			replies_to_block = 'comment/' || id::text || '#b1'`,
		// Half the asks and their followers carry their graph node (so asks_node_address and
		// ask_followers_node_address have rows to weigh in the tuple arm's exists probes, and
		// graph_tuples holds ask anchored_to, owned_by, followed_by and shaped tuples), while the
		// other half keep node_kind null (so the legacy asks and ask_followers arms weigh their
		// rows too). Odd asks belong to their document and even asks are anchored to theirs.
		fmt.Sprintf(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
			select 'ask', '00000000-0000-4000-a000-' || lpad(n::text, 12, '0'), 'ask', 'project', 'live', now(), '{}'::jsonb, 0, '%[1]s'
			from generate_series(1, %[2]d) n
			union all
			select 'artifact', '%[1]s-' || n || '/sheet-' || n, 'artifact', 'project', 'live', now(), '{}'::jsonb, 0, '%[1]s'
			from generate_series(1, %[2]d) n
			union all
			select 'session', 'agent-' || n, 'session', 'project', 'live', now(), '{}'::jsonb, 0, null
			from generate_series(1, %[2]d) n`, groupCProject, groupCRows/2),
		fmt.Sprintf(`update asks set
			issue_key = case when right(id::text, 12)::int %% 2 = 1 then null else issue_key end,
			artifact_id = case when right(id::text, 12)::int %% 2 = 1 then ('00000000-0000-4000-b000-' || right(id::text, 12))::uuid end,
			anchor = case when right(id::text, 12)::int %% 2 = 0 then jsonb_build_object('artifact_id', '00000000-0000-4000-b000-' || right(id::text, 12)) end,
			node_kind = case when right(id::text, 12)::int <= %[1]d then 'ask' end,
			node_address = case when right(id::text, 12)::int <= %[1]d then id::text end`, groupCRows/2),
		fmt.Sprintf(`update ask_followers set node_kind = 'ask', node_address = ask_id::text
			where right(ask_id::text, 12)::int <= %[1]d`, groupCRows/2),
		fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'ask', '00000000-0000-4000-a000-' || lpad(n::text, 12, '0'),
			       case when n %% 2 = 1 then 'owned_by' else 'anchored_to' end,
			       'artifact', '%[1]s-' || n || '/sheet-' || n, now(), '{}'::jsonb, 0
			from generate_series(1, %[2]d) n
			union all
			select 'ask', '00000000-0000-4000-a000-' || lpad(n::text, 12, '0'), 'followed_by',
			       'session', 'agent-' || n, now(), '{}'::jsonb, 0
			from generate_series(1, %[2]d) n
			union all
			select 'ask', '00000000-0000-4000-a000-' || lpad(n::text, 12, '0'), 'shaped',
			       'block', '%[1]s/doc/sheet-' || n || '#b1', now(), '{}'::jsonb, 0
			from generate_series(1, %[2]d) n`, groupCProject, groupCRows/2),
		`update issues set parent_key = '`+groupCProject+`-' || (number / 2) where project_key = '`+groupCProject+`' and key <> '`+groupCIssue+`'`,
		`analyze issues`,
		privateGraphFixture[len(privateGraphFixture)-1])
	graphReadsFilled = []string{"issues", "artifacts", "asks", "comments", "messages", "ask_followers", "comment_blocks",
		"message_blocks", "ask_blocks", "comment_block_refs", "message_block_refs", "ask_block_refs", "block_refs", "components",
		"component_depends", "issue_component_members", "refs", "graph_nodes", "graph_tuples"}
)

// privateGraphFixture is groupCFixture with a private project, HUSH, which REFX's viewer does not
// see, and groupCRows block nodes of REFX each mentioning an issue of its own number, and as many
// person nodes: the rows a graph_edges read's tuple arm and a graph_nodes read weigh.
var privateGraphFixture = append(slices.Clone(groupCFixture[:len(groupCFixture)-1]),
	`insert into projects (key, name, default_assignee, visibility) values ('HUSH', 'Hushed', 'alice', 'private')`,
	fmt.Sprintf(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
		select 'block', '%[1]s/doc/sheet-' || n || '#b1', 'block', 'project', 'live', now(), '{}'::jsonb, 0, '%[1]s' from generate_series(1, %[2]d) n
		union all
		select 'person', 'person-' || n, 'person', 'project', 'live', now(), '{}'::jsonb, 0, null from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
	fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'block', '%[1]s/doc/sheet-' || n || '#b1', 'mentions', 'issue', '%[1]s-' || n, now(), '{}'::jsonb, 0 from generate_series(1, %[2]d) n`, groupCProject, groupCRows),
	groupCFixture[len(groupCFixture)-1])

// requireGraphReadsKeepTheirIndexesWhileAProjectIsPrivate holds a graph_edges read and a
// graph_nodes read to their indexes while one project is private, so that the policies of
// graph_tuples and graph_nodes do not take their fast path and call the per-kind rule functions,
// dispatch_tuple_end_visible and dispatch_node_visible, behind it: refs.Edges'
// read of an issue's edges, whose tuple arm reads graph_tuples_as_of_in, and refs.Node's read of a
// person, which reads graph_nodes_pkey. Each plan must name the index and the function.
func requireGraphReadsKeepTheirIndexesWhileAProjectIsPrivate(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	for _, read := range []struct {
		what, index, function string
		explain               *indexExplain
	}{
		{"refs.Edges' read of the edges into an issue (graph_edges)", "graph_tuples_as_of_in", "dispatch_tuple_end_visible",
			&indexExplain{fixture: privateGraphFixture, viewer: groupCViewer, holding: "from graph_edges g",
				record: func(ctx context.Context, q store.Queryer) error {
					_, err := refs.Edges(ctx, q, groupCActor, refs.Query{Direction: "in", Kind: "issue", ID: groupCProject + "-7"})
					return err
				}}},
		{"refs.Node's read of a person (graph_nodes)", "graph_nodes_pkey", "dispatch_node_visible",
			&indexExplain{fixture: privateGraphFixture, viewer: groupCViewer, holding: "from graph_nodes",
				record: func(ctx context.Context, q store.Queryer) error {
					_, _, err := refs.Node(ctx, q, groupCActor, "person", "person-7", false)
					return err
				}}},
	} {
		explained := explainUnderRequestRole(t, database, "", read.explain)
		used := explained.plan.find(func(node indexPlanNode) bool { return node.IndexName == read.index })
		if used == nil {
			t.Errorf("%s, while a project is private: the plan under dispatch_app does not use %s:\n%s", read.what, read.index, explained.planJSON)
			continue
		}
		if !strings.Contains(explained.planJSON, read.function) {
			t.Errorf("%s, while a project is private: the plan under dispatch_app calls no %s, so it does not show the per-kind rule running:\n%s", read.what, read.function, explained.planJSON)
			continue
		}
		t.Logf("%s, while a project is private, calls %s and keeps %s: %s", read.what, read.function, read.index, used)
	}
}

// requireGraphEdgeLinksAreGraphEdgesArms holds each arm of graph_edge_links to an arm of
// graph_edges, word for word as the catalogue prints them (migration 20261129152640): the keyed
// reads union graph_edge_links with the typed arms (refs/graph.go edgesAt) in place of graph_edges,
// so an arm changed in one view and not in the other would answer a read other rows than the view.
func requireGraphEdgeLinksAreGraphEdgesArms(t *testing.T, database *store.Store) {
	t.Helper()
	arms := func(view string) []string {
		var definition string
		if err := database.Pool.QueryRow(t.Context(), `select pg_get_viewdef($1::regclass, true)`, view).Scan(&definition); err != nil {
			t.Fatalf("read the definition of %s: %v", view, err)
		}
		return strings.Split(strings.TrimSuffix(strings.TrimRight(definition, "\n"), ";"), "\nUNION ALL\n")
	}
	edges, links := arms("graph_edges"), arms("graph_edge_links")
	if len(links) != 6 {
		t.Errorf("graph_edge_links has %d arms, want the 6 of graph_edges whose edge kind is a column: refs, the four tables of block links and the tuples", len(links))
	}
	for index, arm := range links {
		if !slices.Contains(edges, arm) {
			t.Errorf("arm %d of graph_edge_links is no arm of graph_edges:\n%s", index+1, arm)
		}
	}
}

// requireKeptByTypedIndex fails t unless reader's keptBy is what a read of F1 reads in place of the
// inventory's index name: an index of the same table, which calls no function that is not leakproof
// (no index of the inventory).
func requireKeptByTypedIndex(t *testing.T, database *store.Store, inventory map[string]sensitiveIndex, name string, index sensitiveIndex, reader indexReader) {
	t.Helper()
	if reader.form != indexFormLeakproof {
		t.Errorf("%s (%s) names %s as the index that keeps it in place of %s: only a read of F1 compares a typed column in place of the index's expression", reader.at, reader.form, reader.keptBy, name)
	}
	if _, sensitive := inventory[reader.keptBy]; sensitive {
		t.Errorf("%s (%s) is kept by %s, which calls a function that is not leakproof too (%s)", reader.at, reader.form, reader.keptBy, inventory[reader.keptBy].calls)
	}
	var table string
	if err := database.Pool.QueryRow(t.Context(), `
		select t.relname from pg_index x join pg_class i on i.oid = x.indexrelid join pg_class t on t.oid = x.indrelid
		where i.relname = $1 and i.relnamespace = 'public'::regnamespace`, reader.keptBy).Scan(&table); err != nil {
		t.Fatalf("read the table of %s, which keeps %s: %v", reader.keptBy, reader.at, err)
	}
	if table != index.table {
		t.Errorf("%s (%s) is kept by %s, an index of %s, not of %s, the table %s is on", reader.at, reader.form, reader.keptBy, table, index.table, name)
	}
}

// requireIndexKept fails t unless the read at keeps its index under the request role: an owner
// read (indexFormOwnerRead) must be a rule that reads through store.AsOwner, system work needs
// nothing, and every other read runs its EXPLAIN, which must name the index, or keptBy where a
// read of F1 names the typed index that serves it in place of the inventory's; a read with none
// fails naming itself.
// A read of F3, and a read of F2 that finds its rows through an owner-run lookup function, names
// the index in that function's body, and its own plan must call that
// function (indexExplain); a read whose explain sets keyedBy may take any index of it in that
// body, each under the read's keys (requireReadKeyedBy). index is empty for a statement of group
// I, whose EXPLAIN must name an index of its own table and runs in production's collation; one
// whose explain names its reads (indexExplain.reads) has each read held to that read as the owner
// makes it (requireNamedReadsKept) in place of that. An explain that narrows its plan
// (indexExplain's within and outside) has only that part of it searched for the index, and its
// plan must hold each subplan it names.
func requireIndexKept(t *testing.T, database *indexReadDatabase, name string, index sensitiveIndex, at string, form indexForm, explain *indexExplain, keptBy string) {
	t.Helper()
	switch form {
	case indexFormSystem:
		return
	case indexFormOwnerRead:
		if !ownerReadAt(at) {
			t.Errorf("%s is recorded as an owner read (indexFormOwnerRead), and no rule of ownerReadRules is its function", at)
		}
		return
	}
	if explain == nil {
		t.Errorf("%s (%s) has no EXPLAIN under dispatch_app with a viewer set: the work step that rewrites it writes one", at, form)
		return
	}
	ownerFunction := form == indexFormOwnerCandidates || form == indexFormOwnerLookup
	if (form == indexFormOwnerCandidates && explain.candidates == "") || (!ownerFunction && explain.candidates != "") {
		t.Errorf("%s (%s) names the owner-run function %q: a read of F3 names the candidate function it reads its index through, a read of F2 the lookup function it reads through if any, and no other read names one", at, form, explain.candidates)
		return
	}
	explained := explainUnderRequestRole(t, database, index.table, explain)
	plan, planJSON := explained.plan, explained.planJSON
	if explain.rereads != nil {
		requireDocsIndexPlan(t, explained, explain)
		return
	}
	if name == "" {
		var provider, collation, locale string
		if err := database.Pool.QueryRow(t.Context(), `
			select datlocprovider::text, datcollate, coalesce(datlocale, '') from pg_database where datname = current_database()
		`).Scan(&provider, &collation, &locale); err != nil {
			t.Fatalf("read the test database's collation: %v", err)
		}
		if !(provider == "c" && strings.EqualFold(collation, productionCollation)) && !(provider == "i" && locale == productionICUStandIn) {
			t.Errorf("%s: the EXPLAIN of a group I statement runs in production's collation %s (libc) or its stand-in %s (ICU), and this database's is %s %s %s",
				at, productionCollation, productionICUStandIn, provider, collation, locale)
		}
		if explain.reads != nil {
			requireNamedReadsKept(t, at, form, explain.reads, explained.ownerJSON, planJSON)
			return
		}
		if plan.find(func(node indexPlanNode) bool { return node.IndexName != "" }) == nil {
			t.Errorf("%s: the plan under dispatch_app uses no index:\n%s", at, planJSON)
		}
		return
	}
	where := "the plan under dispatch_app"
	if explain.candidates != "" {
		if plan.find(func(node indexPlanNode) bool { return node.FunctionName == explain.candidates }) == nil {
			t.Errorf("%s (%s): %s does not call %s, the candidate function that reads %s:\n%s", at, form, where, explain.candidates, name, planJSON)
		}
		plan, planJSON = explained.candidates, explained.candidatesJSON
		where = "the plan of " + explain.candidates + "'s body"
	}
	if explain.keyedBy != nil {
		if used := requireReadKeyedBy(t, plan, explain.keyedBy, fmt.Sprintf("%s (%s): %s", at, form, where), planJSON); used != nil {
			t.Logf("%s (%s): %s keeps the read's keys: %s", at, form, where, used)
		}
		return
	}
	want := name
	if keptBy != "" {
		want = keptBy
	}
	if explain.within != "" {
		part := plan.find(func(node indexPlanNode) bool { return node.SubplanName == explain.within })
		if part == nil {
			t.Errorf("%s (%s): %s holds no %s, the part of it the read is in:\n%s", at, form, where, explain.within, planJSON)
			return
		}
		plan, where = *part, explain.within+" of "+where
	}
	if explain.outside != "" {
		if plan.find(func(node indexPlanNode) bool { return node.SubplanName == explain.outside }) == nil {
			t.Errorf("%s (%s): %s holds no %s, the part of it passed over:\n%s", at, form, where, explain.outside, planJSON)
			return
		}
		where += " outside " + explain.outside
	}
	used := plan.findOutside(func(node indexPlanNode) bool {
		return node.IndexName == want || slices.Contains(node.ConflictArbiterIndexes, want)
	}, explain.outside)
	if used == nil {
		t.Errorf("%s (%s): %s does not use %s:\n%s", at, form, where, want, planJSON)
		return
	}
	if keptBy != "" {
		t.Logf("%s (%s): %s keeps %s's read by %s: %s", at, form, where, name, keptBy, used)
		return
	}
	t.Logf("%s (%s): %s keeps %s: %s", at, form, where, name, used)
}

// String is the node as a plan prints it: its type, its index and the condition the index answers.
func (node indexPlanNode) String() string {
	text := node.NodeType + " using " + node.IndexName
	if len(node.ConflictArbiterIndexes) > 0 {
		text = node.NodeType + " arbitrated by " + strings.Join(node.ConflictArbiterIndexes, ", ")
	}
	if node.IndexCond != "" {
		text += " (Index Cond: " + node.IndexCond + ")"
	}
	return text
}

// ownerReadAt reports whether the reader at ("<package>/<file> <function>") is a function the
// owner reads' list names (ownerReadRules).
func ownerReadAt(at string) bool {
	fields := strings.Fields(at)
	if len(fields) < 2 {
		return false
	}
	pkg := filepath.Dir(fields[0])
	function := fields[1]
	for _, rule := range ownerReadRules {
		if slices.Contains(rule.functions, "internal/dispatch/"+pkg+" "+function) {
			return true
		}
	}
	return false
}

// ownerReadIndexSite reports whether a Group-I condition site at ("<pkg>/<file> <decl> #<ordinal>")
// is either directly listed in ownerReadRules or matches one of the finite (site, literal)
// declarations independently proved by provedOwnerIndexReads.
func ownerReadIndexSite(at, literal string, provedRepair map[provedLookupRepairRead]bool) bool {
	if ownerReadAt(at) {
		return true
	}
	if literal == "" || len(provedRepair) == 0 {
		return false
	}
	base := at
	if cut := strings.LastIndex(base, " #"); cut > 0 {
		base = base[:cut]
	}
	return provedRepair[provedLookupRepairRead{site: base, expression: literal}]
}

func TestTheOwnerRepairIndexAssociationsFollowTheCanonicalProof(t *testing.T) {
	t.Parallel()
	sources := sourcetest.ModuleSources(t)
	constants, err := sourcetest.StringConstants(sources)
	if err != nil {
		t.Fatalf("read string constants: %v", err)
	}
	proved := provedOwnerIndexReads(t, sources, constants)
	if len(proved) == 0 {
		t.Fatal("canonical owner-repair proof produced no proved index associations")
	}
	var repairSource sourcetest.Source
	for _, source := range sources {
		if lookupRepairPath(source.Path) == lookupRepairDirectory+"/project_repair.go" {
			repairSource = source
			break
		}
	}
	if repairSource.File == nil {
		t.Fatal("missing graphstore/project_repair.go source")
	}
	literalsByKey := map[string]string{}
	for _, decl := range repairSource.File.Decls {
		for _, unit := range declarationUnits(decl) {
			ordinal := 0
			for _, cond := range groupIConditions(unit.node) {
				ordinal++
				text, unquoteErr := strconv.Unquote(cond.literal.Value)
				if unquoteErr != nil {
					t.Fatalf("unquote %s: %v", unit.name, unquoteErr)
				}
				literalsByKey[fmt.Sprintf("graphstore/project_repair.go %s #%d", unit.name, ordinal)] = text
			}
		}
	}
	eightKeys := []string{
		"graphstore/project_repair.go const tupleProjectRepairRows #1",
		"graphstore/project_repair.go const tupleProjectRepairRows #2",
		"graphstore/project_repair.go const tupleProjectRepairRows #3",
		"graphstore/project_repair.go const tupleProjectRepairRows #4",
		"graphstore/project_repair.go scopedGraphNodesLock #1",
		"graphstore/project_repair.go scopedGraphNodesLock #2",
		"graphstore/project_repair.go const blockNodeProjectRepairRows #1",
		"graphstore/project_repair.go const blockNodeProjectRepairRows #2",
	}
	for _, key := range eightKeys {
		lit := literalsByKey[key]
		if lit == "" {
			t.Fatalf("missing literal for %s", key)
		}
		if ownerReadAt(key) {
			t.Errorf("direct ownerReadAt unexpectedly accepted %s", key)
		}
		if ownerReadIndexSite(key, lit, nil) {
			t.Errorf("ownerReadIndexSite accepted %s with nil proof", key)
		}
		if !ownerReadIndexSite(key, lit, proved) {
			t.Errorf("ownerReadIndexSite rejected proved %s", key)
		}
		if ownerReadIndexSite(key, lit+" -- altered", proved) {
			t.Errorf("ownerReadIndexSite accepted altered expression at %s", key)
		}
	}
	if ownerReadIndexSite("graphstore/project_repair.go scopedGraphNodeInsertSource #1", "select 1", proved) {
		t.Error("ownerReadIndexSite accepted non-repair sibling helper scopedGraphNodeInsertSource")
	}
	parseControl := func(t *testing.T, relPath, body string) sourcetest.Source {
		t.Helper()
		fset := token.NewFileSet()
		file, parseErr := parser.ParseFile(fset, sourcetest.ModuleRoot+"/"+relPath, body, 0)
		if parseErr != nil {
			t.Fatalf("parse control %s: %v", relPath, parseErr)
		}
		return sourcetest.Source{Path: sourcetest.ModuleRoot + "/" + relPath, File: file, Positions: fset}
	}
	// Reaching control: an inventoried ownerReadRules function (FillScopes) keeps its valid forced-owner
	// repair section AND also queues a sibling repair outside QueueSwitchedToOwner.
	t.Run("inventoried_FillScopes_with_request_sibling_fails_proof", func(t *testing.T) {
		src := parseControl(t, lookupRepairDirectory+"/scope.go", `package graphstore
import "github.com/sjawhar/envoy/internal/dispatch/store"
func FillScopes(b *store.WriteBatch) {
	b.Queue("request-role sibling", blockNodeProjectRepair("select kind, id from graph_nodes"))
	store.QueueSwitchedToOwner(b, func(b *store.WriteBatch) {
		b.Queue("owner repair", blockNodeProjectRepair("select kind, id from graph_nodes"))
		b.Queue("owner tuple repair", tupleProjectRepair("select kind, id from graph_nodes"))
	})
}`)
		problems := lookupRepairSourceProblems(t, []sourcetest.Source{src}, false)
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, "outside QueueSwitchedToOwner") }) {
			t.Fatalf("request-role sibling inside FillScopes was not rejected: %v", problems)
		}
	})
	// Reaching control: inventoried queueScopedGraphNodesLock queues scopedGraphNodesLock outside
	// QueueSwitchedToOwner or on the outer batch instead of the callback's switched batch.
	for _, tc := range []struct {
		name, body, want string
	}{
		{"lock_outside_QueueSwitchedToOwner", `package graphstore
import "github.com/sjawhar/envoy/internal/dispatch/store"
func queueScopedGraphNodesLock(b *store.WriteBatch, owners, candidates string, arguments func() ([]any, error)) {
	b.QueueBuilt("request sibling lock", scopedGraphNodesLock(owners, candidates), arguments)
}`, "outside QueueSwitchedToOwner"},
		{"lock_queued_on_outer_batch", `package graphstore
import "github.com/sjawhar/envoy/internal/dispatch/store"
func queueScopedGraphNodesLock(outer *store.WriteBatch, owners, candidates string, arguments func() ([]any, error)) {
	store.QueueSwitchedToOwner(outer, func(inner *store.WriteBatch) {
		outer.QueueBuilt("wrong batch", scopedGraphNodesLock(owners, candidates), arguments)
	})
}`, "outside QueueSwitchedToOwner"},
		{"lock_non_parameter_input", `package graphstore
import "github.com/sjawhar/envoy/internal/dispatch/store"
func queueScopedGraphNodesLock(b *store.WriteBatch, owners, candidates string, arguments func() ([]any, error)) {
	store.QueueSwitchedToOwner(b, func(b *store.WriteBatch) {
		b.QueueBuilt("wrong inputs", scopedGraphNodesLock("select 1", candidates), arguments)
	})
}`, "owners/candidates"},
		{"lock_escaped_reference", `package graphstore
func other() any { return scopedGraphNodesLock }`, "unreviewed reference"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := parseControl(t, lookupRepairDirectory+"/project_repair.go", tc.body)
			problems := lookupRepairSourceProblems(t, []sourcetest.Source{src}, false)
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Fatalf("control %s: got %v, want %q", tc.name, problems, tc.want)
			}
		})
	}
	t.Run("lock_helper_non_literal_scope_argument", func(t *testing.T) {
		src := parseControl(t, lookupRepairDirectory+"/scope.go", `package graphstore
import "github.com/sjawhar/envoy/internal/dispatch/store"
func FillScopes(b *store.WriteBatch, dynamic string) {
	queueScopedGraphNodesLock(b, dynamic, "select 1", nil)
}`)
		problems := lookupRepairSourceProblems(t, []sourcetest.Source{src}, false)
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, "unresolved lock scope expression") }) {
			t.Fatalf("non-literal owners argument was not rejected: %v", problems)
		}
	})
	t.Run("scoped_request_role_WriteArms_caller_rejected", func(t *testing.T) {
		who := model.Actor{Kind: "user", ID: "alice"}
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		unscopedSQL, _, err := graphstore.WriteArms(1, []graphstore.Node{graphstore.IssueNode("COPY-1", "", who, at)}, nil, nil)
		if err != nil {
			t.Fatalf("unscoped WriteArms: %v", err)
		}
		if strings.Contains(unscopedSQL, "graph_block_node_projects_repaired") || strings.Contains(unscopedSQL, "graph_tuple_projects_repaired") {
			t.Fatalf("unscoped WriteArms unexpectedly emitted project repair arms: %s", unscopedSQL)
		}
		scopedSQL, _, err := graphstore.WriteArms(1, []graphstore.Node{graphstore.IssueNode("COPY-1", "COPY", who, at)}, nil, nil)
		if err != nil {
			t.Fatalf("scoped WriteArms: %v", err)
		}
		if !strings.Contains(scopedSQL, "graph_block_node_projects_repaired") || !strings.Contains(scopedSQL, "graph_tuple_projects_repaired") {
			t.Fatalf("scoped WriteArms did not emit both project repair arms: %s", scopedSQL)
		}
		src := parseControl(t, "internal/dispatch/asks/followers.go", `package asks
import "github.com/sjawhar/envoy/internal/dispatch/graphstore"
func queueFollow() { _, _, _ = graphstore.WriteArms(1, []graphstore.Node{{Kind: "issue", ID: "COPY-1", Project: "COPY"}}, nil, nil) }`)
		reviews := maps.Clone(projectArmReviews)
		scoped := reviews["asks.queueFollow"]
		scoped.project, scoped.owner = true, false
		reviews["asks.queueFollow"] = scoped
		if problems := armCallProblemsWith(src, nil, reviews); len(problems) == 0 {
			t.Fatal("scoped request-role WriteArms caller was not rejected by armCallProblems")
		}
	})
}

// setLocalRole sets the role of tx, a transaction the request store began under a viewer
// (storetest.Request, whose begin sends the request role and every setting of the viewer, as each
// transaction of a request begins), to role, local to the transaction: "none", the login that
// owns the tables, for the owner's work a test shares the transaction with (a fixture and its
// analyze, an index dropped or made, a function's body explained as its owner runs it), and
// store.RequestRole to run as the request does again. The viewer's settings stay as the begin sent
// them. It is store.AsOwner's switch, which these tests make themselves because AsOwner switches
// nothing for a viewer that reads every row (model.Viewer.ReadsEveryRow), and their owner's work
// must run as the owner under any viewer.
func setLocalRole(t testing.TB, tx pgx.Tx, role string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `select set_config('role', $1, true)`, role); err != nil {
		t.Fatalf("set the transaction's role to %s: %v", role, err)
	}
}

// indexPlanNode is one node of an EXPLAIN (format json) plan, with the members the inventory
// reads: the relation a scan reads, an index scan's index and condition, an insert's conflict
// arbiters, the function a Function Scan reads, and the name of the subplan the node begins
// (`CTE <name>` for a CTE's plan).
type indexPlanNode struct {
	NodeType               string          `json:"Node Type"`
	RelationName           string          `json:"Relation Name,omitempty"`
	IndexName              string          `json:"Index Name,omitempty"`
	IndexCond              string          `json:"Index Cond,omitempty"`
	ConflictArbiterIndexes []string        `json:"Conflict Arbiter Indexes,omitempty"`
	FunctionName           string          `json:"Function Name,omitempty"`
	SubplanName            string          `json:"Subplan Name,omitempty"`
	Plans                  []indexPlanNode `json:"Plans,omitempty"`
}

// find answers the first node of the subtree rooted at node, depth first, that match accepts.
func (node *indexPlanNode) find(match func(indexPlanNode) bool) *indexPlanNode {
	return node.findOutside(match, "")
}

// findOutside is find passing over the subtree of each node that begins the subplan named
// outside; an empty outside passes over none.
func (node *indexPlanNode) findOutside(match func(indexPlanNode) bool, outside string) *indexPlanNode {
	if outside != "" && node.SubplanName == outside {
		return nil
	}
	if match(*node) {
		return node
	}
	for i := range node.Plans {
		if found := node.Plans[i].findOutside(match, outside); found != nil {
			return found
		}
	}
	return nil
}

// explainedRead is what explainUnderRequestRole answers: the plan of a read under the request
// role, for a read of F3 the plan of its candidate function's body, and for an explain that names
// its reads (indexExplain.reads) the text of the plan of the same statement as the owner.
type explainedRead struct {
	plan, candidates                    indexPlanNode
	planJSON, candidatesJSON, ownerJSON string
}

// Source repair visits descendants for every inserted row. Reusing canonical fixture prefixes
// avoids repeating that work for each plan without sharing a reader's transaction.
type indexReadDatabase struct {
	*store.Store
	migrations string
	fixtures   map[*testing.T]map[string]*store.Store
}

func newIndexReadDatabase(t *testing.T) *indexReadDatabase {
	t.Helper()
	migrations, err := store.MigrationsDigest()
	if err != nil {
		t.Fatal(err)
	}
	return &indexReadDatabase{
		Store: storetest.Open(t), migrations: migrations,
		fixtures: make(map[*testing.T]map[string]*store.Store),
	}
}

func indexFixtureWritePrefix(fixture []string) int {
	for i, statement := range fixture {
		sql := strings.ToLower(strings.TrimSpace(statement))
		if !strings.HasPrefix(sql, "insert into ") && !strings.HasPrefix(sql, "update ") && !strings.HasPrefix(sql, "delete from ") {
			return i
		}
	}
	return len(fixture)
}

func indexFixtureTemplate(t *testing.T, migrations string, fixture []string, viewer model.Viewer) storetest.Filled {
	t.Helper()
	identity, err := json.Marshal(struct {
		Migrations string
		Statements []string
		Viewer     model.Viewer
	}{migrations, fixture, viewer})
	if err != nil {
		t.Fatalf("encode the index fixture's identity: %v", err)
	}
	writes := indexFixtureWritePrefix(fixture)
	var prefix []string
	for _, candidate := range [][]string{
		groupCFixture[:2],
		groupCFixture[:6],
		groupCFixture[:len(groupCFixture)-1],
		groupDFixture[:len(groupDFixture)-1],
		groupISearchAtACutFixture[:len(groupISearchAtACutFixture)-1],
		privateGraphFixture[:len(privateGraphFixture)-1],
	} {
		if len(candidate) > len(prefix) && len(candidate) <= writes && len(candidate) < len(fixture) &&
			slices.Equal(fixture[:len(candidate)], candidate) {
			prefix = candidate
		}
	}
	var from *storetest.Filled
	if len(prefix) > 0 {
		parent := indexFixtureTemplate(t, migrations, prefix, viewer)
		from = &parent
	}
	return storetest.Filled{
		Key:  fmt.Sprintf("request-role index fixture %x", sha256.Sum256(identity)),
		From: from,
		Fill: func(ctx context.Context, target *store.Store) error {
			request, err := store.OpenRequestPoolForTest(ctx, target.Pool)
			if err != nil {
				return err
			}
			defer request.Close()
			return pgx.BeginFunc(store.WithViewer(ctx, viewer), request, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `select set_config('role', $1, true)`, "none"); err != nil {
					return err
				}
				for _, statement := range fixture[len(prefix):writes] {
					if _, err := tx.Exec(ctx, statement); err != nil {
						return fmt.Errorf("write the index fixture (%s): %w", statement, err)
					}
				}
				return nil
			})
		},
	}
}

func (database *indexReadDatabase) begin(t *testing.T, fixture []string, viewer model.Viewer) (pgx.Tx, func()) {
	t.Helper()
	writes := indexFixtureWritePrefix(fixture)
	target := database.Store
	if writes > 0 {
		filled := indexFixtureTemplate(t, database.migrations, fixture, viewer)
		fixtures := database.fixtures[t]
		if fixtures == nil {
			fixtures = make(map[string]*store.Store)
			database.fixtures[t] = fixtures
			testcleanup.Add(t, func() { delete(database.fixtures, t) })
		}
		var ok bool
		target, ok = fixtures[filled.Key]
		if !ok {
			target = storetest.OpenFilled(t, filled)
			fixtures[filled.Key] = target
		}
	}
	ctx := context.Background()
	request := storetest.Request(t, target)
	tx, err := request.Pool.Begin(store.WithViewer(ctx, viewer))
	if err != nil {
		request.Pool.Close()
		t.Fatalf("begin the index read's transaction under its viewer: %v", err)
	}
	rollback := func() {
		_ = tx.Rollback(ctx)
		request.Pool.Close()
	}
	prepared := false
	defer func() {
		if !prepared {
			rollback()
		}
	}()
	setLocalRole(t, tx, "none")
	for _, statement := range fixture[writes:] {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("prepare the index read's fixture (%s): %v", statement, err)
		}
	}
	prepared = true
	return tx, rollback
}

func explainUnderRequestRole(t *testing.T, database *indexReadDatabase, table string, explain *indexExplain) explainedRead {
	t.Helper()
	ctx := context.Background()
	tx, rollback := database.begin(t, explain.fixture, explain.viewer)
	defer rollback()
	if table != "" {
		if _, err := tx.Exec(ctx, "analyze "+pgx.Identifier{table}.Sanitize()); err != nil {
			t.Fatalf("analyze %s: %v", table, err)
		}
	}
	var read explainedRead
	if explain.candidates != "" {
		read.candidates, read.candidatesJSON = decodedIndexPlan(t, lookupBodyExplained(t, tx, explain.candidates, explain.candidateArguments))
	}
	setLocalRole(t, tx, store.RequestRole)
	statement, arguments := explain.statement, explain.arguments
	if explain.record != nil {
		recorded := &explaintest.RecordedTx{Tx: tx}
		if err := explain.record(ctx, recorded); err != nil {
			t.Fatalf("run the reader whose statement holding %q is explained: %v", explain.holding, err)
		}
		sent := recorded.Holding(t, explain.holding)
		statement, arguments = sent.SQL, sent.Args
	}
	read.plan, read.planJSON = explainedPlan(t, tx, statement, arguments, explain.options)
	if explain.reads != nil {
		setLocalRole(t, tx, "none")
		_, read.ownerJSON = explainedPlan(t, tx, statement, arguments, explain.options)
	}
	return read
}

// explainedPlan is the plan of statement bound to arguments on tx, and the EXPLAIN's text.
func explainedPlan(t *testing.T, tx pgx.Tx, statement string, arguments []any, options string) (indexPlanNode, string) {
	t.Helper()
	if options == "" {
		options = "format json"
	}
	var planJSON []byte
	if err := tx.QueryRow(context.Background(), "explain ("+options+") "+statement, arguments...).Scan(&planJSON); err != nil {
		t.Fatalf("explain %s: %v", statement, err)
	}
	return decodedIndexPlan(t, planJSON)
}

// decodedIndexPlan is the one plan of planJSON, the answer of EXPLAIN (format json), and its text.
func decodedIndexPlan(t *testing.T, planJSON []byte) (indexPlanNode, string) {
	t.Helper()
	var plan []struct {
		Plan indexPlanNode `json:"Plan"`
	}
	if err := json.Unmarshal(planJSON, &plan); err != nil || len(plan) != 1 {
		t.Fatalf("decode the EXPLAIN (%v): %s", err, planJSON)
	}
	return plan[0].Plan, string(planJSON)
}

// lookupBodyExplained is the answer of EXPLAIN (format json) of the body of the owner-run function
// function, read from pg_proc, on tx as the function runs it: under tx's role and settings, and
// under the plan_cache_mode the function sets (pg_proc.proconfig). A function that sets
// force_generic_plan, as each lookup of migration 20261203222830 does, runs its generic plan
// alone, made for no argument's value, which EXPLAIN (GENERIC_PLAN) reads with no argument bound,
// so arguments go unused. Any other runs a plan made for its call's values at its first calls in a
// session, which is the body explained bound to arguments.
func lookupBodyExplained(t *testing.T, tx pgx.Tx, function string, arguments []any) []byte {
	t.Helper()
	ctx := context.Background()
	var body string
	var generic bool
	if err := tx.QueryRow(ctx, `
		select p.prosrc, 'plan_cache_mode=force_generic_plan' = any(coalesce(p.proconfig, '{}'))
		from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = $1`, function).Scan(&body, &generic); err != nil {
		t.Fatalf("read the body of %s: %v", function, err)
	}
	if !generic {
		var planJSON []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+body, arguments...).Scan(&planJSON); err != nil {
			t.Fatalf("explain the body of %s: %v", function, err)
		}
		return planJSON
	}
	// The simple protocol, which binds no parameter, so that EXPLAIN (GENERIC_PLAN) takes the
	// body's parameters for its own and infers their types.
	results, err := tx.Conn().PgConn().Exec(ctx, "explain (generic_plan, format json) "+body).ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 {
		t.Fatalf("explain the generic plan of %s's body: %d results, %v", function, len(results), err)
	}
	return results[0].Rows[0][0]
}

// plainIndexColumns is the names of the columns a plain key of an index of a table with a policy
// names.
func plainIndexColumns(t *testing.T, database *store.Store) map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), plainIndexColumnsSQL)
	if err != nil {
		t.Fatalf("read the plain index columns: %v", err)
	}
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		return pair, row.Scan(&pair[0], &pair[1])
	})
	if err != nil {
		t.Fatalf("read the plain index columns: %v", err)
	}
	columns := map[string]bool{}
	for _, pair := range pairs {
		if class, ok := store.RowSecurityClasses[pair[0]]; ok && class.Class != store.RowSecurityNone {
			columns[pair[1]] = true
		}
	}
	return columns
}

// The shapes of a statement of group I: a string that reads as SQL, an operator that is not
// leakproof applied to a column (the column on its left, or a cast to text compared on the left),
// a column cast to text on the right of a comparison, and a string concatenation (textcat, `||`,
// which is not leakproof) feeding a comparison: a chain that starts at a column and is compared
// (`c.project_key || '/' || c.id = any($1)`), or a column of a relation compared with a
// concatenation of another column (`t.from_id = $7 || '#' || b.parent`), which as a join's
// condition keeps no index of the compared column under row security either. The compared column
// of the second is qualified, which leaves out an update's assignment (`set node_address = $4 ||
// '#' || p.block_id`), and its concatenation must name a column (concatenatesAColumn): one of
// literals and parameters alone calls textcat on no column of any row, which PostgreSQL holds
// leakproof, so it leaves the compared column's index in use. And a column compared with a
// function PostgreSQL holds leaky over another relation's column (functionOfAnotherColumn, the
// column on the left of the comparison): one of parameters alone names no column of any row, and
// one behind `offset 0` is compared with a column of its own sub-select, so neither matches. And a
// column compared with a cast of another relation's column (castOfAnotherColumn: to a type other
// than text, which castOnTheRightSide reads, or a parenthesised one to text) or with a case whose
// branch casts one (caseOfAnotherColumn), on the right of the comparison: a cast of a parameter
// alone names no column, and one behind `offset 0` is compared with its sub-select's column. And a
// qualified column compared with an expression of another relation's column that applies a
// function PostgreSQL holds leaky (expressionOfAnotherRelationsColumn): a parenthesised expression,
// cast or not, whose inside names a column and applies ->, ->>, a cast, a regex (~), `||` or a
// call to it (`pa.id = (a.approval->>'artifact_id')::uuid`, `r.id = (case when
// pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)`), or a column's jsonb field (`i.key =
// w.kept->>'issue_key'`). The operand may be the SQL a Go call next to the literal builds: a
// literal that ends with the comparison, or with the comparison and the `(` or `(select ` that
// opens its operand, and is followed, in its concatenation, by store.CanonicalUUID or
// store.CastableUUID of a string literal (builtComparison), which is read as the SQL that call
// builds, inside that opening and the parenthesis that closes it where the literal opens one
// (`aa.id = ` + store.CastableUUID(`a.anchor->>'artifact_id'`)). In a join's condition under row
// security PostgreSQL tests such a comparison after the table's policy, since the function leaks
// the other relation's column, so the compared key keeps no index (CI's plans of the controls of
// computedKeyReads' join rows). The search finds the same comparison in a correlated or a lateral
// sub-select's condition too (witnesses A and H) and holds no rule for how it plans there: each
// statement it finds there is fixed, or kept by its own row's measurement (plainIndexConditions).
// An expression of parameters alone names no column, one computed behind `offset 0` or in its own
// column is compared as that column, and a case over null tests of plain columns calls nothing, so
// none matches. A parenthesised sub-select is no such operand: a key
// compared with an expression in a scalar sub-select of its own, `(select <expr>)`, written in the
// literal or opened there around a Go call, is compared with the parameter PostgreSQL answers the
// sub-select with, which keeps the key's index (uuidParam, windowItemKey), and the sub-select's own
// comparisons are read where they stand. A comparison inside an `exists` matches as any other
// does, since PostgreSQL pulls a simple `exists` up into a semi-join, where the outer relation's
// column is a column of the join's condition. A call of coalesce that names another relation's
// column is such an operand too: PostgreSQL's contain_leaked_vars_walker
// (src/backend/optimizer/util/clauses.c) lists no CoalesceExpr among the nodes it passes, so its
// default holds the comparison leaky whatever coalesce's arguments are (the coalesce witness of
// computedKeyReads measures it). A coalesce that names no column of another relation - of the
// compared column's own relation, or of parameters alone - does not match. And each shape of a
// comparison's right side matches on its left too (expressionOnTheLeft, builtComparisonOnTheLeft):
// a qualified column on the right of a comparison whose operand on the left, read back from the
// comparison, is one a shape of the right side finds - `(a.approval->>'artifact_id')::uuid =
// pa.id`, `coalesce(k.artifact_id, k.block_artifact_id) = a.id`, `split_part(x.id, '#', 1) =
// a.ref_key`, or the SQL store.CastableUUID builds in the Go call before a literal that begins
// with the comparison.
//
// A known limit: the search reads a Go call next to a literal only where the call itself stands in
// the concatenation, store.CanonicalUUID or store.CastableUUID of a string literal
// (builtComparison). An operand that such a call builds and the code binds to a Go variable first,
// concatenated as that variable, is not traced to the call - buildSearchMeaningBody's ask and
// message arms compare their item's key with windowItemKey, an api/search.go var that
// store.CanonicalUUID builds - since following a variable to its value reads the package's
// assignments rather than the statement's literals, and a value built in a function or a branch
// has no one text to read. The index-read rows of the statements that use such a variable are what
// hold their comparisons.
var (
	sqlStatementShape       = regexp.MustCompile(`(?is)\b(select|update|delete|insert|where|join)\b`)
	appliedToColumn         = regexp.MustCompile(`(?i)(?:\b([a-z_][a-z0-9_]*)\.)?\b([a-z_][a-z0-9_]*)\s*(not\s+like\b|like\b|ilike\b|~\*|!~\*?|~|@>|\?\|\s|\?&\s|\?\s*'|->>\s*'[^']*'\s*(?:=|<>|!=|<|>|\bin\b|\blike\b|\bilike\b|\bis\b)|::\s*text\b\s*(?:=|<>|!=|<|>|\bin\b|\blike\b|\bilike\b|~))`)
	castOnTheRightSide      = regexp.MustCompile(`(?i)(?:=|<>|!=)\s*(?:\b([a-z_][a-z0-9_]*)\.)?\b([a-z_][a-z0-9_]*)\s*::\s*text\b`)
	concatenatedOnTheLeft   = regexp.MustCompile(`(?i)(?:\b([a-z_][a-z0-9_]*)\.)?\b([a-z_][a-z0-9_]*)\s*\|\|(?:\s*(?:'[^']*'|\$\d+|(?:[a-z_][a-z0-9_]*\.)?[a-z_][a-z0-9_]*)\s*\|\|)*\s*(?:'[^']*'|\$\d+|(?:[a-z_][a-z0-9_]*\.)?[a-z_][a-z0-9_]*)\s*(?:=|<>|!=|\bin\b)`)
	concatenatedOnTheRight  = regexp.MustCompile(`(?i)\b([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*)\s*(?:=|<>|!=)\s*([^,;\n=<>!()]*?\|\|\s*(?:'[^']*'|\$\d+|(?:[a-z_][a-z0-9_]*\.)?[a-z_][a-z0-9_]*))`)
	functionOfAnotherColumn = regexp.MustCompile(`(?i)(?:\b([a-z_][a-z0-9_]*)\.)?\b([a-z_][a-z0-9_]*)\s*(?:=|<>|!=)\s*(?:any\s*\(\s*)?\b(?:split_part|lower|upper|substr|substring|left|right|btrim|ltrim|rtrim|replace|regexp_replace|concat|concat_ws|format|md5)\s*\(([^()]*(?:\([^()]*\)[^()]*)*)\)`)
	castOfAnotherColumn     = regexp.MustCompile(`(?i)(?:\b([a-z_][a-z0-9_]*)\.)?\b([a-z_][a-z0-9_]*)\s*(?:=|<>|!=)\s*(?:\(\s*[a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*\s*\)\s*::\s*(?:text|uuid|int|integer|bigint|smallint|numeric|jsonb|json|timestamptz|timestamp|date|boolean)|[a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*\s*::\s*(?:uuid|int|integer|bigint|smallint|numeric|jsonb|json|timestamptz|timestamp|date|boolean))\b`)
	caseOfAnotherColumn     = regexp.MustCompile(`(?i)(?:\b([a-z_][a-z0-9_]*)\.)?\b([a-z_][a-z0-9_]*)\s*(?:=|<>|!=)\s*case\b[^;]*?\bthen\s+\(?\s*[a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*\s*\)?\s*::\s*[a-z_][a-z0-9_]*`)
	// comparedColumn is a qualified column compared (=, <>, !=) where the operand after it begins,
	// and comparisonAtTheEnd one that ends a string literal, whose operand the Go call after the
	// literal builds, with the `(` or `(select ` that opens the operand in the literal, if any, as
	// its group; comparedOperand is the operand at the start of a run of SQL: a parenthesised
	// expression of up to three levels of parentheses, a call of coalesce (coalesceCall), or a
	// column's jsonb field, any one cast or not.
	comparedColumn     = regexp.MustCompile(`(?i)\b([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*)\s*(?:=|<>|!=)\s*`)
	comparisonAtTheEnd = regexp.MustCompile(`(?i)\b[a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*\s*(?:=|<>|!=)\s*(\(\s*(?:select\b\s*)?)?$`)
	comparedOperand    = regexp.MustCompile(`(?i)^(?:\((?:[^()]|\((?:[^()]|\([^()]*\))*\))*\)|coalesce\s*\((?:[^()]|\((?:[^()]|\([^()]*\))*\))*\)|[a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*(?:\s*->>?\s*'[^']*')+)(?:\s*::\s*[a-z_][a-z0-9_]*)?`)
	coalesceCall       = regexp.MustCompile(`(?i)^coalesce\s*\(`)
	// comparedOnTheRight is a qualified column on the right of a comparison (=, <>, !=), whose
	// operand on the left leftOperand reads back from the comparison, and comparisonAtTheStart one
	// that begins a string literal, whose operand on the left the Go call before the literal
	// builds, with the `)` that closes that operand in the literal, if any, as its first group.
	// operandGoesOn is what follows a column that an expression of the column goes on with - a
	// cast, a jsonb field, a call, a subscript, `||` - so the column is no operand of its own;
	// operandOpening is the `(` or `(select ` a literal ends with, opening the operand the Go call
	// after it builds; caseOrEnd is a word that opens or closes a case expression.
	comparedOnTheRight   = regexp.MustCompile(`(?i)(?:=|<>|!=)\s*\b([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*)\b`)
	comparisonAtTheStart = regexp.MustCompile(`(?i)^\s*(\)\s*)?(?:=|<>|!=)\s*\b([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*)\b`)
	operandGoesOn        = regexp.MustCompile(`^\s*(?:\.|\(|\[|::|->|\|\|)`)
	operandOpening       = regexp.MustCompile(`(?i)\(\s*(?:select\b\s*)?$`)
	caseOrEnd            = regexp.MustCompile(`(?i)\b(?:case|end)\b`)
	// operandClauses are the words of a clause that a parenthesised operand may follow, which call
	// nothing, as sqlCallKeywords' words call nothing.
	operandClauses = map[string]bool{"where": true, "on": true, "having": true, "set": true, "by": true, "using": true, "values": true}
	// sqlLiteralOrComment is a quoted literal, or a comment to the end of its line, whichever
	// starts first: expressionOnTheLeft reads each as blanks of its length.
	sqlLiteralOrComment = regexp.MustCompile(`'[^']*'|--[^\n]*`)
	// leakyOperator is an operator PostgreSQL holds leaky over its operands: ->, ->>, a cast, a
	// regex match, `||`. sqlCall is a word called as a function, which leaks too unless
	// sqlCallKeywords names it, and subSelect a parenthesised expression's inside that is a
	// sub-select.
	leakyOperator   = regexp.MustCompile(`->|::|~|\|\|`)
	sqlCall         = regexp.MustCompile(`(?i)\b([a-z_][a-z0-9_]*)\s*\(`)
	sqlCallKeywords = map[string]bool{"select": true, "exists": true, "in": true, "any": true, "all": true, "array": true, "row": true,
		"case": true, "when": true, "then": true, "else": true, "end": true, "and": true, "or": true, "not": true, "is": true, "null": true}
	subSelect = regexp.MustCompile(`(?i)^\s*select\b`)
	// qualifiedColumn is a column named with its relation, as an argument of a function of
	// another relation's column names it.
	qualifiedColumn = regexp.MustCompile(`(?i)\b[a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*\b`)
	// sqlLiteral and sqlWord are a quoted literal and a word of a run of SQL, which
	// concatenatesAColumn reads; a word after `$` or `::` is a parameter's number or a type.
	sqlLiteral = regexp.MustCompile(`'[^']*'`)
	sqlWord    = regexp.MustCompile(`(?i)(?:^|[^$:\w])([a-z_][a-z0-9_]*)`)
	// sqlKeywords are the words of a concatenation's run that name no column.
	sqlKeywords = map[string]bool{"case": true, "when": true, "then": true, "else": true, "end": true, "null": true,
		"is": true, "not": true, "and": true, "or": true, "true": true, "false": true}
)

// concatenatesAColumn reports whether run, the right side of a comparison through the operand
// after its first `||`, names a column of some relation rather than literals and parameters alone.
func concatenatesAColumn(run string) bool {
	for _, word := range sqlWord.FindAllStringSubmatch(sqlLiteral.ReplaceAllString(run, "''"), -1) {
		if !sqlKeywords[strings.ToLower(word[1])] {
			return true
		}
	}
	return false
}

// functionOfAnotherRelationsColumn is each match of functionOfAnotherColumn in text whose
// function's arguments name a column of a relation (qualifiedColumn, quoted literals left out), the
// compared column at index 2 as every other shape's match holds it.
func functionOfAnotherRelationsColumn(text string) [][]string {
	var matches [][]string
	for _, match := range functionOfAnotherColumn.FindAllStringSubmatch(text, -1) {
		if qualifiedColumn.MatchString(sqlLiteral.ReplaceAllString(match[3], "''")) {
			matches = append(matches, match)
		}
	}
	return matches
}

// TestTheGroupISearchFindsAKeyComparedWithAFunctionOfAnotherRelationsColumn holds the shape
// functionOfAnotherRelationsColumn finds to its planted forms: artifacts.ref_key compared with
// split_part of another relation's column in a correlated sub-select (A) or a join (B) is found,
// and the same key compared with the function behind `offset 0` (C, correlated; E, a join) or with
// a function of parameters alone is not. It proves what the search matches and no plan: CI
// explains none of these planted reads.
func TestTheGroupISearchFindsAKeyComparedWithAFunctionOfAnotherRelationsColumn(t *testing.T) {
	t.Parallel()
	for _, planted := range []struct {
		name, sql string
		found     bool
	}{
		{"A, a correlated sub-select", `select (select a.id::text from artifacts a where a.ref_key = split_part(x.id, '#', 1)) from unnest($1::text[]) x(id)`, true},
		{"B, a join", `select a.id from unnest($1::text[]) x(id) left join artifacts a on a.ref_key = split_part(x.id, '#', 1)`, true},
		{"C, behind offset 0 in a correlated sub-select", `select (select a.id::text from (select split_part(x.id, '#', 1) as ref_key offset 0) addressed
			join artifacts a on a.ref_key = addressed.ref_key) from unnest($1::text[]) x(id)`, false},
		{"E, behind offset 0 as a join's left side", `select a.id from (select split_part(x.id, '#', 1) as ref_key from unnest($1::text[]) x(id) offset 0) addressed
			left join artifacts a on a.ref_key = addressed.ref_key`, false},
		{"a function of parameters alone", `select a.id from artifacts a where a.ref_key = split_part($1, '#', 1)`, false},
	} {
		matches := functionOfAnotherRelationsColumn(planted.sql)
		if found := len(matches) > 0; found != planted.found {
			t.Errorf("%s: the search found %q, want found=%t", planted.name, matches, planted.found)
		}
		for _, match := range matches {
			if match[2] != "ref_key" {
				t.Errorf("%s: the search names the compared column %q, want ref_key", planted.name, match[2])
			}
		}
	}
}

// castOfAnotherRelationsColumn is each match of castOfAnotherColumn and caseOfAnotherColumn in
// text, the compared column at index 2 as every other shape's match holds it.
func castOfAnotherRelationsColumn(text string) [][]string {
	return append(castOfAnotherColumn.FindAllStringSubmatch(text, -1), caseOfAnotherColumn.FindAllStringSubmatch(text, -1)...)
}

// TestTheGroupISearchFindsAKeyComparedWithACastOfAnotherRelationsColumn holds the cast and case
// shapes castOfAnotherRelationsColumn finds to its planted forms: a key compared with a cast (F) or
// a case (G, a join; H, a correlated sub-select) of another relation's column is found, and the
// case behind `offset 0` (K), a cast of a parameter alone and a case of parameters alone are not.
// It proves what the search matches and no plan: CI explains none of these planted reads. Of the
// forms, CI's plans show a cast and a case in a join losing the key's Index Cond and keeping it
// behind `offset 0` (computedKeyReads' join rows), and four production reads that compare a key
// with a case of an outer row's column in their own lateral or correlated sub-select, as H does,
// keeping it (shownRead's and textVersionsDeletedAtRead's rows). Those four plans are their
// statements' alone and say nothing of another statement of H's form.
func TestTheGroupISearchFindsAKeyComparedWithACastOfAnotherRelationsColumn(t *testing.T) {
	t.Parallel()
	const uuidForm = `'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'`
	for _, planted := range []struct {
		name, sql string
		// column is the compared column the search names, empty where it must find nothing.
		column string
	}{
		{"F, a cast in a join", `select a.id from unnest($1::text[]) x(id) left join artifacts a on a.id = x.id::uuid`, "id"},
		{"G, a case in a join", `select a.id from unnest($1::text[]) x(id) left join artifacts a on a.id = case when x.id ~ ` + uuidForm + ` then x.id::uuid end`, "id"},
		{"H, a case in a correlated sub-select", `select (select a.ref_key from artifacts a where a.id = case when x.id ~ ` + uuidForm + ` then x.id::uuid end) from unnest($1::text[]) x(id)`, "id"},
		{"a parenthesised cast to text", `select 1 from unnest($1::uuid[]) x(id) join graph_tuples t on t.from_id = (x.id)::text`, "from_id"},
		{"K, the case behind offset 0", `select a.id from unnest($1::text[]) x(id)
			left join lateral (select case when x.id ~ ` + uuidForm + ` then x.id::uuid end as id offset 0) addressed on true
			left join artifacts a on a.id = addressed.id`, ""},
		{"a cast of a parameter alone", `select a.ref_key from artifacts a where a.id = $1::uuid`, ""},
		{"a case of parameters alone", `select a.ref_key from artifacts a where a.id = case when $1 ~ ` + uuidForm + ` then $1::uuid end`, ""},
	} {
		matches := castOfAnotherRelationsColumn(planted.sql)
		if found := len(matches) > 0; found != (planted.column != "") {
			t.Errorf("%s: the search found %q, want found=%t", planted.name, matches, planted.column != "")
		}
		for _, match := range matches {
			if match[2] != planted.column {
				t.Errorf("%s: the search names the compared column %q, want %s", planted.name, match[2], planted.column)
			}
		}
	}
}

// expressionOfAnotherRelationsColumn is each place in text where a qualified column is compared
// (comparedColumn) with an operand (comparedOperand) that leakyExpression holds leaky, as
// [comparison, relation, column, operand], the compared column at index 2 as every other shape's
// match holds it. Each comparison's operand is read where it begins, so a comparison inside another
// one's operand is read too.
func expressionOfAnotherRelationsColumn(text string) [][]string {
	var matches [][]string
	for _, at := range comparedColumn.FindAllStringSubmatchIndex(text, -1) {
		operand := comparedOperand.FindString(text[at[1]:])
		if operand == "" || !leakyExpression(operand, text[at[2]:at[3]]) {
			continue
		}
		matches = append(matches, []string{text[at[0]:at[1]] + operand, text[at[2]:at[3]], text[at[4]:at[5]], operand})
	}
	return matches
}

// leakyExpression reports whether operand, a match of comparedOperand compared with a column of
// relation, applies a function PostgreSQL holds leaky to a column of a relation: a column's jsonb
// field always does; a call of coalesce does where its inside, quoted literals left out, names a
// column of a relation other than relation, since contain_leaked_vars_walker holds every
// CoalesceExpr leaky; and a parenthesised expression does where its inside names a column
// (qualifiedColumn) and applies a leaky operator (leakyOperator) or calls a function (sqlCall) to
// it. A parenthesised column alone, cast or not, is castOfAnotherColumn's to read, and a
// parenthesised sub-select is none.
func leakyExpression(operand, relation string) bool {
	if coalesceCall.MatchString(operand) {
		inside := sqlLiteral.ReplaceAllString(operand[strings.IndexByte(operand, '(')+1:strings.LastIndexByte(operand, ')')], "''")
		for _, named := range qualifiedColumn.FindAllString(inside, -1) {
			if !strings.EqualFold(named[:strings.IndexByte(named, '.')], relation) {
				return true
			}
		}
		return false
	}
	if operand[0] != '(' {
		return true
	}
	inside := sqlLiteral.ReplaceAllString(operand[1:strings.LastIndexByte(operand, ')')], "''")
	if subSelect.MatchString(inside) || !qualifiedColumn.MatchString(inside) {
		return false
	}
	if leakyOperator.MatchString(inside) {
		return true
	}
	for _, call := range sqlCall.FindAllStringSubmatch(inside, -1) {
		if !sqlCallKeywords[strings.ToLower(call[1])] {
			return true
		}
	}
	return false
}

// uuidBuilders are the functions of package store that build SQL over the text they are given,
// each a guarded cast to uuid whose regex or pg_input_is_valid, and whose cast, PostgreSQL holds
// leaky.
var uuidBuilders = map[string]func(string) string{"CanonicalUUID": store.CanonicalUUID, "CastableUUID": store.CastableUUID}

// builtSQL is the SQL expr builds where expr is a call of a function of uuidBuilders whose one
// argument is a string literal: that function over the literal, which the search builds with the
// same function. Its second answer is false for any other expr.
func builtSQL(expr ast.Expr) (string, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return "", false
	}
	function, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if pkg, ok := function.X.(*ast.Ident); !ok || pkg.Name != "store" {
		return "", false
	}
	builder, ok := uuidBuilders[function.Sel.Name]
	if !ok {
		return "", false
	}
	argument, ok := call.Args[0].(*ast.BasicLit)
	if !ok || argument.Kind != token.STRING {
		return "", false
	}
	operand, err := strconv.Unquote(argument.Value)
	if err != nil {
		return "", false
	}
	return builder(operand), true
}

// builtComparison is the match of expressionOfAnotherRelationsColumn in the comparison text ends
// with (comparisonAtTheEnd), read with the SQL that next builds (builtSQL) as its operand. Where
// text opens the operand, with `(` or `(select ` (comparisonAtTheEnd's group), the operand is that
// opening, the built SQL and the parenthesis that closes it: a scalar sub-select of its own, which
// is no leaky operand, or the built SQL in parentheses, which is. It is nil for any other next,
// and where the operand is not leaky: one of a parameter alone names no column.
func builtComparison(text string, next ast.Expr) []string {
	built, ok := builtSQL(next)
	compared := comparisonAtTheEnd.FindStringSubmatch(text)
	if !ok || compared == nil {
		return nil
	}
	comparison := compared[0] + built
	if compared[1] != "" {
		comparison += ")"
	}
	matches := expressionOfAnotherRelationsColumn(comparison)
	if len(matches) == 0 {
		return nil
	}
	return matches[0]
}

// builtComparisonOnTheLeft is builtComparison for a comparison whose operand on the left the Go
// call after text builds: next is that call (builtSQL), and after, the string literal after it in
// the concatenation, begins with the comparison (comparisonAtTheStart) of a qualified column on
// its right. Where after closes the operand with `)` (comparisonAtTheStart's first group), text
// must open it with `(` or `(select ` (operandOpening), and the operand is that opening, the
// built SQL and the closing parenthesis. The operand is read as the right side reads it
// (expressionOfAnotherRelationsColumn of `<column> = <operand>`), and the match holds the compared
// column at index 2. It is nil for any other next or after, and where the operand is not leaky.
func builtComparisonOnTheLeft(text string, next, after ast.Expr) []string {
	built, ok := builtSQL(next)
	literal, isLiteral := after.(*ast.BasicLit)
	if !ok || !isLiteral || literal.Kind != token.STRING {
		return nil
	}
	rest, err := strconv.Unquote(literal.Value)
	if err != nil {
		return nil
	}
	compared := comparisonAtTheStart.FindStringSubmatchIndex(rest)
	if compared == nil || operandGoesOn.MatchString(rest[compared[1]:]) {
		return nil
	}
	operand, from := built, compared[0]
	if compared[2] >= 0 {
		opening := operandOpening.FindString(text)
		if opening == "" {
			return nil
		}
		operand, from = opening+built+")", compared[3]
	}
	relation, column := rest[compared[4]:compared[5]], rest[compared[6]:compared[7]]
	if len(expressionOfAnotherRelationsColumn(relation+"."+column+" = "+operand)) == 0 {
		return nil
	}
	return []string{operand + " " + strings.TrimSpace(rest[from:compared[1]]), relation, column, operand}
}

// expressionOnTheLeft is each place in text where a qualified column on the right of a
// comparison (comparedOnTheRight) is compared with an operand on its left (leftOperand) that a
// shape of a comparison's right side finds there (rightSideFinds), as [comparison, relation,
// column, operand], the compared column at index 2 as every other shape's match holds it. An =
// that ends another operator (<=, >=, :=, ==) compares nothing, and a column that an expression
// of its own goes on with (operandGoesOn) is no operand. The comparison is found, and its operand
// read back, in text with each quoted literal and each comment read as blanks of their length
// (sqlLiteralOrComment), so nothing inside one is read and an apostrophe of a comment pairs with
// no literal's; the operand the right side's shapes read is text's own.
func expressionOnTheLeft(text string) [][]string {
	blank := sqlLiteralOrComment.ReplaceAllStringFunc(text, func(run string) string {
		if run[0] == '\'' {
			return "'" + strings.Repeat(" ", len(run)-2) + "'"
		}
		return strings.Repeat(" ", len(run))
	})
	var matches [][]string
	for _, at := range comparedOnTheRight.FindAllStringSubmatchIndex(blank, -1) {
		if blank[at[0]] == '=' && at[0] > 0 && strings.IndexByte("<>!:=", blank[at[0]-1]) >= 0 {
			continue
		}
		if operandGoesOn.MatchString(blank[at[1]:]) {
			continue
		}
		start, stop := leftOperand(blank, at[0])
		if start < 0 {
			continue
		}
		relation, column, operand := text[at[2]:at[3]], text[at[4]:at[5]], text[start:stop]
		if rightSideFinds(relation + "." + column + " = " + operand) {
			matches = append(matches, []string{text[start:at[1]], relation, column, operand})
		}
	}
	return matches
}

// rightSideFinds reports whether a shape of a comparison's right side - a function, a cast or a
// case of another relation's column, an expression of one - finds comparison, `<column> =
// <operand>`, at its start; a comparison inside the operand is the literal's own to find.
func rightSideFinds(comparison string) bool {
	for _, match := range slices.Concat(functionOfAnotherRelationsColumn(comparison), castOfAnotherRelationsColumn(comparison),
		expressionOfAnotherRelationsColumn(comparison)) {
		if strings.HasPrefix(comparison, match[0]) {
			return true
		}
	}
	return false
}

// leftOperand is where the operand of a comparison that ends at end in blank starts and stops,
// read back from end: a parenthesised expression, with the function it calls where a word before
// the parenthesis names one (a word of neither sqlCallKeywords nor operandClauses); a case
// expression, from its case to its end; a qualified column, or a qualified column's jsonb fields;
// each with the casts after it. start is -1 where no such operand ends at end: a parameter or an
// unqualified column names no other relation's column, which every shape of the right side reads.
// blank is a run of SQL whose quoted literals and comments are blanks of their length
// (expressionOnTheLeft), so no word or parenthesis inside one is read.
func leftOperand(blank string, end int) (start, stop int) {
	stop = spacesBefore(blank, end)
	at := stop
	for {
		word := wordBefore(blank, at)
		cast := spacesBefore(blank, word)
		if word == at || cast < 2 || blank[cast-2:cast] != "::" {
			break
		}
		at = spacesBefore(blank, cast-2)
	}
	if at == 0 {
		return -1, stop
	}
	switch blank[at-1] {
	case ')':
		open := openingParenthesis(blank, at-1)
		if open < 0 {
			return -1, stop
		}
		function := spacesBefore(blank, open)
		called := wordBefore(blank, function)
		name := strings.ToLower(blank[called:function])
		if called == function || sqlCallKeywords[name] || operandClauses[name] {
			return open, stop
		}
		return called, stop
	case '\'':
		for at > 0 && blank[at-1] == '\'' {
			open := strings.LastIndexByte(blank[:at-1], '\'')
			if open < 0 {
				return -1, stop
			}
			arrow := spacesBefore(blank, open)
			switch {
			case strings.HasSuffix(blank[:arrow], "->>"):
				arrow -= 3
			case strings.HasSuffix(blank[:arrow], "->"):
				arrow -= 2
			default:
				return -1, stop
			}
			at = spacesBefore(blank, arrow)
		}
		return qualifiedColumnBefore(blank, at), stop
	}
	if word := wordBefore(blank, at); word < at && strings.EqualFold(blank[word:at], "end") {
		return caseOf(blank, at), stop
	}
	return qualifiedColumnBefore(blank, at), stop
}

// caseOf is where the case expression whose end ends at at in blank starts: its case, matched to
// that end past every case expression inside it, or -1.
func caseOf(blank string, at int) int {
	words := caseOrEnd.FindAllStringIndex(blank[:at], -1)
	depth := 0
	for i := len(words) - 1; i >= 0; i-- {
		if strings.EqualFold(blank[words[i][0]:words[i][1]], "end") {
			depth++
		} else {
			depth--
		}
		if depth == 0 {
			return words[i][0]
		}
	}
	return -1
}

// qualifiedColumnBefore is where the qualified column that ends at at in blank starts, at its
// relation, or -1 where none ends there.
func qualifiedColumnBefore(blank string, at int) int {
	column := wordBefore(blank, at)
	if column == at || column == 0 || blank[column-1] != '.' {
		return -1
	}
	if relation := wordBefore(blank, column-1); relation < column-1 {
		return relation
	}
	return -1
}

// wordBefore is where the run of word bytes (letters, digits, _) that ends at at in s starts.
func wordBefore(s string, at int) int {
	for at > 0 && (s[at-1] == '_' || '0' <= s[at-1] && s[at-1] <= '9' || 'a' <= s[at-1] && s[at-1] <= 'z' || 'A' <= s[at-1] && s[at-1] <= 'Z') {
		at--
	}
	return at
}

// spacesBefore is where the run of spaces (\s) that ends at at in s starts.
func spacesBefore(s string, at int) int {
	for at > 0 && strings.IndexByte(" \t\n\f\r", s[at-1]) >= 0 {
		at--
	}
	return at
}

// openingParenthesis is where the parenthesis that the one at closing in s closes opens, or -1.
func openingParenthesis(s string, closing int) int {
	depth := 0
	for at := closing; at >= 0; at-- {
		switch s[at] {
		case ')':
			depth++
		case '(':
			if depth--; depth == 0 {
				return at
			}
		}
	}
	return -1
}

// TestTheGroupISearchFindsAKeyComparedWithAnExpressionOfAnotherRelationsColumn holds the search of
// group I (groupIConditions, over a planted Go file whose one var holds a statement) to the shape
// of expressionOfAnotherRelationsColumn, builtComparison and their left sides. A key compared with
// a cast of another relation's jsonb field, with store.CastableUUID or store.CanonicalUUID of
// another relation's column built by a Go call next to the literal, whether the call ends the
// statement or another literal follows it, with a guarded cast in parentheses, with a jsonb field,
// or with a cast inside an `exists`, which PostgreSQL pulls up into a semi-join, is found, naming
// the key. So is a key compared with store.CanonicalUUID or a guarded cast of the outer row's
// column in the condition of a lateral sub-select, as searchAsOfShown's probes compare it, whatever
// the form plans (plainIndexConditions keeps those two probes by their rows), and with the built
// SQL in parentheses the literal opens. So is a key compared with coalesce of another
// relation's columns, in a join or in a correlated sub-select (the coalesce witness of
// computedKeyReads measures the join), and each of a cast of a jsonb field, a function, a case, a
// cast and coalesce of another relation's column, and the SQL store.CastableUUID builds in a Go
// call before the literal, bare or in parentheses the literal before the call opens, written on
// the left of the key (expressionOnTheLeft, builtComparisonOnTheLeft). The same casts computed in
// their own columns behind `offset 0` (the forms of askDocumentArtifactsQuery and
// AskEventsAtCut), coalesce computed so, casts of a parameter alone, written in the literal or
// built by store.CanonicalUUID, on the right of the key or on its left, a case over null tests of
// plain columns, which calls no function, and coalesce of the compared column's own relation, a
// filter of that row, are not; nor is the outer row's column cast, or read by store.CanonicalUUID
// or a guarded cast, in a scalar sub-select of its own (the forms of searchPresentTexts and
// uuidParam), whether the literal holds the sub-select or opens it around the Go call, on the right
// of the key or on its left.
func TestTheGroupISearchFindsAKeyComparedWithAnExpressionOfAnotherRelationsColumn(t *testing.T) {
	t.Parallel()
	for _, planted := range []struct {
		// declaration is the planted file's one declaration, the statement as Go source; column is
		// the compared column the search names, empty where it must find nothing.
		name, declaration, column string
	}{
		{"a cast of a jsonb field in a join", `var read = "select pa.id from asks a left join artifacts pa on pa.id = (a.approval->>'artifact_id')::uuid"`, "id"},
		{"store.CastableUUID of a jsonb field, a Go call after the literal",
			`var read = "select aa.id from asks a left join artifacts aa on aa.id = " + store.CastableUUID("a.anchor->>'artifact_id'")`, "id"},
		{"store.CanonicalUUID of another relation's column, a Go call between two literals",
			`var read = "select c.id from text_matched v join comments c on c.id = " + store.CanonicalUUID("v.id") + " where v.kind = 'comment'"`, "id"},
		{"a guarded cast in parentheses", `var read = "select a.id from unnest($1::text[]) as a(id) join asks r on r.id = (case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)"`, "id"},
		{"a jsonb field", `var read = "select i.title from walked w left join issues i on i.key = w.kept->>'issue_key'"`, "key"},
		{"a cast of a jsonb field inside an exists",
			`var read = "select k.id from request_keys k where exists (select 1 from messages m where m.id = (k.recovery ->> 'message_id')::uuid)"`, "id"},
		{"store.CanonicalUUID of the outer row's column in a lateral sub-select's condition, a Go call between two literals",
			`var read = "select shown.id from ranked_page r left join lateral (select k.id from asks k where r.kind = 'ask' and k.id = " + store.CanonicalUUID("r.id") + " offset 0) shown on true"`, "id"},
		{"a guarded cast of the outer row's column in a lateral sub-select's condition",
			`var read = "select shown.id from ranked_page r left join lateral (select c.id from comments c where r.kind = 'comment' and c.id = (case when pg_input_is_valid(r.id, 'uuid') then r.id::uuid end) offset 0) shown on true"`, "id"},
		{"store.CanonicalUUID of the outer row's column in parentheses the literal opens, a Go call inside them",
			`var read = "select shown.id from ranked_page r left join lateral (select k.id from asks k where r.kind = 'ask' and k.id = (" + store.CanonicalUUID("r.id") + ") offset 0) shown on true"`, "id"},
		{"the casts in their own columns behind offset 0",
			`var read = "select aa.id from (select a.id, " + store.CastableUUID("a.anchor->>'artifact_id'") + " as anchor_artifact, (a.approval->>'artifact_id')::uuid as approval_artifact from asks a where a.id = any($1::text[]::uuid[]) offset 0) a left join artifacts aa on aa.id = a.anchor_artifact left join artifacts pa on pa.id = a.approval_artifact"`, ""},
		{"the guarded cast in its own column of a lateral behind offset 0",
			`var read = "select k.id from unnest($1::text[]) as u(id) cross join lateral (select case when pg_input_is_valid(u.id, 'uuid') then u.id::uuid end as uuid offset 0) u_id join asks k on k.id = u_id.uuid"`, ""},
		{"a guarded cast of a parameter alone", `var read = "select a.id from artifacts a where a.id = (case when pg_input_is_valid($1, 'uuid') then $1::uuid end)"`, ""},
		{"store.CanonicalUUID of a parameter alone, a Go call", `var read = "select a.id from artifacts a where a.id = " + store.CanonicalUUID("$1")`, ""},
		{"a case over null tests of plain columns",
			`var read = "select a.id from asks k left join artifacts a on a.id = (case when k.artifact_id is null then k.block_artifact_id else k.artifact_id end)"`, ""},
		{"store.CanonicalUUID of the outer row's column in a scalar sub-select of its own the literal opens, a Go call inside it",
			`var read = "select shown.id from ranked_page r left join lateral (select k.id from asks k where r.kind = 'ask' and k.id = (select " + store.CanonicalUUID("r.id") + ") offset 0) shown on true"`, ""},
		{"a guarded cast of the outer row's column in a scalar sub-select of its own",
			`var read = "select shown.id from ranked_page r left join lateral (select c.id from comments c where r.kind = 'comment' and c.id = (select case when pg_input_is_valid(r.id, 'uuid') then r.id::uuid end) offset 0) shown on true"`, ""},
		{"a cast of the outer row's column in a scalar sub-select of its own",
			`var read = "select txt.text from ranked_page r left join lateral (select (select c.body from comments c where c.id = (select r.id::uuid)) as text) txt on true"`, ""},
		{"coalesce of another relation's columns in a join",
			`var read = "select a.ref_key from asks k left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)"`, "id"},
		{"coalesce of the outer row's columns in a correlated sub-select",
			`var read = "select (select a.ref_key from artifacts a where a.id = coalesce(k.artifact_id, k.block_artifact_id)) from asks k"`, "id"},
		{"a cast of a jsonb field on the left of the key",
			`var read = "select pa.id from asks a left join artifacts pa on (a.approval->>'artifact_id')::uuid = pa.id"`, "id"},
		{"a function of another relation's column on the left of the key",
			`var read = "select a.id from unnest($1::text[]) x(id) left join artifacts a on split_part(x.id, '#', 1) = a.ref_key"`, "ref_key"},
		{"a case of another relation's column on the left of the key",
			`var read = "select a.id from unnest($1::text[]) x(id) left join artifacts a on case when x.id ~ '^[0-9a-f-]{36}$' then x.id::uuid end = a.id"`, "id"},
		{"a cast of another relation's column on the left of the key",
			`var read = "select a.id from unnest($1::text[]) x(id) left join artifacts a on x.id::uuid = a.id"`, "id"},
		{"coalesce of another relation's columns on the left of the key",
			`var read = "select a.ref_key from asks k left join artifacts a on coalesce(k.artifact_id, k.block_artifact_id) = a.id"`, "id"},
		{"store.CastableUUID of a jsonb field on the left of the key, a Go call before the literal",
			`var read = "select aa.id from asks a left join artifacts aa on " + store.CastableUUID("a.anchor->>'artifact_id'") + " = aa.id"`, "id"},
		{"store.CastableUUID of a jsonb field on the left of the key, in parentheses the literal before the Go call opens",
			`var read = "select aa.id from asks a left join artifacts aa on (" + store.CastableUUID("a.anchor->>'artifact_id'") + ") = aa.id"`, "id"},
		{"coalesce computed in its own column behind offset 0",
			`var read = "select a.ref_key from asks k cross join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) owning left join artifacts a on a.id = owning.id"`, ""},
		{"coalesce of the compared column's own relation",
			`var read = "select m.target from comment_mentions m where m.comment_id = $1 and m.target = coalesce($2, m.target)"`, ""},
		{"a cast of a parameter alone on the left of the key", `var read = "select a.ref_key from artifacts a where $1::uuid = a.id"`, ""},
		{"a cast of the outer row's column in a scalar sub-select of its own on the left of the key",
			`var read = "select shown.id from ranked_page r left join lateral (select c.id from comments c where (select r.id::uuid) = c.id offset 0) shown on true"`, ""},
		{"store.CanonicalUUID of the outer row's column in a scalar sub-select of its own on the left of the key, a Go call inside it",
			`var read = "select shown.id from ranked_page r left join lateral (select k.id from asks k where (select " + store.CanonicalUUID("r.id") + ") = k.id offset 0) shown on true"`, ""},
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "planted.go", "package planted\n\n"+planted.declaration+"\n", parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: parse the planted file: %v", planted.name, err)
		}
		var matches [][]string
		for _, decl := range file.Decls {
			for _, unit := range declarationUnits(decl) {
				for _, condition := range groupIConditions(unit.node) {
					matches = append(matches, condition.match)
				}
			}
		}
		if found := len(matches) > 0; found != (planted.column != "") {
			t.Errorf("%s: the search found %q, want found=%t", planted.name, matches, planted.column != "")
		}
		for _, match := range matches {
			if match[2] != planted.column {
				t.Errorf("%s: the search names the compared column %q, want %s", planted.name, match[2], planted.column)
			}
		}
	}
}

// groupICondition is one place in a string literal where the search of group I finds a shape: the
// literal, and the shape's match, whose compared column is at index 2.
type groupICondition struct {
	literal *ast.BasicLit
	match   []string
}

// groupIConditions is every place in root's string literals that read as SQL where a shape of
// group I applies, literal by literal in the order the walk meets them, and within a literal shape
// by shape: an operator that is not leakproof applied to a column, a column cast to text on the
// right, a concatenation on the left and on the right, a function, a cast or a case of another
// relation's column, an expression of another relation's column on the right of a key and one on
// its left, and last the comparison the literal ends with where the operand after the literal in
// its concatenation (+) is a call that builtComparison reads, and the comparison the literal after
// that call begins with, whose operand on the left the call builds (builtComparisonOnTheLeft).
func groupIConditions(root ast.Node) []groupICondition {
	followedBy := map[*ast.BasicLit]ast.Expr{}
	// thenBy is the operand after the one that follows a literal in its concatenation.
	thenBy := map[*ast.BasicLit]ast.Expr{}
	var found []groupICondition
	ast.Inspect(root, func(node ast.Node) bool {
		if sum, ok := node.(*ast.BinaryExpr); ok && sum.Op == token.ADD {
			operands := concatenatedOperands(sum)
			for i := range len(operands) - 1 {
				if literal, ok := operands[i].(*ast.BasicLit); ok && literal.Kind == token.STRING {
					followedBy[literal] = operands[i+1]
					if i+2 < len(operands) {
						thenBy[literal] = operands[i+2]
					}
				}
			}
			return true
		}
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		text, err := strconv.Unquote(literal.Value)
		if err != nil || !sqlStatementShape.MatchString(text) {
			return true
		}
		matches := append(appliedToColumn.FindAllStringSubmatch(text, -1), castOnTheRightSide.FindAllStringSubmatch(text, -1)...)
		matches = append(matches, concatenatedOnTheLeft.FindAllStringSubmatch(text, -1)...)
		for _, match := range concatenatedOnTheRight.FindAllStringSubmatch(text, -1) {
			if concatenatesAColumn(match[3]) {
				matches = append(matches, match)
			}
		}
		matches = append(matches, functionOfAnotherRelationsColumn(text)...)
		matches = append(matches, castOfAnotherRelationsColumn(text)...)
		matches = append(matches, expressionOfAnotherRelationsColumn(text)...)
		matches = append(matches, expressionOnTheLeft(text)...)
		if built := builtComparison(text, followedBy[literal]); built != nil {
			matches = append(matches, built)
		}
		if built := builtComparisonOnTheLeft(text, followedBy[literal], thenBy[literal]); built != nil {
			matches = append(matches, built)
		}
		for _, match := range matches {
			found = append(found, groupICondition{literal: literal, match: match})
		}
		return true
	})
	return found
}

// concatenatedOperands is the operands of expr, a string concatenation, left to right: an operand
// that is itself a concatenation, in parentheses or not, gives its own operands in its place.
func concatenatedOperands(expr ast.Expr) []ast.Expr {
	switch typed := expr.(type) {
	case *ast.ParenExpr:
		if inner, ok := typed.X.(*ast.BinaryExpr); ok && inner.Op == token.ADD {
			return concatenatedOperands(inner)
		}
	case *ast.BinaryExpr:
		if typed.Op == token.ADD {
			return append(concatenatedOperands(typed.X), concatenatedOperands(typed.Y)...)
		}
	}
	return []ast.Expr{expr}
}

// plainIndexCondition site is one statement of group I the search found.
type plainIndexConditionSite struct {
	key, text, literal string
	line               int
}

// plainIndexConditionSites is every statement of group I in the request packages' non-test files:
// each place in a string literal that reads as SQL where a shape of group I applies to a column of
// columns (groupIConditions), keyed "<package>/<file> <function> #<ordinal>".
func plainIndexConditionSites(t *testing.T, columns map[string]bool) []plainIndexConditionSite {
	t.Helper()
	var sites []plainIndexConditionSite
	for _, pkg := range requestSQLPackages {
		dir := filepath.Join("..", pkg)
		found, err := build.Default.ImportDir(dir, 0)
		if err != nil {
			t.Fatalf("read the package %s: %v", pkg, err)
		}
		fset := token.NewFileSet()
		for _, name := range found.GoFiles {
			file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s/%s: %v", pkg, name, err)
			}
			for _, decl := range file.Decls {
				for _, unit := range declarationUnits(decl) {
					counts := 0
					for _, condition := range groupIConditions(unit.node) {
						if !columns[strings.ToLower(condition.match[2])] {
							continue
						}
						counts++
						literalText, _ := strconv.Unquote(condition.literal.Value)
						sites = append(sites, plainIndexConditionSite{
							key:     fmt.Sprintf("%s/%s %s #%d", pkg, name, unit.name, counts),
							text:    strings.TrimSpace(condition.match[0]),
							literal: literalText,
							line:    fset.Position(condition.literal.Pos()).Line,
						})
					}
				}
			}
		}
	}
	return sites
}

// declarationUnit is a function declaration, or one value spec of a const or var declaration,
// with the name a key gives it.
type declarationUnit struct {
	name string
	node ast.Node
}

// declarationUnits is decl's units: the function itself, or each value spec it declares.
func declarationUnits(decl ast.Decl) []declarationUnit {
	switch typed := decl.(type) {
	case *ast.FuncDecl:
		return []declarationUnit{{declaredFunctionName(typed), typed}}
	case *ast.GenDecl:
		var units []declarationUnit
		for _, spec := range typed.Specs {
			if value, ok := spec.(*ast.ValueSpec); ok && len(value.Names) > 0 {
				units = append(units, declarationUnit{typed.Tok.String() + " " + value.Names[0].Name, value})
			}
		}
		return units
	}
	return nil
}

// requireDocsIndexPlan judges both sides of one docs decomposition. Function bodies contain
// only one indexed table read; the caller's re-read is identified by relation, alias and CTE,
// so neither a policy lookup nor the other UNION arm can satisfy its primary-key requirement.
func requireDocsIndexPlan(t testing.TB, read explainedRead, explain *indexExplain) {
	t.Helper()
	if read.plan.find(func(node indexPlanNode) bool { return node.FunctionName == explain.candidates }) == nil {
		t.Errorf("docs read calls no %s:\n%s", explain.candidates, read.planJSON)
	}
	requireReadKeyedBy(t, read.candidates, explain.keyedBy, explain.candidates+"'s own indexed read", read.candidatesJSON)
	plan := explaintest.OnePlan(t, []byte(read.planJSON))
	nodes := explaintest.Nodes(t, plan)
	for _, wanted := range explain.rereads {
		made, problem := namedReadIn(t, plan, nodes, wanted)
		if problem != "" {
			t.Errorf("%s: %s:\n%s", wanted.what, problem, read.planJSON)
			continue
		}
		index := wanted.relation + "_pkey"
		if !slices.Contains(made.keyed(), index) {
			t.Errorf("%s does not re-read %s as %s through %s with an Index Cond: %s:\n%s",
				wanted.what, wanted.relation, wanted.alias, index, made, read.planJSON)
		}
	}
}

// Each repaired request reader has its own bypass control. It replaces that reader's candidate
// predicate in the production statement (recorded for approvals) with its old direct expression
// filter under RLS. The same lookup body run inline under RLS must separately
// fail the exact expression-index check, not merely the check that the function was called.
func requireDocsIndexControlsFail(t *testing.T, database *indexReadDatabase) {
	t.Helper()
	readers := append(docsAnchorReaders("asks"), docsAnchorReaders("comments")...)
	readers = append(readers,
		indexReader{at: "docs open approval", explain: docsApprovalRead(false)},
		indexReader{at: "docs open approval with queued restores", explain: docsApprovalRead(true)})
	for _, reader := range readers {
		if reader.explain == nil {
			continue
		}
		t.Run(reader.at, func(t *testing.T) {
			explain := reader.explain
			ctx := context.Background()
			tx, rollback := database.begin(t, append(slices.Clone(explain.fixture), "analyze asks, comments"), explain.viewer)
			defer rollback()
			var body string
			if err := tx.QueryRow(ctx, `select prosrc from pg_proc where pronamespace = 'public'::regnamespace and proname = $1`,
				explain.candidates).Scan(&body); err != nil {
				t.Fatalf("read the lookup's body: %v", err)
			}
			setLocalRole(t, tx, store.RequestRole)
			statement, arguments := explain.statement, explain.arguments
			if explain.record != nil {
				recorded := &explaintest.RecordedTx{Tx: tx}
				if err := explain.record(ctx, recorded); err != nil {
					t.Fatalf("record the docs control's production read: %v", err)
				}
				sent := recorded.Holding(t, explain.holding)
				statement, arguments = sent.SQL, sent.Args
			}
			predicate := regexp.MustCompile(`(?:a\.)?id in \(select found.id from public\.` + regexp.QuoteMeta(explain.candidates) +
				`\(\$1::(?:uuid|text\[\])\) found(?: union all select unnest\(\$2::uuid\[\]\))?\)`)
			direct := "true"
			switch explain.candidates {
			case "dispatch_document_anchor_target_asks":
				direct = store.CanonicalUUID(`anchor->>'artifact_id'`) + ` = $1::uuid`
			case "dispatch_document_anchored_comments":
				direct = `(anchor->>'artifact_id')::uuid = $1::uuid`
			}
			control := predicate.ReplaceAllStringFunc(statement, func(string) string { return direct })
			if control == statement {
				t.Fatalf("the bypass control found no %s predicate in the production statement", explain.candidates)
			}
			plan, planJSON := explainedPlan(t, tx, control, arguments, "")
			bodyPlan, bodyJSON := explainedPlan(t, tx, body, explain.candidateArguments, "")
			bypassed := explainedRead{plan: plan, planJSON: planJSON, candidates: bodyPlan, candidatesJSON: bodyJSON}
			explaintest.RequireControlFails(t, reader.at, "the direct-read control", "the lookup and keyed RLS re-read from the old direct read",
				json.RawMessage(planJSON), func(tb testing.TB) { requireDocsIndexPlan(tb, bypassed, explain) })
			explaintest.RequireControlFails(t, reader.at, "the inline-body control", "the exact expression index with an Index Cond from its RLS filter",
				json.RawMessage(bodyJSON), func(tb testing.TB) {
					requireReadKeyedBy(tb, bodyPlan, explain.keyedBy, reader.at+" without its lookup", bodyJSON)
				})
		})
	}
}
