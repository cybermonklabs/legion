package api

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// These sets classify candidates; they are not another traversal or a second source of coverage.
// Counts and result verdicts are the current legacy readers' answers, not inferred from placement.
type treeEvidence struct {
	requirements  map[refs.Target]bool
	checks        map[refs.Target]bool
	foreignChecks map[refs.Target]bool
	results       map[refs.Target]refs.Target
	served        map[refs.Target]bool
	specContext   map[refs.Target]bool
	decisions     map[refs.Target]bool
	owners        map[refs.Target]string
	coverage      map[string]model.IssueCoverage
	checkServes   map[refs.Target][]refs.Target
	names         map[refs.Target][]refs.Target
	counts        map[[2]string]int
}

func (b *issueTreeBuilder) readTreeEvidence() error {
	b.evidence.requirements = map[refs.Target]bool{}
	b.evidence.checks = map[refs.Target]bool{}
	b.evidence.foreignChecks = map[refs.Target]bool{}
	b.evidence.results = map[refs.Target]refs.Target{}
	b.evidence.served = map[refs.Target]bool{}
	b.evidence.specContext = map[refs.Target]bool{}
	b.evidence.owners = map[refs.Target]string{}
	b.evidence.coverage = map[string]model.IssueCoverage{}
	b.evidence.checkServes = map[refs.Target][]refs.Target{}
	b.evidence.names = map[refs.Target][]refs.Target{}
	b.evidence.counts = map[[2]string]int{}
	for target := range b.nodes {
		b.evidence.owners[target] = b.key
	}
	coverage, err := b.treeCoverage(b.key)
	if err != nil {
		return err
	}
	var requirements []string
	for _, requirement := range coverage.Requirements {
		target := refs.Target{Kind: refs.BlockNodeKind, ID: refs.BlockAddress(b.refKeys[coverage.SpecArtifactID], requirement.BlockID)}
		if b.nodes[target] != nil {
			b.evidence.requirements[target] = true
			requirements = append(requirements, target.ID)
		}
	}
	ancestors, err := refs.IssueAncestors(b.ctx, b.s.deps.Store.Pool, b.key)
	if err != nil {
		return err
	}
	// The write's scope walker intentionally has no reader. Resolve the chain in a batch and
	// stop at its first invisible issue before using any ancestor in this read.
	targets := make([]refs.Target, len(ancestors))
	for index, key := range ancestors {
		targets[index] = refs.Target{Kind: graphstore.KindIssue, ID: key}
	}
	visible, err := refs.Nodes(b.ctx, b.s.deps.Store.Pool, b.who, targets)
	if err != nil {
		return err
	}
	for index, target := range targets {
		if _, held := visible[target]; !held {
			ancestors = ancestors[:index]
			break
		}
	}
	if err := b.readTreeChecks(b.key, nil, ancestors); err != nil {
		return err
	}
	if err := b.readTreeOwnChecks(ancestors); err != nil {
		return err
	}
	descendants, err := refs.IssueDescendants(b.ctx, b.s.deps.Store.Pool, b.who, b.key)
	if err != nil {
		return err
	}
	if err := b.readTreeChildren(descendants); err != nil {
		return err
	}
	// Start from the same live requirements and block_refs relation as issueCoverage. This
	// finds relevant owners once, rather than probing a database for each requirement/check.
	if len(requirements) != 0 && len(descendants) != 0 {
		rows, err := b.s.deps.Store.Pool.Query(b.ctx, `
			select distinct a.issue_key, s.node_id
			from document_blocks t
			join block_refs r on r.to_kind = 'block' and r.to_id = t.node_id and r.kind = 'serves'
			join document_blocks s on s.artifact_id = r.artifact_id and s.block_id = r.block_id
			join artifacts a on a.id = s.artifact_id
			where t.node_id = any($1) and t.type = 'requirement'
			  and s.type = 'check' and a.issue_key = any($2)
			  and `+refs.VisibleKind(refs.BlockNodeKind, "s.node_id", "$3")+`
			  and not coalesce((
			      select true from graph_nodes serving
			      where serving.kind = '`+refs.StoredKindOf(refs.BlockNodeKind)+`' and serving.id = s.node_id
			        and serving.state = '`+graphstore.StateProposed+`'
			        and `+refs.VisibleKindRow(refs.BlockNodeKind, "serving", "$3")+`), false)
			order by a.issue_key, s.node_id`, requirements, descendants, refs.VisibilityArg(b.who))
		if err != nil {
			return err
		}
		byIssue := map[string]map[refs.Target]bool{}
		var blocks []refs.Target
		for rows.Next() {
			var owner, id string
			if err := rows.Scan(&owner, &id); err != nil {
				rows.Close()
				return err
			}
			target := refs.Target{Kind: refs.BlockNodeKind, ID: id}
			if byIssue[owner] == nil {
				byIssue[owner] = map[refs.Target]bool{}
			}
			byIssue[owner][target] = true
			blocks = append(blocks, target)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if err := b.loadTreeBlocks(blocks); err != nil {
			return err
		}
		for _, key := range descendants {
			if selected := byIssue[key]; len(selected) != 0 {
				if err := b.readTreeChecks(key, selected, nil); err != nil {
					return err
				}
				if err := b.readTreeSelectedDocuments(key, selected, nil); err != nil {
					return err
				}
			}
		}
	}
	if err := b.readTreeStanding(); err != nil {
		return err
	}
	return b.fillTreeRequirementCounts()
}

func (b *issueTreeBuilder) treeCoverage(key string) (model.IssueCoverage, error) {
	if held, ok := b.evidence.coverage[key]; ok {
		return held, nil
	}
	coverage, err := b.s.issueCoverage(b.ctx, b.s.deps.Store.Pool, b.who, key, nil)
	if err == nil {
		b.evidence.coverage[key] = coverage
		for _, requirement := range coverage.Requirements {
			b.evidence.counts[[2]string{coverage.SpecArtifactID, requirement.BlockID}] = requirement.Checks
		}
	}
	return coverage, err
}

func (b *issueTreeBuilder) fillTreeRequirementCounts() error {
	// Every returned requirement carries a present zero too. Each owner's existing coverage
	// answer is reused once, independent of how many requirements the walk contains.
	for target, candidate := range b.nodes {
		if candidate.node.Supertag != "requirement" {
			continue
		}
		owner := cmp.Or(b.evidence.owners[target], b.key)
		_, err := b.treeCoverage(owner)
		if err != nil {
			return err
		}
		count := 0
		if candidate.node.Document != nil {
			count = b.evidence.counts[[2]string{candidate.node.Document.ArtifactID, candidate.node.BlockID}]
		}
		candidate.node.Checks = new(count)
	}
	return nil
}

func (b *issueTreeBuilder) readTreeChecks(key string, selected map[refs.Target]bool, ancestors []string) error {
	answer, _, err := b.s.readIssueChecks(b.ctx, key, noCommitNamed, nil)
	if err != nil {
		return fmt.Errorf("read check answers of %s: %w", key, err)
	}
	return b.addTreeCheckAnswers(key, answer, selected, ancestors)
}

func (b *issueTreeBuilder) addTreeCheckAnswers(key string, answer issueCheckResults, selected map[refs.Target]bool, ancestors []string) error {
	answerCompatibilityCurrency(answer.Checks, noCommitNamed)
	var wanted []refs.Target
	for _, check := range answer.Checks {
		ref, ok := text.CanonicalBlockRef(check.Ref)
		if !ok {
			return fmt.Errorf("check %s has no canonical reference %q", check.BlockID, check.Ref)
		}
		target := refs.Target{Kind: refs.BlockNodeKind, ID: text.TargetID(ref)}
		candidate := b.nodes[target]
		if candidate == nil || selected != nil && !selected[target] {
			continue
		}
		candidate.node.Check = &model.IssueTreeCheck{
			TextSHA256: check.SHA256, ChangedVersion: check.Version,
			ComparedWith: check.ComparedWith, ComparedNothing: check.ComparedNothing,
			PassStands: check.PassStands, CI: check.CI,
		}
		candidate.node.Role = ""
		b.evidence.checks[target] = true
		if key != b.key {
			b.evidence.foreignChecks[target] = true
			candidate.node.Role = treeRoleContext
		}
		for _, pointer := range check.Serves {
			served, ok := text.CanonicalBlockRef(pointer)
			if !ok || served.Pin != 0 || served.Item != "" || served.IssueKey != b.key && !slices.Contains(ancestors, served.IssueKey) && key == b.key {
				continue
			}
			requirement := refs.Target{Kind: refs.BlockNodeKind, ID: text.TargetID(served)}
			b.evidence.served[requirement] = true
			b.evidence.checkServes[target] = append(b.evidence.checkServes[target], requirement)
			if key == b.key && served.IssueKey != b.key {
				b.evidence.specContext[requirement] = true
			}
			wanted = append(wanted, requirement)
		}
		for index := range check.Results {
			result := check.Results[index]
			identity := refs.Target{Kind: treeResultKind, ID: result.ID}
			if b.nodes[identity] != nil {
				continue
			}
			role, owner := "", ""
			if key != b.key {
				role, owner = treeRoleContext, key
			}
			authors := []model.Actor{}
			if result.Actor.ID != "" {
				authors = append(authors, result.Actor)
			}
			b.nodes[identity] = &issueTreeCandidate{
				node: model.IssueTreeNode{Kind: treeResultKind, ID: result.ID, Supertag: treeResultKind,
					Role: role, Author: authors, State: graphstore.StateLive, Visibility: candidate.node.Visibility,
					MadeAt: &result.CreatedAt, Attributes: map[string]string{}, Text: result.Observed,
					Result: &result, Issue: owner, ReadOnly: owner != ""},
				parent: target, sibling: treeSibling{class: treeClassBlock, band: candidate.sibling.band, position: index},
			}
			b.evidence.results[identity] = target
			b.evidence.owners[identity] = key
		}
	}
	return b.loadTreeBlocks(wanted)
}

func (b *issueTreeBuilder) readTreeOwnChecks(ancestors []string) error {
	rows, err := b.s.deps.Store.Pool.Query(b.ctx, `select d.node_id from document_blocks d
		join artifacts a on a.id = d.artifact_id
		where a.issue_key = $1 and d.type = 'check' and `+refs.VisibleKind(refs.BlockNodeKind, "d.node_id", "$2")+`
		order by d.node_id`, b.key, refs.VisibilityArg(b.who))
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	targets := make([]refs.Target, len(ids))
	selected := make(map[refs.Target]bool, len(ids))
	for index, id := range ids {
		targets[index] = refs.Target{Kind: refs.BlockNodeKind, ID: id}
		selected[targets[index]] = true
	}
	if err := b.loadTreeBlocks(targets); err != nil {
		return err
	}
	return b.readTreeSelectedDocuments(b.key, selected, ancestors)
}

// A legacy coverage edge can name a check outside the Verification role. The document helper
// is the existing results reader's body, with the actual owner and visible artifact, not a
// latest-verdict approximation or a new result-recording permission.
func (b *issueTreeBuilder) readTreeSelectedDocuments(key string, selected map[refs.Target]bool, ancestors []string) error {
	documents := map[string]model.Artifact{}
	for target := range selected {
		candidate := b.nodes[target]
		if candidate == nil || candidate.node.Document == nil || candidate.node.Check != nil {
			continue
		}
		document := candidate.node.Document
		refKey, _, _ := strings.Cut(target.ID, "#")
		documents[document.ArtifactID] = model.Artifact{ID: document.ArtifactID, Slug: document.Slug,
			RefKey: refKey, Kind: "doc", IssueKey: new(key)}
	}
	ids := make([]string, 0, len(documents))
	for id := range documents {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		answer, _, err := b.s.readDocumentChecks(b.ctx, key, documents[id], noCommitNamed, nil)
		if err != nil {
			return err
		}
		if err := b.addTreeCheckAnswers(key, answer, selected, ancestors); err != nil {
			return err
		}
	}
	return nil
}

// loadTreeBlocks opens the named legacy documents once apiece and retains named blocks and their
// typed ancestors. It uses the same parser, visibility facts and footnote sources as the own walk.
// It does not read a room, query record, historical render or mutation path.
func (b *issueTreeBuilder) loadTreeBlocks(targets []refs.Target) error {
	var documents []string
	named := map[[2]string]bool{}
	wanted := map[string]bool{}
	for _, target := range targets {
		if target.Kind != refs.BlockNodeKind || b.nodes[target] != nil {
			continue
		}
		document, _, ok := strings.Cut(target.ID, "#")
		if ok {
			documents = append(documents, document)
			wanted[target.ID] = true
		}
	}
	if len(documents) == 0 {
		return nil
	}
	slices.Sort(documents)
	documents = slices.Compact(documents)
	rows, err := b.s.deps.Store.Pool.Query(b.ctx, `select a.id::text, a.ref_key, a.slug, a.issue_key
		from artifacts a where a.ref_key = any($1) and a.kind = 'doc'
		and `+refs.VisibleKind(graphstore.KindArtifact, "a.ref_key", "$2")+` order by a.ref_key`, documents, refs.VisibilityArg(b.who))
	if err != nil {
		return err
	}
	var artifacts []model.Artifact
	for rows.Next() {
		var artifact model.Artifact
		artifact.Kind = "doc"
		if err := rows.Scan(&artifact.ID, &artifact.RefKey, &artifact.Slug, &artifact.IssueKey); err != nil {
			rows.Close()
			return err
		}
		artifacts = append(artifacts, artifact)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, artifact := range artifacts {
		b.refKeys[artifact.ID] = artifact.RefKey
		for id := range wanted {
			document, block, _ := strings.Cut(id, "#")
			if document == artifact.RefKey {
				named[[2]string{artifact.ID, block}] = true
			}
		}
		blocks, _, err := b.readDocument(artifact, treeNoBand, false, named, nil)
		if err != nil {
			return err
		}
		if err := b.resolveBlocks(blocks); err != nil {
			return err
		}
		for _, id := range blocks {
			target := refs.Target{Kind: refs.BlockNodeKind, ID: id}
			if candidate := b.nodes[target]; candidate != nil {
				candidate.node.Role = treeRoleContext
				owner := deref(artifact.IssueKey)
				b.evidence.owners[target] = owner
				if owner != b.key {
					candidate.node.Issue, candidate.node.ReadOnly = owner, true
				}
			}
		}
	}
	return nil
}

func (b *issueTreeBuilder) readTreeChildren(descendants []string) error {
	if len(descendants) == 0 {
		return nil
	}
	rows, err := b.s.deps.Store.Pool.Query(b.ctx, `select key, title, parent_key from issues where key = any($1) order by key`, descendants)
	if err != nil {
		return err
	}
	var targets []refs.Target
	for rows.Next() {
		var key, title, parent string
		if err := rows.Scan(&key, &title, &parent); err != nil {
			rows.Close()
			return err
		}
		target := refs.Target{Kind: graphstore.KindIssue, ID: key}
		b.nodes[target] = &issueTreeCandidate{node: model.IssueTreeNode{Kind: target.Kind, ID: key, Supertag: target.Kind,
			Text: title, Issue: key, ReadOnly: true, Attributes: map[string]string{}}, parent: refs.Target{Kind: graphstore.KindIssue, ID: parent},
			sibling: treeSibling{class: treeClassBlock, band: treeNoBand}}
		targets = append(targets, target)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	return b.resolveItems(targets)
}

func (b *issueTreeBuilder) readTreeStanding() error {
	rows, err := b.s.deps.Store.Pool.Query(b.ctx, `select `+graphstore.AddressKindSQL("n.kind", "n.id")+`, n.id from graph_nodes n
		where `+graphstore.AddressKindSQL("n.kind", "n.id")+` = any($1)
		and `+refs.StandingIssueSQL("n.kind", "n.id")+` = $2
		and `+refs.VisibleNode("n.kind", "n.id", "$3")+` order by n.kind, n.id`, refs.StandingKinds(), b.key, refs.VisibilityArg(b.who))
	if err != nil {
		return err
	}
	targets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (refs.Target, error) {
		var target refs.Target
		err := row.Scan(&target.Kind, &target.ID)
		return target, err
	})
	if err != nil || len(targets) == 0 {
		return err
	}
	resolved, err := refs.ExcerptedNodes(b.ctx, b.s.deps.Store.Pool, b.who, targets, b.s.deps.Origins)
	if err != nil {
		return err
	}
	for _, target := range targets {
		entry, held := resolved[target]
		if !held || entry.Node.State == graphstore.StateGone {
			continue
		}
		parent, err := b.storeParent(entry.Node.Parent)
		if err != nil {
			return err
		}
		node := treeContextNode(target, entry)
		node.BlockID = entry.Node.BlockID
		node.Role = ""
		b.nodes[target] = &issueTreeCandidate{node: node, parent: parent,
			sibling: treeSibling{class: treeClassBlock, band: treeNoBand}}
		b.evidence.owners[target] = b.key
	}
	return nil
}

func (b *issueTreeBuilder) keepTreeShapers(kept map[refs.Target]string) error {
	var blocks []string
	for target := range kept {
		if target.Kind == refs.BlockNodeKind {
			blocks = append(blocks, target.ID)
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	rows, err := b.s.deps.Store.Pool.Query(b.ctx, `select newest.from_kind, newest.from_id, newest.to_id from (`+
		graphstore.CurrentTupleRead(`t.from_kind, t.from_id, t.to_id`, `t.from_kind, t.from_id, t.to_id, t.asserted`,
			`t.kind = 'shaped' and t.to_kind = 'block' and t.to_id = any($1)`)+`) newest where newest.asserted order by newest.from_kind, newest.from_id, newest.to_id`, blocks)
	if err != nil {
		return err
	}
	type shape struct{ from, to refs.Target }
	shapes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (shape, error) {
		one := shape{to: refs.Target{Kind: refs.BlockNodeKind}}
		err := row.Scan(&one.from.Kind, &one.from.ID, &one.to.ID)
		return one, err
	})
	if err != nil {
		return err
	}
	targets := make([]refs.Target, 0, len(shapes))
	for _, one := range shapes {
		targets = append(targets, one.from)
	}
	if err := b.loadTreeBlocks(targets); err != nil {
		return err
	}
	if err := b.loadTreeDecisionContext(targets); err != nil {
		return err
	}
	for _, one := range shapes {
		candidate := b.nodes[one.from]
		if candidate == nil {
			continue
		}
		if candidate.node.Supertag == refs.DecisionSupertag && candidate.node.Decision != nil || one.from.Kind == graphstore.KindAsk && candidate.node.Ask != nil && candidate.node.Ask.AnswerState == "answered" {
			if _, selected := kept[one.from]; !selected {
				b.retainTreeContext(one.to, one.from)
			}
		}
	}
	return nil
}

// Foreign shaping decisions use the existing Decisions answer, including declined/null fields
// and stamped session titles. A context decision never imports its own readings or other ties.
func (b *issueTreeBuilder) loadTreeDecisionContext(targets []refs.Target) error {
	wanted := map[refs.Target]bool{}
	owners := map[string]bool{}
	var asks []string
	var askTargets []refs.Target
	for _, target := range targets {
		wanted[target] = true
		if owner := b.evidence.owners[target]; owner != "" && owner != b.key {
			owners[owner] = true
		}
		if target.Kind == graphstore.KindAsk && b.nodes[target] == nil {
			asks = append(asks, target.ID)
			askTargets = append(askTargets, target)
		}
	}
	if len(asks) != 0 {
		rows, err := b.s.deps.Store.Pool.Query(b.ctx, `select id::text, issue_key from asks where id::text = any($1)`, asks)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, owner string
			if err := rows.Scan(&id, &owner); err != nil {
				rows.Close()
				return err
			}
			owners[owner] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	resolvedAsks, err := refs.ExcerptedNodes(b.ctx, b.s.deps.Store.Pool, b.who, askTargets, b.s.deps.Origins)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(owners))
	for key := range owners {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, owner := range keys {
		entries, decisions, err := b.s.decisionEntries(b.ctx, b.who, owner, nil)
		if err != nil {
			return err
		}
		byNode := map[refs.Target]model.Decision{}
		for _, decision := range decisions {
			byNode[refs.Target{Kind: decision.NodeKind, ID: decision.NodeID}] = decision
		}
		for _, entry := range entries {
			target := refs.Target{Kind: entry.Node.Kind, ID: entry.Node.ID}
			if !wanted[target] {
				continue
			}
			candidate := b.nodes[target]
			if candidate == nil && target.Kind == graphstore.KindAsk {
				if found, held := resolvedAsks[target]; held {
					candidate = &issueTreeCandidate{node: treeContextNode(target, found), parent: b.issue,
						sibling: treeSibling{class: treeClassConversation, band: treeNoBand}}
					candidate.node.Issue, candidate.node.ReadOnly = owner, owner != b.key
					b.nodes[target] = candidate
				}
			}
			if candidate == nil {
				continue
			}
			if target.Kind == graphstore.KindAsk {
				candidate.node.Text, candidate.node.Ask = deref(entry.Question), treeAskOf(entry)
			}
			if decision, held := byNode[target]; held {
				candidate.node.Decision = &model.IssueTreeDecision{Decision: decision,
					Uncertainty: entry.Uncertainty, UncertaintyReason: entry.UncertaintyReason, DecidedBy: treeDeciderOf(entry)}
				candidate.node.Text = entry.Text
			}
		}
	}
	return nil
}
