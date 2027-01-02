package dispatchsettings

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type bunClientText struct {
	Name  string   `json:"name"`
	Error string   `json:"error"`
	Log   []string `json:"log"`
}

type bunProjectsText struct {
	Value string   `json:"value"`
	Got   []string `json:"got"`
	Error string   `json:"error"`
}

type bunClientTexts struct {
	Clients  []bunClientText   `json:"clients"`
	Projects []bunProjectsText `json:"projects"`
}

func loadBunClientTexts(t *testing.T) bunClientTexts {
	t.Helper()
	raw, err := os.ReadFile("testdata/broker_client_texts.json")
	if err != nil {
		t.Fatal(err)
	}
	var texts bunClientTexts
	if err := json.Unmarshal(raw, &texts); err != nil {
		t.Fatal(err)
	}
	return texts
}

func jsErrorText(err error) string {
	if err == nil {
		return ""
	}
	name := "Error"
	var named interface{ jsName() string }
	if errors.As(err, &named) {
		name = named.jsName()
	}
	return name + ": " + err.Error()
}

const fakeSubjectType = "urn:envoy:params:oauth:token-type:kubernetes-service-account"

type fakeSubject struct {
	hang bool
	err  error
}

func (f fakeSubject) read(ctx context.Context) (subjectToken, error) {
	if f.hang {
		<-ctx.Done()
		return subjectToken{}, ctxAbort(ctx)
	}
	if f.err != nil {
		return subjectToken{}, f.err
	}
	return subjectToken{token: "subject-0001", tokenType: fakeSubjectType}, nil
}

func (f fakeSubject) describe() string { return "the fake subject" }

type lockedSubject struct{ fakeSubject }

func (lockedSubject) spend(context.Context, time.Duration, func(subjectToken) error) error {
	return newLockHeldError("the device login's lock", nil)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(request *http.Request) (*http.Response, error) { return r(request) }

func jsonAnswer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

const (
	pendingAnswer = `{"error":"invalid_grant","error_description":"pod_session_not_registered: No registration says this pod may write under the session name 's-1'. A pod writes under a session name its deployment registered for it."}`
	endedAnswer   = `{"error":"invalid_grant","error_description":"The machine login has ended."}`
	grantedAnswer = `{"access_token":"access-0001","token_type":"DPoP","expires_in":3600}`
)

func answering(answers ...*http.Response) roundTrip {
	var mu sync.Mutex
	at := 0
	return func(request *http.Request) (*http.Response, error) {
		if request.Body != nil {
			_, _ = io.ReadAll(request.Body)
		}
		mu.Lock()
		defer mu.Unlock()
		answer := answers[min(at, len(answers)-1)]
		at++
		return answer, nil
	}
}

type blockedBody struct{ ctx context.Context }

func (b *blockedBody) Read(p []byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *blockedBody) Close() error { return nil }

func withBrokerTransport(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	saved := brokerHTTP
	brokerHTTP = &http.Client{Transport: transport, CheckRedirect: saved.CheckRedirect}
	t.Cleanup(func() { brokerHTTP = saved })
}

type clientCase struct {
	subject   subjectSource
	actor     subjectSource
	attemptMs int64
	transport http.RoundTripper
	drive     func(*brokerTokenClient) error
}

func tokenOf(ctx context.Context, waitForReady bool) func(*brokerTokenClient) error {
	return func(client *brokerTokenClient) error {
		_, err := client.token(ctx, waitForReady)
		return err
	}
}

func TestBrokerTokenClientTextsEqualBun(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	background := context.Background()
	cases := map[string]clientCase{
		"identity-abort":   {subject: fakeSubject{hang: true}, drive: tokenOf(canceled, false)},
		"identity-timeout": {subject: fakeSubject{hang: true}, attemptMs: 50, drive: tokenOf(background, false)},
		"unsent-timeout": {attemptMs: 50, drive: tokenOf(background, false), transport: roundTrip(func(request *http.Request) (*http.Response, error) {
			<-request.Context().Done()
			return nil, request.Context().Err()
		})},
		"sent-timeout": {attemptMs: 50, drive: tokenOf(background, false), transport: roundTrip(func(request *http.Request) (*http.Response, error) {
			_, _ = io.ReadAll(request.Body)
			<-request.Context().Done()
			return nil, request.Context().Err()
		})},
		"answered-timeout": {attemptMs: 50, drive: tokenOf(background, false), transport: roundTrip(func(request *http.Request) (*http.Response, error) {
			_, _ = io.ReadAll(request.Body)
			body := io.MultiReader(strings.NewReader(`{"access`), &blockedBody{ctx: request.Context()})
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(body)}, nil
		})},
		"lock-held":            {subject: lockedSubject{}, drive: tokenOf(background, false)},
		"actor-failed":         {actor: fakeSubject{err: errors.New("no metadata server")}, transport: answering(jsonAnswer(200, grantedAnswer)), drive: tokenOf(background, false)},
		"pending-then-granted": {transport: answering(jsonAnswer(400, pendingAnswer), jsonAnswer(200, grantedAnswer)), drive: tokenOf(background, true)},
		"pending-then-ended":   {transport: answering(jsonAnswer(400, pendingAnswer), jsonAnswer(400, endedAnswer)), drive: tokenOf(background, true)},
		"closed": {drive: func(client *brokerTokenClient) error {
			client.close()
			_, err := client.token(background, false)
			return err
		}},
	}
	for _, bun := range loadBunClientTexts(t).Clients {
		t.Run(bun.Name, func(t *testing.T) {
			c, ok := cases[bun.Name]
			if !ok {
				t.Fatalf("no Go case for %s", bun.Name)
			}
			if c.transport != nil {
				withBrokerTransport(t, c.transport)
			}
			subject := c.subject
			if subject == nil {
				subject = fakeSubject{}
			}
			var mu sync.Mutex
			var log []string
			client, err := newBrokerTokenClient(tokenClientOptions{
				brokerURL: "http://broker.invalid",
				key:       newDPoPKey(),
				subject:   subject,
				actor:     c.actor,
				session:   "s-1",
				random:    func() float64 { return 0 },
				log: func(line string) {
					mu.Lock()
					defer mu.Unlock()
					log = append(log, line)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if c.attemptMs > 0 {
				client.attemptMs = c.attemptMs
			}
			got := jsErrorText(c.drive(client))
			client.close()
			if got != bun.Error {
				t.Errorf("error:\nGo:  %s\nBun: %s", got, bun.Error)
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.Join(log, "\n") != strings.Join(bun.Log, "\n") {
				t.Errorf("log:\nGo:  %q\nBun: %q", log, bun.Log)
			}
		})
	}
}

func TestTradeProjectsEqualsBun(t *testing.T) {
	for _, bun := range loadBunClientTexts(t).Projects {
		got, err := tradeProjects(testEnv(map[string]string{projectsVar: bun.Value}))
		if text := jsErrorText(err); text != bun.Error {
			t.Errorf("tradeProjects(%q) error:\nGo:  %s\nBun: %s", bun.Value, text, bun.Error)
		}
		if bun.Error == "" && strings.Join(got, " ") != strings.Join(bun.Got, " ") {
			t.Errorf("tradeProjects(%q) = %q, Bun %q", bun.Value, got, bun.Got)
		}
	}
}
