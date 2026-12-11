package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// resolveIssueWaits admits needs alone. The old member is decoded only so it can be refused
// by name rather than silently ignored. Beside needs it contributes no dependency.
func resolveIssueWaits(needs *[]string, blockedBy json.RawMessage) ([]string, bool, error) {
	if needs == nil {
		if len(blockedBy) != 0 {
			return nil, false, errorf(apicode.BlockedByInput, "blocked_by is no longer taken: name the issues this issue waits on in needs; nothing was stored")
		}
		return nil, false, nil
	}
	targets, err := normalizeIssueNeeds(*needs)
	return targets, true, err
}

func parseNullableString(raw json.RawMessage, refuse func(string) error) (*string, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return nil, true, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, true, refuse(string(raw))
	}
	return &value, true, nil
}

func resolveDuplicateOf(ctx context.Context, q queryer, issue, project string, raw json.RawMessage) (*string, bool, error) {
	refuse := func(value string) error {
		return errorf(apicode.DuplicateOfInput, "duplicate_of %s must name another issue of project %s, or null", value, project)
	}
	target, provided, err := parseNullableString(raw, refuse)
	if err != nil || target == nil {
		return nil, provided, err
	}
	if *target == issue {
		return nil, true, refuse(fmt.Sprintf("%q", *target))
	}
	var targetProject string
	err = q.QueryRow(ctx, `select project_key from issues where key = $1`, *target).Scan(&targetProject)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && targetProject != project {
		return nil, true, refuse(fmt.Sprintf("%q", *target))
	}
	return target, true, err
}

// filedFromItem holds a public conversation item and the real graph facts an older writer
// may have left unstated. Those facts are written in the issue request's transaction.
type filedFromItem struct {
	kind, id, ref string
	nodes         []graphstore.Node
	tuples        []graphstore.Tuple
}

var filedFromKinds = []string{graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage}

func resolveFiledFrom(ctx context.Context, q queryer, project string, raw json.RawMessage) (*filedFromItem, bool, error) {
	refuse := func(value string) error {
		return errorf(apicode.FiledFromInput, "filed_from %s must name one public ask, comment or message of project %s by its canonical dispatch:// reference, or null", value, project)
	}
	value, provided, err := parseNullableString(raw, refuse)
	if err != nil || value == nil {
		return nil, provided, err
	}
	ref, ok := text.ParseRef(*value, text.Origins{})
	if !ok || !slices.Contains(filedFromKinds, ref.Kind) {
		return nil, true, refuse(fmt.Sprintf("%q", *value))
	}
	canonical := ""
	if id, err := uuid.Parse(ref.ID); err == nil && id.String() == ref.ID {
		switch {
		case ref.IssueKey != "":
			canonical = "dispatch://" + ref.IssueKey + "/" + ref.Kind + "/" + ref.ID
		case ref.Project != "" && ref.Document != "":
			canonical = "dispatch://" + ref.Project + "/artifact/" + ref.Document + "/" + ref.Kind + "/" + ref.ID
		}
	}
	if canonical != *value {
		return nil, true, refuse(fmt.Sprintf("%q", *value))
	}
	item, public, err := readFiledFromItem(ctx, q, project, ref)
	if err != nil {
		return nil, true, err
	}
	if !public {
		return nil, true, refuse(fmt.Sprintf("%q", *value))
	}
	item.ref = canonical
	return item, true, nil
}

type filedFromRow struct {
	issue, project, document *string
	author                   []byte
	createdAt                time.Time
	anchor, owner            *string
	ownerArtifact            *string
}

func readFiledFromItem(ctx context.Context, q queryer, project string, ref text.Ref) (*filedFromItem, bool, error) {
	var statement string
	switch ref.Kind {
	case graphstore.KindAsk:
		statement = `select k.issue_key, coalesce(i.project_key, a.project_key), case when a.issue_key is null then a.slug end,
			k.author, k.created_at, null::text, null::text, null::text
			from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id
			where k.id = $1::uuid`
	case graphstore.KindComment:
		statement = `select c.issue_key, coalesce(i.project_key, owner.project_key), case when owner.issue_key is null then owner.slug end,
			c.author, c.created_at, anchor.ref_key, owner.ref_key, c.artifact_id::text
			from comments c left join issues i on i.key = c.issue_key
			left join artifacts anchor on anchor.id = ` + store.CastableUUID(`c.anchor->>'artifact_id'`) + `
			left join artifacts owner on owner.id = c.artifact_id where c.id = $1::uuid`
	case graphstore.KindMessage:
		statement = `select m.issue_key, i.project_key, null::text, m.author, m.created_at, null::text, null::text, null::text
			from messages m left join issues i on i.key = m.issue_key where m.id = $1::uuid`
	}
	var row filedFromRow
	err := q.QueryRow(ctx, statement, ref.ID).Scan(&row.issue, &row.project, &row.document, &row.author, &row.createdAt,
		&row.anchor, &row.owner, &row.ownerArtifact)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	ownedAsNamed := ref.IssueKey != "" && row.issue != nil && *row.issue == ref.IssueKey ||
		ref.IssueKey == "" && row.issue == nil && row.document != nil && *row.document == ref.Document &&
			row.project != nil && *row.project == ref.Project
	if !ownedAsNamed || row.project == nil || *row.project != project {
		return nil, false, nil
	}
	item := &filedFromItem{kind: ref.Kind, id: ref.ID}
	var nodeProject *string
	var visibility, state string
	err = q.QueryRow(ctx, `select project_key, visibility, state from graph_nodes where kind = $1 and id = $2`,
		ref.Kind, ref.ID).Scan(&nodeProject, &visibility, &state)
	if err == nil {
		return item, nodeProject != nil && *nodeProject == project && visibility == graphstore.VisibilityProject && state != graphstore.StateGone, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, err
	}
	var author model.Actor
	if err := json.Unmarshal(row.author, &author); err != nil {
		return nil, false, err
	}
	switch ref.Kind {
	case graphstore.KindAsk:
		item.nodes = []graphstore.Node{graphstore.AskNode(ref.ID, project, nil, author, row.createdAt)}
	case graphstore.KindMessage:
		item.nodes = []graphstore.Node{graphstore.MessageNode(ref.ID, project, nil, author, row.createdAt)}
	case graphstore.KindComment:
		anchor, owner := "", ""
		if row.anchor != nil {
			anchor = *row.anchor
		}
		if row.owner != nil {
			owner = *row.owner
		}
		if !graphstore.AddressFits(anchor) || !graphstore.AddressFits(owner) {
			return item, true, nil
		}
		column, ownerID := commentEventOwner(model.Comment{IssueKey: row.issue, ArtifactID: row.ownerArtifact})
		var event int64
		err := q.QueryRow(ctx, `select id from events where `+column+` = $1 and type = 'comment.created' and payload->>'id' = $2 order by seq desc limit 1`, ownerID, ref.ID).Scan(&event)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, false, err
		}
		node, tuples := graphstore.CommentFacts(nil, ref.ID, author, row.createdAt, event, anchor, owner, project, nil)
		item.nodes, item.tuples = []graphstore.Node{node}, tuples
		if authors, facts, named := graphstore.AuthorFacts(graphstore.KindComment, ref.ID, author, row.createdAt, event); named {
			for _, written := range authors {
				written.Restates = true
				item.nodes = append(item.nodes, written)
			}
			item.tuples = append(item.tuples, facts...)
		}
	}
	return item, true, nil
}

func stateFiledFromNode(ctx context.Context, tx pgx.Tx, item *filedFromItem) error {
	if item == nil || len(item.nodes) == 0 {
		return nil
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueWrite(b, item.nodes, item.tuples)
		if item.kind == graphstore.KindComment {
			b.Queue("name the filed-from comment's node", `update comments set node_kind = $2, node_address = $1 where id = $1::uuid and node_kind is null`, item.id, graphstore.KindComment)
		}
		return nil
	})
}

// issueRelationFacts waits for the request's issue event; it has no transaction of its own.
type issueRelationFacts struct {
	claims []graphstore.Claim
	tuples []graphstore.Tuple
}

func (f *issueRelationFacts) claim(issue, kind, toKind, toID string, at time.Time) {
	f.claims = append(f.claims, graphstore.Claim{FromKind: graphstore.KindIssue, FromID: issue, Kind: kind, ToKind: toKind, ToID: toID, At: at})
}

func queueIssueRelations(b *store.WriteBatch, facts issueRelationFacts, who model.Actor) error {
	if len(facts.claims) == 0 && len(facts.tuples) == 0 {
		return nil
	}
	for index := range facts.claims {
		facts.claims[index].Who, facts.claims[index].SourceEvent = who, graphstore.LatestEvent
	}
	for index := range facts.tuples {
		facts.tuples[index].Who, facts.tuples[index].SourceEvent = who, graphstore.LatestEvent
	}
	arms, params, err := graphstore.WriteArms(1, nil, facts.tuples, facts.claims)
	if err != nil {
		return err
	}
	b.Queue("state the issue's relations", "with "+arms+"\nselect 1", params...)
	return nil
}

var issueDuplicateOfColumn = `(select held.to_id from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
	`t.from_kind = 'issue' and t.from_id = i.key and t.kind = 'duplicate_of' and t.to_kind = 'issue'`) + `) held where held.asserted order by held.to_id limit 1)`

var issueFiledFromColumn = `(select case held.to_kind
	when 'ask' then ` + filedFromRef("asks", graphstore.KindAsk) + `
	when 'comment' then ` + filedFromRef("comments", graphstore.KindComment) + `
	when 'message' then (select 'dispatch://' || m.issue_key || '/message/' || m.id::text from messages m where m.id = ` + store.CastableUUID(`held.to_id`) + `)
	end from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
	`t.from_kind = 'issue' and t.from_id = i.key and t.kind = 'filed_from' and t.to_kind <> 'value'`) + `) held where held.asserted order by held.to_kind, held.to_id limit 1)`

func filedFromRef(table, kind string) string {
	return `(select coalesce('dispatch://' || item.issue_key || '/` + kind + `/' || item.id::text,
		'dispatch://' || document.project_key || '/artifact/' || document.slug || '/` + kind + `/' || item.id::text)
		from ` + table + ` item left join artifacts document on document.id = item.artifact_id and document.issue_key is null
		where item.id = ` + store.CastableUUID(`held.to_id`) + `)`
}
