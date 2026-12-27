package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type refusalItem struct {
	Table string `json:"table"`
	Kind  string `json:"kind,omitempty"`
	ID    string `json:"id"`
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

func noteActorProjects(ctx context.Context, actor model.Actor) {
	hidesDispatchActor(actor, "", func(project string) bool {
		noteRefusalItem(ctx, refusalItem{Table: "projects", ID: project})
		return true
	})
}

func namedActor(ctx context.Context, actor model.Actor) model.Actor {
	actor = visibleArtifactActor(ctx, "", actor)
	noteActorProjects(ctx, actor)
	return actor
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
	"session_titles": func(s *server, ctx context.Context, item refusalItem) (bool, error) {
		titles, err := s.visibleSessionTitles(ctx, []string{item.ID})
		if err != nil {
			return false, err
		}
		title, decided := titles[item.ID]
		return !decided || title != "", nil
	},
}

func (s *server) readsRefusalItems(ctx context.Context, items []refusalItem) (bool, error) {
	if len(items) == 0 {
		return true, nil
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return false, err
	}
	if viewerSeesEveryRow(viewer) {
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
