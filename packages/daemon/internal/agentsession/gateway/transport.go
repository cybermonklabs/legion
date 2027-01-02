package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"slices"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
)

type responseWatch struct {
	w io.Writer
	c *conn
}

func (r responseWatch) Write(p []byte) (int, error) {
	if r.c.pendingPrompts() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method *string         `json:"method"`
		}
		if json.Unmarshal(p, &msg) == nil && msg.Method == nil && len(msg.ID) > 0 {
			r.c.responded(jsonRPCID(msg.ID))
		}
	}
	return r.w.Write(p)
}

func jsonRPCID(raw json.RawMessage) string {
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return string(raw)
	}
	return compact.String()
}

const maxLine = 10 << 20

type deliveryReader struct {
	lines   *bufio.Scanner
	conn    uuid.UUID
	arrive  func(method, sid, id string) int64
	open    <-chan struct{}
	pending []byte
}

var (
	deliveryInMeta   = []string{acp.AgentMethodSessionPrompt, acp.AgentMethodSessionClose, acp.AgentMethodSessionNew, legionacp.MethodSteering}
	deliveryInParams = []string{legionacp.MethodSubmit, legionacp.MethodCompact, legionacp.MethodStop, legionacp.MethodWorkspace}
)

func newDeliveryReader(in io.Reader, conn uuid.UUID, arrive func(method, sid, id string) int64, open <-chan struct{}) *deliveryReader {
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 0, 64<<10), maxLine)
	return &deliveryReader{lines: lines, conn: conn, arrive: arrive, open: open}
}

func (r *deliveryReader) Read(p []byte) (int, error) {
	<-r.open
	for len(r.pending) == 0 {
		if !r.lines.Scan() {
			if err := r.lines.Err(); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		r.pending = append(r.rewrite(r.lines.Bytes()), '\n')
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

func (r *deliveryReader) rewrite(line []byte) []byte {
	out := bytes.Clone(line)
	var msg map[string]json.RawMessage
	var method string
	if json.Unmarshal(line, &msg) != nil || json.Unmarshal(msg["method"], &method) != nil {
		return out
	}
	ordered := method == acp.AgentMethodSessionPrompt || method == acp.AgentMethodSessionCancel ||
		method == acp.AgentMethodSessionClose || method == legionacp.MethodStop ||
		method == legionacp.MethodSubmit || method == legionacp.MethodSteering
	if method != acp.AgentMethodSessionCancel && ordered && len(msg["id"]) == 0 {
		return out
	}
	inMeta, inParams := slices.Contains(deliveryInMeta, method), slices.Contains(deliveryInParams, method)
	if !ordered && (!inMeta && !inParams || len(msg["id"]) == 0) {
		return out
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(msg["params"], &params) != nil || params == nil {
		return out
	}
	var meta map[string]json.RawMessage
	if raw, ok := params["_meta"]; ok && json.Unmarshal(raw, &meta) != nil {
		return out
	}
	if meta == nil {
		meta = map[string]json.RawMessage{}
	}
	var err error
	if ordered {
		var sid, id string
		_ = json.Unmarshal(params["sessionId"], &sid)
		if len(msg["id"]) > 0 {
			id = jsonRPCID(msg["id"])
		}
		if meta[arrivalKey], err = json.Marshal(r.arrive(method, sid, id)); err != nil {
			return out
		}
	}
	if (inMeta || inParams) && len(msg["id"]) > 0 {
		id := string(msg["id"])
		var text string
		if json.Unmarshal(msg["id"], &text) == nil {
			id = text
		}
		delivery, err := json.Marshal("acp:" + r.conn.String() + ":" + id)
		if err != nil {
			return out
		}
		if inParams {
			if raw, ok := params["deliveryId"]; !ok || string(raw) == `""` || string(raw) == "null" {
				params["deliveryId"] = delivery
			}
		} else if _, ok := meta[legionacp.KeyDeliveryID]; !ok {
			meta[legionacp.KeyDeliveryID] = delivery
		}
	}
	if len(meta) > 0 {
		if params["_meta"], err = json.Marshal(meta); err != nil {
			return out
		}
	}
	if msg["params"], err = json.Marshal(params); err != nil {
		return out
	}
	rewritten, err := json.Marshal(msg)
	if err != nil {
		return out
	}
	return rewritten
}
