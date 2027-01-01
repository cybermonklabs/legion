package bus

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	thisStream  = "stream-now"
	otherStream = "stream-before"
)

var (
	streamMade = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	fullStream = sessionStreamState{id: thisStream, created: streamMade, firstSeq: 10, lastSeq: 20}
	agedStream = sessionStreamState{id: thisStream, created: streamMade, firstSeq: 21, lastSeq: 20}
)

func judgedStream(of string, newer bool, seq uint64, pastEnd, left bool) *savedStart {
	return &savedStart{stream: of, otherStream: newer, seq: seq, pastEnd: pastEnd, left: left}
}

func TestJudgeStartOverEveryFinding(t *testing.T) {
	t.Run("a consumer is found", judgesEveryFoundConsumer)
	t.Run("no consumer is found", judgesEveryMissingConsumer)
}

// judgesEveryFoundConsumer names in each row what a restart makes of a consumer that begins at each
// of the columns: it stands (S), it stands and a gap is told (G), or it is made again at the
// stream's first message (F).
func judgesEveryFoundConsumer(t *testing.T) {
	verdicts := map[string]startVerdict{"S": startStands, "G": startTellsGap, "F": startFromFirst}
	played := 0
	for _, board := range []struct {
		name   string
		stream sessionStreamState
		begins []uint64
		seqs   []uint64
		same   []string
		other  string
	}{
		{
			name: "a stream with messages 10 to 20", stream: fullStream,
			begins: []uint64{6, 8, 10, 12, 14, 16, 20, 21},
			seqs:   []uint64{8, 10, 14, 21},
			same: []string{
				"S S G G G G G G",
				"S S S G G G G G",
				"S S S S S G G G",
				"S S S S S S S S",
			},
			other: "G G G F F F F F",
		},
		{
			name: "a stream whose messages to 20 have all aged out", stream: agedStream,
			begins: []uint64{6, 14, 16, 20, 21},
			seqs:   []uint64{14, 16, 21},
			same: []string{
				"S S G G G",
				"S S S G G",
				"S S S S S",
			},
			other: "G G G G G",
		},
	} {
		stands := strings.TrimSpace(strings.Repeat("S ", len(board.begins)))
		judge := func(what string, saved *savedStart, row string) {
			for i, want := range strings.Fields(row) {
				played++
				found := &jetstream.ConsumerInfo{Config: jetstream.ConsumerConfig{OptStartSeq: board.begins[i]}}
				if got := judgeStart(saved, found, board.stream); got != verdicts[want] {
					t.Errorf("%s: %s, and a consumer that begins at %d: the verdict is %d, want %s", board.name, what, board.begins[i], got, want)
				}
			}
		}
		judge("no saved start", nil, stands)
		for i, seq := range board.seqs {
			named := func(what string) string { return fmt.Sprintf("a start saved at %d, %s", seq, what) }
			judge(named("of this stream"), judgedStream(thisStream, false, seq, false, false), board.same[i])
			judge(named("of this stream, past its end"), judgedStream(thisStream, false, seq, true, false), board.other)
			judge(named("with no stream's name"), judgedStream("", false, seq, false, false), board.same[i])
			for _, pastEnd := range []bool{false, true} {
				past := map[bool]string{true: ", past the end"}[pastEnd]
				judge(named("of another stream"+past), judgedStream(otherStream, false, seq, pastEnd, false), board.other)
				judge(named("read from a consumer older than this stream"+past), judgedStream(thisStream, true, seq, pastEnd, false), board.other)
				judge(named("of this stream, and the session has left"+past), judgedStream(thisStream, false, seq, pastEnd, true), stands)
				judge(named("of another stream, and the session has left"+past), judgedStream(otherStream, false, seq, pastEnd, true), stands)
				judge(named("read from a consumer older than this stream, and the session has left"+past), judgedStream(thisStream, true, seq, pastEnd, true), stands)
			}
		}
	}
	t.Logf("%d combinations of a saved start, a found consumer and a stream were judged", played)
}

type missingVerdict struct {
	start uint64
	gap   bool
}

// judgesEveryMissingConsumer names what a next consumer starts at. A start of 0 leaves it to the
// create's own rules: the record, the caller's start, the session's first message.
func judgesEveryMissingConsumer(t *testing.T) {
	record := func(next uint64) *SessionResumeRecord {
		return &SessionResumeRecord{Floor: next - 1, StreamID: thisStream}
	}
	type earlierCase struct {
		name    string
		earlier *EarlierConsumer
	}
	none := earlierCase{"no earlier consumer", nil}
	onThis := earlierCase{"an earlier consumer of this stream", &EarlierConsumer{Made: streamMade.Add(time.Minute)}}
	onOther := earlierCase{"an earlier consumer older than this stream", &EarlierConsumer{Made: streamMade.Add(-time.Minute)}}
	atNoTime := earlierCase{"an earlier consumer made at no known time", &EarlierConsumer{}}
	earliers := []earlierCase{none, onThis, onOther, atNoTime}
	lasts := []string{"", thisStream, otherStream}

	played := 0
	judge := func(what string, f missingFinding, want missingVerdict) {
		t.Helper()
		played++
		if start, gap := judgeMissing(f); start != want.start || gap != want.gap {
			t.Errorf("%s: the next consumer starts at %d, gap %t; want %d, gap %t", what, start, gap, want.start, want.gap)
		}
	}
	for _, board := range []struct {
		name   string
		stream sessionStreamState
		first  uint64
	}{
		{"a stream with messages 10 to 20", fullStream, 10},
		{"a stream whose messages to 20 have all aged out", agedStream, 21},
	} {
		first := missingVerdict{board.first, true}
		today := missingVerdict{0, false}
		for _, asked := range []uint64{0, 15} {
			for _, e := range earliers {
				for _, last := range lasts {
					context := fmt.Sprintf("%s, the caller asks for %d, %s, last on %q", board.name, asked, e.name, last)
					saved := func(what string, start *savedStart, unrecorded, below, above missingVerdict) {
						t.Helper()
						f := missingFinding{saved: start, asked: asked, earlier: e.earlier, last: last, stream: board.stream}
						judge(context+", "+what+", no record", f, unrecorded)
						f.record = record(12)
						judge(context+", "+what+", a record below it", f, below)
						f.record = record(18)
						judge(context+", "+what+", a record above it", f, above)
					}
					at := func(seq uint64) missingVerdict { return missingVerdict{seq, false} }
					saved("a start saved at 14", judgedStream(thisStream, false, 14, false, false), at(14), at(14), at(14))
					saved("a start saved at 14 with no stream's name", judgedStream("", false, 14, false, false), at(14), at(14), at(14))
					saved("a start saved at 14 that the session has left", judgedStream(thisStream, false, 14, false, true), at(14), at(14), at(18))
					for what, lostPosition := range map[string]savedStart{
						"a start past the end":                                  {stream: thisStream, seq: 14, pastEnd: true},
						"a start of another stream":                             {stream: otherStream, seq: 14},
						"a start of another stream, past the end":               {stream: otherStream, seq: 14, pastEnd: true},
						"a start of a consumer older than this stream":          {stream: thisStream, otherStream: true, seq: 14},
						"a start of a consumer older than this stream, past it": {stream: thisStream, otherStream: true, seq: 14, pastEnd: true},
					} {
						stays := lostPosition
						saved(what, &stays, first, first, first)
						leaves := lostPosition
						leaves.left = true
						saved(what+" that the session has left", &leaves, first, at(12), at(18))
					}
					unsaved := missingFinding{asked: asked, earlier: e.earlier, last: last, stream: board.stream, record: record(12)}
					judge(context+", no saved start, a record", unsaved, today)
				}
			}
		}
		for _, row := range []struct {
			earlier                   earlierCase
			unknown, lastThis, lastOn missingVerdict
		}{
			{none, today, today, first},
			{onThis, missingVerdict{0, true}, missingVerdict{0, true}, missingVerdict{0, true}},
			{onOther, first, first, first},
			{atNoTime, missingVerdict{0, true}, missingVerdict{0, true}, first},
		} {
			for i, want := range []missingVerdict{row.unknown, row.lastThis, row.lastOn} {
				f := missingFinding{earlier: row.earlier.earlier, last: lasts[i], stream: board.stream}
				judge(fmt.Sprintf("%s, no saved start, no record, %s, last on %q", board.name, row.earlier.name, lasts[i]), f, want)
				f.asked = 15
				judge(fmt.Sprintf("%s, no saved start, no record, the caller asks for 15, %s, last on %q", board.name, row.earlier.name, lasts[i]), f, today)
			}
		}
	}
	t.Logf("%d combinations of a saved start, a resume record, a caller's start, an earlier consumer and a stream were judged", played)
}
