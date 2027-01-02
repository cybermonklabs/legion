package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/listenerwire"
)

const mcpAnswerTool = "dispatch_reply"

var mcpAnswerToolSpec = &mcp.Tool{
	Name: mcpAnswerTool, Description: "Reply to the Dispatch delivery that started this message turn.",
	InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["body","answer_key","recipient","delivery","route","origin"],"properties":{"body":{"type":"string"},"answer_key":{"type":"string"},"recipient":{"type":"string"},"delivery":{"type":"string"},"route":{"type":"string"},"origin":{"type":"string"}}}`),
}

type mcpTurn struct {
	kind   string
	origin json.RawMessage
}

type mcpAnswerArgs struct {
	Body      string `json:"body"`
	AnswerKey string `json:"answer_key"`
	Recipient string `json:"recipient"`
	Delivery  string `json:"delivery"`
	Route     string `json:"route"`
	Origin    string `json:"origin"`
}

func (turn mcpTurn) allows(tool string, raw any) bool {
	if turn.kind != "message" {
		return tool != mcpAnswerTool
	}
	switch tool {
	case "dispatch_read", "dispatch_doc_read", "dispatch_search", "dispatch_related", "dispatch_issues", "dispatch_projects",
		"dispatch_priorities", "dispatch_open_asks", "dispatch_answers", "dispatch_whoami", "dispatch_limits", "dispatch_handoff_read",
		"dispatch_steps", "dispatch_plans", "dispatch_results", "dispatch_inbox":
		return true
	case mcpAnswerTool:
		var origin mcpAnswerArgs
		if json.Unmarshal(turn.origin, &origin) != nil || origin.Recipient == "" || origin.Delivery == "" || origin.Origin == "" {
			return false
		}
		if origin.Route != listenerwire.AnswerCommentReply && origin.Route != listenerwire.AnswerMessageReply {
			return false
		}
		args, _ := raw.(map[string]any)
		return args != nil && args["recipient"] == origin.Recipient && args["delivery"] == origin.Delivery && args["route"] == origin.Route && args["origin"] == origin.Origin
	default:
		return false
	}
}

func (s *server) authorizeMCPReply(ctx context.Context, caller mcpCaller, args map[string]any) (string, int, error) {
	if s.deps.Store == nil {
		return "", 0, answerstore.ErrForbidden
	}
	grant := answerstore.Grant{Recipient: mcpString(args, "recipient"), Delivery: mcpString(args, "delivery"), Route: mcpString(args, "route"), Origin: mcpString(args, "origin")}
	return answerstore.LatestAttempt(ctx, s.deps.Store.Pool, grant, answerBinding(caller.actor))
}

func (s *server) mcpReplyCall(caller mcpCaller, raw json.RawMessage) (mcpRouteCall, error) {
	var args mcpAnswerArgs
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Body) == "" {
		return mcpRouteCall{}, errors.New("a reply needs a body and its delivery grant")
	}
	id, err := uuid.Parse(args.Origin)
	if err != nil || id.String() != args.Origin {
		return mcpRouteCall{}, errors.New("invalid reply origin")
	}
	if caller.answerAttempt < 1 {
		return mcpRouteCall{}, answerstore.ErrForbidden
	}
	body := map[string]any{"body": args.Body, "answer_key": args.AnswerKey, "answer_recipient": args.Recipient, "answer_delivery": args.Delivery, "attempt": caller.answerAttempt}
	var path string
	switch args.Route {
	case listenerwire.AnswerCommentReply:
		path = "/api/v2/comments/" + args.Origin + "/replies"
		body["target"] = caller.answerTarget
	case listenerwire.AnswerMessageReply:
		path = "/api/v2/messages/" + args.Origin + "/replies"
	default:
		return mcpRouteCall{}, errors.New("this delivery does not grant a Dispatch reply")
	}
	encoded, err := json.Marshal(body)
	return mcpRouteCall{method: http.MethodPost, path: path, body: encoded, writes: true}, err
}
