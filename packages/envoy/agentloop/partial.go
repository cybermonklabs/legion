package agentloop

import (
	"encoding/json"
	"strconv"

	aisdk "github.com/grafana/ai-sdk"
)

// partialEveryDelta is how long a Final reply's text may grow while each of its deltas is
// parsed for a snapshot: 16 KiB, about the 4,096 output tokens the answer of the command bar is
// bounded to (going's answerOutputTokens), so every reply a model writes within its bound reaches
// OnPartial at each delta, as it streams. Past it a snapshot is parsed only once the text has
// grown by half since the last one, so the parses past it add up to at most three times the
// reply's length.
const partialEveryDelta = 16 << 10

// finalPartials is a Final object's output with its partial parse kept linear in the reply, and
// each snapshot tagged with the model call whose reply it is.
//
// The SDK parses the whole reply so far on every text delta of a structured call: it copies the
// text and scans each byte of it, and hands each snapshot on, which its own check and the run's
// OnPartial read whole again: over one reply, work in the square of its length. So
// nothing is parsed of a reply whose first byte that is not white space can start no JSON value:
// such a reply is no JSON, which ParseComplete refuses whatever its snapshots said. And past
// partialEveryDelta a snapshot is parsed only once the text has grown by half since the last, so
// the parses of a reply add up to at most three times its length. The reply's last value is read
// whole by ParseComplete either way.
//
// The SDK calls ParsePartial from the one goroutine that reads the stream, with the text of the
// model call in flight, which only grows within a call; before each call it calls the run's
// prepareStep on that goroutine too, which starts the count again (begin).
//
// The SDK hands the snapshots on through a stream of their own (PartialOutputStream), which says
// nothing of the call each is of, to the goroutine drain reads them on, while it gives OnStep
// each call that ended on the goroutine that reads the stream: nothing orders the two, so a
// call's last snapshot can reach OnPartial after OnStep was given that call, or the call after
// it. So each snapshot rides that stream tagged with its call (tag), which the SDK hands on as
// ParsePartial answers it, and drain reads the call back off it (untag): the order of the
// snapshots of two calls is the order OnPartial is given them in.
type finalPartials struct {
	aisdk.Output
	// call is the model call whose reply is read, counted from the run's first call as
	// Result.Steps counts them.
	call int
	// blank is how many bytes of the text's start are white space, read up to the first other
	// byte; decided says that byte has been read, and json whether it can start a JSON value.
	blank   int
	decided bool
	json    bool
	// parsed is the text's length at the last parse.
	parsed int
}

// begin starts the read of the reply of call, the model call the SDK makes next.
func (p *finalPartials) begin(call int) {
	*p = finalPartials{Output: p.Output, call: call}
}

// ParsePartial is a snapshot of text, a Final reply in the making, tagged with the call whose
// reply it is (tag), where the parse is due (finalPartials), and false where it is not or the
// text does not parse yet. The object's own parse answers a snapshot as its JSON text.
func (p *finalPartials) ParsePartial(text string) (any, bool) {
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
	if !parsed || !isRaw {
		return nil, false
	}
	return tag(p.call, raw), true
}

// tag is snapshot tagged with call, the model call whose reply it is: the JSON array
// [call,snapshot], which the SDK checks as JSON and hands on byte for byte, as it hands on any
// snapshot an output answers as a json.RawMessage.
func tag(call int, snapshot json.RawMessage) json.RawMessage {
	tagged := make(json.RawMessage, 0, len(snapshot)+24)
	tagged = append(strconv.AppendInt(append(tagged, '['), int64(call), 10), ',')
	return append(append(tagged, snapshot...), ']')
}

// untag is the call and the snapshot tag tagged together: the digits before the array's first
// comma, and the bytes between that comma and the array's end.
func untag(tagged json.RawMessage) (int, json.RawMessage) {
	call, at := 0, 1
	for ; tagged[at] != ','; at++ {
		call = call*10 + int(tagged[at]-'0')
	}
	return call, tagged[at+1 : len(tagged)-1]
}

// isJSONSpace is whether b is white space JSON allows between tokens.
func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// startsJSONValue is whether b can be the first byte of a JSON value.
func startsJSONValue(b byte) bool {
	switch b {
	case '{', '[', '"', '-', 't', 'f', 'n':
		return true
	}
	return b >= '0' && b <= '9'
}
