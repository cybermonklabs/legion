package documentkit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var servedBelowQuery = `
	with served_below as (
		select distinct t.node_id as requirement, s.artifact_id, s.block_id, s.node_id, s.parent_block_id, s.changed_version,
			a.issue_key, a.slug` +
	servingBlocksFrom(
		"t.artifact_id = (select spec.id from artifacts spec where spec.issue_key = $1 and spec.is_primary)",
		"a.issue_key <> $1 and a.issue_key in "+refs.VisibleIssuesUnder("$1", "$2", "$3"),
		"array['"+checkBlockType+"']", "$2") + `
		  and a.kind = 'doc' and a.id = (
			select role_holder.id` + RoleDocumentFrom("role_holder", "", "a.issue_key", model.ArtifactRoleVerification) + RoleHolderFirst + `)
		  and ` + refs.VisibleKind(refs.BlockNodeKind, "s.node_id", "$2") + `
		  and ` + issuetree.VisibleDocumentWith("a", "$2", "$3") + `
	)
	select b.requirement, b.issue_key, b.slug, b.block_id, coalesce(parent.block_id, ''),
		n.made_at, n.made_by, coalesce(n.state, '` + graphstore.StateLive + `'), coalesce(words.text, ''), served.targets
	from served_below b
	left join graph_nodes n on n.kind = '` + refs.StoredKindOf(refs.BlockNodeKind) + `' and n.id = b.node_id
	left join document_blocks parent on parent.artifact_id = b.artifact_id and parent.block_id = b.parent_block_id
		and ` + refs.VisibleKind(refs.BlockNodeKind, "parent.node_id", "$2") + `
	left join document_block_versions indexed on indexed.artifact_id = b.artifact_id
	left join lateral (select ` + refs.BlockTextVersion("b", "indexed") + ` as version) stands on true
	left join lateral (
		select held.text from document_block_history held
		where held.artifact_id = b.artifact_id and held.block_id = b.block_id and held.version <= stands.version
		order by held.version desc limit 1
	) words on true
	cross join lateral (
		select coalesce(jsonb_agg(jsonb_build_array(target_document.issue_key, target_document.is_primary, target_document.slug, target.block_id)
			order by target_document.issue_key, target_document.is_primary desc, target_document.slug, target.position, target.block_id), '[]'::jsonb) as targets
		from (
			select distinct served_ref.to_id from block_refs served_ref
			where served_ref.artifact_id = b.artifact_id and served_ref.block_id = b.block_id
			  and served_ref.kind = 'serves' and served_ref.to_kind = 'block'
		) named
		join document_blocks target on target.node_id = named.to_id and target.type = 'requirement'
		join artifacts target_document on target_document.id = target.artifact_id
		join issues target_issue on target_issue.key = target_document.issue_key
		where ` + refs.VisibleKind(refs.BlockNodeKind, "target.node_id", "$2") + `
		  and ` + issuetree.VisibleDocumentWith("target_document", "$2", "$3") + `
		  and ` + issuetree.VisibleIssue("target_issue", "$2", "$3") + `
	) served
	where n.state is distinct from '` + graphstore.StateGone + `'
	order by n.made_at nulls last, b.node_id, b.requirement`

// ServedBelowWords is what a route that answers ServedBelow says of served_by_descendants.
const ServedBelowWords = "A requirement carries served_by_descendants where a `check` block of the Verification document " +
	"of an issue below this one, at any depth, names it in serves, and not where none does: each such check in the order " +
	"they were made, with its address (the ref the checks read gives the block), its issue, parent (the address of the " +
	"block it stands in, else its issue's dispatch:// address), its words, its author, made_at, its block's node state, " +
	"revision \"\", the requirements it serves that the reader sees, and the check fields the checks read gives it. " +
	"A check that is gone or still proposed, one the reader may not see, one of a document or an issue the reader may " +
	"not see and one of an issue below one the reader may not see are left out. One check that serves two requirements " +
	"stands under each. Dispatch-Trees: 1 adds each check's text_tree."

// ServedBelow is each check of the Verification document of an issue below one issue that serves
// a requirement of that issue's spec, as the reader may see it: the checks of one requirement block
// node (`<ref_key>#<block id>`) in the order they were made. It leaves out a check of an issue the
// reader may not see, of an issue below one the reader may not see, one the reader may not see, one
// of a document the reader may not see, one that is gone, and one that waits for a person's agreement.
type ServedBelow map[string][]displaymodel.IssueTreeServingCheck

// ServedBelowOnce reads ServedBelow of one issue, in one statement, the first time a read asks for
// the checks that serve one of its requirements, and answers every later ask from that.
type ServedBelowOnce struct {
	q      core.Queryer
	who    model.Actor
	viewer model.Viewer
	issue  string
	served ServedBelow
}

// NewServedBelowOnce reads for who, whose sight is viewer, the checks that serve issueKey's spec.
func NewServedBelowOnce(q core.Queryer, who model.Actor, viewer model.Viewer, issueKey string) *ServedBelowOnce {
	return &ServedBelowOnce{q: q, who: who, viewer: viewer, issue: issueKey}
}

// Of answers the checks that serve the requirement block node requirement (`<ref_key>#<block id>`),
// each a copy of its own.
func (o *ServedBelowOnce) Of(ctx context.Context, requirement string) ([]displaymodel.IssueTreeServingCheck, error) {
	if o.served == nil {
		rows, err := o.q.Query(ctx, servedBelowQuery, servedBelowArguments(o.who, o.viewer, o.issue)...)
		if err != nil {
			return nil, servedBelowError(o.issue, err)
		}
		served, err := scanServedBelow(o.issue, rows)
		rows.Close()
		if err != nil {
			return nil, err
		}
		o.served = served
	}
	return slices.Clone(o.served[requirement]), nil
}

func queueServedBelow(b *pgx.Batch, who model.Actor, viewer model.Viewer, issueKey string, into *ServedBelow) {
	b.Queue(servedBelowQuery, servedBelowArguments(who, viewer, issueKey)...).Query(func(rows pgx.Rows) error {
		served, err := scanServedBelow(issueKey, rows)
		*into = served
		return err
	})
}

func servedBelowArguments(who model.Actor, viewer model.Viewer, issueKey string) []any {
	return []any{issueKey, refs.VisibilityArg(who), access.VisibilityArgument(viewer)}
}

func servedBelowError(issueKey string, err error) error {
	return fmt.Errorf("read the checks of the issues below %s that serve its spec: %w", issueKey, err)
}

type servedBelowRow struct {
	requirement, issue, slug, block, parent, state, whole string
	madeAt                                                *time.Time
	madeBy, targets                                       []byte
}

func scanServedBelow(issueKey string, rows pgx.Rows) (ServedBelow, error) {
	served := ServedBelow{}
	for rows.Next() {
		var row servedBelowRow
		if err := rows.Scan(&row.requirement, &row.issue, &row.slug, &row.block, &row.parent, &row.madeAt, &row.madeBy,
			&row.state, &row.whole, &row.targets); err != nil {
			return nil, servedBelowError(issueKey, err)
		}
		check, err := row.check()
		if err != nil {
			return nil, servedBelowError(issueKey, err)
		}
		served[row.requirement] = append(served[row.requirement], check)
	}
	if err := rows.Err(); err != nil {
		return nil, servedBelowError(issueKey, err)
	}
	return served, nil
}

func (row servedBelowRow) address(block string) string {
	written, _ := text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: row.issue, ID: row.slug, Block: block})
	return written
}

func (row servedBelowRow) check() (displaymodel.IssueTreeServingCheck, error) {
	check := displaymodel.IssueTreeServingCheck{
		Address: row.address(row.block), Issue: row.issue, Parent: "dispatch://" + row.issue,
		Text: strings.TrimRight(core.BlockTextContent(row.whole, true, core.FencePrefix(row.whole)), "\n"), Author: []model.Actor{},
		MadeAt: row.madeAt, State: row.state, Serves: []string{}, Attributes: checkFields(row.whole, row.block),
	}
	if row.parent != "" {
		check.Parent = row.address(row.parent)
	}
	madeBy, targets := row.madeBy, row.targets
	if len(madeBy) != 0 {
		var author model.Actor
		if err := json.Unmarshal(madeBy, &author); err != nil {
			return check, fmt.Errorf("decode the author of check %s: %w", check.Address, err)
		}
		if author.Kind != "" {
			check.Author = append(check.Author, author)
		}
	}
	var served [][4]json.RawMessage
	if err := json.Unmarshal(targets, &served); err != nil {
		return check, fmt.Errorf("decode the statements check %s serves: %w", check.Address, err)
	}
	for _, target := range served {
		var key, document, block string
		var primary bool
		for index, field := range []any{&key, &primary, &document, &block} {
			if err := json.Unmarshal(target[index], field); err != nil {
				return check, fmt.Errorf("decode a statement check %s serves: %w", check.Address, err)
			}
		}
		if primary {
			document = "spec"
		}
		if written, ok := text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: key, ID: document, Block: block}); ok {
			check.Serves = append(check.Serves, written)
		}
	}
	return check, nil
}

func checkFields(whole, blockID string) map[string]string {
	fields := map[string]string{}
	tree, err := pmdoc.ParseRendering(whole)
	if err != nil {
		return fields
	}
	var node *pmdoc.Node
	pmdoc.Walk(tree, func(candidate *pmdoc.Node) bool {
		if node == nil && candidate.Type == checkBlockType && candidate.ID() == blockID {
			node = candidate
		}
		return node == nil
	})
	if node == nil {
		return fields
	}
	check := docs.CheckBlockOf(node)
	for name, value := range map[string]string{
		"when": check.When, "surface": check.Surface, "run": check.Run, "negative_control": check.NegativeControl,
		"ci_check": check.CICheck, "ci_repo": check.CIRepo, "subject": check.Subject, "program": check.Program,
		"branches": strings.Join(check.Branches, " "),
	} {
		if value != "" {
			fields[name] = value
		}
	}
	return fields
}
