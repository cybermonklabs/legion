package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type decisionEntry struct {
	Node     decisionEntryNode      `json:"node"`
	Ref      string                 `json:"ref"`
	Document *decisionEntryDocument `json:"document"`
	Kind     string                 `json:"kind"`
	State    string                 `json:"state,omitempty" enum:"live,gone,proposed,settled,overtaken"`

	Text       string                   `json:"text"`
	TextTree   displaymodel.DisplayTree `json:"text_tree,omitempty"`
	TextSHA256 string                   `json:"text_sha256"`

	Question      *string                             `json:"question"`
	Options       []displaymodel.AskOptionRead        `json:"options"`
	Urgency       *string                             `json:"urgency" closedset:"urgency"`
	Multiple      *bool                               `json:"multiple"`
	AnswerState   *string                             `json:"answer_state" closedset:"ask_state"`
	Answer        *string                             `json:"answer"`
	AnswerTree    displaymodel.DisplayTree            `json:"answer_tree,omitempty"`
	Selected      []string                            `json:"selected"`
	SelectedTrees []displaymodel.DisplayTree          `json:"selected_trees,omitempty"`
	AnsweredBy    *string                             `json:"answered_by"`
	AnsweredAt    *time.Time                          `json:"answered_at"`
	Resolution    *displaymodel.AskResolutionWithTree `json:"resolution"`
	Declined      bool                                `json:"declined"`
	DeclinedNote  *string                             `json:"declined_note"`

	Uncertainty       *string          `json:"uncertainty"`
	UncertaintyReason *string          `json:"uncertainty_reason"`
	DecidedBy         *decisionDecider `json:"decided_by"`
	KeptBy            *string          `json:"kept_by"`
	KeptTextSum       *string          `json:"kept_text_sum"`

	Replaced       bool                        `json:"replaced"`
	Kept           *model.DecisionKeep         `json:"kept"`
	WaitingReview  bool                        `json:"waiting_review"`
	ChangedVersion int                         `json:"changed_version"`
	ChangedAt      *time.Time                  `json:"changed_at"`
	Shaped         []displaymodel.DecisionLink `json:"shaped"`
	FromAsk        []string                    `json:"from_ask"`
	Readings       []decisionReading           `json:"readings"`
	model.NamedDocument

	openedAt time.Time
	made     entryMade
}

type entryMade struct {
	visibility   string
	by           *model.Actor
	at           *time.Time
	document     *string
	documentName string
	excerpt      *string
}

type decisionEntryNode struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type decisionDecider struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
}

type decisionEntryDocument struct {
	ArtifactID string `json:"artifact_id"`
	Ref        string `json:"ref"`
	BlockID    string `json:"block_id"`
	Block      string `json:"block"`
}

type decisionReading struct {
	Node       decisionEntryNode        `json:"node"`
	State      string                   `json:"state,omitempty" enum:"live,gone,proposed,settled,overtaken"`
	ArtifactID *string                  `json:"artifact_id"`
	BlockID    string                   `json:"block_id"`
	Text       *string                  `json:"text"`
	TextTree   displaymodel.DisplayTree `json:"text_tree,omitempty"`
	AuthoredBy *decisionEntryNode       `json:"authored_by"`
}

var entryFactKinds = []string{
	graphstore.TupleAnswerState, graphstore.TupleAnswer, graphstore.TupleSelected, graphstore.TupleAnsweredAt,
	graphstore.TupleResolution, graphstore.TupleAnsweredBy, graphstore.TupleDecidedBy,
	refs.ValueUncertainty, refs.ValueUncertaintyReason,
}

var decisionEntriesOnSpec = `
	where exists (
		select 1 from (` + graphstore.CurrentTupleRead(
	`t.to_kind, t.to_id`, `t.asserted`,
	`t.from_kind = m.kind and t.from_id = m.id and t.kind = '`+graphstore.TupleShaped+`'
				and t.to_kind = '`+refs.BlockNodeKind+`' and split_part(t.to_id, '#', 1) = $5`,
) + `) links where links.asserted
	)`

type memberColumns struct {
	node, ask, block []string
	asked            []askrows.Column
}

func entryMembers(made bool) memberColumns {
	if made {
		return memberColumns{node: []string{"state", "visibility"}}
	}
	return memberColumns{node: []string{"state"}}
}

func decisionMembersSQL(columns memberColumns) string {
	member := func(alias string, own ...string) string {
		selected := make([]string, 0, 2+len(columns.node)+len(own))
		for _, column := range append([]string{"kind", "id"}, columns.node...) {
			selected = append(selected, alias+"."+column)
		}
		return strings.Join(append(selected, own...), ", ")
	}
	return `documents as (
			select a.id, a.ref_key,
			       not exists (select 1 from document_block_versions v where v.artifact_id = a.id and v.version is not null) as owed
			from artifacts a where a.issue_key = $1 and a.kind = 'doc'
			  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
		),
		decision_nodes as (
			select held.id, doc.id as document, doc.ref_key from documents doc
			cross join lateral (
				select d.node_address as id from document_blocks d
				where d.artifact_id = doc.id and d.type = '` + refs.DecisionSupertag + `' and d.node_kind = '` + refs.BlockNodeKind + `'
				union
				select part.from_id from (` + graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = 'artifact' and t.to_id = doc.ref_key and t.kind = '`+graphstore.TuplePartOf+`'`) + `) part
				where doc.owed and part.asserted and part.from_kind = '` + refs.BlockNodeKind + `'
				union
				select r.node_address from block_refs r
				where doc.owed and r.artifact_id = doc.id and r.node_kind = '` + refs.BlockNodeKind + `'
				offset 0
			) held
		),
		members as (
			select ` + member("node", columns.ask...) + ` from ` + askrows.Judged(append([]askrows.Column{askrows.ID, askrows.IssueKey, askrows.Kind}, columns.asked...)...) + ` q
			cross join lateral (
				select ` + member("g") + ` from graph_nodes g
				where g.kind = '` + graphstore.KindAsk + `' and g.id = q.id::text and g.state <> '` + graphstore.StateGone + `'
				  and ` + refs.VisibleRow("g", "$2") + `
				offset 0
			) node
			where q.issue_key = $1 and q.kind = 'question'
			union all
			select ` + member("node", columns.block...) + ` from decision_nodes n
			cross join lateral (
				select ` + member("g") + ` from graph_nodes g
				where g.kind = '` + refs.BlockNodeKind + `' and g.id = n.id and g.supertag = '` + refs.DecisionSupertag + `'
				  and g.state <> '` + graphstore.StateGone + `' and ` + refs.VisibleRow("g", "$2") + `
				offset 0
			) node
		)`
}

var chosenMembersSQL = `members as (
			select node.* from unnest($1::text[], $5::text[]) chosen (kind, id)
			cross join lateral (
				select g.kind, g.id, g.state, g.visibility from graph_nodes g
				where g.kind = chosen.kind and g.id = chosen.id
				offset 0
			) node
		)`

var decisionHolderJoin = `
		left join lateral (
			select a.* from artifacts a
			where m.kind = '` + graphstore.KindAsk + `' and a.id = q.block_artifact_id
			union all
			select a.* from artifacts a
			where m.kind = '` + refs.BlockNodeKind + `' and a.ref_key = split_part(m.id, '#', 1)
		) doc on true`

var decisionFirstJoin = refs.BlockFirstVersion("first", `case when m.kind = '`+refs.BlockNodeKind+`' then doc.id end`, `substr(m.id, length(doc.ref_key) + 2)`)

func decisionAskJoin(columns ...askrows.Column) string {
	return `left join ` + askrows.Judged(columns...) + ` q on m.kind = '` + graphstore.KindAsk + `' and q.id = case when m.kind = '` + graphstore.KindAsk + `' then m.id::uuid end`
}

var decisionPlacesSQL = `
		with ` + decisionMembersSQL(memberColumns{
	asked: []askrows.Column{askrows.CreatedAt},
	ask:   []string{"q.created_at", "null::uuid as document", "null::text as ref_key"},
	block: []string{"null::timestamptz", "n.document", "n.ref_key"},
}) + `
		select m.kind, m.id, m.created_at, ` + refs.BlockFirstColumns("first") + `
		from members m
		` + refs.BlockFirstVersion("first", "m.document", "substr(m.id, length(m.ref_key) + 2)")

func decisionEntriesSQL(members, scope string, made bool) string {
	madeColumns, madeJoin := "", ""
	askColumns := []askrows.Column{
		askrows.ID, askrows.Question, askrows.Options, askrows.Urgency, askrows.Multiple, askrows.CreatedAt, askrows.BlockID, askrows.BlockArtifactID,
	}
	if made {
		askColumns = append(askColumns, askrows.Author, askrows.Anchor, askrows.ArtifactID)
		madeColumns = `,
		       m.visibility, q.author, coalesce(` + store.CastableUUID(`q.anchor->>'artifact_id'`) + `, q.block_artifact_id, q.artifact_id)::text,
		       coalesce(doc.name, ''),
		       (select b.excerpt from document_blocks b where b.node_kind = m.kind and b.node_address = m.id), ` + refs.BlockFirstColumns("first")
		madeJoin = decisionFirstJoin
	}
	return `
		with ` + members + `
		select m.kind, m.id, m.state, q.question, q.options, q.urgency, q.multiple, q.created_at, coalesce(q.block_id, ''),
		       doc.id is not null, coalesce(doc.id::text, ''), coalesce(doc.ref_key, ''), coalesce(doc.slug, ''),
		       coalesce(doc.kind, ''), doc.issue_key, coalesce(doc.project_key, ''), doc.session_id, coalesce(doc.is_primary, false),
		       doc.id is not null and (
		         exists (select 1 from document_blocks b
		                 where m.kind = '` + graphstore.KindAsk + `' and b.artifact_id = doc.id and b.block_id = q.block_id and b.type = any($4::text[]) offset 0)
		         or exists (select 1 from document_blocks b
		                    where m.kind = '` + refs.BlockNodeKind + `' and b.node_kind = m.kind and b.node_address = m.id offset 0)
		         or not exists (select 1 from document_block_versions v
		                        where v.artifact_id = doc.id and v.version is not null offset 0)),
		       (select coalesce(json_agg(json_build_object('kind', f.kind, 'to_kind', f.to_kind, 'to_id', f.to_id)), '[]'::json)
		        from (` + graphstore.CurrentTupleRead(
		`t.kind, t.to_kind, case when t.to_kind = '`+graphstore.KindValue+`' then '' else t.to_id end`,
		`t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = m.kind and t.from_id = m.id and t.kind = any($3::text[])`) + `) f
		        where f.asserted),
		       (select coalesce(json_agg(json_build_object(
		                 'id', r.id, 'state', r.state, 'artifact_id', rd.artifact_id, 'block_id', rd.block_id,
		                 'text', (select x.text from document_block_history x
		                          where x.artifact_id = rd.artifact_id and x.block_id = rd.block_id
		                          order by x.version desc limit 1),
		                 'author_kind', author.to_kind, 'author_id', author.to_id) order by r.id), '[]'::json)
		        from (` + graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = m.kind and t.to_id = m.id and t.kind = '`+graphstore.TuplePartOf+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `) part
		        cross join lateral (
		        	select r.kind, r.id, r.state from graph_nodes r
		        	where r.kind = part.from_kind and r.id = part.from_id
		        	  and r.supertag = '` + refs.ReadingSupertag + `' and r.state <> '` + graphstore.StateGone + `'
		        	  and ` + refs.VisibleRow("r", "$2") + `
		        	offset 0
		        ) r
		        left join document_blocks rd on rd.node_kind = r.kind and rd.node_address = r.id
		        left join lateral (
		        	select held.to_kind, held.to_id from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`,
		`t.to_kind, t.to_id, t.seq, t.asserted`,
		`t.from_kind = r.kind and t.from_id = r.id and t.kind = '`+graphstore.TupleAuthoredBy+`'`) + `) held
		        	where held.asserted order by held.seq desc limit 1
		        ) author on true
		        where part.asserted
		          and not exists (select 1 from artifacts reading_document
		                          join artifact_deletions reading_deletion on reading_deletion.artifact_id = reading_document.id
		                          where reading_document.ref_key = split_part(r.id, '#', 1) and reading_deletion.deleted_at is not null)),
		       ` + refs.ScopeColumn("ask", "q.id", "$2") + madeColumns + `
		from members m
		` + decisionAskJoin(askColumns...) + decisionHolderJoin + `
		` + madeJoin + `
		` + scope + `
		order by m.kind, m.id`
}

func (s *Server) DecisionEntries(ctx context.Context, who model.Actor, key string, reader *texttrees.Reader) ([]decisionEntry, []displaymodel.Decision, error) {
	return s.decisionEntriesForSpec(ctx, who, key, reader, "")
}

func (s *Server) decisionEntriesForSpec(ctx context.Context, who model.Actor, key string, reader *texttrees.Reader, specRefKey string) ([]decisionEntry, []displaymodel.Decision, error) {
	var entries []decisionEntry
	var byNode map[decisionEntryNode]displaymodel.Decision
	if err := s.inDecisionsSnapshot(ctx, key, func(tx pgx.Tx) (err error) {
		entries, byNode, err = s.readDecisionEntries(ctx, tx, who, entriesRead{issue: key, specRefKey: specRefKey})
		return err
	}); err != nil {
		return nil, nil, err
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].before(entries[j]) })
	// kept for one release: compat-objects
	decisions := []displaymodel.Decision{}
	// kept for one release: compat-objects
	compatNodes := []decisionEntryNode{}
	// kept for one release: compat-objects
	for _, entry := range entries {
		if entry.Kind == "agent" || (entry.Kind == "person" && entry.AnswerState != nil && *entry.AnswerState == asks.StateAnswered) {
			decisions = append(decisions, compatDecision(entry, byNode[entry.Node]))
			compatNodes = append(compatNodes, entry.Node)
		}
	}
	called, err := s.shapeDecisionEntries(ctx, key, entries, reader)
	if err != nil {
		return nil, nil, err
	}
	// kept for one release: compat-objects
	for index := range decisions {
		core.RegisterBlockTree(reader, pmdoc.DisplayLatest, &decisions[index].TextTree, decisions[index].Text, called[compatNodes[index]])
	}
	return entries, decisions, nil
}

type entriesRead struct {
	issue, specRefKey string
	made              bool
	chosen            []decisionEntryNode
}

func (read entriesRead) query(ctx context.Context, tx pgx.Tx, who model.Actor) (pgx.Rows, error) {
	if read.chosen != nil {
		kinds, ids := make([]string, len(read.chosen)), make([]string, len(read.chosen))
		for index, node := range read.chosen {
			kinds[index], ids[index] = node.Kind, node.ID
		}
		return tx.Query(ctx, decisionEntriesSQL(chosenMembersSQL, "", read.made), kinds, refs.VisibilityArg(who), entryFactKinds, pmdoc.WaitingTypes(), ids)
	}
	scope, args := "", []any{read.issue, refs.VisibilityArg(who), entryFactKinds, pmdoc.WaitingTypes()}
	if read.specRefKey != "" {
		scope, args = decisionEntriesOnSpec, append(args, read.specRefKey)
	}
	return tx.Query(ctx, decisionEntriesSQL(decisionMembersSQL(entryMembers(read.made)), scope, read.made), args...)
}

func (s *Server) inDecisionsSnapshot(ctx context.Context, key string, read func(pgx.Tx) error) error {
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("open the read of the decisions of %s: %w", key, err)
	}
	defer tx.Rollback(ctx)
	if err := read(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("close the read of the decisions of %s: %w", key, err)
	}
	return nil
}

func (s *Server) readDecisionEntries(ctx context.Context, tx pgx.Tx, who model.Actor, read entriesRead) ([]decisionEntry, map[decisionEntryNode]displaymodel.Decision, error) {
	key, made := read.issue, read.made
	rows, err := read.query(ctx, tx, who)
	if err != nil {
		return nil, nil, fmt.Errorf("read the decisions of %s: %w", key, err)
	}
	entries := []decisionEntry{}
	for rows.Next() {
		var entry decisionEntry
		var options []byte
		var question, urgency *string
		var multiple *bool
		var opened *time.Time
		var askBlock string
		var document, holds bool
		var artifactID, refKey, slug, artifactKind string
		var project string
		var issueKey, session *string
		var primary bool
		var facts, readings []byte
		var scope *string
		var first refs.BlockFirst
		columns := []any{&entry.Node.Kind, &entry.Node.ID, &entry.State, &question, &options, &urgency, &multiple, &opened, &askBlock,
			&document, &artifactID, &refKey, &slug, &artifactKind, &issueKey, &project, &session, &primary, &holds,
			&facts, &readings, &scope}
		if made {
			columns = append(append(columns, &entry.made.visibility, &entry.made.by, &entry.made.document, &entry.made.documentName, &entry.made.excerpt), first.Targets()...)
		}
		if err := rows.Scan(columns...); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("read a decision of %s: %w", key, err)
		}
		if document && holds {
			place := decisionEntryDocument{
				ArtifactID: artifactID,
				Ref:        refs.ArtifactRef(issueKey, project, session, slug, artifactKind, primary),
				BlockID:    askBlock,
			}
			if entry.Node.Kind == refs.BlockNodeKind {
				place.BlockID = strings.TrimPrefix(entry.Node.ID, refKey+"#")
			}
			place.Block = refs.BlockAddress(refKey, place.BlockID)
			if place.BlockID != "" {
				entry.Document = &place
			}
		}
		if entry.Node.Kind == graphstore.KindAsk {
			entry.Kind, entry.Question, entry.Urgency, entry.Multiple = "person", question, urgency, multiple
			entry.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
			if entry.made.at = opened; opened != nil {
				entry.openedAt = *opened
			}
			var rawOptions []model.AskOption
			if options != nil {
				if err := json.Unmarshal(options, &rawOptions); err != nil {
					slog.Warn("dispatch: a decision whose stored value does not parse is left out of the read",
						"issue", key, "node", entry.Node.ID, "err", fmt.Errorf("the ask's options: %w", err))
					continue
				}
			}
			entry.Options = texttrees.AskOptions(rawOptions)
			if entry.Options == nil {
				entry.Options = []displaymodel.AskOptionRead{}
			}
		} else {
			entry.Kind = "agent"
			makers, at, err := first.Maker()
			if err != nil {
				rows.Close()
				return nil, nil, fmt.Errorf("read who made the decision %s: %w", entry.Node.ID, err)
			}
			if entry.made.at = at; len(makers) > 0 {
				entry.made.by = &makers[0]
			}
		}
		if err := entry.readFacts(facts); err != nil {
			slog.Warn("dispatch: a decision whose stored value does not parse is left out of the read",
				"issue", key, "kind", entry.Node.Kind, "node", entry.Node.ID, "err", err)
			continue
		}
		if entry.Node.Kind == graphstore.KindAsk {
			state := asks.StatedState(entry.AnswerState)
			entry.AnswerState = &state
		}
		if err := entry.readReadings(readings); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("read the readings of %s %s: %w", entry.Node.Kind, entry.Node.ID, err)
		}
		entries = append(entries, entry)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the decisions of %s: %w", key, err)
	}
	nodes := make([]decisionread.Node, len(entries))
	for index, entry := range entries {
		nodes[index] = decisionread.Node{Kind: entry.Node.Kind, ID: entry.Node.ID}
	}
	decided, err := decisionread.Decisions(ctx, tx, who, nodes)
	if err != nil {
		return nil, nil, err
	}
	if err := s.decisionDeciderTitles(ctx, tx, entries); err != nil {
		return nil, nil, fmt.Errorf("name the deciders of the decisions of %s: %w", key, err)
	}
	byNode := make(map[decisionEntryNode]displaymodel.Decision, len(decided))
	for _, decision := range decided {
		byNode[decisionEntryNode{Kind: decision.NodeKind, ID: decision.NodeID}] = decision
	}
	stated := entries[:0]
	for _, entry := range entries {
		decision, found := byNode[entry.Node]
		if !found {
			continue
		}
		entry.Ref, entry.Text, entry.TextSHA256 = decision.Ref, decision.Text, decision.TextSHA256
		entry.Replaced, entry.Kept, entry.WaitingReview = decision.Replaced, decision.Kept, decision.WaitingReview
		if decision.Kept != nil {
			keptBy, keptSum := decision.Kept.KeptBy, decision.Kept.TextSHA256
			entry.KeptBy, entry.KeptTextSum = &keptBy, &keptSum
		}
		entry.ChangedVersion, entry.ChangedAt, entry.Shaped = decision.ChangedVersion, decision.ChangedAt, decision.Links
		entry.FromAsk = []string{}
		if entry.Node.Kind != graphstore.KindAsk {
			entry.FromAsk = append(entry.FromAsk, decision.Asks...)
		}
		stated = append(stated, entry)
	}
	entries = stated
	if read.specRefKey != "" {
		entries = slices.DeleteFunc(entries, func(entry decisionEntry) bool { return !entry.shapedSpec(read.specRefKey) })
	}
	return entries, byNode, nil
}

func (s *Server) shapeDecisionEntries(ctx context.Context, key string, entries []decisionEntry, reader *texttrees.Reader) (map[decisionEntryNode]core.BlockTreeSource, error) {
	called, prefixes, err := s.entryBlockSources(ctx, entries, reader)
	if err != nil {
		return nil, fmt.Errorf("place the block texts of the decisions of %s: %w", key, err)
	}
	for index := range entries {
		entry := &entries[index]
		core.RegisterBlockTree(reader, pmdoc.DisplayLatest, &entry.TextTree, entry.Text, called[entry.Node])
		texttrees.RegisterAskTexts(reader, entry.askContent(), entry.treeField)
		texttrees.RegisterSelectedLabels(reader, entry.Selected, &entry.SelectedTrees)
		for at := range entry.Readings {
			reading := &entry.Readings[at]
			source := called[reading.Node]
			source.Piece = true
			core.RegisterBlockTree(reader, pmdoc.DisplayLatest, &reading.TextTree, core.WithoutPrefix(core.Deref(reading.Text), prefixes[reading.Node]), source)
		}
	}
	texttrees.ShapeBuilt(reader != nil, func(cuts *texttrees.Reader) {
		for _, entry := range entries {
			for at := range entry.Shaped {
				to := &entry.Shaped[at].To
				source := called[linkedNode(entry.Shaped[at])]
				source.Piece = true
				core.RegisterBlockTree(cuts, pmdoc.DisplayLatest, &to.TextTree, to.Text, source)
			}
		}
	})
	return called, nil
}

func (entry decisionEntry) shapedSpec(refKey string) bool {
	if entry.Kind != "agent" && (entry.AnswerState == nil || *entry.AnswerState != asks.StateAnswered) {
		return false
	}
	return slices.ContainsFunc(entry.Shaped, func(link displaymodel.DecisionLink) bool {
		return strings.HasPrefix(link.To.ID, refKey+"#")
	})
}

func linkedNode(link displaymodel.DecisionLink) decisionEntryNode {
	return decisionEntryNode{Kind: link.To.Kind, ID: link.To.ID}
}

func (s *Server) entryBlockSources(
	ctx context.Context, entries []decisionEntry, reader *texttrees.Reader,
) (map[decisionEntryNode]core.BlockTreeSource, map[decisionEntryNode]string, error) {
	if reader == nil {
		return nil, nil, nil
	}
	var readings []decisionEntryNode
	var blocks []refs.DocumentBlock
	var wholes []string
	for _, entry := range entries {
		for _, reading := range entry.Readings {
			if reading.ArtifactID == nil || reading.Text == nil {
				continue
			}
			readings = append(readings, reading.Node)
			blocks = append(blocks, refs.DocumentBlock{ArtifactID: *reading.ArtifactID, BlockID: reading.BlockID})
			wholes = append(wholes, *reading.Text)
		}
	}
	placements, err := graphkit.Of(s.Server).DocumentBlockPlacements(ctx, blocks, wholes)
	if err != nil {
		return nil, nil, err
	}
	var keys []decisionEntryNode
	var texts map[decisionEntryNode]graphkit.DrawnText
	hold := func(node decisionEntryNode, text graphkit.DrawnText) {
		if _, held := texts[node]; held || !text.Ambiguous && !text.Unplaced && !strings.Contains(text.Text, "[^") {
			return
		}
		if texts == nil {
			texts = map[decisionEntryNode]graphkit.DrawnText{}
		}
		keys = append(keys, node)
		texts[node] = text
	}
	for _, entry := range entries {
		if entry.Document != nil {
			hold(entry.Node, graphkit.DrawnText{
				Block: refs.DocumentBlock{ArtifactID: entry.Document.ArtifactID, BlockID: entry.Document.BlockID},
				Text:  entry.Text,
			})
		}
	}
	prefixes := make(map[decisionEntryNode]string, len(readings))
	for at, node := range readings {
		placement := placements[at]
		prefixes[node] = placement.Prefix
		hold(node, graphkit.DrawnText{Block: blocks[at], Text: wholes[at], Ambiguous: placement.Ambiguous, Unplaced: placement.Unplaced})
	}
	for _, entry := range entries {
		for _, link := range entry.Shaped {
			if link.ToArtifactID != "" {
				hold(linkedNode(link), graphkit.DrawnText{
					Block: refs.DocumentBlock{ArtifactID: link.ToArtifactID, BlockID: link.To.BlockID},
					Text:  link.To.Text,
				})
			}
		}
	}
	if len(keys) == 0 {
		return nil, prefixes, nil
	}
	var budget graphkit.FootnoteDocuments
	called, placed, err := graphkit.CalledFootnotes(ctx, s.Server, keys, texts, 0, &budget)
	budget.WarnUnread("GET /api/v1/issues/{key}/decisions, /api/v2/issues/{key}/decisions or /api/v2/nodes")
	if err != nil {
		return nil, nil, err
	}
	maps.Copy(prefixes, placed)
	return called, prefixes, nil
}

// kept for one release: compat-objects
func compatDecision(entry decisionEntry, decision displaymodel.Decision) displaymodel.Decision {
	if entry.Node.Kind == refs.BlockNodeKind && entry.DecidedBy != nil && entry.DecidedBy.Kind == graphstore.KindPerson && decision.Kept == nil {
		decision.Kind = "person"
	}
	decision.NamedDocument = entry.NamedDocument
	return decision
}

func (entry decisionEntry) before(other decisionEntry) bool {
	open, otherOpen := entry.isOpen(), other.isOpen()
	if open != otherOpen {
		return open
	}
	at, otherAt := entry.openedAt, other.openedAt
	if !open {
		at, otherAt = entry.at(), other.at()
	}
	if !at.Equal(otherAt) {
		return at.Before(otherAt)
	}
	if entry.Node.Kind != other.Node.Kind {
		return entry.Node.Kind < other.Node.Kind
	}
	return entry.Node.ID < other.Node.ID
}

func (entry decisionEntry) isOpen() bool {
	return entry.AnswerState != nil && *entry.AnswerState == asks.StateOpen
}

func (entry decisionEntry) at() time.Time {
	switch {
	case entry.AnsweredAt != nil:
		return *entry.AnsweredAt
	case entry.Resolution != nil:
		return entry.Resolution.At
	case entry.ChangedAt != nil:
		return *entry.ChangedAt
	}
	return entry.openedAt
}

func (entry *decisionEntry) readFacts(encoded []byte) error {
	var facts []asks.NodeFact
	if err := json.Unmarshal(encoded, &facts); err != nil {
		return fmt.Errorf("the node's values: %w", err)
	}
	var answer asks.NodeAnswer
	for _, fact := range facts {
		value := fact.ToID
		if asks.IsAnswerKind(fact.Kind) {
			if err := answer.Read(fact.Kind, value); err != nil {
				return err
			}
			continue
		}
		switch fact.Kind {
		case graphstore.TupleDecidedBy:
			entry.DecidedBy = &decisionDecider{Kind: fact.ToKind, ID: value}
		case refs.ValueUncertainty:
			switch value {
			case "low", "medium", "high":
				entry.Uncertainty = &value
			default:
				return fmt.Errorf("uncertainty holds %q, which is none of low, medium and high", value)
			}
		case refs.ValueUncertaintyReason:
			entry.UncertaintyReason = &value
		}
	}
	entry.AnswerState, entry.AnsweredBy = nil, nil
	if answer.State != "" {
		entry.AnswerState = &answer.State
	}
	if answer.AnsweredBy != "" {
		entry.AnsweredBy = &answer.AnsweredBy
	}
	entry.Answer, entry.Selected = answer.Answer, answer.Selected
	entry.AnsweredAt = answer.AnsweredAt
	entry.Resolution = texttrees.AskResolutionWithTree(answer.Resolution)
	if entry.Resolution != nil && entry.Resolution.Kind == model.AskResolutionDeclined {
		entry.Declined, entry.Kind = true, "declined"
		if note := entry.Resolution.Reason; note != "" {
			entry.DeclinedNote = &note
		}
		entry.Answer, entry.Selected, entry.AnsweredBy, entry.AnsweredAt, entry.DecidedBy = nil, nil, nil, nil, nil
	}
	return nil
}

func (s *Server) decisionDeciderTitles(ctx context.Context, tx pgx.Tx, entries []decisionEntry) error {
	sessions := []string{}
	for _, entry := range entries {
		if entry.DecidedBy != nil && entry.DecidedBy.Kind == graphstore.KindSession {
			sessions = append(sessions, entry.DecidedBy.ID)
		}
	}
	slices.Sort(sessions)
	titles, err := s.SeenSessionTitles(ctx, tx, slices.Compact(sessions))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.DecidedBy != nil && entry.DecidedBy.Kind == graphstore.KindSession {
			entry.DecidedBy.Title = titles[entry.DecidedBy.ID]
		}
	}
	return nil
}

func (entry *decisionEntry) readReadings(encoded []byte) error {
	var readings []struct {
		ID         string  `json:"id"`
		State      string  `json:"state"`
		ArtifactID *string `json:"artifact_id"`
		BlockID    *string `json:"block_id"`
		Text       *string `json:"text"`
		AuthorKind *string `json:"author_kind"`
		AuthorID   *string `json:"author_id"`
	}
	if err := json.Unmarshal(encoded, &readings); err != nil {
		return err
	}
	entry.Readings = make([]decisionReading, 0, len(readings))
	for _, held := range readings {
		reading := decisionReading{
			Node:       decisionEntryNode{Kind: refs.BlockNodeKind, ID: held.ID},
			State:      held.State,
			ArtifactID: held.ArtifactID, Text: held.Text,
		}
		if held.BlockID != nil {
			reading.BlockID = *held.BlockID
		} else if _, blockID, found := strings.Cut(held.ID, "#"); found {
			reading.BlockID = blockID
		}
		if held.AuthorKind != nil && held.AuthorID != nil {
			reading.AuthoredBy = &decisionEntryNode{Kind: *held.AuthorKind, ID: *held.AuthorID}
		}
		entry.Readings = append(entry.Readings, reading)
	}
	return nil
}

func (entry *decisionEntry) askContent() texttrees.AskContent {
	content := texttrees.AskContent{Options: make([]model.AskOption, len(entry.Options))}
	for index := range entry.Options {
		content.Options[index] = entry.Options[index].AskOption
	}
	if entry.Answer != nil {
		content.Answer = &model.AskAnswer{Text: entry.Answer}
	}
	if entry.Resolution != nil {
		content.Resolution = &entry.Resolution.AskResolution
	}
	return content
}

func (entry *decisionEntry) treeField(text texttrees.AskText) *displaymodel.DisplayTree {
	switch text.Field {
	case texttrees.AskQuestionText:
		return nil
	case texttrees.AskAnswerText:
		return &entry.AnswerTree
	case texttrees.AskResolutionReasonText:
		if entry.Resolution == nil {
			return nil
		}
		return &entry.Resolution.ReasonTree
	default:
		return texttrees.AskOptionTreeField(entry.Options, text)
	}
}
