package access

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AnyPrivateProjectSQL says whether the deployment holds a private project, for a statement whose
// caller asks nothing more while it holds none.
const AnyPrivateProjectSQL = Marker + `AnyPrivateProjectSQL */ exists (select from public.projects where visibility = 'private')`

// NoticesWithoutHiddenOrigins is the text of each notice, in their order, as it goes to agents while
// a project is private: an agent that a record places in a private project (HiddenSessionClause)
// keeps its kind and its id and loses its origin, whoever reads the notice. An agent that names
// exactly one project is left to the listener, which judges it for each reader. One question asks
// for all the others. Where it fails, each of them loses its origin, and the failure is answered
// beside the texts.
func NoticesWithoutHiddenOrigins(ctx context.Context, q store.Queryer, notices []contracts.DispatchAgents) ([][]byte, error) {
	var asked []string
	for _, notice := range notices {
		for _, agent := range notice.Placed() {
			if agent.ID != "" && !namesOneProject(agent) {
				asked = append(asked, agent.ID)
			}
		}
	}
	slices.Sort(asked)
	shown, err := sessionsOutsidePrivateProjects(ctx, q, slices.Compact(asked))
	texts := make([][]byte, len(notices))
	for index, notice := range notices {
		texts[index] = notice.HideOrigins(func(agent contracts.DispatchWorkflowActor) bool {
			return !namesOneProject(agent) && !shown[agent.ID]
		})
	}
	return texts, err
}

func namesOneProject(agent contracts.DispatchWorkflowActor) bool {
	return len(slices.Compact(agent.Projects())) == 1
}

var sessionsOutsidePrivateProjectsSQL = `
	select named.id from unnest($1::text[]) as named (id)
	where not ` + HiddenSessionClause("named.id", "$2")

func sessionsOutsidePrivateProjects(ctx context.Context, q store.Queryer, sessions []string) (map[string]bool, error) {
	if len(sessions) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, sessionsOutsidePrivateProjectsSQL, sessions, VisibilityArgument(model.Viewer{AnyPrivate: true}))
	if err != nil {
		return nil, fmt.Errorf("query the agents that work in no private project: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("query the agents that work in no private project: %w", err)
	}
	outside := make(map[string]bool, len(found))
	for _, session := range found {
		outside[session] = true
	}
	return outside, nil
}
