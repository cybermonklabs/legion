package main

// Scratch only (INFRA-9487 proof of PR #17809), never for merge. It finds each input's edge through
// the real route by a search over text lengths, each probe in a fresh rig set up as the row sets it
// up, and compares the edge with the golden's payload count, the PR's model and main's model.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

type proofEdgeCase struct {
	name, row, input, path string
	dispatch, calibrates   bool
	golden, want           int
	prepare                func(t *testing.T, route transcriptRoute)
	fields                 func(in *transcriptInput, label string) map[string]any
	model                  func(t *testing.T, route transcriptRoute, in *transcriptInput, calibration map[string]any) int
	mainModel              func(t *testing.T, in *transcriptInput, calibration map[string]any) int
}

type proofProbe struct {
	n, status       int
	raw             string
	model, mainLen  int
	forwardDataLen  int
	modelMessageLen int
}

func (c proofEdgeCase) passed(status int) bool { return status == c.want }

// proofMainModel is main's (66fab84f) transcriptModel, copied so the probe can show main's sizing.
func proofMainModel(fields map[string]any, topic string) contracts.Envelope {
	body := listenerwire.MessageBody{Message: strings.Repeat("x", transcriptCalibration)}
	if source, ok := fields["source"].(string); ok {
		body.Source = source
	}
	if sender, ok := fields["source_session"].(string); ok {
		body.SourceSession = sender
	}
	item := contracts.MessageEnvelope(listenerMessage(body, contracts.ExpectsReplyUnset), topic, bus.PublishDedupePrefix+transcriptID(body.Message))
	if post, ok := fields["dispatch_post"].(listenerwire.DispatchPost); ok {
		item.SourceEventID = bus.DispatchPostEventID(post)
	}
	return item
}

func proofMainAdmission(t *testing.T, fields map[string]any, topic string) int {
	item := proofMainModel(fields, topic)
	overhead := storedBytes(natsgo.Header{natsgo.MsgIdHdr: {bus.StoredMsgID(item)}}, transcriptMarshal(t, item)) - transcriptCalibration
	return transcriptCap - overhead
}

func (c proofEdgeCase) probe(t *testing.T, n int, seq *int) proofProbe {
	t.Helper()
	*seq++
	at := *seq
	out := proofProbe{n: n}
	t.Run(fmt.Sprintf("probe_%d_bytes_%d", n, at), func(t *testing.T) {
		tr := newDeliveryTranscript(c.row)
		in := tr.input(0, c.input)
		route := newTranscriptRoute(t, in, c.path, c.dispatch)
		c.prepare(t, route)
		calibration := c.fields(in, fmt.Sprintf("the calibration %d", at))
		if stored := route.calibrate(t, calibration, c.dispatch); stored != c.calibrates {
			t.Fatalf("UNKNOWN: the calibration stored=%v, want %v: the rig differs from the row's", stored, c.calibrates)
		}
		out.model = c.model(t, route, in, calibration)
		out.mainLen = c.mainModel(t, in, calibration)
		if c.calibrates && !c.dispatch {
			forward := route.last(t, contracts.LegacyAgentSubject(transcriptHolder))
			item, _ := transcriptModel(calibration, contracts.RoleTopicPrefix+"corpus-route")
			out.forwardDataLen, out.modelMessageLen = len(forward.Data), len(transcriptMarshal(t, item))
		}
		input := c.fields(in, fmt.Sprintf("the input %d", at))
		input["message"] = strings.Repeat("x", n)
		answer := route.send(t, input, c.dispatch)
		out.status, out.raw = answer.status, strings.TrimSpace(answer.raw)
	})
	return out
}

func (c proofEdgeCase) run(t *testing.T) {
	seq := 0
	lo, hi := 6000, 9000
	if p := c.probe(t, lo, &seq); !c.passed(p.status) {
		t.Fatalf("UNKNOWN: the low bound %d was refused: %d %s", lo, p.status, p.raw)
	}
	if p := c.probe(t, hi, &seq); p.status != http.StatusRequestEntityTooLarge {
		t.Fatalf("UNKNOWN: the high bound %d was not refused 413: %d %s", hi, p.status, p.raw)
	}
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		p := c.probe(t, mid, &seq)
		switch {
		case c.passed(p.status):
			lo = mid
		case p.status == http.StatusRequestEntityTooLarge:
			hi = mid
		default:
			t.Fatalf("UNKNOWN: text %d got neither %d nor 413: %d %s", mid, c.want, p.status, p.raw)
		}
	}
	edge := lo
	var model, mainLen int
	for n := edge - 2; n <= edge+2; n++ {
		p := c.probe(t, n, &seq)
		model, mainLen = p.model, p.mainLen
		t.Logf("PROOF %s: text %d bytes: status %d: %s", c.name, n, p.status, p.raw)
		if p.forwardDataLen > 0 && n == edge {
			t.Logf("PROOF %s: the calibration's forwarded copy is %d bytes, the PR model's topic message %d bytes: %d more; relay frame header %d on the holder's subject, %d on the topic",
				c.name, p.forwardDataLen, p.modelMessageLen, p.forwardDataLen-p.modelMessageLen,
				bus.RelayFrameHeaderBytes(contracts.LegacyAgentSubject(transcriptHolder)), bus.RelayFrameHeaderBytes(contracts.RoleTopicPrefix+"corpus-route"))
		}
		switch {
		case n <= edge && !c.passed(p.status):
			t.Errorf("%s: text %d at or under the edge %d was refused: %d", c.name, n, edge, p.status)
		case n > edge && p.status != http.StatusRequestEntityTooLarge:
			t.Errorf("%s: text %d past the edge %d was not refused 413: %d", c.name, n, edge, p.status)
		}
	}
	t.Logf("PROOF %s: route edge %d (largest text taken past the size check, %d probes); PR model %d; golden %d; main's model %d",
		c.name, edge, seq, model, c.golden, mainLen)
	if model != edge {
		t.Errorf("%s: the PR's model computes %d, the route's edge is %d", c.name, model, edge)
	}
	if c.golden != 0 && c.golden != edge {
		t.Errorf("%s: the golden's payload at the max is %d, the route's edge is %d", c.name, c.golden, edge)
	}
	if mainLen <= edge {
		t.Errorf("%s: control: main's model computes %d, not past the edge %d, so this probe cannot tell the two models apart", c.name, mainLen, edge)
	}
}

func TestProofRow11ScratchEdges(t *testing.T) {
	const role11 = "corpus-route"
	topic11 := contracts.RoleTopicPrefix + role11
	const role12, target12 = "corpus-send-role", "ses_corpus_target"
	liveHolder11 := func(t *testing.T, route transcriptRoute) {
		route.holdDrain(t, role11)
		claimRole(t, route.rig.deps, transcriptHolder, role11)
	}
	publishFields := func(kind string) func(in *transcriptInput, label string) map[string]any {
		return func(in *transcriptInput, label string) map[string]any {
			fields, _ := transcriptPublishFields(in, kind, topic11, label)
			return fields
		}
	}
	cases := []proofEdgeCase{
		{
			name: "row 11 dispatch publish, live holder, the max", row: "11", input: "a copy of a dispatch with a live holder sender at the max",
			path: "/v1/messages/publish", dispatch: true, calibrates: true, golden: 7573, want: http.StatusOK,
			prepare: liveHolder11, fields: publishFields("dispatch"),
			model: func(t *testing.T, route transcriptRoute, in *transcriptInput, calibration map[string]any) int {
				size := transcriptSize{"the max", false, 0}
				return len(transcriptText(size, transcriptPublishOverhead(t, route, in, calibration, role11, "dispatch", true, true, size)))
			},
			mainModel: func(t *testing.T, in *transcriptInput, calibration map[string]any) int {
				return proofMainAdmission(t, calibration, topic11)
			},
		},
		{
			name: "row 11 session publish, live holder, the max with the path's bytes", row: "11", input: "a copy of a session with a live holder sender at the max with the path's bytes",
			path: "/v1/messages/publish", dispatch: false, calibrates: true, golden: 7220, want: http.StatusOK,
			prepare: liveHolder11, fields: publishFields("session"),
			model: func(t *testing.T, route transcriptRoute, in *transcriptInput, calibration map[string]any) int {
				size := transcriptSize{"the max with the path's bytes", true, 0}
				return len(transcriptText(size, transcriptPublishOverhead(t, route, in, calibration, role11, "session", true, true, size)))
			},
			mainModel: func(t *testing.T, in *transcriptInput, calibration map[string]any) int {
				item := proofMainModel(calibration, topic11)
				return transcriptCap - (len(transcriptMarshal(t, item)) + bus.RelayFrameHeaderBytes(topic11) - transcriptCalibration)
			},
		},
		{
			name: "row 12 dispatch role send, no holder, the max", row: "12", input: "a copy of a dispatch with no holder sender at the max",
			path: "/v1/messages/send", dispatch: true, calibrates: false, golden: 0, want: http.StatusNotFound,
			prepare: func(t *testing.T, route transcriptRoute) {
				route.holdDrain(t, role12)
				route.rig.live(t, target12, nil)
			},
			fields: func(in *transcriptInput, label string) map[string]any {
				return map[string]any{"target_session": target12, "source": "dispatch", "role": role12, "idempotency_key": transcriptUUID(in.id(label + " key"))}
			},
			model: func(t *testing.T, route transcriptRoute, in *transcriptInput, calibration map[string]any) int {
				return len(transcriptText(transcriptSize{"the max", false, 0}, transcriptAdmissionOverhead(t, calibration, contracts.LegacyAgentSubject(target12))))
			},
			mainModel: func(t *testing.T, in *transcriptInput, calibration map[string]any) int {
				return proofMainAdmission(t, calibration, contracts.LegacyAgentSubject(target12))
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, c.run)
	}
}
