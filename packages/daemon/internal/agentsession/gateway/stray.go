package gateway

import (
	"bytes"
	"encoding/json"
)

var notificationPrefix = []byte(`{"jsonrpc":"2.0","method":`)

func (c *conn) wrote(line []byte) {
	if bytes.HasPrefix(line, notificationPrefix) {
		return
	}
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method *string         `json:"method"`
	}
	if json.Unmarshal(line, &msg) != nil || len(msg.ID) == 0 {
		return
	}
	id := jsonRPCID(msg.ID)
	if msg.Method != nil {
		c.requested(id)
		return
	}
	c.responded(id)
	c.answerSent(id)
}

func (c *conn) requested(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests[id] = struct{}{}
}

func (c *conn) strayResponse(raw json.RawMessage) bool {
	id := jsonRPCID(raw)
	c.mu.Lock()
	_, asked := c.requests[id]
	delete(c.requests, id)
	c.mu.Unlock()
	if asked {
		return false
	}
	c.g.opts.Logger.Debug("gateway: dropped a response that answers no request", "connection", c.id, "id", id)
	return true
}
