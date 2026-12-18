package collect

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/recon"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// branchNotProtected is GitHub's message of its 404 of a branch's protection where the branch
// stands with none, which tells it from a 404 of a branch GitHub does not have.
const branchNotProtected = "Branch not protected"

// readRules reads the repository's rules snapshot, rules/<owner>__<repo>.json, with its owner's
// admin read token: the rulesets that reach it (GET .../rulesets?includes_parents=true), each
// branch ruleset whole, from the repository or from its organization, and the classic protection
// of each base branch the window reads. A listing GitHub refuses, a ruleset of it the collection
// could not read whole and a ruleset of a target the reconstruction does not read are refusals the
// snapshot holds, which leave every branch's required contexts unread; an organization ruleset
// GitHub refuses is held apart, as GitHub refuses the read of one with the admin read grant. A
// protection GitHub answers 404 "Branch not protected" of is none; any other refusal of it is
// held as that branch's refusal. A snapshot the collection before this one wrote whole is taken.
func (c *collection) readRules(ctx context.Context, r *repoReads) error {
	scope := window.UnreadableInput{Repo: r.name, Kind: window.FactRequiredChecks}
	// The read of the snapshot stands for the earlier entries of the kind, a want of the admin
	// grant among them: a resume given the grant names what this read leaves unread alone.
	c.triedIn(scope)
	name := rawPath(raw.RawRulesDir, raw.RepoDir(r.name)+".json")
	if body, reused, err := c.reuse(name); err != nil {
		return err
	} else if reused {
		facts, err := raw.ParseRules(body)
		if err != nil {
			return fmt.Errorf("collect: %s of the collection before this one: %w", name, err)
		}
		r.rules = &facts
		c.rulesUnread(r)
		return nil
	}
	if r.id < 1 || r.defaultBranch == "" {
		scope.Reason, scope.Detail = "unread-repository", "GitHub's answer of the repository named no id or default branch, "+
			"which its rulesets' conditions are read by"
		c.cannotReadIn(scope)
		return nil
	}
	admin := grant{owner: r.owner, admin: true}
	snapshot := raw.RawRules{ReadAt: c.github.clock().UTC(), RepositoryID: r.id, DefaultBranch: r.defaultBranch,
		Classic: map[string]raw.RawProtection{}}
	listing := c.repository(r.name).JoinPath("rulesets")
	listing.RawQuery = url.Values{"includes_parents": {"true"}, "per_page": {strconv.Itoa(pageSize)}}.Encode()
	pages, err := c.github.pagesAs(ctx, admin, listing, nil)
	if reason, detail, failed := readFailure(err); failed {
		snapshot.RulesetsRefusal = "the listing of rulesets: " + refusalText(reason, detail)
	} else if err != nil {
		return fmt.Errorf("collect: the rulesets of %s: %w", r.name, err)
	} else if err := c.readRulesets(ctx, r, pages, &snapshot); err != nil {
		return err
	}
	for _, branch := range c.baseBranches(r) {
		protection, err := c.readProtection(ctx, r, branch)
		if err != nil {
			return err
		}
		snapshot.Classic[branch] = protection
	}
	content, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("collect: encode the rules of %s: %w", r.name, err)
	}
	facts, err := raw.ParseRules(content)
	if err != nil {
		scope.Reason, scope.Detail = "unreadable-answer", "GitHub's rulesets and branch protection: "+err.Error()
		c.cannotReadIn(scope)
		return nil
	}
	r.rules = &facts
	c.rulesUnread(r)
	return c.put(name, content)
}

// rulesUnread names each refusal the repository's rules snapshot holds as an input the window
// lacks, of the kind required-checks: the listing's or a ruleset's, an organization ruleset's,
// each for every branch, and each branch's classic protection, for that branch. A snapshot taken
// from the collection before this one names them as the one written did.
func (c *collection) rulesUnread(r *repoReads) {
	scope := window.UnreadableInput{Repo: r.name, Kind: window.FactRequiredChecks, Reason: ReasonRefused}
	for _, refused := range []struct{ what, text string }{
		{"rulesets", r.rules.RulesetsRefusal}, {"organization rulesets", r.rules.OrganizationRulesetsRefusal},
	} {
		if refused.text != "" {
			named := scope
			named.Detail = refused.what + ": " + refused.text
			c.cannotReadIn(named)
		}
	}
	for _, branch := range sortedKeys(r.rules.Unread) {
		named := scope
		named.Subject, named.Detail = branch, "classic protection: "+r.rules.Unread[branch]
		c.cannotReadIn(named)
	}
}

// ReasonRefused is why a piece of a rules or grants snapshot is an input the window lacks: GitHub
// refused its read, or answered it in a shape the reconstruction cannot read, which the snapshot
// holds as the piece's refusal and the detail names.
const ReasonRefused = "refused"

// readRulesets reads each ruleset the listing's pages name into the snapshot, whole and by its id,
// from the repository or the organization its source names, in the order of their ids: a tag
// ruleset too, which requires no context of a branch. A ruleset GitHub refuses is held as a refusal
// of the snapshot, an organization's apart, and so is one GitHub answers with no JSON object and
// one of a target the reconstruction does not read, neither of which the snapshot can hold. An
// organization's ruleset is read once a collection for every repository of the owner (readOrg).
func (c *collection) readRulesets(ctx context.Context, r *repoReads, pages []json.RawMessage, snapshot *raw.RawRules) error {
	type listed struct {
		id     int64
		target string
		source string
		from   string
	}
	var sets []listed
	for _, page := range pages {
		var items []json.RawMessage
		if err := json.Unmarshal(page, &items); err != nil {
			snapshot.RulesetsRefusal = "the listing of rulesets is no JSON array"
			return nil
		}
		for _, item := range items {
			var fields struct {
				ID     int64  `json:"id"`
				Target string `json:"target"`
				Source string `json:"source_type"`
				From   string `json:"source"`
			}
			if err := json.Unmarshal(item, &fields); err != nil || fields.ID < 1 {
				snapshot.RulesetsRefusal = "a ruleset of the listing names no id"
				return nil
			}
			sets = append(sets, listed{id: fields.ID, target: fields.Target, source: fields.Source, from: fields.From})
		}
	}
	slices.SortStableFunc(sets, func(a, b listed) int { return cmp.Compare(a.id, b.id) })
	snapshot.Rulesets = []json.RawMessage{}
	var refused, orgRefused []string
	admin := grant{owner: r.owner, admin: true}
	for _, set := range sets {
		id := strconv.FormatInt(set.id, 10)
		var body json.RawMessage
		var err error
		switch set.source {
		case "Repository":
			body, _, err = c.github.readAs(ctx, admin, c.repository(r.name).JoinPath("rulesets", id))
		case "Organization":
			body, err = c.readOrgAs(ctx, admin, c.github.api.JoinPath("orgs", cmp.Or(set.from, r.owner), "rulesets", id))
		default:
			orgRefused = append(orgRefused, fmt.Sprintf("ruleset %s of the source %q is not read", id, set.source))
			continue
		}
		reason, detail, failed := readFailure(err)
		switch {
		case failed && set.source == "Organization":
			orgRefused = append(orgRefused, "ruleset "+id+": "+refusalText(reason, detail))
		case failed:
			refused = append(refused, "ruleset "+id+": "+refusalText(reason, detail))
		case err != nil:
			return fmt.Errorf("collect: the ruleset %s of %s: %w", id, r.name, err)
		case set.target != "branch" && set.target != "tag":
			refused = append(refused, fmt.Sprintf("ruleset %s targets %q, which the reconstruction does not read", id, set.target))
		case !jsonObject(body) && set.source == "Organization":
			orgRefused = append(orgRefused, "ruleset "+id+": GitHub's answer of it is no JSON object")
		case !jsonObject(body):
			refused = append(refused, "ruleset "+id+": GitHub's answer of it is no JSON object")
		default:
			snapshot.Rulesets = append(snapshot.Rulesets, compacted(body))
		}
	}
	snapshot.RulesetsRefusal = strings.Join(refused, "; ")
	snapshot.OrganizationRulesetsRefusal = strings.Join(orgRefused, "; ")
	return nil
}

// readProtection reads the classic protection of one branch: the protection GitHub answers, none
// where it answers 404 "Branch not protected", and the refusal it answers otherwise. An answer
// that names no required_status_checks is unread: the 404 is the one answer observed to say a
// branch requires none.
func (c *collection) readProtection(ctx context.Context, r *repoReads, branch string) (raw.RawProtection, error) {
	body, _, err := c.github.readAs(ctx, grant{owner: r.owner, admin: true},
		c.repository(r.name).JoinPath("branches", branch, "protection"))
	var missing *notFound
	if errors.As(err, &missing) && strings.Contains(missing.body, branchNotProtected) {
		return raw.RawProtection{None: true}, nil
	}
	if reason, detail, failed := readFailure(err); failed {
		return raw.RawProtection{Refusal: refusalText(reason, detail)}, nil
	}
	if err != nil {
		return raw.RawProtection{}, fmt.Errorf("collect: the protection of %s %s: %w", r.name, branch, err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil || members == nil {
		return raw.RawProtection{Refusal: "GitHub's answer of the protection is no JSON object"}, nil
	}
	if _, named := members["required_status_checks"]; !named {
		return raw.RawProtection{Refusal: "GitHub's answer of the protection names no required_status_checks, and only its " +
			"404 \"" + branchNotProtected + "\" says a branch requires none"}, nil
	}
	return raw.RawProtection{Protection: compacted(body)}, nil
}

// baseBranches is each base branch the window reads of the repository: each pull request's base,
// each base its GraphQL facts say it stood on, and each merge group's.
func (c *collection) baseBranches(r *repoReads) []string {
	branches := map[string]bool{}
	for _, number := range r.factPulls() {
		branches[r.pulls[number].BaseRef] = true
		if facts, held := r.facts[number]; held && facts.BaseRefName != nil && facts.TimelineItems != nil {
			branches[*facts.BaseRefName] = true
			for _, node := range facts.TimelineItems.Nodes {
				if node.Type == "BaseRefChangedEvent" {
					branches[node.PreviousRefName], branches[node.CurrentRefName] = true, true
				}
			}
		}
	}
	for _, run := range r.runs {
		if run.Group != nil {
			branches[run.Group.Base] = true
		}
	}
	delete(branches, "")
	return sortedKeys(branches)
}

// orgGrants is what a collection read of an owner's organization for the grants of each of its
// repositories: its base permission, its members by role and its App installations, each as the
// grants snapshot holds it, and the refusal of each piece GitHub refused.
type orgGrants struct {
	organization  json.RawMessage
	members       map[string]json.RawMessage
	installations json.RawMessage
	refusals      map[string]string
}

// readGrants reads the repository's grants snapshot, grants/<owner>__<repo>.json, with its owner's
// admin read token: its direct collaborators, its teams with each team's parent chain and each
// chain team's members, and its organization's base permission, members by role and App
// installations, which are read once for every repository of the owner. Each piece GitHub refuses
// is left out and held as a refusal of its own. A snapshot the collection before this one wrote
// whole is taken.
func (c *collection) readGrants(ctx context.Context, r *repoReads) error {
	scope := window.UnreadableInput{Repo: r.name, Kind: window.FactReviewerPermission}
	// The read of the snapshot stands for the earlier entries of the kind, a want of the admin
	// grant among them.
	c.triedIn(scope)
	name := rawPath(raw.RawGrantsDir, raw.RepoDir(r.name)+".json")
	if body, reused, err := c.reuse(name); err != nil {
		return err
	} else if reused {
		facts, err := raw.ParseGrants(body)
		if err != nil {
			return fmt.Errorf("collect: %s of the collection before this one: %w", name, err)
		}
		r.grants = &facts
		c.grantsUnread(r)
		return nil
	}
	admin := grant{owner: r.owner, admin: true}
	snapshot := raw.RawGrants{ReadAt: c.github.clock().UTC(), Refusals: map[string]string{}}
	refused := refusalInto(snapshot.Refusals, "the grants of "+r.name)
	collaborators := c.repository(r.name).JoinPath("collaborators")
	collaborators.RawQuery = url.Values{"affiliation": {"direct"}, "per_page": {strconv.Itoa(pageSize)}}.Encode()
	var direct []struct {
		Login       string          `json:"login"`
		Role        string          `json:"role_name"`
		Permissions json.RawMessage `json:"permissions"`
	}
	if err := c.readList(ctx, admin, collaborators, &direct); err != nil {
		if err := refused("collaborators", err); err != nil {
			return err
		}
	} else if snapshot.Collaborators, err = json.Marshal(orEmpty(direct)); err != nil {
		return err
	}
	teams, err := c.readTeams(ctx, r, refused)
	if err != nil {
		return err
	}
	snapshot.Teams = teams
	org, err := c.readOrgGrants(ctx, r.owner)
	if err != nil {
		return err
	}
	snapshot.Organization, snapshot.Installations = org.organization, org.installations
	snapshot.Members = maps.Clone(org.members)
	maps.Copy(snapshot.Refusals, org.refusals)
	content, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("collect: encode the grants of %s: %w", r.name, err)
	}
	facts, err := raw.ParseGrants(content)
	if err != nil {
		scope.Reason, scope.Detail = "unreadable-answer", "GitHub's grants: "+err.Error()
		c.cannotReadIn(scope)
		return nil
	}
	r.grants = &facts
	c.grantsUnread(r)
	return c.put(name, content)
}

// grantsUnread names each piece the repository's grants snapshot holds a refusal of, or holds no
// read of, as an input the window lacks, of the kind reviewer-permission, under the key the
// snapshot names it by (raw.RawGrants). A snapshot taken from the collection before this one
// names them as the one written did.
func (c *collection) grantsUnread(r *repoReads) {
	for _, key := range sortedKeys(r.grants.Unread) {
		c.cannotReadIn(window.UnreadableInput{Repo: r.name, Kind: window.FactReviewerPermission, Reason: ReasonRefused,
			Detail: key + ": " + r.grants.Unread[key]})
	}
}

// grantTeam is a team as GitHub lists it: its slug, its permission on the repository and its
// parent team.
type grantTeam struct {
	Slug       string `json:"slug"`
	Permission string `json:"permission"`
	Parent     *struct {
		Slug string `json:"slug"`
	} `json:"parent"`
}

// readTeams reads the repository's teams, each team's parent chain up to a team with none, read
// whole where the repository's listing does not hold it (with no permission of its own on the
// repository), and the members of each, in the order of their slugs. A team's parent and members
// are the organization's, read once a collection for every repository of the owner (readOrg). A
// refused piece is handed to refused: the listing as "teams", which answers no team, the read of a
// team's parent as team:<child>:parent, which leaves the chain above it out, and the members of a
// team as team:<slug>:members, which leave them out.
func (c *collection) readTeams(ctx context.Context, r *repoReads, refused func(string, error) error) ([]raw.RawGrantTeam, error) {
	admin := grant{owner: r.owner, admin: true}
	listing := c.repository(r.name).JoinPath("teams")
	listing.RawQuery = url.Values{"per_page": {strconv.Itoa(pageSize)}}.Encode()
	var listed []grantTeam
	if err := c.readList(ctx, admin, listing, &listed); err != nil {
		return nil, refused("teams", err)
	}
	teams := map[string]grantTeam{}
	for _, team := range listed {
		if team.Slug == "" {
			return nil, refused("teams", &unreadableAnswer{what: "a team of the listing names no slug"})
		}
		teams[team.Slug] = team
	}
	for pending := sortedKeys(teams); len(pending) > 0; pending = pending[1:] {
		team := teams[pending[0]]
		if team.Parent == nil || team.Parent.Slug == "" {
			continue
		}
		if _, held := teams[team.Parent.Slug]; held {
			continue
		}
		var parent grantTeam
		body, err := c.readOrgAs(ctx, admin, c.github.api.JoinPath("orgs", r.owner, "teams", team.Parent.Slug))
		if err == nil && (json.Unmarshal(body, &parent) != nil || parent.Slug == "") {
			err = &unreadableAnswer{what: "GitHub's answer of the team " + team.Parent.Slug + " names no slug"}
		}
		if err != nil {
			if err := refused("team:"+team.Slug+":parent", err); err != nil {
				return nil, err
			}
			continue
		}
		parent.Permission = ""
		teams[parent.Slug] = parent
		pending = append(pending, parent.Slug)
	}
	kept := make([]raw.RawGrantTeam, 0, len(teams))
	for _, slug := range sortedKeys(teams) {
		team := teams[slug]
		held := raw.RawGrantTeam{Slug: slug, Permission: team.Permission, Parent: json.RawMessage("null")}
		if team.Parent != nil && team.Parent.Slug != "" {
			held.Parent, _ = json.Marshal(map[string]string{"slug": team.Parent.Slug})
		}
		members := c.github.api.JoinPath("orgs", r.owner, "teams", slug, "members")
		members.RawQuery = url.Values{"per_page": {strconv.Itoa(pageSize)}}.Encode()
		body, err := c.readOrg(admin, members, func() (json.RawMessage, error) {
			var logins []grantLogin
			if err := c.readList(ctx, admin, members, &logins); err != nil {
				return nil, err
			}
			return json.Marshal(orEmpty(logins))
		})
		if err != nil {
			if err := refused("team:"+slug+":members", err); err != nil {
				return nil, err
			}
		} else {
			held.Members = body
		}
		kept = append(kept, held)
	}
	return kept, nil
}

// grantLogin is an account of a listing, by its login alone.
type grantLogin struct {
	Login string `json:"login"`
}

// refusalInto is a refused callback of the reads of what: it holds the refusal of a piece under
// its key in refusals, and answers any other error.
func refusalInto(refusals map[string]string, what string) func(key string, err error) error {
	return func(key string, err error) error {
		reason, detail, failed := readFailure(err)
		if !failed {
			return fmt.Errorf("collect: %s, %s: %w", what, key, err)
		}
		refusals[key] = refusalText(reason, detail)
		return nil
	}
}

// orgPlace is a place of an organization that the admin grant of owner reads.
type orgPlace struct{ owner, place string }

// orgAnswer is GitHub's answer of an organization's place, or its refusal of the read.
type orgAnswer struct {
	body json.RawMessage
	err  error
}

// readOrg is read's answer of place, a place of an organization that g, an owner's admin grant,
// reads the same for each repository of the owner: it is read once a collection, and each later
// read of it answers the body, or the refusal, the first read gave. An error that ends the
// collection, which no refusal is (readFailure), is never kept.
func (c *collection) readOrg(g grant, place *url.URL, read func() (json.RawMessage, error)) (json.RawMessage, error) {
	key := orgPlace{owner: g.owner, place: place.String()}
	if held, ok := c.orgReads[key]; ok {
		return held.body, held.err
	}
	body, err := read()
	if _, _, failed := readFailure(err); err == nil || failed {
		if c.orgReads == nil {
			c.orgReads = map[orgPlace]orgAnswer{}
		}
		c.orgReads[key] = orgAnswer{body: body, err: err}
	}
	return body, err
}

// readOrgAs is the answer of page, a place of an organization read with g (readOrg).
func (c *collection) readOrgAs(ctx context.Context, g grant, page *url.URL) (json.RawMessage, error) {
	return c.readOrg(g, page, func() (json.RawMessage, error) {
		body, _, err := c.github.readAs(ctx, g, page)
		return body, err
	})
}

// readOrgGrants is what the collection reads of the owner's organization for its repositories'
// grants, read once a collection: its base permission (GET /orgs/<owner>), its members by role
// and its App installations, each installation with its app, its repository selection, its
// permissions and whether it is suspended.
func (c *collection) readOrgGrants(ctx context.Context, owner string) (*orgGrants, error) {
	if held := c.orgs[owner]; held != nil {
		return held, nil
	}
	admin := grant{owner: owner, admin: true}
	org := &orgGrants{members: map[string]json.RawMessage{}, refusals: map[string]string{}}
	refused := refusalInto(org.refusals, "the organization "+owner)
	body, _, err := c.github.readAs(ctx, admin, c.github.api.JoinPath("orgs", owner))
	var base struct {
		Permission string `json:"default_repository_permission"`
	}
	switch {
	case err != nil:
		if err := refused("organization", err); err != nil {
			return nil, err
		}
	case json.Unmarshal(body, &base) != nil || base.Permission == "":
		org.refusals["organization"] = "GitHub's answer names no default_repository_permission"
	default:
		org.organization, _ = json.Marshal(base)
	}
	for _, role := range []string{"admin", "member"} {
		members := c.github.api.JoinPath("orgs", owner, "members")
		members.RawQuery = url.Values{"role": {role}, "per_page": {strconv.Itoa(pageSize)}}.Encode()
		var logins []grantLogin
		if err := c.readList(ctx, admin, members, &logins); err != nil {
			if err := refused("members:"+role, err); err != nil {
				return nil, err
			}
			continue
		}
		if org.members[role], err = json.Marshal(orEmpty(logins)); err != nil {
			return nil, err
		}
	}
	installations, err := c.readInstallations(ctx, owner)
	if err != nil {
		if err := refused("installations", err); err != nil {
			return nil, err
		}
	}
	org.installations = installations
	if c.orgs == nil {
		c.orgs = map[string]*orgGrants{}
	}
	c.orgs[owner] = org
	return org, nil
}

// readInstallations reads the owner's App installations, every page, as one
// {total_count, installations} object with the members the reconstruction reads of each.
func (c *collection) readInstallations(ctx context.Context, owner string) (json.RawMessage, error) {
	first := c.github.api.JoinPath("orgs", owner, "installations")
	first.RawQuery = url.Values{"per_page": {strconv.Itoa(pageSize)}}.Encode()
	pages, err := c.github.pagesAs(ctx, grant{owner: owner, admin: true}, first, nil)
	if err != nil {
		return nil, err
	}
	type installation struct {
		ID          int64           `json:"id"`
		AppID       int64           `json:"app_id"`
		AppSlug     string          `json:"app_slug"`
		Selection   string          `json:"repository_selection"`
		Permissions json.RawMessage `json:"permissions"`
		Suspended   json.RawMessage `json:"suspended_at"`
	}
	var joined struct {
		Total         *int           `json:"total_count"`
		Installations []installation `json:"installations"`
	}
	for _, page := range pages {
		var one struct {
			Total         *int           `json:"total_count"`
			Installations []installation `json:"installations"`
		}
		if err := json.Unmarshal(page, &one); err != nil || one.Total == nil || one.Installations == nil {
			return nil, &unreadableAnswer{what: "a page of the installations holds no total_count or installations"}
		}
		if joined.Total == nil {
			joined.Total = one.Total
		}
		joined.Installations = append(joined.Installations, one.Installations...)
	}
	joined.Installations = orEmpty(joined.Installations)
	return json.Marshal(joined)
}

// readList reads every page of a JSON array listing, carrying the grant's token, into items.
func (c *collection) readList(ctx context.Context, g grant, first *url.URL, items any) error {
	pages, err := c.github.pagesAs(ctx, g, first, nil)
	if err != nil {
		return err
	}
	var joined []json.RawMessage
	for _, page := range pages {
		var one []json.RawMessage
		if err := json.Unmarshal(page, &one); err != nil || one == nil {
			return &unreadableAnswer{what: "a page of " + first.Path + " is no JSON array"}
		}
		joined = append(joined, one...)
	}
	content, err := json.Marshal(orEmpty(joined))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(content, items); err != nil {
		return &unreadableAnswer{what: "an item of " + first.Path + ": " + err.Error()}
	}
	return nil
}

// compacted is a JSON value with no white space between its tokens, as a snapshot holds each
// answer it joins.
func compacted(value json.RawMessage) json.RawMessage {
	content, err := json.Marshal(value)
	if err != nil {
		return value
	}
	return content
}

// jsonObject says whether body is one JSON object: an answer GitHub gave with a 200 that is not
// would leave the snapshot that joins it no JSON to encode.
func jsonObject(body []byte) bool {
	var members map[string]json.RawMessage
	return json.Unmarshal(body, &members) == nil && members != nil
}

// auditFamily is one family of an organization's audit log the reconstructions read: its action
// prefix, and the actions of it the collection leaves out, each of which changes no grant and no
// rule of a branch, and which are most of the family's entries.
type auditFamily struct {
	name    string
	without []string
}

// auditFamilies are the families of the audit log the reconstructions read, in the order they are
// read.
var auditFamilies = []auditFamily{
	{name: "repo", without: []string{"repo.download_zip", "repo.create_actions_secret", "repo.create_actions_variable",
		"repo.remove_actions_secret", "repo.remove_actions_variable", "repo.set_actions_cache_storage_policy",
		"repo.set_actions_fork_pr_approvals_policy", "repo.set_actions_retention_limit", "repo.update_actions_settings",
		"repo.codeql_enabled", "repo.codeql_disabled"}},
	{name: "team"},
	{name: "org", without: []string{"org.register_self_hosted_runner", "org.sso_response", "org.set_actions_cache_storage_policy",
		"org.set_actions_retention_limit", "org.runner_group_created", "org.runner_group_removed", "org.create_actions_secret",
		"org.create_actions_variable"}},
	{name: "integration_installation"},
	{name: "repository_ruleset"},
	{name: "protected_branch", without: []string{"protected_branch.policy_override", "protected_branch.rejected_ref_update"}},
}

// phrase is the audit log's search of the family from the day since: its actions but those left
// out, created on or after that day.
func (f auditFamily) phrase(since string) string {
	terms := []string{"action:" + f.name}
	for _, action := range f.without {
		terms = append(terms, "-action:"+action)
	}
	return strings.Join(append(terms, "created:>="+since), " ")
}

// auditKeys are the members of an audit entry the reconstructions read, which the audit file
// keeps of each entry; GitHub's actor, request and token members are left out.
var auditKeys = []string{"@timestamp", "action", "repo", "branch", "user", "invitee", "permission", "old_repo_permission",
	"new_repo_permission", "old_permissions", "team", "name_was", "integration", "repository_selection", "permissions",
	"repositories_added_names", "repositories_removed_names", "permissions_added", "permissions_upgraded",
	"permissions_downgraded", "permissions_removed", "permissions_unchanged",
	"old_default_repository_permission", "new_default_repository_permission", "ruleset_id", "ruleset_name",
	"ruleset_source_type", "ruleset_enforcement", "ruleset_old_enforcement", "ruleset_conditions", "ruleset_rules",
	"ruleset_bypass_actors", "ruleset_conditions_added", "ruleset_conditions_deleted", "ruleset_conditions_updated",
	"ruleset_rules_added", "ruleset_rules_deleted", "ruleset_rules_updated", "ruleset_bypass_actors_added",
	"ruleset_bypass_actors_deleted", "old_required_status_checks"}

// readAudits reads the audit log of each owner of the window's repositories whose admin read token
// the collection holds (readAudit), up to the latest read of the snapshots of its repositories,
// which every snapshot's reconstruction undoes the entries after its own read of. The manifest
// names the audit read, with its interval and families, and each repository's required contexts
// and reviewer permission as read where its snapshot was; an owner whose token it holds not is
// named unread for want of the grant. A command that writes no raw directory reads none.
func (c *collection) readAudits(ctx context.Context) error {
	if c.out == "" {
		return nil
	}
	owners := map[string][]*repoReads{}
	for _, r := range c.repos {
		owners[r.owner] = append(owners[r.owner], r)
	}
	for _, owner := range sortedKeys(owners) {
		scope := window.UnreadableInput{Owner: owner, Kind: kindAudit}
		if _, held := c.github.admin[owner]; !held {
			scope.Reason, scope.Detail = ReasonNoAdminGrant, noAdminGrant(owner)
			c.cannotReadIn(scope)
			continue
		}
		// The read stands for the owner's earlier entry, a want of the admin grant among them.
		c.triedIn(scope)
		var to time.Time
		fresh := false
		for _, r := range owners[owner] {
			for _, read := range []struct {
				at   time.Time
				file string
			}{{rulesReadAt(r.rules), rawPath(raw.RawRulesDir, raw.RepoDir(r.name)+".json")},
				{grantsReadAt(r.grants), rawPath(raw.RawGrantsDir, raw.RepoDir(r.name)+".json")}} {
				if read.at.IsZero() {
					continue
				}
				to = maxTime(to, read.at)
				fresh = fresh || !c.takes(read.file)
			}
		}
		if to.IsZero() {
			scope.Reason, scope.Detail = "no-snapshot", "no rules or grants snapshot of a repository of "+owner+
				" was read, which the audit log is read up to"
			c.cannotReadIn(scope)
			continue
		}
		unread, err := c.readAudit(ctx, owner, to, fresh)
		if err != nil {
			return err
		}
		if len(unread) > 0 {
			// Every reconstruction of the owner's repositories undoes the log's entries, so a
			// family the collection could not read leaves both of them unread.
			for _, r := range owners[owner] {
				for _, kind := range []string{window.FactRequiredChecks, window.FactReviewerPermission} {
					c.cannotReadIn(window.UnreadableInput{Repo: r.name, Kind: kind, Reason: "audit-unread",
						Detail: "the audit log of " + owner + " was not read in full: the families " + strings.Join(unread, ", ")})
				}
			}
			continue
		}
		families := make([]string, 0, len(auditFamilies))
		for _, family := range auditFamilies {
			families = append(families, family.name)
		}
		c.record(raw.RawRecorded{Owner: owner, Kind: kindAudit, From: c.cfg.From.UTC(), To: to.UTC(), Families: families})
		for _, r := range owners[owner] {
			if r.rules != nil {
				c.recordRepo(r, window.FactRequiredChecks)
			}
			if r.grants != nil {
				c.recordRepo(r, window.FactReviewerPermission)
			}
		}
	}
	return nil
}

// rulesReadAt is when a rules snapshot was read, zero for none.
func rulesReadAt(facts *raw.RulesFacts) time.Time {
	if facts == nil {
		return time.Time{}
	}
	return facts.ReadAt
}

// grantsReadAt is when a grants snapshot was read, zero for none.
func grantsReadAt(facts *raw.GrantsFacts) time.Time {
	if facts == nil {
		return time.Time{}
	}
	return facts.ReadAt
}

// readAudit reads the owner's audit log of each family (auditFamilies) with its admin read token,
// 100 entries a page in the order of their times, every page its Link header names to the last,
// from the day before the window's start, since the search reads days, and keeps each entry of
// [From, to] with the members the reconstructions read (auditKeys), oldest first, in
// audit/<owner>.jsonl: an empty file is a read of no entry. It answers each family it could not
// read, each named unread: a family GitHub refuses leaves no file written, so a resume reads the
// log again. A file the collection before this one wrote whole is taken, unless a snapshot of the
// owner was read again since, whose read the file's interval may stand before.
func (c *collection) readAudit(ctx context.Context, owner string, to time.Time, fresh bool) ([]string, error) {
	name := rawPath(raw.RawAuditDir, owner+".jsonl")
	if !fresh {
		if _, reused, err := c.reuseLines(name); err != nil || reused {
			return nil, err
		}
	}
	since := c.cfg.From.UTC().Add(-24 * time.Hour).Format(time.DateOnly)
	from, until := c.cfg.From.UnixMilli(), to.UnixMilli()
	type entry struct {
		at   int64
		line json.RawMessage
	}
	var entries []entry
	var unread []string
	for _, family := range auditFamilies {
		scope := window.UnreadableInput{Owner: owner, Kind: kindAudit, Subject: family.name}
		c.triedIn(scope)
		first := c.github.api.JoinPath("orgs", owner, "audit-log")
		first.RawQuery = url.Values{"phrase": {family.phrase(since)}, "per_page": {strconv.Itoa(pageSize)}, "order": {"asc"}}.Encode()
		var unreadable error
		_, err := c.github.pagesAs(ctx, grant{owner: owner, admin: true}, first, func(page []byte) (bool, error) {
			var items []json.RawMessage
			if err := json.Unmarshal(page, &items); err != nil || items == nil {
				unreadable = errors.New("a page of the audit log is no JSON array")
				return false, nil
			}
			for _, item := range items {
				at, line, err := keptAuditEntry(item)
				if err != nil {
					unreadable = err
					return false, nil
				}
				if at >= from && at <= until {
					entries = append(entries, entry{at: at, line: line})
				}
			}
			return true, nil
		})
		reason, detail, failed := readFailure(err)
		switch {
		case failed:
			scope.Reason, scope.Detail = reason, detail
		case err != nil:
			return nil, fmt.Errorf("collect: the audit log of %s, family %s: %w", owner, family.name, err)
		case unreadable != nil:
			scope.Reason, scope.Detail = "unreadable-answer", unreadable.Error()
		default:
			continue
		}
		c.cannotReadIn(scope)
		unread = append(unread, family.name)
	}
	if len(unread) > 0 {
		// A file the collection before this one wrote stays the directory's own: the manifest
		// names no audit read of it, so no reconstruction rests on it.
		if fresh && c.takes(name) {
			_, _, err := c.reuse(name)
			return unread, err
		}
		return unread, nil
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return cmp.Compare(a.at, b.at) })
	lines := make([]json.RawMessage, 0, len(entries))
	for _, kept := range entries {
		lines = append(lines, kept.line)
	}
	return nil, c.putLines(name, lines, true)
}

// keptAuditEntry is one audit entry's time, in milliseconds, and the entry with the members the
// reconstructions read alone. It refuses an entry with no time or no action.
func keptAuditEntry(item json.RawMessage) (int64, json.RawMessage, error) {
	parsed, err := recon.ParseAuditEntry(item)
	if err != nil {
		return 0, nil, err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(item, &members); err != nil {
		return 0, nil, err
	}
	kept := map[string]json.RawMessage{}
	for _, key := range auditKeys {
		if value, held := members[key]; held {
			kept[key] = value
		}
	}
	line, err := json.Marshal(kept)
	return parsed.At.UnixMilli(), line, err
}
