package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type agentStanding int

const (
	agentUnknown agentStanding = iota
	agentPlaced
	agentHidden
)

var agentStandings = map[string]agentStanding{store.AgentPlaced: agentPlaced, store.AgentHidden: agentHidden}

type agentFact struct{ kind, name, owner string }

const (
	agentFactSession = "session"
	agentFactProject = "project"
)

const agentFactsStatement = `
	select '` + agentFactSession + `', id, coalesce(owner, ''), standing from public.dispatch_agent_standings($1::text[], $2::text[])
	union all
	select '` + agentFactProject + `', key, '', '` + store.AgentHidden + `' from public.dispatch_hidden_projects($3::text[])`

type askedAgentsKey struct{}

type sharedAnswerKey struct{}

type askedAgents struct {
	mu    sync.Mutex
	sees  []string
	open  bool
	facts map[agentFact]agentStanding
}

func hiddenAgents(ctx context.Context, q store.Queryer, viewer model.Viewer, named []contracts.DispatchWorkflowActor) (func(contracts.DispatchWorkflowActor) bool, error) {
	if len(named) == 0 || viewerSeesEveryRow(viewer) {
		return hidesNoAgent, nil
	}
	if ctx.Value(sharedAnswerKey{}) != nil {
		viewer.Session = ""
	}
	if viewer.Person == "" && viewer.Session == "" && !viewer.Open && len(viewer.Sees) == 0 {
		return namesAgent, nil
	}
	asked, _ := ctx.Value(askedAgentsKey{}).(*askedAgents)
	if asked == nil {
		asked = &askedAgents{}
	}
	ctx = store.WithViewer(asof.WithoutCut(ctx), store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
	return asked.judge(ctx, q, viewer, named)
}

func hidesNoAgent(contracts.DispatchWorkflowActor) bool { return false }

func namesAgent(actor contracts.DispatchWorkflowActor) bool {
	return actor.Kind == "session" && (actor.Project != "" || len(actor.Sessions()) != 0)
}

func (asked *askedAgents) judge(ctx context.Context, q store.Queryer, viewer model.Viewer, named []contracts.DispatchWorkflowActor) (func(contracts.DispatchWorkflowActor) bool, error) {
	asked.mu.Lock()
	defer asked.mu.Unlock()
	if asked.open != viewer.Open || !slices.Equal(asked.sees, viewer.Sees) {
		asked.sees, asked.open, asked.facts = viewer.Sees, viewer.Open, nil
	}
	facts := maps.Clone(asked.facts)
	if facts == nil {
		facts = map[agentFact]agentStanding{}
	}
	var sessions, projects []string
	var owners []*string
	owed := func(fact agentFact) bool {
		_, known := facts[fact]
		facts[fact] = max(facts[fact], agentUnknown)
		return !known
	}
	for _, actor := range named {
		if actor.Kind != "session" {
			continue
		}
		owner := agentOwner(viewer, actor)
		for _, session := range actor.Sessions() {
			if owed(agentFact{agentFactSession, session, owner}) {
				sessions, owners = append(sessions, session), append(owners, namedOrNull(owner))
			}
		}
		for _, project := range actor.Projects() {
			if !slices.Contains(viewer.Sees, project) && owed(agentFact{kind: agentFactProject, name: project}) {
				projects = append(projects, project)
			}
		}
	}
	if len(sessions)+len(projects) > 0 {
		rows, err := q.Query(ctx, agentFactsStatement, sessions, owners, projects)
		if err != nil {
			return nil, fmt.Errorf("read which of the named agents the caller sees: %w", err)
		}
		var fact agentFact
		var standing string
		if _, err := pgx.ForEachRow(rows, []any{&fact.kind, &fact.name, &fact.owner, &standing}, func() error {
			facts[fact] = agentStandings[standing]
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read which of the named agents the caller sees: %w", err)
		}
		asked.facts = facts
	}
	return func(actor contracts.DispatchWorkflowActor) bool { return hidesAgent(viewer, actor, facts) }, nil
}

func hidesAgent(viewer model.Viewer, actor contracts.DispatchWorkflowActor, facts map[agentFact]agentStanding) bool {
	if !namesAgent(actor) || viewer.Session != "" && actor.ID == viewer.Session {
		return false
	}
	known := false
	for _, project := range actor.Projects() {
		if slices.Contains(viewer.Sees, project) {
			known = true
			continue
		}
		if standing, asked := facts[agentFact{kind: agentFactProject, name: project}]; !asked || standing == agentHidden {
			return true
		}
	}
	owner := agentOwner(viewer, actor)
	for _, session := range actor.Sessions() {
		standing, asked := facts[agentFact{agentFactSession, session, owner}]
		if !asked || standing == agentHidden {
			return true
		}
		known = known || standing == agentPlaced
	}
	return !known && !viewer.Open && (owner == "" || owner != viewer.Person)
}

func agentOwner(viewer model.Viewer, actor contracts.DispatchWorkflowActor) string {
	if actor.ReaderOwns {
		return viewer.Person
	}
	if blankText(actor.Owner) {
		return ""
	}
	return model.CanonicalLogin(actor.Owner)
}

func workflowActor(actor model.Actor) contracts.DispatchWorkflowActor {
	named := contracts.DispatchWorkflowActor{Kind: actor.Kind, ID: actor.ID, Project: deref(actor.Project), Owner: deref(actor.Owner)}
	if actor.Act != nil {
		named.ActingSession = actor.Act.Session
	}
	return named
}

func workflowActors(actors []model.Actor) []contracts.DispatchWorkflowActor {
	named := make([]contracts.DispatchWorkflowActor, len(actors))
	for index, actor := range actors {
		named[index] = workflowActor(actor)
	}
	return named
}

func hiddenActorsOf(ctx context.Context, q store.Queryer, actors ...model.Actor) (func(model.Actor) bool, error) {
	viewer, _ := viewerFrom(ctx)
	hides := hidesNoAgent
	if viewerHidesRows(ctx) {
		var err error
		if hides, err = hiddenAgents(ctx, q, viewer, workflowActors(actors)); err != nil {
			return nil, err
		}
	}
	return func(actor model.Actor) bool { return hides(workflowActor(actor)) }, nil
}

func agentOfAct(actor model.Actor) contracts.DispatchWorkflowActor {
	if actor.Kind != "user" || actor.Act == nil || actor.Act.Session == "" {
		return contracts.DispatchWorkflowActor{}
	}
	return contracts.DispatchWorkflowActor{Kind: "session", ID: actor.Act.Session, Owner: actor.ID}
}

func withoutHiddenAct(actor model.Actor, hides func(contracts.DispatchWorkflowActor) bool) (model.Actor, bool) {
	if !hides(agentOfAct(actor)) {
		return actor, false
	}
	act := *actor.Act
	act.Session, act.SessionProven = contracts.DispatchHiddenWorkflowActorID, false
	actor.Act, actor.Origin = &act, nil
	return actor, true
}

func hideAgents(ctx context.Context, q store.Queryer, texts [][]byte) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	agents := make([]contracts.DispatchAgents, len(texts))
	var named []contracts.DispatchWorkflowActor
	for index, text := range texts {
		var err error
		if agents[index], err = contracts.FindDispatchAgents(text); err != nil {
			return err
		}
		named = append(named, agents[index].Named()...)
	}
	viewer, _ := viewerFrom(ctx)
	hides, err := hiddenAgents(ctx, q, viewer, named)
	if err != nil {
		return err
	}
	for index := range texts {
		texts[index], _ = agents[index].Hide(hides)
	}
	return nil
}

func (s *server) hiddenCommentAgents(ctx context.Context, owner owner) (string, error) {
	if !viewerHidesRows(ctx) {
		return "", nil
	}
	column, value, err := commentOwnerColumn(owner)
	if err != nil {
		return "", err
	}
	rows, err := s.deps.Store.Pool.Query(asof.WithoutCut(ctx), `
		select distinct named.actor - 'origin' from public.comments c
		cross join lateral (values (c.author), (c.resolved_by), (c.deleted_by)) named(actor)
		where c.`+column+` = $1 and (named.actor ->> 'kind' = 'session' or named.actor -> 'act' ->> 'session' <> '')`, value)
	if err != nil {
		return "", fmt.Errorf("read the agents of the comments: %w", err)
	}
	actors, err := pgx.CollectRows(rows, pgx.RowTo[model.Actor])
	if err != nil {
		return "", fmt.Errorf("read the agents of the comments: %w", err)
	}
	named := workflowActors(actors)
	for index, actor := range actors {
		if actor.Kind != "session" {
			named[index] = agentOfAct(actor)
		}
	}
	viewer, _ := viewerFrom(ctx)
	hides, err := hiddenAgents(ctx, s.deps.Store.Pool, viewer, named)
	if err != nil {
		return "", err
	}
	var hidden []string
	for _, agent := range named {
		if hides(agent) {
			hidden = append(hidden, fmt.Sprintf("%q", []string{agent.ID, agent.Owner, agent.Project, agent.ActingSession}))
		}
	}
	if len(hidden) == 0 {
		return "", nil
	}
	slices.Sort(hidden)
	sum := sha256.Sum256(fmt.Appendf(nil, "%q", hidden))
	return hex.EncodeToString(sum[:]), nil
}

const hiddenSenderText = " A session that has a project which its credential does not see sends none, whoever it addresses: 403 SESSION_PROJECT_HIDDEN."

func refuseSenderOfHiddenProject(ctx context.Context, q store.Queryer, sender model.Actor) error {
	if sender.Act == nil || !sender.Act.SessionProven || !viewerHidesRows(ctx) {
		return nil
	}
	// hiddenAgents hides no session from itself, so it cannot answer this.
	var hidden bool
	if err := q.QueryRow(ctx, `
		select exists (select from public.dispatch_agent_standings(array[$1]::text[], array[null]::text[]) where standing = $2)
	`, sender.Act.Session, store.AgentHidden).Scan(&hidden); err != nil {
		return fmt.Errorf("read whether the session sees its own project: %w", err)
	}
	if hidden {
		return errorf(apicode.SessionProjectHidden,
			"this session belongs to a project that its credential no longer sees, so it sends no direct message and no broadcast; start a new session to send this")
	}
	return nil
}
