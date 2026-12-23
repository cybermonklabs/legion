package api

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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
	Address string `json:"address"`
	riskTexts
	PreventedBy []string `json:"prevented_by"`
	State       string   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility  string   `json:"visibility" enum:"project,author"`
}

type riskTexts struct {
	Heading          string                   `json:"heading"`
	HeadingTree      displaymodel.DisplayTree `json:"heading_tree,omitempty"`
	EarlyWarning     string                   `json:"early_warning"`
	EarlyWarningTree displaymodel.DisplayTree `json:"early_warning_tree,omitempty"`
	Prevention       string                   `json:"prevention"`
	PreventionTree   displaymodel.DisplayTree `json:"prevention_tree,omitempty"`
}

func (risk *riskTexts) texts(visit textVisit) {
	visitTreeText(visit, &risk.HeadingTree, risk.Heading)
	visitTreeText(visit, &risk.EarlyWarningTree, risk.EarlyWarning)
	visitTreeText(visit, &risk.PreventionTree, risk.Prevention)
}

func (risk *riskTexts) shape(reader *displayTreeReader) {
	risk.texts(reader.text)
}

type lensRead struct {
	Address     string                   `json:"address"`
	Kind        *lensReadKind            `json:"kind"`
	On          *string                  `json:"on"`
	Author      *reasoningAuthor         `json:"author"`
	CreatedAt   time.Time                `json:"created_at"`
	Verdict     *string                  `json:"verdict"`
	VerdictTree displaymodel.DisplayTree `json:"verdict_tree,omitempty"`
	State       string                   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility  string                   `json:"visibility" enum:"project,author"`
	TriggeredBy []string                 `json:"triggered_by"`
	Triggered   []string                 `json:"triggered"`
	Findings    []lensFindingRead        `json:"findings"`
	Risks       []riskRead               `json:"risks"`
}

type lensChain struct {
	Lenses    []lensRead `json:"lenses"`
	StoppedAt *string    `json:"stopped_at"`
}

type nodeLenses struct {
	On     reasoningEnd `json:"on"`
	Lens   *lensRead    `json:"lens"`
	Lenses []lensRead   `json:"lenses"`
	Chains []lensChain  `json:"chains"`
}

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
	`t.to_kind = $1 and t.to_id = $2 and t.kind = '`+graphstore.TuplePartOf+`'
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

var lensFindingsQuery = `
	select placed.to_id, held.id, placed.seq, ` + refs.StandingTextSQL("held", "$3") + `,
	       ` + refs.StoredRowOf("held") + `
	from (
		` + graphstore.CurrentTupleRead(`t.to_id, t.from_id`, `t.to_id, t.from_id, t.seq, t.asserted`,
	`t.to_kind = '`+graphstore.KindLens+`' and t.to_id = any($1) and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+refs.BlockNodeKind+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes held on held.kind = '` + refs.BlockNodeKind + `' and held.id = placed.from_id
	where placed.asserted and ` + graphstore.FindingIDSQL("held.id") + ` and held.state <> $2
		and ` + refs.VisibleKindRow(graphstore.KindLensBlock, "held", "$3") + `
	order by placed.to_id, placed.seq`

var lensRisksQuery = `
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
	where placed.asserted and held.state <> $2 and ` + refs.VisibleKindRow(graphstore.KindRisk, "held", "$3") + `
	order by placed.to_id, placed.seq`

type lensRow struct {
	id          string
	read        lensRead
	invoked     *int64
	placed      bool
	parent      storedEnd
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
		addresses[index] = lensAddress(id)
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
	rows, err = q.Query(ctx, lensRisksQuery, ids, graphstore.StateGone, viewer)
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

// readLenses is the lens read of the node address names, for who, whose credential reads the
// projects viewer names (nodeLenses). The node is decoded as the /nodes/{id} routes decode theirs
// (decodeNodeAddress: a dispatch:// address by text.ParseRef and refs.TargetOf, or a store address)
// and read through the registry with who's visibility (lensReadNode, through refs.Node), so an
// address that decodes to nothing, a node of a kind no lens stands on (lensStandsOnKinds), a node
// nobody holds or a node whose visibility, project or file refuses the viewer all answer one
// 404 NOT_FOUND, in the same words but the address. A kind no lens stands on is refused before
// any node is read, so that answer is the same whatever the store holds.
//
// Holding the node read to viewer holds the whole answer to it: every lens the answer holds
// stands under the issue of that node, since a lens is invoked on a node under the issue its
// route names (FindNodeUnderIssue) and triggered only by a lens of that issue
// (findEndUnderIssue), so every lens of a chain is too; a finding and a risk stand under their
// lens; and a risk's checks are of its own project (graphstore.TuplePreventedBy).
func readLenses(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, address string, wholeChain bool) (nodeLenses, error) {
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
	if !found || unreadProject(viewer, node.Project) {
		return nodeLenses{}, notFound
	}
	hidden, err := unreadReferenceFile(ctx, q, viewer, referenceFileSource(node))
	if err != nil {
		return nodeLenses{}, err
	}
	if hidden {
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
	var placed []lensRow
	if !wholeChain {
		placed, err = scanLensRows(q.Query(ctx, lensesOnNodeQuery, on.kind, on.id, graphstore.StateGone, walk.viewer))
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

var pinnedKinds = refs.PinnedKinds()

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

func (s *server) listLenses(w http.ResponseWriter, r *http.Request) {
	s.answerLenses(w, r, strings.TrimSpace(r.URL.Query().Get("on")), false,
		"on is required: the dispatch:// address of the node whose lenses are read")
}

func (s *server) listLensesV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[lensesV2Query](r)
	on, chain := strings.TrimSpace(query.On), strings.TrimSpace(query.Chain)
	address := cmp.Or(on, chain)
	if on != "" && chain != "" {
		address = ""
	}
	s.answerLenses(w, r, address, chain != "", "name exactly one of on (a node's address) and chain (a lens's address)")
}

// names no one read, is 400 INVALID_QUERY in the route's own words, missing. The projects the
// caller reads are read once for the request, whatever the address names (withRequestViewer,
// requestViewer), so whether that read runs says nothing of whether the node exists.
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
	r = requestWithViewer(r, actor)
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := readLenses(r.Context(), s.deps.Store.Pool, actor.Recorded(), viewer, address, wholeChain)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	answer.shape(reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, answer)
}
