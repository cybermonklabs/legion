package api

import (
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/controller-feeds/{id}/parts/{offset}", Versions: onlyV2,
		Caller: callerRule{Kind: callerSignedIn}, Sight: sightOwn,
		Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
		Description: "Read up to 16384 bytes of the immutable payload of a controller feed that Envoy delivered by reference. " +
			"The offset is zero-based and must be on a 16384-byte boundary. Read again at the offset plus the decoded byte length until total_bytes. " +
			"A credential must prove the session that currently holds the feed project's Envoy controller role. A project-bound credential may read only that project's feed. " +
			"A missing feed, an offset outside it, or a different caller has the same 404 answer. " +
			"The route needs no project read scope and answers no ordinary event.",
		Handler: s.getControllerFeedPart,
		Shape:   routeShape{Status: http.StatusOK, Response: controllerFeedPart{}},
		IDs:     &idRoute{Reason: "the numeric id of the exact controller feed event"},
		Refusals: []apicode.Refusal{
			positionRefusal,
			{Condition: apicode.ControllerFeedPartUnavailable, Code: apicode.NotFound},
		},
	}
})

type controllerFeedPart struct {
	Offset     int    `json:"offset"`
	TotalBytes int    `json:"total_bytes"`
	Data       string `json:"data"`
}

func (s *server) getControllerFeedPart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	missing := func() { writeError(w, r, apicode.NotFound, "No controller feed part at that address.") }
	if !provesControllerSession(caller) || s.deps.ControllerFeedHolder == nil {
		missing()
		return
	}
	id, idErr := strconv.ParseInt(r.PathValue("id"), 10, 64)
	offset, offsetErr := strconv.ParseUint(r.PathValue("offset"), 10, 31)
	const partBytes = 16 << 10
	if idErr != nil || id < 1 || offsetErr != nil || offset%partBytes != 0 {
		writeError(w, r, apicode.PositionInvalid, "Use a positive event id and a nonnegative offset on a 16384-byte boundary.")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	var project string
	if err := pool.QueryRow(ctx, `select project_key from events where id = $1 and type = $2 and project_key is not null`, id, model.ControllerFeedEventType).Scan(&project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			missing()
		} else {
			s.writeHandlerError(w, r, err)
		}
		return
	}
	if caller.Project != nil && *caller.Project != project {
		missing()
		return
	}
	holder, err := s.deps.ControllerFeedHolder(ctx, project)
	if err != nil {
		s.logHandlerError(r, slog.LevelWarn, "dispatch: could not read the controller role claim for a feed part", err)
		missing()
		return
	}
	if holder != caller.ID {
		missing()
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
		s.writeHandlerError(w, r, err)
		return
	}
	part.Data = base64.StdEncoding.EncodeToString(data)
	WriteJSON(w, http.StatusOK, part)
}
