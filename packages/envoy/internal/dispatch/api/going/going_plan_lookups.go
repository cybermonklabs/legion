package going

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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type PlanBackend struct {
	server     *core.Server
	Q          core.Queryer `json:"-" dispatch:"private"`
	viewer     model.Viewer
	visibility []byte
	writer     core.IssueWriter
	Lookups    goingplan.Lookups `json:"-" dispatch:"private"`
	issues     map[string]model.Issue
	Holders    map[string]PlanHolder `json:"-" dispatch:"private"`
	Unjudged   []PlanClaim           `json:"-" dispatch:"private"`
	previews   map[previewed]preview
	unmade     []func(context.Context)
}

// previewed names the change that a preview shows, and the state of the document that it starts from.
type previewed struct {
	artifact, tool, arguments string
	head                      docs.StoredHead
}

type preview struct {
	before, after, token string
	err                  error
}

type PlanHolder struct {
	judged issuekit.Judgement
	err    error
}

type PlanClaim struct {
	issue  string
	holder model.IssueClaim
	viewer model.Viewer
}

type PlanClaimsUnjudged struct {
	Claims   []PlanClaim `json:"-" dispatch:"private"`
	previews []func(context.Context)
}

func (PlanClaimsUnjudged) Error() string {
	return "the plan names claims whose holders the call has not read, or documents that it has not previewed"
}

func (b *PlanBackend) build(ctx context.Context, run goingrun.Run, proposal agentwire.PlanProposal) (goingplan.Plan, error) {
	plan, err := goingplan.Build(ctx, run, proposal, b)
	if len(b.Unjudged) != 0 {
		return goingplan.Plan{}, PlanClaimsUnjudged{Claims: b.Unjudged}
	}
	return plan, err
}

func (s *Server) GoingPlanBackend(ctx context.Context, q core.Queryer, person model.Actor) (*PlanBackend, error) {
	credential := person.Credential
	if credential == nil || credential.ReadOnly || credential.ResultsOnly || credential.ApproveOnly {
		return nil, goingplan.Refusal{Reason: "the run credential does not permit changes"}
	}
	return s.GoingPlanReader(ctx, q, person)
}

func (s *Server) GoingPlanReader(ctx context.Context, q core.Queryer, person model.Actor) (*PlanBackend, error) {
	viewer, err := access.Resolve(ctx, q, person)
	if err != nil {
		return nil, err
	}
	return s.goingPlanReaderAs(q, person, viewer), nil
}

func (s *Server) goingPlanReaderAs(q core.Queryer, person model.Actor, viewer model.Viewer) *PlanBackend {
	credential := person.Credential
	b := &PlanBackend{server: s.Server, Q: q, viewer: viewer, visibility: access.VisibilityArgument(viewer),
		writer: core.IssueWriter{Actor: person, Credential: credential}, issues: make(map[string]model.Issue)}
	b.Lookups = goingplan.Lookups{Person: goingplan.Holder{Kind: person.Kind, ID: person.ID}, SessionID: credential.Session,
		Read: b.read, Document: b.documentIDs}
	return b
}

func (b *PlanBackend) Authorize(ctx context.Context, change agentwire.PlanChange, earlier []goingplan.Row) error {
	ctx = core.WithHeldViewer(ctx, b.viewer)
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
		if err := core.RefuseIssueCreateWithoutScope(b.server.Deps.IssueCreateScope, b.writer, project, false, false, false); err != nil {
			return goingPlanPermission(err)
		}
		if _, err := issuekit.RefuseP0WithoutScope(ctx, b.Q, b.writer, project, args.Priority, nil); err != nil {
			return goingPlanPermission(err)
		}
		if args.Priority == nil && args.Parent != "" && !b.writer.Credential.Holds(model.ScopeP0) {
			parent, err := b.priorityParent(ctx, args.Parent, earlier)
			if err != nil {
				return err
			}
			if parent != "" {
				return goingPlanPermission(store.AsOwnerIn(ctx, b.Q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
					_, err := issuekit.RefuseNewChildP0WithoutScope(ctx, q, b.writer, project, parent)
					return err
				}))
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
			err := b.claimPermitted(issue, args.Release)
			if errors.Is(err, issuekit.ErrHolderUnjudged) {
				if !slices.ContainsFunc(b.Unjudged, func(claim PlanClaim) bool { return claim.issue == issue.Key }) {
					b.Unjudged = append(b.Unjudged, PlanClaim{issue: issue.Key, holder: *issue.Claim, viewer: b.viewer})
				}
				return nil
			}
			return err
		}
		if change.Tool == "dispatch_issue_update" && !b.writer.Credential.Holds(model.ScopeP0) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(change.Arguments, &fields); err != nil {
				return err
			}
			write := core.P0Write{Priority: args.Priority}
			_, write.NamesPriority = fields["priority"]
			_, write.NamesParent = fields["parent"]
			if args.Parent == "" {
				write.NamesParent, err = issuekit.MovesSeenParent(ctx, b.Q, issue.Key, nil, write.NamesParent)
				if err != nil {
					return err
				}
			} else {
				parent, err := b.priorityParent(ctx, args.Parent, earlier)
				if err != nil {
					return err
				}
				if parent != "" {
					write.Parent = &parent
				}
			}
			if core.IsPriorityZero(write.Priority) || write.MovesOrClears() {
				var move issuekit.PriorityMove
				if err := store.AsOwnerIn(ctx, b.Q, store.OwnerWalksIssueTree, func(q store.Queryer) (err error) {
					move, err = issuekit.ReadPriorityMove(ctx, q, issue.Key, write)
					return err
				}); err != nil {
					return err
				}
				_, err = issuekit.DecidePatchP0(ctx, b.Q, b.writer, issue.Project, issue.Key, write, issue.Priority, move)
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
			if core.IsPriorityZero(before.Priority) {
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

func (b *PlanBackend) claimPermitted(issue model.Issue, release bool) error {
	if !release && issue.ClosedAt != nil {
		return goingplan.Refusal{Reason: "a closed issue cannot be claimed"}
	}
	rule := issuekit.PersonRule{Forcible: !release, Override: release && b.writer.Credential.Holds(model.ScopePerson)}
	judge := issuekit.Judgement{Holder: issue.Claim}
	err := issuekit.ClaimBlockedBy(issue.Claim, b.writer.Actor, rule, judge, time.Now())
	if errors.Is(err, issuekit.ErrHolderUnjudged) {
		if held, read := b.Holders[issue.Key]; read && issuekit.SameHolder(held.judged.Holder, issue.Claim) {
			judge, err = held.judged, held.err
		}
		if err == nil {
			err = issuekit.ClaimBlockedBy(issue.Claim, b.writer.Actor, rule, judge, time.Now())
		}
	}
	var conflict *core.ClaimConflict
	if errors.As(err, &conflict) {
		return goingplan.Refusal{Reason: core.HeldByAnotherWords}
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
	shown, err := goingplan.Observe(ctx, b.Lookups, goingplan.Row{Tool: change.Tool, Arguments: change.Arguments, Needs: change.Needs})
	if err != nil {
		return goingplan.Observation{}, err
	}
	if err := b.withholdUnseen(ctx, &shown); err != nil {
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
		artifact, err = documentkit.LoadLiveArtifactRowByID(ctx, b.Q, artifactRef)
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
		artifact, err = core.LiveArtifact(b.server.ReadAnchorArtifact(ctx, b.Q, core.IssueOwner(issue.Key), artifactRef))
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
	return issue, artifact, nil
}

func (b *PlanBackend) observeDocument(ctx context.Context, change agentwire.PlanChange) (goingplan.Observation, error) {
	var shown goingplan.Observation
	var args struct {
		documentkit.EditArtifactInput `dispatch:"private"`
		Issue                         string `json:"issue"`
		Artifact                      string `json:"artifact"`
		Quote                         string `json:"quote"`
		Occurrence                    *int   `json:"occurrence"`
		ReplaceWith                   string `json:"replace_with"`
		Body                          string `json:"body"`
	}
	if err := json.Unmarshal(change.Arguments, &args); err != nil {
		return shown, goingplan.Refusal{Reason: "invalid document operation arguments"}
	}
	issue, artifact, err := b.Document(ctx, args.Issue, args.Artifact)
	if err != nil {
		return shown, err
	}
	heads, err := documentkit.ReadArtifactHeads(ctx, b.Q, []string{artifact.ID})
	if err != nil {
		return shown, err
	}
	base := core.GoingDocumentBase{Version: heads[artifact.ID].Newest()}
	if base.Version == 0 {
		return shown, goingplan.Refusal{Reason: "the document has no version to review"}
	}
	summary := args.Summary
	descriptor := "Edit " + artifact.Name + " directly"
	render := func(ctx context.Context) (made preview) {
		made.before, made.after, made.token, made.err = b.server.Deps.Docs.PreviewEdit(ctx, artifact.ID, args.Ops, *args.Precondition)
		return made
	}
	if change.Tool == "dispatch_suggest" {
		descriptor, summary = "Suggest an edit of "+artifact.Name, args.Body
		render = func(ctx context.Context) (made preview) {
			made.before, made.after, made.token, made.err = b.server.Deps.Docs.PreviewSuggestion(ctx, artifact.ID, args.Quote, args.ReplaceWith, args.Occurrence)
			return made
		}
	} else {
		if args.Precondition == nil {
			return shown, goingplan.Refusal{Reason: "a direct document edit needs a precondition"}
		}
		if err := documentkit.ReplaceFieldsRefusal(args.Ops, change.Arguments); err != nil {
			return shown, goingPlanPermission(err)
		}
	}
	made, ready, err := b.preview(ctx, artifact.ID, change, render)
	if err != nil || !ready {
		return shown, err
	}
	if made.err != nil {
		if docs.IsProposalRefusal(made.err) {
			return shown, goingplan.Refusal{Reason: made.err.Error()}
		}
		return shown, made.err
	}
	base.Token = made.token
	if made.before == made.after {
		return shown, goingplan.Refusal{Reason: "the operation does not change the document"}
	}
	shown.Item, shown.Issue = artifact.ID, issue.Key
	shown.Fields = []string{string(goingtools.DocumentEdit)}
	if issue.Claim != nil {
		shown.Claim = &goingplan.Holder{Kind: issue.Claim.Actor.Kind, ID: issue.Claim.Actor.ID}
	}
	shown.Before = core.GoingValue(base)
	shown.After = core.GoingValue(struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
		Diff    string `json:"diff"`
	}{descriptor, summary, text.UnifiedDiff(made.before, made.after)})
	return shown, nil
}

// preview renders a change of a document. A backend with previews works for a transaction on the request pool, which may not
// stay open while a document loads. So it only looks the preview up, and where there is none for the document as it stands,
// it leaves render to unmade and reports that the preview isn't ready.
func (b *PlanBackend) preview(ctx context.Context, artifact string, change agentwire.PlanChange, render func(context.Context) preview) (made preview, ready bool, err error) {
	if b.previews == nil {
		return render(ctx), true, nil
	}
	head, err := docs.StoredHeadOn(ctx, b.Q, artifact)
	if err != nil {
		return preview{}, false, err
	}
	of := previewed{artifact: artifact, tool: change.Tool, arguments: string(change.Arguments), head: head}
	made, ready = b.previews[of]
	if !ready {
		b.unmade = append(b.unmade, func(ctx context.Context) { b.previews[of] = render(ctx) })
	}
	return made, ready, nil
}
func (b *PlanBackend) ReleaseForAPI(ctx context.Context, plan *goingplan.Plan) error {
	for i := range plan.Rows {
		if err := b.ReleaseRow(ctx, &plan.Rows[i]); err != nil {
			return err
		}
	}
	return nil
}

func (b *PlanBackend) ReleaseRow(ctx context.Context, row *goingplan.Row) error {
	if err := b.CheckRowTarget(ctx, *row); err != nil {
		return err
	}
	return b.withholdUnseen(ctx, &row.Observation)
}

func (b *PlanBackend) withholdUnseen(ctx context.Context, shown *goingplan.Observation) error {
	if err := shown.FilterRelationships(ctx, b.VisibleIssues); err != nil || b.viewer.Open {
		return err
	}
	return shown.WithholdAdvances()
}

// CheckRowTarget refuses a row whose target the backend's person no longer sees, as ReleaseRow does, and leaves what
// the row shows as it is.
func (b *PlanBackend) CheckRowTarget(ctx context.Context, row goingplan.Row) error {
	stop := core.AuthTimeOf(ctx).Span()
	err := goingplan.CheckVisibility(ctx, b.Lookups, row)
	stop()
	var refused goingplan.Refusal
	if errors.As(err, &refused) {
		return PlanTargetRefusal()
	}
	return err
}

func (b *PlanBackend) StatusSteps(ctx context.Context, opts goingplan.StatusOptions) ([]goingplan.StatusStep, error) {
	issue, err := b.IssueForAPI(ctx, opts.Issue)
	if err != nil {
		return nil, err
	}
	change, err := issuekit.ParseStatusChange(issuekit.StatusChangeInput{Status: opts.Status, IncludeChildren: opts.IncludeChildren,
		UnlinkChildren: opts.UnlinkChildren})
	if err != nil {
		return nil, goingPlanPermission(err)
	}
	read, err := issuekit.ReadStatusChange(ctx, b.Q, issue.Key, change)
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
	defer core.AuthTimeOf(ctx).Span()()
	var key string
	err := b.Q.QueryRow(ctx, `select p.key from projects p where p.key = $1 and `+access.ProjectClause("p.key", "$2"),
		strings.ToUpper(strings.TrimSpace(ref)), b.visibility).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", PlanTargetRefusal()
	}
	return key, err
}

func (b *PlanBackend) VisibleIssues(ctx context.Context, keys []string) (map[string]bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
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

var goingPlanIssueRow = issuekit.IssueRowCTEsStart + `select $1::text as key),
		` + issuekit.IssueAdvancesTerms + `,
		` + core.IssueComponentsTerms + issuekit.IssueRowCTEsEnd + issueRowLiveColumns + issuekit.IssueProgressColumnsUnread +
	issuekit.IssueRowColumnsAfterProgress + `, ` + issuekit.IssueRowLinksColumn + issuekit.IssueRowFrom + issuekit.IssueRowJoins +
	`i.key = $1 and ` + access.IssueProjectClause("i.key", "$2") + "\n\t"

func (b *PlanBackend) IssueForAPI(ctx context.Context, ref string) (model.Issue, error) {
	if issue, ok := b.issues[ref]; ok {
		return issue, nil
	}
	if named, ok := text.ParseRef(ref, b.server.Deps.Origins); ok && named.Kind == "issue" {
		ref = named.IssueKey
	}
	keys, err := issuekit.IssueRefKeysOn(ctx, b.Q, ref)
	if err != nil {
		return model.Issue{}, goingPlanPermission(err)
	}
	reading := ctx
	if core.GoingMutation(ctx) != nil {
		// A run checks its row again inside the route of its own write, which declares only what that route reads.
		reading = store.WithOwnerRules(ctx, "check the row of a command run again", []store.OwnerRule{store.OwnerReadsIssueInheritance})
	}
	var issue model.Issue
	for _, key := range keys {
		var links []byte
		var next model.Issue
		err := store.AsOwnerIn(reading, b.Q, store.OwnerReadsIssueInheritance, func(q store.Queryer) (err error) {
			next, _, err = issuekit.ScanIssueRow(q.QueryRow(ctx, goingPlanIssueRow, key, b.visibility), &links)
			return err
		})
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
		return model.Issue{}, PlanTargetRefusal()
	}
	b.issues[ref], b.issues[issue.Key] = issue, issue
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
	defer core.AuthTimeOf(ctx).Span()()
	var ask goingPlanAsk
	err := b.Q.QueryRow(ctx, `select a.id::text, a.issue_key from `+askrows.Seen("$2", askrows.ID, askrows.IssueKey)+` a
		where a.id = $1::uuid`, id, b.visibility).Scan(&ask.ID, &ask.IssueKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return goingPlanAsk{}, PlanTargetRefusal()
	}
	return ask, err
}
