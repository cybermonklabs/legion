package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/redact"

	"golang.org/x/oauth2"
)

var _ redact.Printable = (*RefusedError)(nil)

type tradeID string

func TestARefusalPrintsItsSentenceAndNoneOfACallersWrapper(t *testing.T) {
	t.Parallel()
	const (
		base     = "http://127.0.0.1:1"
		id       = tradeID("trade-5d1e8b-demo-not-a-secret")
		identity = "the fixture identity 7f3a"
	)
	refused := newRefusedError(identity, 400, "invalid_request", refusalBody)
	sentence := refused.Error()
	if refused.PrintableText() != sentence || !strings.Contains(sentence, identity) || !strings.Contains(sentence, "400 invalid_request") || !strings.HasSuffix(sentence, ": "+refusalBody) || strings.ContainsAny(sentence, "\r\n") {
		t.Fatalf("the refusal reads %q and %q, want one line naming %q, the status and code, and ending with the broker's words", sentence, refused.PrintableText(), identity)
	}
	inCall := &url.Error{Op: "Post", URL: base + "/v1/oauth/token", Err: refused}
	for name, row := range map[string]struct {
		err  error
		want string
	}{
		"alone":                        {refused, sentence},
		"in the call":                  {inCall, `Post "` + base + `/v1/oauth/token": ` + sentence},
		"under a caller's id":          {fmt.Errorf("trade %s: %w", id, refused), sentence},
		"the call under a caller's id": {fmt.Errorf("trade %s: %w", id, inCall), `Post "` + base + `/v1/oauth/token": ` + sentence},
	} {
		t.Run(name, func(t *testing.T) {
			printed := redact.Error(row.err, base)
			if printed.Error() != row.want {
				t.Errorf("redact.Error = %q, want %q", printed, row.want)
			}
			if cause := redact.Cause(row.err, base).Error(); cause != sentence {
				t.Errorf("redact.Cause = %q, want %q", cause, sentence)
			}
			if strings.Contains(printed.Error(), string(id)) {
				t.Errorf("redact.Error = %q, which holds the caller's id", printed)
			}
			var reached *RefusedError
			if !errors.As(printed, &reached) || reached != refused {
				t.Errorf("errors.As(%q) does not reach the refusal", printed)
			}
		})
	}
}

func TestARefusalWhoseDescriptionHoldsALineBreakForgesNoLine(t *testing.T) {
	t.Parallel()
	const base = "http://127.0.0.1:1"
	for _, description := range []string{
		"no entry lists this account\nagent-secrets: FORGED from the broker",
		"no entry lists this account\r\nagent-secrets: FORGED",
		"no entry lists this account\x1b[2Kagent-secrets: FORGED",
	} {
		const identity = "the fixture identity 7f3a"
		refused := newRefusedError(identity, 400, "invalid_grant", description)
		unknown := newRefusedError(identity, 400, "invalid_grant", "a description no broker sends")
		withheld := redact.Description(description)
		if withheld == description || strings.Contains(withheld, "FORGED") {
			t.Fatalf("redact.Description(%q) = %q; want the description withheld", description, withheld)
		}
		for what, render := range map[string]func(*RefusedError) string{
			"redact.Error": func(e *RefusedError) string { return redact.Error(e, base).Error() },
			"redact.Cause": func(e *RefusedError) string { return redact.Cause(e, base).Error() },
			"redact.Error in a call": func(e *RefusedError) string {
				return redact.Error(&url.Error{Op: "Post", URL: base + "/v1/oauth/token", Err: e}, base).Error()
			},
			"redact.Cause of a call": func(e *RefusedError) string {
				return redact.Cause(&url.Error{Op: "Post", URL: base + "/v1/oauth/token", Err: e}, base).Error()
			},
		} {
			got, plain := render(refused), render(unknown)
			if strings.ContainsAny(got, "\r\n\x1b") || strings.Contains(got, "FORGED") {
				t.Errorf("%s of a description %q = %q, which holds a control character or the description's words", what, description, got)
			}
			if got != plain || !strings.Contains(got, identity) || !strings.Contains(got, "400 invalid_grant") {
				t.Errorf("%s of a description %q = %q; want it printed as a description no broker sends is, %q, naming the identity, status and code", what, description, got, plain)
			}
		}
	}
}

const refusalBody = "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The subject token was refused: exchange: the request names no session and the entry fixes none: system:serviceaccount:legion:worker is listed with no session of its own, so the request names one."

func TestARefusalCarriesTheBrokersWordsThroughTheRedaction(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return 400, map[string]any{"error": "invalid_request", "error_description": refusalBody}
	})
	err := refusalClient(t, broker).Run(context.Background(), func(context.Context, *Token) error {
		t.Error("the loop handed its caller a token the broker refused to mint")
		return nil
	})
	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("Run = %v, want the broker's refusal", err)
	}
	printed := redact.Error(err, broker.URL()).Error()
	if !strings.Contains(printed, refusalBody) || !strings.Contains(printed, "invalid_request") {
		t.Errorf("the redacted refusal is %q, want the broker's own words and its OAuth code in it", printed)
	}
}

func TestARefusalBesideABrokerURLThatCarriesACredentialNamesTheStatus(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return 403, map[string]any{"error": "access_denied", "error_description": refusalBody}
	})
	err := refusalClient(t, broker).Run(context.Background(), func(context.Context, *Token) error {
		t.Error("the loop handed its caller a token the broker refused to mint")
		return nil
	})
	const carriesACredential = "https://" + "machine:hunter2pw@secrets.example"
	printed := redact.Error(err, carriesACredential).Error()
	statusAlone := redact.Error(&oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusForbidden}}, "").Error()
	if !strings.Contains(statusAlone, "403") || strings.Contains(statusAlone, "access_denied") {
		t.Fatalf("the class of a bare 403 from the broker is %q; want the status alone", statusAlone)
	}
	if printed != statusAlone {
		t.Errorf("the redacted refusal is %q, want %q, the status alone: no text of a URL this one may not print", printed, statusAlone)
	}
	if strings.Contains(printed, "hunter2pw") || strings.Contains(printed, "projected.service.account.token") {
		t.Errorf("the redacted refusal is %q, which carries a credential", printed)
	}
}
