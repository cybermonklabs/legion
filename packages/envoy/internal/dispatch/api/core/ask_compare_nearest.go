package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// NearestAsks finds the answered questions whose stored vectors are nearest to a new question's. It
// groups the distances before it orders them, so Postgres cannot take the order from the index that
// all projects share: that walk is not exact, and a question that the viewer may not read could take
// the place of another in it. It picks the questions of the project before it reads their answers, so
// the questions of other projects cost no read of the graph.
type NearestAsks struct{ server *Server }

var _ compare.Finder = NearestAsks{}

// NewNearestAsks returns a NearestAsks that reads the store of server and embeds with its embedder.
func NewNearestAsks(server *Server) NearestAsks { return NearestAsks{server: server} }

// NearestLimit is how many reads of the nearest questions a server process runs at one time. Each
// reads every stored vector of its project, so many beside each other slow the creates of questions.
const NearestLimit = 2

// NearestWait is how long a read waits for its turn. A read that began later would leave the model
// too little of the comparison's time, and would hold up the reads behind it for nothing.
const NearestWait = 3 * time.Second

// NearestTurn waits up to NearestWait for one of the NearestLimit turns, and gives it back when done
// is called. It fails with compare.ErrBusy where no turn came free, and with the error of ctx where
// that ended first.
func (s *Server) NearestTurn(ctx context.Context) (done func(), err error) {
	s.NearestTurnsOnce.Do(func() { s.NearestTurns = semaphore.NewWeighted(NearestLimit) })
	waiting, stop := s.Clock().WithTimeout(ctx, NearestWait)
	defer stop()
	if err := s.NearestTurns.Acquire(waiting, 1); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, compare.ErrBusy
	}
	return func() { s.NearestTurns.Release(1) }, nil
}

var errNoEmbedder = errors.New("find the nearest answered questions: the server has no embedder")

var nearestAsksSQL = `
with sought as materialized (
  select literal::vector as vector from unnest($1::text[]) literal
),
placed as materialized (
  select k.id
    from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.Kind, askrows.ProjectKey) + ` k
    join projects p on p.key = k.project_key
   where (k.project_key = $2 or k.issue_key = $3) and k.kind = 'question'
     and p.visibility <> 'private'
     and exists (select from projects home where home.key = $2 and home.visibility <> 'private')
     and ` + searchPlanNeutral(access.ProjectClause("k.project_key", "$7")) + `
),
answered as materialized (
  select k.id
    from placed
    join ` + askrows.Judged(askrows.ID, askrows.AnsweredAt) + ` k on k.id = placed.id
   where k.answered_at < $4
     and ` + searchPlanNeutral(refs.VisibleKind("ask", "k.id::text", "$6")) + `
)
select answered.id::text
  from answered
  join embeddings e on e.kind = 'ask_part' and split_part(e.id, '#', 1) = 'ask/' || answered.id::text
   and e.embedding is not null and e.model = $5
 cross join sought
 group by answered.id
 order by min(e.embedding <=> sought.vector), answered.id
 limit $8
`

func nearestAsksArguments(vectors [][]float32, identity string, sought compare.Sought) []any {
	literals := make([]string, len(vectors))
	for index, vector := range vectors {
		literals[index] = embed.Literal(vector)
	}
	return []any{literals, sought.Project, sought.Parent, sought.AnsweredBefore, identity,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(sought.Viewer), sought.Limit}
}

var nearestAsksScan = []string{searchClientConnectionCheck, searchCustomPlans}

// Nearest gives the ids of the questions nearest to the sought one, nearest first, and those equally
// near by id. A private project gives none, and neither does any project to a question of a private one.
func (n NearestAsks) Nearest(ctx context.Context, sought compare.Sought) ([]string, error) {
	s := n.server
	if err := requireSearchViewer(sought.Viewer); err != nil {
		return nil, err
	}
	if s.Deps.Embedder == nil {
		return nil, errNoEmbedder
	}
	windows := refs.ItemWindows(sought.Question, refs.AskParts(model.Ask{Question: sought.Question, Options: sought.Options}), nil)
	texts := make([]string, len(windows))
	for index, window := range windows {
		texts[index] = window.Text
	}
	vectors, err := embed.FirstOf(s.queryEmbedders()...).Embed(ctx, texts, embed.InputDocument)
	if err != nil {
		return nil, fmt.Errorf("embed the new question: %w", err)
	}
	done, err := s.NearestTurn(ctx)
	if err != nil {
		return nil, fmt.Errorf("wait to read the nearest answered questions: %w", err)
	}
	defer done()
	tx, err := s.BeginSearchScan(ctx, nearestAsksScan, s.StatementBound())
	if err != nil {
		return nil, fmt.Errorf("begin the read of the nearest answered questions: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, nearestAsksSQL, nearestAsksArguments(vectors, s.Deps.Embedder.Identity(), sought)...)
	if err != nil {
		return nil, fmt.Errorf("read the nearest answered questions: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the nearest answered questions: %w", err)
	}
	return found, nil
}
