package judge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// Broker is what a run asks of cipherd, the one writer of every decision: the requests the judge
// holds now, one of them read again before the model, and the one verdict each run posts. cipherd
// commits the verdict in the decision's own transaction and answers what became of the request.
type Broker interface {
	// Held answers one page of the requests the judge holds now (GET /v1/judge/held), those past
	// the record id after, "" for the first page.
	Held(ctx context.Context, after string) (wire.JudgeHeldResponse, error)
	// Record answers one held request with its facts read now (GET /v1/judge/held?record=), and
	// ErrNotHolding once the judge holds it no longer.
	Record(ctx context.Context, recordID string) (wire.JudgeHeldRecord, error)
	// Verdict posts one run's verdict (POST /v1/judge/verdicts) and answers what cipherd made of
	// it, or the refusal its 409 names: ErrScopeChanged, ErrVerdictIssueMismatch or ErrNotHolding.
	Verdict(ctx context.Context, v wire.JudgeVerdict) (wire.JudgeVerdictResponse, error)
}

// The refusals of the judge's routes a run acts on, each the answer code of the same name
// (wire.CodeScopeChanged, wire.CodeVerdictIssueMismatch, wire.CodeJudgeNotHolding).
var (
	// ErrScopeChanged is a grant or a refusal cipherd did not take, the record's scope or the
	// committed policy revision having moved since the judge read them: the request went to its
	// person in the verdict's own transaction.
	ErrScopeChanged = errors.New("cipherd answered " + wire.CodeScopeChanged)
	// ErrVerdictIssueMismatch is a grant cipherd did not take, a key's reason naming another issue
	// than the request's signed reason: the request went to its person.
	ErrVerdictIssueMismatch = errors.New("cipherd answered " + wire.CodeVerdictIssueMismatch)
	// ErrNotHolding is a record the judge no longer holds: decided, cancelled, expired, its hold
	// ended, or a verdict on it already landed. A verdict for it wrote nothing.
	ErrNotHolding = errors.New("cipherd answered " + wire.CodeJudgeNotHolding)
	// ErrNoAnswer is a call cipherd never answered: the connection failed, or its time ran out.
	// A verdict so posted may still have landed.
	ErrNoAnswer = errors.New("cipherd did not answer")
)

// maxBrokerAnswer bounds what one answer of cipherd's is read of: a page of the held answer is at
// most 16 records, each a few KiB with its keys' guidance, and an answer past this fails the read
// rather than being held in memory.
const maxBrokerAnswer = 4 << 20

// BrokerAPI is cipherd's API as cipher-judge calls it, as the caller judge: the three routes the
// power judgesRequests reaches, each answer and body one of the shared wire types.
type BrokerAPI struct {
	// BaseURL is cipherd's API (JUDGE_BROKER_URL).
	BaseURL string
	// Token is the judge's own Kubernetes ServiceAccount token (JUDGE_BROKER_TOKEN_FILE), read at
	// each call, so a rotated token reaches the judge with no restart.
	Token ciphertoken.Account
	// HTTP is the client every call is made with; a nil client is http.DefaultClient.
	HTTP *http.Client
}

// Held is GET /v1/judge/held?after=.
func (b BrokerAPI) Held(ctx context.Context, after string) (wire.JudgeHeldResponse, error) {
	query := url.Values{}
	if after != "" {
		query.Set("after", after)
	}
	var held wire.JudgeHeldResponse
	if err := b.call(ctx, http.MethodGet, "/v1/judge/held", query, nil, &held); err != nil {
		return wire.JudgeHeldResponse{}, err
	}
	return held, nil
}

// Record is GET /v1/judge/held?record=: the one record, and ErrNotHolding for its 404.
func (b BrokerAPI) Record(ctx context.Context, recordID string) (wire.JudgeHeldRecord, error) {
	var held wire.JudgeHeldResponse
	if err := b.call(ctx, http.MethodGet, "/v1/judge/held", url.Values{"record": {recordID}}, nil, &held); err != nil {
		return wire.JudgeHeldRecord{}, err
	}
	if len(held.Records) != 1 || held.Records[0].RecordID != recordID {
		return wire.JudgeHeldRecord{}, fmt.Errorf("cipherd answered the record %s with %d records", recordID, len(held.Records))
	}
	return held.Records[0], nil
}

// Verdict is POST /v1/judge/verdicts.
func (b BrokerAPI) Verdict(ctx context.Context, v wire.JudgeVerdict) (wire.JudgeVerdictResponse, error) {
	var answer wire.JudgeVerdictResponse
	if err := b.call(ctx, http.MethodPost, "/v1/judge/verdicts", nil, v, &answer); err != nil {
		return wire.JudgeVerdictResponse{}, err
	}
	return answer, nil
}

// call makes one authorized call of path and, on 200 alone, decodes the answer into into. A
// refusal whose code a run acts on is that code's error (ErrScopeChanged, ErrVerdictIssueMismatch,
// ErrNotHolding), with cipherd's own words beside it; every other answer that is not 200 is an
// error naming its status and code; and a call never answered is an error of its own, which for a
// verdict says nothing of whether cipherd committed it.
func (b BrokerAPI) call(ctx context.Context, method, path string, query url.Values, body, into any) error {
	bearer, err := b.Token.Read()
	if err != nil {
		return err
	}
	endpoint := strings.TrimSuffix(b.BaseURL, "/") + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	var sent io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("the body of %s %s could not be encoded: %w", method, path, err)
		}
		sent = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, sent)
	if err != nil {
		return fmt.Errorf("the call %s %s could not be built: %w", method, path, err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	client := b.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	answer, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("%w %s %s: %w", ErrNoAnswer, method, path, err)
	}
	defer answer.Body.Close()
	limited := io.LimitReader(answer.Body, maxBrokerAnswer)
	if answer.StatusCode != http.StatusOK {
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.NewDecoder(limited).Decode(&refusal)
		_, _ = io.Copy(io.Discard, limited)
		switch refusal.Code {
		case wire.CodeScopeChanged:
			return fmt.Errorf("%w: %s", ErrScopeChanged, refusal.Error)
		case wire.CodeVerdictIssueMismatch:
			return fmt.Errorf("%w: %s", ErrVerdictIssueMismatch, refusal.Error)
		case wire.CodeJudgeNotHolding:
			return fmt.Errorf("%w: %s", ErrNotHolding, refusal.Error)
		}
		return fmt.Errorf("cipherd answered %s %s with %d %s: %s", method, path, answer.StatusCode, refusal.Code, refusal.Error)
	}
	if err := json.NewDecoder(limited).Decode(into); err != nil {
		return fmt.Errorf("cipherd's answer to %s %s could not be read: %w", method, path, err)
	}
	return nil
}
