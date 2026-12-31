package issues

import (
	"errors"
	"fmt"
	"net/http"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"

	"context"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"slices"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/delivery-rank", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Sight:    core.SightPathForAPI,
		Resource: "delivery-rank", Kind: core.KindComputationForAPI, DelegationRead: true,
		NoRequestKey: true,
		Description:  fmt.Sprintf("Read the delivery rank of up to %d entries across returned, starting and holding from one snapshot. The returned and starting arrays are required; holding and waiting default to empty arrays. A key must be valid and may appear only once in the line and once in holding. waiting names the keys of returned and starting that wait for a slot, each once; it is not counted in the bound, because it names only keys of the line. rank_order is always board_rank_alone, and a line that holds a key is one band, all: its returned keys in their request order, then its starting keys in rank order. "+DeliveryRankRule+" first is the first waiting key in that line, or null when waiting is empty. For each holder, below_first says whether first ranks above it. The read takes inputs only from projects that the caller may see, by Dispatch's project access rule. An issue of any other project lends no rank and is absent from read_set. hidden_inputs is always false. An unreadable project answers as a project that does not exist does. If a bound stops the read or a requested issue is missing from the project, answer unread instead of a partial decision. A project-scoped credential may request only its own project. Writes no row and appends no event.", deliveryrank.MaxCandidates),
		Handler:      (&Server{Server: s}).postDeliveryRank,
		GoingExempt:  GoingWriteReadAsPost,
		Body:         core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: deliveryRankRequest{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: deliveryRankDecision{},
			Also: []core.RouteAnswer{{Status: http.StatusOK, Body: deliveryRankUnread{}}}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI, OwnProjectOnly: true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, core.ValuePastBoundRefusal,
			{Condition: apicode.DeliveryRankBodyInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.DeliveryRankOfAnotherProject, Code: apicode.ProjectScope},
		},
		RefusalForm: core.RefusalProblem,
	}
})

type deliveryRankRequest struct {
	Returned []string `json:"returned" required:"true" nullable:"false"`
	Starting []string `json:"starting" required:"true" nullable:"false"`
	Holding  []string `json:"holding,omitempty" nullable:"false"`
	Waiting  []string `json:"waiting,omitempty" nullable:"false"`
}

type deliveryRankDecision struct {
	Project      string                     `json:"project"`
	Setting      deliveryrank.Setting       `json:"rank_order" enum:"board_rank_alone"`
	Bands        []deliveryrank.BandEntries `json:"bands" nullable:"false"`
	First        *string                    `json:"first"`
	Holders      []deliveryrank.Holder      `json:"holders" nullable:"false"`
	ReadSet      deliveryrank.ReadSet       `json:"read_set"`
	Revisions    *deliveryrank.ReadSet      `json:"rank_revisions,omitempty"`
	HiddenInputs bool                       `json:"hidden_inputs"`
	ReadAt       time.Time                  `json:"read_at"`
}

type deliveryRankUnread struct {
	Project string              `json:"project"`
	Unread  deliveryrank.Unread `json:"unread"`
	ReadAt  time.Time           `json:"read_at"`
}

func (s *Server) postDeliveryRank(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	caller, scoped, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	request := core.V2Body[deliveryRankRequest](r)
	for _, optional := range []struct {
		name string
		list *[]string
	}{{"holding", &request.Holding}, {"waiting", &request.Waiting}} {
		if *optional.list != nil {
			continue
		}
		decoded, _ := core.DecodedV2(r)
		for name := range decoded.Members {
			if strings.EqualFold(name, optional.name) {
				s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidBody, "%s must be an array when present", optional.name))
				return
			}
		}
		*optional.list = []string{}
	}
	if err := request.validate(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	var named []string
	if scoped && access.CredentialCovers(core.ListedCredential(ctx, caller), key, true) {
		named = []string{key}
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	readable, err := DeliveryRankReadable(ctx, tx, actor, named...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var readAt time.Time
	err = tx.QueryRow(ctx, `select now() from projects where key = $1`, key).Scan(&readAt)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !readable.Covers(key)) {
		err = core.Errorf(apicode.ProjectNotFound, "project not found")
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	loaded, err := deliveryrank.Load(ctx, tx, key, request.Returned, request.Starting, request.Holding, readable)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := deliveryrank.BuildAnswer(key, request.Returned, request.Starting, request.Holding, request.Waiting, loaded)
	if answer.Unread != nil {
		core.WriteJSON(w, http.StatusOK, deliveryRankUnread{Project: answer.Project, Unread: *answer.Unread, ReadAt: readAt.UTC()})
		return
	}
	decision := deliveryRankDecision{
		Project: answer.Project, Setting: deliveryrank.BoardRankAlone, Bands: answer.Bands, Holders: answer.Holders,
		ReadSet: answer.ReadSet, Revisions: answer.Revisions, ReadAt: readAt.UTC(),
	}
	if answer.First != "" {
		decision.First = &answer.First
	}
	core.WriteJSON(w, http.StatusOK, decision)
}

func (request deliveryRankRequest) validate() error {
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

const DeliveryRankRule = "An issue's own rank is its board rank in byte order, then its creation time, then its key; no priority and no project orders it. Its rank is the highest of its own and the rank of each issue that it blocks through unfinished blocked_by links of any project, and two issues of one rank order by their own ranks."

func DeliveryRankReadable(ctx context.Context, tx pgx.Tx, actor model.Actor, named ...string) (deliveryrank.Readable, error) {
	viewer, err := access.Resolve(ctx, tx, actor)
	if err != nil {
		return deliveryrank.Readable{}, err
	}
	return deliveryrank.ReadableBy(append(slices.Clone(viewer.Sees), named...)), nil
}
