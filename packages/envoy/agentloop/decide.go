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

	"github.com/sjawhar/envoy/internal/clock"
)

const decidePath = "/v1/systemone"

const answerLimit = 8 << 20

// Question is one question put to System One. Type is the question's shape and decides what
// Criteria holds: an object of choice names and what each means for a choice question, an ordered
// array of the score levels for a score question, an object of a true and a false description for
// a noul question, and nothing for a box question. A question is asked under a name the caller
// chooses, and the answer comes back under that same name.
type Question struct {
	Type         string          `json:"type"`
	Instructions string          `json:"instructions,omitempty"`
	Criteria     json.RawMessage `json:"criteria,omitempty"`
}

// DecideRequest is one call to System One: the model it is put to, the content the questions are
// about, the questions themselves and the time the call has.
type DecideRequest struct {
	Model     Model
	State     json.RawMessage
	Questions map[string]Question
	Bounds    Bounds

	clock Clock
	base  http.RoundTripper
}

// Decision is one answer, decoded straight from the response's answer object, so its fields are
// the API's own properties. Type says which of them carry meaning, and is the type of the
// question the answer answers: a noul answer uses Noul, the probability of yes; a choice answer
// uses Choice, Confidence and Probabilities; a score answer uses Score, Confidence, Legend and
// Probabilities; and a box answer uses Box and Confidence. Score, Box and Legend are kept as the
// JSON the API sent, so a score that falls between levels and a box's four edges are carried
// whole, to be read by a caller that knows the question it asked.
type Decision struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice,omitempty"`
	Score         json.RawMessage    `json:"score,omitempty"`
	Noul          float64            `json:"noul,omitempty"`
	Box           json.RawMessage    `json:"box,omitempty"`
	Legend        json.RawMessage    `json:"legend,omitempty"`
	Confidence    float64            `json:"confidence,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
}

// DecideResult is the outcome of one DecideRequest, and every outcome is one: a call that ended
// on a fault reports that fault rather than an error.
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

// Decide puts one set of questions to System One and reads the answers back: one POST, with no
// history, no tools and no stream, through the same transport every model call of this package
// goes through, so the bearer header, the endpoint's query parameters and the one retry are the
// same here as in a run. Every outcome of the request is a DecideResult: the answers and what
// they cost, or a Fault saying why no answer came. The error is for a request that cannot be made
// at all and for the caller's context ending.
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
