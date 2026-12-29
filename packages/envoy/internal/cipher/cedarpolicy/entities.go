package cedarpolicy

import (
	"fmt"
	"math"
	"strings"

	"github.com/cedar-policy/cedar-go/types"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

type Request struct {
	Action         policy.Action
	Name           string
	ResourceType   string // Empty derives the type from the action and credential/profile rows.
	Requester      policy.Requester
	Lifetime       policy.Lifetime
	Decision       string // An exact decision kind, or empty to try kinds in order.
	Held           string // The kind that decided a live grant (policy.Target.Held), or empty.
	Target         Target
	JudgeAsked     bool
	Groups         record.Groups
	Withheld       bool
	Project, Issue string
}

type Target struct {
	Repository, Host, Method, Path, GraphQLType, Operation, GoogleScope string
	RequestType, GraphQLFields                                          []string
}

type requestEntities struct {
	principal, resource, person types.EntityUID
	entities                    types.EntityMap
	stale                       []types.EntityUID
	context                     types.RecordMap
}

func (c *Compiled) entities(req Request) (requestEntities, error) {
	e := requestEntities{entities: make(types.EntityMap, 7)}
	resource, row, err := c.resource(req)
	if err != nil {
		return requestEntities{}, err
	}
	e.resource = resource
	projectFacts := req.Action != policy.ActionAppOperation && req.Action != policy.ActionAppField && req.Action != "administer"
	if resource.Type == "Credential" || resource.Type == "Profile" {
		project := types.String("none")
		if projectFacts {
			project, err = projectState(row.Attributes.Project, req.Requester)
			if err != nil {
				return requestEntities{}, fmt.Errorf("%s: %w", resource, err)
			}
		}
		attributes := credentialAttributes(row.Attributes, project, e.entities)
		credential := uid("Credential", row.Name)
		e.add(credential, attributes)
		if resource.Type == "Profile" {
			// A record copies its attributes, so the credential keeps its own tier.
			attributes["credential"] = types.String(row.Name)
			if tier := c.profiles[req.Name].Tier; tier != "" {
				attributes["tier"] = types.String(tier)
			}
			e.add(resource, attributes, credential)
		}
	} else {
		e.add(resource, nil)
	}

	r := req.Requester
	if !projectFacts {
		r.Projects, r.Named = nil, nil
	}
	projects := stringSet(r.Projects)
	private := types.Boolean(r.ListsPrivate())
	var workloadParents [2]types.EntityUID
	var parents int
	if req.Action != policy.ActionAppOperation && r.Operator != "" {
		login := record.CanonicalLogin(r.Operator)
		e.person = uid("Person", login)
		fresh, stale := c.memberships(req.Groups, login)
		e.stale = stale
		e.add(e.person, types.RecordMap{"email": types.String(login), "projects": projects, "listsPrivate": private}, fresh...)
		workloadParents[parents] = e.person
		parents++
	}
	if r.Person && req.Action != policy.ActionAppOperation {
		if e.person.Type == "" {
			return requestEntities{}, fmt.Errorf("a Cedar Person has no operator login")
		}
		e.principal = e.person
	} else {
		if req.Action != policy.ActionAppOperation && r.Service != "" {
			service := uid("Service", r.Service)
			e.add(service, nil)
			workloadParents[parents] = service
			parents++
		}
		e.principal = uid("Workload", r.Holder)
		e.add(e.principal, types.RecordMap{"spelling": types.String(r.Holder), "projects": projects, "listsPrivate": private}, workloadParents[:parents]...)
	}

	seconds := int64(req.Lifetime.Seconds)
	if req.Lifetime.Session {
		seconds = 0
	}
	if seconds < 0 || seconds > math.MaxInt64/1000 {
		return requestEntities{}, fmt.Errorf("invalid Cedar lifetime %d seconds", seconds)
	}
	target, err := e.target(req.Target)
	if err != nil {
		return requestEntities{}, err
	}
	e.context = types.RecordMap{
		"decision": types.String(policy.Automatic),
		"lifetime": types.NewDurationFromMillis(seconds * 1000),
		"session":  types.Boolean(req.Lifetime.Session),
		"withheld": types.Boolean(req.Withheld),
		"target":   target,
	}
	setString(e.context, "project", req.Project)
	setString(e.context, "issue", req.Issue)
	return e, nil
}

func (c *Compiled) resource(req Request) (types.EntityUID, policyrev.CredentialRow, error) {
	typ := req.ResourceType
	if typ == "" {
		switch req.Action {
		case "introspect", "login", "enrol", "register", "operate", "connect":
			typ = "Broker"
		}
		if typ == "" {
			// administer is the credential's own action: the converted permit names
			// Credential::"APP", so a name an App and a profile of it share must resolve to the
			// credential, or an administrator who is not the owner is refused.
			_, isCredential := c.credentials[req.Name]
			_, isProfile := c.profiles[req.Name]
			switch {
			case isCredential && req.Action == "administer":
				typ = "Credential"
			case isProfile && req.Action != policy.ActionAppField:
				typ = "Profile"
			default:
				typ = "Credential"
			}
		}
	}
	id := types.NewEntityUID(types.EntityType(typ), types.String(req.Name))
	switch typ {
	case "Broker":
		return id, policyrev.CredentialRow{}, nil
	case "Profile":
		if p, ok := c.profiles[req.Name]; ok {
			return id, c.credentials[p.Credential], nil
		}
	case "Credential":
		if row, ok := c.credentials[req.Name]; ok {
			return id, row, nil
		}
	}
	return id, policyrev.CredentialRow{}, fmt.Errorf("%w: %s", policy.ErrUnknownSecret, id)
}

func projectState(project string, r policy.Requester) (types.String, error) {
	if project == "" {
		return "none", nil
	}
	switch r.ProjectStates[project] {
	case policy.ProjectPublic:
		return "public", nil
	case policy.ProjectPrivate:
		return "private", nil
	case policy.ProjectMissing:
		return "missing", nil
	}
	return "", policy.ErrNoProjectState
}

func credentialAttributes(a policyrev.CredentialAttributes, state types.String, entities types.EntityMap) types.RecordMap {
	accounts := make([]types.Value, 0, len(a.Accounts))
	for _, account := range a.Accounts {
		id := uid("GitHubAccount", strings.ToLower(account))
		accounts = append(accounts, id)
		entities[id] = types.Entity{UID: id}
	}
	return types.RecordMap{
		"kind": types.String(a.Kind), "owner": types.String(a.Owner), "tier": types.String(a.Tier), "admin": types.Boolean(a.Admin),
		"project": types.String(a.Project), "projectState": state, "projectChannels": types.String(a.ProjectChannels),
		"proxied": types.Boolean(a.Proxied), "accounts": types.NewSet(accounts...), "appId": types.String(a.AppID),
	}
}

// memberships is which groups a policy names hold login, and which of them could not be read. No
// group reader reads none, so each is stale: whom a group names is then unknown, never nobody.
func (c *Compiled) memberships(groups record.Groups, login string) (fresh, stale []types.EntityUID) {
	for _, g := range c.groupIDs {
		_, member, current, _ := record.GroupStanding(groups, g.address, login)
		switch {
		case !current:
			stale = append(stale, g.uid)
		case member:
			fresh = append(fresh, g.uid)
		}
	}
	return fresh, stale
}

func (e *requestEntities) add(id types.EntityUID, attrs types.RecordMap, parents ...types.EntityUID) {
	e.entities[id] = types.Entity{UID: id, Attributes: types.NewRecord(attrs), Parents: types.NewEntityUIDSet(parents...)}
}

func (e *requestEntities) target(t Target) (types.Record, error) {
	target := types.RecordMap{}
	if t.Repository != "" {
		repository := strings.ToLower(t.Repository)
		owner, name, ok := strings.Cut(repository, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			return types.Record{}, fmt.Errorf("invalid GitHub repository %q", t.Repository)
		}
		account := uid("GitHubAccount", owner)
		repo := uid("GitHubRepository", repository)
		e.add(account, nil)
		e.add(repo, nil, account)
		target["repository"] = repo
	}
	setString(target, "host", t.Host)
	setString(target, "method", t.Method)
	setString(target, "path", t.Path)
	setString(target, "graphqlType", t.GraphQLType)
	setString(target, "operation", t.Operation)
	setString(target, "googleScope", t.GoogleScope)
	if len(t.RequestType) != 0 {
		target["requestType"] = stringSet(t.RequestType)
	}
	if len(t.GraphQLFields) != 0 {
		target["graphqlFields"] = stringSet(t.GraphQLFields)
	}
	return types.NewRecord(target), nil
}

func uid(typ types.EntityType, id string) types.EntityUID {
	return types.NewEntityUID(typ, types.String(id))
}

func stringSet(s []string) types.Set {
	values := make([]types.Value, len(s))
	for i, v := range s {
		values[i] = types.String(v)
	}
	return types.NewSet(values...)
}

func setString(m types.RecordMap, key types.String, value string) {
	if value != "" {
		m[key] = types.String(value)
	}
}
