package beside

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	gatewaySession = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	relayToken     = "relay-token"
)

type gateway struct {
	t testing.TB

	mu         sync.Mutex
	submits    []legionacp.SubmitParams
	seqs       map[string]int64
	logins     []string
	refuse     map[string]string
	quarantine map[string]int
	cut        map[string]bool
	stayDown   bool
	down       bool
	dropAnswer map[string]bool
	hold       map[string]bool
	stall      map[string]bool
	cutEvery   map[string]bool
	noPictures string
	empty      map[string]bool
	bare       map[string]int
	appends    int
}

func startGateway(t testing.TB) *gateway {
	return &gateway{
		t: t, seqs: map[string]int64{}, refuse: map[string]string{}, quarantine: map[string]int{}, cut: map[string]bool{},
		dropAnswer: map[string]bool{}, hold: map[string]bool{}, stall: map[string]bool{}, cutEvery: map[string]bool{}, empty: map[string]bool{}, bare: map[string]int{},
	}
}

func (g *gateway) dial(context.Context) (io.ReadWriteCloser, error) {
	g.mu.Lock()
	down := g.down
	g.mu.Unlock()
	if down {
		return nil, io.ErrClosedPipe
	}
	ours, theirs := net.Pipe()
	go g.serve(&hubClient{conn: theirs})
	return ours, nil
}

func (g *gateway) serve(c *hubClient) {
	defer func() { _ = c.conn.Close() }()
	lines := bufio.NewScanner(c.conn)
	lines.Buffer(nil, 16<<20)
	authed := false
	for lines.Scan() {
		var asked struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(lines.Bytes(), &asked) != nil {
			g.t.Errorf("the program sent a line that is no JSON: %s", lines.Text())
			return
		}
		switch asked.Method {
		case acp.AgentMethodInitialize:
			var init acp.InitializeRequest
			g.read(asked.Params, &init)
			if init.ClientCapabilities.Meta[legionacp.KeyExtensions] == nil {
				g.t.Errorf("the program's initialize does not opt in to Legion's extensions: %s", asked.Params)
			}
			c.reply(asked.ID, acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber}, nil)
		case acp.AgentMethodAuthenticate:
			var login acp.AuthenticateRequest
			g.read(asked.Params, &login)
			var token string
			_ = json.Unmarshal(login.Meta[legionacp.KeyToken], &token)
			g.mu.Lock()
			g.logins = append(g.logins, token)
			g.mu.Unlock()
			if login.MethodId != legionacp.AuthMethodToken || token != relayToken {
				c.reply(asked.ID, nil, acp.NewRequestError(-32000, "auth", legionacp.ErrorData{Code: legionacp.ErrAuthRequired}))
				continue
			}
			authed = true
			c.reply(asked.ID, acp.AuthenticateResponse{}, nil)
		case legionacp.MethodSubmit:
			if !authed {
				c.reply(asked.ID, nil, acp.NewRequestError(-32000, "auth", legionacp.ErrorData{Code: legionacp.ErrAuthRequired}))
				continue
			}
			var p legionacp.SubmitParams
			g.read(asked.Params, &p)
			result, refusal, cut := g.submit(p)
			switch {
			case cut:
				return
			case result == nil && refusal == nil:
				continue
			}
			c.reply(asked.ID, result, refusal)
		case acp.ProtocolMethodCancelRequest:
		default:
			g.t.Errorf("the program sent %s", asked.Method)
		}
	}
}

func (g *gateway) submit(p legionacp.SubmitParams) (*legionacp.SubmitResult, *acp.RequestError, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.submits = append(g.submits, p)
	if g.cut[p.DeliveryID] {
		delete(g.cut, p.DeliveryID)
		g.down = g.stayDown
		return nil, nil, true
	}
	if g.cutEvery[p.DeliveryID] {
		return nil, nil, true
	}
	if code := g.refuse[p.DeliveryID]; code != "" {
		return nil, acp.NewRequestError(-32600, code, legionacp.ErrorData{Code: code, SessionID: p.SessionID}), false
	}
	if code := g.bare[p.DeliveryID]; code != 0 {
		return nil, acp.NewRequestError(code, "bare", nil), false
	}
	if g.hold[p.DeliveryID] {
		delete(g.hold, p.DeliveryID)
		return nil, nil, false
	}
	if g.stall[p.DeliveryID] {
		return nil, nil, false
	}
	if g.noPictures != "" && slices.ContainsFunc(p.Prompt, func(b acp.ContentBlock) bool { return b.Image != nil }) {
		return nil, acp.NewRequestError(-32602, "Invalid params", legionacp.ErrorData{Code: g.noPictures, Detail: "the pictures do not fit"}), false
	}
	if g.empty[p.DeliveryID] {
		delete(g.empty, p.DeliveryID)
		return &legionacp.SubmitResult{}, nil, false
	}
	seq, dup := g.seqs[p.DeliveryID]
	if !dup {
		g.appends++
		seq = int64(len(g.seqs) + 1)
		g.seqs[p.DeliveryID] = seq
	}
	if g.dropAnswer[p.DeliveryID] {
		delete(g.dropAnswer, p.DeliveryID)
		return nil, nil, true
	}
	result := &legionacp.SubmitResult{Seq: seq, Dup: dup}
	if g.quarantine[p.DeliveryID] > 0 {
		g.quarantine[p.DeliveryID]--
		result.QuarantineReason = "build_exhausted"
	}
	return result, nil, false
}

func (g *gateway) read(raw json.RawMessage, into any) {
	g.t.Helper()
	if err := json.Unmarshal(raw, into); err != nil {
		g.t.Errorf("the program sent params that do not read: %v: %s", err, raw)
	}
}

func (g *gateway) delivered() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var ids []string
	for _, p := range g.submits {
		ids = append(ids, p.DeliveryID)
	}
	return ids
}

type outcomes struct {
	mu      sync.Mutex
	settled map[string]string
	order   []string
}

func (o *outcomes) record(id string) func(string) {
	return func(refused string) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.settled[id] = refused
		o.order = append(o.order, id)
	}
}

func (o *outcomes) get(id string) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	refused, ok := o.settled[id]
	return refused, ok
}

func waitFor(t *testing.T, there func() bool) {
	t.Helper()
	testwait.Until(t, "the gateway's answer", func() (struct{}, bool) { return struct{}{}, there() })
}

func runSubmitter(t *testing.T, g *gateway, token string) (*Submitter, *outcomes) {
	t.Helper()
	s := NewSubmitter(g.dial, token, gatewaySession, slog.New(slog.DiscardHandler))
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
	return s, &outcomes{settled: map[string]string{}}
}

func TestASubmitterPutsEachMessageInTheConversationOnce(t *testing.T) {
	g := startGateway(t)
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("a person answered")}, o.record("m1"))
	s.Put(Message{ID: "m2", Blocks: textBlocks("a quiet note"), Quiet: true}, o.record("m2"))
	waitFor(t, func() bool {
		_, one := o.get("m1")
		_, two := o.get("m2")
		return one && two
	})
	if got := o.order; !slices.Equal(got, []string{"m1", "m2"}) {
		t.Fatalf("settled %v, want m1 then m2", got)
	}
	for _, id := range []string{"m1", "m2"} {
		if refused, _ := o.get(id); refused != "" {
			t.Fatalf("%s was refused: %s", id, refused)
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.submits) != 2 {
		t.Fatalf("the gateway had %d submits, want 2", len(g.submits))
	}
	for i, want := range []struct {
		id   string
		wake bool
	}{{"m1", true}, {"m2", false}} {
		p := g.submits[i]
		if p.SessionID != gatewaySession || p.DeliveryID != want.id || p.Source != sourceEnvoy || p.Wake == nil || *p.Wake != want.wake {
			t.Fatalf("submit %d = %+v, want session %s, delivery %s, source envoy, wake %v", i, p, gatewaySession, want.id, want.wake)
		}
	}
}

func TestASubmitterThatTheGatewayDoesNotLogInSubmitsNothing(t *testing.T) {
	g := startGateway(t)
	s, o := runSubmitter(t, g, "another-token")
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	waitFor(t, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.logins) >= 2
	})
	if _, ok := o.get("m1"); ok {
		t.Fatal("a message was settled without a login")
	}
	if got := g.delivered(); len(got) != 0 {
		t.Fatalf("the gateway had submits %v without a login", got)
	}
}

func TestAFinalRefusalSettlesTheMessageWithItsCode(t *testing.T) {
	g := startGateway(t)
	g.refuse["m1"] = legionacp.ErrDeliveryTaken
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	s.Put(Message{ID: "m2", Blocks: textBlocks("next")}, o.record("m2"))
	waitFor(t, func() bool {
		_, ok := o.get("m2")
		return ok
	})
	if refused, _ := o.get("m1"); refused != legionacp.ErrDeliveryTaken {
		t.Fatalf("m1 settled with %q, want %q", refused, legionacp.ErrDeliveryTaken)
	}
}

func TestAForbiddenMessageWaitsAndGoesAgain(t *testing.T) {
	g := startGateway(t)
	g.refuse["m1"] = legionacp.ErrForbidden
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	s.Put(Message{ID: "m2", Blocks: textBlocks("next")}, o.record("m2"))
	waitFor(t, func() bool {
		_, ok := o.get("m2")
		return ok
	})
	if _, ok := o.get("m1"); ok {
		t.Fatal("a forbidden message was settled")
	}
	g.mu.Lock()
	delete(g.refuse, "m1")
	g.mu.Unlock()
	s.mu.Lock()
	s.open[0].after = time.Time{}
	s.change()
	s.mu.Unlock()
	waitFor(t, func() bool {
		refused, ok := o.get("m1")
		return ok && refused == ""
	})
}

func TestAMessageThatStallsTheGatewayHoldsUpNoOther(t *testing.T) {
	was := gatewayCallWait
	gatewayCallWait = 200 * time.Millisecond
	failing := failedWait
	failedWait = 0
	t.Cleanup(func() { gatewayCallWait, failedWait = was, failing })
	g := startGateway(t)
	g.stall["m1"] = true
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("first")}, o.record("m1"))
	s.Put(Message{ID: "m2", Blocks: textBlocks("second")}, o.record("m2"))
	waitFor(t, func() bool {
		_, ok := o.get("m2")
		return ok
	})
	if _, ok := o.get("m1"); ok {
		t.Fatal("the message that stalls the gateway was settled")
	}
}

func TestAMessageWhosePicturesTheGatewayRefusesGoesAsText(t *testing.T) {
	for _, code := range []string{legionacp.ErrInvalidParams, legionacp.ErrPromptTooLarge} {
		t.Run(code, func(t *testing.T) {
			g := startGateway(t)
			g.noPictures = code
			s, o := runSubmitter(t, g, relayToken)
			picture := acp.ImageBlock("aGVsbG8=", "image/png")
			s.Put(Message{ID: "m1", Blocks: append(textBlocks("look ![wide](dispatch://SMOKE-1/artifact/wide@v1)"), picture)}, o.record("m1"))
			waitFor(t, func() bool {
				_, ok := o.get("m1")
				return ok
			})
			if refused, _ := o.get("m1"); refused != "" {
				t.Fatalf("m1 was refused: %s", refused)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			last := g.submits[len(g.submits)-1]
			if len(g.submits) != 2 || last.DeliveryID != "m1" || len(last.Prompt) != 2 || last.Prompt[1].Text == nil || last.Prompt[0].Text.Text != "look ![wide](dispatch://SMOKE-1/artifact/wide@v1)" {
				t.Fatalf("the gateway had submits %+v, want m1 again with its words and a line for the picture", g.submits)
			}
		})
	}
}

func TestAMessageThatCutsEveryConnectionHoldsUpNoOther(t *testing.T) {
	failing := failedWait
	failedWait = time.Hour
	t.Cleanup(func() { failedWait = failing })
	g := startGateway(t)
	g.cutEvery["m1"] = true
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("first")}, o.record("m1"))
	s.Put(Message{ID: "m2", Blocks: textBlocks("second")}, o.record("m2"))
	waitFor(t, func() bool {
		_, ok := o.get("m2")
		return ok
	})
	if _, ok := o.get("m1"); ok {
		t.Fatal("the message that cuts every connection was settled")
	}
	time.Sleep(300 * time.Millisecond)
	if got := slices.DeleteFunc(g.delivered(), func(id string) bool { return id != "m1" }); len(got) != 2 {
		t.Fatalf("the gateway had m1 %d times, want 2: after its second lost connection it waits", len(got))
	}
}

func TestAMessageWhoseFirstSubmitLosesTheConnectionKeepsItsPlace(t *testing.T) {
	g := startGateway(t)
	g.cut["m1"] = true
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("first")}, o.record("m1"))
	s.Put(Message{ID: "m2", Blocks: textBlocks("second")}, o.record("m2"))
	waitFor(t, func() bool {
		_, ok1 := o.get("m1")
		_, ok2 := o.get("m2")
		return ok1 && ok2
	})
	if got := g.delivered(); !slices.Equal(got, []string{"m1", "m1", "m2"}) {
		t.Fatalf("the gateway had submits %v, want m1, m1, m2", got)
	}
}

func TestAMessageWithNoPicturesThatTheGatewayCallsInvalidIsFinal(t *testing.T) {
	g := startGateway(t)
	g.refuse["m1"] = legionacp.ErrInvalidParams
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	waitFor(t, func() bool {
		_, ok := o.get("m1")
		return ok
	})
	if refused, _ := o.get("m1"); refused != legionacp.ErrInvalidParams {
		t.Fatalf("m1 settled with %q, want %q", refused, legionacp.ErrInvalidParams)
	}
}

func TestAMessageToAConversationSetAsideIsNotSettledAndGoesAgain(t *testing.T) {
	g := startGateway(t)
	g.quarantine["m1"] = 1
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(g.delivered()) == 1 && len(s.open) == 1 && !s.open[0].sending && s.open[0].after.After(time.Now())
	})
	if _, ok := o.get("m1"); ok {
		t.Fatal("a message to a conversation set aside was settled")
	}
	s.mu.Lock()
	s.open[0].after = time.Time{}
	s.change()
	s.mu.Unlock()
	waitFor(t, func() bool {
		_, ok := o.get("m1")
		return ok
	})
	if got := g.delivered(); !slices.Equal(got, []string{"m1", "m1"}) {
		t.Fatalf("the gateway had submits %v, want m1 twice", got)
	}
}

func TestAMessageSetAsideHoldsUpNoOther(t *testing.T) {
	g := startGateway(t)
	g.quarantine["m1"] = 1
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("first")}, o.record("m1"))
	s.Put(Message{ID: "m2", Blocks: textBlocks("second")}, o.record("m2"))
	waitFor(t, func() bool {
		_, ok := o.get("m2")
		return ok
	})
	if _, ok := o.get("m1"); ok {
		t.Fatal("the message set aside was settled")
	}
}

func TestAnAnswerThatNamesNoInputSettlesNothing(t *testing.T) {
	g := startGateway(t)
	g.empty["m1"] = true
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	waitFor(t, func() bool { return len(g.delivered()) >= 1 })
	if _, ok := o.get("m1"); ok {
		t.Fatal("an answer with no seq settled the message")
	}
	waitFor(t, func() bool {
		_, ok := o.get("m1")
		return ok
	})
	if got := g.delivered(); !slices.Equal(got, []string{"m1", "m1"}) {
		t.Fatalf("the gateway had submits %v, want m1 twice", got)
	}
}

func TestAGatewayThatDoesNotAnswerIsLeftAndTheMessageGoesAgain(t *testing.T) {
	was := gatewayCallWait
	gatewayCallWait = 200 * time.Millisecond
	failing := failedWait
	failedWait = 300 * time.Millisecond
	t.Cleanup(func() { gatewayCallWait, failedWait = was, failing })
	g := startGateway(t)
	g.hold["m1"] = true
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	waitFor(t, func() bool {
		_, ok := o.get("m1")
		return ok
	})
	if refused, _ := o.get("m1"); refused != "" {
		t.Fatalf("m1 was refused: %s", refused)
	}
	if got := g.delivered(); !slices.Equal(got, []string{"m1", "m1"}) {
		t.Fatalf("the gateway had submits %v, want m1 twice", got)
	}
}

func TestAnAnswerLostAfterTheCommitAddsNothingWhenSentAgain(t *testing.T) {
	g := startGateway(t)
	g.dropAnswer["m1"] = true
	s, o := runSubmitter(t, g, relayToken)
	calls := 0
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, func(refused string) {
		calls++
		o.record("m1")(refused)
	})
	waitFor(t, func() bool {
		_, ok := o.get("m1")
		return ok
	})
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.appends != 1 || len(g.submits) != 2 || calls != 1 {
		t.Fatalf("appends %d, submits %d, settlements %d; want 1, 2, 1", g.appends, len(g.submits), calls)
	}
}

func TestTheEndOfTheConversationEndsTheRun(t *testing.T) {
	for _, code := range []string{legionacp.ErrSessionEnded, legionacp.ErrSessionNotFound} {
		t.Run(code, func(t *testing.T) {
			g := startGateway(t)
			g.refuse["m1"] = code
			s := NewSubmitter(g.dial, relayToken, gatewaySession, slog.New(slog.DiscardHandler))
			o := &outcomes{settled: map[string]string{}}
			s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			if err := s.Run(ctx); !errors.Is(err, ErrSessionEnded) {
				t.Fatalf("Run = %v, want ErrSessionEnded", err)
			}
			if refused, ok := o.get("m1"); ok {
				t.Fatalf("m1 settled with %q, want it kept for Envoy", refused)
			}
		})
	}
}

func TestAGatewayWithNoSubmitMethodKeepsTheMessage(t *testing.T) {
	g := startGateway(t)
	g.bare["m1"] = -32601
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.open) == 1 && !s.open[0].sending && s.open[0].after.After(time.Now())
	})
	if _, ok := o.get("m1"); ok || !slices.Contains(g.delivered(), "m1") {
		t.Fatal("a message was settled by a gateway with no submit method, or never reached it")
	}
	g.mu.Lock()
	delete(g.bare, "m1")
	g.mu.Unlock()
	s.mu.Lock()
	s.open[0].after = time.Time{}
	s.change()
	s.mu.Unlock()
	waitFor(t, func() bool {
		refused, ok := o.get("m1")
		return ok && refused == ""
	})
}

func TestALostConnectionSubmitsTheMessageAgainWithTheSameDeliveryID(t *testing.T) {
	g := startGateway(t)
	g.cut["m1"] = true
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	waitFor(t, func() bool {
		_, ok := o.get("m1")
		return ok
	})
	if refused, _ := o.get("m1"); refused != "" {
		t.Fatalf("m1 was refused: %s", refused)
	}
	if got := g.delivered(); !slices.Equal(got, []string{"m1", "m1"}) {
		t.Fatalf("the gateway had submits %v, want m1 twice", got)
	}
}

func TestAMessageWhoseAnswerWasLostIsNotTakenBack(t *testing.T) {
	g := startGateway(t)
	g.cut["m1"], g.stayDown = true, true
	s, o := runSubmitter(t, g, relayToken)
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	waitFor(t, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.down
	})
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.open) == 1 && !s.open[0].sending
	})
	if s.TakeBack("m1") {
		t.Fatal("a message that the gateway may have was taken back")
	}
	if _, ok := o.get("m1"); ok {
		t.Fatal("a message without the gateway's answer was settled")
	}
}

func TestAMessageThatIsNotSentCanBeTakenBack(t *testing.T) {
	s := NewSubmitter(func(context.Context) (io.ReadWriteCloser, error) { return nil, io.EOF }, relayToken, gatewaySession, slog.New(slog.DiscardHandler))
	o := &outcomes{settled: map[string]string{}}
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	if !s.TakeBack("m1") {
		t.Fatal("a message that never went to the gateway was not taken back")
	}
	if s.Forget("m1") != true {
		t.Fatal("forgetting a message that is gone failed")
	}
	if session, _ := s.Session(t.Context()); session != gatewaySession {
		t.Fatalf("Session = %q, want %q", session, gatewaySession)
	}
}

func TestAMessageOfTwoCallersIsNotWithdrawn(t *testing.T) {
	s := NewSubmitter(func(context.Context) (io.ReadWriteCloser, error) { return nil, io.EOF }, relayToken, gatewaySession, slog.New(slog.DiscardHandler))
	o := &outcomes{settled: map[string]string{}}
	s.Put(Message{ID: "m1", Blocks: textBlocks("hello")}, o.record("m1"))
	s.Put(Message{ID: "m2", Blocks: textBlocks("hello")}, o.record("m2"))
	s.Put(Message{ID: "m2", Blocks: textBlocks("hello")}, o.record("m2 again"))
	if !s.Withdraw("m1") {
		t.Fatal("a message of one caller that never went to the gateway was not withdrawn")
	}
	if s.Withdraw("m1") || s.Withdraw("m2") {
		t.Fatal("a message that is gone, or that two callers wait for, was withdrawn")
	}
}

func TestAHarnessProgramLeavesTheAgentsSocketAlone(t *testing.T) {
	path := testtmp.Socket(t, "agent")
	own, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = own.Close() })
	accepted := make(chan struct{}, 1)
	go func() {
		if c, err := own.Accept(); err == nil {
			_ = c.Close()
			accepted <- struct{}{}
		}
	}()
	err = Run(t.Context(), Settings{
		AgentSocket: path, Log: slog.New(slog.DiscardHandler),
		Harness: &HarnessSettings{Gateway: "127.0.0.1:1", Token: relayToken, Session: gatewaySession},
		Login: func(string) (http.RoundTripper, []bus.DialOption, error) {
			time.Sleep(500 * time.Millisecond)
			return nil, nil, errors.New("no login in this test")
		},
	})
	if err == nil || err.Error() != "no login in this test" {
		t.Fatalf("Run = %v, want the login's error", err)
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("the agent's socket does not answer: %v", err)
	}
	_ = c.Close()
	testwait.Receive(t, "the agent's own listener to take the call", accepted)
}
