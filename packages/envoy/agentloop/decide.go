package agentloop

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clock"
)

const decidePath = "/v1/systemone"

const answerLimit = 8 << 20

type Question struct {
	Type         string          `json:"type"`
	Instructions string          `json:"instructions,omitempty"`
	Criteria     json.RawMessage `json:"criteria,omitempty"`
}

type DecideRequest struct {
	Model     Model
	State     json.RawMessage
	Questions map[string]Question
	Bounds    Bounds

	clock Clock
	base  http.RoundTripper
}

type Decision struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice,omitempty"`
	Score         json.RawMessage    `json:"score,omitempty"`
	Noul          *float64           `json:"noul,omitempty"`
	Box           json.RawMessage    `json:"box,omitempty"`
	Legend        json.RawMessage    `json:"legend,omitempty"`
	Confidence    float64            `json:"confidence,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
}

type DecideResult struct {
	Answers map[string]Decision
	Usage   Usage
	Fault   Fault
	Detail  string
}

type systemOneRequest struct {
	Model     string              `json:"model"`
	State     json.RawMessage     `json:"state"`
	Questions map[string]Question `json:"questions"`
}

type systemOneResponse struct {
	Model   string              `json:"model"`
	Answers map[string]Decision `json:"answers"`
	Usage   *systemOneUsage     `json:"usage"`
}

type systemOneUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

func Decide(ctx context.Context, req DecideRequest) (DecideResult, error) {
	if err := req.validate(); err != nil {
		return DecideResult{}, err
	}
	body, err := json.Marshal(systemOneRequest{Model: req.Model.ID, State: req.State, Questions: req.Questions})
	if err != nil {
		return DecideResult{}, fmt.Errorf("agentloop: the request's state and questions: %w", err)
	}
	c := cmp.Or[Clock](req.clock, clock.Real())
	transport := newModelTransport(req.Model.Endpoint, nil, nil, c, c.Now().Add(req.Bounds.Time))
	if req.base != nil {
		transport.base = req.base
	}
	transport.deployment = deploymentOf(req.Model)
	callCtx, cancel := c.WithTimeout(ctx, req.Bounds.Time)
	defer cancel()
	url := strings.TrimSuffix(req.Model.Endpoint.BaseURL, "/") + decidePath
	post, err := http.NewRequestWithContext(callCtx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return DecideResult{}, fmt.Errorf("agentloop: the %s endpoint: %w", SystemOne, shownFailure(req.Model.Endpoint.BaseURL, err))
	}
	post.Header.Set("Content-Type", "application/json")

	resp, err := transport.client().Do(post)
	var raw []byte
	if err == nil {
		raw, err = io.ReadAll(io.LimitReader(resp.Body, answerLimit+1))
		_ = resp.Body.Close()
		if err != nil {
			err = fmt.Errorf("reading the answer: %w", shownFailure(req.Model.Endpoint.BaseURL, err))
		}
	} else {
		err = transport.failure(err)
	}
	var result DecideResult
	switch {
	case ctx.Err() != nil:
		return result, fmt.Errorf("agentloop: %w", ctx.Err())
	case errors.Is(callCtx.Err(), context.DeadlineExceeded):
		result.Fault, result.Detail = FaultTime, fmt.Sprintf("the decision went past %s", req.Bounds.Time)
	case err != nil:
		result.Fault, result.Detail = FaultProviderError, err.Error()
	case resp.StatusCode/100 != 2:
		result.Fault, result.Detail = FaultProviderError, fmt.Sprintf("%s: %.500q", resp.Status, raw)
	case len(raw) > answerLimit:
		result.Fault, result.Detail = FaultMalformed, fmt.Sprintf("the answer went past the %d MiB a decision reads", answerLimit>>20)
	default:
		var answer systemOneResponse
		switch err := json.Unmarshal(raw, &answer); {
		case err != nil:
			result.Fault, result.Detail = FaultMalformed, fmt.Sprintf("%v: %.500q", err, raw)
		case len(answer.Answers) == 0 || answer.Usage == nil:
			result.Fault, result.Detail = FaultMalformed, fmt.Sprintf("the answer holds no answers or no usage: %.500q", raw)
		default:
			for name, d := range answer.Answers {
				if d.Type == "noul" && (d.Noul == nil || *d.Noul < 0 || *d.Noul > 1) {
					result.Fault, result.Detail = FaultMalformed, fmt.Sprintf("the noul answer %q needs a probability from 0 to 1", name)
					return result, nil
				}
			}
			result.Answers = answer.Answers
			result.Usage = answer.Usage.priced(req.Model.Price)
		}
	}
	return result, nil
}

func (req DecideRequest) validate() error {
	switch {
	case req.Bounds.Time <= 0:
		return errors.New("agentloop: the request has no time bound")
	case req.Model.Endpoint.Kind != SystemOne:
		return fmt.Errorf("agentloop: no decision is made on the %s protocol", req.Model.Endpoint.Kind)
	}
	if err := req.Model.validate(); err != nil {
		return err
	}
	if len(req.Questions) == 0 {
		return errors.New("agentloop: the request asks no question")
	}
	for _, name := range slices.Sorted(maps.Keys(req.Questions)) {
		if req.Questions[name].Type == "" {
			return fmt.Errorf("agentloop: question %s has no type", name)
		}
	}
	return nil
}

func (u systemOneUsage) priced(price Price) Usage {
	counts := Usage{
		Input:   u.InputTokens,
		Output:  u.OutputTokens,
		Metered: true,
	}
	counts.CostUSD = price.cost(counts)
	return counts
}
