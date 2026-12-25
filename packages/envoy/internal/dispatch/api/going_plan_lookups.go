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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type planBackend struct {
	server        *server
	q             queryer
	viewer        model.Viewer
	visibility    []byte
	writer        issueWriter
	lookups       goingplan.Lookups
	issues        map[string]model.Issue
	followerReach *planFollowerReach
}

func (s *server) goingPlanBackend(ctx context.Context, q queryer, person model.Actor) (*planBackend, error) {
	credential := person.Credential
	if credential == nil || credential.ReadOnly || credential.ResultsOnly || credential.ApproveOnly {
		return nil, goingplan.Refusal{Reason: "the run credential does not permit changes"}
	}
	return s.goingPlanReader(ctx, q, person)
}

func (s *server) goingPlanReader(ctx context.Context, q queryer, person model.Actor) (*planBackend, error) {
	credential := person.Credential
	reader := person
	if credential == personCredential {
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
	shown, err := goingplan.Observe(ctx, b.lookups, goingplan.Row{Tool: change.Tool, Arguments: change.Arguments, Needs: change.Needs}, nil)
	if err != nil {
		return goingplan.Observation{}, err
	}
	if err := shown.FilterRelationships(ctx, b.visibleIssues); err != nil {
		return goingplan.Observation{}, err
	}
	return shown, nil
}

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
		followers, err := b.readAskFollowers(ctx, ask)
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

type planFollowerRead struct {
	askID, issue string
	followers    []model.AskFollower
}

func (read *planFollowerRead) Error() string {
	return "the plan needs listener facts for its ask followers"
}

type planFollowerReach struct {
	pins  []planFollowerRead
	next  int
	facts map[string]sessionReachFact
}

func (s *server) pinPlanFollowerReach(ctx context.Context, reach *planFollowerReach, read planFollowerRead) error {
	var sessions []string
	for _, follower := range read.followers {
		if _, ok := reach.facts[follower.SessionID]; !ok {
			sessions = append(sessions, follower.SessionID)
		}
	}
	facts, err := s.readSessionReachFacts(ctx, sessions)
	if err != nil {
		return err
	}
	if reach.facts == nil {
		reach.facts = make(map[string]sessionReachFact, len(facts))
	}
	for _, fact := range facts {
		reach.facts[fact.sessionID] = fact
	}
	reach.pins = append(reach.pins, read)
	return nil
}

func (b *planBackend) readAskFollowers(ctx context.Context, ask goingPlanAsk) ([]model.AskFollower, error) {
	followers, err := asks.Followers(ctx, b.q, ask.ID)
	if err != nil {
		return nil, err
	}
	read := planFollowerRead{askID: ask.ID, followers: followers}
	if ask.IssueKey != nil {
		read.issue = *ask.IssueKey
	}
	reach := b.followerReach
	if reach == nil {
		return nil, &read
	}
	facts := make([]sessionReachFact, 0, len(followers))
	if reach.next < len(reach.pins) {
		pin := reach.pins[reach.next]
		sameFollower := func(a, b model.AskFollower) bool {
			return a.SessionID == b.SessionID && a.Since.Equal(b.Since)
		}
		if pin.askID != read.askID || pin.issue != read.issue || !slices.EqualFunc(pin.followers, followers, sameFollower) {
			return nil, goingplan.Refusal{Reason: "the ask or its followers changed while preparing the plan; propose it again"}
		}
	}
	for _, follower := range followers {
		fact, ok := reach.facts[follower.SessionID]
		if !ok {
			return nil, &read
		}
		facts = append(facts, fact)
	}
	if reach.next == len(reach.pins) {
		read.followers = slices.Clone(followers)
		reach.pins = append(reach.pins, read)
	}
	reach.next++
	hidden, err := hiddenSessionsFromReachFacts(ctx, b.q, facts, b.viewer)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(followers, func(follower model.AskFollower) bool { return hidden[follower.SessionID] }), nil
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

var goingPlanIssueRow = issueRowCTEsStart + `select $1::text as key),
		` + issueAdvancesTerms + `,
		` + issueComponentsTerms + issueRowCTEsEnd + issueRowLiveColumns + issueProgressColumnsUnread +
	issueRowColumnsAfterProgress + `, ` + issueRowLinksColumn + issueRowFrom + issueRowJoins +
	`i.key = $1 and ` + access.IssueProjectClause("i.key", "$2") + "\n\t"

func (b *planBackend) issue(ctx context.Context, ref string) (model.Issue, error) {
	if issue, ok := b.issues[ref]; ok {
		return issue, nil
	}
	if named, ok := text.ParseRef(ref, b.server.deps.Origins); ok && named.Kind == "issue" {
		ref = named.IssueKey
	}
	keys, err := issueRefKeysOn(ctx, b.q, ref)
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
