package api

import (
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func goingPostUndo(effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, bool) {
	switch effect.Kind {
	case "comment":
		line.Fields = append(line.Fields, undoneGoingField("comment"))
		return goingplan.Call{Method: http.MethodDelete, Path: "/api/v2/comments/" + url.PathEscape(effect.Comment)}, true
	default:
		return goingplan.Call{}, false
	}
}
