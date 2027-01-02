package oauth_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// If this test fails because it is brittle, delete it.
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
	unparsed.Set("person", "unverified@example.com")
	unparsed.Set("member_kind", "full")

	for _, row := range []struct {
		name         string
		form         url.Values
		says         string
		replyAddress string
	}{
		{"a trade the library cannot parse", unparsed, "subject_token_type", ""},
		{"a trade the exchange refuses on policy",
			exchangeForm(token, oauthwire.SubjectTokenTypeAccessToken, oauthwire.LegionDaemonSessionPrefix+project),
			oauthwire.LegionDaemonSessionPrefix, person},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, headers, body := postWithProof(t, server.URL+"/token", row.form, key)
			id := headers.Get(answer.Header)
			if status != http.StatusBadRequest || body["error"] != "invalid_request" {
				t.Fatalf("the trade = %d %v, want 400 invalid_request", status, body)
			}
			line := refusalLineOf(t, capture, id)
			if line["code"] != "invalid_request" {
				t.Errorf("the line's code = %v, want invalid_request", line["code"])
			}
			requireTradeRefusalWire(t, headers, body, id)
			if row.name == "a trade the library cannot parse" {
				requireTradeLogFields(t, line, map[string]any{
					"person": "none", "member_kind": "unknown", "reason": "invalid_request",
				})
			}
			hint, _ := line["hint"].(string)
			description, _ := body["error_description"].(string)
			replyHint := hint
			if row.replyAddress != "" {
				if !strings.Contains(hint, "[addr] named a session") {
					t.Errorf("the log hint = %q, want the address masked", hint)
				}
				replyHint = strings.Replace(hint, "[addr]", row.replyAddress, 1)
			}
			if hint == "" || !strings.HasSuffix(description, " "+replyHint) || !strings.Contains(hint, row.says) {
				t.Errorf("the log hint %q and error_description %q disagree, want the log hint to name %q and the error_description to end with %q", hint, description, row.says, replyHint)
			}
			raw, err := json.Marshal(line)
			logged := strings.ToLower(string(raw))
			if err != nil || strings.Contains(logged, person) || strings.Contains(logged, "unverified@example.com") {
				t.Fatalf("cannot confirm the refusal excludes the fixture addresses: %s (%v)", raw, err)
			}
		})
	}
}

//nolint:paralleltest // logtest.SetDefault captures the process-wide logger.
func TestTokenTradeLogsValidatedMembership(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	access := newFakeAccess()
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		f.provider.Token(w, r, oauth.TokenHooks{})
	})
	server := httptest.NewServer(answer.Middleware(mux, answer.NewAnswers(metrics.New())))
	t.Cleanup(server.Close)
	key := newKey(t)
	token := f.devBoxToken(t, key, person)
	form := exchangeForm(token, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox")
	form.Set("person", "unverified@example.com")
	form.Set("member_kind", "full")

	var refusedPersonID any
	t.Run("limited member refused", func(t *testing.T) {
		access.set(func(a *fakeAccess) { a.kinds[person] = projectaccess.MemberRestricted })
		status, headers, body := postWithProof(t, server.URL+"/token", form, key)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request",
			person+" is a restricted member, who sees only the projects that name them, and the trade asked for 0")
		id := headers.Get(answer.Header)
		requireTradeRefusalWire(t, headers, body, id)
		line := refusalLineOf(t, capture, id)
		refusedPersonID = line["person"]
		requireTradeLogFields(t, line, map[string]any{
			"level": slog.LevelWarn, "status": int64(400), "person": person, "member_kind": "limited", "reason": "invalid_request",
		})
	})
	t.Run("full member served", func(t *testing.T) {
		access.set(func(a *fakeAccess) { a.kinds[person] = projectaccess.MemberFull })
		status, headers, body := postWithProof(t, server.URL+"/token", form, key)
		if status != http.StatusOK || body["access_token"] == nil {
			t.Fatalf("the full member's trade = %d, access token present = %t", status, body["access_token"] != nil)
		}
		id := headers.Get(answer.Header)
		line := tradeLineOf(t, capture, "broker: answer served", id)
		if line["person"] != refusedPersonID {
			t.Errorf("the served and refused trades of the same person have different IDs %q and %q", line["person"], refusedPersonID)
		}
		requireTradeLogFields(t, line, map[string]any{
			"level": slog.LevelInfo, "status": int64(200), "person": person, "member_kind": "full", "correlation_id": "trade-correlation",
		})
	})
}

func requireTradeRefusalWire(t *testing.T, headers http.Header, body map[string]any, id string) {
	t.Helper()
	if len(id) != 32 || body["answer_id"] != id {
		t.Errorf("trade refusal carries answer IDs %q in the header and %v in the body, want the same 32-character ID", id, body["answer_id"])
	}
	if len(body) != 3 || body["error"] != "invalid_request" || body["error_description"] == nil {
		t.Errorf("trade refusal body = %v, want only invalid_request, its description, and its answer ID", body)
	}
	for name, value := range map[string]string{"Cache-Control": "no-store", "Pragma": "no-cache"} {
		if got := headers.Get(name); got != value {
			t.Errorf("trade refusal's %s = %q, want %q", name, got, value)
		}
	}
	if got := headers.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("trade refusal's Content-Type = %q, want JSON", got)
	}
	for _, name := range []string{"Person", "Member-Kind", "Reason", "X-Broker-Person", "X-Broker-Member-Kind", "X-Broker-Reason"} {
		if headers.Get(name) != "" {
			t.Errorf("trade refusal exposed attribution in header %s", name)
		}
	}
}

var logPersonIDPattern = regexp.MustCompile(`^p_[0-9a-f]{16}$`)

func requireTradeLogFields(t *testing.T, line, want map[string]any) {
	t.Helper()
	got := make(map[string]any, len(want))
	for field, value := range want {
		got[field] = line[field]
		if field == "person" && value != "none" {
			personID, _ := got[field].(string)
			if !logPersonIDPattern.MatchString(personID) {
				t.Errorf("trade log person = %q, want an opaque ID", personID)
			}
			continue
		}
		if got[field] != value {
			t.Errorf("trade log %s = %v, want %v", field, got[field], value)
		}
	}
	for _, address := range []string{person, "unverified@example.com"} {
		if strings.Contains(strings.ToLower(fmt.Sprint(line)), address) {
			t.Errorf("trade log contains a fixture address: %v", line)
		}
	}
	t.Logf("trade log fields: %v", got)
}

func postWithProof(t *testing.T, target string, form url.Values, key *ecdsa.PrivateKey) (int, http.Header, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", dpopProof(t, key, target))
	req.Header.Set("X-Correlation-Id", "trade-correlation")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	return resp.StatusCode, resp.Header, body
}

func refusalLineOf(t *testing.T, capture *logtest.Recorder, id string) map[string]any {
	t.Helper()
	return tradeLineOf(t, capture, answer.RefusalMessage, id)
}

func tradeLineOf(t *testing.T, capture *logtest.Recorder, message, id string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, record := range capture.Records() {
		if record.Message != message {
			continue
		}
		line := map[string]any{"level": record.Level}
		record.Attrs(func(a slog.Attr) bool { line[a.Key] = a.Value.Any(); return true })
		if line["answer_id"] == id {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the answer %s wrote %d log records under %q, want one", id, len(found), message)
	}
	return found[0]
}
