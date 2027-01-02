package agentloop

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var systemOnePrice = Price{Input: 3, Output: 15}

func newDecideFixture(t *testing.T, s *standIn) DecideRequest {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	writeToken(t, path, "the-decision-token")
	return DecideRequest{
		Model: Model{
			Endpoint: Endpoint{Kind: SystemOne, BaseURL: s.server.URL, Token: fileToken(path)},
			ID:       "systemone-standin", Price: systemOnePrice,
		},
		State:     json.RawMessage(`{"note":"The note says plum."}`),
		Questions: decideQuestions(),
		Bounds:    Bounds{Time: runnerTime(t)},
		base:      fixtureBase(t),
	}
}

func decideQuestions() map[string]Question {
	return map[string]Question{
		"answered":  {Type: "noul", Instructions: "The note answers the question."},
		"fruit":     {Type: "choice", Instructions: "Which fruit does the note name?", Criteria: json.RawMessage(`{"plum":"the note names a plum","pear":"the note names a pear"}`)},
		"clarity":   {Type: "score", Instructions: "How clear is the note?", Criteria: json.RawMessage(`["unreadable","muddled","clear"]`)},
		"signature": {Type: "box", Instructions: "Where is the signature?"},
	}
}

const decideAnswer = `{
  "model": "systemone-standin",
  "answers": {
    "answered": {"type":"noul","noul":0.92},
    "fruit": {"type":"choice","choice":"plum","confidence":0.81,"probabilities":{"plum":0.81,"pear":0.19}},
    "clarity": {"type":"score","score":2.4,"confidence":0.7,"legend":{"0":"unreadable","1":"muddled","2":"clear"},"probabilities":{"0":0.05,"1":0.5,"2":0.45}},
    "signature": {"type":"box","box":{"top":0.1,"bottom":0.42,"left":0.05,"right":0.6},"confidence":0.64}
  },
  "usage": {"input_tokens": 400, "output_tokens": 60}
}`

func TestDecideSendsTheQuestionsAndReadsEveryAnswerShape(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, reply{body: []byte(decideAnswer)})
	req := newDecideFixture(t, s)
	result, err := Decide(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" {
		t.Fatalf("result %+v, want no fault: %s", result, result.Detail)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d requests, want 1", len(got))
	}
	if got[0].path != "/v1/systemone" {
		t.Errorf("the decision went to %s, want /v1/systemone", got[0].path)
	}
	if auth := got[0].header.Get("Authorization"); auth != "Bearer the-decision-token" {
		t.Errorf("Authorization %q, want the request's token as a bearer token", auth)
	}
	body := got[0].decoded(t)
	if body["model"] != req.Model.ID {
		t.Errorf("the body names the model %v, want %s", body["model"], req.Model.ID)
	}
	var state, questions any
	if err := json.Unmarshal(req.State, &state); err != nil {
		t.Fatal(err)
	}
	asJSON(t, decideQuestions(), &questions)
	if !reflect.DeepEqual(body["state"], state) {
		t.Errorf("the body's state is %v, want the request's %v", body["state"], state)
	}
	if !reflect.DeepEqual(body["questions"], questions) {
		t.Errorf("the body's questions are %v, want the request's %v", body["questions"], questions)
	}

	want := map[string]Decision{
		"answered": {Type: "noul", Noul: 0.92},
		"fruit":    {Type: "choice", Choice: "plum", Confidence: 0.81, Probabilities: map[string]float64{"plum": 0.81, "pear": 0.19}},
		"clarity": {
			Type: "score", Score: json.RawMessage("2.4"), Confidence: 0.7,
			Legend:        json.RawMessage(`{"0":"unreadable","1":"muddled","2":"clear"}`),
			Probabilities: map[string]float64{"0": 0.05, "1": 0.5, "2": 0.45},
		},
		"signature": {Type: "box", Box: json.RawMessage(`{"top":0.1,"bottom":0.42,"left":0.05,"right":0.6}`), Confidence: 0.64},
	}
	if len(result.Answers) != len(want) {
		t.Fatalf("%d answers, want %d: %+v", len(result.Answers), len(want), result.Answers)
	}
	for name, want := range want {
		got := result.Answers[name]
		if got.Type != want.Type || got.Choice != want.Choice || got.Noul != want.Noul ||
			got.Confidence != want.Confidence || !reflect.DeepEqual(got.Probabilities, want.Probabilities) {
			t.Errorf("the %s answer is %+v, want %+v", name, got, want)
		}
		for _, raw := range []struct {
			field     string
			got, want json.RawMessage
		}{{"score", got.Score, want.Score}, {"legend", got.Legend, want.Legend}, {"box", got.Box, want.Box}} {
			if (len(raw.want) == 0) != (len(raw.got) == 0) || (len(raw.want) > 0 && !sameJSON(t, raw.got, raw.want)) {
				t.Errorf("the %s answer's %s is %s, want %s", name, raw.field, raw.got, raw.want)
			}
		}
	}

	wantCost := (400*systemOnePrice.Input + 60*systemOnePrice.Output) / 1e6
	if u := result.Usage; u.Input != 400 || u.Output != 60 || !u.Metered || math.Abs(u.CostUSD-wantCost) > 1e-12 {
		t.Errorf("usage %+v, want the response's counts priced at $%.10f", u, wantCost)
	}
}

func TestDecideKeepsOnlyTheProbabilitiesOfTheOptionsAChoiceOffered(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, reply{body: []byte(`{"model":"systemone-standin","answers":{` +
		`"fruit":{"type":"choice","choice":"plum","confidence":0.7,"probabilities":{"plum":0.7,"pear":0.2,"block:-1":0.1}},` +
		`"clarity":{"type":"score","score":2,"confidence":0.6,"probabilities":{"0":0.1,"1":0.3,"2":0.6}}},` +
		`"usage":{"input_tokens":400,"output_tokens":60}}`)})
	result, err := Decide(context.Background(), newDecideFixture(t, s))
	if err != nil || result.Fault != "" {
		t.Fatalf("result %+v, %v; want the answers: %s", result, err, result.Detail)
	}
	if got, want := result.Answers["fruit"].Probabilities, map[string]float64{"plum": 0.7, "pear": 0.2}; !reflect.DeepEqual(got, want) {
		t.Errorf("the fruit answer holds the probabilities %v, want %v: an option the question did not offer is dropped", got, want)
	}
	if got, want := result.Answers["clarity"].Probabilities, map[string]float64{"0": 0.1, "1": 0.3, "2": 0.6}; !reflect.DeepEqual(got, want) {
		t.Errorf("the clarity answer holds the probabilities %v, want %v: a score keeps its own", got, want)
	}
}

func TestDecideRefusesAChoiceWhoseProbabilitiesNameNoOptionItOffered(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, reply{body: []byte(`{"model":"systemone-standin","answers":{` +
		`"answered":{"type":"noul","noul":0.92},` +
		`"fruit":{"type":"choice","choice":"plum","confidence":1,"probabilities":{"block:-1":1}}},` +
		`"usage":{"input_tokens":400,"output_tokens":60}}`)})
	result, err := Decide(context.Background(), newDecideFixture(t, s))
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != FaultMalformed || result.Answers != nil || !strings.Contains(result.Detail, "fruit") {
		t.Errorf("result %+v, want %s naming fruit and no answers", result, FaultMalformed)
	}
	if result.Usage.Input != 400 || result.Usage.Output != 60 {
		t.Errorf("usage %+v, want the tokens the refused answer spent", result.Usage)
	}
}

func asJSON(t *testing.T, v any, into any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatal(err)
	}
}

func TestDecideReportsAProviderErrorAfterOneRetry(t *testing.T) {
	t.Parallel()
	failed := reply{
		status: http.StatusInternalServerError, headers: map[string]string{"Retry-After": "0"},
		body: []byte(`{"error":"the decider is overloaded"}`),
	}

	twice := newStandIn(t, failed, failed, reply{body: []byte(decideAnswer)})
	result, err := Decide(context.Background(), newDecideFixture(t, twice))
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != FaultProviderError || len(result.Answers) != 0 {
		t.Errorf("after two 500s: result %+v, want %q and no answers: %s", result, FaultProviderError, result.Detail)
	}
	if n := len(twice.attempts()); n != 2 {
		t.Errorf("two 500s took %d requests, want 2: one retry only", n)
	}

	retried := newStandIn(t, failed, reply{body: []byte(decideAnswer)})
	result, err = Decide(context.Background(), newDecideFixture(t, retried))
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || len(result.Answers) != 4 {
		t.Errorf("after a 500 then an answer: result %+v, want the four answers: %s", result, result.Detail)
	}
	if n := len(retried.attempts()); n != 2 {
		t.Errorf("a 500 then an answer took %d requests, want 2", n)
	}
}

func TestDecideRefusesARequestItCannotRun(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	for _, c := range []struct {
		name   string
		change func(*DecideRequest)
	}{
		{name: "no time bound", change: func(r *DecideRequest) { r.Bounds.Time = 0 }},
		{name: "a protocol that answers no decision", change: func(r *DecideRequest) { r.Model.Endpoint.Kind = AnthropicMessages }},
		{name: "an endpoint that reads no token", change: func(r *DecideRequest) { r.Model.Endpoint.Token = nil }},
		{name: "no model", change: func(r *DecideRequest) { r.Model.ID = "" }},
		{name: "no question", change: func(r *DecideRequest) { r.Questions = nil }},
		{name: "a question with no type", change: func(r *DecideRequest) { r.Questions["fruit"] = Question{Instructions: "Which fruit?"} }},
		{name: "a choice of more options than one choice takes", change: func(r *DecideRequest) {
			options := map[string]string{}
			for n := range MaxChoices + 1 {
				options[fmt.Sprintf("fruit-%03d", n)] = fmt.Sprintf("the note names fruit %d", n)
			}
			raw, _ := json.Marshal(options)
			r.Questions["fruit"] = Question{Type: "choice", Instructions: "Which fruit does the note name?", Criteria: raw}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := newDecideFixture(t, s)
			c.change(&req)
			result, err := Decide(context.Background(), req)
			if err == nil {
				t.Fatalf("the decision was made, with result %+v", result)
			}
			if !reflect.DeepEqual(result, DecideResult{}) {
				t.Errorf("the result is %+v, want nothing", result)
			}
		})
	}
	if n := len(s.requests()); n != 0 {
		t.Errorf("%d requests were made, want none", n)
	}
}

func TestDecideReportsAMalformedBody(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		body string
	}{
		{name: "no JSON at all", body: "<html>the gateway ate it</html>"},
		{name: "no answers and no usage", body: `{"model":"systemone-standin"}`},
		{name: "answers but no usage", body: `{"model":"systemone-standin","answers":{"answered":{"type":"noul","noul":0.5}}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, reply{body: []byte(c.body)})
			result, err := Decide(context.Background(), newDecideFixture(t, s))
			if err != nil {
				t.Fatal(err)
			}
			if result.Fault != FaultMalformed || len(result.Answers) != 0 {
				t.Errorf("result %+v, want %q and no answers: %s", result, FaultMalformed, result.Detail)
			}
		})
	}
}

func TestDecideRefusesAnAnswerPastTheCap(t *testing.T) {
	t.Parallel()
	padded := func(padding int) []byte {
		answer := map[string]any{
			"model":   "systemone-standin",
			"answers": map[string]any{"answered": map[string]any{"type": "noul", "noul": 0.5}},
			"usage":   map[string]any{"input_tokens": 1, "output_tokens": 1},
			"padding": strings.Repeat("a", padding),
		}
		body, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}

	oversized := newStandIn(t, reply{body: padded(answerLimit)})
	result, err := Decide(context.Background(), newDecideFixture(t, oversized))
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != FaultMalformed || len(result.Answers) != 0 {
		t.Errorf("result %+v, want %q and no answers: %s", result, FaultMalformed, result.Detail)
	}
	if want := fmt.Sprintf("%d MiB", answerLimit>>20); !strings.Contains(result.Detail, want) {
		t.Errorf("the detail is %q, want the cap, %s, named in it", result.Detail, want)
	}

	within := newStandIn(t, reply{body: padded(1024)})
	result, err = Decide(context.Background(), newDecideFixture(t, within))
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || len(result.Answers) != 1 {
		t.Errorf("the answer within the cap: %+v, want the one answer it holds: %s", result, result.Detail)
	}

	page := []byte("<html><body>" + strings.Repeat("a", answerLimit) + "</body></html>")
	failing := make([]reply, 2)
	for i := range failing {
		failing[i] = reply{status: http.StatusBadGateway, body: page, headers: map[string]string{"Retry-After": "0"}}
	}
	result, err = Decide(context.Background(), newDecideFixture(t, newStandIn(t, failing...)))
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != FaultProviderError || !strings.Contains(result.Detail, "502") {
		t.Errorf("the oversized error page: %+v, want %q naming the status: %s", result, FaultProviderError, result.Detail)
	}
}

type openingListener struct {
	net.Listener
	opening time.Duration
}

func (l openingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &openingConn{Conn: conn, opening: l.opening}, nil
}

type openingConn struct {
	net.Conn
	opening time.Duration
	opened  sync.Once
}

func (c *openingConn) Read(p []byte) (int, error) {
	c.opened.Do(func() { time.Sleep(c.opening) })
	return c.Conn.Read(p)
}

type heardRequest struct {
	method, bearer string
	body           int64
}

func TestWarmOpensTheConnectionTheFirstDecisionUsesAndSendsNothing(t *testing.T) { //nolint:paralleltest // a stand-in server that closes beside it closes every idle connection of the shared transport
	slowToOpen := func(heard *[]heardRequest, mu *sync.Mutex) string {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			read, _ := io.Copy(io.Discard, r.Body)
			mu.Lock()
			*heard = append(*heard, heardRequest{method: r.Method, bearer: r.Header.Get("Authorization"), body: read})
			mu.Unlock()
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			_, _ = io.WriteString(w, decideAnswer)
		}))
		server.Listener = openingListener{Listener: server.Listener, opening: 1500 * time.Millisecond}
		server.Start()
		t.Cleanup(server.Close)
		return server.URL
	}
	endpoint := func(url string) Endpoint {
		return Endpoint{Kind: SystemOne, BaseURL: url, Token: func(context.Context) (string, error) { return "the-decision-token", nil }}
	}
	decide := func(url string) DecideResult {
		t.Helper()
		result, err := Decide(t.Context(), DecideRequest{
			Model: Model{Endpoint: endpoint(url), ID: "systemone-standin", Price: systemOnePrice},
			State: json.RawMessage(`{"note":"The note says plum."}`), Questions: decideQuestions(), Bounds: Bounds{Time: time.Second},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	var mu sync.Mutex
	var coldHeard, warmHeard []heardRequest
	if cold := decide(slowToOpen(&coldHeard, &mu)); cold.Fault != FaultTime {
		t.Fatalf("control: the first decision over a connection that opens in 1.5 s is %+v, want %s", cold, FaultTime)
	}
	warm := slowToOpen(&warmHeard, &mu)
	if err := Warm(t.Context(), endpoint(warm)); err != nil {
		t.Fatalf("the warm-up: %v", err)
	}
	if got := decide(warm); got.Fault != "" || got.Answers["fruit"].Choice != "plum" {
		t.Fatalf("the first decision after the warm-up is %+v, want its answers: %s", got, got.Detail)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []heardRequest{{method: http.MethodHead}, {method: http.MethodPost, bearer: "Bearer the-decision-token"}}
	if len(warmHeard) != 2 || warmHeard[0] != want[0] || warmHeard[1].method != want[1].method || warmHeard[1].bearer != want[1].bearer || warmHeard[1].body == 0 {
		t.Fatalf("the stand-in heard %+v, want a HEAD with no token and no body, then the one decision", warmHeard)
	}
}
