package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type PlanBackend struct {
	server     *Server
	Q          Queryer `json:"-" dispatch:"private"`
	viewer     model.Viewer
	visibility []byte
	writer     IssueWriter
	Lookups    goingplan.Lookups `json:"-" dispatch:"private"`
	issues     map[string]model.Issue
	protection GoingCopyProtection
	inherits   bool
}

func (s *Server) GoingPlanBackend(ctx context.Context, q Queryer, person model.Actor) (*PlanBackend, error) {
	credential := person.Credential
	if credential == nil || credential.ReadOnly || credential.ResultsOnly || credential.ApproveOnly {
		return nil, goingplan.Refusal{Reason: "the run credential does not permit changes"}
	}
	b, err := s.GoingPlanReader(ctx, q, person)
	if err != nil {
		return nil, err
	}
	b.inherits = !b.SeesEveryRow()
	return b, nil
}

func (b *PlanBackend) SeesEveryRow() bool { return access.SeesEveryRow(b.viewer) }

func (s *Server) GoingPlanReader(ctx context.Context, q Queryer, person model.Actor) (*PlanBackend, error) {
	credential := person.Credential
	viewer, err := planViewer(ctx, q, person)
	if err != nil {
		return nil, err
	}
	b := &PlanBackend{server: s, Q: q, viewer: viewer, visibility: access.VisibilityArgument(viewer),
		writer: IssueWriter{Actor: person, Credential: credential}, issues: make(map[string]model.Issue)}
	b.Lookups = goingplan.Lookups{Person: goingplan.Holder{Kind: person.Kind, ID: person.ID}, SessionID: credential.Session,
		Read: b.read, Document: b.documentIDs}
	return b, nil
}

func (b *PlanBackend) Authorize(ctx context.Context, change agentwire.PlanChange, earlier []goingplan.Row) error {
	ctx = WithHeldViewer(ctx, b.viewer)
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
	switch change.Tool {
	case "dispatch_issue":
		project, err := b.project(ctx, args.Project)
		if err != nil {
			return err
		}
		if err := refuseIssueCreateWithoutScope(b.server.Deps.IssueCreateScope, b.writer, project, false, false, false); err != nil {
			return goingPlanPermission(err)
		}
		if _, err := refuseP0WithoutScope(ctx, b.Q, b.writer, project, args.Priority, nil); err != nil {
			return goingPlanPermission(err)
		}
		if args.Priority == nil && args.Parent != "" && !b.writer.Credential.Holds(model.ScopeP0) {
			parent, err := b.priorityParent(ctx, args.Parent, earlier)
			if err != nil {
				return err
			}
			if parent != "" {
				_, err = refuseNewChildP0WithoutScope(ctx, b.Q, b.writer, project, parent)
				return goingPlanPermission(err)
			}
		}
	case "dispatch_follow", "dispatch_unfollow":
		if b.Lookups.SessionID == "" {
			return goingplan.Refusal{Reason: "following an ask needs the caller's bound session"}
		}
		_, err := b.ask(ctx, args.Ask)
		return err
	case "dispatch_suggest", "dispatch_doc_edit":
		issue, _, err := b.Document(ctx, args.Issue, args.Artifact)
		if err != nil {
			return err
		}
		if issue.ClosedAt != nil {
			return goingplan.Refusal{Reason: "a closed issue's document cannot be changed"}
		}
	case "dispatch_issue_update", "dispatch_issue_blocker_add", "dispatch_issue_blocker_remove", "dispatch_claim":
		issue, err := b.IssueForAPI(ctx, args.Issue)
		if err != nil {
			return err
		}
		if change.Tool == "dispatch_claim" {
			return b.claimPermitted(ctx, issue, args.Release)
		}
		if change.Tool == "dispatch_issue_update" && !b.writer.Credential.Holds(model.ScopeP0) {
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
				move, err := readPriorityMove(ctx, b.Q, issue.Key, write)
				if err != nil {
					return err
				}
				_, err = decidePatchP0(ctx, b.Q, b.writer, issue.Project, issue.Key, write, issue.Priority, move)
				return goingPlanPermission(err)
			}
		}
	default:
		return goingplan.Refusal{Reason: "the operation has no plan authority check"}
	}
	return nil
}

func (b *PlanBackend) priorityParent(ctx context.Context, parent string, earlier []goingplan.Row) (string, error) {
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
	issue, err := b.IssueForAPI(ctx, parent)
	return issue.Key, err
}

func (b *PlanBackend) claimPermitted(ctx context.Context, issue model.Issue, release bool) error {
	if !release && issue.ClosedAt != nil {
		return goingplan.Refusal{Reason: "a closed issue cannot be claimed"}
	}
	rule := PersonRule{Forcible: !release, Override: release && b.writer.Credential.Holds(model.ScopePerson)}
	judge := Judgement{Holder: issue.Claim}
	err := ClaimBlockedBy(issue.Claim, b.writer.Actor, rule, judge, time.Now())
	if errors.Is(err, ErrHolderUnjudged) {
		judge.Live, err = b.server.FetchHolderLiveness(ctx, *issue.Claim)
		if err == nil {
			err = ClaimBlockedBy(issue.Claim, b.writer.Actor, rule, judge, time.Now())
		}
	}
	var conflict *claimConflict
	if errors.As(err, &conflict) {
		return goingplan.Refusal{Reason: "the issue's claim is held by someone else"}
	}
	return err
}

func goingPlanPermission(err error) error {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) {
		return goingplan.Refusal{Reason: refusal.Error()}
	}
	return err
}

func (b *PlanBackend) Observe(ctx context.Context, change agentwire.PlanChange) (goingplan.Observation, error) {
	if change.Tool == "dispatch_doc_edit" || change.Tool == "dispatch_suggest" {
		return b.observeDocument(ctx, change)
	}
	shown, err := goingplan.Observe(ctx, b.Lookups, goingplan.Row{Tool: change.Tool, Arguments: change.Arguments, Needs: change.Needs}, nil)
	if err != nil {
		return goingplan.Observation{}, err
	}
	if err := shown.FilterRelationships(ctx, b.VisibleIssues); err != nil {
		return goingplan.Observation{}, err
	}
	return shown, nil
}

func (b *PlanBackend) documentIDs(ctx context.Context, issue, artifact string) (string, string, error) {
	target, document, err := b.Document(ctx, issue, artifact)
	return target.Key, document.ID, err
}

func (b *PlanBackend) Document(ctx context.Context, issueRef, artifactRef string) (issue model.Issue, artifact model.Artifact, err error) {
	if issueRef == "" {
		artifact, err = LoadLiveArtifactRowByID(ctx, b.Q, artifactRef)
		if err != nil {
			var refused *apicode.Refused
			if errors.As(err, &refused) || errors.Is(err, pgx.ErrNoRows) {
				return issue, artifact, PlanTargetRefusal()
			}
			return issue, artifact, err
		}
		if artifact.IssueKey == nil {
			return issue, artifact, PlanTargetRefusal()
		}
		issueRef = *artifact.IssueKey
	}
	issue, err = b.IssueForAPI(ctx, issueRef)
	if err != nil {
		return issue, artifact, err
	}
	if artifact.ID == "" {
		if artifactRef == "" {
			artifactRef = issue.PrimaryArtifactID
		}
		artifact, err = LiveArtifact(b.server.ReadAnchorArtifact(ctx, b.Q, IssueOwner(issue.Key), artifactRef))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return issue, artifact, PlanTargetRefusal()
			}
			return issue, artifact, goingPlanPermission(err)
		}
	}
	if artifact.Kind != "doc" || artifact.Retired {
		return issue, artifact, PlanTargetRefusal()
	}
	NoteRefusalItem(ctx, RefusalItem{Table: "artifacts", ID: artifact.ID})
	return issue, artifact, nil
}

type goingDocumentBase struct {
	Token   string `json:"token"`
	Version int    `json:"version"`
}

func (b *PlanBackend) observeDocument(ctx context.Context, change agentwire.PlanChange) (goingplan.Observation, error) {
	var shown goingplan.Observation
	var args struct {
		EditArtifactInput `dispatch:"private"`
		Issue             string `json:"issue"`
		Artifact          string `json:"artifact"`
		Quote             string `json:"quote"`
		Occurrence        *int   `json:"occurrence"`
		ReplaceWith       string `json:"replace_with"`
		Body              string `json:"body"`
	}
	if err := json.Unmarshal(change.Arguments, &args); err != nil {
		return shown, goingplan.Refusal{Reason: "invalid document operation arguments"}
	}
	issue, artifact, err := b.Document(ctx, args.Issue, args.Artifact)
	if err != nil {
		return shown, err
	}
	heads, err := ReadArtifactHeads(ctx, b.Q, []string{artifact.ID})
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
		before, after, base.Token, err = b.server.Deps.Docs.PreviewSuggestion(ctx, artifact.ID, args.Quote, args.ReplaceWith, args.Occurrence)
	} else {
		if args.Precondition == nil {
			return shown, goingplan.Refusal{Reason: "a direct document edit needs a precondition"}
		}
		if err := replaceFieldsRefusal(args.Ops, change.Arguments); err != nil {
			return shown, goingPlanPermission(err)
		}
		before, after, base.Token, err = b.server.Deps.Docs.PreviewEdit(ctx, artifact.ID, args.Ops, *args.Precondition)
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
		shown.Claim = &goingplan.Holder{Kind: issue.Claim.Actor.Kind, ID: issue.Claim.Actor.ID, Project: Deref(issue.Claim.Actor.Project)}
	}
	shown.Before = GoingValue(base)
	shown.After = GoingValue(struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
		Diff    string `json:"diff"`
	}{descriptor, summary, text.UnifiedDiff(before, after)})
	return shown, nil
}

func planViewer(ctx context.Context, q Queryer, person model.Actor) (model.Viewer, error) {
	if carried, ok := ctx.Value(RequestViewerKey{}).(*LazyViewer); ok && !access.ResolvesAlike(carried.Caller, person) {
		return access.Resolve(ctx, q, person)
	}
	_, viewer, err := SnapshotViewerOf(WithRequestViewer(ctx, person), q)
	return viewer, err
}

// OwnPlan is the latest plan of person's own run, and none where it names a project hidden from them. The caller has read
// the run as theirs (goingrun.Read, goingrun.LockOwned).
func OwnPlan(ctx context.Context, q Queryer, run string, person model.Actor) (*goingplan.Plan, error) {
	viewer, err := planViewer(ctx, q, person)
	if err != nil {
		return nil, err
	}
	var plan *goingplan.Plan
	if err := store.AsOwnerIn(ctx, q, store.OwnerKeepsOwnRun, func(q store.Queryer) (err error) {
		plan, err = goingplan.PlanOf(ctx, q, run, model.CanonicalLogin(person.ID))
		return err
	}); err != nil || plan == nil {
		return nil, err
	}
	seen, err := seesOwnPlan(ctx, q, plan, access.VisibilityArgument(viewer))
	if err != nil || !seen {
		return nil, err
	}
	return plan, nil
}

// ownRunRowReadable is the row policy of a table of runs, for the row of the reader's own run. It also admits a row of a run
// from before runs noted their sources, which never says which projects it comes from: a limited member would lose every
// plan of theirs with it.
func ownRunRowReadable(table, alias, viewer string) string {
	return `(` + alias + `.target_project_keys is null and exists (select from going_runs run
			where run.id = ` + alias + `.run_id and run.shape < ` + strconv.Itoa(store.GoingRunShapeWithSources) + `)
		or ` + access.StoredRowReadable(table, alias, viewer) + `)`
}

func seesOwnPlan(ctx context.Context, q store.Queryer, plan *goingplan.Plan, visibility []byte) (seen bool, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerKeepsOwnRun, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists (select from going_plans p where p.run_id=$1::uuid and p.plan=$2 and `+
			ownRunRowReadable("going_plans", "p", "$3")+`)`, plan.Run, plan.Number, visibility).Scan(&seen)
	})
	return seen, err
}

func (b *PlanBackend) Admit(ctx context.Context, plan *goingplan.Plan) error {
	seen, err := seesOwnPlan(ctx, b.Q, plan, b.visibility)
	if err != nil {
		return err
	}
	if !seen {
		return PlanTargetRefusal()
	}
	for i := range plan.Rows {
		if err := b.ReleaseRow(ctx, &plan.Rows[i]); err != nil {
			return err
		}
	}
	return nil
}

// Undoable reports whether a change of the reader's own run still stands which its undo may name to them.
func (b *PlanBackend) Undoable(ctx context.Context, run string) (undoable bool, err error) {
	err = store.AsOwnerIn(ctx, b.Q, store.OwnerKeepsOwnRun, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists (select from going_plan_landings l where l.run_id=$1::uuid and l.effect is not null and l.reversal is null
			and `+ownRunRowReadable("going_plan_landings", "l", "$2")+`)`, run, b.visibility).Scan(&undoable)
	})
	return undoable, err
}

func (b *PlanBackend) ReleaseForAPI(ctx context.Context, plan *goingplan.Plan) error {
	if err := b.Admit(ctx, plan); err != nil {
		return err
	}
	_, err := b.HideHolders(ctx, plan.Rows)
	return err
}

func (b *PlanBackend) HideHolders(ctx context.Context, rows []goingplan.Row) (bool, error) {
	var holders []model.Actor
	for _, row := range rows {
		if row.Claim != nil {
			holders = append(holders, holderActor(*row.Claim))
		}
	}
	hides, err := b.HidesSession(ctx, holders)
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
			row.Before = GoingValue(row.Claim)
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

func (b *PlanBackend) HidesSession(ctx context.Context, actors []model.Actor) (func(model.Actor) bool, error) {
	hides, err := hiddenAgents(ctx, b.Q, b.viewer, workflowActors(actors))
	if err != nil {
		return nil, err
	}
	return func(actor model.Actor) bool { return hides(workflowActor(actor)) }, nil
}

func (b *PlanBackend) ReleaseRow(ctx context.Context, row *goingplan.Row) error {
	if err := goingplan.CheckVisibility(ctx, b.Lookups, *row); err != nil {
		var refused goingplan.Refusal
		if errors.As(err, &refused) {
			return PlanTargetRefusal()
		}
		return err
	}
	return row.FilterRelationships(ctx, b.VisibleIssues)
}

func (b *PlanBackend) StatusSteps(ctx context.Context, opts goingplan.StatusOptions) ([]goingplan.StatusStep, error) {
	issue, err := b.IssueForAPI(ctx, opts.Issue)
	if err != nil {
		return nil, err
	}
	change, err := ParseStatusChange(StatusChangeInput{Status: opts.Status, IncludeChildren: opts.IncludeChildren,
		UnlinkChildren: opts.UnlinkChildren})
	if err != nil {
		return nil, goingPlanPermission(err)
	}
	read, err := ReadStatusChange(ctx, b.Q, issue.Key, change)
	if err != nil {
		return nil, err
	}
	visible, err := b.VisibleIssues(ctx, read.Walked())
	if err != nil {
		return nil, err
	}
	if !visible[issue.Key] {
		return nil, PlanTargetRefusal()
	}
	leftOut := read.LeftOut(func(key string) bool { return !visible[key] })
	var steps []goingplan.StatusStep
	for _, step := range read.Steps(change) {
		if leftOut[step.Key] {
			continue
		}
		shown := goingplan.StatusStep{Issue: step.Key}
		if step.ParentBefore != nil && visible[*step.ParentBefore] {
			shown.ParentBefore = *step.ParentBefore
		}
		if step.StatusAfter != nil {
			shown.Status = *step.StatusAfter
		}
		steps = append(steps, shown)
	}
	return steps, nil
}

func PlanTargetRefusal() goingplan.Refusal {
	return goingplan.Refusal{Reason: "the target does not exist or is not available to this person"}
}

func (b *PlanBackend) read(ctx context.Context, kind, ref string) (json.RawMessage, error) {
	switch kind {
	case "issue":
		issue, err := b.IssueForAPI(ctx, ref)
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
		followers, err := asks.FollowersUnchecked(ctx, b.Q, ask.ID)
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

func (b *PlanBackend) project(ctx context.Context, ref string) (string, error) {
	var key string
	err := b.Q.QueryRow(ctx, `select p.key from projects p where p.key = $1 and `+access.ProjectClause("p.key", "$2"),
		strings.ToUpper(strings.TrimSpace(ref)), b.visibility).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", PlanTargetRefusal()
	}
	if err == nil {
		b.protection.Projects = append(b.protection.Projects, key)
	}
	return key, err
}

func (b *PlanBackend) VisibleIssues(ctx context.Context, keys []string) (map[string]bool, error) {
	rows, err := b.Q.Query(ctx, `select candidate.key from unnest($1::text[]) as candidate(key) where `+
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
		` + IssueAdvancesTerms + `,
		` + IssueComponentsTerms + issueRowCTEsEnd + issueRowLiveColumns + issueProgressColumnsUnread +
	issueRowColumnsAfterProgress + `, ` + IssueRowLinksColumn + issueRowFrom + issueRowJoins +
	`i.key = $1 and ` + access.IssueProjectClause("i.key", "$2") + "\n\t"

var goingPlanIssueRowVisible = issueRowCTEsStart + issueRowSelectWithInheritance(`select $1::text as key`, `, `+IssueRowLinksColumn,
	`i.key = $1 and `+access.IssueProjectClause("i.key", "$2"), IssueComponentsTerms, ``, false)

func (b *PlanBackend) IssueForAPI(ctx context.Context, ref string) (model.Issue, error) {
	if issue, ok := b.issues[ref]; ok {
		return issue, nil
	}
	if named, ok := text.ParseRef(ref, b.server.Deps.Origins); ok && named.Kind == "issue" {
		ref = named.IssueKey
	}
	keys, err := IssueRefKeysOn(ctx, b.Q, ref)
	if err != nil {
		return model.Issue{}, goingPlanPermission(err)
	}
	var issue model.Issue
	for _, key := range keys {
		var row pgx.Row
		if b.inherits {
			row = b.Q.QueryRow(ctx, goingPlanIssueRowVisible, key, b.visibility)
		} else {
			row = b.Q.QueryRow(ctx, goingPlanIssueRow, key, b.visibility)
		}
		var links []byte
		next, _, err := ScanIssueRow(row, &links)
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
		if !b.viewer.Open {
			next.AdvancesRevision = 0
		}
		issue = next
	}
	if issue.Key == "" {
		return model.Issue{}, PlanTargetRefusal()
	}
	b.protection.Projects = append(b.protection.Projects, issue.Project)
	b.issues[ref], b.issues[issue.Key] = issue, issue
	NoteRefusalItem(ctx, RefusalItem{Table: "issues", ID: issue.Key})
	return issue, nil
}

type goingPlanAsk struct {
	ID       string  `json:"id"`
	IssueKey *string `json:"issue_key"`
}

func (b *PlanBackend) ask(ctx context.Context, ref string) (goingPlanAsk, error) {
	id, whole := access.CanonicalID(ref)
	if !whole {
		viewer := refs.Viewer{Human: true, Session: b.Lookups.SessionID, Origins: b.server.Deps.Origins, Projects: b.viewer}
		candidate, err := refs.ResolvePrefix(ctx, b.Q, b.writer.Actor.Recorded(), "ask", refs.Scope{}, ref, viewer)
		var ambiguous *refs.ErrPrefixAmbiguous
		if errors.Is(err, pgx.ErrNoRows) || errors.As(err, &ambiguous) {
			return goingPlanAsk{}, PlanTargetRefusal()
		}
		if err != nil {
			return goingPlanAsk{}, err
		}
		id = candidate.ID
	}
	var ask goingPlanAsk
	var source displaymodel.SearchProtection
	err := b.Q.QueryRow(ctx, `select a.id::text, a.issue_key, a.project_key from `+askrows.Seen("$2", askrows.ID, askrows.IssueKey, askrows.ProjectKey)+` a
		where a.id = $1::uuid`, id, b.visibility).Scan(&ask.ID, &ask.IssueKey, &source.Project)
	if errors.Is(err, pgx.ErrNoRows) {
		return goingPlanAsk{}, PlanTargetRefusal()
	}
	if err == nil {
		b.protection.Add(store.SourceOf("asks", ask.ID, source))
	}
	return ask, err
}
