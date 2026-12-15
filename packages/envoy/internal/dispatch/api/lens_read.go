package api

// lens_read.go serves GET /api/v1/lenses?on=<address> and GET /api/v2/lenses with
// on or chain: the lens read of spec requirements r-lens and r-lens-trigger. It answers the
// lenses invoked on one node, in invocation order, each with its kind, its author, its time,
// its verdict, its state and visibility, the lenses that triggered it and the lenses it triggered,
// its findings and risks; and each chain of triggered lenses those lenses stand in.
//
// It is a named read of the graph and no traversal: it takes the node and nothing else, so no
// caller chooses a kind, an edge, a direction or a depth. Every statement it issues binds the
// visibility predicate of each kind it answers through refs.VisibilityArg, and the walk of a chain
// steps only along the triggered_by tuples those statements answer - the recursive read of a whole
// chain's ids (lensChainQuery) binds the predicate of a lens at each step - so a lens, a finding or
// a risk the reader may not see is in no list, no chain and no count, and no chain passes through
// one.
//
// The order the lenses were invoked in is the seq of each one's first part_of tuple
// (graphstore.InvokedSeqSQL), the order the store holds every triggered_by to: a lens is triggered
// only by a lens invoked before it (graphstore's pointerRules), so no triggered_by closes a cycle.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// lensChainDepth cuts the chains in a node read (?on=, including v1) at this many lenses,
// naming the first lens past the cut. The v2 ?chain= read has no cut: it reads the ids of the
// whole chain in one recursive statement (lensChainQuery) and their rows in batches of
// lensReadBatch. R8 of the spec (requirement r-lens-trigger) sets the node read's
// cut at 50 to bound the cost of each chain, however many triggered_by tuples a writer makes.
// A cycle is no reason for the cut: the store takes no triggered_by that closes one, and a lens
// two paths of a chain reach is listed once by the walk's visited set, bound or none.
//
// The depth counts lenses rather than steps away from the lens the walk began at, because a lens
// may trigger as many lenses as anybody writes: a chain one step deep may hold any number of
// lenses, and only a count of the lenses listed holds the read to its bound whatever the chain's
// shape.
const lensChainDepth = 50

// lensReadBatch is the most lens ids one statement of the lens read binds: the node read's cut
// plus one lookahead lens. The rows of a whole chain, and the findings, the risks and the registry
// reads of every lens either read answers, are read in batches of this many.
const lensReadBatch = lensChainDepth + 1

// lensStandsOnKinds are the kinds of node a lens may stand on, as decodeNodeAddress names them:
// the kinds of a node under an issue, which is where P9 of the plan
// lets a lens be invoked - the issue, a document and its blocks, an ask, a comment or a message
// and its blocks, a recorded result, and the lenses, findings, risks and constraints under those,
// the kinds that stand on a node by their part_of tuple alone (refs.StandingKinds) - as the arms of refs'
// backlink counts that count a lens on a node (lensStandsOn) name them. A node of any other
// kind holds no lens, and the read answers it the 404 a node nobody holds answers before it reads
// the store: a person, a session, a role or a page is a node the store holds and every reader may
// see, so answering one 200 would tell any caller whether that person exists, which the person
// page keeps from them (D12b).
var lensStandsOnKinds = append([]string{
	graphstore.KindIssue, graphstore.KindArtifact, refs.BlockNodeKind, refs.ResultNodeKind,
	string(refs.ItemAsk), refs.ItemAsk.BlockKind(), string(refs.ItemComment), refs.ItemComment.BlockKind(),
	string(refs.ItemMessage), refs.ItemMessage.BlockKind(),
}, refs.StandingKinds()...)

// lensesQuery is GET /api/v1/lenses's query: the one node whose lenses are read.
type lensesQuery struct {
	// On is the node's dispatch:// address, or its store address as the /nodes/{id} routes take
	// one (`lens/<uuid>`, a block's node id). A node the caller may not see answers 404, as one
	// that does not exist does.
	On string `query:"on"`
}

// lensesV2Query adds the whole-chain selector to the node read. The v1 row keeps lensesQuery.
type lensesV2Query struct {
	lensesQuery
	// Chain is the address of one visible lens whose entire visible chain is read, instead of On.
	Chain string `query:"chain"`
}

// lensReadKind is the kind a lens is of: the id of the lens_kind node its has_kind tuple names,
// and the words a person reads for that kind, with their display tree for a caller that sent
// `Dispatch-Trees: 1` (lensRead.shape).
type lensReadKind struct {
	ID        string                   `json:"id"`
	Words     string                   `json:"words"`
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
}

// lensFindingRead is one finding of a lens: its address, `dispatch://lens/<uuid>#b-<id>`, its
// text, with the text's display tree for a caller that sent `Dispatch-Trees: 1` (lensRead.shape),
// and its rank among the lens's findings, which is the seq of its part_of tuple: a sparse key, so
// no gap between the ranks a reader sees tells that a finding is hidden from them.
type lensFindingRead struct {
	Address    string                   `json:"address"`
	Text       string                   `json:"text"`
	TextTree   displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Rank       int64                    `json:"rank"`
	State      string                   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string                   `json:"visibility" enum:"project,author"`
}

// riskRead is one risk under a pre-mortem: its address, `dispatch://risk/<uuid>`, its three texts
// with their trees (riskTexts), and the address of each check its prevented_by tuples point at,
// in the order they were written, empty where no check prevents it.
type riskRead struct {
	Address string `json:"address"`
	riskTexts
	PreventedBy []string `json:"prevented_by"`
	State       string   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility  string   `json:"visibility" enum:"project,author"`
}

// riskTexts is a risk's three texts - the failure it names, the sign it is seen coming by and
// what keeps it from happening - which are markdown (the pre-mortem conversion fills them from
// the document's own sections), each with its display tree beside it for a caller that sent
// `Dispatch-Trees: 1` and none otherwise: every tree field is omitempty, so an answer without the
// header keeps its bytes. Every answer that holds a risk embeds it - the lens read's (riskRead),
// the risk write's (riskWritten) and the pre-mortem conversion's (PremortemRisk) - and
// encoding/json writes an embedded struct's fields where the struct stands, so each answer's keys
// keep the order they had as fields of its own.
type riskTexts struct {
	Heading          string                   `json:"heading"`
	HeadingTree      displaymodel.DisplayTree `json:"heading_tree,omitempty"`
	EarlyWarning     string                   `json:"early_warning"`
	EarlyWarningTree displaymodel.DisplayTree `json:"early_warning_tree,omitempty"`
	Prevention       string                   `json:"prevention"`
	PreventionTree   displaymodel.DisplayTree `json:"prevention_tree,omitempty"`
}

// texts walks the risk's three texts, each beside its tree field (textVisit): the one list every
// answer that holds a risk registers, and the one a write of a risk stores.
func (risk *riskTexts) texts(visit textVisit) {
	visitTreeText(visit, &risk.HeadingTree, risk.Heading)
	visitTreeText(visit, &risk.EarlyWarningTree, risk.EarlyWarning)
	visitTreeText(visit, &risk.PreventionTree, risk.Prevention)
}

// shape registers the risk's three texts (texts) with reader, in the latest mode a stored text
// that is no body is read in (readDisplayTrees).
func (risk *riskTexts) shape(reader *displayTreeReader) {
	risk.texts(reader.text)
}

// lensRead is one lens as the lens read answers it, whole. Its verdict, its kind's words, its
// findings' texts and its risks' texts each carry their display tree beside them for a caller that
// sent `Dispatch-Trees: 1` (lensRead.shape); every tree field is omitempty, so an answer without
// the header keeps its bytes.
type lensRead struct {
	// Address is the lens's address, `dispatch://lens/<uuid>`.
	Address string `json:"address"`
	// Kind is the lens_kind its has_kind tuple names, null only where the store holds none the
	// reader may see, which no writer of a lens leaves.
	Kind *lensReadKind `json:"kind"`
	// On is the address of the node the lens stands on, the far end of its part_of tuple, which
	// is the log of its invocation. A block a version removed, a retired document and a block of
	// one are named at the version of the document that last held them, `#b-<id>@v<N>` or
	// `@v<N>`, and a block of a comment or a part of an ask a later revision removed at the
	// revision of its item that last held it, `#b-<id>@v<N>`: the address that reads each now
	// (refs.PinnedParent, spec requirement r-proposed). For the lens such a node is history and
	// not a node taken gone, so no lens on it reads on null. On is null only for a lens the store
	// places nowhere. It is never null for a node the reader may not see: a reader who may see the
	// lens may see the node it stands on, since the store refuses a lens every reader may see on a
	// node reserved for its author (graphstore.VisibilityWiderThanParentError), and the release
	// before that rule wrote no node reserved for its author.
	On *string `json:"on"`
	// Author is the person or the session its authored_by tuple names, the writer
	// graphstore.AuthorOf names of its made_by: the session its body named for a lens written on
	// the shared bearer, and null where the write named only a workload (spec v46 R12) or where
	// it names a session the reader does not see (nodeLenses.authorsSeenBy).
	Author      *reasoningAuthor         `json:"author"`
	CreatedAt   time.Time                `json:"created_at"`
	Verdict     *string                  `json:"verdict"`
	VerdictTree displaymodel.DisplayTree `json:"verdict_tree,omitempty"`
	// State and Visibility are the store's; a lens reserved for its author reaches that author
	// alone, who reads `author` here.
	State      string `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string `json:"visibility" enum:"project,author"`
	// TriggeredBy are the lenses its triggered_by tuples point at, and Triggered the lenses whose
	// triggered_by tuples point at it, each by address in the order those tuples were written and
	// each a lens the reader may see. The store holds triggered_by as many-valued, so both are
	// lists; a lens written on one lens's ask holds one.
	TriggeredBy []string `json:"triggered_by"`
	Triggered   []string `json:"triggered"`
	// Findings are its findings in rank order, and Risks its risks in the order of their part_of
	// tuples, each one the reader may see.
	Findings []lensFindingRead `json:"findings"`
	Risks    []riskRead        `json:"risks"`
}

// lensChain is one chain of triggered lenses: the lenses joined to one another by triggered_by
// tuples the reader may see, in invocation order, cut at lensChainDepth in a node read only.
type lensChain struct {
	Lenses []lensRead `json:"lenses"`
	// StoppedAt is the lens where the walk stopped: the first lens it reached past the
	// lensChainDepth it listed, which this chain does not list. It is null for a chain the walk
	// listed whole, a chain of exactly lensChainDepth lenses among them.
	StoppedAt *string `json:"stopped_at"`
}

// nodeLenses is what GET /api/v1/lenses and GET /api/v2/lenses answer.
type nodeLenses struct {
	// On is the node read: its address, kind, state and visibility.
	On reasoningEnd `json:"on"`
	// Lens is the node itself, whole, where it is a lens - with the lenses that triggered it and
	// the lenses it triggered, so either end of a trigger reads both - and null otherwise.
	Lens *lensRead `json:"lens"`
	// Lenses are the lenses invoked on the node, in the order they were invoked: the seq of the
	// first part_of tuple of each (graphstore.InvokedSeqSQL), so neither a later write of a
	// lens's row nor a move of the lens to another parent and back moves it.
	Lenses []lensRead `json:"lenses"`
	// Chains are the chains of triggered lenses the node's lenses stand in (lensWalk.chains).
	Chains []lensChain `json:"chains"`
}

// shape registers every stored text the answer holds with the request's reader: the texts of
// the node itself where it is a lens, of each lens on the node and of each lens of each chain
// (lensRead.shape). readLenses builds every lens it answers whole before it answers, and nothing
// appends to its lists afterwards, so each field is registered where it still stands when the
// reader resolves. With no reader - a caller that asked for no trees - it walks nothing.
func (answer *nodeLenses) shape(reader *displayTreeReader) {
	if reader == nil {
		return
	}
	if answer.Lens != nil {
		answer.Lens.shape(reader)
	}
	for index := range answer.Lenses {
		answer.Lenses[index].shape(reader)
	}
	for chain := range answer.Chains {
		for index := range answer.Chains[chain].Lenses {
			answer.Chains[chain].Lenses[index].shape(reader)
		}
	}
}

// shape registers the lens's stored texts with the request's reader, each against the tree field
// beside it: its verdict, the words of its kind, each finding's text and each risk's three texts
// (riskTexts.shape). A lens that the read answers twice - on the node and in a chain - shares its
// kind and its findings between the two, so their fields are registered twice and read once.
func (lens *lensRead) shape(reader *displayTreeReader) {
	reader.textOf(&lens.VerdictTree, lens.Verdict)
	if lens.Kind != nil {
		reader.text(&lens.Kind.WordsTree, lens.Kind.Words)
	}
	for index := range lens.Findings {
		reader.text(&lens.Findings[index].TextTree, lens.Findings[index].Text)
	}
	for index := range lens.Risks {
		lens.Risks[index].shape(reader)
	}
}

// authorsSeenBy answers null the author of each lens of answer - the node itself, each lens on it
// and each lens of each chain - that is a session viewer does not see (actorsSeenBy), as a lens
// whose write named no author answers it, in one read for all of them: the lens stays.
func (answer *nodeLenses) authorsSeenBy(ctx context.Context, q queryer, viewer model.Viewer) error {
	var lenses []*lensRead
	if answer.Lens != nil {
		lenses = append(lenses, answer.Lens)
	}
	for index := range answer.Lenses {
		lenses = append(lenses, &answer.Lenses[index])
	}
	for chain := range answer.Chains {
		for index := range answer.Chains[chain].Lenses {
			lenses = append(lenses, &answer.Chains[chain].Lenses[index])
		}
	}
	authors := make([]model.Actor, len(lenses))
	var writers []*model.Actor
	for index, lens := range lenses {
		if lens.Author != nil {
			authors[index] = model.Actor{Kind: lens.Author.Kind, ID: lens.Author.ID}
			writers = append(writers, &authors[index])
		}
	}
	if err := actorsSeenBy(ctx, q, viewer, writers); err != nil {
		return err
	}
	for index, lens := range lenses {
		if lens.Author != nil && authors[index].Kind == "" {
			lens.Author = nil
		}
	}
	return nil
}

// lensRowsStatement is the statement that reads lenses for the lens read: each lens's
// graph_nodes row, held, beside its current part_of tuple, placed (to_kind, to_id), which source
// names; the rows narrow keeps that are not gone (gone) and that the reader, bound at viewer, may
// see through the predicate of a lens (refs.VisibleKindRow), and, where seen binds a viewer, that
// viewer sees by the project rule (lensSeen), in order, which may name invoked_seq,
// where the lens stands in the order lenses were invoked (graphstore.InvokedSeqSQL). Beside each
// ride that place, its stored state and visibility, off the row it holds (refs.StoredRowOf), its
// verdict, its kind with that kind's words (refs.LensKindSQL), the far end of its current
// authored_by tuple (refs.CurrentFarEndSQL), and the lenses at either end of its current
// triggered_by tuples, each a lens that is not gone and that the reader may see, by id in the order
// those tuples were written.
func lensRowsStatement(source, narrow, order, gone, viewer, seen string) string {
	lens := `'` + graphstore.KindLens + `'`
	return `
	select held.id, ` + graphstore.InvokedSeqSQL(`held.id`) + ` as invoked_seq, placed.to_kind, placed.to_id, held.made_at,
	       ` + refs.StoredRowOf("held") + `,
	       nullif(held.attributes->>'` + graphstore.AttributeVerdict + `', ''),
	       chosen_kind.id, chosen_kind.words, author.to_kind, author.to_id,
	       coalesce(triggers.ids, '{}'), coalesce(triggered.ids, '{}')
	from ` + source + `
	left join lateral (
		` + refs.LensKindSQL("held", `kind_node.id, coalesce(kind_node.attributes->>'`+graphstore.AttributeWords+`', '') as words`, viewer) + `
	) chosen_kind on true
	left join lateral (
		` + refs.CurrentFarEndSQL(lens, `held.id`, graphstore.TupleAuthoredBy) + `
	) author on true
	left join lateral (
		select array_agg(linked.to_id order by linked.seq) as ids
		from (
			` + graphstore.CurrentTupleRead(`t.to_id`, `t.to_id, t.seq, t.asserted`,
		`t.from_kind = `+lens+` and t.from_id = held.id and t.kind = '`+graphstore.TupleTriggeredBy+`'
				and t.to_kind = `+lens+` and t.to_kind <> '`+graphstore.KindValue+`'`) + `
		) linked
		join graph_nodes far on far.kind = ` + lens + ` and far.id = linked.to_id
		where linked.asserted and far.state <> ` + gone + ` and ` + refs.VisibleKindRow(graphstore.KindLens, "far", viewer) + lensSeen("far", seen) + `
	) triggers on true
	left join lateral (
		select array_agg(linked.from_id order by linked.seq) as ids
		from (
			` + graphstore.CurrentTupleRead(`t.from_id`, `t.from_id, t.seq, t.asserted`,
		`t.to_kind = `+lens+` and t.to_id = held.id and t.kind = '`+graphstore.TupleTriggeredBy+`'
				and t.from_kind = `+lens+` and t.to_kind <> '`+graphstore.KindValue+`'`) + `
		) linked
		join graph_nodes far on far.kind = ` + lens + ` and far.id = linked.from_id
		where linked.asserted and far.state <> ` + gone + ` and ` + refs.VisibleKindRow(graphstore.KindLens, "far", viewer) + lensSeen("far", seen) + `
	) triggered on true
	where ` + narrow + ` and held.state <> ` + gone + ` and ` + refs.VisibleKindRow(graphstore.KindLens, "held", viewer) + lensSeen("held", seen) + order
}

// lensSeen is the project rule over the graph_nodes row alias names (refs.StoredNodeSeen), for the
// viewer bound at seen, which a read held to a viewer binds beside the predicate of the row's kind,
// and "" for a read whose caller sees every row, which binds none and sends the statement it sent
// before a project could be private. Every lens, finding and risk names its issue's project, so
// one of a project the viewer does not see is in no list, no chain and no count of its read.
func lensSeen(alias, seen string) string {
	if seen == "" {
		return ""
	}
	return ` and ` + refs.StoredNodeSeen(alias, seen)
}

// lensesOnNodeQuery reads the lenses invoked on one node, which their part_of tuples name by the
// kind and the id $1 and $2 (farEndOf): each lens whose current part_of tuple points at that node,
// in the order the lenses were invoked, the seq of each one's first part_of tuple, for the reader
// $4, gone being $3 (lensRowsStatement). lensesOnNodeSeenQuery is the same read held to the viewer
// $5 as well (lensSeen).
var (
	lensesOnNodeQuery     = lensesOnNodeStatement("")
	lensesOnNodeSeenQuery = lensesOnNodeStatement("$5")
)

func lensesOnNodeStatement(seen string) string {
	return lensRowsStatement(`(
		`+graphstore.CurrentTupleRead(`t.from_id`, `t.from_id, t.to_kind, t.to_id, t.asserted`,
		`t.to_kind = $1 and t.to_id = $2 and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+graphstore.KindLens+`' and t.to_kind <> '`+graphstore.KindValue+`'`)+`
	) placed
	join graph_nodes held on held.kind = '`+graphstore.KindLens+`' and held.id = placed.from_id`,
		`placed.asserted`, `
	order by invoked_seq`, "$3", "$4", seen)
}

// lensesByIDQuery reads the lenses whose ids are $1, wherever each stands, for the reader $3, gone
// being $2 (lensRowsStatement): the lenses a chain reaches that the read holds no row of yet.
// lensesByIDSeenQuery is the same read held to the viewer $4 as well (lensSeen).
var (
	lensesByIDQuery     = lensesByIDStatement("")
	lensesByIDSeenQuery = lensesByIDStatement("$4")
)

func lensesByIDStatement(seen string) string {
	return lensRowsStatement(`graph_nodes held
	left join lateral (
		`+refs.CurrentFarEndSQL(`'`+graphstore.KindLens+`'`, `held.id`, graphstore.TuplePartOf)+`
	) placed on true`,
		`held.kind = '`+graphstore.KindLens+`' and held.id = any($1)`, ``, "$2", "$3", seen)
}

// lensChainQuery reads, in one statement, the id of every lens of the chain the lens $1 stands in,
// for the reader $3, gone being $2: the walk of a whole-chain read (lensWalk.loadChain). It starts
// at $1 where that lens is not gone and the reader may see it, and each step takes, from a lens it
// holds, the lenses at either end of that lens's current triggered_by tuples - those it points at
// and those that point at it - that are not gone and that the reader may see through the predicate
// of a lens (refs.VisibleKindRow), which are the steps lensRowsStatement answers in triggered_by and
// triggered. So it reaches the lenses the walk of chainFrom reaches, and passes through no lens the
// reader may not see. Its `union` drops a lens it holds already, so a lens two paths reach is read
// once and the walk ends whatever the tuples join, a cycle among them. lensChainSeenQuery is the same
// read held to the viewer $4 as well, at its start and at every step (lensSeen).
var (
	lensChainQuery     = lensChainStatement("")
	lensChainSeenQuery = lensChainStatement("$4")
)

func lensChainStatement(seen string) string {
	return `
	with recursive lens_chain (id) as (
		select held.id
		from graph_nodes held
		where held.kind = '` + graphstore.KindLens + `' and held.id = $1 and held.state <> $2
			and ` + refs.VisibleKindRow(graphstore.KindLens, "held", "$3") + lensSeen("held", seen) + `
		union
		select far.id
		from lens_chain
		cross join lateral (
			select linked.to_id as id
			from (
				` + graphstore.CurrentTupleRead(`t.to_id`, `t.to_id, t.asserted`,
		`t.from_kind = '`+graphstore.KindLens+`' and t.from_id = lens_chain.id and t.kind = '`+graphstore.TupleTriggeredBy+`'
					and t.to_kind = '`+graphstore.KindLens+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
			) linked
			where linked.asserted
			union all
			select linked.from_id
			from (
				` + graphstore.CurrentTupleRead(`t.from_id`, `t.from_id, t.asserted`,
		`t.to_kind = '`+graphstore.KindLens+`' and t.to_id = lens_chain.id and t.kind = '`+graphstore.TupleTriggeredBy+`'
					and t.from_kind = '`+graphstore.KindLens+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
			) linked
			where linked.asserted
		) step
		join graph_nodes far on far.kind = '` + graphstore.KindLens + `' and far.id = step.id
		where far.state <> $2 and ` + refs.VisibleKindRow(graphstore.KindLens, "far", "$3") + lensSeen("far", seen) + `
	)
	select id from lens_chain`
}

// lensFindingsQuery reads the findings of the lenses whose ids are $1 for the reader $3: each
// block node whose current part_of tuple points at one of those lenses, that is not gone ($2) and
// that the reader may see through the predicate of a finding (refs.VisibleKindRow), with its text
// (refs.StandingTextSQL) and its stored state and visibility off the row it holds
// (refs.StoredRowOf), by lens and in rank order, the seq of that tuple. lensFindingsSeenQuery is
// the same read held to the viewer $4 as well (lensSeen).
var (
	lensFindingsQuery     = lensFindingsStatement("")
	lensFindingsSeenQuery = lensFindingsStatement("$4")
)

func lensFindingsStatement(seen string) string {
	return `
	select placed.to_id, held.id, placed.seq, ` + refs.StandingTextSQL("held", "$3") + `,
	       ` + refs.StoredRowOf("held") + `
	from (
		` + graphstore.CurrentTupleRead(`t.to_id, t.from_id`, `t.to_id, t.from_id, t.seq, t.asserted`,
		`t.to_kind = '`+graphstore.KindLens+`' and t.to_id = any($1) and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+refs.BlockNodeKind+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes held on held.kind = '` + refs.BlockNodeKind + `' and held.id = placed.from_id
	where placed.asserted and ` + graphstore.FindingIDSQL("held.id") + ` and held.state <> $2
		and ` + refs.VisibleKindRow(graphstore.KindLensBlock, "held", "$3") + lensSeen("held", seen) + `
	order by placed.to_id, placed.seq`
}

// lensRisksQuery reads the risks under the lenses whose ids are $1 for the reader $3: each risk
// whose current part_of tuple points at one of those lenses, that is not gone ($2) and that the
// reader may see through the predicate of a risk, with its attributes, its stored state and
// visibility off the row it holds (refs.StoredRowOf), and the far end of each of its current
// prevented_by tuples, in the order they were written. Those far ends are resolved afterwards
// through the block loader (refs.Nodes), which binds the block predicate and answers a block no
// current version holds as none. lensRisksSeenQuery is the same read held to the viewer $4 as well
// (lensSeen).
var (
	lensRisksQuery     = lensRisksStatement("")
	lensRisksSeenQuery = lensRisksStatement("$4")
)

func lensRisksStatement(seen string) string {
	return `
	select placed.to_id, held.id,
	       coalesce(held.attributes->>'` + graphstore.AttributeHeading + `', ''),
	       coalesce(held.attributes->>'` + graphstore.AttributeEarlyWarning + `', ''),
	       coalesce(held.attributes->>'` + graphstore.AttributePrevention + `', ''),
	       ` + refs.StoredRowOf("held") + `,
	       coalesce(checks.ids, '{}')
	from (
		` + graphstore.CurrentTupleRead(`t.to_id, t.from_id`, `t.to_id, t.from_id, t.seq, t.asserted`,
		`t.to_kind = '`+graphstore.KindLens+`' and t.to_id = any($1) and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+graphstore.KindRisk+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes held on held.kind = '` + graphstore.KindRisk + `' and held.id = placed.from_id
	left join lateral (
		select array_agg(prevented.to_id order by prevented.seq) as ids
		from (
			` + graphstore.CurrentTupleRead(`t.to_id`, `t.to_id, t.seq, t.asserted`,
		`t.from_kind = '`+graphstore.KindRisk+`' and t.from_id = held.id and t.kind = '`+graphstore.TuplePreventedBy+`'
				and t.to_kind = '`+refs.BlockNodeKind+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
		) prevented
		where prevented.asserted
	) checks on true
	where placed.asserted and held.state <> $2 and ` + refs.VisibleKindRow(graphstore.KindRisk, "held", "$3") + lensSeen("held", seen) + `
	order by placed.to_id, placed.seq`
}

// lensRow is one lens the read loaded: its answer but for its place and its children, where it
// stands in the order lenses were invoked (invoked, the seq of its first part_of tuple, where it
// holds one), the far end of its current part_of tuple (parent, where it holds one: placed), the
// ids of the lenses its triggered_by tuples point at, and the ids of the lenses its triggered_by
// tuples join it to - those that triggered it, then those it triggered - which are the steps of a
// walk from it.
type lensRow struct {
	id          string
	read        lensRead
	invoked     *int64
	placed      bool
	parent      storedEnd
	triggeredBy []string
	linked      []string
}

// invokedBefore orders two lenses as they were invoked: by the seq of their first part_of tuples,
// a lens holding none after every lens holding one, and by id where those tie.
func invokedBefore(a, b *lensRow) int {
	if (a.invoked == nil) != (b.invoked == nil) {
		if a.invoked != nil {
			return -1
		}
		return 1
	}
	if a.invoked == nil {
		return strings.Compare(a.id, b.id)
	}
	return cmp.Or(cmp.Compare(*a.invoked, *b.invoked), strings.Compare(a.id, b.id))
}

// lensAddresses is the address of each lens ids names.
func lensAddresses(ids []string) []string {
	addresses := make([]string, len(ids))
	for index, id := range ids {
		addresses[index] = lensAddress(id)
	}
	return addresses
}

// scanLensRows reads the rows a lensRowsStatement answers.
func scanLensRows(rows pgx.Rows, err error) ([]lensRow, error) {
	if err != nil {
		return nil, fmt.Errorf("read lenses: %w", err)
	}
	defer rows.Close()
	var lenses []lensRow
	for rows.Next() {
		var row lensRow
		var parentKind, parentID, kindID, kindWords, authorKind, authorID *string
		var triggeredBy, triggered []string
		if err := rows.Scan(&row.id, &row.invoked, &parentKind, &parentID, &row.read.CreatedAt, &row.read.State, &row.read.Visibility,
			&row.read.Verdict, &kindID, &kindWords, &authorKind, &authorID, &triggeredBy, &triggered); err != nil {
			return nil, fmt.Errorf("scan a lens: %w", err)
		}
		row.read.Address = lensAddress(row.id)
		row.read.CreatedAt = row.read.CreatedAt.UTC()
		if parentKind != nil && parentID != nil {
			row.placed, row.parent = true, storedEnd{kind: *parentKind, id: *parentID}
		}
		if kindID != nil && kindWords != nil {
			row.read.Kind = &lensReadKind{ID: *kindID, Words: *kindWords}
		}
		if authorKind != nil && authorID != nil {
			row.read.Author = &reasoningAuthor{Kind: *authorKind, ID: *authorID}
		}
		row.read.TriggeredBy, row.read.Triggered = lensAddresses(triggeredBy), lensAddresses(triggered)
		row.triggeredBy = slices.Clip(triggeredBy)
		row.linked = append(row.triggeredBy, triggered...)
		lenses = append(lenses, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read lenses: %w", err)
	}
	return lenses, nil
}

// lensWalk is one read's walk of the chains of triggered lenses: every lens row it has loaded, by
// id, nil for one it asked for that is gone or that the reader may not see.
type lensWalk struct {
	ctx    context.Context
	q      store.Queryer
	viewer any
	// seen is the viewer the walk holds every lens to by the project rule, bound as
	// access.VisibilityArgument, and nil for a caller that sees every row (heldTo).
	seen []byte
	rows map[string]*lensRow

	// wholeChain lifts the node read's chain cut: the walk lists every lens joined to its root.
	wholeChain bool
}

// heldTo is the walk's statement and its arguments: plain, the statement that binds the reader's
// predicates alone, with args, where the walk holds its lenses to no viewer, and seen, the same
// statement holding each lens to the viewer it binds after args, where it does.
func (w *lensWalk) heldTo(plain, seen string, args ...any) (string, []any) {
	if w.seen == nil {
		return plain, args
	}
	return seen, append(args, w.seen)
}

// load reads the rows of the lenses of ids the walk has not asked for yet, in one statement.
func (w *lensWalk) load(ids []string) error {
	var missing []string
	for _, id := range ids {
		if _, asked := w.rows[id]; !asked {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	statement, args := w.heldTo(lensesByIDQuery, lensesByIDSeenQuery, missing, graphstore.StateGone, w.viewer)
	loaded, err := scanLensRows(w.q.Query(w.ctx, statement, args...))
	if err != nil {
		return err
	}
	for _, id := range missing {
		w.rows[id] = nil
	}
	for index := range loaded {
		w.rows[loaded[index].id] = &loaded[index]
	}
	return nil
}

// loadChain reads the ids of the lenses of the chain seed stands in, seed's own among them, in
// one statement (lensChainQuery), and then their rows in batches of lensReadBatch (load), so a
// whole-chain read sends one statement for its walk however deep the chain, and the walk then
// finds every row it steps to loaded. A seed that is gone or that the reader may not see answers
// no id, so the walk holds no row of it.
func (w *lensWalk) loadChain(seed string) error {
	statement, args := w.heldTo(lensChainQuery, lensChainSeenQuery, seed, graphstore.StateGone, w.viewer)
	rows, err := w.q.Query(w.ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("read the lenses of a chain: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the lenses of a chain: %w", err)
	}
	for batch := range slices.Chunk(ids, lensReadBatch) {
		if err := w.load(batch); err != nil {
			return err
		}
	}
	return nil
}

// walkedChain is one chain as the walk found it: the ids of its lenses, and the lens it stopped
// at, where it did.
type walkedChain struct {
	ids       []string
	stoppedAt *string
}

// chains walks the chains of triggered lenses the read's own lenses stand in. seeds are those
// lenses - the node itself where it is a lens, then the lenses on the node in the order they were
// invoked - each already loaded. A chain is the lenses joined to one another by triggered_by
// tuples the reader may see, walked in both directions, which is what lets either end of a
// trigger read the other.
//
// A chain starts only at a root: a seed that holds no triggered_by tuple the reader may see to
// another seed (R8, spec requirement r-lens-trigger), and the roots begin their chains
// in the order of the seeds. The store takes a triggered_by only to a lens invoked before the lens
// it goes out of (graphstore's pointerRules), so no tuple closes a cycle, and the seed invoked
// first of each chain the seeds stand in is a root: every seed starts a chain or stands in one,
// but those past a cut. The walk lists from each root, breadth first, each lens it reaches that no
// walk has visited, so a lens is in one chain at most. It steps only along the triggered_by tuples
// a lens's row answers, each of which binds the reader's predicate: it passes through no lens the
// reader may not see, so a lens reached only through a hidden one is in no chain of that reader's,
// and a lens on the node that only a hidden lens joins to another is in none either, the lenses
// list answering it all the same.
//
// A node read stops a chain at lensChainDepth lenses and names the next lens it reached; a
// whole-chain read has no cut, and has read every row of its chain before the walk
// (lensWalk.loadChain), so its walk sends no statement. A walk that does not stop visits every
// lens joined to its root, so a later walk that reaches a lens an earlier one visited stands past
// that earlier walk's cut: it answers no chain, and keeps its visited marks. No seed that is no
// root begins a walk, so a lens past the cut begins no chain of its own, and the read of a chain
// of 60 lenses on the node answers 50 of them in all and names where the walk stopped. The chains
// come in the order the walks began. A chain is answered only where it holds two lenses or more:
// a lens no tuple the reader may see joins to another is in no chain.
func (w *lensWalk) chains(seeds []string) ([]walkedChain, error) {
	own := make(map[string]bool, len(seeds))
	for _, seed := range seeds {
		own[seed] = true
	}
	visited := map[string]bool{}
	var chains []walkedChain
	for _, seed := range seeds {
		row := w.rows[seed]
		if row == nil || visited[seed] || slices.ContainsFunc(row.triggeredBy, func(id string) bool { return own[id] }) {
			continue
		}
		chain, past, err := w.chainFrom(seed, visited)
		if err != nil {
			return nil, err
		}
		if past || len(chain.ids) < 2 {
			continue
		}
		slices.SortStableFunc(chain.ids, func(a, b string) int { return invokedBefore(w.rows[a], w.rows[b]) })
		chains = append(chains, chain)
	}
	return chains, nil
}

// chainFrom walks the chain seed stands in (chains), marking in visited each lens it lists and
// the lens it stopped at. past is whether it reached a lens an earlier walk visited, where it
// stops: its chain stands past that walk's cut, and is none to answer.
func (w *lensWalk) chainFrom(seed string, visited map[string]bool) (chain walkedChain, past bool, err error) {
	queued := map[string]bool{seed: true}
	for level := []string{seed}; len(level) > 0; {
		var next []string
		for index, id := range level {
			if _, asked := w.rows[id]; !asked {
				// Load the rest of this depth up to the cut plus one lookahead lens. A
				// whole-chain read loaded its chain before the walk (loadChain), so it loads here
				// only a lens a tuple written since joins, in batches of lensReadBatch.
				batch := lensReadBatch - len(chain.ids)
				if w.wholeChain {
					batch = lensReadBatch
				}
				if err := w.load(level[index:min(len(level), index+batch)]); err != nil {
					return walkedChain{}, false, err
				}
			}
			row := w.rows[id]
			if row == nil {
				continue
			}
			visited[id] = true
			if !w.wholeChain && len(chain.ids) == lensChainDepth {
				chain.stoppedAt = &row.read.Address
				return chain, false, nil
			}
			chain.ids = append(chain.ids, id)
			for _, linked := range row.linked {
				switch {
				case queued[linked]:
				case visited[linked]:
					return chain, true, nil
				default:
					queued[linked] = true
					next = append(next, linked)
				}
			}
		}
		level = next
	}
	return chain, false, nil
}

// children is the findings and the risks of the lenses whose ids are ids, by lens, each one the
// walk's reader may see and, where the walk holds its lenses to a viewer, that viewer sees, with the
// ids of the checks each risk's prevented_by tuples point at, by risk address: two statements for
// each batch of lensReadBatch lenses (childrenBatch), and none where ids names no lens.
func (w *lensWalk) children(ids []string) (map[string][]lensFindingRead, map[string][]riskRead, map[string][]string, error) {
	findings, risks, checks := map[string][]lensFindingRead{}, map[string][]riskRead{}, map[string][]string{}
	for batch := range slices.Chunk(ids, lensReadBatch) {
		if err := w.childrenBatch(batch, findings, risks, checks); err != nil {
			return nil, nil, nil, err
		}
	}
	return findings, risks, checks, nil
}

// childrenBatch reads one batch of children into findings, risks and checks: the findings of the
// lenses whose ids are ids (lensFindingsQuery), then their risks (lensRisksQuery).
func (w *lensWalk) childrenBatch(ids []string,
	findings map[string][]lensFindingRead, risks map[string][]riskRead, checks map[string][]string) error {
	statement, args := w.heldTo(lensFindingsQuery, lensFindingsSeenQuery, ids, graphstore.StateGone, w.viewer)
	rows, err := w.q.Query(w.ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("read the findings of lenses: %w", err)
	}
	for rows.Next() {
		var lens, id string
		var finding lensFindingRead
		if err := rows.Scan(&lens, &id, &finding.Rank, &finding.Text, &finding.State, &finding.Visibility); err != nil {
			rows.Close()
			return fmt.Errorf("scan a finding of a lens: %w", err)
		}
		_, blockID, _ := graphstore.ParseFindingID(id)
		finding.Address = refs.BlockRef(lensAddress(lens), blockID)
		findings[lens] = append(findings[lens], finding)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the findings of lenses: %w", err)
	}
	statement, args = w.heldTo(lensRisksQuery, lensRisksSeenQuery, ids, graphstore.StateGone, w.viewer)
	rows, err = w.q.Query(w.ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("read the risks of lenses: %w", err)
	}
	for rows.Next() {
		var lens, id string
		var risk riskRead
		var prevented []string
		if err := rows.Scan(&lens, &id, &risk.Heading, &risk.EarlyWarning, &risk.Prevention, &risk.State, &risk.Visibility, &prevented); err != nil {
			rows.Close()
			return fmt.Errorf("scan a risk of a lens: %w", err)
		}
		risk.Address = "dispatch://" + graphstore.KindRisk + "/" + id
		checks[risk.Address] = prevented
		risks[lens] = append(risks[lens], risk)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the risks of lenses: %w", err)
	}
	return nil
}

// readLenses is the lens read of the node address names, for who (nodeLenses). The node is
// decoded as the /nodes/{id} routes decode theirs (decodeNodeAddress: a dispatch:// address by
// text.ParseRef and refs.TargetOf, or a store address) and read through the registry with who's
// visibility (lensReadNode, through refs.Node), so an address that decodes to nothing, a node of a
// kind no lens stands on (lensStandsOnKinds), a node nobody holds and a node who may not see all
// answer one 404 NOT_FOUND, in the same words but the address. A kind no lens stands on is refused
// before anything is read, so that answer is the same whatever the store holds. Where ctx holds its
// reads to a viewer (refs.WithViewer), a node that viewer does not see answers that 404 too, and a
// lens, a finding or a risk of a project it does not see is in no list, no chain and no count, and
// no chain passes through such a lens (lensSeen).
//
// A lens on a block a version removed, on a retired document or on a block of one, or on a block
// of a comment or a part of an ask a revision removed, names that node at the version of its
// document or the revision of its item that last held it (refs.PinnedParent, spec requirement
// r-proposed). The read of such a node answers that address as the node's own and as the on of
// each lens on it, so a lens answers one on in every read, and a read of the address a lens answers
// as its on lists that lens.
//
// Its statements, beside the node's own: the address a lens names it by, where it is a document, a
// block of one, a block of a comment or a part of an ask (pinnedKinds); the lenses on the node; the
// lenses a chain reaches that stand elsewhere, in batches at each depth; the findings and the
// risks of every lens answered; and registry reads (refs.Nodes) for the place of every lens
// answered that stands elsewhere than on the node or on a lens the read holds, and every check
// a risk names. A whole-chain read starts at the named lens alone, loads no unrelated lens placed
// on it, and reads the ids of its whole chain in one recursive statement (lensChainQuery) rather
// than a statement for each depth, then their rows in batches (lensWalk.loadChain). Every
// statement that binds a list of lenses or of registry targets binds at most lensReadBatch of
// them, so either read answering more sends one such statement for each batch.
func readLenses(ctx context.Context, q store.Queryer, who model.Actor, address string, wholeChain bool) (nodeLenses, error) {
	ctx = refs.WithResultNodes(ctx)
	notFound := errorf(apicode.NotFound, "no node %q", address)
	kind, id, ok := decodeNodeAddress(address)
	if !ok || !slices.Contains(lensStandsOnKinds, kind) || (wholeChain && kind != graphstore.KindLens) {
		return nodeLenses{}, notFound
	}
	node, found, err := lensReadNode(ctx, q, who, kind, id, address)
	if err != nil {
		return nodeLenses{}, err
	}
	if !found {
		return nodeLenses{}, notFound
	}
	on := farEndOf(node, address)
	named := node.Ref
	if slices.Contains(pinnedKinds, on.kind) {
		pinned, err := refs.PinnedParent(ctx, q, on.kind, on.id)
		if err != nil {
			return nodeLenses{}, err
		}
		if pinned != nil {
			named = pinned.Ref
		}
	}
	walk := lensWalk{ctx: ctx, q: q, viewer: refs.VisibilityArg(who), rows: map[string]*lensRow{}, wholeChain: wholeChain}
	if sees := refs.HeldViewer(ctx); sees != nil {
		walk.seen = access.VisibilityArgument(*sees)
	}
	var placed []lensRow
	if !wholeChain {
		statement, args := walk.heldTo(lensesOnNodeQuery, lensesOnNodeSeenQuery, on.kind, on.id, graphstore.StateGone, walk.viewer)
		placed, err = scanLensRows(q.Query(ctx, statement, args...))
		if err != nil {
			return nodeLenses{}, err
		}
	}
	var seeds []string
	isLens := node.Kind == graphstore.KindLens
	if isLens {
		if wholeChain {
			err = walk.loadChain(node.ID)
		} else {
			err = walk.load([]string{node.ID})
		}
		if err != nil {
			return nodeLenses{}, err
		}
		if walk.rows[node.ID] == nil {
			// Gone, or no longer the reader's to see, since refs.Node read it.
			return nodeLenses{}, notFound
		}
		seeds = append(seeds, node.ID)
	}
	for index := range placed {
		walk.rows[placed[index].id] = &placed[index]
		seeds = append(seeds, placed[index].id)
	}
	chains, err := walk.chains(seeds)
	if err != nil {
		return nodeLenses{}, err
	}
	if wholeChain && len(chains) == 0 {
		return nodeLenses{}, notFound
	}

	answered := slices.Clone(seeds)
	for _, chain := range chains {
		answered = append(answered, chain.ids...)
	}
	slices.Sort(answered)
	answered = slices.Compact(answered)
	findings, risks, checks, err := walk.children(answered)
	if err != nil {
		return nodeLenses{}, err
	}
	// The place of each lens that stands elsewhere than the node read. A lens standing on a lens
	// the read holds a row of names that lens's address. Any other lens is read through its own
	// loader, which names the node it stands on, every reader of the lens being one who may see
	// that node (lensRead's On); the node itself, where it is a lens, carries its own already. And
	// the checks each risk names, through theirs.
	onAHeldLens := func(row *lensRow) *lensRow {
		if row.parent.kind != graphstore.KindLens {
			return nil
		}
		return walk.rows[row.parent.id]
	}
	var targets []refs.Target
	for _, id := range answered {
		if row := walk.rows[id]; row.placed && row.parent != on && !(isLens && id == node.ID) && onAHeldLens(row) == nil {
			targets = append(targets, refs.Target{Kind: graphstore.KindLens, ID: id})
		}
	}
	for _, ids := range checks {
		for _, check := range ids {
			targets = append(targets, refs.Target{Kind: refs.BlockNodeKind, ID: check})
		}
	}
	resolved := make(map[refs.Target]model.GraphNode, len(targets))
	for batch := range slices.Chunk(targets, lensReadBatch) {
		held, err := refs.Nodes(ctx, q, who, batch)
		if err != nil {
			return nodeLenses{}, err
		}
		maps.Copy(resolved, held)
	}

	whole := func(id string) lensRead {
		row := walk.rows[id]
		lens := row.read
		switch {
		case isLens && id == node.ID:
			lens.On = parentAddress(node.Parent)
		case row.placed && row.parent == on:
			lens.On = addressOrNull(named)
		case row.placed && onAHeldLens(row) != nil:
			lens.On = addressOrNull(onAHeldLens(row).read.Address)
		case row.placed:
			lens.On = parentAddress(resolved[refs.Target{Kind: graphstore.KindLens, ID: id}].Parent)
		}
		lens.Findings = findings[id]
		if lens.Findings == nil {
			lens.Findings = []lensFindingRead{}
		}
		lens.Risks = []riskRead{}
		for _, risk := range risks[id] {
			risk.PreventedBy = []string{}
			for _, check := range checks[risk.Address] {
				if held, found := resolved[refs.Target{Kind: refs.BlockNodeKind, ID: check}]; found && held.Ref != "" {
					risk.PreventedBy = append(risk.PreventedBy, held.Ref)
				}
			}
			lens.Risks = append(lens.Risks, risk)
		}
		return lens
	}
	answer := nodeLenses{On: endOf(node), Lenses: make([]lensRead, len(placed)), Chains: make([]lensChain, len(chains))}
	answer.On.Address = named
	if isLens {
		lens := whole(node.ID)
		answer.Lens = &lens
	}
	for index := range placed {
		answer.Lenses[index] = whole(placed[index].id)
	}
	for index, chain := range chains {
		answer.Chains[index] = lensChain{Lenses: make([]lensRead, len(chain.ids)), StoppedAt: chain.stoppedAt}
		for at, id := range chain.ids {
			answer.Chains[index].Lenses[at] = whole(id)
		}
	}
	return answer, nil
}

// pinnedKinds are the kinds of node a version, a retirement or a revision takes out of an issue,
// as a tuple names them (farEndOf), which a lens on one names at the version or the revision that
// last held it (refs.PinnedKinds, refs.PinnedParent): a document and its block, and the block of a
// comment and the part of an ask, items whose revisions are recorded.
var pinnedKinds = refs.PinnedKinds()

// lensReadNode is the node the lens read of address reads, which address decodes to as kind and
// id: the node refs.Node answers, but for a document and for a block no current version or
// revision holds. A retired document's address names the document itself, read by its uuid
// (documentAtAddress), as GET /api/v1/block-links reads one, and not the issue refs answers in its
// place, since the lenses invoked on the document stand on it still. A block no current version
// of its document, or no current revision of its comment or ask, holds is read at the version or
// the revision a `dispatch://` address pins, as GET /api/v1/references reads one (pinnedBlockNode,
// pinnedItemBlockNode), which is the address a lens on it answers as its on; unpinned, or pinned
// to a version or a revision that did not hold it, it is no node, which found false says. An
// unpinned block of a document whose block index is owed is read as documentBlockNode reads it:
// the node of a decision or a reading the store holds, or 409 BLOCK_INDEX_OWED. A pinned one is
// read as any pinned address is, the block refs.Node finds or else the version it pins
// (pinnedBlockNode): a pin at the owed version itself, which the index has not recorded, is no
// node there, as a version with no record of its blocks is, until an index pass records that
// version.
func lensReadNode(ctx context.Context, q store.Queryer, who model.Actor, kind, id, address string) (model.GraphNode, bool, error) {
	if kind == graphstore.KindArtifact {
		return documentAtAddress(ctx, q, who, id)
	}
	ref, parsed := text.ParseRef(address, text.Origins{})
	if !parsed || ref.Pin == 0 {
		return nodeOf(ctx, q, who, "", kind, id)
	}
	node, found, err := refs.Node(ctx, q, who, kind, id, true)
	if err != nil || found || !slices.Contains(pinnedKinds, kind) {
		return node, found, err
	}
	var removed model.GraphNode
	if kind == refs.BlockNodeKind {
		documentKey, _, _ := strings.Cut(id, "#")
		document, held, readErr := documentAtAddress(ctx, q, who, documentKey)
		if readErr != nil || !held {
			return model.GraphNode{}, false, readErr
		}
		removed, err = pinnedBlockNode(ctx, q, who, document, node, false, id, ref)
	} else {
		item, held, readErr := refs.Node(ctx, q, who, ref.Item, ref.ID, true)
		if readErr != nil || !held {
			return model.GraphNode{}, false, readErr
		}
		removed, err = pinnedItemBlockNode(ctx, q, who, item, node, false, id, ref)
	}
	var refusal *apiError
	if errors.As(err, &refusal) && refusal.code.V1Status() == http.StatusNotFound {
		return model.GraphNode{}, false, nil
	}
	return removed, err == nil, err
}

// parentAddress is the address of parent, null where there is none or it has none.
func parentAddress(parent *model.NodeParent) *string {
	if parent == nil {
		return nil
	}
	return addressOrNull(parent.Ref)
}

// addressOrNull is address, null where it is empty: a node with no address, an issue-less
// message's.
func addressOrNull(address string) *string {
	if address == "" {
		return nil
	}
	return &address
}

// listLenses is GET /api/v1/lenses?on=<address>: the lens read of one node (readLenses), as the
// caller may see it. A query naming no node is 400 INVALID_QUERY.
func (s *server) listLenses(w http.ResponseWriter, r *http.Request) {
	s.answerLenses(w, r, strings.TrimSpace(r.URL.Query().Get("on")), false,
		"on is required: the dispatch:// address of the node whose lenses are read")
}

// listLensesV2 is GET /api/v2/lenses: the node read of on, the read v1 answers, or the whole-chain
// read of the lens chain names (readLenses), from the decoded query alone. The query names exactly
// one of the two: both, or neither, is 400 INVALID_QUERY.
func (s *server) listLensesV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[lensesV2Query](r)
	on, chain := strings.TrimSpace(query.On), strings.TrimSpace(query.Chain)
	address := cmp.Or(on, chain)
	if on != "" && chain != "" {
		address = ""
	}
	s.answerLenses(w, r, address, chain != "", "name exactly one of on (a node's address) and chain (a lens's address)")
}

// answerLenses is either version's lens read of address for the caller (readLenses), of the whole
// chain where wholeChain says so, held to what the caller sees (readsHeldToCaller), a lens's author
// included (authorsSeenBy). The caller is read first, so a credential that does not read is refused
// before the query is; then an empty address, which each route passes where its query names no one
// read, is 400 INVALID_QUERY in the route's own words, missing.
func (s *server) answerLenses(w http.ResponseWriter, r *http.Request, address string, wholeChain bool, missing string) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if address == "" {
		writeError(w, r, apicode.InvalidQuery, missing)
		return
	}
	r, sees, held := s.readsHeldToCaller(w, r)
	if !held {
		return
	}
	answer, err := readLenses(r.Context(), s.deps.Store.Pool, actor.Recorded(), address, wholeChain)
	if err == nil && sees != nil {
		err = answer.authorsSeenBy(r.Context(), s.deps.Store.Pool, *sees)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The lenses' texts are registered once the read is whole, and their trees are filled before
	// the answer is written; what the table did not hold is stored on a goroutine of its own,
	// beside the rest of the request (displayTreeReader).
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	answer.shape(reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}
