package delivery

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	mergebotops "github.com/sjawhar/envoy/dispatchops/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// MergeBotOperations binds the reads of the merge bot's and the merge window's records to handlers that run
// on the server that server answers.
func MergeBotOperations(server func() *core.Server) []routing.Binding {
	handle := mergeBotHandlers{server}
	return []routing.Binding{
		routing.Bind(mergebotops.Shadow, handle.shadow, routing.Hooks{}),
		routing.Bind(mergebotops.Stagings, handle.stagings, routing.Hooks{}),
		routing.Bind(mergebotops.Decisions, handle.decisions, routing.Hooks{}),
	}
}

type mergeBotHandlers struct{ server func() *core.Server }

func (h mergeBotHandlers) shadow(ctx context.Context, in *mergebotops.DayInput) (*mergebotops.ShadowAnswer, error) {
	request, _ := routing.RequestOf(ctx)
	httpanswer.DeclareReadBound(request.Writer(), mergeBotShadowReadBound)
	caller, err := admittedActor(in.Callers())
	if err != nil {
		return nil, err
	}
	report, err := (&Server{Server: h.server()}).mergeBotShadowOfDay(ctx, caller, in.Repo, in.Day)
	if err != nil {
		return nil, err
	}
	return &mergebotops.ShadowAnswer{Body: report}, nil
}

func (h mergeBotHandlers) stagings(ctx context.Context, in *mergebotops.StagingsInput) (*mergebotops.StagingsAnswer, error) {
	s := &Server{Server: h.server()}
	caller, err := admittedActor(in.Callers())
	if err != nil {
		return nil, err
	}
	if core.LegionPublisher(caller) && (in.Repo != LegionPublisherStagingRepo || in.By != LegionPublisherStagingBy) {
		return nil, apicode.Refuse(apicode.ReadOnlyToken, "%s", s.PublisherRefusal)
	}
	repo, day, err := s.mergeBotRecordDay(in.Repo, in.Day)
	if err != nil {
		return nil, err
	}
	page, err := mergebotops.StagingPaging.Open(in.Address(), in.Limit)
	if err != nil {
		return nil, err
	}
	answer := &mergebotops.StagingsAnswer{}
	return answer, s.readRecords(ctx, caller, func(ctx context.Context, tx pgx.Tx, viewer model.Viewer) error {
		records := mergebotstore.On(tx)
		stagings, next, total, err := records.StagingPage(ctx, repo, day, in.By == "ended", page)
		if err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(stagings))
		for i, staging := range stagings {
			ids[i] = staging.ID
		}
		left, err := records.LeftOfStagings(ctx, repo, ids)
		if err != nil {
			return err
		}
		ranked, err := readMergeBotDayMembers(ctx, records, viewer, repo, day, in.By == "ended")
		if err != nil {
			return err
		}
		answer.Body.Next, answer.Body.Total = next, total
		answer.Body.Items, err = mergeBotStagingRows(ctx, tx, records, stagings, left, ranked, viewer, repo)
		return err
	})
}

func (s *Server) mergeBotRecordDay(rawRepo, rawDay string) (repo string, day time.Time, err error) {
	if s.Deps.MergeBot == nil {
		return "", time.Time{}, apicode.Refuse(apicode.FeatureOff, "this Dispatch holds no merge bot records")
	}
	repo, day, refused := mergeBotDayOf(rawRepo, rawDay)
	if refused != nil {
		return "", time.Time{}, refused
	}
	return repo, day, nil
}

func (s *Server) readRecords(ctx context.Context, caller model.Actor, read func(context.Context, pgx.Tx, model.Viewer) error) error {
	if _, err := s.ReadyPool(); err != nil {
		return err
	}
	ctx = core.WithRequestViewer(ctx, caller)
	return s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		return read(ctx, tx, viewer)
	})
}

func admittedActor(callers routing.Callers) (model.Actor, error) {
	admitted, _, err := callers.Admitted()
	if err != nil {
		return model.Actor{}, err
	}
	return admitted.(model.Actor), nil
}
