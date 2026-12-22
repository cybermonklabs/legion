package oauth_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// TestARefusedTradesLineNamesItsHint: the library answers invalid_request both to a trade it
// cannot parse and to one the exchange refuses on policy, so the refusal line's code cannot tell
// the two apart. Each line names its refusal's hint, the sentence the caller's error_description
// ends with.
//
// The named revert: drop the hint note from Provider.writeError, and neither line names a hint.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestARefusedTradesLineNamesItsHint(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := newExchangeFixture(t, func(*oauth.Config) {})
	server := httptest.NewServer(answer.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.provider.Token(w, r, oauth.TokenHooks{})
	}), answer.NewAnswers(metrics.New())))
	t.Cleanup(server.Close)
	key := newKey(t)
	token := f.devBoxToken(t, key, person)
	unparsed := exchangeForm(token, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox")
	unparsed.Del("subject_token_type")

	driven := 0
	for _, row := range []struct {
		name string
		form url.Values
		// says is a word the hint holds.
		says string
	}{
		{"a trade the library cannot parse", unparsed, "subject_token_type"},
		{"a trade the exchange refuses on policy",
			exchangeForm(token, oauthwire.SubjectTokenTypeAccessToken, oauthwire.LegionDaemonSessionPrefix+project),
			oauthwire.LegionDaemonSessionPrefix},
	} {
		t.Run(row.name, func(t *testing.T) {
			driven++
			status, id, body := postWithProof(t, server.URL+"/token", row.form, key)
			if status != http.StatusBadRequest || body["error"] != "invalid_request" {
				t.Fatalf("the trade = %d %v, want 400 invalid_request", status, body)
			}
			line := refusalLineOf(t, capture, id)
			if line["code"] != "invalid_request" {
				t.Errorf("the line's code = %v, want invalid_request", line["code"])
			}
			hint, _ := line["hint"].(string)
			description, _ := body["error_description"].(string)
			if hint == "" || !strings.HasSuffix(description, " "+hint) || !strings.Contains(hint, row.says) {
				t.Fatalf("the line's hint = %q, want the sentence the error_description %q ends with, naming %s", hint, description, row.says)
			}
		})
	}
	if driven != 2 {
		t.Fatalf("the table drove %d trades, want 2", driven)
	}
}

// postWithProof posts form to target with a DPoP proof of key for it, and answers the status, the
// answer id and the decoded JSON body.
func postWithProof(t *testing.T, target string, form url.Values, key *ecdsa.PrivateKey) (int, string, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", dpopProof(t, key, target))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	return resp.StatusCode, resp.Header.Get(answer.Header), body
}

// refusalLineOf is the one refusal line capture holds for the answer id, each attribute by its key.
func refusalLineOf(t *testing.T, capture *logtest.Recorder, id string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, record := range capture.Records() {
		if record.Message != answer.RefusalMessage {
			continue
		}
		line := map[string]any{}
		record.Attrs(func(a slog.Attr) bool { line[a.Key] = a.Value.Any(); return true })
		if line["answer_id"] == id {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the answer %s wrote %d refusal lines, want 1: %v", id, len(found), found)
	}
	return found[0]
}
