package gateway

import (
	"bytes"
	"encoding/json"
	"strconv"
)

var notificationPrefix = []byte(`{"jsonrpc":"2.0","method":`)

// canonicalID is one JSON-RPC id's key, the same for every spelling of that id: an escape, a
// number written 1.0 where another message writes 1, or added space.
func canonicalID(raw json.RawMessage) string {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return "raw:" + string(raw)
	}
	switch v := value.(type) {
	case string:
		return "s:" + v
	case float64:
		return "n:" + strconv.FormatFloat(v, 'g', -1, 64)
	}
	return "raw:" + string(bytes.TrimSpace(raw))
}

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
	id := canonicalID(msg.ID)
	if msg.Method != nil {
		c.requested(id)
		return
	}
	c.responded(id)
	c.answerSent(id)
	c.answered(id)
}

func (c *conn) requested(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests[id] = struct{}{}
}

func (c *conn) strayResponse(raw json.RawMessage) bool {
	id := canonicalID(raw)
	c.mu.Lock()
	_, asked := c.requests[id]
	delete(c.requests, id)
	c.mu.Unlock()
	if asked {
		return false
	}
	c.g.opts.Logger.Debug("gateway: dropped a response that answers no request", "connection", c.id, "id", string(raw))
	return true
}
