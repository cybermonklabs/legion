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

// MaxChoices is the most options that one choice question may offer: the System One service
// refuses a choice with more ("at most 255 items"), so Decide refuses it before the call, and
// Parts asks a longer one in parts.
const MaxChoices = 255

const answerLimit = 8 << 20

// Question is one typed question of a decision. On a choice that Parts may ask in parts, Kept names
// the options that every part offers beside its own, and None the option that says that the
// question names none of a part's options. Neither is sent to the model.
type Question struct {
	Type         string          `json:"type"`
	Instructions string          `json:"instructions,omitempty"`
	Criteria     json.RawMessage `json:"criteria,omitempty"`
	Kept         []string        `json:"-"`
	None         string          `json:"-"`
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
	Noul          float64            `json:"noul,omitempty"`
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

// Decide asks the System One endpoint the typed questions of req. An answer to a choice keeps
// only the probabilities of the options its question offered. A result in which such an answer
// gives probabilities to none of them is FaultMalformed, as a malformed answer is, and holds no
// answers.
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
			result.Usage = answer.Usage.priced(req.Model.Price)
			if id := keepOffered(req.Questions, answer.Answers); id != "" {
				result.Fault, result.Detail = FaultMalformed, fmt.Sprintf("the answer to %s gives probabilities only to options its question did not offer", id)
			} else {
				result.Answers = answer.Answers
			}
		}
	}
	return result, nil
}

func keepOffered(questions map[string]Question, answers map[string]Decision) string {
	for _, id := range slices.Sorted(maps.Keys(answers)) {
		question, asked := questions[id]
		answer := answers[id]
		var options map[string]json.RawMessage
		if !asked || question.Type != "choice" || len(answer.Probabilities) == 0 || json.Unmarshal(question.Criteria, &options) != nil {
			continue
		}
		maps.DeleteFunc(answer.Probabilities, func(option string, _ float64) bool {
			_, offered := options[option]
			return !offered
		})
		if len(answer.Probabilities) == 0 {
			return id
		}
	}
	return ""
}

// Warm opens the connection that Decide uses to the endpoint, so that the first decision does not
// wait for it. It asks HEAD of the decision path with no token and no body, so it sends no words
// and makes no model call, and it reads nothing of the answer. An error changes nothing: the next
// decision opens its own connection.
func Warm(ctx context.Context, endpoint Endpoint) error {
	head, err := http.NewRequestWithContext(ctx, http.MethodHead, strings.TrimSuffix(endpoint.BaseURL, "/")+decidePath, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultTransport.RoundTrip(head)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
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
		question := req.Questions[name]
		var options map[string]json.RawMessage
		switch {
		case question.Type == "":
			return fmt.Errorf("agentloop: question %s has no type", name)
		case question.Type == "choice" && json.Unmarshal(question.Criteria, &options) == nil && len(options) > MaxChoices:
			return fmt.Errorf("agentloop: question %s offers %d options, more than the %d that one choice takes", name, len(options), MaxChoices)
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
