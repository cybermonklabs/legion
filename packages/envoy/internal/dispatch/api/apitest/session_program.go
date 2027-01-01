package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/relaywire"
)

// OpenRequest is an open unsubscribe request as Dispatch names it to the program, in a message or
// in its answer.
type OpenRequest struct {
	EventID string   `json:"event_id"`
	Topics  []string `json:"topics"`
}

// SessionProgramSaved is what a program keeps from one of its starts to the next: its list of
// follows, the requests it carried out, and the reports that Dispatch has not taken.
type SessionProgramSaved struct {
	Follows    []string
	CarriedOut []string
	Owed       []string
}

// SessionProgram is an agent's own program: a client of the listener and of Dispatch's two routes
// for a session's unsubscribe requests. Each method is one step of the program, and the test orders
// them.
type SessionProgram struct {
	Session         string
	Listener        string
	Dispatch        string
	NATS            *natsgo.Conn
	Credential      func(*http.Request)
	ProvesNoSession bool
	PredatesTheRule bool
	HoldsReports    bool
	Saved           SessionProgramSaved

	epoch    string
	messages *listenertest.StandIn
}

// NameItsSession gives the program the shared agent token, which proves no session.
func (p *SessionProgram) NameItsSession(token string) {
	p.ProvesNoSession = true
	p.Credential = func(request *http.Request) { request.Header.Set("Authorization", "Bearer "+token) }
}

// Start asks Dispatch for the session's open requests and carries them out, and only then registers
// the saved list. A question that Dispatch does not answer delays nothing.
func (p *SessionProgram) Start(t testing.TB) {
	t.Helper()
	p.Leave()
	if !p.PredatesTheRule {
		if requests, answered := p.Ask(t); answered {
			p.CarryOut(t, requests...)
		}
	}
	p.register(t)
}

// Leave ends the program with no word to the listener, as a crash does.
func (p *SessionProgram) Leave() {
	if p.messages != nil {
		p.messages.Close()
		p.messages = nil
	}
}

// Stop is a clean stop: the program leaves and takes its registration back.
func (p *SessionProgram) Stop(t testing.TB) {
	t.Helper()
	p.Leave()
	p.listener(t, http.MethodDelete, "/v1/sessions/"+url.PathEscape(p.Session), nil)
}

// Follow adds topic to the saved list and registers the list.
func (p *SessionProgram) Follow(t testing.TB, topic string) {
	t.Helper()
	p.Saved.Follows = append(p.Saved.Follows, topic)
	p.register(t)
}

// Follows says whether the saved list holds topic.
func (p *SessionProgram) Follows(topic string) bool { return slices.Contains(p.Saved.Follows, topic) }

// RecordHolds says whether the listener's record of the session holds topic.
func (p *SessionProgram) RecordHolds(t testing.TB, topic string) bool {
	t.Helper()
	answer := send(t, http.MethodGet, p.Listener+"/v1/interests/"+url.PathEscape(p.Session), nil, nil)
	if answer.Status == http.StatusNotFound {
		return false
	}
	var record listenerwire.InterestRow
	answer.decode(t, http.StatusOK, &record)
	return slices.Contains(record.Topics, topic)
}

// Ask is one question: every page of Dispatch's answer, and whether Dispatch answered.
func (p *SessionProgram) Ask(t testing.TB) ([]OpenRequest, bool) {
	t.Helper()
	var requests []OpenRequest
	for {
		answer := p.AskPage(t, len(requests))
		if answer.Status != http.StatusOK {
			return nil, false
		}
		var page struct {
			Items []OpenRequest `json:"items"`
			Total int           `json:"total"`
		}
		answer.decode(t, http.StatusOK, &page)
		requests = append(requests, page.Items...)
		if len(page.Items) == 0 || len(requests) >= page.Total {
			return requests, true
		}
	}
}

// AskPage asks for the page of open requests that starts at offset.
func (p *SessionProgram) AskPage(t testing.TB, offset int) UnsubscribeAnswer {
	t.Helper()
	return send(t, http.MethodGet, fmt.Sprintf("%s?offset=%d", p.requestsURL(), offset), p.Credential, nil)
}

// CarryOut ends the follows that each request names, once for one request, and then reports it. A
// request that Dispatch still names after the program carried it out is reported again.
func (p *SessionProgram) CarryOut(t testing.TB, requests ...OpenRequest) {
	t.Helper()
	for _, request := range requests {
		if !p.carriedOut(request) {
			p.drop(request.Topics)
			p.listener(t, http.MethodPost, "/v1/interests/unsubscribe",
				listenerwire.UnsubscribeRequest{SessionID: p.Session, Topics: request.Topics})
			p.Saved.CarriedOut = append(p.Saved.CarriedOut, request.EventID)
		}
		if !slices.Contains(p.Saved.Owed, request.EventID) {
			p.Saved.Owed = append(p.Saved.Owed, request.EventID)
		}
	}
	if !p.HoldsReports {
		p.SendReports(t)
	}
}

// SendReports sends each report owed, and keeps one that Dispatch neither took nor answered with a
// request it does not know.
func (p *SessionProgram) SendReports(t testing.TB) {
	t.Helper()
	p.HoldsReports = false
	p.Saved.Owed = slices.DeleteFunc(p.Saved.Owed, func(eventID string) bool {
		answer := p.Report(t, eventID)
		taken := answer.Status == http.StatusNoContent
		if !taken {
			t.Logf("%s's report of %s: %s", p.Session, eventID, answer)
		}
		return taken || answer.Status == http.StatusNotFound && answer.Code() == "UNSUBSCRIBE_REQUEST_NOT_FOUND"
	})
}

// Report sends one report of the request eventID.
func (p *SessionProgram) Report(t testing.TB, eventID string) UnsubscribeAnswer {
	t.Helper()
	var body any
	if p.ProvesNoSession {
		body = map[string]any{"actor": map[string]string{"kind": "session", "id": p.Session}}
	}
	return send(t, http.MethodPut, p.requestsURL()+"/"+eventID+"/report", p.Credential, body)
}

// SessionProgramMessage is one message of the session's own durable consumer: the envelope, and the
// subject that the stream holds it on.
type SessionProgramMessage struct {
	Subject  string
	Envelope contracts.Envelope
}

// Take takes the program's next message.
func (p *SessionProgram) Take(t testing.TB) SessionProgramMessage {
	t.Helper()
	frame := p.messages.Next(t).Msg
	message := SessionProgramMessage{Subject: frame.Header.Get(relaywire.HeaderSubject)}
	if err := json.Unmarshal(frame.Data, &message.Envelope); err != nil {
		t.Fatalf("decode %s's message on %s: %v: %s", p.Session, message.Subject, err, frame.Data)
	}
	return message
}

// TakeRequest takes messages until one on the session's own agent subject asks it to end a follow,
// acts on it and returns it. A request that the program carried out before changes nothing.
func (p *SessionProgram) TakeRequest(t testing.TB) OpenRequest {
	t.Helper()
	for {
		message := p.Take(t)
		request, asks := p.unsubscribe(message)
		switch {
		case message.Subject != contracts.LegacyAgentSubject(p.Session) || !asks:
			continue
		case p.PredatesTheRule:
			p.drop(request.Topics)
		case !p.carriedOut(request):
			p.CarryOut(t, request)
		}
		return request
	}
}

// TakesRequest is TakeRequest, and fails t unless the message is the request eventID.
func (p *SessionProgram) TakesRequest(t testing.TB, eventID string) {
	t.Helper()
	if taken := p.TakeRequest(t); taken.EventID != eventID {
		t.Fatalf("the message that reached %s is %s, want the request %s", p.Session, taken.EventID, eventID)
	}
}

func (p *SessionProgram) unsubscribe(message SessionProgramMessage) (OpenRequest, bool) {
	var event struct {
		Type    string `json:"type"`
		Payload struct {
			SessionID string   `json:"session_id"`
			Topics    []string `json:"topics"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(message.Envelope.Payload), &event) != nil {
		return OpenRequest{}, false
	}
	return OpenRequest{EventID: message.Envelope.EventID, Topics: event.Payload.Topics},
		event.Type == "subscription.removed" && event.Payload.SessionID == p.Session
}

func (p *SessionProgram) carriedOut(request OpenRequest) bool {
	return slices.Contains(p.Saved.CarriedOut, request.EventID)
}

func (p *SessionProgram) drop(topics []string) {
	p.Saved.Follows = slices.DeleteFunc(p.Saved.Follows, func(topic string) bool { return slices.Contains(topics, topic) })
}

func (p *SessionProgram) register(t testing.TB) {
	t.Helper()
	if p.messages == nil {
		p.messages, p.epoch = listenertest.StartStandIn(t, p.NATS, p.Session, listenertest.Done), id.New()
	}
	const path = "/v1/interests/subscribe"
	registration := listenerwire.SubscribeRequest{
		SessionID: p.Session, Dir: "/", Title: p.Session, Topics: slices.Concat([]string{}, p.Saved.Follows),
		Capabilities: []string{}, Plugin: "session-program", Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: p.epoch},
	}
	tries := 0
	answer := testwait.Until(t, "the message bus to answer the registration of "+p.Session, func() (UnsubscribeAnswer, bool) {
		answer := send(t, http.MethodPost, p.Listener+path, nil, registration)
		t.Logf("REGISTRATION %d of %s: %d", tries+1, p.Session, answer.Status)
		if tries++; tries == 1 {
			answer = UnsubscribeAnswer{Status: http.StatusServiceUnavailable, Body: []byte(`{"code":"bus_unanswered"}`)}
		}
		return answer, answer.Status != http.StatusServiceUnavailable || answer.Code() != listenerwire.CodeBusUnanswered
	})
	p.requireOK(t, http.MethodPost, path, answer)
}

func (p *SessionProgram) requestsURL() string {
	return p.Dispatch + "/api/v2/agents/" + p.Session + "/unsubscribe-requests"
}

func (p *SessionProgram) listener(t testing.TB, method, path string, body any) {
	t.Helper()
	p.requireOK(t, method, path, send(t, method, p.Listener+path, nil, body))
}

func (p *SessionProgram) requireOK(t testing.TB, method, path string, answer UnsubscribeAnswer) {
	t.Helper()
	if answer.Status != http.StatusOK {
		t.Fatalf("the listener answered %s %s of %s with %s", method, path, p.Session, answer)
	}
}

// UnsubscribeAnswer is what a server answered a request with.
type UnsubscribeAnswer struct {
	Status int
	Body   []byte
}

// Code is the code of a refusal, "" where the answer names none.
func (a UnsubscribeAnswer) Code() string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(a.Body, &refusal)
	return refusal.Code
}

func (a UnsubscribeAnswer) String() string {
	return fmt.Sprintf("%d %s", a.Status, strings.TrimSpace(string(a.Body)))
}

func (a UnsubscribeAnswer) decode(t testing.TB, status int, into any) {
	t.Helper()
	if a.Status != status {
		t.Fatalf("the answer is %s, want %d", a, status)
	}
	if err := json.Unmarshal(a.Body, into); err != nil {
		t.Fatalf("decode the answer %s: %v", a, err)
	}
}

var unsubscribeClient = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}

func send(t testing.TB, method, address string, credential func(*http.Request), body any) UnsubscribeAnswer {
	t.Helper()
	answer, err := trySend(t, method, address, credential, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, address, err)
	}
	return answer
}

func trySend(t testing.TB, method, address string, credential func(*http.Request), body any) (UnsubscribeAnswer, error) {
	t.Helper()
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			return UnsubscribeAnswer{}, err
		}
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, address, bytes.NewReader(encoded))
	if err != nil {
		return UnsubscribeAnswer{}, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if credential != nil {
		credential(request)
	}
	response, err := unsubscribeClient.Do(request)
	if err != nil {
		return UnsubscribeAnswer{}, err
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	return UnsubscribeAnswer{Status: response.StatusCode, Body: read}, err
}
