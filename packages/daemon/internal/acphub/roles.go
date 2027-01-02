package acphub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	roleClientWait = 10 * time.Second
	roleClientLook = 50 * time.Millisecond
)

// ErrNoRoleClient is HoldsRole's error when no client that sent a message of a role connects within 10 s.
var ErrNoRoleClient = errors.New("no client that sends the messages of a role is connected")

// HoldsRole asks the newest connected client that sent a message of a role whether its session still holds role
// under the claim of this holder epoch, with legionacp.MethodRoleHeld. It fails with ErrNoRoleClient while no such
// client connects within 10 s or before ctx ends. It fails with another error when the client does not answer
// before ctx ends or it disconnects. Only the answer false means that another session holds the role.
func (h *Hub) HoldsRole(ctx context.Context, role string, epoch uint64) (bool, error) {
	c, session, err := h.roleClient(ctx)
	if err != nil {
		return false, err
	}
	if c.calls == nil {
		c.calls = map[string]chan request{}
	}
	c.called++
	id := json.RawMessage(strconv.FormatInt(c.called, 10))
	answered, done := make(chan request, 1), c.left()
	c.calls[string(id)] = answered
	asked := request{ID: id, Method: legionacp.MethodRoleHeld}
	params := legionacp.RoleHeldParams{SessionID: session, Role: role, HolderEpoch: epoch}
	c.queue(answer{after: h.lines.last(), text: func() ([]byte, error) { return call(asked, params) }})
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(c.calls, string(id))
		h.mu.Unlock()
	}()
	select {
	case got := <-answered:
		if got.Error != nil {
			return false, fmt.Errorf("the client answered %s with an error: %w", legionacp.MethodRoleHeld, got.Error)
		}
		var held legionacp.RoleHeldResult
		if err := json.Unmarshal(got.Result, &held); err != nil {
			return false, fmt.Errorf("the client's answer to %s: %w", legionacp.MethodRoleHeld, err)
		}
		return held.Held, nil
	case <-done:
		return false, fmt.Errorf("the client disconnected before it answered %s", legionacp.MethodRoleHeld)
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (h *Hub) roleClient(ctx context.Context) (*client, string, error) {
	waited := time.NewTimer(roleClientWait)
	defer waited.Stop()
	looked := time.NewTicker(roleClientLook)
	defer looked.Stop()
	for {
		h.mu.Lock()
		if h.roles != nil {
			return h.roles, h.session, nil
		}
		h.mu.Unlock()
		select {
		case <-looked.C:
		case <-waited.C:
			return nil, "", ErrNoRoleClient
		case <-ctx.Done():
			return nil, "", ErrNoRoleClient
		}
	}
}

func call(asked request, params any) ([]byte, error) {
	data, err := encode(struct {
		Version string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  any             `json:"params"`
	}{"2.0", asked.ID, asked.Method, params})
	return append(data, '\n'), err
}

func (c *client) role(meta acp.Meta, message *Message) error {
	if err := text(meta, legionacp.KeyRole, &message.Role); err != nil {
		return err
	}
	if held, found := meta[legionacp.KeyHolderEpoch]; found {
		if err := json.Unmarshal(held, &message.Epoch); err != nil {
			return fmt.Errorf("%s: %w", legionacp.KeyHolderEpoch, err)
		}
	}
	if message.Role != "" {
		c.hub.mu.Lock()
		select {
		case <-c.left():
		default:
			c.hub.roles = c
		}
		c.hub.mu.Unlock()
	}
	return nil
}

func (c *client) answered(got request) {
	c.hub.mu.Lock()
	defer c.hub.mu.Unlock()
	if waiting, asked := c.calls[string(got.ID)]; asked {
		delete(c.calls, string(got.ID))
		waiting <- got
	}
}

func (c *client) left() <-chan struct{} {
	if c.done == nil {
		c.done = make(chan struct{})
	}
	return c.done
}

func (c *client) leave() {
	h := c.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.roles == c {
		h.roles = nil
	}
	c.left()
	close(c.done)
}
