package api

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/controller-feeds/{id}/parts/{offset}", Versions: core.OnlyV2ForAPI,
		Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Sight: core.SightOwnForAPI,
		Read: core.ReadNoHistory,
		Description: "Read up to 16384 bytes of the immutable payload of a controller feed that Envoy delivered by reference. " +
			"The offset is zero-based and must be on a 16384-byte boundary. Read again at the offset plus the decoded byte length until total_bytes. " +
			"Name the project from the feed manifest. A credential must prove the session that currently holds that project's Envoy controller role. A project-bound credential may read only that project's feed. " +
			"A missing feed, an offset outside it, or a different caller has the same 404 answer. " +
			"The route needs no project read scope and answers no ordinary event.",
		Handler: (&server{Server: s}).getControllerFeedPart,
		Query:   controllerFeedPartQuery{},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: controllerFeedPart{}, Also: []core.RouteAnswer{{Status: http.StatusNotFound}}},
		IDs:     &core.IdRoute{Reason: "the numeric id of the exact controller feed event"},
		Refusals: []apicode.Refusal{
			core.PositionRefusal,
			{Condition: apicode.ControllerFeedPartUnavailable, Code: apicode.NotFound},
		},
	}
})

type controllerFeedPartQuery struct {
	Project string `query:"project" required:"true"`
}

type controllerFeedPart struct {
	Offset     int    `json:"offset"`
	TotalBytes int    `json:"total_bytes"`
	Data       string `json:"data"`
}

func (s *server) getControllerFeedPart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	missing := func() { core.WriteError(w, r, apicode.NotFound, "No controller feed part at that address.") }
	if !requestkit.ProvesControllerSession(caller) || s.Deps.ControllerFeedHolder == nil {
		missing()
		return
	}
	id, idErr := strconv.ParseInt(r.PathValue("id"), 10, 64)
	offset, offsetErr := strconv.ParseUint(r.PathValue("offset"), 10, 31)
	const partBytes = 16 << 10
	if idErr != nil || id < 1 || offsetErr != nil || offset%partBytes != 0 {
		core.WriteError(w, r, apicode.PositionInvalid, "Use a positive event id and a nonnegative offset on a 16384-byte boundary.")
		return
	}
	project := core.V2Query[controllerFeedPartQuery](r).Project
	if !core.ProjectKeyPattern.MatchString(project) || (caller.Project != nil && *caller.Project != project) {
		missing()
		return
	}
	ctx := r.Context()
	holder, err := s.Deps.ControllerFeedHolder(ctx, project)
	if err != nil {
		s.Log().WarnContext(ctx, "dispatch: could not read the controller role claim for a feed part", "error", docs.LoggedFault(err))
		missing()
		return
	}
	if holder != caller.ID {
		missing()
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var data []byte
	part := controllerFeedPart{Offset: int(offset)}
	err = pool.QueryRow(ctx, `
		select octet_length(body), substring(body from ($4::int + 1) for $5::int)
		from (select convert_to(payload::text, 'UTF8') as body from events
		      where id = $1 and type = $2 and project_key = $3) as feed
		where octet_length(body) > $4`, id, model.ControllerFeedEventType, project, int32(offset), int32(partBytes)).Scan(&part.TotalBytes, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		missing()
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	part.Data = base64.StdEncoding.EncodeToString(data)
	core.WriteJSON(w, http.StatusOK, part)
}
