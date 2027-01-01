package issuekit

import (
	"context"
	"encoding/json"

	"fmt"

	"slices"

	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func IssueStatusOrderSQL(column string, placeOutside bool) string {
	var order strings.Builder
	order.WriteString("case " + column)
	for index, status := range model.IssueStatuses {
		fmt.Fprintf(&order, "\n\t\twhen '%s' then %d", status, index+1)
	}
	if placeOutside {
		fmt.Fprintf(&order, "\n\t\telse %d", IssueStatusOutsidePlace)
	}
	order.WriteString("\n\t\tend")
	return order.String()
}

var IssueStatusOutsidePlace = len(model.IssueStatuses) + 1

var IssueStatusCase = IssueStatusOrderSQL("i.status", false)

const IssueClaimColumns = `i.claimed_by, i.claimed_at`

const IssueProgressColumns = `i.tasks_done, i.tasks_total, coalesce(progress.children_done, 0), coalesce(progress.children_total, 0)`

const IssueProgressColumnsUnread = `null::integer, null::integer, 0::bigint, 0::bigint`

const IssueProgressLateral = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c where c.parent_key = i.key
	) progress on true`

var IssueProgressLateralAtCut = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from ` + IssueCandidateChildren(`i.key`, `c.status`, `c`, ``) + `
	) progress on true`

func IssueCandidates(candidates string) string {
	return `(select distinct n.issue_key as candidate_key from (` + candidates + `) n) candidate`
}

func IssueCandidateChildren(parent, columns, alias, seen string) string {
	return IssueCandidates(asof.IssuesNamingParent(parent)) + `
		cross join lateral (select ` + columns + ` from issues c where c.key = candidate.candidate_key and c.parent_key = ` + parent + seen + ` offset 0) ` + alias
}

const IssueAdvancesColumns = `coalesce(advances.ids, '{}'), coalesce(advances.revision, 0), coalesce(advances.inherited, '{}')`

var IssueAdvancesTerms = prioritystore.AdvancesTermsJoining(issueAdvancesWalk, prioritystore.AdvancesLiveJoin)

var issueAdvancesTermsAtCut = prioritystore.AdvancesTermsJoining(issueAdvancesWalk, IssueAdvancesLiveAtCut)

const IssueAdvancesLiveAtCut = `priorities_live_at_cut live on live.id = cu.to_id`

var issueAdvancesWalk = `advances_chain as (
		select s.key as start, s.key as issue_key, 0 as depth
		from subjects s
		union all
		select c.start, p.parent_key, c.depth + 1
		from advances_chain c join issues p on p.key = c.issue_key
		where p.parent_key is not null and c.depth < ` + core.ParentDepthCapSQL + `
	)`

const PrioritiesLiveAtCutTerm = `priorities_live_at_cut as (
		select stated.id from (
			select distinct on (t.from_id) t.from_id as id, t.to_id as state
			from priority_tuples t
			where t.from_kind = '` + prioritystore.KindPriority + `' and t.kind = '` + prioritystore.AttributeState + `'
				and t.to_kind = '` + prioritystore.KindValue + `'
			order by t.from_id, t.seq desc
		) stated
		where stated.state = '` + prioritystore.StateLive + `'
	)`

const IssueAdvancesJoin = `left join advances on advances.issue_key = i.key`

const CancelledCloseSequence = `case when i.status = 'done' then coalesce((
	select case when e.payload #>> '{close,disposition}' = 'cancelled' then e.seq else 0 end
	from events e where e.issue_key = i.key and e.type = 'issue.closed' and e.seq <= i.last_seq
	order by e.seq desc limit 1
), 0) else 0 end`

type ClaimScan struct {
	Actor []byte     `json:"-" dispatch:"private"`
	At    *time.Time `json:"-" dispatch:"private"`
}

func (c *ClaimScan) Targets() []any { return []any{&c.Actor, &c.At} }

func (c *ClaimScan) Resolve(key string) (*model.IssueClaim, error) {
	return c.ResolveWith(key, nil)
}

func (c *ClaimScan) ResolveWith(key string, actors ActorDecodeCache) (*model.IssueClaim, error) {
	if len(c.Actor) == 0 || c.At == nil {
		return nil, nil
	}
	actor, err := actors.Decode(c.Actor)
	if err != nil {
		return nil, fmt.Errorf("decode issue %s claim actor: %w", key, err)
	}
	claim := model.IssueClaim{At: *c.At}
	if actor != nil {
		claim.Actor = *actor
	}
	return &claim, nil
}

type ProgressScan struct {
	TasksDone, TasksTotal       *int `json:"-" dispatch:"private"`
	ChildrenDone, ChildrenTotal int  `json:"-" dispatch:"private"`
}

func (p *ProgressScan) Targets() []any {
	return []any{&p.TasksDone, &p.TasksTotal, &p.ChildrenDone, &p.ChildrenTotal}
}

func (p *ProgressScan) Resolve() model.IssueProgress {
	var progress model.IssueProgress
	if p.TasksTotal != nil && *p.TasksTotal > 0 {
		progress.Tasks = &model.ProgressCount{Done: *p.TasksDone, Total: *p.TasksTotal}
	}
	if p.ChildrenTotal > 0 {
		progress.Children = &model.ProgressCount{Done: p.ChildrenDone, Total: p.ChildrenTotal}
	}
	return progress
}

type AdvancesScan struct {
	Ids       []string `json:"-" dispatch:"private"`
	Revision  int64    `json:"-" dispatch:"private"`
	Inherited []string `json:"-" dispatch:"private"`
}

func (a *AdvancesScan) Targets() []any { return []any{&a.Ids, &a.Revision, &a.Inherited} }

func (a *AdvancesScan) Resolve() []model.IssueAdvance {
	if len(a.Ids) > 1 {
		slices.Sort(a.Ids)
	}
	if len(a.Inherited) > 1 {
		slices.Sort(a.Inherited)
	}
	entries := make([]model.IssueAdvance, 0, len(a.Ids)+len(a.Inherited))
	own, inherited := a.Ids, a.Inherited
	for len(own) > 0 || len(inherited) > 0 {
		if len(own) > 0 && (len(inherited) == 0 || own[0] <= inherited[0]) {
			if len(inherited) > 0 && inherited[0] == own[0] {
				inherited = inherited[1:]
			}
			entries = append(entries, model.IssueAdvance{ID: own[0], Inherited: false})
			own = own[1:]
			continue
		}
		entries = append(entries, model.IssueAdvance{ID: inherited[0], Inherited: true})
		inherited = inherited[1:]
	}
	return entries
}

func LabelKey(label string) string {
	return strings.Map(LeastFold, label)
}

func LeastFold(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return least
}

func normalizeIssueLabels(values []string) ([]string, error) {
	return NormalizeLabels(values, callerLabelLimit)
}

type labelLimit func(key string) (units int, counted bool)

func callerLabelLimit(string) (int, bool) {
	return contracts.IssueLabelMax, true
}

func NormalizeLabels(values []string, limit labelLimit) ([]string, error) {
	counted := 0
	for _, value := range values {
		if _, counts := limit(strings.ToLower(strings.TrimSpace(value))); counts {
			counted++
		}
	}
	if counted > contracts.MaxIssueLabels {
		return nil, apiform.CountExceeded(apicode.LabelsInput, "labels", counted, contracts.MaxIssueLabels)
	}
	labels := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		label := strings.TrimSpace(value)
		units, _ := limit(strings.ToLower(label))
		if length := text.Units16(label); length == 0 || (units > 0 && length > units) {
			return nil, core.Errorf(apicode.LabelsInput, "each label must be 1 to %d characters", units)
		}
		key := LabelKey(label)
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		labels = append(labels, label)
	}
	return labels, nil
}

type ActorDecodeCache map[string]*model.Actor

func (c ActorDecodeCache) Decode(raw []byte) (*model.Actor, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if c != nil {
		if cached, ok := c[string(raw)]; ok {
			return cloneActor(cached), nil
		}
	}
	var decoded *model.Actor
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	if c != nil {
		c[string(raw)] = decoded
	}
	return cloneActor(decoded), nil
}

type ownedActor struct {
	actor  model.Actor
	origin model.ActorOrigin
	act    model.ActorAct
}

func cloneActor(src *model.Actor) *model.Actor {
	if src == nil {
		return nil
	}
	buf := &ownedActor{actor: *src}
	if src.Origin != nil {
		buf.origin = *src.Origin
		buf.actor.Origin = &buf.origin
	}
	if src.Owner != nil {
		owner := *src.Owner
		buf.actor.Owner = &owner
	}
	if src.Service != nil {
		service := *src.Service
		buf.actor.Service = &service
	}
	if src.Project != nil {
		project := *src.Project
		buf.actor.Project = &project
	}
	if src.Act != nil {
		buf.act = *src.Act
		if src.Act.Scopes != nil {
			buf.act.Scopes = slices.Clone(src.Act.Scopes)
		}
		buf.actor.Act = &buf.act
	}
	if src.Credential != nil {
		credential := *src.Credential
		credential.Scopes = slices.Clone(src.Credential.Scopes)
		credential.Projects = slices.Clone(src.Credential.Projects)
		credential.LostProjects = slices.Clone(src.Credential.LostProjects)
		if src.Credential.CI != nil {
			run := *src.Credential.CI
			credential.CI = &run
		}
		buf.actor.Credential = &credential
	}
	if src.Viewer != nil {
		viewer := *src.Viewer
		viewer.Sees = slices.Clone(src.Viewer.Sees)
		viewer.Lists = slices.Clone(src.Viewer.Lists)
		viewer.Issued = slices.Clone(src.Viewer.Issued)
		buf.actor.Viewer = &viewer
	}
	return &buf.actor
}

func SingleReadForm(values []string, key, value string) (bool, error) {
	switch {
	case len(values) == 0:
		return false, nil
	case len(values) == 1 && values[0] == value:
		return true, nil
	}
	return false, core.Errorf(apicode.InvalidQuery, "%s must be given once, as %s", key, value)
}

func (s *Server) LoadIssue(ctx context.Context, q core.Queryer, key string) (model.Issue, error) {
	issue, _, err := s.LoadIssueWithProgress(ctx, q, key)
	return issue, err
}

func (s *Server) loadIssues(ctx context.Context, q core.Queryer, keys []string) (map[string]model.Issue, error) {
	issues := make(map[string]model.Issue, len(keys))
	err := readIssueRows(ctx, q, issueRowsStatement, keys, func(issue model.Issue) { issues[issue.Key] = issue })
	return issues, err
}

func loadIssueEventPayloads(ctx context.Context, q core.Queryer, keys []string) (map[string]model.IssueEventPayload, error) {
	payloads := make(map[string]model.IssueEventPayload, len(keys))
	var ancestors []string
	err := readIssueRows(ctx, q, issueEventRowsStatement, keys, func(issue model.Issue) {
		payload := model.NewIssueEventPayload(issue, model.ReferenceChanges{})
		payload.Ancestors = ancestors
		if payload.Ancestors == nil {
			payload.Ancestors = []string{}
		}
		payloads[issue.Key] = payload
	}, &ancestors)
	return payloads, err
}

func readIssueRows(ctx context.Context, q core.Queryer, statement string, keys []string, each func(model.Issue), extra ...any) error {
	if len(keys) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, statement, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	var links []byte
	columns := append([]any{&links}, extra...)
	for rows.Next() {
		issue, _, err := ScanIssueRow(rows, columns...)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(links, &issue.ExternalLinks); err != nil {
			return fmt.Errorf("decode the external links of %s: %w", issue.Key, err)
		}
		each(issue)
	}
	return rows.Err()
}

type IssueRowForm struct {
	Progress, AtCut, Visible, Eligibility bool
}

var IssueRowStatements = func() map[IssueRowForm]string {
	const forms = 1 << 4
	statements := make(map[IssueRowForm]string, forms)
	for bits := range forms {
		form := IssueRowForm{Progress: bits&1 != 0, AtCut: bits&2 != 0, Visible: bits&4 != 0, Eligibility: bits&8 != 0}
		progress := IssueProgressLateral
		if form.AtCut {
			progress = IssueProgressLateralAtCut
		}
		if !form.Progress {
			progress = ""
		}
		extra, viewerParam := "", ""
		if form.Eligibility {
			extra = `,
		       ` + store.IssueUnmetBlockersOf("i.key")
		}
		if form.Visible {
			viewerParam = "$2"
		}
		const subjects = `select $1::text as key`
		const where = `i.key = $1`
		if form.AtCut {
			statements[form] = issueRowSelectWithTerms(issueRowSharedHistoricalTerms, extra, where, progress, true, viewerParam)
		} else {
			statements[form] = IssueRowSelectForViewer(subjects, extra, where, IssueAdvancesTerms, core.IssueComponentsTerms, progress, false, viewerParam)
		}
	}
	return statements
}()

const issueRowHistoricalChain = "issue_read_chain"

var issueRowSharedHistoricalTerms = "\n\t\twith recursive " +
	refs.IssueChainTermByKey(issueRowHistoricalChain, `issues i where i.key = $1`, nil) + ",\n\t\t" +
	PrioritiesLiveAtCutTerm + ",\n\t\t" +
	prioritystore.AdvancesTermsJoining(prioritystore.AdvancesChainOf(issueRowHistoricalChain), IssueAdvancesLiveAtCut) + ",\n\t\t" +
	IssueComponentsTermsAtCutOver(refs.IssueComponentOwnerTermsByKey(refs.IssueComponentChainOn(issueRowHistoricalChain))) + ",\n\t\t" +
	refs.IssueRepoTermsOn(issueRowHistoricalChain) + ",\n\t\t" + refs.IssuePriorityTermsOn(issueRowHistoricalChain)

func IssueRowFormAt(ctx context.Context, progress bool) IssueRowForm {
	_, atCut := asof.CutFrom(ctx)
	return IssueRowForm{Progress: progress, AtCut: atCut, Eligibility: core.ContextAPIVersion(ctx) == core.ApiV2}
}

func (form IssueRowForm) Scan(row pgx.Row) (model.Issue, model.IssueProgress, error) {
	if !form.Eligibility {
		return ScanIssueRow(row)
	}
	var unmet []string
	issue, progress, err := ScanIssueRow(row, &unmet)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.IssueEligibility = model.NewIssueEligibility(unmet)
	return issue, progress, nil
}

var issueRowsStatement = issueRowSelect(`select unnest($1::text[]) as key`, `,
		       `+IssueRowLinksColumn, `i.key = any($1::text[])`, IssueAdvancesTerms, core.IssueComponentsTerms, IssueProgressLateral, false)

var issueEventRowsStatement = issueRowSelect(`select unnest($1::text[]) as key`, `,
		       `+IssueRowLinksColumn+`,
		       `+refs.IssueAncestorsTerm("i.parent_key"), `i.key = any($1::text[])`, IssueAdvancesTerms, core.IssueComponentsTerms, IssueProgressLateral, false)

const IssueRowLinksColumn = `coalesce((select json_agg(json_build_object('url', l.url, 'kind', l.kind) order by l.url)
		                 from issue_external_links l where l.issue_key = i.key), '[]')`

func issueRowSelect(subjects, extra, where, advances, components, progress string, atCut bool) string {
	return IssueRowSelectForViewer(subjects, extra, where, advances, components, progress, atCut, "")
}

func IssueRowSelectForViewer(subjects, extra, where, advances, components, progress string, atCut bool, viewerParam string) string {
	terms := IssueRowCTEsStart + subjects + `),
		` + advances + `,
		` + components + IssueRowCTEsEnd
	return issueRowSelectWithTerms(terms, extra, where, progress, atCut, viewerParam)
}

func issueRowSelectWithTerms(terms, extra, where, progress string, atCut bool, viewerParam string) string {
	progressColumns := IssueProgressColumnsUnread
	if progress != "" {
		progressColumns = IssueProgressColumns
	}
	parent, priority := "i.parent_key", refs.IssuePriorityColumns
	if viewerParam != "" {
		parent = visibleIssueKeyColumn(parent, viewerParam)
		priority = refs.IssuePriorityResolved + ", " + visibleIssueKeyColumn(refs.IssuePrioritySource, viewerParam)
	}
	return terms + IssueRowColumns(parent, priority, atCut) + progressColumns +
		IssueRowColumnsAfterProgress + extra + IssueRowFrom + progress + IssueRowJoins + where + "\n\t"
}

const IssueRowCTEsStart = `
		with recursive subjects as (`

var IssueRowCTEsEnd = `,
		` + refs.IssueRepoTerms + `,
		` + refs.IssuePriorityTerms

const issueRowColumnsBeforeParent = `
		select i.key, i.project_key, i.number, i.title, i.status, i.priority, i.rank, i.labels, `

var issueRowColumnsAfterParent = `,
		       coalesce((select array_agg(l.target_key order by l.target_key) from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'), '{}'),
		       ` + IssueAdvancesColumns + `,
		       `

const issueRowColumnsAfterPriority = `,
		       i.assignee, i.route, i.created_by, i.created_at, i.updated_at, i.closed_at,
		       coalesce((select a.id::text from artifacts a where a.issue_key = i.key and a.is_primary), ''),
		       `

var issueRowColumnsAfterDecisions = `), ''), -- kept for one release: compat-objects
		       i.last_seq, ` + store.IssueRankRevisionOf("i.key") + `, ` + IssueClaimColumns + `,
		       `

func IssueRowColumns(parent, priority string, atCut bool) string {
	return issueRowColumnsBeforeParent + parent + issueRowColumnsAfterParent + priority + issueRowColumnsAfterPriority +
		issueRowRoleDocument(model.ArtifactRoleVerification, atCut) + `,
		       ` + issueRowRoleDocument(model.ArtifactRolePlan, atCut) + `,
		       coalesce((select a.id::text ` + refs.DecisionsDocumentOf("i.key", atCut) + issueRowColumnsAfterDecisions
}

func issueRowRoleDocument(role string, atCut bool) string {
	document := documentkit.RoleDocumentFrom("a", "", "i.key", role) + documentkit.RoleHolderFirst
	if atCut {
		document = ` from artifacts a where a.issue_key = i.key and ` + inboxsql.DocumentRolePredicate("a", role)
	}
	return `coalesce((select a.id::text` + document + `), '')`
}

var IssueRowColumnsAfterProgress = `,
		       ` + IssueComponentsColumns + `,
		       ` + refs.IssueRepoColumns + `, to_char(i.due_date, 'YYYY-MM-DD'), ` + CancelledCloseSequence

const IssueRowFrom = `
		from issues i
		`

var IssueRowJoins = `
		` + IssueAdvancesJoin + `
		` + core.IssueComponentsJoin + `
		` + refs.IssueRepoJoin + `
		` + refs.IssuePriorityJoin + `
		where `

const IssueExternalLinksStatement = `select url, kind from issue_external_links where issue_key = $1 order by url`

func ScanIssueRow(row pgx.Row, extra ...any) (model.Issue, model.IssueProgress, error) {
	var issue model.Issue
	var createdBy []byte
	var components ComponentsScan
	var claim ClaimScan
	var progress ProgressScan
	var repo core.RepoScan
	var advances AdvancesScan
	targets := []any{
		&issue.Key, &issue.Project, &issue.Number, &issue.Title, &issue.Status, &issue.Priority, &issue.Rank, &issue.Labels,
		&issue.Parent, &issue.BlockedBy,
	}
	targets = append(targets, advances.Targets()...)
	targets = append(targets, &issue.ResolvedPriority, &issue.PriorityFrom)
	targets = append(targets,
		&issue.Assignee, &issue.Route, &createdBy, &issue.CreatedAt, &issue.UpdatedAt, &issue.ClosedAt,
		&issue.PrimaryArtifactID, &issue.VerificationArtifactID, &issue.PlanArtifactID, &issue.DecisionsArtifactID, &issue.LastSeq, &issue.RankRevision,
	)
	targets = append(targets, claim.Targets()...)
	targets = append(targets, progress.Targets()...)
	targets = append(targets, components.Targets()...)
	targets = append(targets, repo.Targets()...)
	targets = append(targets, &issue.DueDate, &issue.CancelledCloseSeq)
	if err := row.Scan(append(targets, extra...)...); err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	own, resolvedRepo, err := repo.Resolve(issue.Key)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.Repo, issue.ResolvedRepo = own, resolvedRepo
	model.NormalizeIssueDependencies(&issue.BlockedBy, &issue.Needs)
	issue.Advances = advances.Resolve()
	issue.AdvancesRevision = advances.Revision
	issue.Components = components.Resolve(issue.Key)
	resolved, err := claim.Resolve(issue.Key)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.Claim = resolved
	if err := json.Unmarshal(createdBy, &issue.CreatedBy); err != nil {
		return model.Issue{}, model.IssueProgress{}, fmt.Errorf("decode issue actor: %w", err)
	}
	return issue, progress.Resolve(), nil
}

func ScanExternalLinks(rows pgx.Rows) ([]model.ExternalLink, error) {
	links := []model.ExternalLink{}
	for rows.Next() {
		var link model.ExternalLink
		if err := rows.Scan(&link.URL, &link.Kind); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return links, nil
}

func (s *Server) LoadIssueWithProgress(ctx context.Context, q core.Queryer, key string) (model.Issue, model.IssueProgress, error) {
	return LoadIssueForm(ctx, q, key, IssueRowFormAt(ctx, true))
}

func LoadIssueForm(ctx context.Context, q core.Queryer, key string, form IssueRowForm) (model.Issue, model.IssueProgress, error) {
	issue, progress, err := form.Scan(q.QueryRow(ctx, IssueRowStatements[form], key))
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	rows, err := q.Query(ctx, IssueExternalLinksStatement, key)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	defer rows.Close()
	links, err := ScanExternalLinks(rows)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.ExternalLinks = links
	return issue, progress, nil
}

var IssueRowAdvancesTermsAtCut = PrioritiesLiveAtCutTerm + `,
		` + issueAdvancesTermsAtCut

var IssueRowStatementsBeforeSharedAncestry = func() map[IssueRowForm]string {
	const forms = 1 << 4
	statements := make(map[IssueRowForm]string, forms)
	for bits := range forms {
		form := IssueRowForm{Progress: bits&1 != 0, AtCut: bits&2 != 0, Visible: bits&4 != 0, Eligibility: bits&8 != 0}
		advances, components, progress := IssueAdvancesTerms, core.IssueComponentsTerms, IssueProgressLateral
		if form.AtCut {
			advances, components, progress = IssueRowAdvancesTermsAtCut, IssueComponentsTermsAtCut, IssueProgressLateralAtCut
		}
		if !form.Progress {
			progress = ""
		}
		extra, viewerParam := "", ""
		if form.Eligibility {
			extra = `,
		       ` + store.IssueUnmetBlockersOf("i.key")
		}
		if form.Visible {
			viewerParam = "$2"
		}
		statements[form] = IssueRowSelectForViewer(`select $1::text as key`, extra, `i.key = $1`, advances, components, progress, form.AtCut, viewerParam)
	}
	return statements
}()
