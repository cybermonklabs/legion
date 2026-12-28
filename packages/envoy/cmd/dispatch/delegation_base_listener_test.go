//go:build basebuild

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const delegationBaseListenerBearer = "base-delegation-listener-test-token"

type delegationBaseListener struct {
	*cmdtest.Process
	url    string
	client *http.Client
}

func startDelegationBaseListener(t *testing.T, binary, natsURL, brokerURL, accountFile string) *delegationBaseListener {
	t.Helper()
	bustest.ProvisionURL(t, natsURL, 1)
	held := cmdtest.HoldPort(t)
	home := t.TempDir()
	cmd := exec.Command(binary)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"TMPDIR=" + os.Getenv("TMPDIR"),
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=base-delegation-proof",
		"NATS_URLS=" + natsURL,
		"ENVOY_API_TOKEN=" + delegationBaseListenerBearer,
		"ENVOY_AGENT_SECRETS_URL=" + brokerURL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + accountFile,
		"ENVOY_PUBLIC_URL=" + delegationBaseListenerOrigin,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	return &delegationBaseListener{
		Process: cmdtest.Start(t, "base listener", cmd),
		url:     "http://127.0.0.1:" + strconv.Itoa(held.Port),
		client:  &http.Client{Transport: transport},
	}
}

func delegationBaseHeaders(t *testing.T, caller *ciphertokentest.Caller, method, canonicalURL, token string) http.Header {
	t.Helper()
	signed := caller.Signed(t, method, canonicalURL, token)
	return http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
}

func (p *delegationBaseListener) call(t *testing.T, method, path, body string, headers http.Header) httpAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if headers != nil {
		request.Header = headers.Clone()
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := p.client.Do(request)
	if err != nil {
		t.Fatalf("base listener %s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: data}
}

func (p *delegationBaseListener) waitHealthy(t *testing.T) {
	t.Helper()
	p.WaitForOutput(t, `"msg":"envoy-listener listening"`)
	var listening bool
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		var record struct {
			Message string `json:"msg"`
			Address string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Message == "envoy-listener listening" {
			listening = "http://"+record.Address == p.url
		}
	}
	if !listening {
		t.Fatal("base listener did not log the inherited socket's own address")
	}
	testwait.Until(t, "the base listener to report healthy, not merely serve HTTP", func() (string, bool) {
		select {
		case <-p.Exited:
			t.Fatalf("base listener exited during start-up: %s", p.Output.String())
		default:
		}
		answer := p.call(t, http.MethodGet, "/healthz", "", nil)
		var health struct {
			Status string `json:"status"`
		}
		err := json.Unmarshal(answer.body, &health)
		return answer.String(), err == nil && answer.status == http.StatusOK && health.Status == "healthy"
	})
}

func (p *delegationBaseListener) refusedShape(path string) bool {
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		var record struct {
			Message string `json:"msg"`
			Reason  string `json:"reason"`
			Path    string `json:"path"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Message == "listener: broker token rejected" && record.Reason == "not_a_session" && record.Path == path {
			return true
		}
	}
	return false
}

type delegationBaseFrame struct {
	Envelope contracts.Envelope
	Sequence uint64
	Error    error
}

type delegationBaseReceiver struct {
	js      natsgo.JetStreamContext
	session string
	frames  chan delegationBaseFrame
}

func newDelegationBaseReceiver(t *testing.T, natsURL, session string) *delegationBaseReceiver {
	t.Helper()
	conn := testnats.Connect(t, natsURL)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	receiver := &delegationBaseReceiver{js: js, session: session, frames: make(chan delegationBaseFrame, 16)}
	_, err = conn.Subscribe(bus.DeliverSubject(session), func(msg *natsgo.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			if err := msg.Respond([]byte("done")); err != nil {
				t.Errorf("answer the base listener's connection probe: %v", err)
			}
			return
		}
		var frame delegationBaseFrame
		frame.Error = json.Unmarshal(msg.Data, &frame.Envelope)
		if frame.Error == nil {
			frame.Sequence, frame.Error = strconv.ParseUint(msg.Header.Get("Envoy-Stream-Seq"), 10, 64)
		}
		if frame.Error == nil {
			frame.Error = msg.Respond([]byte("done"))
		}
		select {
		case receiver.frames <- frame:
		default:
			t.Error("base listener delivered more frames than this one-send proof can hold")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return receiver
}

type delegationBaseConsumerState struct {
	DeliveredConsumer uint64 `json:"delivered_consumer"`
	DeliveredStream   uint64 `json:"delivered_stream"`
	AckConsumer       uint64 `json:"ack_consumer"`
	AckStream         uint64 `json:"ack_stream"`
	AckPending        int    `json:"ack_pending"`
	Redelivered       int    `json:"redelivered"`
	Pending           uint64 `json:"pending"`
}

type delegationBaseNATSState struct {
	LastSequence uint64                                 `json:"last_sequence"`
	Messages     uint64                                 `json:"messages"`
	Consumers    int                                    `json:"consumers"`
	Recipient    map[string]delegationBaseConsumerState `json:"recipient"`
}

func (r *delegationBaseReceiver) state(t *testing.T) delegationBaseNATSState {
	t.Helper()
	option := natsgo.Context(testwait.Context(t))
	info, err := r.js.StreamInfo(bus.Stream, option)
	if err != nil {
		t.Fatal(err)
	}
	state := delegationBaseNATSState{LastSequence: info.State.LastSeq, Messages: info.State.Msgs, Consumers: info.State.Consumers, Recipient: map[string]delegationBaseConsumerState{}}
	for consumer := range r.js.ConsumersInfo(bus.Stream, option) {
		if consumer.Config.FilterSubject == contracts.LegacyAgentSubject(r.session) || slices.Contains(consumer.Config.FilterSubjects, contracts.LegacyAgentSubject(r.session)) {
			state.Recipient[consumer.Name] = delegationBaseConsumerState{
				DeliveredConsumer: consumer.Delivered.Consumer, DeliveredStream: consumer.Delivered.Stream,
				AckConsumer: consumer.AckFloor.Consumer, AckStream: consumer.AckFloor.Stream,
				AckPending: consumer.NumAckPending, Redelivered: consumer.NumRedelivered, Pending: consumer.NumPending,
			}
		}
	}
	if len(state.Recipient) != 1 {
		t.Fatalf("base listener's recipient has %d matching consumers, want one: %+v", len(state.Recipient), state)
	}
	return state
}

func (r *delegationBaseReceiver) requireControl(t *testing.T, answer httpAnswer, recipient, message string) {
	t.Helper()
	var sent struct {
		contracts.Envelope
		Recipient string `json:"recipient"`
	}
	if err := json.Unmarshal(answer.body, &sent); err != nil || answer.status != http.StatusOK || sent.Recipient != recipient || sent.EventID == "" || sent.SourceSession != "legion-daemon:ACME" || sent.PayloadSummary != message {
		t.Fatalf("ordinary daemon's base listener direct send = %s (%v), want 200 with the daemon's envelope to the recipient", answer, err)
	}
	frame := testwait.Receive(t, "the ordinary daemon's direct-send envelope through the base listener's consumer relay", r.frames)
	if frame.Error != nil || frame.Sequence == 0 || frame.Envelope.EventID != sent.EventID || frame.Envelope.SourceSession != sent.SourceSession || frame.Envelope.PayloadSummary != message {
		t.Fatalf("base listener's actual recipient frame = %+v, want the accepted ordinary daemon envelope", frame)
	}
	testwait.Until(t, "the recipient consumer to acknowledge the ordinary daemon control before taking its no-effect snapshot", func() (delegationBaseNATSState, bool) {
		state := r.state(t)
		for _, consumer := range state.Recipient {
			return state, consumer.AckStream >= frame.Sequence && consumer.AckPending == 0 && consumer.Pending == 0
		}
		return state, false
	})
	r.requireNoFrame(t)
}

func (r *delegationBaseReceiver) requireNoFrame(t *testing.T) {
	t.Helper()
	select {
	case frame := <-r.frames:
		t.Errorf("base listener delivered an unexpected extra frame: %+v", frame)
	default:
	}
}
