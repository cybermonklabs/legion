package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/going/agentwire"
)

const questionReadTool = agentwire.ReadTool

func (a *AgentListener) readPattern(ctx context.Context, path string) string {
	probe, err := http.NewRequestWithContext(ctx, http.MethodGet, a.S.Deps.Origins.Canonical()+path, nil)
	if err != nil {
		return ""
	}
	_, pattern := a.S.AgentReadRoutes.Handler(probe)
	return strings.TrimPrefix(pattern, http.MethodGet+" ")
}

func questionReadPath(arguments json.RawMessage) (string, *agentwire.Error) {
	var args struct {
		Path   string `json:"path"`
		Limit  *int   `json:"limit"`
		Offset *int   `json:"offset"`
	}
	if json.Unmarshal(arguments, &args) != nil {
		return "", goingAgentRefusal(agentwire.CodeBadRequest, "a read's arguments must be a JSON object")
	}
	asked, err := url.Parse(args.Path)
	if err != nil || !strings.HasPrefix(asked.Path, "/api/") || asked.Host != "" || asked.Scheme != "" {
		return "", goingAgentRefusal(agentwire.CodeBadRequest, "name a path of this server's routes")
	}
	values := asked.Query()
	if args.Limit != nil {
		values.Set("limit", strconv.Itoa(*args.Limit))
	}
	if args.Offset != nil {
		values.Set("offset", strconv.Itoa(*args.Offset))
	}
	asked.RawQuery = values.Encode()
	return asked.RequestURI(), nil
}
