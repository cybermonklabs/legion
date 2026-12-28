package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type refusalItem struct {
	Table string                          `json:"table"`
	Kind  string                          `json:"kind,omitempty"`
	ID    string                          `json:"id"`
	Agent contracts.DispatchWorkflowActor `json:"agent,omitzero"`
}

type refusalItemsKey struct{}

type refusalItems struct {
	mu    sync.Mutex
	items []refusalItem
}

func (noted *refusalItems) add(item refusalItem) {
	noted.mu.Lock()
	defer noted.mu.Unlock()
	if !slices.Contains(noted.items, item) {
		noted.items = append(noted.items, item)
	}
}

func (noted *refusalItems) list() []refusalItem {
	noted.mu.Lock()
	defer noted.mu.Unlock()
	return slices.Clone(noted.items)
}

func withRefusalItems(ctx context.Context, noted *refusalItems) context.Context {
	return docs.WithPointerTargets(context.WithValue(ctx, refusalItemsKey{}, noted), func(artifactID string) {
		noted.add(refusalItem{Table: "artifacts", ID: artifactID})
	})
}

func noteRefusalItem(ctx context.Context, item refusalItem) {
	if noted, keyed := ctx.Value(refusalItemsKey{}).(*refusalItems); keyed {
		noted.add(item)
	}
}

func (s *server) namedActor(ctx context.Context, actor model.Actor) (model.Actor, error) {
	if !viewerHidesRows(ctx) {
		return namedActorOn(ctx, nil, actor)
	}
	return namedActorOn(ctx, s.deps.Store.Pool, actor)
}

func namedActorOn(ctx context.Context, q queryer, actor model.Actor) (model.Actor, error) {
	if viewerHidesRows(ctx) {
		viewer := viewerFrom(ctx)
		judge, err := judgeAgents(ctx, q, viewer, []contracts.DispatchWorkflowActor{workflowActor(actor), agentOfAct(actor)})
		if err != nil {
			return model.Actor{}, err
		}
		actor, _ = judge.shown(actor)
	}
	if actor.Kind == "session" {
		table := "agents"
		if actor.Origin != nil && actor.Origin.SessionTitle != "" {
			table = "titled_agents"
		}
		noteRefusalItem(ctx, refusalItem{Table: table, ID: actor.ID, Agent: workflowActor(actor)})
	}
	return actor, nil
}

const storedRefusalItems = storedSuccessorValue + "refusal items"

func storeRefusalItems(headers http.Header, items []refusalItem) error {
	if len(items) == 0 {
		return nil
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return err
	}
	headers[storedRefusalItems] = []string{string(encoded)}
	return nil
}

func takeStoredRefusalItems(headers http.Header) []refusalItem {
	values, stored := headers[storedRefusalItems]
	if !stored {
		return nil
	}
	delete(headers, storedRefusalItems)
	var items []refusalItem
	if len(values) != 1 || json.Unmarshal([]byte(values[0]), &items) != nil {
		return []refusalItem{{}}
	}
	return items
}

var refusalItemJudges = map[string]func(s *server, ctx context.Context, item refusalItem) (bool, error){
	"graph_nodes": func(s *server, ctx context.Context, item refusalItem) (bool, error) {
		if !refs.ResolvesNodeKind(graphstore.AddressKind(item.Kind, item.ID)) {
			return false, nil
		}
		ctx, tx, _, err := s.beginItemRead(ctx)
		if err != nil {
			return false, err
		}
		defer tx.Rollback(ctx)
		caller, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
		if !carried {
			return false, errNoRequestViewer
		}
		var readable bool
		err = tx.QueryRow(ctx, storedGraphProjectionVisibleQuery(),
			item.Kind, item.ID, refs.VisibilityArg(caller.caller)).Scan(&readable)
		return readable, err
	},
	"deploys": func(s *server, ctx context.Context, item refusalItem) (bool, error) {
		id, err := strconv.ParseInt(item.ID, 10, 64)
		if err != nil || id < 1 {
			return false, nil
		}
		return s.deployAdmitted(ctx, id)
	},
	"session_titles": func(s *server, ctx context.Context, item refusalItem) (bool, error) {
		titles, err := s.visibleSessionTitles(ctx, []string{item.ID})
		if err != nil {
			return false, err
		}
		title, decided := titles[item.ID]
		return !decided || title != "", nil
	},
	"agents": func(s *server, ctx context.Context, item refusalItem) (bool, error) {
		judge, err := s.judgeRefusedAgent(ctx, item.Agent)
		return err == nil && !judge.hides(item.Agent), err
	},
	"titled_agents": func(s *server, ctx context.Context, item refusalItem) (bool, error) {
		judge, err := s.judgeRefusedAgent(ctx, item.Agent)
		return err == nil && !judge.hides(item.Agent) && !judge.untitled(item.Agent), err
	},
}

func (s *server) judgeRefusedAgent(ctx context.Context, agent contracts.DispatchWorkflowActor) (agentJudge, error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return agentJudge{}, err
	}
	return judgeAgents(ctx, s.deps.Store.Pool, viewer, []contracts.DispatchWorkflowActor{agent})
}

func (s *server) readsRefusalItems(ctx context.Context, items []refusalItem) (bool, error) {
	if len(items) == 0 {
		return true, nil
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return false, err
	}
	if access.SeesEveryRow(viewer) {
		return true, nil
	}
	rows := keyedAnswerProjection{server: s, ctx: ctx, seen: make(map[[2]string]bool, len(items))}
	for _, item := range items {
		var readable bool
		judge, judged := refusalItemJudges[item.Table]
		switch {
		case item.ID == "":
		case judged:
			readable, err = judge(s, ctx, item)
		case keyedSourceColumn(item.Table) != "":
			readable, err = rows.visible(item.Table, item.ID)
		}
		if err != nil || !readable {
			return false, err
		}
	}
	return true, nil
}

const keptRefusalWithheld = "this saved refusal cannot be shown because something that it names is not readable now; " +
	"send the request under a new Idempotency-Key"

type withheldRefusal struct {
	Code    string          `json:"code"`
	Error   string          `json:"error"`
	Changed json.RawMessage `json:"changed,omitempty"`
}

func withholdRefusal(ctx context.Context, status int, body []byte) ([]byte, error) {
	withheld := withheldRefusal{Code: keptRefusalCode(body), Error: keptRefusalWithheld}
	if route, mounted := mountedRoute(ctx); mounted {
		if _, statusChange, _ := keptIssueAnswerShapes(route.Shape, status); statusChange {
			if start, end, found := topLevelMember(body, "changed"); found {
				withheld.Changed = body[start:end]
			}
		}
	}
	return json.Marshal(withheld)
}
