package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type planBackend struct {
	server     *server
	q          queryer
	viewer     model.Viewer
	visibility []byte
	writer     issueWriter
	lookups    goingplan.Lookups
	issues     map[string]model.Issue
	protection goingCopyProtection
	inherits   bool
}

func (s *server) goingPlanBackend(ctx context.Context, q queryer, person model.Actor) (*planBackend, error) {
	credential := person.Credential
	if credential == nil || credential.ReadOnly || credential.ResultsOnly || credential.ApproveOnly {
		return nil, goingplan.Refusal{Reason: "the run credential does not permit changes"}
	}
	b, err := s.goingPlanReader(ctx, q, person)
	if err != nil {
		return nil, err
	}
	b.inherits = !viewerSeesEveryRow(b.viewer)
	return b, nil
}

func (s *server) goingPlanReader(ctx context.Context, q queryer, person model.Actor) (*planBackend, error) {
	credential := person.Credential
	reader := goingVisibilityActor(person)
	if caller, ok := ctx.Value(resolvedCallerKey{}).(resolvedCaller); ok {
		if caller.err != nil {
			return nil, caller.err
		}
		reader = caller.actor
	}
	_, viewer, err := snapshotViewerOf(withRequestViewer(ctx, reader), q)
	if err != nil {
		return nil, err
	}
	b := &planBackend{server: s, q: q, viewer: viewer, visibility: access.VisibilityArgument(viewer),
		writer: issueWriter{actor: person, credential: credential}, issues: make(map[string]model.Issue)}
	b.lookups = goingplan.Lookups{Person: goingplan.Holder{Kind: person.Kind, ID: person.ID}, SessionID: credential.Session,
		Read: b.read, Document: b.documentIDs}
	return b, nil
}

func goingVisibilityActor(actor model.Actor) model.Actor {
	if actor.Credential == personCredential && actor.Act != nil && actor.Act.Agent == model.ActAgentCommandBar {
		actor.Act = nil
	}
	return actor
}

func (b *planBackend) Authorize(ctx context.Context, change agentwire.PlanChange, earlier []goingplan.Row) error {
	var args struct {
		Issue    string `json:"issue"`
		Artifact string `json:"artifact"`
		Project  string `json:"project"`
		Ask      string `json:"ask"`
		Release  bool   `json:"release"`
		Priority *int   `json:"priority"`
		Parent   string `json:"parent"`
	}
	if err := json.Unmarshal(change.Arguments, &args); err != nil {
		return goingplan.Refusal{Reason: "the change's arguments do not match its operation"}
	}
	// The context of a worker's call carries no viewer, and a refusal withholds a hidden issue's key only from a viewer
	// that the context carries.
	ctx = withHeldViewer(ctx, b.viewer)
	switch change.Tool {
	case "dispatch_issue":
		project, err := b.project(ctx, args.Project)
		if err != nil {
			return err
		}
		if err := refuseIssueCreateWithoutScope(b.server.deps.IssueCreateScope, b.writer, project, false, false); err != nil {
			return goingPlanPermission(err)
		}
		if _, err := refuseP0WithoutScope(ctx, b.q, b.writer, project, args.Priority, nil); err != nil {
			return goingPlanPermission(err)
		}
		if args.Priority == nil && args.Parent != "" && !b.writer.credential.Holds(model.ScopeP0) {
			parent, err := b.priorityParent(ctx, args.Parent, earlier)
			if err != nil {
				return err
			}
			if parent != "" {
				_, err = refuseNewChildP0WithoutScope(ctx, b.q, b.writer, project, parent)
				return goingPlanPermission(err)
			}
		}
	case "dispatch_follow", "dispatch_unfollow":
		if b.lookups.SessionID == "" {
			return goingplan.Refusal{Reason: "following an ask needs the caller's bound session"}
		}
		_, err := b.ask(ctx, args.Ask)
		return err
	case "dispatch_suggest", "dispatch_doc_edit":
		issue, _, err := b.document(ctx, args.Issue, args.Artifact)
		if err != nil {
			return err
		}
		if issue.ClosedAt != nil {
			return goingplan.Refusal{Reason: "a closed issue's document cannot be changed"}
		}
	case "dispatch_issue_update", "dispatch_issue_blocker_add", "dispatch_issue_blocker_remove", "dispatch_claim":
		issue, err := b.issue(ctx, args.Issue)
		if err != nil {
			return err
		}
		if change.Tool == "dispatch_claim" {
			return b.claimPermitted(ctx, issue, args.Release)
		}
		if change.Tool == "dispatch_issue_update" && !b.writer.credential.Holds(model.ScopeP0) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(change.Arguments, &fields); err != nil {
				return err
			}
			write := p0Write{priority: args.Priority}
			_, write.namesPriority = fields["priority"]
			_, write.namesParent = fields["parent"]
			if args.Parent != "" {
				parent, err := b.priorityParent(ctx, args.Parent, earlier)
				if err != nil {
					return err
				}
				if parent != "" {
					write.parent = &parent
				}
			}
			if isPriorityZero(write.priority) || write.movesOrClears() {
				move, err := readPriorityMove(ctx, b.q, issue.Key, write)
				if err != nil {
					return err
				}
				_, err = decidePatchP0(ctx, b.q, b.writer, issue.Project, issue.Key, write, issue.Priority, move)
				return goingPlanPermission(err)
			}
		}
	default:
		return goingplan.Refusal{Reason: "the operation has no plan authority check"}
	}
	return nil
}

func (b *planBackend) priorityParent(ctx context.Context, parent string, earlier []goingplan.Row) (string, error) {
	for _, row := range earlier {
		if parent != fmt.Sprintf("$%d", row.Number) {
			continue
		}
		var before struct {
			Priority *int   `json:"priority"`
			Parent   string `json:"parent"`
		}
		if err := json.Unmarshal(row.Arguments, &before); err != nil {
			return "", err
		}
		if before.Priority != nil {
			if isPriorityZero(before.Priority) {
				return "", goingplan.Refusal{Reason: "moving under a new priority-zero issue needs the p0 scope"}
			}
			return "", nil
		}
		if before.Parent == "" {
			return "", nil
		}
		return b.priorityParent(ctx, before.Parent, earlier[:row.Number])
	}
	issue, err := b.issue(ctx, parent)
	return issue.Key, err
}

func (b *planBackend) claimPermitted(ctx context.Context, issue model.Issue, release bool) error {
	if !release && issue.ClosedAt != nil {
		return goingplan.Refusal{Reason: "a closed issue cannot be claimed"}
	}
	rule := personRule{forcible: !release, override: release && b.writer.credential.Holds(model.ScopePerson)}
	judge := judgement{holder: issue.Claim}
	err := claimBlockedBy(issue.Claim, b.writer.actor, rule, judge, time.Now())
	if errors.Is(err, errHolderUnjudged) {
		judge.live, err = b.server.fetchHolderLiveness(ctx, *issue.Claim)
		if err == nil {
			err = claimBlockedBy(issue.Claim, b.writer.actor, rule, judge, time.Now())
		}
	}
	var conflict *claimConflict
	if errors.As(err, &conflict) {
		return goingplan.Refusal{Reason: "the issue's claim is held by someone else"}
	}
	return err
}

func goingPlanPermission(err error) error {
	var refusal *apiError
	if errors.As(err, &refusal) {
		return goingplan.Refusal{Reason: refusal.Error()}
	}
	return err
}

func (b *planBackend) Observe(ctx context.Context, change agentwire.PlanChange) (goingplan.Observation, error) {
	if change.Tool == "dispatch_doc_edit" || change.Tool == "dispatch_suggest" {
		return b.observeDocument(ctx, change)
	}
	shown, err := goingplan.Observe(ctx, b.lookups, goingplan.Row{Tool: change.Tool, Arguments: change.Arguments, Needs: change.Needs}, nil)
	if err != nil {
		return goingplan.Observation{}, err
	}
	if err := shown.FilterRelationships(ctx, b.visibleIssues); err != nil {
		return goingplan.Observation{}, err
	}
	return shown, nil
}

func (b *planBackend) documentIDs(ctx context.Context, issue, artifact string) (string, string, error) {
	target, document, err := b.document(ctx, issue, artifact)
	return target.Key, document.ID, err
}

func (b *planBackend) document(ctx context.Context, issueRef, artifactRef string) (issue model.Issue, artifact model.Artifact, err error) {
	if issueRef == "" {
		artifact, err = loadLiveArtifactRowByID(ctx, b.q, artifactRef)
		if err != nil {
			var refused *apiError
			if errors.As(err, &refused) || errors.Is(err, pgx.ErrNoRows) {
				return issue, artifact, planTargetRefusal()
			}
			return issue, artifact, err
		}
		if artifact.IssueKey == nil {
			return issue, artifact, planTargetRefusal()
		}
		issueRef = *artifact.IssueKey
	}
	issue, err = b.issue(ctx, issueRef)
	if err != nil {
		return issue, artifact, err
	}
	if artifact.ID == "" {
		if artifactRef == "" {
			artifactRef = issue.PrimaryArtifactID
		}
		artifact, err = liveArtifact(b.server.readAnchorArtifact(ctx, b.q, issueOwner(issue.Key), artifactRef))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return issue, artifact, planTargetRefusal()
			}
			return issue, artifact, goingPlanPermission(err)
		}
	}
	if artifact.Kind != "doc" || artifact.Retired {
		return issue, artifact, planTargetRefusal()
	}
	noteRefusalItem(ctx, refusalItem{Table: "artifacts", ID: artifact.ID})
	return issue, artifact, nil
}

type goingDocumentBase struct {
	Token   string `json:"token"`
	Version int    `json:"version"`
}

func (b *planBackend) observeDocument(ctx context.Context, change agentwire.PlanChange) (goingplan.Observation, error) {
	var shown goingplan.Observation
	var args struct {
		editArtifactInput
		Issue       string `json:"issue"`
		Artifact    string `json:"artifact"`
		Quote       string `json:"quote"`
		Occurrence  *int   `json:"occurrence"`
		ReplaceWith string `json:"replace_with"`
		Body        string `json:"body"`
	}
	if err := json.Unmarshal(change.Arguments, &args); err != nil {
		return shown, goingplan.Refusal{Reason: "invalid document operation arguments"}
	}
	issue, artifact, err := b.document(ctx, args.Issue, args.Artifact)
	if err != nil {
		return shown, err
	}
	heads, err := readArtifactHeads(ctx, b.q, []string{artifact.ID})
	if err != nil {
		return shown, err
	}
	base := goingDocumentBase{Version: heads[artifact.ID].newest()}
	if base.Version == 0 {
		return shown, goingplan.Refusal{Reason: "the document has no version to review"}
	}
	var before, after string
	summary := args.Summary
	descriptor := "Edit " + artifact.Name + " directly"
	if change.Tool == "dispatch_suggest" {
		descriptor, summary = "Suggest an edit of "+artifact.Name, args.Body
		before, after, base.Token, err = b.server.deps.Docs.PreviewSuggestion(ctx, artifact.ID, args.Quote, args.ReplaceWith, args.Occurrence)
	} else {
		if args.Precondition == nil {
			return shown, goingplan.Refusal{Reason: "a direct document edit needs a precondition"}
		}
		if err := replaceFieldsRefusal(args.Ops, change.Arguments); err != nil {
			return shown, goingPlanPermission(err)
		}
		before, after, base.Token, err = b.server.deps.Docs.PreviewEdit(ctx, artifact.ID, args.Ops, *args.Precondition)
	}
	if err != nil {
		if docs.IsProposalRefusal(err) {
			return shown, goingplan.Refusal{Reason: err.Error()}
		}
		return shown, err
	}
	if before == after {
		return shown, goingplan.Refusal{Reason: "the operation does not change the document"}
	}
	shown.Item, shown.Issue = artifact.ID, issue.Key
	shown.Fields = []string{string(goingtools.DocumentEdit)}
	if issue.Claim != nil {
		shown.Claim = &goingplan.Holder{Kind: issue.Claim.Actor.Kind, ID: issue.Claim.Actor.ID, Project: deref(issue.Claim.Actor.Project)}
	}
	shown.Before = goingValue(base)
	shown.After = goingValue(struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
		Diff    string `json:"diff"`
	}{descriptor, summary, text.UnifiedDiff(before, after)})
	return shown, nil
}
<<<<<<< 05a4f6ee

||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======

// release checks plan and takes out of it what the run's person may not see. The rows it changes are for an answer: the
// stored row keeps the holder of a claim, so that a run finds when another one holds it.
>>>>>>> origin/legion/i19-e812
func (b *planBackend) release(ctx context.Context, plan *goingplan.Plan) error {
<<<<<<< 05a4f6ee
	if err := b.checkStoredSources(ctx, plan); err != nil {
		return err
	}
	for i := range plan.Rows {
		if err := b.releaseRow(ctx, &plan.Rows[i]); err != nil {
			return err
		}
	}
	return nil
}

func (b *planBackend) checkStoredSources(ctx context.Context, plan *goingplan.Plan) error {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	if err := b.admit(ctx, plan); err != nil {
		return err
	}
	_, err := b.hideHolders(ctx, plan.Rows)
	return err
}

// hideHolders puts the actor that names nobody in place of each claim holder that the run's person may not see, as the
// issue's own answer does, and reports whether it hid one.
func (b *planBackend) hideHolders(ctx context.Context, rows []goingplan.Row) (bool, error) {
	var holders []model.Actor
	for _, row := range rows {
		if row.Claim != nil {
			holders = append(holders, holderActor(*row.Claim))
		}
	}
	hides, err := b.hidesSession(ctx, holders)
	if err != nil {
		return false, err
	}
	hid := false
	for i := range rows {
		row := &rows[i]
		if row.Claim == nil || !hides(holderActor(*row.Claim)) {
			continue
		}
		hid = true
		row.Claim = &goingplan.Holder{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		if row.Class == goingtools.Claim {
			row.Before = goingValue(row.Claim)
		}
	}
	return hid, nil
}

func holderActor(holder goingplan.Holder) model.Actor {
	actor := model.Actor{Kind: holder.Kind, ID: holder.ID}
	if holder.Project != "" {
		actor.Project = &holder.Project
	}
	return actor
}

var planSessionsStatement = `select listed.id, listed.recorded or ` + access.EveryProjectClause("$2") + ` from (` + access.RosterSessionsSQL + `) listed`

// hidesSession reports which of actors are sessions that the run's person may not see. Each other answer hides an actor
// by the project it acted from. A stored id can lack that project, so the session itself is judged too. One without a
// stored row counts as hidden from a person who does not see every project: only the live list could show it to them,
// and no transaction waits for the listener.
func (b *planBackend) hidesSession(ctx context.Context, actors []model.Actor) (func(model.Actor) bool, error) {
	if viewerSeesEveryRow(b.viewer) {
		return func(model.Actor) bool { return false }, nil
	}
	var ids []string
	for _, actor := range actors {
		if actor.Kind == "session" {
			ids = append(ids, actor.ID)
		}
	}
	seen := make(map[string]bool, len(ids))
	if len(ids) > 0 {
		rows, err := b.q.Query(ctx, planSessionsStatement, ids, b.visibility)
		if err != nil {
			return nil, fmt.Errorf("query the sessions a plan's person sees: %w", err)
		}
		var id string
		var shown bool
		if _, err := pgx.ForEachRow(rows, []any{&id, &shown}, func() error {
			seen[id] = shown
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the sessions a plan's person sees: %w", err)
		}
	}
	seesProject := func(project string) bool { return slices.Contains(b.viewer.Sees, project) }
	return func(actor model.Actor) bool {
		return actor.Kind == "session" && (!seen[actor.ID] || hidesDispatchActor(actor, "", seesProject))
	}, nil
}

func (b *planBackend) admit(ctx context.Context, plan *goingplan.Plan) error {
>>>>>>> origin/legion/i19-e812
	var seen bool
	if err := b.q.QueryRow(ctx, `select exists (select from going_plans p where p.run_id=$1::uuid and p.plan=$2 and `+
		access.StoredRowReadable("going_plans", "p", "$3")+`)`, plan.Run, plan.Number, b.visibility).Scan(&seen); err != nil {
		return err
	}
	if !seen {
		return planTargetRefusal()
	}
	return nil
}

func (b *planBackend) releaseRow(ctx context.Context, row *goingplan.Row) error {
	if err := goingplan.CheckVisibility(ctx, b.lookups, *row); err != nil {
		var refused goingplan.Refusal
		if errors.As(err, &refused) {
			return planTargetRefusal()
		}
		return err
	}
	return row.FilterRelationships(ctx, b.visibleIssues)
}

func (b *planBackend) StatusSteps(ctx context.Context, opts goingplan.StatusOptions) ([]goingplan.StatusStep, error) {
	issue, err := b.issue(ctx, opts.Issue)
	if err != nil {
		return nil, err
	}
	change, err := parseStatusChange(statusChangeInput{Status: opts.Status, IncludeChildren: opts.IncludeChildren,
		UnlinkChildren: opts.UnlinkChildren})
	if err != nil {
		return nil, goingPlanPermission(err)
	}
	read, err := readStatusChange(ctx, b.q, issue.Key, change)
	if err != nil {
		return nil, err
	}
	visible, err := b.visibleIssues(ctx, read.walked())
	if err != nil {
		return nil, err
	}
	if !visible[issue.Key] {
		return nil, planTargetRefusal()
	}
	leftOut := read.leftOut(func(key string) bool { return !visible[key] })
	var steps []goingplan.StatusStep
	for _, step := range read.steps(change) {
		if leftOut[step.key] {
			continue
		}
		shown := goingplan.StatusStep{Issue: step.key}
		if step.parentBefore != nil && visible[*step.parentBefore] {
			shown.ParentBefore = *step.parentBefore
		}
		if step.statusAfter != nil {
			shown.Status = *step.statusAfter
		}
		steps = append(steps, shown)
	}
	return steps, nil
}

func planTargetRefusal() goingplan.Refusal {
	return goingplan.Refusal{Reason: "the target does not exist or is not available to this person"}
}

func (b *planBackend) read(ctx context.Context, kind, ref string) (json.RawMessage, error) {
	switch kind {
	case "issue":
		issue, err := b.issue(ctx, ref)
		if err != nil {
			return nil, err
		}
		return json.Marshal(issue)
	case "project":
		key, err := b.project(ctx, ref)
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			Key string `json:"key"`
		}{key})
	case "ask", "ask_followers":
		ask, err := b.ask(ctx, ref)
		if err != nil {
			return nil, err
		}
		if kind == "ask" {
			return json.Marshal(ask)
		}
		followers, err := asks.Followers(ctx, b.q, ask.ID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			Followers []model.AskFollower `json:"followers"`
		}{followers})
	default:
		return nil, fmt.Errorf("unknown plan lookup %q", kind)
	}
}

func (b *planBackend) project(ctx context.Context, ref string) (string, error) {
	var key string
	err := b.q.QueryRow(ctx, `select p.key from projects p where p.key = $1 and `+access.ProjectClause("p.key", "$2"),
		strings.ToUpper(strings.TrimSpace(ref)), b.visibility).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", planTargetRefusal()
	}
	if err == nil {
		b.protection.projects = append(b.protection.projects, key)
	}
	return key, err
}

func (b *planBackend) visibleIssues(ctx context.Context, keys []string) (map[string]bool, error) {
	rows, err := b.q.Query(ctx, `select candidate.key from unnest($1::text[]) as candidate(key) where `+
		access.IssueProjectClause("candidate.key", "$2"), keys, b.visibility)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	visible := make(map[string]bool, len(keys))
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		visible[key] = true
	}
	return visible, rows.Err()
}

var goingPlanIssueRow = issueRowCTEsStart + `select $1::text as key),
		` + issueAdvancesTerms + `,
		` + issueComponentsTerms + issueRowCTEsEnd + issueRowLiveColumns + issueProgressColumnsUnread +
	issueRowColumnsAfterProgress + `, ` + issueRowLinksColumn + issueRowFrom + issueRowJoins +
	`i.key = $1 and ` + access.IssueProjectClause("i.key", "$2") + "\n\t"

var goingPlanIssueRowVisible = issueRowCTEsStart + issueRowSelectWithInheritance(`select $1::text as key`, `, `+issueRowLinksColumn,
	`i.key = $1 and `+access.IssueProjectClause("i.key", "$2"), issueComponentsTerms, ``, false)

func (b *planBackend) issue(ctx context.Context, ref string) (model.Issue, error) {
	if issue, ok := b.issues[ref]; ok {
		return issue, nil
	}
	if named, ok := text.ParseRef(ref, b.server.deps.Origins); ok && named.Kind == "issue" {
		ref = named.IssueKey
	}
	tx, held := b.q.(pgx.Tx)
	if !held {
		pool, ok := b.q.(*store.Pool)
		if !ok {
			return model.Issue{}, fmt.Errorf("a plan's issue lookup reads on %T, neither a transaction nor the pool", b.q)
		}
		var err error
		if tx, err = pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly}); err != nil {
			return model.Issue{}, err
		}
		defer tx.Rollback(ctx)
	}
	keys, err := issueRefKeysOn(ctx, tx, ref)
	if err != nil {
		return model.Issue{}, goingPlanPermission(err)
	}
	if b.inherits {
		if err := store.RequireOwnerRule(ctx, store.OwnerReadsIssueInheritance); err != nil {
			return model.Issue{}, err
		}
	}
	var issue model.Issue
	statement := goingPlanIssueRow
	if b.inherits {
		statement = goingPlanIssueRowVisible
	}
	statement = issuePriorityReadAtCut(ctx, statement)
	for _, key := range keys {
		var links []byte
		next, _, err := scanIssueRow(tx.QueryRow(ctx, statement, key, b.visibility), &links)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return model.Issue{}, err
		}
		if issue.Key != "" {
			return model.Issue{}, goingplan.Refusal{Reason: "the reference names more than one available issue"}
		}
		if err := json.Unmarshal(links, &next.ExternalLinks); err != nil {
			return model.Issue{}, err
		}
		issue = next
	}
	if issue.Key == "" {
		return model.Issue{}, planTargetRefusal()
	}
	b.protection.projects = append(b.protection.projects, issue.Project)
	b.issues[ref], b.issues[issue.Key] = issue, issue
	noteRefusalItem(ctx, refusalItem{Table: "issues", ID: issue.Key})
	return issue, nil
}

type goingPlanAsk struct {
	ID       string  `json:"id"`
	IssueKey *string `json:"issue_key"`
}

func (b *planBackend) ask(ctx context.Context, ref string) (goingPlanAsk, error) {
	id, whole := postgresUUID(ref)
	if !whole {
		viewer := refs.Viewer{Human: true, Session: b.lookups.SessionID, Origins: b.server.deps.Origins, Projects: b.viewer}
		candidate, err := refs.ResolvePrefix(ctx, b.q, b.writer.actor.Recorded(), "ask", refs.Scope{}, ref, viewer)
		var ambiguous *refs.ErrPrefixAmbiguous
		if errors.Is(err, pgx.ErrNoRows) || errors.As(err, &ambiguous) {
			return goingPlanAsk{}, planTargetRefusal()
		}
		if err != nil {
			return goingPlanAsk{}, err
		}
		id = candidate.ID
	}
	var ask goingPlanAsk
	var source displaymodel.SearchProtection
	err := b.q.QueryRow(ctx, `select a.id::text, a.issue_key, a.project_key, a.owner, a.parties from asks a where a.id = $1::uuid and `+
		access.OwnedRowClause("a.project_key", "a.parties", "$2"), id, b.visibility).Scan(&ask.ID, &ask.IssueKey, &source.Project, &source.Owner, &source.Parties)
	if errors.Is(err, pgx.ErrNoRows) {
		return goingPlanAsk{}, planTargetRefusal()
	}
	if err == nil {
		b.protection.add(source)
	}
	return ask, err
}
