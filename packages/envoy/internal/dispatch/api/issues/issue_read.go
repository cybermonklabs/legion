package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) getIssue(w http.ResponseWriter, r *http.Request) {
	if !core.DeclareReadBoundAtCut(w, r, IssueReadAtCutReadBound) {
		httpanswer.DeclareReadBound(w, IssueReadReadBound)
	}
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	var shape core.ReadShape
	parts := everyIssueReadPart
	for _, option := range []struct {
		key, value string
		apply      func()
	}{
		{"referenced_by_count", "none", func() { parts.ReferencedByCount = false }},
		{"artifacts", "documents", func() { parts.documentsOnly = true }},
		{"versions", "latest", func() { parts.Artifacts = issueArtifactsWithLatest }},
	} {
		given, err := issuekit.SingleReadForm(query[option.key], option.key, option.value)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if given {
			option.apply()
			shape.Members = append(shape.Members, core.ReadShapeMember{Name: option.key, Value: option.value})
		}
	}
	core.NoteReadShape(r.Context(), shape)
	trees := texttrees.Wanted(r)
	read, err := s.ReadIssue(r.Context(), who, r.PathValue("key"), trees, parts)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		if err := s.issueAtTheCut(r.Context(), &read, trees); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else if read.Route != nil || IssueClaimSession(read.Claim) != "" {
		roster := s.RouteRosterOrUnknown(r.Context(), []core.RouteAndClaim{{Route: read.Route, Claim: read.Claim}})
		read.IssueRouteReach = roster.Reach(read.Route)
		read.IssueClaimLiveness = roster.ClaimLiveness(read.Claim, time.Now())
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

type IssueReadParts struct {
	Artifacts     issueArtifactsRead `json:"-" dispatch:"private"`
	documentsOnly bool

	Progress bool `json:"-" dispatch:"private"`

	Blocks, openAsks, Children, CommentCount, ConversationNodes, DesignGates, ReferencedByCount, PullRequest, ApprovalGate bool `json:"-" dispatch:"private"`

	// planNeeds reads the issue's stored qualified plan needs; blocks also reads the needs into it.
	PlanNeeds bool `json:"-" dispatch:"private"`
}

type issueArtifactsRead int

const (
	IssueArtifactsUnread issueArtifactsRead = iota
	issueArtifactsWithVersions
	IssueArtifactsWithHeads
	issueArtifactsWithLatest
)

var everyIssueReadPart = IssueReadParts{
	Artifacts: issueArtifactsWithVersions, Progress: true, Blocks: true, PlanNeeds: true, openAsks: true, Children: true,
	CommentCount: true, ConversationNodes: true, DesignGates: true, ReferencedByCount: true, PullRequest: true, ApprovalGate: true,
}

type IssueRead struct {
	Issue               model.Issue                         `json:"-" dispatch:"private"`
	Progress            model.IssueProgress                 `json:"-" dispatch:"private"`
	Blocks              []string                            `json:"-" dispatch:"private"`
	PlanNeeds           *[]model.IssuePlanNeed              `json:"-" dispatch:"private"`
	PlanNeededBy        *[]model.IssuePlanNeed              `json:"-" dispatch:"private"`
	Artifacts           []model.Artifact                    `json:"-" dispatch:"private"`
	Heads               map[string]documentkit.ArtifactHead `json:"-" dispatch:"private"`
	artifactCount       int
	versionCounts       map[string]int
	asks                *asks.Answer
	Children            []model.IssueChild     `json:"-" dispatch:"private"`
	CommentCount        int                    `json:"-" dispatch:"private"`
	ConversationNodes   *bool                  `json:"-" dispatch:"private"`
	DesignGates         []core.IssueDesignGate `json:"-" dispatch:"private"`
	gatedSteps          []string
	ReferencedByCount   int               `json:"-" dispatch:"private"`
	PullRequest         *IssuePullRequest `json:"-" dispatch:"private"`
	RequirementsAsNodes bool              `json:"-" dispatch:"private"`
}

var issueLinksAndMarkStatement = `select
	coalesce((select json_agg(json_build_object('url', l.url, 'kind', l.kind) order by l.url)
		from issue_external_links l where l.issue_key = $1), '[]'::json),
	` + graphstore.RequirementsAsNodesSQL("$1::text")

func (s *Server) ReadIssue(ctx context.Context, who model.Actor, key string, trees bool, requested IssueReadParts) (IssueDetail, error) {
	parts, err := s.ReadIssueParts(ctx, who, key, requested)
	if err != nil {
		return IssueDetail{}, err
	}
	read := IssueDetail{
		Issue: parts.Issue, Blocks: parts.Blocks, PlanNeeds: parts.PlanNeeds, PlanNeededBy: parts.PlanNeededBy,
		Progress: parts.Progress, PullRequest: parts.PullRequest,
		CommentCount: parts.CommentCount, ConversationNodes: parts.ConversationNodes, Children: parts.Children, DesignGates: parts.DesignGates,
		ApprovalGate: parts.ApprovalGate(), RequirementsAsNodes: parts.RequirementsAsNodes,
	}
	if requested.ReferencedByCount {
		read.ReferencedByCount = &parts.ReferencedByCount
	}
	if requested.documentsOnly {
		read.ArtifactCount = &parts.artifactCount
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	documentkit.RegisterApprovalGateTrees(reader, read.ApprovalGate)
	read.Artifacts = documentkit.ArtifactReadsWithVersionCounts(ctx, parts.Artifacts, parts.versionCounts, reader)
	read.OpenAsks = issueOpenAsksOf(parts.asks.Asks, reader)
	if read.Issue.Components.Mode == "none" {
		reader.TextOf(&read.ComponentsReasonTree, read.Issue.Components.Reason)
	}
	reader.Resolve()
	return read, nil
}

func (s *Server) ReadIssueParts(ctx context.Context, who model.Actor, key string, parts IssueReadParts) (IssueRead, error) {
	if parts.ApprovalGate && parts.Artifacts == IssueArtifactsUnread {
		parts.Artifacts = IssueArtifactsWithHeads
	}
	read := IssueRead{asks: &asks.Answer{}}
	var links []model.ExternalLink
	issueCounts := map[string]int{}
	missing := false
	_, atCut := asof.CutFrom(ctx)

	first := &pgx.Batch{}
	boundIssueReadAtCut(ctx, first)
	form, arguments := issueRowReadForm(ctx, key, parts.Progress)
	first.Queue(issuekit.IssueRowStatements[form], arguments...).QueryRow(func(row pgx.Row) error {
		issue, progress, err := form.Scan(row)
		if errors.Is(err, pgx.ErrNoRows) {
			missing = true
			return nil
		}
		read.Issue, read.Progress = issue, progress
		return err
	})
	first.Queue(issueLinksAndMarkStatement, key).QueryRow(func(row pgx.Row) error {
		var raw []byte
		if err := row.Scan(&raw, &read.RequirementsAsNodes); err != nil {
			return err
		}
		return json.Unmarshal(raw, &links)
	})
	switch {
	case parts.Blocks && !atCut:
		restore := store.QueuePlanCacheMode(first, "force_generic_plan")
		first.Queue(issueBlocksAndPlanNeedsStatement, []string{key}, parts.PlanNeeds).QueryRow(func(row pgx.Row) error {
			var needs, neededBy []workflowstore.QualifiedNeedEdge
			if err := row.Scan(&read.Blocks, &needs, &neededBy); err != nil {
				return err
			}
			if parts.PlanNeeds {
				outgoing := planNeedsOf(needs)
				read.PlanNeeds = &outgoing
			}
			incoming := planNeededByOf(neededBy)
			read.PlanNeededBy = &incoming
			return nil
		})
		restore()
	case parts.Blocks:
		first.Queue(issueBlocksStatementAtCut, key).QueryRow(func(row pgx.Row) error {
			return row.Scan(&read.Blocks)
		})
	case parts.PlanNeeds && !atCut:
		first.Queue(workflowstore.QualifiedNeedsOfStatement, []string{key}).Query(func(rows pgx.Rows) error {
			edges, err := workflowstore.ScanQualifiedNeedEdges(rows)
			needs := planNeedsOf(edges)
			read.PlanNeeds = &needs
			return err
		})
	}
	if parts.Artifacts != IssueArtifactsUnread {
		statement := documentkit.IssueArtifactsStatement
		if parts.documentsOnly {
			statement = issueDocumentsStatement
			first.Queue(issueArtifactCountStatement, key).QueryRow(func(row pgx.Row) error {
				return row.Scan(&read.artifactCount)
			})
		}
		first.Queue(statement, key).Query(func(rows pgx.Rows) error {
			scanned, err := documentkit.CollectArtifacts(rows)
			read.Artifacts = scanned
			return err
		})
	}
	if parts.openAsks {
		var err error
		if read.asks, err = s.AskReads().Queue(ctx, first, asks.Reader{Who: who}, asks.OfIssue(key, asks.StateOpen, nil)); err != nil {
			return IssueRead{}, err
		}
	}
	if parts.Children {
		statement, arguments := issueChildrenRead(ctx, key)
		first.Queue(statement, arguments...).Query(func(rows pgx.Rows) error {
			scanned, err := scanIssueChildren(rows)
			read.Children = scanned
			return err
		})
	}
	if parts.PullRequest && !atCut {
		first.Queue(issuePullRequestStatement, key).QueryRow(func(row pgx.Row) error {
			pullRequest, err := scanIssuePullRequest(row)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			read.PullRequest = pullRequest
			return err
		})
	}
	if parts.DesignGates && !atCut {
		first.Queue(core.IssueDesignGatesStatement, key, model.GatedStepsKnown).Query(func(rows pgx.Rows) error {
			scanned, err := core.ScanIssueDesignGates(rows)
			read.DesignGates = scanned
			return err
		})
	}
	if parts.ApprovalGate {
		first.Queue(issueGatedStepsStatement, key).Query(func(rows pgx.Rows) error {
			steps, err := scanIssueGatedSteps(rows)
			read.gatedSteps = steps
			return err
		})
	}
	switch {
	case parts.ConversationNodes && !atCut:
		viewer, held := core.ViewerFrom(ctx)
		if !held {
			viewer = *model.ServerViewer
		}
		first.Queue(issueCommentCountAndConversationNodesStatement, key, refs.VisibilityArg(who), access.VisibilityArgument(viewer)).QueryRow(func(row pgx.Row) error {
			var held bool
			if err := row.Scan(&read.CommentCount, &held); err != nil {
				return err
			}
			read.ConversationNodes = &held
			return nil
		})
	case parts.CommentCount:
		first.Queue(issueCommentCountStatement, key).QueryRow(func(row pgx.Row) error {
			return row.Scan(&read.CommentCount)
		})
	}
	if parts.ReferencedByCount && !atCut {
		store.QueueLocalSetting(first, "plan_cache_mode", "force_custom_plan")
		store.QueueLocalSetting(first, "work_mem", "8MB")
		if err := refs.QueueBacklinkCounts(ctx, first, who, "issue", []string{key}, issueCounts); err != nil {
			return IssueRead{}, err
		}
	}
	if err := s.Deps.Store.Pool.SendBatch(ctx, first).Close(); err != nil {
		return IssueRead{}, err
	}
	if missing {
		return IssueRead{}, pgx.ErrNoRows
	}
	read.Issue.ExternalLinks = links
	core.WithholdPriorities(ctx, &read.Issue.Advances, &read.Issue.AdvancesRevision)
	read.ReferencedByCount = issueCounts[read.Issue.Key]
	projection := core.IssueKeyProjection{
		Lists:    []*[]string{&read.Issue.BlockedBy, &read.Issue.Needs, &read.Issue.UnmetBlockers, &read.Blocks},
		Children: &read.Children,
	}
	if err := projection.Apply(ctx, s.Deps.Store.Pool, false); err != nil {
		return IssueRead{}, err
	}
	if err := withoutUnseenPlanNeeds(ctx, s.Deps.Store.Pool, read.PlanNeeds, read.PlanNeededBy); err != nil {
		return IssueRead{}, err
	}

	if err := s.readIssueDetails(ctx, who, &read, parts.Artifacts, parts.Children && !atCut); err != nil {
		return IssueRead{}, err
	}
	return read, nil
}

const issueReadAtCutStatementTimeout = 140 * time.Second

func boundIssueReadAtCut(ctx context.Context, b *pgx.Batch) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		b.Queue(store.StatementTimeoutSetting(issueReadAtCutStatementTimeout))
	}
}

// readIssueDetails reads, in one batch, the details of what the first batch listed: the
// artifacts' versions or heads, the asks' details, and, where childPlanNeeds is set, the stored
// qualified plan needs of the children.
func (s *Server) readIssueDetails(ctx context.Context, who model.Actor, read *IssueRead, artifacts issueArtifactsRead, childPlanNeeds bool) error {
	batch := &pgx.Batch{}
	listed := documentkit.ArtifactPointers(read.Artifacts)
	var applyArtifacts func()
	switch artifacts {
	case IssueArtifactsWithHeads:
		read.Heads = make(map[string]documentkit.ArtifactHead, len(listed))
		applyArtifacts = documentkit.QueueArtifactHeads(ctx, batch, listed, read.Heads)
	case issueArtifactsWithLatest:
		read.versionCounts = make(map[string]int, len(listed))
		applyArtifacts = documentkit.QueueLatestArtifactDetails(ctx, batch, listed, read.versionCounts)
	default:
		applyArtifacts = core.QueueArtifactDetails(ctx, batch, listed)
	}
	applyAsks := s.AskReads().QueueBeside(ctx, batch, who, read.asks)
	applyChildPlanNeeds := func() error { return nil }
	if childPlanNeeds && len(read.Children) > 0 {
		applyChildPlanNeeds = queueChildPlanNeeds(ctx, s.Deps.Store.Pool, batch, read.Children)
	}
	if batch.Len() == 0 {
		return nil
	}
	if err := s.Deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	applyArtifacts()
	if err := applyAsks(); err != nil {
		return err
	}
	return applyChildPlanNeeds()
}

func issueOpenAsksOf(listed []asks.Shown, reader *texttrees.Reader) []IssueOpenAsk {
	openAsks := make([]IssueOpenAsk, len(listed))
	for index, read := range listed {
		openAsks[index].ShapedAsk.Ask, openAsks[index].LastReply = read.Wire(), read.LastReply
		reader.ShapeAsk(&openAsks[index].ShapedAsk)
	}
	return openAsks
}

func issueRowReadForm(ctx context.Context, key string, progress bool) (issuekit.IssueRowForm, []any) {
	form, arguments := issuekit.IssueRowFormAt(ctx, progress), []any{key}
	if core.JudgeCalls(ctx) {
		form.Eligibility = false
	}
	if viewer, held := core.ViewerFrom(ctx); held && !access.SeesEveryRow(viewer) {
		form.Visible = true
		arguments = append(arguments, access.VisibilityArgument(viewer))
	}
	return form, arguments
}

var issueBlocksStatementAtCut = issueBlocksSelect(issuekit.IssueCandidates(asof.IssuesNamingBlocker(`$1`)) + `
		cross join lateral (
			select l.issue_key from issue_links l
			where l.issue_key = candidate.candidate_key and l.target_key = $1 and l.kind = 'blocked_by' offset 0
		) l`)

var issueBlocksAndPlanNeedsStatement = `
	select (` + issueBlocksSelect(`issue_links where target_key = ($1::text[])[1] and kind = 'blocked_by'`) + `),
	       case when $2::boolean then ` + issuePlanNeedEdgesJSON(workflowstore.QualifiedNeedsOfStatement) + ` else '[]'::jsonb end,
	       ` + issuePlanNeedEdgesJSON(workflowstore.QualifiedNeedsIntoStatement)

func issuePlanNeedEdgesJSON(statement string) string {
	return `(select coalesce(jsonb_agg(to_jsonb(edge) order by waiter collate "C", target collate "C", task collate "C", reference collate "C"), '[]'::jsonb)
		from (` + statement + `) edge)`
}

func issueBlocksSelect(from string) string {
	return `
		select coalesce(array_agg(issue_key order by issue_key), '{}')
		from ` + from + `
	`
}

const issueCommentCountStatement = `select count(*) from comments where issue_key = $1`

var issueCommentCountAndConversationNodesStatement = `select (` + issueCommentCountStatement + `), ` + issuetree.ConversationHoldsNodeSQL

const issuePullRequestStatement = `
		select repo, number, state, url from pull_request_heads
		where issue_key = $1
		order by case state when 'open' then 0 when 'merged' then 1 else 2 end, ` + delivery.NewestMergeFirst + `
		limit 1
	`

func scanIssuePullRequest(row pgx.Row) (*IssuePullRequest, error) {
	var pullRequest IssuePullRequest
	if err := row.Scan(&pullRequest.Repo, &pullRequest.Number, &pullRequest.State, &pullRequest.URL); err != nil {
		return nil, err
	}
	if pullRequest.URL == "" {
		pullRequest.URL = "https://github.com/" + pullRequest.Repo + "/pull/" + strconv.Itoa(pullRequest.Number)
	}
	return &pullRequest, nil
}

var (
	issueChildrenStatement          = issueChildrenNow(``)
	issueChildrenStatementAtCut     = issueChildrenAtCut(``)
	seenIssueChildrenStatement      = issueChildrenNow(` and ` + access.ProjectClause("project_key", "$2"))
	seenIssueChildrenStatementAtCut = issueChildrenAtCut(` and ` + access.ProjectClause("c.project_key", "$2"))
)

func issueChildrenNow(seen string) string {
	return issueChildrenSelect(`issues where parent_key = $1`+seen, `subtree s
			join lateral (
				select key, status, updated_at
				from issues where parent_key = s.key`+seen+`
				offset 0
			) i on true`,
		`issues i join rollup r on r.root = i.key`, `where i.parent_key = $1 `)
}

func issueChildrenAtCut(seen string) string {
	return issueChildrenSelect(
		issuekit.IssueCandidateChildren(`$1`, `c.key, c.status, c.updated_at`, `c`, seen),
		`subtree s
			cross join lateral `+issuekit.IssueCandidateChildren(`s.key`, `c.key, c.status, c.updated_at`, `i`, seen),
		`rollup r
		cross join lateral (select c.key, c.title, c.status, c.claimed_by, c.claimed_at from issues c where c.key = r.root and c.parent_key = $1 offset 0) i`,
		``)
}

func issueChildrenRead(ctx context.Context, key string) (string, []any) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return core.HeldStatement(ctx, issueChildrenStatementAtCut, seenIssueChildrenStatementAtCut, key)
	}
	return core.HeldStatement(ctx, issueChildrenStatement, seenIssueChildrenStatement, key)
}

func issueChildrenSelect(children, step, answers, answered string) string {
	return `
		with recursive subtree as (
			select key as root, key, 1 as depth, status, updated_at from ` + children + `
			union
			select s.root, i.key, s.depth + 1, i.status, i.updated_at
			from ` + step + `
			where s.depth < ` + core.ParentDepthCapSQL + `
		), rollup as (
			select s.root,
			       count(distinct s.key) as total,
			       count(distinct s.key) filter (where s.status = 'done') as done,
			       max(s.updated_at) as active_at
			from subtree s
			group by s.root
		)
		select i.key, i.title, i.status, r.done, r.total, r.active_at,
		       ` + issuekit.IssueRowLinksColumn + `,
		       blockers.keys, blockers.details,
		       ` + issuekit.IssueClaimColumns + `
		from ` + answers + `
		left join lateral (
			select array_agg(l.target_key order by l.target_key) as keys,
			       coalesce(json_agg(json_build_object('key', b.key, 'title', b.title, 'status', b.status)
			                         order by b.key) filter (where b.key is not null), '[]') as details
			from issue_links l
			left join lateral (
				select b.key, b.title, b.status from issues b
				where b.key = l.target_key offset 0
			) b on true
			where l.issue_key = i.key and l.kind = 'blocked_by'
		) blockers on true
		` + answered + `order by i.key
	`
}

func scanIssueChildren(rows pgx.Rows) ([]model.IssueChild, error) {
	children := []model.IssueChild{}
	for rows.Next() {
		var child model.IssueChild
		var links, blockers []byte
		var claim issuekit.ClaimScan
		targets := []any{&child.Key, &child.Title, &child.Status,
			&child.SubtreeDone, &child.SubtreeTotal, &child.ActiveAt, &links, &child.Needs, &blockers}
		if err := rows.Scan(append(targets, claim.Targets()...)...); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(links, &child.ExternalLinks); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(blockers, &child.Blockers); err != nil {
			return nil, fmt.Errorf("decode issue %s blockers: %w", child.Key, err)
		}
		claimed, err := claim.Resolve(child.Key)
		if err != nil {
			return nil, err
		}
		child.Claim = claimed
		children = append(children, child)
	}
	return children, rows.Err()
}

type IssueDetail struct {
	model.Issue
	Blocks []string `json:"blocks,omitzero"`
	// PlanNeeds is the issue's stored qualified plan needs into other issues and PlanNeededBy the
	// other issues' stored qualified plan needs into it, each as model.IssuePlanNeed names them and
	// in the order workflowstore.QualifiedNeedsOf and QualifiedNeedsInto answer them, less those
	// whose far-end issue the caller cannot see; nil, and left out, where the read read none.
	PlanNeeds    *[]model.IssuePlanNeed `json:"plan_needs,omitempty"`
	PlanNeededBy *[]model.IssuePlanNeed `json:"plan_needed_by,omitempty"`
	model.IssueRouteReach
	model.IssueClaimLiveness
	Progress             model.IssueProgress             `json:"progress"`
	PullRequest          *IssuePullRequest               `json:"pull_request,omitzero"`
	ApprovalGate         []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	CommentCount         int                             `json:"comment_count,omitempty"`
	ConversationNodes    *bool                           `json:"conversation_nodes,omitempty"`
	RequirementsAsNodes  bool                            `json:"requirements_as_nodes"`
	Artifacts            []documentkit.ArtifactRead      `json:"artifacts"`
	ArtifactCount        *int                            `json:"artifact_count,omitempty"`
	OpenAsks             []IssueOpenAsk                  `json:"open_asks"`
	Children             []model.IssueChild              `json:"children"`
	DesignGates          []core.IssueDesignGate          `json:"design_gates"`
	ReferencedByCount    *int                            `json:"referenced_by_count"`
	ComponentsReasonTree displaymodel.DisplayTree        `json:"components_reason_tree,omitempty"`
}

type IssuePullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state" enum:"open,merged,closed"`
	URL    string `json:"url"`
}

type IssueOpenAsk struct {
	displaymodel.ShapedAsk
	LastReply *model.AskLastReply `json:"last_reply"`
}
