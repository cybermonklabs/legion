package envoytools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/clikit/problem"
	"github.com/sjawhar/envoy/envoyops"
)

type shape struct {
	hidden     map[string]bool
	wordings   map[string][]wording
	unknown    func(name string) error
	keys       func(ctx context.Context, c *caller, key string) ([]string, error)
	render     renderer
	subscribed func(subscribed) any
	listed     func(listed) any
	from       func(string) string
	item       func(delivery) any
	claimed    func(claimed) any
	whoamiID   func(envoyops.Self) string
	kept       func([]string) []string
}

type wording struct{ change, today string }

type renderer struct {
	ownChecks bool
	absent    bool
	null      bool
	input     func(tool string, issues []issue) string
	problem   func(tool string, a arguments, p problem.Problem) string
}

type row struct {
	name     string
	declined func(Choices) bool
	yes, no  func(*shape)
}

func hide(tool string) func(*shape) { return func(s *shape) { s.hidden[tool] = true } }

func reword(tool, change, today string) func(*shape) {
	return func(s *shape) { s.wordings[tool] = append(s.wordings[tool], wording{change, today}) }
}

func both(steps ...func(*shape)) func(*shape) {
	return func(s *shape) {
		for _, step := range steps {
			step(s)
		}
	}
}

func unchanged(*shape) {}

var rows = []row{
	{"P1", func(c Choices) bool { return c.DeclineP1 },
		func(s *shape) { s.subscribed = func(v subscribed) any { return v } },
		func(s *shape) { s.subscribed = func(v subscribed) any { return v } }},
	{"P2", func(c Choices) bool { return c.DeclineP2 },
		func(s *shape) { s.listed = func(v listed) any { return v } },
		func(s *shape) {
			s.listed = func(v listed) any { v.Refused, v.RegistrationError = nil, ""; return v }
		}},
	{"P3a", func(c Choices) bool { return c.DeclineP3a },
		func(s *shape) { s.from = func(from string) string { return from } },
		both(func(s *shape) { s.from = func(from string) string { return strings.TrimPrefix(from, "agent:") } },
			reword("envoy_inbox", " `from` is `agent:<session>`, `person:<email>` only when Dispatch confirms the person, or the service.", ""))},
	{"P3b", func(c Choices) bool { return c.DeclineP3b },
		func(s *shape) { s.item = func(d delivery) any { return d } },
		both(func(s *shape) {
			s.item = func(d delivery) any {
				return todaysDelivery{EventID: d.EventID, At: d.At, From: d.From, Summary: d.Summary}
			}
		}, reword("envoy_inbox", " `state` is `waiting` or `saved`.", ""))},
	{"P4", func(c Choices) bool { return c.DeclineP4 },
		func(s *shape) { s.claimed = func(v claimed) any { return v } },
		both(func(s *shape) {
			s.claimed = func(v claimed) any { return subscribed{interestRow: v.interestRow, Warnings: v.Warnings} }
		}, reword("envoy_role_set", ", which the result names in `released`;", ";"))},
	{"P5", func(c Choices) bool { return c.DeclineP5 },
		func(s *shape) { s.whoamiID = func(self envoyops.Self) string { return self.ReplyAddress } },
		both(func(s *shape) { s.whoamiID = func(self envoyops.Self) string { return self.Session } },
			reword("envoy_whoami", "Get this session's reply address, machine and directory.", "Get this session's address, machine and directory."))},
	{"P6a", func(c Choices) bool { return c.DeclineP6a },
		func(s *shape) { s.render = renderer{ownChecks: true, input: inputText, problem: changeText} },
		func(s *shape) {
			s.render = renderer{absent: true, null: true, input: func(_ string, issues []issue) string { return zodText(issues) }, problem: todaysText}
		}},
	{"P6b", func(c Choices) bool { return c.DeclineP6b },
		func(s *shape) { s.keys = repeatableKey },
		unchanged},
	{"P6c", func(c Choices) bool { return c.DeclineP6c },
		unchanged,
		func(s *shape) {
			s.unknown = func(name string) error {
				return &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "Unsupported Envoy tool: " + name}
			}
		}},
	{"P8a", func(c Choices) bool { return c.DeclineP8a }, unchanged, hide("envoy_session_get")},
	{"P8b", func(c Choices) bool { return c.DeclineP8b }, unchanged, hide("envoy_config_get")},
	{"P8c", func(c Choices) bool { return c.DeclineP8c }, unchanged, hide("envoy_config_check")},
	{"P10", func(c Choices) bool { return c.DeclineP10 },
		func(s *shape) { s.kept = func(kept []string) []string { return kept } },
		both(func(s *shape) { s.kept = func([]string) []string { return []string{} } },
			reword("envoy_unsubscribe", "`kept` lists what must stay: this session's own inbox and what belongs to its role.", "The result lists subscriptions held by another plugin as `kept`."))},
	{"R18", func(c Choices) bool { return c.DeclineR18 }, unchanged, hide("envoy_broadcast")},
}

func shapeOf(choices Choices) shape {
	s := shape{hidden: map[string]bool{}, wordings: map[string][]wording{}}
	for _, r := range rows {
		if r.declined(choices) {
			r.no(&s)
		} else {
			r.yes(&s)
		}
	}
	return s
}

func repeatableKey(ctx context.Context, c *caller, key string) ([]string, error) {
	if sendKey.MatchString(key) {
		return nil, nil
	}
	if c.socket {
		self, err := c.ops.ViewSelf(ctx)
		if err != nil {
			return nil, err
		}
		if self.Socket != nil && self.Socket.ReplyGrant != nil && key == agentsocket.GrantIdempotencyKey(*self.Socket.ReplyGrant) {
			return nil, nil
		}
	}
	value, _ := json.Marshal(key)
	return []string{"idempotency_key must be a lower-case UUID, or the key of this turn's reply grant; got " + string(value)}, nil
}

func changeText(tool string, _ arguments, p problem.Problem) string {
	if tool == "envoy_publish" && p.Applied == problem.AppliedUnknown {
		p.Hint = uncertainPublish
	}
	return problemText(p)
}

func todaysText(tool string, a arguments, p problem.Problem) string {
	if tool == "envoy_publish" && p.Applied == problem.AppliedUnknown {
		p.Hint = ""
	}
	return messageText(tool, a, p)
}
