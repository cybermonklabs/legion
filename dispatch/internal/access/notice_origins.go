package access

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
)

// AnyPrivateProjectSQL says whether the deployment holds a private project, for a statement whose
// caller asks nothing more while it holds none. A request under the row policies finds no hidden project in it, so a statement with it runs on the server's own pool.
const AnyPrivateProjectSQL = Marker + `AnyPrivateProjectSQL */ exists (select from public.projects where visibility = 'private')`

// Notice is an event's text for agents and the project that the event belongs to, empty where it
// belongs to none.
type Notice struct {
	Agents  contracts.DispatchAgents
	Project string
}

// NoticesWithoutHiddenOrigins is the text of each notice, in their order, as it goes to agents while
// a project is private: an agent that a record places in a private project (HiddenSessionClause)
// keeps its kind and its id and loses its origin, whoever reads the notice. The project of the event
// and those that the agent's own entry or its id as a daemon names do not count, because the listener judges an agent by
// them for each reader (contracts.DispatchWorkflowActor.HiddenFrom). One question asks for the
// agents of all notices. Where it fails or takes longer than outboxQuestionWait, each of them loses its
// origin, and the failure is answered beside the texts.
func NoticesWithoutHiddenOrigins(ctx context.Context, q store.Queryer, notices []Notice) ([][]byte, error) {
	var asked []judgedAgent
	shown := map[judgedAgent]bool{}
	for _, notice := range notices {
		for _, agent := range notice.Agents.Placed() {
			judged := notice.judged(agent)
			if _, listed := shown[judged]; agent.ID != "" && !listed {
				shown[judged], asked = false, append(asked, judged)
			}
		}
	}
	err := markOutsidePrivateProjects(ctx, q, asked, shown)
	texts := make([][]byte, len(notices))
	for index, notice := range notices {
		texts[index] = notice.Agents.HideOrigins(func(agent contracts.DispatchWorkflowActor) bool {
			return !shown[notice.judged(agent)]
		}, func(string) bool { return true })
	}
	return texts, err
}

// judgedAgent is an agent beside the viewer that it is judged for. One batch can name an agent in
// events of several projects, so its id alone does not say how it is judged.
type judgedAgent struct{ id, viewer string }

func (n Notice) judged(agent contracts.DispatchWorkflowActor) judgedAgent {
	return judgedAgent{id: agent.ID, viewer: string(VisibilityArgument(model.Viewer{
		Open: true, AnyPrivate: true, Sees: append(agent.Projects(), n.Project),
	}))}
}

// outboxQuestionWait bounds a question of the outbox. It holds the gate of its statements while it asks,
// and other batches need that gate to record what they sent before they are out of time themselves.
const outboxQuestionWait = 2 * time.Second

var agentsOutsidePrivateProjectsSQL = `
	select named.place from unnest($1::text[], $2::jsonb[]) with ordinality as named (id, viewer, place)
	where not ` + HiddenSessionClause("named.id", "named.viewer")

func markOutsidePrivateProjects(ctx context.Context, q store.Queryer, asked []judgedAgent, shown map[judgedAgent]bool) error {
	if len(asked) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, outboxQuestionWait)
	defer cancel()
	ids, viewers := make([]string, len(asked)), make([]string, len(asked))
	for index, judged := range asked {
		ids[index], viewers[index] = judged.id, judged.viewer
	}
	var places []int64
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		rows, err := q.Query(ctx, agentsOutsidePrivateProjectsSQL, ids, viewers)
		if err != nil {
			return err
		}
		places, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	}); err != nil {
		return fmt.Errorf("query the agents that work in no private project: %w", err)
	}
	for _, place := range places {
		shown[asked[place-1]] = true
	}
	return nil
}
