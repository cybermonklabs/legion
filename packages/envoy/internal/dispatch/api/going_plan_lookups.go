package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	// holders is what the plan call read about the holder of each claim it judged, by issue key,
	// before its leased transaction (readPlanClaimHolders before the first build, then each claim a
	// build left unjudged; fetchHolderLiveness asks the listener with nothing held); unjudged
	// collects each claim this transaction found that no entry speaks for (build).
	holders  map[string]planHolder
	unjudged map[string]model.IssueClaim
}

// planHolder is what the plan call read about one claim's holder before its leased transaction:
// the judgement, or the error the read of the holder's liveness answered.
type planHolder struct {
	judged judgement
	err    error
}

// planClaimsUnjudged is what a build answers when every change of the plan passed but a claim's
// holder is one the call holds no listener answer for: those claims, by issue key, whose holders
// the call reads with nothing held before it builds the plan again.
type planClaimsUnjudged struct {
	claims map[string]model.IssueClaim
}

func (planClaimsUnjudged) Error() string {
	return "the plan's claims have holders the call has not read"
}

// build builds the proposal's plan (goingplan.Build). A change that fails answers its own error,
// whatever claim before it went unjudged, so only a build whose every change passed answers
// planClaimsUnjudged for the claims that did.
func (b *planBackend) build(ctx context.Context, run goingrun.Run, proposal agentwire.PlanProposal) (goingplan.Plan, error) {
	plan, err := goingplan.Build(ctx, run, proposal, b)
	if err == nil && len(b.unjudged) != 0 {
		return goingplan.Plan{}, planClaimsUnjudged{claims: b.unjudged}
	}
	return plan, err
}

func (s *server) goingPlanBackend(ctx context.Context, q queryer, person model.Actor, holders map[string]planHolder) (*planBackend, error) {
	credential := person.Credential
	if credential == nil || credential.ReadOnly || credential.ResultsOnly || credential.ApproveOnly {
		return nil, goingplan.Refusal{Reason: "the run credential does not permit changes"}
	}
	b, err := s.goingPlanReader(ctx, q, person)
	if err != nil {
		return nil, err
	}
	b.holders, b.unjudged = holders, make(map[string]model.IssueClaim)
	return b, nil
}

func (s *server) goingPlanReader(ctx context.Context, q queryer, person model.Actor) (*planBackend, error) {
	credential := person.Credential
	reader := person
	if credential == personCredential {
		// The acting mark records the command bar. The sign-in still grants the
		// same project access as when its person reads in the browser.
		reader.Act = nil
	}
	viewer, err := access.Resolve(ctx, q, reader)
	if err != nil {
		return nil, err
	}
	b := &planBackend{server: s, q: q, viewer: viewer, visibility: access.VisibilityArgument(viewer),
		writer: issueWriter{actor: person, credential: credential}, issues: make(map[string]model.Issue)}
	b.lookups = goingplan.Lookups{Person: goingplan.Holder{Kind: person.Kind, ID: person.ID}, SessionID: credential.Session, Read: b.read}
	return b, nil
}

func (b *planBackend) Authorize(ctx context.Context, change agentwire.PlanChange, earlier []goingplan.Row) error {
	var args struct {
		Issue    string `json:"issue"`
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
	case "dispatch_issue_update", "dispatch_issue_blocker_add", "dispatch_issue_blocker_remove", "dispatch_claim":
		issue, err := b.issue(ctx, args.Issue)
		if err != nil {
			return err
		}
		if change.Tool == "dispatch_claim" {
			err := b.claimPermitted(issue, args.Release)
			if errors.Is(err, errHolderUnjudged) {
				// The build goes on to the plan's other changes, so one that fails answers before
				// the call reads this holder (build).
				b.unjudged[issue.Key] = *issue.Claim
				return nil
			}
			return err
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

// For priority checks, walk an already-verified new-issue dependency back to
// its first existing parent or its own nonzero priority. There is no new key yet.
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

// claimPermitted judges a claim change of the plan against issue's claim as this transaction read
// it. Only a holder the taking rule needs the listener's answer about is judged with what the call
// read about that holder before the transaction (holders), and only while that read is still of
// the holder the row names; a holder no entry speaks for is not judged here, since the listener is
// asked only with nothing held: that is errHolderUnjudged. A claim let go since the read is judged
// as it stands.
func (b *planBackend) claimPermitted(issue model.Issue, release bool) error {
	if !release && issue.ClosedAt != nil {
		return goingplan.Refusal{Reason: "a closed issue cannot be claimed"}
	}
	rule := planClaimRule(b.writer.credential, release)
	err := claimBlockedBy(issue.Claim, b.writer.actor, rule, judgement{holder: issue.Claim}, time.Now())
	if held, read := b.holders[issue.Key]; errors.Is(err, errHolderUnjudged) && read && sameHolder(held.judged.holder, issue.Claim) {
		if held.err != nil {
			return held.err
		}
		err = claimBlockedBy(issue.Claim, b.writer.actor, rule, held.judged, time.Now())
	}
	var conflict *claimConflict
	if errors.As(err, &conflict) {
		return goingplan.Refusal{Reason: "the issue's claim is held by someone else"}
	}
	return err
}

// planClaimRule is the taking rule a plan's claim change is judged by: a claim may be forced, and a
// release by a credential that holds the person scope acts over any holder.
func planClaimRule(credential *model.Credential, release bool) personRule {
	return personRule{forcible: !release, override: release && credential.Holds(model.ScopePerson)}
}

// readPlanClaimHolders reads, with no transaction open, the claim of each issue a claim change of
// proposal names, and what the listener answers about each holder the taking rule needs that for
// (judgeHolder), once an issue, into holders, so the plan's first build already judges those
// claims. It reads an issue through the build's own read (planBackend.issue), so it asks nothing
// about an issue the person cannot see, and only for a proposal whose count of changes and
// arguments Build accepts (goingplan.CheckProposal), so a call makes no more reads than a plan
// holds changes. A failed listener read stops it, and each claim it did not reach, like a holder
// that moves after its read, costs the call its one redo, whose read asks about every holder the
// build left unjudged; a failed issue read fails the call. A reference the build refuses is left
// for it to refuse; a closed issue is still read, and the build refuses a claim, not a release, of
// it before it uses the read.
func (s *server) readPlanClaimHolders(ctx context.Context, actor model.Actor, proposal agentwire.PlanProposal, holders map[string]planHolder) error {
	if goingplan.CheckProposal(proposal) != nil {
		return nil
	}
	reader, err := s.goingPlanReader(ctx, s.deps.Store.Pool, actor)
	if err != nil {
		return err
	}
	for _, change := range proposal.Changes {
		if change.Tool != "dispatch_claim" {
			continue
		}
		var args struct {
			Issue   string `json:"issue"`
			Release bool   `json:"release"`
		}
		if json.Unmarshal(change.Arguments, &args) != nil {
			continue
		}
		issue, err := reader.issue(ctx, args.Issue)
		var refused goingplan.Refusal
		if errors.As(err, &refused) {
			continue
		}
		if err != nil {
			return err
		}
		if _, read := holders[issue.Key]; read {
			continue
		}
		judged := judgement{holder: issue.Claim}
		if !errors.Is(claimBlockedBy(issue.Claim, actor, planClaimRule(actor.Credential, args.Release), judged, time.Now()), errHolderUnjudged) {
			continue
		}
		judged.live, err = s.fetchHolderLiveness(ctx, *issue.Claim)
		holders[issue.Key] = planHolder{judged: judged, err: err}
		if err != nil {
			return nil
		}
	}
	return nil
}

func goingPlanPermission(err error) error {
	var refusal *apiError
	if errors.As(err, &refusal) {
		return goingplan.Refusal{Reason: refusal.Error()}
	}
	return err
}

func (b *planBackend) Observe(ctx context.Context, change agentwire.PlanChange) (goingplan.Observation, error) {
	shown, err := goingplan.Observe(ctx, b.lookups, goingplan.Row{Tool: change.Tool, Arguments: change.Arguments, Needs: change.Needs}, nil)
	if err != nil {
		return goingplan.Observation{}, err
	}
	if err := shown.FilterRelationships(ctx, b.visibleIssues); err != nil {
		return goingplan.Observation{}, err
	}
	return shown, nil
}

// Release a saved plan without using any current business state as a replacement
// for the evidence the original proposal stored.
func (b *planBackend) release(ctx context.Context, plan *goingplan.Plan) error {
	for i := range plan.Rows {
		row := &plan.Rows[i]
		if err := goingplan.CheckVisibility(ctx, b.lookups, *row); err != nil {
			var refused goingplan.Refusal
			if errors.As(err, &refused) {
				return planTargetRefusal()
			}
			return err
		}
		if err := row.FilterRelationships(ctx, b.visibleIssues); err != nil {
			return err
		}
	}
	return nil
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

// Use the ordinary issue row projection, but gate the row in the SQL that reads it.
// Assemble the same live projection from SQL fragments so the keyed-write rule can
// see the statement. The detail GET does not enforce this project predicate.
var goingPlanIssueRow = issueRowCTEsStart + `select $1::text as key),
		` + issueAdvancesTerms + `,
		` + issueComponentsTerms + issueRowCTEsEnd + issueRowLiveColumns + issueProgressColumnsUnread +
	issueRowColumnsAfterProgress + `, ` + issueRowLinksColumn + issueRowFrom + issueRowJoins +
	`i.key = $1 and ` + access.IssueProjectClause("i.key", "$2") + "\n\t"

func (b *planBackend) issue(ctx context.Context, ref string) (model.Issue, error) {
	if issue, ok := b.issues[ref]; ok {
		return issue, nil
	}
	keys, err := b.server.planIssueKeys(ctx, b.q, ref)
	if err != nil {
		return model.Issue{}, goingPlanPermission(err)
	}
	var issue model.Issue
	for _, key := range keys {
		var links []byte
		next, _, err := scanIssueRow(b.q.QueryRow(ctx, goingPlanIssueRow, key, b.visibility), &links)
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
	b.issues[ref], b.issues[issue.Key] = issue, issue
	return issue, nil
}

// planIssueKeys is the keys of the issues ref names (issueRefKeysOn), as q reads them; ref may be an
// issue's dispatch:// reference.
func (s *server) planIssueKeys(ctx context.Context, q queryer, ref string) ([]string, error) {
	if named, ok := text.ParseRef(ref, s.deps.Origins); ok && named.Kind == "issue" {
		ref = named.IssueKey
	}
	return issueRefKeysOn(ctx, q, ref)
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
	err := b.q.QueryRow(ctx, `select a.id::text, a.issue_key from asks a where a.id = $1::uuid and `+
		access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2"), id, b.visibility).Scan(&ask.ID, &ask.IssueKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return goingPlanAsk{}, planTargetRefusal()
	}
	return ask, err
}
