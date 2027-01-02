package graph

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const lensChainDepth = 50

const lensReadBatch = lensChainDepth + 1

var lensStandsOnKinds = append([]string{
	graphstore.KindIssue, graphstore.KindArtifact, refs.BlockNodeKind, refs.ResultNodeKind,
	string(refs.ItemAsk), refs.ItemAsk.BlockKind(), string(refs.ItemComment), refs.ItemComment.BlockKind(),
	string(refs.ItemMessage), refs.ItemMessage.BlockKind(),
}, refs.StandingKinds()...)

type lensesQuery struct {
	On string `query:"on"`
}

type lensesV2Query struct {
	lensesQuery
	Chain string `query:"chain"`
}

type lensReadKind struct {
	ID        string                   `json:"id"`
	Words     string                   `json:"words"`
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
}

type lensFindingRead struct {
	Address    string                   `json:"address"`
	Text       string                   `json:"text"`
	TextTree   displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Rank       int64                    `json:"rank"`
	State      string                   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string                   `json:"visibility" enum:"project,author"`
}

type riskRead struct {
	Address            string `json:"address"`
	graphkit.RiskTexts `dispatch:"private"`
	PreventedBy        []string `json:"prevented_by"`
	State              string   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility         string   `json:"visibility" enum:"project,author"`
}

type lensRead struct {
	Address     string                    `json:"address"`
	Kind        *lensReadKind             `json:"kind"`
	On          *string                   `json:"on"`
	Author      *graphkit.ReasoningAuthor `json:"author"`
	CreatedAt   time.Time                 `json:"created_at"`
	Verdict     *string                   `json:"verdict"`
	VerdictTree displaymodel.DisplayTree  `json:"verdict_tree,omitempty"`
	State       string                    `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility  string                    `json:"visibility" enum:"project,author"`
	TriggeredBy []string                  `json:"triggered_by"`
	Triggered   []string                  `json:"triggered"`
	Findings    []lensFindingRead         `json:"findings"`
	Risks       []riskRead                `json:"risks"`
}

type lensChain struct {
	Lenses    []lensRead `json:"lenses"`
	StoppedAt *string    `json:"stopped_at"`
}

const lensNodeText = "any node the caller may see of a kind a lens stands on - an issue, a document or a block of one, an ask, a comment or a message or a block of one, a recorded result, a lens, a finding, a risk or a constraint - of an issue or of none; a block no current version of its document, or no current revision of its ask or comment, holds is read at the version or the revision its #b-<id>@v<N> address pins, and a retired document's address reads the document itself; an address that names no node, a node of any other kind (a person, a session, a role or a page among them, whatever the store holds of it), a node nobody holds and a node the caller may not see are one 404 NOT_FOUND, in the same words but the address"

func lensAnswerText(references string) string {
	return "Answers {on, lens, lenses, chains}: on the node read (address, kind, state, visibility), its address the one a lens on it names it by; lens the node itself, whole, where it is a lens, so either end of a trigger reads the other, else null; lenses the lenses whose part_of tuple points at the node, in the order they were invoked (the seq of each one's first part_of tuple, asserted or since retracted, so neither a later write of a lens's row nor a move of the lens to another parent, which appends a later part_of, moves it); and chains. Each lens is {address, kind {id, words}, on, author, created_at, verdict, state, visibility, triggered_by, triggered, findings, risks}: address its dispatch://lens/<uuid>, kind the lens_kind its has_kind tuple names with that kind's words, on the address of the node it stands on (a block a version removed, a retired document and a block of one at the version of the document that last held it, dispatch://KEY/artifact/<slug>#b-<id>@v<N> or dispatch://KEY/artifact/<slug>@v<N>, and a block of a comment or a part of an ask a revision removed at the revision of its item that last held it, dispatch://KEY/comment/<uuid>#b-<id>@v<N> or dispatch://KEY/ask/<uuid>#b-<id>@v<N>: for the lens such a node is history, so the lens stays live and its on is never null; that address is the parent GET " + references + " answers for the lens, with N as its parent_version, and ?on= that address lists the lens), author the person or session its authored_by tuple names (the session the body named on the shared bearer, null where the write named only a workload), triggered_by the lenses its triggered_by tuples point at and triggered the lenses whose triggered_by tuples point at it, each by address in the order written, since the store holds triggered_by as many-valued; findings in rank order, each {address, text, rank, state, visibility}, rank the seq of its part_of tuple, a sparse key; risks in the order of their part_of tuples, each {address, heading, early_warning, prevention, prevented_by, state, visibility}, prevented_by the address of each check that prevents it, [] where none does. A caller that sent Dispatch-Trees: 1 is also given verdict_tree on each lens, words_tree in its kind, text_tree on each finding, and heading_tree, early_warning_tree and prevention_tree on each risk: each text as the tree a reader is shown. A chain is {lenses, stopped_at}: the lenses joined to one another by triggered_by tuples the caller may see, walked both ways, breadth first, with a visited set so a lens is in one chain at most, and listed whole in the order they were invoked. A lens is triggered only by a lens invoked before it, so no triggered_by closes a cycle. A chain starts only at a lens the read answers in its own right (the node itself where it is a lens, then each lens on the node, in that order) that holds no triggered_by tuple the caller may see to another of those lenses, and the chains come in the order they started; the one of those lenses invoked first in each chain holds no such tuple, so each of those lenses starts a chain or stands in one, but those past a cut. A chain lists at most " + strconv.Itoa(lensChainDepth) + " lenses: past them stopped_at names the first lens it reached and did not list; a chain of exactly " + strconv.Itoa(lensChainDepth) + " has stopped_at null. The lenses past that cut start no chain of their own: a walk that reaches a lens an earlier chain's walk visited answers no chain, and no lens but one a chain starts at begins a walk, so the read of a chain of " + strconv.Itoa(lensChainDepth+10) + " lenses on the node answers " + strconv.Itoa(lensChainDepth) + " of them in all, across every chain, and names the one invoked after them. A chain holds two lenses or more. A lens, a finding or a risk the caller may not see is in no list, no chain and no count, and no chain passes through a lens the caller may not see, so a lens reached only through one is in none of that caller's."
}

type nodeLenses struct {
	On     graphkit.ReasoningEnd `json:"on"`
	Lens   *lensRead             `json:"lens"`
	Lenses []lensRead            `json:"lenses"`
	Chains []lensChain           `json:"chains"`
}

func (answer *nodeLenses) shape(reader *texttrees.Reader) {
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

func (lens *lensRead) shape(reader *texttrees.Reader) {
	reader.TextOf(&lens.VerdictTree, lens.Verdict)
	if lens.Kind != nil {
		reader.Text(&lens.Kind.WordsTree, lens.Kind.Words)
	}
	for index := range lens.Findings {
		reader.Text(&lens.Findings[index].TextTree, lens.Findings[index].Text)
	}
	for index := range lens.Risks {
		lens.Risks[index].Shape(reader)
	}
}

func lensRowsStatement(source, narrow, order, gone, viewer string) string {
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
		where linked.asserted and far.state <> ` + gone + ` and ` + refs.VisibleKindRow(graphstore.KindLens, "far", viewer) + `
	) triggers on true
	left join lateral (
		select array_agg(linked.from_id order by linked.seq) as ids
		from (
			` + graphstore.CurrentTupleRead(`t.from_id`, `t.from_id, t.seq, t.asserted`,
		`t.to_kind = `+lens+` and t.to_id = held.id and t.kind = '`+graphstore.TupleTriggeredBy+`'
				and t.from_kind = `+lens+` and t.to_kind <> '`+graphstore.KindValue+`'`) + `
		) linked
		join graph_nodes far on far.kind = ` + lens + ` and far.id = linked.from_id
		where linked.asserted and far.state <> ` + gone + ` and ` + refs.VisibleKindRow(graphstore.KindLens, "far", viewer) + `
	) triggered on true
	where ` + narrow + ` and held.state <> ` + gone + ` and ` + refs.VisibleKindRow(graphstore.KindLens, "held", viewer) + order
}

var lensesOnNodeQuery = lensRowsStatement(`(
		`+graphstore.CurrentTupleRead(`t.from_id`, `t.from_id, t.to_kind, t.to_id, t.asserted`,
	`t.to_kind = any($1) and t.to_id = any($2) and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+graphstore.KindLens+`' and t.to_kind <> '`+graphstore.KindValue+`'`)+`
	) placed
	join graph_nodes held on held.kind = '`+graphstore.KindLens+`' and held.id = placed.from_id`,
	`placed.asserted`, `
	order by invoked_seq`, "$3", "$4")

var lensesByIDQuery = lensRowsStatement(`graph_nodes held
	left join lateral (
		`+refs.CurrentFarEndSQL(`'`+graphstore.KindLens+`'`, `held.id`, graphstore.TuplePartOf)+`
	) placed on true`,
	`held.kind = '`+graphstore.KindLens+`' and held.id = any($1)`, ``, "$2", "$3")

var lensChainQuery = `
	with recursive lens_chain (id) as (
		select held.id
		from graph_nodes held
		where held.kind = '` + graphstore.KindLens + `' and held.id = $1 and held.state <> $2
			and ` + refs.VisibleKindRow(graphstore.KindLens, "held", "$3") + `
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
		where far.state <> $2 and ` + refs.VisibleKindRow(graphstore.KindLens, "far", "$3") + `
	)
	select id from lens_chain`

var (
	lensFindingsQuery = findingsStatement(`t.to_id`)
	findingsByIDQuery = findingsStatement(`t.from_id`)
	lensRisksQuery    = risksStatement(`t.to_id`)
	risksByIDQuery    = risksStatement(`t.from_id`)
)

func findingsStatement(narrow string) string {
	return `
	select placed.to_id, held.id, placed.seq, ` + refs.StandingTextSQL("held", "$3") + `,
	       ` + refs.StoredRowOf("held") + `
	from (
		` + graphstore.CurrentTupleRead(`t.to_id, t.from_id`, `t.to_id, t.from_id, t.seq, t.asserted`,
		`t.to_kind = '`+graphstore.KindLens+`' and `+narrow+` = any($1) and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+refs.BlockNodeKind+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes held on held.kind = '` + refs.BlockNodeKind + `' and held.id = placed.from_id
	where placed.asserted and ` + graphstore.FindingIDSQL("held.id") + ` and held.state <> $2
		and ` + refs.VisibleKindRow(graphstore.KindLensBlock, "held", "$3") + `
	order by placed.to_id, placed.seq`
}

func risksStatement(narrow string) string {
	return `
	select placed.to_id, held.id,
	       coalesce(held.attributes->>'` + graphstore.AttributeHeading + `', ''),
	       coalesce(held.attributes->>'` + graphstore.AttributeEarlyWarning + `', ''),
	       coalesce(held.attributes->>'` + graphstore.AttributePrevention + `', ''),
	       ` + refs.StoredRowOf("held") + `,
	       coalesce(checks.ids, '{}')
	from (
		` + graphstore.CurrentTupleRead(`t.to_id, t.from_id`, `t.to_id, t.from_id, t.seq, t.asserted`,
		`t.to_kind = '`+graphstore.KindLens+`' and `+narrow+` = any($1) and t.kind = '`+graphstore.TuplePartOf+`'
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
	where placed.asserted and held.state <> $2 and ` + refs.VisibleKindRow(graphstore.KindRisk, "held", "$3") + `
	order by placed.to_id, placed.seq`
}

type lensRow struct {
	id          string
	read        lensRead
	invoked     *int64
	placed      bool
	parent      graphkit.StoredEnd
	triggeredBy []string
	linked      []string
}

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

func lensAddresses(ids []string) []string {
	addresses := make([]string, len(ids))
	for index, id := range ids {
		addresses[index] = graphkit.LensAddress(id)
	}
	return addresses
}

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
		row.read.Address = graphkit.LensAddress(row.id)
		row.read.CreatedAt = row.read.CreatedAt.UTC()
		if parentKind != nil && parentID != nil {
			row.placed = true
			row.parent.Kind, row.parent.Id = refs.MovedPostTarget(*parentKind, *parentID)
		}
		if kindID != nil && kindWords != nil {
			row.read.Kind = &lensReadKind{ID: *kindID, Words: *kindWords}
		}
		if authorKind != nil && authorID != nil {
			row.read.Author = &graphkit.ReasoningAuthor{Kind: *authorKind, ID: *authorID}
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

type lensWalk struct {
	ctx    context.Context
	q      store.Queryer
	viewer any
	rows   map[string]*lensRow

	wholeChain bool
}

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
	loaded, err := scanLensRows(w.q.Query(w.ctx, lensesByIDQuery, missing, graphstore.StateGone, w.viewer))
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

func (w *lensWalk) loadChain(seed string) error {
	rows, err := w.q.Query(w.ctx, lensChainQuery, seed, graphstore.StateGone, w.viewer)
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

type walkedChain struct {
	ids       []string
	stoppedAt *string
}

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

func (w *lensWalk) chainFrom(seed string, visited map[string]bool) (chain walkedChain, past bool, err error) {
	queued := map[string]bool{seed: true}
	for level := []string{seed}; len(level) > 0; {
		var next []string
		for index, id := range level {
			if _, asked := w.rows[id]; !asked {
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

func lensChildren(ctx context.Context, q store.Queryer, viewer any, ids []string) (map[string][]lensFindingRead, map[string][]riskRead, map[string][]string, error) {
	findings, risks, checks := map[string][]lensFindingRead{}, map[string][]riskRead{}, map[string][]string{}
	for batch := range slices.Chunk(ids, lensReadBatch) {
		if err := lensChildrenBatch(ctx, q, viewer, batch, findings, risks, checks); err != nil {
			return nil, nil, nil, err
		}
	}
	return findings, risks, checks, nil
}

func lensChildrenBatch(ctx context.Context, q store.Queryer, viewer any, ids []string,
	findings map[string][]lensFindingRead, risks map[string][]riskRead, checks map[string][]string) error {
	rows, err := q.Query(ctx, lensFindingsQuery, ids, graphstore.StateGone, viewer)
	if err := scanFindings(rows, err, func(lens, _ string, finding lensFindingRead) {
		findings[lens] = append(findings[lens], finding)
	}); err != nil {
		return err
	}
	rows, err = q.Query(ctx, lensRisksQuery, ids, graphstore.StateGone, viewer)
	return scanRisks(rows, err, func(lens, _ string, risk riskRead, prevented []string) {
		checks[risk.Address] = prevented
		risks[lens] = append(risks[lens], risk)
	})
}

func scanFindings(rows pgx.Rows, err error, each func(lens, id string, finding lensFindingRead)) error {
	if err != nil {
		return fmt.Errorf("read the findings of lenses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var lens, id string
		var finding lensFindingRead
		if err := rows.Scan(&lens, &id, &finding.Rank, &finding.Text, &finding.State, &finding.Visibility); err != nil {
			return fmt.Errorf("scan a finding of a lens: %w", err)
		}
		_, blockID, _ := graphstore.ParseFindingID(id)
		finding.Address = refs.BlockRef(graphkit.LensAddress(lens), blockID)
		each(lens, id, finding)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the findings of lenses: %w", err)
	}
	return nil
}

func scanRisks(rows pgx.Rows, err error, each func(lens, id string, risk riskRead, prevented []string)) error {
	if err != nil {
		return fmt.Errorf("read the risks of lenses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var lens, id string
		var risk riskRead
		var prevented []string
		if err := rows.Scan(&lens, &id, &risk.Heading, &risk.EarlyWarning, &risk.Prevention, &risk.State, &risk.Visibility, &prevented); err != nil {
			return fmt.Errorf("scan a risk of a lens: %w", err)
		}
		risk.Address = "dispatch://" + graphstore.KindRisk + "/" + id
		each(lens, id, risk, prevented)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the risks of lenses: %w", err)
	}
	return nil
}

// LensesOn is the id of each lens that stands on the node at address, of those that who sees, and the
// address that the node names itself by.
func LensesOn(ctx context.Context, q store.Queryer, who model.Actor, address string) (ids []string, named string, err error) {
	node, on, err := nodeLensesStandOn(ctx, q, who, address, apicode.NodeNotFound)
	if err != nil {
		return nil, "", err
	}
	kinds, standing := refs.EndsAt(on.Kind, on.Id)
	placed, err := scanLensRows(q.Query(ctx, lensesOnNodeQuery, kinds, standing, graphstore.StateGone, refs.VisibilityArg(who)))
	if err != nil {
		return nil, "", err
	}
	ids = make([]string, len(placed))
	for index, lens := range placed {
		ids[index] = lens.id
	}
	return ids, node.Ref, nil
}

func nodeLensesStandOn(ctx context.Context, q store.Queryer, who model.Actor, address string, missing apicode.Code) (model.GraphNode, graphkit.StoredEnd, error) {
	notFound := core.Errorf(missing, "no node %q", address)
	kind, id, ok := graphkit.DecodeNodeAddress(address)
	if !ok || !slices.Contains(lensStandsOnKinds, kind) {
		return model.GraphNode{}, graphkit.StoredEnd{}, notFound
	}
	node, found, err := lensReadNode(ctx, q, who, kind, id, address)
	if err == nil && !found {
		err = notFound
	}
	if err != nil {
		return model.GraphNode{}, graphkit.StoredEnd{}, err
	}
	return node, graphkit.FarEndOf(node, address), nil
}

func readLenses(ctx context.Context, q store.Queryer, who model.Actor, address string, wholeChain bool) (nodeLenses, error) {
	ctx = refs.WithResultNodes(ctx)
	notFound := core.Errorf(apicode.NotFound, "no node %q", address)
	if kind, _, _ := graphkit.DecodeNodeAddress(address); wholeChain && kind != graphstore.KindLens {
		return nodeLenses{}, notFound
	}
	node, on, err := nodeLensesStandOn(ctx, q, who, address, apicode.NotFound)
	if err != nil {
		return nodeLenses{}, err
	}
	named := node.Ref
	if slices.Contains(pinnedKinds, on.Kind) {
		pinned, err := refs.PinnedParent(ctx, q, on.Kind, on.Id)
		if err != nil {
			return nodeLenses{}, err
		}
		if pinned != nil {
			named = pinned.Ref
		}
	}
	walk := lensWalk{ctx: ctx, q: q, viewer: refs.VisibilityArg(who), rows: map[string]*lensRow{}, wholeChain: wholeChain}
	var placed []lensRow
	if !wholeChain {
		kinds, ids := refs.EndsAt(on.Kind, on.Id)
		placed, err = scanLensRows(q.Query(ctx, lensesOnNodeQuery, kinds, ids, graphstore.StateGone, walk.viewer))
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
	findings, risks, checks, err := lensChildren(ctx, q, walk.viewer, answered)
	if err != nil {
		return nodeLenses{}, err
	}
	onAHeldLens := func(row *lensRow) *lensRow {
		if row.parent.Kind != graphstore.KindLens {
			return nil
		}
		return walk.rows[row.parent.Id]
	}
	var targets []refs.Target
	for _, id := range answered {
		if row := walk.rows[id]; row.placed && row.parent != on && !(isLens && id == node.ID) && onAHeldLens(row) == nil {
			targets = append(targets, refs.Target{Kind: graphstore.KindLens, ID: id})
		}
	}
	resolved, err := resolvedNodes(ctx, q, who, append(targets, checkTargets(checks)...))
	if err != nil {
		return nodeLenses{}, err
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
			risk.PreventedBy = preventedBy(checks[risk.Address], resolved)
			lens.Risks = append(lens.Risks, risk)
		}
		return lens
	}
	answer := nodeLenses{On: graphkit.EndOf(node), Lenses: make([]lensRead, len(placed)), Chains: make([]lensChain, len(chains))}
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

func checkTargets(checks map[string][]string) []refs.Target {
	var targets []refs.Target
	for _, ids := range checks {
		for _, id := range ids {
			targets = append(targets, refs.Target{Kind: refs.BlockNodeKind, ID: id})
		}
	}
	return targets
}

func resolvedNodes(ctx context.Context, q store.Queryer, who model.Actor, targets []refs.Target) (map[refs.Target]model.GraphNode, error) {
	resolved := make(map[refs.Target]model.GraphNode, len(targets))
	for batch := range slices.Chunk(targets, lensReadBatch) {
		held, err := refs.Nodes(ctx, q, who, batch)
		if err != nil {
			return nil, err
		}
		maps.Copy(resolved, held)
	}
	return resolved, nil
}

func preventedBy(checks []string, resolved map[refs.Target]model.GraphNode) []string {
	addresses := []string{}
	for _, check := range checks {
		if node := resolved[refs.Target{Kind: refs.BlockNodeKind, ID: check}]; node.Ref != "" {
			addresses = append(addresses, node.Ref)
		}
	}
	return addresses
}

var pinnedKinds = refs.PinnedKinds()

func lensReadNode(ctx context.Context, q store.Queryer, who model.Actor, kind, id, address string) (model.GraphNode, bool, error) {
	if kind == graphstore.KindArtifact {
		return graphkit.DocumentAtAddress(ctx, q, who, id)
	}
	ref, parsed := text.ParseRef(address, text.Origins{})
	if !parsed || ref.Pin == 0 {
		return graphkit.NodeOf(ctx, q, who, "", kind, id)
	}
	node, found, err := refs.Node(ctx, q, who, kind, id, true)
	if err != nil || found || !slices.Contains(pinnedKinds, kind) {
		return node, found, err
	}
	var removed model.GraphNode
	if kind == refs.BlockNodeKind {
		documentKey, _, _ := strings.Cut(id, "#")
		document, held, readErr := graphkit.DocumentAtAddress(ctx, q, who, documentKey)
		if readErr != nil || !held {
			return model.GraphNode{}, false, readErr
		}
		removed, err = graphkit.PinnedBlockNode(ctx, q, who, document, node, false, id, ref)
	} else {
		item, held, readErr := refs.Node(ctx, q, who, ref.Item, ref.ID, true)
		if readErr != nil || !held {
			return model.GraphNode{}, false, readErr
		}
		removed, err = pinnedItemBlockNode(ctx, q, who, item, node, false, id, ref)
	}
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code.V1Status() == http.StatusNotFound {
		return model.GraphNode{}, false, nil
	}
	return removed, err == nil, err
}

func parentAddress(parent *model.NodeParent) *string {
	if parent == nil {
		return nil
	}
	return addressOrNull(parent.Ref)
}

func addressOrNull(address string) *string {
	if address == "" {
		return nil
	}
	return &address
}

func (s *Server) listLenses(w http.ResponseWriter, r *http.Request) {
	s.answerLenses(w, r, strings.TrimSpace(r.URL.Query().Get("on")), false,
		"on is required: the dispatch:// address of the node whose lenses are read")
}

func (s *Server) listLensesV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[lensesV2Query](r)
	on, chain := strings.TrimSpace(query.On), strings.TrimSpace(query.Chain)
	address := cmp.Or(on, chain)
	if on != "" && chain != "" {
		address = ""
	}
	s.answerLenses(w, r, address, chain != "", "name exactly one of on (a node's address) and chain (a lens's address)")
}

func (s *Server) answerLenses(w http.ResponseWriter, r *http.Request, address string, wholeChain bool, missing string) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if address == "" {
		core.WriteError(w, r, apicode.InvalidQuery, missing)
		return
	}
	who, err := s.GraphReader(r.Context(), actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := readLenses(r.Context(), s.Deps.Store.Pool, who, address, wholeChain)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	answer.shape(reader)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, answer)
}
