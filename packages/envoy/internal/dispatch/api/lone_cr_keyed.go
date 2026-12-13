package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type loneCRRule func(s *server, r *http.Request, caller model.Actor, human bool, body *keyedBody) error

var keyedLoneCRRules = map[string]loneCRRule{}
