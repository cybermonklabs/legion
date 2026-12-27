package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// refusalItem names a row that a refusal can quote. Kind is for a table whose key has two parts,
// where one id can name two rows, and is empty for every other table.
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

// withRefusalItems also takes the documents that package docs resolves a block pointer to, since
// docs cannot call noteRefusalItem.
func withRefusalItems(ctx context.Context, noted *refusalItems) context.Context {
	return docs.WithPointerTargets(context.WithValue(ctx, refusalItemsKey{}, noted), func(artifactID string) {
		noted.add(refusalItem{Table: "artifacts", ID: artifactID})
	})
}

// noteRefusalItem keeps item with the refusal that the keyed request of ctx can end in, so that a
// repeat gives the refusal back only to a caller who can still read item. Call it once, where a
// handler has resolved a row outside its path and the caller may see it: an item that the caller
// never saw withholds every repeat.
func noteRefusalItem(ctx context.Context, item refusalItem) {
	if noted, keyed := ctx.Value(refusalItemsKey{}).(*refusalItems); keyed {
		noted.add(item)
	}
}

// noteActorProjects notes each project that decides whether a reader sees actor.
func noteActorProjects(ctx context.Context, actor model.Actor) {
	hidesDispatchActor(actor, "", func(project string) bool {
		noteRefusalItem(ctx, refusalItem{Table: "projects", ID: project})
		return true
	})
}

// namedActor is actor for the text of a refusal. The JSON of an answer has its session actors hidden
// where it is sent, which no text passes through.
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

// takeStoredRefusalItems answers a list that this build cannot decode as one item of no table, which
// nobody can read.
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

// refusalItemJudges holds an existing sight rule for each table whose row, read under the request's
// role, does not decide who may read the item.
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
}

// readsRefusalItems reports whether the caller can read every item. An item that no rule here knows
// is not readable, so one that an older or a newer build stored withholds its refusal.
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

// withholdRefusal is the answer in place of a saved refusal that names something its caller cannot
// read now. body has passed the projections of a kept answer: the receipt of a status change says
// which writes stand, so it is kept, and it can name what they take out.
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
