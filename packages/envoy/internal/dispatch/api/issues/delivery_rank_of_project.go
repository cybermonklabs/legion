package issues

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	rankops "github.com/sjawhar/envoy/dispatchops/deliveryrank"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// DeliveryRankOperations binds the read of a project's delivery rank to a handler that runs on the server
// that server answers.
func DeliveryRankOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(rankops.OfProject, func(ctx context.Context, in *rankops.Input) (*rankops.Answer, error) {
			caller, err := core.OperationCallerOf(ctx)
			if err != nil {
				return nil, err
			}
			answer, err := (&Server{Server: server()}).deliveryRankOfProject(ctx, caller.Actor, in.Key, in.Body)
			if err != nil {
				return nil, err
			}
			return &rankops.Answer{Body: answer}, nil
		}, routing.Hooks{Project: requestkit.ProjectOfKey(server)}),
	}
}

func (s *Server) postDeliveryRankV1(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var request issues.DeliveryRankRequest
	body, err := core.DecodeJSONBody(r, &request)
	if err == nil {
		err = refuseNullRankLists(body, request)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := s.deliveryRankOfProject(r.Context(), actor, r.PathValue("key"), request)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func refuseNullRankLists(body []byte, request issues.DeliveryRankRequest) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return core.InvalidJSONBody(err)
	}
	for name := range members {
		if strings.EqualFold(name, "holding") && request.Holding == nil || strings.EqualFold(name, "waiting") && request.Waiting == nil {
			return core.Errorf(apicode.InvalidBody, "%s must be an array when present", strings.ToLower(name))
		}
	}
	return nil
}

// deliveryRankOfProject answers an issues.DeliveryRankDecision, or an issues.DeliveryRankUnread where the
// order cannot be read.
func (s *Server) deliveryRankOfProject(ctx context.Context, actor model.Actor, key string, request issues.DeliveryRankRequest) (any, error) {
	if err := validateDeliveryRankRequest(request); err != nil {
		return nil, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	readable, err := DeliveryRankReadable(ctx, tx, actor)
	if err != nil {
		return nil, err
	}
	var readAt time.Time
	err = tx.QueryRow(ctx, `select now() from projects where key = $1`, key).Scan(&readAt)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !readable.Covers(key)) {
		err = core.Errorf(apicode.ProjectNotFound, "project not found")
	}
	if err != nil {
		return nil, err
	}
	loaded, err := deliveryrank.Load(ctx, tx, key, request.Returned, request.Starting, request.Holding, readable)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	answer := deliveryrank.BuildAnswer(key, request.Returned, request.Starting, request.Holding, request.Waiting, loaded)
	if answer.Unread != nil {
		return issues.DeliveryRankUnread{Project: answer.Project, Unread: *answer.Unread, ReadAt: readAt.UTC()}, nil
	}
	decision := issues.DeliveryRankDecision{
		Project: answer.Project, Setting: string(deliveryrank.BoardRankAlone), Bands: answer.Bands, Holders: answer.Holders,
		ReadSet: answer.ReadSet, Revisions: answer.Revisions, ReadAt: readAt.UTC(),
	}
	if answer.First != "" {
		decision.First = &answer.First
	}
	return decision, nil
}

func validateDeliveryRankRequest(request issues.DeliveryRankRequest) error {
	if request.Returned == nil || request.Starting == nil {
		return core.Errorf(apicode.InvalidBody, "returned and starting must both be arrays")
	}
	count := len(request.Returned) + len(request.Starting) + len(request.Holding)
	if count > deliveryrank.MaxCandidates {
		return apiform.CountExceeded(apicode.CapExceeded, "returned, starting and holding combined", count, deliveryrank.MaxCandidates)
	}
	line := make(map[string]bool, len(request.Returned)+len(request.Starting))
	held := make(map[string]bool, len(request.Holding))
	for i, part := range [][]string{request.Returned, request.Starting, request.Holding} {
		seen := line
		if i == 2 {
			seen = held
		}
		for _, key := range part {
			if !text.IsIssueKey(key) {
				return core.Errorf(apicode.InvalidBody, "%q is not an issue key", key)
			}
			if _, twice := seen[key]; twice {
				return core.Errorf(apicode.InvalidBody, "an issue key occurs more than once in the line or in holding")
			}
			seen[key] = true
		}
	}
	for _, key := range request.Waiting {
		unnamed, inLine := line[key]
		if !inLine {
			return core.Errorf(apicode.InvalidBody, "a waiting key must be a key of returned or starting")
		}
		if !unnamed {
			return core.Errorf(apicode.InvalidBody, "an issue key occurs more than once in waiting")
		}
		line[key] = false
	}
	return nil
}

const DeliveryRankRule = issues.DeliveryRankRule

func DeliveryRankReadable(ctx context.Context, tx pgx.Tx, actor model.Actor) (deliveryrank.Readable, error) {
	viewer, err := access.Resolve(ctx, tx, actor)
	if err != nil {
		return deliveryrank.Readable{}, err
	}
	return deliveryrank.ReadableBy(viewer.Sees), nil
}
