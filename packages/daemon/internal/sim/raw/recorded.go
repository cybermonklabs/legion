package raw

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/recon"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// RawPullFacts is prfacts/<owner>__<repo>/<number>.json, one extracted GraphQL
// pullRequest object, not the batch's data/repository/alias envelope:
//
// {"isDraft":false,"headRefName":"legion/ACME-1","baseRefName":"main",
//
//	"createdAt":"2001-03-05T10:00:00Z","stack":null,
//	"timelineItems":{"nodes":[{"__typename":"ReadyForReviewEvent","createdAt":"..."}],
//	  "pageInfo":{"hasNextPage":false,"endCursor":"cursor"},"totalCount":283},
//	"complete":true,"stacks":[{"number":7,"baseRefName":"main"}]}
//
// The collector concatenates nodes from every page, oldest first, and keeps the
// final pageInfo. complete says every page was read; totalCount counts ALL items,
// not the selected types. stack is null or {number,baseRefName} today. stacks
// holds the same read for each historical stack number, or {number,refusal}.
// Nodes additionally carry beforeCommit/afterCommit:{oid} for
// HeadRefForcePushedEvent, previousRefName/currentRefName for BaseRefChangedEvent,
// and stackId/stackNumber for AddedToStackEvent and RemovedFromStackEvent.
// ConvertToDraftEvent and ReadyForReviewEvent carry createdAt alone.
// A failed whole read is {"refusal":"text"}. stack must be present, even null.
// complete and stacks are collection metadata; the other fields are GitHub's.
type RawPullFacts struct {
	IsDraft       *bool             `json:"isDraft,omitempty"`
	HeadRefName   *string           `json:"headRefName,omitempty"`
	BaseRefName   *string           `json:"baseRefName,omitempty"`
	CreatedAt     time.Time         `json:"createdAt,omitzero"`
	Stack         json.RawMessage   `json:"stack,omitempty"`
	TimelineItems *PullFactTimeline `json:"timelineItems,omitempty"`
	Complete      *bool             `json:"complete,omitempty"`
	Stacks        []StackRead       `json:"stacks,omitempty"`
	Refusal       string            `json:"refusal,omitempty"`
}

// PullFactTimeline holds the selected nodes and the final page's paging evidence.
type PullFactTimeline struct {
	Nodes      []PullFactEvent `json:"nodes"`
	PageInfo   *FactPageInfo   `json:"pageInfo"`
	TotalCount int             `json:"totalCount,omitempty"`
}

// FactPageInfo is GraphQL's paging decision, independent of totalCount.
type FactPageInfo struct {
	HasNextPage *bool  `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// FactCommit is the commit selection of a force-push event.
type FactCommit struct {
	OID string `json:"oid"`
}

// StackRead is a current stack selection or its refusal.
type StackRead struct {
	Number      int    `json:"number"`
	BaseRefName string `json:"baseRefName,omitempty"`
	Refusal     string `json:"refusal,omitempty"`
}

// PullFactEvent is one selected GraphQL timeline node.
type PullFactEvent struct {
	Type            string      `json:"__typename"`
	CreatedAt       time.Time   `json:"createdAt"`
	BeforeCommit    *FactCommit `json:"beforeCommit,omitempty"`
	AfterCommit     *FactCommit `json:"afterCommit,omitempty"`
	PreviousRefName string      `json:"previousRefName,omitempty"`
	CurrentRefName  string      `json:"currentRefName,omitempty"`
	StackID         string      `json:"stackId,omitempty"`
	StackNumber     int         `json:"stackNumber,omitempty"`
}

// ParsePullFacts reads a selected pullRequest, preserving timeline order and
// paging evidence rather than treating totalCount as a filtered item count.
func ParsePullFacts(body []byte) (RawPullFacts, error) {
	var facts RawPullFacts
	if err := decodeRecorded(body, &facts); err != nil {
		return facts, fmt.Errorf("pull facts: %w", err)
	}
	if facts.Refusal != "" {
		return facts, nil
	}
	if facts.IsDraft == nil || facts.HeadRefName == nil || facts.BaseRefName == nil || facts.Stack == nil || facts.Complete == nil ||
		facts.TimelineItems == nil || facts.TimelineItems.Nodes == nil || facts.TimelineItems.PageInfo == nil || facts.TimelineItems.PageInfo.HasNextPage == nil {
		return facts, errors.New("pull facts lack draft, head, base, stack, timeline nodes, pageInfo or complete")
	}
	if !isNull(facts.Stack) {
		var stack StackRead
		if err := json.Unmarshal(facts.Stack, &stack); err != nil || stack.Number < 1 {
			return facts, errors.New("pull facts have an invalid current stack")
		}
	}
	var last time.Time
	for i, node := range facts.TimelineItems.Nodes {
		if node.CreatedAt.IsZero() || node.CreatedAt.Before(last) || (!facts.CreatedAt.IsZero() && node.CreatedAt.Before(facts.CreatedAt)) {
			return facts, fmt.Errorf("pull facts node %d has zero time or stands out of time order", i+1)
		}
		last = node.CreatedAt
		switch node.Type {
		case "ConvertToDraftEvent", "ReadyForReviewEvent":
		case "HeadRefForcePushedEvent":
			for _, commit := range []*FactCommit{node.BeforeCommit, node.AfterCommit} {
				if commit != nil && !IsCommitSHA(commit.OID) {
					return facts, fmt.Errorf("pull facts node %d has no whole force-push commit", i+1)
				}
			}
		case "BaseRefChangedEvent":
			if node.PreviousRefName == "" || node.CurrentRefName == "" {
				return facts, fmt.Errorf("pull facts node %d lacks previous or current base", i+1)
			}
		case "AddedToStackEvent", "RemovedFromStackEvent":
			if node.StackNumber < 1 {
				return facts, fmt.Errorf("pull facts node %d lacks stackNumber", i+1)
			}
		default:
			return facts, fmt.Errorf("pull facts node %d has unknown type %q", i+1, node.Type)
		}
	}
	return facts, nil
}

// ParseCheckRuns reads one REST {total_count,check_runs:[...]} page. A completed
// skipped run may start later than it completes; neither timestamp is reordered.
func ParseCheckRuns(page []byte) ([]window.HeadCheckRun, error) {
	var listed struct {
		Total *int `json:"total_count"`
		Runs  []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
			Head string `json:"head_sha"`
			App  *struct {
				ID   int64  `json:"id"`
				Slug string `json:"slug"`
			} `json:"app"`
			Status     string    `json:"status"`
			Conclusion string    `json:"conclusion"`
			Started    time.Time `json:"started_at"`
			Completed  time.Time `json:"completed_at"`
		} `json:"check_runs"`
	}
	if err := json.Unmarshal(page, &listed); err != nil {
		return nil, fmt.Errorf("check runs: %w", err)
	}
	if listed.Total == nil || listed.Runs == nil {
		return nil, errors.New("check runs lack total_count or check_runs")
	}
	runs := make([]window.HeadCheckRun, 0, len(listed.Runs))
	for i, run := range listed.Runs {
		if run.ID < 1 || run.Name == "" || run.App == nil || run.App.ID < 1 || run.Status == "" ||
			(run.Status == "completed" && run.Completed.IsZero()) || (run.Head != "" && !IsCommitSHA(run.Head)) {
			return nil, fmt.Errorf("check run %d lacks id, name, app, status, completion time or a whole head", i+1)
		}
		runs = append(runs, window.HeadCheckRun{Head: run.Head, ID: run.ID, Name: run.Name, AppID: run.App.ID, AppSlug: run.App.Slug,
			Status: run.Status, Conclusion: run.Conclusion, Started: run.Started.UTC(), Completed: run.Completed.UTC()})
	}
	return runs, nil
}

// ParseStatuses reads one REST status array. [] is a successful read of no statuses.
func ParseStatuses(page []byte) ([]window.HeadStatus, error) {
	var listed []struct {
		Context string    `json:"context"`
		State   string    `json:"state"`
		Created time.Time `json:"created_at"`
		SHA     string    `json:"sha"`
	}
	if err := json.Unmarshal(page, &listed); err != nil {
		return nil, fmt.Errorf("statuses: %w", err)
	}
	if listed == nil {
		return nil, errors.New("statuses are not an array")
	}
	statuses := make([]window.HeadStatus, 0, len(listed))
	for i, status := range listed {
		if status.Context == "" || status.State == "" || status.Created.IsZero() || (status.SHA != "" && !IsCommitSHA(status.SHA)) {
			return nil, fmt.Errorf("status %d lacks context, state, created_at or a whole sha", i+1)
		}
		statuses = append(statuses, window.HeadStatus{Head: status.SHA, Context: status.Context, State: status.State, At: status.Created.UTC()})
	}
	return statuses, nil
}

// RawRules is rules/<owner>__<repo>.json:
// {"readAt":"...","repositoryId":1,"defaultBranch":"main","rulesets":[<full REST ruleset>],
//
//	"rulesetsRefusal":"optional text","organizationRulesetsRefusal":"optional text",
//	"classic":{"main":{"none":true},"release":{"protection":<full REST protection>},
//	           "topic":{"refusal":"403 Resource not accessible by integration"}}}.
//
// A full ruleset has id, name, target, source_type, enforcement,
// conditions:{ref_name:{include,exclude},repository_name:{include,exclude},
// repository_id:{repository_ids}} and rules:[{type,parameters}]. REST rules have
// no id. Classic protection's required_status_checks holds contexts and/or
// checks:[{context,app_id}]; null means no required checks. Only a 404 protection
// answer writes none:true; a 403 writes refusal. Other full JSON members stay intact.
type RawRules struct {
	ReadAt                      time.Time                `json:"readAt"`
	RepositoryID                int64                    `json:"repositoryId"`
	DefaultBranch               string                   `json:"defaultBranch"`
	Rulesets                    []json.RawMessage        `json:"rulesets"`
	RulesetsRefusal             string                   `json:"rulesetsRefusal,omitempty"`
	OrganizationRulesetsRefusal string                   `json:"organizationRulesetsRefusal,omitempty"`
	Classic                     map[string]RawProtection `json:"classic"`
}

// RawProtection distinguishes no protection from a failed read.
type RawProtection struct {
	Protection json.RawMessage `json:"protection,omitempty"`
	None       bool            `json:"none,omitempty"`
	Refusal    string          `json:"refusal,omitempty"`
}

// RulesFacts is the reconstruction input decoded from a RawRules snapshot.
type RulesFacts struct {
	ReadAt                      time.Time
	RepositoryID                int64
	DefaultBranch               string
	RulesetsRefusal             string
	OrganizationRulesetsRefusal string
	Sets                        []recon.Ruleset
	Contexts                    map[string][]string
	Unread                      map[string]string
}

// ParseRules reads full REST rulesets, converting keyed REST conditions to
// recon's condition list without inventing the audit ids that REST omits.
func ParseRules(body []byte) (RulesFacts, error) {
	var raw RawRules
	if err := decodeRecorded(body, &raw); err != nil {
		return RulesFacts{}, fmt.Errorf("rules: %w", err)
	}
	if raw.ReadAt.IsZero() || raw.RepositoryID < 1 || raw.DefaultBranch == "" || (raw.Rulesets == nil && raw.RulesetsRefusal == "") {
		return RulesFacts{}, errors.New("rules lack readAt, repositoryId, defaultBranch or rulesets")
	}
	facts := RulesFacts{ReadAt: raw.ReadAt, RepositoryID: raw.RepositoryID, DefaultBranch: raw.DefaultBranch,
		RulesetsRefusal: raw.RulesetsRefusal, OrganizationRulesetsRefusal: raw.OrganizationRulesetsRefusal,
		Contexts: make(map[string][]string), Unread: make(map[string]string)}
	for i, item := range raw.Rulesets {
		var set struct {
			ID          int64                      `json:"id"`
			Name        string                     `json:"name"`
			Target      string                     `json:"target"`
			Source      string                     `json:"source_type"`
			Enforcement string                     `json:"enforcement"`
			Conditions  map[string]json.RawMessage `json:"conditions"`
			Rules       []recon.Rule               `json:"rules"`
		}
		if err := json.Unmarshal(item, &set); err != nil || set.ID < 1 || set.Target == "" {
			return facts, fmt.Errorf("ruleset %d is not a full REST ruleset", i+1)
		}
		if set.Target == "tag" {
			continue
		}
		if set.Target != "branch" {
			return facts, fmt.Errorf("ruleset %d has unsupported target %q", set.ID, set.Target)
		}
		parsed := recon.Ruleset{ID: set.ID, Name: set.Name, SourceType: set.Source, Enforcement: set.Enforcement, Rules: set.Rules}
		if set.Conditions != nil {
			parsed.Conditions = make([]recon.Condition, 0, len(set.Conditions))
			for _, target := range slices.Sorted(maps.Keys(set.Conditions)) {
				parsed.Conditions = append(parsed.Conditions, recon.Condition{Target: target, Parameters: set.Conditions[target]})
			}
		}
		facts.Sets = append(facts.Sets, parsed)
	}
	for _, branch := range slices.Sorted(maps.Keys(raw.Classic)) {
		protection := raw.Classic[branch]
		switch {
		case protection.Refusal != "":
			facts.Unread[branch] = protection.Refusal
		case protection.None && len(protection.Protection) != 0:
			return facts, fmt.Errorf("classic protection of %s claims both none and a protection", branch)
		case protection.None:
			facts.Contexts[branch] = nil
		case len(protection.Protection) == 0 || isNull(protection.Protection):
			facts.Unread[branch] = "classic protection was not read"
		default:
			var fields struct {
				Checks json.RawMessage `json:"required_status_checks"`
			}
			if err := json.Unmarshal(protection.Protection, &fields); err != nil || fields.Checks == nil {
				return facts, fmt.Errorf("classic protection of %s lacks required_status_checks", branch)
			}
			if isNull(fields.Checks) {
				facts.Contexts[branch] = nil
				continue
			}
			var checks struct {
				Contexts []string `json:"contexts"`
				Checks   []struct {
					Context string `json:"context"`
				} `json:"checks"`
			}
			if err := json.Unmarshal(fields.Checks, &checks); err != nil || (checks.Contexts == nil && checks.Checks == nil) {
				return facts, fmt.Errorf("classic protection of %s has no contexts or checks", branch)
			}
			for _, check := range checks.Checks {
				checks.Contexts = append(checks.Contexts, check.Context)
			}
			slices.Sort(checks.Contexts)
			facts.Contexts[branch] = slices.Compact(checks.Contexts)
		}
	}
	return facts, nil
}

// RawGrants is grants/<owner>__<repo>.json:
// {"readAt":"...","collaborators":[<REST collaborator>],"teams":[
//
//	 {"slug":"reviewers","permission":"push","parent":{"slug":"parent"},"members":[{"login":"alice"}]}],
//	"organization":{"default_repository_permission":"read"},
//	"members":{"admin":[{"login":"alice"}],"member":[{"login":"bob"}]},
//	"installations":{"total_count":1,"installations":[{"id":7,"app_id":8,"app_slug":"legion-reviewer",
//	   "repository_selection":"all","permissions":{"contents":"write"},"suspended_at":null}]},
//	"refusals":{"collaborators":"403 ...","team:reviewers:members":"403 ..."}}.
//
// Collaborators retain login, role_name and permissions:{admin,maintain,push,triage,pull}.
// Teams include every parent-chain team, with permission:"" where it has no
// direct repository grant, and a null parent for a root. Teams' members are full
// REST member objects. Members' admin/member lists are the answers of the two
// role-filtered routes. Refusal keys are collaborators, teams, organization,
// members:admin, members:member, installations, team:<slug>:members or
// team:<slug>:parent. A refused piece is omitted, never written as a clean [].
type RawGrants struct {
	ReadAt        time.Time                  `json:"readAt"`
	Collaborators json.RawMessage            `json:"collaborators,omitempty"`
	Teams         []RawGrantTeam             `json:"teams"`
	Organization  json.RawMessage            `json:"organization,omitempty"`
	Members       map[string]json.RawMessage `json:"members,omitempty"`
	Installations json.RawMessage            `json:"installations,omitempty"`
	Refusals      map[string]string          `json:"refusals,omitempty"`
}

// RawGrantTeam joins a REST team read to its members read.
type RawGrantTeam struct {
	Slug       string          `json:"slug"`
	Permission string          `json:"permission"`
	Parent     json.RawMessage `json:"parent"`
	Members    json.RawMessage `json:"members,omitempty"`
}

// GrantsFacts holds decoded grants plus each failed piece's reason.
type GrantsFacts struct {
	ReadAt time.Time
	Input  recon.PermissionInput
	Unread map[string]string
}

type grantLogin struct {
	Login string `json:"login"`
}

// ParseGrants reads each grant component independently; a refusal or an omitted
// component stays named and cannot become an empty successful grant list.
func ParseGrants(body []byte) (GrantsFacts, error) {
	var raw RawGrants
	if err := decodeRecorded(body, &raw); err != nil {
		return GrantsFacts{}, fmt.Errorf("grants: %w", err)
	}
	if raw.ReadAt.IsZero() {
		return GrantsFacts{}, errors.New("grants lack readAt")
	}
	facts := GrantsFacts{ReadAt: raw.ReadAt, Unread: maps.Clone(raw.Refusals)}
	if facts.Unread == nil {
		facts.Unread = make(map[string]string)
	}
	read := func(key string, value json.RawMessage, dst any) error {
		if facts.Unread[key] != "" {
			return nil
		}
		if len(value) == 0 || isNull(value) {
			facts.Unread[key] = key + " was not read"
			return nil
		}
		if err := json.Unmarshal(value, dst); err != nil {
			return fmt.Errorf("grants %s: %w", key, err)
		}
		return nil
	}
	var collaborators []struct {
		Login string `json:"login"`
		Role  string `json:"role_name"`
	}
	if err := read("collaborators", raw.Collaborators, &collaborators); err != nil {
		return facts, err
	}
	for _, collaborator := range collaborators {
		if collaborator.Login == "" {
			return facts, errors.New("grants collaborator lacks login")
		}
		facts.Input.Direct = append(facts.Input.Direct, recon.Collaborator{Login: collaborator.Login, Role: collaborator.Role})
	}
	if raw.Teams == nil && facts.Unread["teams"] == "" {
		facts.Unread["teams"] = "teams were not read"
	}
	for _, team := range raw.Teams {
		if team.Slug == "" {
			return facts, errors.New("grants team lacks slug")
		}
		parsed := recon.Team{Slug: team.Slug, Permission: team.Permission}
		parentKey := "team:" + team.Slug + ":parent"
		if len(team.Parent) == 0 && facts.Unread[parentKey] == "" {
			facts.Unread[parentKey] = "team parent was not read"
		} else if len(team.Parent) > 0 && !isNull(team.Parent) {
			var fields struct {
				Slug string `json:"slug"`
			}
			if err := json.Unmarshal(team.Parent, &fields); err != nil || fields.Slug == "" {
				return facts, fmt.Errorf("grants team %s has invalid parent", team.Slug)
			}
			parsed.Parent = fields.Slug
		}
		var members []grantLogin
		if err := read("team:"+team.Slug+":members", team.Members, &members); err != nil {
			return facts, err
		}
		for _, member := range members {
			if member.Login == "" {
				return facts, fmt.Errorf("grants team %s member lacks login", team.Slug)
			}
			parsed.Members = append(parsed.Members, member.Login)
		}
		facts.Input.Teams = append(facts.Input.Teams, parsed)
	}
	var organization struct {
		Base string `json:"default_repository_permission"`
	}
	if err := read("organization", raw.Organization, &organization); err != nil {
		return facts, err
	}
	facts.Input.BasePermission = organization.Base
	for _, role := range []string{"admin", "member"} {
		var members []grantLogin
		if err := read("members:"+role, raw.Members[role], &members); err != nil {
			return facts, err
		}
		for _, member := range members {
			if member.Login == "" {
				return facts, errors.New("grants organization member lacks login")
			}
			facts.Input.Members = append(facts.Input.Members, recon.OrgMember{Login: member.Login, Role: role})
		}
	}
	var installations struct {
		Total *int `json:"total_count"`
		Items []struct {
			ID          int64             `json:"app_id"`
			Slug        string            `json:"app_slug"`
			Selection   string            `json:"repository_selection"`
			Permissions map[string]string `json:"permissions"`
			Suspended   time.Time         `json:"suspended_at"`
		} `json:"installations"`
	}
	if err := read("installations", raw.Installations, &installations); err != nil {
		return facts, err
	}
	if facts.Unread["installations"] == "" && (installations.Total == nil || installations.Items == nil) {
		return facts, errors.New("grants installations lack total_count or installations")
	}
	for _, installation := range installations.Items {
		facts.Input.Installations = append(facts.Input.Installations, recon.Installation{ID: installation.ID, Slug: installation.Slug,
			Selection: installation.Selection, Permissions: installation.Permissions, Suspended: !installation.Suspended.IsZero()})
	}
	return facts, nil
}

// decodeRecorded applies the raw wrapper's unknown-member check and refuses
// trailing JSON; GitHub's nested response objects keep their full field sets.
func decodeRecorded(body []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("trailing data after recorded facts")
	}
	return nil
}

func factKind(kind string) bool {
	switch kind {
	case "draft", "head", "base", "stack", "checks", "statuses", "required-checks", "reviewer-permission":
		return true
	}
	return false
}

func permissionRefusal(unread map[string]string, login string) string {
	var reasons []string
	for _, key := range slices.Sorted(maps.Keys(unread)) {
		if (key == "installations") == strings.HasSuffix(login, "[bot]") && unread[key] != "" {
			reasons = append(reasons, key+": "+unread[key])
		}
	}
	return strings.Join(reasons, "; ")
}
