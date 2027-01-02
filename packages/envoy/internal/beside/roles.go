package beside

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
)

// AnswerRoles sets how the conversation reads the claim of a role: whether its session holds the role, and the holder
// epoch of that claim. A message of a role then goes to the launcher with the epoch of the claim that it reads just
// before, and never goes in when the session does not hold the role: it is settled with legionacp.ReasonRoleMoved, and
// Envoy gives it to the role's holder. The launcher asks again with legionacp.MethodRoleHeld before the message starts
// a turn or goes into one. Without claims, a message of a role goes to the launcher as one of no role.
func (c *Conversation) AnswerRoles(claims func(ctx context.Context, role string) (held bool, epoch uint64, err error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.roles = claims
}

func (c *Conversation) offers(ctx context.Context, e *entry, meta map[string]any) bool {
	c.mu.Lock()
	claims := c.roles
	c.mu.Unlock()
	if e.Role == "" || claims == nil {
		return true
	}
	held, epoch, err := claims(ctx, e.Role)
	switch {
	case err != nil && ctx.Err() == nil:
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.entry(e.ID) == e && e.state == sending {
			e.state, e.after = toSend, time.Now().Add(e.wait())
			c.log.Warn("the holder of a message's role cannot be read; it is sent again", "message", e.ID, "role", e.Role, "error", err)
			c.change()
		}
		return false
	case err != nil:
		return false
	case !held:
		c.log.Info("this session does not hold the role of a message, so it never goes in", "message", e.ID, "role", e.Role)
		c.settle(e.ID, legionacp.ReasonRoleMoved)
		return false
	}
	meta[legionacp.KeyRole], meta[legionacp.KeyHolderEpoch] = e.Role, epoch
	return true
}

func (c *Conversation) roleHeld(ctx context.Context, params json.RawMessage) (any, *acp.RequestError) {
	var asked legionacp.RoleHeldParams
	if err := json.Unmarshal(params, &asked); err != nil {
		return nil, acp.NewInvalidParams(map[string]string{"error": err.Error()})
	}
	c.mu.Lock()
	claims, session := c.roles, c.session
	c.mu.Unlock()
	switch {
	case claims == nil:
		return nil, acp.NewMethodNotFound(legionacp.MethodRoleHeld)
	case asked.SessionID != session:
		return nil, acp.NewInvalidParams(map[string]string{"error": "this program is beside the session " + session})
	case asked.Role == "":
		return nil, acp.NewInvalidParams(map[string]string{"error": "the request names no role"})
	}
	held, epoch, err := claims(ctx, asked.Role)
	if err != nil {
		return nil, acp.NewInternalError(map[string]string{"error": err.Error()})
	}
	return legionacp.RoleHeldResult{Held: held && epoch == asked.HolderEpoch}, nil
}

func (l *link) holds(ctx context.Context, role string) (held bool, epoch uint64, err error) {
	var holder listenerwire.RoleHolder
	err = l.call(ctx, http.MethodGet, l.ListenerURL+"/v1/roles/"+url.PathEscape(role), nil, &holder)
	var refused *refusal
	if errors.As(err, &refused) && refused.status == http.StatusNotFound {
		var lapsed listenerwire.RoleRefusal
		if json.Unmarshal([]byte(refused.body), &lapsed) != nil {
			return false, 0, nil
		}
		return lapsed.Holder == l.session, lapsed.HolderEpoch, nil
	}
	if err != nil {
		return false, 0, err
	}
	return holder.Holder == l.session, holder.HolderEpoch, nil
}
