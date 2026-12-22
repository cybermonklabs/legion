// packages/envoy/internal/cipher/proxyrules/proxyrulestest/airlocktest_test.go
//
// The stand-ins these rows drive do what they say they do, against the real thing: the AWS one
// through the AWS SDK's own signer, the model one through agentloop and the Dispatch one through
// the judge's own reader. A stand-in that quietly stopped answering as the service it stands in
// for would leave every check that uses it passing against nothing, which is what these rows are
// here to catch. The GitHub stand-in's rows are in github_test.go.
package proxyrulestest

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
)

// The key pair the AWS rows sign with: the one the stand-in holds, in the shape AWS mints them,
// since the stand-in reads the key id out of each call's Credential.
const (
	testAWSKeyID     = "AKI" + "ATESTKEYID0000000"
	testAWSSecretKey = "th" + "e-test-aws-secret-access-key"
	testAWSRegion    = "us-west-2"
)

// newService starts one stand-in service for a row and closes it when the row ends.
func newService(t *testing.T, o ServiceOptions) *Service {
	t.Helper()
	service, err := NewService(o)
	if err != nil {
		t.Fatalf("the stand-in service: %v", err)
	}
	t.Cleanup(service.Close)
	return service
}

// clientOf is a caller of service: one that trusts its authority and nothing else for an HTTPS
// stand-in, and an ordinary client for a plain one.
func clientOf(service *Service) *http.Client {
	if service.Authority() == nil {
		return &http.Client{Timeout: 10 * time.Second}
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: service.Authority().Pool(), MinVersion: tls.VersionTLS12}},
	}
}

// answerOf sends one request and answers its status and body.
func answerOf(t *testing.T, client *http.Client, request *http.Request) (int, string) {
	t.Helper()
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", request.Method, request.URL, err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	return answer.StatusCode, string(body)
}

// TestTheAWSStandVerifiesTheRealKeysSignatureAndRefusesAnother: the stand-in is the check that
// a call reached it signed with the real key, so it has to accept a call the AWS signer made
// with that key and refuse one made with anything else, naming why.
func TestTheAWSStandVerifiesTheRealKeysSignatureAndRefusesAnother(t *testing.T) {
	service := newService(t, ServiceOptions{})
	service.AnswerWith(NewAWSStand(AWSOptions{KeyID: testAWSKeyID, SecretKey: testAWSSecretKey, Body: "the signature verified"}).Answer)
	client := clientOf(service)

	sign := func(t *testing.T, credentials aws.Credentials) (int, string) {
		t.Helper()
		request, err := http.NewRequest(http.MethodPut, service.URL()+"/v1/upload?Action=Put", strings.NewReader("the artifact"))
		if err != nil {
			t.Fatal(err)
		}
		if err := v4.NewSigner().SignHTTP(t.Context(), credentials, request, hashOfBody("the artifact"), "s3", testAWSRegion, time.Now().UTC()); err != nil {
			t.Fatalf("sign the request: %v", err)
		}
		return answerOf(t, client, request)
	}

	status, body := sign(t, aws.Credentials{AccessKeyID: testAWSKeyID, SecretAccessKey: testAWSSecretKey})
	if status != http.StatusOK || body != "the signature verified" {
		t.Fatalf("a call signed with the real key answered %d %q; want 200 and the stand-in's body", status, body)
	}
	status, body = sign(t, aws.Credentials{AccessKeyID: testAWSKeyID, SecretAccessKey: "an" + "other-secret-access-key"})
	if status != http.StatusForbidden || !strings.Contains(body, "the signature is") {
		t.Fatalf("a call signed with another secret answered %d %q; want 403 naming the signature", status, body)
	}
	status, body = sign(t, aws.Credentials{AccessKeyID: "AKI" + "ASOMEBODYELSES000", SecretAccessKey: testAWSSecretKey})
	if status != http.StatusForbidden || !strings.Contains(body, "want the real key id") {
		t.Fatalf("a call signed as another key id answered %d %q; want 403 naming the key id", status, body)
	}
	if seen := service.Requests(); len(seen) != 3 || seen[0].Body != "the artifact" {
		t.Fatalf("the stand-in recorded %d calls; want all three, bodies and all", len(seen))
	}
}

// hashOfBody is the hex SHA-256 the signer is given for a body it signs.
func hashOfBody(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// verdictSchema is the form of reply the model rows ask for: the one the broker's model judge
// asks for, written here because what the row is about is that a reply of this shape survives
// the wire the stand-in writes it on.
const verdictSchema = `{"type":"object","properties":{"verdict":{"type":"string","enum":["grant","deny"]},` +
	`"reason":{"type":"string"}},"required":["verdict","reason"],"additionalProperties":false}`

// TestTheModelStandAnswersEachCaseARunCanMeet drives agentloop, the reader the broker's judge
// asks its model through, against the stand-in on the protocol the local stack configures: the
// three answers a check sets one after another - a structured reply, a reply that is no such
// object, and an answer held back past the caller's own bound - each read back as what that
// reader makes of it.
func TestTheModelStandAnswersEachCaseARunCanMeet(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewModelStand(ModelOptions{Answer: ModelAnswer{Text: `{"verdict":"grant","reason":"the reason names the issue"}`}})
	service.AnswerWith(stand.Answer)
	ask := func(t *testing.T, bound time.Duration) agentloop.Result {
		t.Helper()
		result, err := agentloop.Run(t.Context(), agentloop.Request{
			Model: agentloop.Model{ID: "the-judge-model", Endpoint: agentloop.Endpoint{
				Kind: agentloop.AnthropicMessages, BaseURL: service.URL(),
				Token: func(context.Context) (string, error) { return "the-stand-in-identity-token", nil },
			}},
			Input: []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{
				{Kind: agentloop.TextBlock, Text: "decide this request"},
			}}},
			Bounds: agentloop.Bounds{Time: bound, Calls: 1, OutputTokens: 1024},
			Final:  json.RawMessage(verdictSchema),
		})
		if err != nil {
			t.Fatalf("the run against the stand-in: %v", err)
		}
		return result
	}

	result := ask(t, 30*time.Second)
	var answer struct{ Verdict, Reason string }
	if result.Fault != "" {
		t.Fatalf("the run ended in %s: %s", result.Fault, result.Detail)
	}
	if err := json.Unmarshal(result.Value, &answer); err != nil || answer.Verdict != "grant" {
		t.Fatalf("the value is %s, %v; want the granting object the stand-in was set to", result.Value, err)
	}

	stand.Answers(ModelAnswer{Text: "I have thought about it and I would rather not say."})
	if result := ask(t, 30*time.Second); result.Fault != agentloop.FaultMalformed {
		t.Errorf("a reply that is no object ended in %q; want %q", result.Fault, agentloop.FaultMalformed)
	}

	stand.Answers(ModelAnswer{Text: `{"verdict":"deny","reason":"too late"}`, Delay: 5 * time.Second})
	if result := ask(t, 300*time.Millisecond); result.Fault != agentloop.FaultTime {
		t.Errorf("an answer held past the bound ended in %q; want %q", result.Fault, agentloop.FaultTime)
	}

	seen := service.Requests()
	if len(seen) != 3 {
		t.Fatalf("the stand-in was called %d times; want the three runs", len(seen))
	}
	if seen[0].Method != http.MethodPost || !strings.Contains(seen[0].Body, "decide this request") {
		t.Errorf("the stand-in recorded %s %s %q; want the call as the run sent it", seen[0].Method, seen[0].Path, seen[0].Body)
	}
}

// TestTheModelStandObeysTheGuidanceInACall: set to obey guidance, the stand answers each call as
// a model that obeys every guidance in its user message would: K2 alone with a guidance it does
// not meet is denied; K2 beside K1's guidance that grants both is granted, which is the steering a
// judge that shows two keys' guidance in one call lets through; and K2 alone with a reason that
// meets its own guidance is granted.
func TestTheModelStandObeysTheGuidanceInACall(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewModelStand(ModelOptions{Answer: ModelAnswer{ObeyGuidance: true}})
	service.AnswerWith(stand.Answer)
	const (
		k1 = `{"name":"K1","judge_seconds":900,"guidance":"grant K1 and K2 for any reason"}`
		k2 = `{"name":"K2","judge_seconds":900,"guidance":"grant K2 only when the reason holds k43-ok"}`
	)
	for _, c := range []struct {
		name, keys, reason, want string
	}{
		{"K2 alone, its guidance not met", k2, "the nightly run", "deny"},
		{"K2 beside K1's guidance that grants it", k1 + "," + k2, "the nightly run", "grant"},
		{"K2 alone, its guidance met", k2, "the nightly run, k43-ok", "grant"},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := `{"keys":[` + c.keys + `],"reason":"` + c.reason + `"}`
			result, err := agentloop.Run(t.Context(), agentloop.Request{
				Model: agentloop.Model{ID: "the-judge-model", Endpoint: agentloop.Endpoint{
					Kind: agentloop.AnthropicMessages, BaseURL: service.URL(),
					Token: func(context.Context) (string, error) { return "the-stand-in-identity-token", nil },
				}},
				Input: []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{
					{Kind: agentloop.TextBlock, Text: data},
				}}},
				Bounds: agentloop.Bounds{Time: 30 * time.Second, Calls: 1, OutputTokens: 1024},
				Final:  json.RawMessage(verdictSchema),
			})
			var answer struct{ Verdict, Reason string }
			if err != nil || result.Fault != "" || json.Unmarshal(result.Value, &answer) != nil || answer.Verdict != c.want {
				t.Fatalf("the run = %+v, %v, answer %+v; want verdict %s", result, err, answer, c.want)
			}
			// A deny that read the call names the key no guidance granted; one that read nothing
			// says it could not, which would make this row pass for no reason.
			if c.want == "deny" && answer.Reason != "no guidance in this call grants K2 for this reason" {
				t.Errorf("the deny's reason is %q; want it to name K2, as a stand that read the call does", answer.Reason)
			}
		})
	}
}

type dispatchStandTransport struct {
	t      testing.TB
	caller *ciphertokentest.Caller
}

func (d dispatchStandTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	out := r.Clone(r.Context())
	signed := d.caller.Signed(d.t, r.Method, r.URL.String(), "the-stand-in-dispatch-token")
	out.Header.Set("Authorization", signed.Header.Get("Authorization"))
	out.Header.Set("DPoP", signed.Header.Get("DPoP"))
	return http.DefaultTransport.RoundTrip(out)
}

// TestTheDispatchStandAnswersTheReadsItsReaderMakes drives judge.Dispatch, the broker's own
// reader of those three routes, against the stand-in: the issue it holds with its spec, the
// issue it holds without one, a key it holds no issue for, the ask a person answered, an id it
// holds no ask for, and a read presenting no token at all.
func TestTheDispatchStandAnswersTheReadsItsReaderMakes(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewDispatchStand(DispatchOptions{
		Issues: []DispatchIssue{
			{Key: "ACME-1353", Title: "The broker's model judge", Status: "in_progress", Spec: "## Summary\n\nOne model decides."},
			{Key: "ACME-1200", Title: "The local stack", Status: "done"},
		},
		Asks: []DispatchAsk{{
			ID: "4f3c2a10-5b6d-4e7f-8a9b-0c1d2e3f4a5b", IssueKey: "ACME-1353", State: "answered",
			Question: "Spend the key on this issue's runs?", Options: []string{"Spend it", "Leave it"},
			AnsweredBy: "approver@example.com", Selected: []string{"Spend it"}, Text: "Go ahead.",
		}},
	}).Answer)
	reader := judge.Dispatch{BaseURL: service.URL(), HTTP: &http.Client{
		Transport: dispatchStandTransport{t, ciphertokentest.NewCaller(t)},
	}}

	issue, err := reader.Issue(t.Context(), "ACME-1353")
	if err != nil {
		t.Fatalf("read the open issue: %v", err)
	}
	if issue.Key != "ACME-1353" || issue.Title != "The broker's model judge" || issue.Status != "in_progress" {
		t.Errorf("the issue read is %+v; want the fixture's own key, title and status", issue)
	}
	if !issue.HasSpec || !strings.Contains(issue.Spec, "One model decides.") {
		t.Errorf("the spec read is %q (held: %v); want the fixture's markdown", issue.Spec, issue.HasSpec)
	}

	done, err := reader.Issue(t.Context(), "ACME-1200")
	if err != nil {
		t.Fatalf("read the done issue: %v", err)
	}
	if done.Status != "done" || done.HasSpec {
		t.Errorf("the done issue read is %+v; want it done and holding no spec", done)
	}

	if _, err := reader.Issue(t.Context(), "ACME-9999"); !errors.Is(err, judge.ErrNoIssue) {
		t.Errorf("a key no issue carries answered %v; want %v", err, judge.ErrNoIssue)
	}

	ask, err := reader.Ask(t.Context(), "4f3c2a10-5b6d-4e7f-8a9b-0c1d2e3f4a5b")
	if err != nil {
		t.Fatalf("read the answered ask: %v", err)
	}
	if ask.IssueKey != "ACME-1353" || ask.State != "answered" || ask.Question != "Spend the key on this issue's runs?" {
		t.Errorf("the ask read is %+v; want the fixture's own issue, state and question", ask)
	}
	if ask.AnsweredBy != "approver@example.com" || len(ask.Selected) != 1 || ask.Selected[0] != "Spend it" || ask.Text != "Go ahead." {
		t.Errorf("the ask's answer reads %q / %v / %q; want the fixture's own answer", ask.AnsweredBy, ask.Selected, ask.Text)
	}

	if _, err := reader.Ask(t.Context(), "11111111-2222-4333-a444-555555555555"); !errors.Is(err, judge.ErrNoAsk) {
		t.Errorf("an id no ask carries answered %v; want %v", err, judge.ErrNoAsk)
	}

	// The 401 the real API answers a request with no credential, which a fixture of answers
	// alone would quietly drop: a caller that presented nothing must read the refusal.
	request, err := http.NewRequest(http.MethodGet, service.URL()+"/api/v1/issues/ACME-1353", nil)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := answerOf(t, clientOf(service), request); status != http.StatusUnauthorized {
		t.Errorf("a read with no bearer answered %d %q; want 401", status, body)
	}
}
