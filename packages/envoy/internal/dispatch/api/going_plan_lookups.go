package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type planBackend struct {
	server     *server
	person     model.Actor
	q          queryer
	viewer     model.Viewer
	visibility []byte
	writer     issueWriter
	lookups    goingplan.Lookups
	issues     map[string]model.Issue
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
	viewer, err := access.Resolve(ctx, q, goingVisibilityActor(person))
	if err != nil {
		return nil, err
	}
	b := &planBackend{server: s, person: person, q: q, viewer: viewer, visibility: access.VisibilityArgument(viewer),
		writer: issueWriter{actor: person, credential: credential}, issues: make(map[string]model.Issue)}
	b.lookups = goingplan.Lookups{Person: goingplan.Holder{Kind: person.Kind, ID: person.ID},
		Read: b.read, Catalogue: &s.goingAPI, Get: b.get}
	return b, nil
}

func (b *planBackend) get(ctx context.Context, target string) (int, json.RawMessage, string, error) {
	answer := b.server.serveAgentRead(ctx, resolvedCaller{actor: b.person, human: b.person.Credential == personCredential}, target)
	if answer.Cut {
		return 0, nil, "", fmt.Errorf("the read of a change's target ran past %d bytes", agentwire.CallBodyLimit)
	}
	return answer.Status, answer.Body, answer.ETag, nil
}

func goingVisibilityActor(actor model.Actor) model.Actor {
	if actor.Credential == personCredential && actor.Act != nil && actor.Act.Agent == model.ActAgentCommandBar {
		actor.Act = nil
	}
	return actor
}

func (b *planBackend) Authorize(ctx context.Context, change agentwire.PlanChange, earlier []goingplan.Row) error {
	if goingplan.IsCall(change.Tool) {
		return nil
	}
	return goingplan.Refusal{Reason: "the operation has no plan authority check"}
}

func goingPlanPermission(err error) error {
	var refusal *apiError
	if errors.As(err, &refusal) {
		return goingplan.Refusal{Reason: refusal.Error()}
	}
	return err
}

func (b *planBackend) Observe(ctx context.Context, change agentwire.PlanChange) (goingplan.Observation, error) {
	shown, err := goingplan.Observe(ctx, b.lookups, goingplan.Row{Tool: change.Tool, Arguments: change.Arguments, Needs: change.Needs})
	if err != nil || shown.Keeps == "" {
		return shown, err
	}
	if err := shown.FilterRelationships(ctx, b.visibleIssues); err != nil {
		return goingplan.Observation{}, err
	}
	return shown, nil
}

func (b *planBackend) release(ctx context.Context, plan *goingplan.Plan) error {
	for i := range plan.Rows {
		if err := b.releaseRow(ctx, &plan.Rows[i]); err != nil {
			return err
		}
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
