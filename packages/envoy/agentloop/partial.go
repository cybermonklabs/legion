package agentloop

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	aisdk "github.com/grafana/ai-sdk"
	"github.com/grafana/ai-sdk/output"
)

const partialEveryDelta = 16 << 10

type finalPartials struct {
	aisdk.Output
	limit   int
	over    func()
	call    int
	blank   int
	decided bool
	json    bool
	parsed  int
}

func (p *finalPartials) begin(call int) {
	*p = finalPartials{Output: p.Output, limit: p.limit, over: p.over, call: call}
}

func (p *finalPartials) ParsePartial(text string) (any, bool) {
	raw, ok := p.snapshot(text)
	if !ok {
		return nil, false
	}
	return tag(p.call, raw), true
}

func (p *finalPartials) snapshot(text string) (json.RawMessage, bool) {
	if p.limit > 0 && len(text) > p.limit {
		p.over()
		return nil, false
	}
	if !p.decided {
		for p.blank < len(text) && isJSONSpace(text[p.blank]) {
			p.blank++
		}
		if p.blank == len(text) {
			return nil, false
		}
		p.decided, p.json = true, startsJSONValue(text[p.blank])
	}
	if !p.json || len(text) > partialEveryDelta && len(text)-p.parsed < p.parsed/2 {
		return nil, false
	}
	p.parsed = len(text)
	snapshot, parsed := p.Output.ParsePartial(text)
	raw, isRaw := snapshot.(json.RawMessage)
	return raw, parsed && isRaw
}

var toolInputJSON = output.JSON()

type toolInputDraft struct {
	name string
	text strings.Builder
	json finalPartials
}

func (d *toolInputDraft) append(delta string) (json.RawMessage, bool) {
	d.text.WriteString(delta)
	raw, ok := d.json.snapshot(d.text.String())
	return raw, ok && bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{"))
}

func tag(call int, snapshot json.RawMessage) json.RawMessage {
	tagged := make(json.RawMessage, 0, len(snapshot)+24)
	tagged = append(strconv.AppendInt(append(tagged, '['), int64(call), 10), ',')
	return append(append(tagged, snapshot...), ']')
}

func untag(tagged json.RawMessage) (int, json.RawMessage) {
	call, at := 0, 1
	for ; tagged[at] != ','; at++ {
		call = call*10 + int(tagged[at]-'0')
	}
	return call, tagged[at+1 : len(tagged)-1]
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func startsJSONValue(b byte) bool {
	switch b {
	case '{', '[', '"', '-', 't', 'f', 'n':
		return true
	}
	return b >= '0' && b <= '9'
}
